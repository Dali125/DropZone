package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"dropzone/core/connection"
	"dropzone/core/discovery"
	"dropzone/core/identity"
	"dropzone/core/protocol"
	"dropzone/core/security"
)

func main() {
	nameFlag := flag.String("name", defaultDeviceName(), "Device display name")
	portFlag := flag.Int("port", protocol.DefaultPort, "Preferred TCP listen port")
	noBLE := flag.Bool("no-ble", false, "Disable BLE discovery/advertising")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	stateDir, err := defaultStateDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "state dir error: %v\n", err)
		os.Exit(1)
	}
	keyPath := filepath.Join(stateDir, "identity.key")
	id, err := identity.LoadOrCreatePlatform(keyPath, *nameFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "identity error: %v\n", err)
		os.Exit(1)
	}

	ln, actualPort, err := listenTCP(*portFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen error: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = ln.Close() }()

	localInfo := security.LocalDeviceInfo{
		DeviceName:   *nameFlag,
		DeviceType:   "desktop",
		OS:           runtime.GOOS,
		Capabilities: []string{"tcp_v1", "hello_v1", "tls_exporter_v1", "certsig_v1"},
	}

	fmt.Println("=== DropZone Phase 1 Discovery PoC ===")
	fmt.Printf("Device Name : %s (%s/%s)\n", localInfo.DeviceName, localInfo.OS, localInfo.DeviceType)
	fmt.Printf("Device ID   : %s\n", id.DeviceID)
	fmt.Printf("Fingerprint : %s\n", id.Fingerprint)
	fmt.Printf("BLE Tag     : %x\n", id.DeviceIDTag())
	fmt.Printf("Listening   : 0.0.0.0:%d\n", actualPort)
	fmt.Printf("LAN IPs     : %s\n", strings.Join(discovery.ActiveLANIPStrings(), ", "))
	fmt.Println("Commands    : list | connect <index|device_id> | quit")
	fmt.Println("======================================")

	registry := discovery.NewRegistry(id.DeviceID)
	registry.Subscribe(func(ev discovery.RegistryEvent) {
		fmt.Printf("[EVENT] %-17s | %-22s | os=%-7s | sources=%v | endpoints=%v | state=%s | id=%s\n",
			ev.Type, ev.Device.Name, ev.Device.OS, ev.Device.Sources, ev.Device.Endpoints, ev.Device.State, ev.Device.DeviceID)
	})

	// Inbound TLS 1.3 + HELLO responder loop
	replayCache := security.NewReplayCache()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
					return
				}
				continue
			}
			go func(c net.Conn) {
				defer func() { _ = c.Close() }()
				sess, err := security.HandshakeResponder(c, id, localInfo, replayCache, 5*time.Second)
				if err != nil {
					fmt.Printf("[AUTH-IN] failed from %s: %v\n", c.RemoteAddr(), err)
					return
				}
				fmt.Printf("[AUTH-IN] VERIFIED peer=%q (%s/%s) fp=%s ver=%d caps=%v\n",
					sess.PeerName, sess.PeerOS, sess.PeerType, sess.PeerFingerprint, sess.SelectedVersion, sess.Capabilities)
				_ = sess.Conn.Close()
			}(conn)
		}
	}()

	// mDNS responder & browser
	mdnsSvc := discovery.NewMDNSService(discovery.LocalAnnouncement{
		DeviceID:     id.DeviceID,
		ShortID:      id.ShortID(),
		Fingerprint:  id.Fingerprint,
		DeviceName:   localInfo.DeviceName,
		DeviceType:   localInfo.DeviceType,
		OS:           localInfo.OS,
		Capabilities: localInfo.Capabilities,
		Port:         actualPort,
		MinVersion:   protocol.ProtocolMinVersion,
		MaxVersion:   protocol.ProtocolMaxVersion,
	}, registry, func(msg string) {
		fmt.Printf("[LOG] %s\n", msg)
	})
	go func() {
		if err := mdnsSvc.Run(ctx); err != nil {
			fmt.Printf("[LOG] mdns stopped: %v\n", err)
		}
	}()

	// BLE service
	if !*noBLE {
		helperExe, helperProj := locateBLEHelper()
		bleSvc := discovery.NewBLEService(discovery.BLEConfig{
			HelperExePath: helperExe,
			HelperProjDir: helperProj,
			DeviceID:      id.DeviceID,
			DeviceName:    localInfo.DeviceName,
			Port:          actualPort,
			IPs:           discovery.ActiveLANIPStrings(),
			Payload: discovery.BLEPayload{
				ProtoVersion: protocol.ProtocolMaxVersion,
				Flags:        discovery.BLEFlagDiscoverable | discovery.BLEFlagTCPListening,
				DeviceType:   discovery.DeviceTypeDesktop,
				OS:           discovery.ParseOSType(runtime.GOOS),
				DeviceIDTag:  id.DeviceIDTag(),
			},
		}, registry, func(msg string) {
			fmt.Printf("[LOG] %s\n", msg)
		})
		go func() {
			if err := bleSvc.Run(ctx); err != nil {
				fmt.Printf("[LOG] ble stopped: %v\n", err)
			}
		}()
	}

	// Registry TTL sweeper
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				registry.Sweep()
			}
		}
	}()

	// Interactive terminal commands
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			parts := strings.Fields(line)
			switch parts[0] {
			case "list", "ls":
				peers := registry.List()
				if len(peers) == 0 {
					fmt.Println("No nearby devices discovered yet.")
					continue
				}
				for i, p := range peers {
					fmt.Printf("[%d] %-22s os=%-7s sources=%v endpoints=%v state=%s fp=%s id=%s\n",
						i, p.Name, p.OS, p.Sources, p.Endpoints, p.State, p.Fingerprint, p.DeviceID)
				}
			case "connect":
				if len(parts) < 2 {
					fmt.Println("Usage: connect <index|device_id>")
					continue
				}
				peers := registry.List()
				var target *discovery.DeviceRecord
				if idx, err := strconv.Atoi(parts[1]); err == nil && idx >= 0 && idx < len(peers) {
					target = &peers[idx]
				} else {
					for i := range peers {
						if peers[i].DeviceID == parts[1] {
							target = &peers[i]
							break
						}
					}
				}
				if target == nil {
					fmt.Printf("Peer %q not found in registry.\n", parts[1])
					continue
				}
				fmt.Printf("Connecting to %s (%v)...\n", target.Name, target.Endpoints)
				sess, err := connection.ConnectPeer(ctx, id, localInfo, *target)
				if err != nil {
					fmt.Printf("[AUTH-OUT] failed: %v\n", err)
					continue
				}
				fmt.Printf("[AUTH-OUT] VERIFIED peer=%q (%s/%s) fp=%s ver=%d caps=%v\n",
					sess.PeerName, sess.PeerOS, sess.PeerType, sess.PeerFingerprint, sess.SelectedVersion, sess.Capabilities)
				_ = sess.Conn.Close()
			case "quit", "exit":
				stop()
				return
			default:
				fmt.Println("Commands: list | connect <index|device_id> | quit")
			}
		}
	}()

	<-ctx.Done()
	fmt.Println("Shutting down DropZone PoC...")
	time.Sleep(250 * time.Millisecond)
}

func listenTCP(preferred int) (net.Listener, int, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", preferred))
	if err != nil {
		ln, err = net.Listen("tcp", ":0")
		if err != nil {
			return nil, 0, err
		}
	}
	tcpAddr := ln.Addr().(*net.TCPAddr)
	return ln, tcpAddr.Port, nil
}

func defaultDeviceName() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "DropZone-Desktop"
	}
	return h
}

func defaultStateDir() (string, error) {
	if runtime.GOOS == "windows" {
		base, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(base, "DropZone"), nil
	}
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, "dropzone"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "dropzone"), nil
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
