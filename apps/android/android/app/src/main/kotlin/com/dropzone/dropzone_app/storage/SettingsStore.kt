package com.dropzone.dropzone_app.storage

import android.content.Context
import android.os.Build
import org.json.JSONObject
import java.io.File

data class AppSettings(
    var deviceName: String,
    var visibility: String = "everyone", // "everyone", "trusted_only", "hidden"
    var downloadTreeUri: String = "",
    var autoAcceptTrusted: Boolean = false,
    var backgroundServiceEnabled: Boolean = true,
    var nameDropEnabled: Boolean = true,
    var themeMode: String = "system", // "system", "light", "dark"
    var themePalette: String = "dynamic" // "dynamic", "neutral", "ocean", "indigo", "rose", "amber"
) {
    fun toMap(): Map<String, Any?> = mapOf(
        "device_name" to deviceName,
        "visibility" to visibility,
        "download_tree_uri" to downloadTreeUri,
        "auto_accept_trusted" to autoAcceptTrusted,
        "background_service_enabled" to backgroundServiceEnabled,
        "namedrop_enabled" to nameDropEnabled,
        "theme_mode" to themeMode,
        "theme_palette" to themePalette
    )
}

class SettingsStore(context: Context) {
    private val file = File(context.filesDir, "settings.json")
    private var settings = AppSettings(
        deviceName = Build.MODEL?.takeIf { it.isNotBlank() } ?: "Android Phone"
    )

    init {
        load()
    }

    @Synchronized
    fun get(): AppSettings = settings.copy()

    @Synchronized
    fun update(
        deviceName: String? = null,
        visibility: String? = null,
        downloadTreeUri: String? = null,
        autoAcceptTrusted: Boolean? = null,
        backgroundServiceEnabled: Boolean? = null,
        nameDropEnabled: Boolean? = null,
        themeMode: String? = null,
        themePalette: String? = null
    ): AppSettings {
        if (!deviceName.isNullOrBlank()) settings.deviceName = deviceName.trim()
        if (visibility in listOf("everyone", "trusted_only", "hidden")) settings.visibility = visibility!!
        if (downloadTreeUri != null) settings.downloadTreeUri = downloadTreeUri
        if (autoAcceptTrusted != null) settings.autoAcceptTrusted = autoAcceptTrusted
        if (backgroundServiceEnabled != null) settings.backgroundServiceEnabled = backgroundServiceEnabled
        if (nameDropEnabled != null) settings.nameDropEnabled = nameDropEnabled
        if (themeMode in listOf("system", "light", "dark")) settings.themeMode = themeMode!!
        if (themePalette in listOf("dynamic", "neutral", "ocean", "indigo", "rose", "amber")) settings.themePalette = themePalette!!
        save()
        return settings.copy()
    }

    private fun load() {
        if (!file.exists()) return
        runCatching {
            val obj = JSONObject(file.readText())
            settings = AppSettings(
                deviceName = obj.optString("device_name", settings.deviceName).ifBlank { settings.deviceName },
                visibility = obj.optString("visibility", "everyone"),
                downloadTreeUri = obj.optString("download_tree_uri", ""),
                autoAcceptTrusted = obj.optBoolean("auto_accept_trusted", false),
                backgroundServiceEnabled = obj.optBoolean("background_service_enabled", true),
                nameDropEnabled = obj.optBoolean("namedrop_enabled", true),
                themeMode = obj.optString("theme_mode", "system"),
                themePalette = obj.optString("theme_palette", "dynamic")
            )
        }
    }

    private fun save() {
        val obj = JSONObject().apply {
            put("device_name", settings.deviceName)
            put("visibility", settings.visibility)
            put("download_tree_uri", settings.downloadTreeUri)
            put("auto_accept_trusted", settings.autoAcceptTrusted)
            put("background_service_enabled", settings.backgroundServiceEnabled)
            put("namedrop_enabled", settings.nameDropEnabled)
            put("theme_mode", settings.themeMode)
            put("theme_palette", settings.themePalette)
        }
        val tmp = File(file.parentFile, "settings.json.tmp")
        tmp.writeText(obj.toString(2))
        tmp.renameTo(file)
    }
}
