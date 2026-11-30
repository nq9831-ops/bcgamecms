package dev.bcgame.core

import io.ktor.client.HttpClient
import io.ktor.client.engine.mock.MockEngine
import io.ktor.client.engine.mock.respond
import io.ktor.client.request.HttpRequestData
import io.ktor.http.HttpHeaders
import io.ktor.http.HttpStatusCode
import io.ktor.http.headersOf
import java.io.IOException
import java.util.Locale
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.SerializationException
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test

class ContractsTest {
    @Test
    fun `money rejects values outside the JavaScript safe integer contract`() {
        assertTrue(isMoneyMinor(0))
        assertTrue(isMoneyMinor(9_007_199_254_740_991L))
        assertFalse(isMoneyMinor(9_007_199_254_740_992L))
        assertFalse(isMoneyMinor(-9_007_199_254_740_992L))
        assertThrows(IllegalArgumentException::class.java) {
            fromWireMoney(WireMoney(Long.MAX_VALUE, Currency.CNY))
        }
    }

    @Test
    fun `fiat formatting stays exact at the safe integer boundary`() {
        assertEquals("¥1,234.56", formatMoneyMinor(123_456L, "CNY"))
        assertEquals(
            "¥90,071,992,547,409.91",
            formatMoneyMinor(9_007_199_254_740_991L, "CNY"),
        )
        assertEquals("-¥50.00", formatMoneyMinor(-5_000L, "CNY"))
    }

    @Test
    fun `currency scales and symbols match the reviewed shared contract`() {
        assertEquals("1.000000 USDT", formatMoneyMinor(1_000_000L, "USDT"))
        assertEquals("1.00000000 BTC", formatMoneyMinor(100_000_000L, "BTC"))
        assertEquals("1.00000000 ETH", formatMoneyMinor(100_000_000L, "ETH"))
        assertEquals("$123.45", formatMoneyMinor(12_345L, "USD", Locale.US))
        assertEquals("¥123,400", formatMoneyMinor(123_400L, "JPY", Locale.US))
        assertEquals("₩123,400", formatMoneyMinor(123_400L, "KRW", Locale.SIMPLIFIED_CHINESE))
        assertEquals("₫123,400", formatMoneyMinor(123_400L, "VND", Locale.SIMPLIFIED_CHINESE))
        assertEquals("0.000001 USDT", formatMoneyMinor(1L, "USDT"))
    }

    @Test
    fun `wire money conversion preserves integer minor units`() {
        val money = Money(12_345L, Currency.USD)
        assertEquals(WireMoney(12_345L, Currency.USD), toWireMoney(money))
        assertEquals(money, fromWireMoney(WireMoney(12_345L, Currency.USD)))
        val boundary = Json.decodeFromString(
            WireMoney.serializer(),
            """{"amount_minor":9007199254740991,"currency":"USD"}""",
        )
        assertEquals(9_007_199_254_740_991L, boundary.amountMinor)
        assertThrows(SerializationException::class.java) {
            Json.decodeFromString(
                WireMoney.serializer(),
                """{"amount_minor":9007199254740992,"currency":"USD"}""",
            )
        }
    }

    @Test
    fun `VIP monthly money fields reject unsafe minor units`() {
        val valid = """{"period":"2026-11","growth_minor":0,"rebate_minor":0,"currency":"CNY","growth_available":true}"""
        assertEquals(0L, Json.decodeFromString(VipMonthly.serializer(), valid).growthMinor)
        listOf("growth_minor", "rebate_minor").forEach { field ->
            val unsafe = valid.replace("\"$field\":0", "\"$field\":9007199254740992")
            assertThrows(SerializationException::class.java, field) {
                Json.decodeFromString(VipMonthly.serializer(), unsafe)
            }
        }
    }

