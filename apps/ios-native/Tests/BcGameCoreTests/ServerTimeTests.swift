import Foundation
import XCTest
@testable import BcGame

final class ServerTimeTests: XCTestCase {
    func testParsesRFC3339AndProjectsWithMonotonicElapsedTime() throws {
        let calibration = try ServerTimeCalibration.parse(
            "2024-01-01T00:00:00.123Z",
            localNowMs: 1_700_000_000_000,
            monotonicNowSeconds: 50.25
        )

        XCTAssertEqual(calibration.serverTimeMs, 1_704_067_200_123)
        XCTAssertEqual(calibration.offsetMs, 4_067_200_123)
        XCTAssertEqual(try calibration.now(monotonicNowSeconds: 52.75), 1_704_067_202_623)
    }

    func testParsesNumericTimezoneOffsets() throws {
        let calibration = try ServerTimeCalibration.parse(
            "2024-01-01T08:00:00+08:00",
            localNowMs: 1_704_067_200_000,
            monotonicNowSeconds: 10
        )
        XCTAssertEqual(calibration.serverTimeMs, 1_704_067_200_000)
        XCTAssertEqual(calibration.offsetMs, 0)

        let negativeOffset = try ServerTimeCalibration.parse(
            "2023-12-31T19:00:00-05:00",
            localNowMs: 0,
            monotonicNowSeconds: 0
        )
        XCTAssertEqual(negativeOffset.serverTimeMs, 1_704_067_200_000)
    }

    func testRejectsMalformedOrImpossibleRFC3339Timestamps() {
        for invalid in [
            "2024-01-01 00:00:00Z",
            "2024-02-30T00:00:00Z",
            "2023-02-29T00:00:00Z",
            "2024-13-01T00:00:00Z",
            "2024-01-01T24:00:00Z",
            "2024-01-01T00:60:00Z",
            "2024-01-01T00:00:00",
            "2024-01-01T00:00:00+24:00"
        ] {
            XCTAssertThrowsError(
                try ServerTimeCalibration.parse(invalid, localNowMs: 0, monotonicNowSeconds: 0),
                "Accepted invalid timestamp: \(invalid)"
            )
        }
    }

    func testParsesFebruaryDatesInNonLeapYears() throws {
        let calibration = try ServerTimeCalibration.parse(
            "2026-02-10T00:00:00Z",
            localNowMs: 0,
            monotonicNowSeconds: 0
        )
        XCTAssertEqual(calibration.serverTimeMs, 1_770_681_600_000)

        let lastDay = try ServerTimeCalibration.parse(
            "2027-02-28T00:00:00Z",
            localNowMs: 0,
            monotonicNowSeconds: 0
        )
        XCTAssertEqual(lastDay.serverTimeMs, 1_803_772_800_000)
    }

    func testAcceptsLeapDayAndRejectsNonLeapFebruary29() throws {
        let leapDay = try ServerTimeCalibration.parse(
            "2024-02-29T00:00:00Z",
            localNowMs: 0,
            monotonicNowSeconds: 0
        )
        XCTAssertEqual(leapDay.serverTimeMs, 1_709_164_800_000)

        XCTAssertThrowsError(
            try ServerTimeCalibration.parse("2026-02-29T00:00:00Z", localNowMs: 0, monotonicNowSeconds: 0)
        )
    }

    func testClockNeverFallsBackToDeviceWallClock() throws {
        let samples = ClockSamples(localMs: 1_704_067_200_000, seconds: 100)
        let clock = ServerTimeClock(
            localNowMs: { samples.localMs },
            monotonicNowSeconds: { samples.seconds }
        )

        XCTAssertThrowsError(try clock.now())
        try clock.update(serverTimeMs: 1_704_067_205_000, localNowMs: samples.localMs, monotonicNowSeconds: samples.seconds)
        XCTAssertEqual(clock.offsetMs, 5_000)

        samples.localMs = 1_704_067_900_000
        samples.seconds = 102.5
        XCTAssertEqual(try clock.now(), 1_704_067_207_500)
    }

    func testClockRejectsSampleThatWouldMoveProjectedTimeBackward() throws {
        let samples = ClockSamples(localMs: 1_704_067_200_000, seconds: 100)
        let clock = ServerTimeClock(
            localNowMs: { samples.localMs },
            monotonicNowSeconds: { samples.seconds }
        )
        try clock.update(
            serverTimeMs: 1_704_067_205_000,
            localNowMs: samples.localMs,
            monotonicNowSeconds: samples.seconds
        )

        samples.seconds = 101
        XCTAssertThrowsError(
            try clock.update(
                serverTimeMs: 1_704_067_204_000,
                localNowMs: samples.localMs,
                monotonicNowSeconds: samples.seconds
            )
        )

        samples.seconds = 102
        XCTAssertEqual(try clock.now(), 1_704_067_207_000)
        XCTAssertEqual(clock.offsetMs, 5_000)
    }

    func testRejectsUnsafeAndNonFiniteClockSamples() throws {
        XCTAssertThrowsError(
            try ServerTimeCalibration.parse("2024-01-01T00:00:00Z", localNowMs: 9_007_199_254_740_992, monotonicNowSeconds: 0)
        )
        XCTAssertThrowsError(
            try ServerTimeCalibration.parse("2024-01-01T00:00:00Z", localNowMs: 0, monotonicNowSeconds: .infinity)
        )
        XCTAssertThrowsError(
            try ServerTimeCalibration.parse("2024-01-01T00:00:00Z", localNowMs: 0, monotonicNowSeconds: .nan)
        )

        let calibration = try ServerTimeCalibration.parse(
            "2024-01-01T00:00:00Z",
            localNowMs: 0,
            monotonicNowSeconds: 0
        )
        XCTAssertThrowsError(try calibration.now(monotonicNowSeconds: .infinity))
        XCTAssertThrowsError(
            try ServerTimeCalibration(serverTimeMs: 9_007_199_254_740_991, localNowMs: 0, monotonicNowSeconds: 0)
                .now(monotonicNowSeconds: 1)
        )
    }
}

private final class ClockSamples: @unchecked Sendable {
    var localMs: Int64
    var seconds: TimeInterval

    init(localMs: Int64, seconds: TimeInterval) {
        self.localMs = localMs
        self.seconds = seconds
    }
}
