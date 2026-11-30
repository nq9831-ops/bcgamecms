export type Page<T> = { items: T[]; next_cursor: string }
export type GameCatalogItem = {
  game_id: string
  name: string
  category: string
  status: string
  display_enabled: boolean
  accepting_bets: boolean
  rule_version: string
  asset_key: string
  sort_order: number
}
export type Query = Record<string, string | number | undefined>
export type Deposit = { id: string; tenant_id: string; user_id: string; amount_minor: number; credited_minor: number | null; currency: string; status: number; created_at: string }
export type Withdrawal = { id: string; tenant_id: string; user_id: string; amount_minor: number; fee_minor: number; currency: string; status: number; created_at: string }
export type Bet = { id: string; tenant_id: string; user_id: string; game_id: string; total_stake_minor: number; total_payout_minor: number | null; currency?: string; status: number; placed_at: string }
export type Diff = { id: number; tenant_id: string; order_id: string | null; user_id: string | null; type: number; status: number; diff_minor: number; currency: string | null; created_at: string }
export type DailyReport = { tenant_id: string; date: string; currency: string; deposit_amount_minor: number; deposit_count: number; withdrawal_amount_minor: number; withdrawal_count: number; stake_amount_minor: number; settled_stake_amount_minor: number; payout_amount_minor: number; bet_count: number; settled_bet_count: number; ggr_minor: number; net_deposit_minor: number; generated_at: string }
export type Metric = { code: string; name: string; category: string; definition: string; formula: string; source_tables: string[]; owner: string; version: number; status: number }
export type Kyc = { id: string; tenant_id: string; user_id: string; doc_type: string; level: number; status: number; cross_tenant_hit: boolean; created_at: string }
export type ReconEntry = { id: number; tenant_id: string; batch_id: string; platform_order_id: string | null; channel_order_id: string | null; platform_amount_minor: number | null; channel_amount_minor: number | null; currency: string; direction: string; match_result: string; deposit_diff_id?: number | null; created_at: string; closed_at: string | null; closed_by?: string | null; resolution?: string | null }
export type Payout = { id: number; withdrawal_id: string; channel: string; attempt_no: number; status: number; reference: string; error_code: string; created_at?: string; updated_at?: string }
export type TicketMessage = { id: number; ticket_id?: string; sender_type: number; sender_id?: string | null; body: string; is_internal?: boolean; created_at: string }
export type Ticket = { id: string; ticket_no: string; tenant_id: string; user_id: string; type: string; status: number; priority: number; subject: string; description: string; resolved_at: string | null; closed_at: string | null; created_at: string; updated_at: string; messages?: TicketMessage[]; next_message_cursor?: string }
export type RiskRule = { id: number; tenant_id: string; rule_type: string; scene: string; subject_type: string; threshold_minor: number | null; threshold_count: number | null; window_seconds: number | null; match_value: string | null; action: number; score: number; enabled: boolean; created_at?: string }
export type AdminUser = { id: number; username: string; status: number; roles?: Role[] }
export type Role = { id: number; tenant_id: string; code: string; name: string }
export type Permission = { code: string }
export type PayeeVerification = { id: string; tenant_id: string; payee_id: string; user_id: string; status: number; submitted_at: string; reviewed_at: string | null; reviewer_id: string | null; reject_code: string | null }

/* 负责任博彩（/v1/admin/rg/*）：字段与后端 responsible.Status 的 snake_case JSON 一致。 */
/** 限额种类：1 存款 / 2 亏损 / 3 投注（minor）；4 单次时长 / 5 每日时长（秒）。 */
export type RgLimitKind = 1 | 2 | 3 | 4 | 5
/** 限额周期：1 日 / 2 周 / 3 月 / 4 单次会话。 */
export type RgLimitPeriod = 1 | 2 | 3 | 4
/** 限制种类：1 冷静期 / 2 自我排除。 */
export type RgRestrictionKind = 1 | 2
/** 后台强制冷静期时长白名单（adminCoolingOffDurations）。 */
export type RgCoolingDuration = '24h' | '7d' | '30d'
/** 活跃限制：ends_at 为 null 表示永久自我排除。 */
export type RgRestriction = { id: string; kind: RgRestrictionKind; starts_at: string; ends_at: string | null; reason: string }
/** 生效限额：金额类为 minor 整数，时长类为秒。remaining 为剩余额度（value - used），
 * 超限为负、恰好用完为 0；null 表示未提供用量快照。 */
export type RgLimit = { kind: RgLimitKind; period: RgLimitPeriod; value: number; remaining: number | null }
/** 待生效限额变更（JSON 键为 pending）：value 为 null 表示移除限额。 */
export type RgPendingLimit = { id: string; kind: RgLimitKind; period: RgLimitPeriod; value: number | null; effective_at: string }
/** 当日用量（minor）与在线时长（秒）。 */
export type RgUsage = { deposits: number; wagers: number; net_minor: number; loss_minor: number; session_seconds: number; daily_seconds: number }
/** 未确认提醒：kind 为 online_time / loss。 */
export type RgReminder = { id: string; kind: string; created_at: string }
/** 求助资源：url 仅 https，phone 在无网页资源时使用。 */
export type RgHelpResource = { label: string; url?: string; phone?: string }
/** 操作员视角的玩家状态快照（responsible.Status）。 */
export type RgStatus = { currency: string; restrictions: RgRestriction[]; limits: RgLimit[]; pending: RgPendingLimit[]; usage: RgUsage; reminders: RgReminder[]; marketing_blocked: boolean; help: RgHelpResource[] }