    @Test
    fun `server time uses the measured offset and monotonic elapsed time`() {
        val calibrated = calibrateServerTime(
            serverTimeMs = 1_700_000_005_000L,
            localNowMs = 1_700_000_000_000L,
            monotonicNowMs = 10_000.25,
        )

        assertEquals(5_000L, calibrated.offsetMs)
        assertEquals(1_700_000_007_002L, serverNow(calibrated, 12_001.75))
    }

    @Test
    fun `server time accepts fractional samples and rounds elapsed milliseconds`() {
        val calibrated = calibrateServerTime(5_000L, 0L, 10_000.25)

        assertEquals(5_000L, serverNow(calibrated, 10_000.74))
        assertEquals(5_002L, serverNow(calibrated, 10_001.75))
    }

    @Test
    fun `RFC3339 parsing validates calendar dates and truncates to milliseconds`() {
        val calibrated = parseServerTime(
            "2024-02-29T23:59:59.123456789+08:00",
            localNowMs = 0L,
            monotonicNowMs = 100.0,
        )

        assertEquals(1_709_222_399_123L, calibrated.serverTimeMs)
        assertEquals(1_709_222_399_123L, calibrated.offsetMs)
        assertEquals(1_709_222_399_373L, serverNow(calibrated, 350.0))
    }

    @Test
    fun `RFC3339 parsing rejects malformed or impossible timestamps`() {
        val invalid = listOf(
            "not-a-time",
            "2026-02-30T00:00:00Z",
            "2026-02-29T00:00:00Z",
            "2026-04-31T00:00:00Z",
            "2026-13-01T00:00:00Z",
            "2026-01-01T24:00:00Z",
            "2026-01-01T00:60:00Z",
            "2026-01-01T00:00:60Z",
            "2026-01-01T00:00:00+24:00",
            "2026-01-01T00:00:00",
        )
        invalid.forEach { value ->
            val error = assertThrows(IllegalArgumentException::class.java) {
                parseServerTime(value, 0L, 0.0)
            }
            assertTrue(error.message.orEmpty().contains("RFC3339"))
        }
    }

    @Test
    fun `server time rejects non-finite samples and unsafe projections`() {
        assertThrows(IllegalArgumentException::class.java) {
            calibrateServerTime(0L, 0L, Double.NaN)
        }
        assertThrows(IllegalArgumentException::class.java) {
            calibrateServerTime(0L, 0L, Double.POSITIVE_INFINITY)
        }
        val nearLimit = calibrateServerTime(9_007_199_254_740_991L, 0L, 0.0)
        assertThrows(IllegalArgumentException::class.java) { serverNow(nearLimit, 1.0) }
    }

    @Test
    fun `mutation headers require and preserve a caller-owned idempotency key`() {
        assertEquals(
            mapOf("X-Request-Id" to "request-123", "Idempotency-Key" to "operation-123"),
            buildRequestHeaders(HttpMethod.POST, "operation-123", "request-123"),
        )
        assertThrows(IllegalArgumentException::class.java) {
            buildRequestHeaders(HttpMethod.POST, null, "request-123")
        }
        listOf("", " padded", "padded ", "bad\r\nkey", "x".repeat(256)).forEach { key ->
            assertThrows(IllegalArgumentException::class.java, key) {
                buildRequestHeaders(HttpMethod.PATCH, key, "request-123")
            }
        }
    }

    @Test
    fun `safe requests omit idempotency while retaining trace headers`() {
        assertEquals(
            mapOf("X-Request-Id" to "request-123"),
            buildRequestHeaders(HttpMethod.GET, null, "request-123"),
        )
        assertEquals(
            mapOf("X-Request-Id" to "request-123"),
            buildRequestHeaders(HttpMethod.GET, "ignored-key", "request-123"),
        )
    }

