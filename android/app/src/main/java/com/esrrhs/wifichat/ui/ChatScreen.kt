package com.esrrhs.wifichat.ui

import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.HelpOutline
import androidx.compose.material.icons.automirrored.filled.Send
import androidx.compose.material.icons.filled.AttachFile
import androidx.compose.material.icons.filled.Image
import androidx.compose.material.icons.filled.Groups
import androidx.compose.material.icons.filled.Lock
import androidx.compose.material.icons.filled.PowerSettingsNew
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material.icons.filled.Wifi
import androidx.compose.material.icons.filled.WifiOff
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Checkbox
import androidx.compose.material3.Button
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.LocalContentColor
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.SecondaryTabRow
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Tab
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.produceState
import androidx.compose.runtime.setValue
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.compose.material3.FilterChip
import androidx.compose.ui.res.stringResource
import com.esrrhs.wifichat.R
import com.esrrhs.wifichat.data.ChatPrefs
import com.esrrhs.wifichat.service.WifiChatService
import com.esrrhs.wifichat.wifi.PrivilegeShell
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.graphics.BitmapFactory
import android.widget.Toast
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.platform.LocalContext
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun ChatScreen(
    vm: ChatViewModel,
    onPickFile: () -> Unit,
    onPickImage: () -> Unit,
    onRequestPermissions: () -> Unit,
) {
    val link by vm.link.collectAsStateWithLifecycle()
    val messages by vm.messages.collectAsStateWithLifecycle()
    val peers by vm.peers.collectAsStateWithLifecycle()
    val prefs by vm.chatPrefs.collectAsStateWithLifecycle()
    val draft by vm.draft.collectAsStateWithLifecycle()
    val privilege by vm.privilege.collectAsStateWithLifecycle()
    val activeTab by vm.activeTab.collectAsStateWithLifecycle()
    val dmPeerId by vm.dmPeerId.collectAsStateWithLifecycle()
    val dmPeerNick by vm.dmPeerNick.collectAsStateWithLifecycle()

    var showSettings by remember { mutableStateOf(false) }
    var showPeers by remember { mutableStateOf(false) }
    var showHelp by remember { mutableStateOf(false) }
    var showAdbActivate by remember { mutableStateOf(false) }
    val listState = rememberLazyListState()
    val appContext = LocalContext.current
    val privilegeReady = privilege != PrivilegeShell.Backend.NONE

    LaunchedEffect(Unit) {
        onRequestPermissions()
        if (messages.isEmpty()) {
            vm.ensureStarted()
        }
    }

    val visibleMessages = remember(messages, activeTab, dmPeerId) {
        when (activeTab) {
            ChatTab.ROOM -> messages.filter {
                it.kind == WifiChatService.ChatLine.Kind.SYSTEM ||
                    it.kind == WifiChatService.ChatLine.Kind.PROGRESS ||
                    (!it.direct && !it.isOpenChannel)
            }
            ChatTab.DM -> messages.filter {
                it.kind == WifiChatService.ChatLine.Kind.PROGRESS ||
                    (it.direct && (dmPeerId == null || it.targetPeer == dmPeerId || it.peerId == dmPeerId))
            }
            ChatTab.BOARDS -> emptyList()
        }
    }

    LaunchedEffect(visibleMessages.size) {
        if (visibleMessages.isNotEmpty()) {
            listState.animateScrollToItem(visibleMessages.lastIndex)
        }
    }

    CompositionLocalProvider(LocalContentColor provides MaterialTheme.colorScheme.onBackground) {
        Box(
            modifier = Modifier
                .fillMaxSize()
                .background(
                    Brush.verticalGradient(
                        listOf(
                            Color(0xFF0B1220),
                            Color(0xFF0E1A2E),
                            Color(0xFF0B1220),
                        ),
                    ),
                ),
        ) {
        // Soft radar rings behind the header
        Box(
            Modifier
                .fillMaxWidth()
                .height(220.dp)
                .background(
                    Brush.radialGradient(
                        colors = listOf(Color(0x332BB0ED), Color.Transparent),
                        radius = 520f,
                    ),
                ),
        )

        Column(
            Modifier
                .fillMaxSize()
                .statusBarsPadding()
                .navigationBarsPadding()
                // Edge-to-edge on Android 15+ ignores adjustResize, so the composer would sit
                // under the keyboard: the IME inset has to be consumed explicitly.
                .imePadding(),
        ) {
            TopBar(
                link = link,
                peerCount = peers.size,
                privilege = privilege,
                onHelp = { showHelp = true },
                onSettings = { showSettings = true },
                onPeers = { showPeers = true },
                onToggle = {
                    if (link.running) vm.stopLink() else {
                        onRequestPermissions()
                        vm.startLink()
                    }
                },
                onRotate = { vm.rotate() },
            )

            if (link.mocked) {
                Surface(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = 16.dp, vertical = 4.dp),
                    shape = RoundedCornerShape(10.dp),
                    color = Color(0xFF5A3A00),
                ) {
                    Text(
                        text = stringResource(R.string.banner_mock_radio),
                        style = MaterialTheme.typography.labelMedium,
                        color = Color(0xFFFFE08A),
                        modifier = Modifier.padding(horizontal = 12.dp, vertical = 8.dp),
                    )
                }
            }

            SecondaryTabRow(
                selectedTabIndex = activeTab.ordinal,
                containerColor = Color.Transparent,
                contentColor = MaterialTheme.colorScheme.primary,
            ) {
                Tab(
                    selected = activeTab == ChatTab.ROOM,
                    onClick = { vm.selectTab(ChatTab.ROOM) },
                    text = { Text(stringResource(R.string.tab_room)) },
                )
                Tab(
                    selected = activeTab == ChatTab.DM,
                    onClick = { vm.selectTab(ChatTab.DM) },
                    text = {
                        Text(
                            if (dmPeerNick != null) {
                                stringResource(R.string.tab_dm_peer, dmPeerNick!!)
                            } else {
                                stringResource(R.string.tab_dm)
                            },
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    },
                )
                Tab(
                    selected = activeTab == ChatTab.BOARDS,
                    onClick = { vm.selectTab(ChatTab.BOARDS) },
                    text = { Text(stringResource(R.string.tab_boards)) },
                )
            }

            if (activeTab == ChatTab.ROOM) {
                RoomKeyBar(
                    currentKey = link.roomKey,
                    keyTag = link.keyTag,
                    encrypted = link.encrypted,
                    onJoinRoom = { vm.joinRoom(it) },
                    onRotateKey = { vm.rotateKey() },
                    onCopyInvite = {
                        if (link.roomKey.isNotBlank()) {
                            val cm = appContext.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
                            val invite = vm.buildInviteLink()
                            cm.setPrimaryClip(ClipData.newPlainText("WiFiChat invite", invite))
                            Toast.makeText(
                                appContext,
                                appContext.getString(R.string.toast_invite_copied),
                                Toast.LENGTH_SHORT,
                            ).show()
                        }
                    },
                )
            } else if (activeTab == ChatTab.DM) {
                DmHeaderBar(
                    dmPeerId = dmPeerId,
                    dmPeerNick = dmPeerNick,
                    peers = peers,
                    onSelectPeer = { p -> vm.openDm(p.peerId, p.nick) },
                    onClearPeer = { vm.clearDmPeer() },
                )
            }

            if (activeTab == ChatTab.BOARDS) {
                BoardGrid(
                    boards = link.boards,
                    modifier = Modifier
                        .weight(1f)
                        .fillMaxWidth(),
                )
            } else LazyColumn(
                state = listState,
                modifier = Modifier
                    .weight(1f)
                    .fillMaxWidth(),
                contentPadding = PaddingValues(horizontal = 16.dp, vertical = 8.dp),
                verticalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                if (visibleMessages.isEmpty()) {
                    item {
                        EmptyHint(
                            tab = activeTab,
                            running = link.running,
                            roomKeySet = link.encrypted,
                            dmPeerSelected = dmPeerId != null,
                        )
                    }
                }
                items(visibleMessages, key = { it.id }) { line ->
                    MessageBubble(
                        line = line,
                        onPeerClick = { peerId, nick ->
                            if (peerId.isNotEmpty() && !line.isMine && line.nick != "me") {
                                vm.openDm(peerId, nick)
                            }
                        },
                    )
                }
            }

            if (!link.canTransmit) {
                TxOnboardingBanner(
                    hasNick = prefs.nick.isNotBlank(),
                    onOpenSettings = { showSettings = true },
                    onActivateTx = { showAdbActivate = true },
                )
            }

            val canSendHere = link.running && !link.sending &&
                (activeTab != ChatTab.ROOM || link.encrypted) &&
                (activeTab != ChatTab.DM || dmPeerId != null)

            TransferStatusBar(link = link)

            if (activeTab != ChatTab.BOARDS) Composer(
                draft = draft,
                enabled = canSendHere,
                sending = link.sending,
                onAttachImage = onPickImage,
                placeholderText = when {
                    link.sending -> stringResource(R.string.composer_sending)
                    !link.running -> stringResource(R.string.composer_offline)
                    activeTab == ChatTab.ROOM && !link.encrypted -> stringResource(R.string.composer_need_room_key)
                    activeTab == ChatTab.DM && dmPeerId == null -> stringResource(R.string.composer_need_dm_peer)
                    activeTab == ChatTab.DM -> stringResource(R.string.composer_dm_to, dmPeerNick.orEmpty())
                    else -> stringResource(R.string.composer_room_msg)
                },
                onDraft = vm::setDraft,
                onSend = vm::sendDraft,
                onAttach = onPickFile,
                canRetry = link.canRetryFile && !link.sending,
                onRetry = vm::retryLastFile,
            )
        }
    }

    if (showSettings) {
        SettingsSheet(
            prefsNick = prefs.nick,
            prefsKey = prefs.key,
            stealth = prefs.stealth,
            rxOnly = prefs.rxOnly,
            prefix = prefs.prefix,
            language = prefs.language,
            transport = prefs.transport,
            tcpServer = prefs.tcpServer,
            tcpRoom = prefs.tcpRoom,
            tcpToken = prefs.tcpToken,
            tcpTLS = prefs.tcpTLS,
            tcpTLSInsecure = prefs.tcpTLSInsecure,
            privilege = privilege,
            canTransmit = link.canTransmit,
            mocked = link.mocked,
            onDismiss = { showSettings = false },
            onSaveNick = { vm.applyNick(it) },
            onSaveKey = { vm.applyKey(it) },
            onStealth = { vm.applyStealth(it) },
            onRxOnly = { vm.savePrefs { p -> p.copy(rxOnly = it) } },
            onPrefix = { vm.savePrefs { p -> p.copy(prefix = it) } },
            onLanguage = { vm.applyLanguage(it) },
            onTransport = { tr -> vm.savePrefs { p -> p.copy(transport = tr) } },
            onTcpServer = { addr -> vm.savePrefs { p -> p.copy(tcpServer = addr) } },
            onTcpRoom = { room -> vm.savePrefs { p -> p.copy(tcpRoom = room) } },
            onTcpToken = { tok -> vm.savePrefs { p -> p.copy(tcpToken = tok) } },
            onTcpTLS = { on -> vm.savePrefs { p -> p.copy(tcpTLS = on) } },
            onTcpTLSInsecure = { on -> vm.savePrefs { p -> p.copy(tcpTLSInsecure = on) } },
            onActivateAdb = {
                showSettings = false
                showAdbActivate = true
            },
            onRequestShizuku = { vm.requestShizuku() },
        )
    }

    if (showHelp) {
        HelpSheet(
            onDismiss = { showHelp = false },
            onActivateTx = {
                showHelp = false
                showAdbActivate = true
            },
        )
    }

    if (showAdbActivate) {
        AdbActivationSheet(
            onDismiss = {
                showAdbActivate = false
                vm.refreshPrivilege()
            },
            onActivated = { vm.refreshPrivilege() },
        )
    }

    if (showPeers) {
        PeersDialog(
            peers = peers,
            onDismiss = { showPeers = false },
            onStartDm = { p ->
                showPeers = false
                vm.openDm(p.peerId, p.nick)
            },
        )
    }
    }
}

