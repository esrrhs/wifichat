package com.esrrhs.wifichat.wifi

import android.Manifest
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.RemoteInput
import androidx.core.content.ContextCompat
import com.esrrhs.wifichat.MainActivity
import com.esrrhs.wifichat.R
import com.esrrhs.wifichat.data.LocaleHelper

object PairNotificationHelper {
    const val CHANNEL_ID = "wifichat_pair"
    const val NOTIF_ID = 43
    const val KEY_PAIRING_CODE = "pairing_code"
    const val ACTION_PAIR_SUBMIT = "com.esrrhs.wifichat.ACTION_PAIR_SUBMIT"
    const val ACTION_PAIR_CANCEL = "com.esrrhs.wifichat.ACTION_PAIR_CANCEL"

    fun hasNotificationPermission(context: Context): Boolean {
        if (Build.VERSION.SDK_INT < 33) return true
        return ContextCompat.checkSelfPermission(
            context,
            Manifest.permission.POST_NOTIFICATIONS,
        ) == PackageManager.PERMISSION_GRANTED
    }

    private fun ensureChannel(context: Context) {
        val lctx = LocaleHelper.localizedContext(context, LocaleHelper.getSavedLanguage(context))
        val mgr = context.getSystemService(NotificationManager::class.java) ?: return
        val channel = NotificationChannel(
            CHANNEL_ID,
            lctx.getString(R.string.pair_notif_channel),
            NotificationManager.IMPORTANCE_HIGH,
        )
        mgr.createNotificationChannel(channel)
    }

    fun showPairingInputNotification(context: Context, errorText: String? = null) {
        if (!hasNotificationPermission(context)) return
        ensureChannel(context)
        val lctx = LocaleHelper.localizedContext(context, LocaleHelper.getSavedLanguage(context))
        val mgr = context.getSystemService(NotificationManager::class.java) ?: return

        val remoteInput = RemoteInput.Builder(KEY_PAIRING_CODE)
            .setLabel(lctx.getString(R.string.pair_notif_input_hint))
            .build()

        val submitIntent = Intent(context, PairNotificationReceiver::class.java).apply {
            action = ACTION_PAIR_SUBMIT
        }
        val submitFlags = PendingIntent.FLAG_UPDATE_CURRENT or
            if (Build.VERSION.SDK_INT >= 31) PendingIntent.FLAG_MUTABLE else 0
        val submitPending = PendingIntent.getBroadcast(context, 1, submitIntent, submitFlags)

        val replyAction = NotificationCompat.Action.Builder(
            R.drawable.ic_stat_wifichat,
            lctx.getString(R.string.pair_notif_action),
            submitPending,
        )
            .addRemoteInput(remoteInput)
            .setAllowGeneratedReplies(false)
            .build()

        val cancelIntent = Intent(context, PairNotificationReceiver::class.java).apply {
            action = ACTION_PAIR_CANCEL
        }
        val cancelPending = PendingIntent.getBroadcast(
            context,
            2,
            cancelIntent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )

        val contentPending = PendingIntent.getActivity(
            context,
            0,
            Intent(context, MainActivity::class.java),
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )

        val body = errorText ?: lctx.getString(R.string.pair_notif_body)
        val notification = NotificationCompat.Builder(context, CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_stat_wifichat)
            .setContentTitle(lctx.getString(R.string.pair_notif_title))
            .setContentText(body)
            .setStyle(NotificationCompat.BigTextStyle().bigText(body))
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .setOngoing(true)
            .setOnlyAlertOnce(errorText != null)
            .setContentIntent(contentPending)
            .addAction(replyAction)
            .addAction(0, lctx.getString(R.string.pair_notif_cancel), cancelPending)
            .build()

        mgr.notify(NOTIF_ID, notification)
    }

    fun showStatusNotification(
        context: Context,
        title: String,
        text: String,
        ongoing: Boolean,
    ) {
        if (!hasNotificationPermission(context)) return
        ensureChannel(context)
        val mgr = context.getSystemService(NotificationManager::class.java) ?: return
        val contentPending = PendingIntent.getActivity(
            context,
            0,
            Intent(context, MainActivity::class.java),
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val notification = NotificationCompat.Builder(context, CHANNEL_ID)
            .setSmallIcon(R.drawable.ic_stat_wifichat)
            .setContentTitle(title)
            .setContentText(text)
            .setStyle(NotificationCompat.BigTextStyle().bigText(text))
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .setOngoing(ongoing)
            .setAutoCancel(!ongoing)
            .setContentIntent(contentPending)
            .build()
        mgr.notify(NOTIF_ID, notification)
    }

    fun cancel(context: Context) {
        val mgr = context.getSystemService(NotificationManager::class.java) ?: return
        mgr.cancel(NOTIF_ID)
    }
}
