import { cleanup, fireEvent, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import AgentPage from './AgentPage'

const writeText = vi.fn(() => Promise.resolve())

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  writeText.mockReset()
})

describe('AgentPage', () => {
  it('点击复制邀请码后调用 Clipboard 并出现已复制 toast', async () => {
    writeText.mockResolvedValue(undefined)
    vi.stubGlobal('navigator', { ...window.navigator, clipboard: { writeText } })

    renderWithProviders(<AgentPage />, { route: '/agent' })

    expect(await screen.findByText('AG88231')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: t('agent.copyCode') }))

    expect(writeText).toHaveBeenCalledWith('AG88231')
    expect(await screen.findByText(t('agent.copied'))).toBeInTheDocument()
  })
})
