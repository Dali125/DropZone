# DropZone System Architecture

**Project:** DropZone (Codename: Temporary)  
**Target Platforms (v1):** Android, Windows, Linux (Ubuntu GNOME primary)  
**Future Platform:** macOS  
**Status:** Phase 0 Finalized Architecture

---

## 1. Architectural Overview

DropZone is structured as a **protocol-first, local-first distributed system** with two independent runtime implementations sharing one canonical wire specification:

1. **Desktop Core (`Go`):** A headless background daemon powering both Windows and Linux. Native desktop interfaces (`C# / WinUI 3` on Windows, `GTK4 + Libadwaita` on Linux) act strictly as thin presentation and OS-integration clients communicating with the daemon over authenticated local IPC.
2. **Mobile Core (`Kotlin`):** A native Android networking, discovery, and foreground-service engine embedded behind a `Flutter` presentation layer using typed platform channels (`Pigeon`).

Neither runtime shares memory, runtime state, or lifecycle with the other. Interoperability is guaranteed exclusively through the documented network protocols (`PROTOCOL_SPECIFICATION.md`, `DISCOVERY_SPECIFICATION.md`, `CONNECTION_NEGOTIATION.md`, `TRANSFER_PROTOCOL.md`, and `SECURITY_MODEL.md`).

```text
┌──────────────────────────────────┐       ┌──────────────────────────────────┐
│            ANDROID               │       │         WINDOWS / LINUX          │
│  ┌────────────────────────────┐  │       │  ┌────────────────────────────┐  │
│  │    Flutter UI (Dart)       │  │       │  │ Native UI: WinUI 3 / GTK4  │  │
│  └─────────────┬──────────────┘  │       │  └─────────────┬──────────────┘  │
│                │ Pigeon          │       │                │ Authenticated   │
│                │ Channels        │       │                │ Local IPC       │
│  ┌─────────────▼──────────────┐  │       │  ┌─────────────▼──────────────┐  │
│  │  Kotlin Networking Engine  │  │       │  │   Go Networking Daemon     │  │
│  │  • Foreground Service      │  │       │  │   • Background Process     │  │
│  │  • Android Keystore (P-256)│  │       │  │   • DPAPI / Keyring (P-256)│  │
│  │  • BLE + NsdManager        │  │       │  │   • WinRT/BlueZ BLE + mDNS │  │
│  │  • SAF File Streaming      │  │       │  │   • Streaming File Engine  │  │
│  └─────────────┬──────────────┘  │       │  └─────────────┬──────────────┘  │
└────────────────┼─────────────────┘       └────────────────┼─────────────────┘
                 │                                          │
                 └────── BLE + mDNS/DNS-SD + TLS 1.3/TCP ───┘
```

---

## 2. Logical Component Architecture

Every platform implementation MUST preserve clear separation across the following 12 logical components:

| # | Component | Responsibility |
|---|---|---|
| 1 | **Application Interface** | Native UX, file picking, drag-and-drop, approval prompts, progress display, settings, accessibility. Contains **zero** protocol or socket logic. |
| 2 | **Device Identity Manager** | Generates, stores, and loads the long-term ECDSA P-256 identity keypair, derives `device_id`, computes human-readable fingerprints, manages key rotation and trusted peer pins. |
| 3 | **Discovery Engine** | Coordinates BLE advertising/scanning (plus optional GATT `DeviceInfo` read) and mDNS/DNS-SD service registration/browsing; handles adapter and network interface changes. |
| 4 | **Device Registry** | Single source of truth for nearby peers. Deduplicates BLE and mDNS sightings by cryptographic `device_id` (or temporary BLE tag correlation), manages TTL expiration and state transitions. |
| 5 | **Connection Manager** | Evaluates available transports, probes candidate IPv4/IPv6 endpoints (Happy Eyeballs), handles timeouts, retries, concurrency limits, and graceful teardown. |
| 6 | **Transport Abstraction** | Defines a clean stream transport boundary (`Listen`, `Dial`, `Accept`, `Capabilities`). Production v1 uses TCP; extensible to Wi-Fi Direct, Local-Only Hotspot, and QUIC. |
| 7 | **Authentication & Security Engine** | Wraps raw transport connections in mutual TLS 1.3, validates peer X.509 public keys against `device_id`, executes RFC 9266 / exporter channel-bound `HELLO` verification, enforces rate limits and input sanitization. |
| 8 | **Transfer Engine** | Executes manifest validation, streaming chunk production/consumption with bounded memory pools, sliding-window `CHUNK_ACK` tracking, pause/resume/cancel, and SHA-256 verification. |
| 9 | **Transfer Persistence Manager** | Persists active, paused, and historical transfer metadata, chunk bitmaps, and temporary `.dropzone-part-*` file mappings to local storage (`SQLite` / WAL store). |
| 10 | **Background Execution Manager** | Android: `ForegroundService` + partial wake-lock + Wi-Fi lock only during active transfers. Desktop: headless daemon lifecycle, OS startup registration, independent of UI window state. |
| 11 | **Notification Manager** | Android notification channels + inline Accept/Decline actions; Windows App Notifications (Toast); Linux D-Bus `org.freedesktop.Notifications` / `GNotification`. |
| 12 | **Local IPC Interface** | Desktop-only authenticated local control/event bus (`Named Pipes` on Windows, `Unix Domain Sockets` on Linux). |

