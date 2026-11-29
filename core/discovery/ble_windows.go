//go:build windows

package discovery

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type WindowsBLEService struct {
	cfg      BLEConfig
	registry *Registry
	onLog    func(string)
}

func NewBLEService(cfg BLEConfig, registry *Registry, onLog func(string)) *WindowsBLEService {
	return &WindowsBLEService{
		cfg:      cfg,
		registry: registry,
		onLog:    onLog,
	}
}

type helperEvent struct {
	Type       string `json:"type"`
	Subsystem  string `json:"subsystem"`
	State      string `json:"state"`
	Error      string `json:"error"`
	Message    string `json:"message"`
	Addr       string `json:"addr"`
	RSSI       int    `json:"rssi"`
	PayloadHex string `json:"payload_hex"`
}

func (b *WindowsBLEService) Run(ctx context.Context) error {
	payloadRaw := b.cfg.Payload.Encode()
	payloadHex := hex.EncodeToString(payloadRaw[:])

	args := []string{
		"--payload", payloadHex,
		"--id", b.cfg.DeviceID,
		"--name", b.cfg.DeviceName,
		"--port", fmt.Sprintf("%d", b.cfg.Port),
		"--ips", strings.Join(b.cfg.IPs, ","),
	}

	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}

		err := b.runOnce(ctx, args)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			b.logf("ble: helper exited (%v); retrying in %s", err, backoff)
		}

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

func (b *WindowsBLEService) runOnce(ctx context.Context, helperArgs []string) error {
	var cmd *exec.Cmd
	if b.cfg.HelperExePath != "" {
		if _, err := os.Stat(b.cfg.HelperExePath); err == nil {
			cmd = exec.CommandContext(ctx, b.cfg.HelperExePath, helperArgs...)
		}
	}
	if cmd == nil && b.cfg.HelperProjDir != "" {
		csproj := filepath.Join(b.cfg.HelperProjDir, "DropZone.BleHelper.csproj")
		if _, err := os.Stat(csproj); err == nil {
			fullArgs := append([]string{"run", "--project", csproj, "--"}, helperArgs...)
			cmd = exec.CommandContext(ctx, "dotnet", fullArgs...)
		}
	}
	if cmd == nil {
		return fmt.Errorf("no BLE helper binary or project found (checked %q, %q)", b.cfg.HelperExePath, b.cfg.HelperProjDir)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer func() { _ = stdin.Close() }()

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}

	if err := cmd.Start(); err != nil {
		return err
	}

	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			b.logf("ble-helper stderr: %s", sc.Text())
		}
	}()

	sc := bufio.NewScanner(stdout)
	for sc.Scan() {
		var ev helperEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			continue
		}
		switch ev.Type {
		case "sighting":
			raw, err := hex.DecodeString(ev.PayloadHex)
			if err != nil {
				continue
			}
			parsed, err := DecodeBLEPayload(raw)
			if err != nil {
				continue
			}
			b.registry.UpsertBLE(BLESighting{
				BLEAddress: ev.Addr,
				RSSI:       ev.RSSI,
				Payload:    parsed,
			})
		case "status":
			b.logf("ble: [%s] state=%s err=%s", ev.Subsystem, ev.State, ev.Error)
		case "error":
			b.logf("ble: error=%s", ev.Message)
		}
	}

	return cmd.Wait()
}

func (b *WindowsBLEService) logf(format string, args ...any) {
	if b.onLog != nil {
		b.onLog(fmt.Sprintf(format, args...))
	}
}
