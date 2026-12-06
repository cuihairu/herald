package io.github.cuihairu.herald

import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextReplacement
import android.Manifest
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.test.core.app.ActivityScenario
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import io.github.cuihairu.herald.api.HeraldHttpApi
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Assume.assumeTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith

/**
 * The receive face on a real emulator: notification posting, the POST_NOTIFICATIONS
 * gate, and a push tap deep-linking to the delivery detail. Without
 * herald.server the posting legs run and the tap leg skips, so a bare
 * connectedDebugAndroidTest stays green offline.
 */
@RunWith(AndroidJUnit4::class)
class HeraldPushITest {

    @get:Rule
    val compose = createEmptyComposeRule()

    private val ctx get() = InstrumentationRegistry.getInstrumentation().targetContext

    @Before
    fun grantNotificationPermission() {
        // The receive face posts system notifications; API 33+ gates them
        // behind a runtime grant. Grant before the activity launches so the
        // runtime dialog never steals the compose window. (A revoke is not
        // tested here: revoking a runtime permission kills the app process,
        // which would take the instrumentation run down with it.)
        if (Build.VERSION.SDK_INT >= 33) {
            InstrumentationRegistry.getInstrumentation().uiAutomation
                .grantRuntimePermission(ctx.packageName, Manifest.permission.POST_NOTIFICATIONS)
        }
        // Start logged-out regardless of what a previous test left in the
        // session store; the activity launches after this.
        ctx.getSharedPreferences("herald_session", android.content.Context.MODE_PRIVATE)
            .edit().clear().commit()
    }

    @Test
    fun postsNotificationForDelivery() {
        val payload = HeraldPushPayload.parse(
            mapOf("id" to "dlv_it_1", "title" to "disk full", "body" to "on /dev/sda1"),
        )
        assertTrue("delivery push posts a notification", HeraldPush.show(ctx, payload))
        val active = activeNotifications()
        val n = posted { it.notification.extras.getString(NotificationCompat.EXTRA_TITLE) == "disk full" }
            ?: error("notification not posted; active=$active")
        assertEquals(HeraldPush.CHANNEL_ID, n.notification.channelId)
        assertEquals("disk full", n.notification.extras.getString(NotificationCompat.EXTRA_TITLE))
        assertEquals("on /dev/sda1", n.notification.extras.getString(NotificationCompat.EXTRA_TEXT))
        assertNotNull("notification is tappable", n.notification.contentIntent)
    }

    @Test
    fun postsListNotificationWithoutIdentity() {
        val payload = HeraldPushPayload.parse(mapOf("title" to "deploy finished"))
        assertTrue("data-only push posts a notification", HeraldPush.show(ctx, payload))
        val n = posted { it.notification.extras.getString(NotificationCompat.EXTRA_TITLE) == "deploy finished" }
            ?: error("fallback notification not posted")
        assertNotNull(n.notification.contentIntent)
    }

    @Test
    fun tapOpensDeepLinkDetail() {
        val args = InstrumentationRegistry.getArguments()
        val server = args.getString("herald.server") ?: ""
        assumeTrue("herald.server not set; tap test skipped", server.isNotEmpty())
        val user = args.getString("herald.user") ?: ""
        val pass = args.getString("herald.pass") ?: ""

        // Left running: the runner tears it down between classes, and a
        // singleTask activity cannot be closed by scenario anyway.
        ActivityScenario.launch(MainActivity::class.java)
        compose.waitUntil("login screen", 15_000) {
            compose.onAllNodesWithText("Username").fetchSemanticsNodes().isNotEmpty()
        }
        compose.onNodeWithText("Server URL").performTextReplacement(server)
        compose.onNodeWithText("Username").performTextReplacement(user)
        compose.onNodeWithText("Password").performTextReplacement(pass)
        compose.onNodeWithText("Sign in").performClick()
        compose.waitUntil("notification list after login", 15_000) {
            compose.onAllNodesWithText("Refresh").fetchSemanticsNodes().isNotEmpty()
        }

        // A real row: the tap resolves it through the list face.
        val session = SessionStore(ctx)
        val api = HeraldHttpApi().apply {
            baseUrl = session.serverUrl
            jwt = session.jwt
        }
        val rows = runBlocking { api.notifications() }
        val row = rows.firstOrNull { it.deepLink.isNotBlank() }
            ?: error("no seeded notification row for the tap test")

        val payload = HeraldPushPayload.parse(mapOf("delivery_id" to row.id))
        assertTrue("push posts for the seeded row", HeraldPush.show(ctx, payload))
        val n = posted { it.id == row.id.hashCode() }
            ?: error("seeded-row notification not posted")

        // The tap: the PendingIntent the notification carries.
        n.notification.contentIntent.send()
        compose.waitUntil("detail after push tap", 10_000) {
            compose.onAllNodesWithText("deep link: ${row.deepLink}", substring = true)
                .fetchSemanticsNodes().isNotEmpty()
        }
    }

    private fun activeNotifications() = NotificationManagerCompat.from(ctx).activeNotifications

    /**
     * The posting path retries briefly: [NotificationManagerCompat.notify] is a
     * binder call, so a tight read right after can predate the row landing.
     */
    private fun posted(predicate: (android.service.notification.StatusBarNotification) -> Boolean): android.service.notification.StatusBarNotification? {
        repeat(10) {
            activeNotifications().firstOrNull { predicate(it) }?.let { return it }
            Thread.sleep(50)
        }
        return null
    }
}