@Composable
private fun TopBar(
    link: WifiChatService.LinkState,
    peerCount: Int,
    privilege: PrivilegeShell.Backend,
    onHelp: () -> Unit,
    onSettings: () -> Unit,
    onPeers: () -> Unit,
    onToggle: () -> Unit,
    onRotate: () -> Unit,
) {
    Column(Modifier.padding(horizontal = 16.dp, vertical = 10.dp)) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            Text(
                text = stringResource(R.string.app_name),
                style = MaterialTheme.typography.displayLarge.copy(
                    brush = Brush.linearGradient(
                        listOf(Color(0xFF3DDC97), Color(0xFF2BB0ED)),
                    ),
                ),
                modifier = Modifier.weight(1f),
            )
            IconButton(onClick = onPeers) {
                Icon(Icons.Default.Groups, contentDescription = stringResource(R.string.cd_peers))
            }
            IconButton(onClick = onHelp) {
                Icon(Icons.AutoMirrored.Filled.HelpOutline, contentDescription = stringResource(R.string.cd_help))
            }
            IconButton(onClick = onSettings) {
                Icon(Icons.Default.Settings, contentDescription = stringResource(R.string.cd_settings))
            }
            IconButton(onClick = onToggle) {
                Icon(
                    if (link.running) Icons.Default.PowerSettingsNew else Icons.Default.Wifi,
                    contentDescription = stringResource(R.string.cd_toggle_link),
                    tint = if (link.running) MaterialTheme.colorScheme.secondary
                    else MaterialTheme.colorScheme.primary,
                )
            }
        }

        Spacer(Modifier.height(6.dp))

        Surface(
            shape = RoundedCornerShape(14.dp),
            color = MaterialTheme.colorScheme.surface.copy(alpha = 0.9f),
            tonalElevation = 0.dp,
        ) {
            Row(
                Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 12.dp, vertical = 10.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Box(
                    Modifier
                        .size(10.dp)
                        .clip(CircleShape)
                        .background(
                            when {
                                !link.running -> Color(0xFF5B6B86)
                                link.rxOnly -> Color(0xFFF0C14A)
                                else -> MaterialTheme.colorScheme.secondary
                            },
                        ),
                )
                Spacer(Modifier.width(10.dp))
                Column(Modifier.weight(1f)) {
                    Text(
                        text = if (link.running) {
                            "${link.identityNick} · ${link.identityPeerId.ifEmpty { "----" }}"
                        } else {
                            stringResource(R.string.status_link_offline)
                        },
                        style = MaterialTheme.typography.titleMedium,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    val statusLabel = when (link.statusText) {
                        "Listening (RX-only)" -> stringResource(R.string.status_listening_rx)
                        "On air (mock)" -> stringResource(R.string.status_on_air_mock)
                        "On air (TCP)" -> stringResource(R.string.status_on_air_tcp)
                        "On air" -> stringResource(R.string.status_on_air)
                        "Start failed" -> stringResource(R.string.status_start_failed)
                        "Idle" -> stringResource(R.string.status_idle)
                        else -> link.statusText
                    }
                    val statsText = if (link.running) {
                        stringResource(R.string.status_peers_tx_rx, peerCount, link.txFrames, link.rxFrames)
                    } else {
                        ""
                    }
                    val backendText = when {
                        link.mocked -> stringResource(R.string.backend_mock)
                        // Wi-Fi Aware needs no shell at all — don't label it RX-only just because
                        // ADB/Shizuku are idle.
                        privilege == PrivilegeShell.Backend.ADB -> stringResource(R.string.backend_adb)
                        privilege == PrivilegeShell.Backend.SHIZUKU -> stringResource(R.string.backend_shizuku)
                        link.canTransmit -> stringResource(R.string.backend_aware)
                        else -> stringResource(R.string.backend_rx_only)
                    }
                    Text(
                        text = "$statusLabel$statsText$backendText",
                        style = MaterialTheme.typography.labelSmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 2,
                    )
                }
                if (link.running) {
                    IconButton(onClick = onRotate) {
                        Icon(Icons.Default.Refresh, contentDescription = stringResource(R.string.cd_rotate_identity))
                    }
                }
            }
        }
    }
}

