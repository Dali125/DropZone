# DropZone Security Model

**Baseline Identity Algorithm:** ECDSA P-256 (`secp256r1`) with SHA-256  
**Transport Security:** Mutual TLS 1.3 (`TLS_AES_256_GCM_SHA384` / `TLS_CHACHA20_POLY1305_SHA256`)  
**Trust Model:** Explicit Trust-On-First-Use (TOFU) with user approval; never silent nearby trust

---

## 1. Device Identity & Key Management

### 1.1 Identity Derivation
- Each installation generates an asymmetric **ECDSA P-256** keypair (`secp256r1`).
- **Rationale for P-256 over Ed25519:** Hardware-backed **Android Keystore** (StrongBox/TEE) supports P-256 across Android 6.0+ (API 23+), whereas Android Keystore Ed25519 arrived only in API 33; Windows CNG/DPAPI and future Apple Secure Enclave also support P-256 natively.
- **Canonical `device_id`:** `base64url_nopad(SHA-256(DER_SubjectPublicKeyInfo))` (43 ASCII characters, 256 bits).
- **Human-Verifiable Safety Fingerprint:** First 8 bytes of `SHA-256(DER_SPKI)` formatted as 4-char uppercase hex groups (e.g., `A9F3-21C8-7E04-55D1`) for optional out-of-band visual verification.
- Human-readable `device_name` is **never** used for identity or authorization decisions.

### 1.2 Platform Key Storage

| Platform | Protected Key Storage | Fallback / Notes |
|---|---|---|
| **Android** | Android Keystore (`KeyGenParameterSpec` with `DIGEST_NONE` + `DIGEST_SHA256`, hardware-backed TEE/StrongBox when available) | `DIGEST_NONE` is required by Conscrypt TLS 1.3 `CertificateVerify` (`NONEwithECDSA`); private key never leaves Keystore. |
| **Windows** | Windows CNG (`NCrypt` Software/TPM Key Storage Provider) or DPAPI-encrypted PKCS#8 key in `%LOCALAPPDATA%\DropZone\identity.key.dpapi` (`ACL` owner-only) | DPAPI binds decryption to current Windows user + machine profile. |
| **Linux** | Secret Service D-Bus (`libsecret` / GNOME Keyring) wrapping private key, or XDG state file (`$XDG_STATE_HOME/dropzone/identity.key`) | Documented headless/no-keyring fallback: `0700` dir + `0600` key file owned by `$UID`. |
| **macOS (Future)** | Apple Keychain / Secure Enclave | P-256 compatible without protocol changes. |

### 1.3 Key Rotation Strategy
- Identity keys support explicit user-triggered or scheduled rotation (e.g., annual or after suspected compromise).
- When rotating from `K_old` to `K_new`, the device generates a signed `KEY_ROTATION` attestation:
  `Sign(K_old, "DROPZONE-KEY-ROTATE-V1" || SPKI(K_new) || timestamp_ms || rotation_seq)`.
- Peers holding `device_id(K_old)` in their Trust Store verify the chain signature, update the pinned public key to `K_new`, and log the rotation event. Without a valid signature from `K_old`, a changed key triggers an explicit **Identity Changed Warning** and strips trusted auto-accept status.

---

## 2. TLS 1.3 Authentication & Channel Binding

### 2.1 Certificate Model
- DropZone does **not** use public CAs. Each peer generates an X.509 certificate wrapping its long-term identity public key (`SubjectPublicKeyInfo`), marked with Extended Key Usage (`serverAuth`, `clientAuth`) and valid locally.
- During the TLS 1.3 handshake (`RequireAndVerifyClientCert` on server; custom `VerifyPeerCertificate` on client):
  1. TLS 1.3 natively verifies the peer possesses the private key via `CertificateVerify` (with ECDHE forward secrecy).
  2. Both peers extract `peer_spki` from the verified leaf certificate and compute `peer_device_id = base64url(SHA-256(peer_spki))`.
  3. **A successful TLS 1.3 handshake proves key possession—NOT user trust.**

