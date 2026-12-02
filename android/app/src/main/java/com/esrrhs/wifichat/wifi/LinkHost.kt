package com.esrrhs.wifichat.wifi

import wifichat.wifichat.Host

/**
 * The host surface the service actually uses: the Go [Host] plus lifecycle helpers.
 * Two backends implement it — [AndroidWifiHost] (SoftAP SSID broadcast) and
 * [WifiAwareHost] (Wi-Fi Aware publish/subscribe, the only path that still works on
 * Android 17 where the system refuses shell SoftAP control).
 */
interface LinkHost : Host {
    fun canTransmit(): Boolean

    fun close()

    /**
     * Carrier frame length handed to the engine. A real SoftAP SSID is capped at the
     * 802.11 limit of 32 octets; Wi-Fi Aware relays a service-specific-info blob and
     * accepts up to 255, which carries ~9x more payload per frame.
     */
    fun frameLen(): Int = 32
}