@Composable
private fun RoomKeyBar(
    currentKey: String,
    keyTag: String,
    encrypted: Boolean,
    onJoinRoom: (String) -> Unit,
    onRotateKey: () -> Unit,
    onCopyInvite: () -> Unit,
) {
    var inputKey by remember { mutableStateOf("") }
    Surface(
        color = MaterialTheme.colorScheme.surface.copy(alpha = 0.65f),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(
            Modifier
                .fillMaxWidth()
                .padding(horizontal = 16.dp, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Icon(
                    Icons.Default.Lock,
                    contentDescription = null,
                    tint = if (encrypted) MaterialTheme.colorScheme.secondary else MaterialTheme.colorScheme.error,
                    modifier = Modifier.size(18.dp),
                )
                Spacer(Modifier.width(8.dp))
                Text(
                    text = if (encrypted) {
                        stringResource(R.string.encrypted_key_label, keyTag)
                    } else {
                        stringResource(R.string.encryption_pending)
                    },
                    style = MaterialTheme.typography.labelLarge,
                    color = if (encrypted) MaterialTheme.colorScheme.secondary else MaterialTheme.colorScheme.error,
                    modifier = Modifier.weight(1f),
                )
                TextButton(onClick = onCopyInvite, enabled = currentKey.isNotBlank()) {
                    Text(stringResource(R.string.btn_copy_invite))
                }
                TextButton(onClick = onRotateKey) {
                    Text(stringResource(R.string.btn_new_key))
                }
            }
            Row(
                Modifier.fillMaxWidth(),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                OutlinedTextField(
                    value = inputKey,
                    onValueChange = { inputKey = it },
                    placeholder = { Text(stringResource(R.string.room_key_placeholder)) },
                    singleLine = true,
                    modifier = Modifier.weight(1f),
                )
                FilledTonalButton(
                    onClick = {
                        onJoinRoom(inputKey.trim())
                        inputKey = ""
                    },
                    enabled = inputKey.isNotBlank(),
                ) {
                    Text(stringResource(R.string.room_join))
                }
            }
            Text(
                text = stringResource(R.string.invite_hint),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
    }
}

@Composable
private fun DmHeaderBar(
    dmPeerId: String?,
    dmPeerNick: String?,
    peers: List<WifiChatService.PeerRow>,
    onSelectPeer: (WifiChatService.PeerRow) -> Unit,
    onClearPeer: () -> Unit,
) {
    Surface(
        color = MaterialTheme.colorScheme.surface.copy(alpha = 0.65f),
        modifier = Modifier.fillMaxWidth(),
    ) {
        if (dmPeerId != null) {
            Row(
                Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 16.dp, vertical = 8.dp),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    text = stringResource(R.string.dm_header_peer, dmPeerNick.orEmpty(), dmPeerId.take(4)),
                    style = MaterialTheme.typography.titleSmall,
                    color = MaterialTheme.colorScheme.primary,
                    modifier = Modifier.weight(1f),
                )
                TextButton(onClick = onClearPeer) {
                    Text(stringResource(R.string.dm_switch))
                }
            }
        } else if (peers.isNotEmpty()) {
            Column(
                Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 16.dp, vertical = 8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp),
            ) {
                Text(
                    stringResource(R.string.dm_tap_peer),
                    style = MaterialTheme.typography.labelMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                peers.forEach { p ->
                    Surface(
                        shape = RoundedCornerShape(10.dp),
                        color = MaterialTheme.colorScheme.surfaceVariant.copy(alpha = 0.5f),
                        modifier = Modifier
                            .fillMaxWidth()
                            .clickable { onSelectPeer(p) },
                    ) {
                        Row(
                            Modifier.padding(horizontal = 12.dp, vertical = 8.dp),
                            verticalAlignment = Alignment.CenterVertically,
                        ) {
                            Text(
                                "${p.nick} (#${p.peerId.take(4)})  ${peerSeenLabel(p.ageMs)}",
                                style = MaterialTheme.typography.bodyMedium,
                                fontWeight = FontWeight.Medium,
                                modifier = Modifier.weight(1f),
                            )
                            Text(
                                stringResource(R.string.dm_sas_label, p.sas),
                                style = MaterialTheme.typography.labelSmall,
                                color = MaterialTheme.colorScheme.secondary,
                            )
                        }
                    }
                }
            }
        }
    }
}

