package dev.bcgame.core

/** Validated W21 token-bucket headers attached to a rate-limit error. */
data class RateLimitInfo(
    val limit: Long,
    val remaining: Long,
    val resetAtEpochSeconds: Long,
) {
    init {
        require(limit >= 1) { "X-RateLimit-Limit must be positive" }
        require(remaining == 0L) { "X-RateLimit-Remaining must be zero on a rejected request" }
        require(resetAtEpochSeconds >= 0) { "X-RateLimit-Reset must be non-negative" }
    }
}

/** Stable client error. Branch on code/status; message is display-only. */
class ApiError(
    val code: String,
    override val message: String,
    val status: Int,
    val requestId: String? = null,
    val retryable: Boolean = false,
    val details: Any? = null,
    val retryAfterSeconds: Long? = null,
    val rateLimit: RateLimitInfo? = null,
) : Exception(message)

fun parseApiError(
    status: Int,
    body: Any?,
    fallbackRequestId: String? = null,
    headers: Map<String, String> = emptyMap(),
): ApiError {
    val rateLimitHeaders = if (status == 429) parseRateLimitHeaders(headers) else null
    val root = body as? Map<*, *>
    if (root == null) {
        return ApiError(
            code = "HTTP_$status",
            message = "Request failed with status $status",
            status = status,
            requestId = fallbackRequestId,
            retryable = status == 429 || status >= 500,
            retryAfterSeconds = rateLimitHeaders?.first,
            rateLimit = rateLimitHeaders?.second,
        )
    }

    val nested = root["error"] as? Map<*, *>
    val payload = nested ?: root
    val meta = root["meta"] as? Map<*, *>
    return ApiError(
        code = payload["code"] as? String ?: "HTTP_$status",
        message = payload["message"] as? String ?: "Request failed with status $status",
        status = status,
        requestId = payload["request_id"] as? String
            ?: meta?.get("request_id") as? String
            ?: fallbackRequestId,
        retryable = payload["retryable"] as? Boolean ?: (status == 429 || status >= 500),
        details = payload["details"],
        retryAfterSeconds = rateLimitHeaders?.first,
        rateLimit = rateLimitHeaders?.second,
    )
}

private fun parseRateLimitHeaders(headers: Map<String, String>): Pair<Long, RateLimitInfo> {
    val retryAfter = requiredHeaderLong(headers, "Retry-After")
    require(retryAfter >= 1) { "Retry-After must be positive" }
    val rateLimit = RateLimitInfo(
        limit = requiredHeaderLong(headers, "X-RateLimit-Limit"),
        remaining = requiredHeaderLong(headers, "X-RateLimit-Remaining"),
        resetAtEpochSeconds = requiredHeaderLong(headers, "X-RateLimit-Reset"),
    )
    return retryAfter to rateLimit
}

private fun requiredHeaderLong(headers: Map<String, String>, name: String): Long {
    val value = headers.entries.firstOrNull { it.key.equals(name, ignoreCase = true) }?.value
        ?.trim()
        .orEmpty()
    require(value.isNotEmpty() && value.all { it in '0'..'9' }) { "$name must be an unsigned integer" }
    return value.toLongOrNull() ?: throw IllegalArgumentException("$name is outside the supported integer range")
}
