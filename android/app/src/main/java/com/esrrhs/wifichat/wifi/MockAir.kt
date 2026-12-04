package com.esrrhs.wifichat.wifi

/**
 * Process-wide mock-radio switch. Debug / emulator only: set from a launch
 * intent (`--ez mock true`) so WifiChatService uses [MockLinkHost] instead of
 * Wi-Fi Aware or SoftAP. Not a persisted production setting.
 */
object MockAir {
    const val DEFAULT_HOST = "127.0.0.1"
    const val DEFAULT_PORT = 17831
    const val DEFAULT_ADDR = "$DEFAULT_HOST:$DEFAULT_PORT"
    const val DEFAULT_DIR = "/data/local/tmp/wifichat-air"
    const val FRAME_LEN = 255
    const val DEFAULT_SIGNAL = -55
    const val DEFAULT_CHANNEL = 0

    @Volatile var enabled: Boolean = false
        private set

    @Volatile var broker: String = DEFAULT_ADDR
        private set

    /**
     * When non-null, [com.esrrhs.wifichat.wifi.FolderLinkHost] is used
     * (shared folder) instead of the TCP broker. This is the two-emulator path.
     */
    @Volatile var dir: String? = null
        private set

    /** Stable filename inside [dir] (peer id). */
    @Volatile var peerId: String? = null
        private set

    /** Optional nick/key applied from the launch intent before the service starts. */
    @Volatile var nick: String? = null
        private set

    @Volatile var key: String? = null
        private set

    /** Optional public-chat text to send once the mock link is up. */
    @Volatile var pendingSend: String? = null

    fun enable(
        brokerAddr: String? = null,
        nick: String? = null,
        key: String? = null,
        pendingSend: String? = null,
        dir: String? = null,
        peerId: String? = null,
    ) {
        enabled = true
        val addr = brokerAddr?.trim().orEmpty()
        broker = if (addr.isEmpty()) DEFAULT_ADDR else addr
        // A non-empty mock_dir selects the shared-folder transport; an explicit
        // empty string (or omitted extra) falls back to the TCP broker.
        val trimmedDir = dir?.trim()
        if (trimmedDir != null) {
            this.dir = trimmedDir.ifEmpty { null }
        }
        if (!peerId.isNullOrBlank()) this.peerId = peerId.trim()
        else if (this.peerId.isNullOrBlank() && !nick.isNullOrBlank()) this.peerId = nick.trim()
        if (!nick.isNullOrBlank()) this.nick = nick.trim()
        if (key != null) this.key = key
        if (!pendingSend.isNullOrBlank()) this.pendingSend = pendingSend
    }

    fun disable() {
        enabled = false
        pendingSend = null
    }

    fun parseAddr(addr: String): Pair<String, Int> {
        val raw = addr.trim().ifEmpty { DEFAULT_ADDR }
        val host: String
        val port: Int
        if (raw.startsWith("[")) {
            val end = raw.indexOf(']')
            host = if (end > 1) raw.substring(1, end) else DEFAULT_HOST
            val after = if (end >= 0 && end + 1 < raw.length && raw[end + 1] == ':') {
                raw.substring(end + 2)
            } else {
                ""
            }
            port = after.toIntOrNull() ?: DEFAULT_PORT
        } else {
            val idx = raw.lastIndexOf(':')
            if (idx > 0) {
                host = raw.substring(0, idx).ifEmpty { DEFAULT_HOST }
                port = raw.substring(idx + 1).toIntOrNull() ?: DEFAULT_PORT
            } else {
                host = raw
                port = DEFAULT_PORT
            }
        }
        return host to port
    }
}
