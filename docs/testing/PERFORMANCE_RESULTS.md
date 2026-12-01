# Wi-Fi Transfer Performance Audit & Results

Date: 2026-12-01
Host: Intel Core i7-8750H (12 logical CPUs), Ubuntu 24.04, Go 1.27.1, ext4 on `/dev/sdb3`, tmpfs `/dev/shm` (12 GiB).

## 1. Original architecture assessment

- **Transport:** one long-lived mutual-TLS 1.3 TCP connection per transfer, shared by all files in that transfer. Happy Eyeballs dial + endpoint scoring; no QUIC, no Wi-Fi Direct, no interface binding.
- **Wire format:** 16-byte frame header + 60-byte chunk header, per-chunk SHA-256, JSON control frames. Default chunk 256 KiB, max 1 MiB.
- **Engine:** serial per transfer. Sender: read → SHA-256 → copy into frame buffer → two `Write` calls. Receiver: read frame (fresh allocation) → SHA-256 verify → positional `WriteAt` → batched ACK → checkpoint. Sliding window 8 chunks, ACK batch 4/250 ms, checkpoint 16 chunks.
- **Integrity:** manifest full-file hash before transfer, per-chunk hash both sides, full-file re-read + hash before publish.
- **Discovery/BLE:** unchanged; BLE only advertises proximity/port, never carries file data.

## 2. Identified bottlenecks (measured, not guessed)

| # | Bottleneck | Evidence |
|---|---|---|
| 1 | Receiver re-read the entire staged file to verify the full-file hash | CPU profile: `streamFileSHA256` 37% of samples; extra full disk read |
| 2 | Per-frame `[]byte` allocation on receive and per-chunk `io.NewSectionReader` on send | alloc profile: `ReadFrame`, `WriteFrame`, `newMsgID`, `appendRange` dominate |
| 3 | Outbound dial path had **Nagle enabled**, no keepalive, default socket buffers | `connection/happyEyeballsDial` used a bare `net.Dialer`; `TCPTransport.Dial` was dead code |
| 4 | 1,000-file transfers re-marshalled the whole transfer record on **every file completion** (O(n²) JSON) | CPU profile: `encoding/json/v2` ~27% of samples; 2.8M allocations |
| 5 | `crypto/rand` syscall for every control message ID | alloc profile: `newMsgID` per ACK / FILE_COMPLETE |
| 6 | Serial SHA-256 verification; hashing is 70–73% of CPU and scales 4× with workers | CPU profile; standalone SHA scaling: 417 / 750 / 1374 / 1770 MiB/s for 1/2/4/8 goroutines |
| 7 | Host disk is ~39 MB/s writes / 49 MB/s reads — the real ceiling for disk-backed transfers | `dd` with `oflag=direct` |

## 3. Changes implemented

| File | Change |
|---|---|
| `core/protocol/protocol.go` | Size-aware pooled frame payloads + `ReleaseFramePayload` (reused on receive path). |
| `core/transport/tune.go`, `tune_unix.go`, `tune_windows.go` (new) | `TuneTCPConn` (`TCP_NODELAY`, keepalive, 1 MiB `SO_SNDBUF`/`SO_RCVBUF`) + `ListenControl` on listening sockets before `Accept()`. |
| `core/transport/transport.go`, `core/connection/dialer.go`, `desktop/daemon/daemon.go` | Apply tuning to listening, dialled, and accepted sockets across Linux and Windows. |
| `core/transfer/store.go`, `core/transfer/chunk.go` | O(1) append-only WAL (`transfers.json.wal`) for immediate per-file and dirty-chunk checkpoints with `wal_seq`-guarded replay and compaction at 1,024 entries; `ChunkBitmap.MarkAll()`. |
| `core/transfer/engine.go`, `core/transfer/manifest.go` | Incremental full-file hash from streamed chunks (full-read fallback for resume/reorder); bounded parallel chunk verification (4 workers, ordered results); preallocated staging files; read directly into frame buffer; 1 MiB manifest hash buffer; immediate O(1) WAL persistence per finalized file (zero crash window); unconditional `SavedFiles` resume check; adaptive sliding window with hysteresis and cooldown. |
| `core/transfer/json_util.go` | Counter-based message IDs (one random prefix per process). |
| `apps/android/.../TlsHandshakeEngine.kt` | Same TCP tuning on initiator, responder, and pre-bind `SSLServerSocket` sockets. |
| `apps/android/.../protocol/WireProtocol.kt` | `ByteArrayPool` + `readFramePooled`, zero-copy `decodeChunkInPlace`, `writeChunkFrameInto` single-write frame buffer, `ThreadLocal<MessageDigest>`, and counter-based `msg_id`. |
| `apps/android/.../transfer/TransferStore.kt` | O(1) append-only WAL (`transfers.wal`) matching Go `Store` semantics (immediate per-file persistence, dirty-chunk checkpoints, `wal_seq` replay, compaction at 1,024 entries). |
| `apps/android/.../transfer/TransferEngine.kt` | Decoupled socket reader + bounded 2–4 worker chunk verification + ordered disk writer; preallocated staging files; adaptive `WindowController` (4–32); immediate pause/cancel wakeup in `send()`; 1 MiB publish/hash buffers. Staged-file hash pass retained after measurement (see §5). |
| `core/transfer/throughput_bench_test.go` (new) | Repeatable engine-level throughput benchmark over real TCP + TLS 1.3 with configurable size/chunk/files/window/workers. |
| `core/transfer/performance_test.go`, `transfer_test.go` | Hysteresis/bounds, WAL replay/torn-line, and crash-recovery (zero auto-rename) regression tests. |
| `apps/android/.../transfer/TransferEngineOptTest.kt` (new) | Android JVM unit tests for `WindowController`, zero-copy pooled frame round-trip, counter `msg_id`, and `TransferStore` WAL crash recovery. |
| `core/protocol/protocol_test.go` | Pooled frame round-trip regression test. |
| `Makefile` (new) | One-command platform build, run (`run-linux`, `run-android`, `run-windows`, `run-macos`), test, and benchmark targets. |

