package io.github.cuihairu.herald

import android.content.Context
import java.util.UUID

/**
 * Session persistence: server base, JWT and username in private
 * SharedPreferences. The token is a bearer credential for this device's
 * user; private-mode storage is the accepted bar for the self-hosted
 * client (no cross-app reads) until a future batch moves it to
 * EncryptedSharedPreferences.
 */
class SessionStore(context: Context) {

    private val prefs = context.getSharedPreferences("herald_session", Context.MODE_PRIVATE)

    var serverUrl: String
        get() = prefs.getString(KEY_SERVER, "") ?: ""
        set(value) = prefs.edit().putString(KEY_SERVER, value).apply()

    var jwt: String
        get() = prefs.getString(KEY_JWT, "") ?: ""
        set(value) = prefs.edit().putString(KEY_JWT, value).apply()

    var username: String
        get() = prefs.getString(KEY_USER, "") ?: ""
        set(value) = prefs.edit().putString(KEY_USER, value).apply()

    /** Device-scoped push token; the channel SDK replaces the source (M8-02 push anchor). */
    var pushToken: String
        get() = prefs.getString(KEY_TOKEN, null) ?: newPushToken()
        set(value) = prefs.edit().putString(KEY_TOKEN, value).apply()

    val loggedIn: Boolean get() = jwt.isNotEmpty() && serverUrl.isNotEmpty()

    fun clear() {
        prefs.edit().clear().apply()
    }

    private fun newPushToken(): String {
        // Placeholder until a real channel SDK lands: an install-scoped
        // random token exercises the register/refresh/rebind lifecycle
        // against heraldd, but it cannot receive vendor pushes.
        val token = "it-" + UUID.randomUUID().toString()
        prefs.edit().putString(KEY_TOKEN, token).apply()
        return token
    }

    private companion object {
        const val KEY_SERVER = "server_url"
        const val KEY_JWT = "jwt"
        const val KEY_USER = "username"
        const val KEY_TOKEN = "push_token"
    }
}
