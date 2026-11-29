package com.dropzone.dropzone_app.service

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import com.dropzone.dropzone_app.storage.SettingsStore

/**
 * Restores DropZone's "Always Ready" background service after device reboot if opted in.
 * Android 14+ restricts background-started connectedDevice FGS on boot; failures are ignored
 * silently and the service resumes as soon as MainActivity gains focus.
 */
class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action != Intent.ACTION_BOOT_COMPLETED) return
        val settings = SettingsStore(context).get()
        if (!settings.backgroundServiceEnabled || settings.visibility == "hidden") return
        DropZoneForegroundService.startOrUpdate(
            context = context,
            title = "DropZone Always Ready",
            text = "Visible as ${settings.deviceName} • Bring another phone close to share"
        )
    }
}