    @Test
    fun `login refresh and logout use the shared idempotency exception table`() {
        assertEquals(listOf("login", "refreshSession", "logout"), IDEMPOTENCY_KEY_EXEMPT_OPERATIONS)
        IDEMPOTENCY_KEY_EXEMPT_OPERATIONS.forEach { operation ->
            assertEquals(
                mapOf("X-Request-Id" to "request-123"),
                buildRequestHeaders(HttpMethod.POST, null, "request-123", operation),
            )
            assertEquals(
                mapOf("X-Request-Id" to "request-123"),
                buildRequestHeaders(HttpMethod.POST, "ignored-key", "request-123", operation),
            )
        }
        assertThrows(IllegalArgumentException::class.java) {
            buildRequestHeaders(HttpMethod.POST, null, "request-123", "register")
        }
    }

    @Test
    fun `request ids satisfy the Go gateway trace grammar`() {
        val requestId = createRequestId { "123e4567-e89b-42d3-a456-426614174000" }
        assertEquals("123e4567-e89b-42d3-a456-426614174000", requestId)
        assertTrue(Regex("^[A-Za-z0-9_-]{8,64}$").matches(requestId))
        assertThrows(IllegalArgumentException::class.java) {
            buildRequestHeaders(HttpMethod.GET, null, "bad id")
        }
    }

    @Test
    fun `flat Go errors preserve stable code request id and retryability`() {
        val error = parseApiError(
            422,
            mapOf(
                "code" to "INSUFFICIENT_BALANCE",
                "message" to "insufficient balance",
                "request_id" to "req-current",
            ),
            "req-header",
        )

        assertTrue(error is ApiError)
        assertEquals("INSUFFICIENT_BALANCE", error.code)
        assertEquals("insufficient balance", error.message)
        assertEquals(422, error.status)
        assertEquals("req-current", error.requestId)
        assertFalse(error.retryable)
        assertNull(error.details)
    }

    @Test
    fun `legacy nested errors use meta request id and explicit retryability`() {
        val details = mapOf("region" to "test")
        val error = parseApiError(
            503,
            mapOf(
                "error" to mapOf(
                    "code" to "UNAVAILABLE",
                    "message" to "try later",
                    "retryable" to false,
                    "details" to details,
                ),
                "meta" to mapOf("request_id" to "req-nested"),
            ),
        )

        assertEquals("UNAVAILABLE", error.code)
        assertEquals("req-nested", error.requestId)
        assertFalse(error.retryable)
        assertEquals(details, error.details)
    }

    @Test
    fun `malformed error bodies fall back to status and header request id`() {
        val error = parseApiError(502, "<html>bad gateway</html>", "req-header")

        assertEquals("HTTP_502", error.code)
        assertEquals("Request failed with status 502", error.message)
        assertEquals("req-header", error.requestId)
        assertTrue(error.retryable)
    }

    @Test
    fun `API configuration requires HTTPS and rejects embedded credentials`() {
        assertThrows(IllegalArgumentException::class.java) {
            ApiClientConfig("http://api.example.invalid/v1", "device-123")
        }
        assertThrows(IllegalArgumentException::class.java) {
            ApiClientConfig("https://user:password@api.example.invalid/v1", "device-123")
        }
        assertThrows(IllegalArgumentException::class.java) {
            ApiClientConfig("https://api.example.invalid/v1?token=secret", "device-123")
        }
        assertThrows(IllegalArgumentException::class.java) { ApiClientConfig("", "device-123") }
        assertThrows(IllegalArgumentException::class.java) {
            ApiClientConfig("https://api.example.invalid/v1", "")
        }
    }