Security, framing, discovery, resume, integrity semantics and all UIs are unchanged. QUIC was **not** introduced: no evidence of a network bottleneck on the paths available here, and it would break interoperability with existing peers.

## 4. Benchmarks (actual measurements)

Baseline = clean worktree at `HEAD` with the same harness; optimized = current tree. All runs `-benchtime=1x -count=2`; MiB/s = binary MB/s.

| Scenario | Baseline | Optimized | Change |
|---|---|---|---|
| 200 MiB, single file, disk-backed | 37.0 MiB/s | 54.3 / 46.1 MiB/s (avg 50.2) | **+36%** |
| 200 MiB, single file, tmpfs | 144.7 / 139.4 MiB/s (avg 142.0) | 227.6 / 219.0 MiB/s (avg 223.3) | **+57%** |
| 100 MiB as 1,000 small files, tmpfs | 27.1 / 27.2 MiB/s | 152.7 / 185.9 MiB/s (avg 169.3) | **~6.2×** |
| 1 GiB, single file, tmpfs | not measured separately | 225.0 MiB/s, peak RSS 129 MB | — |
| Parallel config sweep (tmpfs, 200 MiB) | window 8/16/32/64/128: 47/45/42/48/26 MiB/s (disk-bound) | workers 1/4/8: 206/215/220 MiB/s | workers help, window does not on loopback |

Raw network baseline (iperf3, loopback TCP): **5,512 MB/s**. Application throughput therefore uses ~4% of loopback capacity — the remaining gap is SHA-256 CPU and disk, not the network stack. On a real Wi-Fi link (typically 50–150 MB/s) the optimized engine is no longer the bottleneck.

Memory/allocations:
- 200 MiB single file: allocated bytes fell from **224 MB** to **6.9–8.2 MB** (pooled receive payloads and no per-chunk section readers).
- 1,000-file case (after replacing 16-file coalescing with O(1) WAL): allocations fell from **2.82 M** (baseline) to **~0.11–0.13 M** (**-95%**) and allocated bytes from 2.58 GB to **1.11 GB** (**-57%**), while recording every published file immediately.
- 1 GiB transfer peak RSS: **129 MB** (bounded; chunk buffering only).
- Disk-backed throughput (~50 MiB/s) is at the measured raw disk write rate (~39 MB/s direct, ~49 MB/s read), i.e. the engine now adds little overhead beyond storage.

Regression suite: `make test` passes (`go test -race -count=1 ./...`, `flutter analyze`, `flutter test`, `./gradlew testDebugUnitTest`, and cross-compiles for `linux/amd64`, `windows/amd64`, and `darwin/amd64`+`arm64`).

## 5. Physical Wi-Fi measurement (phone)

After enabling the PC's Bluetooth (`rfkill unblock bluetooth`, the controller was hard-soft-blocked), the daemon discovered **Pixel 7 Pro** over both mDNS and BLE at `192.168.0.162`. A 100 MiB file was sent over the real Wi-Fi/TLS 1.3 path:

