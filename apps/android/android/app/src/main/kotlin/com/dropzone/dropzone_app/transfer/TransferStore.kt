package com.dropzone.dropzone_app.transfer

import android.content.Context
import com.dropzone.dropzone_app.protocol.TransferRequest
import org.json.JSONArray
import org.json.JSONObject
import java.io.File

data class TransferRecord(
    val transferId: String,
    val direction: String, // "send" or "receive"
    val peerDeviceId: String,
    val peerName: String,
    val peerOs: String,
    val peerFingerprint: String,
    var state: String, // pending_approval, connecting, transferring, paused, completed, failed, cancelled, declined
    var errorCode: String = "",
    var errorMessage: String = "",
    val manifest: TransferRequest,
    val sourceUris: MutableMap<Int, String> = linkedMapOf(),
    val tempPaths: MutableMap<Int, String> = linkedMapOf(),
    val verifiedRanges: MutableMap<Int, MutableList<Pair<Int, Int>>> = linkedMapOf(),
    val savedFiles: MutableMap<Int, String> = linkedMapOf(),
    var bytesTransferred: Long = 0L,
    val createdAtMs: Long = System.currentTimeMillis(),
    var updatedAtMs: Long = System.currentTimeMillis()
) {
    fun isTerminal(): Boolean = state in setOf("completed", "failed", "cancelled", "declined")

    fun toMap(): Map<String, Any?> = mapOf(
        "transfer_id" to transferId,
        "direction" to direction,
        "peer_device_id" to peerDeviceId,
        "peer_name" to peerName,
        "peer_os" to peerOs,
        "peer_fingerprint" to peerFingerprint,
        "state" to state,
        "error_code" to errorCode,
        "error_message" to errorMessage,
        "total_bytes" to manifest.totalBytes,
        "file_count" to manifest.fileCount,
        "bytes_transferred" to bytesTransferred,
        "updated_at_ms" to updatedAtMs,
        "files" to manifest.files.map { it.toMap() }
    )
}

class TransferStore(context: Context) {
    private val file = File(context.filesDir, "transfers.json")
    private val records = LinkedHashMap<String, TransferRecord>()

    init {
        load()
    }

    @Synchronized
    fun upsert(rec: TransferRecord) {
        rec.updatedAtMs = System.currentTimeMillis()
        records[rec.transferId] = rec
        save()
    }

    @Synchronized
    fun get(transferId: String): TransferRecord? = records[transferId]

    @Synchronized
    fun list(includeCompleted: Boolean): List<Map<String, Any?>> =
        records.values
            .filter { includeCompleted || !it.isTerminal() }
            .sortedByDescending { it.updatedAtMs }
            .map { it.toMap() }

    @Synchronized
    fun history(): List<Map<String, Any?>> =
        records.values
            .filter { it.isTerminal() }
            .sortedByDescending { it.updatedAtMs }
            .map { it.toMap() }

    private fun load() {
        if (!file.exists()) return
        runCatching {
            val arr = JSONArray(file.readText())
            for (i in 0 until arr.length()) {
                val obj = arr.getJSONObject(i)
                val req = TransferRequest.fromJson(obj.getJSONObject("manifest"))
                var state = obj.optString("state", "failed")
                if (state == "transferring" || state == "connecting") state = "paused"
                if (state == "pending_approval") state = "failed"

                val srcUris = linkedMapOf<Int, String>()
                obj.optJSONObject("source_uris")?.let { uObj ->
                    uObj.keys().forEach { k -> srcUris[k.toInt()] = uObj.getString(k) }
                }
                val tempPaths = linkedMapOf<Int, String>()
                obj.optJSONObject("temp_paths")?.let { tObj ->
                    tObj.keys().forEach { k -> tempPaths[k.toInt()] = tObj.getString(k) }
                }
                val savedFiles = linkedMapOf<Int, String>()
                obj.optJSONObject("saved_files")?.let { sObj ->
                    sObj.keys().forEach { k -> savedFiles[k.toInt()] = sObj.getString(k) }
                }
                val verified = linkedMapOf<Int, MutableList<Pair<Int, Int>>>()
                obj.optJSONObject("verified_ranges")?.let { vObj ->
                    vObj.keys().forEach { k ->
                        val rArr = vObj.getJSONArray(k)
                        val rList = mutableListOf<Pair<Int, Int>>()
                        for (j in 0 until rArr.length()) {
                            val pair = rArr.getJSONArray(j)
                            rList.add(pair.getInt(0) to pair.getInt(1))
                        }
                        verified[k.toInt()] = rList
                    }
                }

                records[req.transferId] = TransferRecord(
                    transferId = req.transferId,
                    direction = obj.optString("direction", "send"),
                    peerDeviceId = obj.optString("peer_device_id", ""),
                    peerName = obj.optString("peer_name", "Peer"),
                    peerOs = obj.optString("peer_os", "unknown"),
                    peerFingerprint = obj.optString("peer_fingerprint", ""),
                    state = state,
                    errorCode = obj.optString("error_code", ""),
                    errorMessage = obj.optString("error_message", ""),
                    manifest = req,
                    sourceUris = srcUris,
                    tempPaths = tempPaths,
                    verifiedRanges = verified,
                    savedFiles = savedFiles,
                    bytesTransferred = obj.optLong("bytes_transferred", 0L),
                    createdAtMs = obj.optLong("created_at_ms", System.currentTimeMillis()),
                    updatedAtMs = obj.optLong("updated_at_ms", System.currentTimeMillis())
                )
            }
        }
    }

    private fun save() {
        val arr = JSONArray()
        for (rec in records.values) {
            arr.put(JSONObject().apply {
                put("transfer_id", rec.transferId)
                put("direction", rec.direction)
                put("peer_device_id", rec.peerDeviceId)
                put("peer_name", rec.peerName)
                put("peer_os", rec.peerOs)
                put("peer_fingerprint", rec.peerFingerprint)
                put("state", rec.state)
                put("error_code", rec.errorCode)
                put("error_message", rec.errorMessage)
                put("manifest", rec.manifest.toJson())
                put("source_uris", JSONObject().apply {
                    rec.sourceUris.forEach { (k, v) -> put(k.toString(), v) }
                })
                put("temp_paths", JSONObject().apply {
                    rec.tempPaths.forEach { (k, v) -> put(k.toString(), v) }
                })
                put("saved_files", JSONObject().apply {
                    rec.savedFiles.forEach { (k, v) -> put(k.toString(), v) }
                })
                put("verified_ranges", JSONObject().apply {
                    rec.verifiedRanges.forEach { (k, list) ->
                        put(k.toString(), JSONArray().apply {
                            list.forEach { (s, e) -> put(JSONArray().apply { put(s); put(e) }) }
                        })
                    }
                })
                put("bytes_transferred", rec.bytesTransferred)
                put("created_at_ms", rec.createdAtMs)
                put("updated_at_ms", rec.updatedAtMs)
            })
        }
        val tmp = File(file.parentFile, "transfers.json.tmp")
        tmp.writeText(arr.toString())
        tmp.renameTo(file)
    }
}