    @Test
    fun `typed login request omits auth idempotency and calibrates response server time`() = runBlocking {
        var captured: HttpRequestData? = null
        val engine = MockEngine { request ->
            captured = request
            respond(
                content = """
                    {
                      "data": {
                        "access_token": "access-fixture",
                        "refresh_token": "refresh-fixture",
                        "token_type": "Bearer",
                        "expires_in": 900,
                        "user": { "id": "user-1", "tenant_id": "tenant-1" }
                      },
                      "meta": {
                        "request_id": "req-login-1",
                        "server_time": "2023-11-14T22:13:25.000Z"
                      }
                    }
                """.trimIndent(),
                status = HttpStatusCode.OK,
                headers = headersOf(HttpHeaders.ContentType, "application/json"),
            )
        }
        val client = HttpClient(engine)
        val api = ApiClient(
            config = ApiClientConfig("https://api.example.invalid/v1/", "device-123"),
            httpClient = client,
            localNowMs = { 1_700_000_000_000L },
            monotonicNowMs = { 100.25 },
        )

        val result = try {
            api.login(username = "alice", password = "fixture-password")
        } finally {
            client.close()
        }

        val request = requireNotNull(captured)
        assertEquals("https://api.example.invalid/v1/auth/login", request.url.toString())
        assertEquals("POST", request.method.value)
        assertEquals("device-123", request.headers["X-Device-Id"])
        assertTrue(requireNotNull(request.headers["X-Request-Id"]).length in 8..64)
        assertNull(request.headers["Idempotency-Key"])
        assertNull(request.headers[HttpHeaders.Authorization])
        val requestBody = Json.parseToJsonElement((request.body as io.ktor.http.content.TextContent).text).jsonObject
        assertEquals("alice", requestBody.getValue("username").jsonPrimitive.content)
        assertEquals("access-fixture", result.data.accessToken)
        assertEquals("req-login-1", result.meta.requestId)
        assertEquals(5_000L, result.serverTime.offsetMs)
    }

    @Test
    fun `wallet GET attaches bearer auth but never an idempotency key`() = runBlocking {
        var captured: HttpRequestData? = null
        val engine = MockEngine { request ->
            captured = request
            respond(
                content = """
                    {
                      "data": {
                        "wallets": [{
                          "currency": "CNY",
                          "scale": 2,
                          "available_minor": 12345,
                          "frozen_minor": 0,
                          "pending_minor": 0,
                          "bonus_locked_minor": 0
                        }]
                      },
                      "meta": { "request_id": "req-wallet", "server_time": "2026-11-30T00:00:00Z" }
                    }
                """.trimIndent(),
                status = HttpStatusCode.OK,
                headers = headersOf(HttpHeaders.ContentType, "application/json"),
            )
        }
        val client = HttpClient(engine)
        val api = ApiClient(
            config = ApiClientConfig("https://api.example.invalid/v1", "device-123"),
            httpClient = client,
            accessTokenProvider = { "bearer-fixture" },
        )

        val result = try {
            api.getWallets()
        } finally {
            client.close()
        }

        assertEquals("GET", requireNotNull(captured).method.value)
        assertEquals("Bearer bearer-fixture", captured?.headers?.get(HttpHeaders.Authorization))
        assertNull(captured?.headers?.get("Idempotency-Key"))
        val wallet = result.data.wallets.single()
        assertEquals(12_345L, wallet.availableMinor)
        assertEquals(Currency.CNY, wallet.currency)
    }

    @Test
    fun `wallet GET maps every unsafe balance field to malformed response`() = runBlocking {
        val fields = listOf("available_minor", "frozen_minor", "pending_minor", "bonus_locked_minor")
        fields.forEach { field ->
            val content = """
                {
                  "data": {"wallets": [{
                    "currency": "CNY", "scale": 2,
                    "available_minor": 0, "frozen_minor": 0,
                    "pending_minor": 0, "bonus_locked_minor": 0
                  }]},
                  "meta": {"request_id": "req-unsafe-wallet", "server_time": "2026-11-30T00:00:00Z"}
                }
            """.trimIndent().replace("\"$field\": 0", "\"$field\": 9007199254740992")
            val engine = MockEngine {
                respond(
                    content = content,
                    status = HttpStatusCode.OK,
                    headers = headersOf(HttpHeaders.ContentType, "application/json"),
                )
            }
            val client = HttpClient(engine)
            val api = ApiClient(ApiClientConfig("https://api.example.invalid/v1", "device-123"), client)

            val error = assertThrows(ApiError::class.java, field) {
                runBlocking { api.getWallets() }
            }
            client.close()

            assertEquals(field, "INVALID_RESPONSE", error.code)
            assertEquals(200, error.status)
            assertEquals("req-unsafe-wallet", error.requestId)
            assertFalse(error.retryable)
        }
    }

