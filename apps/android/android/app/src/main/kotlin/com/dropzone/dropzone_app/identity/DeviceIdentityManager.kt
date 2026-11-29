package com.dropzone.dropzone_app.identity

import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import java.math.BigInteger
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.MessageDigest
import java.security.PrivateKey
import java.security.Signature
import java.security.cert.X509Certificate
import java.security.spec.ECGenParameterSpec
import java.util.Base64
import java.util.Date
import javax.security.auth.x500.X500Principal

data class DeviceIdentity(
    val privateKey: PrivateKey,
    val certificate: X509Certificate,
    val certDer: ByteArray,
    val deviceId: String,
    val deviceIdRaw: ByteArray,
    val deviceIdTag: ByteArray,
    val shortId: String,
    val fingerprint: String
) {
    fun signCertBind(payload: ByteArray): ByteArray {
        val sig = Signature.getInstance("SHA256withECDSA")
        sig.initSign(privateKey)
        sig.update(payload)
        return sig.sign()
    }
}

object DeviceIdentityManager {
    private const val ANDROID_KEYSTORE = "AndroidKeyStore"
    private const val KEY_ALIAS = "dropzone_device_identity_p256_v2"

    @Synchronized
    fun loadOrCreate(): DeviceIdentity {
        val ks = KeyStore.getInstance(ANDROID_KEYSTORE).apply { load(null) }
        if (!ks.containsAlias(KEY_ALIAS)) {
            generateKeyPair()
        }
        val entry = ks.getEntry(KEY_ALIAS, null) as? KeyStore.PrivateKeyEntry
            ?: run {
                generateKeyPair()
                ks.getEntry(KEY_ALIAS, null) as KeyStore.PrivateKeyEntry
            }

        val cert = entry.certificate as X509Certificate
        val spki = cert.publicKey.encoded
        val digest = MessageDigest.getInstance("SHA-256").digest(spki)
        val deviceId = Base64.getUrlEncoder().withoutPadding().encodeToString(digest)
        val tag = digest.copyOfRange(0, 4)
        val shortId = tag.joinToString("") { "%02x".format(it) }
        val fp = formatFingerprint(digest)

        return DeviceIdentity(
            privateKey = entry.privateKey,
            certificate = cert,
            certDer = cert.encoded,
            deviceId = deviceId,
            deviceIdRaw = digest,
            deviceIdTag = tag,
            shortId = shortId,
            fingerprint = fp
        )
    }

    private fun generateKeyPair() {
        val now = Date()
        val notAfter = Date(now.time + 10L * 365L * 24L * 3600L * 1000L)
        val spec = KeyGenParameterSpec.Builder(
            KEY_ALIAS,
            KeyProperties.PURPOSE_SIGN or KeyProperties.PURPOSE_VERIFY
        )
            .setAlgorithmParameterSpec(ECGenParameterSpec("secp256r1"))
            .setDigests(KeyProperties.DIGEST_NONE, KeyProperties.DIGEST_SHA256)
            .setCertificateSubject(X500Principal("CN=DropZone, O=DropZone"))
            .setCertificateSerialNumber(BigInteger.ONE)
            .setCertificateNotBefore(now)
            .setCertificateNotAfter(notAfter)
            .build()

        val kpg = KeyPairGenerator.getInstance(KeyProperties.KEY_ALGORITHM_EC, ANDROID_KEYSTORE)
        kpg.initialize(spec)
        kpg.generateKeyPair()
    }

    fun deriveFromCertificate(cert: X509Certificate): Pair<String, String> {
        val digest = MessageDigest.getInstance("SHA-256").digest(cert.publicKey.encoded)
        val id = Base64.getUrlEncoder().withoutPadding().encodeToString(digest)
        return id to formatFingerprint(digest)
    }

    fun formatFingerprint(digest: ByteArray): String {
        val hex = digest.take(8).joinToString("") { "%02X".format(it) }
        return if (hex.length >= 16) {
            "${hex.substring(0, 4)}-${hex.substring(4, 8)}-${hex.substring(8, 12)}-${hex.substring(12, 16)}"
        } else {
            hex
        }
    }
}
