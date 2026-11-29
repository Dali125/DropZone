package com.dropzone.dropzone_app.discovery

import android.annotation.SuppressLint
import android.bluetooth.BluetoothAdapter
import android.bluetooth.BluetoothDevice
import android.bluetooth.BluetoothGatt
import android.bluetooth.BluetoothGattCharacteristic
import android.bluetooth.BluetoothGattServer
import android.bluetooth.BluetoothGattServerCallback
import android.bluetooth.BluetoothGattService
import android.bluetooth.BluetoothManager
import android.bluetooth.le.AdvertiseCallback
import android.bluetooth.le.AdvertiseData
import android.bluetooth.le.AdvertiseSettings
import android.bluetooth.le.BluetoothLeAdvertiser
import android.bluetooth.le.BluetoothLeScanner
import android.bluetooth.le.ScanCallback
import android.bluetooth.le.ScanFilter
import android.bluetooth.le.ScanResult
import android.bluetooth.le.ScanSettings
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.os.ParcelUuid
import android.util.Log
import com.dropzone.dropzone_app.identity.DeviceIdentity
import com.dropzone.dropzone_app.protocol.WireConstants
import org.json.JSONArray
import org.json.JSONObject
import java.nio.charset.StandardCharsets
import java.util.UUID

@SuppressLint("MissingPermission")
class BleDiscoveryManager(
    private val context: Context,
    private val identity: DeviceIdentity,
    private val deviceName: String,
    private val tcpPort: Int,
    private val registry: DeviceRegistry,
    private val onStatus: (String) -> Unit,
    private val onBleRssi: ((tagHex: String, rssi: Int) -> Unit)? = null
) {
    private val btManager = context.getSystemService(Context.BLUETOOTH_SERVICE) as? BluetoothManager
    private val adapter: BluetoothAdapter? get() = btManager?.adapter
    private var advertiser: BluetoothLeAdvertiser? = null
    private var scanner: BluetoothLeScanner? = null
    private var gattServer: BluetoothGattServer? = null
    private var running = false
    private var btReceiverRegistered = false

    private val btStateReceiver = object : BroadcastReceiver() {
        override fun onReceive(ctx: Context, intent: Intent) {
            if (intent.action != BluetoothAdapter.ACTION_STATE_CHANGED) return
            val state = intent.getIntExtra(BluetoothAdapter.EXTRA_STATE, BluetoothAdapter.ERROR)
            if (state == BluetoothAdapter.STATE_ON && running) {
                startBleRadio()
            } else if (state == BluetoothAdapter.STATE_OFF) {
                stopBleRadio()
            }
        }
    }

    private val serviceUuid = UUID.fromString(WireConstants.BLE_SERVICE_UUID)
    private val charUuid = UUID.fromString(WireConstants.BLE_GATT_CHAR_UUID)

    private val advertiseCallback = object : AdvertiseCallback() {
        override fun onStartSuccess(settingsInEffect: AdvertiseSettings?) {
            onStatus("BLE advertising active")
        }

        override fun onStartFailure(errorCode: Int) {
            if (errorCode == ADVERTISE_FAILED_DATA_TOO_LARGE) {
                startSplitAdvertising()
            } else {
                onStatus("BLE advertise failed (code=$errorCode)")
            }
        }
    }

    private val scanCallback = object : ScanCallback() {
        override fun onScanResult(callbackType: Int, result: ScanResult) {
            handleScanResult(result)
        }

        override fun onBatchScanResults(results: MutableList<ScanResult>) {
            for (r in results) {
                handleScanResult(r)
            }
        }

        override fun onScanFailed(errorCode: Int) {
            onStatus("BLE scan failed (code=$errorCode)")
        }
    }

    private fun handleScanResult(result: ScanResult) {
        val record = result.scanRecord ?: return
        val mfg = record.getManufacturerSpecificData(WireConstants.BLE_COMPANY_ID) ?: return
        val parsed = BlePayload.decode(mfg) ?: return
        if (parsed.deviceIdTag.contentEquals(identity.deviceIdTag)) return
        registry.upsertBle(parsed, result.rssi)
        onBleRssi?.invoke(parsed.tagHex(), result.rssi)
    }

    fun start() {
        running = true
        if (!btReceiverRegistered) {
            runCatching {
                context.registerReceiver(btStateReceiver, IntentFilter(BluetoothAdapter.ACTION_STATE_CHANGED))
                btReceiverRegistered = true
            }
        }
        startBleRadio()
    }

    private fun startBleRadio() {
        val bt = adapter
        if (bt == null || !bt.isEnabled) {
            onStatus("Bluetooth unavailable or disabled (mDNS only)")
            return
        }
        stopBleRadio()
        startGattServer()

        val payload = BlePayload(
            protoVersion = WireConstants.PROTOCOL_MAX_VERSION,
            flags = 0x03, // discoverable + tcp_listening
            deviceType = 1, // phone
            osType = 1, // android
            deviceIdTag = identity.deviceIdTag
        ).encode()

        advertiser = bt.bluetoothLeAdvertiser
        if (advertiser != null) {
            val settings = AdvertiseSettings.Builder()
                .setAdvertiseMode(AdvertiseSettings.ADVERTISE_MODE_LOW_LATENCY)
                .setTxPowerLevel(AdvertiseSettings.ADVERTISE_TX_POWER_HIGH)
                .setConnectable(true)
                .build()
            val data = AdvertiseData.Builder()
                .setIncludeDeviceName(false)
                .setIncludeTxPowerLevel(false)
                .addServiceUuid(ParcelUuid(serviceUuid))
                .addManufacturerData(WireConstants.BLE_COMPANY_ID, payload)
                .build()
            runCatching { advertiser?.startAdvertising(settings, data, advertiseCallback) }
                .onFailure { Log.w("DropZoneBLE", "startAdvertising failed", it) }
        }

        scanner = bt.bluetoothLeScanner
        if (scanner != null) {
            val filters = listOf(
                ScanFilter.Builder().setServiceUuid(ParcelUuid(serviceUuid)).build()
            )
            val scanSettings = ScanSettings.Builder()
                .setScanMode(ScanSettings.SCAN_MODE_LOW_LATENCY)
                .build()
            runCatching { scanner?.startScan(filters, scanSettings, scanCallback) }
                .onFailure { onStatus("BLE scan error: ${it.message}") }
        }
    }

    private fun startSplitAdvertising() {
        if (!running) return
        val adv = advertiser ?: return
        val payload = BlePayload(
            protoVersion = WireConstants.PROTOCOL_MAX_VERSION,
            flags = 0x03,
            deviceType = 1,
            osType = 1,
            deviceIdTag = identity.deviceIdTag
        ).encode()
        val settings = AdvertiseSettings.Builder()
            .setAdvertiseMode(AdvertiseSettings.ADVERTISE_MODE_LOW_LATENCY)
            .setTxPowerLevel(AdvertiseSettings.ADVERTISE_TX_POWER_HIGH)
            .setConnectable(true)
            .build()
        val primary = AdvertiseData.Builder()
            .setIncludeDeviceName(false)
            .setIncludeTxPowerLevel(false)
            .addServiceUuid(ParcelUuid(serviceUuid))
            .build()
        val scanResp = AdvertiseData.Builder()
            .setIncludeDeviceName(false)
            .addManufacturerData(WireConstants.BLE_COMPANY_ID, payload)
            .build()
        runCatching { adv.startAdvertising(settings, primary, scanResp, advertiseCallback) }
    }

    private fun startGattServer() {
        val mgr = btManager ?: return
        val callback = object : BluetoothGattServerCallback() {
            override fun onCharacteristicReadRequest(
                device: BluetoothDevice,
                requestId: Int,
                offset: Int,
                characteristic: BluetoothGattCharacteristic
            ) {
                if (characteristic.uuid == charUuid) {
                    val info = JSONObject().apply {
                        put("v", WireConstants.PROTOCOL_MAX_VERSION)
                        put("id", identity.deviceId)
                        put("name", deviceName)
                        put("port", tcpPort)
                        put("caps", JSONArray(listOf("tcp_v1", "hello_v1", "certsig_v1")))
                    }.toString().toByteArray(StandardCharsets.UTF_8)
                    val slice = if (offset >= info.size) ByteArray(0) else info.copyOfRange(offset, info.size)
                    gattServer?.sendResponse(device, requestId, BluetoothGatt.GATT_SUCCESS, offset, slice)
                } else {
                    gattServer?.sendResponse(device, requestId, BluetoothGatt.GATT_FAILURE, 0, null)
                }
            }
        }
        runCatching {
            gattServer = mgr.openGattServer(context, callback)
            val svc = BluetoothGattService(serviceUuid, BluetoothGattService.SERVICE_TYPE_PRIMARY)
            val ch = BluetoothGattCharacteristic(
                charUuid,
                BluetoothGattCharacteristic.PROPERTY_READ,
                BluetoothGattCharacteristic.PERMISSION_READ
            )
            svc.addCharacteristic(ch)
            gattServer?.addService(svc)
        }
    }

    private fun stopBleRadio() {
        runCatching { scanner?.stopScan(scanCallback) }
        runCatching { advertiser?.stopAdvertising(advertiseCallback) }
        runCatching { gattServer?.close() }
        scanner = null
        advertiser = null
        gattServer = null
    }

    fun stop() {
        running = false
        if (btReceiverRegistered) {
            runCatching { context.unregisterReceiver(btStateReceiver) }
            btReceiverRegistered = false
        }
        stopBleRadio()
    }
}
