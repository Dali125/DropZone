package com.dropzone.dropzone_app.identity

import android.content.Context
import org.json.JSONArray
import org.json.JSONObject
import java.io.File

data class TrustedPeer(
    val deviceId: String,
    val displayName: String,
    val deviceType: String,
    val os: String,
    val fingerprint: String,
    var autoAccept: Boolean = false,
    val trustedAtMs: Long = System.currentTimeMillis()
) {
    fun toMap(): Map<String, Any?> = mapOf(
        "device_id" to deviceId,
        "display_name" to displayName,
        "device_type" to deviceType,
        "os" to os,
        "fingerprint" to fingerprint,
        "auto_accept" to autoAccept,
        "trusted_at_ms" to trustedAtMs
    )
}

class TrustStore(context: Context) {
    private val file = File(context.filesDir, "trust.json")
    private val peers = LinkedHashMap<String, TrustedPeer>()

    init {
        load()
    }

    @Synchronized
    fun isTrusted(deviceId: String): Boolean = peers.containsKey(deviceId)

    @Synchronized
    fun canAutoAccept(deviceId: String): Boolean = peers[deviceId]?.autoAccept == true

    @Synchronized
    fun addOrUpdate(peer: TrustedPeer) {
        peers[peer.deviceId] = peer
        save()
    }

    @Synchronized
    fun remove(deviceId: String) {
        peers.remove(deviceId)
        save()
    }

    @Synchronized
    fun list(): List<Map<String, Any?>> =
        peers.values.sortedBy { it.displayName.lowercase() }.map { it.toMap() }

    private fun load() {
        if (!file.exists()) return
        runCatching {
            val arr = JSONArray(file.readText())
            for (i in 0 until arr.length()) {
                val obj = arr.getJSONObject(i)
                val id = obj.optString("device_id")
                if (id.isNotEmpty()) {
                    peers[id] = TrustedPeer(
                        deviceId = id,
                        displayName = obj.optString("display_name", "Peer"),
                        deviceType = obj.optString("device_type", "unknown"),
                        os = obj.optString("os", "unknown"),
                        fingerprint = obj.optString("fingerprint", ""),
                        autoAccept = obj.optBoolean("auto_accept", false),
                        trustedAtMs = obj.optLong("trusted_at_ms", System.currentTimeMillis())
                    )
                }
            }
        }
    }

    private fun save() {
        val arr = JSONArray()
        for (p in peers.values) {
            arr.put(JSONObject().apply {
                put("device_id", p.deviceId)
                put("display_name", p.displayName)
                put("device_type", p.deviceType)
                put("os", p.os)
                put("fingerprint", p.fingerprint)
                put("auto_accept", p.autoAccept)
                put("trusted_at_ms", p.trustedAtMs)
            })
        }
        val tmp = File(file.parentFile, "trust.json.tmp")
        tmp.writeText(arr.toString(2))
        tmp.renameTo(file)
    }
}
