// @vitest-environment node
import { describe, expect, it } from 'vitest'
import { createPrecacheManifest, pwaPrecacheManifest } from './pwa-pre-cache.ts'

const BUNDLE = {
  'assets/index-entry.js': { type: 'chunk', fileName: 'assets/index-entry.js' },
  'assets/index-entry.css': { type: 'asset', fileName: 'assets/index-entry.css' },
  'assets/lobby-lazy.js': { type: 'chunk', fileName: 'assets/lobby-lazy.js' },
  'assets/index-entry.js.map': { type: 'asset', fileName: 'assets/index-entry.js.map' },
  'images/cover.webp': { type: 'asset', fileName: 'images/cover.webp' },
  'sw.js': { type: 'asset', fileName: 'sw.js' },
}

describe('production PWA precache manifest', () => {
  it('includes the HTML shell, public PWA resources and built JS/CSS', () => {
    const manifest = createPrecacheManifest(BUNDLE)

    expect(manifest.cacheName).toMatch(/^bcgame-static-[a-f0-9]{12}$/)
    expect(manifest.precache).toEqual([
      '/',
      '/favicon.svg',
      '/manifest.webmanifest',
      '/icons/icon-192.png',
      '/icons/icon-512.png',
      '/assets/index-entry.css',
      '/assets/index-entry.js',
      '/assets/lobby-lazy.js',
    ])
  })

  it('changes the cache version when the built asset names change', () => {
    const first = createPrecacheManifest(BUNDLE)
    const second = createPrecacheManifest({
      ...BUNDLE,
      'assets/index-entry.js': { type: 'chunk', fileName: 'assets/index-next.js' },
    })

    expect(second.cacheName).not.toBe(first.cacheName)
  })

  it('emits the generated manifest as a build asset', async () => {
    const plugin = pwaPrecacheManifest()
    if (typeof plugin.generateBundle !== 'function') throw new Error('Missing generateBundle hook')
    const emitted: Array<{ type: string; fileName: string; source: string }> = []

    await plugin.generateBundle.call(
      { emitFile: (asset: { type: string; fileName: string; source: string }) => emitted.push(asset) } as never,
      {} as never,
      BUNDLE as never,
      false,
    )

    expect(emitted).toHaveLength(1)
    expect(emitted[0]).toMatchObject({ type: 'asset', fileName: 'precache-manifest.json' })
    const manifest = JSON.parse(emitted[0]!.source)
    expect(manifest.precache).toContain('/assets/index-entry.js')
    expect(manifest.precache).toContain('/assets/index-entry.css')
  })
})
