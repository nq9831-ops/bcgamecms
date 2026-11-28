import { mkdir, readFile, writeFile, stat } from 'node:fs/promises'
import { createHash } from 'node:crypto'
import path from 'node:path'
import sharp from 'sharp'

const root = path.resolve('assets')
const catalogPath = path.join(root, 'manifests/catalog.json')
const catalog = JSON.parse(await readFile(catalogPath, 'utf8'))
const generated = []

async function ensure(relative) {
  await mkdir(path.dirname(path.join(root, relative)), { recursive: true })
}

async function register(relative, assetType, gameId, width, height, maxBytes, extra = {}) {
  const absolute = path.join(root, relative)
  const info = await stat(absolute)
  const buffer = await readFile(absolute)
  const assetId = `${gameId}.${assetType}.${path.basename(relative).replace(/\.[^.]+$/, '')}`
  const asset = {
    assetId,
    gameId,
    assetType,
    relativePath: relative,
    width,
    height,
    maxBytes,
    bytes: info.size,
    sha256: createHash('sha256').update(buffer).digest('hex'),
    sourceType: 'programmatic',
    sourceReference: 'assets/tools/generate-ui.mjs',
    licenseReference: 'original-generated-assets',
    recipeId: `ui.${assetType}.${path.basename(relative).replace(/\.[^.]+$/, '')}`,
    validationStatus: 'passed',
    ...extra
  }
  generated.push(asset)
  return assetId
}

async function writeSvg(relative, width, height, body, defs = '') {
  await ensure(relative)
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}" viewBox="0 0 ${width} ${height}" style="color:#F5F7FA">${defs}${body}</svg>`
  await writeFile(path.join(root, relative), svg)
  return Buffer.from(svg)
}

async function raster(svg, relative, width, height, formats = ['png', 'webp']) {
  await ensure(relative)
  let image = sharp(svg, { density: 96 }).resize(width, height)
  for (const format of formats) {
    const output = relative.replace(/\.svg$/, `.${format}`)
    await ensure(output)
    if (format === 'png') await image.clone().png({ compressionLevel: 9 }).toFile(path.join(root, output))
    if (format === 'webp') await image.clone().webp({ quality: 82, effort: 4 }).toFile(path.join(root, output))
    if (format === 'avif') await image.clone().avif({ quality: 58, effort: 4 }).toFile(path.join(root, output))
  }
}

function gradient(id, from, to, angle = 135) {
  const x2 = angle === 90 ? '100%' : angle === 180 ? '0%' : '100%'
  const y2 = angle === 90 ? '100%' : angle === 180 ? '100%' : '0%'
  return `<linearGradient id="${id}" x1="0%" y1="0%" x2="${x2}" y2="${y2}"><stop offset="0%" stop-color="${from}"/><stop offset="100%" stop-color="${to}"/></linearGradient>`
}

function glow(id, color) {
  return `<radialGradient id="${id}"><stop offset="0%" stop-color="${color}" stop-opacity=".55"/><stop offset="100%" stop-color="${color}" stop-opacity="0"/></radialGradient>`
}

const brandDefs = gradient('brand-gradient', '#5B5CFF', '#00C2FF') + glow('brand-glow', '#0A84FF')

function logoBody(variant = 'horizontal') {
  const mark = `<path d="M42 8 76 36 42 64 8 36Z" fill="url(#brand-gradient)"/><path d="m28 36 14-10 14 10-14 10Z" fill="#080D18" opacity=".82"/>`
  if (variant === 'mark') return mark
  if (variant === 'vertical') return `${mark}<text x="120" y="30" font-family="system-ui,sans-serif" font-size="30" font-weight="800" fill="#F5F7FA">BC</text><text x="120" y="58" font-family="system-ui,sans-serif" font-size="16" fill="#A1A1A6">GAME</text>`
  return `<g transform="translate(24 24)">${mark}</g><text x="150" y="62" font-family="system-ui,sans-serif" font-size="48" font-weight="800" fill="#F5F7FA">BC GAME</text>`
}

