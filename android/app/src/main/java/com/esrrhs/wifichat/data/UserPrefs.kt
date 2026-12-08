package com.esrrhs.wifichat.data

import android.content.Context
import androidx.datastore.preferences.core.booleanPreferencesKey
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.map

private val Context.dataStore by preferencesDataStore("wifichat_prefs")

data class ChatPrefs(
    val nick: String = "",
    val key: String = "",
    val stealth: Boolean = false,
    val rxOnly: Boolean = false,
    val prefix: String = "",
    val language: String = LANG_SYSTEM,
    val transport: String = TRANSPORT_WIFI,
    val tcpServer: String = "",
    val tcpRoom: String = "lobby",
    val tcpToken: String = "",
    val tcpTLS: Boolean = false,
    val tcpTLSInsecure: Boolean = true,
) {
    companion object {
        const val LANG_SYSTEM = "system"
        const val LANG_ZH = "zh"
        const val LANG_EN = "en"
        const val TRANSPORT_WIFI = "wifi"
        const val TRANSPORT_TCP = "tcp"
    }
}

class UserPrefs(private val context: Context) {
    private val nickKey = stringPreferencesKey("nick")
    private val roomKey = stringPreferencesKey("room_key")
    private val stealthKey = booleanPreferencesKey("stealth")
    private val rxOnlyKey = booleanPreferencesKey("rx_only")
    private val prefixKey = stringPreferencesKey("prefix")
    private val languageKey = stringPreferencesKey("language")
    private val transportKey = stringPreferencesKey("transport")
    private val tcpServerKey = stringPreferencesKey("tcp_server")
    private val tcpRoomKey = stringPreferencesKey("tcp_room")
    private val tcpTokenKey = stringPreferencesKey("tcp_token")
    private val tcpTLSKey = booleanPreferencesKey("tcp_tls")
    private val tcpTLSInsecureKey = booleanPreferencesKey("tcp_tls_insecure")

    val flow: Flow<ChatPrefs> = context.dataStore.data.map { p ->
        ChatPrefs(
            nick = p[nickKey].orEmpty(),
            key = p[roomKey].orEmpty(),
            stealth = p[stealthKey] ?: false,
            rxOnly = p[rxOnlyKey] ?: false,
            prefix = p[prefixKey].orEmpty(),
            language = p[languageKey] ?: ChatPrefs.LANG_SYSTEM,
            transport = p[transportKey] ?: ChatPrefs.TRANSPORT_WIFI,
            tcpServer = p[tcpServerKey].orEmpty(),
            tcpRoom = p[tcpRoomKey] ?: "lobby",
            tcpToken = p[tcpTokenKey].orEmpty(),
            tcpTLS = p[tcpTLSKey] ?: false,
            tcpTLSInsecure = p[tcpTLSInsecureKey] ?: true,
        )
    }

    suspend fun update(transform: (ChatPrefs) -> ChatPrefs) {
        context.dataStore.edit { prefs ->
            val cur = ChatPrefs(
                nick = prefs[nickKey].orEmpty(),
                key = prefs[roomKey].orEmpty(),
                stealth = prefs[stealthKey] ?: false,
                rxOnly = prefs[rxOnlyKey] ?: false,
                prefix = prefs[prefixKey].orEmpty(),
                language = prefs[languageKey] ?: ChatPrefs.LANG_SYSTEM,
                transport = prefs[transportKey] ?: ChatPrefs.TRANSPORT_WIFI,
                tcpServer = prefs[tcpServerKey].orEmpty(),
                tcpRoom = prefs[tcpRoomKey] ?: "lobby",
                tcpToken = prefs[tcpTokenKey].orEmpty(),
                tcpTLS = prefs[tcpTLSKey] ?: false,
                tcpTLSInsecure = prefs[tcpTLSInsecureKey] ?: true,
            )
            val next = transform(cur)
            prefs[nickKey] = next.nick
            prefs[roomKey] = next.key
            prefs[stealthKey] = next.stealth
            prefs[rxOnlyKey] = next.rxOnly
            prefs[prefixKey] = next.prefix
            prefs[languageKey] = next.language
            prefs[transportKey] = next.transport
            prefs[tcpServerKey] = next.tcpServer
            prefs[tcpRoomKey] = next.tcpRoom
            prefs[tcpTokenKey] = next.tcpToken
            prefs[tcpTLSKey] = next.tcpTLS
            prefs[tcpTLSInsecureKey] = next.tcpTLSInsecure
        }
    }
}
