package com.dropzone.dropzone_app.protocol

import org.json.JSONArray
import org.json.JSONObject
import java.io.DataInputStream
import java.io.InputStream
import java.io.OutputStream
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.nio.charset.StandardCharsets
import java.security.MessageDigest
import java.util.UUID

object WireConstants {
    const val MAGIC: Short = 0x445A
    const val WIRE_VERSION: Byte = 0x01
    const val FRAME_CONTROL: Byte = 0x01
    const val FRAME_CHUNK_DATA: Byte = 0x02
    const val FRAME_KEEPALIVE: Byte = 0x03

    const val PROTOCOL_MIN_VERSION = 1
    const val PROTOCOL_MAX_VERSION = 1
    const val DEFAULT_PORT = 53319
    const val ALPN = "dropzone/1"
    const val MDNS_SERVICE_TYPE = "_dropzone._tcp."
    const val BLE_SERVICE_UUID = "7d2f0001-8c4b-4f3a-9e12-6b7a8c9d0e10"
    const val BLE_GATT_CHAR_UUID = "7d2f0002-8c4b-4f3a-9e12-6b7a8c9d0e10"
    const val BLE_COMPANY_ID = 0xFFFF

    const val DEFAULT_CHUNK_SIZE = 256 * 1024
    const val MIN_CHUNK_SIZE = 64 * 1024
    const val MAX_CHUNK_SIZE = 1024 * 1024
    const val MAX_MANIFEST_FILES = 10_000
    const val CHUNK_HEADER_SIZE = 60

    const val MAX_CONTROL_PAYLOAD = 1 * 1024 * 1024
    const val MAX_CHUNK_PAYLOAD = 4 * 1024 * 1024
    const val MAX_KEEPALIVE_PAYLOAD = 16
}

data class WireFrame(
    val type: Byte,
    val flags: Int = 0,
    val streamId: Int = 0,
    val payload: ByteArray
)

data class ControlEnvelope(
    val type: String,
    val msgId: String,
    val timestampMs: Long,
    val body: JSONObject
)

data class FileMetadata(
    val fileId: Int,
    var relPath: String,
    val size: Long,
    val mimeType: String,
    val sha256: String,
    val chunkCount: Int,
    val mtimeMs: Long
) {
    fun toJson(): JSONObject = JSONObject().apply {
        put("file_id", fileId)
        put("rel_path", relPath)
        put("size", size)
        put("mime_type", mimeType)
        put("sha256", sha256)
        put("chunk_count", chunkCount)
        put("mtime_ms", mtimeMs)
    }

    fun toMap(): Map<String, Any?> = mapOf(
        "file_id" to fileId,
        "rel_path" to relPath,
        "size" to size,
        "mime_type" to mimeType
    )

    companion object {
        fun fromJson(obj: JSONObject): FileMetadata = FileMetadata(
            fileId = obj.getInt("file_id"),
            relPath = obj.getString("rel_path"),
            size = obj.getLong("size"),
            mimeType = obj.optString("mime_type", "application/octet-stream"),
            sha256 = obj.getString("sha256"),
            chunkCount = obj.getInt("chunk_count"),
            mtimeMs = obj.optLong("mtime_ms", 0L)
        )
    }
}

data class TransferRequest(
    val transferId: String,
    val senderDeviceId: String,
    val recipientDeviceId: String,
    val protocolVersion: Int,
    val chunkSize: Int,
    val totalBytes: Long,
    val fileCount: Int,
    val files: List<FileMetadata>
) {
    fun toJson(): JSONObject = JSONObject().apply {
        put("transfer_id", transferId)
        put("sender_device_id", senderDeviceId)
        put("recipient_device_id", recipientDeviceId)
        put("protocol_version", protocolVersion)
        put("chunk_size", chunkSize)
        put("total_bytes", totalBytes)
        put("file_count", fileCount)
        put("options", JSONObject().apply {
            put("allow_resume", true)
            put("conflict_policy", "auto_rename")
        })
        put("files", JSONArray().apply { files.forEach { put(it.toJson()) } })
    }

    companion object {
        fun fromJson(obj: JSONObject): TransferRequest {
            val arr = obj.getJSONArray("files")
            val list = ArrayList<FileMetadata>(arr.length())
            for (i in 0 until arr.length()) {
                list.add(FileMetadata.fromJson(arr.getJSONObject(i)))
            }
            return TransferRequest(
                transferId = obj.getString("transfer_id"),
                senderDeviceId = obj.getString("sender_device_id"),
                recipientDeviceId = obj.getString("recipient_device_id"),
                protocolVersion = obj.optInt("protocol_version", 1),
                chunkSize = obj.getInt("chunk_size"),
                totalBytes = obj.getLong("total_bytes"),
                fileCount = obj.getInt("file_count"),
                files = list
            )
        }
    }
}

object ManifestValidator {
    private val reservedNames = setOf(
        "CON", "PRN", "AUX", "NUL",
        "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
        "LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9"
    )

