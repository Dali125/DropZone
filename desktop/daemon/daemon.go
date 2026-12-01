package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"dropzone/core/connection"
	"dropzone/core/discovery"
	"dropzone/core/identity"
	"dropzone/core/protocol"
	"dropzone/core/security"
	"dropzone/core/transfer"
	"dropzone/core/transport"
	"dropzone/desktop/ipc"
)

const DaemonVersion = "1.0.0"

type Config struct {
	StateDir    string
	IPCEndpoint string
	TokenPath   string
	Port        int
	DisableBLE  bool
}

type Daemon struct {
	cfg        Config
	startedAt  time.Time
	id         *identity.Identity
	trust      *identity.TrustStore
	settings   *SettingsStore
	registry   *discovery.Registry
	store      *transfer.Store
	engine     *transfer.Engine
	transport  transport.Transport
	limiter    *security.InboundLimiter
	replay     *security.ReplayCache
	ipcSrv     *ipc.Server
	tcpLn      net.Listener
	listenPort int

	rootCtx    context.Context
	rootCancel context.CancelFunc

	mu               sync.Mutex
	discoveryCancel  context.CancelFunc
	discoveryActive  bool
	pendingApprovals map[string]chan transfer.ApprovalDecision
	activeSessions   map[string]*security.PeerSession
}

func NewDaemon(cfg Config) (*Daemon, error) {
	if cfg.StateDir == "" {
		var err error
		cfg.StateDir, err = platformDefaultStateDir()
		if err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return nil, err
	}
	if cfg.IPCEndpoint == "" || cfg.TokenPath == "" {
		ep, tp, err := ipc.DefaultEndpoint()
		if err != nil {
			return nil, err
		}
		if cfg.IPCEndpoint == "" {
			cfg.IPCEndpoint = ep
		}
		if cfg.TokenPath == "" {
			cfg.TokenPath = tp
		}
	}
	if cfg.Port == 0 {
		cfg.Port = protocol.DefaultPort
	}

	settings, err := LoadSettings(filepath.Join(cfg.StateDir, "settings.json"))
	if err != nil {
		return nil, err
	}
	id, err := identity.LoadOrCreatePlatform(filepath.Join(cfg.StateDir, "identity.key"), settings.Get().DeviceName)
	if err != nil {
		return nil, err
	}
	trust, err := identity.LoadTrustStore(filepath.Join(cfg.StateDir, "trust.json"))
	if err != nil {
		return nil, err
	}
	tStore, err := transfer.LoadStore(filepath.Join(cfg.StateDir, "transfers.json"))
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	d := &Daemon{
		cfg:              cfg,
		startedAt:        time.Now(),
		id:               id,
		trust:            trust,
		settings:         settings,
		registry:         discovery.NewRegistry(id.DeviceID),
		store:            tStore,
		transport:        transport.NewTCPTransport(),
		limiter:          security.NewInboundLimiter(16, 4),
		replay:           security.NewReplayCache(),
		rootCtx:          ctx,
		rootCancel:       cancel,
		pendingApprovals: make(map[string]chan transfer.ApprovalDecision),
		activeSessions:   make(map[string]*security.PeerSession),
	}

	d.engine = transfer.NewEngine(id.DeviceID, tStore, transfer.Callbacks{
		OnStateChanged: func(rec transfer.PersistedTransfer) {
			if d.ipcSrv != nil {
				userMsg := ""
				if rec.ErrorCode != "" || rec.ErrorMessage != "" {
					userMsg = humanErrorMessage(rec.ErrorCode, rec.ErrorMessage)
				}
				d.ipcSrv.Broadcast("transfer.state_changed", map[string]any{
					"transfer_id":  rec.TransferID,
					"state":        rec.State,
					"error_code":   rec.ErrorCode,
					"user_message": userMsg,
					"transfer":     rec,
				})
			}
			if rec.State == transfer.StateCompleted && rec.Direction == transfer.DirectionReceive {
				platformNotify("Transfer Complete", fmt.Sprintf("Received %d file(s) from %s", len(rec.Manifest.Files), rec.PeerName))
			}
		},
		OnProgress: func(p transfer.ProgressUpdate) {
			if d.ipcSrv != nil {
				d.ipcSrv.Broadcast("transfer.progress", p)
			}
		},
	})

	d.registry.Subscribe(func(ev discovery.RegistryEvent) {
		if d.ipcSrv != nil {
			d.ipcSrv.Broadcast(string(ev.Type), ev.Device)
		}
	})

	return d, nil
}

