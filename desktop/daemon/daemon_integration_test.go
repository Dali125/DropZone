package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"dropzone/core/discovery"
	"dropzone/desktop/ipc"
)

type testIPCClient struct {
	conn   net.Conn
	rw     interface{ Read([]byte) (int, error); Write([]byte) (int, error); Close() error }
	nextID int
	notes  chan ipc.Notification
	resps  chan ipc.Response
}

func connectTestIPC(t *testing.T, endpoint, tokenPath string) *testIPCClient {
	t.Helper()
	tokBytes, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	rw, err := ipc.Dial(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	c := &testIPCClient{
		rw:    rw,
		notes: make(chan ipc.Notification, 64),
		resps: make(chan ipc.Response, 16),
	}
	go func() {
		for {
			raw, err := ipc.ReadMessage(rw)
			if err != nil {
				return
			}
			var probe struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			_ = json.Unmarshal(raw, &probe)
			if probe.ID != "" {
				var resp ipc.Response
				_ = json.Unmarshal(raw, &resp)
				c.resps <- resp
			} else if probe.Method != "" {
				var note ipc.Notification
				_ = json.Unmarshal(raw, &note)
				c.notes <- note
			}
		}
	}()

	res := c.call(t, "auth.hello", map[string]any{
		"token":       string(tokBytes),
		"client_name": "integration-test",
		"ipc_version": 1,
	})
	if res.Error != nil {
		t.Fatalf("auth.hello failed: %+v", res.Error)
	}
	return c
}

func (c *testIPCClient) call(t *testing.T, method string, params any) ipc.Response {
	t.Helper()
	c.nextID++
	id := fmt.Sprintf("req-%d", c.nextID)
	rawParams, _ := json.Marshal(params)
	if err := ipc.WriteMessage(c.rw, ipc.Request{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  rawParams,
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case resp := <-c.resps:
		return resp
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout waiting for IPC response to %s", method)
		return ipc.Response{}
	}
}

func TestTwoDaemonEndToEndIPCTransferAndApproval(t *testing.T) {
	base := t.TempDir()
	srcDir := filepath.Join(base, "src")
	dstDir := filepath.Join(base, "dst")
	_ = os.MkdirAll(srcDir, 0o755)
	_ = os.MkdirAll(dstDir, 0o755)

	payload := bytes.Repeat([]byte("DropZone-Integration-Payload-"), 10000)
	srcFile := filepath.Join(srcDir, "report.pdf")
	if err := os.WriteFile(srcFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	ep := func(name string) string {
		if runtime.GOOS == "windows" {
			return fmt.Sprintf(`\\.\pipe\DropZone.Int.%s.%d`, name, time.Now().UnixNano())
		}
		return filepath.Join(base, name+".sock")
	}

	dA, err := NewDaemon(Config{
		StateDir:    filepath.Join(base, "stateA"),
		IPCEndpoint: ep("A"),
		TokenPath:   filepath.Join(base, "stateA", "ipc.token"),
		Port:        0,
		DisableBLE:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := dA.Start(); err != nil {
		t.Fatal(err)
	}
	defer dA.Shutdown()

	dB, err := NewDaemon(Config{
		StateDir:    filepath.Join(base, "stateB"),
		IPCEndpoint: ep("B"),
		TokenPath:   filepath.Join(base, "stateB", "ipc.token"),
		Port:        0,
		DisableBLE:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := dB.Start(); err != nil {
		t.Fatal(err)
	}
	defer dB.Shutdown()

	cA := connectTestIPC(t, dA.cfg.IPCEndpoint, dA.cfg.TokenPath)
	defer func() { _ = cA.rw.Close() }()
	cB := connectTestIPC(t, dB.cfg.IPCEndpoint, dB.cfg.TokenPath)
	defer func() { _ = cB.rw.Close() }()

	// Point B's download dir to dstDir
	upd := cB.call(t, "settings.update", map[string]any{"download_dir": dstDir})
	if upd.Error != nil {
		t.Fatalf("settings.update failed: %+v", upd.Error)
	}

	lanIPs := discovery.ActiveLANIPStrings()
	targetIP := "127.0.0.1"
	if len(lanIPs) > 0 {
		targetIP = lanIPs[0]
	}
	dA.registry.UpsertMDNS(discovery.MDNSSighting{
		DeviceID:     dB.id.DeviceID,
		Name:         dB.settings.Get().DeviceName,
		DeviceType:   "desktop",
		OS:           runtime.GOOS,
		Fingerprint:  dB.id.Fingerprint,
		MinVersion:   1,
		MaxVersion:   1,
		Capabilities: dB.localInfo().Capabilities,
		Port:         dB.listenPort,
		IPs:          []net.IP{net.ParseIP(targetIP)},
	})

	sendResp := cA.call(t, "transfer.send", map[string]any{
		"target_device_id": dB.id.DeviceID,
		"paths":            []string{srcFile},
	})
	if sendResp.Error != nil {
		t.Fatalf("transfer.send failed: %+v", sendResp.Error)
	}
	sendResult := sendResp.Result.(map[string]any)
	tid := sendResult["transfer_id"].(string)

	// B must receive transfer.incoming requiring approval
	var incomingID string
	deadline := time.After(8 * time.Second)
waitIncoming:
	for {
		select {
		case note := <-cB.notes:
			if note.Method == "transfer.incoming" {
				m := note.Params.(map[string]any)
				incomingID = m["transfer_id"].(string)
				if m["requires_approval"] != true {
					t.Fatal("unknown sender must require explicit approval")
				}
				break waitIncoming
			}
		case <-deadline:
			t.Fatal("timeout waiting for transfer.incoming notification")
		}
	}
	if incomingID != tid {
		t.Fatalf("transfer id mismatch: %s vs %s", incomingID, tid)
	}

	// Accept via IPC
	accResp := cB.call(t, "transfer.accept", map[string]any{"transfer_id": tid})
	if accResp.Error != nil {
		t.Fatalf("transfer.accept failed: %+v", accResp.Error)
	}

	// Wait for completed state on B
	deadlineDone := time.After(10 * time.Second)
waitDone:
	for {
		select {
		case note := <-cB.notes:
			if note.Method == "transfer.state_changed" {
				m := note.Params.(map[string]any)
				if m["transfer_id"] == tid && m["state"] == "completed" {
					break waitDone
				}
			}
		case <-deadlineDone:
			t.Fatal("timeout waiting for transfer completion")
		}
	}

	got, err := os.ReadFile(filepath.Join(dstDir, "report.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("end-to-end daemon received file mismatch")
	}
}
