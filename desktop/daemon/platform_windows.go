//go:build windows

package main

import (
	"os/exec"
	"strings"

	winplat "dropzone/desktop/windows"
)

func platformDefaultDownloadDir() string {
	return winplat.DefaultDownloadDir()
}

func platformDefaultStateDir() (string, error) {
	return winplat.DefaultStateDir()
}

func platformSetAutoStart(enabled bool) error {
	return winplat.SetAutoStart(enabled, "")
}

func platformIsAutoStartEnabled() bool {
	return winplat.IsAutoStartEnabled()
}

func platformFirewallStatus() any {
	return winplat.CheckFirewallStatus()
}

func platformAllowFirewall() error {
	return winplat.PromptAddFirewallRule("")
}

func platformNotify(title, body string) {
	// Best-effort Windows Toast notification via PowerShell WinRT; never blocks daemon loop.
	script := `[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] | Out-Null; ` +
		`$t = [Windows.UI.Notifications.ToastNotificationManager]::GetTemplateContent([Windows.UI.Notifications.ToastTemplateType]::ToastText02); ` +
		`$n = $t.GetElementsByTagName('text'); $n[0].AppendChild($t.CreateTextNode('` + escapePS(title) + `')) | Out-Null; ` +
		`$n[1].AppendChild($t.CreateTextNode('` + escapePS(body) + `')) | Out-Null; ` +
		`[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('DropZone').Show([Windows.UI.Notifications.ToastNotification]::new($t))`
	_ = exec.Command("powershell", "-NoProfile", "-WindowStyle", "Hidden", "-Command", script).Start()
}

func escapePS(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}
