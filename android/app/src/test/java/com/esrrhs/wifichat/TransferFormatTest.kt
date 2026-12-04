package com.esrrhs.wifichat

import com.esrrhs.wifichat.ui.TransferFormat
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class TransferFormatTest {

    @Test
    fun formatBytes_keepsBytesUnderOneKilobyte() {
        assertEquals("0 B", TransferFormat.formatBytes(0))
        assertEquals("1 B", TransferFormat.formatBytes(1))
        assertEquals("1023 B", TransferFormat.formatBytes(1023))
    }

    @Test
    fun formatBytes_4096IsFourKB_notFourMB() {
        assertEquals("4 KB", TransferFormat.formatBytes(4096))
        assertFalse(TransferFormat.formatBytes(4096).contains("MB"))
    }

    @Test
    fun formatBytes_uses1024BasedUnits() {
        assertEquals("1 KB", TransferFormat.formatBytes(1024))
        assertEquals("1.5 KB", TransferFormat.formatBytes(1536))
        assertEquals("1023 KB", TransferFormat.formatBytes(1023 * 1024L))
        assertEquals("1 MB", TransferFormat.formatBytes(1024 * 1024L))
        assertEquals("4 MB", TransferFormat.formatBytes(4L * 1024 * 1024))
        assertEquals("1 GB", TransferFormat.formatBytes(1024L * 1024 * 1024))
        assertEquals("0 B", TransferFormat.formatBytes(-10))
    }

    @Test
    fun formatSpeed_zeroAndUnknownAreZero() {
        assertEquals("0 B/s", TransferFormat.formatSpeed(0.0))
        assertEquals("0 B/s", TransferFormat.formatSpeed(-5.0))
        assertEquals("0 B/s", TransferFormat.formatSpeed(Double.NaN))
        assertEquals("0 B/s", TransferFormat.formatSpeed(Double.POSITIVE_INFINITY))
        assertEquals("512 B/s", TransferFormat.formatSpeed(512.0))
        assertEquals("1.5 KB/s", TransferFormat.formatSpeed(1536.0))
        assertEquals("2 MB/s", TransferFormat.formatSpeed(2.0 * 1024 * 1024))
    }

    @Test
    fun formatEta_unknownRateIsNull_zeroRemainingIsZero() {
        assertEquals("0s", TransferFormat.formatEta(0, 100.0))
        assertEquals("0s", TransferFormat.formatEta(-1, 100.0))
        assertNull(TransferFormat.formatEta(4096, 0.0))
        assertNull(TransferFormat.formatEta(4096, Double.NaN))
        assertNull(TransferFormat.formatEta(1000, 0.4))
        assertEquals("1s", TransferFormat.formatEta(100, 100.0))
        assertEquals("8s", TransferFormat.formatEta(8000, 1000.0))
        assertEquals("1m 00s", TransferFormat.formatEta(60_000, 1000.0))
        assertEquals("1m 01s", TransferFormat.formatEta(60_100, 1000.0))
        assertEquals("1h 00m", TransferFormat.formatEta(3_600_000, 1000.0))
        assertEquals("2h 05m", TransferFormat.formatEta(7_500_000, 1000.0))
    }

    @Test
    fun percent_andImageDetection() {
        assertEquals(0, TransferFormat.percent(0, 0))
        assertEquals(0, TransferFormat.percent(10, 0))
        assertEquals(0, TransferFormat.percent(0, 100))
        assertEquals(50, TransferFormat.percent(2048, 4096))
        assertEquals(100, TransferFormat.percent(4096, 4096))
        assertEquals(100, TransferFormat.percent(5000, 4096))
        assertTrue(TransferFormat.isImageFile("photo.png"))
        assertTrue(TransferFormat.isImageFile("/data/downloads/pic.JPEG"))
        assertTrue(TransferFormat.isImageFile("upload-cat.webp"))
        assertFalse(TransferFormat.isImageFile("notes.txt"))
        assertFalse(TransferFormat.isImageFile("mock-block-1.bin"))
    }
}
