# DropZone Connection Negotiation & Transport Specification

**Primary Transport (v1):** TCP + TLS 1.3 over Local IPv4/IPv6 Network  
**Transport Abstraction:** Pluggable interface supporting future Wi-Fi Direct, Local-Only Hotspot, and QUIC

---

## 1. Core Principle: Discovery ≠ Reachability

Seeing a peer via BLE or receiving a cached mDNS packet **does not guarantee** that a high-speed bidirectional TCP path exists (e.g., corporate Wi-Fi AP client isolation, VPN split-tunneling, or devices on different subnets).

Therefore, the Connection Manager MUST independently verify path reachability before declaring a peer ready for transfer or initiating a user-facing transfer session.

---

## 2. Transport Selection Priority

1. **Existing Local Wi-Fi / Ethernet LAN (TCP + TLS 1.3):** Default zero-disruption path. Preserves existing internet connectivity on all devices.
2. **Wi-Fi Direct (Platform-Specific Fallback — Post-Phase 6):** Used only when no shared reachable LAN exists and both endpoints report compatible Wi-Fi Direct capabilities.
3. **Android Local-Only Hotspot (Fallback — Post-Phase 6):** Used when Wi-Fi Direct group formation fails or when connecting to desktop platforms whose Wi-Fi Direct drivers are unreliable.
4. **QUIC (Future Transport):** Drop-in `Transport` implementation using TLS 1.3 + UDP (`ALPN: dropzone/1`) without changing upper protocol messages.

**Strict Phasing Rule:** No Wi-Fi Direct or Local-Only Hotspot complexity is enabled until Phase 1–6 (BLE + mDNS + TCP/TLS 1.3) works reliably across Android, Windows, and Linux.

---

## 3. Transport Abstraction Interface

Both Go (`core/transport`) and Kotlin (`transport`) implement a minimal equivalent interface:

```go
type Transport interface {
    Name() string // "tcp", "wifi_direct", "hotspot", "quic"
    Listen(ctx context.Context, addr Endpoint) (Listener, error)
    Dial(ctx context.Context, target Endpoint, opts DialOptions) (net.Conn, error)
    Probe(ctx context.Context, target Endpoint, timeout time.Duration) (time.Duration, error)
}
```

---

## 4. Connection Establishment & Happy Eyeballs Probing

When connecting to a discovered `DeviceRecord` with `N` candidate IP endpoints:

1. **Endpoint Filtering & Ordering:**
   - Discard loopback (`127.0.0.0/8`, `::1`) and APIPA (`169.254.0.0/16`) unless no routable LAN address exists.
   - Prefer private RFC 1918 IPv4 (`192.168/16`, `10/8`, `172.16/12`) and non-deprecated ULA/global IPv6 over link-local IPv6 (`fe80::/10`), keeping link-local IPv6 with explicit zone IDs as a fallback.
2. **Staggered Concurrent Dial (RFC 8305 style):**
   - Attempt the highest-ranked endpoint immediately; stagger subsequent candidate endpoints by `150 ms`.
   - First TCP connection to succeed cancels remaining pending dials immediately.
   - Per-attempt timeout: `3,000 ms`. Overall connection establishment budget: `5,000 ms`.
3. **TLS 1.3 Handshake & Mutual Identity Binding:**
   - Immediately upgrade the winning TCP socket to TLS 1.3 (`ALPN: "dropzone/1"`).
   - Verify peer X.509 public key matches expected `device_id`.
4. **DropZone `HELLO` / `HELLO_ACK`:**
   - Exchange protocol versions, capabilities, and TLS exporter channel binding.

---

## 5. Timeouts, Retries, Keepalive & Cleanup

| Parameter | Value | Behavior |
|---|---|---|
| TCP Dial Timeout | `3s` per endpoint / `5s` total | Returns `ERR_DEVICE_UNAVAILABLE` if all fail |
| TLS + `HELLO` Timeout | `5s` | Closes socket cleanly on stall |
| Idle Control Keepalive | Every `15s` | `KEEPALIVE` frame; 2 missed replies (`30s`) marks connection dead |
| Transient Dial Retry | Up to 2 retries (`500ms`, `1500ms`) | Only for transient `ECONNRESET`/`ETIMEDOUT`, not `ERR_AUTH_FAILED` |
| Max Concurrent Inbound Conns | `16` total / `4` per IP | Prevents resource exhaustion |
| Resource Cleanup | Immediate on cancel/error | Closes sockets, releases wake/Wi-Fi locks, preserves resume state if paused/interrupted |

---

## 6. Platform Transport Divergence Notes

1. **Android Wi-Fi Direct (`WifiP2pManager`):** Android manufacturers exhibit inconsistent group-owner negotiation and MAC randomization; never assume Wi-Fi Direct is supported on every Windows/Linux Wi-Fi adapter either.
2. **Windows Wi-Fi Direct:** WinRT `WiFiDirectDevice` frequently requires elevated/legacy pairing flows or lacks concurrent STA+P2P support on certain Intel/Realtek chipsets.
3. **Linux Wi-Fi Direct:** Depends heavily on `wpa_supplicant` / NetworkManager P2P support and driver `p2p-dev` virtual interfaces.
4. **Conclusion:** TCP over existing Wi-Fi LAN is mandatory as the primary transport; P2P link setup is strictly an isolated, replaceable `Transport` plugin in later phases.
