# DropZone Wire Protocol Specification

**Protocol Identifier:** `dropzone/1`  
**Protocol Version:** `1` (minimum supported `1`, maximum supported `1`)  
**Default Transport Port:** TCP `53319` (ephemeral fallback if occupied; authoritative port always advertised in mDNS SRV / BLE GATT)  
**Encryption:** Mandatory Mutual TLS 1.3 (RFC 8446)

---

## 1. Design Principles

1. **OS-Neutral:** No Go-specific, Kotlin-specific, Windows-specific, or Android-specific data structures appear on the wire.
2. **Versioned from Day One:** Every TLS session begins with explicit version and capability negotiation before any application message is accepted.
3. **Bounded Memory & Stream Multiplexing:** Large binary file chunks are carried in length-bounded raw binary frames without base64 expansion or full-file buffering. Control frames (`PAUSE`, `CANCEL`, `ERROR`) interleave between chunks on `StreamID = 0`.

---

## 2. Binary Wire Frame Format

Once the TLS 1.3 handshake completes, every byte exchanged over the TLS stream belongs to a DropZone Frame.

### 2.1 Frame Header (16 Bytes Fixed, Big-Endian / Network Byte Order)

```text
 0                   1                   2                   3
 0 1 2 3 4 5 6 7 8 9 0 1 2 3 4 5 6 7 8 9 0 1 2 3 4 5 6 7 8 9 0 1
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|         Magic (0x445A)        |  WireVer (1)  |   FrameType   |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|             Flags             |          StreamID (hi)        |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|         StreamID (lo)         |       PayloadLength (hi)      |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|       PayloadLength (lo)      |        Reserved (0x0000)      |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
```

Wait — byte offsets 0..15:
- **Bytes 0–1 (`Magic`):** `0x44 0x5A` (`"DZ"` ASCII). Connections receiving invalid magic MUST close immediately with `ERR_MALFORMED_FRAME`.
- **Byte 2 (`WireVersion`):** `0x01`.
- **Byte 3 (`FrameType`):**
  - `0x01` = `CONTROL` (UTF-8 JSON message envelope)
  - `0x02` = `CHUNK_DATA` (Binary chunk header + raw file payload; defined in `TRANSFER_PROTOCOL.md`)
  - `0x03` = `KEEPALIVE` (Empty or 8-byte monotonic ping timestamp; peer echoes with `ACK` flag)
- **Bytes 4–5 (`Flags`):** Bitmask (`0x0001` = `FLAG_ACK_REQUIRED` / `FLAG_KEEPALIVE_ACK`; all unknown reserved bits MUST be `0`).
- **Bytes 6–9 (`StreamID`):** `uint32`. `0` = session control stream; `1..N` = transfer stream channel.
- **Bytes 10–13 (`PayloadLength`):** `uint32` byte length of payload immediately following the 16-byte header.
  - **Hard Limits:**
    - `CONTROL` max `PayloadLength`: `1 MiB` (`1,048,576` bytes).
    - `CHUNK_DATA` max `PayloadLength`: `4 MiB` (`4,194,304` bytes).
    - `KEEPALIVE` max `PayloadLength`: `16` bytes.
    - Exceeding these limits MUST abort the frame read before allocation and close the connection.
- **Bytes 14–15 (`Reserved`):** `0x0000`.

---

## 3. Control Message Envelope (`FrameType = 0x01`)

Every `CONTROL` frame payload is a single UTF-8 JSON object:

```json
{
  "type": "HELLO",
  "msg_id": "019376a0-8f12-7000-8000-000000000001",
  "timestamp_ms": 1795903667000,
  "body": { }
}
```

Unknown JSON fields in `body` MUST be ignored for forward compatibility unless marked critical in a future version.

### 3.1 Message Types

