package com.esrrhs.wifichat.data

import org.json.JSONArray
import org.json.JSONObject

internal object ChatHistoryCodec {
    fun encode(entries: List<HistoryEntry>): String {
        val array = JSONArray()
        entries.forEach { entry ->
            array.put(
                JSONObject().apply {
                    put("id", entry.id)
                    put("kind", entry.kind)
                    put("nick", entry.nick)
                    put("peerId", entry.peerId)
                    put("text", entry.text)
                    put("direct", entry.direct)
                    put("micro", entry.micro)
                    put("openChannel", entry.openChannel)
                    put("mine", entry.mine)
                    put("targetPeer", entry.targetPeer)
                    put("path", entry.path)
                    put("size", entry.size)
                    put("timeMs", entry.timeMs)
                },
            )
        }
        return array.toString()
    }

    fun decode(text: String): List<HistoryEntry> {
        val array = JSONArray(text)
        return buildList {
            for (i in 0 until array.length()) {
                val item = array.getJSONObject(i)
                add(
                    HistoryEntry(
                        id = item.optLong("id"),
                        kind = item.optString("kind"),
                        nick = item.optString("nick"),
                        peerId = item.optString("peerId"),
                        text = item.optString("text"),
                        direct = item.optBoolean("direct"),
                        micro = item.optBoolean("micro"),
                        openChannel = item.optBoolean("openChannel", true),
                        mine = item.optBoolean("mine"),
                        targetPeer = item.optString("targetPeer"),
                        path = item.optString("path"),
                        size = item.optLong("size"),
                        timeMs = item.optLong("timeMs"),
                    ),
                )
            }
        }.takeLast(ChatHistoryStore.MAX_ENTRIES)
    }
}