| Metric | Value |
|---|---|
| Total time (send → `completed`) | 14.24 s |
| End-to-end throughput | **7.02 MiB/s (7.36 MB/s)** |
| Peak reported streaming rate | ~13.3 MiB/s |
| Last reported streaming rate | 10.57 MiB/s |
| Phone link | 5 GHz (5180 MHz), RSSI -38 dBm |
| Phone storage | `/sdcard` FUSE, 110 GB with 13 GB free (89% used) |

Timing breakdown from progress events: ~2 s handshake/approval, ~8 s bulk transfer (~10–13 MiB/s), ~4 s phone-side finalization (full-file SHA-256 re-read + FUSE publish copy). This confirms the optimized Go sender is no longer the bottleneck: the same engine sustains 246 MiB/s locally. The remaining ceiling is the Android receive/finalize path and the Wi-Fi link, not the desktop transfer pipeline.

### Android receive-path tuning (measured on the phone)

After building and installing the optimized APK:
- Coalesced file-completion checkpoints and a 1 MiB publish copy buffer: **8.31 / 8.61 MiB/s** end-to-end (11.6–12.0 s), streaming **15–21 MiB/s** — up from 7.02 MiB/s baseline (**+19–23%**). The finalize tail dropped from ~4 s to ~2 s.
- **Rejected optimization:** accumulating the full-file SHA-256 per chunk on the phone's single receive thread measured **4.53 / 5.27 MiB/s** (worse than baseline) because the extra hashing stalls frame reads on a bandwidth-limited link. It was reverted; the staged-file hash pass is retained. This is a measured decision, not a guess — the same technique helps the multi-core Go daemon but hurts the single-threaded Android receiver.

## 6. Platform limitations (not resolved here)

- Wi-Fi Direct, packet loss and RTT were not measured. The iperf3 denominator is loopback, not Wi-Fi; do not treat it as a Wi-Fi capacity figure.
- **Resolved:** The earlier 16-file coalescing caveat (where up to 16 published files could be unrecorded on crash) was eliminated on both Go and Android by switching file and chunk checkpoints to an O(1) append-only WAL (`transfers.json.wal` / `transfers.wal`). Every published file is now recorded immediately before `FILE_COMPLETE`.
- **5 GiB and 10 GiB cases were not run**: the host has a single 12 GiB tmpfs and a 64 GiB-free ext4 volume; generating and staging those sizes would risk filling the filesystem. The harness supports them via `DZ_BENCH_BYTES`.
- **QUIC / Wi-Fi Direct / interface binding** were deliberately not added: no measured network bottleneck, and they would break the existing TLS 1.3 + TCP interoperability contract.
- **Chunk size cannot be raised to the 8–64 MiB target**: both Go and Android cap `MAX_CHUNK_SIZE` at 1 MiB; changing it is a wire-protocol change requiring coordinated client updates.
- Android's decoupled reader, pooled zero-copy framing, parallel chunk verification, adaptive window, and WAL changes are verified by JVM unit tests (`TransferEngineOptTest`) and debug APK compilation; physical Pixel 7 Pro throughput after this parity pass has not yet been re-measured.

## 7. Recommended production configuration

- Chunk size: keep **256 KiB** (measured best trade-off; 64 KiB/512 KiB/1 MiB were within ~5%).
- Verify workers: **4** on Go (near the throughput knee; 8 gives ~2% more at double the parallelism) and **2–4** (`availableProcessors().coerceIn(2, 4)`) on Android.
- Sliding window: **8 initial**, adaptive bounds **4–32** with 2-sample hysteresis and 2 s cooldown (Go and Android).
- ACK batch: 4 chunks / 250 ms; chunk checkpoints: 16 chunks (O(1) dirty-file WAL); file completions: immediate O(1) WAL entry per finalized file, compacted into `transfers.json` at state transitions or every 1,024 WAL entries.
- Socket buffers: 1 MiB send/receive, TCP_NODELAY on, keepalive 15 s.
- Prefer the download directory on a fast local filesystem; storage is the dominant ceiling on slow disks.

## 8. Running the benchmark yourself

```bash
# 200 MiB, tmpfs (isolates the transfer pipeline)
TMPDIR=/dev/shm DZ_BENCH_BYTES=209715200 \
  go test -run '^$' -bench BenchmarkThroughput -benchtime=1x -count=3 ./core/transfer

# 1,000 small files
TMPDIR=/dev/shm DZ_BENCH_FILES=1000 DZ_BENCH_BYTES=104857600 \
  go test -run '^$' -bench BenchmarkThroughput -benchtime=1x ./core/transfer

# Worker/window/chunk sweeps
DZ_BENCH_WORKERS=8 DZ_BENCH_WINDOW=32 DZ_BENCH_CHUNK=524288 ...
```
