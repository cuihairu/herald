package io.github.cuihairu.herald

import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.tooling.preview.Preview

/**
 * M8-01 scaffold: a launchable Compose shell. The login / device
 * registration / notification-list faces (M8-02) hang off this activity
 * once the project is in place.
 */
class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContent {
            MaterialTheme {
                Surface(modifier = Modifier.fillMaxSize()) {
                    HeraldHome()
                }
            }
        }
    }
}

@Composable
fun HeraldHome() {
    Text(text = "Herald")
}

@Preview(showBackground = true)
@Composable
fun HeraldHomePreview() {
    MaterialTheme {
        HeraldHome()
    }
}