@Composable
private fun TxOnboardingBanner(
    hasNick: Boolean,
    onOpenSettings: () -> Unit,
    onActivateTx: () -> Unit,
) {
    Surface(
        color = Color(0xFF13263F),
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            Modifier
                .fillMaxWidth()
                .padding(horizontal = 12.dp, vertical = 8.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                text = if (hasNick) {
                    stringResource(R.string.banner_rx_with_nick)
                } else {
                    stringResource(R.string.banner_rx_no_nick)
                },
                style = MaterialTheme.typography.labelMedium,
                color = Color(0xFF7DD3FC),
                modifier = Modifier.weight(1f),
            )
            if (!hasNick) {
                TextButton(onClick = onOpenSettings) {
                    Text(stringResource(R.string.btn_set_nick))
                }
            }
            FilledTonalButton(onClick = onActivateTx) {
                Text(stringResource(R.string.btn_activate_tx))
            }
        }
    }
}

@Composable
private fun EmptyHint(
    tab: ChatTab,
    running: Boolean,
    roomKeySet: Boolean,
    dmPeerSelected: Boolean,
) {
    Column(
        Modifier
            .fillMaxWidth()
            .padding(top = 42.dp, start = 24.dp, end = 24.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        Icon(
            if (running) Icons.Default.Wifi else Icons.Default.WifiOff,
            contentDescription = null,
            tint = MaterialTheme.colorScheme.primary.copy(alpha = 0.7f),
            modifier = Modifier.size(44.dp),
        )
        Spacer(Modifier.height(12.dp))
        Text(
            text = when {
                !running -> stringResource(R.string.empty_tap_wifi)
                tab == ChatTab.ROOM && !roomKeySet -> stringResource(R.string.empty_enter_room)
                tab == ChatTab.DM && !dmPeerSelected -> stringResource(R.string.empty_select_dm)
                else -> stringResource(R.string.empty_listening)
            },
            style = MaterialTheme.typography.bodyLarge,
        )
        Spacer(Modifier.height(6.dp))
        Text(
            text = stringResource(R.string.empty_dm_tip),
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

@Composable
private fun MessageBubble(
    line: WifiChatService.ChatLine,
    onPeerClick: (peerId: String, nick: String) -> Unit,
) {
    val time = remember(line.timeMs) {
        SimpleDateFormat("HH:mm:ss", Locale.getDefault()).format(Date(line.timeMs))
    }
    when (line.kind) {
        WifiChatService.ChatLine.Kind.SYSTEM, WifiChatService.ChatLine.Kind.PROGRESS -> {
            val total = if (line.totalBytes > 0) line.totalBytes else line.size
            val done = line.bytes
            val remain = if (total > done) total - done else 0L
            val eta = TransferFormat.formatEta(remain, line.bytesPerSec)
            val etaUnknown = stringResource(R.string.transfer_eta_unknown)
            val etaKnown = if (eta != null) stringResource(R.string.transfer_eta, eta) else ""
            Text(
                text = buildString {
                    append("· ")
                    append(time)
                    append("  ")
                    append(line.text)
                    if (line.kind == WifiChatService.ChatLine.Kind.PROGRESS) {
                        val pct = when {
                            total > 0 -> TransferFormat.percent(done, total)
                            line.totalGens > 0 -> (line.doneGens * 100 / line.totalGens).toInt().coerceIn(0, 100)
                            else -> -1
                        }
                        if (pct >= 0) {
                            append("  ")
                            append(pct)
                            append('%')
                        }
                        if (total > 0) {
                            append("  ")
                            append(TransferFormat.formatBytes(done))
                            append(" / ")
                            append(TransferFormat.formatBytes(total))
                        } else if (done > 0) {
                            append("  ")
                            append(TransferFormat.formatBytes(done))
                        }
                        append("  ")
                        append(TransferFormat.formatSpeed(line.bytesPerSec))
                        append("  ")
                        if (eta == null && !line.complete && remain > 0) {
                            append(etaUnknown)
                        } else if (eta != null) {
                            append(etaKnown)
                        }
                    }
                },
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(horizontal = 4.dp),
            )
        }
        WifiChatService.ChatLine.Kind.CHAT, WifiChatService.ChatLine.Kind.FILE -> {
            val mine = line.isMine || line.nick == "me"
            val accent = when {
                line.direct -> MaterialTheme.colorScheme.primary
                line.micro -> MaterialTheme.colorScheme.secondary
                else -> MaterialTheme.colorScheme.surfaceVariant
            }
            Column(
                Modifier.fillMaxWidth(),
                horizontalAlignment = if (mine) Alignment.End else Alignment.Start,
            ) {
                Text(
                    text = buildString {
                        append(time)
                        append("  ")
                        append(if (line.direct) "E2EE" else if (line.micro) "1-SSID" else "NEARBY")
                        append("  ")
                        append(line.nick)
                        if (line.peerId.isNotEmpty() && !mine) {
                            append('#')
                            append(line.peerId.take(4))
                        }
                    },
                    style = MaterialTheme.typography.labelSmall,
                    color = if (mine) MaterialTheme.colorScheme.onSurfaceVariant else MaterialTheme.colorScheme.primary,
                    modifier = if (!mine && line.peerId.isNotEmpty()) {
                        Modifier.clickable { onPeerClick(line.peerId, line.nick) }
                    } else {
                        Modifier
                    },
                )
                Surface(
                    shape = RoundedCornerShape(
                        topStart = 14.dp,
                        topEnd = 14.dp,
                        bottomStart = if (mine) 14.dp else 4.dp,
                        bottomEnd = if (mine) 4.dp else 14.dp,
                    ),
                    color = if (mine) MaterialTheme.colorScheme.primary.copy(alpha = 0.18f) else accent.copy(alpha = 0.35f),
                    modifier = if (!mine && line.peerId.isNotEmpty()) {
                        Modifier.clickable { onPeerClick(line.peerId, line.nick) }
                    } else {
                        Modifier
                    },
                ) {
                    Column(Modifier.padding(horizontal = 12.dp, vertical = 8.dp)) {
                        if (line.kind == WifiChatService.ChatLine.Kind.FILE && TransferFormat.isImageFile(line.path.ifBlank { line.text })) {
                            FileImagePreview(
                                path = line.path,
                                name = line.text,
                                inProgress = !line.complete && (line.size > 0 || line.totalBytes > 0),
                            )
                            Spacer(Modifier.height(6.dp))
                        }
                        Text(
                            text = if (line.kind == WifiChatService.ChatLine.Kind.FILE) {
                                val shown = if (line.size > 0) line.size else line.totalBytes
                                val icon = if (TransferFormat.isImageFile(line.path.ifBlank { line.text })) "🖼" else "📎"
                                "$icon ${line.text} (${TransferFormat.formatBytes(shown)})"
                            } else {
                                line.text
                            },
                            style = MaterialTheme.typography.bodyLarge,
                        )
                        if (line.kind == WifiChatService.ChatLine.Kind.FILE) {
                            FileTransferMeta(line)
                            if (line.path.isNotBlank() && !TransferFormat.isImageFile(line.path.ifBlank { line.text })) {
                                Text(
                                    text = line.path,
                                    style = MaterialTheme.typography.labelSmall,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                    maxLines = 2,
                                    overflow = TextOverflow.Ellipsis,
                                )
                            }
                        }
                    }
                }
            }
        }
    }
}


@Composable
private fun TransferStatusBar(link: WifiChatService.LinkState) {
    val active = !link.transferComplete && (link.sending || link.transferLabel.isNotBlank())
    if (!active) return
    val total = link.transferTotalBytes
    val done = link.transferBytes
    val pct = TransferFormat.percent(done, total)
    val remain = if (total > done) total - done else 0L
    val eta = TransferFormat.formatEta(remain, link.transferBytesPerSec)
    val label = link.transferLabel.removePrefix("file:")
    val etaText = if (eta == null) stringResource(R.string.transfer_eta_unknown)
    else stringResource(R.string.transfer_eta, eta)
    val dir = link.transferDirection.uppercase()
    Column(
        Modifier
            .fillMaxWidth()
            .padding(horizontal = 16.dp, vertical = 4.dp),
    ) {
        Text(
            text = buildString {
                if (dir.isNotBlank()) {
                    append(dir)
                    append("  ")
                }
                append(label)
                append("  ")
                append(TransferFormat.formatSpeed(link.transferBytesPerSec))
                append("  ")
                append(etaText)
                if (total > 0) {
                    append("  ")
                    append(pct)
                    append("%  ")
                    append(TransferFormat.formatBytes(done))
                    append(" / ")
                    append(TransferFormat.formatBytes(total))
                }
            },
            style = MaterialTheme.typography.labelSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
        )
        if (total > 0) {
            Spacer(Modifier.height(4.dp))
            LinearProgressIndicator(
                progress = { (if (total > 0) done.toFloat() / total.toFloat() else 0f).coerceIn(0f, 1f) },
                modifier = Modifier.fillMaxWidth(),
            )
        } else {
            Spacer(Modifier.height(4.dp))
            LinearProgressIndicator(modifier = Modifier.fillMaxWidth())
        }
    }
}

@Composable
private fun FileTransferMeta(line: WifiChatService.ChatLine) {
    val total = if (line.totalBytes > 0) line.totalBytes else line.size
    val inFlight = !line.complete && (total > 0 || line.bytesPerSec > 0)
    if (!inFlight && line.bytesPerSec <= 0.0) return
    val done = line.bytes
    val remain = if (total > done) total - done else 0L
    val eta = TransferFormat.formatEta(remain, line.bytesPerSec)
    val etaText = if (!inFlight) null
    else if (eta == null) stringResource(R.string.transfer_eta_unknown)
    else stringResource(R.string.transfer_eta, eta)
    if (inFlight && total > 0) {
        Spacer(Modifier.height(6.dp))
        LinearProgressIndicator(
            progress = { (done.toFloat() / total.toFloat()).coerceIn(0f, 1f) },
            modifier = Modifier.fillMaxWidth(),
        )
    }
    val parts = buildList {
        if (inFlight && total > 0) add("${TransferFormat.percent(done, total)}%")
        if (inFlight && total > 0) add("${TransferFormat.formatBytes(done)} / ${TransferFormat.formatBytes(total)}")
        if (line.bytesPerSec > 0 || inFlight) add(TransferFormat.formatSpeed(line.bytesPerSec))
        if (etaText != null) add(etaText)
    }
    if (parts.isNotEmpty()) {
        Spacer(Modifier.height(4.dp))
        Text(
            text = parts.joinToString("  "),
            style = MaterialTheme.typography.labelSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

@Composable
private fun FileImagePreview(path: String, name: String, inProgress: Boolean) {
    val bmp by produceState<ImageBitmap?>(initialValue = null, path) {
        value = if (path.isBlank()) null else withContext(Dispatchers.IO) { decodeImagePreview(path) }
    }
    Box(
        modifier = Modifier
            .fillMaxWidth()
            .heightIn(min = 80.dp, max = 240.dp)
            .clip(RoundedCornerShape(10.dp)),
        contentAlignment = Alignment.Center,
    ) {
        if (bmp != null) {
            Image(
                bitmap = bmp!!,
                contentDescription = name,
                contentScale = ContentScale.Crop,
                modifier = Modifier.fillMaxWidth(),
            )
        } else {
            Text(
                text = "🖼",
                style = MaterialTheme.typography.headlineMedium,
                modifier = Modifier.padding(24.dp),
            )
        }
        if (inProgress) {
            LinearProgressIndicator(
                modifier = Modifier
                    .fillMaxWidth()
                    .align(Alignment.BottomCenter),
            )
        }
    }
}

private fun decodeImagePreview(path: String): ImageBitmap? {
    val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
    BitmapFactory.decodeFile(path, bounds)
    if (bounds.outWidth <= 0 || bounds.outHeight <= 0) return null
    val maxDim = 720
    var sample = 1
    var w = bounds.outWidth
    var h = bounds.outHeight
    while (w / sample > maxDim || h / sample > maxDim) {
        sample *= 2
    }
    val opts = BitmapFactory.Options().apply { inSampleSize = sample }
    val bmp = BitmapFactory.decodeFile(path, opts) ?: return null
    return bmp.asImageBitmap()
}


@Composable
private fun Composer(
    draft: String,
    enabled: Boolean,
    sending: Boolean,
    placeholderText: String,
    onDraft: (String) -> Unit,
    onSend: () -> Unit,
    onAttach: () -> Unit,
    onAttachImage: () -> Unit,
    canRetry: Boolean,
    onRetry: () -> Unit,
) {
    Surface(
        color = MaterialTheme.colorScheme.surface.copy(alpha = 0.95f),
        tonalElevation = 0.dp,
    ) {
        Row(
            Modifier
                .fillMaxWidth()
                .padding(horizontal = 12.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            if (canRetry) {
                IconButton(onClick = onRetry) {
                    Icon(Icons.Default.Refresh, contentDescription = stringResource(R.string.cd_retry_file))
                }
            }
            IconButton(onClick = onAttachImage, enabled = enabled) {
                Icon(Icons.Default.Image, contentDescription = stringResource(R.string.cd_send_image))
            }
            IconButton(onClick = onAttach, enabled = enabled) {
                Icon(Icons.Default.AttachFile, contentDescription = stringResource(R.string.cd_send_file))
            }
            OutlinedTextField(
                value = draft,
                onValueChange = onDraft,
                modifier = Modifier.weight(1f),
                enabled = enabled,
                placeholder = { Text(placeholderText, maxLines = 1, overflow = TextOverflow.Ellipsis) },
                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Send),
                keyboardActions = KeyboardActions(onSend = { if (enabled && draft.isNotBlank()) onSend() }),
                maxLines = 4,
            )
            Spacer(Modifier.width(6.dp))
            IconButton(onClick = onSend, enabled = enabled && draft.isNotBlank()) {
                Icon(Icons.AutoMirrored.Filled.Send, contentDescription = stringResource(R.string.cd_send))
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun HelpSheet(
    onDismiss: () -> Unit,
    onActivateTx: () -> Unit,
) {
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)
    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = sheetState) {
        Column(
            Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = 20.dp, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(stringResource(R.string.help_title), style = MaterialTheme.typography.headlineMedium)

            HelpSection(
                title = stringResource(R.string.help_s1_title),
                body = stringResource(R.string.help_s1_body),
            )
            HelpSection(
                title = stringResource(R.string.help_s2_title),
                body = stringResource(R.string.help_s2_body),
            )
            HelpSection(
                title = stringResource(R.string.help_s3_title),
                body = stringResource(R.string.help_s3_body),
            )
            HelpSection(
                title = stringResource(R.string.help_s4_title),
                body = stringResource(R.string.help_s4_body),
            )

            FilledTonalButton(
                onClick = onActivateTx,
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text(stringResource(R.string.btn_activate_softap))
            }
            Button(
                onClick = onDismiss,
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text(stringResource(R.string.btn_got_it))
            }
            Spacer(Modifier.height(16.dp))
        }
    }
}

@Composable
private fun HelpSection(title: String, body: String) {
    Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
        Text(title, style = MaterialTheme.typography.titleMedium, color = MaterialTheme.colorScheme.primary)
        Text(body, style = MaterialTheme.typography.bodyMedium, color = MaterialTheme.colorScheme.onSurfaceVariant)
    }
}

@Composable
private fun BoardGrid(
    boards: List<WifiChatService.BoardRow>,
    modifier: Modifier = Modifier,
) {
    if (boards.isEmpty()) {
        Box(modifier.padding(24.dp), contentAlignment = Alignment.Center) {
            Text(stringResource(R.string.boards_empty), style = MaterialTheme.typography.bodyMedium)
        }
        return
    }
    LazyColumn(
        modifier = modifier,
        contentPadding = PaddingValues(horizontal = 16.dp, vertical = 8.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        items(boards, key = { it.id }) { b ->
            Surface(
                shape = RoundedCornerShape(10.dp),
                color = if (b.own) {
                    MaterialTheme.colorScheme.primaryContainer.copy(alpha = 0.45f)
                } else {
                    MaterialTheme.colorScheme.surfaceVariant.copy(alpha = 0.5f)
                },
                modifier = Modifier.fillMaxWidth(),
            ) {
                Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    Text(
                        text = if (b.own) stringResource(R.string.boards_own, b.id) else b.id,
                        style = MaterialTheme.typography.titleSmall,
                    )
                    Text(
                        text = stringResource(R.string.boards_meta, b.rev, b.hex.length / 2),
                        style = MaterialTheme.typography.labelSmall,
                    )
                    Text(
                        text = b.ssid.ifBlank { stringResource(R.string.boards_empty_payload) },
                        style = MaterialTheme.typography.bodySmall,
                    )
                }
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun SettingsSheet(
    prefsNick: String,
    prefsKey: String,
    stealth: Boolean,
    rxOnly: Boolean,
    prefix: String,
    language: String,
    transport: String,
    tcpServer: String,
    tcpRoom: String,
    tcpToken: String,
    tcpTLS: Boolean,
    tcpTLSInsecure: Boolean,
    privilege: PrivilegeShell.Backend,
    canTransmit: Boolean,
    mocked: Boolean = false,
    onDismiss: () -> Unit,
    onSaveNick: (String) -> Unit,
    onSaveKey: (String) -> Unit,
    onStealth: (Boolean) -> Unit,
    onRxOnly: (Boolean) -> Unit,
    onPrefix: (String) -> Unit,
    onLanguage: (String) -> Unit,
    onTransport: (String) -> Unit,
    onTcpServer: (String) -> Unit,
    onTcpRoom: (String) -> Unit,
    onTcpToken: (String) -> Unit,
    onTcpTLS: (Boolean) -> Unit,
    onTcpTLSInsecure: (Boolean) -> Unit,
    onActivateAdb: () -> Unit,
    onRequestShizuku: () -> Unit,
) {
    var nick by remember(prefsNick) { mutableStateOf(prefsNick) }
    var key by remember(prefsKey) { mutableStateOf(prefsKey) }
    var pref by remember(prefix) { mutableStateOf(prefix) }
    var server by remember(tcpServer) { mutableStateOf(tcpServer) }
    var room by remember(tcpRoom) { mutableStateOf(tcpRoom) }
    var token by remember(tcpToken) { mutableStateOf(tcpToken) }
    var tls by remember(tcpTLS) { mutableStateOf(tcpTLS) }
    var tlsInsecure by remember(tcpTLSInsecure) { mutableStateOf(tcpTLSInsecure) }
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)

    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = sheetState) {
        Column(
            Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = 20.dp, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(stringResource(R.string.settings_title), style = MaterialTheme.typography.headlineMedium)

            Text(stringResource(R.string.settings_language), style = MaterialTheme.typography.titleSmall)
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                FilterChip(
                    selected = language == ChatPrefs.LANG_SYSTEM,
                    onClick = { onLanguage(ChatPrefs.LANG_SYSTEM) },
                    label = { Text(stringResource(R.string.lang_system)) },
                )
                FilterChip(
                    selected = language == ChatPrefs.LANG_ZH,
                    onClick = { onLanguage(ChatPrefs.LANG_ZH) },
                    label = { Text(stringResource(R.string.lang_zh)) },
                )
                FilterChip(
                    selected = language == ChatPrefs.LANG_EN,
                    onClick = { onLanguage(ChatPrefs.LANG_EN) },
                    label = { Text(stringResource(R.string.lang_en)) },
                )
            }

            Text(stringResource(R.string.settings_transport), style = MaterialTheme.typography.titleSmall)
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                FilterChip(
                    selected = transport == ChatPrefs.TRANSPORT_WIFI,
                    onClick = { onTransport(ChatPrefs.TRANSPORT_WIFI) },
                    label = { Text(stringResource(R.string.settings_transport_wifi)) },
                )
                FilterChip(
                    selected = transport == ChatPrefs.TRANSPORT_TCP,
                    onClick = { onTransport(ChatPrefs.TRANSPORT_TCP) },
                    label = { Text(stringResource(R.string.settings_transport_tcp)) },
                )
            }
            if (transport == ChatPrefs.TRANSPORT_TCP) {
                OutlinedTextField(
                    value = server,
                    onValueChange = { server = it },
                    label = { Text(stringResource(R.string.settings_tcp_server)) },
                    placeholder = { Text(stringResource(R.string.settings_tcp_server_hint)) },
                    modifier = Modifier.fillMaxWidth(),
                    singleLine = true,
                )
                OutlinedTextField(
                    value = room,
                    onValueChange = { room = it },
                    label = { Text(stringResource(R.string.settings_tcp_room)) },
                    placeholder = { Text("lobby") },
                    modifier = Modifier.fillMaxWidth(),
                    singleLine = true,
                )
                OutlinedTextField(
                    value = token,
                    onValueChange = { token = it },
                    label = { Text(stringResource(R.string.settings_tcp_token)) },
                    placeholder = { Text(stringResource(R.string.settings_tcp_token_hint)) },
                    modifier = Modifier.fillMaxWidth(),
                    singleLine = true,
                )
                Row(verticalAlignment = Alignment.CenterVertically) {
                    Checkbox(checked = tls, onCheckedChange = { tls = it })
                    Text(stringResource(R.string.settings_tcp_tls))
                }
                if (tls) {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Checkbox(checked = tlsInsecure, onCheckedChange = { tlsInsecure = it })
                        Text(stringResource(R.string.settings_tcp_tls_insecure))
                    }
                }
                Text(stringResource(R.string.settings_tcp_hint), style = MaterialTheme.typography.bodySmall)
            }

            OutlinedTextField(
                value = nick,
                onValueChange = { nick = it },
                label = { Text(stringResource(R.string.settings_nick_label)) },
                placeholder = { Text(stringResource(R.string.settings_nick_hint)) },
                modifier = Modifier.fillMaxWidth(),
                singleLine = true,
            )
            OutlinedTextField(
                value = key,
                onValueChange = { key = it },
                label = { Text(stringResource(R.string.settings_room_key_label)) },
                modifier = Modifier.fillMaxWidth(),
                singleLine = true,
            )
            OutlinedTextField(
                value = pref,
                onValueChange = { pref = it },
                label = { Text(stringResource(R.string.settings_prefix_label)) },
                placeholder = { Text(stringResource(R.string.settings_prefix_hint)) },
                modifier = Modifier.fillMaxWidth(),
                singleLine = true,
            )
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(stringResource(R.string.settings_stealth), Modifier.weight(1f))
                Switch(checked = stealth, onCheckedChange = onStealth)
            }
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(stringResource(R.string.settings_rx_only), Modifier.weight(1f))
                Switch(checked = rxOnly, onCheckedChange = onRxOnly)
            }
            HorizontalDivider()
            if (mocked) {
                Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    Text(stringResource(R.string.settings_link_channel))
                    Text(
                        stringResource(R.string.settings_link_mock),
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            } else if (canTransmit && privilege == PrivilegeShell.Backend.NONE) {
                // Wi-Fi Aware carries the frames, so there is nothing to activate: no
                // developer options, no wireless debugging, no pairing, no root.
                Column(verticalArrangement = Arrangement.spacedBy(4.dp)) {
                    Text(stringResource(R.string.settings_link_channel))
                    Text(
                        stringResource(R.string.settings_link_aware),
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            } else {
                Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    Text(stringResource(R.string.settings_softap_privilege))
                    Text(
                        when (privilege) {
                            PrivilegeShell.Backend.ADB -> stringResource(R.string.privilege_adb_connected)
                            PrivilegeShell.Backend.SHIZUKU -> stringResource(R.string.privilege_shizuku_ready)
                            PrivilegeShell.Backend.NONE -> stringResource(R.string.privilege_none)
                        },
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    FilledTonalButton(
                        onClick = onActivateAdb,
                        modifier = Modifier.fillMaxWidth(),
                    ) {
                        Text(stringResource(R.string.btn_activate_softap))
                    }
                    if (privilege != PrivilegeShell.Backend.SHIZUKU) {
                        TextButton(onClick = onRequestShizuku) {
                            Text(stringResource(R.string.btn_request_shizuku))
                        }
                    }
                }
            }
            Button(
                onClick = {
                    onSaveNick(nick.trim())
                    onSaveKey(key)
                    onPrefix(pref.trim())
                    onTcpServer(server.trim())
                    onTcpRoom(room.trim().ifBlank { "lobby" })
                    onTcpToken(token.trim())
                    onTcpTLS(tls)
                    onTcpTLSInsecure(tlsInsecure)
                    onDismiss()
                },
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text(stringResource(R.string.btn_save))
            }
            Spacer(Modifier.height(16.dp))
        }
    }
}

@Composable
private fun peerSeenLabel(ageMs: Long): String {
    return if (ageMs < 2_000) {
        stringResource(R.string.peers_seen_now)
    } else {
        stringResource(R.string.peers_seen_ago, (ageMs / 1000).coerceAtLeast(1))
    }
}

@Composable
private fun PeersDialog(
    peers: List<WifiChatService.PeerRow>,
    onDismiss: () -> Unit,
    onStartDm: (WifiChatService.PeerRow) -> Unit,
) {
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(stringResource(R.string.peers_title)) },
        text = {
            if (peers.isEmpty()) {
                Text(stringResource(R.string.peers_empty))
            } else {
                Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    peers.forEach { p ->
                        Surface(
                            shape = RoundedCornerShape(8.dp),
                            color = MaterialTheme.colorScheme.surfaceVariant.copy(alpha = 0.4f),
                            modifier = Modifier
                                .fillMaxWidth()
                                .clickable { onStartDm(p) },
                        ) {
                            Text(
                                "${p.nick}  #${p.peerId.take(4)}  SAS=${p.sas}  RSSI=${p.signal}  ${peerSeenLabel(p.ageMs)}",
                                style = MaterialTheme.typography.bodyMedium,
                                modifier = Modifier.padding(10.dp),
                            )
                        }
                    }
                }
            }
        },
        confirmButton = {
            TextButton(onClick = onDismiss) { Text(stringResource(R.string.peers_close)) }
        },
    )
}
