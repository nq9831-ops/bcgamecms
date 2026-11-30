package dev.bcgame.core

import java.util.Locale
import kotlinx.serialization.KSerializer
import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.SerializationException
import kotlinx.serialization.descriptors.PrimitiveKind
import kotlinx.serialization.descriptors.PrimitiveSerialDescriptor
import kotlinx.serialization.encoding.Decoder
import kotlinx.serialization.encoding.Encoder

/** The shared contract's safe-integer range, independent of Kotlin's wider Long range. */
const val SAFE_MONEY_MINOR = 9_007_199_254_740_991L

@Serializable
enum class Currency {
    CNY,
    USD,
    USDT,
}

/** Integer minor units are the only transport representation of money. */
data class Money(
    val amountMinor: Long,
    val currency: Currency,
) {
    init {
        requireMoneyMinor(amountMinor)
    }
}

@Serializable
data class WireMoney(
    @SerialName("amount_minor") @Serializable(with = SafeMoneyMinorSerializer::class) val amountMinor: Long,
    val currency: Currency,
)

/** Applies the W21 safe-integer boundary at every API money-field boundary. */
internal object SafeMoneyMinorSerializer : KSerializer<Long> {
    override val descriptor = PrimitiveSerialDescriptor("MoneyMinor", PrimitiveKind.LONG)

    override fun deserialize(decoder: Decoder): Long {
        val value = decoder.decodeLong()
        if (!isMoneyMinor(value)) {
            throw SerializationException("Money must be a safe integer in minor units")
        }
        return value
    }

    override fun serialize(encoder: Encoder, value: Long) {
        requireMoneyMinor(value)
        encoder.encodeLong(value)
    }
}

fun isMoneyMinor(value: Long): Boolean = value in -SAFE_MONEY_MINOR..SAFE_MONEY_MINOR

private fun requireMoneyMinor(value: Long) {
    require(isMoneyMinor(value)) { "Money must be a safe integer in minor units" }
}

fun toWireMoney(amountMinor: Long, currency: Currency): WireMoney {
    requireMoneyMinor(amountMinor)
    return WireMoney(amountMinor, currency)
}

fun toWireMoney(money: Money): WireMoney = toWireMoney(money.amountMinor, money.currency)

fun fromWireMoney(money: WireMoney): Money = Money(money.amountMinor, money.currency)

/** Matches the reviewed W21 scales; BTC is retained for legacy display compatibility. */
fun currencyScale(currency: String): Int = when (currency.uppercase(Locale.ROOT)) {
    "USDT" -> 6
    "BTC", "ETH" -> 8
    "JPY", "KRW", "VND" -> 0
    else -> 2
}

/** Formats integer minor units using string arithmetic, never major-unit floating point. */
fun formatMoneyMinor(
    amountMinor: Long,
    currency: String,
    locale: Locale = Locale.SIMPLIFIED_CHINESE,
): String {
    requireMoneyMinor(amountMinor)
    val code = currency.uppercase(Locale.ROOT)
    val decimals = currencyScale(code)
    val negative = amountMinor < 0
    val digits = amountMinor.let { if (it < 0) -it else it }.toString().padStart(decimals + 1, '0')
    val major = if (decimals == 0) digits else digits.dropLast(decimals)
    val fraction = if (decimals == 0) "" else "." + digits.takeLast(decimals)
    val grouped = groupInteger(major, locale) + fraction
    val sign = if (negative) "-" else ""

    return when (code) {
        "CNY", "JPY" -> "$sign¥$grouped"
        "USD" -> "$sign\$$grouped"
        "KRW" -> "$sign₩$grouped"
        "VND" -> "$sign₫$grouped"
        "USDT", "BTC", "ETH" -> "$sign$grouped $code"
        else -> "$sign$grouped $code"
    }
}

private fun groupInteger(value: String, locale: Locale): String {
    val separator = when (locale.country.uppercase(Locale.ROOT)) {
        "DE", "FR", "IT", "ES" -> "."
        else -> ","
    }
    val firstGroup = value.length % 3
    return buildString {
        value.forEachIndexed { index, char ->
            if (index > 0 && (index - firstGroup) % 3 == 0) append(separator)
            append(char)
        }
    }
}
