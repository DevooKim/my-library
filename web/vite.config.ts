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
      // Only app shell is precached; authenticated content-addressed images use runtime CacheFirst and are cleared on sign-out.
      navigateFallbackDenylist: [/^\/(?:api|healthz|openapi|docs|schemas)(?:[/.]|$)/],
      cleanupOutdatedCaches: true,
      runtimeCaching: [
        {
          urlPattern: ({ url, request }) => request.method === 'GET' && url.pathname.startsWith('/api/images/'),
          handler: 'CacheFirst',
          options: {
            cacheName: 'library-images',
            cacheableResponse: { statuses: [200] },
            expiration: { maxEntries: 600, maxAgeSeconds: 60 * 60 * 24 * 90, purgeOnQuotaError: true },
          },
        },
        {
          // Search previews: posters, book covers and video stills.
          urlPattern: ({ url, request }) => request.method === 'GET' && /^\/api\/catalog\/(?:posters|covers|videos)\//.test(url.pathname),
          handler: 'CacheFirst',
          options: {
            cacheName: 'library-catalog-posters',
            cacheableResponse: { statuses: [200] },
            expiration: { maxEntries: 300, maxAgeSeconds: 60 * 60 * 24 * 14, purgeOnQuotaError: true },
          },
        },
      ],
    },
  })],
  server: {
    port: 5173,
    strictPort: true,
    proxy: { '/api': 'http://127.0.0.1:8080' },
  },
  test: { environment: 'jsdom' },
}))
