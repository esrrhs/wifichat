package com.esrrhs.wifichat.data

import android.content.Context
import android.content.ContextWrapper
import android.content.res.Configuration
import android.content.res.Resources
import java.util.Locale

object LocaleHelper {
    private const val PREF_NAME = "wifichat_locale"
    private const val KEY_LANG = "language"

    fun getSavedLanguage(context: Context): String {
        return try {
            context.getSharedPreferences(PREF_NAME, Context.MODE_PRIVATE)
                .getString(KEY_LANG, ChatPrefs.LANG_SYSTEM) ?: ChatPrefs.LANG_SYSTEM
        } catch (_: Throwable) {
            ChatPrefs.LANG_SYSTEM
        }
    }

    fun saveLanguage(context: Context, language: String) {
        try {
            context.getSharedPreferences(PREF_NAME, Context.MODE_PRIVATE)
                .edit().putString(KEY_LANG, normalizeLanguage(language)).apply()
        } catch (_: Throwable) {
        }
    }

    fun normalizeLanguage(language: String?): String = when (language) {
        ChatPrefs.LANG_ZH, ChatPrefs.LANG_EN, ChatPrefs.LANG_SYSTEM -> language
        else -> ChatPrefs.LANG_SYSTEM
    }

    fun resolveLocale(language: String): Locale = when (normalizeLanguage(language)) {
        ChatPrefs.LANG_ZH -> Locale.SIMPLIFIED_CHINESE
        ChatPrefs.LANG_EN -> Locale.ENGLISH
        else -> Resources.getSystem().configuration.locales.get(0) ?: Locale.getDefault()
    }

    fun localizedContext(base: Context, language: String): Context {
        val locale = resolveLocale(language)
        Locale.setDefault(locale)
        val config = Configuration(base.resources.configuration)
        config.setLocale(locale)
        config.setLayoutDirection(locale)
        val localized = base.createConfigurationContext(config)
        // Keep the original Context in the wrapper chain. Compose / androidx.activity
        // resolve LocalActivityResultRegistryOwner by unwrapping LocalContext, and a bare
        // ConfigurationContext has no base context, which made rememberLauncherForActivityResult
        // throw "No ActivityResultRegistryOwner was provided via LocalActivityResultRegistryOwner".
        return if (base is ContextWrapper) {
            LocalizedContextWrapper(base, localized.resources)
        } else {
            localized
        }
    }

    private class LocalizedContextWrapper(
        base: Context,
        private val localizedResources: Resources,
    ) : ContextWrapper(base) {
        override fun getResources(): Resources = localizedResources
    }
}
