package com.dropzone.dropzone_app.discovery

import java.util.concurrent.ConcurrentHashMap
import kotlin.math.roundToInt

/**
 * Detects *touch-level* physical proximity ("NameDrop" range) from BLE advertisement RSSI.
 *
 * Regular "there is a phone somewhere nearby" signal levels are deliberately ignored:
 * the wave/popup only fires after several consecutive, near-saturated samples consistent
 * with the two devices being held together (roughly <= 10 cm). Hysteresis plus a long
 * cooldown stop the prompt from reappearing while a peer remains in range.
 */
class ProximityDetector(
    private val onCloseProximity: (tagHex: String, rssi: Int) -> Unit
) {
    companion object {
        private const val ALPHA = 0.55

        // Advertisements use TX_POWER_HIGH. At touch/near-contact range the received
        // signal is around -35 dBm or stronger; ordinary "nearby" range is -55 dBm and
        // below. Keep the gate as tight as possible so only contact triggers NameDrop.
        private const val TRIGGER_DBM = -38.0
        private const val RELEASE_DBM = -48.0

        // A single strong reading is not enough: require a short sustained streak so
        // reflection/RSSI spikes from a device across the room cannot open the popup.
        private const val REQUIRED_CLOSE_SAMPLES = 3
        private const val CLOSE_SAMPLE_WINDOW_MS = 1_500L

        // Once triggered, do not prompt again until the device leaves the touch zone
        // and a full cooldown has elapsed.
        private const val COOLDOWN_MS = 30_000L

        // A gap in samples means the peer is no longer continuously next to us.
        private const val STALE_MS = 1_500L
    }

    private data class Track(
        var emaRssi: Double,
        var inCloseZone: Boolean = false,
        var closeSampleCount: Int = 0,
        var firstCloseSampleMs: Long = 0L,
        var lastTriggerMs: Long = 0L,
        var lastSeenMs: Long = 0L
    )

    private val tracks = ConcurrentHashMap<String, Track>()

    @Synchronized
    fun onRssiSample(tagHex: String, rssi: Int, enabled: Boolean) {
        if (!enabled) return
        // Ignore obviously bogus/saturating readings
        if (rssi > 20 || rssi < -110) return

        val now = System.currentTimeMillis()
        val prev = tracks[tagHex]
        val track = if (prev == null || (now - prev.lastSeenMs) > STALE_MS) {
            // Any gap resets the touch streak (but keeps the cooldown timestamp).
            Track(emaRssi = rssi.toDouble(), lastTriggerMs = prev?.lastTriggerMs ?: 0L, lastSeenMs = now)
        } else {
            // Only an already touch-strength sample may jump the average instantly.
            // Weaker "nearby" signals must accumulate slowly and never reach the gate.
            if (!prev.inCloseZone && rssi >= TRIGGER_DBM) {
                prev.emaRssi = rssi.toDouble()
            } else {
                prev.emaRssi = ALPHA * rssi + (1.0 - ALPHA) * prev.emaRssi
            }
            prev.lastSeenMs = now
            prev
        }
        tracks[tagHex] = track

        if (track.inCloseZone) {
            if (track.emaRssi <= RELEASE_DBM) {
                track.inCloseZone = false
                track.closeSampleCount = 0
                track.firstCloseSampleMs = 0L
            }
            return
        }

        if (track.emaRssi >= TRIGGER_DBM) {
            if (track.closeSampleCount == 0 || now - track.firstCloseSampleMs > CLOSE_SAMPLE_WINDOW_MS) {
                track.closeSampleCount = 0
                track.firstCloseSampleMs = now
            }
            track.closeSampleCount++
            if (track.closeSampleCount >= REQUIRED_CLOSE_SAMPLES &&
                (now - track.lastTriggerMs) >= COOLDOWN_MS
            ) {
                track.inCloseZone = true
                track.lastTriggerMs = now
                track.closeSampleCount = 0
                track.firstCloseSampleMs = 0L
                onCloseProximity(tagHex, track.emaRssi.roundToInt())
            }
        } else {
            track.closeSampleCount = 0
            track.firstCloseSampleMs = 0L
        }
    }

    @Synchronized
    fun reset() {
        tracks.clear()
    }
}
