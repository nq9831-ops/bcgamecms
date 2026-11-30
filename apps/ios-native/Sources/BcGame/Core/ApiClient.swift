import Foundation

enum APIRequestError: Error, LocalizedError, Equatable {
    case invalidBaseURL
    case invalidPath
    case invalidRequestID
    case invalidIdempotencyKey
    case invalidBearerToken

    var errorDescription: String? {
        switch self {
        case .invalidBaseURL:
            "API base URL must be an HTTPS URL without credentials, query, or fragment"
        case .invalidPath:
            "API path must be a relative absolute path on the configured origin"
        case .invalidRequestID:
            "X-Request-Id must contain 8–64 letters, digits, underscores, or hyphens"
        case .invalidIdempotencyKey:
            "Mutating requests require a stable Idempotency-Key of 1–255 characters"
        case .invalidBearerToken:
            "Bearer token must be nonempty and contain no control characters"
        }
    }
}

struct APIRequest: Sendable {
    enum HTTPMethod: String, Sendable {
        case get = "GET"
        case post = "POST"
        case put = "PUT"
        case patch = "PATCH"
        case delete = "DELETE"

        fileprivate var mutatesState: Bool { self != .get }
    }

    enum AuthOperation: String, Sendable {
        case login
        case refreshSession
        case logout
    }

    let method: HTTPMethod
    let path: String
    let body: Data?
    let idempotencyKey: String?
    let operation: AuthOperation?

    init(
        method: HTTPMethod,
        path: String,
        body: Data? = nil,
        idempotencyKey: String? = nil,
        operation: AuthOperation? = nil
    ) {
        self.method = method
        self.path = path
        self.body = body
        self.idempotencyKey = idempotencyKey
        self.operation = operation
    }

    func makeURLRequest(baseURL: URL, bearerToken: String?, requestID: String) throws -> URLRequest {
        guard APIClient.isSecureBaseURL(baseURL) else { throw APIRequestError.invalidBaseURL }
        guard Self.isValidRequestID(requestID) else { throw APIRequestError.invalidRequestID }
        guard let url = Self.makeURL(baseURL: baseURL, path: path) else {
            throw APIRequestError.invalidPath
        }

        var request = URLRequest(url: url)
        request.httpMethod = method.rawValue
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        request.setValue(requestID, forHTTPHeaderField: "X-Request-Id")

        if let body {
            request.httpBody = body
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }

        if let bearerToken {
            guard !bearerToken.isEmpty,
                  !bearerToken.unicodeScalars.contains(where: { CharacterSet.controlCharacters.contains($0) }) else {
                throw APIRequestError.invalidBearerToken
            }
            request.setValue("Bearer \(bearerToken)", forHTTPHeaderField: "Authorization")
        }

        if method.mutatesState && operation == nil {
            guard let idempotencyKey, Self.isValidIdempotencyKey(idempotencyKey) else {
                throw APIRequestError.invalidIdempotencyKey
            }
            request.setValue(idempotencyKey, forHTTPHeaderField: "Idempotency-Key")
        }

        return request
    }

    fileprivate static func isValidRequestID(_ value: String) -> Bool {
        value.range(of: #"^[A-Za-z0-9_-]{8,64}$"#, options: .regularExpression) != nil
    }

    private static func isValidIdempotencyKey(_ value: String) -> Bool {
        guard (1...255).contains(value.count),
              value.first?.isWhitespace == false,
              value.last?.isWhitespace == false,
              !value.unicodeScalars.contains(where: { CharacterSet.controlCharacters.contains($0) }) else {
            return false
        }
        return true
    }

    private static func makeURL(baseURL: URL, path: String) -> URL? {
        guard path.hasPrefix("/"), !path.hasPrefix("//"),
              let pathComponents = URLComponents(string: path),
              pathComponents.scheme == nil,
              pathComponents.host == nil,
              pathComponents.fragment == nil,
              var components = URLComponents(url: baseURL, resolvingAgainstBaseURL: false) else {
            return nil
        }
        var basePath = components.percentEncodedPath
        while basePath.hasSuffix("/") {
            basePath.removeLast()
        }
        components.percentEncodedPath = basePath + pathComponents.percentEncodedPath
        components.percentEncodedQuery = pathComponents.percentEncodedQuery
        return components.url
    }
}

struct APIError: Error, LocalizedError, Equatable, Sendable {
    let code: String
    let message: String
    let status: Int
    let requestID: String?
    let retryable: Bool
    let retryAfterSeconds: TimeInterval?

    var errorDescription: String? { message }