### 2.2 TLS Channel Binding & Replay Protection
To prevent cross-protocol or relay attacks, `HELLO` and `HELLO_ACK` exchange a 32-byte random `nonce` plus a cryptographic TLS channel-binding proof (`tls_binding`), supporting two interoperable modes:
- **Mode A (`exporter:<b64url>`, RFC 8446 TLS Exporter):** Preferred when supported by the TLS stack (`Go`, `Android 14+`):
  - `exporter_secret = TLS-Exporter("EXPORTER-DropZone-Auth-v1", "", 32)`
  - `tls_binding = "exporter:" + base64url(HMAC-SHA256(exporter_secret, labelPrefix || "|" || device_id || "|" || nonce))`
- **Mode B (`certsig:<b64url>`, Certificate-Bound ECDSA Signature):** Used when public SDK TLS stacks (e.g., Android API 26–33 `SSLSocket`) do not expose RFC 8446 `ExportKeyingMaterial`:
  - `msg = "DROPZONE-CERTBIND-V1|" + labelPrefix + "|" + hex(SHA-256(signerCertDER)) + "|" + hex(SHA-256(verifierCertDER)) + "|" + device_id + "|" + nonce`
  - `tls_binding = "certsig:" + base64url(ECDSA_Sign_ASN1(identityPrivKey, SHA-256(msg)))`
- Each daemon maintains a sliding 5-minute `(peer_device_id, nonce)` replay cache and enforces session idle timeout (`60s` when no transfer is active) and max session lifetime (`24h`).

---

## 3. Authorization & Trust Policy

1. **Unknown Peers:** All incoming `TRANSFER_REQUEST` messages from peers not in the local Trust Store MUST block in `PENDING_APPROVAL` and present an interactive prompt showing:
   - Sender display name + device type/OS
   - Short safety fingerprint (`A9F3-21C8-...`)
   - File count, total size, and sanitized file list
2. **Trusted Peers:** Users may explicitly save a peer as Trusted after verifying it.
   - **Auto-accept is disabled by default** even for trusted peers; users must opt in per device (`auto_accept: true`).
3. **Visibility Modes:**
   - `hidden`: Neither BLE advertising nor mDNS announcing; inbound connections rejected.
   - `trusted_only`: Responds/accepts connections only from pinned `device_id`s; unknown connection requests rejected before manifest evaluation.
   - `everyone` (nearby): Discoverable via BLE/mDNS; unknown senders still require explicit per-transfer approval.

---

## 4. Threat Mitigations & Input Hardening

| Threat | Mitigation |
|---|---|
| **Path Traversal (`../../etc/cron.d`, `C:\...`)** | Strict segment validation in `TRANSFER_PROTOCOL.md`; reject absolute paths, `..`, drive letters, UNC prefixes, NUL bytes, control chars, and Windows reserved device names; verify resolved canonical destination path remains strictly inside `download_dir` with `O_NOFOLLOW` / symlink rejection. |
| **Malicious / Oversized Frames (OOM DoS)** | Fixed 16-byte binary header validates `Magic`, `WireVersion`, and `PayloadLength <= 1 MiB` (`CONTROL`) or `4 MiB` (`CHUNK_DATA`) before buffer allocation. |
| **Connection Flooding / Brute Force** | Max `16` concurrent inbound sockets, max `4` per source IP, `5s` handshake timeout, exponential backoff / `ERR_RATE_LIMITED` after repeated rejections. |
| **Corrupted or Tampered Chunks** | TLS 1.3 AEAD per-record + per-chunk `SHA-256` before disk write + full-file `SHA-256` before atomic rename. |
| **Incomplete / Poisoned Files** | Written exclusively to `.dropzone-part-*` staging files; never visible in destination folder until final hash passes; deleted on cancel. |
| **Automatic Execution** | Received files are never launched, opened, or marked executable automatically (`chmod` excludes `+x` on POSIX). |
| **Unauthorized Local Control** | Windows Named Pipe owner-only SDDL + random token; Linux UDS `0600` + `SO_PEERCRED` UID check + random token. |
