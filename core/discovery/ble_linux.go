//go:build linux

package discovery

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"

	"dropzone/core/protocol"
)

const (
	bluezDest         = "org.bluez"
	bluezAdapterPath  = dbus.ObjectPath("/org/bluez/hci0")
	advObjectPath     = dbus.ObjectPath("/com/dropzone/ble/advertisement0")
	bluezLEAdvIface   = "org.bluez.LEAdvertisement1"
	bluezLEAdvMgr     = "org.bluez.LEAdvertisingManager1"
	bluezAdapterIface = "org.bluez.Adapter1"
	bluezDeviceIface  = "org.bluez.Device1"
	dbusObjMgrIface   = "org.freedesktop.DBus.ObjectManager"
	dbusPropsIface    = "org.freedesktop.DBus.Properties"
)

type LinuxBLEService struct {
	cfg      BLEConfig
	registry *Registry
	onLog    func(string)
}

func NewBLEService(cfg BLEConfig, registry *Registry, onLog func(string)) *LinuxBLEService {
	return &LinuxBLEService{
		cfg:      cfg,
		registry: registry,
		onLog:    onLog,
	}
}

type bluezAdvertisement struct {
	onRelease func()
}

func (a *bluezAdvertisement) Release() *dbus.Error {
	if a.onRelease != nil {
		a.onRelease()
	}
	return nil
}

func (b *LinuxBLEService) Run(ctx context.Context) error {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		err := b.runOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			b.logf("ble(bluez): %v; retrying in %s", err, backoff)
		}
		t := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

func (b *LinuxBLEService) runOnce(ctx context.Context) error {
	conn, err := dbus.SystemBus()
	if err != nil {
		return fmt.Errorf("connect system dbus: %w", err)
	}
	defer func() { _ = conn.Close() }()

	adapterObj := conn.Object(bluezDest, bluezAdapterPath)
	var powered dbus.Variant
	if err := adapterObj.Call(dbusPropsIface+".Get", 0, bluezAdapterIface, "Powered").Store(&powered); err != nil {
		return fmt.Errorf("bluez hci0 unavailable: %w", err)
	}

	// Export org.bluez.LEAdvertisement1 with canonical 128-bit UUID + 6B DropZone ManufacturerData.
	payloadRaw := b.cfg.Payload.Encode()
	adv := &bluezAdvertisement{onRelease: func() { b.logf("ble(bluez): advertisement released") }}
	if err := conn.Export(adv, advObjectPath, bluezLEAdvIface); err != nil {
		return err
	}
	defer func() { _ = conn.Export(nil, advObjectPath, bluezLEAdvIface) }()

	propsSpec := prop.Map{
		bluezLEAdvIface: {
			"Type":         {Value: "peripheral", Writable: false, Emit: prop.EmitTrue},
			"ServiceUUIDs": {Value: []string{protocol.BLEServiceUUID}, Writable: false, Emit: prop.EmitTrue},
			"ManufacturerData": {
				Value: map[uint16]dbus.Variant{
					BLECompanyIDDev: dbus.MakeVariant(payloadRaw[:]),
				},
				Writable: false,
				Emit:     prop.EmitTrue,
			},
		},
	}
	if _, err := prop.Export(conn, advObjectPath, propsSpec); err != nil {
		return err
	}

	if err := adapterObj.Call(bluezLEAdvMgr+".RegisterAdvertisement", 0, advObjectPath, map[string]dbus.Variant{}).Store(); err != nil {
		b.logf("ble(bluez): RegisterAdvertisement warning: %v", err)
	} else {
		b.logf("ble(bluez): advertising active on hci0")
		defer func() {
			_ = adapterObj.Call(bluezLEAdvMgr+".UnregisterAdvertisement", 0, advObjectPath).Store()
		}()
	}

	// Configure LE scan filter for DropZone UUID and start discovery.
	filter := map[string]dbus.Variant{
		"Transport":     dbus.MakeVariant("le"),
		"DuplicateData": dbus.MakeVariant(true),
	}
	_ = adapterObj.Call(bluezAdapterIface+".SetDiscoveryFilter", 0, filter).Store()
	if err := adapterObj.Call(bluezAdapterIface+".StartDiscovery", 0).Store(); err != nil {
		return fmt.Errorf("StartDiscovery: %w", err)
	}
	defer func() { _ = adapterObj.Call(bluezAdapterIface+".StopDiscovery", 0).Store() }()
	b.logf("ble(bluez): LE scanning active on hci0")

	if err := conn.AddMatchSignal(
		dbus.WithMatchInterface(dbusObjMgrIface),
		dbus.WithMatchMember("InterfacesAdded"),
	); err != nil {
		return err
	}
	if err := conn.AddMatchSignal(
		dbus.WithMatchInterface(dbusPropsIface),
		dbus.WithMatchMember("PropertiesChanged"),
		dbus.WithMatchArg(0, bluezDeviceIface),
	); err != nil {
		return err
	}

	sigCh := make(chan *dbus.Signal, 64)
	conn.Signal(sigCh)
	defer conn.RemoveSignal(sigCh)

	for {
		select {
		case <-ctx.Done():
			return nil
		case sig, ok := <-sigCh:
			if !ok {
				return fmt.Errorf("dbus signal channel closed")
			}
			b.handleSignal(sig)
		}
	}
}

func (b *LinuxBLEService) handleSignal(sig *dbus.Signal) {
	switch sig.Name {
	case dbusObjMgrIface + ".InterfacesAdded":
		if len(sig.Body) < 2 {
			return
		}
		path, ok1 := sig.Body[0].(dbus.ObjectPath)
		ifaces, ok2 := sig.Body[1].(map[string]map[string]dbus.Variant)
		if !ok1 || !ok2 {
			return
		}
		if devProps, ok := ifaces[bluezDeviceIface]; ok {
			b.ingestDeviceProps(string(path), devProps)
		}
	case dbusPropsIface + ".PropertiesChanged":
		if len(sig.Body) < 2 {
			return
		}
		ifaceName, ok1 := sig.Body[0].(string)
		changed, ok2 := sig.Body[1].(map[string]dbus.Variant)
		if !ok1 || !ok2 || ifaceName != bluezDeviceIface {
			return
		}
		b.ingestDeviceProps(string(sig.Path), changed)
	}
}

func (b *LinuxBLEService) ingestDeviceProps(objPath string, props map[string]dbus.Variant) {
	mfgVar, ok := props["ManufacturerData"]
	if !ok {
		return
	}
	mfgMap, ok := mfgVar.Value().(map[uint16]dbus.Variant)
	if !ok {
		return
	}
	valVar, ok := mfgMap[BLECompanyIDDev]
	if !ok {
		return
	}
	raw, ok := valVar.Value().([]byte)
	if !ok {
		return
	}
	parsed, err := DecodeBLEPayload(raw)
	if err != nil {
		return
	}
	rssi := -60
	if rv, ok := props["RSSI"]; ok {
		if r16, ok := rv.Value().(int16); ok {
			rssi = int(r16)
		}
	}
	addr := strings.TrimPrefix(objPath, "/org/bluez/hci0/dev_")
	addr = strings.ReplaceAll(addr, "_", ":")

	b.registry.UpsertBLE(BLESighting{
		BLEAddress: addr,
		RSSI:       rssi,
		Payload:    parsed,
	})
}

func (b *LinuxBLEService) logf(format string, args ...any) {
	if b.onLog != nil {
		b.onLog(fmt.Sprintf(format, args...))
	}
}
