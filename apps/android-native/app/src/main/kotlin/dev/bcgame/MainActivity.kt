package dev.bcgame

import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import dev.bcgame.config.SecureConfig
import dev.bcgame.ui.AppRoot

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        val config = SecureConfig.fromHostConfig(BuildConfig.API_BASE_URL, BuildConfig.TENANT_ID)
        setContent {
            AppRoot(config = config)
        }
    }
}
