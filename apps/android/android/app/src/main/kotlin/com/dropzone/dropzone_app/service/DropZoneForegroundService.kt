package com.dropzone.dropzone_app.service

import android.app.AlarmManager
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.wifi.WifiManager
import android.os.Build
import android.os.IBinder
import android.os.PowerManager
import android.os.SystemClock
import androidx.core.app.NotificationCompat
import com.dropzone.dropzone_app.DropZoneEngine
import com.dropzone.dropzone_app.MainActivity
import com.dropzone.dropzone_app.storage.SettingsStore

class DropZoneForegroundService : Service() {
    companion object {
        private const val CHANNEL_TRANSFERS = "dropzone_transfers"
        private const val CHANNEL_ALERTS = "dropzone_alerts"
        private const val NOTIF_FOREGROUND = 1001
        private const val EXTRA_TITLE = "title"
        private const val EXTRA_TEXT = "text"
        private const val EXTRA_PROGRESS = "progress"
        private const val EXTRA_ACTIVE_TRANSFER = "active_transfer"

        fun startOrUpdate(
            context: Context,
            title: String,
            text: String,
            progressPct: Int = -1,
            activeTransfer: Boolean = false
        ) {
            val intent = Intent(context, DropZoneForegroundService::class.java).apply {
                putExtra(EXTRA_TITLE, title)
                putExtra(EXTRA_TEXT, text)
                putExtra(EXTRA_PROGRESS, progressPct)
                putExtra(EXTRA_ACTIVE_TRANSFER, activeTransfer)
            }
            runCatching {
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                    context.startForegroundService(intent)
                } else {
                    context.startService(intent)
                }
            }
        }

        fun stop(context: Context) {
            runCatching {
                context.stopService(Intent(context, DropZoneForegroundService::class.java))
            }
        }

        fun notifyAlert(context: Context, id: Int, title: String, text: String) {
            ensureChannels(context)
            val nm = context.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
            val pi = PendingIntent.getActivity(
                context,
                id,
                Intent(context, MainActivity::class.java).apply { flags = Intent.FLAG_ACTIVITY_SINGLE_TOP },
                PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
            )
            val notif = NotificationCompat.Builder(context, CHANNEL_ALERTS)
                .setSmallIcon(android.R.drawable.stat_sys_download_done)
                .setContentTitle(title)
                .setContentText(text)
                .setPriority(NotificationCompat.PRIORITY_HIGH)
                .setAutoCancel(true)
                .setContentIntent(pi)
                .build()
            nm.notify(id, notif)
        }