    static func parse(
        status: Int,
        body: Data,
        requestID: String?,
        retryAfterSeconds: TimeInterval?
    ) -> APIError {
        let fallbackMessage = "Request failed with status \(status)"
        let fallbackCode = "HTTP_\(status)"
        guard let envelope = try? JSONDecoder().decode(ErrorEnvelope.self, from: body) else {
            return APIError(
                code: fallbackCode,
                message: fallbackMessage,
                status: status,
                requestID: requestID,
                retryable: status == 429 || status >= 500,
                retryAfterSeconds: retryAfterSeconds
            )
        }
        return APIError(
            code: envelope.code.flatMap { $0.isEmpty ? nil : $0 } ?? fallbackCode,
            message: envelope.message ?? fallbackMessage,
            status: status,
            requestID: envelope.requestID ?? requestID,
            retryable: envelope.retryable ?? (status == 429 || status >= 500),
            retryAfterSeconds: retryAfterSeconds
        )
    }

    private struct ErrorEnvelope: Decodable {
        let code: String?
        let message: String?
        let requestID: String?
        let retryable: Bool?

        private enum CodingKeys: String, CodingKey {
            case error
            case meta
            case code
            case message
            case requestID = "request_id"
            case retryable
        }

        private struct Payload: Decodable {
            let code: String?
            let message: String?
            let requestID: String?
            let retryable: Bool?

            enum CodingKeys: String, CodingKey {
                case code
                case message
                case requestID = "request_id"
                case retryable
            }

            init(code: String?, message: String?, requestID: String?, retryable: Bool?) {
                self.code = code
                self.message = message
                self.requestID = requestID
                self.retryable = retryable
            }

            init(from decoder: any Decoder) throws {
                let container = try decoder.container(keyedBy: CodingKeys.self)
                code = try? container.decodeIfPresent(String.self, forKey: .code)
                message = try? container.decodeIfPresent(String.self, forKey: .message)
                requestID = try? container.decodeIfPresent(String.self, forKey: .requestID)
                retryable = try? container.decodeIfPresent(Bool.self, forKey: .retryable)
            }
        }

        private struct Meta: Decodable {
            let requestID: String?

            enum CodingKeys: String, CodingKey {
                case requestID = "request_id"
            }

            init(from decoder: any Decoder) throws {
                let container = try decoder.container(keyedBy: CodingKeys.self)
                requestID = try? container.decodeIfPresent(String.self, forKey: .requestID)
            }
        }

        init(from decoder: any Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            let nestedPayload = try? container.decodeIfPresent(Payload.self, forKey: .error)
            let payload = try nestedPayload ?? Payload(from: decoder)
            let meta = try? container.decodeIfPresent(Meta.self, forKey: .meta)
            code = payload.code
            message = payload.message
            requestID = payload.requestID ?? meta?.requestID
            retryable = payload.retryable
        }
    }
}

/// Pagination metadata from the shared success envelope.
struct APIPagination: Equatable, Sendable {
    let nextCursor: String?
    let hasMore: Bool?
}

/// A decoded success envelope; paginated screens read `nextCursor` instead of
/// discarding the cursor carried in `meta`.
struct APIPage<Value: Decodable & Sendable>: Sendable {
    let data: Value
    let pagination: APIPagination
    let requestID: String
}

/// Native URLSession transport. Callers own idempotency keys and retry policy.
struct APIClient: Sendable {
    let baseURL: URL
    let session: URLSession
    let clock: ServerTimeClock
    private let bearerToken: @Sendable () -> String?
    private let requestID: @Sendable () -> String

    /// Native reads converge on a 15s request deadline (Harmony uses 10s connect / 15s read).
    static let defaultSession: URLSession = {
        let configuration = URLSessionConfiguration.default
        configuration.timeoutIntervalForRequest = 15
        configuration.timeoutIntervalForResource = 30
        return URLSession(configuration: configuration)
    }()

    init(
        baseURL: URL,
        session: URLSession = APIClient.defaultSession,
        clock: ServerTimeClock = ServerTimeClock(),
        bearerToken: @escaping @Sendable () -> String? = { nil },
        requestID: @escaping @Sendable () -> String = { UUID().uuidString }
    ) {
        self.baseURL = baseURL
        self.session = session
        self.clock = clock
        self.bearerToken = bearerToken
        self.requestID = requestID
    }

    func send<Value: Decodable & Sendable>(_ request: APIRequest) async throws -> Value {
        let page: APIPage<Value> = try await sendPage(request)
        return page.data
    }

