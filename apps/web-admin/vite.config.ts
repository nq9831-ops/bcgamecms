import react from '@vitejs/plugin-react'
import { defineConfig } from 'vitest/config'

const adminTarget = process.env.VITE_ADMIN_API_BASE || 'http://127.0.0.1:8085'

export default defineConfig({
  plugins: [react()],
  server: {
    port: 5174,
    strictPort: true,
    proxy: {
      '/admin-api': {
        target: adminTarget,
        changeOrigin: true,
        rewrite: (path) => path.replace(/^\/admin-api/, ''),
      },
    },
  },
  test: {
    environment: 'jsdom',
    setupFiles: './src/test/setup.ts',
    restoreMocks: true,
  },
})
