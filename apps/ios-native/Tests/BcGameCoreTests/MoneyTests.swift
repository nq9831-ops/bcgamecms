import Foundation
import XCTest
@testable import BcGame

final class MoneyTests: XCTestCase {
    func testFormatsFiatMinorUnitsWithoutFloatingPointRounding() {
        XCTAssertEqual(Money(amountMinor: 123_456, currency: .cny)?.formatted, "¥1,234.56")
        XCTAssertEqual(Money(amountMinor: 12_345, currency: .usd)?.formatted, "$123.45")
        XCTAssertEqual(Money(amountMinor: 1, currency: .cny)?.formatted, "¥0.01")
        XCTAssertEqual(Money(amountMinor: 0, currency: .usd)?.formatted, "$0.00")
    }

    func testFormatsUSDTWithSixDecimalPlaces() {
        XCTAssertEqual(Money(amountMinor: 1_000_000, currency: .usdt)?.formatted, "1.000000 USDT")
        XCTAssertEqual(Money(amountMinor: 1_234_567, currency: .usdt)?.formatted, "1.234567 USDT")
        XCTAssertEqual(Money(amountMinor: -1_000_000, currency: .usdt)?.formatted, "-1.000000 USDT")
    }

    func testFormatsSafeIntegerBoundaryAndNegativeFiatExactly() {
        XCTAssertEqual(
            Money(amountMinor: 9_007_199_254_740_991, currency: .cny)?.formatted,
            "¥90,071,992,547,409.91"
        )
        XCTAssertEqual(Money(amountMinor: -5_000, currency: .cny)?.formatted, "-¥50.00")
    }

    func testRejectsAmountsOutsideSafeJSONIntegerRange() {
        XCTAssertNil(Money(amountMinor: 9_007_199_254_740_992, currency: .cny))
        XCTAssertNil(Money(amountMinor: -9_007_199_254_740_992, currency: .usdt))
    }

    func testParsesOnlyIntegerMinorUnitStrings() throws {
        XCTAssertEqual(Money(minorUnits: "12345", currency: .cny), Money(amountMinor: 12_345, currency: .cny))
        XCTAssertEqual(Money(minorUnits: "-1", currency: .usdt), Money(amountMinor: -1, currency: .usdt))

        for invalid in ["", " 1", "1 ", "1.0", "1e3", "+1", "9007199254740992"] {
            XCTAssertNil(Money(minorUnits: invalid, currency: .cny), "Accepted invalid minor units: \(invalid)")
        }

        let money = try JSONDecoder().decode(Money.self, from: Data(#"{"amount_minor":12345,"currency":"CNY"}"#.utf8))
        XCTAssertEqual(money.amountMinor, 12_345)
        XCTAssertEqual(money.currency, .cny)
    }

    func testDecodeRejectsUnknownCurrencyAndUnsafeInteger() {
        XCTAssertThrowsError(
            try JSONDecoder().decode(Money.self, from: Data(#"{"amount_minor":1,"currency":"BTC"}"#.utf8))
        )
        XCTAssertThrowsError(
            try JSONDecoder().decode(Money.self, from: Data(#"{"amount_minor":9007199254740992,"currency":"CNY"}"#.utf8))
        )
    }
}