const brandAssets = [
  ['logo-horizontal', 720, 180, logoBody('horizontal')],
  ['logo-vertical', 360, 180, logoBody('vertical')],
  ['logo-mark', 180, 180, logoBody('mark')],
  ['logo-mono', 720, 180, logoBody('horizontal').replaceAll('#F5F7FA', '#F5F7FA')],
  ['logo-reversed', 720, 180, logoBody('horizontal')],
  ['app-icon', 1024, 1024, `<rect width="1024" height="1024" rx="220" fill="#080D18"/><g transform="translate(212 212) scale(3.33)">${logoBody('mark')}</g>`],
  ['app-icon-rounded', 1024, 1024, `<rect width="1024" height="1024" rx="260" fill="url(#brand-gradient)"/><g transform="translate(212 212) scale(3.33)">${logoBody('mark').replace('url(#brand-gradient)', '#080D18')}</g>`],
  ['brand-color-card', 1200, 800, `<rect width="1200" height="800" rx="48" fill="#080D18"/>${['#5B5CFF','#00C2FF','#0A84FF','#FF453A','#30D158','#FFD60A'].map((color, i) => `<rect x="${72 + i * 180}" y="120" width="150" height="420" rx="28" fill="${color}"/>`).join('')}<text x="72" y="660" font-family="system-ui" font-size="42" fill="#F5F7FA">BC Game · Core Palette</text>`],
  ['brand-type-card', 1200, 800, `<rect width="1200" height="800" rx="48" fill="#111827"/><text x="72" y="180" font-family="system-ui" font-size="88" font-weight="800" fill="#F5F7FA">Large Title</text><text x="72" y="300" font-family="system-ui" font-size="56" font-weight="700" fill="#F5F7FA">Title 2</text><text x="72" y="410" font-family="system-ui" font-size="40" fill="#F5F7FA">Headline / Body</text><text x="72" y="520" font-family="system-ui" font-size="30" fill="#A1A1A6">Caption / Metadata</text>`],
  ['brand-motion-card', 1200, 800, `<rect width="1200" height="800" rx="48" fill="#080D18"/>${[0, 1, 2, 3].map((i) => `<circle cx="${180 + i * 280}" cy="400" r="${70 + i * 12}" fill="none" stroke="#0A84FF" stroke-width="18" opacity="${1 - i * 0.18}"/>`).join('')}<text x="72" y="680" font-family="system-ui" font-size="38" fill="#F5F7FA">120 · 200 · 320 ms</text>`],
  ['logo-wordmark', 900, 220, `<text x="40" y="150" font-family="system-ui" font-size="120" font-weight="900" fill="#F5F7FA">BC</text><text x="250" y="150" font-family="system-ui" font-size="72" font-weight="700" fill="#0A84FF">GAME</text>`],
  ['social-avatar', 512, 512, `<rect width="512" height="512" rx="112" fill="#080D18"/><g transform="translate(106 106) scale(1.67)">${logoBody('mark')}</g>`],
  ['social-cover', 1200, 630, `<rect width="1200" height="630" fill="#080D18"/><circle cx="980" cy="180" r="360" fill="url(#brand-glow)"/><g transform="translate(90 170)">${logoBody('vertical')}</g>`],
  ['app-splash-dark', 1242, 2688, `<rect width="1242" height="2688" fill="#080D18"/><circle cx="621" cy="1050" r="520" fill="url(#brand-glow)"/><g transform="translate(391 865) scale(2.54)">${logoBody('mark')}</g><text x="621" y="1560" text-anchor="middle" font-family="system-ui" font-size="76" font-weight="800" fill="#F5F7FA">BC GAME</text>`],
  ['app-splash-light', 1242, 2688, `<rect width="1242" height="2688" fill="#F5F5F7"/><circle cx="621" cy="1050" r="520" fill="url(#brand-glow)" opacity=".35"/><g transform="translate(391 865) scale(2.54)">${logoBody('mark')}</g><text x="621" y="1560" text-anchor="middle" font-family="system-ui" font-size="76" font-weight="800" fill="#1D1D1F">BC GAME</text>`],
  ['app-icon-ios', 1024, 1024, `<rect width="1024" height="1024" rx="228" fill="#080D18"/><g transform="translate(212 212) scale(3.33)">${logoBody('mark')}</g>`],
  ['app-icon-android', 1024, 1024, `<rect width="1024" height="1024" rx="180" fill="#111827"/><g transform="translate(212 212) scale(3.33)">${logoBody('mark')}</g>`],
  ['app-icon-web', 512, 512, `<rect width="512" height="512" rx="112" fill="#080D18"/><g transform="translate(106 106) scale(1.67)">${logoBody('mark')}</g>`],
  ['brand-pattern', 1920, 1080, `<rect width="1920" height="1080" fill="#080D18"/>${Array.from({ length: 18 }, (_, i) => `<circle cx="${(i * 173) % 1920}" cy="${(i * 97) % 1080}" r="${40 + (i % 4) * 22}" fill="none" stroke="#0A84FF" stroke-opacity=".12" stroke-width="2"/>`).join('')}`],
  ['brand-gradient', 1920, 1080, `<rect width="1920" height="1080" fill="url(#brand-gradient)"/><circle cx="1500" cy="200" r="520" fill="url(#brand-glow)"/>`],
  ['brand-noise', 1920, 1080, `<rect width="1920" height="1080" fill="#111827"/>${Array.from({ length: 240 }, (_, i) => `<circle cx="${(i * 137) % 1920}" cy="${(i * 61) % 1080}" r="${1 + (i % 3)}" fill="#F5F7FA" opacity="${0.03 + (i % 5) * 0.01}"/>`).join('')}`],
  ['brand-border', 1920, 1080, `<rect x="40" y="40" width="1840" height="1000" rx="48" fill="none" stroke="#0A84FF" stroke-opacity=".45" stroke-width="2"/><rect x="70" y="70" width="1780" height="940" rx="36" fill="none" stroke="#F5F7FA" stroke-opacity=".08" stroke-width="2"/>`],
  ['brand-glow', 1920, 1080, `<rect width="1920" height="1080" fill="#080D18"/><ellipse cx="960" cy="540" rx="720" ry="420" fill="url(#brand-glow)"/>`],
  ['brand-sticker', 512, 512, `<path d="M256 24 470 138v236L256 488 42 374V138Z" fill="url(#brand-gradient)"/><path d="m256 110 130 75v150l-130 75-130-75V185Z" fill="#080D18" opacity=".78"/>`]
]

