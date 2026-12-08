package com.esrrhs.wifichat.service

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import android.os.IBinder
import android.util.Log
import androidx.core.app.NotificationCompat
import com.esrrhs.wifichat.MainActivity
import com.esrrhs.wifichat.R
import com.esrrhs.wifichat.data.ChatHistoryStore
import com.esrrhs.wifichat.data.UserPrefs
import com.esrrhs.wifichat.ui.TransferFormat
import com.esrrhs.wifichat.data.HistoryEntry
import com.esrrhs.wifichat.wifi.AndroidWifiHost
import com.esrrhs.wifichat.wifi.LinkHost
import com.esrrhs.wifichat.wifi.MockAir
import com.esrrhs.wifichat.wifi.FolderLinkHost
import com.esrrhs.wifichat.wifi.MockLinkHost
import com.esrrhs.wifichat.wifi.TcpLinkHost
import com.esrrhs.wifichat.wifi.BoardList
import com.esrrhs.wifichat.wifi.WifiAwareHost
import com.esrrhs.wifichat.wifi.PrivilegeShell
import com.esrrhs.wifichat.wifi.ShizukuShell
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import org.json.JSONObject
import wifichat.wifichat.EventListener
import wifichat.wifichat.Session
import wifichat.wifichat.SessionConfig
import java.io.File
import java.util.concurrent.atomic.AtomicReference

class WifiChatService : Service() {

    data class ChatLine(
        val id: Long,
        val kind: Kind,
        val nick: String = "",
        val peerId: String = "",
        val text: String = "",
        val direct: Boolean = false,
        val micro: Boolean = false,
        val isOpenChannel: Boolean = false,
        val isMine: Boolean = false,
        val targetPeer: String = "",
        val path: String = "",
        val size: Long = 0,
        val timeMs: Long = System.currentTimeMillis(),
        val doneGens: Long = 0,
        val totalGens: Long = 0,
        val bytes: Long = 0,
        val totalBytes: Long = 0,
        val bytesPerSec: Double = 0.0,
        val complete: Boolean = false,
    ) {
        enum class Kind { CHAT, FILE, SYSTEM, PROGRESS }
    }

    data class BoardRow(
        val id: String,
        val hex: String,
        val ssid: String = "",
        val rev: Long = 0,
        val own: Boolean = false,
        val signal: Int = 0,
        val updatedAt: Long = System.currentTimeMillis(),
    )

    data class PeerRow(
        val nick: String,
        val peerId: String,
        val sas: String,
        val signal: Int,
        val ageMs: Long = 0,
    )

    data class LinkState(
        val running: Boolean = false,
        val identityNick: String = "",
        val identityPeerId: String = "",
        val canTransmit: Boolean = false,
        val rxOnly: Boolean = false,
        val stealth: Boolean = false,
        // Chat is always encrypted: there is no unencrypted public channel.
        val openChannel: Boolean = false,
        val encrypted: Boolean = false,
        val roomKey: String = "",
        val keyTag: String = "",
        val peerCount: Int = 0,
        val txFrames: Long = 0,
        val rxFrames: Long = 0,
        val ssids: List<String> = emptyList(),
        val statusText: String = "Idle",
        val sending: Boolean = false,
        val canRetryFile: Boolean = false,
        val mocked: Boolean = false,
        val transport: String = "wifi",
        val tcpServer: String = "",
        val tcpRoom: String = "",
        val tcpToken: String = "",
        val tcpTLS: Boolean = false,
        val boards: List<BoardRow> = emptyList(),
        val transferDirection: String = "",
        val transferLabel: String = "",
        val transferBytes: Long = 0,
        val transferTotalBytes: Long = 0,
        val transferBytesPerSec: Double = 0.0,
        val transferComplete: Boolean = true,
    )

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private var startJob: Job? = null
    private var watchJob: Job? = null
    private val hostRef = AtomicReference<LinkHost?>(null)
    private val sessionRef = AtomicReference<Session?>(null)
    private val history by lazy { ChatHistoryStore(applicationContext) }

    private val _state = MutableStateFlow(LinkState())
    val state: StateFlow<LinkState> = _state.asStateFlow()

    private val _messages = MutableStateFlow<List<ChatLine>>(emptyList())
    val messages: StateFlow<List<ChatLine>> = _messages.asStateFlow()

    private val _peers = MutableStateFlow<List<PeerRow>>(emptyList())
    val peers: StateFlow<List<PeerRow>> = _peers.asStateFlow()

    private val _toast = MutableSharedFlow<String>(extraBufferCapacity = 8)
    val toast: SharedFlow<String> = _toast.asSharedFlow()

    private var lineSeq = 0L
    private var lastFilePath: String? = null
    private var lastFilePeer: String? = null
    private var pendingFileLineId: Long? = null

