package dev.bcgame.core

import io.ktor.client.HttpClient
import io.ktor.client.request.header
import io.ktor.client.request.parameter
import io.ktor.client.request.request
import io.ktor.client.statement.bodyAsText
import io.ktor.http.ContentType
import io.ktor.http.appendPathSegments
import io.ktor.http.content.TextContent
import io.ktor.http.isSuccess
import io.ktor.http.takeFrom
import java.io.IOException
import java.net.URI
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.TimeoutCancellationException
import kotlinx.coroutines.withTimeout
import kotlinx.serialization.KSerializer
import kotlinx.serialization.SerializationException
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.jsonObject

/** Explicit host-supplied HTTPS configuration; no production origin is embedded. */
data class ApiClientConfig(
    val apiBaseUrl: String,
    val deviceId: String,
) {
    init {
        val trimmed = apiBaseUrl.trim()
        require(trimmed.isNotEmpty()) { "API base URL is required" }
        val uri = try {
            URI(trimmed)
        } catch (_: Exception) {
            throw IllegalArgumentException("API base URL must be a valid HTTPS URL")
        }
        require(uri.scheme.equals("https", ignoreCase = true) && !uri.host.isNullOrBlank()) {
            "API base URL must use HTTPS"
        }
        require(uri.rawUserInfo == null) { "API base URL must not contain credentials" }
        require(uri.rawQuery == null && uri.rawFragment == null) {
            "API base URL must not contain a query or fragment"
        }
        require(deviceId.isNotBlank() && deviceId.length <= 128) {
            "Device id must contain 1-128 characters"
        }
        require(deviceId.trim() == deviceId && deviceId.none { it.code in 0..31 || it.code == 127 }) {
            "Device id must be trimmed and contain no control characters"
        }
    }

    /** Normalized once so endpoint construction cannot duplicate a trailing slash. */
    val normalizedBaseUrl: String get() = apiBaseUrl.trim().trimEnd('/')
}

/**
 * Typed Ktor client for the shared OpenAPI surface. It never retries implicitly:
 * callers retain and reuse their own idempotency key when retrying a mutation.
 * The caller owns the HttpClient and its lifecycle.
 */
