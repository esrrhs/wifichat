package com.esrrhs.wifichat

import com.esrrhs.wifichat.data.ChatPrefs
import com.esrrhs.wifichat.data.InviteLink
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class InviteLinkTest {
    @Test
    fun parseBareKey() {
        val inv = InviteLink.parse("abc123def456")!!
        assertEquals("abc123def456", inv.key)
        assertNull(inv.server)
    }

    @Test
    fun parseWifiScheme() {
        val inv = InviteLink.parse("wifichat://join#key=deadbeef")!!
        assertEquals("deadbeef", inv.key)
    }

    @Test
    fun parseTcpScheme() {
        val inv = InviteLink.parse(
            "wifichat://join?transport=tcp&server=10.0.0.1:7480&room=party&token=admit#key=cafebabe",
        )!!
        assertEquals("cafebabe", inv.key)
        assertEquals("10.0.0.1:7480", inv.server)
        assertEquals("party", inv.room)
        assertEquals("admit", inv.token)
        assertEquals(ChatPrefs.TRANSPORT_TCP, inv.transport)
    }

    @Test
    fun parseHttpFragmentKeepsKeyOutOfQuery() {
        val inv = InviteLink.parse("http://192.168.1.8:7480/r/lobby#key=secretkey")!!
        assertEquals("secretkey", inv.key)
        assertEquals("192.168.1.8:7480", inv.server)
        assertEquals("lobby", inv.room)
        assertEquals(ChatPrefs.TRANSPORT_TCP, inv.transport)
    }

    @Test
    fun buildPutsKeyInFragment() {
        val link = InviteLink.build(
            key = "aabbcc",
            server = "host:7480",
            room = "lobby",
            token = "tok",
            transport = ChatPrefs.TRANSPORT_TCP,
        )
        assertTrue(link.startsWith("wifichat://join?"))
        assertTrue(link.contains("server=host%3A7480"))
        assertTrue(link.contains("#key=aabbcc"))
        assertTrue("key=aabbcc" !in link.substringBefore("#"))
    }
}
