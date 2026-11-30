/// <reference types="node" />
import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import themeSource from './theme.json'

type ColorPair = { light: string; dark: string }
type TokenTheme = {
  color: {
    bg: Record<'base' | 'surface' | 'surface-2' | 'sidebar', ColorPair>
    text: Record<string, ColorPair>
    separator: ColorPair
    accent: ColorPair
    success: ColorPair
    warning: ColorPair
    danger: ColorPair
    info: ColorPair
    on: Record<string, ColorPair>
  }
}

const theme = themeSource as TokenTheme
const css = readFileSync('src/styles/tokens.css', 'utf8')
const rootBlock = css.match(/:root\s*\{([^}]*)\}/)?.[1] ?? ''
const darkBlock = css.match(/\[data-theme="dark"\]\s*\{([^}]*)\}/)?.[1] ?? ''

function variables(block: string): Map<string, string> {
  return new Map(Array.from(block.matchAll(/(--[\w-]+):\s*([^;]+);/g), (match) => [match[1] ?? '', match[2] ?? '']))
}

function normalize(value: string): string {
  return value.trim().toLowerCase().replace(/\s+/g, '')
}

function rgb(hex: string): [number, number, number] {
  const value = hex.replace('#', '')
  return [0, 2, 4].map((offset) => Number.parseInt(value.slice(offset, offset + 2), 16)) as [number, number, number]
}

function luminance(hex: string): number {
  const channels = rgb(hex).map((channel) => {
    const value = channel / 255
    return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4
  })
  return channels[0]! * 0.2126 + channels[1]! * 0.7152 + channels[2]! * 0.0722
}

function contrast(foreground: string, background: string): number {
  const a = luminance(foreground)
  const b = luminance(background)
  return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05)
}

function tint(fill: string, background: string): string {
  const fillRgb = rgb(fill)
  const backgroundRgb = rgb(background)
  return `#${fillRgb.map((channel, index) => Math.round(channel * 0.15 + backgroundRgb[index]! * 0.85).toString(16).padStart(2, '0')).join('')}`
}

const semanticNames = ['accent', 'success', 'warning', 'danger', 'info'] as const
const textNames = ['primary', 'secondary', 'tertiary', ...semanticNames] as const

describe('H5 design tokens', () => {
  it('theme.json 与 tokens.css 的原始变量逐项一致', () => {
    const light = variables(rootBlock)
    const dark = variables(darkBlock)
    const mappings: Array<[string, ColorPair]> = [
      ['--bg-base', theme.color.bg.base],
      ['--bg-surface', theme.color.bg.surface],
      ['--bg-surface-2', theme.color.bg['surface-2']],
      ['--bg-sidebar', theme.color.bg.sidebar],
      ['--text-primary', theme.color.text.primary!],
      ['--text-secondary', theme.color.text.secondary!],
      ['--text-tertiary', theme.color.text.tertiary!],
      ['--separator', theme.color.separator],
      ['--accent', theme.color.accent],
      ['--success', theme.color.success],
      ['--warning', theme.color.warning],
      ['--danger', theme.color.danger],
      ['--info', theme.color.info],
    ]
    for (const name of semanticNames) {
      mappings.push([`--text-${name}`, theme.color.text[name]!])
    }
    for (const name of ['accent', 'danger'] as const) {
      mappings.push([`--on-${name}`, theme.color.on[name]!])
    }

    for (const [name, pair] of mappings) {
      expect(pair, `${name} 必须在 theme.json 定义`).toBeDefined()
      expect(normalize(light.get(name) ?? ''), `${name} light`).toBe(normalize(pair.light))
      expect(normalize(dark.get(name) ?? ''), `${name} dark`).toBe(normalize(pair.dark))
    }
  })

  it.each(['light', 'dark'] as const)('%s 主题的语义文字在三种表面上达到 WCAG AA', (mode) => {
    for (const name of textNames) {
      const foreground = theme.color.text[name]
      expect(foreground, `${name} 文字色缺失`).toBeDefined()
      for (const surface of ['base', 'surface', 'surface-2'] as const) {
        const ratio = contrast(foreground![mode], theme.color.bg[surface][mode])
        expect(ratio, `${mode}/${name}/${surface}: ${ratio.toFixed(2)}:1`).toBeGreaterThanOrEqual(4.5)
      }
      const fill = semanticNames.includes(name as typeof semanticNames[number])
        ? theme.color[name as typeof semanticNames[number]][mode]
        : null
      if (fill) {
        const ratio = contrast(foreground![mode], tint(fill, theme.color.bg.surface[mode]))
        expect(ratio, `${mode}/${name}/15% tint: ${ratio.toFixed(2)}:1`).toBeGreaterThanOrEqual(4.5)
      }
    }
  })

  it.each(['light', 'dark'] as const)('%s 主题的实色按钮保留可读的前景文字', (mode) => {
    for (const name of ['accent', 'danger'] as const) {
      const foreground = theme.color.on[name]
      expect(foreground, `${name} 前景色缺失`).toBeDefined()
      expect(contrast(foreground![mode], theme.color[name][mode])).toBeGreaterThanOrEqual(4.5)
    }
  })

  it('Tailwind 映射明确区分填充色与文字色', () => {
    for (const name of semanticNames) {
      expect(css).toMatch(new RegExp(`--color-${name}:\\s*var\\(--${name}\\)`))
      expect(css).toMatch(new RegExp(`--color-${name}-text:\\s*var\\(--text-${name}\\)`))
      expect(theme.color.text[name]).not.toEqual(theme.color[name])
    }
    expect(css).toMatch(/--color-on-accent:\s*var\(--on-accent\)/)
    expect(css).toMatch(/--color-on-danger:\s*var\(--on-danger\)/)
  })

  it('组件和页面文字不再直接复用填充色工具类', () => {
    const sources = import.meta.glob('../{components,features}/**/*.tsx', {
      eager: true,
      import: 'default',
      query: '?raw',
    }) as Record<string, string>
    for (const [path, source] of Object.entries(sources)) {
      if (path.endsWith('.test.tsx')) continue
      expect(source, path).not.toMatch(/\btext-(?:accent|success|warning|danger|info)(?!-text)\b/)
    }
  })
})
