package com.dropzone.dropzone_app.security

import android.os.Build
import com.dropzone.dropzone_app.identity.DeviceIdentity
import com.dropzone.dropzone_app.identity.DeviceIdentityManager
import com.dropzone.dropzone_app.protocol.WireCodec
import com.dropzone.dropzone_app.protocol.WireConstants
import org.json.JSONArray
import org.json.JSONObject
import java.net.InetSocketAddress
import java.net.Socket
import java.security.MessageDigest
import java.security.Principal
import java.security.PrivateKey
import java.security.SecureRandom
import java.security.Signature
import java.security.cert.CertificateException
import java.security.cert.X509Certificate
import java.util.Base64
import java.util.concurrent.ConcurrentHashMap
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLServerSocket
import javax.net.ssl.SSLSocket
import javax.net.ssl.X509ExtendedKeyManager
import javax.net.ssl.X509TrustManager

data class LocalDeviceInfo(
    val deviceName: String,
    val deviceType: String = "phone",
    val os: String = "android",
    val capabilities: List<String> = listOf(
        "tcp_v1",
        "hello_v1",
        "certsig_v1",
        "chunk_resume_v1",
        "folder_transfer_v1"
    )
)

data class PeerSessionResult(
    val peerDeviceId: String,
    val peerFingerprint: String,
    val peerName: String,
    val peerType: String,
    val peerOs: String,
    val selectedVersion: Int,
    val capabilities: List<String>
)

data class AuthenticatedSession(
    val socket: SSLSocket,
    val peer: PeerSessionResult
)

class ReplayCache {
    private val seen = ConcurrentHashMap<String, Long>()
    private val ttlMs = 5 * 60 * 1000L

    fun checkAndAdd(deviceId: String, nonce: String): Boolean {
        val now = System.currentTimeMillis()
        seen.entries.removeIf { it.value < now }
        val key = "$deviceId:$nonce"
        return seen.putIfAbsent(key, now + ttlMs) == null
    }
}