    fun sanitizeRelativePath(raw: String): String {
        require(raw.isNotEmpty()) { "ERR_INVALID_MANIFEST: empty rel_path" }
        require('\u0000' !in raw) { "ERR_INVALID_MANIFEST: null byte in rel_path" }
        for (ch in raw) {
            require(ch.code >= 0x20 && ch.code != 0x7f) { "ERR_INVALID_MANIFEST: control character" }
        }
        require(!raw.startsWith("/") && !raw.startsWith("\\")) { "ERR_INVALID_MANIFEST: absolute path" }
        if (raw.length >= 2 && raw[1] == ':' && raw[0].isLetter()) {
            throw IllegalArgumentException("ERR_INVALID_MANIFEST: drive prefix in rel_path")
        }
        val parts = raw.replace('\\', '/').split('/')
        for (seg in parts) {
            require(seg.isNotEmpty() && seg != "." && seg != "..") { "ERR_INVALID_MANIFEST: traversal segment" }
            require(!seg.endsWith(" ") && !seg.endsWith(".")) { "ERR_INVALID_MANIFEST: trailing dot/space" }
            require(seg.none { it in "<>:\"\\|?*" }) { "ERR_INVALID_MANIFEST: illegal character" }
            val stem = seg.substringBefore('.').uppercase()
            require(stem !in reservedNames) { "ERR_INVALID_MANIFEST: reserved filename $seg" }
        }
        return parts.joinToString("/")
    }

    fun validate(req: TransferRequest, expectedSenderId: String, expectedRecipientId: String) {
        require(req.transferId.isNotEmpty()) { "ERR_INVALID_MANIFEST: empty transfer_id" }
        require(req.senderDeviceId == expectedSenderId) { "ERR_INVALID_MANIFEST: sender mismatch" }
        require(req.recipientDeviceId == expectedRecipientId) { "ERR_INVALID_MANIFEST: recipient mismatch" }
        require(req.chunkSize in WireConstants.MIN_CHUNK_SIZE..WireConstants.MAX_CHUNK_SIZE) { "ERR_INVALID_MANIFEST: bad chunk_size" }
        require(req.fileCount in 1..WireConstants.MAX_MANIFEST_FILES && req.fileCount == req.files.size) { "ERR_INVALID_MANIFEST: bad file_count" }

        var sum = 0L
        val seenIds = HashSet<Int>()
        val seenPaths = HashSet<String>()
        for (f in req.files) {
            require(seenIds.add(f.fileId)) { "ERR_INVALID_MANIFEST: duplicate file_id" }
            f.relPath = sanitizeRelativePath(f.relPath)
            require(seenPaths.add(f.relPath.lowercase())) { "ERR_INVALID_MANIFEST: duplicate rel_path" }
            require(f.size >= 0) { "ERR_INVALID_MANIFEST: negative file size" }
            sum += f.size
            val expChunks = if (f.size == 0L) 0 else ((f.size + req.chunkSize - 1) / req.chunkSize).toInt()
            require(f.chunkCount == expChunks) { "ERR_INVALID_MANIFEST: chunk_count mismatch" }
            require(f.sha256.length == 64 && f.sha256.all { it in '0'..'9' || it in 'a'..'f' || it in 'A'..'F' }) {
                "ERR_INVALID_MANIFEST: invalid sha256"
            }
        }
        require(sum == req.totalBytes) { "ERR_INVALID_MANIFEST: total_bytes mismatch" }
    }
}

data class ChunkPacket(
    val transferIdBytes: ByteArray,
    val fileId: Int,
    val chunkIndex: Int,
    val data: ByteArray
)

object WireCodec {
    fun writeControl(out: OutputStream, type: String, body: JSONObject) {
        val env = JSONObject().apply {
            put("type", type)
            put("msg_id", UUID.randomUUID().toString())
            put("timestamp_ms", System.currentTimeMillis())
            put("body", body)
        }
        val payload = env.toString().toByteArray(StandardCharsets.UTF_8)
        writeFrame(out, WireFrame(type = WireConstants.FRAME_CONTROL, payload = payload))
    }

    fun writeChunkFrame(
        out: OutputStream,
        transferUuidBytes: ByteArray,
        fileId: Int,
        chunkIndex: Int,
        data: ByteArray,
        dataLen: Int
    ) {
        val digest = MessageDigest.getInstance("SHA-256").apply {
            update(data, 0, dataLen)
        }.digest()
        val payload = ByteArray(WireConstants.CHUNK_HEADER_SIZE + dataLen)
        System.arraycopy(transferUuidBytes, 0, payload, 0, 16)
        ByteBuffer.wrap(payload, 16, 12).order(ByteOrder.BIG_ENDIAN).apply {
            putInt(fileId)
            putInt(chunkIndex)
            putInt(dataLen)
        }
        System.arraycopy(digest, 0, payload, 28, 32)
        System.arraycopy(data, 0, payload, 60, dataLen)
        writeFrame(out, WireFrame(type = WireConstants.FRAME_CHUNK_DATA, streamId = 1, payload = payload))
    }

