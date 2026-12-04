package com.esrrhs.wifichat.wifi

import android.content.Context
import android.net.wifi.aware.AttachCallback
import android.net.wifi.aware.DiscoverySession
import android.net.wifi.aware.DiscoverySessionCallback
import android.net.wifi.aware.PeerHandle
import android.net.wifi.aware.PublishConfig
import android.net.wifi.aware.PublishDiscoverySession
import android.net.wifi.aware.SubscribeConfig
import android.net.wifi.aware.SubscribeDiscoverySession
import android.net.wifi.aware.WifiAwareManager
import android.net.wifi.aware.WifiAwareSession
import android.os.Build
import android.os.Handler
import android.os.HandlerThread
import android.util.Log
import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicReference

/**
 * Wi-Fi Aware (NAN) transport.
 *
 * Android 17 closed every route to publishing a chosen SoftAP SSID: `cmd wifi start-softap`
 * is denied for uid 2000, and `LocalOnlyHotspot` silently renames the AP to `AndroidShare_NNNN`.
 * NAN is the remaining no-infrastructure broadcast channel a normal app may use:
 *
 *  - TX  = publish a frame as [PublishConfig.serviceSpecificInfo] (one frame per dwell tick,
 *          no AP restart, so the link keeps the original ~1 frame/second pacing).
 *  - RX  = a single long-lived subscribe; every discovered frame is queued and drained by
 *          [scanJSON] (the engine polls once per scan interval).
 *
 * Both sides run the same app; nothing is associated, no hotspot, no root, no router.
 */
class WifiAwareHost(context: Context) : LinkHost {
    companion object {
        private const val TAG = "WifiAwareHost"
        /** NAN service name — must match on both ends. */
        private const val SERVICE_NAME = "org.wifichat.link"
        private const val ATTACH_TIMEOUT_MS = 6000L
        private const val PUBLISH_TIMEOUT_MS = 3000L
        private const val SUBSCRIBE_TIMEOUT_MS = 3000L
        /** NAN reports distance, not RSSI; the UI only needs a plausible constant. */
        private const val DEFAULT_SIGNAL = -55
        /** Max service-specific-info size Android accepts (bytes). */
        private const val FRAME_LEN = 255

        fun isSupported(ctx: Context): Boolean {
            if (Build.VERSION.SDK_INT < 26) return false
            val manager = ctx.getSystemService(Context.WIFI_AWARE_SERVICE) as? WifiAwareManager
                ?: return false
            return try {
                manager.isAvailable
            } catch (t: Throwable) {
                Log.d(TAG, "aware availability check failed: ${t.javaClass.simpleName}")
                false
            }
        }
    }

    private val appContext = context.applicationContext
    private val manager =
        appContext.getSystemService(Context.WIFI_AWARE_SERVICE) as WifiAwareManager
    private val thread = HandlerThread("nan-host").apply { start() }
    private val handler = Handler(thread.looper)

    private val session = AtomicReference<WifiAwareSession?>(null)
    private val publisher = AtomicReference<PublishDiscoverySession?>(null)
    private val subscriber = AtomicReference<SubscribeDiscoverySession?>(null)
    private val attachLatch = CountDownLatch(1)
    private val attachError = AtomicReference<String?>(null)
    private val attaching = AtomicBoolean(false)
    private val subscribed = AtomicBoolean(false)

    /** Frames seen since the last [scanJSON] poll. */
    private val discovered = ConcurrentLinkedQueue<ScanBeacon>()

    @Volatile private var lastSsid: String? = null
    @Volatile private var lastScanJson: String = "[]"
    private val seenBoards = ConcurrentHashMap<String, String>()
    @Volatile private var closed = false

    override fun canTransmit(): Boolean = isSupported(appContext)

    /** Wi-Fi Aware caps service-specific info at 255 bytes — far more than a 32-byte SSID. */
    override fun frameLen(): Int = FRAME_LEN

    override fun setSSID(ssid: String?) {
        if (closed) return
        val value = ssid.orEmpty()
        if (value.isEmpty()) {
            publisher.getAndSet(null)?.let { runCatching { it.close() } }
            lastSsid = null
            return
        }
        if (value == lastSsid && publisher.get() != null) return
        val cfg = buildPublishConfig(value)
        val existing = publisher.get()
        if (existing != null) {
            try {
                existing.updatePublish(cfg)
                lastSsid = value
                Log.d(TAG, "update frame (${value.toByteArray(Charsets.ISO_8859_1).size} bytes)")
                return
            } catch (t: Throwable) {
                Log.d(TAG, "updatePublish failed (${t.javaClass.simpleName}), republishing")
                publisher.set(null)
                runCatching { existing.close() }
            }
        }
        if (!ensureSession()) throw IllegalStateException(attachError.get() ?: "Wi-Fi Aware unavailable")
        val latch = CountDownLatch(1)
        val error = AtomicReference<String?>(null)
        handler.post {
            val s = session.get()
            if (s == null) {
                error.set("no aware session")
                latch.countDown()
                return@post
            }
            try {
                s.publish(cfg, object : DiscoverySessionCallback() {
                    override fun onPublishStarted(session: PublishDiscoverySession) {
                        publisher.set(session)
                        latch.countDown()
                    }

                    override fun onSessionConfigFailed() {
                        error.set("publish config failed")
                        latch.countDown()
                    }
                }, handler)
            } catch (t: Throwable) {
                error.set("${t.javaClass.simpleName}: ${t.message}")
                latch.countDown()
            }
        }
        latch.await(PUBLISH_TIMEOUT_MS, TimeUnit.MILLISECONDS)
        if (publisher.get() == null) {
            throw IllegalStateException("publish failed: ${error.get() ?: "timeout"}")
        }
        lastSsid = value
        Log.d(TAG, "publish frame (${value.toByteArray(Charsets.ISO_8859_1).size} bytes)")
    }

