# DropZone Development Roadmap & Risk Register

**Strategy:** Incremental, hardware-verified milestones. Never advance phases solely because code compiles.

---

## 1. Phase Plan (Phases 0–9)

### Phase 0: Technical Foundation (Current)
- **Deliverables:** Repository assessment, finalized architecture, wire/discovery/connection/transfer/IPC specifications, security model, roadmap, testing strategy, repository foundation (`.gitignore`, `.editorconfig`, `README.md`, `IMPLEMENTATION_PROGRESS.md`).
- **Exit Gate:** All protocol boundaries, packet layouts, and platform risks documented without empty placeholder code.

### Phase 1: Discovery Proof of Concept (Windows + Android, plus Ubuntu Linux compatibility)
- **Goal:** A physical Android phone and a Windows PC (plus Ubuntu Linux in the shared Go core) automatically discover one another over both BLE and mDNS, deduplicate into one device card, and complete a real `TCP + TLS 1.3 + HELLO/HELLO_ACK` session handshake.
- **Scope:**
  - Go minimal discovery + TLS handshake CLI/service (`core/identity`, `core/discovery`, `core/protocol`, `core/security`) with Windows WinRT BLE + mDNS and Linux BlueZ BLE + mDNS backends.
  - Android Kotlin discovery + TLS handshake engine + minimal Flutter discovery screen (`apps/android`).
- **Exit Gate:** Verified on physical Android phone + Windows PC (and Ubuntu Linux when available) on local Wi-Fi (including offline LAN), showing single deduplicated peer card and negotiated `HELLO_ACK`.

### Phase 2: Go Networking Core & Desktop Daemon
- **Scope:** Full `core/connection`, `core/transport`, `core/transfer`, SQLite persistence, and `desktop/daemon` + `desktop/ipc` (UDS + Named Pipes).
- **Exit Gate:** Daemon runs standalone on Windows and Linux; automated unit/integration tests pass; IPC CLI exercises discovery and transfers without UI.

### Phase 3: Linux Native Application (GTK4 + Libadwaita)
- **Scope:** Native Wayland/X11 GTK4 + Libadwaita UI (`apps/linux`), D-Bus notifications, XDG directories, `GtkDropTarget` drag-and-drop, autostart/systemd user service.
- **Exit Gate:** Ubuntu GNOME app discovers peers, initiates authenticated connection, survives main window close while daemon stays active.

### Phase 4: Windows Native Application (C# + WinUI 3)
- **Scope:** Native WinUI 3 app with Mica (`apps/windows`), Named Pipe IPC client, system tray icon, Windows notifications, drag-and-drop, DPAPI/CNG identity, Windows Firewall rule helper.
- **Exit Gate:** Physical Windows ↔ Linux mutual discovery and authenticated TLS 1.3 connection verified.

### Phase 5: Android Full Integration
- **Scope:** Complete Pigeon bindings, Material 3 Adaptive Flutter UI, Storage Access Framework (SAF) file/folder picking, Foreground Service (`dataSync` / `connectedDevice`), lifecycle-aware discovery.
- **Exit Gate:** Physical Android discovers and connects cleanly to both Windows and Linux.

### Phase 6: Secure File Transfers (All 6 Directions)
- **Scope:** Streaming chunk engine, multi-file & folder manifests, sliding-window `CHUNK_ACK`, pause/resume persistence, duplicate filename handling, full-file SHA-256, atomic finalization.
- **Exit Gate:** Physical bidirectional transfers verified across Android ↔ Windows, Android ↔ Linux, and Windows ↔ Linux (small, multi-GB, folders, interrupted/resumed).

### Phase 7: Background Reliability & Recovery
- **Scope:** Android screen-off/background survival, Windows/Linux window-close survival, daemon restart state recovery, interface-change reconnection.
- **Exit Gate:** Background test suite passes on physical devices.

### Phase 8: Product Polish & UX Craft
- **Scope:** Refined animations, responsive layouts, accessibility (screen readers, keyboard nav, high contrast), trusted-device UI, transfer history, localized/human error messages, throughput profiling.
- **Exit Gate:** Controlled dogfooding build ready.

### Phase 9: Release Preparation
- **Scope:** Android APK/AAB, Windows MSIX/installer + firewall setup, Linux `.deb`/AppImage/Flatpak packaging, final documentation, physical hardware release test report.

---

## 2. Technical Risk Register & Mitigations

