package com.follow.clash

import android.content.BroadcastReceiver
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.net.Uri
import androidx.core.content.getSystemService
import com.follow.clash.core.Core
import org.json.JSONObject

/**
 * Handles a script-notification tap: applies the Surge side effects (open
 * URL, clipboard) and delivers the payload to notification-event scripts.
 */
class ScriptNotificationReceiver : BroadcastReceiver() {
    companion object {
        const val EXTRA_PAYLOAD = "payload"
    }

    override fun onReceive(context: Context, intent: Intent) {
        val payload = intent.getStringExtra(EXTRA_PAYLOAD) ?: return
        runCatching {
            val json = JSONObject(payload)
            val clipboard = json.optString("clipboard")
            if (clipboard.isNotEmpty()) {
                context.getSystemService<ClipboardManager>()
                    ?.setPrimaryClip(ClipData.newPlainText("script", clipboard))
            }
            val openURL = json.optString("open-url")
            if (openURL.isNotEmpty()) {
                val open = Intent(Intent.ACTION_VIEW, Uri.parse(openURL)).apply {
                    addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                }
                context.startActivity(open)
            }
        }
        Core.dispatchScriptNotificationAction(payload)
    }
}
