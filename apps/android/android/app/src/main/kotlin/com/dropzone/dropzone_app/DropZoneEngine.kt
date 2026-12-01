package com.dropzone.dropzone_app

import android.content.Context
import android.net.Uri
import android.os.Handler
import android.os.Looper
import com.dropzone.dropzone_app.discovery.BleDiscoveryManager
import com.dropzone.dropzone_app.discovery.DeviceRegistry
import com.dropzone.dropzone_app.discovery.MdnsDiscoveryManager
import com.dropzone.dropzone_app.discovery.ProximityDetector
import com.dropzone.dropzone_app.identity.DeviceIdentity
import com.dropzone.dropzone_app.identity.DeviceIdentityManager
import com.dropzone.dropzone_app.identity.TrustStore
import com.dropzone.dropzone_app.identity.TrustedPeer
import com.dropzone.dropzone_app.overlay.ProximityOverlayManager
import com.dropzone.dropzone_app.protocol.TransferRequest
import com.dropzone.dropzone_app.protocol.WireCodec
import com.dropzone.dropzone_app.protocol.WireConstants
import com.dropzone.dropzone_app.security.AuthenticatedSession
import com.dropzone.dropzone_app.security.LocalDeviceInfo
import com.dropzone.dropzone_app.security.TlsHandshakeEngine
import com.dropzone.dropzone_app.service.DropZoneForegroundService
import com.dropzone.dropzone_app.storage.SettingsStore
import com.dropzone.dropzone_app.transfer.ApprovalDecision
import com.dropzone.dropzone_app.transfer.TransferEngine
import com.dropzone.dropzone_app.transfer.TransferRecord
import com.dropzone.dropzone_app.transfer.TransferStore
import org.json.JSONObject
import java.net.Inet4Address
import java.net.InetAddress
import java.net.NetworkInterface
import java.util.UUID
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executors
import java.util.concurrent.ScheduledFuture
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import javax.net.ssl.SSLServerSocket
import javax.net.ssl.SSLSocket

