# DropZone File Transfer Protocol Specification

**Strategy:** Bounded-memory chunked streaming over TLS 1.3 binary frames  
**Integrity:** Per-chunk SHA-256 + Full-file SHA-256  
**Finalization:** Temporary staging file + atomic rename

---

## 1. Transfer Lifecycle Overview

```text
Sender                                          Receiver
  │                                                │
  ├─── CONTROL: TRANSFER_REQUEST (manifest) ──────►│ Validate manifest + disk space
  │                                                │ Prompt user (if untrusted/auto-accept off)
  │◄── CONTROL: TRANSFER_RESPONSE (accept/resume) ─┤ Create .dropzone-part-* temp files
  │                                                │
  ├─── CHUNK_DATA (stream, chunk 0..k) ───────────►│ Verify chunk SHA-256, write at offset
  │◄── CONTROL: CHUNK_ACK (sliding window) ────────┤ Persist verified chunk bitmap
  │                                                │
  │                   ...                          │
  │                                                │
  │◄── CONTROL: FILE_COMPLETE (full SHA-256 ok) ───┤ Verify full SHA-256, atomic rename
  │◄── CONTROL: TRANSFER_COMPLETE ─────────────────┤ Update history, emit notification
```

---

## 2. Manifest (`TRANSFER_REQUEST`)

Every transfer begins with a `TRANSFER_REQUEST` control message:

```json
{
  "transfer_id": "019376a0-8f12-7000-8000-000000000099",
  "sender_device_id": "b64url_sender_id",
  "recipient_device_id": "b64url_recipient_id",
  "protocol_version": 1,
  "chunk_size": 262144,
  "total_bytes": 104857600,
  "file_count": 2,
  "options": {
    "allow_resume": true,
    "conflict_policy": "auto_rename"
  },
  "files": [
    {
      "file_id": 1,
      "rel_path": "Trip/IMG_001.jpg",
      "size": 4194304,
      "mime_type": "image/jpeg",
      "sha256": "hex_64_chars",
      "chunk_count": 16,
      "mtime_ms": 1795900000000
    }
  ]
}
```

