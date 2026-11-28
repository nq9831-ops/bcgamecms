// Bet records namespace (03 §5.6).
export const records = {
  'records.title': 'Bet Records',
  'records.count': '{count, plural, =0 {No records} other {# records}}',
  'records.empty': 'No bets yet',
  'records.emptyDesc': 'No bets under the current filters. Head to the lobby and try your luck.',
  'records.emptyAction': 'Go to games',
  'records.error': 'Failed to load bets',
  'records.errorDesc': 'Network is unstable. Please try again later.',

  // Top-level tabs (Deposits / Withdrawals / Bets)
  'records.kind.deposit': 'Deposits',
  'records.kind.withdraw': 'Withdrawals',
  'records.kind.bet': 'Bets',

  // Order lists (deposit/withdraw tabs)
  'records.order.error': 'Failed to load orders',
  'records.order.errorDesc': 'Deposit and withdrawal orders are temporarily unavailable. Please try again later.',
  'records.order.empty': 'No orders yet',
  'records.order.emptyDesc': 'Your deposits and withdrawals will show up here',
  'records.tx.goDeposit': 'Deposit now',
  'records.tx.goWithdraw': 'Withdraw now',
  'records.order.status.pending': 'Pending',
  'records.order.status.paid': 'Paid',
  'records.order.status.reviewing': 'Reviewing',
  'records.order.status.approved': 'Approved',
  'records.order.status.paying': 'Sending',
  'records.order.status.success': 'Completed',
  'records.order.status.failed': 'Failed',
  'records.order.status.refunded': 'Refunded',
  'records.order.status.rejected': 'Rejected',
  'records.order.status.cancelled': 'Cancelled',

  // Cursor pagination
  'records.loaded': '{count} loaded',
  'records.loadMore': 'Load more',
  'records.loadMore.loading': 'Loading…',
  'records.noMore': 'No more records',

  // Status tabs (All / Unsettled / Settled / Cancelled)
  'records.tab.all': 'All',
  'records.tab.pending': 'Unsettled',
  'records.tab.settled': 'Settled',
  'records.tab.void': 'Cancelled',

  // Date filter chips
  'records.range.label': 'Filter by date',
  'records.range.7d': 'Last 7 days',
  'records.range.30d': 'Last 30 days',
  'records.range.all': 'All time',

  // Result badge (text + color, never color alone)
  'records.result.won': 'Won',
  'records.result.lost': 'Lost',
  'records.result.pending': 'Pending',
  'records.result.void': 'Cancelled',

  // Row / detail fields
  'records.field.betId': 'Bet ID',
  'records.field.time': 'Time',
  'records.field.game': 'Game',
  'records.field.table': 'Table',
  'records.field.round': 'Round',
  'records.field.market': 'Market',
  'records.field.odds': 'Odds',
  'records.field.stake': 'Stake',
  'records.field.payout': 'Payout',
  'records.field.profit': 'P/L',
  'records.field.status': 'Status',
  'records.field.settlementRule': 'Settlement rule version',

  // Bet detail sheet
  'records.detail.title': 'Bet Details',
  'records.detail.appeal': 'Appeal',
  'records.detail.appealToast': 'Appeal submitted. Support will follow up shortly.',
}
