import { useState } from 'react'
import type { RoadmapItem, RoadmapResult } from '../../lib/api/types'
import { t } from '../../lib/i18n'
import { ROADMAP_MAX_CELLS } from './constants'

const RESULT_DOT_CLASS: Record<RoadmapResult, string> = {
  banker: 'bg-banker',
  player: 'bg-player',
  tie: 'bg-tie',
}

function ChevronIcon({ expanded }: { expanded: boolean }) {
  return (
    <svg
      aria-hidden="true"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      className={`h-4 w-4 transition-transform duration-200 motion-reduce:transition-none ${
        expanded ? 'rotate-180' : ''
      }`}
    >
      <path d="m6 9 6 6 6-6" />
    </svg>
  )
}

/**
 * 路单（03 §5.3）：默认折叠，展开后横向滑动展示最近 ≤30 格开奖。
 * 彩点颜色之外附带读屏文案，避免单靠颜色传达结果。
 */
export function RoadmapStrip({ roadmap }: { roadmap: RoadmapItem[] }) {
  const [expanded, setExpanded] = useState(false)
  const cells = [...roadmap].slice(-ROADMAP_MAX_CELLS).reverse()

  return (
    <section className="mt-4 rounded-card bg-surface">
      <button
        type="button"
        aria-expanded={expanded}
        aria-controls="table-roadmap"
        onClick={() => setExpanded((value) => !value)}
        className="flex min-h-11 w-full items-center justify-between gap-2 px-4 py-2 focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent"
      >
        <span className="flex items-center gap-2">
          <span className="text-[15px] font-medium text-ink">{t('table.roadmap')}</span>
          <span className="font-num text-[12px] text-ink-3">{cells.length}</span>
        </span>
        <span className="flex items-center gap-1 text-[13px] text-ink-3">
          {expanded ? t('table.collapse') : t('table.expand')}
          <ChevronIcon expanded={expanded} />
        </span>
      </button>

      {expanded ? (
        cells.length === 0 ? (
          <p id="table-roadmap" className="px-4 pb-3 text-[13px] text-ink-3">
            {t('table.roadmapEmpty')}
          </p>
        ) : (
          <ol
            id="table-roadmap"
            className="flex gap-1.5 overflow-x-auto px-4 pb-3 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
          >
            {cells.map((cell) => (
              <li key={cell.roundId} className="shrink-0">
                <span
                  aria-hidden="true"
                  className={`block h-6 w-6 rounded-pill ${RESULT_DOT_CLASS[cell.result]}`}
                />
                <span className="sr-only">
                  {t(`bet.${cell.result}`)} · {cell.roundId}
                </span>
              </li>
            ))}
          </ol>
        )
      ) : null}
    </section>
  )
}
