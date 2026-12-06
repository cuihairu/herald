package io.github.cuihairu.herald

import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextReplacement
import androidx.compose.ui.test.printToLog
import androidx.test.core.app.ActivityScenario
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import org.junit.Assert.assertTrue
import org.junit.Assume.assumeTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith

/**
 * The channel-agnostic M8-02 faces end-to-end against a real heraldd on
 * the host (emulator loopback 10.0.2.2): login, device bind surfacing in
 * /mobile/devices, seeded notification row in the list, deep-link jump to
 * its detail. Requires instrumentation args herald.server / herald.user /
 * herald.pass and a pre-seeded notification (category "itest") for the
 * user; without herald.server the test skips so a bare
 * connectedDebugAndroidTest stays green offline.
 */
@RunWith(AndroidJUnit4::class)
class HeraldFacesITest {

    @get:Rule
    val compose = createEmptyComposeRule()


    @Before
    fun freshSession() {
        // Start from a logged-out state regardless of what a previous run
        // left in the session store; the activity launches after this.
        val ctx = InstrumentationRegistry.getInstrumentation().targetContext
        ctx.getSharedPreferences("herald_session", android.content.Context.MODE_PRIVATE)
            .edit().clear().commit()
        // Pre-grant the receive face's runtime permission so MainActivity's
        // request never raises the system dialog over the compose window.
        InstrumentationRegistry.getInstrumentation().uiAutomation
            .grantRuntimePermission(
                ctx.packageName,
                android.Manifest.permission.POST_NOTIFICATIONS,
            )
    }

    @Test
    fun loginBindListJumpAgainstServer() {
        val args = InstrumentationRegistry.getArguments()
        val server = args.getString("herald.server") ?: ""
        assumeTrue("herald.server not set; faces test skipped", server.isNotEmpty())
        val user = args.getString("herald.user") ?: ""
        val pass = args.getString("herald.pass") ?: ""

        ActivityScenario.launch(MainActivity::class.java)

        // Login face: empty fields render after a session clear.
        compose.waitUntil("login screen", 15_000) {
            compose.onAllNodesWithText("Username").fetchSemanticsNodes().isNotEmpty()
        }
        compose.onNodeWithText("Server URL").performTextReplacement(server)
        compose.onNodeWithText("Username").performTextReplacement(user)
        compose.onNodeWithText("Password").performTextReplacement(pass)
        compose.onNodeWithText("Sign in").performClick()

        // After login the list face renders (Refresh/Log out actions).
        try {
            compose.waitUntil("notification list after login", 15_000) {
                compose.onAllNodesWithText("Refresh").fetchSemanticsNodes().isNotEmpty()
            }
        } catch (e: Throwable) {
            // Dump the tree so a refused login (server text on screen,
            // empty fields) is diagnosable from logcat.
            compose.onRoot().printToLog("HERALD_FACES")
            throw e
        }

        // Bind face: the just-registered device is on /mobile/devices. The
        // scratch server keeps every run's device row, so match the first.
        compose.waitUntil("device card", 15_000) {
            compose.onAllNodesWithText("device android", substring = true)
                .fetchSemanticsNodes().isNotEmpty()
        }
        assertTrue(
            compose.onAllNodesWithText("device android", substring = true)
                .fetchSemanticsNodes().isNotEmpty(),
        )

        // List face: the seeded row (category system → status delivered).
        compose.waitUntil("seeded row", 15_000) {
            compose.onAllNodesWithText("delivered", substring = true).fetchSemanticsNodes().isNotEmpty()
        }

        // Jump face: tapping the row lands on the deep-link detail.
        compose.onAllNodesWithText("delivered", substring = true)[0].performClick()
        compose.waitUntil("detail deep link", 10_000) {
            compose.onAllNodesWithText("deep link: herald://delivery/", substring = true)
                .fetchSemanticsNodes().isNotEmpty()
        }

        // Left running: the runner tears it down between classes, and a
        // singleTask activity cannot be closed by scenario anyway.
    }
}
