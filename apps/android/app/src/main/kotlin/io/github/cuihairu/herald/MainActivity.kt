package io.github.cuihairu.herald

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Build
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import androidx.lifecycle.lifecycleScope
import io.github.cuihairu.herald.api.HeraldHttpApi
import io.github.cuihairu.herald.api.MobileNotification
import io.github.cuihairu.herald.api.RegisterDeviceRequest
import io.github.cuihairu.herald.api.UserDevice
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

/**
 * M8-02 channel-agnostic faces: login (JWT), device bind (register-device
 * upsert), recipient notification list, push receive ([HeraldPush] +
 * [HeraldFirebaseMessagingService]) and the deep-link jump (contract §1-§4).
 * The receive path lands here as a notification tap through the same
 * ACTION_VIEW intent the list rows use.
 */
class MainActivity : ComponentActivity() {

    private val api = HeraldHttpApi()
    private lateinit var session: SessionStore
    private var pendingDeepLink by mutableStateOf<HeraldDeepLink.Delivery?>(null)

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        session = SessionStore(this)
        api.baseUrl = session.serverUrl
        api.jwt = session.jwt
        takeDeepLink(intent)
        requestNotificationPermission()
        setContent { MaterialTheme { Surface(modifier = Modifier.fillMaxSize()) { App() } } }
    }

    private fun requestNotificationPermission() {
        if (Build.VERSION.SDK_INT < 33) return
        if (checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED) return
        requestPermissions(arrayOf(Manifest.permission.POST_NOTIFICATIONS), REQUEST_NOTIFICATIONS)
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        takeDeepLink(intent)
    }

    private fun takeDeepLink(intent: Intent?) {
        val link = HeraldDeepLink.parse(intent?.data?.toString()) as? HeraldDeepLink.Delivery ?: return
        pendingDeepLink = link
    }

    @Composable
    private fun App() {
        var screen by remember {
            mutableStateOf(if (session.loggedIn) Screen.Notifications else Screen.Login)
        }
        when (val s = screen) {
            Screen.Login -> LoginScreen(
                initialServer = session.serverUrl,
                onLoggedIn = { screen = Screen.Notifications },
            )
            Screen.Notifications -> NotificationsScreen(
                pendingLink = pendingDeepLink,
                onDeepLinkConsumed = { pendingDeepLink = null },
                onOpen = { row -> screen = Screen.Detail(row) },
                onLoggedOut = { screen = Screen.Login },
            )
            is Screen.Detail -> DetailScreen(s.row, onBack = { screen = Screen.Notifications })
        }
    }

    private sealed interface Screen {
        data object Login : Screen
        data object Notifications : Screen
        data class Detail(val row: MobileNotification) : Screen
    }

    @Composable
    private fun LoginScreen(initialServer: String, onLoggedIn: () -> Unit) {
        var server by remember { mutableStateOf(initialServer) }
        var username by remember { mutableStateOf(session.username) }
        var password by remember { mutableStateOf("") }
        var busy by remember { mutableStateOf(false) }
        var error by remember { mutableStateOf("") }

        Column(
            modifier = Modifier.fillMaxSize().padding(24.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp, Alignment.CenterVertically),
        ) {
            Text(text = "Herald", style = MaterialTheme.typography.headlineMedium)
            OutlinedTextField(
                value = server,
                onValueChange = { server = it },
                label = { Text("Server URL") },
                modifier = Modifier.fillMaxWidth(),
                singleLine = true,
            )
            OutlinedTextField(
                value = username,
                onValueChange = { username = it },
                label = { Text("Username") },
                modifier = Modifier.fillMaxWidth(),
                singleLine = true,
            )
            OutlinedTextField(
                value = password,
                onValueChange = { password = it },
                label = { Text("Password") },
                modifier = Modifier.fillMaxWidth(),
                singleLine = true,
            )
            if (error.isNotEmpty()) {
                Text(text = error, color = MaterialTheme.colorScheme.error)
            }
            Button(
                onClick = {
                    busy = true
                    error = ""
                    val base = HeraldUrl.normalizeBaseUrl(server)
                    lifecycleScope.launch {
                        try {
                            withContext(Dispatchers.IO) {
                                api.baseUrl = base
                                val login = api.login(username, password)
                                api.jwt = login.token
                                // Contract §4: register on login as an upsert —
                                // fresh bind, token refresh and rebind land here.
                                api.registerDevice(
                                    RegisterDeviceRequest(
                                        platform = "android",
                                        pushToken = session.pushToken,
                                        appVersion = appVersion(),
                                    ),
                                )
                            }
                            session.serverUrl = base
                            session.jwt = api.jwt
                            session.username = username
                            onLoggedIn()
                        } catch (e: Exception) {
                            error = "login failed: ${e.message}"
                        } finally {
                            busy = false
                        }
                    }
                },
                enabled = !busy && server.isNotBlank() && username.isNotBlank() && password.isNotBlank(),
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text(if (busy) "Signing in…" else "Sign in")
            }
        }
    }

    @Composable
    private fun NotificationsScreen(
        pendingLink: HeraldDeepLink.Delivery?,
        onDeepLinkConsumed: () -> Unit,
        onOpen: (MobileNotification) -> Unit,
        onLoggedOut: () -> Unit,
    ) {
        var deviceList by remember { mutableStateOf<List<UserDevice>>(emptyList()) }
        var rows by remember { mutableStateOf<List<MobileNotification>>(emptyList()) }
        var error by remember { mutableStateOf("") }
        var loaded by remember { mutableStateOf(false) }
        var refreshKey by remember { mutableStateOf(0) }

        LaunchedEffect(refreshKey) {
            try {
                val (d, n) = withContext(Dispatchers.IO) {
                    api.devices() to api.notifications()
                }
                deviceList = d
                rows = n
                error = ""
            } catch (e: Exception) {
                error = e.message ?: "load failed"
            } finally {
                loaded = true
            }
        }

        // Deep-link resolution runs against the loaded rows on both the
        // cold start and the warm tap (pendingLink can arrive after the
        // load effect already ran, e.g. a push notification while the
        // list is showing).
        LaunchedEffect(pendingLink, rows) {
            val link = pendingLink ?: return@LaunchedEffect
            rows.firstOrNull { it.id == link.id }?.let { row ->
                onDeepLinkConsumed()
                onOpen(row)
            }
        }

        Column(modifier = Modifier.fillMaxSize().padding(16.dp)) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(text = "Herald", style = MaterialTheme.typography.headlineMedium)
                Row {
                    TextButton(onClick = { refreshKey++ }) { Text("Refresh") }
                    TextButton(onClick = {
                        lifecycleScope.launch {
                            try {
                                withContext(Dispatchers.IO) {
                                    deviceList.firstOrNull { it.pushToken == session.pushToken }
                                        ?.let { api.unregisterDevice(it.id) }
                                }
                            } catch (_: Exception) {
                                // Unbind is best-effort on logout; the upsert
                                // rebinds the row on the next login either way.
                            }
                            session.clear()
                            api.jwt = ""
                            onLoggedOut()
                        }
                    }) { Text("Log out") }
                }
            }
            if (error.isNotEmpty()) {
                Text(text = error, color = MaterialTheme.colorScheme.error, modifier = Modifier.padding(vertical = 8.dp))
            }
            if (deviceList.isNotEmpty()) {
                Card(modifier = Modifier.fillMaxWidth().padding(vertical = 8.dp)) {
                    Column(modifier = Modifier.padding(12.dp)) {
                        deviceList.forEach { d ->
                            Text(
                                text = "device ${d.platform} · ${d.status} · ${d.id}",
                                style = MaterialTheme.typography.bodySmall,
                            )
                        }
                    }
                }
            }
            HorizontalDivider()
            if (loaded && rows.isEmpty()) {
                Text(text = "No notifications yet", modifier = Modifier.padding(vertical = 16.dp))
            }
            LazyColumn {
                items(rows, key = { it.id }) { row ->
                    Column(modifier = Modifier.fillMaxWidth().padding(vertical = 8.dp)) {
                        OutlinedButton(onClick = { onOpen(row) }, modifier = Modifier.fillMaxWidth()) {
                            Text(
                                text = listOfNotNull(
                                    row.category ?: row.provider,
                                    row.status,
                                    formatDate(row.createdAt),
                                ).joinToString(" · "),
                            )
                        }
                    }
                }
            }
        }
    }

    @Composable
    private fun DetailScreen(row: MobileNotification, onBack: () -> Unit) {
        Column(modifier = Modifier.fillMaxSize().padding(24.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            Text(text = "Herald", style = MaterialTheme.typography.headlineMedium)
            Text(text = "delivery ${row.id}", style = MaterialTheme.typography.titleMedium)
            Text(text = "app: ${row.appId.ifEmpty { "-" }}")
            Text(text = "provider: ${row.provider.ifEmpty { "-" }}")
            Text(text = "status: ${row.status}")
            row.category?.let { Text(text = "category: $it") }
            row.level?.let { Text(text = "level: $it") }
            Text(text = "created: ${formatDate(row.createdAt)}")
            Text(text = "deep link: ${row.deepLink}")
            row.webUrl?.let { Text(text = "web: $it") }
            OutlinedButton(onClick = onBack) { Text("Back") }
        }
    }

    private fun appVersion(): String = appVersion(this)

    private companion object {
        const val REQUEST_NOTIFICATIONS = 0x6d31
    }

    private fun formatDate(epochSeconds: Long): String =
        SimpleDateFormat("yyyy-MM-dd HH:mm", Locale.US).format(Date(epochSeconds * 1000))
}
