package com.dropzone.dropzone_app.transfer

import android.content.ContentValues
import android.content.Context
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.os.StatFs
import android.provider.MediaStore
import android.provider.OpenableColumns
import androidx.documentfile.provider.DocumentFile
import com.dropzone.dropzone_app.protocol.ByteArrayPool
import com.dropzone.dropzone_app.protocol.ChunkSlice
import com.dropzone.dropzone_app.protocol.FileMetadata
import com.dropzone.dropzone_app.protocol.ManifestValidator
import com.dropzone.dropzone_app.protocol.TransferRequest
import com.dropzone.dropzone_app.protocol.WireCodec
import com.dropzone.dropzone_app.protocol.WireConstants
import com.dropzone.dropzone_app.protocol.WireFrame
import com.dropzone.dropzone_app.security.AuthenticatedSession
import org.json.JSONArray
import org.json.JSONObject
import java.io.DataInputStream
import java.io.File
import java.io.FileInputStream
import java.io.FileOutputStream
import java.io.RandomAccessFile
import java.util.BitSet
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executors
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.Semaphore
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean

data class ApprovalDecision(
    val accepted: Boolean,
    val errorCode: String = "",
    val message: String = ""
)

internal class WindowController(
    initial: Int = INITIAL_WINDOW,
    nowMs: Long = System.currentTimeMillis()
) {
    companion object {
        const val MIN_WINDOW = 4
        const val MAX_WINDOW = 32
        const val INITIAL_WINDOW = 8
        private const val SAMPLE_INTERVAL_MS = 2000L
    }

    var current: Int = initial.coerceIn(MIN_WINDOW, MAX_WINDOW)
        private set
    private var lastSampleMs: Long = nowMs
    private var lastBytes: Long = 0L
    private var lastRate: Double = 0.0
    private var upStreak: Int = 0
    private var downStreak: Int = 0
    private var cooldownUntilMs: Long = 0L

    fun observe(nowMs: Long, bytes: Long) {
        val elapsedMs = nowMs - lastSampleMs
        if (elapsedMs < SAMPLE_INTERVAL_MS) return
        val rate = (bytes - lastBytes) / (elapsedMs / 1000.0)
        if (lastRate > 0.0) {
            when {
                rate > lastRate * 1.10 -> {
                    upStreak++
                    downStreak = 0
                }
                rate < lastRate * 0.85 -> {
                    downStreak++
                    upStreak = 0
                }
                else -> {
                    upStreak = 0
                    downStreak = 0
                }
            }
            if (nowMs > cooldownUntilMs) {
                if (upStreak >= 2 && current < MAX_WINDOW) {
                    current++
                    cooldownUntilMs = nowMs + SAMPLE_INTERVAL_MS
                    upStreak = 0
                } else if (downStreak >= 2 && current > MIN_WINDOW) {
                    current--
                    cooldownUntilMs = nowMs + SAMPLE_INTERVAL_MS
                    downStreak = 0
                }
            }
        }
        lastRate = rate
        lastBytes = bytes
        lastSampleMs = nowMs
    }
}

private data class ControlSignalMarker(val action: String)

private data class VerifyResult(
    val seq: Long,
    val frame: WireFrame?,
    val slice: ChunkSlice?,
    val error: Throwable?
)

