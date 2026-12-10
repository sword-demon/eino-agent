/// <reference types="vitest/config" />
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import { mermaidBundle } from './mermaid-bundle'

// The Go server owns /api, /healthz and /metrics. Proxying them keeps the
// browser same-origin, so the backend needs no CORS configuration, and the SSE
// stream stays unbuffered (Vite streams proxy responses as they arrive).
const backend = 'http://127.0.0.1:8088'

export default defineConfig({
  plugins: [react(), mermaidBundle()],
  build: { rolldownOptions: { input: { main: 'index.html', mermaid: 'mermaid.html' } } },
  server: {
    port: 5173,
    strictPort: true,
    // Retain Vite's default CORS policy; sandbox uses a classic bundle,
    // never arbitrary null-origin module access.
    proxy: {
      '/api': { target: backend, changeOrigin: true },
      '/healthz': { target: backend, changeOrigin: true },
      '/metrics': { target: backend, changeOrigin: true },
    },
  },
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: ['./src/test/setup.ts'],
    css: false,
    restoreMocks: true,
  },
})