import { screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { useLocation } from 'react-router-dom'
import { renderWithProviders } from './render'

function PathProbe() {
  const location = useLocation()
  return <span>{location.pathname}</span>
}

describe('renderWithProviders', () => {
  it('默认渲染在 "/" 且可指定初始路由', () => {
    renderWithProviders(<PathProbe />, { route: '/wallet/deposit' })
    expect(screen.getByText('/wallet/deposit')).toBeInTheDocument()
  })
})
