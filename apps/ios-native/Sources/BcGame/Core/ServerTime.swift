import Foundation

enum ServerTimeError: Error, Equatable, Sendable {
    case invalidTimestamp
    case invalidClockSample(String)
    case outOfOrderClockSample
    case notCalibrated
}

/// An immutable server-clock sample. Only monotonic elapsed time is used after calibration.
struct ServerTimeCalibration: Equatable, Sendable {
    static let maximumSafeTimestampMs: Int64 = 9_007_199_254_740_991

    let serverTimeMs: Int64
    let receivedAtLocalMs: Int64
    let receivedAtMonotonicSeconds: TimeInterval

    var offsetMs: Int64 {
        serverTimeMs - receivedAtLocalMs
    }

    init(serverTimeMs: Int64, localNowMs: Int64, monotonicNowSeconds: TimeInterval) throws {
        guard Self.isSafeTimestamp(serverTimeMs), Self.isSafeTimestamp(localNowMs) else {
            throw ServerTimeError.invalidClockSample("wall-clock samples must be safe integer milliseconds")
        }
        guard monotonicNowSeconds.isFinite else {
            throw ServerTimeError.invalidClockSample("monotonic sample must be finite")
        }
        self.serverTimeMs = serverTimeMs
        self.receivedAtLocalMs = localNowMs
        self.receivedAtMonotonicSeconds = monotonicNowSeconds
    }

    static func parse(_ value: String, localNowMs: Int64, monotonicNowSeconds: TimeInterval) throws -> Self {
        guard let match = value.wholeMatch(of: #/^([0-9]{4})-([0-9]{2})-([0-9]{2})T([0-9]{2}):([0-9]{2}):([0-9]{2})(?:\.([0-9]{1,9}))?(Z|[+-][0-9]{2}:[0-9]{2})$/#) else {
            throw ServerTimeError.invalidTimestamp
        }

        let year = Int(match.1)!
        let month = Int(match.2)!
        let day = Int(match.3)!
        let hour = Int(match.4)!
        let minute = Int(match.5)!
        let second = Int(match.6)!
        let fraction = match.7
        let timezone = String(match.8)
        let offsetHour = Int(timezone.dropFirst().prefix(2)) ?? 0
        let offsetMinute = Int(timezone.suffix(2)) ?? 0

        // 天数由 daysInMonth 按年份判定，不能再用 isLeapYear 直接约束 2 月，
        // 否则非闰年的所有 2 月日期都会被误判为非法（2026-02-10 等）。
        guard year >= 1, (1...12).contains(month),
              (1...daysInMonth(month, year: year)).contains(day),
              (0...23).contains(hour), (0...59).contains(minute), (0...59).contains(second),
              (0...23).contains(offsetHour), (0...59).contains(offsetMinute) else {
            throw ServerTimeError.invalidTimestamp
        }

        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(secondsFromGMT: 0)!
        guard let date = calendar.date(from: DateComponents(
            year: year,
            month: month,
            day: day,
            hour: hour,
            minute: minute,
            second: second
        )) else {
            throw ServerTimeError.invalidTimestamp
        }

        let fractionalMs = fraction.map { Int64($0.padding(toLength: 3, withPad: "0", startingAt: 0))! } ?? 0
        let offsetSeconds = (offsetHour * 3_600 + offsetMinute * 60) * (timezone.hasPrefix("-") ? 1 : -1)
        let serverTimeMs = Int64(((date.timeIntervalSince1970 + Double(offsetSeconds)) * 1_000).rounded()) + fractionalMs
        return try Self(
            serverTimeMs: serverTimeMs,
            localNowMs: localNowMs,
            monotonicNowSeconds: monotonicNowSeconds
        )
    }

    func now(monotonicNowSeconds: TimeInterval) throws -> Int64 {
        guard monotonicNowSeconds.isFinite else {
            throw ServerTimeError.invalidClockSample("monotonic sample must be finite")
        }
        let elapsedMs = ((monotonicNowSeconds - receivedAtMonotonicSeconds) * 1_000).rounded()
        guard elapsedMs.isFinite,
              elapsedMs >= -9_223_372_036_854_775_808.0,
              elapsedMs < 9_223_372_036_854_775_808.0 else {
            throw ServerTimeError.invalidClockSample("projected elapsed time is out of range")
        }
        let projected = serverTimeMs.addingReportingOverflow(Int64(elapsedMs))
        guard !projected.overflow, Self.isSafeTimestamp(projected.partialValue) else {
            throw ServerTimeError.invalidClockSample("projected server time must be a safe integer")
        }
        return projected.partialValue
    }

    static func epochMilliseconds(from date: Date) throws -> Int64 {
        let milliseconds = (date.timeIntervalSince1970 * 1_000).rounded()
        guard milliseconds.isFinite,
              milliseconds >= -9_007_199_254_740_991.0,
              milliseconds <= 9_007_199_254_740_991.0 else {
            throw ServerTimeError.invalidClockSample("date must be a safe integer millisecond timestamp")
        }
        return Int64(milliseconds)
    }

    private static func isSafeTimestamp(_ value: Int64) -> Bool {
        value >= -maximumSafeTimestampMs && value <= maximumSafeTimestampMs
    }

    private static func isLeapYear(_ year: Int) -> Bool {
        year % 4 == 0 && (year % 100 != 0 || year % 400 == 0)
    }

    private static func daysInMonth(_ month: Int, year: Int) -> Int {
        switch month {
        case 2: isLeapYear(year) ? 29 : 28
        case 4, 6, 9, 11: 30
        default: 31
        }
    }
}

/// Thread-safe holder for the latest server-time sample. It never substitutes device wall time.
final class ServerTimeClock: @unchecked Sendable {
    private let lock = NSLock()
    private let localNowMs: @Sendable () -> Int64
    private let monotonicNowSeconds: @Sendable () -> TimeInterval
    private var calibration: ServerTimeCalibration?

    init(
        localNowMs: @escaping @Sendable () -> Int64 = { Int64((Date().timeIntervalSince1970 * 1_000).rounded()) },
        monotonicNowSeconds: @escaping @Sendable () -> TimeInterval = { ProcessInfo.processInfo.systemUptime }
    ) {
        self.localNowMs = localNowMs
        self.monotonicNowSeconds = monotonicNowSeconds
    }

    var offsetMs: Int64? {
        lock.lock()
        defer { lock.unlock() }
        return calibration?.offsetMs
    }

    func update(
        serverTimeMs: Int64,
        localNowMs: Int64? = nil,
        monotonicNowSeconds: TimeInterval? = nil
    ) throws {
        let sample = try ServerTimeCalibration(
            serverTimeMs: serverTimeMs,
            localNowMs: localNowMs ?? self.localNowMs(),
            monotonicNowSeconds: monotonicNowSeconds ?? self.monotonicNowSeconds()
        )
        lock.lock()
        defer { lock.unlock() }
        if let calibration {
            let currentServerTimeMs = try calibration.now(monotonicNowSeconds: sample.receivedAtMonotonicSeconds)
            if sample.serverTimeMs < currentServerTimeMs {
                throw ServerTimeError.outOfOrderClockSample
            }
        }
        calibration = sample
    }

    func now() throws -> Int64 {
        lock.lock()
        let sample = calibration
        lock.unlock()
        guard let sample else { throw ServerTimeError.notCalibrated }
        return try sample.now(monotonicNowSeconds: monotonicNowSeconds())
    }
}