func (d *Daemon) Start() error {
	ln, err := d.transport.Listen(d.rootCtx, fmt.Sprintf(":%d", d.cfg.Port))
	if err != nil {
		ln, err = d.transport.Listen(d.rootCtx, ":0")
		if err != nil {
			return fmt.Errorf("daemon: tcp listen: %w", err)
		}
	}
	d.tcpLn = ln
	d.listenPort = ln.Addr().(*net.TCPAddr).Port

	token, err := ipc.GenerateAndWriteToken(d.cfg.TokenPath)
	if err != nil {
		_ = ln.Close()
		return fmt.Errorf("daemon: ipc token: %w", err)
	}
	ipcLn, err := ipc.Listen(d.cfg.IPCEndpoint)
	if err != nil {
		_ = ln.Close()
		return fmt.Errorf("daemon: ipc listen %s: %w", d.cfg.IPCEndpoint, err)
	}

	d.ipcSrv = ipc.NewServer(ipcLn, token, func(clientName string) (any, *ipc.RPCError) {
		return map[string]any{
			"daemon_version": DaemonVersion,
			"device_id":      d.id.DeviceID,
			"fingerprint":    d.id.Fingerprint,
			"ipc_version":    ipc.IPCVersion,
		}, nil
	})
	d.registerIPCHandlers()

	go func() { _ = d.ipcSrv.Serve() }()
	go d.acceptLoop()
	go d.sweepLoop()

	if d.settings.Get().Visibility != security.VisibilityHidden {
		d.startDiscovery()
	}
	return nil
}

func (d *Daemon) Wait() {
	<-d.rootCtx.Done()
}

func (d *Daemon) Shutdown() {
	d.stopDiscovery()
	// Close listeners before cancelling the root context: main() returns as soon
	// as rootCtx is done, so cleanup must already be finished at that point.
	// Otherwise the process can exit while the Unix socket is still on disk,
	// leaving a stale socket that prevents the next UI from spawning a daemon.
	if d.tcpLn != nil {
		_ = d.tcpLn.Close()
	}
	if d.ipcSrv != nil {
		_ = d.ipcSrv.Close()
	}
	d.rootCancel()
}

func (d *Daemon) localInfo() security.LocalDeviceInfo {
	return security.LocalDeviceInfo{
		DeviceName:   d.settings.Get().DeviceName,
		DeviceType:   "desktop",
		OS:           runtime.GOOS,
		Capabilities: []string{"tcp_v1", "hello_v1", "tls_exporter_v1", "certsig_v1", "chunk_resume_v1", "folder_transfer_v1"},
	}
}

