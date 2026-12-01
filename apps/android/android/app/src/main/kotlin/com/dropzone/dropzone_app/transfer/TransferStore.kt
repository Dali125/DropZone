package com.dropzone.dropzone_app.transfer

import android.content.Context
import com.dropzone.dropzone_app.protocol.TransferRequest
import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.io.FileOutputStream
import java.nio.charset.StandardCharsets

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
    var updatedAtMs: Long = System.currentTimeMillis(),
    var walSeq: Long = 0L
) {
    fun isTerminal(): Boolean = state in setOf("completed", "failed", "cancelled", "declined")

    fun copyForStore(): TransferRecord = TransferRecord(
        transferId = transferId,
        direction = direction,
        peerDeviceId = peerDeviceId,
        peerName = peerName,
        peerOs = peerOs,
        peerFingerprint = peerFingerprint,
        state = state,
        errorCode = errorCode,
        errorMessage = errorMessage,
        manifest = manifest,
        sourceUris = LinkedHashMap(sourceUris),
        tempPaths = LinkedHashMap(tempPaths),
        verifiedRanges = LinkedHashMap<Int, MutableList<Pair<Int, Int>>>().apply {
            verifiedRanges.forEach { (k, v) -> put(k, ArrayList(v)) }
        },
        savedFiles = LinkedHashMap(savedFiles),
        bytesTransferred = bytesTransferred,
        createdAtMs = createdAtMs,
        updatedAtMs = updatedAtMs,
        walSeq = walSeq
    )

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

class TransferStore(private val baseDir: File) {
    constructor(context: Context) : this(context.filesDir)

    private val file = File(baseDir, "transfers.json")
    private val walFile = File(baseDir, "transfers.wal")
    private val records = LinkedHashMap<String, TransferRecord>()
    private var walOut: FileOutputStream? = null
    private var walEntries = 0
    private var nextSeq = 1L

    companion object {
        private const val WAL_COMPACTION_THRESHOLD = 1024
    }

    init {
        load()
    }

    @Synchronized
    fun upsert(rec: TransferRecord) {
        val now = System.currentTimeMillis()
        rec.updatedAtMs = now
        val seq = nextSeq++
        rec.walSeq = seq
        records[rec.transferId] = rec.copyForStore()
        save()
    }

    /** Persists a single finalized file in O(1) via the append-only WAL. */
    @Synchronized
    fun recordFileSaved(transferId: String, fileId: Int, savedPath: String, bytesTransferred: Long) {
        val rec = records[transferId] ?: return
        rec.savedFiles[fileId] = savedPath
        rec.tempPaths.remove(fileId)
        rec.verifiedRanges.remove(fileId)
        val now = System.currentTimeMillis()
        val seq = nextSeq++
        rec.walSeq = seq
        rec.bytesTransferred = bytesTransferred
        rec.updatedAtMs = now

        val entry = JSONObject().apply {
            put("seq", seq)
            put("op", "file_saved")
            put("tid", transferId)
            put("fid", fileId)
            put("path", savedPath)
            put("bytes", bytesTransferred)
            put("ts", now)
        }
        appendWal(entry.toString())
    }

    /** Persists verified chunk ranges for dirty files in O(1) via the append-only WAL. */
    @Synchronized
    fun recordChunksVerified(
        transferId: String,
        dirtyRanges: Map<Int, List<Pair<Int, Int>>>,
        bytesTransferred: Long
    ) {
        if (dirtyRanges.isEmpty()) return
        val rec = records[transferId] ?: return
        val rangesJson = JSONObject()
        dirtyRanges.forEach { (fid, list) ->
            rec.verifiedRanges[fid] = ArrayList(list)
            rangesJson.put(fid.toString(), JSONArray().apply {
                list.forEach { (s, e) -> put(JSONArray().apply { put(s); put(e) }) }
            })
        }
        val now = System.currentTimeMillis()
        val seq = nextSeq++
        rec.walSeq = seq
        rec.bytesTransferred = bytesTransferred
        rec.updatedAtMs = now

        val entry = JSONObject().apply {
            put("seq", seq)
            put("op", "chunks")
            put("tid", transferId)
            put("ranges", rangesJson)
            put("bytes", bytesTransferred)
            put("ts", now)
        }
        appendWal(entry.toString())
    }

    @Synchronized
    fun get(transferId: String): TransferRecord? = records[transferId]?.copyForStore()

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

    @Synchronized
    fun close() {
        runCatching { walOut?.close() }
        walOut = null
    }

    private fun appendWal(line: String) {
        if (!baseDir.exists()) baseDir.mkdirs()
        val out = walOut ?: FileOutputStream(walFile, true).also { walOut = it }
        out.write((line + "\n").toByteArray(StandardCharsets.UTF_8))
        walEntries++
        if (walEntries >= WAL_COMPACTION_THRESHOLD) {
            save()
        }
    }

    private fun load() {
        var maxSeq = 0L
        if (file.exists()) {
            runCatching {
                val arr = JSONArray(file.readText())
                for (i in 0 until arr.length()) {
                    val obj = arr.getJSONObject(i)
                    val req = TransferRequest.fromJson(obj.getJSONObject("manifest"))
                    val state = obj.optString("state", "failed")
                    val walSeq = obj.optLong("wal_seq", 0L)
                    if (walSeq > maxSeq) maxSeq = walSeq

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
                        updatedAtMs = obj.optLong("updated_at_ms", System.currentTimeMillis()),
                        walSeq = walSeq
                    )
                }
            }
        }

        if (walFile.exists()) {
            runCatching {
                walFile.bufferedReader(StandardCharsets.UTF_8).useLines { lines ->
                    lines.forEach { raw ->
                        val trimmed = raw.trim()
                        if (trimmed.isEmpty()) return@forEach
                        val entry = runCatching { JSONObject(trimmed) }.getOrNull() ?: return@forEach
                        val seq = entry.optLong("seq", 0L)
                        if (seq > maxSeq) maxSeq = seq
                        val tid = entry.optString("tid", "")
                        val rec = records[tid] ?: return@forEach
                        if (rec.isTerminal() || seq <= rec.walSeq) return@forEach

                        when (entry.optString("op")) {
                            "file_saved" -> {
                                val fid = entry.getInt("fid")
                                rec.savedFiles[fid] = entry.getString("path")
                                rec.tempPaths.remove(fid)
                                rec.verifiedRanges.remove(fid)
                            }
                            "chunks" -> {
                                val rObj = entry.optJSONObject("ranges") ?: return@forEach
                                rObj.keys().forEach { k ->
                                    val rArr = rObj.getJSONArray(k)
                                    val rList = mutableListOf<Pair<Int, Int>>()
                                    for (j in 0 until rArr.length()) {
                                        val pair = rArr.getJSONArray(j)
                                        rList.add(pair.getInt(0) to pair.getInt(1))
                                    }
                                    rec.verifiedRanges[k.toInt()] = rList
                                }
                            }
                            else -> return@forEach
                        }
                        rec.walSeq = seq
                        rec.bytesTransferred = entry.optLong("bytes", rec.bytesTransferred)
                        val ts = entry.optLong("ts", 0L)
                        if (ts > 0L) rec.updatedAtMs = ts
                        walEntries++
                    }
                }
            }
        }

        records.values.forEach { rec ->
            if (rec.state == "transferring" || rec.state == "connecting") rec.state = "paused"
            if (rec.state == "pending_approval") rec.state = "failed"
        }
        nextSeq = maxSeq + 1L
    }

    private fun save() {
        if (!baseDir.exists()) baseDir.mkdirs()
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
                if (rec.walSeq > 0L) put("wal_seq", rec.walSeq)
            })
        }
        val tmp = File(baseDir, "transfers.json.tmp")
        tmp.writeText(arr.toString())
        if (!tmp.renameTo(file)) {
            tmp.copyTo(file, overwrite = true)
            tmp.delete()
        }
        runCatching { walOut?.close() }
        walOut = null
        if (walFile.exists()) {
            walFile.delete()
        }
        walEntries = 0
    }
}
