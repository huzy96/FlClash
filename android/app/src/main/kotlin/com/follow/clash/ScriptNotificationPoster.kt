package com.follow.clash

import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.content.getSystemService
import com.follow.clash.core.Core
import org.json.JSONObject
import java.util.concurrent.atomic.AtomicInteger

/**
 * Posts $notification payloads from core scripts on a dedicated channel and
 * routes taps back into the core as notification events.
 */
object ScriptNotificationPoster {
    private const val CHANNEL_ID = "script"
    private val nextId = AtomicInteger(10_000)

    fun attach(context: Context) {
        val appContext = context.applicationContext
        appContext.getSystemService<NotificationManager>()?.createNotificationChannel(
            NotificationChannel(
                CHANNEL_ID,
                // Matches the existing plain "FlClash" channel name style.
                "Script",
                NotificationManager.IMPORTANCE_DEFAULT,
            ),
        )
        Core.setScriptPoster { title, subtitle, body, openURL, clipboard ->
            postNow(
                appContext,
                title,
                subtitle,
                body,
                openURL,
                clipboard,
            )
        }
    }

    fun detach() {
        Core.setScriptPoster(null)
    }

    private fun postNow(
        context: Context,
        title: String,
        subtitle: String,
        body: String,
        openURL: String,
        clipboard: String,
    ) {
        val payload = JSONObject().apply {
            put("title", title)
            put("subtitle", subtitle)
            put("body", body)
            if (openURL.isNotEmpty()) put("open-url", openURL)
            if (clipboard.isNotEmpty()) put("clipboard", clipboard)
        }.toString()
        val id = nextId.getAndIncrement()
        val tap = Intent(context, ScriptNotificationReceiver::class.java).apply {
            putExtra(ScriptNotificationReceiver.EXTRA_PAYLOAD, payload)
        }
        val pending = PendingIntent.getBroadcast(
            context,
            id,
            tap,
            PendingIntent.FLAG_UPDATE_CURRENT or PendingIntent.FLAG_IMMUTABLE,
        )
        val notification = NotificationCompat.Builder(context, CHANNEL_ID)
            .setSmallIcon(context.applicationInfo.icon)
            .setContentTitle(title)
            .apply {
                if (subtitle.isNotEmpty()) setContentText(subtitle)
                if (body.isNotEmpty()) {
                    if (subtitle.isEmpty()) setContentText(body) else setSubText(body)
                }
            }
            .setAutoCancel(true)
            .setContentIntent(pending)
            .build()
        NotificationManagerCompat.from(context).notify(id, notification)
    }
}
