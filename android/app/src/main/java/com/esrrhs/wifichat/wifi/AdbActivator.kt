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
        val cr = context.contentResolver
        val dev = readGlobal(cr, "development_settings_enabled")
        val adb = readGlobal(cr, "adb_enabled")
        val adbWifi = readGlobal(cr, "adb_wifi_enabled")
        Log.i(TAG, "dev-options dev=$dev adb=$adb adbWifi=$adbWifi")
        // development_settings_enabled is the direct signal, but some vendor builds only expose
        // it through the ADB switches (both live under developer options).
        return dev.isTrue() || adb.isTrue() || adbWifi.isTrue()
    }

    private fun readGlobal(cr: android.content.ContentResolver, key: String): String? =
        try {
            Settings.Global.getString(cr, key)
        } catch (t: Throwable) {
            Log.w(TAG, "read global $key failed: ${t.javaClass.simpleName}")
            null
        }

    private fun String?.isTrue(): Boolean {
        val v = this?.trim()?.lowercase() ?: return false
        return v == "1" || v == "true"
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
     * pairing port is auto-discovered via mDNS / loopback scan.
     *
     * Ports are tried in parallel: the pairing port answers TLS1.3 immediately while the plain adb
     * connect port stalls until the handshake timeout, so serial probing wasted seconds — long
     * enough for the system to freeze this backgrounded process and abort pairing entirely.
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
        val ports = AdbShellController.pairPorts(context)
        if (ports.isEmpty()) {
            return@withContext Result.failure(
                IllegalStateException(lctx.getString(R.string.pair_err_no_port)),
            )
        }
        // 配对弹窗打开时，回环上同时开着「配对端口」和「连接端口」。把这份列表留给紧随其后的
        // ensureConnected()，可直接命中连接端口，省掉一次 3 秒全段扫描（广播只有 10 秒预算）。
        AdbShellController.rememberPorts(*ports)

        // Result is a value class: storing it directly in AtomicReference compares unboxed
        // identities, so wrap it in a plain object to keep compareAndSet semantics correct.
        val winner = java.util.concurrent.atomic.AtomicReference<Outcome?>(null)
        val lastFail = java.util.concurrent.atomic.AtomicReference<Outcome?>(null)
        val winnerLatch = java.util.concurrent.CountDownLatch(1)
        val allDone = java.util.concurrent.CountDownLatch(ports.size)
        val pool = java.util.concurrent.Executors.newFixedThreadPool(ports.size.coerceIn(2, 6))
        for (port in ports) {
            pool.execute {
                try {
                    if (winner.get() == null) {
                        val r = pairNow(context, port, cleanCode)
                        if (r.isSuccess) {
                            winner.compareAndSet(null, Outcome(r))
                            winnerLatch.countDown()
                        } else {
                            lastFail.compareAndSet(null, Outcome(r))
                        }
                    }
                } finally {
                    allDone.countDown()
                }
            }
        }
        try {
            val deadline = System.currentTimeMillis() + 2500
            while (System.currentTimeMillis() < deadline) {
                if (winnerLatch.await(100, java.util.concurrent.TimeUnit.MILLISECONDS)) break
                if (allDone.count == 0L) break
            }
        } catch (_: InterruptedException) {
            Thread.currentThread().interrupt()
        } finally {
            pool.shutdownNow()
        }
        winner.get()?.result ?: lastFail.get()?.result
            ?: Result.failure(IllegalStateException(lctx.getString(R.string.pair_err_no_port)))
    }

    private class Outcome(val result: Result<String>)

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
        pairNow(context, pairPort, code, host)
    }

    /** Blocking implementation of [pair]; callers must be on a background thread. */
    private fun pairNow(
        context: Context,
        pairPort: Int,
        code: String,
        host: String = "127.0.0.1",
    ): Result<String> {
        val lctx = LocaleHelper.localizedContext(context, LocaleHelper.getSavedLanguage(context))
        AdbKeyStore.ensureIdentity(context)
        if (pairPort <= 0) {
            return Result.failure(
                IllegalArgumentException(lctx.getString(R.string.pair_err_no_port)),
            )
        }
        val cleanCode = code.trim()
        if (!isValidPairingCode(cleanCode)) {
            return Result.failure(
                IllegalArgumentException(lctx.getString(R.string.pair_err_invalid_code)),
            )
        }
        val r = AdbPairClient.pair(host, pairPort, cleanCode)
        if (!r.ok) {
            Log.w(TAG, "pair failed on port $pairPort: ${r.message}")
            return Result.failure(
                IllegalStateException(r.message ?: lctx.getString(R.string.adb_pair_failed)),
            )
        }
        PairState.markPaired(context)
        // Immediately open a shell session so SoftAP commands work.
        val connected = AdbShellController.ensureConnected()
        if (!connected) {
            return Result.success(lctx.getString(R.string.pair_ok_pending))
        }
        return Result.success(lctx.getString(R.string.pair_ok_ready))
    }

    suspend fun reconnect(context: Context): Boolean = withContext(Dispatchers.IO) {
        AdbKeyStore.ensureIdentity(context)
        AdbShellController.ensureConnected()
    }
}
