package com.dropzone.dropzone_app.transfer

import com.dropzone.dropzone_app.protocol.ByteArrayPool
import com.dropzone.dropzone_app.protocol.FileMetadata
import com.dropzone.dropzone_app.protocol.TransferRequest
import com.dropzone.dropzone_app.protocol.WireCodec
import com.dropzone.dropzone_app.protocol.WireConstants
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.DataInputStream
import java.io.File
import java.nio.file.Files

class TransferEngineOptTest {

    @Test
    fun windowControllerHysteresisAndBounds() {
        val base = 10_000L
        val wc = WindowController(initial = 8, nowMs = base)
        assertEquals(8, wc.current)

        // Small fluctuations must not alter window.
        for (i in 1..4) {
            wc.observe(base + i * 3000L, i * 1000L)
        }
        assertEquals(8, wc.current)

        // Two sustained >10% improvements grow window by 1, then cooldown holds it.
        val t0 = base + 20_000L
        wc.observe(t0, 40_000L)
        wc.observe(t0 + 3000L, 80_000L)
        assertEquals(9, wc.current)
        wc.observe(t0 + 6000L, 160_000L)
        assertEquals(9, wc.current)

        // Sustained >15% degradation shrinks window back.
        val t1 = t0 + 30_000L
        wc.observe(t1, 190_000L)
        wc.observe(t1 + 3000L, 193_000L)
        assertEquals(8, wc.current)

        assertEquals(WindowController.MAX_WINDOW, WindowController(1000).current)
        assertEquals(WindowController.MIN_WINDOW, WindowController(1).current)
    }

    @Test
    fun zeroCopyChunkFrameRoundTripWithPool() {
        val tidBytes = WireCodec.uuidToBytes("019376a0-8f12-7000-8000-000000000077")
        val chunkSize = WireConstants.MIN_CHUNK_SIZE
        val dataOff = WireConstants.FRAME_HEADER_SIZE + WireConstants.CHUNK_HEADER_SIZE
        val frameBuf = ByteArray(dataOff + chunkSize)

        val expectedData = ByteArray(chunkSize) { i -> ((i * 31) and 0xFF).toByte() }
        System.arraycopy(expectedData, 0, frameBuf, dataOff, chunkSize)

        val out = ByteArrayOutputStream()
        WireCodec.writeChunkFrameInto(out, frameBuf, tidBytes, fileId = 7, chunkIndex = 3, dataLen = chunkSize)

        val pool = ByteArrayPool(4)
        val dis = DataInputStream(ByteArrayInputStream(out.toByteArray()))
        val frame = WireCodec.readFramePooled(dis, pool)
        assertEquals(WireConstants.FRAME_CHUNK_DATA, frame.type)

        val slice = WireCodec.decodeChunkInPlace(frame.payload, frame.payloadLength, tidBytes)
        assertTrue(slice.transferIdMatches)
        assertEquals(7, slice.fileId)
        assertEquals(3, slice.chunkIndex)
        assertEquals(chunkSize, slice.dataLen)

        val actualData = frame.payload.copyOfRange(slice.dataOffset, slice.dataOffset + slice.dataLen)
        assertArrayEquals(expectedData, actualData)

        pool.release(frame.payload)
    }

    @Test
    fun counterMsgIdsAreUnique() {
        val a = WireCodec.newMsgId()
        val b = WireCodec.newMsgId()
        assertNotEquals(a, b)
    }

    @Test
    fun transferStoreWalRecoversEverySavedFileAfterCrash() {
        val dir = Files.createTempDirectory("dz-wal-test").toFile()
        try {
            val tid = "019376a0-8f12-7000-8000-000000000088"
            val req = TransferRequest(
                transferId = tid,
                senderDeviceId = "sender",
                recipientDeviceId = "receiver",
                protocolVersion = 1,
                chunkSize = WireConstants.MIN_CHUNK_SIZE,
                totalBytes = 3L * WireConstants.MIN_CHUNK_SIZE,
                fileCount = 3,
                files = listOf(
                    FileMetadata(1, "a.bin", WireConstants.MIN_CHUNK_SIZE.toLong(), "application/octet-stream", "a".repeat(64), 1, 0L),
                    FileMetadata(2, "b.bin", WireConstants.MIN_CHUNK_SIZE.toLong(), "application/octet-stream", "b".repeat(64), 1, 0L),
                    FileMetadata(3, "c.bin", WireConstants.MIN_CHUNK_SIZE.toLong(), "application/octet-stream", "c".repeat(64), 1, 0L)
                )
            )
            val store1 = TransferStore(dir)
            val rec = TransferRecord(
                transferId = tid,
                direction = "receive",
                peerDeviceId = "sender",
                peerName = "Sender",
                peerOs = "linux",
                peerFingerprint = "fp",
                state = "transferring",
                manifest = req,
                tempPaths = linkedMapOf(1 to "/tmp/1", 2 to "/tmp/2", 3 to "/tmp/3")
            )
            store1.upsert(rec)
            store1.recordChunksVerified(tid, mapOf(3 to listOf(0 to 0)), 65536L)
            store1.recordFileSaved(tid, 1, "content://downloads/1", 131072L)
            store1.recordFileSaved(tid, 2, "content://downloads/2", 196608L)
            store1.close()

            val walFile = File(dir, "transfers.wal")
            assertTrue(walFile.exists())
            // Simulate a partial trailing WAL line from a crash.
            walFile.appendText("{\"seq\":999,\"op\":\"file_saved\",\"tid\":\"trunc")

            val store2 = TransferStore(dir)
            val recovered = store2.get(tid)
            assertNotNull(recovered)
            assertEquals("paused", recovered!!.state)
            assertEquals("content://downloads/1", recovered.savedFiles[1])
            assertEquals("content://downloads/2", recovered.savedFiles[2])
            assertFalse(recovered.tempPaths.containsKey(1))
            assertEquals(listOf(0 to 0), recovered.verifiedRanges[3])

            store2.upsert(recovered)
            store2.close()
            assertFalse(walFile.exists())
        } finally {
            dir.deleteRecursively()
        }
    }
}
