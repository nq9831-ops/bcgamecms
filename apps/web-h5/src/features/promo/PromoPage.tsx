import { useQuery } from '@tanstack/react-query'
import { useMemo, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Button } from '../../components/Button'
import { Empty } from '../../components/Empty'
import { Progress } from '../../components/Progress'
import { Segmented } from '../../components/Segmented'
import { Skeleton } from '../../components/Skeleton'
import { useToast } from '../../components/Toast'
import { useTelemetry } from '../../app/telemetry-context'
import { api } from '../../lib/api'
import type { PromoItem } from '../../lib/api'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'

// 活动中心（03 §5.7）：分类 Segmented + 活动卡片 + 领取按钮状态机。

type PromoActionState = 'claimed' | 'expired' | 'claim' | 'complete'

const ALL_CATEGORY = 'all'
const EMPTY_PROMOS: PromoItem[] = []

function pad2(value: number): string {
  return String(value).padStart(2, '0')
}

/** 截止日期：YYYY-MM-DD。 */
function formatDate(ms: number): string {
  const date = new Date(ms)
  return `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}`
}

/** tag 是数据里的稳定标识，展示时走 i18n；未知 tag 回退原文。 */
function tagLabel(tag: string): string {
  const key = `promo.tag.${tag}`
  const label = t(key)
  return label === key ? tag : label
}

function actionStateOf(item: PromoItem, claimed: boolean): PromoActionState {
  if (claimed) return 'claimed'
  if (item.endsAtMs < Date.now()) return 'expired'
  if (item.progress >= 100) return 'claim'
  return 'complete'
}

function actionLabel(state: PromoActionState, claiming: boolean): string {
  if (claiming && (state === 'claim' || state === 'complete')) return t('promo.claiming')
  switch (state) {
    case 'claimed':
      return t('promo.claimed')
    case 'expired':
      return t('promo.expired')
    case 'claim':
      return t('promo.claimNow')
    default:
      return t('promo.goComplete')
  }
}

export default function PromoPage() {
  const [category, setCategory] = useState(ALL_CATEGORY)
  const [claimingId, setClaimingId] = useState<string | null>(null)
  const toast = useToast()
  const queryClient = useQueryClient()
  const telemetry = useTelemetry()

  const promosQuery = useQuery({
    queryKey: ['promo', 'list'],
    queryFn: () => api.promo.listPromos(),
  })

  const items = promosQuery.data ?? EMPTY_PROMOS

  // 分类 = 全部 + 数据内 tag 去重（保持数据顺序）。
  const categories = useMemo(() => {
    const tags: string[] = []
    for (const item of items) {
      if (!tags.includes(item.tag)) tags.push(item.tag)
    }
    return tags
  }, [items])

  const visibleItems =
    category === ALL_CATEGORY ? items : items.filter((item) => item.tag === category)

  const categoryOptions = [
    { value: ALL_CATEGORY, label: t('promo.all') },
    ...categories.map((tag) => ({ value: tag, label: tagLabel(tag) })),
  ]

  const handleClaim = async (item: PromoItem) => {
    if (claimingId !== null) return
    setClaimingId(item.id)
    try {
      const result = await api.promo.claimPromo(item.id)
      if (result.ok) {
        // Best-effort analytics; no-op unless telemetry is explicitly enabled.
        telemetry.track('promo_claim', {
          campaign_id: item.tag,
          promo_id: item.id,
        })
        await queryClient.invalidateQueries({ queryKey: ['promo', 'list'] })
        toast.show({ message: t('promo.claimed'), type: 'success' })
      } else {
        // 失败保留按钮，明确原因（03 §5.7）。
        toast.show({ message: t(result.message ?? 'promo.error.unknown'), type: 'error' })
      }
    } catch {
      toast.show({ message: t('promo.error.unknown'), type: 'error' })
    } finally {
      setClaimingId(null)
    }
  }

  return (
    <section>
      <Segmented
        options={categoryOptions}
        value={category}
        onChange={setCategory}
        ariaLabel={t('promo.categoryLabel')}
      />

      {promosQuery.isPending ? (
        <div className="mt-4 space-y-3" aria-busy="true">
          <span className="sr-only">{t('common.loading')}</span>
          {[0, 1, 2].map((key) => (
            <div key={key} className="rounded-card bg-surface p-4">
              <Skeleton lines={3} />
            </div>
          ))}
        </div>
      ) : promosQuery.isError ? (
        <Empty
          variant="error"
          title={t('promo.error.load')}
          description={t('promo.error.loadDesc')}
          actionLabel={t('common.retry')}
          onAction={() => void promosQuery.refetch()}
        />
      ) : visibleItems.length === 0 ? (
        <Empty variant="default" title={t('promo.empty')} />
      ) : (
        <div className="mt-4 space-y-3">
          {visibleItems.map((item) => {
            const claimed = item.claimed
            const state = actionStateOf(item, claimed)
            const claiming = claimingId === item.id
            const disabled = state === 'claimed' || state === 'expired' || claiming
            return (
              <article
                key={item.id}
                data-testid={`promo-card-${item.id}`}
                className="rounded-card bg-surface p-4"
              >
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0 flex-1">
                    <span className="inline-flex h-6 items-center rounded-pill bg-accent/10 px-2 text-[12px] font-medium leading-none text-accent-text">
                      {tagLabel(item.tag)}
                    </span>
                    <h2 className="mt-1.5 text-[17px] font-semibold leading-[22px] text-ink">
                      {item.title}
                    </h2>
                    <p className="mt-1 text-[13px] leading-[18px] text-ink-2">
                      {item.description}
                    </p>
                  </div>
                  <div className="shrink-0 text-right">
                    <div className="text-[11px] leading-[15px] text-ink-3">
                      {t('promo.reward')}
                    </div>
                    <div className="font-num text-[17px] font-semibold leading-[22px] text-ink">
                      {formatMoney(item.rewardMinor, item.currency)}
                    </div>
                  </div>
                </div>

                <div className="mt-2 text-[13px] text-ink-3">
                  {t('promo.endsAt', { date: formatDate(item.endsAtMs) })}
                </div>

                <Progress className="mt-3" value={item.progress} label={t('promo.progress')} />

                <Button
                  className="mt-3 w-full"
                  variant={state === 'claim' ? 'primary' : 'secondary'}
                  disabled={disabled}
                  onClick={() => void handleClaim(item)}
                >
                  {actionLabel(state, claiming)}
                </Button>
              </article>
            )
          })}
        </div>
      )}
    </section>
  )
}