---

## 3. Platform-Specific Boundary Decisions

### 3.1 Android (`apps/android`)
- **UI:** Flutter (`Material 3 Adaptive`), responsible strictly for presentation, view models, and user-initiated intents.
- **Native Core:** Kotlin modules implementing BLE (`BluetoothLeAdvertiser`, `BluetoothLeScanner`, `BluetoothGattServer`), mDNS (`NsdManager`), TCP + TLS 1.3 (`ServerSocket` / `SSLSocket` / `SSLContext` backed by Android Keystore), Storage Access Framework (`DocumentFile` / `ContentResolver` `InputStream` & `OutputStream`), and `ForegroundService`.
- **Bridge:** Typed `Pigeon` bindings so Dart never performs manual byte-array packing for hardware/network APIs and cannot drift from Kotlin models.
- **Lifecycle Separation:** Continuous background *discoverability* when the app is force-stopped is explicitly NOT promised due to Android Doze, OEM battery killers, and Android 12+ foreground-service launch limits. Active *transfers* survive screen-off and app backgrounding via a `dataSync` / `connectedDevice` foreground service.

### 3.2 Windows (`apps/windows` + `desktop/windows`)
- **UI:** Native C# + WinUI 3 (`Windows App SDK`) with Windows 11 Mica backdrop, system tray (`NotifyIcon` / Win32 tray host), Windows drag-and-drop (`DragOver` / `Drop`), and startup registration (`StartupTask` / `HKCU\...\Run`).
- **Daemon:** Go binary running headless per-user in the background; closing the WinUI window hides/exits the UI process while the Go daemon keeps running and managing active transfers. An explicit **Quit DropZone** action in the tray or app menu issues `daemon.shutdown` over IPC.
- **BLE:** Go interacts with WinRT `Windows.Devices.Bluetooth.Advertisement` via a lightweight native Windows BLE helper/WinRT COM bridge (`go-ole` / C++/WinRT DLL or sidecar interface) so BLE behavior never relies on fragile raw HCI drivers.
- **Firewall:** Installer/first-run registers an inbound Windows Defender Firewall rule scoped to Private/Domain networks (with explicit user prompt if on a Public network) for the Go daemon executable.

### 3.3 Linux (`apps/linux` + `desktop/linux`)
- **UI:** Native GTK4 + Libadwaita (`AdwApplicationWindow`, `AdwHeaderBar`, `AdwPreferencesWindow`, `AdwStatusPage`, `GtkDropTarget`).
- **UI Binding Strategy:** Either C/Vala/Rust thin GTK4+Libadwaita UI binary or Go-driven Libadwaita (`gotk4` / C shim) communicating strictly over the Unix Domain Socket IPC to the **separate** Go daemon process. Keeping the UI as its own lightweight process (e.g., C++/Rust or `gotk4` client) guarantees closing the window never terminates the daemon, and uses zero X11-only APIs so Wayland and X11 work identically.
- **Desktop Integration:**
  - Notifications via `org.freedesktop.Notifications` / `GNotification` (never assuming a GNOME TopIcons/AppIndicator tray extension is installed).
  - Standard save path via `XDG_DOWNLOAD_DIR` (`xdg-user-dir DOWNLOAD`).
  - Native file/folder picking via `GtkFileDialog` (which automatically delegates to `xdg-desktop-portal` in sandboxed/Wayland sessions).
  - Autostart via `$XDG_CONFIG_HOME/autostart/dropzone-daemon.desktop` and systemd `--user` unit (`dropzone-daemon.service`).

