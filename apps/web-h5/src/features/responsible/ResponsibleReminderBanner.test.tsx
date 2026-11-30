import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { Route, Routes } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import type { ResponsibleReminder } from '../../lib/api'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import { ResponsibleReminderBanner } from './ResponsibleReminderBanner'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

const REMINDER: ResponsibleReminder = { id: 'rem-1', kind: 'online_time', createdAtMs: 1 }

describe('ResponsibleReminderBanner', () => {
  it('renders nothing without reminders', () => {
    const { container } = renderWithProviders(<ResponsibleReminderBanner reminders={[]} />)
    expect(container).toBeEmptyDOMElement()
  })

  it('shows the reminder message and hides it after ack', async () => {
    const ack = vi.spyOn(api.responsible, 'ackReminder').mockResolvedValue(undefined)
    renderWithProviders(<ResponsibleReminderBanner reminders={[REMINDER]} />)

    expect(screen.getByText(t('responsible.reminder.online_time'))).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: t('responsible.reminder.ack') }))

    await waitFor(() => expect(ack).toHaveBeenCalledWith('rem-1'))
    await waitFor(() =>
      expect(screen.queryByText(t('responsible.reminder.online_time'))).not.toBeInTheDocument(),
    )
  })

  it('links to the responsible page', async () => {
    renderWithProviders(
      <Routes>
        <Route path="/" element={<ResponsibleReminderBanner reminders={[REMINDER]} />} />
        <Route path="/responsible" element={<h1>RG page</h1>} />
      </Routes>,
    )

    fireEvent.click(screen.getByRole('button', { name: t('responsible.reminder.view') }))
    expect(await screen.findByText('RG page')).toBeInTheDocument()
  })
})