class TransferEngine(
    private val context: Context,
    private val localDeviceId: String,
    private val store: TransferStore,
    private val onStateChanged: (TransferRecord) -> Unit,
    private val onProgress: (Map<String, Any?>) -> Unit
) {
    private val controlSignals = ConcurrentHashMap<String, String>() // "pause" or "cancel"
    private val activeSendQueues = ConcurrentHashMap<String, LinkedBlockingQueue<Any>>()

    fun requestControl(transferId: String, action: String): Boolean {
        controlSignals[transferId] = action
        activeSendQueues[transferId]?.offer(ControlSignalMarker(action))
        return true
    }

    fun buildManifestFromUris(
        transferId: String,
        recipientId: String,
        fileUris: List<Uri>,
        folderTreeUri: Uri?
    ): Pair<TransferRequest, Map<Int, String>> {
        val files = mutableListOf<FileMetadata>()
        val sourceMap = linkedMapOf<Int, String>()
        val buf = ByteArray(WireConstants.DEFAULT_CHUNK_SIZE)
        var nextId = 1
        var totalBytes = 0L

        fun addUri(uri: Uri, relPath: String, fallbackSize: Long, mime: String) {
            val clean = ManifestValidator.sanitizeRelativePath(relPath)
            val (actualSize, shaHex) = hashStream(uri, buf)
            val size = if (actualSize >= 0) actualSize else fallbackSize
            val chunkCount = if (size == 0L) 0 else ((size + WireConstants.DEFAULT_CHUNK_SIZE - 1) / WireConstants.DEFAULT_CHUNK_SIZE).toInt()
            val fid = nextId++
            files.add(
                FileMetadata(
                    fileId = fid,
                    relPath = clean,
                    size = size,
                    mimeType = mime.ifBlank { "application/octet-stream" },
                    sha256 = shaHex,
                    chunkCount = chunkCount,
                    mtimeMs = System.currentTimeMillis()
                )
            )
            sourceMap[fid] = uri.toString()
            totalBytes += size
        }

        for (uri in fileUris) {
            val (name, size, mime) = queryOpenableMeta(uri)
            addUri(uri, name, size, mime)
        }

        if (folderTreeUri != null) {
            val root = DocumentFile.fromTreeUri(context, folderTreeUri)
            val rootName = root?.name?.takeIf { it.isNotBlank() } ?: "SharedFolder"
            fun walk(dir: DocumentFile, prefix: String) {
                for (child in dir.listFiles()) {
                    val cname = child.name ?: continue
                    val rel = "$prefix/$cname"
                    if (child.isDirectory) {
                        walk(child, rel)
                    } else if (child.isFile) {
                        addUri(child.uri, rel, child.length(), child.type ?: "application/octet-stream")
                    }
                }
            }
            if (root != null && root.isDirectory) {
                walk(root, rootName)
            }
        }

        require(files.isNotEmpty()) { "No readable files selected" }
        val req = TransferRequest(
            transferId = transferId,
            senderDeviceId = localDeviceId,
            recipientDeviceId = recipientId,
            protocolVersion = WireConstants.PROTOCOL_MAX_VERSION,
            chunkSize = WireConstants.DEFAULT_CHUNK_SIZE,
            totalBytes = totalBytes,
            fileCount = files.size,
            files = files
        )
        return req to sourceMap
    }

    fun send(session: AuthenticatedSession, rec: TransferRecord) {
        val tidBytes = WireCodec.uuidToBytes(rec.transferId)
        controlSignals.remove(rec.transferId)

        rec.state = "transferring"
        emitState(rec)

        val sock = session.socket
        val out = sock.outputStream
        val dis = DataInputStream(sock.inputStream)

        try {
            WireCodec.writeControl(out, "TRANSFER_REQUEST", rec.manifest.toJson())

            val respEnv = WireCodec.readControl(sock.inputStream)
            if (respEnv.type == "ERROR") {
                fail(rec, respEnv.body.optString("code", "ERR_DEVICE_UNAVAILABLE"), respEnv.body.optString("message", "Transfer error"))
                return
            }
            if (respEnv.type != "TRANSFER_RESPONSE") {
                fail(rec, "ERR_MALFORMED_FRAME", "Expected TRANSFER_RESPONSE")
                return
            }

            if (!respEnv.body.optBoolean("accepted", false)) {
                val errCode = respEnv.body.optString("error_code", "ERR_REJECTED_BY_USER")
                if (errCode == "ERR_REJECTED_BY_USER") {
                    rec.state = "declined"
                    rec.errorCode = errCode
                    rec.errorMessage = "Recipient declined the transfer"
                } else {
                    rec.state = "failed"
                    rec.errorCode = errCode
                    rec.errorMessage = respEnv.body.optString("message", "Transfer rejected")
                }
                emitState(rec)
                return
            }

            val bitmaps = HashMap<Int, BitSet>()
            for (fm in rec.manifest.files) {
                bitmaps[fm.fileId] = BitSet(fm.chunkCount)
            }
            respEnv.body.optJSONArray("resume_state")?.let { rArr ->
                for (i in 0 until rArr.length()) {
                    val item = rArr.getJSONObject(i)
                    val fid = item.getInt("file_id")
                    val bm = bitmaps[fid] ?: continue
                    val ranges = item.optJSONArray("verified_ranges") ?: continue
                    for (j in 0 until ranges.length()) {
                        val r = ranges.getJSONArray(j)
                        for (idx in r.getInt(0)..r.getInt(1)) bm.set(idx)
                    }
                }
            }

            var ackedBytes = 0L
            for (fm in rec.manifest.files) {
                val bm = bitmaps[fm.fileId]!!
                for (c in 0 until fm.chunkCount) {
                    if (bm.get(c)) ackedBytes += expectedChunkLen(fm, rec.manifest.chunkSize, c)
                }
            }
            rec.bytesTransferred = ackedBytes

            val msgQueue = LinkedBlockingQueue<Any>()
            activeSendQueues[rec.transferId] = msgQueue
            val readerAlive = AtomicBoolean(true)
            val readerThread = Thread {
                try {
                    while (readerAlive.get() && !Thread.currentThread().isInterrupted) {
                        val fr = WireCodec.readFrame(dis)
                        if (fr.type == WireConstants.FRAME_CONTROL) {
                            msgQueue.offer(WireCodec.parseEnvelope(fr.payload, fr.payloadLength))
                        }
                    }
                } catch (_: InterruptedException) {
                    // Normal shutdown when transfer completes or aborts.
                } catch (t: Throwable) {
                    if (readerAlive.get()) {
                        msgQueue.offer(t)
                    }
                }
            }.apply { isDaemon = true; start() }

            var inFlight = 0
            var sentBytes = ackedBytes
            val initialBytes = ackedBytes
            val startMs = System.currentTimeMillis()
            var lastProgressMs = 0L
            var completedRemote = false
            val wc = WindowController()

            fun handleCtrlEnv(env: com.dropzone.dropzone_app.protocol.ControlEnvelope): String? {
                when (env.type) {
                    "CHUNK_ACK" -> {
                        val fid = env.body.getInt("file_id")
                        val bm = bitmaps[fid]
                        val ranges = env.body.optJSONArray("acked_ranges")
                        if (bm != null && ranges != null) {
                            for (i in 0 until ranges.length()) {
                                val pair = ranges.getJSONArray(i)
                                for (idx in pair.getInt(0)..pair.getInt(1)) {
                                    if (!bm.get(idx)) {
                                        bm.set(idx)
                                        if (inFlight > 0) inFlight--
                                    }
                                }
                            }
                        }
                    }
                    "TRANSFER_COMPLETE" -> {
                        if (!env.body.optBoolean("success", false)) {
                            throw IllegalStateException(env.body.optString("message", "Integrity verification failed"))
                        }
                        completedRemote = true
                    }
                    "TRANSFER_CONTROL" -> {
                        val act = env.body.optString("action")
                        if (act == "cancel" || act == "pause") return act
                    }
                    "ERROR" -> {
                        throw IllegalStateException("${env.body.optString("code")}: ${env.body.optString("message")}")
                    }
                }
                return null
            }

            fun drain(wait: Boolean): String? {
                if (wait) {
                    val item = msgQueue.take()
                    if (item is ControlSignalMarker) return item.action
                    if (item is Throwable) throw item
                    return handleCtrlEnv(item as com.dropzone.dropzone_app.protocol.ControlEnvelope)
                }
                while (true) {
                    val item = msgQueue.poll() ?: return null
                    if (item is ControlSignalMarker) return item.action
                    if (item is Throwable) throw item
                    val sig = handleCtrlEnv(item as com.dropzone.dropzone_app.protocol.ControlEnvelope)
                    if (sig != null) return sig
                }
            }

            val dataOff = WireConstants.FRAME_HEADER_SIZE + WireConstants.CHUNK_HEADER_SIZE
            val frameBuf = ByteArray(dataOff + rec.manifest.chunkSize)
            var abortedAction: String? = null

            try {
                fileLoop@ for ((fileIdx, fm) in rec.manifest.files.withIndex()) {
                    if (fm.size == 0L) continue
                    val uri = Uri.parse(rec.sourceUris[fm.fileId]!!)
                    val bm = bitmaps[fm.fileId]!!
                    val input = context.contentResolver.openInputStream(uri)
                        ?: throw IllegalStateException("ERR_FILE_ACCESS: cannot open ${fm.relPath}")

                    input.use { stream ->
                        var currentOffset = 0L
                        for (chunkIdx in 0 until fm.chunkCount) {
                            val sigLocal = controlSignals[rec.transferId]
                            if (sigLocal != null) {
                                abortedAction = sigLocal
                                break@fileLoop
                            }
                            val sigRemote = drain(false)
                            if (sigRemote != null) {
                                abortedAction = sigRemote
                                break@fileLoop
                            }

                            val chunkOffset = chunkIdx.toLong() * rec.manifest.chunkSize
                            val chunkLen = expectedChunkLen(fm, rec.manifest.chunkSize, chunkIdx)

                            if (bm.get(chunkIdx)) {
                                continue
                            }
                            if (chunkOffset > currentOffset) {
                                skipFully(stream, chunkOffset - currentOffset)
                                currentOffset = chunkOffset
                            }
                            readFullyAt(stream, frameBuf, dataOff, chunkLen)
                            currentOffset += chunkLen

                            while (inFlight >= wc.current) {
                                val sigL = controlSignals[rec.transferId]
                                if (sigL != null) {
                                    abortedAction = sigL
                                    break@fileLoop
                                }
                                val sigR = drain(true)
                                if (sigR != null) {
                                    abortedAction = sigR
                                    break@fileLoop
                                }
                            }

                            WireCodec.writeChunkFrameInto(out, frameBuf, tidBytes, fm.fileId, chunkIdx, chunkLen)
                            inFlight++
                            sentBytes += chunkLen

                            val now = System.currentTimeMillis()
                            wc.observe(now, sentBytes)
                            if (now - lastProgressMs >= 100) {
                                lastProgressMs = now
                                rec.bytesTransferred = sentBytes
                                emitProgress(rec.transferId, sentBytes, rec.manifest.totalBytes, initialBytes, startMs, fm.relPath, fileIdx, rec.manifest.files.size)
                            }
                        }
                    }
                }

                if (abortedAction != null) {
                    runCatching {
                        WireCodec.writeControl(out, "TRANSFER_CONTROL", JSONObject().apply {
                            put("transfer_id", rec.transferId)
                            put("action", abortedAction)
                        })
                    }
                    rec.bytesTransferred = sentBytes
                    rec.state = if (abortedAction == "cancel") "cancelled" else "paused"
                    emitState(rec)
                    return
                }

                while (!completedRemote) {
                    val sigL = controlSignals[rec.transferId]
                    if (sigL != null) {
                        runCatching {
                            WireCodec.writeControl(out, "TRANSFER_CONTROL", JSONObject().apply {
                                put("transfer_id", rec.transferId)
                                put("action", sigL)
                            })
                        }
                        rec.state = if (sigL == "cancel") "cancelled" else "paused"
                        emitState(rec)
                        return
                    }
                    val sigR = drain(true)
                    if (sigR != null) {
                        rec.state = if (sigR == "cancel") "cancelled" else "paused"
                        emitState(rec)
                        return
                    }
                }

                rec.bytesTransferred = rec.manifest.totalBytes
                rec.state = "completed"
                emitState(rec)
                emitProgress(rec.transferId, rec.manifest.totalBytes, rec.manifest.totalBytes, initialBytes, startMs, "", rec.manifest.files.size, rec.manifest.files.size)
            } finally {
                activeSendQueues.remove(rec.transferId)
                readerAlive.set(false)
                readerThread.interrupt()
            }
        } catch (t: Throwable) {
            fail(rec, "ERR_DEVICE_UNAVAILABLE", t.message ?: "Connection interrupted")
        }
    }

    fun receive(
        session: AuthenticatedSession,
        req: TransferRequest,
        downloadTreeUri: String,
        awaitApproval: (TransferRecord) -> ApprovalDecision
    ) {
        val sock = session.socket
        val out = sock.outputStream
        val dis = DataInputStream(sock.inputStream)

        try {
            ManifestValidator.validate(req, session.peer.peerDeviceId, localDeviceId)
        } catch (t: Throwable) {
            runCatching {
                WireCodec.writeControl(out, "TRANSFER_RESPONSE", JSONObject().apply {
                    put("transfer_id", req.transferId)
                    put("accepted", false)
                    put("error_code", "ERR_INVALID_MANIFEST")
                    put("message", t.message ?: "Invalid manifest")
                })
            }
            return
        }

        val tidBytes = WireCodec.uuidToBytes(req.transferId)
        controlSignals.remove(req.transferId)

        val prev = store.get(req.transferId)
        val rec = if (prev != null && prev.direction == "receive" && prev.peerDeviceId == session.peer.peerDeviceId && prev.manifest.totalBytes == req.totalBytes) {
            prev.also { it.state = "pending_approval" }
        } else {
            TransferRecord(
                transferId = req.transferId,
                direction = "receive",
                peerDeviceId = session.peer.peerDeviceId,
                peerName = session.peer.peerName,
                peerOs = session.peer.peerOs,
                peerFingerprint = session.peer.peerFingerprint,
                state = "pending_approval",
                manifest = req
            )
        }
        emitState(rec)

        val decision = awaitApproval(rec)
        if (!decision.accepted) {
            val code = decision.errorCode.ifBlank { "ERR_REJECTED_BY_USER" }
            runCatching {
                WireCodec.writeControl(out, "TRANSFER_RESPONSE", JSONObject().apply {
                    put("transfer_id", req.transferId)
                    put("accepted", false)
                    put("error_code", code)
                    put("message", decision.message.ifBlank { "Declined" })
                })
            }
            rec.state = if (code == "ERR_TRANSFER_CANCELLED") "cancelled" else "declined"
            rec.errorCode = code
            rec.errorMessage = decision.message
            emitState(rec)
            return
        }

        val stagingDir = File(context.cacheDir, "dropzone-staging").apply { mkdirs() }
        val bitmaps = HashMap<Int, BitSet>()
        val filesById = HashMap<Int, FileMetadata>()
        var verifiedBytes = 0L

        for (fm in req.files) {
            filesById[fm.fileId] = fm
            val bm = BitSet(fm.chunkCount)
            if (rec.savedFiles.containsKey(fm.fileId)) {
                bm.set(0, fm.chunkCount)
            } else {
                val tp = rec.tempPaths[fm.fileId]
                if (tp != null && File(tp).exists()) {
                    rec.verifiedRanges[fm.fileId]?.forEach { (s, e) ->
                        for (idx in s..e) bm.set(idx)
                    }
                }
            }
            bitmaps[fm.fileId] = bm
            for (c in 0 until fm.chunkCount) {
                if (bm.get(c)) verifiedBytes += expectedChunkLen(fm, req.chunkSize, c)
            }
        }

        val remaining = (req.totalBytes - verifiedBytes).coerceAtLeast(0L)
        val avail = StatFs(stagingDir.absolutePath).availableBytes
        if (avail < remaining + 64L * 1024L * 1024L) {
            runCatching {
                WireCodec.writeControl(out, "TRANSFER_RESPONSE", JSONObject().apply {
                    put("transfer_id", req.transferId)
                    put("accepted", false)
                    put("error_code", "ERR_INSUFFICIENT_STORAGE")
                    put("message", "Insufficient storage space")
                })
            }
            fail(rec, "ERR_INSUFFICIENT_STORAGE", "Insufficient storage space")
            return
        }

        val openRAFs = HashMap<Int, RandomAccessFile>()
        fun closeAllRAFs() {
            openRAFs.values.forEach { runCatching { it.fd.sync(); it.close() } }
            openRAFs.clear()
        }
        fun deleteAllTemps() {
            closeAllRAFs()
            rec.tempPaths.values.forEach { runCatching { File(it).delete() } }
            rec.tempPaths.clear()
        }

        try {
            val resumeArr = JSONArray()
            for (fm in req.files) {
                val bm = bitmaps[fm.fileId]!!
                val ranges = bitsetToRanges(bm, fm.chunkCount)
                if (ranges.isNotEmpty()) {
                    resumeArr.put(JSONObject().apply {
                        put("file_id", fm.fileId)
                        put("verified_ranges", JSONArray().apply {
                            ranges.forEach { (s, e) -> put(JSONArray().apply { put(s); put(e) }) }
                        })
                    })
                }
                if (fm.size > 0 && !rec.savedFiles.containsKey(fm.fileId)) {
                    val tp = rec.tempPaths[fm.fileId] ?: File(stagingDir, ".dropzone-part-${req.transferId}-${fm.fileId}").absolutePath
                    rec.tempPaths[fm.fileId] = tp
                    val raf = RandomAccessFile(File(tp), "rw")
                    if (raf.length() != fm.size) {
                        raf.setLength(fm.size)
                    }
                    openRAFs[fm.fileId] = raf
                }
            }

            rec.state = "transferring"
            rec.bytesTransferred = verifiedBytes
            emitState(rec)

            WireCodec.writeControl(out, "TRANSFER_RESPONSE", JSONObject().apply {
                put("transfer_id", req.transferId)
                put("accepted", true)
                put("resume_state", resumeArr)
            })

            var receivedBytes = verifiedBytes
            val dirtyFiles = HashSet<Int>()

            fun finalizeFile(fm: FileMetadata) {
                if (rec.savedFiles.containsKey(fm.fileId)) return
                val saved: String
                if (fm.size == 0L) {
                    val emptySha = WireCodec.sha256ThreadLocal().digest().joinToString("") { "%02x".format(it) }
                    require(emptySha.equals(fm.sha256, ignoreCase = true)) { "ERR_HASH_MISMATCH" }
                    saved = publishBytes(null, fm, downloadTreeUri)
                } else {
                    openRAFs.remove(fm.fileId)?.let { runCatching { it.fd.sync(); it.close() } }
                    val tpFile = File(rec.tempPaths[fm.fileId]!!)
                    val actualSha = hashFile(tpFile)
                    require(actualSha.equals(fm.sha256, ignoreCase = true)) { "ERR_HASH_MISMATCH: full file mismatch for ${fm.relPath}" }
                    saved = publishBytes(tpFile, fm, downloadTreeUri)
                    tpFile.delete()
                    rec.tempPaths.remove(fm.fileId)
                }
                rec.savedFiles[fm.fileId] = saved
                rec.verifiedRanges.remove(fm.fileId)
                dirtyFiles.remove(fm.fileId)
                store.recordFileSaved(req.transferId, fm.fileId, saved, receivedBytes)
                WireCodec.writeControl(out, "FILE_COMPLETE", JSONObject().apply {
                    put("transfer_id", req.transferId)
                    put("file_id", fm.fileId)
                    put("saved_name", fm.relPath.substringAfterLast('/'))
                })
            }

            req.files.filter { it.size == 0L }.forEach { finalizeFile(it) }

            val pendingAckIndices = HashMap<Int, MutableList<Int>>()
            var pendingAckCount = 0
            var lastAckMs = System.currentTimeMillis()
            var chunksSinceSave = 0
            val initialBytes = verifiedBytes
            val startMs = System.currentTimeMillis()
            var lastProgressMs = 0L

            fun flushAcks(force: Boolean) {
                if (pendingAckCount == 0) return
                val now = System.currentTimeMillis()
                if (!force && pendingAckCount < 4 && now - lastAckMs < 250) return
                for ((fid, idxs) in pendingAckIndices) {
                    if (idxs.isEmpty()) continue
                    idxs.sort()
                    val ranges = compressSortedIndices(idxs)
                    WireCodec.writeControl(out, "CHUNK_ACK", JSONObject().apply {
                        put("transfer_id", req.transferId)
                        put("file_id", fid)
                        put("acked_ranges", JSONArray().apply {
                            ranges.forEach { (s, e) -> put(JSONArray().apply { put(s); put(e) }) }
                        })
                    })
                }
                pendingAckIndices.clear()
                pendingAckCount = 0
                lastAckMs = now
            }

            fun syncBitmapsToRecord() {
                for ((fid, bm) in bitmaps) {
                    if (rec.savedFiles.containsKey(fid)) {
                        rec.verifiedRanges.remove(fid)
                        continue
                    }
                    if (bm.cardinality() > 0) {
                        rec.verifiedRanges[fid] = bitsetToRanges(bm, filesById[fid]?.chunkCount ?: 0)
                    }
                }
                rec.bytesTransferred = receivedBytes
            }

            fun flushChunkCheckpoint() {
                if (dirtyFiles.isEmpty()) return
                val dirtyRanges = HashMap<Int, List<Pair<Int, Int>>>(dirtyFiles.size)
                for (fid in dirtyFiles) {
                    if (rec.savedFiles.containsKey(fid)) continue
                    val bm = bitmaps[fid] ?: continue
                    val ranges = bitsetToRanges(bm, filesById[fid]?.chunkCount ?: 0)
                    rec.verifiedRanges[fid] = ranges
                    dirtyRanges[fid] = ranges
                }
                store.recordChunksVerified(req.transferId, dirtyRanges, receivedBytes)
                dirtyFiles.clear()
            }

            val pool = ByteArrayPool(24)
            val inFlightFrames = Semaphore(20)
            val hashWorkers = Runtime.getRuntime().availableProcessors().coerceIn(2, 4)
            val verifyPool = Executors.newFixedThreadPool(hashWorkers)
            val resultsQueue = LinkedBlockingQueue<VerifyResult>()
            val readerAlive = AtomicBoolean(true)

            val readerThread = Thread {
                var readSeq = 0L
                try {
                    while (readerAlive.get() && !Thread.currentThread().isInterrupted) {
                        inFlightFrames.acquire()
                        val frame = try {
                            WireCodec.readFramePooled(dis, pool)
                        } catch (t: Throwable) {
                            inFlightFrames.release()
                            throw t
                        }
                        val seq = readSeq++
                        if (frame.type == WireConstants.FRAME_CHUNK_DATA) {
                            verifyPool.execute {
                                try {
                                    val slice = WireCodec.decodeChunkInPlace(frame.payload, frame.payloadLength, tidBytes)
                                    resultsQueue.offer(VerifyResult(seq, frame, slice, null))
                                } catch (t: Throwable) {
                                    resultsQueue.offer(VerifyResult(seq, frame, null, t))
                                }
                            }
                        } else {
                            resultsQueue.offer(VerifyResult(seq, frame, null, null))
                        }
                    }
                } catch (_: InterruptedException) {
                    // Normal shutdown on pause/cancel/completion.
                } catch (t: Throwable) {
                    if (readerAlive.get()) {
                        resultsQueue.offer(VerifyResult(readSeq, null, null, t))
                    }
                }
            }.apply { isDaemon = true; start() }

            fun releaseFrame(frame: WireFrame?) {
                if (frame != null) {
                    pool.release(frame.payload)
                    inFlightFrames.release()
                }
            }

            val pendingResults = HashMap<Long, VerifyResult>()
            var consumeSeq = 0L

            try {
                while (rec.savedFiles.size < req.files.size) {
                    val localSig = controlSignals[req.transferId]
                    if (localSig != null) {
                        runCatching {
                            WireCodec.writeControl(out, "TRANSFER_CONTROL", JSONObject().apply {
                                put("transfer_id", req.transferId)
                                put("action", localSig)
                            })
                        }
                        if (localSig == "cancel") {
                            deleteAllTemps()
                            rec.state = "cancelled"
                        } else {
                            closeAllRAFs()
                            syncBitmapsToRecord()
                            rec.state = "paused"
                        }
                        emitState(rec)
                        return
                    }

                    val msg = pendingResults.remove(consumeSeq)?.also { consumeSeq++ } ?: run {
                        val polled = resultsQueue.poll(100, TimeUnit.MILLISECONDS) ?: continue
                        if (polled.seq != consumeSeq) {
                            pendingResults[polled.seq] = polled
                            continue
                        }
                        consumeSeq++
                        polled
                    }

                    if (msg.error != null) {
                        releaseFrame(msg.frame)
                        throw msg.error
                    }

                    val frame = msg.frame!!
                    try {
                        when (frame.type) {
                            WireConstants.FRAME_KEEPALIVE -> Unit
                            WireConstants.FRAME_CONTROL -> {
                                val env = WireCodec.parseEnvelope(frame.payload, frame.payloadLength)
                                if (env.type == "TRANSFER_CONTROL") {
                                    val act = env.body.optString("action")
                                    if (act == "cancel") {
                                        deleteAllTemps()
                                        rec.state = "cancelled"
                                        emitState(rec)
                                        return
                                    }
                                    if (act == "pause") {
                                        closeAllRAFs()
                                        syncBitmapsToRecord()
                                        rec.state = "paused"
                                        emitState(rec)
                                        return
                                    }
                                } else if (env.type == "ERROR") {
                                    closeAllRAFs()
                                    syncBitmapsToRecord()
                                    fail(rec, env.body.optString("code", "ERR_DEVICE_UNAVAILABLE"), env.body.optString("message", "Sender error"))
                                    return
                                }
                            }
                            WireConstants.FRAME_CHUNK_DATA -> {
                                val slice = msg.slice!!
                                if (!slice.transferIdMatches) continue
                                val fm = filesById[slice.fileId] ?: throw IllegalStateException("ERR_MALFORMED_FRAME: unknown file_id")
                                require(slice.chunkIndex in 0 until fm.chunkCount) { "ERR_MALFORMED_FRAME: chunk index out of range" }
                                val expLen = expectedChunkLen(fm, req.chunkSize, slice.chunkIndex)
                                require(slice.dataLen == expLen) { "ERR_MALFORMED_FRAME: chunk len mismatch" }

                                val bm = bitmaps[fm.fileId]!!
                                if (!bm.get(slice.chunkIndex)) {
                                    val raf = openRAFs[fm.fileId] ?: continue
                                    raf.seek(slice.chunkIndex.toLong() * req.chunkSize)
                                    raf.write(frame.payload, slice.dataOffset, slice.dataLen)
                                    bm.set(slice.chunkIndex)
                                    receivedBytes += slice.dataLen
                                    dirtyFiles.add(fm.fileId)
                                }

                                pendingAckIndices.getOrPut(fm.fileId) { mutableListOf() }.add(slice.chunkIndex)
                                pendingAckCount++
                                chunksSinceSave++

                                val completeNow = bm.cardinality() >= fm.chunkCount
                                flushAcks(completeNow)
                                if (chunksSinceSave >= 16) {
                                    flushChunkCheckpoint()
                                    chunksSinceSave = 0
                                }

                                val now = System.currentTimeMillis()
                                if (now - lastProgressMs >= 100) {
                                    lastProgressMs = now
                                    emitProgress(req.transferId, receivedBytes, req.totalBytes, initialBytes, startMs, fm.relPath, rec.savedFiles.size, req.files.size)
                                }

                                if (completeNow) {
                                    finalizeFile(fm)
                                }
                            }
                        }
                    } finally {
                        releaseFrame(frame)
                    }
                }

                flushAcks(true)
                WireCodec.writeControl(out, "TRANSFER_COMPLETE", JSONObject().apply {
                    put("transfer_id", req.transferId)
                    put("success", true)
                })
                rec.bytesTransferred = req.totalBytes
                rec.state = "completed"
                emitState(rec)
                emitProgress(req.transferId, req.totalBytes, req.totalBytes, initialBytes, startMs, "", req.files.size, req.files.size)
            } finally {
                readerAlive.set(false)
                readerThread.interrupt()
                verifyPool.shutdownNow()
                pendingResults.values.forEach { releaseFrame(it.frame) }
                pendingResults.clear()
                while (true) {
                    val rem = resultsQueue.poll() ?: break
                    releaseFrame(rem.frame)
                }
            }
        } catch (t: Throwable) {
            closeAllRAFs()
            for ((fid, bm) in bitmaps) {
                if (!rec.savedFiles.containsKey(fid) && bm.cardinality() > 0) {
                    rec.verifiedRanges[fid] = bitsetToRanges(bm, filesById[fid]?.chunkCount ?: 0)
                }
            }
            fail(rec, "ERR_DEVICE_UNAVAILABLE", t.message ?: "Transfer interrupted")
        }
    }

    private fun publishBytes(srcTempFile: File?, fm: FileMetadata, downloadTreeUri: String): String {
        val relDir = fm.relPath.substringBeforeLast('/', "")
        val baseName = fm.relPath.substringAfterLast('/')

        if (downloadTreeUri.isNotBlank()) {
            val root = DocumentFile.fromTreeUri(context, Uri.parse(downloadTreeUri))
            if (root != null && root.canWrite()) {
                var dirDoc: DocumentFile = root
                if (relDir.isNotEmpty()) {
                    for (seg in relDir.split('/')) {
                        dirDoc = dirDoc.findFile(seg)?.takeIf { it.isDirectory }
                            ?: dirDoc.createDirectory(seg)
                            ?: throw IllegalStateException("ERR_FILE_ACCESS: cannot create SAF folder $seg")
                    }
                }
                val finalName = pickUniqueSafName(dirDoc, baseName)
                val target = dirDoc.createFile(fm.mimeType.ifBlank { "application/octet-stream" }, finalName)
                    ?: throw IllegalStateException("ERR_FILE_ACCESS: cannot create SAF file $finalName")
                if (srcTempFile != null) {
                    context.contentResolver.openOutputStream(target.uri)?.use { out ->
                        FileInputStream(srcTempFile).use { inp -> inp.copyTo(out, 1024 * 1024) }
                    } ?: throw IllegalStateException("ERR_FILE_ACCESS: cannot write SAF output")
                }
                return target.uri.toString()
            }
        }

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            val subPath = if (relDir.isEmpty()) "${Environment.DIRECTORY_DOWNLOADS}/DropZone" else "${Environment.DIRECTORY_DOWNLOADS}/DropZone/$relDir"
            val values = ContentValues().apply {
                put(MediaStore.Downloads.DISPLAY_NAME, baseName)
                put(MediaStore.Downloads.MIME_TYPE, fm.mimeType.ifBlank { "application/octet-stream" })
                put(MediaStore.Downloads.RELATIVE_PATH, subPath)
                put(MediaStore.Downloads.IS_PENDING, 1)
            }
            val resolver = context.contentResolver
            val itemUri = resolver.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, values)
                ?: throw IllegalStateException("ERR_FILE_ACCESS: MediaStore insert failed")
            if (srcTempFile != null) {
                resolver.openOutputStream(itemUri)?.use { out ->
                    FileInputStream(srcTempFile).use { inp -> inp.copyTo(out, 1024 * 1024) }
                }
            }
            values.clear()
            values.put(MediaStore.Downloads.IS_PENDING, 0)
            resolver.update(itemUri, values, null, null)
            return itemUri.toString()
        }

        val fallbackRoot = File(context.getExternalFilesDir(Environment.DIRECTORY_DOWNLOADS), "DropZone")
        val targetDir = if (relDir.isEmpty()) fallbackRoot else File(fallbackRoot, relDir)
        targetDir.mkdirs()
        var outFile = File(targetDir, baseName)
        if (outFile.exists()) {
            val dot = baseName.lastIndexOf('.')
            val stem = if (dot > 0) baseName.substring(0, dot) else baseName
            val ext = if (dot > 0) baseName.substring(dot) else ""
            var i = 1
            while (outFile.exists()) {
                outFile = File(targetDir, "$stem ($i)$ext")
                i++
            }
        }
        if (srcTempFile != null) {
            FileInputStream(srcTempFile).use { inp ->
                FileOutputStream(outFile).use { out -> inp.copyTo(out, 1024 * 1024) }
            }
        } else {
            outFile.createNewFile()
        }
        return outFile.absolutePath
    }

    private fun pickUniqueSafName(dir: DocumentFile, name: String): String {
        if (dir.findFile(name) == null) return name
        val dot = name.lastIndexOf('.')
        val stem = if (dot > 0) name.substring(0, dot) else name
        val ext = if (dot > 0) name.substring(dot) else ""
        for (i in 1..9999) {
            val cand = "$stem ($i)$ext"
            if (dir.findFile(cand) == null) return cand
        }
        return "${UUID.randomUUID()}-$name"
    }

    private fun hashStream(uri: Uri, buf: ByteArray): Pair<Long, String> {
        val md = WireCodec.sha256ThreadLocal()
        var total = 0L
        context.contentResolver.openInputStream(uri)?.use { inp ->
            while (true) {
                val n = inp.read(buf)
                if (n <= 0) break
                md.update(buf, 0, n)
                total += n
            }
        } ?: throw IllegalStateException("ERR_FILE_ACCESS: cannot open $uri")
        return total to md.digest().joinToString("") { "%02x".format(it) }
    }

    private fun hashFile(file: File): String {
        val md = WireCodec.sha256ThreadLocal()
        val buf = ByteArray(1024 * 1024)
        FileInputStream(file).use { inp ->
            while (true) {
                val n = inp.read(buf)
                if (n <= 0) break
                md.update(buf, 0, n)
            }
        }
        return md.digest().joinToString("") { "%02x".format(it) }
    }

    private fun queryOpenableMeta(uri: Uri): Triple<String, Long, String> {
        var name = uri.lastPathSegment?.substringAfterLast('/') ?: "file"
        var size = -1L
        context.contentResolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE), null, null, null)?.use { c ->
            if (c.moveToFirst()) {
                val nIdx = c.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                val sIdx = c.getColumnIndex(OpenableColumns.SIZE)
                if (nIdx >= 0 && !c.isNull(nIdx)) name = c.getString(nIdx)
                if (sIdx >= 0 && !c.isNull(sIdx)) size = c.getLong(sIdx)
            }
        }
        val mime = context.contentResolver.getType(uri) ?: "application/octet-stream"
        return Triple(name, size, mime)
    }

    private fun emitState(rec: TransferRecord) {
        store.upsert(rec)
        onStateChanged(rec)
    }

    private fun fail(rec: TransferRecord, code: String, msg: String) {
        rec.state = "failed"
        rec.errorCode = code
        rec.errorMessage = msg
        emitState(rec)
    }

    private fun emitProgress(
        transferId: String,
        bytesDone: Long,
        totalBytes: Long,
        initialBytes: Long,
        startMs: Long,
        currentFile: String,
        fileIndex: Int,
        fileCount: Int
    ) {
        val elapsedSec = (System.currentTimeMillis() - startMs) / 1000.0
        val speed = if (elapsedSec > 0.1 && bytesDone > initialBytes) ((bytesDone - initialBytes) / elapsedSec).toLong() else 0L
        val eta = if (speed > 0 && totalBytes > bytesDone) (totalBytes - bytesDone) / speed else 0L
        onProgress(mapOf(
            "transfer_id" to transferId,
            "bytes_transferred" to bytesDone,
            "total_bytes" to totalBytes,
            "speed_bytes_per_sec" to speed,
            "eta_seconds" to eta,
            "current_file" to currentFile,
            "file_index" to fileIndex,
            "file_count" to fileCount
        ))
    }

    private fun expectedChunkLen(fm: FileMetadata, chunkSize: Int, chunkIdx: Int): Int {
        val rem = fm.size - chunkIdx.toLong() * chunkSize
        return if (rem >= chunkSize) chunkSize else rem.toInt()
    }

    private fun bitsetToRanges(bm: BitSet, total: Int): MutableList<Pair<Int, Int>> {
        val out = mutableListOf<Pair<Int, Int>>()
        var start = -1
        for (i in 0 until total) {
            if (bm.get(i)) {
                if (start < 0) start = i
            } else if (start >= 0) {
                out.add(start to (i - 1))
                start = -1
            }
        }
        if (start >= 0) out.add(start to (total - 1))
        return out
    }

    private fun compressSortedIndices(indices: List<Int>): List<Pair<Int, Int>> {
        if (indices.isEmpty()) return emptyList()
        val res = mutableListOf<Pair<Int, Int>>()
        var s = indices[0]
        var e = s
        for (i in 1 until indices.size) {
            val v = indices[i]
            if (v == e + 1) e = v
            else if (v > e) {
                res.add(s to e)
                s = v
                e = v
            }
        }
        res.add(s to e)
        return res
    }

    private fun skipFully(stream: java.io.InputStream, bytes: Long) {
        var rem = bytes
        val scratch = ByteArray(16 * 1024)
        while (rem > 0) {
            val skipped = stream.skip(rem)
            if (skipped > 0) {
                rem -= skipped
                continue
            }
            val n = stream.read(scratch, 0, minOf(scratch.size.toLong(), rem).toInt())
            if (n < 0) throw IllegalStateException("Unexpected EOF while skipping")
            rem -= n
        }
    }

    private fun readFullyAt(stream: java.io.InputStream, buf: ByteArray, dstOffset: Int, len: Int) {
        var off = 0
        while (off < len) {
            val n = stream.read(buf, dstOffset + off, len - off)
            if (n <= 0) throw IllegalStateException("Unexpected EOF while reading chunk")
            off += n
        }
    }
}