### 2.1 Mandatory Receiver Manifest Validation
Before notifying the user or allocating disk files, the receiver MUST validate:
1. `sender_device_id` matches the authenticated TLS peer identity, and `recipient_device_id` matches local `device_id`.
2. `chunk_size` is within `[65536, 1048576]` (64 KiB – 1 MiB; default `262144` = 256 KiB).
3. `file_count` matches `len(files)` (and <= `10,000` files per manifest; prevents metadata DoS).
4. `total_bytes == sum(file.size)` and `file.chunk_count == ceil(file.size / chunk_size)` (`0` byte files have `chunk_count = 0` and empty-file SHA-256 `e3b0c44...`).
5. **Path Sanitization:** Every `rel_path` MUST be normalized with `/` separators and rejected (`ERR_INVALID_MANIFEST`) if it contains:
   - Leading `/` or `\` or Windows drive prefix (`C:`) or UNC prefix (`\\`).
   - Any `.` or `..` path segment.
   - Null bytes (`\x00`), control characters (`< 0x20`), or trailing spaces/dots on segments.
   - Windows reserved filenames (`CON`, `PRN`, `AUX`, `NUL`, `COM1`–`COM9`, `LPT1`–`LPT9`, case-insensitive, with or without extension).
6. **Storage Check:** Available free disk space on the target volume MUST be `>= remaining_bytes + 64 MiB` safety margin; otherwise reply `TRANSFER_RESPONSE` rejected with `ERR_INSUFFICIENT_STORAGE`.

---

## 3. Approval & Resume Negotiation (`TRANSFER_RESPONSE`)

- **Unknown Device:** Receiver MUST hold in `PENDING_APPROVAL` and show sender display name, device type, short safety fingerprint, file count, total size, and file list to the user. Auto-accept is **disabled by default**.
- **Trusted Device:** Follows user setting (`auto_accept_trusted` defaults to `false`; only auto-accepts if explicitly enabled by the user for that specific trusted peer).

```json
{
  "transfer_id": "019376a0-8f12-7000-8000-000000000099",
  "accepted": true,
  "error_code": "",
  "resume_state": [
    {
      "file_id": 1,
      "verified_chunks": [0, 1, 2, 3]
    }
  ]
}
```

For large chunk counts, `verified_chunks` may be encoded as compact range pairs `[[0, 1023], [1025, 2047]]` or a base64 RLE bitmap to keep `TRANSFER_RESPONSE` well under the `1 MiB` control limit.

---

## 4. Binary Chunk Frame (`FrameType = 0x02`)

```text
+--------------------+------------------+---------------------+------------------+------------------------+---------------------+
| transfer_id (16 B) | file_id (4 B BE) | chunk_index (4B BE) | data_len (4B BE) | chunk_sha256 (32 B)    | raw bytes (data_len)|
+--------------------+------------------+---------------------+------------------+------------------------+---------------------+
```

- **Header inside payload:** `16 + 4 + 4 + 4 + 32 = 60 bytes`, followed immediately by `data_len` raw file bytes.
- **Memory Bounds:** Sender reads directly from file stream into a pooled `chunk_size` buffer, computes chunk SHA-256, and writes the frame. Receiver reads into a pooled buffer, verifies `SHA-256(raw_bytes) == chunk_sha256` **before** writing at `offset = chunk_index * chunk_size` in `.dropzone-part-<transfer_id>-<file_id>`.
- **Zero-Byte Files:** Have `chunk_count = 0`; created/verified directly during finalization without `CHUNK_DATA` frames.

---

## 5. Sliding-Window Acknowledgements & Flow Control

- Sender maintains an in-flight window (default `8` unacknowledged chunks = `2 MiB` at `256 KiB` chunk size), preventing TCP bufferbloat and bounding RAM.
- Receiver sends `CHUNK_ACK` every `4` verified chunks or every `250 ms` (whichever comes first):
  ```json
  {
    "transfer_id": "...",
    "file_id": 1,
    "acked_ranges": [[0, 15]]
  }
  ```
- Receiver persists updated chunk bitmaps to its local `SQLite` / WAL transfer store atomically or on checkpoint intervals (`every 16 chunks` or `1s`, plus immediately on `PAUSE` / disconnect).

---

## 6. Pause, Resume, Cancel & Retry

- **`PAUSE`:** Either side sends `TRANSFER_CONTROL { "action": "pause" }`. Sender stops transmitting new chunks; receiver flushes dirty buffers, persists bitmap, and keeps `.dropzone-part-*` files intact.
- **`RESUME`:** Initiated by user or automatic reconnect recovery. Re-establishes TLS + `HELLO`, re-sends `TRANSFER_REQUEST` (or `TRANSFER_CONTROL { "action": "resume" }`) using the same `transfer_id`; receiver replies with verified chunk bitmap so **already verified chunks are never retransmitted**.
- **`CANCEL`:** Either side sends `TRANSFER_CONTROL { "action": "cancel" }`. Both sides abort streams, mark transfer `CANCELLED`, and receiver immediately deletes all `.dropzone-part-*` temporary files.

---

## 7. Atomic Finalization & Duplicate Filename Handling

When all chunks `0 .. chunk_count - 1` of a file are verified:

1. Receiver flushes and syncs the `.dropzone-part-*` file, re-reads it sequentially (bounded 256 KiB buffer) to compute full-file `SHA-256` (if not already computed incrementally in order), and verifies equality against `manifest.files[i].sha256`.
2. If hash mismatches -> send `ERROR(ERR_HASH_MISMATCH)`, do **not** publish incomplete file.
3. Resolve destination collision (`auto_rename` default): if `photo.jpg` exists, pick `photo (1).jpg`, `photo (2).jpg`, etc.
4. Atomically move/rename `.dropzone-part-*` to final path (on Android SAF: write into `DocumentFile` target or promote via `Pending` `MediaStore` / SAF stream; never mark `FILE_COMPLETE` until destination write succeeds).
5. Send `FILE_COMPLETE` and, after the final file, `TRANSFER_COMPLETE`.
6. **Never execute received files automatically.**
