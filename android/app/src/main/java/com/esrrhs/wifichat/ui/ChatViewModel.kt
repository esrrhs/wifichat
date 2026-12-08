package com.esrrhs.wifichat.ui

import android.app.Application
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import com.esrrhs.wifichat.data.ChatPrefs
import com.esrrhs.wifichat.data.InviteLink
import com.esrrhs.wifichat.data.LocaleHelper
import com.esrrhs.wifichat.data.UserPrefs
import com.esrrhs.wifichat.service.WifiChatService
import com.esrrhs.wifichat.wifi.AdbActivator
import com.esrrhs.wifichat.wifi.MockAir
import com.esrrhs.wifichat.wifi.PrivilegeShell
import com.esrrhs.wifichat.wifi.ShizukuShell
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.stateIn
import kotlinx.coroutines.launch
import rikka.shizuku.Shizuku

// Every tab is encrypted: ROOM uses a mandatory 128-bit room key, DM uses
// X25519 E2EE. The unencrypted public open channel was removed.
enum class ChatTab { ROOM, DM, BOARDS }

class ChatViewModel(app: Application) : AndroidViewModel(app) {
    private val prefs = UserPrefs(app)

    val chatPrefs: StateFlow<ChatPrefs> = prefs.flow.stateIn(
        viewModelScope,
        SharingStarted.WhileSubscribed(5_000),
        ChatPrefs(),
    )

    private val _link = MutableStateFlow(WifiChatService.LinkState())
    val link: StateFlow<WifiChatService.LinkState> = _link.asStateFlow()

    private val _messages = MutableStateFlow<List<WifiChatService.ChatLine>>(emptyList())
    val messages: StateFlow<List<WifiChatService.ChatLine>> = _messages.asStateFlow()

    private val _peers = MutableStateFlow<List<WifiChatService.PeerRow>>(emptyList())
    val peers: StateFlow<List<WifiChatService.PeerRow>> = _peers.asStateFlow()

    private val _privilege = MutableStateFlow(PrivilegeShell.Backend.NONE)
    val privilege: StateFlow<PrivilegeShell.Backend> = _privilege.asStateFlow()

    private val _draft = MutableStateFlow("")
    val draft: StateFlow<String> = _draft.asStateFlow()

    private val _activeTab = MutableStateFlow(ChatTab.ROOM)
    val activeTab: StateFlow<ChatTab> = _activeTab.asStateFlow()

    private val _dmPeerId = MutableStateFlow<String?>(null)
    val dmPeerId: StateFlow<String?> = _dmPeerId.asStateFlow()

    private val _dmPeerNick = MutableStateFlow<String?>(null)
    val dmPeerNick: StateFlow<String?> = _dmPeerNick.asStateFlow()

    private var collectJobs: List<Job> = emptyList()

    private val permissionResultListener = Shizuku.OnRequestPermissionResultListener { _, grantResult ->
        refreshPrivilege()
        if (grantResult == android.content.pm.PackageManager.PERMISSION_GRANTED) {
            viewModelScope.launch { ShizukuShell.ensureBound() }
        }
    }

    private val binderReceived = Shizuku.OnBinderReceivedListener { refreshPrivilege() }
    private val binderDead = Shizuku.OnBinderDeadListener { refreshPrivilege() }

    init {
        runCatching {
            Shizuku.addRequestPermissionResultListener(permissionResultListener)
            Shizuku.addBinderReceivedListenerSticky(binderReceived)
            Shizuku.addBinderDeadListener(binderDead)
        }
        refreshPrivilege()
        attachIfRunning()
    }

    fun setDraft(value: String) {
        _draft.value = value
    }

    fun savePrefs(transform: (ChatPrefs) -> ChatPrefs) {
        viewModelScope.launch { prefs.update(transform) }
    }

    fun requestShizuku() {
        ShizukuShell.requestPermission()
    }

    fun refreshPrivilege() {
        viewModelScope.launch(Dispatchers.IO) {
            _privilege.value = PrivilegeShell.backend()
        }
    }

    fun enableMock(
        broker: String = "",
        nick: String? = null,
        key: String? = null,
        pendingSend: String? = null,
        dir: String? = null,
        peerId: String? = null,
    ) {
        MockAir.enable(broker, nick, key, pendingSend, dir, peerId)
        if (!nick.isNullOrBlank()) {
            savePrefs { it.copy(nick = nick) }
        }
        if (key != null) {
            savePrefs { it.copy(key = key) }
        }
        // onNewIntent can arrive after the service is already running; flush now
        // rather than waiting for a later state emission.
        val pending = MockAir.pendingSend
        val svc = WifiChatService.instance
        if (pending != null && svc != null && svc.state.value.running) {
            MockAir.pendingSend = null
            viewModelScope.launch {
                kotlinx.coroutines.delay(300)
                svc.sendText(pending)
            }
        }
    }

