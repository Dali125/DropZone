# DropZone Discovery Specification

**Mechanisms:** Bluetooth Low Energy (BLE) + Multicast DNS / DNS-SD (mDNS)  
**Canonical BLE Service UUID:** `7d2f0001-8c4b-4f3a-9e12-6b7a8c9d0e10`  
**Canonical BLE GATT `DeviceInfo` Characteristic UUID:** `7d2f0002-8c4b-4f3a-9e12-6b7a8c9d0e10`  
**Canonical mDNS Service Type:** `_dropzone._tcp.local.`

---

## 1. Dual-Channel Discovery Model

DropZone combines two complementary local discovery protocols into a single **Unified Device Registry**:

1. **BLE Discovery:** Provides fast physical-proximity detection (1–3s), works even before devices exchange IP information or when mDNS is filtered/throttled, and acts as an out-of-band wakeup/verification hint. **BLE is never used for bulk file transfers.**
2. **mDNS / DNS-SD Discovery:** Provides immediate IPv4/IPv6 endpoint discovery, TCP port resolution, and full capability metadata over local Wi-Fi or wired Ethernet networks.

---

## 2. Bluetooth Low Energy (BLE) Specification

### 2.1 Legacy 31-Byte Advertising Constraint
To guarantee 100% compatibility across Android chipsets, Windows WinRT `BluetoothLEAdvertisementPublisher` (which enforces a strict 31-byte ADV_IND budget including OS-injected Flags and does not expose direct `SCAN_RSP` composition on all Windows 10/11 SDK paths), and Linux BlueZ `LEAdvertisingManager1`, **DropZone uses a single 31-byte legacy advertising payload**.

### 2.2 Exact Advertising Packet Byte Layout (31 Bytes Total)

| Section | AD Type | Length | Contents |
|---|---|---|---|
| **Flags** (OS-managed) | `0x01` | 3 bytes | `02 01 06` (LE General Discoverable, BR/EDR Not Supported) |
| **Complete 128-bit Service UUID** | `0x07` | 18 bytes | `11 07` + 16-byte little-endian `7d2f0001-8c4b-4f3a-9e12-6b7a8c9d0e10` |
| **Manufacturer Specific Data** | `0xFF` | 10 bytes | `09 FF` + `FF FF` (2B Company ID placeholder `0xFFFF` for dev/v1) + **6-byte DropZone Payload** |

Total = `3 + 18 + 10 = 31 bytes` (exact fit for legacy ADV_IND).

> **Windows WinRT Implementation Note (Verified on Intel Wireless Bluetooth):** `Windows.Devices.Bluetooth.Advertisement.BluetoothLEAdvertisementPublisher` throws `E_INVALIDARG` if `ServiceUuids` is added directly to `Publisher.Advertisement`. On Windows, `GattServiceProvider` (`IsDiscoverable = true`) advertises the 128-bit Service UUID while `BluetoothLEAdvertisementPublisher` broadcasts the `0xFF` Manufacturer Data (`0xFFFF` + 6-byte payload). Accordingly, scanners on Android/Linux/Windows MUST accept advertisements matching **either** `ServiceUUID (7d2f0001-...)` OR `ManufacturerData (CompanyID 0xFFFF + >= 6B valid DropZone payload header)`.

### 2.3 6-Byte DropZone BLE Payload

| Byte | Bits | Field | Values |
|---|---|---|---|
| `0` | `7..4` | `proto_ver` | `1` (`0x1`) |
| `0` | `3..0` | `flags` | Bit 0: `discoverable`, Bit 1: `tcp_listening`, Bit 2: `wifi_direct_cap`, Bit 3: `hotspot_cap` |
| `1` | `7..4` | `device_type` | `0=unknown`, `1=phone`, `2=tablet`, `3=laptop`, `4=desktop` |
| `1` | `3..0` | `os_type` | `0=unknown`, `1=android`, `2=windows`, `3=linux`, `4=macos` |
| `2..5` | `31..0` | `device_id_tag` | First 4 bytes (`[0:4]`) of raw `SHA-256(SPKI)` (`device_id`) |

**Security & Privacy Rule:**
- Advertisements **never** contain private keys, email addresses, account IDs, or full human names.
- `device_id_tag` (32 bits) is strictly a **correlation hint** for deduplicating BLE and mDNS records or initiating a GATT `DeviceInfo` lookup—it is **never** trusted as authentication.

### 2.4 Optional BLE GATT `DeviceInfo` Service
Each BLE-advertising device exposes a lightweight GATT service (`7d2f0001-...`) with one read-only characteristic (`7d2f0002-...`) returning a compact UTF-8 JSON object (<= 512 bytes):
```json
{
  "v": 1,
  "id": "b64url_device_id",
  "name": "Pixel 8",
  "port": 53319,
  "ips": ["192.168.1.42"],
  "caps": ["tcp_v1"]
}
```
If a peer is seen via BLE but **not** via mDNS within `1,500 ms` (e.g., router AP isolation or delayed multicast), the scanner may perform a single bounded GATT read (timeout `3,000 ms`, cached per MAC/epoch) to obtain `device_id` and candidate IP/port hints before attempting TCP reachability.

