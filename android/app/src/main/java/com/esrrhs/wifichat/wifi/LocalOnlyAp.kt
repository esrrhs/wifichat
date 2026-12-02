package com.esrrhs.wifichat.wifi

import android.content.Context
import android.net.wifi.SoftApConfiguration
import android.net.wifi.WifiManager
import android.os.Build
import android.util.Log
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executor
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference

/**
 * SoftAP with an app-chosen SSID, without any privileged shell.
 *
 * Android 17 rejects `cmd wifi start-softap` for uid 2000 even from a real adb shell
 * (`SecurityException: Uid 2000 does not have access to start-softap wifi command`), so the
 * embedded wireless-debug shell can no longer publish the beacon SSID. `WifiManager`
 * `startLocalOnlyHotspotWithConfiguration` (API 34+) is a public-app API and does honour the
 * supplied [SoftApConfiguration] SSID.
 *
 * Switching the SSID means stop + start (1-3 s), so [publish] is fire-and-forget: the caller
 * (the Go engine, one SSID per dwell tick) never blocks, and stale requests are dropped here.
 */
object LocalOnlyAp {
    private const val TAG = "LocalOnlyAp"
    private const val START_TIMEOUT_MS = 6000L
    /** Give the framework a moment to tear the old AP down before starting the next one. */
    private const val RESTART_GAP_MS = 150L

    private val worker = Executors.newSingleThreadExecutor { r ->
        Thread(r, "lohs-ap").apply { isDaemon = true }
    }
    private val requested = AtomicReference<String?>(null)
    private val lock = Any()

    @Volatile private var reservation: WifiManager.LocalOnlyHotspotReservation? = null
    @Volatile private var liveSsid: String? = null
    @Volatile private var lastError: String? = null

    private val supported: Boolean by lazy { probeSupport() }

    fun isSupported(): Boolean = supported

    fun lastErrorText(): String? = lastError

    fun isRunning(): Boolean = reservation != null

    /** Latest SSID we asked the system to publish, or null when stopped. */
    fun currentSsid(): String? = liveSsid

    /** Queue an SSID change; returns immediately. `null`/empty stops the AP. */
    fun publish(ctx: Context, ssid: String?) {
        if (!supported) {
            lastError = "local-only hotspot unsupported"
            return
        }
        val app = ctx.applicationContext
        if (ssid.isNullOrEmpty()) {
            requested.set(null)
            worker.execute { stopInternal() }
            return
        }
        requested.set(ssid)
        worker.execute { drain(app) }
    }

    fun stop() {
        requested.set(null)
        if (!supported) return
        worker.execute { stopInternal() }
    }

    /** Applies the most recent request, skipping anything already superseded. */
    private fun drain(ctx: Context) {
        var guard = 0
        while (guard++ < 4) {
            val want = requested.get() ?: return
            if (want == liveSsid && reservation != null) return
            start(ctx, want)
            if (requested.get() == want) return
        }
    }

