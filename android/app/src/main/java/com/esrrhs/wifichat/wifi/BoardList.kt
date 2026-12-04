package com.esrrhs.wifichat.wifi

import org.json.JSONArray
import org.json.JSONObject
import java.nio.charset.StandardCharsets

/** Shared JSON shape for the in-app board list tab. */
object BoardList {
    data class Item(
        val id: String,
        val bssid: String = "",
        val ssid: String,
        val hex: String,
        val signal: Int = 0,
        val channel: Int = 0,
        val rev: Long = 0,
        val own: Boolean = false,
        val decoded: Boolean = false,
    )

    fun hex(payload: String): String {
        val b = payload.toByteArray(StandardCharsets.ISO_8859_1)
        return b.joinToString("") { "%02x".format(it) }
    }

    fun json(items: List<Item>): String {
        val arr = JSONArray()
        for (it in items) {
            arr.put(
                JSONObject()
                    .put("id", it.id)
                    .put("bssid", it.bssid)
                    .put("ssid", it.ssid)
                    .put("hex", it.hex)
                    .put("signal", it.signal)
                    .put("channel", it.channel)
                    .put("rev", it.rev)
                    .put("own", it.own)
                    .put("decoded", it.decoded),
            )
        }
        return arr.toString()
    }

    fun fromScan(ownSsid: String?, ownId: String, scanJson: String): String {
        val items = mutableListOf<Item>()
        if (!ownSsid.isNullOrEmpty()) {
            items.add(Item(id = ownId, bssid = ownId, ssid = ownSsid, hex = hex(ownSsid), own = true))
        }
        runCatching {
            val arr = JSONArray(scanJson)
            for (i in 0 until arr.length()) {
                val o = arr.getJSONObject(i)
                val ssid = o.optString("ssid")
                if (ssid.isEmpty() || ssid == ownSsid) continue
                val bssid = o.optString("bssid").ifBlank { "scan-$i" }
                items.add(
                    Item(
                        id = bssid,
                        bssid = bssid,
                        ssid = ssid,
                        hex = hex(ssid),
                        signal = o.optInt("signal"),
                        channel = o.optInt("channel"),
                    ),
                )
            }
        }
        return json(items)
    }
}
