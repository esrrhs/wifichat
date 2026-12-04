package com.esrrhs.wifichat.ui

import java.util.Locale

/**
 * Human-readable sizes, transfer rates, and remaining-time estimates.
 *
 * Sizes use 1024-based units labeled B / KB / MB / GB / TB. A 4096-byte
 * payload is "4 KB", never "4 MB".
 */
object TransferFormat {
    /** Matches protocol.MaxEnvelopePlaintext - 256. */
    const val MAX_SEND_BYTES: Long = 8L * 1024 * 1024 - 256

    private val IMAGE_EXT = setOf(
        "png", "jpg", "jpeg", "gif", "webp", "bmp", "heic", "heif", "avif",
    )

    fun formatBytes(bytes: Long): String {
        if (bytes < 0) return "0 B"
        val units = arrayOf("B", "KB", "MB", "GB", "TB")
        var value = bytes.toDouble()
        var unit = 0
        while (value >= 1024 && unit < units.lastIndex) {
            value /= 1024.0
            unit++
        }
        return if (unit == 0) {
            "$bytes B"
        } else if (value >= 10 || value == value.toLong().toDouble()) {
            "%.0f %s".format(Locale.US, value, units[unit])
        } else {
            "%.1f %s".format(Locale.US, value, units[unit])
        }
    }

    fun formatSpeed(bytesPerSec: Double): String {
        if (!bytesPerSec.isFinite() || bytesPerSec <= 0) return "0 B/s"
        return formatBytes(bytesPerSec.toLong()) + "/s"
    }

    /**
     * Compact remaining-time label, or null when the rate is unknown / zero
     * so the UI can show an "estimating" placeholder instead of a fake ETA.
     */
    fun formatEta(remainingBytes: Long, bytesPerSec: Double): String? {
        if (remainingBytes <= 0) return "0s"
        if (!bytesPerSec.isFinite() || bytesPerSec < 1.0) return null
        val secs = kotlin.math.ceil(remainingBytes / bytesPerSec).toLong().coerceAtLeast(1)
        val hours = secs / 3600
        val minutes = (secs % 3600) / 60
        val seconds = secs % 60
        return when {
            hours > 0 -> "%dh %02dm".format(Locale.US, hours, minutes)
            minutes > 0 -> "%dm %02ds".format(Locale.US, minutes, seconds)
            else -> "${secs}s"
        }
    }

    fun percent(done: Long, total: Long): Int {
        if (total <= 0) return 0
        val pct = (done * 100 / total).toInt()
        return pct.coerceIn(0, 100)
    }

    fun isImageFile(nameOrPath: String): Boolean {
        val base = nameOrPath.substringAfterLast('/').substringAfterLast('\\')
        val ext = base.substringAfterLast('.', "").lowercase(Locale.US)
        return ext in IMAGE_EXT
    }
}
