package com.esrrhs.wifichat.wifi

import android.util.Log
import org.json.JSONArray
import org.json.JSONObject
import java.io.BufferedReader
import java.io.BufferedWriter
import java.io.InputStreamReader
import java.io.OutputStreamWriter
import java.net.InetSocketAddress
import java.net.Socket
import java.nio.charset.StandardCharsets
import java.security.SecureRandom
import java.security.cert.X509Certificate
import java.util.Base64
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLSocket
import javax.net.ssl.SSLSocketFactory
import javax.net.ssl.TrustManager
import javax.net.ssl.X509TrustManager

/**
 * [LinkHost] that publishes and scans frames on a self-hosted boardsrv
 * TCP (or TLS) server. The handshake announces the server's frame length. This is
 * a writer connection and therefore occupies one room slot; the board
 * display tab only reads the snapshot and does not open a second connection.
 *
 * After the first successful JOIN, dropped connections are re-joined with
 * exponential backoff (capped) and the last frame is republished.
 */
class TcpLinkHost(
    addr: String,
    room: String,
    peerId: String = newPeerId(),
    private val joinToken: String = "",
    private val useTLS: Boolean = false,
    private val tlsInsecure: Boolean = true,
) : LinkHost {
    companion object {
        private const val TAG = "TcpLinkHost"
        private const val CONNECT_TIMEOUT_MS = 5_000
        private const val INBOX_CAP = 128
        private const val MIN_BACKOFF_MS = 500L
        private const val MAX_BACKOFF_MS = 15_000L

        fun newPeerId(): String {
            val b = ByteArray(6)
            SecureRandom().nextBytes(b)
            return "app-" + b.joinToString("") { "%02x".format(it) }
        }
    }

    private val addr = addr.trim().ifBlank { "127.0.0.1:7480" }
    private val room = room.trim().ifBlank { "lobby" }
    val peerId: String = peerId

    private val closed = AtomicBoolean(false)
    private val socketRef = AtomicReference<Socket?>(null)
    private val writerRef = AtomicReference<BufferedWriter?>(null)
    private val helloed = CountDownLatch(1)
    private val helloError = AtomicReference<String?>(null)
    private val frameLenRef = AtomicInteger(255)
    private val membersRef = AtomicInteger(0)
    private val maxMembersRef = AtomicInteger(16)

    @Volatile private var lastFrame: String? = null
    private val inbox = ConcurrentLinkedQueue<ScanBeacon>()
    private val boards = ConcurrentHashMap<String, BoardSnap>()
    private val ioLock = Any()

    data class BoardSnap(
        val id: String,
        val payload: String,
        val rev: Long,
        val own: Boolean,
        val updatedAt: Long = System.currentTimeMillis(),
    )

    data class ScanBeacon(val ssid: String, val bssid: String)

    private val thread = Thread({ runLoop() }, "boardsrv-$peerId").apply {
        isDaemon = true
        start()
    }

    init {
        if (!helloed.await(8, TimeUnit.SECONDS)) {
            close()
            throw IllegalStateException("boardsrv handshake timeout to $addr")
        }
        helloError.get()?.let {
            close()
            throw IllegalStateException(it)
        }
    }

    override fun canTransmit(): Boolean = !closed.get() && helloError.get() == null

    override fun frameLen(): Int = frameLenRef.get()

    fun roomName(): String = room
    fun serverAddr(): String = addr
    fun members(): Int = membersRef.get()
    fun maxMembers(): Int = maxMembersRef.get()

    override fun setSSID(ssid: String?) {
        if (closed.get()) return
        val value = ssid.orEmpty()
        val bytes = value.toByteArray(StandardCharsets.ISO_8859_1)
        if (bytes.size > frameLen()) {
            throw IllegalStateException("board frame exceeds ${frameLen()} bytes")
        }
        lastFrame = value.ifEmpty { null }
        boards[peerId] = BoardSnap(peerId, value, (boards[peerId]?.rev ?: 0) + 1, own = true)
        send(if (bytes.isEmpty()) "SET" else "SET " + Base64.getEncoder().encodeToString(bytes))
    }

    override fun scanJSON(): String {
        val batch = mutableListOf<ScanBeacon>()
        while (true) {
            val b = inbox.poll() ?: break
            batch.add(b)
        }
        val arr = JSONArray()
        for (b in batch) {
            arr.put(
                JSONObject()
                    .put("ssid", b.ssid)
                    .put("bssid", b.bssid)
                    .put("signal", -40)
                    .put("channel", 0),
            )
        }
        return arr.toString()
    }

    override fun listBoardsJson(): String = BoardList.json(boards.values.map {
        BoardList.Item(
            id = it.id,
            bssid = it.id,
            ssid = it.payload,
            hex = BoardList.hex(it.payload),
            rev = it.rev,
            own = it.own,
        )
    })

    override fun rotateMAC() {
        // Board identity stays stable for the life of the TCP session.
    }

    override fun close() {
        if (!closed.compareAndSet(false, true)) return
        runCatching { socketRef.get()?.close() }
        helloed.countDown()
        thread.interrupt()
    }

    private fun runLoop() {
        val (host, port) = parseAddr(addr)
        var backoff = MIN_BACKOFF_MS
        while (!closed.get()) {
            try {
                val sock = openSocket(host, port)
                sock.tcpNoDelay = true
                socketRef.set(sock)
                val writer = BufferedWriter(OutputStreamWriter(sock.getOutputStream(), StandardCharsets.US_ASCII))
                writerRef.set(writer)
                val reader = BufferedReader(InputStreamReader(sock.getInputStream(), StandardCharsets.US_ASCII))
                val join = buildString {
                    append("JOIN $room $peerId writer")
                    if (joinToken.isNotBlank()) append(" $joinToken")
                }
                send(join)
                backoff = MIN_BACKOFF_MS
                while (!closed.get()) {
                    val line = reader.readLine() ?: break
                    handleLine(line)
                }
            } catch (t: Throwable) {
                if (!closed.get()) {
                    Log.w(TAG, "boardsrv $addr: ${t.message}")
                    if (helloed.count > 0) {
                        helloError.compareAndSet(null, "boardsrv: ${t.message ?: t.javaClass.simpleName}")
                        helloed.countDown()
                        return
                    }
                }
            } finally {
                runCatching { socketRef.getAndSet(null)?.close() }
                writerRef.set(null)
            }
            if (!closed.get() && helloed.count == 0L) {
                try {
                    Thread.sleep(backoff)
                } catch (_: InterruptedException) {
                    return
                }
                backoff = (backoff * 2).coerceAtMost(MAX_BACKOFF_MS)
            } else {
                return
            }
        }
    }

    private fun openSocket(host: String, port: Int): Socket {
        if (!useTLS) {
            val sock = Socket()
            sock.connect(InetSocketAddress(host, port), CONNECT_TIMEOUT_MS)
            return sock
        }
        val factory: SSLSocketFactory = if (tlsInsecure) {
            insecureSSLContext().socketFactory
        } else {
            SSLSocketFactory.getDefault() as SSLSocketFactory
        }
        val sock = factory.createSocket() as SSLSocket
        sock.connect(InetSocketAddress(host, port), CONNECT_TIMEOUT_MS)
        sock.startHandshake()
        return sock
    }

    private fun insecureSSLContext(): SSLContext {
        val trustAll = arrayOf<TrustManager>(object : X509TrustManager {
            override fun checkClientTrusted(chain: Array<X509Certificate>, authType: String) {}
            override fun checkServerTrusted(chain: Array<X509Certificate>, authType: String) {}
            override fun getAcceptedIssuers(): Array<X509Certificate> = emptyArray()
        })
        val ctx = SSLContext.getInstance("TLS")
        ctx.init(null, trustAll, SecureRandom())
        return ctx
    }

    private fun handleLine(line: String) {
        val trimmed = line.trim()
        if (trimmed.isEmpty()) return
        val sp = trimmed.indexOf(' ')
        val cmd = (if (sp < 0) trimmed else trimmed.substring(0, sp)).uppercase()
        val rest = if (sp < 0) "" else trimmed.substring(sp + 1)
        when (cmd) {
            "OK" -> {
                val kv = parseKV(rest)
                // Bare "OK" replies to SET; only the handshake carries frame_len.
                if (kv.containsKey("frame_len") || helloed.count > 0) {
                    kv["frame_len"]?.toIntOrNull()?.let { frameLenRef.set(it) }
                    kv["max_members"]?.toIntOrNull()?.let { maxMembersRef.set(it) }
                    kv["members"]?.toIntOrNull()?.let { membersRef.set(it) }
                    helloed.countDown()
                    // Re-publish last frame after a reconnect handshake.
                    lastFrame?.let { frame ->
                        val bytes = frame.toByteArray(StandardCharsets.ISO_8859_1)
                        send("SET " + Base64.getEncoder().encodeToString(bytes))
                    }
                }
            }
            "ERR" -> {
                val msg = "boardsrv: ${rest.ifBlank { "ERROR" }}"
                helloError.compareAndSet(null, msg)
                helloed.countDown()
                Log.w(TAG, msg)
            }
            "BOARD" -> {
                val parts = rest.split(" ", limit = 3)
                if (parts.size < 3) return
                val id = parts[0]
                val rev = parts[1].toLongOrNull() ?: 0L
                val payload = if (parts[2] == "-") "" else runCatching {
                    String(Base64.getDecoder().decode(parts[2]), StandardCharsets.ISO_8859_1)
                }.getOrDefault("")
                val own = id == peerId
                boards[id] = BoardSnap(id, payload, rev, own)
                if (!own && payload.isNotEmpty()) {
                    inbox.add(ScanBeacon(ssid = payload, bssid = id))
                    while (inbox.size > INBOX_CAP) inbox.poll()
                }
            }
            "GONE" -> boards.remove(rest.trim())
            "INFO" -> {
                val kv = parseKV(rest)
                kv["members"]?.toIntOrNull()?.let { membersRef.set(it) }
                kv["max_members"]?.toIntOrNull()?.let { maxMembersRef.set(it) }
            }
        }
    }

    private fun send(line: String) {
        synchronized(ioLock) {
            val w = writerRef.get() ?: return
            w.write(line)
            w.write("\n")
            w.flush()
        }
    }

    private fun parseKV(s: String): Map<String, String> = s.trim().split(Regex("\\s+")).mapNotNull {
        val i = it.indexOf('=')
        if (i <= 0) null else it.substring(0, i) to it.substring(i + 1)
    }.toMap()

    private fun parseAddr(s: String): Pair<String, Int> {
        val v = s.trim().removePrefix("tcp://").removePrefix("tls://")
        val idx = v.lastIndexOf(':')
        if (idx <= 0) return v to 7480
        val host = v.substring(0, idx).trim().ifBlank { "127.0.0.1" }
        val port = v.substring(idx + 1).toIntOrNull() ?: 7480
        return host to port
    }
}
