export const responsible = {
  // Error copy (neutral, non-inducing; matches gateway RG_* codes)
  'responsible.error.selfExcluded': 'Your account is self-excluded, so this action is unavailable for now.',
  'responsible.error.coolingOff': 'Your account is in a cooling-off period, so this action is unavailable for now.',
  'responsible.error.limitExceeded': 'You have reached a limit you set, so this action cannot be completed.',
  'responsible.error.sessionLimit': 'You have reached the single-session time limit, so this action cannot be completed.',
  'responsible.error.dailyDurationLimit': 'You have reached today\'s online time limit, so this action cannot be completed.',
  'responsible.error.restrictionActive': 'An active restriction or pending change already exists, so it cannot be set again.',
  'responsible.error.invalidRequest': 'The request is invalid. Please check and try again.',
  'responsible.error.generic': 'The action failed. Please try again later.',

  // Page & currency
  'responsible.intro': 'Manage your limits, cooling-off and self-exclusion here, and review usage and statistics. All settings are enforced by the server.',
  'responsible.currency': 'Currency',

  // Status card
  'responsible.status.title': 'Current status',
  'responsible.status.none': 'No active restriction',
  'responsible.status.cooling': 'Cooling-off active',
  'responsible.status.selfExcluded': 'Self-exclusion active',
  'responsible.status.until': 'until {time}',
  'responsible.status.permanent': 'permanent',
  'responsible.status.marketingBlocked': 'You will not receive marketing while self-excluded.',

  // Usage
  'responsible.usage.title': 'Today\'s usage (UTC)',
  'responsible.usage.deposits': 'Deposits',
  'responsible.usage.wagers': 'Wagers',
  'responsible.usage.net': 'Net result',
  'responsible.usage.loss': 'Loss',
  'responsible.usage.session': 'This session',
  'responsible.usage.daily': 'Today online',

  // Limits
  'responsible.limit.title': 'Limits',
  'responsible.limit.kind': 'Limit type',
  'responsible.limit.period': 'Period',
  'responsible.limit.save': 'Save limit',
  'responsible.limit.remove': 'Remove limit',
  'responsible.limit.current': 'Current',
  'responsible.limit.remaining': 'Remaining',
  'responsible.limit.over': 'Over limit',
  'responsible.limit.pending': 'Pending',
  'responsible.limit.cancel': 'Cancel',
  'responsible.limit.unset': 'Not set',
  'responsible.limit.empty': 'No limits set yet.',
  'responsible.limit.effective': 'Effective',
  'responsible.limit.pendingHint': 'takes effect at {time}',
  'responsible.limit.minutes': 'minutes',
  'responsible.limit.valueLabel': '{kind} limit ({period})',
  'responsible.limit.sessionValue': 'Session time limit',
  'responsible.limit.dailyValue': 'Daily time limit',
  'responsible.limit.invalidValue': 'Please enter a valid value.',
  'responsible.kind.1': 'Deposit',
  'responsible.kind.2': 'Loss',
  'responsible.kind.3': 'Wager',
  'responsible.kind.4': 'Session time',
  'responsible.kind.5': 'Daily time',
  'responsible.period.1': 'Daily',
  'responsible.period.2': 'Weekly',
  'responsible.period.3': 'Monthly',
  'responsible.period.4': 'Per session',

  // Cooling-off
  'responsible.cooling.title': 'Cooling-off',
  'responsible.cooling.description': 'While active you cannot deposit, bet or claim promotions for the chosen period; it expires automatically.',
  'responsible.cooling.24h': '24 hours',
  'responsible.cooling.7d': '7 days',
  'responsible.cooling.30d': '30 days',
  'responsible.cooling.confirmTitle': 'Confirm cooling-off',
  'responsible.cooling.confirmText': 'For {duration} you will not be able to deposit, bet or claim promotions.',
  'responsible.cooling.confirm': 'Start cooling-off',
  'responsible.cooling.done': 'Cooling-off started.',

  // Self-exclusion
  'responsible.exclusion.title': 'Self-exclusion',
  'responsible.exclusion.description': 'While self-excluded you cannot deposit, bet or claim promotions. Once active it cannot be undone.',
  'responsible.exclusion.6m': '6 months',
  'responsible.exclusion.1y': '1 year',
  'responsible.exclusion.permanent': 'Permanent',
  'responsible.exclusion.confirmTitle': 'Confirm self-exclusion',
  'responsible.exclusion.confirmText': 'This cannot be undone. Type SELF-EXCLUSION to confirm.',
  'responsible.exclusion.confirmLabel': 'Type SELF-EXCLUSION',
  'responsible.exclusion.confirm': 'Confirm exclusion',
  'responsible.exclusion.done': 'Self-exclusion is active.',

  // Stats
  'responsible.stats.title': 'Statistics (UTC)',
  'responsible.stats.day': 'Today',
  'responsible.stats.week': 'This week',
  'responsible.stats.month': 'This month',

  // Help resources
  'responsible.help.title': 'Help resources',
  'responsible.help.description': 'If gambling is affecting your life, you can contact these organisations for support.',

  // Reminder banner
  'responsible.reminder.title': 'Reminder',
  'responsible.reminder.online_time': 'You have been online for a while. Consider taking a break.',
  'responsible.reminder.loss': 'Today\'s loss has reached the reminder threshold. Please play responsibly.',
  'responsible.reminder.ack': 'Got it',
  'responsible.reminder.view': 'View',
}