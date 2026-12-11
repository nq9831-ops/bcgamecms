// CMS 投放条目 → BannerCarousel 可消费的 Banner。CMS payload 是结构化 block，
// 同时兼容少量历史投放里直接写 title/image_url/link 的扁平结构。
import type { Banner, DeliveryItem } from '../../lib/api/types'

type Dict = Record<string, unknown>

function asDict(value: unknown): Dict | null {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? (value as Dict)
    : null
}

function readString(record: Dict | null, key: string): string {
  const value = record?.[key]
  return typeof value === 'string' ? value.trim() : ''
}

export function bannerFromDeliveryItem(item: DeliveryItem): Banner | null {
  if (item.type !== 'banner') return null
  const payload = asDict(item.payload)
  let title = readString(payload, 'title')
  let imageUrl = readString(payload, 'image_url') || readString(payload, 'image')
  let link = readString(payload, 'link') || readString(payload, 'link_url')

  const blocks = Array.isArray(payload?.blocks) ? payload.blocks : []
  for (const raw of blocks) {
    const block = asDict(raw)
    if (!block) continue
    switch (block.type) {
      case 'text':
      case 'heading':
        if (!title) title = readString(block, 'value') || readString(block, 'text')
        break
      case 'image':
        if (!imageUrl) imageUrl = readString(block, 'url') || readString(block, 'src')
        break
      case 'button':
      case 'link':
        if (!link) link = readString(block, 'url') || readString(block, 'href')
        break
    }
  }
  if (!title) return null
  return {
    id: item.contentId,
    title,
    imageUrl,
    link: link || '#',
  }
}

export function bannersFromDeliveryItems(items: DeliveryItem[]): Banner[] {
  return items
    .map(bannerFromDeliveryItem)
    .filter((banner): banner is Banner => banner !== null)
}
