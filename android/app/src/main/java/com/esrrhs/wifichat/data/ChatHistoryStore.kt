package com.esrrhs.wifichat.data

import android.content.Context
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import java.io.File
import java.io.FileInputStream
import java.io.FileOutputStream
import java.security.KeyStore
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.spec.GCMParameterSpec

data class HistoryEntry(
    val id: Long,
    val kind: String,
    val nick: String,
    val peerId: String,
    val text: String,
    val direct: Boolean,
    val micro: Boolean,
    val openChannel: Boolean,
    val mine: Boolean,
    val targetPeer: String,
    val path: String,
    val size: Long,
    val timeMs: Long,
)

class ChatHistoryStore(context: Context) {
    private val appContext = context.applicationContext
    private val file = File(appContext.filesDir, FILE_NAME)
    private val lock = Any()

    fun load(): List<HistoryEntry> = synchronized(lock) {
        if (!file.isFile) {
            emptyList()
        } else {
            runCatching {
                val bytes = FileInputStream(file).use { it.readBytes() }
                if (bytes.size <= IV_SIZE) {
                    emptyList()
                } else {
                    val iv = bytes.copyOfRange(0, IV_SIZE)
                    val encrypted = bytes.copyOfRange(IV_SIZE, bytes.size)
                    val cipher = Cipher.getInstance(TRANSFORMATION)
                    cipher.init(Cipher.DECRYPT_MODE, key(), GCMParameterSpec(TAG_BITS, iv))
                    ChatHistoryCodec.decode(String(cipher.doFinal(encrypted), Charsets.UTF_8))
                }
            }.getOrElse {
                file.delete()
                emptyList()
            }
        }
    }

    fun append(entry: HistoryEntry) = synchronized(lock) {
        val entries = load().toMutableList()
        entries += entry
        save(entries.takeLast(MAX_ENTRIES))
    }

    fun clear() = synchronized(lock) {
        file.delete()
    }

    private fun save(entries: List<HistoryEntry>) {
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.ENCRYPT_MODE, key())
        val encrypted = cipher.doFinal(ChatHistoryCodec.encode(entries).toByteArray(Charsets.UTF_8))
        val output = ByteArray(IV_SIZE + encrypted.size)
        cipher.iv.copyInto(output, 0)
        encrypted.copyInto(output, IV_SIZE)

        val temp = File.createTempFile(FILE_NAME, ".tmp", appContext.filesDir)
        try {
            FileOutputStream(temp).use { stream ->
                stream.write(output)
                stream.flush()
                stream.fd.sync()
            }
            if (file.exists() && !file.delete()) {
                error("cannot replace chat history")
            }
            if (!temp.renameTo(file)) {
                error("cannot install chat history")
            }
        } finally {
            temp.delete()
        }
    }

    private fun key(): java.security.Key {
        val store = KeyStore.getInstance(ANDROID_KEYSTORE).apply { load(null) }
        if (!store.containsAlias(KEY_ALIAS)) {
            KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, ANDROID_KEYSTORE).apply {
                init(
                    KeyGenParameterSpec.Builder(
                        KEY_ALIAS,
                        KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT,
                    )
                        .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                        .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                        .setUserAuthenticationRequired(false)
                        .build(),
                )
                generateKey()
            }
        }
        return store.getKey(KEY_ALIAS, null)
    }

    companion object {
        private const val FILE_NAME = "chat-history.enc"
        private const val KEY_ALIAS = "wifichat.chat-history"
        private const val ANDROID_KEYSTORE = "AndroidKeyStore"
        private const val TRANSFORMATION = "AES/GCM/NoPadding"
        private const val IV_SIZE = 12
        private const val TAG_BITS = 128
        const val MAX_ENTRIES = 500
    }
}
