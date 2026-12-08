package com.esrrhs.wifichat

import android.Manifest
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.graphics.Color
import android.os.Build
import android.os.Bundle
import android.provider.OpenableColumns
import androidx.activity.ComponentActivity
import androidx.activity.SystemBarStyle
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.activity.viewModels
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalContext
import androidx.core.content.ContextCompat
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.lifecycleScope
import com.esrrhs.wifichat.data.LocaleHelper
import com.esrrhs.wifichat.ui.ChatScreen
import com.esrrhs.wifichat.ui.ChatViewModel
import com.esrrhs.wifichat.ui.theme.WifiChatTheme
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.File
import java.io.FileOutputStream

class MainActivity : ComponentActivity() {
    private val vm: ChatViewModel by viewModels()

    private val permissionLauncher = registerForActivityResult(
        ActivityResultContracts.RequestMultiplePermissions(),
    ) {
        vm.refreshPrivilege()
    }

    private val fileLauncher = registerForActivityResult(
        ActivityResultContracts.OpenDocument(),
    ) { uri: Uri? ->
        if (uri == null) return@registerForActivityResult
        lifecycleScope.launch {
            val path = withContext(Dispatchers.IO) { copyUriToCache(uri) } ?: return@launch
            vm.sendFile(path)
        }
    }

    private val imageLauncher = registerForActivityResult(
        ActivityResultContracts.GetContent(),
    ) { uri: Uri? ->
        if (uri == null) return@registerForActivityResult
        lifecycleScope.launch {
            val path = withContext(Dispatchers.IO) { copyUriToCache(uri) } ?: return@launch
            vm.sendFile(path)
        }
    }

    override fun attachBaseContext(newBase: Context) {
        val lang = LocaleHelper.getSavedLanguage(newBase)
        super.attachBaseContext(LocaleHelper.localizedContext(newBase, lang))
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge(
            statusBarStyle = SystemBarStyle.dark(Color.TRANSPARENT),
            navigationBarStyle = SystemBarStyle.dark(Color.TRANSPARENT),
        )
        if (intent?.getBooleanExtra("mock", false) == true) {
            // Real engine over the mock radio — never mix with demo fake messages.
            applyLaunchExtras(intent)
        } else if (intent?.getBooleanExtra("demo", false) == true) {
            vm.loadDemoData()
        } else {
            applyInviteIntent(intent)
        }
        setContent {
            val prefs by vm.chatPrefs.collectAsStateWithLifecycle()
            val localizedCtx = remember(prefs.language) {
                LocaleHelper.localizedContext(this, prefs.language)
            }
            CompositionLocalProvider(
                LocalContext provides localizedCtx,
                LocalConfiguration provides localizedCtx.resources.configuration,
            ) {
                WifiChatTheme {
                    ChatScreen(
                        vm = vm,
                        onPickFile = {
                            fileLauncher.launch(arrayOf("*/*"))
                        },
                        onPickImage = {
                            imageLauncher.launch("image/*")
                        },
                        onRequestPermissions = { ensurePermissions() },
                    )
                }
            }
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        applyLaunchExtras(intent)
        applyInviteIntent(intent)
    }

    override fun onResume() {
        super.onResume()
        vm.refreshPrivilege()
        // Recovers the link when the service start was rejected while we were backgrounded
        // (locked screen / cold start behind the keyguard) or after the service was reaped.
        vm.ensureStarted()
    }

    private fun applyLaunchExtras(intent: Intent?) {
        val mock = intent?.getBooleanExtra("mock", false) == true
        if (mock) {
            vm.enableMock(
                broker = intent.getStringExtra("mock_broker").orEmpty(),
                nick = intent.getStringExtra("nick"),
                key = intent.getStringExtra("key"),
                pendingSend = intent.getStringExtra("mock_send"),
                dir = intent.getStringExtra("mock_dir"),
                peerId = intent.getStringExtra("mock_id"),
            )
        }
    }

    private fun applyInviteIntent(intent: Intent?) {
        val data = intent?.dataString ?: return
        if (data.isBlank()) return
        vm.applyInvite(data)
    }

    private fun ensurePermissions() {
        val needed = buildList {
            add(Manifest.permission.ACCESS_FINE_LOCATION)
            add(Manifest.permission.ACCESS_COARSE_LOCATION)
            if (Build.VERSION.SDK_INT >= 33) {
                add(Manifest.permission.NEARBY_WIFI_DEVICES)
            }
        }.filter {
            ContextCompat.checkSelfPermission(this, it) != PackageManager.PERMISSION_GRANTED
        }
        if (needed.isNotEmpty()) {
            permissionLauncher.launch(needed.toTypedArray())
        }
    }

    private fun copyUriToCache(uri: Uri): String? {
        val name = contentResolver.query(uri, null, null, null, null)?.use { c ->
            val idx = c.getColumnIndex(OpenableColumns.DISPLAY_NAME)
            if (c.moveToFirst() && idx >= 0) c.getString(idx) else null
        } ?: "upload.bin"
        val safe = name.replace(Regex("[^A-Za-z0-9._-]"), "_")
        val outFile = File(cacheDir, "upload-$safe")
        contentResolver.openInputStream(uri)?.use { input ->
            FileOutputStream(outFile).use { output -> input.copyTo(output) }
        } ?: return null
        return outFile.absolutePath
    }
}
