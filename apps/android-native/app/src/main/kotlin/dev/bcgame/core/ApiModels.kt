package dev.bcgame.core

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

@Serializable
data class ApiMeta(
    @SerialName("request_id") val requestId: String,
    @SerialName("server_time") val serverTime: String,
    @SerialName("next_cursor") val nextCursor: String? = null,
    @SerialName("has_more") val hasMore: Boolean? = null,
)

data class ApiResult<out T>(
    val data: T,
    val meta: ApiMeta,
    val serverTime: ServerTime,
)

@Serializable
data class LoginRequest(
    val username: String,
    val password: String,
    @SerialName("otp_code") val otpCode: String? = null,
)

@Serializable
data class RefreshRequest(@SerialName("refresh_token") val refreshToken: String)

@Serializable
data class SessionUser(val id: String, @SerialName("tenant_id") val tenantId: String)

@Serializable
data class TokenPair(
    @SerialName("access_token") val accessToken: String,
    @SerialName("refresh_token") val refreshToken: String,
    @SerialName("token_type") val tokenType: String,
    @SerialName("expires_in") val expiresIn: Long,
)

@Serializable
data class LoginData(
    @SerialName("access_token") val accessToken: String,
    @SerialName("refresh_token") val refreshToken: String,
    @SerialName("token_type") val tokenType: String,
    @SerialName("expires_in") val expiresIn: Long,
    val user: SessionUser,
)

@Serializable
data class Profile(
    val id: String,
    @SerialName("tenant_id") val tenantId: String,
    val username: String,
    val status: Int,
    @SerialName("kyc_level") val kycLevel: Int,
    @SerialName("vip_level") val vipLevel: Int,
    val locale: String,
    val currency: Currency,
    @SerialName("registered_at") val registeredAt: String,
    @SerialName("phone_masked") val phoneMasked: String,
    @SerialName("email_masked") val emailMasked: String,
    val vip: Int,
    @SerialName("vip_detail") val vipDetail: VipDetail,
    @SerialName("vip_monthly") val vipMonthly: VipMonthly,
    val agent: Agent,
)

@Serializable
data class VipDetail(val level: Int, val name: String, @SerialName("rebate_bp") val rebateBp: Int)

@Serializable
data class VipMonthly(
    val period: String,
    @SerialName("growth_minor") @Serializable(with = SafeMoneyMinorSerializer::class) val growthMinor: Long,
    @SerialName("rebate_minor") @Serializable(with = SafeMoneyMinorSerializer::class) val rebateMinor: Long,
    val currency: Currency,
    @SerialName("growth_available") val growthAvailable: Boolean,
)

@Serializable
data class Agent(val code: String)

@Serializable
data class Wallet(
    val currency: Currency,
    val scale: Int,
    @SerialName("available_minor") @Serializable(with = SafeMoneyMinorSerializer::class) val availableMinor: Long,
    @SerialName("frozen_minor") @Serializable(with = SafeMoneyMinorSerializer::class) val frozenMinor: Long,
    @SerialName("pending_minor") @Serializable(with = SafeMoneyMinorSerializer::class) val pendingMinor: Long,
    @SerialName("bonus_locked_minor") @Serializable(with = SafeMoneyMinorSerializer::class) val bonusLockedMinor: Long,
)

@Serializable
data class WalletsData(val wallets: List<Wallet>)

@Serializable
data class Banner(
    val id: String,
    val title: String,
    @SerialName("image_url") val imageUrl: String,
    val link: String,
    @SerialName("link_url") val linkUrl: String,
    val sort: Int,
    @SerialName("start_at") val startAt: String,
    @SerialName("end_at") val endAt: String,
)

@Serializable
data class Category(val id: String, val name: String, val sort: Int)

@Serializable
data class Game(
    val id: String,
    @SerialName("game_id") val gameId: String,
    val name: String,
    val description: String,
    @SerialName("cover_url") val coverUrl: String,
    @SerialName("icon_url") val iconUrl: String,
    @SerialName("hero_url") val heroUrl: String,
    val provider: String,
    val category: String,
    @SerialName("category_id") val categoryId: String,
    val status: String,
    @SerialName("status_code") val statusCode: Int,
    @SerialName("display_enabled") val displayEnabled: Boolean,
    @SerialName("accepting_bets") val acceptingBets: Boolean,
    @SerialName("rule_version") val ruleVersion: String,
    @SerialName("asset_key") val assetKey: String,
    @SerialName("is_hot") val isHot: Boolean,
    @SerialName("is_new") val isNew: Boolean,
    val popularity: Int,
    @SerialName("sort_order") val sortOrder: Int,
)

@Serializable
data class Bet(
    val id: String,
    @SerialName("table_id") val tableId: String,
    @SerialName("table_name") val tableName: String,
    @SerialName("game_name") val gameName: String,
    @SerialName("round_id") val roundId: String,
    val market: String,
    val odds: String,
    val stake: WireMoney,
    val payout: WireMoney,
    val status: String,
    @SerialName("created_at") val createdAt: String,
    @SerialName("settled_at") val settledAt: String? = null,
    @SerialName("status_code") val statusCode: Int,
    @SerialName("status_text") val statusText: String,
    val settled: Boolean,
    @SerialName("total_stake") val totalStake: WireMoney,
    @SerialName("game_id") val gameId: String,
    @SerialName("placed_at") val placedAt: String,
    @SerialName("total_payout") val totalPayout: WireMoney? = null,
    @SerialName("net_win_minor") @Serializable(with = SafeMoneyMinorSerializer::class) val netWinMinor: Long? = null,
)
