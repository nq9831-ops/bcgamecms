import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useLocaleStore } from '../../app/stores/locale'
import { useThemeStore } from '../../app/stores/theme'
import { Button } from '../../components/Button'
import { ListGroup, ListRow } from '../../components/ListGroup'
import { Progress } from '../../components/Progress'
import { Segmented } from '../../components/Segmented'
import { Sheet } from '../../components/Sheet'
import { Skeleton } from '../../components/Skeleton'
import { Slider } from '../../components/Slider'
import { Switch } from '../../components/Switch'
import { useToast } from '../../components/Toast'
import { api } from '../../lib/api'
import type { KycStatus } from '../../lib/api'
import { getAccessToken, setAccessToken } from '../../lib/api/http/token'
import { t } from '../../lib/i18n'
import { formatMoney } from '../../lib/money/formatMoney'

// 语言名称按惯例保留原文，不参与翻译。
const LANGUAGE_OPTIONS = [
  { value: 'zh-CN', label: '简体中文' },
  { value: 'en-US', label: 'English' },
]

const KYC_LABEL_KEY: Record<KycStatus, string> = {
  none: 'profile.kyc.none',
  pending: 'profile.kyc.pending',
  verified: 'profile.kyc.verified',
}

const KYC_STEPS: ReadonlyArray<{ status: KycStatus; labelKey: string }> = [
  { status: 'none', labelKey: 'profile.kyc.none' },
  { status: 'pending', labelKey: 'profile.kyc.pending' },
  { status: 'verified', labelKey: 'profile.kyc.verified' },
]

const COOLING_OPTIONS = [
  { value: '24h', labelKey: 'profile.rg.cooling24h' },
  { value: '7d', labelKey: 'profile.rg.cooling7d' },
  { value: '30d', labelKey: 'profile.rg.cooling30d' },
] as const

type CoolingValue = (typeof COOLING_OPTIONS)[number]['value']

const DEFAULT_DAILY_LIMIT_YUAN = 5_000

