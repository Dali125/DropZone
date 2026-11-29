# Desktop Local IPC Specification

**Document Version:** 1.0  
**Applies To:** Windows (`Named Pipes`) and Linux (`Unix Domain Sockets`)  
**Daemon Role:** Authoritative local networking, discovery, and transfer engine

---

## 1. Design Goals

1. **Strict UI/Core Decoupling:** Native UIs (`WinUI 3` on Windows, `GTK4 + Libadwaita` on Linux) contain zero networking or cryptographic file-handling code.
2. **Multi-Client & Crash Resilience:** Closing or restarting the UI never interrupts active transfers. Upon reconnect, the UI hydrates current device and transfer state via `devices.list` and `transfer.list`.
3. **Authenticated & Least-Privilege:** No unauthenticated local user or untrusted local process may inspect transfers, alter trust settings, or shut down the daemon.

---

## 2. Transport & Endpoint Addressing

### 2.1 Windows — Named Pipes
- **Pipe Path:** `\\.\pipe\DropZone.Daemon.<USER_SID>`
- **Access Control (SDDL):** Discretionary ACL granting `GENERIC_READ | GENERIC_WRITE` **exclusively** to the current user's SID (`SY` / `Owner SID`), denying `Everyone`, `NETWORK`, and other local users.
- **Defense-in-Depth Token:** Upon startup, the daemon generates a 32-byte cryptographically random IPC session token and stores it DPAPI-encrypted (or ACL-protected `0600` in `%LOCALAPPDATA%\DropZone\ipc.token`). The UI client MUST present this token in `auth.hello` as its first IPC request.

### 2.2 Linux — Unix Domain Sockets
- **Socket Path:** `$XDG_RUNTIME_DIR/dropzone/daemon.sock` (fallback `/tmp/dropzone-$UID/daemon.sock` only if `XDG_RUNTIME_DIR` is unset, verified to be owned by `$UID` with `0700` mode).
- **Filesystem Permissions:** Directory mode `0700`; socket mode `0600`.
- **Kernel Peer Authentication:** On `accept()`, the daemon calls `getsockopt(fd, SOL_SOCKET, SO_PEERCRED, ...)` and immediately closes any connection where `cred.uid != os.Getuid()`.
- **Defense-in-Depth Token:** Daemon also writes a `0600` random 32-byte hex token to `$XDG_RUNTIME_DIR/dropzone/ipc.token` verified during `auth.hello`.

---

## 3. Wire Framing & Envelope

All IPC messages use **4-byte big-endian unsigned integer length prefix** + **UTF-8 JSON payload**.

- **Maximum frame size:** `4 MiB` (`4,194,304` bytes). Frames exceeding this limit cause immediate connection termination.
- **Message Format:** JSON-RPC 2.0–style request, response, and asynchronous server notification objects.

### 3.1 Request
```json
{
  "jsonrpc": "2.0",
  "id": "req-001",
  "method": "transfer.send",
  "params": {
    "target_device_id": "a1b2c3...64hex",
    "paths": ["C:\\Users\\Alice\\Photos\\trip.jpg"]
  }
}
```

### 3.2 Response (Success / Error)
```json
{
  "jsonrpc": "2.0",
  "id": "req-001",
  "result": {
    "transfer_id": "9f8e7d6c-5b4a-3210-fedc-ba9876543210"
  }
}
```
```json
{
  "jsonrpc": "2.0",
  "id": "req-001",
  "error": {
    "code": "ERR_DEVICE_UNAVAILABLE",
    "message": "Target device is no longer reachable on the local network."
  }
}
```

### 3.3 Asynchronous Event Notification (Daemon → UI)
Notifications omit `id`:
```json
{
  "jsonrpc": "2.0",
  "method": "transfer.progress",
  "params": {
    "transfer_id": "9f8e7d6c-5b4a-3210-fedc-ba9876543210",
    "bytes_transferred": 52428800,
    "total_bytes": 104857600,
    "speed_bytes_per_sec": 31457280,
    "eta_seconds": 2,
    "current_file": "trip.jpg"
  }
}
```

---

## 4. IPC Method Catalog