| # | Risk Area | Concrete Technical Hazard | Mitigation Strategy |
|---|---|---|---|
| **R1** | **Windows & Linux BLE Support / Background Restrictions** | Desktops may lack BLE hardware, have Bluetooth disabled, or restrict WinRT/BlueZ background advertising. Windows WinRT enforces a strict 31-byte ADV_IND budget and restricts setting certain AD types (`Flags`, `LocalName`). | Use exact 31-byte legacy packet (`0x07` 128-bit UUID + `0xFF` 6B payload). Use native WinRT COM/helper on Windows and BlueZ D-Bus (`org.bluez.LEAdvertisingManager1`) on Linux. Treat BLE unavailability gracefully—mDNS discovery continues seamlessly without crashing. |
| **R2** | **BLE Advertisement Compatibility (Android ↔ Desktop)** | Android OEM chipsets vary in simultaneous advertising/scanning slots, MAC rotation timing, and GATT connection stability with Linux BlueZ / Windows. | Keep legacy 31-byte ADV_IND universal; never rely on BLE 5.0 Extended Advertising; throttle GATT `DeviceInfo` reads and use mDNS as primary endpoint source whenever LAN multicast works. |
| **R3** | **Local Network Multicast Restrictions** | Corporate, university, hotel, or guest Wi-Fi routers often enable **AP Client Isolation** or block UDP port `5353` mDNS multicast, causing discovery to see nothing or show stale entries. | Always validate actual TCP reachability via Connection Manager probes before marking ready; use BLE + GATT fallback to surface `BLE_NEARBY (Separate/Isolated Network)` honestly instead of faking connectivity; avoid port `5353` socket-bind conflicts via `SO_REUSEADDR`/`SO_REUSEPORT`. |
| **R4** | **Wi-Fi Direct Differences (Android vs Windows vs Linux)** | Android `WifiP2pManager`, Windows `WiFiDirectDevice`, and Linux `wpa_supplicant` P2P have incompatible pairing/GO-intent behavior and many desktop Wi-Fi cards cannot run STA + P2P concurrently. | Make **TCP over existing LAN** the mandatory v1 production transport behind a clean `Transport` interface. Defer Wi-Fi Direct / Android Local-Only Hotspot fallback until Phases 1–6 are rock-solid. |
| **R5** | **Linux Desktop Integration (Wayland/X11 & Tray Fragmentation)** | Ubuntu GNOME Wayland lacks X11 global window APIs and removes traditional system tray icons by default unless an extension is installed. | Use pure GTK4 + Libadwaita (`GtkFileDialog` / portals, `GNotification`, D-Bus `org.freedesktop.Notifications`) with zero X11-only calls. Never depend on a tray icon as the sole way to reopen the UI or manage background transfers. |
| **R6** | **Windows Defender Firewall** | Windows blocks inbound TCP connections to unknown user-space executables by default, silently breaking incoming transfers/discovery from Android/Linux. | Register an explicit inbound Windows Firewall rule (Private/Domain profile) for the Go daemon executable during install/first-run, and surface clear in-app remediation if Windows network profile is set to `Public`. |
| **R7** | **Android Foreground Service & Background Restrictions** | Android 12–15 strictly limits starting foreground services from background, requires declared `foregroundServiceType` (`dataSync` / `connectedDevice`), and restricts background BLE/Wi-Fi scans. | Run `ForegroundService` with persistent notification strictly during active transfers or user-opened Receive Mode; acquire partial wake-lock / Wi-Fi lock only while transferring; never claim discovery survives force-stop. |
| **R8** | **Cross-OS Cryptographic Identity** | Android Keystore on API 26–32 lacks Ed25519; Windows/Linux differ completely in user key protection (`DPAPI` vs `libsecret`). | Standardize on **ECDSA P-256** (`secp256r1`) supported by Android Keystore (API 23+), Windows CNG/DPAPI, Linux Secret Service/`0600` fallback, and future Apple Secure Enclave. |
| **R9** | **Workstation Toolchain Readiness (Observed Phase 0)** | Current Windows dev workstation has `adb`, `python 3.12`, `winget`, and `.NET 8/10` runtimes, but **lacks `go`, `flutter`, JDK, Android SDK, `.NET SDK`, and WSL/Ubuntu** on PATH. | Document exact toolchain prerequisites for Phase 1 (Go 1.23+, Flutter + Android SDK/JDK 17, plus an Ubuntu Linux machine/VM with BlueZ & Avahi for physical Android ↔ Ubuntu testing). |
