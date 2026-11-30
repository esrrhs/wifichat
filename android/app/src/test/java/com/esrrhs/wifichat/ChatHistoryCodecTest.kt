package com.esrrhs.wifichat

import com.esrrhs.wifichat.data.ChatHistoryCodec
import com.esrrhs.wifichat.data.HistoryEntry
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class ChatHistoryCodecTest {
    @Test
    fun roundTripPreservesMessageAndFileMetadata() {
        val entries = listOf(
            HistoryEntry(
                id = 7,
                kind = "CHAT",
                nick = "alice",
                peerId = "abcd1234",
                text = "hello \"air\"\nnext",
                direct = true,
                micro = false,
                openChannel = false,
                mine = false,
                targetPeer = "abcd",
                path = "",
                size = 0,
                timeMs = 1234,
            ),
            HistoryEntry(
                id = 8,
                kind = "FILE",
                nick = "bob",
                peerId = "efgh5678",
                text = "photo.bin",
                direct = false,
                micro = false,
                openChannel = true,
                mine = true,
                targetPeer = "",
                path = "/data/user/0/com.esrrhs.wifichat/cache/photo.bin",
                size = 5L * 1024 * 1024 * 1024,
                timeMs = 2345,
            ),
        )

        val decoded = ChatHistoryCodec.decode(ChatHistoryCodec.encode(entries))

        assertEquals(entries, decoded)
        assertTrue(decoded[1].size > Int.MAX_VALUE)
        assertFalse(decoded[0].openChannel)
    }

    @Test
    fun decodeKeepsOnlyRecentEntries() {
        val entries = (1L..505L).map {
            HistoryEntry(
                id = it,
                kind = "CHAT",
                nick = "",
                peerId = "",
                text = "$it",
                direct = false,
                micro = false,
                openChannel = true,
                mine = false,
                targetPeer = "",
                path = "",
                size = 0,
                timeMs = it,
            )
        }

        val decoded = ChatHistoryCodec.decode(ChatHistoryCodec.encode(entries))

        assertEquals(500, decoded.size)
        assertEquals(6L, decoded.first().id)
        assertEquals(505L, decoded.last().id)
    }
}
