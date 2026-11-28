export type BetSide = 'banker' | 'player' | 'tie'

const sideLabel: Record<BetSide, string> = {
  banker: '庄',
  player: '闲',
  tie: '和',
}

const sideClass: Record<BetSide, string> = {
  banker: 'text-banker',
  player: 'text-player',
  tie: 'text-tie',
}

export function OddsButton({
  side,
  odds,
  selected = false,
  onClick,
}: {
  side: BetSide
  odds: string
  selected?: boolean
  onClick?: () => void
}) {
  return (
    <button
      type="button"
      aria-pressed={selected}
      onClick={onClick}
      className={`flex flex-col items-center gap-0.5 rounded-control border px-3 py-2 transition-colors ${
        selected ? 'border-selected bg-selected/10' : 'border-separator bg-surface'
      }`}
    >
      <span className={`text-[15px] font-semibold ${sideClass[side]}`}>
        {sideLabel[side]}
      </span>
      <span className="font-num text-[17px] font-medium text-ink">{odds}</span>
    </button>
  )
}
