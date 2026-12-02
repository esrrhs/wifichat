package com.esrrhs.wifichat.ui

import android.Manifest
import android.os.Build
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import com.esrrhs.wifichat.R
import com.esrrhs.wifichat.wifi.AdbActivator
import com.esrrhs.wifichat.wifi.PairNotificationHelper
import com.esrrhs.wifichat.wifi.PrivilegeShell
import kotlinx.coroutines.launch

@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun AdbActivationSheet(
    onDismiss: () -> Unit,
    onActivated: () -> Unit,
) {
    val context = LocalContext.current
    val lifecycleOwner = LocalLifecycleOwner.current
    val scope = rememberCoroutineScope()
    val sheetState = rememberModalBottomSheetState(skipPartiallyExpanded = true)

    var status by remember { mutableStateOf(AdbActivator.status(context)) }
    var busy by remember { mutableStateOf(false) }
    var message by remember { mutableStateOf("") }

    val notifDeniedText = stringResource(R.string.adb_notif_denied)
    val notifPermLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestPermission(),
    ) { granted ->
        if (granted) {
            PairNotificationHelper.showPairingInputNotification(context)
        } else {
            // Without notifications there is no way to type the code while the pairing sheet stays
            // open, so say it out loud instead of silently falling through.
            message = notifDeniedText
        }
        AdbActivator.openWirelessDebuggingSettings(context)
    }

    LaunchedEffect(Unit) {
        status = AdbActivator.status(context)
    }

    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) {
                val latest = AdbActivator.status(context)
                status = latest
                if (latest.connected) {
                    onActivated()
                }
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    ModalBottomSheet(onDismissRequest = onDismiss, sheetState = sheetState) {
        Column(
            Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .padding(horizontal = 20.dp, vertical = 8.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text(stringResource(R.string.adb_title), style = MaterialTheme.typography.headlineMedium)
            Text(
                stringResource(R.string.adb_desc),
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )

            val statusPrefix = stringResource(R.string.adb_status_prefix)
            val backendLabel = when (status.backend) {
                PrivilegeShell.Backend.ADB -> stringResource(R.string.adb_status_ready)
                PrivilegeShell.Backend.SHIZUKU -> stringResource(R.string.adb_status_shizuku)
                PrivilegeShell.Backend.NONE -> stringResource(R.string.adb_status_none)
            }
            val pairedSuffix = if (status.paired) stringResource(R.string.adb_status_paired_before) else ""
            val rejectedSuffix = if (status.authRejected) stringResource(R.string.adb_status_key_rejected) else ""
            Text(
                "$statusPrefix$backendLabel$pairedSuffix$rejectedSuffix",
                style = MaterialTheme.typography.labelSmall,
            )

            if (!status.developerOptionsEnabled) {
                Surface(
                    shape = RoundedCornerShape(12.dp),
                    color = Color(0xFF3A1D1D),
                    modifier = Modifier.fillMaxWidth(),
                ) {
                    Column(
                        Modifier.padding(14.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        Text(
                            stringResource(R.string.adb_dev_off_title),
                            style = MaterialTheme.typography.titleSmall,
                            fontWeight = FontWeight.SemiBold,
                            color = Color(0xFFFFB4AB),
                        )
                        Text(
                            stringResource(R.string.adb_dev_off_body),
                            style = MaterialTheme.typography.bodyMedium,
                            color = Color(0xFFFFDAD6),
                        )
                        Button(
                            onClick = { AdbActivator.openDeveloperSettings(context) },
                            modifier = Modifier.fillMaxWidth(),
                        ) {
                            Text(stringResource(R.string.adb_open_dev_settings))
                        }
                    }
                }
            }

            // Pairing controls stay available even when the developer-options flag cannot be read:
            // some ROMs (e.g. Android 17) hide development_settings_enabled / adb_enabled from apps.
            FilledTonalButton(
                onClick = {
                    if (Build.VERSION.SDK_INT >= 33 &&
                        !PairNotificationHelper.hasNotificationPermission(context)
                    ) {
                        notifPermLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
                    } else {
                        PairNotificationHelper.showPairingInputNotification(context)
                        AdbActivator.openWirelessDebuggingSettings(context)
                    }
                },
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text(stringResource(R.string.adb_btn_notif_pair))
            }

            Text(
                stringResource(R.string.adb_notif_pair_tip),
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )

            val reconnectingText = stringResource(R.string.adb_reconnecting)
            val reconnectOkText = stringResource(R.string.adb_reconnect_ok)
            val reconnectFailText = stringResource(R.string.adb_reconnect_fail)
            FilledTonalButton(
                onClick = {
                    busy = true
                    message = reconnectingText
                    scope.launch {
                        val ok = AdbActivator.reconnect(context)
                        busy = false
                        status = AdbActivator.status(context)
                        message = if (ok) reconnectOkText else reconnectFailText
                        if (ok) onActivated()
                    }
                },
                enabled = !busy,
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text(stringResource(R.string.adb_btn_reconnect))
            }

            if (message.isNotBlank()) {
                Text(message, style = MaterialTheme.typography.bodyMedium)
            }

            Spacer(Modifier.height(20.dp))
        }
    }
}
