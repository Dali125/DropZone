# DropZone for macOS (Future Release Compatibility Notes)

macOS is **excluded from the v1 production release**, but its compatibility is preserved in all v1 protocol, cryptographic, and discovery specifications:

1. **Identity & Hardware Security:** DropZone standardizes on **ECDSA P-256 (`secp256r1`)**, which is natively supported by **Apple Secure Enclave** and Keychain Services (`SecKeyCreateRandomKey` with `kSecAttrKeyTypeECSECPrimeRandom`).
2. **BLE Discovery:** DropZone advertises a canonical 128-bit Service UUID (`7d2f0001-8c4b-4f3a-9e12-6b7a8c9d0e10`), allowing future `CoreBluetooth` (`CBCentralManager` / `CBPeripheralManager`) implementations to wake and filter natively without scanning arbitrary BLE traffic.
3. **Wi-Fi Discovery:** Standard `_dropzone._tcp.local.` DNS-SD records integrate directly with Apple **Bonjour** (`NWBrowser` / `NSNetService`).
4. **Transport & TLS 1.3:** Direct TCP + mutual TLS 1.3 (`ALPN: dropzone/1`) operates natively over Apple `Network.framework` (`NWListener` / `NWConnection`) with zero reliance on Android Wi-Fi Direct or Windows WinRT APIs.
5. **Planned Architecture (`apps/macos/`):**
   - Native SwiftUI interface (`NSStatusItem` menu bar + SwiftUI window)
   - Either native Swift networking engine implementing the documented wire specs or the shared Go daemon bridged over `$HOME/Library/Application Support/DropZone/daemon.sock`.
