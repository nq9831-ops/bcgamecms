import { createHash } from 'node:crypto'
import type { Plugin } from 'vite'

type BundleOutput = { type: string; fileName: string }
export type PrecacheBundle = Record<string, BundleOutput>

const PUBLIC_PRECACHE = [
  '/',
  '/favicon.svg',
  '/manifest.webmanifest',
  '/icons/icon-192.png',
  '/icons/icon-512.png',
]

export function createPrecacheManifest(bundle: PrecacheBundle) {
  const buildAssets = Object.values(bundle)
    .filter((output) =>
      (output.type === 'asset' || output.type === 'chunk')
      && output.fileName.startsWith('assets/')
      && /\.(?:css|js)$/.test(output.fileName),
    )
    .map((output) => `/${output.fileName}`)
    .sort()
  const buildHash = createHash('sha256')
    .update(buildAssets.join('\n'))
    .digest('hex')
    .slice(0, 12)

  return {
    cacheName: `bcgame-static-${buildHash}`,
    precache: [...PUBLIC_PRECACHE, ...buildAssets],
  }
}

export function pwaPrecacheManifest(): Plugin {
  return {
    name: 'bcgame-pwa-pre-cache-manifest',
    apply: 'build',
    generateBundle(_options, bundle) {
      this.emitFile({
        type: 'asset',
        fileName: 'precache-manifest.json',
        source: `${JSON.stringify(createPrecacheManifest(bundle), null, 2)}\n`,
      })
    },
  }
}