class TlsHandshakeEngine(
    private val identity: DeviceIdentity,
    private val localInfoProvider: () -> LocalDeviceInfo
) {
    private val replayCache = ReplayCache()
    private val random = SecureRandom()

    /** Match desktop socket tuning: Nagle off, keepalive, larger transfer buffers. */
    private fun tuneSocket(socket: Socket) {
        socket.tcpNoDelay = true
        socket.keepAlive = true
        socket.receiveBufferSize = 1 shl 20
        socket.sendBufferSize = 1 shl 20
    }

    fun createServerSocket(port: Int): SSLServerSocket {
        val ctx = createSSLContext(expectedPeerId = null)
        val server = ctx.serverSocketFactory.createServerSocket() as SSLServerSocket
        server.reuseAddress = true
        server.receiveBufferSize = 1 shl 20
        server.bind(InetSocketAddress(port))
        server.enabledProtocols = arrayOf("TLSv1.3")
        server.needClientAuth = true
        if (Build.VERSION.SDK_INT >= 29) {
            server.sslParameters = server.sslParameters.apply {
                applicationProtocols = arrayOf(WireConstants.ALPN)
            }
        }
        return server
    }

    fun openInitiatorSession(
        host: String,
        port: Int,
        expectedDeviceId: String?,
        handshakeTimeoutMs: Int = 5000
    ): AuthenticatedSession {
        val localInfo = localInfoProvider()
        val raw = Socket()
        tuneSocket(raw)
        raw.connect(InetSocketAddress(host, port), 3000)
        raw.soTimeout = handshakeTimeoutMs

        val ctx = createSSLContext(expectedDeviceId)
        val ssl = ctx.socketFactory.createSocket(raw, host, port, true) as SSLSocket
        try {
            ssl.enabledProtocols = arrayOf("TLSv1.3")
            if (Build.VERSION.SDK_INT >= 29) {
                ssl.sslParameters = ssl.sslParameters.apply {
                    applicationProtocols = arrayOf(WireConstants.ALPN)
                }
            }
            ssl.startHandshake()

            val peerCert = ssl.session.peerCertificates.firstOrNull() as? X509Certificate
                ?: throw SecurityException("ERR_AUTH_FAILED: missing peer certificate")
            val (peerId, peerFp) = DeviceIdentityManager.deriveFromCertificate(peerCert)
            if (!expectedDeviceId.isNullOrEmpty() && peerId != expectedDeviceId) {
                throw SecurityException("ERR_AUTH_FAILED: peer device_id mismatch")
            }

            val nonce = randomNonceBase64()
            val binding = computeCertSigBinding("HELLO", peerCert.encoded, identity.deviceId, nonce)
            val helloBody = JSONObject().apply {
                put("min_version", WireConstants.PROTOCOL_MIN_VERSION)
                put("max_version", WireConstants.PROTOCOL_MAX_VERSION)
                put("device_id", identity.deviceId)
                put("device_name", localInfo.deviceName)
                put("device_type", localInfo.deviceType)
                put("os", localInfo.os)
                put("capabilities", JSONArray(localInfo.capabilities))
                put("nonce", nonce)
                put("tls_binding", binding)
            }

            WireCodec.writeControl(ssl.outputStream, "HELLO", helloBody)
            val env = WireCodec.readControl(ssl.inputStream)
            if (env.type == "ERROR") {
                throw IllegalStateException("${env.body.optString("code")}: ${env.body.optString("message")}")
            }
            if (env.type != "HELLO_ACK") {
                throw IllegalStateException("ERR_MALFORMED_FRAME: expected HELLO_ACK, got ${env.type}")
            }

            val ackId = env.body.getString("device_id")
            if (ackId != peerId) {
                throw SecurityException("ERR_AUTH_FAILED: HELLO_ACK device_id mismatch")
            }
            verifyCertSigBinding(peerCert, "HELLO_ACK", ackId, env.body.getString("nonce"), env.body.getString("tls_binding"))

            ssl.soTimeout = 60_000
            return AuthenticatedSession(
                socket = ssl,
                peer = PeerSessionResult(
                    peerDeviceId = peerId,
                    peerFingerprint = peerFp,
                    peerName = env.body.optString("device_name", "Unknown"),
                    peerType = env.body.optString("device_type", "unknown"),
                    peerOs = env.body.optString("os", "unknown"),
                    selectedVersion = env.body.optInt("selected_version", 1),
                    capabilities = WireCodec.jsonArrayToList(env.body.optJSONArray("capabilities"))
                )
            )
        } catch (t: Throwable) {
            runCatching { ssl.close() }
            throw t
        }
    }

    fun acceptResponderSession(ssl: SSLSocket): AuthenticatedSession {
        val localInfo = localInfoProvider()
        tuneSocket(ssl)
        try {
            ssl.soTimeout = 5000
            ssl.startHandshake()

            val peerCert = ssl.session.peerCertificates.firstOrNull() as? X509Certificate
                ?: throw SecurityException("ERR_AUTH_FAILED: missing client certificate")
            val (peerId, peerFp) = DeviceIdentityManager.deriveFromCertificate(peerCert)

            val input = ssl.inputStream
            val out = ssl.outputStream
            val env = WireCodec.readControl(input)
            if (env.type != "HELLO") {
                sendFatalError(out, "ERR_MALFORMED_FRAME", "expected HELLO")
                throw IllegalStateException("ERR_MALFORMED_FRAME: expected HELLO")
            }

            val helloId = env.body.getString("device_id")
            if (helloId != peerId) {
                sendFatalError(out, "ERR_AUTH_FAILED", "device_id mismatch")
                throw SecurityException("ERR_AUTH_FAILED: HELLO device_id mismatch")
            }

            val nonce = env.body.getString("nonce")
            if (!replayCache.checkAndAdd(peerId, nonce)) {
                sendFatalError(out, "ERR_AUTH_FAILED", "replayed nonce")
                throw SecurityException("ERR_AUTH_FAILED: replayed nonce")
            }

            verifyCertSigBinding(peerCert, "HELLO", helloId, nonce, env.body.getString("tls_binding"))

            val initMin = env.body.optInt("min_version", 1)
            val initMax = env.body.optInt("max_version", 1)
            val selected = minOf(initMax, WireConstants.PROTOCOL_MAX_VERSION)
            if (selected < initMin || selected < WireConstants.PROTOCOL_MIN_VERSION) {
                sendFatalError(out, "ERR_UNSUPPORTED_VERSION", "incompatible protocol version")
                throw IllegalStateException("ERR_UNSUPPORTED_VERSION")
            }

            val peerCaps = WireCodec.jsonArrayToList(env.body.optJSONArray("capabilities"))
            val negotiatedCaps = localInfo.capabilities.filter { it in peerCaps }

            val ackNonce = randomNonceBase64()
            val ackBinding = computeCertSigBinding("HELLO_ACK", peerCert.encoded, identity.deviceId, ackNonce)
            val ackBody = JSONObject().apply {
                put("selected_version", selected)
                put("device_id", identity.deviceId)
                put("device_name", localInfo.deviceName)
                put("device_type", localInfo.deviceType)
                put("os", localInfo.os)
                put("capabilities", JSONArray(negotiatedCaps))
                put("nonce", ackNonce)
                put("tls_binding", ackBinding)
                put("status", "ok")
            }
            WireCodec.writeControl(out, "HELLO_ACK", ackBody)

            ssl.soTimeout = 60_000
            return AuthenticatedSession(
                socket = ssl,
                peer = PeerSessionResult(
                    peerDeviceId = peerId,
                    peerFingerprint = peerFp,
                    peerName = env.body.optString("device_name", "Unknown"),
                    peerType = env.body.optString("device_type", "unknown"),
                    peerOs = env.body.optString("os", "unknown"),
                    selectedVersion = selected,
                    capabilities = negotiatedCaps
                )
            )
        } catch (t: Throwable) {
            runCatching { ssl.close() }
            throw t
        }
    }

    private fun computeCertSigBinding(
        labelPrefix: String,
        peerCertDer: ByteArray,
        deviceId: String,
        nonce: String
    ): String {
        val localSum = sha256Hex(identity.certDer)
        val peerSum = sha256Hex(peerCertDer)
        val msg = "DROPZONE-CERTBIND-V1|$labelPrefix|$localSum|$peerSum|$deviceId|$nonce"
        val sig = identity.signCertBind(msg.toByteArray(Charsets.UTF_8))
        return "certsig:" + Base64.getUrlEncoder().withoutPadding().encodeToString(sig)
    }

    private fun verifyCertSigBinding(
        peerCert: X509Certificate,
        labelPrefix: String,
        deviceId: String,
        nonce: String,
        provided: String
    ) {
        if (!provided.startsWith("certsig:")) {
            throw SecurityException("ERR_AUTH_FAILED: unsupported tls_binding mode")
        }
        val sigBytes = Base64.getUrlDecoder().decode(provided.removePrefix("certsig:"))
        val peerSum = sha256Hex(peerCert.encoded)
        val localSum = sha256Hex(identity.certDer)
        val msg = "DROPZONE-CERTBIND-V1|$labelPrefix|$peerSum|$localSum|$deviceId|$nonce"
        val verifier = Signature.getInstance("SHA256withECDSA")
        verifier.initVerify(peerCert.publicKey)
        verifier.update(msg.toByteArray(Charsets.UTF_8))
        if (!verifier.verify(sigBytes)) {
            throw SecurityException("ERR_AUTH_FAILED: invalid certsig channel binding")
        }
    }

    private fun sendFatalError(out: java.io.OutputStream, code: String, msg: String) {
        runCatching {
            WireCodec.writeControl(out, "ERROR", JSONObject().apply {
                put("code", code)
                put("message", msg)
                put("fatal", true)
            })
        }
    }

    private fun createSSLContext(expectedPeerId: String?): SSLContext {
        val km = object : X509ExtendedKeyManager() {
            override fun getClientAliases(keyType: String?, issuers: Array<out Principal>?) = arrayOf("dropzone")
            override fun chooseClientAlias(keyType: Array<out String>?, issuers: Array<out Principal>?, socket: Socket?) = "dropzone"
            override fun getServerAliases(keyType: String?, issuers: Array<out Principal>?) = arrayOf("dropzone")
            override fun chooseServerAlias(keyType: String?, issuers: Array<out Principal>?, socket: Socket?) = "dropzone"
            override fun getCertificateChain(alias: String?) = arrayOf(identity.certificate)
            override fun getPrivateKey(alias: String?): PrivateKey = identity.privateKey
        }

        val tm = object : X509TrustManager {
            override fun checkClientTrusted(chain: Array<out X509Certificate>?, authType: String?) = verifyChain(chain)
            override fun checkServerTrusted(chain: Array<out X509Certificate>?, authType: String?) = verifyChain(chain)
            override fun getAcceptedIssuers(): Array<X509Certificate> = emptyArray()

            private fun verifyChain(chain: Array<out X509Certificate>?) {
                val cert = chain?.firstOrNull() ?: throw CertificateException("Missing peer certificate")
                try {
                    cert.verify(cert.publicKey)
                } catch (e: Exception) {
                    throw CertificateException("Invalid self-signed certificate", e)
                }
                if (!expectedPeerId.isNullOrEmpty()) {
                    val (id, _) = DeviceIdentityManager.deriveFromCertificate(cert)
                    if (id != expectedPeerId) {
                        throw CertificateException("Peer device_id mismatch")
                    }
                }
            }
        }

        return SSLContext.getInstance("TLSv1.3").apply {
            init(arrayOf(km), arrayOf(tm), random)
        }
    }

    private fun randomNonceBase64(): String {
        val buf = ByteArray(32)
        random.nextBytes(buf)
        return Base64.getUrlEncoder().withoutPadding().encodeToString(buf)
    }

    private fun sha256Hex(bytes: ByteArray): String =
        MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }
}
