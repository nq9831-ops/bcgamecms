import Foundation
import XCTest
@testable import BcGame

final class ContractsTests: XCTestCase {
    func testBuildsAuthenticatedRequestWithIdempotencyAndTraceHeaders() throws {
        let request = try APIRequest(
            method: .post,
            path: "/bets",
            body: Data(#"{"amount_minor":100}"#.utf8),
            idempotencyKey: "bet-operation-123"
        ).makeURLRequest(
            baseURL: URL(string: "https://api.example.invalid/v1")!,
            bearerToken: "test-access-token",
            requestID: "req-12345678"
        )

        XCTAssertEqual(request.url?.absoluteString, "https://api.example.invalid/v1/bets")
        XCTAssertEqual(request.httpMethod, "POST")
        XCTAssertEqual(request.value(forHTTPHeaderField: "Authorization"), "Bearer test-access-token")
        XCTAssertEqual(request.value(forHTTPHeaderField: "Idempotency-Key"), "bet-operation-123")
        XCTAssertEqual(request.value(forHTTPHeaderField: "X-Request-Id"), "req-12345678")
        XCTAssertEqual(request.value(forHTTPHeaderField: "Accept"), "application/json")
        XCTAssertEqual(request.value(forHTTPHeaderField: "Content-Type"), "application/json")
        XCTAssertEqual(request.httpBody, Data(#"{"amount_minor":100}"#.utf8))
    }

    func testNormalizesTrailingSlashInBaseURLPath() throws {
        let request = try APIRequest(method: .get, path: "/wallets")
            .makeURLRequest(
                baseURL: URL(string: "https://api.example.invalid/v1/")!,
                bearerToken: nil,
                requestID: "req-12345678"
            )

        XCTAssertEqual(request.url?.absoluteString, "https://api.example.invalid/v1/wallets")
    }

    func testGetOmitsIdempotencyAndMissingCredentials() throws {
        let request = try APIRequest(method: .get, path: "/games?category_id=table")
            .makeURLRequest(
                baseURL: URL(string: "https://api.example.invalid/v1")!,
                bearerToken: nil,
                requestID: "req-12345678"
            )

        XCTAssertEqual(request.url?.absoluteString, "https://api.example.invalid/v1/games?category_id=table")
        XCTAssertNil(request.value(forHTTPHeaderField: "Idempotency-Key"))
        XCTAssertNil(request.value(forHTTPHeaderField: "Authorization"))
        XCTAssertNil(request.value(forHTTPHeaderField: "Content-Type"))
    }

    func testAuthenticationOperationsAreIdempotencyExempt() throws {
        for operation in [APIRequest.AuthOperation.login, .refreshSession, .logout] {
            let request = try APIRequest(method: .post, path: "/auth/example", operation: operation)
                .makeURLRequest(
                    baseURL: URL(string: "https://api.example.invalid/v1")!,
                    bearerToken: nil,
                    requestID: "req-12345678"
                )
            XCTAssertNil(request.value(forHTTPHeaderField: "Idempotency-Key"))
        }
    }

    func testMutatingRequestsRejectMissingOrUnsafeIdempotencyKeys() throws {
        let baseURL = URL(string: "https://api.example.invalid/v1")!
        for method in [APIRequest.HTTPMethod.post, .put, .patch, .delete] {
            XCTAssertThrowsError(
                try APIRequest(method: method, path: "/wallets")
                    .makeURLRequest(baseURL: baseURL, bearerToken: nil, requestID: "req-12345678")
            )
        }

        for invalidKey in ["", " key", "key ", "bad\r\nkey", String(repeating: "x", count: 256)] {
            XCTAssertThrowsError(
                try APIRequest(method: .post, path: "/bets", idempotencyKey: invalidKey)
                    .makeURLRequest(baseURL: baseURL, bearerToken: nil, requestID: "req-12345678")
            )
        }

        let internalSpace = try APIRequest(method: .post, path: "/bets", idempotencyKey: "idem/with space?")
            .makeURLRequest(baseURL: baseURL, bearerToken: nil, requestID: "req-12345678")
        XCTAssertEqual(internalSpace.value(forHTTPHeaderField: "Idempotency-Key"), "idem/with space?")
    }

    func testRejectsUnsafeBaseURLPathRequestIDAndToken() throws {
        let request = APIRequest(method: .get, path: "/games")
        XCTAssertThrowsError(
            try request.makeURLRequest(
                baseURL: URL(string: "http://api.example.invalid/v1")!,
                bearerToken: nil,
                requestID: "req-12345678"
            )
        )
        XCTAssertThrowsError(
            try request.makeURLRequest(
                baseURL: URL(string: "https://user:pass@api.example.invalid/v1")!,
                bearerToken: nil,
                requestID: "req-12345678"
            )
        )
        XCTAssertThrowsError(
            try APIRequest(method: .get, path: "//evil.example/games")
                .makeURLRequest(
                    baseURL: URL(string: "https://api.example.invalid/v1")!,
                    bearerToken: nil,
                    requestID: "req-12345678"
                )
        )
        XCTAssertThrowsError(
            try request.makeURLRequest(
                baseURL: URL(string: "https://api.example.invalid/v1")!,
                bearerToken: nil,
                requestID: "bad id"
            )
        )
        XCTAssertThrowsError(
            try request.makeURLRequest(
                baseURL: URL(string: "https://api.example.invalid/v1")!,
                bearerToken: "token\r\ninjected: value",
                requestID: "req-12345678"
            )
        )
    }

    func testMapsFlatGoErrorEnvelopeAndRetryMetadata() {
        let body = Data(#"{"code":"RATE_LIMITED","message":"Slow down","request_id":"req-body123"}"#.utf8)
        let error = APIError.parse(
            status: 429,
            body: body,
            requestID: "req-header1",
            retryAfterSeconds: 12
        )

        XCTAssertEqual(error.code, "RATE_LIMITED")
        XCTAssertEqual(error.message, "Slow down")
        XCTAssertEqual(error.requestID, "req-body123")
        XCTAssertEqual(error.status, 429)
        XCTAssertTrue(error.retryable)
        XCTAssertEqual(error.retryAfterSeconds, 12)
    }

    func testNestedErrorUsesExplicitRetryabilityAndMetaRequestID() {
        let body = Data(#"{"error":{"code":"UNAVAILABLE","message":"Try later","retryable":false},"meta":{"request_id":"req-nested1"}}"#.utf8)
        let error = APIError.parse(
            status: 503,
            body: body,
            requestID: "req-header1",
            retryAfterSeconds: nil
        )

        XCTAssertEqual(error.code, "UNAVAILABLE")
        XCTAssertEqual(error.message, "Try later")
        XCTAssertEqual(error.requestID, "req-nested1")
        XCTAssertFalse(error.retryable)
    }

    func testNestedErrorCanExplicitlyEnableRetryability() {
        let body = Data(#"{"error":{"code":"RETRY_REQUEST","message":"Retry later","retryable":true}}"#.utf8)
        let error = APIError.parse(
            status: 400,
            body: body,
            requestID: "req-header1",
            retryAfterSeconds: nil
        )

        XCTAssertEqual(error.code, "RETRY_REQUEST")
        XCTAssertEqual(error.requestID, "req-header1")
        XCTAssertTrue(error.retryable)
    }

    func testFlatErrorRespectsExplicitRetryability() {
        let body = Data(#"{"code":"UNAVAILABLE","message":"Try later","request_id":"req-body123","retryable":false}"#.utf8)
        let error = APIError.parse(
            status: 503,
            body: body,
            requestID: "req-header1",
            retryAfterSeconds: nil
        )

        XCTAssertEqual(error.requestID, "req-body123")
        XCTAssertFalse(error.retryable)
    }

    func testMalformedRetryabilityPreservesCodeAndFallsBackToStatus() {
        let bodies = [
            #"{"code":"UNAVAILABLE","message":"Try later","retryable":"false"}"#,
            #"{"error":{"code":"UNAVAILABLE","message":"Try later","retryable":"false"}}"#,
        ]
        for body in bodies {
            let error = APIError.parse(
                status: 503,
                body: Data(body.utf8),
                requestID: "req-header1",
                retryAfterSeconds: nil
            )

            XCTAssertEqual(error.code, "UNAVAILABLE")
            XCTAssertEqual(error.message, "Try later")
            XCTAssertTrue(error.retryable)
        }
    }

    func testMixedMalformedErrorFieldsPreserveIndependentValidValues() {
        let cases: [(body: String, code: String, message: String, requestID: String, retryable: Bool)] = [
            (
                body: #"{"code":"VALID_CODE","message":42,"request_id":"req-body123","retryable":false}"#,
                code: "VALID_CODE",
                message: "Request failed with status 503",
                requestID: "req-body123",
                retryable: false
            ),
            (
                body: #"{"error":{"code":"VALID_CODE","message":"Try later","request_id":42,"retryable":false},"meta":{"request_id":"req-meta123"}}"#,
                code: "VALID_CODE",
                message: "Try later",
                requestID: "req-meta123",
                retryable: false
            ),
            (
                body: #"{"error":{"code":42,"message":"Try later","request_id":"req-body123","retryable":false},"meta":{"request_id":"req-meta123"}}"#,
                code: "HTTP_503",
                message: "Try later",
                requestID: "req-body123",
                retryable: false
            ),
            (
                body: #"{"error":{"code":"VALID_CODE","message":"Try later","request_id":"req-body123","retryable":false},"meta":{"request_id":42}}"#,
                code: "VALID_CODE",
                message: "Try later",
                requestID: "req-body123",
                retryable: false
            ),
        ]

        for testCase in cases {
            let error = APIError.parse(
                status: 503,
                body: Data(testCase.body.utf8),
                requestID: "req-header1",
                retryAfterSeconds: nil
            )

            XCTAssertEqual(error.code, testCase.code, testCase.body)
            XCTAssertEqual(error.message, testCase.message, testCase.body)
            XCTAssertEqual(error.requestID, testCase.requestID, testCase.body)
            XCTAssertEqual(error.retryable, testCase.retryable, testCase.body)
        }
    }

    func testMalformedErrorFallsBackToHTTPStatusAndHeaderRequestID() {
        let error = APIError.parse(
            status: 503,
            body: Data("<html>bad gateway</html>".utf8),
            requestID: "req-header1",
            retryAfterSeconds: nil
        )
        XCTAssertEqual(error.code, "HTTP_503")
        XCTAssertEqual(error.message, "Request failed with status 503")
        XCTAssertEqual(error.requestID, "req-header1")
        XCTAssertTrue(error.retryable)

        let unauthenticated = APIError.parse(
            status: 401,
            body: Data("{}".utf8),
            requestID: nil,
            retryAfterSeconds: nil
        )
        XCTAssertEqual(unauthenticated.code, "HTTP_401")
        XCTAssertFalse(unauthenticated.retryable)
    }

    func testURLSessionDecodesOpenAPIWalletsAndCalibratesServerTime() async throws {
        let samples = MonotonicSamples(seconds: 40)
        let clock = ServerTimeClock(
            localNowMs: { 1_704_067_200_000 },
            monotonicNowSeconds: { samples.seconds }
        )
        let client = makeClient(clock: clock) { request in
            XCTAssertEqual(request.url?.path, "/v1/wallets")
            let body = Data(#"{"data":{"wallets":[{"currency":"CNY","scale":2,"available_minor":12345,"frozen_minor":100,"pending_minor":20,"bonus_locked_minor":3}]},"meta":{"request_id":"req-12345678","server_time":"2024-01-01T00:00:05.123Z"}}"#.utf8)
            return (200, ["Content-Type": "application/json", "X-Request-Id": "req-12345678"], body)
        }

        let wallets = try await client.send(APIRequest(method: .get, path: "/wallets")) as WalletsData
        XCTAssertEqual(wallets.wallets.count, 1)
        let wallet = try XCTUnwrap(wallets.wallets.first)
        XCTAssertEqual(wallet.currency, "CNY")
        XCTAssertEqual(wallet.scale, 2)
        XCTAssertEqual(wallet.availableMinor, 12_345)
        XCTAssertEqual(wallet.frozenMinor, 100)
        XCTAssertEqual(wallet.pendingMinor, 20)
        XCTAssertEqual(wallet.bonusLockedMinor, 3)
        XCTAssertEqual(clock.offsetMs, 5_123)
        samples.seconds = 41.5
        XCTAssertEqual(try clock.now(), 1_704_067_206_623)
    }

    func testURLSessionThrowsMappedAPIError() async throws {
        let client = makeClient { _ in
            (
                409,
                ["Content-Type": "application/json", "X-Request-Id": "req-12345678"],
                Data(#"{"code":"CONFLICT","message":"Idempotency conflict","request_id":"req-12345678"}"#.utf8)
            )
        }

        do {
            _ = try await client.send(APIRequest(method: .post, path: "/bets", idempotencyKey: "bet-key-1")) as Money
            XCTFail("Expected API error")
        } catch let error as APIError {
            XCTAssertEqual(error.code, "CONFLICT")
            XCTAssertEqual(error.status, 409)
            XCTAssertEqual(error.requestID, "req-12345678")
            XCTAssertFalse(error.retryable)
        }
    }

    func testURLSessionDoesNotAutomaticallyRetryMutations() async throws {
        let counter = RequestCounter()
        let client = makeClient { _ in
            counter.increment()
            return (
                503,
                ["Content-Type": "application/json", "X-Request-Id": "req-12345678", "Retry-After": "1"],
                Data(#"{"code":"UNAVAILABLE","message":"Try later","request_id":"req-12345678"}"#.utf8)
            )
        }

        do {
            _ = try await client.send(
                APIRequest(method: .post, path: "/deposits", idempotencyKey: "deposit-key-1")
            ) as Money
            XCTFail("Expected API error")
        } catch let error as APIError {
            XCTAssertTrue(error.retryable)
            XCTAssertEqual(error.retryAfterSeconds, 1)
        }
        XCTAssertEqual(counter.value, 1)
    }

    func testURLSessionRejectsSuccessWithoutRequiredServerTime() async throws {
        let client = makeClient { _ in
            (
                200,
                ["Content-Type": "application/json"],
                Data(#"{"data":{"amount_minor":1,"currency":"CNY"},"meta":{"request_id":"req-12345678"}}"#.utf8)
            )
        }

        do {
            _ = try await client.send(APIRequest(method: .get, path: "/wallets")) as Money
            XCTFail("Expected invalid-response error")
        } catch let error as APIError {
            XCTAssertEqual(error.code, "INVALID_RESPONSE")
        }
    }

    func testURLSessionMapsOfflineTransportFailure() async throws {
        let client = makeClient { _ in throw URLError(.notConnectedToInternet) }

        do {
            _ = try await client.send(APIRequest(method: .get, path: "/games")) as Money
            XCTFail("Expected network error")
        } catch let error as APIError {
            XCTAssertEqual(error.code, "NETWORK_ERROR")
            XCTAssertEqual(error.status, 0)
            XCTAssertTrue(error.retryable)
        }
    }

    func testURLSessionMapsURLErrorCancellationToCancellationError() async throws {
        let client = makeClient { _ in
            throw NSError(
                domain: NSURLErrorDomain,
                code: URLError.cancelled.rawValue,
                userInfo: [NSLocalizedDescriptionKey: "The operation could not be completed."]
            )
        }

        do {
            _ = try await client.send(APIRequest(method: .get, path: "/games")) as Money
            XCTFail("Expected cancellation")
        } catch is CancellationError {
            // Expected: URLSession cancellation must never become retryable network failure.
        } catch {
            XCTFail("Expected CancellationError, got \(error)")
        }
    }

    func testURLSessionPropagatesTaskCancellation() async throws {
        let client = makeClient { _ in
            throw URLError(.notConnectedToInternet)
        }
        let task = Task {
            try await client.send(APIRequest(method: .get, path: "/games")) as Money
        }
        task.cancel()

        do {
            _ = try await task.value
            XCTFail("Expected cancellation")
        } catch is CancellationError {
            // Expected: a cancelled Swift task remains a cancellation.
        } catch {
            XCTFail("Expected CancellationError, got \(error)")
        }
    }

    func testURLSessionRejectsOutOfOrderServerTimeWithoutRegressingClock() async throws {
        let samples = MonotonicSamples(seconds: 40)
        let counter = RequestCounter()
        let clock = ServerTimeClock(
            localNowMs: { 1_704_067_200_000 },
            monotonicNowSeconds: { samples.seconds }
        )
        let client = makeClient(clock: clock) { _ in
            let serverTime = counter.increment() == 1
                ? "2024-01-01T00:00:05.123Z"
                : "2024-01-01T00:00:04.000Z"
            let body = Data(#"{"data":{"amount_minor":1,"currency":"CNY"},"meta":{"request_id":"req-12345678","server_time":"\#(serverTime)"}}"#.utf8)
            return (200, ["Content-Type": "application/json"], body)
        }

        _ = try await client.send(APIRequest(method: .get, path: "/games")) as Money
        samples.seconds = 41

        do {
            _ = try await client.send(APIRequest(method: .get, path: "/games")) as Money
            XCTFail("Expected stale server-time response to be rejected")
        } catch let error as APIError {
            XCTAssertEqual(error.code, "INVALID_RESPONSE")
            XCTAssertEqual(error.status, 200)
            XCTAssertEqual(error.requestID, "req-12345678")
            XCTAssertFalse(error.retryable)
        }

        samples.seconds = 42
        XCTAssertEqual(try clock.now(), 1_704_067_207_123)
        XCTAssertEqual(clock.offsetMs, 5_123)
    }

    func testURLSessionMapsInvalidServerTimeToInvalidResponse() async throws {
        let client = makeClient { _ in
            (
                201,
                ["Content-Type": "application/json"],
                Data(#"{"data":{"amount_minor":1,"currency":"CNY"},"meta":{"request_id":"req-12345678","server_time":"not-a-time"}}"#.utf8)
            )
        }

        do {
            _ = try await client.send(APIRequest(method: .post, path: "/deposits", idempotencyKey: "deposit-key-1")) as Money
            XCTFail("Expected invalid-response error")
        } catch let error as APIError {
            XCTAssertEqual(error.code, "INVALID_RESPONSE")
            XCTAssertEqual(error.status, 201)
            XCTAssertEqual(error.requestID, "req-12345678")
        }
    }

    func testURLSessionMapsPayloadDecodeFailureWithActualStatus() async throws {
        let client = makeClient { _ in
            (
                201,
                ["Content-Type": "application/json"],
                Data(#"{"data":{"amount_minor":"invalid","currency":"CNY"},"meta":{"request_id":"req-12345678","server_time":"2024-01-01T00:00:00Z"}}"#.utf8)
            )
        }

        do {
            _ = try await client.send(APIRequest(method: .post, path: "/deposits", idempotencyKey: "deposit-key-1")) as Money
            XCTFail("Expected decoding error")
        } catch let error as APIError {
            XCTAssertEqual(error.code, "INVALID_RESPONSE")
            XCTAssertEqual(error.status, 201)
            XCTAssertEqual(error.requestID, "req-12345678")
        }
    }

    func testURLSessionPreservesPaginationMetadata() async throws {
        let client = makeClient { _ in
            (
                200,
                ["Content-Type": "application/json"],
                Data(#"{"data":{"amount_minor":12345,"currency":"CNY"},"meta":{"request_id":"req-12345678","server_time":"2024-01-01T00:00:00Z","next_cursor":"cursor-2","has_more":true}}"#.utf8)
            )
        }

        let page: APIPage<Money> = try await client.sendPage(APIRequest(method: .get, path: "/bets?limit=1"))
        XCTAssertEqual(page.data.amountMinor, 12_345)
        XCTAssertEqual(page.pagination.nextCursor, "cursor-2")
        XCTAssertEqual(page.pagination.hasMore, true)
        XCTAssertEqual(page.requestID, "req-12345678")
    }

    func testURLSessionRejectsInconsistentPaginationMetadata() async throws {
        let client = makeClient { _ in
            (
                200,
                ["Content-Type": "application/json"],
                Data(#"{"data":{"amount_minor":1,"currency":"CNY"},"meta":{"request_id":"req-12345678","server_time":"2024-01-01T00:00:00Z","has_more":true}}"#.utf8)
            )
        }

        do {
            let _: APIPage<Money> = try await client.sendPage(APIRequest(method: .get, path: "/bets"))
            XCTFail("Expected invalid pagination metadata")
        } catch let error as APIError {
            XCTAssertEqual(error.code, "INVALID_RESPONSE")
        }
    }

    func testURLSessionAcceptsNoContentResponse() async throws {
        let client = makeClient { _ in (204, ["X-Request-Id": "req-12345678"], Data()) }
        try await client.send(APIRequest(method: .post, path: "/auth/logout", operation: .logout))
    }

    private func makeClient(
        clock: ServerTimeClock = ServerTimeClock(),
        handler: @escaping StubURLProtocol.Handler = { _ in
            (500, [:], Data("{}".utf8))
        }
    ) -> APIClient {
        StubURLProtocol.setHandler(handler)
        addTeardownBlock { StubURLProtocol.setHandler(nil) }
        let configuration = URLSessionConfiguration.ephemeral
        configuration.protocolClasses = [StubURLProtocol.self]
        return APIClient(
            baseURL: URL(string: "https://api.example.invalid/v1")!,
            session: URLSession(configuration: configuration),
            clock: clock,
            bearerToken: { nil },
            requestID: { "req-12345678" }
        )
    }
}

private struct WalletsData: Decodable, Sendable {
    let wallets: [Wallet]
}

private struct Wallet: Decodable, Sendable {
    let currency: String
    let scale: Int
    let availableMinor: Int64
    let frozenMinor: Int64
    let pendingMinor: Int64
    let bonusLockedMinor: Int64

    private enum CodingKeys: String, CodingKey {
        case currency, scale
        case availableMinor = "available_minor"
        case frozenMinor = "frozen_minor"
        case pendingMinor = "pending_minor"
        case bonusLockedMinor = "bonus_locked_minor"
    }
}

private final class MonotonicSamples: @unchecked Sendable {
    var seconds: TimeInterval
    init(seconds: TimeInterval) { self.seconds = seconds }
}

private final class RequestCounter: @unchecked Sendable {
    private let lock = NSLock()
    private var count = 0

    var value: Int {
        lock.lock()
        defer { lock.unlock() }
        return count
    }

    @discardableResult
    func increment() -> Int {
        lock.lock()
        count += 1
        defer { lock.unlock() }
        return count
    }
}

private final class StubURLProtocol: URLProtocol, @unchecked Sendable {
    typealias Handler = @Sendable (URLRequest) throws -> (Int, [String: String], Data)

    private static let lock = NSLock()
    nonisolated(unsafe) private static var handler: Handler?

    static func setHandler(_ newValue: Handler?) {
        lock.lock()
        handler = newValue
        lock.unlock()
    }

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        Self.lock.lock()
        let handler = Self.handler
        Self.lock.unlock()
        guard let handler else {
            client?.urlProtocol(self, didFailWithError: URLError(.badServerResponse))
            return
        }

        DispatchQueue.global().async {
            do {
                let (status, headers, body) = try handler(self.request)
                let response = HTTPURLResponse(
                    url: self.request.url!,
                    statusCode: status,
                    httpVersion: "HTTP/1.1",
                    headerFields: headers
                )!
                self.client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
                self.client?.urlProtocol(self, didLoad: body)
                self.client?.urlProtocolDidFinishLoading(self)
            } catch {
                self.client?.urlProtocol(self, didFailWithError: error)
            }
        }
    }

    override func stopLoading() {}
}