    func sendPage<Value: Decodable & Sendable>(_ request: APIRequest) async throws -> APIPage<Value> {
        let response = try await perform(request)
        let object: Any
        do {
            object = try JSONSerialization.jsonObject(with: response.data, options: [.fragmentsAllowed])
        } catch {
            throw invalidResponse(status: response.status, requestID: response.requestID)
        }
        guard let envelope = object as? [String: Any],
              let meta = envelope["meta"] as? [String: Any],
              let requestID = meta["request_id"] as? String,
              APIRequest.isValidRequestID(requestID),
              let serverTime = meta["server_time"] as? String,
              let payload = envelope["data"] else {
            throw invalidResponse(status: response.status, requestID: response.requestID)
        }

        let pagination: APIPagination
        do {
            pagination = try Self.pagination(from: meta)
        } catch {
            throw invalidResponse(status: response.status, requestID: requestID)
        }

        let calibration: ServerTimeCalibration
        do {
            calibration = try ServerTimeCalibration.parse(
                serverTime,
                localNowMs: 0,
                monotonicNowSeconds: 0
            )
            try clock.update(serverTimeMs: calibration.serverTimeMs)
        } catch {
            throw invalidResponse(status: response.status, requestID: requestID)
        }

        let value: Value
        do {
            let payloadData = try JSONSerialization.data(withJSONObject: payload, options: [.fragmentsAllowed])
            value = try JSONDecoder().decode(Value.self, from: payloadData)
        } catch {
            throw APIError(
                code: "INVALID_RESPONSE",
                message: "The server returned an invalid response body",
                status: response.status,
                requestID: requestID,
                retryable: false,
                retryAfterSeconds: nil
            )
        }
        return APIPage(data: value, pagination: pagination, requestID: requestID)
    }

    private enum PaginationError: Error {
        case invalid
    }

    private static func pagination(from meta: [String: Any]) throws -> APIPagination {
        let cursorValue = meta["next_cursor"]
        let nextCursor: String?
        switch cursorValue {
        case nil, is NSNull:
            nextCursor = nil
        case let cursor as String:
            nextCursor = cursor.isEmpty ? nil : cursor
        default:
            throw PaginationError.invalid
        }

        let hasMoreValue = meta["has_more"]
        let hasMore: Bool?
        switch hasMoreValue {
        case nil, is NSNull:
            hasMore = nil
        case let flag as Bool:
            hasMore = flag
        default:
            throw PaginationError.invalid
        }

        if hasMore == true && (nextCursor == nil || nextCursor?.isEmpty == true) {
            throw PaginationError.invalid
        }
        if hasMore == false, let nextCursor, !nextCursor.isEmpty {
            throw PaginationError.invalid
        }
        return APIPagination(nextCursor: nextCursor, hasMore: hasMore)
    }

    func send(_ request: APIRequest) async throws {
        _ = try await perform(request)
    }

    static func isSecureBaseURL(_ url: URL) -> Bool {
        guard url.scheme?.lowercased() == "https",
              let host = url.host, !host.isEmpty,
              url.user == nil,
              url.password == nil,
              url.query == nil,
              url.fragment == nil else {
            return false
        }
        return true
    }

    private struct HTTPPayload: Sendable {
        let data: Data
        let status: Int
        let requestID: String?
    }

    private func perform(_ request: APIRequest) async throws -> HTTPPayload {
        try Task.checkCancellation()
        let urlRequest = try request.makeURLRequest(
            baseURL: baseURL,
            bearerToken: bearerToken(),
            requestID: requestID()
        )
        let data: Data
        let response: URLResponse
        do {
            (data, response) = try await session.data(for: urlRequest)
        } catch is CancellationError {
            throw CancellationError()
        } catch let error as NSError where
            Task.isCancelled || (error.domain == NSURLErrorDomain && error.code == URLError.cancelled.rawValue) {
            throw CancellationError()
        } catch let error as URLError {
            throw APIError(
                code: "NETWORK_ERROR",
                message: error.localizedDescription,
                status: 0,
                requestID: nil,
                retryable: true,
                retryAfterSeconds: nil
            )
        }

        guard let httpResponse = response as? HTTPURLResponse else {
            throw invalidResponse(status: 0, requestID: nil)
        }
        let responseRequestID = httpResponse.value(forHTTPHeaderField: "X-Request-Id")
        guard (200..<300).contains(httpResponse.statusCode) else {
            throw APIError.parse(
                status: httpResponse.statusCode,
                body: data,
                requestID: responseRequestID,
                retryAfterSeconds: httpResponse.value(forHTTPHeaderField: "Retry-After")
                    .flatMap(TimeInterval.init)
            )
        }
        return HTTPPayload(data: data, status: httpResponse.statusCode, requestID: responseRequestID)
    }

    private func invalidResponse(status: Int, requestID: String?) -> APIError {
        APIError(
            code: "INVALID_RESPONSE",
            message: "The server returned an invalid response envelope",
            status: status,
            requestID: requestID,
            retryable: false,
            retryAfterSeconds: nil
        )
    }
}
