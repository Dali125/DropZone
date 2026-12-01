package com.dropzone.dropzone_app.discovery

import org.junit.Assert.assertEquals
import org.junit.Test

class ProximityDetectorTest {

    private fun detectorWithRecorder(): Pair<ProximityDetector, MutableList<Pair<String, Int>>> {
        val triggers = mutableListOf<Pair<String, Int>>()
        val detector = ProximityDetector { tag, rssi -> triggers.add(tag to rssi) }
        return detector to triggers
    }

    @Test
    fun nearbyRangeNeverTriggersNameDrop() {
        val (detector, triggers) = detectorWithRecorder()

        // A peer sitting across the room / in the next room used to trip the -58 dBm gate.
        repeat(30) { detector.onRssiSample("peer-a", -55, true) }
        repeat(30) { detector.onRssiSample("peer-a", -62, true) }

        assertEquals(0, triggers.size)
    }

    @Test
    fun singleStrongSampleDoesNotTrigger() {
        val (detector, triggers) = detectorWithRecorder()

        detector.onRssiSample("peer-a", -36, true)

        // One reflected/saturated packet is not proof of touch.
        assertEquals(0, triggers.size)
    }

    @Test
    fun sustainedTouchTriggersExactlyOnce() {
        val (detector, triggers) = detectorWithRecorder()

        repeat(3) { detector.onRssiSample("peer-a", -36, true) }
        assertEquals(1, triggers.size)
        assertEquals("peer-a", triggers[0].first)

        // Continuing to touch must not re-open the popup.
        repeat(20) { detector.onRssiSample("peer-a", -36, true) }
        assertEquals(1, triggers.size)
    }

    @Test
    fun cooldownBlocksImmediateRetriggerAfterLeavingTouchRange() {
        val (detector, triggers) = detectorWithRecorder()

        repeat(3) { detector.onRssiSample("peer-a", -36, true) }
        assertEquals(1, triggers.size)

        // Peer moves away: release the touch zone, then comes straight back.
        repeat(8) { detector.onRssiSample("peer-a", -70, true) }
        repeat(3) { detector.onRssiSample("peer-a", -36, true) }

        assertEquals(1, triggers.size)
    }

    @Test
    fun disabledDetectorIgnoresEvenTouchStrengthSamples() {
        val (detector, triggers) = detectorWithRecorder()

        repeat(10) { detector.onRssiSample("peer-a", -30, false) }

        assertEquals(0, triggers.size)
    }
}
