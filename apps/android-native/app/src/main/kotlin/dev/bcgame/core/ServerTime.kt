package dev.bcgame.core

import java.time.LocalDate
import java.time.ZoneOffset
import kotlin.math.roundToLong

private val RFC3339_PATTERN = Regex(
    "^(\\d{4})-(\\d{2})-(\\d{2})T(\\d{2}):(\\d{2}):(\\d{2})" +
        "(?:\\.(\\d{1,9}))?(Z|([+-])(\\d{2}):(\\d{2}))$",
)

data class ServerTime(
    val serverTimeMs: Long,
    val receivedAtLocalMs: Long,
    val receivedAtMonotonicMs: Double,
    val offsetMs: Long,
)

fun calibrateServerTime(
    serverTimeMs: Long,
    localNowMs: Long,
    monotonicNowMs: Double,
): ServerTime {
    require(isMoneyMinor(serverTimeMs)) { "Server time must be a safe integer timestamp in milliseconds" }
    require(isMoneyMinor(localNowMs)) { "Local time must be a safe integer timestamp in milliseconds" }
    require(monotonicNowMs.isFinite()) { "Monotonic time must be a finite number of milliseconds" }
    return ServerTime(
        serverTimeMs = serverTimeMs,
        receivedAtLocalMs = localNowMs,
        receivedAtMonotonicMs = monotonicNowMs,
        offsetMs = serverTimeMs - localNowMs,
    )
}

fun parseServerTime(value: String, localNowMs: Long, monotonicNowMs: Double): ServerTime {
    val match = RFC3339_PATTERN.matchEntire(value)
        ?: throw IllegalArgumentException("Server time must be a valid RFC3339 timestamp")
    val parts = match.groupValues
    val year = parts[1].toInt()
    val month = parts[2].toInt()
    val day = parts[3].toInt()
    val hour = parts[4].toInt()
    val minute = parts[5].toInt()
    val second = parts[6].toInt()
    val fractionMs = parts[7].take(3).padEnd(3, '0').ifEmpty { "000" }.toInt()

    require(hour <= 23 && minute <= 59 && second <= 59) {
        "Server time must be a valid RFC3339 timestamp"
    }
    val offsetMinutes = if (parts[8] == "Z") {
        0
    } else {
        val offsetHour = parts[10].toInt()
        val offsetMinute = parts[11].toInt()
        require(offsetHour <= 23 && offsetMinute <= 59) {
            "Server time must be a valid RFC3339 timestamp"
        }
        (if (parts[9] == "-") -1 else 1) * (offsetHour * 60 + offsetMinute)
    }

    val serverTimeMs = try {
        val utc = LocalDate.of(year, month, day).atTime(hour, minute, second)
            .toInstant(ZoneOffset.UTC).toEpochMilli()
        Math.addExact(utc, Math.multiplyExact(-offsetMinutes.toLong(), 60_000L)) + fractionMs
    } catch (_: RuntimeException) {
        throw IllegalArgumentException("Server time must be a valid RFC3339 timestamp")
    }
    return calibrateServerTime(serverTimeMs, localNowMs, monotonicNowMs)
}

private fun Double.roundToLongSafely(): Long? {
    if (!isFinite() || this >= Long.MAX_VALUE.toDouble() || this <= Long.MIN_VALUE.toDouble()) {
        return null
    }
    return roundToLong()
}

/** Projects the calibrated clock using monotonic elapsed time only. */
fun serverNow(calibration: ServerTime, monotonicNowMs: Double): Long {
    require(monotonicNowMs.isFinite()) { "Monotonic time must be a finite number of milliseconds" }
    val elapsedMs = (monotonicNowMs - calibration.receivedAtMonotonicMs).roundToLongSafely()
        ?: throw IllegalArgumentException("Projected server time must be a safe integer timestamp in milliseconds")
    val projectedMs = try {
        Math.addExact(calibration.serverTimeMs, elapsedMs)
    } catch (_: ArithmeticException) {
        throw IllegalArgumentException("Projected server time must be a safe integer timestamp in milliseconds")
    }
    require(isMoneyMinor(projectedMs)) {
        "Projected server time must be a safe integer timestamp in milliseconds"
    }
    return projectedMs
}
