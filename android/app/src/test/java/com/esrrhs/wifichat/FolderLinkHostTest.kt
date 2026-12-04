package com.esrrhs.wifichat

import com.esrrhs.wifichat.wifi.FolderLinkHost
import com.esrrhs.wifichat.wifi.MockAir
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.nio.charset.StandardCharsets

class FolderLinkHostTest {
    @get:Rule val tmp = TemporaryFolder()

    @Test
    fun publishes255ByteFrameAndPeerSeesItWithoutSelfEcho() {
        val dir = tmp.newFolder("air")
        val alice = FolderLinkHost(dir, "alice")
        val bob = FolderLinkHost(dir, "bob")
        try {
            val frame = String(ByteArray(MockAir.FRAME_LEN) { it.toByte() }, StandardCharsets.ISO_8859_1)
            alice.setSSID(frame)
            val bobScan = bob.scanJSON()
            assertTrue("bob should see alice's 255-byte frame, got $bobScan", bobScan.contains("\"ssid\""))
            assertTrue(bobScan.length > 255)
            val aliceScan = alice.scanJSON()
            assertEquals("alice must not echo herself", "[]", aliceScan)

            // Each peer only writes its own file.
            val names = dir.list()?.filter { !it.startsWith(".") }?.sorted()
            assertEquals(listOf("alice"), names)
            bob.setSSID("hi")
            val names2 = dir.list()?.filter { !it.startsWith(".") }?.sorted()
            assertEquals(listOf("alice", "bob"), names2)
            val aliceBytes = java.io.File(dir, "alice").readBytes()
            assertEquals(MockAir.FRAME_LEN, aliceBytes.size)
            assertEquals(0, aliceBytes[0].toInt() and 0xFF)
            assertEquals(254, aliceBytes[254].toInt() and 0xFF)
        } finally {
            alice.close()
            bob.close()
        }
        // Close unpublishes.
        assertFalse(java.io.File(dir, "alice").exists())
        assertFalse(java.io.File(dir, "bob").exists())
    }

    @Test
    fun emptySetSSIDStopsTransmitting() {
        val dir = tmp.newFolder("air")
        val alice = FolderLinkHost(dir, "alice")
        val bob = FolderLinkHost(dir, "bob")
        try {
            alice.setSSID("hello-frame")
            assertTrue(bob.scanJSON().contains("hello-frame"))
            alice.setSSID("")
            assertEquals("[]", bob.scanJSON())
            assertFalse(java.io.File(dir, "alice").exists())
        } finally {
            alice.close()
            bob.close()
        }
    }

    @Test
    fun sanitizeIdIsStableAndSafe() {
        assertEquals("alice", FolderLinkHost.sanitizeId("Alice"))
        assertEquals("bob-1", FolderLinkHost.sanitizeId("Bob 1"))
        assertTrue(FolderLinkHost.sanitizeId("../x").matches(Regex("[a-z0-9._-]+")))
        assertFalse(FolderLinkHost.sanitizeId("../x").contains("/"))
    }
}