    fun ensureStarted() {
        if (WifiChatService.instance == null) {
            startLink()
        } else if (MockAir.enabled && WifiChatService.instance?.state?.value?.mocked != true) {
            // Service was already running on a real radio; restart in mock mode.
            startLink()
        }
    }

    fun loadDemoData() {
        if (_messages.value.isNotEmpty()) return
        val now = System.currentTimeMillis()
        _link.value = _link.value.copy(
            running = true,
            identityNick = "me",
            identityPeerId = "d4e1a902",
            canTransmit = true,
            rxOnly = false,
            openChannel = false,
            encrypted = true,
            roomKey = "demo0a1b2c3d4e5f60718293a4b5c6d7e",
            keyTag = "demo0a",
            peerCount = 3,
            txFrames = 14,
            rxFrames = 38,
            statusText = "On air",
        )
        _peers.value = listOf(
            WifiChatService.PeerRow("alice", "8f2a1104", "7F2-C19", -48),
            WifiChatService.PeerRow("bob", "3c197b22", "4A1-E08", -56),
            WifiChatService.PeerRow("carol", "7a0455e1", "9D3-B12", -64),
        )
        _messages.value = listOf(
            WifiChatService.ChatLine(
                id = 1,
                kind = WifiChatService.ChatLine.Kind.CHAT,
                nick = "alice",
                peerId = "8f2a1104",
                text = "Anyone nearby? No signal in the subway.",
                micro = false,
                isOpenChannel = false,
                timeMs = now - 120_000,
            ),
            WifiChatService.ChatLine(
                id = 2,
                kind = WifiChatService.ChatLine.Kind.CHAT,
                nick = "bob",
                peerId = "3c197b22",
                text = "Copy! At exit B2",
                micro = true,
                isOpenChannel = false,
                timeMs = now - 90_000,
            ),
            WifiChatService.ChatLine(
                id = 3,
                kind = WifiChatService.ChatLine.Kind.CHAT,
                nick = "me",
                peerId = "d4e1a902",
                text = "On my way, 2 mins out!",
                micro = false,
                isOpenChannel = false,
                isMine = true,
                timeMs = now - 60_000,
            ),
            WifiChatService.ChatLine(
                id = 4,
                kind = WifiChatService.ChatLine.Kind.CHAT,
                nick = "carol",
                peerId = "7a0455e1",
                text = "Tap my name if you need the map file over E2EE DM.",
                micro = false,
                isOpenChannel = false,
                timeMs = now - 25_000,
            ),
        )
    }

    fun selectTab(tab: ChatTab) {
        // The room key is always active; switching tabs must never clear it.
        _activeTab.value = tab
    }

    fun openDm(peerId: String, nick: String) {
        _dmPeerId.value = peerId
        _dmPeerNick.value = nick
        _activeTab.value = ChatTab.DM
    }

    fun clearDmPeer() {
        _dmPeerId.value = null
        _dmPeerNick.value = null
    }

    fun startLink() {
        val p = chatPrefs.value
        val nick = MockAir.nick?.takeIf { it.isNotBlank() } ?: p.nick
        // If no key is saved yet, the Go session generates a random 128-bit
        // key and reports it back; it never falls back to an open channel.
        val initialKey = MockAir.key?.takeIf { it.isNotBlank() } ?: p.key
        val accepted = WifiChatService.start(
            getApplication(),
            nick = nick,
            key = initialKey,
            stealth = p.stealth,
            rxOnly = p.rxOnly,
            prefix = p.prefix,
            mock = MockAir.enabled,
            mockBroker = MockAir.broker,
            mockDir = MockAir.dir,
            mockId = MockAir.peerId,
            transport = p.transport,
            tcpServer = p.tcpServer,
            tcpRoom = p.tcpRoom.ifBlank { "lobby" },
            tcpToken = p.tcpToken,
            tcpTLS = p.tcpTLS,
            tcpTLSInsecure = p.tcpTLSInsecure,
        )
        // Rejected while the app is not in the foreground (e.g. launched behind the keyguard);
        // MainActivity.onResume calls ensureStarted() again so the link still comes up.
        if (!accepted) return
        viewModelScope.launch {
            repeat(40) {
                val svc = WifiChatService.instance
                if (svc != null) {
                    attach(svc)
                    refreshPrivilege()
                    return@launch
                }
                kotlinx.coroutines.delay(100)
            }
        }
    }

