import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { Route, Routes, useLocation } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import * as securityMock from '../../lib/api/mock/security'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import SecurityPage from './SecurityPage'

beforeEach(() => securityMock.resetSecurity())
afterEach(() => {
  cleanup()
  securityMock.resetSecurity()
})

function LocationProbe() {
  return <output data-testid="location">{useLocation().pathname}</output>
}

describe('SecurityPage', () => {
  it('enrolls, displays the secret and activates 2FA with a six-digit code', async () => {
    renderWithProviders(<SecurityPage />, { route: '/security' })

    fireEvent.click(await screen.findByRole('button', { name: t('security.enroll') }))
    expect(await screen.findByText('JBSWY3DPEHPK3PXP')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: t('security.otpauth') })).toHaveAttribute(
      'href',
      'otpauth://totp/bcgame:demo?secret=JBSWY3DPEHPK3PXP&issuer=bcgame',
    )

    fireEvent.change(screen.getByLabelText(t('security.code')), { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: t('security.activate') }))

    expect(await screen.findByText(t('security.enabled'))).toBeInTheDocument()
    await waitFor(() => expect(securityMock.get2faStatus()).resolves.toEqual({ enabled: true }))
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

  it('links to the responsible gambling page', async () => {
    renderWithProviders(
      <Routes>
        <Route path="/security" element={<SecurityPage />} />
        <Route path="/responsible" element={<LocationProbe />} />
      </Routes>,
      { route: '/security' },
    )

    fireEvent.click(await screen.findByRole('button', { name: t('security.responsible') }))
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent('/responsible'))
  })
})