### 2.5 Scanning Intervals & Failure Recovery
- **Active foreground UI open:** Low-latency / balanced scan (`SCAN_MODE_BALANCED` or `LOW_LATENCY` for initial 10s burst, stepping down to `BALANCED` to preserve battery).
- **Background / minimized (Desktop):** Low-duty balanced passive watcher (`BluetoothLEAdvertisementWatcher` / BlueZ `SetDiscoveryFilter` with `UUIDs=[7d2f0001-...]`).
- **Duplicate filtering:** Track `(ble_address, rssi, payload)` with minimum 1s UI/registry update throttle unless payload bytes change.
- **Restart on failure:** Monitor Bluetooth adapter state (`ACTION_STATE_CHANGED`, WinRT `Radio.StateChanged`, BlueZ `PropertiesChanged` on `Powered`); automatically restart advertising/scanning with exponential backoff (`1s`, `2s`, `5s`, max `30s`) when the radio recovers.

---

## 3. Wi-Fi Discovery (mDNS / DNS-SD)

### 3.1 Service Record Layout
- **Service Type:** `_dropzone._tcp.local.`
- **Instance Name:** `<sanitized-name>-<id8>._dropzone._tcp.local.` where `<id8>` is the first 8 hex characters of `device_id` (prevents DNS-SD instance name collisions between devices with identical hostnames).
- **SRV Record:** Target `<hostname>.local.` + active TCP TLS listener port (default `53319`).
- **A / AAAA Records:** Active non-loopback LAN IPv4 and non-deprecated IPv6 addresses (excluding link-local IPv6 unless no global/ULA address exists, or scoped with interface index).

### 3.2 TXT Record Keys (Total <= 400 Bytes)

| Key | Example | Description |
|---|---|---|
| `v` | `1` | Maximum supported protocol version |
| `vmin` | `1` | Minimum supported protocol version |
| `id` | `base64url(32B)` | Full 43-char base64url `SHA-256(SPKI)` device identity |
| `name` | `Dalitso's Pixel` | UTF-8 display name (truncated cleanly to <= 48 bytes) |
| `type` | `phone` | `phone`, `tablet`, `laptop`, `desktop` |
| `os` | `android` | `android`, `windows`, `linux`, `macos` |
| `caps` | `tcp_v1,chunk_resume_v1` | Comma-separated capability flags |
| `fp` | `A9F3-21C8` | Short human-verifiable fingerprint prefix |

### 3.3 Network Environment & Interface Resilience
- **No Internet Required:** Works on offline routers, isolated LAN switches, and ad-hoc/AP-only Wi-Fi networks.
- **Interface Changes:** Go daemon monitors OS network interface events (Windows `NotifyIpInterfaceChange`, Linux netlink `RTM_NEWADDR`/`RTM_DELADDR`) and Android registers `ConnectivityManager.NetworkCallback`. Whenever an interface goes up/down or changes IP, mDNS re-announces with updated A/AAAA records and flushes stale addresses.
- **Coexistence on Port 5353:**
  - On Linux, `avahi-daemon` or `systemd-resolved` typically binds UDP `5353` with `SO_REUSEPORT`/`SO_REUSEADDR`. The Go mDNS engine MUST bind with `SO_REUSEADDR` + `SO_REUSEPORT` (or optionally integrate with Avahi D-Bus if multicast socket bind conflicts are observed in testing).
  - On Windows 10/11, the OS built-in mDNS responder binds `5353` with shared reuse enabled; Go socket bind uses `SO_REUSEADDR`.

---

## 4. Unified Device Registry & Deduplication

### 4.1 Identity Key & Correlation Rules
- **Authoritative Registry Key:** Full `device_id` (`43-char base64url`).
- **BLE-First Sighting:** Stored temporarily in a pending BLE bucket indexed by `device_id_tag` (4 bytes) + BLE MAC/identifier in `DISCOVERING` state.
- **Deduplication Merge:**
  1. When an mDNS sighting arrives, compute `tag = device_id_bytes[0:4]`. If a pending BLE entry has matching `tag` (and if multiple collide, disambiguate via GATT `DeviceInfo` read), merge into a single `DeviceRecord` with `sources = [BLE, MDNS]`.
  2. Never display two cards for the same `device_id`.

### 4.2 Device State Machine

```text
  [BLE/mDNS Sighting] ──► DISCOVERING ──(full id + path candidate)──► AVAILABLE
                                                                         │
                                                                 [User initiates]
                                                                         ▼
  UNAVAILABLE ◄──(TTL expired / Goodbye)── AVAILABLE ◄──(done)──── CONNECTING
                                              ▲                          │
                                              │                    [TLS + HELLO ok]
                                              └──(transfer ends)── CONNECTED ◄──► TRANSFERRING
```

### 4.3 Expiration & Disappearance
- **mDNS Goodbye (`TTL=0`):** Transitions `MDNS` source offline immediately; if `BLE` is still fresh (< 15s), device downgrades to `BLE_ONLY` (marked unreachable over LAN unless direct P2P is negotiated) rather than falsely claiming LAN transfer readiness.
- **TTL Sweeper (runs every 2s):**
  - `BLE` source stale after `15s` without advertisement; removed after `30s`.
  - `mDNS` source actively re-queried at 80% of record TTL; marked `UNAVAILABLE` if unresponsive/expired.
