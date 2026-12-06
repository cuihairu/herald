package io.github.cuihairu.herald

import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithText
import org.junit.Rule
import org.junit.Test

/**
 * Emulator smoke test (the "Android Emulator 集成测试" anchor of M8-01):
 * the activity must launch under instrumentation and render the app
 * title through the Compose tree.
 */
class MainActivityTest {

    @get:Rule
    val composeRule = createAndroidComposeRule<MainActivity>()

    @Test
    fun homeRendersAppTitle() {
        composeRule.onNodeWithText("Herald").assertIsDisplayed()
    }
}