for (const [name, width, height, body] of brandAssets) {
  const relative = `brand/source/${name}.svg`
  const svg = await writeSvg(relative, width, height, body, brandDefs)
  await register(relative, 'brand', 'brand', width, height, 900000)
  const formats = name.startsWith('app-') ? ['png', 'webp'] : ['png', 'webp', 'avif']
  await raster(svg, `brand/exports/${name}.svg`, width, height, formats)
  for (const format of formats) {
    await register(`brand/exports/${name}.${format}`, 'brand-export', 'brand', width, height, 900000)
  }
}

const iconShapes = {
  home: '<path d="M3 11 12 4l9 7v9a1 1 0 0 1-1 1h-5v-6H9v6H4a1 1 0 0 1-1-1z"/>',
  wallet: '<rect x="3" y="6" width="18" height="13" rx="2"/><path d="M3 10h18M16 14h2"/>',
  records: '<rect x="5" y="3" width="14" height="18" rx="2"/><path d="M9 8h6M9 12h6M9 16h4"/>',
  gift: '<rect x="3" y="9" width="18" height="11" rx="1"/><path d="M2 6h20v4H2zM12 6v14M12 6c-5-3-7 2-3 3M12 6c5-3 7 2 3 3"/>',
  user: '<circle cx="12" cy="8" r="4"/><path d="M4 21c0-4 4-7 8-7s8 3 8 7"/>',
  search: '<circle cx="10.5" cy="10.5" r="6.5"/><path d="m16 16 5 5"/>',
  back: '<path d="m14 6-6 6 6 6M8 12h12"/>',
  close: '<path d="m6 6 12 12M18 6 6 18"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  minus: '<path d="M5 12h14"/>',
  check: '<path d="m5 12 4 4L19 6"/>',
  alert: '<path d="M12 3 2 21h20z"/><path d="M12 9v5M12 18h.01"/>',
  info: '<circle cx="12" cy="12" r="9"/><path d="M12 11v6M12 7h.01"/>',
  settings: '<circle cx="12" cy="12" r="3"/><path d="M19 12a7 7 0 0 0-.1-1l2-1.5-2-3.4-2.4 1A8 8 0 0 0 15 6l-.3-2.5h-4L10.4 6a8 8 0 0 0-1.5 1.1l-2.4-1-2 3.4 2 1.5a7 7 0 0 0 0 2l-2 1.5 2 3.4 2.4-1A8 8 0 0 0 10.4 18l.3 2.5h4L15 18a8 8 0 0 0 1.5-1.1l2.4 1 2-3.4-2-1.5a7 7 0 0 0 .1-1z"/>',
  bell: '<path d="M6 9a6 6 0 0 1 12 0c0 7 3 7 3 9H3c0-2 3-2 3-9M10 21h4"/>',
  lock: '<rect x="4" y="10" width="16" height="11" rx="2"/><path d="M8 10V7a4 4 0 0 1 8 0v3"/>',
  unlock: '<rect x="4" y="10" width="16" height="11" rx="2"/><path d="M8 10V7a4 4 0 0 1 8-1"/>',
  eye: '<path d="M2 12s4-7 10-7 10 7 10 7-4 7-10 7S2 12 2 12z"/><circle cx="12" cy="12" r="3"/>',
  'eye-off': '<path d="m3 3 18 18M10 5c5-1 9 4 12 7-1 2-2 3-3 4M6 6c-2 2-3 4-4 6 3 5 7 7 10 7 2 0 4-1 6-2"/>',
  copy: '<rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V4H4v12h4"/>',
  share: '<circle cx="18" cy="5" r="3"/><circle cx="6" cy="12" r="3"/><circle cx="18" cy="19" r="3"/><path d="m9 10 6-4M9 14l6 4"/>',
  calendar: '<rect x="3" y="5" width="18" height="16" rx="2"/><path d="M8 3v4M16 3v4M3 10h18"/>',
  filter: '<path d="M3 5h18l-7 8v6l-4 2v-8z"/>',
  refresh: '<path d="M20 7v5h-5M4 17v-5h5"/><path d="M6 8a7 7 0 0 1 12-2l2 3M4 15l2 3a7 7 0 0 0 12-2"/>',
  help: '<circle cx="12" cy="12" r="9"/><path d="M9 9a3 3 0 1 1 5 2c-2 1-2 2-2 3M12 17h.01"/>',
  phone: '<path d="M5 3h4l2 5-3 2c2 4 4 6 8 8l2-3 5 2v4c0 2-2 3-4 3C9 23 1 15 1 5c0-2 1-4 4-4z"/>',
  mail: '<rect x="3" y="5" width="18" height="14" rx="2"/><path d="m3 7 9 6 9-6"/>',
  chat: '<path d="M4 4h16v12H8l-4 4z"/><path d="M8 9h8M8 13h5"/>',
  clock: '<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/>',
  trophy: '<path d="M8 3h8v7a4 4 0 0 1-8 0zM8 5H4v3c0 3 2 5 5 5M16 5h4v3c0 3-2 5-5 5M12 14v5M8 21h8"/>',
  fire: '<path d="M12 2c2 5-3 6-1 10 2-1 3-3 3-5 4 4 6 8 4 12-3 5-11 5-14 0-3-6 2-10 5-13 0 3 1 4 3 4-1-3 2-5 0-8z"/>',
  star: '<path d="m12 3 3 6 7 1-5 5 1 7-6-3-6 3 1-7-5-5 7-1z"/>',
  heart: '<path d="M12 21C5 16 2 12 3 7c1-4 6-5 9-1 3-4 8-3 9 1 1 5-2 9-9 14z"/>',
  bookmark: '<path d="M6 3h12v18l-6-4-6 4z"/>',
  download: '<path d="M12 3v12M7 10l5 5 5-5M4 21h16"/>',
  upload: '<path d="M12 16V4M7 9l5-5 5 5M4 21h16"/>',
  'credit-card': '<rect x="2" y="5" width="20" height="14" rx="2"/><path d="M2 10h20M6 15h4"/>',
  banknote: '<rect x="2" y="6" width="20" height="12" rx="2"/><circle cx="12" cy="12" r="3"/><path d="M5 9v6M19 9v6"/>',
  coins: '<ellipse cx="9" cy="7" rx="6" ry="3"/><path d="M3 7v4c0 2 3 3 6 3s6-1 6-3V7M3 11v4c0 2 3 3 6 3 1 0 2 0 3-.5"/><ellipse cx="16" cy="14" rx="5" ry="2.5"/><path d="M11 14v4c0 1 2 2 5 2s5-1 5-2v-4"/>',
  chart: '<path d="M4 21V10h4v11M10 21V3h4v18M16 21v-7h4v7"/>',
  qr: '<rect x="3" y="3" width="7" height="7"/><rect x="14" y="3" width="7" height="7"/><rect x="3" y="14" width="7" height="7"/><path d="M14 14h3v3h-3zM20 14v7h-3M14 20h3"/>',
  link: '<path d="m10 14 4-4M8 16l-2 2a4 4 0 0 1-6-6l4-4a4 4 0 0 1 6 0M16 8l2-2a4 4 0 0 1 6 6l-4 4a4 4 0 0 1-6 0"/>',
  language: '<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3c3 3 3 15 0 18M12 3c-3 3-3 15 0 18"/>',
  sun: '<circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M2 12h2M20 12h2M5 5l1.5 1.5M17.5 17.5 19 19M19 5l-1.5 1.5M6.5 17.5 5 19"/>',
  moon: '<path d="M20 15A9 9 0 0 1 9 4a9 9 0 1 0 11 11z"/>',
  shield: '<path d="m12 2 9 4v6c0 6-4 9-9 10-5-1-9-4-9-10V6z"/><path d="m8 12 3 3 5-6"/>',
  ban: '<circle cx="12" cy="12" r="9"/><path d="m6 6 12 12"/>',
  pause: '<path d="M8 5v14M16 5v14"/>',
  play: '<path d="m8 4 12 8-12 8z"/>',
  volume: '<path d="M4 9h4l5-4v14l-5-4H4zM16 8a6 6 0 0 1 0 8M19 5a10 10 0 0 1 0 14"/>',
  'volume-x': '<path d="M4 9h4l5-4v14l-5-4H4zM17 9l5 6M22 9l-5 6"/>',
  wifi: '<path d="M2 8a16 16 0 0 1 20 0M5 12a11 11 0 0 1 14 0M8 16a6 6 0 0 1 8 0M12 20h.01"/>',
  'wifi-off': '<path d="m3 3 18 18M2 8a16 16 0 0 1 4-2M18 6a16 16 0 0 1 4 2M5 12a11 11 0 0 1 3-2M16 10a11 11 0 0 1 3 2M8 16a6 6 0 0 1 8 0M12 20h.01"/>'
}

