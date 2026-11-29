# DropZone Testing Strategy

**Core Rule:** Physical-device interoperability is mandatory. No acceptance criterion may be marked complete based solely on compilation, mocks, or single-machine localhost tests.

---

## 1. Test Pyramid & Automation Layers

| Layer | Location | Scope |
|---|---|---|
| **Unit Tests** | `tests/unit/` + package tests | Wire frame parser/serializer, manifest validation, path traversal sanitization, chunk bitmap RLE, duplicate filename generation, key fingerprint & TLS channel binding, registry deduplication & TTL sweeper. |
| **Integration Tests** | `tests/integration/` | Two-daemon Go loopback tests (TLS 1.3 handshake, chunked streaming, pause/resume after simulated socket drop, hash mismatch rejection, IPC socket/named-pipe auth & `SO_PEERCRED`/SID enforcement). |
| **Interoperability Tests** | `tests/interoperability/` | Automated/scripted physical-device matrix verifying Go ↔ Kotlin wire parity across real Wi-Fi + BLE radios. |
| **Performance Tests** | `tests/performance/` | Memory ceiling profiling (`RSS` / heap during 5+ GB transfer), throughput logging with hardware & link metadata (never synthetic/invented numbers). |

---

## 2. Mandatory Physical Interoperability Matrix

Every release candidate MUST pass bidirectional discovery, authentication, and transfer across all 6 directed pairs:

| Source → Destination | Discovery (BLE + mDNS) | Auth + Approval | Small / Multi / Folder | Large (>= 2 GB) + Resume | Background Survival |
|---|---|---|---|---|---|
| Android → Windows | Required | Required | Required | Required | Required |
| Windows → Android | Required | Required | Required | Required | Required |
| Android → Linux (Ubuntu) | Required | Required | Required | Required | Required |
| Linux (Ubuntu) → Android | Required | Required | Required | Required | Required |
| Windows → Linux (Ubuntu) | Required | Required | Required | Required | Required |
| Linux (Ubuntu) → Windows | Required | Required | Required | Required | Required |

---

## 3. Domain Test Plans

### 3.1 Discovery Tests
1. **BLE Discovery:** Verify Android ↔ Ubuntu and Windows ↔ Android discover via 31-byte ADV_IND packet without manual Bluetooth pairing.
2. **mDNS Discovery:** Verify `_dropzone._tcp.local.` resolution on standard router Wi-Fi and offline LAN (router disconnected from WAN).
3. **Deduplication:** Verify a peer advertising on both BLE and mDNS renders as **exactly one** device card with merged capabilities.
4. **Disappearance & Recovery:** Disable Wi-Fi or Bluetooth on peer -> confirm state transitions cleanly to `UNAVAILABLE`; re-enable -> confirm automatic rediscovery without app restart.
5. **Interface Changes:** Switch Wi-Fi SSID or toggle Ethernet/Wi-Fi -> confirm stale IP is flushed and new endpoint is announced.
6. **Single-Radio Graceful Degradation:** Disable Bluetooth on desktop -> mDNS still works; disable Wi-Fi -> BLE detects presence without falsely claiming LAN TCP transfer readiness.

### 3.2 Transfer & Integrity Tests
1. **File Matrix:** 0-byte file, tiny text file, 100 mixed files, nested folder hierarchy (preserving empty subfolders if supported / relative paths), >4 GB single file.
2. **Bounded Memory:** Measure Go daemon RSS and Android native/Dalvik heap during a >= 4 GB transfer; confirm memory remains bounded and flat (chunk buffer pool only).
3. **Interruption & Resume:** Kill Wi-Fi mid-transfer at ~40%, restore network, resume -> verify previously ACKed chunks are skipped and final SHA-256 matches source.
4. **Cancellation Cleanup:** Cancel at 50% -> verify `.dropzone-part-*` temporary files are immediately deleted on receiver and no partial file appears in destination directory.
5. **Collision & Disk Full:** Send duplicate filenames (`auto_rename` produces `file (1).ext`); target near-full drive -> clean `ERR_INSUFFICIENT_STORAGE` rejection before writing.
6. **Corruption Detection:** Inject 1-bit corruption in a test chunk -> verify immediate `ERR_HASH_MISMATCH` and refusal to finalize file.

### 3.3 Security & IPC Tests
1. **Unknown Device Approval:** Verify incoming transfer from untrusted device **never** writes destination files before explicit Accept.
2. **Identity Mismatch / Impersonation:** Present a mismatched `HELLO.device_id` vs TLS certificate SPKI -> immediate `ERR_AUTH_FAILED` disconnect.
3. **TLS Binding / Replay:** Replay captured `HELLO` payload on a new TLS session -> rejected by `tls_binding` check and nonce cache.
4. **Path Traversal Fuzzing:** Test `../evil`, `..\..\evil`, `C:\Windows\win.ini`, `CON`, `NUL`, null bytes, and symlink targets in manifest -> all rejected with `ERR_INVALID_MANIFEST`.
5. **Malformed Framing:** Send `PayloadLength = 0xFFFFFFFF` or invalid Magic -> immediate connection abort without large allocation.
6. **IPC Authorization:** Attempt connection to Linux UDS from another UID or without token, and Windows Named Pipe without token -> rejected immediately.

### 3.4 Background Reliability Tests
1. **Android:** Start 2 GB transfer, press Home, lock screen for 3 minutes -> transfer completes via Foreground Service without interruption.
2. **Windows:** Start 2 GB transfer, close WinUI 3 main window -> Go daemon completes transfer and emits Windows Toast notification; reopen UI -> transfer shows in History.
3. **Linux:** Start 2 GB transfer, close GTK4 main window on Ubuntu GNOME Wayland -> Go daemon completes transfer and emits D-Bus notification; reopen UI -> transfer shows in History.
