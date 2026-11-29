package ipc

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestAuthenticatedIPCRoundTripAndBroadcast(t *testing.T) {
	var endpoint string
	if runtime.GOOS == "windows" {
		endpoint = fmt.Sprintf(`\\.\pipe\DropZone.Test.%d`, time.Now().UnixNano())
	} else {
		endpoint = filepath.Join(t.TempDir(), "test.sock")
	}

	tokPath := filepath.Join(t.TempDir(), "ipc.token")
	token, err := GenerateAndWriteToken(tokPath)
	if err != nil {
		t.Fatal(err)
	}

	ln, err := Listen(endpoint)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	srv := NewServer(ln, token, func(clientName string) (any, *RPCError) {
		return map[string]any{"daemon_version": "1.0.0", "client": clientName}, nil
	})
	srv.Handle("ping", func(_ *ClientConn, _ json.RawMessage) (any, *RPCError) {
		return map[string]string{"pong": "ok"}, nil
	})
	go func() { _ = srv.Serve() }()
	defer func() { _ = srv.Close() }()

	// 1. Calling method before auth.hello must fail with ERR_UNAUTHORIZED
	unauthConn, err := Dial(endpoint)
	if err != nil {
		t.Fatalf("Dial unauth: %v", err)
	}
	if err := WriteMessage(unauthConn, Request{JSONRPC: "2.0", ID: "1", Method: "ping"}); err != nil {
		t.Fatal(err)
	}
	rawResp, err := ReadMessage(unauthConn)
	if err != nil {
		t.Fatal(err)
	}
	var resp Response
	if err := json.Unmarshal(rawResp, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error == nil || resp.Error.Code != "ERR_UNAUTHORIZED" {
		t.Fatalf("expected ERR_UNAUTHORIZED, got %+v", resp)
	}
	_ = unauthConn.Close()

	// 2. Wrong token must fail
	badConn, err := Dial(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	_ = WriteMessage(badConn, Request{
		JSONRPC: "2.0", ID: "2", Method: "auth.hello",
		Params: json.RawMessage(`{"token":"wrong","client_name":"test","ipc_version":1}`),
	})
	rawBad, err := ReadMessage(badConn)
	if err != nil {
		t.Fatal(err)
	}
	var badResp Response
	_ = json.Unmarshal(rawBad, &badResp)
	if badResp.Error == nil || badResp.Error.Code != "ERR_UNAUTHORIZED" {
		t.Fatalf("expected ERR_UNAUTHORIZED for wrong token, got %+v", badResp)
	}
	_ = badConn.Close()

	// 3. Valid token succeeds, handles RPC, and receives broadcast notifications
	conn, err := Dial(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	paramsBytes, _ := json.Marshal(map[string]any{"token": token, "client_name": "winui", "ipc_version": 1})
	if err := WriteMessage(conn, Request{JSONRPC: "2.0", ID: "3", Method: "auth.hello", Params: paramsBytes}); err != nil {
		t.Fatal(err)
	}
	rawHello, err := ReadMessage(conn)
	if err != nil {
		t.Fatal(err)
	}
	var helloResp Response
	_ = json.Unmarshal(rawHello, &helloResp)
	if helloResp.Error != nil {
		t.Fatalf("unexpected auth.hello error: %+v", helloResp.Error)
	}

	if err := WriteMessage(conn, Request{JSONRPC: "2.0", ID: "4", Method: "ping"}); err != nil {
		t.Fatal(err)
	}
	rawPing, err := ReadMessage(conn)
	if err != nil {
		t.Fatal(err)
	}
	var pingResp Response
	_ = json.Unmarshal(rawPing, &pingResp)
	if pingResp.Error != nil {
		t.Fatalf("unexpected ping error: %+v", pingResp.Error)
	}

	srv.Broadcast("device.discovered", map[string]string{"name": "Pixel 7 Pro"})
	rawNote, err := ReadMessage(conn)
	if err != nil {
		t.Fatal(err)
	}
	var note Notification
	_ = json.Unmarshal(rawNote, &note)
	if note.Method != "device.discovered" {
		t.Fatalf("expected device.discovered notification, got %+v", note)
	}
}
