import { cleanup, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'
import type { DeliveryItem } from '../../lib/api/types'
import { t } from '../../lib/i18n'
import { renderWithProviders } from '../../test/render'
import { BannerCarousel } from './BannerCarousel'
import { bannersFromDeliveryItems } from './cmsBanner'

const deliveryItems: DeliveryItem[] = [
  {
    contentId: 'cms-block',
    type: 'banner',
    version: 2,
    priority: 20,
    weight: 100,
    payload: {
      blocks: [
        { type: 'text', value: 'CMS 首张' },
        { type: 'image', url: '/cms/first.webp' },
        { type: 'button', url: '/promo/first' },
      ],
    },
  },
  {
    contentId: 'cms-flat',
    type: 'banner',
    version: 1,
    priority: 10,
    weight: 100,
    payload: { title: 'CMS 第二张', image_url: '/cms/second.webp', link_url: '/promo/second' },
  },
  { contentId: 'cms-news', type: 'announcement', version: 1, priority: 30, weight: 100, payload: {} },
]

afterEach(cleanup)

describe('BannerCarousel 的 CMS 投放适配', () => {
  it('只取 banner 类型，兼容 block 与扁平 payload', () => {
    const banners = bannersFromDeliveryItems(deliveryItems)
    expect(banners).toEqual([
      { id: 'cms-block', title: 'CMS 首张', imageUrl: '/cms/first.webp', link: '/promo/first' },
      { id: 'cms-flat', title: 'CMS 第二张', imageUrl: '/cms/second.webp', link: '/promo/second' },
    ])
  })

  it('适配后的条目可直接驱动 BannerCarousel', () => {
    renderWithProviders(<BannerCarousel banners={bannersFromDeliveryItems(deliveryItems)} />)
    expect(screen.getByRole('link', { name: 'CMS 首张' })).toHaveAttribute('href', '/promo/first')
    expect(screen.getByRole('button', { name: t('lobby.bannerSlide', { index: 2 }) })).toBeInTheDocument()
  })

  it('payload 缺标题时跳过，避免渲染空轮播项', () => {
    expect(
      bannersFromDeliveryItems([
        { contentId: 'bad', type: 'banner', version: 1, priority: 1, weight: 1, payload: { blocks: [] } },
      ]),
    ).toEqual([])
  })
})
