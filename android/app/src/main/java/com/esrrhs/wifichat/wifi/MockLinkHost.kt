package com.esrrhs.wifichat.wifi

import android.util.Log
import java.io.BufferedReader
import java.io.BufferedWriter
import java.io.InputStreamReader
import java.io.OutputStreamWriter
import java.net.InetSocketAddress
import java.net.Socket
import java.nio.charset.StandardCharsets
import java.security.SecureRandom
import java.util.Base64
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicReference

/**
 * [LinkHost] that publishes and scans frames over a [mockair](cmd/mockair)
 * TCP broker. Two app processes (two emulators with `adb reverse`) share one
 * broker and otherwise run the real engine / UI at a 255-byte frame length.
 *
 * This is not a chat socket: the broker only relays beacons, the same way
 * Wi-Fi Aware publish/subscribe does. Peers never receive their own frames.
 */
class MockLinkHost(
    brokerAddr: String = MockAir.DEFAULT_ADDR,
    peerId: String = newPeerId(),
    bssid: String = randomLocalMac(),
) : LinkHost {
    companion object {
        private const val TAG = "MockLinkHost"
        private const val CONNECT_TIMEOUT_MS = 3_000
        private const val RETRY_MS = 250L
        private const val INBOX_CAP = 64

        fun newPeerId(): String {
            val b = ByteArray(6)
            SecureRandom().nextBytes(b)
            return "mock-" + b.joinToString("") { "%02x".format(it) }
        }

        fun randomLocalMac(): String {
            val b = ByteArray(6)
            SecureRandom().nextBytes(b)
            b[0] = ((b[0].toInt() and 0xFC) or 0x02).toByte()
            return b.joinToString(":") { "%02x".format(it) }
        }
    }

    private val addr = brokerAddr.ifBlank { MockAir.DEFAULT_ADDR }
    val peerId: String = peerId
    @Volatile private var bssid: String = bssid

    private val closed = AtomicBoolean(false)
    private val socketRef = AtomicReference<Socket?>(null)
    private val writerRef = AtomicReference<BufferedWriter?>(null)
    private val connected = AtomicBoolean(false)
    private val helloed = CountDownLatch(1)

    @Volatile private var lastFrame: String? = null
    @Volatile private var lastScanJson: String = "[]"
    private val inbox = ConcurrentLinkedQueue<ScanBeacon>()
    private val seenBoards = ConcurrentHashMap<String, String>()
    private val ioLock = Any()

    private val thread = Thread({ runLoop() }, "mock-air-$peerId").apply {
        isDaemon = true
        start()
    }

    override fun canTransmit(): Boolean = !closed.get()

    override fun frameLen(): Int = MockAir.FRAME_LEN

    override fun setSSID(ssid: String?) {
        if (closed.get()) return
        val value = ssid.orEmpty()
        if (value.toByteArray(StandardCharsets.ISO_8859_1).size > MockAir.FRAME_LEN) {
            throw IllegalStateException("mock frame exceeds ${MockAir.FRAME_LEN} bytes")
        }
        lastFrame = value.ifEmpty { null }
        if (!connected.get()) return
        if (value.isEmpty()) {
            writeLine("UNPUB")
        } else {
            writeLine("PUB " + encodeFrame(value))
        }
        safeLog { Log.d(TAG, "pub id=$peerId bytes=${value.toByteArray(StandardCharsets.ISO_8859_1).size}") }
    }

    override fun scanJSON(): String {
        val out = ArrayList<ScanBeacon>()
        while (true) {
            val b = inbox.poll() ?: break
            out.add(b)
            seenBoards[b.bssid.ifBlank { b.ssid }] = b.ssid
        }
        lastScanJson = AndroidWifiHost.beaconsToJson(
            seenBoards.map { (id, ssid) -> ScanBeacon(ssid = ssid, bssid = id) },
        )
        return AndroidWifiHost.beaconsToJson(out)
    }

    override fun listBoardsJson(): String = BoardList.fromScan(lastFrame, peerId, lastScanJson)

    override fun rotateMAC() {
        bssid = randomLocalMac()
        if (connected.get()) {
            writeLine("HELLO $peerId $bssid")
        }
    }

    override fun close() {
        if (!closed.compareAndSet(false, true)) return
        runCatching { writeLine("UNPUB") }
        runCatching { socketRef.getAndSet(null)?.close() }
        thread.interrupt()
    }

    /** Block until the first HELLO is acknowledged, or [timeoutMs] elapses. */
    fun awaitConnected(timeoutMs: Long = 5_000): Boolean =
        helloed.await(timeoutMs, TimeUnit.MILLISECONDS) && connected.get()

    fun brokerAddr(): String = addr

    // ---------------------------------------------------------------- internals

    private fun runLoop() {
        while (!closed.get()) {
            try {
                connectOnce()
            } catch (t: Throwable) {
                if (closed.get()) return
                safeLog { Log.d(TAG, "broker $addr: ${t.javaClass.simpleName} ${t.message}") }
                runCatching { socketRef.getAndSet(null)?.close() }
                connected.set(false)
                try {
                    Thread.sleep(RETRY_MS)
                } catch (_: InterruptedException) {
                    return
                }
            }
        }
    }

    private fun connectOnce() {
        val (host, port) = MockAir.parseAddr(addr)
        val sock = Socket()
        sock.tcpNoDelay = true
        sock.connect(InetSocketAddress(host, port), CONNECT_TIMEOUT_MS)
        if (closed.get()) {
            sock.close()
            return
        }
        val reader = BufferedReader(InputStreamReader(sock.getInputStream(), StandardCharsets.UTF_8))
        val writer = BufferedWriter(OutputStreamWriter(sock.getOutputStream(), StandardCharsets.UTF_8))
        socketRef.set(sock)
        writerRef.set(writer)
        writeLine("HELLO $peerId $bssid")
        // Drain until OK (FRAMES from a snapshot may arrive first).
        var sawHelloOk = false
        while (!closed.get()) {
            val line = reader.readLine() ?: break
            handleLine(line)
            if (!sawHelloOk && line.startsWith("OK")) {
                sawHelloOk = true
                connected.set(true)
                helloed.countDown()
                lastFrame?.let { writeLine("PUB " + encodeFrame(it)) }
                // Fall through: keep reading from this socket.
            }
            if (sawHelloOk) {
                // Subsequent lines are handled in the loop below; we already
                // processed this one, so continue reading after the handshake.
                while (!closed.get()) {
                    val next = reader.readLine() ?: throw IllegalStateException("broker closed")
                    handleLine(next)
                }
                break
            }
        }
        throw IllegalStateException("broker closed")
    }

    private fun handleLine(raw: String) {
        val line = raw.trim()
        if (line.isEmpty()) return
        val sp = line.indexOf(' ')
        val cmd = (if (sp < 0) line else line.substring(0, sp)).uppercase()
        val rest = if (sp < 0) "" else line.substring(sp + 1).trim()
        when (cmd) {
            "FRAME" -> {
                val b = parseFrame(rest) ?: return
                if (b.bssid.equals(bssid, ignoreCase = true)) return
                inbox.add(b)
                while (inbox.size > INBOX_CAP) inbox.poll()
            }
            "ERR" -> safeLog { Log.w(TAG, "broker: $rest") }
            "OK" -> Unit
        }
    }

    private fun parseFrame(rest: String): ScanBeacon? {
        // <id> <bssid> <signal> <channel> <base64>
        val parts = rest.split(" ", limit = 5)
        if (parts.size < 5) return null
        val signal = parts[2].toIntOrNull() ?: MockAir.DEFAULT_SIGNAL
        val channel = parts[3].toIntOrNull() ?: MockAir.DEFAULT_CHANNEL
        val frame = decodeFrame(parts[4]) ?: return null
        if (frame.isEmpty()) return null
        val id = parts[0]
        if (id == peerId) return null
        return ScanBeacon(
            ssid = frame,
            bssid = parts[1],
            signal = signal,
            channel = channel,
        )
    }

    private fun writeLine(line: String) {
        synchronized(ioLock) {
            val w = writerRef.get() ?: return
            try {
                w.write(line)
                w.write("\n")
                w.flush()
            } catch (t: Throwable) {
                safeLog { Log.d(TAG, "write failed: ${t.javaClass.simpleName}") }
            }
        }
    }

    private fun safeLog(block: () -> Unit) {
        try {
            block()
        } catch (_: Throwable) {
            // android.util.Log is a stub in JVM unit tests.
        }
    }

    private fun encodeFrame(ssid: String): String =
        Base64.getEncoder().encodeToString(ssid.toByteArray(StandardCharsets.ISO_8859_1))

    private fun decodeFrame(b64: String): String? = try {
        val raw = Base64.getDecoder().decode(b64.trim())
        if (raw.size > MockAir.FRAME_LEN) null
        else String(raw, StandardCharsets.ISO_8859_1)
    } catch (_: IllegalArgumentException) {
        null
    }
}