class ApiClient(
    private val config: ApiClientConfig,
    private val httpClient: HttpClient,
    private val accessTokenProvider: () -> String? = { null },
    private val localNowMs: () -> Long = System::currentTimeMillis,
    private val monotonicNowMs: () -> Double = { System.nanoTime() / 1_000_000.0 },
    private val requestTimeoutMs: Long = READ_TIMEOUT_MS,
    private val json: Json = Json {
        ignoreUnknownKeys = true
        explicitNulls = false
        encodeDefaults = false
    },
) {
    companion object {
        /** Matches the Harmony/iOS 15s request deadline; the host owns connect tuning. */
        const val READ_TIMEOUT_MS = 15_000L
    }

    private val publicOperations = setOf(
        "login",
        "refreshSession",
        "logout",
        "listBanners",
        "listCategories",
        "listGames",
        "getGame",
    )

    suspend fun login(username: String, password: String, otpCode: String? = null): ApiResult<LoginData> =
        execute(
            endpoint = listOf("auth", "login"),
            method = HttpMethod.POST,
            body = json.encodeToString(LoginRequest.serializer(), LoginRequest(username, password, otpCode)),
            operationId = "login",
            authenticated = false,
            serializer = LoginData.serializer(),
        )

    suspend fun refreshSession(refreshToken: String): ApiResult<TokenPair> =
        execute(
            endpoint = listOf("auth", "refresh"),
            method = HttpMethod.POST,
            body = json.encodeToString(RefreshRequest.serializer(), RefreshRequest(refreshToken)),
            operationId = "refreshSession",
            authenticated = false,
            serializer = TokenPair.serializer(),
        )

    suspend fun getCurrentUser(): ApiResult<Profile> = execute(
        endpoint = listOf("me"),
        method = HttpMethod.GET,
        body = null,
        operationId = "getCurrentUser",
        serializer = Profile.serializer(),
    )

    suspend fun getWallets(): ApiResult<WalletsData> = execute(
        endpoint = listOf("wallets"),
        method = HttpMethod.GET,
        body = null,
        operationId = "listWallets",
        serializer = WalletsData.serializer(),
    )

    suspend fun getBanners(): ApiResult<List<Banner>> = execute(
        endpoint = listOf("banners"),
        method = HttpMethod.GET,
        body = null,
        operationId = "listBanners",
        authenticated = false,
        serializer = Banner.serializer(),
        collection = true,
    )

    suspend fun getCategories(): ApiResult<List<Category>> = execute(
        endpoint = listOf("categories"),
        method = HttpMethod.GET,
        body = null,
        operationId = "listCategories",
        authenticated = false,
        serializer = Category.serializer(),
        collection = true,
    )

    suspend fun getGames(
        categoryId: String? = null,
        search: String? = null,
        cursor: String? = null,
        limit: Int? = null,
    ): ApiResult<List<Game>> = execute(
        endpoint = listOf("games"),
        method = HttpMethod.GET,
        body = null,
        operationId = "listGames",
        authenticated = false,
        serializer = Game.serializer(),
        collection = true,
        query = mapOf(
            "category_id" to categoryId,
            "search" to search,
            "cursor" to cursor,
            "limit" to limit?.toString(),
        ),
    )

    suspend fun getGame(gameId: String): ApiResult<Game> = execute(
        endpoint = listOf("games", gameId),
        method = HttpMethod.GET,
        body = null,
        operationId = "getGame",
        authenticated = false,
        serializer = Game.serializer(),
    )

    suspend fun getBets(
        status: String? = null,
        createdFrom: String? = null,
        cursor: String? = null,
        limit: Int? = null,
    ): ApiResult<List<Bet>> = execute(
        endpoint = listOf("bets"),
        method = HttpMethod.GET,
        body = null,
        operationId = "listBets",
        serializer = Bet.serializer(),
        collection = true,
        query = mapOf(
            "status" to status,
            "created_from" to createdFrom,
            "cursor" to cursor,
            "limit" to limit?.toString(),
        ),
    )

    private suspend fun <T> execute(
        endpoint: List<String>,
        method: HttpMethod,
        body: String?,
        operationId: String,
        serializer: KSerializer<T>,
        authenticated: Boolean = operationId !in publicOperations,
        collection: Boolean = false,
        query: Map<String, String?> = emptyMap(),
    ): ApiResult<T> {
        val requestId = createRequestId()
        val headers = buildRequestHeaders(method, requestId = requestId, operationId = operationId)
        val (response, responseBody) = try {
            withTimeout(requestTimeoutMs) {
                val result = httpClient.request {
                    url {
                        takeFrom(config.normalizedBaseUrl)
                        appendPathSegments(*endpoint.toTypedArray())
                    }
                    this.method = when (method) {
                        HttpMethod.GET -> io.ktor.http.HttpMethod.Get
                        HttpMethod.POST -> io.ktor.http.HttpMethod.Post
                        HttpMethod.PUT -> io.ktor.http.HttpMethod.Put
                        HttpMethod.PATCH -> io.ktor.http.HttpMethod.Patch
                        HttpMethod.DELETE -> io.ktor.http.HttpMethod.Delete
                    }
                    headers.forEach { (name, value) -> header(name, value) }
                    header("X-Device-Id", config.deviceId)
                    if (authenticated) {
                        accessTokenProvider()?.takeIf { it.isNotBlank() }?.let {
                            header(io.ktor.http.HttpHeaders.Authorization, "Bearer $it")
                        }
                    }
                    query.filterValues { !it.isNullOrBlank() }.forEach { (name, value) ->
                        parameter(name, value)
                    }
                    if (body != null) {
                        setBody(TextContent(body, ContentType.Application.Json))
                    }
                }
                result to result.bodyAsText()
            }
        } catch (timedOut: TimeoutCancellationException) {
            throw ApiError(
                code = "NETWORK_ERROR",
                message = "Network request timed out. Retry the same operation with the same idempotency key.",
                status = 0,
                requestId = requestId,
                retryable = true,
            )
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: IOException) {
            throw ApiError(
                code = "NETWORK_ERROR",
                message = "Network unavailable. Check your connection and retry.",
                status = 0,
                requestId = requestId,
                retryable = true,
            )
        }
        val responseRequestId = response.headers["X-Request-Id"] ?: requestId
        if (!response.status.isSuccess()) {
            val responseHeaders = response.headers.entries().associate { (name, values) ->
                name to values.joinToString(",")
            }
            val error = try {
                val errorBody = try {
                    json.parseToJsonElement(responseBody).toContractValue()
                } catch (_: SerializationException) {
                    responseBody
                }
                parseApiError(response.status.value, errorBody, responseRequestId, responseHeaders)
            } catch (cancelled: CancellationException) {
                throw cancelled
            } catch (_: IllegalArgumentException) {
                throw malformedResponse(response.status.value, responseRequestId)
            }
            throw error
        }

        val (data, meta, serverTime) = try {
            val root = json.parseToJsonElement(responseBody).jsonObject
            val meta = json.decodeFromJsonElement(ApiMeta.serializer(), root.getValue("meta"))
            val serverTime = parseServerTime(meta.serverTime, localNowMs(), monotonicNowMs())
            val element = root.getValue("data")
            val data = if (collection) {
                json.decodeFromJsonElement(ListSerializer(serializer), element)
            } else {
                json.decodeFromJsonElement(serializer, element)
            }
            data to meta to serverTime
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: RuntimeException) {
            throw malformedResponse(response.status.value, responseRequestId)
        }
        return ApiResult(data = data, meta = meta, serverTime = serverTime)
    }

    private fun malformedResponse(status: Int, requestId: String?): ApiError = ApiError(
        code = "INVALID_RESPONSE",
        message = "The server returned an invalid response.",
        status = status,
        requestId = requestId,
        retryable = false,
    )
}

private fun JsonElement.toContractValue(): Any? = when (this) {
    is JsonObject -> values.mapValues { (_, value) -> value.toContractValue() }
    is JsonArray -> map { it.toContractValue() }
    is JsonPrimitive -> if (isString) content else booleanOrNull ?: content
    else -> null
}
