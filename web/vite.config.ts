import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { VitePWA } from 'vite-plugin-pwa'
import { defineConfig } from 'vitest/config'

export default defineConfig(({ mode }) => ({
  plugins: [tailwindcss(), react(), mode !== 'test' && VitePWA({
    registerType: 'autoUpdate',
    manifest: {
      id: '/',
      name: 'my-library',
      short_name: 'my-library',
      description: '영화, 유튜브, 책을 모아 보는 나의 보관함.',
      lang: 'ko',
      start_url: '/',
      display: 'standalone',
      theme_color: '#0b0b0e',
      background_color: '#0b0b0e',
      icons: [
        { src: '/icons/library-192.png', sizes: '192x192', type: 'image/png' },
        { src: '/icons/library-512.png', sizes: '512x512', type: 'image/png', purpose: 'any maskable' },
      ],
    },
    workbox: {
      globPatterns: ['**/*.{html,js,css,woff2,svg,png,webmanifest}'],
      globIgnores: ['dev-seed/**'],
      // Personal replies (API, artwork, exports) never go into a shared cache; only the app shell is precached.
      navigateFallbackDenylist: [/^\/(?:api|healthz|openapi|docs|schemas)(?:[/.]|$)/],
      cleanupOutdatedCaches: true,
    },
  })],
  server: {
    port: 5173,
    strictPort: true,
    proxy: { '/api': 'http://127.0.0.1:8080' },
  },
  test: { environment: 'jsdom' },
}))