        private fun ensureChannels(context: Context) {
            if (Build.VERSION.SDK_INT < Build.VERSION_CODES.O) return
            val nm = context.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
            nm.createNotificationChannel(
                NotificationChannel(CHANNEL_TRANSFERS, "Active Transfers", NotificationManager.IMPORTANCE_LOW)
            )
            nm.createNotificationChannel(
                NotificationChannel(CHANNEL_ALERTS, "Incoming & Completed Transfers", NotificationManager.IMPORTANCE_HIGH)
            )
        }
    }

    private var wakeLock: PowerManager.WakeLock? = null
    private var wifiLock: WifiManager.WifiLock? = null

    override fun onCreate() {
        super.onCreate()
        ensureChannels(this)
    }

    private fun updateLocks(activeTransfer: Boolean) {
        if (activeTransfer) {
            if (wakeLock == null) {
                val pm = getSystemService(Context.POWER_SERVICE) as PowerManager
                wakeLock = pm.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "DropZone:TransferWakeLock").apply {
                    setReferenceCounted(false)
                }
            }
            if (wakeLock?.isHeld != true) {
                wakeLock?.acquire(30 * 60 * 1000L)
            }
            if (wifiLock == null) {
                val wm = applicationContext.getSystemService(Context.WIFI_SERVICE) as? WifiManager
                val mode = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                    WifiManager.WIFI_MODE_FULL_LOW_LATENCY
                } else {
                    @Suppress("DEPRECATION")
                    WifiManager.WIFI_MODE_FULL_HIGH_PERF
                }
                wifiLock = wm?.createWifiLock(mode, "DropZone:TransferWifiLock")?.apply {
                    setReferenceCounted(false)
                }
            }
            if (wifiLock?.isHeld != true) {
                wifiLock?.acquire()
            }
        } else {
            runCatching { if (wakeLock?.isHeld == true) wakeLock?.release() }
            runCatching { if (wifiLock?.isHeld == true) wifiLock?.release() }
        }
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val cfg = SettingsStore(applicationContext).get()
        val title = intent?.getStringExtra(EXTRA_TITLE) ?: "DropZone Always Ready"
        val text = intent?.getStringExtra(EXTRA_TEXT)
            ?: "Visible as ${cfg.deviceName} • Bring phones close to share"
        val pct = intent?.getIntExtra(EXTRA_PROGRESS, -1) ?: -1
        val activeTransfer = intent?.getBooleanExtra(EXTRA_ACTIVE_TRANSFER, false) ?: false

        updateLocks(activeTransfer)

        val notif = buildNotification(title, text, pct)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            startForeground(
                NOTIF_FOREGROUND,
                notif,
                ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC or ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE
            )
        } else {
            startForeground(NOTIF_FOREGROUND, notif)
        }

        // Ensure discovery is alive even when restarted by Android after process kill (intent == null)
        if (cfg.backgroundServiceEnabled && cfg.visibility != "hidden") {
            val engine = DropZoneEngine.getInstance(applicationContext)
            if (!engine.isRunning()) {
                engine.startDiscovery()
            }
        }
        return START_STICKY
    }

    override fun onTaskRemoved(rootIntent: Intent?) {
        val cfg = SettingsStore(applicationContext).get()
        if (cfg.backgroundServiceEnabled && cfg.visibility != "hidden") {
            // Keep service alive and schedule a fallback restart in case OEM kills the process on swipe-away
            val restartIntent = Intent(applicationContext, DropZoneForegroundService::class.java).apply {
                putExtra(EXTRA_TITLE, "DropZone Always Ready")
                putExtra(EXTRA_TEXT, "Visible as ${cfg.deviceName} • Bring phones close to share")
            }
            val pi = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                PendingIntent.getForegroundService(
                    applicationContext,
                    2001,
                    restartIntent,
                    PendingIntent.FLAG_ONE_SHOT or PendingIntent.FLAG_IMMUTABLE
                )
            } else {
                PendingIntent.getService(
                    applicationContext,
                    2001,
                    restartIntent,
                    PendingIntent.FLAG_ONE_SHOT or PendingIntent.FLAG_IMMUTABLE
                )
            }
            val am = getSystemService(Context.ALARM_SERVICE) as? AlarmManager
            am?.set(AlarmManager.ELAPSED_REALTIME, SystemClock.elapsedRealtime() + 1500L, pi)
        }
        super.onTaskRemoved(rootIntent)
    }

    private fun buildNotification(title: String, text: String, pct: Int): Notification {
        val pi = PendingIntent.getActivity(
            this,
            0,
            Intent(this, MainActivity::class.java).apply { flags = Intent.FLAG_ACTIVITY_SINGLE_TOP },
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE
        )
        return NotificationCompat.Builder(this, CHANNEL_TRANSFERS)
            .setSmallIcon(android.R.drawable.stat_sys_upload)
            .setContentTitle(title)
            .setContentText(text)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .setContentIntent(pi)
            .apply {
                if (pct in 0..100) setProgress(100, pct, false)
            }
            .build()
    }

    override fun onDestroy() {
        runCatching { if (wakeLock?.isHeld == true) wakeLock?.release() }
        runCatching { if (wifiLock?.isHeld == true) wifiLock?.release() }
        super.onDestroy()
    }

    override fun onBind(intent: Intent?): IBinder? = null
}
