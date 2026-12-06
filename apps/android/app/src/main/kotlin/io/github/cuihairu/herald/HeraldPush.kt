package io.github.cuihairu.herald

import android.Manifest
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat

/**
 * The receive face's rendering half: one notification per delivery, whose
 * tap opens [MainActivity] with the server-stamped contract §2 deep link
 * (singleTask + onNewIntent already route it to the detail face). The
 * notification id is derived from the delivery id so a re-delivered push
 * replaces its row instead of stacking.
 */
object HeraldPush {

    const val CHANNEL_ID = "herald-deliveries"
    private const val FALLBACK_NOTIFICATION_ID = 0x6d38 // "m8"

    fun show(context: Context, payload: HeraldPushPayload): Boolean {
        if (!canPostNotifications(context)) return false
        ensureChannel(context)

        val intent = Intent(context, MainActivity::class.java).apply {
            action = Intent.ACTION_VIEW
            payload.deepLink?.let { data = Uri.parse(it) }
        }
        val pending = PendingIntent.getActivity(
            context,
            payload.deliveryId?.hashCode() ?: 0,
            intent,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val notification = NotificationCompat.Builder(context, CHANNEL_ID)
            .setSmallIcon(android.R.drawable.ic_dialog_info)
            .setContentTitle(payload.title)
            .setContentText(payload.body)
            .setStyle(NotificationCompat.BigTextStyle().bigText(payload.body))
            .setAutoCancel(true)
            .setContentIntent(pending)
            .build()
        return try {
            NotificationManagerCompat.from(context).notify(notificationId(payload), notification)
            true
        } catch (_: SecurityException) {
            false
        }
    }

    fun ensureChannel(context: Context) {
        val manager = context.getSystemService(NotificationManager::class.java) ?: return
        if (manager.getNotificationChannel(CHANNEL_ID) == null) {
            manager.createNotificationChannel(
                NotificationChannel(
                    CHANNEL_ID,
                    "Delivery alerts",
                    NotificationManager.IMPORTANCE_DEFAULT,
                ).apply { description = "Herald push deliveries" },
            )
        }
    }

    fun canPostNotifications(context: Context): Boolean =
        Build.VERSION.SDK_INT < 33 ||
            context.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) ==
            PackageManager.PERMISSION_GRANTED

    private fun notificationId(payload: HeraldPushPayload): Int =
        payload.deliveryId?.hashCode() ?: FALLBACK_NOTIFICATION_ID
}