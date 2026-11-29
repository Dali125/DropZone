package com.dropzone.dropzone_app.discovery

import java.net.InetAddress
import java.util.Base64
import java.util.concurrent.CopyOnWriteArrayList

data class Endpoint(val ip: String, val port: Int)

data class BlePayload(
    val protoVersion: Int,
    val flags: Int,
    val deviceType: Int,
    val osType: Int,
    val deviceIdTag: ByteArray
) {
    fun encode(): ByteArray {
        val out = ByteArray(6)
        out[0] = (((protoVersion and 0x0F) shl 4) or (flags and 0x0F)).toByte()
        out[1] = (((deviceType and 0x0F) shl 4) or (osType and 0x0F)).toByte()
        System.arraycopy(deviceIdTag, 0, out, 2, 4)
        return out
    }

    fun tagHex(): String = deviceIdTag.joinToString("") { "%02x".format(it) }

    fun deviceTypeString(): String = when (deviceType) {
        1 -> "phone"
        2 -> "tablet"
        3 -> "laptop"
        4 -> "desktop"
        else -> "unknown"
    }

    fun osString(): String = when (osType) {
        1 -> "android"
        2 -> "windows"
        3 -> "linux"
        4 -> "macos"
        else -> "unknown"
    }

    companion object {
        fun decode(raw: ByteArray): BlePayload? {
            if (raw.size < 6) return null
            val b0 = raw[0].toInt() and 0xFF
            val b1 = raw[1].toInt() and 0xFF
            val ver = (b0 ushr 4) and 0x0F
            if (ver == 0) return null
            return BlePayload(
                protoVersion = ver,
                flags = b0 and 0x0F,
                deviceType = (b1 ushr 4) and 0x0F,
                osType = b1 and 0x0F,
                deviceIdTag = raw.copyOfRange(2, 6)
            )
        }
    }
}

data class PeerRecord(
    var deviceId: String,
    var tagHex: String,
    var name: String,
    var deviceType: String,
    var os: String,
    var fingerprint: String = "",
    var capabilities: List<String> = emptyList(),
    var endpoints: List<Endpoint> = emptyList(),
    var sources: MutableSet<String> = linkedSetOf(),
    var state: String = "DISCOVERING",
    var bleRssi: Int? = null,
    var lastSeenBleMs: Long = 0L,
    var lastSeenMdnsMs: Long = 0L,
    var lastVerifiedMs: Long = 0L
) {
    fun toMap(): Map<String, Any?> = mapOf(
        "device_id" to deviceId,
        "tag_hex" to tagHex,
        "name" to name,
        "device_type" to deviceType,
        "os" to os,
        "fingerprint" to fingerprint,
        "capabilities" to capabilities,
        "endpoints" to endpoints.map { mapOf("ip" to it.ip, "port" to it.port) },
        "sources" to sources.toList(),
        "state" to state,
        "ble_rssi" to bleRssi,
        "last_verified_ms" to lastVerifiedMs
    )
}

class DeviceRegistry(private val localDeviceId: String) {
    private val devices = LinkedHashMap<String, PeerRecord>()
    private val tagToId = HashMap<String, String>()
    private val listeners = CopyOnWriteArrayList<(List<Map<String, Any?>>) -> Unit>()

    fun subscribe(listener: (List<Map<String, Any?>>) -> Unit) {
        listeners.add(listener)
    }

