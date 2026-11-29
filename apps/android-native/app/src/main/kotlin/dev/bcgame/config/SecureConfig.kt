package dev.bcgame.config

/**
 * Secure configuration boundary. Production credentials must be supplied by a
 * protected host/deployment channel (for example Keystore-backed session storage
 * in a later window), never compiled into source or BuildConfig.
 */
data class SecureConfig(
    val apiBaseUrl: String? = null,
    val tenantId: String? = null,
) {
    val isConfigured: Boolean get() = !apiBaseUrl.isNullOrBlank()

    companion object {
        fun fromHostConfig(apiBaseUrl: String, tenantId: String): SecureConfig = SecureConfig(
            apiBaseUrl = apiBaseUrl.trim().takeIf { it.isNotEmpty() },
            tenantId = tenantId.trim().takeIf { it.isNotEmpty() },
        )
    }
}
