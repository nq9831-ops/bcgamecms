export const responsible = {
  // 错误码文案（中性、非诱导；与网关 RG_* 对应）
  'responsible.error.selfExcluded': '您的账户处于自我排除期，暂时无法进行此操作。',
  'responsible.error.coolingOff': '您的账户处于冷静期，暂时无法进行此操作。',
  'responsible.error.limitExceeded': '已达到您设置的限额，本次操作无法完成。',
  'responsible.error.sessionLimit': '已达到单次在线时长上限，本次操作无法完成。',
  'responsible.error.dailyDurationLimit': '已达到今日在线时长上限，本次操作无法完成。',
  'responsible.error.restrictionActive': '当前存在生效中的限制或待生效变更，无法重复设置。',
  'responsible.error.invalidRequest': '请求参数有误，请检查后重试。',
  'responsible.error.generic': '操作失败，请稍后重试。',

  // 页面与币种
  'responsible.intro': '在这里管理您的限额、冷静期与自我排除，了解用量与统计。所有设置以服务端为准。',
  'responsible.currency': '币种',

  // 状态卡
  'responsible.status.title': '当前状态',
  'responsible.status.none': '当前无生效限制',
  'responsible.status.cooling': '冷静期生效中',
  'responsible.status.selfExcluded': '自我排除生效中',
  'responsible.status.until': '至 {time}',
  'responsible.status.permanent': '永久',
  'responsible.status.marketingBlocked': '自我排除期间不会收到营销信息。',

  // 用量
  'responsible.usage.title': '今日用量（UTC 结算）',
  'responsible.usage.deposits': '存款',
  'responsible.usage.wagers': '投注',
  'responsible.usage.net': '净输赢',
  'responsible.usage.loss': '亏损',
  'responsible.usage.session': '本次在线',
  'responsible.usage.daily': '今日在线',

  // 限额
  'responsible.limit.title': '限额',
  'responsible.limit.kind': '限额类型',
  'responsible.limit.period': '周期',
  'responsible.limit.save': '保存限额',
  'responsible.limit.remove': '移除限额',
  'responsible.limit.current': '当前',
  'responsible.limit.remaining': '剩余',
  'responsible.limit.over': '已超限',
  'responsible.limit.pending': '待生效',
  'responsible.limit.cancel': '撤销',
  'responsible.limit.unset': '未设置',
  'responsible.limit.empty': '尚未设置限额。',
  'responsible.limit.effective': '已生效',
  'responsible.limit.pendingHint': '将于 {time} 生效',
  'responsible.limit.minutes': '分钟',
  'responsible.limit.valueLabel': '{kind}{period}限额',
  'responsible.limit.sessionValue': '单次时长限额',
  'responsible.limit.dailyValue': '每日时长限额',
  'responsible.limit.invalidValue': '请输入有效的数值。',
  'responsible.kind.1': '存款',
  'responsible.kind.2': '亏损',
  'responsible.kind.3': '投注',
  'responsible.kind.4': '单次时长',
  'responsible.kind.5': '每日时长',
  'responsible.period.1': '日',
  'responsible.period.2': '周',
  'responsible.period.3': '月',
  'responsible.period.4': '单次',

  // 冷静期
  'responsible.cooling.title': '冷静期',
  'responsible.cooling.description': '开启后在所选时长内无法充值、下注或领取活动，到期自动恢复。',
  'responsible.cooling.24h': '24 小时',
  'responsible.cooling.7d': '7 天',
  'responsible.cooling.30d': '30 天',
  'responsible.cooling.confirmTitle': '确认开启冷静期',
  'responsible.cooling.confirmText': '开启后 {duration} 内无法充值、下注或领取活动。',
  'responsible.cooling.confirm': '确认开启',
  'responsible.cooling.done': '冷静期已开启。',

  // 自我排除
  'responsible.exclusion.title': '自我排除',
  'responsible.exclusion.description': '自我排除期间无法充值、下注或领取活动，生效后不可撤销。',
  'responsible.exclusion.6m': '6 个月',
  'responsible.exclusion.1y': '1 年',
  'responsible.exclusion.permanent': '永久',
  'responsible.exclusion.confirmTitle': '确认自我排除',
  'responsible.exclusion.confirmText': '此操作不可撤销。请输入 SELF-EXCLUSION 以确认。',
  'responsible.exclusion.confirmLabel': '输入 SELF-EXCLUSION',
  'responsible.exclusion.confirm': '确认排除',
  'responsible.exclusion.done': '自我排除已生效。',

  // 统计
  'responsible.stats.title': '统计（UTC 结算）',
  'responsible.stats.day': '今日',
  'responsible.stats.week': '本周',
  'responsible.stats.month': '本月',

  // 求助资源
  'responsible.help.title': '求助资源',
  'responsible.help.description': '如果您觉得博彩影响了生活，可以联系以下机构获得帮助。',

  // 提醒横幅
  'responsible.reminder.title': '提醒',
  'responsible.reminder.online_time': '您已在线较长时间，建议休息一下。',
  'responsible.reminder.loss': '今日亏损已达到提醒阈值，请理性对待。',
  'responsible.reminder.ack': '知道了',
  'responsible.reminder.view': '查看',
}