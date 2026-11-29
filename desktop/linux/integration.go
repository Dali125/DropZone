//go:build linux

package linux

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func DefaultDownloadDir() string {
	if xdg := os.Getenv("XDG_DOWNLOAD_DIR"); xdg != "" {
		return filepath.Join(xdg, "DropZone")
	}
	out, err := exec.Command("xdg-user-dir", "DOWNLOAD").Output()
	if err == nil {
		dir := strings.TrimSpace(string(out))
		if dir != "" {
			return filepath.Join(dir, "DropZone")
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return filepath.Join(home, "Downloads", "DropZone")
}

func DefaultStateDir() (string, error) {
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, "dropzone"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "dropzone"), nil
}

func AutostartDesktopPath() string {
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		home, _ := os.UserHomeDir()
		cfg = filepath.Join(home, ".config")
	}
	return filepath.Join(cfg, "autostart", "dropzone-daemon.desktop")
}

func SetAutoStart(enabled bool, exePath string) error {
	p := AutostartDesktopPath()
	if !enabled {
		err := os.Remove(p)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if exePath == "" {
		var err error
		exePath, err = os.Executable()
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	content := fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=DropZone Daemon
Comment=Local peer-to-peer wireless sharing background service
Exec=%s
Terminal=false
X-GNOME-Autostart-enabled=true
`, exePath)
	return os.WriteFile(p, []byte(content), 0o644)
}

func IsAutoStartEnabled() bool {
	_, err := os.Stat(AutostartDesktopPath())
	return err == nil
}

// Notify emits an org.freedesktop.Notifications desktop notification over D-Bus via notify-send / gdbus.
func Notify(title, body string) {
	if _, err := exec.LookPath("notify-send"); err == nil {
		_ = exec.Command("notify-send", "-a", "DropZone", title, body).Start()
		return
	}
	if _, err := exec.LookPath("gdbus"); err == nil {
		_ = exec.Command("gdbus", "call", "--session",
			"--dest", "org.freedesktop.Notifications",
			"--object-path", "/org/freedesktop/Notifications",
			"--method", "org.freedesktop.Notifications.Notify",
			"DropZone", "0", "", title, body, "[]", "{}", "5000").Start()
	}
}
