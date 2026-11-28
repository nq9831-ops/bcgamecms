// Game / live table / bet slip namespace (03 §5.2–§5.4, §6).
export const game = {
  // Bet slip
  'bet.confirm': 'Place bet {amount}',
  'bet.confirmAction': 'Place bet',
  'bet.selectedCount': '{count} selected',
  'bet.total': 'Total',
  'bet.banker': 'Banker',
  'bet.player': 'Player',
  'bet.tie': 'Tie',
  'bet.bankerPair': 'Banker Pair',
  'bet.playerPair': 'Player Pair',
  'bet.odds': 'Odds',
  'bet.market': 'Market',
  'bet.stake': 'Stake',
  'bet.potentialWin': 'Potential win',
  'bet.remove': 'Remove',
  'bet.sheetTitle': 'Confirm bets',
  'bet.submitting': 'Submitting…',
  'bet.success': 'Bet placed',
  'bet.error.limit': 'Over the limit, max stake {max}',
  'bet.error.submit': 'Failed to place bet, please try again later',

  // Live table
  'table.limit': 'Live table · Limit ¥10–¥50,000',
  'table.limitLabel': 'Limit',
  'table.locked': 'Betting closed',
  'table.statusOpen': 'Betting open',
  'table.round': 'Round',
  'table.networkGood': 'Connection good',
  'table.video': 'Live dealer video',
  'table.roadmap': 'Roadmap',
  'table.roadmapEmpty': 'No results yet',
  'table.expand': 'Expand',
  'table.collapse': 'Collapse',
  'table.chip': 'Chips',
  'table.chipHint': 'Chips only apply to new selections',
  'table.customAmount': 'Custom amount',
  'table.customInvalid': 'Amount must be within the table limit',
  'countdown.label': 'Betting closes in',

  // Game details
  'game.provider': 'Provider',
  'game.category': 'Category',
  'game.status': 'Status',
  'game.statusOnline': 'Open',
  'game.maintenance': 'Under maintenance',
  'game.about': 'How to play',
  'game.howToPlay':
    'Banker and player each get two cards; totals are counted modulo 10 and the closer to 9 wins. Banker pays 1.95, player 2.05, tie 8.00; banker/player pair means the first two cards share the same rank and pays 11.00.',
  'game.oddsTitle': 'Odds',
  'game.oddsHint': 'Odds shown on the live table prevail; bets settle at the odds at confirmation.',
  'game.notFound': 'Game not found',
  'game.backToLobby': 'Back to lobby',
  'game.playNow': 'Play now',
  'game.maintenanceHint': 'This game is under maintenance and cannot be entered',
  'game.compliance': 'Compliance',
  'game.complianceAge': 'Only for adults aged 18 and over.',
  'game.complianceResponsible':
    'Please bet responsibly and set limits; use self-exclusion or contact support if you lose control.',
  'game.complianceRegion':
    'Online gambling is prohibited in some regions; please comply with your local laws.',

  // Error codes → copy (03 §6.3)
  'game.error.stakeOutOfRange': 'Stake is outside the table limit',
  'game.error.tableNotFound': 'Table not found',
  'game.error.tableLocked': 'Betting closed, please wait for the next round',
}
