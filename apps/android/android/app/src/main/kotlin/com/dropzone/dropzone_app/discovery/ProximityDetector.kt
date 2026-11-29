package com.dropzone.dropzone_app.discovery

import java.util.concurrent.ConcurrentHashMap
import kotlin.math.roundToInt

/**
 * Detects close physical proximity ("NameDrop" range, roughly < 20-35 cm) from
 * BLE advertisement RSSI using an exponential moving average, hysteresis, and cooldown.
 */
class ProximityDetector(
    private val onCloseProximity: (tagHex: String, rssi: Int) -> Unit
) {
    companion object {
        private const val ALPHA = 0.55
        private const val TRIGGER_DBM = -58.0
        private const val RELEASE_DBM = -68.0
        private const val COOLDOWN_MS = 10_000L
        private const val STALE_MS = 4_000L
    }

    private data class Track(
        var emaRssi: Double,
        var inCloseZone: Boolean = false,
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
            Track(emaRssi = rssi.toDouble(), lastTriggerMs = prev?.lastTriggerMs ?: 0L, lastSeenMs = now)
        } else {
            // Fast-converge when a previously distant phone is suddenly brought right up to this device
            if (!prev.inCloseZone && prev.emaRssi < RELEASE_DBM && rssi >= -55) {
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
            }
            return
        }

        if (track.emaRssi >= TRIGGER_DBM && (now - track.lastTriggerMs) >= COOLDOWN_MS) {
            track.inCloseZone = true
            track.lastTriggerMs = now
            onCloseProximity(tagHex, track.emaRssi.roundToInt())
        }
    }

    @Synchronized
    fun reset() {
        tracks.clear()
    }
}
