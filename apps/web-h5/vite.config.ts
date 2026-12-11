import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import { configDefaults, defineConfig } from 'vitest/config'
import { pwaPrecacheManifest } from './pwa-pre-cache.ts'

// Dev-only same-origin proxy to the local gateway (127.0.0.1:8080).
// Set VITE_USE_MOCK=false to disable MSW; /v1, /healthz and /readyz then go
// through this proxy instead of the mock worker. VITE_DEV_PROXY_TARGET overrides
// the upstream in the shell that starts vite. server.proxy does not affect
// `vite build` or vitest (configured by `test` below).
const devProxyTarget = process.env.VITE_DEV_PROXY_TARGET ?? 'http://127.0.0.1:8080'

// https://vite.dev/config/
export default defineConfig({
  plugins: [react(), tailwindcss(), pwaPrecacheManifest()],
  server: {
    proxy: {
      '/v1': { target: devProxyTarget },
      '/healthz': { target: devProxyTarget },
      '/readyz': { target: devProxyTarget },
    },
  },
  test: {
    environment: 'jsdom',
    setupFiles: './src/test/setup.ts',
    exclude: [...configDefaults.exclude, 'tests/**'],
  },
})