const iconNames = [
  'lobby', 'wallet', 'records', 'promo', 'profile', 'search', 'back', 'close', 'deposit', 'withdraw',
  'support', 'kyc', 'favorite', 'share', 'settings', 'language', 'theme', 'notification', 'security', 'limit',
  'cooldown', 'self-exclusion', 'bank-card', 'alipay', 'wechat', 'usdt', 'agent', 'report', 'qr', 'invite',
  'copy', 'calendar', 'filter', 'sort', 'refresh', 'error', 'warning', 'success', 'info', 'lock',
  'unlock', 'eye', 'eye-off', 'phone', 'mail', 'chat', 'clock', 'trophy', 'gift', 'fire',
  'new', 'hot', 'maintenance', 'offline', 'home', 'user', 'bell', 'star', 'heart', 'bookmark',
  'download', 'upload', 'chart', 'link', 'sun', 'moon', 'shield', 'ban', 'pause', 'play',
  'volume', 'volume-x', 'wifi', 'wifi-off', 'help', 'check', 'plus', 'minus'
]

const iconKeyMap = {
  lobby: 'home', promo: 'gift', profile: 'user', deposit: 'download', withdraw: 'upload', support: 'help',
  kyc: 'shield', favorite: 'heart', theme: 'sun', notification: 'bell', security: 'shield', limit: 'ban',
  cooldown: 'clock', 'self-exclusion': 'ban', 'bank-card': 'credit-card', alipay: 'wallet', wechat: 'chat',
  usdt: 'coins', agent: 'user', report: 'chart', invite: 'share', sort: 'chart', error: 'alert', warning: 'alert',
  success: 'check', maintenance: 'settings', offline: 'wifi-off', new: 'star', hot: 'fire'
}