func (d *Daemon) startDiscovery() {
	d.mu.Lock()
	if d.discoveryActive {
		d.mu.Unlock()
		return
	}
	if d.settings.Get().Visibility == security.VisibilityHidden {
		d.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(d.rootCtx)
	d.discoveryCancel = cancel
	d.discoveryActive = true
	d.mu.Unlock()

	local := d.localInfo()
	mdnsSvc := discovery.NewMDNSService(discovery.LocalAnnouncement{
		DeviceID:     d.id.DeviceID,
		ShortID:      d.id.ShortID(),
		Fingerprint:  d.id.Fingerprint,
		DeviceName:   local.DeviceName,
		DeviceType:   local.DeviceType,
		OS:           local.OS,
		Capabilities: local.Capabilities,
		Port:         d.listenPort,
		MinVersion:   protocol.ProtocolMinVersion,
		MaxVersion:   protocol.ProtocolMaxVersion,
	}, d.registry, func(msg string) {
		d.emitSubsystemWarning("mdns", "WARN_MDNS", msg)
	})
	go func() {
		if err := mdnsSvc.Run(ctx); err != nil && ctx.Err() == nil {
			d.emitSubsystemWarning("mdns", "ERR_MDNS", err.Error())
		}
	}()

	if !d.cfg.DisableBLE {
		helperExe, helperProj := locateBLEHelper()
		bleSvc := discovery.NewBLEService(discovery.BLEConfig{
			HelperExePath: helperExe,
			HelperProjDir: helperProj,
			DeviceID:      d.id.DeviceID,
			DeviceName:    local.DeviceName,
			Port:          d.listenPort,
			IPs:           discovery.ActiveLANIPStrings(),
			Payload: discovery.BLEPayload{
				ProtoVersion: protocol.ProtocolMaxVersion,
				Flags:        discovery.BLEFlagDiscoverable | discovery.BLEFlagTCPListening,
				DeviceType:   discovery.DeviceTypeDesktop,
				OS:           discovery.ParseOSType(runtime.GOOS),
				DeviceIDTag:  d.id.DeviceIDTag(),
			},
		}, d.registry, func(msg string) {
			d.emitSubsystemWarning("ble", "INFO_BLE", msg)
		})
		go func() {
			if err := bleSvc.Run(ctx); err != nil && ctx.Err() == nil {
				d.emitSubsystemWarning("ble", "WARN_BLE", err.Error())
			}
		}()
	}
}

func (d *Daemon) stopDiscovery() {
	d.mu.Lock()
	cancel := d.discoveryCancel
	d.discoveryCancel = nil
	d.discoveryActive = false
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (d *Daemon) restartDiscovery() {
	d.stopDiscovery()
	if d.settings.Get().Visibility != security.VisibilityHidden {
		d.startDiscovery()
	}
}

func (d *Daemon) sweepLoop() {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-d.rootCtx.Done():
			return
		case <-t.C:
			d.registry.Sweep()
		}
	}
}

func (d *Daemon) acceptLoop() {
	for {
		conn, err := d.tcpLn.Accept()
		if err != nil {
			if d.rootCtx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		release, ok := d.limiter.Acquire(conn.RemoteAddr())
		if !ok {
			_ = conn.Close()
			continue
		}
		transport.TuneTCPConn(conn)
		go func(c net.Conn, rel func()) {
			defer rel()
			defer func() { _ = c.Close() }()
			d.handleInboundConn(c)
		}(conn, release)
	}
}

func (d *Daemon) handleInboundConn(rawConn net.Conn) {
	sess, err := security.HandshakeResponder(rawConn, d.id, d.localInfo(), d.replay, 5*time.Second)
	if err != nil {
		d.limiter.RecordRejection(rawConn.RemoteAddr())
		return
	}
	d.limiter.ClearRejections(rawConn.RemoteAddr())
	defer func() { _ = sess.Conn.Close() }()

	cfg := d.settings.Get()
	if cfg.Visibility == security.VisibilityHidden {
		_ = protocol.WriteControl(sess.Conn, "ERROR", newTransferUUID(), protocol.ErrorBody{
			Code:    protocol.ErrRejectedByUser,
			Message: "Device is hidden",
			Fatal:   true,
		})
		return
	}
	if cfg.Visibility == security.VisibilityTrustedOnly && !d.trust.IsTrusted(sess.PeerDeviceID) {
		_ = protocol.WriteControl(sess.Conn, "ERROR", newTransferUUID(), protocol.ErrorBody{
			Code:    protocol.ErrRejectedByUser,
			Message: "Device accepts transfers from trusted devices only",
			Fatal:   true,
		})
		return
	}

	env, err := protocol.ReadControl(sess.Conn)
	if err != nil {
		return
	}
	switch env.Type {
	case "TRANSFER_REQUEST":
		var req protocol.TransferRequestBody
		if err := json.Unmarshal(env.Body, &req); err != nil {
			_ = protocol.WriteControl(sess.Conn, "ERROR", newTransferUUID(), protocol.ErrorBody{
				Code:    protocol.ErrInvalidManifest,
				Message: "Invalid transfer manifest",
				Fatal:   true,
			})
			return
		}
		_ = d.engine.Receive(d.rootCtx, sess, req, cfg.DownloadDir, d.awaitApproval)
	case "KEY_ROTATION":
		var kr protocol.KeyRotationBody
		if err := json.Unmarshal(env.Body, &kr); err == nil {
			_, _ = d.trust.VerifyAndRotate(kr.OldDeviceID, nil, kr.NewSPKIB64, kr.TimestampMs, kr.RotationSeq, kr.Signature)
		}
	}
}

func (d *Daemon) awaitApproval(ctx context.Context, req protocol.TransferRequestBody, sess *security.PeerSession) (transfer.ApprovalDecision, error) {
	cfg := d.settings.Get()
	if cfg.AutoAcceptTrusted && d.trust.CanAutoAccept(sess.PeerDeviceID) {
		return transfer.ApprovalDecision{Accepted: true, DownloadDir: cfg.DownloadDir}, nil
	}

	ch := make(chan transfer.ApprovalDecision, 1)
	d.mu.Lock()
	d.pendingApprovals[req.TransferID] = ch
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.pendingApprovals, req.TransferID)
		d.mu.Unlock()
	}()

	if d.ipcSrv != nil {
		d.ipcSrv.Broadcast("transfer.incoming", map[string]any{
			"transfer_id":       req.TransferID,
			"sender": map[string]any{
				"device_id":   sess.PeerDeviceID,
				"name":        sess.PeerName,
				"device_type": sess.PeerType,
				"os":          sess.PeerOS,
				"fingerprint": sess.PeerFingerprint,
				"trusted":     d.trust.IsTrusted(sess.PeerDeviceID),
			},
			"files":             req.Files,
			"total_size":        req.TotalBytes,
			"file_count":        req.FileCount,
			"requires_approval": true,
		})
	}
	platformNotify("Incoming DropZone Transfer", fmt.Sprintf("%s wants to send %d file(s)", sess.PeerName, req.FileCount))

	select {
	case <-ctx.Done():
		return transfer.ApprovalDecision{Accepted: false, ErrorCode: protocol.ErrTransferCancelled, Message: "Cancelled"}, ctx.Err()
	case dec := <-ch:
		if dec.DownloadDir == "" {
			dec.DownloadDir = cfg.DownloadDir
		}
		return dec, nil
	}
}

