package com.esrrhs.wifichat.wifi

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import androidx.core.app.RemoteInput
import com.esrrhs.wifichat.R
import com.esrrhs.wifichat.data.LocaleHelper
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch

class PairNotificationReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent?) {
        when (intent?.action) {
            PairNotificationHelper.ACTION_PAIR_CANCEL -> {
                PairNotificationHelper.cancel(context)
            }
            PairNotificationHelper.ACTION_PAIR_SUBMIT -> {
                val raw = RemoteInput.getResultsFromIntent(intent)
                    ?.getCharSequence(PairNotificationHelper.KEY_PAIRING_CODE)
                    ?.toString()
                    ?.filter { it.isDigit() }
                    .orEmpty()
                val lctx = LocaleHelper.localizedContext(context, LocaleHelper.getSavedLanguage(context))
                if (!AdbActivator.isValidPairingCode(raw)) {
                    PairNotificationHelper.showPairingInputNotification(
                        context,
                        errorText = lctx.getString(R.string.pair_notif_invalid_code),
                    )
                    return
                }
                val appContext = context.applicationContext
                // The pairing sheet is fullscreen, so this app is in the background while the code is
                // submitted. A plain coroutine lets the system freeze the process mid-pairing
                // ("ActivityManager: freezing <pid>"), which silently aborts the attempt. Holding the
                // broadcast pending keeps the process at foreground priority; the work is budgeted to
                // finish well inside the 10s broadcast ANR window (scan ~3s + ports <=5s).
                val pending = goAsync()
                CoroutineScope(SupervisorJob() + Dispatchers.IO).launch {
                    try {
                        PairNotificationHelper.showStatusNotification(
                            appContext,
                            title = lctx.getString(R.string.pair_notif_title),
                            text = lctx.getString(R.string.pair_notif_pairing),
                            ongoing = true,
                        )
                        val result = AdbActivator.pairWithCodeOnly(appContext, raw)
                        result.onSuccess { msg ->
                            PairNotificationHelper.showStatusNotification(
                                appContext,
                                title = lctx.getString(R.string.pair_notif_success_title),
                                text = msg,
                                ongoing = false,
                            )
                        }.onFailure { err ->
                            PairNotificationHelper.showPairingInputNotification(
                                appContext,
                                errorText = "${lctx.getString(R.string.pair_notif_failed_title)}: ${err.message ?: lctx.getString(R.string.adb_pair_failed)}",
                            )
                        }
                    } finally {
                        runCatching { pending.finish() }
                    }
                }
            }
        }
    }
}