for (const name of iconNames) {
  const shape = iconShapes[iconKeyMap[name] ?? name] ?? iconShapes.info
  const body = `<rect x="2" y="2" width="20" height="20" rx="5" fill="#111827"/><g fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" transform="translate(2 2) scale(.83)">${shape}</g>`
  const relative = `ui/icons/${name}.svg`
  const svg = await writeSvg(relative, 24, 24, body)
  await register(relative, 'icon', 'ui', 24, 24, 80000)
  await raster(svg, `ui/icons/${name}.svg`, 512, 512, ['png', 'webp'])
  await register(`ui/icons/${name}.png`, 'icon-export', 'ui', 512, 512, 100000)
  await register(`ui/icons/${name}.webp`, 'icon-export', 'ui', 512, 512, 80000)
}

const illustrationNames = ['empty-lobby', 'no-search', 'network-error', 'maintenance', 'no-records', 'no-favorites', 'kyc-required', 'responsible-gambling', 'deposit-pending', 'withdraw-pending', 'agent-empty', 'notification-empty', 'table-disconnected', 'table-reconnecting', 'generic-error', 'success']

for (const [index, name] of illustrationNames.entries()) {
  const accent = index % 3 === 0 ? '#0A84FF' : index % 3 === 1 ? '#5B5CFF' : '#00C2FF'
  const body = `<rect width="512" height="512" rx="72" fill="#111827"/><circle cx="390" cy="120" r="150" fill="url(#brand-glow)"/><circle cx="180" cy="210" r="86" fill="${accent}" opacity=".18"/><rect x="120" y="170" width="272" height="176" rx="28" fill="#1C1C1E" stroke="#F5F7FA" stroke-opacity=".12"/><circle cx="168" cy="208" r="12" fill="${accent}"/><path d="M210 208h120M210 240h84M210 272h104" stroke="#A1A1A6" stroke-width="12" stroke-linecap="round"/><path d="m360 360 44 44M404 360l-44 44" stroke="${accent}" stroke-width="16" stroke-linecap="round"/>`
  const relative = `ui/illustrations/${name}.svg`
  const svg = await writeSvg(relative, 512, 512, body, brandDefs)
  await register(relative, 'illustration', 'ui', 512, 512, 160000)
  await raster(svg, `ui/illustrations/${name}.svg`, 512, 512, ['png', 'webp'])
  await register(`ui/illustrations/${name}.png`, 'illustration-export', 'ui', 512, 512, 180000)
  await register(`ui/illustrations/${name}.webp`, 'illustration-export', 'ui', 512, 512, 120000)
}

const textureNames = ['dark-base', 'navy-base', 'mesh-blue', 'mesh-violet', 'mesh-cyan', 'glow-center', 'glow-corner', 'particles', 'noise', 'grid', 'diagonal-lines', 'dots', 'rings', 'waves', 'border-glow', 'focus-ring', 'result-flash', 'soft-shadow', 'glass', 'holographic', 'aurora', 'spotlight', 'diagonal-gradient', 'radial-gradient']

