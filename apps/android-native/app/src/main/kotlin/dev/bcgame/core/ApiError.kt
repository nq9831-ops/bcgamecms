package dev.bcgame.core

/** Stable client error. Branch on code/status; message is display-only. */
class ApiError(
    val code: String,
    override val message: String,
    val status: Int,
    val requestId: String? = null,
    val retryable: Boolean = false,
    val details: Any? = null,
) : Exception(message)

fun parseApiError(status: Int, body: Any?, fallbackRequestId: String? = null): ApiError {
    val root = body as? Map<*, *>
    if (root == null) {
        return ApiError(
            code = "HTTP_$status",
            message = "Request failed with status $status",
            status = status,
            requestId = fallbackRequestId,
            retryable = status == 429 || status >= 500,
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
    )
}
