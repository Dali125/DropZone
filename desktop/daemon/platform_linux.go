//go:build linux

package main

import (
	linplat "dropzone/desktop/linux"
)

func platformDefaultDownloadDir() string {
	return linplat.DefaultDownloadDir()
}

func platformDefaultStateDir() (string, error) {
	return linplat.DefaultStateDir()
}

func platformSetAutoStart(enabled bool) error {
	return linplat.SetAutoStart(enabled, "")
}

func platformIsAutoStartEnabled() bool {
	return linplat.IsAutoStartEnabled()
}

func platformFirewallStatus() any {
	return map[string]any{
		"rule_configured": true,
		"network_profile": "Linux",
		"guidance":        "Linux local firewall rules (ufw/firewalld) should allow TCP port 53319 and UDP port 5353 (mDNS) on trusted LANs.",
	}
}

func platformAllowFirewall() error {
	return nil
}

func platformNotify(title, body string) {
	linplat.Notify(title, body)
}
