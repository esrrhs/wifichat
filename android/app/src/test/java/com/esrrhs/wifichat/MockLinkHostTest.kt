package com.esrrhs.wifichat

import com.esrrhs.wifichat.wifi.MockAir
import com.esrrhs.wifichat.wifi.MockLinkHost
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import java.io.BufferedReader
import java.io.BufferedWriter
import java.io.InputStreamReader
import java.io.OutputStreamWriter
import java.net.InetAddress
import java.net.ServerSocket
import java.net.Socket
import java.nio.charset.StandardCharsets
import java.util.Base64
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicBoolean

/**
 * In-process broker that speaks the same line protocol as cmd/mockair, so
 * [MockLinkHost] can be tested on the JVM without two emulators or a Go binary.
 */
private class TestMockBroker {
    private val server = ServerSocket(0, 50, InetAddress.getByName("127.0.0.1"))
    private val peers = CopyOnWriteArrayList<Peer>()
    private val running = AtomicBoolean(true)

    val addr: String get() = "127.0.0.1:${server.localPort}"

    private inner class Peer(val sock: Socket) {
        val writer = BufferedWriter(OutputStreamWriter(sock.getOutputStream(), StandardCharsets.UTF_8))
        var id: String = ""
        var bssid: String = ""
        var last: String? = null
        fun write(line: String) {
            synchronized(writer) {
                writer.write(line)
                writer.write("\n")
                writer.flush()
            }
        }
    }

    init {
        Thread({
            while (running.get()) {
                val sock = try {
                    server.accept()
                } catch (_: Exception) {
                    break
                }
                Thread({ handle(Peer(sock)) }, "test-mockair-peer").apply { isDaemon = true; start() }
            }
        }, "test-mockair").apply { isDaemon = true; start() }
    }

    private fun handle(p: Peer) {
        peers.add(p)
        try {
            val reader = BufferedReader(InputStreamReader(p.sock.getInputStream(), StandardCharsets.UTF_8))
            while (running.get()) {
                val line = reader.readLine()?.trim() ?: break
                if (line.isEmpty()) continue
                val sp = line.indexOf(' ')
                val cmd = (if (sp < 0) line else line.substring(0, sp)).uppercase()
                val rest = if (sp < 0) "" else line.substring(sp + 1).trim()
                when (cmd) {
                    "HELLO" -> {
                        val parts = rest.split(" ", limit = 2)
                        if (parts.size == 2) {
                            p.id = parts[0]
                            p.bssid = parts[1]
                        }
                        for (o in peers) {
                            if (o !== p && !o.last.isNullOrEmpty()) {
                                p.write(frameLine(o))
                            }
                        }
                        p.write("OK")
                    }
                    "PUB" -> {
                        val raw = try {
                            Base64.getDecoder().decode(rest)
                        } catch (_: IllegalArgumentException) {
                            p.write("ERR bad frame")
                            continue
                        }
                        if (raw.size > MockAir.FRAME_LEN) {
                            p.write("ERR frame too long")
                            continue
                        }
                        p.last = String(raw, StandardCharsets.ISO_8859_1)
                        val lineOut = frameLine(p)
                        for (o in peers) {
                            if (o !== p) o.write(lineOut)
                        }
                        p.write("OK")
                    }
                    "UNPUB" -> {
                        p.last = null
                        p.write("OK")
                    }
                    else -> p.write("ERR unknown")
                }
            }
        } finally {
            peers.remove(p)
            runCatching { p.sock.close() }
        }
    }

    private fun frameLine(p: Peer): String {
        val b64 = Base64.getEncoder().encodeToString(p.last!!.toByteArray(StandardCharsets.ISO_8859_1))
        return "FRAME ${p.id} ${p.bssid} ${MockAir.DEFAULT_SIGNAL} ${MockAir.DEFAULT_CHANNEL} $b64"
    }

    fun close() {
        running.set(false)
        runCatching { server.close() }
        peers.forEach { runCatching { it.sock.close() } }
    }
}

class MockLinkHostTest {
    private lateinit var broker: TestMockBroker

    @Before
    fun setUp() {
        broker = TestMockBroker()
    }

    @After
    fun tearDown() {
        broker.close()
    }

    @Test
    fun twoHostsExchange255ByteFrameWithoutSelfEcho() {
        val a = MockLinkHost(broker.addr, "alice", "02:00:00:00:00:0a")
        val b = MockLinkHost(broker.addr, "bob", "02:00:00:00:00:0b")
        try {
            assertTrue(a.awaitConnected())
            assertTrue(b.awaitConnected())
            assertEquals(MockAir.FRAME_LEN, a.frameLen())
            assertTrue(a.canTransmit())

            val frame = "X".repeat(MockAir.FRAME_LEN)
            a.setSSID(frame)

            val seen = waitScan(b, 3_000)
            assertEquals(1, seen.size)
            assertTrue(seen[0].contains("\"ssid\":\"$frame\""))
            assertTrue(seen[0].contains("\"bssid\":\"02:00:00:00:00:0a\""))

            Thread.sleep(80)
            assertEquals("[]", a.scanJSON())
        } finally {
            a.close()
            b.close()
        }
    }

    @Test
    fun lateJoinerSeesRetainedPublish() {
        val a = MockLinkHost(broker.addr, "alice", "02:00:00:00:00:0a")
        try {
            assertTrue(a.awaitConnected())
            a.setSSID("held-frame")
            Thread.sleep(50)
            val c = MockLinkHost(broker.addr, "carol", "02:00:00:00:00:0c")
            try {
                assertTrue(c.awaitConnected())
                val seen = waitScan(c, 3_000)
                assertEquals(1, seen.size)
                assertTrue(seen[0].contains("held-frame"))
                assertFalse(seen[0].contains("02:00:00:00:00:0c"))
            } finally {
                c.close()
            }
        } finally {
            a.close()
        }
    }

    @Test
    fun parseAddrDefaultsAndHostPort() {
        assertEquals("127.0.0.1" to 17831, MockAir.parseAddr(""))
        assertEquals("127.0.0.1" to 17831, MockAir.parseAddr("127.0.0.1:17831"))
        assertEquals("10.0.2.2" to 9999, MockAir.parseAddr("10.0.2.2:9999"))
    }

    @Test
    fun oversizeSetSsidIsRejected() {
        val a = MockLinkHost(broker.addr)
        try {
            assertTrue(a.awaitConnected())
            var threw = false
            try {
                a.setSSID("Y".repeat(MockAir.FRAME_LEN + 1))
            } catch (_: IllegalStateException) {
                threw = true
            }
            assertTrue(threw)
        } finally {
            a.close()
        }
    }

    private fun waitScan(host: MockLinkHost, timeoutMs: Long): List<String> {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            val json = host.scanJSON()
            if (json != "[]") return listOf(json)
            Thread.sleep(20)
        }
        throw AssertionError("timed out waiting for mock scan on ${host.peerId}")
    }
}
