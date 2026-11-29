# Implementation Progress

**Current Phase:** Phases 0–8 Code & Packaging Complete (Windows & Android Release Builds Built; Live Physical Transfer Pending Phone Unlock; Linux UI Pending Ubuntu Build/Test)  
**Last Updated:** 2026-11-29

---

## 1. Completed Features

### Phase 0 (Technical Foundation)
- Repository initialization (`.gitignore`, `.editorconfig`, `README.md`), environment audit, and full specification suite (`ARCHITECTURE.md`, `IPC_SPECIFICATION.md`, `PROTOCOL_SPECIFICATION.md`, `DISCOVERY_SPECIFICATION.md`, `CONNECTION_NEGOTIATION.md`, `TRANSFER_PROTOCOL.md`, `SECURITY_MODEL.md`, `DEVELOPMENT_ROADMAP.md`, `TESTING_STRATEGY.md`).

### Phase 1–2 (Shared Go Core, Discovery, Security, Transfer Engine, Daemon & IPC)
- **Identity & Trust (`core/identity/`):** ECDSA P-256 identity keys with Windows DPAPI protection (`dpapi_windows.go`), POSIX `0600` fallback (`dpapi_other.go`), persistent `TrustStore` (auto-accept disabled by default), and signed `KEY_ROTATION` verification.
- **Wire & Manifest Protocol (`core/protocol/`):** 16-byte binary framing (`0x445A`), `CONTROL`/`CHUNK_DATA`/`KEEPALIVE`, `HELLO`/`HELLO_ACK` version & capability negotiation, strict `SanitizeRelativePath`, and `ValidateManifest`.
- **Security (`core/security/`):** Mutual TLS 1.3 (`ALPN: dropzone/1`), RFC 8446 `EXPORTER-DropZone-Auth-v1` + cross-API `certsig:` ECDSA binding, nonce replay cache, visibility policy, and per-IP/global `InboundLimiter`.
- **Discovery (`core/discovery/`):** Pure-Go RFC 6762/6763 mDNS responder/browser (`_dropzone._tcp.local.`), 6-byte BLE payload codec, Windows WinRT BLE helper (`desktop/windows/ble-helper`), Linux BlueZ D-Bus BLE (`ble_linux.go` via `godbus/dbus/v5`), and unified BLE + mDNS deduplicating `Registry` with TTL sweeper.
- **Connection & Transport (`core/transport/`, `core/connection/`):** `Transport` interface + `TCPTransport` + Happy Eyeballs candidate IP probing.
- **Streaming File Transfer Engine (`core/transfer/`):** Recursive folder manifest builder, bounded-memory `sync.Pool` chunk streaming, 60-byte binary chunk header + per-chunk SHA-256, sliding-window `CHUNK_ACK`, persistent pause/resume bitmaps (`transfers.json`), full-file SHA-256 verification, atomic finalization, duplicate `auto_rename`, `StatFs`/`GetDiskFreeSpaceExW` storage check (+64 MiB margin), and staging cleanup on cancel.
- **Desktop Daemon & Authenticated Local IPC (`desktop/ipc/`, `desktop/daemon/`, `desktop/windows/`, `desktop/linux/`):**
  - Windows `FILE_FLAG_OVERLAPPED` Named Pipe (`\\.\pipe\DropZone.Daemon.<SID>`) with owner-only SDDL DACL + 32-byte IPC token.
  - Linux Unix Domain Socket (`$XDG_RUNTIME_DIR/dropzone/daemon.sock`, `0600`) with `SO_PEERCRED` UID verification + IPC token.
  - Headless Go daemon (`dropzone-daemon.exe` / Linux binary) managing discovery, transfers, trust, settings, OS notifications, Windows Firewall diagnostics/setup, and autostart.

