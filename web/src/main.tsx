import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider } from '@tanstack/react-router'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { makeRouter } from './app'
import { dropApiCache } from './session'
import './styles.css'

const root = document.getElementById('root')
if (!root) throw new Error('앱을 시작할 수 없습니다.')

void dropApiCache()

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 30_000,
      gcTime: 30 * 60_000,
    },
  },
})

createRoot(root).render(<StrictMode>
  <QueryClientProvider client={queryClient}>
    <RouterProvider router={makeRouter()} />
  </QueryClientProvider>
</StrictMode>)