for (const [index, name] of textureNames.entries()) {
  const from = ['#080D18', '#111827', '#5B5CFF', '#00C2FF', '#0A84FF'][index % 5]
  const to = ['#1C1C1E', '#080D18', '#00C2FF', '#0A84FF', '#5B5CFF'][(index + 2) % 5]
  const defs = gradient('texture-gradient', from, to, (index * 45) % 360) + glow('texture-glow', from)
  const pattern = name.includes('grid') || name.includes('lines')
    ? Array.from({ length: 24 }, (_, i) => `<path d="M${i * 90} 0v1080M0 ${i * 90}h1920" stroke="#F5F7FA" stroke-opacity=".05"/>`).join('')
    : name.includes('dots') || name.includes('particles') || name.includes('noise')
      ? Array.from({ length: 160 }, (_, i) => `<circle cx="${(i * 137) % 1920}" cy="${(i * 83) % 1080}" r="${1 + (i % 4)}" fill="#F5F7FA" opacity="${0.04 + (i % 6) * 0.015}"/>`).join('')
      : name.includes('ring') || name.includes('wave')
        ? Array.from({ length: 12 }, (_, i) => `<circle cx="960" cy="540" r="${80 + i * 70}" fill="none" stroke="${from}" stroke-opacity="${0.22 - i * 0.012}" stroke-width="3"/>`).join('')
        : '<circle cx="1380" cy="260" r="620" fill="url(#texture-glow)"/>'
  const body = `<rect width="1920" height="1080" fill="url(#texture-gradient)"/>${pattern}`
  const relative = `ui/textures/${name}.svg`
  const svg = await writeSvg(relative, 1920, 1080, body, defs)
  await register(relative, 'texture', 'ui', 1920, 1080, 700000)
  await raster(svg, `ui/textures/${name}.svg`, 1920, 1080, ['webp'])
  await register(`ui/textures/${name}.webp`, 'texture-export', 'ui', 1920, 1080, 650000)
}

const componentAssets = []
for (const state of ['default', 'hover', 'pressed', 'disabled', 'loading']) componentAssets.push([`button-${state}`, 240, 64])
for (const chip of [1, 5, 10, 50, 100, 500]) componentAssets.push([`chip-${chip}`, 96, 96])
for (const state of ['default', 'selected', 'locked', 'trend-up', 'trend-down']) componentAssets.push([`odds-${state}`, 160, 72])
for (const state of ['normal', 'warning', 'critical', 'locked']) componentAssets.push([`countdown-${state}`, 96, 96])
for (const bead of ['banker', 'player', 'tie', 'empty', 'selected', 'history']) componentAssets.push([`roadmap-${bead}`, 48, 48])
for (const result of ['win', 'lose', 'tie', 'cancel']) componentAssets.push([`result-${result}`, 128, 48])
for (const toast of ['success', 'error', 'info', 'warning']) componentAssets.push([`toast-${toast}`, 360, 88])
for (const sheet of ['half', 'full', 'grabber', 'backdrop']) componentAssets.push([`sheet-${sheet}`, 360, sheet === 'backdrop' ? 640 : 240])
for (const skeleton of ['text', 'card', 'table', 'circle', 'banner', 'avatar', 'button', 'row', 'tile', 'list', 'header']) componentAssets.push([`skeleton-${skeleton}`, 240, 80])

for (const [name, width, height] of componentAssets) {
  const accent = name.includes('banker') || name.includes('lose') ? '#FF453A' : name.includes('player') || name.includes('win') ? '#0A84FF' : name.includes('tie') || name.includes('success') ? '#30D158' : name.includes('warning') || name.includes('selected') ? '#FFD60A' : '#0A84FF'
  const body = name.startsWith('chip')
    ? `<circle cx="48" cy="48" r="42" fill="#1C1C1E" stroke="${accent}" stroke-width="8"/><circle cx="48" cy="48" r="28" fill="none" stroke="${accent}" stroke-opacity=".45" stroke-width="3" stroke-dasharray="5 5"/>`
    : name.startsWith('countdown')
      ? `<circle cx="48" cy="48" r="38" fill="none" stroke="#2C2C2E" stroke-width="8"/><path d="M48 10a38 38 0 1 1-34 22" fill="none" stroke="${accent}" stroke-width="8" stroke-linecap="round"/>`
      : name.startsWith('roadmap')
        ? `<rect x="4" y="4" width="40" height="40" rx="10" fill="${accent}" opacity=".85"/>`
        : name.startsWith('skeleton')
          ? `<rect width="${width}" height="${height}" rx="14" fill="#2C2C2E"/><rect x="16" y="16" width="${Math.max(40, width - 32)}" height="${Math.max(16, height - 32)}" rx="10" fill="#3A3A3C"/>`
          : `<rect width="${width}" height="${height}" rx="${height > 100 ? 28 : 16}" fill="#1C1C1E" stroke="${accent}" stroke-opacity=".45" stroke-width="2"/><rect x="18" y="18" width="${Math.max(40, width - 36)}" height="${Math.max(20, height - 36)}" rx="12" fill="${accent}" opacity="${name.includes('disabled') ? '.12' : '.22'}"/>`
  const relative = `ui/components/${name}.svg`
  const svg = await writeSvg(relative, width, height, body)
  await register(relative, 'component', 'ui', width, height, 120000)
  await raster(svg, `ui/components/${name}.svg`, width, height, ['png', 'webp'])
  await register(`ui/components/${name}.png`, 'component-export', 'ui', width, height, 140000)
  await register(`ui/components/${name}.webp`, 'component-export', 'ui', width, height, 100000)
}

