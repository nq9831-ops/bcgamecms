// 投注记录命名空间（03 §5.6）。
export const records = {
  'records.title': '投注记录',
  'records.count': '{count, plural, =0 {暂无记录} other {共 # 条记录}}',
  'records.empty': '暂无注单',
  'records.emptyDesc': '当前筛选条件下没有注单，去游戏大厅试试手气吧。',
  'records.emptyAction': '去游戏',
  'records.error': '注单加载失败',
  'records.errorDesc': '网络不稳定，请稍后重试。',

  // 顶层三 Tab（充值 / 提现 / 注单）
  'records.kind.deposit': '充值',
  'records.kind.withdraw': '提现',
  'records.kind.bet': '注单',

  // 订单列表（充值/提现 Tab）
  'records.order.error': '订单加载失败',
  'records.order.errorDesc': '充值或提现订单暂时无法加载，请稍后重试。',
  'records.order.empty': '暂无订单',
  'records.order.emptyDesc': '完成充值或提现后会在这里展示',
  'records.tx.goDeposit': '去充值',
  'records.tx.goWithdraw': '去提现',
  'records.order.status.pending': '处理中',
  'records.order.status.paid': '已支付',
  'records.order.status.reviewing': '审核中',
  'records.order.status.approved': '已批准',
  'records.order.status.paying': '支付中',
  'records.order.status.success': '成功',
  'records.order.status.failed': '失败',
  'records.order.status.refunded': '已退款',
  'records.order.status.rejected': '已拒绝',
  'records.order.status.cancelled': '已取消',

  // 游标分页
  'records.loaded': '已加载 {count} 条',
  'records.loadMore': '加载更多',
  'records.loadMore.loading': '正在加载…',
  'records.noMore': '没有更多了',

  // 状态 Tab（全部 / 未结算 / 已结算 / 已取消）
  'records.tab.all': '全部',
  'records.tab.pending': '未结算',
  'records.tab.settled': '已结算',
  'records.tab.void': '已取消',

  // 日期筛选 chips
  'records.range.label': '按日期筛选',
  'records.range.7d': '近 7 天',
  'records.range.30d': '近 30 天',
  'records.range.all': '全部',

  // 结果徽标（文字 + 颜色双编码）
  'records.result.won': '赢',
  'records.result.lost': '输',
  'records.result.pending': '待结算',
  'records.result.void': '已取消',

  // 行 / 详情字段
  'records.field.betId': '单号',
  'records.field.time': '时间',
  'records.field.game': '游戏',
  'records.field.table': '桌台',
  'records.field.round': '局号',
  'records.field.market': '市场',
  'records.field.odds': '赔率',
  'records.field.stake': '本金',
  'records.field.payout': '派彩',
  'records.field.profit': '盈亏',
  'records.field.status': '状态',
  'records.field.settlementRule': '结算规则版本',

  // 注单详情
  'records.detail.title': '注单详情',
  'records.detail.appeal': '我要申诉',
  'records.detail.appealToast': '申诉已提交，客服将尽快处理。',
}