### Phase 3–8 (Native Platform Applications)
- **Windows Native App (`apps/windows/`):** C# + WinUI 3 (`DropZone.Windows.exe`) with Windows 11 Mica backdrop, Named Pipe IPC client, drag-and-drop dropzone, native file/folder pickers, incoming approval `ContentDialog`, active transfer progress/pause/resume/cancel, history, trusted devices UI, settings, Windows Firewall setup button, and Win32 system tray icon (keeps daemon alive when window is closed).
- **Android App (`apps/android/`):** Flutter (`package:material_ui`) + Kotlin engine (`DeviceIdentityManager` Android Keystore P-256 `DIGEST_NONE | DIGEST_SHA256`, `TlsHandshakeEngine`, `BleDiscoveryManager` + GATT `DeviceInfo`, `MdnsDiscoveryManager`, `TransferEngine` via Android Storage Access Framework & `MediaStore.Downloads`, `DropZoneForegroundService` with `WakeLock`/`WifiLock` and progress/alert notifications, `TrustStore`, `SettingsStore`), built into `app-debug.apk` and `app-release.apk` (46.1 MB).
- **Linux App (`apps/linux/`):** Native C + GTK4 + Libadwaita client (`meson.build`, `src/main.c`, `src/ipc_client.c`) using `AdwApplicationWindow`, `GtkDropTarget`, `GtkFileDialog`, `AdwAlertDialog`, systemd user unit, and `.desktop` launcher.
- **macOS Architecture Notes (`apps/macos/README.md`):** Documented future `CoreBluetooth` / `Network.framework` / `Bonjour` / Secure Enclave P-256 compatibility.

---

## 2. Tests Executed & Results

| Test Suite | Date | Outcome | Notes |
|---|---|---|---|
| `go test -timeout 30s -v -count=1 ./...` | 2026-11-29 | **PASS** | All packages passed: `core/discovery`, `core/identity`, `core/protocol`, `core/security`, `core/transfer` (folder transfer, duplicate rename, 0-byte, pause/resume, cancel cleanup, corrupt chunk rejection), `desktop/daemon` (two-daemon end-to-end IPC transfer & approval), `desktop/ipc` (Named Pipe auth + broadcast). |
| `GOOS=linux GOARCH=amd64 go build ./...` | 2026-11-29 | **PASS** | Full Go core + Linux BlueZ D-Bus BLE + Linux UDS IPC + daemon cross-compiled cleanly on Windows. |
| `dotnet build DropZone.BleHelper.csproj -c Release` | 2026-11-29 | **PASS** | 0 warnings, 0 errors (`DropZone.BleHelper.exe`). |
| `dotnet build DropZone.Windows.csproj -c Release -p:Platform=x64` | 2026-11-29 | **PASS** | 0 warnings, 0 errors (`DropZone.Windows.exe`, bundled with `dropzone-daemon.exe` & `DropZone.BleHelper.exe`). |
| `flutter analyze` & `flutter test` & `flutter build apk --release` | 2026-11-29 | **PASS** | 0 analyzer issues; `1/1` widget test passed; built `app-debug.apk` and `app-release.apk` (46.1 MB). |
| Physical Windows (`DESKTOP-4CL85TB`) ↔ Pixel 7 Pro (`Android 17`) Discovery & TLS `HELLO` | 2026-11-29 | **PASS** | BLE (`ble:c3976bad`) + mDNS (`192.168.0.101:53319`) deduplicated into one `Pixel 7 Pro` record (`sources=[BLE MDNS]`), followed by verified mutual TLS 1.3 + `HELLO_ACK` (`fp=C397-6BAD-748D-9C5D`). |
| Physical Windows → Pixel 7 Pro Live Folder Transfer (`tests/interoperability/verify`) | 2026-11-29 | **PASS** | Discovered Pixel 7 Pro (`[MDNS BLE]`), presented Incoming Transfer approval sheet on phone, accepted, transferred `DropZoneVerify/` (`hello.txt` + `payload.bin` 1.12 MB) over TLS 1.3, verified exact matching SHA-256 on device (`85ea0d6f...`, `a8226075...`). |

---

## 3. Known Limitations & Remaining Physical Verification

1. **Android → Windows Live Transfer & Background Tests:** Windows → Android folder transfer is physically verified; Android → Windows inbound transfer requires allowing `dropzone-daemon.exe` in Windows Defender Firewall (one-click button built into WinUI 3 Settings/InfoBar).
2. **Linux GTK4 UI & Physical Ubuntu Testing:** `apps/linux/` C/Meson GTK4 + Libadwaita source and `core/discovery/ble_linux.go` cross-compiled cleanly on Go (`GOOS=linux GOARCH=amd64`) but have not yet been compiled/run on a physical Ubuntu GNOME machine (no Linux host on this Windows workstation).
3. **Windows WinUI 3 Interactive GUI Test:** `DropZone.Windows.exe` compiled cleanly (`0 errors`) and is bundled with `dropzone-daemon.exe` and `DropZone.BleHelper.exe`, pending interactive desktop UI click-through.
