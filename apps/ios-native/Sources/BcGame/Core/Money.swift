import Foundation

enum Currency: String, Codable, CaseIterable, Hashable, Sendable {
    case cny = "CNY"
    case usd = "USD"
    case usdt = "USDT"

    var scale: Int {
        switch self {
        case .cny, .usd: 2
        case .usdt: 6
        }
    }
}

/// A ledger amount represented only by a safe integer minor-unit value.
struct Money: Codable, Hashable, Sendable {
    static let maximumSafeMinorUnit: Int64 = 9_007_199_254_740_991

    let amountMinor: Int64
    let currency: Currency

    private enum CodingKeys: String, CodingKey {
        case amountMinor = "amount_minor"
        case currency
    }

    init?(amountMinor: Int64, currency: Currency) {
        guard Self.isSafe(amountMinor) else { return nil }
        self.amountMinor = amountMinor
        self.currency = currency
    }

    init?(minorUnits: String, currency: Currency) {
        guard minorUnits.range(of: #"^-?[0-9]+$"#, options: .regularExpression) != nil,
              let amountMinor = Int64(minorUnits), Self.isSafe(amountMinor) else { return nil }
        self.init(amountMinor: amountMinor, currency: currency)
    }

    init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        let amountMinor = try container.decode(Int64.self, forKey: .amountMinor)
        let currency = try container.decode(Currency.self, forKey: .currency)
        guard Self.isSafe(amountMinor) else {
            throw DecodingError.dataCorruptedError(
                forKey: .amountMinor,
                in: container,
                debugDescription: "amount_minor must be a safe JSON integer"
            )
        }
        self.amountMinor = amountMinor
        self.currency = currency
    }

    var formatted: String {
        let isNegative = amountMinor < 0
        let magnitude = UInt64(abs(amountMinor))
        var digits = String(magnitude)

        if currency.scale > 0 {
            if digits.count <= currency.scale {
                digits = String(repeating: "0", count: currency.scale + 1 - digits.count) + digits
            }
        }

        let major: String
        let fraction: String
        if currency.scale > 0 {
            let splitIndex = digits.index(digits.endIndex, offsetBy: -currency.scale)
            major = String(digits[..<splitIndex])
            fraction = "." + String(digits[splitIndex...])
        } else {
            major = digits
            fraction = ""
        }

        let sign = isNegative ? "-" : ""
        let grouped = Self.grouped(major)
        if currency == .usdt {
            return "\(sign)\(grouped)\(fraction) USDT"
        }
        let symbol = currency == .cny ? "¥" : "$"
        return "\(sign)\(symbol)\(grouped)\(fraction)"
    }

    private static func isSafe(_ value: Int64) -> Bool {
        value >= -maximumSafeMinorUnit && value <= maximumSafeMinorUnit
    }

    private static func grouped(_ integer: String) -> String {
        var result = ""
        for (offset, character) in integer.reversed().enumerated() {
            if offset > 0 && offset % 3 == 0 {
                result.append(",")
            }
            result.append(character)
        }
        return String(result.reversed())
    }
}