    @Test
    fun `bet GET maps unsafe stake payout and net win to malformed response`() = runBlocking {
        val replacements = listOf(
            "stake" to ("\"stake\":{\"amount_minor\":0" to "\"stake\":{\"amount_minor\":9007199254740992"),
            "payout" to ("\"payout\":{\"amount_minor\":0" to "\"payout\":{\"amount_minor\":9007199254740992"),
            "total_stake" to ("\"total_stake\":{\"amount_minor\":0" to "\"total_stake\":{\"amount_minor\":9007199254740992"),
            "total_payout" to ("\"total_payout\":{\"amount_minor\":0" to "\"total_payout\":{\"amount_minor\":9007199254740992"),
            "net_win_minor" to ("\"net_win_minor\":0" to "\"net_win_minor\":9007199254740992"),
        )
        replacements.forEach { (field, replacement) ->
            val bet = """
                {
                  "id":"bet-1", "table_id":"table-1", "table_name":"Table", "game_name":"Game",
                  "round_id":"round-1", "market":"main", "odds":"2.00",
                  "stake":{"amount_minor":0,"currency":"CNY"},
                  "payout":{"amount_minor":0,"currency":"CNY"}, "status":"SETTLED",
                  "created_at":"2026-11-30T00:00:00Z", "settled_at":"2026-11-30T00:01:00Z",
                  "status_code":2, "status_text":"settled", "settled":true,
                  "total_stake":{"amount_minor":0,"currency":"CNY"}, "game_id":"game-1",
                  "placed_at":"2026-11-30T00:00:00Z",
                  "total_payout":{"amount_minor":0,"currency":"CNY"}, "net_win_minor":0
                }
            """.trimIndent()
            val content = """{"data":[${bet.replace(replacement.first, replacement.second)}],"meta":{"request_id":"req-unsafe-bet","server_time":"2026-11-30T00:00:00Z"}}"""
            val engine = MockEngine {
                respond(
                    content = content,
                    status = HttpStatusCode.OK,
                    headers = headersOf(HttpHeaders.ContentType, "application/json"),
                )
            }
            val client = HttpClient(engine)
            val api = ApiClient(ApiClientConfig("https://api.example.invalid/v1", "device-123"), client)

            val error = assertThrows(ApiError::class.java, field) {
                runBlocking { api.getBets() }
            }
            client.close()

            assertEquals(field, "INVALID_RESPONSE", error.code)
            assertEquals(200, error.status)
            assertEquals("req-unsafe-bet", error.requestId)
            assertFalse(error.retryable)
        }
    }

    @Test
    fun `lobby queries are URL encoded without credentials or idempotency`() = runBlocking {
        var captured: HttpRequestData? = null
        val engine = MockEngine { request ->
            captured = request
            respond(
                content = """{"data":[],"meta":{"request_id":"req-games","server_time":"2026-11-30T00:00:00Z"}}""",
                status = HttpStatusCode.OK,
                headers = headersOf(HttpHeaders.ContentType, "application/json"),
            )
        }
        val client = HttpClient(engine)
        val api = ApiClient(
            ApiClientConfig("https://api.example.invalid/v1", "device-123"),
            client,
            accessTokenProvider = { "must-not-leak" },
        )

        try {
            api.getGames(categoryId = "table games", search = "龙虎", limit = 20)
        } finally {
            client.close()
        }

        val request = requireNotNull(captured)
        assertEquals("/v1/games", request.url.encodedPath)
        assertEquals("table games", request.url.parameters["category_id"])
        assertEquals("龙虎", request.url.parameters["search"])
        assertEquals("20", request.url.parameters["limit"])
        assertNull(request.url.parameters["tenant_id"])
        assertNull(request.headers[HttpHeaders.Authorization])
        assertNull(request.headers["Idempotency-Key"])
    }