    private val listener = object : EventListener {
        override fun onChat(
            nick: String?,
            peerID: String?,
            text: String?,
            direct: Boolean,
            micro: Boolean,
            unixMs: Long,
        ) {
            append(
                ChatLine(
                    id = nextId(),
                    kind = ChatLine.Kind.CHAT,
                    nick = nick.orEmpty(),
                    peerId = peerID.orEmpty(),
                    text = text.orEmpty(),
                    direct = direct,
                    micro = micro,
                    isOpenChannel = _state.value.openChannel,
                    targetPeer = if (direct) peerID.orEmpty() else "",
                    timeMs = if (unixMs > 0) unixMs else System.currentTimeMillis(),
                ),
            )
            refreshStatus()
        }

        override fun onFile(
            nick: String?,
            peerID: String?,
            fileName: String?,
            savedPath: String?,
            sha256: String?,
            size: Long,
            direct: Boolean,
        ) {
            upsertFileLine(
                ChatLine(
                    id = nextId(),
                    kind = ChatLine.Kind.FILE,
                    nick = nick.orEmpty(),
                    peerId = peerID.orEmpty(),
                    text = fileName.orEmpty(),
                    path = savedPath.orEmpty(),
                    size = size,
                    bytes = size,
                    totalBytes = size,
                    complete = true,
                    direct = direct,
                    isOpenChannel = _state.value.openChannel,
                    targetPeer = if (direct) peerID.orEmpty() else "",
                ),
                incoming = true,
            )
            clearTransferIfMatching("file:" + fileName.orEmpty())
            refreshStatus()
        }

        override fun onPeer(nick: String?, peerID: String?, sas: String?, signal: Long) {
            refreshPeers()
            refreshStatus()
        }

        override fun onPeerLost(nick: String?, peerID: String?) {
            refreshPeers()
            refreshStatus()
        }

        override fun onProgress(
            direction: String?,
            label: String?,
            doneGens: Long,
            totalGens: Long,
            bytes: Long,
            totalBytes: Long,
            bps: Double,
            complete: Boolean,
        ) {
            val dir = direction.orEmpty()
            val name = label.orEmpty()
            val txDone = complete && dir.equals("tx", ignoreCase = true)
            _state.value = _state.value.copy(
                transferDirection = dir,
                transferLabel = name,
                transferBytes = bytes,
                transferTotalBytes = totalBytes,
                transferBytesPerSec = bps,
                transferComplete = complete,
                sending = if (txDone) false else _state.value.sending,
            )
            val msg = "%s %s".format(dir.uppercase(), name)
            append(
                ChatLine(
                    id = nextId(),
                    kind = ChatLine.Kind.PROGRESS,
                    text = msg,
                    doneGens = doneGens,
                    totalGens = totalGens,
                    bytes = bytes,
                    totalBytes = totalBytes,
                    bytesPerSec = bps,
                    complete = complete,
                    isOpenChannel = _state.value.openChannel,
                    direct = !lastFilePeer.isNullOrBlank() && dir.equals("tx", ignoreCase = true),
                    targetPeer = if (dir.equals("tx", ignoreCase = true)) lastFilePeer.orEmpty() else "",
                ),
                coalesceProgress = true,
            )
            applyProgressToFileLine(name, bytes, totalBytes, bps, complete, incoming = dir.equals("rx", ignoreCase = true))
        }

        override fun onEvent(msg: String?) {
            append(
                ChatLine(
                    id = nextId(),
                    kind = ChatLine.Kind.SYSTEM,
                    text = msg.orEmpty(),
                ),
            )
            refreshStatus()
        }
    }

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        instance = this
        val restored = history.load().map { it.toChatLine() }
        _messages.value = restored
        lineSeq = restored.maxOfOrNull { it.id } ?: 0L
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        when (intent?.action) {
            ACTION_STOP -> {
                startJob?.cancel()
                scope.launch {
                    stopLink()
                    stopSelf()
                }
                return START_NOT_STICKY
            }
            ACTION_START -> {
                val nick = intent.getStringExtra(EXTRA_NICK).orEmpty()
                val key = intent.getStringExtra(EXTRA_KEY).orEmpty()
                val stealth = intent.getBooleanExtra(EXTRA_STEALTH, false)
                val rxOnly = intent.getBooleanExtra(EXTRA_RX_ONLY, false)
                val prefix = intent.getStringExtra(EXTRA_PREFIX).orEmpty()
                val transport = intent.getStringExtra(EXTRA_TRANSPORT).orEmpty().ifBlank { "wifi" }
                val tcpServer = intent.getStringExtra(EXTRA_TCP_SERVER).orEmpty()
                val tcpRoom = intent.getStringExtra(EXTRA_TCP_ROOM).orEmpty().ifBlank { "lobby" }
                val tcpToken = intent.getStringExtra(EXTRA_TCP_TOKEN).orEmpty()
                val tcpTLS = intent.getBooleanExtra(EXTRA_TCP_TLS, false)
                val tcpTLSInsecure = intent.getBooleanExtra(EXTRA_TCP_TLS_INSECURE, true)
                if (intent.getBooleanExtra(EXTRA_MOCK, MockAir.enabled)) {
                    MockAir.enable(
                        brokerAddr = intent.getStringExtra(EXTRA_MOCK_BROKER) ?: MockAir.broker,
                        dir = intent.getStringExtra(EXTRA_MOCK_DIR),
                        peerId = intent.getStringExtra(EXTRA_MOCK_ID),
                    )
                }
                startJob?.cancel()
                startJob = scope.launch {
                    startLink(nick, key, stealth, rxOnly, prefix, transport, tcpServer, tcpRoom, tcpToken, tcpTLS, tcpTLSInsecure)
                }
            }
            ACTION_SEND, ACTION_MOCK_SEND -> {
                // ACTION_SEND is the adb/CI hook for any transport (Wi-Fi, TCP, mock).
                // ACTION_MOCK_SEND stays for the existing mock-radio emulator script.
                if (intent.action == ACTION_SEND || MockAir.enabled || _state.value.mocked) {
                    val text = intent.getStringExtra(EXTRA_TEXT).orEmpty()
                    if (text.isNotBlank()) sendText(text)
                }
            }
            ACTION_MOCK_SEND_FILE -> {
                if (MockAir.enabled || _state.value.mocked) {
                    val path = intent.getStringExtra(EXTRA_FILE).orEmpty()
                    val peer = intent.getStringExtra(EXTRA_PEER)?.ifBlank { null }
                    if (path.isNotBlank()) sendFile(path, peer)
                }
            }
        }
        return START_NOT_STICKY
    }

    override fun onDestroy() {
        runCatching { sessionRef.getAndSet(null)?.stop() }
        runCatching { hostRef.getAndSet(null)?.close() }
        ShizukuShell.unbind()
        instance = null
        scope.cancel()
        super.onDestroy()
    }

    private suspend fun startLink(
        nick: String,
        key: String,
        stealth: Boolean,
        rxOnlyIn: Boolean,
        prefix: String,
        transport: String = "wifi",
        tcpServer: String = "",
        tcpRoom: String = "lobby",
        tcpToken: String = "",
        tcpTLS: Boolean = false,
        tcpTLSInsecure: Boolean = true,
    ) {
        stopLink()
        try {
            val mock = MockAir.enabled
            val useTcp = !mock && transport == "tcp"
            // Wi-Fi Aware needs neither root nor a shell, and it is the only transmit path
            // Android 17 still allows — don't pay for an ADB handshake when it is available.
            val aware = !mock && !useTcp && WifiAwareHost.isSupported(this@WifiChatService)
            if (!mock && !useTcp && !aware) {
                // Prefer embedded ADB; fall back to external Shizuku if present.
                val adbReady = withContext(Dispatchers.IO) { PrivilegeShell.ensureReady() }
                if (!adbReady) {
                    withContext(Dispatchers.IO) {
                        runCatching { ShizukuShell.ensureBound() }
                    }
                }
            }
            val (host, _, rxOnly, session, idJson) = withContext(Dispatchers.Default) {
                val h: LinkHost = when {
                    mock && !MockAir.dir.isNullOrBlank() -> {
                        val id = MockAir.peerId?.takeIf { it.isNotBlank() }
                            ?: MockAir.nick?.takeIf { it.isNotBlank() }
                            ?: FolderLinkHost.newPeerId()
                        FolderLinkHost(java.io.File(MockAir.dir!!), id)
                    }
                    mock -> MockLinkHost(MockAir.broker)
                    useTcp -> TcpLinkHost(
                        addr = tcpServer.ifBlank { "127.0.0.1:7480" },
                        room = tcpRoom.ifBlank { "lobby" },
                        joinToken = tcpToken,
                        useTLS = tcpTLS,
                        tlsInsecure = tcpTLSInsecure,
                    )
                    aware -> WifiAwareHost(this@WifiChatService)
                    else -> AndroidWifiHost(this@WifiChatService)
                }
                hostRef.set(h)
                val b = PrivilegeShell.backend()
                var rx = rxOnlyIn
                if (mock) {
                    rx = rxOnlyIn
                    val mockDesc = if (!MockAir.dir.isNullOrBlank()) {
                        "Mock radio — shared folder ${MockAir.dir}, ${h.frameLen()} B frames. " +
                            "Each app writes only its own file."
                    } else {
                        "Mock radio — TCP relay at ${MockAir.broker}, ${h.frameLen()} B frames. " +
                            "Not a real Wi-Fi link."
                    }
                    append(
                        ChatLine(
                            id = nextId(),
                            kind = ChatLine.Kind.SYSTEM,
                            text = mockDesc,
                        ),
                    )
                } else if (!rx && !h.canTransmit()) {
                    rx = true
                    append(
                        ChatLine(
                            id = nextId(),
                            kind = ChatLine.Kind.SYSTEM,
                            text = "No transmit path — RX-only. Wi-Fi Aware is unavailable on this device.",
                        ),
                    )
                } else if (!rx && !aware) {
                    append(
                        ChatLine(
                            id = nextId(),
                            kind = ChatLine.Kind.SYSTEM,
                            text = when (b) {
                                PrivilegeShell.Backend.ADB -> "Embedded ADB shell ready — SoftAP TX + privileged scan enabled."
                                PrivilegeShell.Backend.SHIZUKU -> "Shizuku shell ready — SoftAP TX + privileged scan enabled."
                                PrivilegeShell.Backend.NONE -> "SoftAP TX enabled."
                            },
                        ),
                    )
                }

                val downloadDir = File(filesDir, "downloads").apply { mkdirs() }.absolutePath
                val cfg = SessionConfig().also {
                    it.setNick(nick)
                    it.setKey(key)
                    it.setStealth(stealth)
                    it.setRXOnly(rx)
                    it.setPrefix(prefix)
                    it.setDownloadDir(downloadDir)
                    it.setFrameLen(h.frameLen().toLong())
                    it.setNoDecoy(aware || mock || useTcp)
                }

                val s = Session(h, cfg, listener)
                sessionRef.set(s)
                s.start()
                val id = JSONObject(s.identityJSON())
                if (useTcp) {
                    val tcpHost = h as? TcpLinkHost
                    append(
                        ChatLine(
                            id = nextId(),
                            kind = ChatLine.Kind.SYSTEM,
                            text = "TCP board server ${tcpServer.ifBlank { "127.0.0.1:7480" }} room ${tcpRoom.ifBlank { "lobby" }} — " +
                                "${h.frameLen()} B frames, writers ${tcpHost?.members() ?: 0}/${tcpHost?.maxMembers() ?: 0}.",
                        ),
                    )
                }
                if (aware && !rx) {
                    // Report what the engine actually negotiated, not what we asked for.
                    val payload = runCatching {
                        JSONObject(s.statusJSON()).optInt("rawPerSsid")
                    }.getOrDefault(0)
                    append(
                        ChatLine(
                            id = nextId(),
                            kind = ChatLine.Kind.SYSTEM,
                            text = if (payload > 0) {
                                "Wi-Fi Aware link — $payload B payload per ${h.frameLen()} B frame " +
                                    "(no developer options, no pairing)."
                            } else {
                                "Wi-Fi Aware link — TX/RX over NAN publish/subscribe."
                            },
                        ),
                    )
                }
                StartResult(h, b, rx, s, id)
            }

            // The Go session always runs with a non-empty 128-bit room key. If
            // the platform had none saved, the session generated one; persist
            // it so restarts stay in the same encrypted room.
            val activeKey = runCatching { session.roomKey() }.getOrDefault(key)
            if (key.isBlank() && activeKey.isNotBlank()) {
                scope.launch(Dispatchers.IO) {
                    runCatching {
                        UserPrefs(this@WifiChatService).update { p ->
                            if (p.key.isBlank()) p.copy(key = activeKey) else p
                        }
                    }
                }
            }
            _state.value = _state.value.copy(
                running = true,
                identityNick = idJson.optString("nick"),
                identityPeerId = idJson.optString("peerId"),
                canTransmit = withContext(Dispatchers.IO) { host.canTransmit() } && !rxOnly,
                rxOnly = rxOnly,
                stealth = stealth,
                openChannel = false,
                encrypted = activeKey.isNotBlank(),
                roomKey = activeKey,
                keyTag = activeKey.take(6),
                statusText = when {
                    rxOnly -> "Listening (RX-only)"
                    mock -> "On air (mock)"
                    useTcp -> "On air (TCP)"
                    else -> "On air"
                },
                mocked = mock,
                transport = if (useTcp) "tcp" else "wifi",
                tcpServer = if (useTcp) tcpServer else "",
                tcpRoom = if (useTcp) tcpRoom else "",
                tcpToken = if (useTcp) tcpToken else "",
                tcpTLS = useTcp && tcpTLS,
            )
            withContext(Dispatchers.Default) {
                refreshStatus()
                refreshPeers()
                refreshBoards()
            }
            watchJob?.cancel()
            watchJob = scope.launch {
                while (isActive && sessionRef.get() != null) {
                    delay(1_000)
                    withContext(Dispatchers.Default) {
                        refreshPeers()
                        refreshStatus()
                        refreshBoards()
                    }
                }
            }
        } catch (t: Throwable) {
            withContext(Dispatchers.Default) {
                runCatching { sessionRef.getAndSet(null)?.stop() }
                runCatching { hostRef.getAndSet(null)?.close() }
            }
            _state.value = LinkState(statusText = "Start failed")
            append(
                ChatLine(
                    id = nextId(),
                    kind = ChatLine.Kind.SYSTEM,
                    text = "Link start failed: ${t.message ?: t.javaClass.simpleName}",
                ),
            )
        }
    }

    private data class StartResult(
        val host: LinkHost,
        val backend: PrivilegeShell.Backend,
        val rxOnly: Boolean,
        val session: Session,
        val idJson: JSONObject,
    )

    private suspend fun stopLink() {
        watchJob?.cancel()
        watchJob = null
        withContext(Dispatchers.Default) {
            sessionRef.getAndSet(null)?.stop()
        }
        withContext(Dispatchers.IO) {
            hostRef.getAndSet(null)?.close()
        }
        _state.value = LinkState(statusText = "Idle")
    }

    fun sendText(raw: String, directPeer: String? = null) {
        val text = raw.trim()
        if (text.isEmpty()) return
        val session = sessionRef.get() ?: run {
            scope.launch { _toast.emit("Start the link first") }
            return
        }
        scope.launch {
            _state.value = _state.value.copy(sending = true)
            try {
                val isDirect = !directPeer.isNullOrBlank() || text.startsWith("@")
                var resolvedTarget = directPeer.orEmpty()
                withContext(Dispatchers.IO) {
                    if (!directPeer.isNullOrBlank()) {
                        session.sendDirect(directPeer, text)
                    } else if (text.startsWith("@")) {
                        val sp = text.indexOf(' ')
                        if (sp <= 1) throw IllegalArgumentException("Usage: @peer message")
                        resolvedTarget = text.substring(1, sp).trim()
                        val body = text.substring(sp + 1).trim()
                        session.sendDirect(resolvedTarget, body)
                    } else {
                        session.sendText(text)
                    }
                }
                append(
                    ChatLine(
                        id = nextId(),
                        kind = ChatLine.Kind.CHAT,
                        nick = _state.value.identityNick.ifEmpty { "me" },
                        peerId = _state.value.identityPeerId,
                        text = text,
                        direct = isDirect,
                        isOpenChannel = _state.value.openChannel,
                        isMine = true,
                        targetPeer = resolvedTarget,
                    ),
                )
            } catch (t: Throwable) {
                Log.e(TAG, "send failed", t)
                append(
                    ChatLine(
                        id = nextId(),
                        kind = ChatLine.Kind.SYSTEM,
                        text = "Send failed: ${t.message}",
                    ),
                )
            } finally {
                _state.value = _state.value.copy(sending = false)
                refreshStatus()
            }
        }
    }

    fun sendFile(path: String, peer: String? = null) {
        val session = sessionRef.get() ?: return
        val file = File(path)
        val size = if (file.isFile) file.length() else 0L
        lastFilePath = path
        lastFilePeer = peer
        _state.value = _state.value.copy(canRetryFile = file.isFile)
        if (size > TransferFormat.MAX_SEND_BYTES) {
            val msg = "File send failed: ${file.name} is ${TransferFormat.formatBytes(size)}, limit is ${TransferFormat.formatBytes(TransferFormat.MAX_SEND_BYTES)}"
            append(ChatLine(id = nextId(), kind = ChatLine.Kind.SYSTEM, text = msg))
            _toast.tryEmit(msg)
            return
        }
        val lineId = nextId()
        pendingFileLineId = lineId
        append(
            ChatLine(
                id = lineId,
                kind = ChatLine.Kind.FILE,
                nick = _state.value.identityNick.ifEmpty { "me" },
                peerId = _state.value.identityPeerId,
                text = file.name,
                direct = !peer.isNullOrBlank(),
                isOpenChannel = _state.value.openChannel,
                isMine = true,
                targetPeer = peer.orEmpty(),
                path = path,
                size = size,
                bytes = 0,
                totalBytes = size,
                complete = false,
            ),
        )
        scope.launch {
            _state.value = _state.value.copy(
                sending = true,
                transferDirection = "tx",
                transferLabel = "file:" + file.name,
                transferBytes = 0,
                transferTotalBytes = size,
                transferBytesPerSec = 0.0,
                transferComplete = false,
            )
            try {
                withContext(Dispatchers.IO) {
                    if (peer.isNullOrBlank()) session.sendFile(path)
                    else session.sendDirectFile(peer, path)
                }
                updateLine(lineId) { line ->
                    line.copy(complete = true, bytes = size, totalBytes = size)
                }
                val done = _messages.value.firstOrNull { it.id == lineId }
                if (done != null) history.append(done.toHistoryEntry())
            } catch (t: Throwable) {
                updateLine(lineId) { line -> line.copy(complete = true) }
                append(
                    ChatLine(
                        id = nextId(),
                        kind = ChatLine.Kind.SYSTEM,
                        text = "File send failed: ${t.message}",
                    ),
                )
            } finally {
                if (pendingFileLineId == lineId) pendingFileLineId = null
                _state.value = _state.value.copy(sending = false, transferComplete = true)
                refreshStatus()
            }
        }
    }

    fun retryLastFile() {
        val path = lastFilePath ?: return
        if (File(path).isFile) sendFile(path, lastFilePeer)
        else _toast.tryEmit("The last file is no longer available")
    }

    fun rotateIdentity() {
        val session = sessionRef.get() ?: return
        scope.launch {
            try {
                val json = withContext(Dispatchers.Default) { session.rotate() }
                val obj = JSONObject(json)
                _state.value = _state.value.copy(
                    identityNick = obj.optString("nick"),
                    identityPeerId = obj.optString("peerId"),
                )
                append(
                    ChatLine(
                        id = nextId(),
                        kind = ChatLine.Kind.SYSTEM,
                        text = "Rotated identity → ${obj.optString("nick")} (${obj.optString("peerId")})",
                    ),
                )
            } catch (t: Throwable) {
                _toast.emit("Rotate failed: ${t.message}")
            }
        }
    }

    // An empty key would select the engine's fixed-key public open channel.
    // Refuse it: every chat session must stay encrypted.
    fun setRoomKey(key: String) {
        if (key.isBlank()) return
        val session = sessionRef.get() ?: return
        _state.value = _state.value.copy(
            openChannel = false,
            encrypted = true,
            roomKey = key,
            keyTag = key.take(6),
        )
        scope.launch(Dispatchers.Default) {
            session.setKey(key)
        }
    }

    fun rotateRoomKey(): String {
        val session = sessionRef.get() ?: return _state.value.roomKey
        val next = session.rotateRoomKey()
        _state.value = _state.value.copy(
            openChannel = false,
            encrypted = true,
            roomKey = next,
            keyTag = next.take(6),
        )
        return next
    }

    fun setNick(nick: String) {
        val session = sessionRef.get() ?: return
        scope.launch(Dispatchers.Default) {
            val json = session.setNick(nick)
            val obj = JSONObject(json)
            _state.value = _state.value.copy(
                identityNick = obj.optString("nick"),
                identityPeerId = obj.optString("peerId"),
            )
        }
    }

    fun setStealth(on: Boolean) {
        val session = sessionRef.get() ?: return
        _state.value = _state.value.copy(stealth = on)
        scope.launch(Dispatchers.Default) {
            session.setStealth(on)
        }
    }

    private fun refreshBoards() {
        val host = hostRef.get() ?: return
        try {
            val arr = org.json.JSONArray(host.listBoardsJson())
            val rows = buildList {
                for (i in 0 until arr.length()) {
                    val o = arr.getJSONObject(i)
                    val id = o.optString("id").ifBlank { o.optString("bssid") }
                    // The engine mirrors our own carrier slots as self:*; the
                    // board snapshot already has one row per member.
                    if (id.startsWith("self:")) continue
                    add(
                        BoardRow(
                            id = id,
                            hex = o.optString("hex"),
                            ssid = o.optString("ssid"),
                            rev = o.optLong("rev"),
                            own = o.optBoolean("own"),
                            signal = o.optInt("signal"),
                        ),
                    )
                }
            }
            _state.value = _state.value.copy(boards = rows)
        } catch (t: Throwable) {
            Log.w(TAG, "boards parse failed", t)
        }
    }

    private fun refreshStatus() {
        val session = sessionRef.get() ?: return
        try {
            val obj = JSONObject(session.statusJSON())
            val ssidArr = obj.optJSONArray("ssids")
            val ssids = buildList {
                if (ssidArr != null) {
                    for (i in 0 until ssidArr.length()) add(ssidArr.optString(i))
                }
            }
            _state.value = _state.value.copy(
                peerCount = obj.optInt("peers"),
                txFrames = obj.optLong("txFrames"),
                rxFrames = obj.optLong("rxFrames"),
                ssids = ssids,
                openChannel = false,
                encrypted = obj.optBoolean("encrypted", !obj.optBoolean("open")),
                keyTag = obj.optString("keyTag", _state.value.keyTag),
                identityNick = obj.optString("nick", _state.value.identityNick),
                identityPeerId = obj.optString("peerId", _state.value.identityPeerId),
            )
        } catch (t: Throwable) {
            Log.w(TAG, "status parse failed", t)
        }
    }

    private fun refreshPeers() {
        val session = sessionRef.get() ?: return
        try {
            val arr = org.json.JSONArray(session.listPeersJSON())
            val rows = buildList {
                for (i in 0 until arr.length()) {
                    val o = arr.getJSONObject(i)
                    add(
                        PeerRow(
                            nick = o.optString("nick"),
                            peerId = o.optString("peerId"),
                            sas = o.optString("sas"),
                            signal = o.optInt("signal"),
                            ageMs = o.optLong("ageMs"),
                        ),
                    )
                }
            }
            _peers.value = rows
        } catch (t: Throwable) {
            Log.w(TAG, "peers parse failed", t)
        }
    }


    private fun fileLabelName(label: String): String {
        val raw = label.trim()
        return if (raw.startsWith("file:", ignoreCase = true)) raw.substring(5) else raw
    }

    private fun sameFileName(a: String, b: String): Boolean {
        if (a.isBlank() || b.isBlank()) return false
        val left = a.substringAfterLast('/').substringAfterLast('\\')
        val right = b.substringAfterLast('/').substringAfterLast('\\')
        return left.equals(right, ignoreCase = true)
    }

    private fun updateLine(id: Long, transform: (ChatLine) -> ChatLine) {
        _messages.update { prev ->
            val idx = prev.indexOfFirst { it.id == id }
            if (idx < 0) prev
            else prev.toMutableList().also { it[idx] = transform(it[idx]) }
        }
    }

    private fun upsertFileLine(line: ChatLine, incoming: Boolean) {
        val existingId = _messages.value.lastOrNull { cur ->
            cur.kind == ChatLine.Kind.FILE &&
                sameFileName(cur.text, line.text) &&
                cur.direct == line.direct &&
                !cur.complete &&
                if (incoming) !cur.isMine else cur.isMine
        }?.id
        if (existingId != null) {
            updateLine(existingId) { cur ->
                line.copy(id = cur.id, isMine = cur.isMine, timeMs = cur.timeMs)
            }
            if (line.complete && incoming) {
                val done = _messages.value.firstOrNull { it.id == existingId } ?: line
                history.append(done.toHistoryEntry())
            }
        } else {
            append(line)
        }
    }

    private fun applyProgressToFileLine(
        label: String,
        bytes: Long,
        totalBytes: Long,
        bps: Double,
        complete: Boolean,
        incoming: Boolean,
    ) {
        val name = fileLabelName(label)
        if (name.isBlank() || name.startsWith("xfer:", ignoreCase = true) || name == "text" || name == "hello") {
            return
        }
        val existing = _messages.value.lastOrNull { cur ->
            cur.kind == ChatLine.Kind.FILE &&
                sameFileName(cur.text, name) &&
                if (incoming) !cur.isMine else cur.isMine
        }
        if (existing != null) {
            if (existing.complete && existing.bytes >= existing.size && existing.size > 0) return
            updateLine(existing.id) { cur ->
                cur.copy(
                    bytes = bytes,
                    totalBytes = if (totalBytes > 0) totalBytes else cur.totalBytes,
                    bytesPerSec = bps,
                    complete = if (incoming) cur.complete else (complete || cur.complete),
                    size = if (cur.size <= 0 && totalBytes > 0) totalBytes else cur.size,
                )
            }
            return
        }
        if (incoming && !complete) {
            upsertFileLine(
                ChatLine(
                    id = nextId(),
                    kind = ChatLine.Kind.FILE,
                    text = name,
                    size = totalBytes,
                    bytes = bytes,
                    totalBytes = totalBytes,
                    bytesPerSec = bps,
                    complete = false,
                    isOpenChannel = _state.value.openChannel,
                ),
                incoming = true,
            )
        }
    }

    private fun clearTransferIfMatching(label: String) {
        val cur = _state.value
        if (cur.transferLabel == label || fileLabelName(cur.transferLabel) == fileLabelName(label)) {
            _state.value = cur.copy(transferComplete = true)
        }
    }

    private fun append(line: ChatLine, coalesceProgress: Boolean = false) {
        if (line.kind == ChatLine.Kind.CHAT || (line.kind == ChatLine.Kind.FILE && line.complete && !line.isMine)) {
            history.append(line.toHistoryEntry())
        }
        _messages.update { prev ->
            val cur = prev.toMutableList()
            if (coalesceProgress && cur.isNotEmpty() && cur.last().kind == ChatLine.Kind.PROGRESS) {
                cur[cur.lastIndex] = line
            } else {
                cur.add(line)
                if (cur.size > 500) {
                    cur.removeAt(0)
                }
            }
            cur
        }
    }

    private fun nextId(): Long = synchronized(this) { ++lineSeq }

    private fun ChatLine.toHistoryEntry() = HistoryEntry(
        id = id,
        kind = kind.name,
        nick = nick,
        peerId = peerId,
        text = text,
        direct = direct,
        micro = micro,
        openChannel = isOpenChannel,
        mine = isMine,
        targetPeer = targetPeer,
        path = path,
        size = size,
        timeMs = timeMs,
    )

    private fun HistoryEntry.toChatLine() = ChatLine(
        id = id,
        kind = runCatching { ChatLine.Kind.valueOf(kind) }.getOrDefault(ChatLine.Kind.SYSTEM),
        nick = nick,
        peerId = peerId,
        text = text,
        direct = direct,
        micro = micro,
        isOpenChannel = openChannel,
        isMine = mine,
        targetPeer = targetPeer,
        path = path,
        size = size,
        timeMs = timeMs,
    )

    private fun createChannel() {
        val mgr = getSystemService(NotificationManager::class.java)
        val channel = NotificationChannel(
            CHANNEL_ID,
            getString(R.string.notification_channel),
            NotificationManager.IMPORTANCE_LOW,
        )
        mgr.createNotificationChannel(channel)
    }

    private fun startForegroundNotification() {
        val pending = PendingIntent.getActivity(
            this,
            0,
            Intent(this, MainActivity::class.java),
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val notification: Notification = NotificationCompat.Builder(this, CHANNEL_ID)
            .setContentTitle(getString(R.string.notification_title))
            .setContentText(getString(R.string.notification_text))
            .setSmallIcon(R.drawable.ic_stat_wifichat)
            .setContentIntent(pending)
            .setOngoing(true)
            .build()
        if (Build.VERSION.SDK_INT >= 29) {
            startForeground(
                NOTIF_ID,
                notification,
                ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE,
            )
        } else {
            startForeground(NOTIF_ID, notification)
        }
    }

    companion object {
        private const val TAG = "WifiChatService"
        private const val CHANNEL_ID = "wifichat_air"
        private const val NOTIF_ID = 42

        const val ACTION_START = "com.esrrhs.wifichat.START"
        const val ACTION_STOP = "com.esrrhs.wifichat.STOP"
        const val ACTION_SEND = "com.esrrhs.wifichat.SEND"
        const val ACTION_MOCK_SEND = "com.esrrhs.wifichat.MOCK_SEND"
        const val ACTION_MOCK_SEND_FILE = "com.esrrhs.wifichat.MOCK_SEND_FILE"
        const val EXTRA_NICK = "nick"
        const val EXTRA_KEY = "key"
        const val EXTRA_STEALTH = "stealth"
        const val EXTRA_RX_ONLY = "rx_only"
        const val EXTRA_PREFIX = "prefix"
        const val EXTRA_MOCK = "mock"
        const val EXTRA_MOCK_BROKER = "mock_broker"
        const val EXTRA_MOCK_DIR = "mock_dir"
        const val EXTRA_MOCK_ID = "mock_id"
        const val EXTRA_TRANSPORT = "transport"
        const val EXTRA_TCP_SERVER = "tcp_server"
        const val EXTRA_TCP_ROOM = "tcp_room"
        const val EXTRA_TCP_TOKEN = "tcp_token"
        const val EXTRA_TCP_TLS = "tcp_tls"
        const val EXTRA_TCP_TLS_INSECURE = "tcp_tls_insecure"
        const val EXTRA_TEXT = "text"
        const val EXTRA_FILE = "file"
        const val EXTRA_PEER = "peer"

        @Volatile
        var instance: WifiChatService? = null
            private set

        fun start(
            context: Context,
            nick: String,
            key: String,
            stealth: Boolean,
            rxOnly: Boolean,
            prefix: String,
            mock: Boolean = MockAir.enabled,
            mockBroker: String = MockAir.broker,
            mockDir: String? = MockAir.dir,
            mockId: String? = MockAir.peerId,
            transport: String = "wifi",
            tcpServer: String = "",
            tcpRoom: String = "lobby",
            tcpToken: String = "",
            tcpTLS: Boolean = false,
            tcpTLSInsecure: Boolean = true,
        ): Boolean {
            val i = Intent(context, WifiChatService::class.java).apply {
                action = ACTION_START
                putExtra(EXTRA_NICK, nick)
                putExtra(EXTRA_KEY, key)
                putExtra(EXTRA_STEALTH, stealth)
                putExtra(EXTRA_RX_ONLY, rxOnly)
                putExtra(EXTRA_PREFIX, prefix)
                putExtra(EXTRA_TRANSPORT, transport)
                putExtra(EXTRA_TCP_SERVER, tcpServer)
                putExtra(EXTRA_TCP_ROOM, tcpRoom)
                putExtra(EXTRA_TCP_TOKEN, tcpToken)
                putExtra(EXTRA_TCP_TLS, tcpTLS)
                putExtra(EXTRA_TCP_TLS_INSECURE, tcpTLSInsecure)
                if (mock) {
                    putExtra(EXTRA_MOCK, true)
                    putExtra(EXTRA_MOCK_BROKER, mockBroker)
                    if (mockDir != null) putExtra(EXTRA_MOCK_DIR, mockDir)
                    if (mockId != null) putExtra(EXTRA_MOCK_ID, mockId)
                }
            }
            return startSafely(context, i)
        }

        fun stop(context: Context) {
            val i = Intent(context, WifiChatService::class.java).apply { action = ACTION_STOP }
            startSafely(context, i)
        }

        /**
         * Android 12+ throws BackgroundServiceStartNotAllowedException when a started service is
         * launched while the UID is in the background (locked screen, activity not yet resumed).
         * Never let that kill the process — the caller retries from onResume.
         */
        private fun startSafely(context: Context, intent: Intent): Boolean = try {
            context.startService(intent)
            true
        } catch (t: Throwable) {
            Log.w(TAG, "startService not allowed right now, will retry on resume", t)
            false
        }
    }
}
