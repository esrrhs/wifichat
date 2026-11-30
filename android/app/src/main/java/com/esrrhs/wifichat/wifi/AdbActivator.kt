package com.esrrhs.wifichat.wifi

import android.content.Context
import android.content.Intent
import android.provider.Settings
import android.util.Log
import com.esrrhs.wifichat.R
import com.esrrhs.wifichat.data.LocaleHelper
import com.wirelessdebug.PairState
import com.wirelessdebug.service.AdbKeyStore
import com.wirelessdebug.service.AdbPairClient
import com.wirelessdebug.service.AdbShellController
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

/**
 * Guides / performs one-shot wireless-debugging pairing for the embedded ADB runtime.
 */
object AdbActivator {
    private const val TAG = "AdbActivator"

    data class Status(
        val developerOptionsEnabled: Boolean,
        val paired: Boolean,
        val connected: Boolean,
        val authRejected: Boolean,
        val backend: PrivilegeShell.Backend,
    )

    fun isDeveloperOptionsEnabled(context: Context): Boolean {
        return try {
            Settings.Global.getInt(
                context.contentResolver,
                Settings.Global.DEVELOPMENT_SETTINGS_ENABLED,
                0,
            ) != 0
        } catch (_: Throwable) {
            false
        }
    }

    fun status(context: Context): Status {
        AdbKeyStore.ensureIdentity(context)
        return Status(
            developerOptionsEnabled = isDeveloperOptionsEnabled(context),
            paired = PairState.isPaired(context),
            connected = AdbShellController.isConnected(),
            authRejected = AdbShellController.isAuthRejected(),
            backend = PrivilegeShell.backend(),
        )
    }

    fun openDeveloperSettings(context: Context) {
        val intents = if (isDeveloperOptionsEnabled(context)) {
            listOf(
                Intent("android.settings.APPLICATION_DEVELOPMENT_SETTINGS"),
                Intent(Settings.ACTION_APPLICATION_DEVELOPMENT_SETTINGS),
                Intent(Settings.ACTION_SETTINGS),
            )
        } else {
            listOf(
                Intent(Settings.ACTION_DEVICE_INFO_SETTINGS),
                Intent(Settings.ACTION_SETTINGS),
            )
        }
        startFirstIntent(context, intents)
    }

    fun openWirelessDebuggingSettings(context: Context) {
        val intents = listOf(
            Intent("android.settings.APPLICATION_DEVELOPMENT_SETTINGS"),
            Intent(Settings.ACTION_APPLICATION_DEVELOPMENT_SETTINGS),
            Intent(Settings.ACTION_SETTINGS),
        )
        startFirstIntent(context, intents)
    }

    private fun startFirstIntent(context: Context, intents: List<Intent>) {
        for (i in intents) {
            try {
                i.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                context.startActivity(i)
                return
            } catch (_: Throwable) {
            }
        }
    }

    fun isValidPairingCode(raw: String): Boolean {
        val trimmed = raw.trim()
        return trimmed.length == 6 && trimmed.all { it.isDigit() }
    }

    /** Discover pairing port advertised while the system pairing sheet is open. */
    suspend fun discoverPairPort(context: Context): Int = withContext(Dispatchers.IO) {
        AdbKeyStore.ensureIdentity(context)
        val mdnsPort = AdbShellController.findPairPort(context)
        if (mdnsPort > 0) return@withContext mdnsPort
        AdbShellController.scanPairPort()
    }

    /**
     * Shizuku-style pairing: user only supplies the 6-digit pairing code;
     * pairing port is auto-discovered via mDNS / TLS probe.
     */
    suspend fun pairWithCodeOnly(
        context: Context,
        code: String,
    ): Result<String> = withContext(Dispatchers.IO) {
        val lctx = LocaleHelper.localizedContext(context, LocaleHelper.getSavedLanguage(context))
        val cleanCode = code.trim()
        if (!isValidPairingCode(cleanCode)) {
            return@withContext Result.failure(
                IllegalArgumentException(lctx.getString(R.string.pair_err_invalid_code)),
            )
        }
        AdbKeyStore.ensureIdentity(context)
        val port = discoverPairPort(context)
        if (port <= 0) {
            return@withContext Result.failure(
                IllegalStateException(lctx.getString(R.string.pair_err_no_port)),
            )
        }
        pair(context, port, cleanCode)
    }

    /**
     * Pair with the 6-digit code shown by the system wireless-debugging UI.
     * [host] defaults to loopback; [pairPort] comes from the pairing sheet / mDNS.
     */
    suspend fun pair(
        context: Context,
        pairPort: Int,
        code: String,
        host: String = "127.0.0.1",
    ): Result<String> = withContext(Dispatchers.IO) {
        val lctx = LocaleHelper.localizedContext(context, LocaleHelper.getSavedLanguage(context))
        AdbKeyStore.ensureIdentity(context)
        if (pairPort <= 0) {
            return@withContext Result.failure(
                IllegalArgumentException(lctx.getString(R.string.pair_err_no_port)),
            )
        }
        val cleanCode = code.trim()
        if (!isValidPairingCode(cleanCode)) {
            return@withContext Result.failure(
                IllegalArgumentException(lctx.getString(R.string.pair_err_invalid_code)),
            )
        }
        val r = AdbPairClient.pair(host, pairPort, cleanCode)
        if (!r.ok) {
            Log.w(TAG, "pair failed: ${r.message}")
            return@withContext Result.failure(
                IllegalStateException(r.message ?: lctx.getString(R.string.adb_pair_failed)),
            )
        }
        PairState.markPaired(context)
        // Immediately open a shell session so SoftAP commands work.
        val connected = AdbShellController.ensureConnected()
        if (!connected) {
            return@withContext Result.success(lctx.getString(R.string.pair_ok_pending))
        }
        Result.success(lctx.getString(R.string.pair_ok_ready))
    }

    suspend fun reconnect(context: Context): Boolean = withContext(Dispatchers.IO) {
        AdbKeyStore.ensureIdentity(context)
        AdbShellController.ensureConnected()
    }
}