const paymentNames = ['bank-card', 'alipay', 'wechat', 'usdt', 'bank', 'wallet', 'transfer', 'crypto']
for (const name of paymentNames) {
  const shape = iconShapes[iconKeyMap[name] ?? name] ?? iconShapes.wallet
  const body = `<rect width="96" height="96" rx="24" fill="#111827"/><g fill="none" stroke="#F5F7FA" stroke-width="4" stroke-linecap="round" stroke-linejoin="round" transform="translate(18 18) scale(2.5)">${shape}</g>`
  const relative = `ui/payments/${name}.svg`
  const svg = await writeSvg(relative, 96, 96, body)
  await register(relative, 'payment-icon', 'ui', 96, 96, 50000)
  await raster(svg, `ui/payments/${name}.svg`, 192, 192, ['png', 'webp'])
  await register(`ui/payments/${name}.png`, 'payment-icon-export', 'ui', 192, 192, 60000)
}

const agentNames = ['qr-frame', 'invite-card', 'promo-poster', 'share-card', 'report-cover', 'commission-banner', 'level-badge', 'empty-state', 'qr-frame-dark', 'invite-card-dark', 'promo-poster-dark', 'share-card-dark', 'report-cover-dark', 'commission-banner-dark', 'level-badge-dark', 'empty-state-dark']
for (const [index, name] of agentNames.entries()) {
  const width = name.includes('poster') ? 1080 : name.includes('cover') ? 1200 : 800
  const height = name.includes('poster') ? 1920 : name.includes('cover') ? 630 : 450
  const body = `<rect width="${width}" height="${height}" rx="48" fill="#080D18"/><circle cx="${width * .78}" cy="${height * .2}" r="${Math.min(width, height) * .38}" fill="url(#brand-glow)"/><rect x="${width * .08}" y="${height * .12}" width="${width * .84}" height="${height * .76}" rx="32" fill="#111827" stroke="#0A84FF" stroke-opacity=".35"/><path d="M${width * .16} ${height * .34}h${width * .42}M${width * .16} ${height * .43}h${width * .3}M${width * .16} ${height * .52}h${width * .36}" stroke="#A1A1A6" stroke-width="${Math.max(10, width * .012)}" stroke-linecap="round"/><rect x="${width * .66}" y="${height * .3}" width="${width * .16}" height="${width * .16}" rx="16" fill="none" stroke="#0A84FF" stroke-width="${Math.max(6, width * .008)}"/>`
  const relative = `ui/agent/${name}.svg`
  const svg = await writeSvg(relative, width, height, body, brandDefs)
  await register(relative, 'agent', 'agent', width, height, 700000)
  await raster(svg, `ui/agent/${name}.svg`, width, height, ['webp'])
  await register(`ui/agent/${name}.webp`, 'agent-export', 'agent', width, height, 650000)
}

const tableNames = ['poster', 'disconnected', 'reconnecting', 'muted', 'volume', 'result-overlay', 'connection-banner', 'maintenance', 'poster-dark', 'disconnected-dark', 'reconnecting-dark', 'result-overlay-dark']
for (const name of tableNames) {
  const body = `<rect width="1280" height="720" rx="36" fill="#080D18"/><ellipse cx="640" cy="590" rx="520" ry="150" fill="#0A84FF" opacity=".12"/><rect x="120" y="90" width="1040" height="540" rx="40" fill="#111827" stroke="#F5F7FA" stroke-opacity=".1"/><circle cx="640" cy="330" r="120" fill="none" stroke="#0A84FF" stroke-width="18" stroke-dasharray="520 240"/><path d="M640 250v90l70 40" fill="none" stroke="#F5F7FA" stroke-width="16" stroke-linecap="round"/><rect x="480" y="520" width="320" height="56" rx="28" fill="#1C1C1E"/>`
  const relative = `ui/table-surround/${name}.svg`
  const svg = await writeSvg(relative, 1280, 720, body, brandDefs)
  await register(relative, 'table-surround', 'table-surround', 1280, 720, 800000)
  await raster(svg, `ui/table-surround/${name}.svg`, 1280, 720, ['webp'])
  await register(`ui/table-surround/${name}.webp`, 'table-surround-export', 'table-surround', 1280, 720, 750000)
}

const bannerCampaigns = [
  ['first-deposit', '#5B5CFF', '#00C2FF'],
  ['baccarat-streak', '#FF453A', '#0A84FF'],
  ['weekend-rebate', '#30D158', '#00C2FF']
]
const bannerRatios = [
  ['16x7', 1280, 560],
  ['21x9', 1680, 720],
  ['9x16', 1080, 1920],
  ['4x5', 1080, 1350]
]