    @Test
    fun `transport maps Go error envelopes without losing the trace id`() = runBlocking {
        val engine = MockEngine {
            respond(
                content = """{"code":"UNAUTHENTICATED","message":"login required","request_id":"req-error"}""",
                status = HttpStatusCode.Unauthorized,
                headers = headersOf(HttpHeaders.ContentType, "application/json"),
            )
        }
        val client = HttpClient(engine)
        val api = ApiClient(ApiClientConfig("https://api.example.invalid/v1", "device-123"), client)

        val error = assertThrows(ApiError::class.java) {
            runBlocking { api.getWallets() }
        }
        client.close()

        assertEquals("UNAUTHENTICATED", error.code)
        assertEquals(401, error.status)
        assertEquals("req-error", error.requestId)
        assertFalse(error.retryable)
    }

    @Test
    fun `transport preserves validated retry and rate limit headers on 429`() = runBlocking {
        val engine = MockEngine {
            respond(
                content = """{"code":"RATE_LIMITED","message":"too many requests","request_id":"req-rate-limit","retryable":true}""",
                status = HttpStatusCode.TooManyRequests,
                headers = headersOf(
                    HttpHeaders.ContentType to listOf("application/json"),
                    "X-Request-Id" to listOf("req-header-rate-limit"),
                    "Retry-After" to listOf("7"),
                    "X-RateLimit-Limit" to listOf("1"),
                    "X-RateLimit-Remaining" to listOf("0"),
                    "X-RateLimit-Reset" to listOf("1793923200"),
                ),
            )
        }
        val client = HttpClient(engine)
        val api = ApiClient(ApiClientConfig("https://api.example.invalid/v1", "device-123"), client)

        val error = assertThrows(ApiError::class.java) {
            runBlocking { api.getWallets() }
        }
        client.close()

        assertEquals("RATE_LIMITED", error.code)
        assertEquals(429, error.status)
        assertEquals("req-rate-limit", error.requestId)
        assertTrue(error.retryable)
        assertEquals(7L, error.retryAfterSeconds)
        assertEquals(RateLimitInfo(limit = 1L, remaining = 0L, resetAtEpochSeconds = 1_793_923_200L), error.rateLimit)
    }

    @Test
    fun `invalid 429 rate limit headers become malformed protocol errors`() = runBlocking {
        val valid = mapOf(
            HttpHeaders.ContentType to "application/json",
            "X-Request-Id" to "req-invalid-rate-limit",
            "Retry-After" to "7",
            "X-RateLimit-Limit" to "1",
            "X-RateLimit-Remaining" to "0",
            "X-RateLimit-Reset" to "1793923200",
        )
        val invalidCases = listOf(
            "missing retry" to (valid - "Retry-After"),
            "zero retry" to (valid + ("Retry-After" to "0")),
            "negative retry" to (valid + ("Retry-After" to "-1")),
            "fractional retry" to (valid + ("Retry-After" to "1.5")),
            "overflow retry" to (valid + ("Retry-After" to "9223372036854775808")),
            "missing limit" to (valid - "X-RateLimit-Limit"),
            "zero limit" to (valid + ("X-RateLimit-Limit" to "0")),
            "invalid limit" to (valid + ("X-RateLimit-Limit" to "many")),
            "missing remaining" to (valid - "X-RateLimit-Remaining"),
            "nonzero remaining" to (valid + ("X-RateLimit-Remaining" to "1")),
            "missing reset" to (valid - "X-RateLimit-Reset"),
            "negative reset" to (valid + ("X-RateLimit-Reset" to "-1")),
            "invalid reset" to (valid + ("X-RateLimit-Reset" to "later")),
            "overflow reset" to (valid + ("X-RateLimit-Reset" to "9223372036854775808")),
        )
        invalidCases.forEach { (case, headers) ->
            val engine = MockEngine {
                respond(
                    content = """{"code":"RATE_LIMITED","message":"too many requests"}""",
                    status = HttpStatusCode.TooManyRequests,
                    headers = headersOf(*headers.map { (name, value) -> name to listOf(value) }.toTypedArray()),
                )
            }
            val client = HttpClient(engine)
            val api = ApiClient(ApiClientConfig("https://api.example.invalid/v1", "device-123"), client)

            val error = assertThrows(ApiError::class.java, case) {
                runBlocking { api.getWallets() }
            }
            client.close()

            assertEquals(case, "INVALID_RESPONSE", error.code)
            assertEquals(case, 429, error.status)
            assertEquals(case, "req-invalid-rate-limit", error.requestId)
            assertFalse(error.retryable)
        }
    }

