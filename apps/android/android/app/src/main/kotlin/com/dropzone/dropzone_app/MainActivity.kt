package com.dropzone.dropzone_app

import android.Manifest
import android.app.Activity
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.provider.OpenableColumns
import android.provider.Settings
import androidx.core.app.ActivityCompat
import androidx.core.content.ContextCompat
import androidx.documentfile.provider.DocumentFile
import com.dropzone.dropzone_app.overlay.ProximityOverlayManager
import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine
import io.flutter.plugin.common.EventChannel
import io.flutter.plugin.common.MethodChannel
import java.io.File

class MainActivity : FlutterActivity() {
    companion object {
        private const val METHOD_CHANNEL = "com.dropzone.app/engine"
        private const val EVENT_CHANNEL = "com.dropzone.app/events"
        private const val REQ_PERMISSIONS = 4101
        private const val REQ_PICK_FILES = 4102
        private const val REQ_PICK_FOLDER = 4103
        private const val REQ_PICK_SAVE_FOLDER = 4104
    }

    private var eventSink: EventChannel.EventSink? = null
    private lateinit var engineCore: DropZoneEngine
    private var pendingPermResult: MethodChannel.Result? = null
    private var pendingPickerResult: MethodChannel.Result? = null
    private val pendingSharedFiles = mutableListOf<Map<String, String>>()
    private var pendingNameDropDeviceId: String? = null

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        handleIncomingIntent(intent)
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        handleIncomingIntent(intent)
    }

    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        super.configureFlutterEngine(flutterEngine)
        engineCore = DropZoneEngine.getInstance(applicationContext)
        engineCore.setEventListener { event ->
            eventSink?.success(event)
        }

        EventChannel(flutterEngine.dartExecutor.binaryMessenger, EVENT_CHANNEL)
            .setStreamHandler(object : EventChannel.StreamHandler {
                override fun onListen(arguments: Any?, events: EventChannel.EventSink?) {
                    eventSink = events
                    events?.success(mapOf("type" to "self", "self" to engineCore.getSelfInfo()))
                    events?.success(mapOf("type" to "devices", "devices" to engineCore.listDevices()))
                }

                override fun onCancel(arguments: Any?) {
                    eventSink = null
                }
            })

        MethodChannel(flutterEngine.dartExecutor.binaryMessenger, METHOD_CHANNEL)
            .setMethodCallHandler { call, result ->
                when (call.method) {
                    "hasPermissions" -> result.success(missingPermissions().isEmpty())
                    "requestPermissions" -> {
                        val missing = missingPermissions()
                        if (missing.isEmpty()) {
                            result.success(true)
                        } else {
                            pendingPermResult = result
                            ActivityCompat.requestPermissions(this, missing.toTypedArray(), REQ_PERMISSIONS)
                        }
                    }
                    "getSelfInfo" -> result.success(engineCore.getSelfInfo())
                    "startDiscovery" -> {
                        engineCore.startDiscovery()
                        result.success(engineCore.getSelfInfo())
                    }
                    "stopDiscovery" -> {
                        engineCore.stopDiscovery()
                        result.success(true)
                    }
                    "listDevices" -> result.success(engineCore.listDevices())
                    "pickFiles" -> {
                        pendingPickerResult = result
                        val intent = Intent(Intent.ACTION_OPEN_DOCUMENT).apply {
                            addCategory(Intent.CATEGORY_OPENABLE)
                            type = "*/*"
                            putExtra(Intent.EXTRA_ALLOW_MULTIPLE, true)
                        }
                        startActivityForResult(intent, REQ_PICK_FILES)
                    }
                    "pickFolder" -> {
                        pendingPickerResult = result
                        val intent = Intent(Intent.ACTION_OPEN_DOCUMENT_TREE)
                        startActivityForResult(intent, REQ_PICK_FOLDER)
                    }
                    "pickDownloadFolder" -> {
                        pendingPickerResult = result
                        val intent = Intent(Intent.ACTION_OPEN_DOCUMENT_TREE)
                        startActivityForResult(intent, REQ_PICK_SAVE_FOLDER)
                    }
                    "sendTransfer" -> {
                        val deviceId = call.argument<String>("device_id") ?: ""
                        val fileUris = call.argument<List<String>>("file_uris") ?: emptyList()
                        val folderUri = call.argument<String>("folder_uri")
                        engineCore.sendTransfer(deviceId, fileUris, folderUri) { res ->
                            res.onSuccess { result.success(it) }
                                .onFailure { result.error("SEND_FAILED", it.message, null) }
                        }
                    }
                    "acceptTransfer" -> {
                        val tid = call.argument<String>("transfer_id") ?: ""
                        result.success(engineCore.acceptTransfer(tid))
                    }
                    "rejectTransfer" -> {
                        val tid = call.argument<String>("transfer_id") ?: ""
                        result.success(engineCore.rejectTransfer(tid))
                    }
                    "pauseTransfer" -> {
                        val tid = call.argument<String>("transfer_id") ?: ""
                        result.success(engineCore.pauseTransfer(tid))
                    }
                    "resumeTransfer" -> {
                        val tid = call.argument<String>("transfer_id") ?: ""
                        engineCore.resumeTransfer(tid) { res ->
                            res.onSuccess { result.success(it) }
                                .onFailure { result.error("RESUME_FAILED", it.message, null) }
                        }
                    }
                    "cancelTransfer" -> {
                        val tid = call.argument<String>("transfer_id") ?: ""
                        result.success(engineCore.cancelTransfer(tid))
                    }
                    "listTransfers" -> {
                        val inc = call.argument<Boolean>("include_completed") ?: true
                        result.success(engineCore.listTransfers(inc))
                    }
                    "getHistory" -> result.success(engineCore.getHistory())
                    "getSettings" -> result.success(engineCore.getSettings())
                    "updateSettings" -> {
                        val next = engineCore.updateSettings(
                            deviceName = call.argument<String>("device_name"),
                            visibility = call.argument<String>("visibility"),
                            downloadTreeUri = call.argument<String>("download_tree_uri"),
                            autoAcceptTrusted = call.argument<Boolean>("auto_accept_trusted"),
                            backgroundServiceEnabled = call.argument<Boolean>("background_service_enabled"),
                            nameDropEnabled = call.argument<Boolean>("namedrop_enabled"),
                            themeMode = call.argument<String>("theme_mode"),
                            themePalette = call.argument<String>("theme_palette")
                        )
                        result.success(next)
                    }
                    "canDrawOverlays" -> result.success(engineCore.canDrawOverlays())
                    "requestOverlayPermission" -> {
                        val intent = Intent(
                            Settings.ACTION_MANAGE_OVERLAY_PERMISSION,
                            Uri.parse("package:$packageName")
                        )
                        startActivity(intent)
                        result.success(true)
                    }
                    "triggerNameDropTest" -> {
                        val outside = call.argument<Boolean>("outside_overlay") ?: false
                        val ok = engineCore.triggerNameDropTest(outside)
                        result.success(ok)
                    }
                    "getPendingSharedFiles" -> {
                        val copy = pendingSharedFiles.toList()
                        pendingSharedFiles.clear()
                        result.success(copy)
                    }
                    "getPendingNameDropDeviceId" -> {
                        val id = pendingNameDropDeviceId
                        pendingNameDropDeviceId = null
                        result.success(id)
                    }
                    "listTrusted" -> result.success(engineCore.listTrusted())
                    "addTrusted" -> {
                        val ok = engineCore.addTrusted(
                            deviceId = call.argument<String>("device_id") ?: "",
                            displayName = call.argument<String>("display_name") ?: "Peer",
                            deviceType = call.argument<String>("device_type") ?: "unknown",
                            os = call.argument<String>("os") ?: "unknown",
                            fingerprint = call.argument<String>("fingerprint") ?: "",
                            autoAccept = call.argument<Boolean>("auto_accept") ?: false
                        )
                        result.success(ok)
                    }
                    "removeTrusted" -> {
                        val id = call.argument<String>("device_id") ?: ""
                        result.success(engineCore.removeTrusted(id))
                    }
                    "connectPeer" -> {
                        val deviceId = call.argument<String>("device_id") ?: ""
                        engineCore.connectPeer(deviceId) { res ->
                            res.onSuccess { result.success(it) }
                                .onFailure { result.error("CONNECT_FAILED", it.message, null) }
                        }
                    }
                    else -> result.notImplemented()
                }
            }
    }

    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        super.onActivityResult(requestCode, resultCode, data)
        val pending = pendingPickerResult ?: return
        pendingPickerResult = null

        if (resultCode != Activity.RESULT_OK || data == null) {
            pending.success(null)
            return
        }

        when (requestCode) {
            REQ_PICK_FILES -> {
                val out = mutableListOf<Map<String, String>>()
                val clip = data.clipData
                if (clip != null) {
                    for (i in 0 until clip.itemCount) {
                        val uri = clip.getItemAt(i).uri
                        out.add(mapOf("uri" to uri.toString(), "name" to resolveUriName(uri)))
                    }
                } else {
                    data.data?.let { uri ->
                        out.add(mapOf("uri" to uri.toString(), "name" to resolveUriName(uri)))
                    }
                }
                pending.success(out)
            }
            REQ_PICK_FOLDER -> {
                val uri = data.data
                if (uri != null) {
                    val name = DocumentFile.fromTreeUri(this, uri)?.name ?: "Selected Folder"
                    pending.success(mapOf("uri" to uri.toString(), "name" to name))
                } else {
                    pending.success(null)
                }
            }
            REQ_PICK_SAVE_FOLDER -> {
                val uri = data.data
                if (uri != null) {
                    runCatching {
                        contentResolver.takePersistableUriPermission(
                            uri,
                            Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_GRANT_WRITE_URI_PERMISSION
                        )
                    }
                    val updated = engineCore.updateSettings(null, null, uri.toString(), null)
                    pending.success(updated)
                } else {
                    pending.success(null)
                }
            }
        }
    }

    private fun resolveUriName(uri: Uri): String {
        contentResolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)?.use { c ->
            if (c.moveToFirst()) {
                val idx = c.getColumnIndex(OpenableColumns.DISPLAY_NAME)
                if (idx >= 0 && !c.isNull(idx)) return c.getString(idx)
            }
        }
        return uri.lastPathSegment?.substringAfterLast('/') ?: "file"
    }

    override fun onRequestPermissionsResult(
        requestCode: Int,
        permissions: Array<out String>,
        grantResults: IntArray
    ) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults)
        if (requestCode == REQ_PERMISSIONS) {
            val allGranted = missingPermissions().isEmpty()
            pendingPermResult?.success(allGranted)
            pendingPermResult = null
        }
    }

    private fun missingPermissions(): List<String> {
        val required = mutableListOf<String>()
        if (Build.VERSION.SDK_INT >= 31) {
            required += Manifest.permission.BLUETOOTH_SCAN
            required += Manifest.permission.BLUETOOTH_ADVERTISE
            required += Manifest.permission.BLUETOOTH_CONNECT
        } else {
            required += Manifest.permission.ACCESS_FINE_LOCATION
        }
        if (Build.VERSION.SDK_INT >= 33) {
            required += Manifest.permission.NEARBY_WIFI_DEVICES
            required += Manifest.permission.POST_NOTIFICATIONS
        }
        return required.filter {
            ContextCompat.checkSelfPermission(this, it) != PackageManager.PERMISSION_GRANTED
        }
    }

    override fun onResume() {
        super.onResume()
        if (::engineCore.isInitialized) {
            engineCore.setAppForeground(true)
        }
    }

    override fun onPause() {
        if (::engineCore.isInitialized) {
            engineCore.setAppForeground(false)
        }
        super.onPause()
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (hasFocus && ::engineCore.isInitialized) {
            engineCore.ensureForegroundIfRunning()
        }
    }

    private fun handleIncomingIntent(intent: Intent?) {
        if (intent == null) return

        val nameDropId = intent.getStringExtra(ProximityOverlayManager.EXTRA_NAMEDROP_DEVICE_ID)
        if (!nameDropId.isNullOrBlank()) {
            intent.removeExtra(ProximityOverlayManager.EXTRA_NAMEDROP_DEVICE_ID)
            if (eventSink != null) {
                eventSink?.success(mapOf("type" to "namedrop_share", "device_id" to nameDropId))
            } else {
                pendingNameDropDeviceId = nameDropId
            }
        }

        val action = intent.action ?: return
        val uris = mutableListOf<Uri>()
        when (action) {
            Intent.ACTION_SEND -> {
                val streamUri: Uri? = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                    intent.getParcelableExtra(Intent.EXTRA_STREAM, Uri::class.java)
                } else {
                    @Suppress("DEPRECATION")
                    intent.getParcelableExtra(Intent.EXTRA_STREAM)
                }
                if (streamUri != null) {
                    uris.add(streamUri)
                } else {
                    val clip = intent.clipData
                    if (clip != null) {
                        for (i in 0 until clip.itemCount) {
                            clip.getItemAt(i).uri?.let { uris.add(it) }
                        }
                    }
                }
                if (uris.isEmpty()) {
                    val text = intent.getStringExtra(Intent.EXTRA_TEXT)
                    if (!text.isNullOrBlank()) {
                        runCatching {
                            val dir = File(cacheDir, "shared_text").apply { mkdirs() }
                            val f = File(dir, "shared_${System.currentTimeMillis()}.txt")
                            f.writeText(text)
                            uris.add(Uri.fromFile(f))
                        }
                    }
                }
            }
            Intent.ACTION_SEND_MULTIPLE -> {
                val list: ArrayList<Uri>? = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
                    intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM, Uri::class.java)
                } else {
                    @Suppress("DEPRECATION")
                    intent.getParcelableArrayListExtra(Intent.EXTRA_STREAM)
                }
                if (!list.isNullOrEmpty()) {
                    uris.addAll(list)
                } else {
                    val clip = intent.clipData
                    if (clip != null) {
                        for (i in 0 until clip.itemCount) {
                            clip.getItemAt(i).uri?.let { uris.add(it) }
                        }
                    }
                }
            }
        }

        if (uris.isNotEmpty()) {
            val resolved = uris.distinctBy { it.toString() }.map { uri ->
                mapOf("uri" to uri.toString(), "name" to resolveUriName(uri))
            }
            if (eventSink != null) {
                eventSink?.success(mapOf("type" to "shared_files", "files" to resolved))
            } else {
                pendingSharedFiles.addAll(resolved)
            }
        }
    }

    override fun onDestroy() {
        if (::engineCore.isInitialized) {
            engineCore.onUiDetached()
        }
        super.onDestroy()
    }
}