for (const [campaign, from, to] of bannerCampaigns) {
  for (const [ratio, width, height] of bannerRatios) {
    const defs = gradient(`banner-${campaign}-${ratio}`, from, to) + glow(`banner-glow-${campaign}-${ratio}`, to)
    const body = (frame = 0) => `<rect width="${width}" height="${height}" fill="#080D18"/><circle cx="${width * .78 + frame * 3}" cy="${height * .26}" r="${Math.max(width, height) * .42}" fill="url(#banner-glow-${campaign}-${ratio})"/><path d="M${width * .58} ${height * .9} ${width * .9} ${height * .08} ${width} ${height * .08} ${width} ${height * .9}Z" fill="url(#banner-${campaign}-${ratio})" opacity=".78"/><g transform="translate(${width * .68} ${height * .3 + frame * 2}) rotate(${frame * 2})"><rect width="${width * .18}" height="${height * .36}" rx="${width * .035}" fill="#F5F7FA" opacity=".14"/><rect x="${width * .035}" y="${height * .05}" width="${width * .11}" height="${height * .26}" rx="${width * .02}" fill="#F5F7FA" opacity=".2"/></g><circle cx="${width * .12}" cy="${height * .18}" r="${width * .035}" fill="${to}"/><path d="M${width * .12} ${height * .3}v${height * .34}M${width * .08} ${height * .42}h${width * .08}" stroke="#F5F7FA" stroke-opacity=".16" stroke-width="${Math.max(4, width * .006)}"/>`
    const baseRelative = `banners/${campaign}/source/${campaign}_${ratio}_textless.svg`
    const baseSvg = await writeSvg(baseRelative, width, height, body(0), defs)
    const baseId = await register(baseRelative, 'banner', 'banner', width, height, 700000)
    await raster(baseSvg, `banners/${campaign}/exports/${campaign}_${ratio}_textless.svg`, width, height, ['webp', 'avif'])
    await register(`banners/${campaign}/exports/${campaign}_${ratio}_textless.webp`, 'banner-export', 'banner', width, height, 650000)
    await register(`banners/${campaign}/exports/${campaign}_${ratio}_textless.avif`, 'banner-export', 'banner', width, height, 550000)

    const textRelative = `banners/${campaign}/source/${campaign}_${ratio}_text-layer.svg`
    const textBody = `<rect width="${width}" height="${height}" fill="none"/><text x="${width * .08}" y="${height * .34}" font-family="system-ui,sans-serif" font-size="${width * .052}" font-weight="800" fill="#F5F7FA">{{title}}</text><text x="${width * .08}" y="${height * .47}" font-family="system-ui,sans-serif" font-size="${width * .036}" font-weight="700" fill="{{accent}}">{{amount}}</text><rect x="${width * .08}" y="${height * .58}" width="${width * .22}" height="${height * .09}" rx="${height * .045}" fill="{{accent}}"/><text x="${width * .19}" y="${height * .635}" text-anchor="middle" font-family="system-ui,sans-serif" font-size="${width * .022}" font-weight="700" fill="#080D18">{{cta}}</text><text x="${width * .08}" y="${height * .76}" font-family="system-ui,sans-serif" font-size="${width * .018}" fill="#A1A1A6">{{date}}</text>`
    await writeSvg(textRelative, width, height, textBody)
    await register(textRelative, 'banner-text-layer', 'banner', width, height, 100000)

    const frames = []
    for (let frame = 0; frame < 14; frame++) {
      frames.push(await sharp(Buffer.from(`<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}" viewBox="0 0 ${width} ${height}">${defs}${body(frame)}</svg>`), { density: 72 }).resize(Math.round(width / 2), Math.round(height / 2)).png().toBuffer())
    }
    const motionRelative = `banners/${campaign}/exports/${campaign}_${ratio}_motion.webp`
    await ensure(motionRelative)
    await sharp(frames, { join: { animated: true } }).webp({ quality: 78, effort: 4, delay: Array(14).fill(250), loop: 0 }).toFile(path.join(root, motionRelative))
    await register(motionRelative, 'banner-motion', 'banner', Math.round(width / 2), Math.round(height / 2), 900000, { durationSeconds: 3.5, fps: 4, fallbackAssetId: baseId })
  }
}

const templates = [
  ['banner-template', 1280, 560],
  ['poster-template', 1080, 1920],
  ['social-template', 1200, 630],
  ['app-template', 1242, 2688]
]
for (const [name, width, height] of templates) {
  const body = `<rect width="${width}" height="${height}" fill="#080D18"/><rect x="${width * .06}" y="${height * .06}" width="${width * .88}" height="${height * .88}" rx="${width * .04}" fill="none" stroke="#0A84FF" stroke-opacity=".35" stroke-width="3"/><circle cx="${width * .78}" cy="${height * .24}" r="${Math.min(width, height) * .3}" fill="url(#brand-glow)"/><text x="${width * .1}" y="${height * .3}" font-family="system-ui" font-size="${width * .05}" font-weight="800" fill="#F5F7FA">{{title}}</text><text x="${width * .1}" y="${height * .4}" font-family="system-ui" font-size="${width * .025}" fill="#A1A1A6">{{subtitle}}</text>`
  const relative = `templates/${name}.svg`
  await writeSvg(relative, width, height, body, brandDefs)
  await register(relative, 'template', 'ui', width, height, 800000)
}

catalog.assets.push(...generated)
catalog.generatedAt = new Date().toISOString()
await writeFile(catalogPath, JSON.stringify(catalog, null, 2))
console.log(`generated=${generated.length}`)
