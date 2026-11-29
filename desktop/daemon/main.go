package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"dropzone/core/protocol"
)

func main() {
	port := flag.Int("port", protocol.DefaultPort, "Preferred TCP listen port")
	stateDir := flag.String("state-dir", "", "Override state directory")
	noBLE := flag.Bool("no-ble", false, "Disable BLE discovery/advertising")
	flag.Parse()

	d, err := NewDaemon(Config{
		StateDir:   *stateDir,
		Port:       *port,
		DisableBLE: *noBLE,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "dropzone-daemon init failed: %v\n", err)
		os.Exit(1)
	}
	if err := d.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "dropzone-daemon start failed: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("DropZone Daemon %s running (device=%s port=%d ipc=%s)\n",
		DaemonVersion, d.id.Fingerprint, d.listenPort, d.cfg.IPCEndpoint)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	select {
	case <-sigCh:
		d.Shutdown()
	case <-d.rootCtx.Done():
	}
}
