//go:build windows

package windows

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	firewallRuleName = "DropZone Local Sharing Daemon"
	runRegPath       = `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`
	runRegValueName  = "DropZoneDaemon"
)

func DefaultDownloadDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return `.`
	}
	return filepath.Join(home, "Downloads", "DropZone")
}

func DefaultStateDir() (string, error) {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cacheDir, "DropZone"), nil
}

type FirewallStatus struct {
	RuleConfigured bool   `json:"rule_configured"`
	NetworkProfile string `json:"network_profile"`
	Guidance       string `json:"guidance"`
}

func CheckFirewallStatus() FirewallStatus {
	st := FirewallStatus{NetworkProfile: "Unknown"}

	out, err := exec.Command("netsh", "advfirewall", "firewall", "show", "rule", "name="+firewallRuleName).CombinedOutput()
	if err == nil && strings.Contains(string(out), firewallRuleName) {
		st.RuleConfigured = true
	}

	psOut, err := exec.Command("powershell", "-NoProfile", "-Command",
		"(Get-NetConnectionProfile | Select-Object -First 1).NetworkCategory").CombinedOutput()
	if err == nil {
		prof := strings.TrimSpace(string(psOut))
		if prof != "" {
			st.NetworkProfile = prof
		}
	}

	switch {
	case !st.RuleConfigured:
		st.Guidance = "Inbound Windows Defender Firewall rule is not configured yet. Click 'Allow in Firewall' to accept incoming local transfers."
	case strings.EqualFold(st.NetworkProfile, "Public"):
		st.Guidance = "Current Wi-Fi network is set to Public. Switch it to Private in Windows Settings for automatic local discovery and inbound transfers."
	default:
		st.Guidance = "Windows Firewall is configured for Private local sharing."
	}
	return st
}

// PromptAddFirewallRule requests UAC elevation via PowerShell Start-Process -Verb RunAs to register an inbound Private/Domain rule.
func PromptAddFirewallRule(daemonExePath string) error {
	if daemonExePath == "" {
		var err error
		daemonExePath, err = os.Executable()
		if err != nil {
			return err
		}
	}
	argList := fmt.Sprintf(`advfirewall firewall add rule name="%s" dir=in action=allow program="%s" enable=yes profile=private,domain`,
		firewallRuleName, daemonExePath)
	cmd := exec.Command("powershell", "-NoProfile", "-Command",
		fmt.Sprintf(`Start-Process -FilePath netsh -ArgumentList '%s' -Verb RunAs -Wait`, strings.ReplaceAll(argList, "'", "''")))
	return cmd.Run()
}

func SetAutoStart(enabled bool, exePath string) error {
	if enabled {
		if exePath == "" {
			var err error
			exePath, err = os.Executable()
			if err != nil {
				return err
			}
		}
		return exec.Command("reg", "add", runRegPath, "/v", runRegValueName, "/t", "REG_SZ", "/d", fmt.Sprintf(`"%s"`, exePath), "/f").Run()
	}
	_ = exec.Command("reg", "delete", runRegPath, "/v", runRegValueName, "/f").Run()
	return nil
}

func IsAutoStartEnabled() bool {
	out, err := exec.Command("reg", "query", runRegPath, "/v", runRegValueName).CombinedOutput()
	return err == nil && strings.Contains(string(out), runRegValueName)
}