| Message `type` | Phase | Direction | Summary |
|---|---|---|---|
| `HELLO` | Handshake | Initiator → Responder | Advertises protocol versions, device metadata, capabilities, random nonce, and TLS channel-binding proof. |
| `HELLO_ACK` | Handshake | Responder → Initiator | Selects negotiated `protocol_version`, confirms capabilities, echoes responder nonce and channel-binding proof. |
| `KEY_ROTATION` | Auth (Optional) | Either | Presents chained signature attesting key rotation from prior `device_id` to new public key. |
| `TRANSFER_REQUEST` | Transfer | Sender → Receiver | Full transfer manifest (`transfer_id`, files, sizes, hashes, chunk size). |
| `TRANSFER_RESPONSE` | Transfer | Receiver → Sender | Accept/reject decision + optional per-file `verified_chunks` resume map. |
| `CHUNK_ACK` | Transfer | Receiver → Sender | Sliding-window acknowledgement of verified chunk indices. |
| `FILE_COMPLETE` | Transfer | Receiver → Sender | Confirms full-file SHA-256 verification and atomic finalization. |
| `TRANSFER_CONTROL` | Transfer | Either | `PAUSE`, `RESUME`, or `CANCEL` for an active `transfer_id`. |
| `TRANSFER_COMPLETE` | Transfer | Receiver → Sender | Confirms all files finalized or reports partial failure. |
| `ERROR` | Any | Either | Typed protocol error with optional `transfer_id` and `fatal` boolean. |

---

## 4. Session Handshake & Version Negotiation

Immediately after TLS 1.3 succeeds, **both sides MUST exchange `HELLO` / `HELLO_ACK`** before any other `CONTROL` or `CHUNK_DATA` frame is processed (timeout: `5,000 ms`).

### 4.1 `HELLO` Body
```json
{
  "min_version": 1,
  "max_version": 1,
  "device_id": "b64url_sha256_of_spki",
  "device_name": "Pixel 8",
  "device_type": "phone",
  "os": "android",
  "capabilities": ["tcp_v1", "chunk_resume_v1", "folder_transfer_v1"],
  "nonce": "32_byte_random_base64url",
  "tls_binding": "32_byte_exporter_hmac_base64url"
}
```

### 4.2 `HELLO_ACK` Body
```json
{
  "selected_version": 1,
  "device_id": "b64url_sha256_of_spki",
  "device_name": "Ubuntu-Workstation",
  "device_type": "desktop",
  "os": "linux",
  "capabilities": ["tcp_v1", "chunk_resume_v1", "folder_transfer_v1"],
  "nonce": "32_byte_random_base64url",
  "tls_binding": "32_byte_exporter_hmac_base64url",
  "status": "ok"
}
```

### 4.3 Negotiation Rules
1. `selected_version = min(initiator.max_version, responder.max_version)`.
2. If `selected_version < initiator.min_version` or `selected_version < responder.min_version`, responder MUST send `ERROR` (`ERR_UNSUPPORTED_VERSION`, `fatal: true`) and close.
3. Both peers MUST verify that `HELLO.device_id` matches the `SHA-256` of the peer's X.509 `SubjectPublicKeyInfo` extracted from the TLS 1.3 handshake, and verify `tls_binding` (defined in `SECURITY_MODEL.md`).
4. Negotiated session capabilities equal the intersection of `initiator.capabilities` and `responder.capabilities`.

---

## 5. Canonical Typed Error Codes

| Code | Fatal | User-Facing Meaning |
|---|---|---|
| `ERR_MALFORMED_FRAME` | Yes | Protocol framing violation or oversized frame. |
| `ERR_UNSUPPORTED_VERSION` | Yes | Incompatible DropZone protocol version. |
| `ERR_AUTH_FAILED` | Yes | Identity or TLS channel-binding verification failed. |
| `ERR_RATE_LIMITED` | Yes | Too many requests or concurrent unauthenticated sessions. |
| `ERR_DEVICE_UNAVAILABLE` | Yes | Peer unreachable or session timed out. |
| `ERR_REJECTED_BY_USER` | No | Recipient declined the incoming transfer. |
| `ERR_INSUFFICIENT_STORAGE` | No | Recipient lacks disk space for the transfer. |
| `ERR_INVALID_MANIFEST` | No | Manifest failed schema, hash, or path sanitization checks. |
| `ERR_FILE_ACCESS` | No | Sender or receiver encountered a filesystem read/write error. |
| `ERR_HASH_MISMATCH` | No | Chunk or full-file SHA-256 verification failed. |
| `ERR_TRANSFER_CANCELLED` | No | Transfer cancelled by sender or recipient. |
| `ERR_UNSUPPORTED_TRANSPORT` | Yes | No mutually viable network path available. |
