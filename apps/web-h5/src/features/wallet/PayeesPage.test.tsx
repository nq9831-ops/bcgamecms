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
  it('lists seeded payees with masked accounts, method and verified state', async () => {
    await api.wallet.createPayee({ name: 'WeChat Account', accountNo: 'wxpay-alice', method: 'wechat' })
    renderWithProviders(<PayeesPage />, { route: '/wallet/payees' })

    const row = (await screen.findByRole('heading', { name: 'WeChat Account' })).closest('li')!
    expect(within(row).getByText('**** lice')).toBeInTheDocument()
    expect(within(row).getByText(`${t('payees.method.wechat')} · ${t('payees.unverified')}`)).toBeInTheDocument()
    expect(screen.queryByText('wxpay-alice')).not.toBeInTheDocument()
  })

  it('creates an unverified masked payout account and deletes it after confirmation', async () => {
    const create = vi.spyOn(api.wallet, 'createPayee')
    const remove = vi.spyOn(api.wallet, 'deletePayee')
    renderWithProviders(<PayeesPage />, { route: '/wallet/payees' })

    fireEvent.change(await screen.findByLabelText(t('payees.name')), { target: { value: ' Alice ' } })
    fireEvent.change(screen.getByLabelText(t('payees.accountNo')), { target: { value: ' 6222021234567890 ' } })
    fireEvent.change(screen.getByLabelText(t('payees.method')), { target: { value: 'bank' } })
    fireEvent.click(screen.getByRole('button', { name: t('payees.create') }))

    const row = (await screen.findByRole('heading', { name: 'Alice' })).closest('li')!
    expect(create).toHaveBeenCalledWith({ name: 'Alice', accountNo: '6222021234567890', method: 'bank' })
    expect(within(row).getByText('Alice')).toBeInTheDocument()
    expect(within(row).getByText('**** 7890')).toBeInTheDocument()
    expect(within(row).getByText(`${t('payees.method.bank')} · ${t('payees.unverified')}`)).toBeInTheDocument()
    expect(screen.queryByText('6222021234567890')).not.toBeInTheDocument()

    fireEvent.click(within(row).getByRole('button', { name: t('payees.delete') }))
    expect(remove).not.toHaveBeenCalled()
    fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: t('common.confirm') }))
    await waitFor(() => expect(screen.queryByRole('heading', { name: 'Alice' })).not.toBeInTheDocument())
    expect(screen.getByRole('heading', { name: 'Demo Bank Account' })).toBeInTheDocument()
    expect(remove).toHaveBeenCalledTimes(1)
  })

  it('cancels deletion without removing the payee', async () => {
    const payee = await api.wallet.createPayee({ name: 'Alice', accountNo: '6222021234567890', method: 'bank' })
    const remove = vi.spyOn(api.wallet, 'deletePayee')
    renderWithProviders(<PayeesPage />, { route: '/wallet/payees' })

    fireEvent.click(within((await screen.findByRole('heading', { name: 'Alice' })).closest('li')!).getByRole('button', { name: t('payees.delete') }))
    fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: t('common.cancel') }))

    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    expect(remove).not.toHaveBeenCalled()
    expect(await api.wallet.listPayees()).toEqual([expect.objectContaining({ id: 'PAYEE-SEED-001' }), payee])
  })

  it('accepts alphanumeric USDT accounts without numeric-only input hints', async () => {
    const create = vi.spyOn(api.wallet, 'createPayee')
    renderWithProviders(<PayeesPage />, { route: '/wallet/payees' })

    const account = await screen.findByLabelText(t('payees.accountNo'))
    expect(account).not.toHaveAttribute('inputmode')
    fireEvent.change(screen.getByLabelText(t('payees.name')), { target: { value: 'USDT Account' } })
    fireEvent.change(account, { target: { value: 'TQn9Y2khEsLJW1ChVWFMSMeRDow5KcbLSE' } })
    fireEvent.change(screen.getByLabelText(t('payees.method')), { target: { value: 'usdt' } })
    fireEvent.click(screen.getByRole('button', { name: t('payees.create') }))

    await waitFor(() => expect(create).toHaveBeenCalledWith({
      name: 'USDT Account', accountNo: 'TQn9Y2khEsLJW1ChVWFMSMeRDow5KcbLSE', method: 'usdt',
    }))
  })
})