### 4.1 Authentication & Lifecycle
| Method | Params | Result / Purpose |
|---|---|---|
| `auth.hello` | `{ "token": string, "client_name": string, "ipc_version": 1 }` | Authenticates IPC client; returns `{ "daemon_version": string, "device_id": string, "fingerprint": string }`. Must be first call. |
| `daemon.status` | `{}` | Returns `{ "uptime_sec": int, "discovery_active": bool, "active_transfers": int, "listen_port": int }`. |
| `daemon.shutdown` | `{ "force": bool }` | Gracefully shuts down the background daemon (cancels/persists active transfers cleanly and removes socket/pipe). |

### 4.2 Discovery & Device Registry
| Method | Params | Result / Purpose |
|---|---|---|
| `discovery.start` | `{ "mode": "active" \| "passive" }` | Starts BLE + mDNS discovery advertising and browsing. |
| `discovery.stop` | `{}` | Stops active scanning (may keep passive visibility if configured). |
| `devices.list` | `{}` | Returns full array of currently known `DeviceSummary` objects. |
| `devices.capabilities` | `{ "device_id": string }` | Returns detailed capability, transport endpoints, and trust status for one peer. |

### 4.3 Transfers
| Method | Params | Result / Purpose |
|---|---|---|
| `transfer.send` | `{ "target_device_id": string, "paths": string[] }` | Initiates file/folder transfer; validates paths exist locally; returns `{ "transfer_id": string }`. |
| `transfer.accept` | `{ "transfer_id": string, "save_dir": string? }` | Approves an incoming pending transfer request (optional per-transfer directory override). |
| `transfer.reject` | `{ "transfer_id": string, "reason": "declined" \| "busy" }` | Rejects an incoming pending transfer request. |
| `transfer.pause` | `{ "transfer_id": string }` | Pauses an active transfer while preserving chunk state. |
| `transfer.resume` | `{ "transfer_id": string }` | Resumes a paused or interrupted transfer. |
| `transfer.cancel` | `{ "transfer_id": string }` | Cancels a transfer and deletes incomplete `.dropzone-part-*` files. |
| `transfer.list` | `{ "include_completed": bool }` | Lists active, pending, paused, and optionally recent completed transfers. |
| `transfer.history` | `{ "limit": int, "offset": int }` | Returns persisted historical transfer records. |

### 4.4 Settings & Device Trust
| Method | Params | Result / Purpose |
|---|---|---|
| `settings.get` | `{}` | Returns `device_name`, `visibility` (`hidden` \| `everyone` \| `trusted_only`), `download_dir`, `auto_start`, `auto_accept_trusted` (default `false`). |
| `settings.update` | Partial settings object | Validates and persists settings; triggers mDNS/BLE advertisement refresh if name or visibility changed. |
| `trust.list` | `{}` | Lists trusted devices (`device_id`, `display_name`, `fingerprint`, `trusted_at`, `auto_accept`). |
| `trust.add` | `{ "device_id": string, "auto_accept": bool }` | Marks a verified device as trusted. |
| `trust.remove` | `{ "device_id": string }` | Revokes trust for a device. |

---

## 5. Asynchronous Events (Daemon → UI)

| Event Method | Trigger | Payload Summary |
|---|---|---|
| `device.discovered` | New deduplicated device enters registry | Full `DeviceSummary` |
| `device.updated` | Device state, name, or transport sources updated | Full `DeviceSummary` |
| `device.lost` | Device TTL expired or goodbye received | `{ "device_id": string }` |
| `transfer.incoming` | Authenticated peer requests transfer | `{ "transfer_id", "sender", "files", "total_size", "requires_approval" }` |
| `transfer.progress` | Throttled progress tick (max 10 Hz per transfer) | Bytes, total, speed, ETA, per-file progress |
| `transfer.state_changed` | State transitions (`pending_approval`, `connecting`, `transferring`, `paused`, `completed`, `failed`, `cancelled`, `declined`) | `{ "transfer_id", "state", "error_code"?, "user_message"? }` |
| `daemon.error` | Non-fatal subsystem warning (e.g., Bluetooth adapter disabled) | `{ "subsystem", "code", "user_message" }` |

---

## 6. IPC Security Rules

1. Any request other than `auth.hello` received before authentication returns `ERR_UNAUTHORIZED` and closes the socket/pipe.
2. `settings.update` rejects symlinked or non-writable `download_dir` paths.
3. `transfer.send` resolves canonical paths in the daemon and rejects unreadable files before initiating network contact.
4. Multiple UI instances (e.g., main window + tray helper) may connect concurrently; state mutations are serialized inside the Go daemon and broadcast to all authenticated IPC subscribers.