---

## 4. Visual Design & User Experience Language

DropZone is designed to look and feel like an **indigenous operating system utility**, avoiding generic cross-platform templates, decorative gradients, oversized neon cards, or unnecessary chrome.

### 4.1 Design Pillars
1. **Calm Spatial Hierarchy:** Nearby devices occupy the primary focal area. Secondary controls (settings, transfer history, receive visibility) remain compact and unobtrusive.
2. **Restrained Palette & Surfaces:**
   - Rely on native surface materials: **Mica** on Windows 11, **Adwaita semantic surfaces** (`@window_bg_color`, `@card_bg_color`) on GNOME/Linux, and **Material 3 tonal surfaces** on Android.
   - Single disciplined accent token (`DropZone Cobalt #2563EB` light / `#60A5FA` dark, overridden by system accent where platform-native such as Libadwaita/Material You), paired with semantic status colors only for `Connected/Success` (`#16A34A`), `Attention/Approval` (`#D97706`), and `Error` (`#DC2626`).
3. **Purposeful Motion:**
   - Subtle, low-opacity concentric discovery pulse only while actively scanning; collapses smoothly when idle or connected.
   - Smooth list insertion/removal transitions (`180–240ms`, ease-out cubic) when devices appear/disappear so cards do not jump abruptly.
4. **Typography & Information Density:**
   - Platform-native system sans (`Segoe UI Variable` on Windows, `Inter` / `Cantarell` on Linux, `Roboto` / system font on Android) with tabular numerals (`tnum`) for speeds (`42.8 MB/s`), file sizes (`1.42 GB`), and ETAs (`00:34`) so numbers never jitter during live progress updates.
5. **Clear, Actionable Error States:**
   - Raw exceptions or stack traces are **never** surfaced to the UI. Every failure maps to a typed protocol/daemon error code with a plain-language explanation and recovery action (e.g., *Device unavailable*, *Connection failed*, *Recipient declined*, *Insufficient storage*, *Transfer interrupted — Resume*, *Permission denied*, *Unsupported transport*, *File access failure*, *Integrity verification failed*).

---

## 5. Future macOS Compatibility Architecture

macOS is **excluded from v1 production delivery** but protected in every Phase 0–8 decision:

1. **Identity Compatibility:** ECDSA P-256 (`secp256r1`) is natively supported by Apple **Secure Enclave** and Keychain Services, whereas Ed25519 is not hardware-backed in Secure Enclave. Choosing P-256 as the mandatory baseline ensures future macOS builds can hardware-protect device identity keys without protocol changes.
2. **BLE Compatibility:** Including the 128-bit Service UUID (`0x07`) in the primary BLE advertisement packet ensures future `CoreBluetooth` background scanning on macOS/iOS can filter on `CBUUID` without waking on arbitrary traffic.
3. **Wi-Fi Discovery Compatibility:** Standard `_dropzone._tcp.local.` DNS-SD records integrate directly with Apple `Bonjour` (`NSNetService` / `NWBrowser`).
4. **Transport Independence:** TCP + TLS 1.3 works directly over `Network.framework` (`NWListener` / `NWConnection`). No protocol message assumes Android Wi-Fi Direct (`WifiP2pManager`) or Windows-specific APIs.
5. **Native UI Plan:** Future macOS app (`apps/macos`) will use Swift / SwiftUI (or AppKit) talking to either a Swift `Network.framework` core or the shared Go daemon over Unix Domain Sockets (`~/Library/Application Support/DropZone/daemon.sock`).
