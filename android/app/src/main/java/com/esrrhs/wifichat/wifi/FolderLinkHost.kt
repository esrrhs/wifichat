package com.esrrhs.wifichat.wifi

import android.util.Log
import java.io.File
import java.nio.charset.StandardCharsets
import java.nio.file.Files
import java.nio.file.StandardCopyOption
import java.security.MessageDigest
import java.security.SecureRandom
import java.util.concurrent.atomic.AtomicBoolean

/**
 * [LinkHost] that publishes and scans 255-byte frames through a shared
 * folder. Each peer writes only its own file (content = the currently
 * published ISO-8859-1 frame) and reads everyone else's. An empty write or
 * a missing file means the peer has stopped transmitting.
 *
 * Used as the two-emulator mock radio: the same host directory is mounted
 * into both AVDs (see `cmd/mockairfs` and `android/scripts/run_mock_pair.sh`).
 * Peers never receive their own frames.
 */
class FolderLinkHost(
    dir: File,
    peerId: String,
    bssid: String = bssidFor(peerId),
) : LinkHost {
    companion object {
        private const val TAG = "FolderLinkHost"
        /** Frames whose file mtime is older than this are treated as off-air. */
        const val FILE_TTL_MS = 30_000L
        private const val KEEP_MS = 2_000L

        fun sanitizeId(raw: String): String {
            val s = raw.trim().lowercase()
                .replace(Regex("[^a-z0-9._-]+"), "-")
                .trim('-', '.', '_')
                .take(64)
            val out = s.ifEmpty { newPeerId() }
            return if (out.startsWith(".")) "p$out" else out
        }

        fun newPeerId(): String {
            val b = ByteArray(6)
            SecureRandom().nextBytes(b)
            return "mock-" + b.joinToString("") { "%02x".format(it) }
        }

        fun bssidFor(id: String): String {
            val md = MessageDigest.getInstance("SHA-256").digest(id.toByteArray(StandardCharsets.UTF_8))
            md[0] = ((md[0].toInt() and 0xFC) or 0x02).toByte()
            return md.take(6).joinToString(":") { "%02x".format(it) }
        }
    }

    private val dir: File = dir
    val peerId: String = sanitizeId(peerId)
    private val ownFile = File(this.dir, this.peerId)
    @Volatile private var bssid: String = bssid
    private val closed = AtomicBoolean(false)
    @Volatile private var lastFrame: String? = null
    @Volatile private var lastScanJson: String = "[]"

    private val keepThread = Thread({
        while (!closed.get()) {
            try {
                Thread.sleep(KEEP_MS)
            } catch (_: InterruptedException) {
                return@Thread
            }
            if (closed.get()) return@Thread
            val frame = lastFrame ?: continue
            writeOwn(frame.toByteArray(StandardCharsets.ISO_8859_1))
        }
    }, "mock-air-keep-$peerId").apply {
        isDaemon = true
        start()
    }

    override fun canTransmit(): Boolean = !closed.get() && (dir.isDirectory || dir.mkdirs())

    override fun frameLen(): Int = MockAir.FRAME_LEN

    override fun setSSID(ssid: String?) {
        if (closed.get()) return
        val value = ssid.orEmpty()
        if (value.toByteArray(StandardCharsets.ISO_8859_1).size > MockAir.FRAME_LEN) {
            throw IllegalStateException("mock frame exceeds ${MockAir.FRAME_LEN} bytes")
        }
        if (value.isEmpty()) {
            lastFrame = null
            deleteOwn()
            safeLog { Log.d(TAG, "unpub id=$peerId") }
            return
        }
        lastFrame = value
        writeOwn(value.toByteArray(StandardCharsets.ISO_8859_1))
        safeLog { Log.d(TAG, "pub id=$peerId bytes=${value.toByteArray(StandardCharsets.ISO_8859_1).size} path=${ownFile.absolutePath}") }
    }

    override fun scanJSON(): String {
        val now = System.currentTimeMillis()
        val out = ArrayList<ScanBeacon>()
        val entries = dir.listFiles() ?: return "[]"
        for (f in entries) {
            val name = f.name
            if (!f.isFile) continue
            if (name == ownFile.name) continue
            if (name.startsWith(".")) continue
            if (name.endsWith(".tmp")) continue
            if (!name.matches(Regex("[A-Za-z0-9._-]+"))) continue
            val age = now - f.lastModified()
            if (age > FILE_TTL_MS) continue
            val raw = try {
                f.readBytes()
            } catch (_: Throwable) {
                continue
            }
            if (raw.isEmpty() || raw.size > MockAir.FRAME_LEN) continue
            out.add(
                ScanBeacon(
                    ssid = String(raw, StandardCharsets.ISO_8859_1),
                    bssid = bssidFor(name),
                    signal = MockAir.DEFAULT_SIGNAL,
                    channel = MockAir.DEFAULT_CHANNEL,
                ),
            )
        }
        lastScanJson = AndroidWifiHost.beaconsToJson(out)
        return lastScanJson
    }

    override fun listBoardsJson(): String = BoardList.fromScan(lastFrame, peerId, lastScanJson)

    override fun rotateMAC() {
        bssid = MockLinkHost.randomLocalMac()
    }

    override fun close() {
        if (!closed.compareAndSet(false, true)) return
        lastFrame = null
        deleteOwn()
        keepThread.interrupt()
    }

    fun dirPath(): String = dir.absolutePath

    private fun writeOwn(bytes: ByteArray) {
        try {
            if (!dir.isDirectory && !dir.mkdirs()) return
            val tmp = File(dir, ".${peerId}.tmp")
            tmp.writeBytes(bytes)
            tmp.setReadable(true, false)
            tmp.setWritable(true, false)
            try {
                Files.move(tmp.toPath(), ownFile.toPath(), StandardCopyOption.REPLACE_EXISTING, StandardCopyOption.ATOMIC_MOVE)
            } catch (_: Throwable) {
                // Some FUSE mounts reject ATOMIC_MOVE; fall back to a plain replace.
                Files.move(tmp.toPath(), ownFile.toPath(), StandardCopyOption.REPLACE_EXISTING)
            }
            ownFile.setReadable(true, false)
            ownFile.setWritable(true, false)
        } catch (t: Throwable) {
            safeLog { Log.w(TAG, "write ${ownFile.absolutePath}: ${t.message}") }
        }
    }

    private fun deleteOwn() {
        runCatching { ownFile.delete() }
        runCatching { File(dir, ".${peerId}.tmp").delete() }
    }

    private fun safeLog(block: () -> Unit) {
        try {
            block()
        } catch (_: Throwable) {
            // android.util.Log is a stub in JVM unit tests.
        }
    }
}