func (d *Daemon) runOutboundTransfer(rec transfer.PersistedTransfer, peer discovery.DeviceRecord) {
	rec.State = transfer.StateConnecting
	_ = d.store.Upsert(rec)
	if d.ipcSrv != nil {
		d.ipcSrv.Broadcast("transfer.state_changed", map[string]any{
			"transfer_id": rec.TransferID,
			"state":       rec.State,
			"transfer":    rec,
		})
	}

	sess, err := connection.ConnectPeer(d.rootCtx, d.id, d.localInfo(), peer)
	if err != nil {
		rec.State = transfer.StateFailed
		rec.ErrorCode = protocol.ErrDeviceUnavailable
		rec.ErrorMessage = err.Error()
		_ = d.store.Upsert(rec)
		if d.ipcSrv != nil {
			d.ipcSrv.Broadcast("transfer.state_changed", map[string]any{
				"transfer_id":  rec.TransferID,
				"state":        rec.State,
				"error_code":   rec.ErrorCode,
				"user_message": humanErrorMessage(rec.ErrorCode, rec.ErrorMessage),
				"transfer":     rec,
			})
		}
		return
	}
	defer func() { _ = sess.Conn.Close() }()

	_ = d.engine.Send(d.rootCtx, sess, rec)
}

func (d *Daemon) registerIPCHandlers() {
	d.ipcSrv.Handle("daemon.status", func(_ *ipc.ClientConn, _ json.RawMessage) (any, *ipc.RPCError) {
		d.mu.Lock()
		disc := d.discoveryActive
		d.mu.Unlock()
		return map[string]any{
			"uptime_sec":       int(time.Since(d.startedAt).Seconds()),
			"discovery_active": disc,
			"active_transfers": len(d.store.List(false)),
			"listen_port":      d.listenPort,
			"device_id":        d.id.DeviceID,
			"fingerprint":      d.id.Fingerprint,
			"lan_ips":          discovery.ActiveLANIPStrings(),
		}, nil
	})

	d.ipcSrv.Handle("daemon.shutdown", func(_ *ipc.ClientConn, _ json.RawMessage) (any, *ipc.RPCError) {
		go func() {
			time.Sleep(50 * time.Millisecond)
			d.Shutdown()
		}()
		return map[string]bool{"ok": true}, nil
	})

	d.ipcSrv.Handle("discovery.start", func(_ *ipc.ClientConn, _ json.RawMessage) (any, *ipc.RPCError) {
		d.startDiscovery()
		return map[string]bool{"ok": true}, nil
	})

	d.ipcSrv.Handle("discovery.stop", func(_ *ipc.ClientConn, _ json.RawMessage) (any, *ipc.RPCError) {
		d.stopDiscovery()
		return map[string]bool{"ok": true}, nil
	})

	d.ipcSrv.Handle("devices.list", func(_ *ipc.ClientConn, _ json.RawMessage) (any, *ipc.RPCError) {
		return d.registry.List(), nil
	})

	d.ipcSrv.Handle("devices.capabilities", func(_ *ipc.ClientConn, raw json.RawMessage) (any, *ipc.RPCError) {
		var p struct {
			DeviceID string `json:"device_id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || p.DeviceID == "" {
			return nil, &ipc.RPCError{Code: "ERR_INVALID_PARAMS", Message: "device_id required"}
		}
		for _, dev := range d.registry.List() {
			if dev.DeviceID == p.DeviceID {
				return map[string]any{
					"device":  dev,
					"trusted": d.trust.IsTrusted(dev.DeviceID),
				}, nil
			}
		}
		return nil, &ipc.RPCError{Code: "ERR_DEVICE_UNAVAILABLE", Message: "Device not found"}
	})

	d.ipcSrv.Handle("transfer.send", func(_ *ipc.ClientConn, raw json.RawMessage) (any, *ipc.RPCError) {
		var p struct {
			TargetDeviceID string   `json:"target_device_id"`
			Paths          []string `json:"paths"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || p.TargetDeviceID == "" || len(p.Paths) == 0 {
			return nil, &ipc.RPCError{Code: "ERR_INVALID_PARAMS", Message: "target_device_id and paths required"}
		}

		var peer *discovery.DeviceRecord
		for _, dev := range d.registry.List() {
			if dev.DeviceID == p.TargetDeviceID {
				cp := dev
				peer = &cp
				break
			}
		}
		if peer == nil || len(peer.Endpoints) == 0 {
			return nil, &ipc.RPCError{Code: string(protocol.ErrDeviceUnavailable), Message: "Target device is not reachable on the local network"}
		}

		tid := newTransferUUID()
		manifest, localPaths, err := transfer.BuildManifest(tid, d.id.DeviceID, peer.DeviceID, p.Paths, protocol.DefaultChunkSize)
		if err != nil {
			return nil, &ipc.RPCError{Code: string(protocol.ErrFileAccess), Message: err.Error()}
		}

		rec := transfer.PersistedTransfer{
			TransferID:      tid,
			Direction:       transfer.DirectionSend,
			PeerDeviceID:    peer.DeviceID,
			PeerName:        peer.Name,
			PeerOS:          peer.OS,
			PeerFingerprint: peer.Fingerprint,
			State:           transfer.StateConnecting,
			Manifest:        manifest,
			LocalFilePaths:  localPaths,
		}
		_ = d.store.Upsert(rec)
		go d.runOutboundTransfer(rec, *peer)
		return map[string]string{"transfer_id": tid}, nil
	})

	d.ipcSrv.Handle("transfer.accept", func(_ *ipc.ClientConn, raw json.RawMessage) (any, *ipc.RPCError) {
		var p struct {
			TransferID string `json:"transfer_id"`
			SaveDir    string `json:"save_dir"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || p.TransferID == "" {
			return nil, &ipc.RPCError{Code: "ERR_INVALID_PARAMS", Message: "transfer_id required"}
		}
		d.mu.Lock()
		ch := d.pendingApprovals[p.TransferID]
		d.mu.Unlock()
		if ch == nil {
			return nil, &ipc.RPCError{Code: "ERR_NOT_FOUND", Message: "No pending approval for transfer_id"}
		}
		select {
		case ch <- transfer.ApprovalDecision{Accepted: true, DownloadDir: p.SaveDir}:
		default:
		}
		return map[string]bool{"ok": true}, nil
	})

	d.ipcSrv.Handle("transfer.reject", func(_ *ipc.ClientConn, raw json.RawMessage) (any, *ipc.RPCError) {
		var p struct {
			TransferID string `json:"transfer_id"`
			Reason     string `json:"reason"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || p.TransferID == "" {
			return nil, &ipc.RPCError{Code: "ERR_INVALID_PARAMS", Message: "transfer_id required"}
		}
		d.mu.Lock()
		ch := d.pendingApprovals[p.TransferID]
		d.mu.Unlock()
		if ch == nil {
			return nil, &ipc.RPCError{Code: "ERR_NOT_FOUND", Message: "No pending approval for transfer_id"}
		}
		select {
		case ch <- transfer.ApprovalDecision{Accepted: false, ErrorCode: protocol.ErrRejectedByUser, Message: p.Reason}:
		default:
		}
		return map[string]bool{"ok": true}, nil
	})

	d.ipcSrv.Handle("transfer.pause", func(_ *ipc.ClientConn, raw json.RawMessage) (any, *ipc.RPCError) {
		var p struct {
			TransferID string `json:"transfer_id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || p.TransferID == "" {
			return nil, &ipc.RPCError{Code: "ERR_INVALID_PARAMS", Message: "transfer_id required"}
		}
		ok := d.engine.RequestControl(p.TransferID, protocol.ControlPause)
		return map[string]bool{"ok": ok}, nil
	})

	d.ipcSrv.Handle("transfer.cancel", func(_ *ipc.ClientConn, raw json.RawMessage) (any, *ipc.RPCError) {
		var p struct {
			TransferID string `json:"transfer_id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || p.TransferID == "" {
			return nil, &ipc.RPCError{Code: "ERR_INVALID_PARAMS", Message: "transfer_id required"}
		}
		d.mu.Lock()
		ch := d.pendingApprovals[p.TransferID]
		d.mu.Unlock()
		if ch != nil {
			select {
			case ch <- transfer.ApprovalDecision{Accepted: false, ErrorCode: protocol.ErrTransferCancelled, Message: "Cancelled"}:
			default:
			}
		}
		ok := d.engine.RequestControl(p.TransferID, protocol.ControlCancel)
		return map[string]bool{"ok": ok}, nil
	})

	d.ipcSrv.Handle("transfer.resume", func(_ *ipc.ClientConn, raw json.RawMessage) (any, *ipc.RPCError) {
		var p struct {
			TransferID string `json:"transfer_id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || p.TransferID == "" {
			return nil, &ipc.RPCError{Code: "ERR_INVALID_PARAMS", Message: "transfer_id required"}
		}
		rec, ok := d.store.Get(p.TransferID)
		if !ok {
			return nil, &ipc.RPCError{Code: "ERR_NOT_FOUND", Message: "Transfer not found"}
		}
		if rec.Direction != transfer.DirectionSend {
			return nil, &ipc.RPCError{Code: "ERR_INVALID_STATE", Message: "Sender must re-initiate transfer resume"}
		}
		var peer *discovery.DeviceRecord
		for _, dev := range d.registry.List() {
			if dev.DeviceID == rec.PeerDeviceID {
				cp := dev
				peer = &cp
				break
			}
		}
		if peer == nil {
			return nil, &ipc.RPCError{Code: string(protocol.ErrDeviceUnavailable), Message: "Peer is currently unavailable"}
		}
		go d.runOutboundTransfer(rec, *peer)
		return map[string]bool{"ok": true}, nil
	})

	d.ipcSrv.Handle("transfer.list", func(_ *ipc.ClientConn, raw json.RawMessage) (any, *ipc.RPCError) {
		var p struct {
			IncludeCompleted bool `json:"include_completed"`
		}
		_ = json.Unmarshal(raw, &p)
		return d.store.List(p.IncludeCompleted), nil
	})

	d.ipcSrv.Handle("transfer.history", func(_ *ipc.ClientConn, raw json.RawMessage) (any, *ipc.RPCError) {
		var p struct {
			Limit  int `json:"limit"`
			Offset int `json:"offset"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.Limit <= 0 {
			p.Limit = 50
		}
		return d.store.History(p.Limit, p.Offset), nil
	})

	d.ipcSrv.Handle("settings.get", func(_ *ipc.ClientConn, _ json.RawMessage) (any, *ipc.RPCError) {
		return d.settings.Get(), nil
	})

	d.ipcSrv.Handle("settings.update", func(_ *ipc.ClientConn, raw json.RawMessage) (any, *ipc.RPCError) {
		cur := d.settings.Get()
		var patch struct {
			DeviceName        *string                  `json:"device_name"`
			Visibility        *security.VisibilityMode `json:"visibility"`
			DownloadDir       *string                  `json:"download_dir"`
			AutoStart         *bool                    `json:"auto_start"`
			AutoAcceptTrusted *bool                    `json:"auto_accept_trusted"`
		}
		if err := json.Unmarshal(raw, &patch); err != nil {
			return nil, &ipc.RPCError{Code: "ERR_INVALID_PARAMS", Message: err.Error()}
		}
		needsRestart := false
		if patch.DeviceName != nil && *patch.DeviceName != "" && *patch.DeviceName != cur.DeviceName {
			cur.DeviceName = *patch.DeviceName
			needsRestart = true
		}
		if patch.Visibility != nil && *patch.Visibility != cur.Visibility {
			switch *patch.Visibility {
			case security.VisibilityEveryone, security.VisibilityTrustedOnly, security.VisibilityHidden:
				cur.Visibility = *patch.Visibility
				needsRestart = true
			default:
				return nil, &ipc.RPCError{Code: "ERR_INVALID_PARAMS", Message: "invalid visibility mode"}
			}
		}
		if patch.DownloadDir != nil && *patch.DownloadDir != "" {
			if st, err := os.Lstat(*patch.DownloadDir); err == nil && st.Mode()&os.ModeSymlink != 0 {
				return nil, &ipc.RPCError{Code: "ERR_INVALID_PARAMS", Message: "download_dir cannot be a symlink"}
			}
			if err := os.MkdirAll(*patch.DownloadDir, 0o755); err != nil {
				return nil, &ipc.RPCError{Code: string(protocol.ErrFileAccess), Message: err.Error()}
			}
			cur.DownloadDir = *patch.DownloadDir
		}
		if patch.AutoStart != nil {
			if err := platformSetAutoStart(*patch.AutoStart); err != nil {
				return nil, &ipc.RPCError{Code: "ERR_SYSTEM", Message: err.Error()}
			}
			cur.AutoStart = *patch.AutoStart
		}
		if patch.AutoAcceptTrusted != nil {
			cur.AutoAcceptTrusted = *patch.AutoAcceptTrusted
		}
		if err := d.settings.Update(cur); err != nil {
			return nil, &ipc.RPCError{Code: "ERR_SYSTEM", Message: err.Error()}
		}
		if needsRestart {
			d.restartDiscovery()
		}
		return cur, nil
	})

	d.ipcSrv.Handle("trust.list", func(_ *ipc.ClientConn, _ json.RawMessage) (any, *ipc.RPCError) {
		return d.trust.List(), nil
	})

	d.ipcSrv.Handle("trust.add", func(_ *ipc.ClientConn, raw json.RawMessage) (any, *ipc.RPCError) {
		var p struct {
			DeviceID    string `json:"device_id"`
			DisplayName string `json:"display_name"`
			DeviceType  string `json:"device_type"`
			OS          string `json:"os"`
			Fingerprint string `json:"fingerprint"`
			AutoAccept  bool   `json:"auto_accept"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || p.DeviceID == "" {
			return nil, &ipc.RPCError{Code: "ERR_INVALID_PARAMS", Message: "device_id required"}
		}
		for _, dev := range d.registry.List() {
			if dev.DeviceID == p.DeviceID {
				if p.DisplayName == "" {
					p.DisplayName = dev.Name
				}
				if p.DeviceType == "" {
					p.DeviceType = dev.DeviceType
				}
				if p.OS == "" {
					p.OS = dev.OS
				}
				if p.Fingerprint == "" {
					p.Fingerprint = dev.Fingerprint
				}
				break
			}
		}
		err := d.trust.AddOrUpdate(identity.TrustedPeer{
			DeviceID:    p.DeviceID,
			DisplayName: p.DisplayName,
			DeviceType:  p.DeviceType,
			OS:          p.OS,
			Fingerprint: p.Fingerprint,
			AutoAccept:  p.AutoAccept,
		})
		if err != nil {
			return nil, &ipc.RPCError{Code: "ERR_SYSTEM", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil
	})

	d.ipcSrv.Handle("trust.remove", func(_ *ipc.ClientConn, raw json.RawMessage) (any, *ipc.RPCError) {
		var p struct {
			DeviceID string `json:"device_id"`
		}
		if err := json.Unmarshal(raw, &p); err != nil || p.DeviceID == "" {
			return nil, &ipc.RPCError{Code: "ERR_INVALID_PARAMS", Message: "device_id required"}
		}
		if err := d.trust.Remove(p.DeviceID); err != nil {
			return nil, &ipc.RPCError{Code: "ERR_SYSTEM", Message: err.Error()}
		}
		return map[string]bool{"ok": true}, nil
	})

	d.ipcSrv.Handle("firewall.status", func(_ *ipc.ClientConn, _ json.RawMessage) (any, *ipc.RPCError) {
		return platformFirewallStatus(), nil
	})

	d.ipcSrv.Handle("firewall.allow", func(_ *ipc.ClientConn, _ json.RawMessage) (any, *ipc.RPCError) {
		if err := platformAllowFirewall(); err != nil {
			return nil, &ipc.RPCError{Code: "ERR_PERMISSION_DENIED", Message: err.Error()}
		}
		return platformFirewallStatus(), nil
	})
}

func (d *Daemon) emitSubsystemWarning(subsystem, code, msg string) {
	if d.ipcSrv != nil {
		d.ipcSrv.Broadcast("daemon.error", map[string]any{
			"subsystem":    subsystem,
			"code":         code,
			"user_message": msg,
		})
	}
}

func humanErrorMessage(code protocol.ErrorCode, fallback string) string {
	switch code {
	case protocol.ErrDeviceUnavailable:
		return "The other device is unavailable or unreachable."
	case protocol.ErrRejectedByUser:
		return "The recipient declined the transfer."
	case protocol.ErrInsufficientStorage:
		return "Insufficient storage space on the destination device."
	case protocol.ErrInvalidManifest:
		return "Transfer metadata failed safety validation."
	case protocol.ErrFileAccess:
		return "Unable to read or write one of the files."
	case protocol.ErrHashMismatch:
		return "File integrity check failed (SHA-256 mismatch)."
	case protocol.ErrTransferCancelled:
		return "Transfer was cancelled."
	case protocol.ErrUnsupportedTransport:
		return "No compatible local transport is available."
	default:
		if fallback != "" {
			return fallback
		}
		return "Transfer interrupted."
	}
}

func newTransferUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func locateBLEHelper() (exePath string, projDir string) {
	exe, err := os.Executable()
	if err == nil {
		candidate := filepath.Join(filepath.Dir(exe), "DropZone.BleHelper.exe")
		if _, statErr := os.Stat(candidate); statErr == nil {
			exePath = candidate
		}
	}
	cwd, err := os.Getwd()
	if err == nil {
		p := filepath.Join(cwd, "desktop", "windows", "ble-helper")
		if _, statErr := os.Stat(filepath.Join(p, "DropZone.BleHelper.csproj")); statErr == nil {
			projDir = p
			compiled := filepath.Join(p, "bin", "Release", "net8.0-windows10.0.22621.0", "DropZone.BleHelper.exe")
			if _, statErr := os.Stat(compiled); statErr == nil && exePath == "" {
				exePath = compiled
			}
		}
	}
	return exePath, projDir
}