    override fun scanJSON(): String {
        if (closed) return "[]"
        ensureSubscribed()
        val out = ArrayList<ScanBeacon>()
        while (true) {
            val b = discovered.poll() ?: break
            out.add(b)
            seenBoards[b.bssid.ifBlank { b.ssid }] = b.ssid
        }
        lastScanJson = AndroidWifiHost.beaconsToJson(
            seenBoards.map { (id, ssid) -> ScanBeacon(ssid = ssid, bssid = id) },
        )
        return AndroidWifiHost.beaconsToJson(out)
    }

    override fun listBoardsJson(): String = BoardList.fromScan(lastSsid, "self", lastScanJson)

    override fun rotateMAC() {
        // NAN randomises the NMI address per attachment; nothing to do per frame.
    }

    override fun close() {
        closed = true
        publisher.getAndSet(null)?.let { runCatching { it.close() } }
        subscriber.getAndSet(null)?.let { runCatching { it.close() } }
        session.getAndSet(null)?.let { runCatching { it.close() } }
        runCatching { thread.quitSafely() }
    }

    fun lastError(): String? = attachError.get()

    // ---------------------------------------------------------------- internals

    private fun buildPublishConfig(ssid: String): PublishConfig =
        PublishConfig.Builder()
            .setServiceName(SERVICE_NAME)
            // ISO-8859-1 keeps a 1:1 byte mapping; the engine's frames are printable ASCII.
            .setServiceSpecificInfo(ssid.toByteArray(Charsets.ISO_8859_1))
            .build()

    private fun ensureSession(): Boolean {
        session.get()?.let { return true }
        if (!attaching.compareAndSet(false, true)) {
            return attachLatch.await(ATTACH_TIMEOUT_MS, TimeUnit.MILLISECONDS) && session.get() != null
        }
        if (!manager.isAvailable) {
            attachError.set("Wi-Fi Aware not available (Wi-Fi off or unsupported)")
            attaching.set(false)
            return false
        }
        try {
            manager.attach(object : AttachCallback() {
                override fun onAttached(s: WifiAwareSession) {
                    session.set(s)
                    attachLatch.countDown()
                }

                override fun onAttachFailed() {
                    attachError.set("attach failed")
                    attachLatch.countDown()
                }
            }, handler)
        } catch (t: Throwable) {
            attachError.set("${t.javaClass.simpleName}: ${t.message}")
            attaching.set(false)
            return false
        }
        val ok = attachLatch.await(ATTACH_TIMEOUT_MS, TimeUnit.MILLISECONDS)
        attaching.set(false)
        if (!ok) attachError.set("attach timeout")
        return ok && session.get() != null
    }

    private fun ensureSubscribed() {
        if (subscribed.get()) return
        if (!ensureSession()) return
        val s = session.get() ?: return
        val cfg = SubscribeConfig.Builder().setServiceName(SERVICE_NAME).build()
        val latch = CountDownLatch(1)
        handler.post {
            try {
                s.subscribe(cfg, object : DiscoverySessionCallback() {
                    override fun onSubscribeStarted(session: SubscribeDiscoverySession) {
                        subscriber.set(session)
                        subscribed.set(true)
                        Log.i(TAG, "subscribed to $SERVICE_NAME")
                        latch.countDown()
                    }

                    override fun onSessionConfigFailed() {
                        Log.w(TAG, "subscribe config failed")
                        latch.countDown()
                    }

                    override fun onServiceDiscovered(
                        peerHandle: PeerHandle,
                        serviceSpecificInfo: ByteArray?,
                        matchFilter: MutableList<ByteArray>?,
                    ) {
                        val bytes = serviceSpecificInfo ?: return
                        if (bytes.isEmpty()) return
                        val frame = String(bytes, Charsets.ISO_8859_1)
                        discovered.add(
                            ScanBeacon(
                                ssid = frame,
                                bssid = "",
                                signal = DEFAULT_SIGNAL,
                                channel = 0,
                            ),
                        )
                        // Bound the buffer: the engine polls ~1/s, but a burst could pile up.
                        while (discovered.size > 64) discovered.poll()
                    }
                }, handler)
            } catch (t: Throwable) {
                Log.w(TAG, "subscribe failed: ${t.javaClass.simpleName} ${t.message}")
                latch.countDown()
            }
        }
        latch.await(SUBSCRIBE_TIMEOUT_MS, TimeUnit.MILLISECONDS)
    }

    @Suppress("unused")
    private fun isSessionActive(d: DiscoverySession?): Boolean = d != null
}
