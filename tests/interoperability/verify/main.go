package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"dropzone/desktop/ipc"
)

func main() {
	ep, tokPath, err := ipc.DefaultEndpoint()
	if err != nil {
		panic(err)
	}
	tokBytes, err := os.ReadFile(tokPath)
	if err != nil {
		panic(err)
	}
	rw, err := ipc.Dial(ep)
	if err != nil {
		panic(err)
	}
	defer func() { _ = rw.Close() }()

	resps := make(chan ipc.Response, 16)
	notes := make(chan ipc.Notification, 64)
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
				var r ipc.Response
				_ = json.Unmarshal(raw, &r)
				resps <- r
			} else if probe.Method != "" {
				var n ipc.Notification
				_ = json.Unmarshal(raw, &n)
				notes <- n
			}
		}
	}()

	reqID := 0
	call := func(method string, params any) ipc.Response {
		reqID++
		pBytes, _ := json.Marshal(params)
		if err := ipc.WriteMessage(rw, ipc.Request{
			JSONRPC: "2.0",
			ID:      fmt.Sprintf("v-%d", reqID),
			Method:  method,
			Params:  pBytes,
		}); err != nil {
			panic(err)
		}
		select {
		case r := <-resps:
			return r
		case <-time.After(10 * time.Second):
			panic("IPC timeout on " + method)
		}
	}

	hello := call("auth.hello", map[string]any{
		"token":       string(tokBytes),
		"client_name": "interop-verify",
		"ipc_version": 1,
	})
	if hello.Error != nil {
		panic(hello.Error.Message)
	}

	// Wait up to 15s for Pixel 7 Pro to become AVAILABLE over mDNS/BLE
	var targetID string
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		r := call("devices.list", map[string]any{})
		raw, _ := json.Marshal(r.Result)
		var devs []struct {
			DeviceID  string   `json:"device_id"`
			Name      string   `json:"name"`
			OS        string   `json:"os"`
			Sources   []string `json:"sources"`
			Endpoints []any    `json:"endpoints"`
		}
		_ = json.Unmarshal(raw, &devs)
		for _, d := range devs {
			if d.OS == "android" && len(d.Endpoints) > 0 {
				targetID = d.DeviceID
				fmt.Printf("FOUND_ANDROID name=%q sources=%v id=%s\n", d.Name, d.Sources, d.DeviceID)
				break
			}
		}
		if targetID != "" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if targetID == "" {
		fmt.Println("NO_ANDROID_PEER_FOUND")
		os.Exit(2)
	}

	// Build a temporary multi-file folder to transfer
	tmpDir, err := os.MkdirTemp("", "dropzone-interop-*")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	sendFolder := filepath.Join(tmpDir, "DropZoneVerify")
	if err := os.MkdirAll(sendFolder, 0o755); err != nil {
		panic(err)
	}
	txtData := []byte("DropZone physical Android <-> Windows verification payload\n")
	binData := bytes.Repeat([]byte("DZ2026-VERIFY-"), 80000) // ~1.12 MB
	txtSum := sha256.Sum256(txtData)
	binSum := sha256.Sum256(binData)

	_ = os.WriteFile(filepath.Join(sendFolder, "hello.txt"), txtData, 0o644)
	_ = os.WriteFile(filepath.Join(sendFolder, "payload.bin"), binData, 0o644)
	fmt.Printf("EXPECTED_SHA256_HELLO=%s\n", hex.EncodeToString(txtSum[:]))
	fmt.Printf("EXPECTED_SHA256_PAYLOAD=%s\n", hex.EncodeToString(binSum[:]))

	sendResp := call("transfer.send", map[string]any{
		"target_device_id": targetID,
		"paths":            []string{sendFolder},
	})
	if sendResp.Error != nil {
		fmt.Printf("SEND_ERROR=%s\n", sendResp.Error.Message)
		os.Exit(1)
	}
	resMap := sendResp.Result.(map[string]any)
	tid := resMap["transfer_id"].(string)
	fmt.Printf("TRANSFER_STARTED id=%s\n", tid)

	doneDeadline := time.After(45 * time.Second)
	for {
		select {
		case n := <-notes:
			if n.Method == "transfer.state_changed" {
				raw, _ := json.Marshal(n.Params)
				var st struct {
					TransferID string `json:"transfer_id"`
					State      string `json:"state"`
					ErrorCode  string `json:"error_code"`
					UserMsg    string `json:"user_message"`
					Transfer   struct {
						ErrorMessage string `json:"error_message"`
					} `json:"transfer"`
				}
				_ = json.Unmarshal(raw, &st)
				if st.TransferID == tid {
					fmt.Printf("TRANSFER_STATE=%s code=%s msg=%s detail=%s\n", st.State, st.ErrorCode, st.UserMsg, st.Transfer.ErrorMessage)
					if st.State == "completed" {
						return
					}
					if st.State == "failed" || st.State == "declined" || st.State == "cancelled" {
						os.Exit(1)
					}
				}
			}
		case <-doneDeadline:
			fmt.Println("TRANSFER_TIMEOUT")
			os.Exit(1)
		}
	}
}
