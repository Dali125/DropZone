package discovery

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	BLECompanyIDDev uint16 = 0xFFFF

	BLEFlagDiscoverable uint8 = 1 << 0
	BLEFlagTCPListening uint8 = 1 << 1
	BLEFlagWiFiDirect   uint8 = 1 << 2
	BLEFlagHotspot      uint8 = 1 << 3
)

type DeviceType uint8

const (
	DeviceTypeUnknown DeviceType = 0
	DeviceTypePhone   DeviceType = 1
	DeviceTypeTablet  DeviceType = 2
	DeviceTypeLaptop  DeviceType = 3
	DeviceTypeDesktop DeviceType = 4
)

func (d DeviceType) String() string {
	switch d {
	case DeviceTypePhone:
		return "phone"
	case DeviceTypeTablet:
		return "tablet"
	case DeviceTypeLaptop:
		return "laptop"
	case DeviceTypeDesktop:
		return "desktop"
	default:
		return "unknown"
	}
}

func ParseDeviceType(s string) DeviceType {
	switch s {
	case "phone":
		return DeviceTypePhone
	case "tablet":
		return DeviceTypeTablet
	case "laptop":
		return DeviceTypeLaptop
	case "desktop":
		return DeviceTypeDesktop
	default:
		return DeviceTypeUnknown
	}
}

type OSType uint8

const (
	OSTypeUnknown OSType = 0
	OSTypeAndroid OSType = 1
	OSTypeWindows OSType = 2
	OSTypeLinux   OSType = 3
	OSTypeMacOS   OSType = 4
)

func (o OSType) String() string {
	switch o {
	case OSTypeAndroid:
		return "android"
	case OSTypeWindows:
		return "windows"
	case OSTypeLinux:
		return "linux"
	case OSTypeMacOS:
		return "macos"
	default:
		return "unknown"
	}
}

func ParseOSType(s string) OSType {
	switch s {
	case "android":
		return OSTypeAndroid
	case "windows":
		return OSTypeWindows
	case "linux":
		return OSTypeLinux
	case "macos":
		return OSTypeMacOS
	default:
		return OSTypeUnknown
	}
}

type BLEConfig struct {
	HelperExePath string
	HelperProjDir string
	DeviceID      string
	DeviceName    string
	Port          int
	IPs           []string
	Payload       BLEPayload
}

// BLEPayload is the exact 6-byte manufacturer-specific payload inside the 31-byte legacy ADV_IND frame.
type BLEPayload struct {
	ProtoVersion uint8
	Flags        uint8
	DeviceType   DeviceType
	OS           OSType
	DeviceIDTag  [4]byte
}

// Encode serializes the 6-byte DropZone BLE payload.
func (p BLEPayload) Encode() [6]byte {
	var out [6]byte
	out[0] = ((p.ProtoVersion & 0x0F) << 4) | (p.Flags & 0x0F)
	out[1] = ((uint8(p.DeviceType) & 0x0F) << 4) | (uint8(p.OS) & 0x0F)
	copy(out[2:6], p.DeviceIDTag[:])
	return out
}

// DecodeBLEPayload parses a 6-byte DropZone BLE payload.
func DecodeBLEPayload(b []byte) (BLEPayload, error) {
	if len(b) < 6 {
		return BLEPayload{}, fmt.Errorf("ble payload too short: %d", len(b))
	}
	var tag [4]byte
	copy(tag[:], b[2:6])
	ver := (b[0] >> 4) & 0x0F
	if ver == 0 {
		return BLEPayload{}, errors.New("ble payload invalid proto version 0")
	}
	return BLEPayload{
		ProtoVersion: ver,
		Flags:        b[0] & 0x0F,
		DeviceType:   DeviceType((b[1] >> 4) & 0x0F),
		OS:           OSType(b[1] & 0x0F),
		DeviceIDTag:  tag,
	}, nil
}

// DecodeManufacturerData parses 8 bytes ([2B CompanyID LE][6B payload]) or raw 6-byte payload.
func DecodeManufacturerData(companyID uint16, payload []byte) (BLEPayload, error) {
	if companyID != BLECompanyIDDev {
		return BLEPayload{}, fmt.Errorf("unexpected BLE company id 0x%04x", companyID)
	}
	return DecodeBLEPayload(payload)
}

// EncodeManufacturerBytes returns the 8-byte [2B CompanyID LE][6B payload] slice for raw AD builders.
func (p BLEPayload) EncodeManufacturerBytes() [8]byte {
	var out [8]byte
	binary.LittleEndian.PutUint16(out[0:2], BLECompanyIDDev)
	enc := p.Encode()
	copy(out[2:8], enc[:])
	return out
}
