package com.esrrhs.wifichat

import com.esrrhs.wifichat.data.ChatPrefs
import com.esrrhs.wifichat.data.LocaleHelper
import com.esrrhs.wifichat.wifi.AdbActivator
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File
import java.util.Locale
import javax.xml.parsers.DocumentBuilderFactory

class LocalizationAndPairingTest {

    @Test
    fun localeHelper_normalizesAndResolvesLanguages() {
        assertEquals(ChatPrefs.LANG_SYSTEM, LocaleHelper.normalizeLanguage(null))
        assertEquals(ChatPrefs.LANG_SYSTEM, LocaleHelper.normalizeLanguage("fr"))
        assertEquals(ChatPrefs.LANG_ZH, LocaleHelper.normalizeLanguage("zh"))
        assertEquals(ChatPrefs.LANG_EN, LocaleHelper.normalizeLanguage("en"))

        assertEquals(Locale.SIMPLIFIED_CHINESE, LocaleHelper.resolveLocale(ChatPrefs.LANG_ZH))
        assertEquals(Locale.ENGLISH, LocaleHelper.resolveLocale(ChatPrefs.LANG_EN))
    }

    @Test
    fun pairingCode_requiresExactlySixDigits() {
        assertTrue(AdbActivator.isValidPairingCode("123456"))
        assertTrue(AdbActivator.isValidPairingCode(" 004299 "))
        assertFalse(AdbActivator.isValidPairingCode(""))
        assertFalse(AdbActivator.isValidPairingCode("12345"))
        assertFalse(AdbActivator.isValidPairingCode("1234567"))
        assertFalse(AdbActivator.isValidPairingCode("12ab56"))
    }

    @Test
    fun stringsXml_enAndZhHaveMatchingKeys() {
        val enFile = findResFile("src/main/res/values/strings.xml")
        val zhFile = findResFile("src/main/res/values-zh-rCN/strings.xml")
        assertTrue("Missing values/strings.xml at ${enFile.absolutePath}", enFile.exists())
        assertTrue("Missing values-zh-rCN/strings.xml at ${zhFile.absolutePath}", zhFile.exists())

        val enKeys = parseStringKeys(enFile)
        val zhKeys = parseStringKeys(zhFile)

        assertEquals("English and Chinese string keys must match", enKeys.keys, zhKeys.keys)
        enKeys.forEach { (k, v) ->
            assertTrue("Empty English string for $k", v.isNotBlank())
        }
        zhKeys.forEach { (k, v) ->
            assertTrue("Empty Chinese string for $k", v.isNotBlank())
        }
    }

    private fun findResFile(relative: String): File {
        val direct = File(relative)
        if (direct.exists()) return direct
        return File("app/$relative")
    }

    private fun parseStringKeys(file: File): Map<String, String> {
        val doc = DocumentBuilderFactory.newInstance().newDocumentBuilder().parse(file)
        val nodes = doc.getElementsByTagName("string")
        val out = LinkedHashMap<String, String>()
        for (i in 0 until nodes.length) {
            val el = nodes.item(i)
            val name = el.attributes.getNamedItem("name")?.nodeValue ?: continue
            out[name] = el.textContent.orEmpty()
        }
        return out
    }
}
