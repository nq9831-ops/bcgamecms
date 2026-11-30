import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useLocaleStore } from '../../app/stores/locale'
import { Button } from '../../components/Button'
import { Empty } from '../../components/Empty'
import { ListGroup, ListRow } from '../../components/ListGroup'
import { Segmented } from '../../components/Segmented'
import { Skeleton } from '../../components/Skeleton'
import { useToast } from '../../components/Toast'
import { api } from '../../lib/api'
import type { AgentReportItem, Downline } from '../../lib/api'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'
import { copyText } from './clipboard'

const REPORT_OPTIONS = [
  { value: 'daily', labelKey: 'agent.report.daily' },
  { value: 'weekly', labelKey: 'agent.report.weekly' },
  { value: 'monthly', labelKey: 'agent.report.monthly' },
] as const

type ReportRange = (typeof REPORT_OPTIONS)[number]['value']

// mock 只有 7 天日报数据，三种粒度先复用同一批行（第二波接真实接口）。
const REPORT_DAYS = 7

function formatDate(ms: number, locale: string): string {
  return new Intl.DateTimeFormat(locale, {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).format(ms)
}

// 二维码占位：纯 SVG 点阵，无外部图片依赖。
function QrPlaceholder() {
  return (
    <div
      aria-hidden="true"
      className="flex h-28 w-28 items-center justify-center rounded-control border border-separator bg-surface"
    >
      <svg viewBox="0 0 29 29" className="h-20 w-20 text-ink" fill="currentColor">
        <rect x="1" y="1" width="7" height="7" fill="none" stroke="currentColor" strokeWidth="1.5" />
        <rect x="3" y="3" width="3" height="3" />
        <rect x="21" y="1" width="7" height="7" fill="none" stroke="currentColor" strokeWidth="1.5" />
        <rect x="23" y="3" width="3" height="3" />
        <rect x="1" y="21" width="7" height="7" fill="none" stroke="currentColor" strokeWidth="1.5" />
        <rect x="3" y="23" width="3" height="3" />
        <rect x="11" y="3" width="2" height="2" />
        <rect x="15" y="5" width="2" height="2" />
        <rect x="12" y="8" width="2" height="2" />
        <rect x="17" y="11" width="2" height="2" />
        <rect x="11" y="14" width="2" height="2" />
        <rect x="14" y="17" width="2" height="2" />
        <rect x="18" y="14" width="2" height="2" />
        <rect x="21" y="19" width="2" height="2" />
        <rect x="24" y="23" width="2" height="2" />
        <rect x="11" y="23" width="2" height="2" />
        <rect x="15" y="25" width="2" height="2" />
      </svg>
    </div>
  )
}

function MaterialRow({
  label,
  text,
  copyLabel,
  onCopy,
}: {
  label: string
  text: string
  copyLabel: string
  onCopy: () => void
}) {
  return (
    <div className="flex min-h-11 items-center gap-3 px-4 py-2.5">
      <div className="min-w-0 flex-1">
        <p className="text-[15px] text-ink">{label}</p>
        <p className="truncate text-[13px] text-ink-3">{text}</p>
      </div>
      <Button variant="secondary" aria-label={copyLabel} onClick={onCopy}>
        {t('agent.copy')}
      </Button>
    </div>
  )
}

function ReportTable({ rows }: { rows: AgentReportItem[] | undefined }) {
  return (
    <div className="overflow-x-auto rounded-card bg-surface">
      <table className="w-full min-w-[360px] text-[13px]">
        <thead>
          <tr className="text-ink-3">
            <th scope="col" className="px-3 py-2 text-left font-normal">
              {t('agent.report.date')}
            </th>
            <th scope="col" className="px-3 py-2 text-right font-normal">
              {t('agent.report.bets')}
            </th>
            <th scope="col" className="px-3 py-2 text-right font-normal">
              {t('agent.report.betAmount')}
            </th>
            <th scope="col" className="px-3 py-2 text-right font-normal">
              {t('agent.report.commission')}
            </th>
          </tr>
        </thead>
        <tbody>
          {rows?.map((item) => (
            <tr key={item.date} className="border-t-[0.5px] border-separator">
              <td className="whitespace-nowrap px-3 py-2.5 font-num text-ink">{item.date}</td>
              <td className="px-3 py-2.5 text-right font-num text-ink-2">{item.betCount}</td>
              <td className="whitespace-nowrap px-3 py-2.5 text-right font-num text-ink-2">
                {formatMoney(item.betMinor, item.currency)}
              </td>
              <td className="whitespace-nowrap px-3 py-2.5 text-right font-num text-ink">
                {formatMoney(item.commissionMinor, item.currency)}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {rows === undefined ? (
        <div className="p-4">
          <Skeleton variant="text" lines={3} />
        </div>
      ) : null}
    </div>
  )
}

function DownlineRow({ item, locale }: { item: Downline; locale: string }) {
  return (
    <ListRow
      title={item.nickname}
      subtitle={`${t('agent.downline.joined')} ${formatDate(item.joinedAtMs, locale)} · ${t('agent.downline.monthBet')} ${formatMoney(item.monthBetMinor, item.currency)}`}
      value={formatMoney(item.monthCommissionMinor, item.currency)}
    />
  )
}

export default function AgentPage() {
  const navigate = useNavigate()
  const { show } = useToast()
  const locale = useLocaleStore((state) => state.locale)
  const [range, setRange] = useState<ReportRange>('daily')

  const summaryQuery = useQuery({
    queryKey: ['agent', 'summary'],
    queryFn: api.agent.getSummary,
  })
  const downlinesQuery = useQuery({
    queryKey: ['agent', 'downlines'],
    queryFn: api.agent.listDownlines,
  })
  const reportQuery = useQuery({
    queryKey: ['agent', 'report', range],
    queryFn: () => api.agent.listReport({ days: REPORT_DAYS }),
  })

  const summary = summaryQuery.data
  const downlines = downlinesQuery.data
  const report = reportQuery.data

  const inviteLink = summary ? `${window.location.origin}/?ref=${summary.code}` : ''
  const bannerText = summary ? t('agent.material.bannerText', { code: summary.code }) : ''

  const handleCopy = async (text: string) => {
    const ok = await copyText(text)
    show({
      message: t(ok ? 'agent.copied' : 'agent.copyFailed'),
      type: ok ? 'success' : 'error',
    })
  }

  const handleRangeChange = (value: string) => {
    const next = REPORT_OPTIONS.find((option) => option.value === value)
    if (next) setRange(next.value)
  }

  return (
    <section>
      <h1 className="sr-only">{t('agent.title')}</h1>

      {/* 概览：邀请码 / 推广链接 / 二维码 */}
      <div className="rounded-card bg-surface p-4">
        {summary ? (
          <>
            <div className="flex items-start justify-between gap-3">
              <div className="min-w-0">
                <p className="text-[13px] text-ink-3">{t('agent.code')}</p>
                <p className="font-num text-[20px] font-semibold leading-7 text-ink">{summary.code}</p>
              </div>
              <div className="flex shrink-0 items-center gap-2">
                <span
                  aria-label={`${t('agent.level')} L${summary.level}`}
                  className="rounded-pill bg-accent/10 px-2 py-0.5 text-[11px] font-semibold text-accent-text"
                >
                  L{summary.level}
                </span>
                <Button
                  variant="secondary"
                  aria-label={t('agent.copyCode')}
                  onClick={() => {
                    void handleCopy(summary.code)
                  }}
                >
                  {t('agent.copy')}
                </Button>
              </div>
            </div>

            <div className="mt-3 flex items-center gap-3 border-t-[0.5px] border-separator pt-3">
              <div className="min-w-0 flex-1">
                <p className="text-[13px] text-ink-3">{t('agent.inviteLink')}</p>
                <p className="truncate font-num text-[13px] text-ink-2">{inviteLink}</p>
              </div>
              <Button
                variant="secondary"
                aria-label={t('agent.copyLink')}
                onClick={() => {
                  void handleCopy(inviteLink)
                }}
              >
                {t('agent.copy')}
              </Button>
            </div>

            <div className="mt-4 flex flex-col items-center gap-2 rounded-control bg-surface-2 px-3 py-4">
              <QrPlaceholder />
              <p className="text-[13px] font-medium text-ink">{t('agent.qr')}</p>
              <p className="text-center text-[13px] leading-[18px] text-ink-2">{t('agent.qrHint')}</p>
            </div>
          </>
        ) : (
          <Skeleton variant="row" />
        )}
      </div>

      {/* 统计三格 */}
      <div className="mt-4 grid grid-cols-3 gap-2">
        <div className="rounded-card bg-surface px-3 py-3 text-center">
          <p className="font-num text-[17px] font-semibold text-ink">{summary?.downlineCount ?? '—'}</p>
          <p className="mt-1 text-[12px] text-ink-3">{t('agent.stats.downlines')}</p>
        </div>
        <div className="rounded-card bg-surface px-3 py-3 text-center">
          <p className="truncate font-num text-[15px] font-semibold text-ink">
            {summary ? formatMoney(summary.monthBetMinor, summary.currency) : '—'}
          </p>
          <p className="mt-1 text-[12px] text-ink-3">{t('agent.stats.monthBet')}</p>
        </div>
        <div className="rounded-card bg-surface px-3 py-3 text-center">
          <p className="truncate font-num text-[15px] font-semibold text-ink">
            {summary ? formatMoney(summary.monthCommissionMinor, summary.currency) : '—'}
          </p>
          <p className="mt-1 text-[12px] text-ink-3">{t('agent.stats.monthCommission')}</p>
        </div>
      </div>

      {/* 佣金提现 */}
      <div className="mt-4 flex items-center justify-between gap-3 rounded-card bg-surface px-4 py-3">
        <div className="min-w-0">
          <p className="text-[13px] text-ink-3">{t('agent.availableCommission')}</p>
          <p className="truncate font-num text-[20px] font-semibold text-ink">
            {summary ? formatMoney(summary.commissionMinor, summary.currency) : '—'}
          </p>
        </div>
        <Button onClick={() => navigate('/wallet/withdraw')}>{t('agent.withdrawCommission')}</Button>
      </div>

      {/* 业绩报表 */}
      <div className="mt-6">
        <div className="mb-2 flex items-center justify-between gap-3">
          <h2 className="text-[17px] font-semibold text-ink">{t('agent.report')}</h2>
          <div className="w-[168px] shrink-0">
            <Segmented
              options={REPORT_OPTIONS.map((option) => ({
                value: option.value,
                label: t(option.labelKey),
              }))}
              value={range}
              onChange={handleRangeChange}
              ariaLabel={t('agent.report')}
            />
          </div>
        </div>
        <ReportTable rows={report} />
      </div>

      {/* 下级列表 */}
      <div className="mt-6">
        <ListGroup header={t('agent.downlines')}>
          {downlines === undefined ? (
            <div className="p-4">
              <Skeleton variant="row" />
            </div>
          ) : downlines.length === 0 ? (
            <Empty title={t('agent.empty')} />
          ) : (
            downlines.map((item) => <DownlineRow key={item.id} item={item} locale={locale} />)
          )}
        </ListGroup>
      </div>

      {/* 推广素材 */}
      {summary ? (
        <div className="mt-6">
          <ListGroup header={t('agent.material.title')}>
            <MaterialRow
              label={t('agent.material.banner')}
              text={bannerText}
              copyLabel={t('agent.copyBanner')}
              onCopy={() => {
                void handleCopy(bannerText)
              }}
            />
            <MaterialRow
              label={t('agent.material.landing')}
              text={inviteLink}
              copyLabel={t('agent.copyLanding')}
              onCopy={() => {
                void handleCopy(inviteLink)
              }}
            />
          </ListGroup>
        </div>
      ) : null}
    </section>
  )
}