    @Test
    fun `transport failures become stable retryable client errors`() = runBlocking {
        val engine = MockEngine { throw IOException("offline fixture") }
        val client = HttpClient(engine)
        val api = ApiClient(ApiClientConfig("https://api.example.invalid/v1", "device-123"), client)

        val error = assertThrows(ApiError::class.java) {
            runBlocking { api.getWallets() }
        }
        client.close()

        assertEquals("NETWORK_ERROR", error.code)
        assertEquals(0, error.status)
        assertTrue(error.retryable)
    }

    @Test
    fun `request deadline becomes a retryable network error`() {
        val engine = MockEngine {
            delay(500)
            respond(
                content = """{"data":{"wallets":[]},"meta":{"request_id":"req-slow","server_time":"2026-11-30T00:00:00Z"}}""",
                status = HttpStatusCode.OK,
                headers = headersOf(HttpHeaders.ContentType, "application/json"),
            )
        }
        val client = HttpClient(engine)
        val api = ApiClient(
            ApiClientConfig("https://api.example.invalid/v1", "device-123"),
            client,
            requestTimeoutMs = 50,
        )

        val error = assertThrows(ApiError::class.java) {
            runBlocking { api.getWallets() }
        }
        client.close()

        assertEquals("NETWORK_ERROR", error.code)
        assertTrue(error.retryable)
    }

    @Test
    fun `cancellation during response processing is never converted to an API error`() {
        val engine = MockEngine {
            respond(
                content = """{"data":{"wallets":[]},"meta":{"request_id":"req-cancel","server_time":"2026-11-30T00:00:00Z"}}""",
                status = HttpStatusCode.OK,
                headers = headersOf(HttpHeaders.ContentType, "application/json"),
            )
        }
        val cancellation = CancellationException("cancellation fixture")
        val client = HttpClient(engine)
        val api = ApiClient(
            ApiClientConfig("https://api.example.invalid/v1", "device-123"),
            client,
            localNowMs = { throw cancellation },
        )

        val thrown = assertThrows(CancellationException::class.java) {
            runBlocking { api.getWallets() }
        }
        client.close()
        assertSame(cancellation, thrown)
    }

    @Test
    fun `malformed success envelopes become non-retryable protocol errors`() = runBlocking {
        val engine = MockEngine {
            respond(
                content = """{"data":{"wallets":[]}}""",
                status = HttpStatusCode.OK,
                headers = headersOf(HttpHeaders.ContentType, "application/json"),
            )
        }
        val client = HttpClient(engine)
        val api = ApiClient(ApiClientConfig("https://api.example.invalid/v1", "device-123"), client)

        val error = assertThrows(ApiError::class.java) {
            runBlocking { api.getWallets() }
        }
        client.close()

        assertEquals("INVALID_RESPONSE", error.code)
        assertEquals(200, error.status)
        assertFalse(error.retryable)
    }
}

private fun <T : Throwable> assertThrows(
    type: Class<T>,
    message: String? = null,
    block: () -> Unit,
): T {
    try {
        block()
    } catch (thrown: Throwable) {
        if (type.isInstance(thrown)) return type.cast(thrown)
        throw AssertionError(message ?: "expected ${type.name}, got ${thrown::class.java.name}", thrown)
    }
    throw AssertionError(message ?: "expected ${type.name} to be thrown")
}