    fun decodeChunkPayload(payload: ByteArray): ChunkPacket {
        require(payload.size >= WireConstants.CHUNK_HEADER_SIZE) { "ERR_MALFORMED_FRAME: chunk too short" }
        val tid = payload.copyOfRange(0, 16)
        val bb = ByteBuffer.wrap(payload, 16, 12).order(ByteOrder.BIG_ENDIAN)
        val fileId = bb.getInt()
        val chunkIndex = bb.getInt()
        val dataLen = bb.getInt()
        require(dataLen >= 0 && dataLen == payload.size - WireConstants.CHUNK_HEADER_SIZE) {
            "ERR_MALFORMED_FRAME: chunk data_len mismatch"
        }
        val expectedHash = payload.copyOfRange(28, 60)
        val actualHash = MessageDigest.getInstance("SHA-256").apply {
            update(payload, 60, dataLen)
        }.digest()
        require(expectedHash.contentEquals(actualHash)) { "ERR_HASH_MISMATCH: chunk $chunkIndex sha256 mismatch" }
        val data = payload.copyOfRange(60, payload.size)
        return ChunkPacket(tid, fileId, chunkIndex, data)
    }

    @Synchronized
    fun writeFrame(out: OutputStream, frame: WireFrame) {
        val maxLen = maxPayload(frame.type)
        require(frame.payload.size <= maxLen) { "Payload exceeds limit: ${frame.payload.size}" }
        val hdr = ByteBuffer.allocate(16).order(ByteOrder.BIG_ENDIAN).apply {
            putShort(WireConstants.MAGIC)
            put(WireConstants.WIRE_VERSION)
            put(frame.type)
            putShort((frame.flags and 0xFFFF).toShort())
            putInt(frame.streamId)
            putInt(frame.payload.size)
            putShort(0)
        }.array()
        out.write(hdr)
        if (frame.payload.isNotEmpty()) {
            out.write(frame.payload)
        }
        out.flush()
    }

    fun readControl(input: InputStream): ControlEnvelope {
        val dis = DataInputStream(input)
        while (true) {
            val frame = readFrame(dis)
            if (frame.type == WireConstants.FRAME_KEEPALIVE) continue
            if (frame.type != WireConstants.FRAME_CONTROL) {
                throw IllegalStateException("Expected CONTROL frame, got ${frame.type}")
            }
            return parseEnvelope(frame.payload)
        }
    }

    fun parseEnvelope(payload: ByteArray): ControlEnvelope {
        val json = JSONObject(String(payload, StandardCharsets.UTF_8))
        return ControlEnvelope(
            type = json.getString("type"),
            msgId = json.optString("msg_id", ""),
            timestampMs = json.optLong("timestamp_ms", 0L),
            body = json.optJSONObject("body") ?: JSONObject()
        )
    }

    fun readFrame(dis: DataInputStream): WireFrame {
        val hdrBytes = ByteArray(16)
        dis.readFully(hdrBytes)
        val bb = ByteBuffer.wrap(hdrBytes).order(ByteOrder.BIG_ENDIAN)
        val magic = bb.getShort()
        if (magic != WireConstants.MAGIC) {
            throw IllegalStateException("ERR_MALFORMED_FRAME: invalid magic")
        }
        val ver = bb.get()
        if (ver != WireConstants.WIRE_VERSION) {
            throw IllegalStateException("ERR_UNSUPPORTED_VERSION: wire version $ver")
        }
        val type = bb.get()
        val flags = bb.getShort().toInt() and 0xFFFF
        val streamId = bb.getInt()
        val length = bb.getInt()
        val maxLen = maxPayload(type)
        if (length < 0 || length > maxLen) {
            throw IllegalStateException("ERR_MALFORMED_FRAME: invalid length $length")
        }
        val payload = ByteArray(length)
        if (length > 0) {
            dis.readFully(payload)
        }
        return WireFrame(type = type, flags = flags, streamId = streamId, payload = payload)
    }

    fun uuidToBytes(uuidStr: String): ByteArray {
        val u = UUID.fromString(uuidStr)
        return ByteBuffer.allocate(16).order(ByteOrder.BIG_ENDIAN)
            .putLong(u.mostSignificantBits)
            .putLong(u.leastSignificantBits)
            .array()
    }

    private fun maxPayload(type: Byte): Int = when (type) {
        WireConstants.FRAME_CONTROL -> WireConstants.MAX_CONTROL_PAYLOAD
        WireConstants.FRAME_CHUNK_DATA -> WireConstants.MAX_CHUNK_PAYLOAD
        WireConstants.FRAME_KEEPALIVE -> WireConstants.MAX_KEEPALIVE_PAYLOAD
        else -> throw IllegalStateException("ERR_MALFORMED_FRAME: unknown frame type $type")
    }

    fun jsonArrayToList(arr: JSONArray?): List<String> {
        if (arr == null) return emptyList()
        val out = ArrayList<String>(arr.length())
        for (i in 0 until arr.length()) {
            out.add(arr.optString(i))
        }
        return out
    }
}