    @Synchronized
    fun upsertMdns(
        deviceId: String,
        name: String,
        deviceType: String,
        os: String,
        fingerprint: String,
        capabilities: List<String>,
        port: Int,
        addresses: List<InetAddress>
    ) {
        if (deviceId.isEmpty() || deviceId == localDeviceId) return
        val now = System.currentTimeMillis()
        val tagHex = tagHexFromDeviceId(deviceId)
        val pendingKey = if (tagHex != null) "ble:$tagHex" else null

        var rec = devices[deviceId]
        if (rec == null && pendingKey != null) {
            rec = devices.remove(pendingKey)
            if (rec != null) {
                rec.deviceId = deviceId
            }
        }
        if (rec == null) {
            rec = PeerRecord(
                deviceId = deviceId,
                tagHex = tagHex ?: "",
                name = name,
                deviceType = deviceType,
                os = os
            )
        }
        if (tagHex != null) {
            rec.tagHex = tagHex
            tagToId[tagHex] = deviceId
        }
        rec.name = name.ifEmpty { rec.name }
        rec.deviceType = deviceType.ifEmpty { rec.deviceType }
        rec.os = os.ifEmpty { rec.os }
        rec.fingerprint = fingerprint.ifEmpty { rec.fingerprint }
        rec.capabilities = capabilities
        rec.endpoints = addresses
            .filter { !it.isLoopbackAddress && !it.isAnyLocalAddress }
            .mapNotNull { it.hostAddress?.let { ip -> Endpoint(ip, port) } }
            .distinctBy { it.ip }
        rec.sources.add("MDNS")
        rec.lastSeenMdnsMs = now
        if (rec.state != "CONNECTED") {
            rec.state = if (rec.endpoints.isNotEmpty()) "AVAILABLE" else "DISCOVERING"
        }

        devices[deviceId] = rec
        notifyLocked()
    }

    @Synchronized
    fun upsertBle(payload: BlePayload, rssi: Int) {
        val tagHex = payload.tagHex()
        val knownId = tagToId[tagHex]
        if (knownId == localDeviceId) return

        val key = knownId ?: "ble:$tagHex"
        val rec = devices.getOrPut(key) {
            PeerRecord(
                deviceId = key,
                tagHex = tagHex,
                name = "Nearby ${payload.osString()} ($tagHex)",
                deviceType = payload.deviceTypeString(),
                os = payload.osString()
            )
        }
        rec.bleRssi = rssi
        rec.sources.add("BLE")
        rec.lastSeenBleMs = System.currentTimeMillis()
        if (rec.state == "UNAVAILABLE") {
            rec.state = if (rec.endpoints.isNotEmpty()) "AVAILABLE" else "DISCOVERING"
        }
        notifyLocked()
    }

    @Synchronized
    fun markMdnsLost(deviceId: String) {
        val rec = devices[deviceId] ?: return
        rec.sources.remove("MDNS")
        rec.endpoints = emptyList()
        if (rec.sources.isEmpty()) {
            devices.remove(deviceId)
        } else {
            rec.state = "DISCOVERING"
        }
        notifyLocked()
    }

    @Synchronized
    fun markVerified(deviceId: String) {
        val rec = devices[deviceId] ?: return
        rec.state = "CONNECTED"
        rec.lastVerifiedMs = System.currentTimeMillis()
        notifyLocked()
    }

    @Synchronized
    fun sweep() {
        val now = System.currentTimeMillis()
        var changed = false
        val it = devices.entries.iterator()
        while (it.hasNext()) {
            val (_, rec) = it.next()
            var recChanged = false
            if ("BLE" in rec.sources && now - rec.lastSeenBleMs > 30_000L) {
                rec.sources.remove("BLE")
                recChanged = true
            }
            if ("MDNS" in rec.sources && now - rec.lastSeenMdnsMs > 120_000L) {
                rec.sources.remove("MDNS")
                rec.endpoints = emptyList()
                recChanged = true
            }
            if (!recChanged) continue
            changed = true
            if (rec.sources.isEmpty()) {
                it.remove()
            } else if (rec.endpoints.isEmpty()) {
                rec.state = "DISCOVERING"
            }
        }
        if (changed) notifyLocked()
    }

    @Synchronized
    fun find(deviceId: String): PeerRecord? = devices[deviceId]?.copy()

    @Synchronized
    fun snapshot(): List<Map<String, Any?>> =
        devices.values
            .sortedWith(compareBy<PeerRecord> { it.name }.thenBy { it.deviceId })
            .map { it.toMap() }

    private fun notifyLocked() {
        val snap = snapshot()
        listeners.forEach { it(snap) }
    }

    private fun tagHexFromDeviceId(deviceId: String): String? = runCatching {
        val raw = Base64.getUrlDecoder().decode(deviceId)
        if (raw.size < 4) return null
        raw.take(4).joinToString("") { "%02x".format(it) }
    }.getOrNull()
}
