import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import * as securityMock from '../../lib/api/mock/security'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import SecurityPage from './SecurityPage'

beforeEach(() => securityMock.resetSecurity())
afterEach(() => {
  cleanup()
  securityMock.resetSecurity()
  vi.restoreAllMocks()
})

describe('SecurityPage', () => {
  it('shows guidance and an unchecked switch when 2FA is initially disabled', async () => {
    renderWithProviders(<SecurityPage />, { route: '/security' })

    expect(await screen.findByText(t('security.disabled'))).toBeInTheDocument()
    expect(screen.getByText(t('security.description'))).toBeInTheDocument()
    expect(screen.getByRole('switch', { name: t('security.toggle') })).not.toBeChecked()
    expect(screen.getByRole('button', { name: t('security.enroll') })).toBeEnabled()
  })

  it('enrolls, displays the secret and activates 2FA with a six-digit code', async () => {
    renderWithProviders(<SecurityPage />, { route: '/security' })

    fireEvent.click(await screen.findByRole('button', { name: t('security.enroll') }))
    const secret = await screen.findByLabelText(t('security.secret'))
    expect(secret).toHaveValue('JBSWY3DPEHPK3PXP')
    expect(secret).toHaveAttribute('readonly')
    expect(secret).toHaveAttribute('value', 'JBSWY3DPEHPK3PXP')
    expect(screen.getByRole('link', { name: t('security.otpauth') })).toHaveAttribute(
      'href',
      'otpauth://totp/bcgame:demo?secret=JBSWY3DPEHPK3PXP&issuer=bcgame',
    )

    fireEvent.change(screen.getByLabelText(t('security.code')), { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: t('security.activate') }))

    expect(await screen.findByText(t('security.enabled'))).toBeInTheDocument()
    await waitFor(() => expect(securityMock.get2faStatus()).resolves.toEqual({ enabled: true }))
  })

  it('rejects a non-six-digit activation code without calling the API', async () => {
    const activate = vi.spyOn(api.auth, 'activate2fa')
    renderWithProviders(<SecurityPage />, { route: '/security' })

    fireEvent.click(await screen.findByRole('button', { name: t('security.enroll') }))
    fireEvent.change(await screen.findByLabelText(t('security.code')), { target: { value: '12345' } })
    fireEvent.click(screen.getByRole('button', { name: t('security.activate') }))

    expect(screen.getByRole('alert')).toHaveTextContent(t('auth.error.otpLength'))
    expect(activate).not.toHaveBeenCalled()
    expect(screen.getByText(t('security.disabled'))).toBeInTheDocument()
  })

  it('rejects a non-six-digit disable code without calling the API', async () => {
    securityMock.seedTwoFaEnabled(true)
    const disable = vi.spyOn(api.auth, 'disable2fa')
    renderWithProviders(<SecurityPage />, { route: '/security' })

    fireEvent.click(await screen.findByRole('button', { name: t('security.disable') }))
    fireEvent.change(await screen.findByLabelText(t('security.code')), { target: { value: '12345' } })
    fireEvent.click(screen.getByRole('button', { name: t('security.disable') }))

    expect(screen.getByRole('alert')).toHaveTextContent(t('auth.error.otpLength'))
    expect(disable).not.toHaveBeenCalled()
    expect(screen.getByText(t('security.enabled'))).toBeInTheDocument()
  })

  it('disables enrollment controls while enrollment is pending', async () => {
    let resolveEnrollment!: (value: Awaited<ReturnType<typeof api.auth.enroll2fa>>) => void
    const enroll = vi.spyOn(api.auth, 'enroll2fa').mockReturnValue(new Promise((resolve) => {
      resolveEnrollment = resolve
    }))
    renderWithProviders(<SecurityPage />, { route: '/security' })

    const enrollButton = await screen.findByRole('button', { name: t('security.enroll') })
    const toggle = screen.getByRole('switch', { name: t('security.toggle') })
    fireEvent.click(enrollButton)

    expect(enrollButton).toBeDisabled()
    expect(toggle).toBeDisabled()
    await waitFor(() => expect(enroll).toHaveBeenCalledTimes(1))
    fireEvent.click(enrollButton)
    fireEvent.click(toggle)
    expect(enroll).toHaveBeenCalledTimes(1)

    resolveEnrollment({ secret: 'JBSWY3DPEHPK3PXP', otpauthUri: 'otpauth://totp/bcgame:demo?secret=JBSWY3DPEHPK3PXP&issuer=bcgame' })
    expect(await screen.findByLabelText(t('security.secret'))).toHaveValue('JBSWY3DPEHPK3PXP')
    expect(toggle).toBeEnabled()
  })

  it('shows an enrollment failure and allows retry', async () => {
    const enroll = vi.spyOn(api.auth, 'enroll2fa').mockRejectedValueOnce(new Error('offline'))
    renderWithProviders(<SecurityPage />, { route: '/security' })

    fireEvent.click(await screen.findByRole('button', { name: t('security.enroll') }))
    expect(await screen.findByRole('alert')).toHaveTextContent(t('security.error'))
    expect(screen.getByRole('switch', { name: t('security.toggle') })).toBeEnabled()

    fireEvent.click(screen.getByRole('button', { name: t('security.enroll') }))
    expect(await screen.findByLabelText(t('security.secret'))).toHaveValue('JBSWY3DPEHPK3PXP')
    expect(enroll).toHaveBeenCalledTimes(2)
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('shows an activation failure and keeps enrollment available for retry', async () => {
    vi.spyOn(api.auth, 'activate2fa').mockRejectedValueOnce(new Error('offline'))
    renderWithProviders(<SecurityPage />, { route: '/security' })

    fireEvent.click(await screen.findByRole('button', { name: t('security.enroll') }))
    fireEvent.change(await screen.findByLabelText(t('security.code')), { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: t('security.activate') }))

    expect(await screen.findByRole('alert')).toHaveTextContent(t('security.error'))
    expect(screen.getByText(t('security.disabled'))).toBeInTheDocument()
    expect(screen.getByLabelText(t('security.secret'))).toHaveValue('JBSWY3DPEHPK3PXP')

    fireEvent.click(screen.getByRole('button', { name: t('security.activate') }))
    expect(await screen.findByText(t('security.enabled'))).toBeInTheDocument()
  })

  it('requires a valid code to disable an active enrollment', async () => {
    securityMock.seedTwoFaEnabled(true)
    renderWithProviders(<SecurityPage />, { route: '/security' })

    fireEvent.click(await screen.findByRole('button', { name: t('security.disable') }))
    const code = await screen.findByLabelText(t('security.code'))
    fireEvent.change(code, { target: { value: '000000' } })
    fireEvent.click(screen.getByRole('button', { name: t('security.disable') }))
    expect(await screen.findByText(t('auth.error.invalidCode'))).toBeInTheDocument()

    fireEvent.change(code, { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: t('security.disable') }))
    expect(await screen.findByText(t('security.disabled'))).toBeInTheDocument()
  })

  it('shows a disable failure and keeps 2FA enabled for retry', async () => {
    securityMock.seedTwoFaEnabled(true)
    vi.spyOn(api.auth, 'disable2fa').mockRejectedValueOnce(new Error('offline'))
    renderWithProviders(<SecurityPage />, { route: '/security' })

    fireEvent.click(await screen.findByRole('button', { name: t('security.disable') }))
    fireEvent.change(await screen.findByLabelText(t('security.code')), { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: t('security.disable') }))

    expect(await screen.findByRole('alert')).toHaveTextContent(t('security.error'))
    expect(screen.getByText(t('security.enabled'))).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: t('security.disable') }))
    expect(await screen.findByText(t('security.disabled'))).toBeInTheDocument()
  })

  it('shows a status failure and loads the page after retry', async () => {
    vi.spyOn(api.auth, 'get2faStatus').mockRejectedValueOnce(new Error('offline'))
    renderWithProviders(<SecurityPage />, { route: '/security' })

    expect(await screen.findByText(t('security.error'))).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: t('common.retry') }))

    expect(await screen.findByText(t('security.disabled'))).toBeInTheDocument()
    expect(screen.getByRole('button', { name: t('security.enroll') })).toBeEnabled()
  })
})
