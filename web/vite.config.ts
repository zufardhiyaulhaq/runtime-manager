import path from 'node:path'
import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vitest/config'

// The build goes into the Go package, which embeds it with the "ui" tag.
export default defineConfig({
  base: '/',
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: { '@': path.resolve(import.meta.dirname, 'src') },
  },
  build: {
    outDir: '../internal/ui/dist',
    emptyOutDir: true,
  },
  server: {
    port: 5173,
    // In dev the API is the Go server. Set external_url to
    // http://localhost:5173, or the server refuses a login from this page.
    proxy: {
      '/v1': 'http://localhost:8080',
      '/auth': 'http://localhost:8080',
    },
  },
  test: {
    environment: 'jsdom',
    setupFiles: ['./src/test-setup.ts'],
    globals: false,
    include: ['src/**/*.test.{ts,tsx}'],
    // web/e2e holds the Playwright specs; Playwright runs them, not Vitest.
    exclude: ['e2e/**', 'node_modules/**'],
  },
})
