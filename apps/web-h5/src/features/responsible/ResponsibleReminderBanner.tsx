// 负责任博彩提醒横幅：展示一条未确认提醒，支持「知道了」(ack) 与跳转到自助页。
// ack 成功后本地隐藏该条；服务端在下次心跳/状态刷新时不再返回它。
import { useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { api } from '../../lib/api'
import type { ResponsibleReminder } from '../../lib/api'
import { t } from '../../lib/i18n'

const REMINDER_MESSAGE_KEY: Record<string, string> = {
  online_time: 'responsible.reminder.online_time',
  loss: 'responsible.reminder.loss',
}

export function ResponsibleReminderBanner({ reminders }: { reminders: ResponsibleReminder[] }) {
  const navigate = useNavigate()
  const [acked, setAcked] = useState<ReadonlySet<string>>(new Set())
  const [busy, setBusy] = useState(false)

  const reminder = reminders.find((item) => !acked.has(item.id))
  if (!reminder) return null

  const messageKey = REMINDER_MESSAGE_KEY[reminder.kind] ?? 'responsible.reminder.online_time'

  const ack = async () => {
    setBusy(true)
    try {
      await api.responsible.ackReminder(reminder.id)
      setAcked((prev) => new Set(prev).add(reminder.id))
    } catch {
      // ack 失败保留横幅，下次刷新再试。
    } finally {
      setBusy(false)
    }
  }

  return (
    <div
      role="status"
      aria-label={t('responsible.reminder.title')}
      className="flex items-start gap-3 rounded-card border border-separator bg-surface-2 px-4 py-3"
    >
      <p className="min-w-0 flex-1 text-[14px] leading-[20px] text-ink">{t(messageKey)}</p>
      <div className="flex shrink-0 items-center gap-2">
        <button
          type="button"
          onClick={() => navigate('/responsible')}
          className="min-h-9 rounded-control px-2 text-[13px] font-medium text-accent-text focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
        >
          {t('responsible.reminder.view')}
        </button>
        <button
          type="button"
          onClick={() => void ack()}
          disabled={busy}
          className="min-h-9 rounded-control bg-surface px-3 text-[13px] font-medium text-ink focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent disabled:opacity-40"
        >
          {t('responsible.reminder.ack')}
        </button>
      </div>
    </div>
  )
}