class DropZoneEngine private constructor(
    private val context: Context
) {
    companion object {
        @Volatile
        private var instance: DropZoneEngine? = null

        fun getInstance(context: Context): DropZoneEngine {
            return instance ?: synchronized(this) {
                instance ?: DropZoneEngine(context.applicationContext).also { instance = it }
            }
        }
    }

    @Volatile
    private var eventListener: ((Map<String, Any?>) -> Unit)? = null

    fun setEventListener(listener: ((Map<String, Any?>) -> Unit)?) {
        eventListener = listener
    }

    private val mainHandler = Handler(Looper.getMainLooper())
    private val ioPool = Executors.newCachedThreadPool()
    private val scheduler = Executors.newSingleThreadScheduledExecutor()

    private val identity: DeviceIdentity = DeviceIdentityManager.loadOrCreate()
    private val settingsStore = SettingsStore(context)
    private val trustStore = TrustStore(context)
    private val transferStore = TransferStore(context)

    private val tlsEngine = TlsHandshakeEngine(identity) {
        LocalDeviceInfo(deviceName = settingsStore.get().deviceName)
    }
    private val registry = DeviceRegistry(identity.deviceId)
    private val activeTransferCount = AtomicInteger(0)
    private val pendingApprovals = ConcurrentHashMap<String, ArrayBlockingQueue<ApprovalDecision>>()

    private val transferEngine = TransferEngine(
        context = context,
        localDeviceId = identity.deviceId,
        store = transferStore,
        onStateChanged = { rec ->
            emit(mapOf("type" to "transfer_state", "transfer" to rec.toMap()))
            if (rec.state == "transferring" || rec.state == "connecting") {
                DropZoneForegroundService.startOrUpdate(
                    context = context,
                    title = if (rec.direction == "send") "Sending to ${rec.peerName}" else "Receiving from ${rec.peerName}",
                    text = "${rec.manifest.fileCount} file(s)",
                    activeTransfer = true
                )
            } else if (rec.isTerminal() || rec.state == "paused") {
                if (activeTransferCount.get() <= 0) {
                    refreshIdleForegroundService()
                }
                if (rec.state == "completed" && rec.direction == "receive") {
                    DropZoneForegroundService.notifyAlert(
                        context,
                        rec.transferId.hashCode(),
                        "Transfer Complete",
                        "Saved ${rec.manifest.fileCount} file(s) from ${rec.peerName} to Downloads"
                    )
                }
            }
        },
        onProgress = { prog ->
            emit(mapOf("type" to "transfer_progress", "progress" to prog))
            val total = (prog["total_bytes"] as? Long) ?: 0L
            val done = (prog["bytes_transferred"] as? Long) ?: 0L
            val pct = if (total > 0) ((done * 100L) / total).toInt().coerceIn(0, 100) else 0
            val cur = prog["current_file"]?.toString() ?: ""
            DropZoneForegroundService.startOrUpdate(
                context = context,
                title = "DropZone Transfer ($pct%)",
                text = cur,
                progressPct = pct,
                activeTransfer = true
            )
        }
    )

    private var serverSocket: SSLServerSocket? = null
    private var bleManager: BleDiscoveryManager? = null
    private var mdnsManager: MdnsDiscoveryManager? = null
    private var sweepTask: ScheduledFuture<*>? = null
    private var running = false
    private var appInForeground = true
    private var listenPort = WireConstants.DEFAULT_PORT

    private val overlayManager = ProximityOverlayManager(context)
    private val proximityDetector = ProximityDetector { tagHex, rssi ->
        handleCloseProximity(tagHex, rssi)
    }

    init {
        registry.subscribe { peers ->
            emit(mapOf("type" to "devices", "devices" to peers))
        }
    }

    fun setAppForeground(inForeground: Boolean) {
        appInForeground = inForeground
        if (inForeground) {
            overlayManager.dismiss()
            ensureForegroundIfRunning()
        }
    }

    fun canDrawOverlays(): Boolean = overlayManager.canDrawOverlays()

    fun triggerNameDropTest(outsideOverlay: Boolean = false): Boolean {
        if (outsideOverlay && !overlayManager.canDrawOverlays()) {
            return false
        }
        val cfg = settingsStore.get()
        val peer = registry.snapshot().firstOrNull()
        val deviceId = peer?.get("device_id")?.toString() ?: "preview-peer"
        val peerName = peer?.get("name")?.toString() ?: "Pixel 9 Pro"
        val peerOs = peer?.get("os")?.toString() ?: "android"
        // Preview uses the same touch-level signal as the real proximity detector.
        emitNameDrop(deviceId, peerName, peerOs, -36, cfg.deviceName, showSystemOverlay = outsideOverlay)
        return true
    }

    private fun handleCloseProximity(tagHex: String, rssi: Int) {
        val cfg = settingsStore.get()
        if (!cfg.nameDropEnabled || cfg.visibility == "hidden") return
        val peer = registry.snapshot().firstOrNull { it["tag_hex"] == tagHex } ?: return
        val deviceId = peer["device_id"]?.toString() ?: return
        val peerName = peer["name"]?.toString() ?: "Nearby Device"
        val peerOs = peer["os"]?.toString() ?: "unknown"
        emitNameDrop(deviceId, peerName, peerOs, rssi, cfg.deviceName, showSystemOverlay = !appInForeground)
    }

    private fun emitNameDrop(
        deviceId: String,
        peerName: String,
        peerOs: String,
        rssi: Int,
        selfName: String,
        showSystemOverlay: Boolean
    ) {
        emit(
            mapOf(
                "type" to "name_drop",
                "device_id" to deviceId,
                "peer_name" to peerName,
                "peer_os" to peerOs,
                "rssi" to rssi,
                "self_name" to selfName,
                "outside_app" to showSystemOverlay
            )
        )
        if (showSystemOverlay) {
            if (overlayManager.canDrawOverlays()) {
                overlayManager.showNameDropWave(deviceId, peerName, peerOs, rssi)
            } else {
                overlayManager.playHaptics()
                DropZoneForegroundService.notifyAlert(
                    context,
                    deviceId.hashCode(),
                    "DropZone Proximity • $peerName",
                    "Tap to share nearby ($rssi dBm)"
                )
            }
        } else {
            overlayManager.playHaptics()
        }
    }

    private fun refreshIdleForegroundService() {
        val cfg = settingsStore.get()
        if (running && cfg.backgroundServiceEnabled && cfg.visibility != "hidden") {
            DropZoneForegroundService.startOrUpdate(
                context = context,
                title = "DropZone Always Ready",
                text = "Visible as ${cfg.deviceName} • Port $listenPort • Touch phones to share",
                progressPct = -1,
                activeTransfer = false
            )
        } else if (running && activeTransferCount.get() > 0) {
            // Keep running while transfers are in flight.
        } else if (!cfg.backgroundServiceEnabled && activeTransferCount.get() <= 0) {
            DropZoneForegroundService.stop(context)
        }
    }

    fun getSelfInfo(): Map<String, Any?> {
        val cfg = settingsStore.get()
        return mapOf(
            "device_id" to identity.deviceId,
            "device_name" to cfg.deviceName,
            "fingerprint" to identity.fingerprint,
            "ble_tag" to identity.shortId,
            "port" to listenPort,
            "lan_ips" to activeLanIps(),
            "running" to running,
            "visibility" to cfg.visibility,
            "background_service_enabled" to cfg.backgroundServiceEnabled,
            "namedrop_enabled" to cfg.nameDropEnabled,
            "can_draw_overlays" to overlayManager.canDrawOverlays()
        )
    }

    fun isRunning(): Boolean = running

    fun ensureForegroundIfRunning() {
        if (running) {
            refreshIdleForegroundService()
        }
    }

    @Synchronized
    fun startDiscovery() {
        val cfg = settingsStore.get()
        if (cfg.visibility == "hidden") {
            stopDiscovery()
            return
        }
        if (running) {
            refreshIdleForegroundService()
            emit(mapOf("type" to "devices", "devices" to registry.snapshot()))
            return
        }
        running = true

        val server = runCatching { tlsEngine.createServerSocket(WireConstants.DEFAULT_PORT) }
            .getOrElse { tlsEngine.createServerSocket(0) }
        serverSocket = server
        listenPort = server.localPort

        ioPool.execute { acceptLoop(server) }

        bleManager = BleDiscoveryManager(
            context = context,
            identity = identity,
            deviceName = cfg.deviceName,
            tcpPort = listenPort,
            registry = registry,
            onStatus = { status -> emitStatus(status) },
            onBleRssi = { tagHex, rssi ->
                proximityDetector.onRssiSample(tagHex, rssi, settingsStore.get().nameDropEnabled)
            }
        ).also { it.start() }

        mdnsManager = MdnsDiscoveryManager(context, identity, cfg.deviceName, listenPort, registry) { status ->
            emitStatus(status)
        }.also { it.start() }

        sweepTask = scheduler.scheduleAtFixedRate({ registry.sweep() }, 2, 2, TimeUnit.SECONDS)
        refreshIdleForegroundService()
        emit(mapOf("type" to "self", "self" to getSelfInfo()))
        emitStatus("Discovering nearby Windows, Linux & Android peers on port $listenPort")
    }

    @Synchronized
    fun stopDiscovery() {
        if (!running) return
        running = false
        sweepTask?.cancel(false)
        sweepTask = null
        bleManager?.stop()
        bleManager = null
        mdnsManager?.stop()
        mdnsManager = null
        proximityDetector.reset()
        runCatching { serverSocket?.close() }
        serverSocket = null
        if (activeTransferCount.get() <= 0) {
            DropZoneForegroundService.stop(context)
        }
        emit(mapOf("type" to "self", "self" to getSelfInfo()))
        emitStatus("Discovery paused")
    }

    fun listDevices(): List<Map<String, Any?>> = registry.snapshot()
    fun listTransfers(includeCompleted: Boolean): List<Map<String, Any?>> = transferStore.list(includeCompleted)
    fun getHistory(): List<Map<String, Any?>> = transferStore.history()
    fun getSettings(): Map<String, Any?> = settingsStore.get().toMap()
    fun listTrusted(): List<Map<String, Any?>> = trustStore.list()

    fun updateSettings(
        deviceName: String?,
        visibility: String?,
        downloadTreeUri: String?,
        autoAcceptTrusted: Boolean?,
        backgroundServiceEnabled: Boolean? = null,
        nameDropEnabled: Boolean? = null,
        themeMode: String? = null,
        themePalette: String? = null
    ): Map<String, Any?> {
        val prev = settingsStore.get()
        val next = settingsStore.update(
            deviceName = deviceName,
            visibility = visibility,
            downloadTreeUri = downloadTreeUri,
            autoAcceptTrusted = autoAcceptTrusted,
            backgroundServiceEnabled = backgroundServiceEnabled,
            nameDropEnabled = nameDropEnabled,
            themeMode = themeMode,
            themePalette = themePalette
        )
        if (prev.deviceName != next.deviceName || prev.visibility != next.visibility) {
            stopDiscovery()
            if (next.visibility != "hidden") {
                startDiscovery()
            }
        } else {
            refreshIdleForegroundService()
        }
        emit(mapOf("type" to "self", "self" to getSelfInfo()))
        return next.toMap()
    }

    fun addTrusted(
        deviceId: String,
        displayName: String,
        deviceType: String,
        os: String,
        fingerprint: String,
        autoAccept: Boolean
    ): Boolean {
        trustStore.addOrUpdate(
            TrustedPeer(
                deviceId = deviceId,
                displayName = displayName,
                deviceType = deviceType,
                os = os,
                fingerprint = fingerprint,
                autoAccept = autoAccept
            )
        )
        return true
    }

    fun removeTrusted(deviceId: String): Boolean {
        trustStore.remove(deviceId)
        return true
    }

    fun sendTransfer(
        targetDeviceId: String,
        fileUriStrings: List<String>,
        folderTreeUriString: String?,
        callback: (Result<String>) -> Unit
    ) {
        val peer = registry.find(targetDeviceId)
        if (peer == null || peer.endpoints.isEmpty()) {
            callback(Result.failure(IllegalStateException("Target device is unavailable on local Wi-Fi.")))
            return
        }

        ioPool.execute {
            activeTransferCount.incrementAndGet()
            try {
                val tid = UUID.randomUUID().toString()
                val fileUris = fileUriStrings.map { Uri.parse(it) }
                val folderUri = folderTreeUriString?.takeIf { it.isNotBlank() }?.let { Uri.parse(it) }
                val (manifest, sourceMap) = transferEngine.buildManifestFromUris(tid, peer.deviceId, fileUris, folderUri)

                val rec = TransferRecord(
                    transferId = tid,
                    direction = "send",
                    peerDeviceId = peer.deviceId,
                    peerName = peer.name,
                    peerOs = peer.os,
                    peerFingerprint = peer.fingerprint,
                    state = "connecting",
                    manifest = manifest,
                    sourceUris = sourceMap.toMutableMap()
                )
                transferStore.upsert(rec)
                emit(mapOf("type" to "transfer_state", "transfer" to rec.toMap()))
                mainHandler.post { callback(Result.success(tid)) }

                val session = dialPeer(peer.endpoints, peer.deviceId)
                session.socket.use {
                    transferEngine.send(session, rec)
                }
            } catch (t: Throwable) {
                mainHandler.post { callback(Result.failure(t)) }
            } finally {
                if (activeTransferCount.decrementAndGet() <= 0) {
                    refreshIdleForegroundService()
                }
            }
        }
    }

    fun resumeTransfer(transferId: String, callback: (Result<Boolean>) -> Unit) {
        val rec = transferStore.get(transferId)
        if (rec == null || rec.direction != "send") {
            callback(Result.failure(IllegalStateException("Cannot resume this transfer from this device.")))
            return
        }
        val peer = registry.find(rec.peerDeviceId)
        if (peer == null || peer.endpoints.isEmpty()) {
            callback(Result.failure(IllegalStateException("Peer is currently unavailable.")))
            return
        }
        ioPool.execute {
            activeTransferCount.incrementAndGet()
            try {
                val session = dialPeer(peer.endpoints, peer.deviceId)
                session.socket.use {
                    transferEngine.send(session, rec)
                }
                mainHandler.post { callback(Result.success(true)) }
            } catch (t: Throwable) {
                rec.state = "paused"
                rec.errorMessage = t.message ?: "Unable to reconnect"
                transferStore.upsert(rec)
                emit(mapOf("type" to "transfer_state", "transfer" to rec.toMap()))
                mainHandler.post { callback(Result.failure(t)) }
            } finally {
                if (activeTransferCount.decrementAndGet() <= 0) {
                    refreshIdleForegroundService()
                }
            }
        }
    }

    fun acceptTransfer(transferId: String): Boolean {
        val q = pendingApprovals[transferId] ?: return false
        q.offer(ApprovalDecision(accepted = true))
        return true
    }

    fun rejectTransfer(transferId: String): Boolean {
        val q = pendingApprovals[transferId] ?: return false
        q.offer(ApprovalDecision(accepted = false, errorCode = "ERR_REJECTED_BY_USER", message = "Declined by user"))
        return true
    }

    fun pauseTransfer(transferId: String): Boolean = transferEngine.requestControl(transferId, "pause")

    fun cancelTransfer(transferId: String): Boolean {
        pendingApprovals[transferId]?.offer(
            ApprovalDecision(accepted = false, errorCode = "ERR_TRANSFER_CANCELLED", message = "Cancelled")
        )
        return transferEngine.requestControl(transferId, "cancel")
    }

    fun connectPeer(deviceId: String, callback: (Result<Map<String, Any?>>) -> Unit) {
        val peer = registry.find(deviceId)
        if (peer == null || peer.endpoints.isEmpty()) {
            callback(Result.failure(IllegalStateException("Device has no reachable local Wi-Fi endpoint yet.")))
            return
        }
        ioPool.execute {
            try {
                val expectedId = if (peer.deviceId.length == 43) peer.deviceId else null
                val session = dialPeer(peer.endpoints, expectedId)
                session.socket.use {
                    registry.markVerified(session.peer.peerDeviceId)
                    val out = mapOf(
                        "peer_device_id" to session.peer.peerDeviceId,
                        "peer_name" to session.peer.peerName,
                        "peer_os" to session.peer.peerOs,
                        "peer_fingerprint" to session.peer.peerFingerprint,
                        "selected_version" to session.peer.selectedVersion,
                        "capabilities" to session.peer.capabilities
                    )
                    mainHandler.post { callback(Result.success(out)) }
                }
            } catch (t: Throwable) {
                mainHandler.post { callback(Result.failure(t)) }
            }
        }
    }

    private fun dialPeer(endpoints: List<com.dropzone.dropzone_app.discovery.Endpoint>, expectedId: String?): AuthenticatedSession {
        val ordered = endpoints.sortedByDescending { ep ->
            val addr = runCatching { InetAddress.getByName(ep.ip) }.getOrNull()
            when {
                addr is Inet4Address && addr.isSiteLocalAddress -> 100
                addr is Inet4Address -> 80
                addr != null && !addr.isLinkLocalAddress -> 60
                else -> 10
            }
        }
        var lastErr: Throwable? = null
        for (ep in ordered) {
            try {
                return tlsEngine.openInitiatorSession(ep.ip, ep.port, expectedId)
            } catch (t: Throwable) {
                lastErr = t
            }
        }
        throw lastErr ?: IllegalStateException("Connection failed")
    }

    private fun acceptLoop(server: SSLServerSocket) {
        while (running && !server.isClosed) {
            try {
                val client = server.accept() as SSLSocket
                ioPool.execute { handleInbound(client) }
            } catch (_: Throwable) {
                if (!running || server.isClosed) break
            }
        }
    }

    private fun handleInbound(client: SSLSocket) {
        runCatching {
            val session = tlsEngine.acceptResponderSession(client)
            session.socket.use { sock ->
                val cfg = settingsStore.get()
                if (cfg.visibility == "hidden") return
                if (cfg.visibility == "trusted_only" && !trustStore.isTrusted(session.peer.peerDeviceId)) return

                registry.markVerified(session.peer.peerDeviceId)
                val env = WireCodec.readControl(sock.inputStream)
                if (env.type != "TRANSFER_REQUEST") return

                val req = TransferRequest.fromJson(env.body)
                activeTransferCount.incrementAndGet()
                try {
                    transferEngine.receive(session, req, cfg.downloadTreeUri) { rec ->
                        awaitUserApproval(rec, session)
                    }
                } finally {
                    if (activeTransferCount.decrementAndGet() <= 0) {
                        refreshIdleForegroundService()
                    }
                }
            }
        }.onFailure { err ->
            emitStatus("Inbound connection closed: ${err.message}")
        }
    }

    private fun awaitUserApproval(rec: TransferRecord, session: AuthenticatedSession): ApprovalDecision {
        val cfg = settingsStore.get()
        if (cfg.autoAcceptTrusted && trustStore.canAutoAccept(session.peer.peerDeviceId)) {
            return ApprovalDecision(accepted = true)
        }

        val q = ArrayBlockingQueue<ApprovalDecision>(1)
        pendingApprovals[rec.transferId] = q
        try {
            emit(mapOf(
                "type" to "transfer_incoming",
                "transfer_id" to rec.transferId,
                "sender" to mapOf(
                    "device_id" to session.peer.peerDeviceId,
                    "name" to session.peer.peerName,
                    "device_type" to session.peer.peerType,
                    "os" to session.peer.peerOs,
                    "fingerprint" to session.peer.peerFingerprint,
                    "trusted" to trustStore.isTrusted(session.peer.peerDeviceId)
                ),
                "total_size" to rec.manifest.totalBytes,
                "file_count" to rec.manifest.fileCount,
                "files" to rec.manifest.files.map { it.toMap() }
            ))
            DropZoneForegroundService.notifyAlert(
                context,
                rec.transferId.hashCode(),
                "Incoming DropZone Transfer",
                "${session.peer.peerName} wants to send ${rec.manifest.fileCount} file(s)"
            )
            return q.poll(5, TimeUnit.MINUTES)
                ?: ApprovalDecision(accepted = false, errorCode = "ERR_REJECTED_BY_USER", message = "Approval timed out")
        } finally {
            pendingApprovals.remove(rec.transferId)
        }
    }

    private fun activeLanIps(): List<String> = runCatching {
        NetworkInterface.getNetworkInterfaces().toList()
            .filter { it.isUp && !it.isLoopback }
            .flatMap { it.inetAddresses.toList() }
            .filter { it is Inet4Address && !it.isLoopbackAddress && !it.isLinkLocalAddress }
            .mapNotNull { it.hostAddress }
    }.getOrDefault(emptyList())

    private fun emitStatus(message: String) {
        emit(mapOf("type" to "status", "message" to message))
    }

    private fun emit(payload: Map<String, Any?>) {
        val listener = eventListener ?: return
        mainHandler.post { listener(payload) }
    }

    fun onUiDetached() {
        eventListener = null
        val cfg = settingsStore.get()
        if (!cfg.backgroundServiceEnabled && activeTransferCount.get() <= 0) {
            stopDiscovery()
            DropZoneForegroundService.stop(context)
        }
    }

    fun dispose() {
        stopDiscovery()
        DropZoneForegroundService.stop(context)
        ioPool.shutdownNow()
        scheduler.shutdownNow()
    }
}
