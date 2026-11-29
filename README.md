# DropZone (Codename: Temporary)

**Cross-platform, local-first peer-to-peer wireless file sharing ecosystem.**

DropZone brings effortless, AirDrop- and Huawei Share-class local wireless sharing to **Android**, **Windows**, and **Linux** (prioritizing Ubuntu GNOME), with architectural compatibility for future **macOS** support. It operates completely offline without internet access, user accounts, cloud relays, QR codes, or manual Bluetooth pairing.

---

## Core Principles

- **Local-First & Zero-Server:** Automatic peer discovery via Bluetooth Low Energy (BLE) and mDNS/DNS-SD, with direct encrypted local transfers.
- **Native Craft & Cohesive Design:** Purpose-built native interfaces for every platform—Flutter + Kotlin on Android, WinUI 3 (C#) on Windows, and GTK4 + Libadwaita on Linux—sharing a consistent visual language without generic templates.
- **Security by Design:** Persistent cryptographic device identities (ECDSA P-256), mutual TLS 1.3 authentication, explicit approval for unknown senders, path traversal protection, and full-file SHA-256 verification.
- **Bounded-Memory Streaming:** Chunked streaming transfers with persistent resume state and background daemon/foreground-service continuity.

---

## Technology Stack

| Layer | Android | Windows | Linux |
|---|---|---|---|
| **UI** | Flutter (Material 3 Adaptive) | C# + WinUI 3 (Mica) | GTK4 + Libadwaita |
| **Networking Core** | Kotlin (native engine) | Go (background daemon) | Go (background daemon) |
| **UI ↔ Core Bridge** | Pigeon / Platform Channels | Authenticated Named Pipes | Unix Domain Sockets (`SO_PEERCRED`) |
| **Discovery** | Android BLE + `NsdManager` | WinRT BLE + Go mDNS | BlueZ D-Bus + Go mDNS |
| **Transport & Security** | TCP + TLS 1.3 (QUIC-ready) | TCP + TLS 1.3 (QUIC-ready) | TCP + TLS 1.3 (QUIC-ready) |
| **Key Protection** | Android Keystore | Windows CNG / DPAPI | GNOME Keyring / `0600` protected fallback |

---

## Documentation Index

### Architecture & IPC
- [ARCHITECTURE.md](docs/architecture/ARCHITECTURE.md) — System architecture, component boundaries, UI/UX design principles, and future macOS compatibility.
- [IPC_SPECIFICATION.md](docs/architecture/IPC_SPECIFICATION.md) — Authenticated local IPC protocol between native desktop UIs and the Go daemon (Windows Named Pipes & Linux Unix Domain Sockets).

### Protocol Specifications
- [PROTOCOL_SPECIFICATION.md](docs/protocol/PROTOCOL_SPECIFICATION.md) — Wire framing, message envelopes, version negotiation, and capability exchange.
- [DISCOVERY_SPECIFICATION.md](docs/protocol/DISCOVERY_SPECIFICATION.md) — BLE advertising/scanning, GATT fallback, mDNS/DNS-SD records, and unified device registry deduplication.
- [CONNECTION_NEGOTIATION.md](docs/protocol/CONNECTION_NEGOTIATION.md) — Transport abstraction, Happy Eyeballs reachability probing, Wi-Fi Direct / hotspot fallback strategy, and session lifecycle.
- [TRANSFER_PROTOCOL.md](docs/protocol/TRANSFER_PROTOCOL.md) — Manifest validation, streaming chunk format, sliding-window acknowledgements, pause/resume persistence, and atomic finalization.

### Security
- [SECURITY_MODEL.md](docs/security/SECURITY_MODEL.md) — Cryptographic device identity, TLS 1.3 mutual authentication, channel binding, trust policies, key rotation, and threat mitigations.

### Development & Testing
- [DEVELOPMENT_ROADMAP.md](docs/development/DEVELOPMENT_ROADMAP.md) — Phased implementation plan (Phases 0–9), technical risk register, and platform constraints.
- [TESTING_STRATEGY.md](docs/testing/TESTING_STRATEGY.md) — Physical interoperability matrix, unit/integration/security/background test plans, and acceptance criteria.
- [IMPLEMENTATION_PROGRESS.md](IMPLEMENTATION_PROGRESS.md) — Live milestone tracker, test execution log, known limitations, and architectural deviations.

---

## Planned Repository Structure

> Modules under `core/`, `desktop/`, `apps/`, and `tests/` will be created incrementally as their corresponding development phases begin (avoiding empty placeholder directories).

```text
DropZone/
├── apps/
│   ├── android/                 # Flutter UI + Kotlin native engine (Phase 1 & 5)
│   ├── windows/                 # C# WinUI 3 native app (Phase 4)
│   ├── linux/                   # GTK4 + Libadwaita native app (Phase 3)
│   └── macos/                   # Future macOS architecture notes
├── core/                        # Shared Go packages (Phase 1 & 2)
│   ├── protocol/
│   ├── identity/
│   ├── discovery/
│   ├── connection/
│   ├── transport/
│   ├── security/
│   └── transfer/
├── desktop/                     # Go background daemon & OS integrations (Phase 2+)
│   ├── daemon/
│   ├── ipc/
│   ├── windows/
│   └── linux/
├── docs/
│   ├── architecture/
│   ├── protocol/
│   ├── security/
│   ├── development/
│   └── testing/
├── tests/                       # Cross-cutting interoperability & integration suites
├── IMPLEMENTATION_PROGRESS.md
└── README.md
```

---

## Current Status

**Phase 0 (Technical Foundation):** In progress — architecture, wire protocols, security model, IPC specification, roadmap, and testing strategy authored; ready for Phase 1 (Android + Ubuntu Linux discovery proof of concept).
