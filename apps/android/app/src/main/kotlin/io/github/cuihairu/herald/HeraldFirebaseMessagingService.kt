package io.github.cuihairu.herald

import com.google.firebase.messaging.FirebaseMessagingService
import com.google.firebase.messaging.RemoteMessage
import io.github.cuihairu.herald.api.HeraldHttpApi
import io.github.cuihairu.herald.api.RegisterDeviceRequest
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch

/**
 * FCM receive face (contract §4/§6). The vendor SDK only reaches this
 * class once a Firebase project and google-services.json are wired in;
 * the payload handling itself is channel-agnostic — the same parse and
 * notification path serves any SDK that can hand over a data map.
 *
 * Token refresh is the device lifecycle's upsert entry: persist the token
 * so the next login registers it, and re-register immediately when a
 * session is already active so the server stops pushing to the old token.
 */
class HeraldFirebaseMessagingService : FirebaseMessagingService() {

    override fun onNewToken(token: String) {
        val session = SessionStore(applicationContext)
        session.pushToken = token
        if (!session.loggedIn) return
        val api = HeraldHttpApi().apply {
            baseUrl = session.serverUrl
            jwt = session.jwt
        }
        val version = appVersion(applicationContext)
        CoroutineScope(Dispatchers.IO).launch {
            try {
                api.registerDevice(
                    RegisterDeviceRequest(platform = "android", pushToken = token, appVersion = version),
                )
            } catch (_: Exception) {
                // Best-effort: the next login re-upserts the refreshed token.
            }
        }
    }

    override fun onMessageReceived(message: RemoteMessage) {
        val payload = HeraldPushPayload.parse(
            data = message.data,
            notificationTitle = message.notification?.title,
            notificationBody = message.notification?.body,
        )
        HeraldPush.show(applicationContext, payload)
    }
}