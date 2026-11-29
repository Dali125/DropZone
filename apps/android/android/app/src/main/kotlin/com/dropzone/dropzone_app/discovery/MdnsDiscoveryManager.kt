package com.dropzone.dropzone_app.discovery

import android.content.Context
import android.net.nsd.NsdManager
import android.net.nsd.NsdServiceInfo
import android.net.wifi.WifiManager
import android.os.Build
import com.dropzone.dropzone_app.identity.DeviceIdentity
import com.dropzone.dropzone_app.protocol.WireConstants
import java.net.InetAddress
import java.nio.charset.StandardCharsets
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.Executors

class MdnsDiscoveryManager(
    private val context: Context,
    private val identity: DeviceIdentity,
    private val deviceName: String,
    private val tcpPort: Int,
    private val registry: DeviceRegistry,
    private val onStatus: (String) -> Unit
) {
    private val nsd = context.getSystemService(Context.NSD_SERVICE) as NsdManager
    private val wifi = context.applicationContext.getSystemService(Context.WIFI_SERVICE) as? WifiManager
    private var multicastLock: WifiManager.MulticastLock? = null
    private val executor = Executors.newSingleThreadExecutor()

    private val instanceToDeviceId = ConcurrentHashMap<String, String>()
    private val activeCallbacks = ConcurrentHashMap<String, NsdManager.ServiceInfoCallback>()

    private var regListener: NsdManager.RegistrationListener? = null
    private var discListener: NsdManager.DiscoveryListener? = null

    private fun instanceName(): String {
        val clean = deviceName.replace(Regex("[^A-Za-z0-9-]"), "-").trim('-').ifEmpty { "Android" }
        return "$clean-${identity.shortId}"
    }

    fun start() {
        runCatching {
            multicastLock = wifi?.createMulticastLock("DropZoneMDNS")?.apply {
                setReferenceCounted(false)
                acquire()
            }
        }

        val info = NsdServiceInfo().apply {
            serviceName = instanceName()
            serviceType = WireConstants.MDNS_SERVICE_TYPE
            port = tcpPort
            setAttribute("v", WireConstants.PROTOCOL_MAX_VERSION.toString())
            setAttribute("vmin", WireConstants.PROTOCOL_MIN_VERSION.toString())
            setAttribute("id", identity.deviceId)
            setAttribute("name", deviceName.take(48))
            setAttribute("type", "phone")
            setAttribute("os", "android")
            setAttribute("caps", "tcp_v1,hello_v1,certsig_v1")
            setAttribute("fp", identity.fingerprint.take(9))
        }

        regListener = object : NsdManager.RegistrationListener {
            override fun onServiceRegistered(serviceInfo: NsdServiceInfo) {
                onStatus("mDNS registered: ${serviceInfo.serviceName}")
            }
            override fun onRegistrationFailed(serviceInfo: NsdServiceInfo, errorCode: Int) {
                onStatus("mDNS registration failed ($errorCode)")
            }
            override fun onServiceUnregistered(serviceInfo: NsdServiceInfo) {}
            override fun onUnregistrationFailed(serviceInfo: NsdServiceInfo, errorCode: Int) {}
        }
        runCatching { nsd.registerService(info, NsdManager.PROTOCOL_DNS_SD, regListener) }

        discListener = object : NsdManager.DiscoveryListener {
            override fun onDiscoveryStarted(regType: String) {
                onStatus("mDNS discovery started")
            }

            override fun onServiceFound(serviceInfo: NsdServiceInfo) {
                if (serviceInfo.serviceName == instanceName()) return
                resolvePeer(serviceInfo)
            }

            override fun onServiceLost(serviceInfo: NsdServiceInfo) {
                val id = instanceToDeviceId.remove(serviceInfo.serviceName)
                if (id != null) {
                    registry.markMdnsLost(id)
                }
                activeCallbacks.remove(serviceInfo.serviceName)?.let { cb ->
                    if (Build.VERSION.SDK_INT >= 34) {
                        runCatching { nsd.unregisterServiceInfoCallback(cb) }
                    }
                }
            }

            override fun onDiscoveryStopped(serviceType: String) {}
            override fun onStartDiscoveryFailed(serviceType: String, errorCode: Int) {
                onStatus("mDNS start discovery failed ($errorCode)")
            }
            override fun onStopDiscoveryFailed(serviceType: String, errorCode: Int) {}
        }
        runCatching { nsd.discoverServices(WireConstants.MDNS_SERVICE_TYPE, NsdManager.PROTOCOL_DNS_SD, discListener) }
    }

    private fun resolvePeer(serviceInfo: NsdServiceInfo) {
        if (Build.VERSION.SDK_INT >= 34) {
            val cb = object : NsdManager.ServiceInfoCallback {
                override fun onServiceInfoCallbackRegistrationFailed(errorCode: Int) {}
                override fun onServiceUpdated(updated: NsdServiceInfo) {
                    handleResolved(updated)
                }
                override fun onServiceLost() {}
                override fun onServiceInfoCallbackUnregistered() {}
            }
            activeCallbacks[serviceInfo.serviceName] = cb
            runCatching { nsd.registerServiceInfoCallback(serviceInfo, executor, cb) }
        } else {
            @Suppress("DEPRECATION")
            nsd.resolveService(serviceInfo, object : NsdManager.ResolveListener {
                override fun onResolveFailed(si: NsdServiceInfo, errorCode: Int) {}
                override fun onServiceResolved(resolved: NsdServiceInfo) {
                    handleResolved(resolved)
                }
            })
        }
    }

    private fun handleResolved(info: NsdServiceInfo) {
        val attrs = info.attributes
        val idBytes = attrs["id"] ?: return
        val deviceId = String(idBytes, StandardCharsets.UTF_8)
        if (deviceId == identity.deviceId) return

        val name = attrs["name"]?.let { String(it, StandardCharsets.UTF_8) } ?: info.serviceName
        val type = attrs["type"]?.let { String(it, StandardCharsets.UTF_8) } ?: "unknown"
        val os = attrs["os"]?.let { String(it, StandardCharsets.UTF_8) } ?: "unknown"
        val fp = attrs["fp"]?.let { String(it, StandardCharsets.UTF_8) } ?: ""
        val caps = attrs["caps"]?.let { String(it, StandardCharsets.UTF_8) }
            ?.split(",")
            ?.map { it.trim() }
            ?.filter { it.isNotEmpty() }
            ?: emptyList()

        val addrs: List<InetAddress> = if (Build.VERSION.SDK_INT >= 34) {
            info.hostAddresses
        } else {
            @Suppress("DEPRECATION")
            listOfNotNull(info.host)
        }

        instanceToDeviceId[info.serviceName] = deviceId
        registry.upsertMdns(
            deviceId = deviceId,
            name = name,
            deviceType = type,
            os = os,
            fingerprint = fp,
            capabilities = caps,
            port = info.port,
            addresses = addrs
        )
    }

    fun stop() {
        regListener?.let { runCatching { nsd.unregisterService(it) } }
        discListener?.let { runCatching { nsd.stopServiceDiscovery(it) } }
        if (Build.VERSION.SDK_INT >= 34) {
            activeCallbacks.values.forEach { cb -> runCatching { nsd.unregisterServiceInfoCallback(cb) } }
        }
        activeCallbacks.clear()
        runCatching { if (multicastLock?.isHeld == true) multicastLock?.release() }
        multicastLock = null
        executor.shutdownNow()
    }
}