export default function ProfilePage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const { show } = useToast()
  const theme = useThemeStore((state) => state.theme)
  const setTheme = useThemeStore((state) => state.setTheme)
  const locale = useLocaleStore((state) => state.locale)
  const setLocale = useLocaleStore((state) => state.setLocale)
  const authenticated = Boolean(getAccessToken())

  const { data: profile } = useQuery({
    queryKey: ['profile', 'summary'],
    queryFn: api.profile.getProfile,
    enabled: authenticated,
  })

  const [kycOpen, setKycOpen] = useState(false)
  const [rgOpen, setRgOpen] = useState(false)
  const [dailyLimitYuan, setDailyLimitYuan] = useState(DEFAULT_DAILY_LIMIT_YUAN)
  const [cooling, setCooling] = useState<CoolingValue | null>(null)
  const [logoutOpen, setLogoutOpen] = useState(false)

  const kycStatus: KycStatus = profile?.kycStatus ?? 'none'
  const vipProgress = (profile?.vipPoints ?? 0) % 100

  const showUnavailable = () => {
    show({ message: t('profile.toast.unavailable'), type: 'info' })
  }

  const handleLocaleChange = (value: string) => {
    if (value === 'zh-CN' || value === 'en-US') setLocale(value)
  }

  const openKyc = () => {
    setKycOpen(false)
    navigate('/kyc')
  }

  const handleRgConfirm = () => {
    show({
      message: t(cooling ? 'profile.rg.coolingConfirmed' : 'profile.rg.saved'),
      type: 'success',
    })
    setRgOpen(false)
  }

  const handleLogout = () => {
    setLogoutOpen(false)
    void api.auth.logout().catch(() => undefined)
    setAccessToken(null)
    queryClient.clear()
    show({ message: t('profile.logout.done'), type: 'success' })
    navigate('/login', { replace: true })
  }

  return (
    <section>
      <h1 className="sr-only">{t('profile.title')}</h1>

      {/* 头部卡：头像 / 昵称 / ID / VIP 进度 */}
      <div className="rounded-card bg-surface p-4">
        {!authenticated ? (
          <>
            <p className="text-[15px] leading-[21px] text-ink-2">{t('auth.guestHint')}</p>
            <div className="mt-4 flex gap-3">
              <Button className="flex-1" onClick={() => navigate('/login')}>
                {t('auth.login.submit')}
              </Button>
              <Button variant="secondary" className="flex-1" onClick={() => navigate('/register')}>
                {t('auth.register.submit')}
              </Button>
            </div>
          </>
        ) : profile ? (
          <>
            <div className="flex items-center gap-3">
              <div
                aria-hidden="true"
                className="flex h-14 w-14 shrink-0 items-center justify-center rounded-pill bg-accent/15 text-[22px] font-semibold text-accent"
              >
                {profile.nickname.slice(0, 1)}
              </div>
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2">
                  <span className="truncate text-[20px] font-semibold leading-7 text-ink">
                    {profile.nickname}
                  </span>
                  <span className="shrink-0 rounded-pill bg-surface-2 px-2 py-0.5 text-[11px] font-semibold text-ink-2">
                    {t('profile.vipBadge', { level: profile.level })}
                  </span>
                </div>
                <p className="mt-0.5 font-num text-[13px] text-ink-3">
                  {t('profile.id')} {profile.userId}
                </p>
              </div>
            </div>

            <div className="mt-3">
              <div className="flex items-center justify-between text-[13px] text-ink-2">
                <span>{t('profile.vipLevel')}</span>
                <span className="font-num">{vipProgress}/100</span>
              </div>
              <Progress value={vipProgress} className="mt-1.5" />
            </div>

            <p className="mt-2 text-[13px] text-ink-3">
              {t('profile.betsCount', { count: profile.betsCount })}
            </p>
          </>
        ) : (
          <div role="status" aria-label={t('common.loading')}>
            <Skeleton variant="row" />
          </div>
        )}
      </div>

      <div className="mt-4 space-y-4">
        {authenticated ? (
          <>
            {/* 资金 */}
            <ListGroup header={t('profile.group.funds')}>
              <ListRow
                title={t('profile.funds.wallet')}
                chevron
                onClick={() => navigate('/wallet')}
              />
              <ListRow
                title={t('profile.funds.deposit')}
                chevron
                onClick={() => navigate('/wallet/deposit')}
              />
              <ListRow
                title={t('profile.funds.withdraw')}
                chevron
                onClick={() => navigate('/wallet/withdraw')}
              />
            </ListGroup>

            {/* 账户 */}
            <ListGroup header={t('profile.group.account')}>
              <ListRow
                title={t('profile.kyc')}
                value={t(KYC_LABEL_KEY[kycStatus])}
                chevron
                onClick={() => setKycOpen(true)}
              />
              <ListRow title={t('profile.security')} chevron onClick={() => navigate('/security')} />
              <ListRow title={t('profile.account.devices')} chevron onClick={showUnavailable} />
            </ListGroup>
          </>
        ) : null}

        {/* 偏好 */}
        <ListGroup header={t('profile.group.preferences')}>
          <div className="flex min-h-11 items-center gap-3 px-4 py-2.5">
            <Switch
              checked={theme === 'dark'}
              onChange={(checked) => setTheme(checked ? 'dark' : 'light')}
              label={t('profile.theme')}
            />
            <span className="ml-auto text-[15px] text-ink-2">
              {theme === 'dark' ? t('theme.toDark') : t('theme.toLight')}
            </span>
          </div>
          <div className="flex min-h-11 items-center gap-3 px-4 py-2.5">
            <span className="text-[17px] text-ink">{t('profile.language')}</span>
            <div className="ml-auto w-[168px] shrink-0">
              <Segmented
                options={LANGUAGE_OPTIONS}
                value={locale}
                onChange={handleLocaleChange}
                ariaLabel={t('profile.language')}
              />
            </div>
          </div>
          <ListRow
            title={t('profile.preferences.currency')}
            value={profile?.currency}
            chevron
            onClick={() => show({ message: t('profile.toast.currencyUnavailable'), type: 'info' })}
          />
        </ListGroup>

        {/* 其他 */}
        <ListGroup header={t('profile.group.other')}>
          <ListRow
            title={t('profile.other.responsible')}
            chevron
            onClick={() => setRgOpen(true)}
          />
          <ListRow
            title={t('profile.other.support')}
            chevron
            onClick={() => show({ message: t('profile.toast.support'), type: 'info' })}
          />
          <ListRow title={t('profile.other.terms')} chevron onClick={showUnavailable} />
          <ListRow title={t('profile.other.privacy')} chevron onClick={showUnavailable} />
          <ListRow title={t('profile.agent')} chevron onClick={() => navigate('/agent')} />
        </ListGroup>

        {/* 退出登录（危险操作：danger 文案 + 危险确认 Sheet） */}
        {authenticated ? (
          <div className="overflow-hidden rounded-card bg-surface">
            <button
              type="button"
              onClick={() => setLogoutOpen(true)}
              className="flex min-h-11 w-full items-center justify-center px-4 py-2.5 transition-colors hover:bg-base focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent"
            >
              <span className="text-[17px] text-danger">{t('profile.logout')}</span>
            </button>
          </div>
        ) : null}
      </div>

      {/* KYC：三态进度 + 去认证 */}
      <Sheet
        open={kycOpen}
        onClose={() => setKycOpen(false)}
        title={t('profile.kyc')}
        footer={
          <Button className="w-full" onClick={openKyc}>
            {t('profile.kyc.open')}
          </Button>
        }
      >
        <p className="text-[15px] leading-[21px] text-ink-2">{t('profile.kyc.description')}</p>
        <ol className="mt-4 flex items-start gap-1">
          {KYC_STEPS.map((step, index) => {
            const active = step.status === kycStatus
            return (
              <li
                key={step.status}
                aria-current={active ? 'step' : undefined}
                className="flex min-w-0 flex-1 flex-col items-center gap-1.5"
              >
                <span
                  className={`flex h-8 w-8 items-center justify-center rounded-pill text-[13px] font-semibold ${
                    active ? 'bg-accent text-white' : 'bg-surface-2 text-ink-3'
                  }`}
                >
                  {index + 1}
                </span>
                <span className={`text-[13px] ${active ? 'font-medium text-accent' : 'text-ink-3'}`}>
                  {t(step.labelKey)}
                </span>
              </li>
            )
          })}
        </ol>
        <p className="mt-4 rounded-control bg-surface-2 px-3 py-2.5 text-[13px] leading-[18px] text-ink-2">
          {kycStatus === 'verified'
            ? t('profile.kyc.verifiedHint')
            : kycStatus === 'pending'
              ? t('profile.kyc.pendingHint')
              : t('profile.kyc.privacy')}
        </p>
      </Sheet>

      {/* 负责任博彩：单日限额 + 冷静期 */}
      <Sheet
        open={rgOpen}
        onClose={() => setRgOpen(false)}
        title={t('profile.other.responsible')}
        footer={
          <Button className="w-full" onClick={handleRgConfirm}>
            {t('profile.rg.confirm')}
          </Button>
        }
      >
        <Slider
          min={0}
          max={50_000}
          step={500}
          value={dailyLimitYuan}
          onChange={setDailyLimitYuan}
          label={t('profile.rg.dailyLimit')}
          formatValue={(value) => formatMoney(value * 100, 'CNY')}
        />
        <p className="mt-2 text-[13px] leading-[18px] text-ink-3">{t('profile.rg.note')}</p>

        <p className="mt-4 text-[15px] font-medium text-ink">{t('profile.rg.coolingTitle')}</p>
        <div className="mt-2 flex gap-2">
          {COOLING_OPTIONS.map((option) => {
            const selected = cooling === option.value
            return (
              <button
                key={option.value}
                type="button"
                aria-pressed={selected}
                onClick={() => setCooling(selected ? null : option.value)}
                className={`min-h-11 flex-1 rounded-control border px-2 text-[15px] transition-colors ${
                  selected
                    ? 'border-accent bg-accent/10 text-accent'
                    : 'border-separator text-ink hover:bg-surface-2'
                }`}
              >
                {t(option.labelKey)}
              </button>
            )
          })}
        </div>
      </Sheet>

      {/* 退出登录确认 */}
      <Sheet
        open={logoutOpen}
        onClose={() => setLogoutOpen(false)}
        title={t('profile.logout')}
        footer={
          <div className="flex gap-3">
            <Button variant="secondary" className="flex-1" onClick={() => setLogoutOpen(false)}>
              {t('common.cancel')}
            </Button>
            <Button variant="danger" className="flex-1" onClick={handleLogout}>
              {t('profile.logout.confirm')}
            </Button>
          </div>
        }
      >
        <p className="text-[15px] leading-[21px] text-ink-2">{t('profile.logout.confirmText')}</p>
      </Sheet>
    </section>
  )
}
