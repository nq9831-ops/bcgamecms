package dev.bcgame.core

import java.util.UUID

enum class HttpMethod {
    GET,
    POST,
    PUT,
    PATCH,
    DELETE,
}

val IDEMPOTENCY_KEY_EXEMPT_OPERATIONS = listOf("login", "refreshSession", "logout")

private val REQUEST_ID_PATTERN = Regex("^[A-Za-z0-9_-]{8,64}$")

fun createRequestId(randomUUID: () -> String = { UUID.randomUUID().toString() }): String {
    val requestId = randomUUID()
    require(REQUEST_ID_PATTERN.matches(requestId)) {
        "Request id must contain 8-64 letters, digits, underscores or hyphens"
    }
    return requestId
}

/**
 * Every mutation needs a caller-owned, stable key. Authentication session
 * operations use the shared exception table and must never be deduplicated.
 */
fun buildRequestHeaders(
    method: HttpMethod,
    idempotencyKey: String? = null,
    requestId: String = createRequestId(),
    operationId: String? = null,
): Map<String, String> {
    val isMutation = method != HttpMethod.GET
    val isExempt = operationId in IDEMPOTENCY_KEY_EXEMPT_OPERATIONS
    if (isMutation && !isExempt) {
        require(!idempotencyKey.isNullOrEmpty()) { "Idempotency key is required for mutating requests" }
        require(idempotencyKey.length <= 255) { "Idempotency key must be at most 255 characters" }
        require(idempotencyKey.trim() == idempotencyKey) { "Idempotency key must be trimmed" }
        require(idempotencyKey.none { it.code in 0..31 || it.code == 127 }) {
            "Idempotency key must contain no control characters"
        }
    }
    require(REQUEST_ID_PATTERN.matches(requestId)) {
        "Request id must contain 8-64 letters, digits, underscores or hyphens"
    }

    return buildMap {
        put("X-Request-Id", requestId)
        if (isMutation && !isExempt) put("Idempotency-Key", requireNotNull(idempotencyKey))
    }
}
