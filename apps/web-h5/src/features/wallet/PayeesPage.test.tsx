import { cleanup, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { api } from '../../lib/api'
import * as walletMock from '../../lib/api/mock/wallet'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import PayeesPage from './PayeesPage'

beforeEach(() => walletMock.resetWallet())
afterEach(() => {
  cleanup()
  walletMock.resetWallet()
})

describe('PayeesPage', () => {
  it('lists masked payees and submits verification for review', async () => {
    await api.wallet.createPayee({ name: 'WeChat Account', accountNo: 'wxpay-alice', method: 'wechat' })
    renderWithProviders(<PayeesPage />, { route: '/wallet/payees' })

    const row = await screen.findByRole('listitem')
    expect(within(row).getByText('WeChat Account')).toBeInTheDocument()
    expect(within(row).getByText('**** lice')).toBeInTheDocument()
    expect(within(row).getByText(`${t('payees.method.wechat')} · ${t('payees.unverified')}`)).toBeInTheDocument()
    expect(screen.queryByText('wxpay-alice')).not.toBeInTheDocument()

    fireEvent.click(within(row).getByRole('button', { name: t('payees.verificationSubmit') }))
    expect(await within(row).findByText(t('payees.verificationPending'))).toBeInTheDocument()
    expect(await api.wallet.getPayeeVerification((await api.wallet.listPayees())[0]!.id)).toMatchObject({ status: 1 })
  })

  it('creates a masked payout account and deletes it after confirmation', async () => {
    const create = vi.spyOn(api.wallet, 'createPayee')
    const remove = vi.spyOn(api.wallet, 'deletePayee')
    renderWithProviders(<PayeesPage />, { route: '/wallet/payees' })

    fireEvent.change(await screen.findByLabelText(t('payees.name')), { target: { value: ' Alice ' } })
    fireEvent.change(screen.getByLabelText(t('payees.accountNo')), { target: { value: ' 6222021234567890 ' } })
    fireEvent.change(screen.getByLabelText(t('payees.method')), { target: { value: 'bank' } })
    fireEvent.click(screen.getByRole('button', { name: t('payees.create') }))

    const row = await screen.findByRole('listitem')
    expect(create).toHaveBeenCalledWith({ name: 'Alice', accountNo: '6222021234567890', method: 'bank' })
    expect(within(row).getByText('Alice')).toBeInTheDocument()
    expect(within(row).getByText('**** 7890')).toBeInTheDocument()
    expect(screen.queryByText('6222021234567890')).not.toBeInTheDocument()

    fireEvent.click(within(row).getByRole('button', { name: t('payees.delete') }))
    expect(remove).not.toHaveBeenCalled()
    fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: t('common.confirm') }))
    await waitFor(() => expect(screen.queryByRole('listitem')).not.toBeInTheDocument())
    expect(remove).toHaveBeenCalledTimes(1)
  })

  it('cancels deletion without removing the payee', async () => {
    const payee = await api.wallet.createPayee({ name: 'Alice', accountNo: '6222021234567890', method: 'bank' })
    const remove = vi.spyOn(api.wallet, 'deletePayee')
    renderWithProviders(<PayeesPage />, { route: '/wallet/payees' })

    fireEvent.click(within(await screen.findByRole('listitem')).getByRole('button', { name: t('payees.delete') }))
    fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: t('common.cancel') }))

    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    expect(remove).not.toHaveBeenCalled()
    expect(await api.wallet.listPayees()).toEqual([payee])
  })

  it('validates required account fields', async () => {
    renderWithProviders(<PayeesPage />, { route: '/wallet/payees' })

    fireEvent.click(await screen.findByRole('button', { name: t('payees.create') }))
    expect(await screen.findByText(t('payees.error.required'))).toBeInTheDocument()
    expect(screen.queryByRole('listitem')).not.toBeInTheDocument()
  })

})
