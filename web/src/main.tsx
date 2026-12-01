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

createRoot(root).render(<StrictMode>
  <QueryClientProvider client={new QueryClient()}>
    <RouterProvider router={makeRouter()} />
  </QueryClientProvider>
</StrictMode>)
