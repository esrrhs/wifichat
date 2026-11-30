package com.esrrhs.wifichat.data

internal object ChatHistoryCodec {
    fun encode(entries: List<HistoryEntry>): String = buildString {
        append('[')
        entries.forEachIndexed { index, entry ->
            if (index > 0) append(',')
            append('{')
            field("id", entry.id.toString(), first = true)
            field("kind", jsonString(entry.kind))
            field("nick", jsonString(entry.nick))
            field("peerId", jsonString(entry.peerId))
            field("text", jsonString(entry.text))
            field("direct", entry.direct.toString())
            field("micro", entry.micro.toString())
            field("openChannel", entry.openChannel.toString())
            field("mine", entry.mine.toString())
            field("targetPeer", jsonString(entry.targetPeer))
            field("path", jsonString(entry.path))
            field("size", entry.size.toString())
            field("timeMs", entry.timeMs.toString())
            append('}')
        }
        append(']')
    }

    fun decode(text: String): List<HistoryEntry> {
        val parser = Parser(text)
        val entries = parser.parseArray()
        parser.skipSpace()
        if (!parser.eof()) error("trailing data in chat history")
        return entries.takeLast(ChatHistoryStore.MAX_ENTRIES)
    }

    private fun StringBuilder.field(name: String, value: String, first: Boolean = false) {
        if (!first) append(',')
        append(jsonString(name)).append(':').append(value)
    }

    private fun jsonString(value: String): String = buildString {
        append('"')
        value.forEach { ch ->
            when (ch) {
                '"' -> append("\\\"")
                '\\' -> append("\\\\")
                '\b' -> append("\\b")
                '\u000C' -> append("\\f")
                '\n' -> append("\\n")
                '\r' -> append("\\r")
                '\t' -> append("\\t")
                else -> if (ch.code < 0x20) append("\\u%04x".format(ch.code)) else append(ch)
            }
        }
        append('"')
    }

    private class Parser(private val text: String) {
        private var index = 0

        fun eof() = index >= text.length

        fun parseArray(): List<HistoryEntry> {
            skipSpace()
            expect('[')
            skipSpace()
            if (peek(']')) {
                index++
                return emptyList()
            }
            val out = ArrayList<HistoryEntry>()
            while (true) {
                out += parseObject()
                skipSpace()
                when {
                    peek(',') -> {
                        index++
                        skipSpace()
                    }
                    peek(']') -> {
                        index++
                        break
                    }
                    else -> error("expected ',' or ']'")
                }
            }
            return out
        }

        private fun parseObject(): HistoryEntry {
            expect('{')
            val fields = HashMap<String, String>()
            skipSpace()
            if (!peek('}')) {
                while (true) {
                    val key = parseString()
                    skipSpace()
                    expect(':')
                    skipSpace()
                    fields[key] = parseValue()
                    skipSpace()
                    when {
                        peek(',') -> {
                            index++
                            skipSpace()
                        }
                        peek('}') -> break
                        else -> error("expected ',' or '}'")
                    }
                }
            }
            expect('}')
            return HistoryEntry(
                id = fields["id"]?.toLongOrNull() ?: 0L,
                kind = fields["kind"].orEmpty(),
                nick = fields["nick"].orEmpty(),
                peerId = fields["peerId"].orEmpty(),
                text = fields["text"].orEmpty(),
                direct = fields["direct"] == "true",
                micro = fields["micro"] == "true",
                openChannel = fields["openChannel"] != "false",
                mine = fields["mine"] == "true",
                targetPeer = fields["targetPeer"].orEmpty(),
                path = fields["path"].orEmpty(),
                size = fields["size"]?.toLongOrNull() ?: 0L,
                timeMs = fields["timeMs"]?.toLongOrNull() ?: 0L,
            )
        }

        private fun parseValue(): String {
            return when (val ch = current()) {
                '"' -> parseString()
                't' -> literal("true")
                'f' -> literal("false")
                'n' -> literal("null")
                else -> parseNumber(ch)
            }
        }

        private fun parseNumber(first: Char): String {
            if (first != '-' && first !in '0'..'9') error("expected value")
            val start = index
            index++
            while (!eof() && current() in "-0123456789.eE+") index++
            return text.substring(start, index)
        }

        private fun literal(value: String): String {
            if (!text.startsWith(value, index)) error("expected $value")
            index += value.length
            return value
        }

        private fun parseString(): String = buildString {
            expect('"')
            while (!eof()) {
                when (val ch = text[index++]) {
                    '"' -> return@buildString
                    '\\' -> {
                        if (eof()) error("truncated escape")
                        append(
                            when (val escaped = text[index++]) {
                                '"', '\\', '/' -> escaped
                                'b' -> '\b'
                                'f' -> '\u000C'
                                'n' -> '\n'
                                'r' -> '\r'
                                't' -> '\t'
                                'u' -> {
                                    if (index + 4 > text.length) error("truncated unicode escape")
                                    val hex = text.substring(index, index + 4)
                                    index += 4
                                    hex.toInt(16).toChar()
                                }
                                else -> error("invalid escape")
                            },
                        )
                    }
                    else -> append(ch)
                }
            }
            error("unterminated string")
        }

        fun skipSpace() {
            while (!eof() && current().isWhitespace()) index++
        }

        private fun expect(ch: Char) {
            skipSpace()
            if (eof() || text[index] != ch) error("expected '$ch'")
            index++
        }

        private fun peek(ch: Char) = !eof() && text[index] == ch

        private fun current() = text[index]
    }
}
