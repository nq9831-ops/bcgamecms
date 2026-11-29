const asset = (id, category, kind, variant = '') => ({ id, category, kind, variant })

export const TABLE_TOP_ASSETS = [
  asset('dice-cup', 'props', 'cup'),
  asset('dice-ivory', 'props', 'dice', 'ivory'),
  asset('dice-onyx', 'props', 'dice', 'onyx'),
  asset('dice-jade', 'props', 'dice', 'jade'),
  asset('chip-coral', 'props', 'chip', '#ff453a'),
  asset('chip-blue', 'props', 'chip', '#0a84ff'),
  asset('chip-green', 'props', 'chip', '#30d158'),
  asset('chip-gold', 'props', 'chip', '#ffd60a'),
  asset('chip-ivory', 'props', 'chip', '#f5f7fa'),
  asset('chip-onyx', 'props', 'chip', '#1c1c1e'),
  asset('card-heart', 'props', 'card', 'heart'),
  asset('card-diamond', 'props', 'card', 'diamond'),
  asset('card-club', 'props', 'card', 'club'),
  asset('card-spade', 'props', 'card', 'spade'),
  asset('scoreboard', 'props', 'scoreboard'),
  asset('turn-indicator', 'props', 'turn-indicator'),
  asset('card-shoe', 'props', 'card-shoe'),
  asset('chip-tray', 'props', 'chip-tray'),
  asset('panel-compact', 'ui', 'panel', 'compact'),
  asset('panel-wide', 'ui', 'panel', 'wide'),
  asset('panel-tall', 'ui', 'panel', 'tall'),
  asset('panel-modal', 'ui', 'panel', 'modal'),
  asset('button-primary-default', 'ui', 'button', 'primary:default'),
  asset('button-primary-hover', 'ui', 'button', 'primary:hover'),
  asset('button-primary-pressed', 'ui', 'button', 'primary:pressed'),
  asset('button-primary-disabled', 'ui', 'button', 'primary:disabled'),
  asset('button-secondary-default', 'ui', 'button', 'secondary:default'),
  asset('button-secondary-hover', 'ui', 'button', 'secondary:hover'),
  asset('button-secondary-pressed', 'ui', 'button', 'secondary:pressed'),
  asset('button-secondary-disabled', 'ui', 'button', 'secondary:disabled'),
  asset('button-ghost-default', 'ui', 'button', 'ghost:default'),
  asset('button-ghost-hover', 'ui', 'button', 'ghost:hover'),
  asset('button-ghost-pressed', 'ui', 'button', 'ghost:pressed'),
  asset('button-ghost-disabled', 'ui', 'button', 'ghost:disabled'),
  asset('slot-card-small', 'ui', 'slot', 'small'),
  asset('slot-card-medium', 'ui', 'slot', 'medium'),
  asset('slot-card-large', 'ui', 'slot', 'large'),
  asset('slot-card-stack', 'ui', 'slot', 'stack'),
  asset('status-ready', 'ui', 'status', 'ready'),
  asset('status-locked', 'ui', 'status', 'locked'),
  asset('status-success', 'ui', 'status', 'success'),
  asset('status-warning', 'ui', 'status', 'warning'),
  asset('status-error', 'ui', 'status', 'error'),
  asset('status-offline', 'ui', 'status', 'offline'),
  asset('reward-coin', 'ui', 'reward', 'coin'),
  asset('reward-gem', 'ui', 'reward', 'gem'),
  asset('reward-star', 'ui', 'reward', 'star'),
  asset('reward-crown', 'ui', 'reward', 'crown'),
  asset('reward-gift', 'ui', 'reward', 'gift'),
  asset('reward-medal', 'ui', 'reward', 'medal'),
  asset('function-home', 'interface', 'function', 'home'),
  asset('function-records', 'interface', 'function', 'records'),
  asset('function-settings', 'interface', 'function', 'settings'),
  asset('function-help', 'interface', 'function', 'help'),
  asset('function-share', 'interface', 'function', 'share'),
  asset('function-refresh', 'interface', 'function', 'refresh'),
  asset('function-sound', 'interface', 'function', 'sound'),
  asset('function-fullscreen', 'interface', 'function', 'fullscreen'),
  asset('border-frame', 'interface', 'border', 'frame'),
  asset('border-corner', 'interface', 'border', 'corner'),
  asset('background-felt', 'interface', 'background', 'felt'),
  asset('background-wood', 'interface', 'background', 'wood'),
  asset('scene-table-base', 'interface', 'scene', 'table-base'),
  asset('scene-table-felt', 'interface', 'scene', 'table-felt'),
]

export function getTabletopBoardLayout() {
  const cells = []
  for (let row = 0; row < 6; row++) {
    for (let col = 0; col < 12; col++) {
      if (col >= 4 && col <= 7 && row >= 1 && row <= 3) continue
      cells.push({ col, row })
    }
  }
  return { heroIds: ['dice-cup', 'dice-ivory', 'dice-onyx', 'dice-jade'], cells }
}