    fun stopLink() {
        WifiChatService.stop(getApplication())
        collectJobs.forEach { it.cancel() }
        collectJobs = emptyList()
        _link.value = WifiChatService.LinkState(statusText = "Idle")
    }

    fun sendDraft() {
        val text = _draft.value
        val target = if (_activeTab.value == ChatTab.DM) _dmPeerId.value else null
        if (_activeTab.value == ChatTab.DM && target.isNullOrBlank()) return
        WifiChatService.instance?.sendText(text, directPeer = target)
        _draft.value = ""
    }

    fun sendFile(path: String, peer: String? = null) {
        val target = peer ?: if (_activeTab.value == ChatTab.DM) _dmPeerId.value else null
        WifiChatService.instance?.sendFile(path, target)
    }

    fun retryLastFile() {
        WifiChatService.instance?.retryLastFile()
    }

    fun rotate() {
        WifiChatService.instance?.rotateIdentity()
    }

    fun applyNick(nick: String) {
        savePrefs { it.copy(nick = nick) }
        WifiChatService.instance?.setNick(nick)
    }

    fun applyKey(key: String) {
        // Blank input must never disable encryption; leave the current key.
        if (key.isBlank()) return
        savePrefs { it.copy(key = key) }
        WifiChatService.instance?.setRoomKey(key)
    }

    fun joinRoom(raw: String) {
        applyInvite(raw)
    }

    fun applyInvite(raw: String) {
        val invite = InviteLink.parse(raw) ?: return
        if (invite.key.isNotBlank()) {
            applyKey(invite.key)
        }
        val wantsTcp = invite.transport == ChatPrefs.TRANSPORT_TCP || !invite.server.isNullOrBlank()
        if (wantsTcp || !invite.room.isNullOrBlank() || !invite.token.isNullOrBlank()) {
            savePrefs { p ->
                p.copy(
                    transport = if (wantsTcp) ChatPrefs.TRANSPORT_TCP else p.transport,
                    tcpServer = invite.server?.takeIf { it.isNotBlank() } ?: p.tcpServer,
                    tcpRoom = invite.room?.takeIf { it.isNotBlank() } ?: p.tcpRoom,
                    tcpToken = invite.token ?: p.tcpToken,
                )
            }
        }
    }

    fun buildInviteLink(): String {
        val p = chatPrefs.value
        val key = _link.value.roomKey.ifBlank { p.key }
        return InviteLink.build(
            key = key,
            server = p.tcpServer.takeIf { p.transport == ChatPrefs.TRANSPORT_TCP && it.isNotBlank() },
            room = p.tcpRoom.takeIf { p.transport == ChatPrefs.TRANSPORT_TCP },
            token = p.tcpToken.takeIf { p.transport == ChatPrefs.TRANSPORT_TCP && it.isNotBlank() },
            transport = p.transport,
        )
    }

    fun rotateKey() {
        val next = WifiChatService.instance?.rotateRoomKey() ?: return
        savePrefs { it.copy(key = next) }
    }

    fun applyStealth(on: Boolean) {
        savePrefs { it.copy(stealth = on) }
        WifiChatService.instance?.setStealth(on)
    }

    fun applyLanguage(language: String) {
        val norm = LocaleHelper.normalizeLanguage(language)
        LocaleHelper.saveLanguage(getApplication(), norm)
        savePrefs { it.copy(language = norm) }
    }

    private fun attachIfRunning() {
        WifiChatService.instance?.let { attach(it) }
    }

    private fun attach(svc: WifiChatService) {
        collectJobs.forEach { it.cancel() }
        collectJobs = listOf(
            viewModelScope.launch {
                svc.state.collect { state ->
                    _link.value = state
                    val pending = MockAir.pendingSend
                    if (pending != null && state.running && state.canTransmit && state.mocked) {
                        MockAir.pendingSend = null
                        // Give Hello a moment to land so a following DM path would also work;
                        // public chat does not need a discovered peer.
                        viewModelScope.launch {
                            kotlinx.coroutines.delay(1_500)
                            svc.sendText(pending)
                        }
                    }
                }
            },
            viewModelScope.launch { svc.messages.collect { _messages.value = it } },
            viewModelScope.launch { svc.peers.collect { _peers.value = it } },
        )
    }

    override fun onCleared() {
        runCatching {
            Shizuku.removeRequestPermissionResultListener(permissionResultListener)
            Shizuku.removeBinderReceivedListener(binderReceived)
            Shizuku.removeBinderDeadListener(binderDead)
        }
        super.onCleared()
    }
}
