package com.esrrhs.wifichat.data

/**
 * Parses and builds WiFiChat invite links without depending on android.net.Uri
 * so JVM unit tests can exercise the same logic as the app.
 *
 * Room encryption keys always live in the URL fragment (`#key=...`) so they are
 * not sent to a server as a query parameter. Optional TCP carrier fields use the
 * query string. A bare room-key string remains a valid paste target.
 *
 * Examples:
 * - `wifichat://join#key=abcd...`
 * - `wifichat://join?server=host:7480&room=lobby&token=admit#key=abcd...`
 * - `http(s)://host:7480/r/lobby#key=abcd...`
 */
data class InviteLink(
    val key: String,
    val server: String? = null,
    val room: String? = null,
    val token: String? = null,
    val transport: String? = null,
) {
    fun isEmpty(): Boolean = key.isBlank()

    companion object {
        const val SCHEME = "wifichat"
        const val HOST_JOIN = "join"

        fun parse(raw: String?): InviteLink? {
            val text = raw?.trim().orEmpty()
            if (text.isEmpty()) return null
            if (!text.contains("://") && !text.contains('#') && !text.contains('?')) {
                return InviteLink(key = text)
            }

            val hash = text.indexOf('#')
            val beforeHash = if (hash >= 0) text.substring(0, hash) else text
            val fragment = if (hash >= 0) text.substring(hash + 1) else ""
            val fragParams = parseParams(fragment)

            val q = beforeHash.indexOf('?')
            val pathPart = if (q >= 0) beforeHash.substring(0, q) else beforeHash
            val query = if (q >= 0) beforeHash.substring(q + 1) else ""
            val queryParams = parseParams(query)

            val key = fragParams["key"]
                ?: queryParams["key"] // tolerate mistaken query keys; prefer fragment
                ?: if (!text.contains("://")) text else ""
            if (key.isBlank()) return null

            var server = queryParams["server"] ?: queryParams["tcp"]
            var room = queryParams["room"]
            val token = queryParams["token"]
            var transport = queryParams["transport"]

            // http(s)://host:port/r/<room>
            val schemeHost = Regex("""^(https?)://([^/?#]+)(/.*)?$""", RegexOption.IGNORE_CASE)
                .matchEntire(pathPart)
            if (schemeHost != null) {
                val hostPort = schemeHost.groupValues[2]
                val path = schemeHost.groupValues[3]
                if (server.isNullOrBlank()) server = hostPort
                if (room.isNullOrBlank()) {
                    val m = Regex("""/r/([^/]+)""").find(path)
                    if (m != null) room = decode(m.groupValues[1])
                }
                if (transport.isNullOrBlank()) transport = ChatPrefs.TRANSPORT_TCP
            }

            if (transport.isNullOrBlank() && !server.isNullOrBlank()) {
                transport = ChatPrefs.TRANSPORT_TCP
            }

            return InviteLink(
                key = decode(key),
                server = server?.let { decode(it) },
                room = room?.let { decode(it) },
                token = token?.let { decode(it) },
                transport = transport,
            )
        }

        fun build(
            key: String,
            server: String? = null,
            room: String? = null,
            token: String? = null,
            transport: String? = null,
        ): String {
            val useTcp = transport == ChatPrefs.TRANSPORT_TCP || !server.isNullOrBlank()
            val q = mutableListOf<String>()
            if (useTcp) {
                q += "transport=${encode(ChatPrefs.TRANSPORT_TCP)}"
                if (!server.isNullOrBlank()) q += "server=${encode(server)}"
                if (!room.isNullOrBlank()) q += "room=${encode(room)}"
                if (!token.isNullOrBlank()) q += "token=${encode(token)}"
            }
            val base = if (q.isEmpty()) {
                "$SCHEME://$HOST_JOIN"
            } else {
                "$SCHEME://$HOST_JOIN?" + q.joinToString("&")
            }
            return "$base#key=${encode(key)}"
        }

        private fun parseParams(raw: String): Map<String, String> {
            if (raw.isBlank()) return emptyMap()
            // Support a bare fragment value as the key.
            if ('=' !in raw && '&' !in raw) return mapOf("key" to raw)
            return raw.split('&').mapNotNull { part ->
                val i = part.indexOf('=')
                if (i <= 0) null else part.substring(0, i) to part.substring(i + 1)
            }.toMap()
        }

        private fun encode(s: String): String = buildString(s.length * 2) {
            for (ch in s) {
                when {
                    ch.isLetterOrDigit() || ch == '-' || ch == '_' || ch == '.' || ch == '~' -> append(ch)
                    else -> append('%').append(ch.code.toString(16).uppercase().padStart(2, '0'))
                }
            }
        }

        private fun decode(s: String): String {
            val out = StringBuilder(s.length)
            var i = 0
            while (i < s.length) {
                val c = s[i]
                if (c == '%' && i + 2 < s.length) {
                    val hex = s.substring(i + 1, i + 3)
                    val v = hex.toIntOrNull(16)
                    if (v != null) {
                        out.append(v.toChar())
                        i += 3
                        continue
                    }
                }
                if (c == '+') out.append(' ') else out.append(c)
                i++
            }
            return out.toString()
        }
    }
}