    private fun start(ctx: Context, ssid: String) {
        val wifi = ctx.getSystemService(Context.WIFI_SERVICE) as? WifiManager
        if (wifi == null) {
            lastError = "no WifiManager"
            return
        }
        val cfg = try {
            buildConfig(ssid)
        } catch (t: Throwable) {
            lastError = "ssid rejected (bytes=${ssid.toByteArray().size}): ${t.message}"
            Log.w(TAG, lastError!!)
            return
        }
        stopInternal()
        Thread.sleep(RESTART_GAP_MS)
        val latch = CountDownLatch(1)
        val failure = AtomicReference<String?>(null)
        val started = AtomicReference<WifiManager.LocalOnlyHotspotReservation?>(null)
        val direct = Executor { r -> r.run() }
        try {
            wifi.startLocalOnlyHotspotWithConfiguration(
                cfg,
                direct,
                object : WifiManager.LocalOnlyHotspotCallback() {
                    override fun onStarted(res: WifiManager.LocalOnlyHotspotReservation) {
                        started.set(res)
                        latch.countDown()
                    }

                    override fun onFailed(reason: Int) {
                        failure.set("failed reason=$reason")
                        latch.countDown()
                    }

                    override fun onStopped() {
                        synchronized(lock) {
                            reservation = null
                            liveSsid = null
                        }
                    }
                },
            )
            latch.await(START_TIMEOUT_MS, TimeUnit.MILLISECONDS)
        } catch (t: Throwable) {
            failure.set("${t.javaClass.simpleName}: ${t.message}")
        }
        val res = started.get()
        if (res != null) {
            synchronized(lock) {
                reservation = res
                liveSsid = ssid
            }
            lastError = null
            Log.i(TAG, "local-only AP up ssid=$ssid bytes=${ssid.toByteArray().size}")
        } else {
            lastError = failure.get() ?: "start timed out"
            Log.w(TAG, "local-only AP start failed ssid=$ssid err=$lastError")
        }
    }

    /**
     * API 37 的 Builder 只保留 setWifiSsid(WifiSsid)，setSsid(String) 已移除；
     * API 34-36 仍是 setSsid(String)。用反射兼容两代，避免为一个方法分裂逻辑。
     */
    private fun buildConfig(ssid: String): SoftApConfiguration {
        val builder = SoftApConfiguration.Builder()
        val bytes = ssid.toByteArray(Charsets.UTF_8)
        try {
            val wifiSsidClass = Class.forName("android.net.wifi.WifiSsid")
            val wifiSsid = wifiSsidClass.getMethod("fromBytes", ByteArray::class.java)
                .invoke(null, bytes)
            builder.javaClass.getMethod("setWifiSsid", wifiSsidClass).invoke(builder, wifiSsid)
            val cfg = builder.build()
            Log.i(TAG, "config built, requested=$ssid readback=${readbackSsid(cfg)}")
            return cfg
        } catch (t: Throwable) {
            Log.d(TAG, "setWifiSsid unavailable (${t.javaClass.simpleName}), trying setSsid")
        }
        builder.javaClass.getMethod("setSsid", String::class.java).invoke(builder, ssid)
        val cfg = builder.build()
        Log.i(TAG, "config built (setSsid), requested=$ssid readback=${readbackSsid(cfg)}")
        return cfg
    }

    /** 读回 SoftApConfiguration 里实际存下的 SSID，用于确认系统是否接受自定义值。 */
    private fun readbackSsid(cfg: SoftApConfiguration): String {
        return try {
            val m = cfg.javaClass.getMethod("getWifiSsid")
            val ws = m.invoke(cfg)
            if (ws == null) "<null>" else ws.toString()
        } catch (t: Throwable) {
            try {
                cfg.javaClass.getMethod("getSsid").invoke(cfg)?.toString() ?: "<null>"
            } catch (t2: Throwable) {
                "<unreadable:${t.javaClass.simpleName}>"
            }
        }
    }

    private fun stopInternal() {        val res = synchronized(lock) {
            val r = reservation
            reservation = null
            liveSsid = null
            r
        }
        if (res != null) {
            try {
                res.close()
                Log.i(TAG, "local-only AP stopped")
            } catch (t: Throwable) {
                Log.w(TAG, "close reservation failed", t)
            }
        }
    }

    private fun probeSupport(): Boolean {
        if (Build.VERSION.SDK_INT < 34) return false
        return try {
            WifiManager::class.java.getMethod(
                "startLocalOnlyHotspotWithConfiguration",
                SoftApConfiguration::class.java,
                Executor::class.java,
                WifiManager.LocalOnlyHotspotCallback::class.java,
            )
            true
        } catch (t: Throwable) {
            Log.w(TAG, "startLocalOnlyHotspotWithConfiguration unavailable: ${t.javaClass.simpleName}")
            false
        }
    }
}
