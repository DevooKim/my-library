import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { makeRouter } from './app'
import type { SeriesResult, Settings, Work } from './api'

const work1: Work = {
  id: 'w-s1', type: 'tv', source: 'tmdb', title: '기묘한 이야기 시즌 1', creators: [], color: '#334455',
  seriesKey: 'tv:1399', seriesTitle: '기묘한 이야기',
  status: 'done', rating: 9, review: null, platform: null, startedAt: null, finishedAt: '2026-12-01',
  updatedAt: '2026-12-01T00:00:00Z',
}
const work2: Work = {
  id: 'w-s2', type: 'tv', source: 'tmdb', title: '기묘한 이야기 시즌 2', creators: [], color: '#334455',
  seriesKey: 'tv:1399', seriesTitle: '기묘한 이야기',
  status: 'wishlist', rating: 7, review: null, platform: null, startedAt: null, finishedAt: null,
  updatedAt: '2026-12-02T00:00:00Z',
}
const other1: Work = {
  id: 'w-o1', type: 'tv', source: 'tmdb', title: '오징어 게임 시즌 1', creators: [], color: '#223344',
  seriesKey: 'tv:93405', seriesTitle: '오징어 게임',
  status: 'done', rating: 10, review: null, platform: null, startedAt: null, finishedAt: '2026-12-03',
  updatedAt: '2026-12-03T00:00:00Z',
}
const other2: Work = {
  id: 'w-o2', type: 'tv', source: 'tmdb', title: '오징어 게임 시즌 2', creators: [], color: '#223344',
  seriesKey: 'tv:93405', seriesTitle: '오징어 게임',
  status: 'done', rating: 8, review: null, platform: null, startedAt: null, finishedAt: '2026-12-04',
  updatedAt: '2026-12-04T00:00:00Z',
}

let works: Work[]
let settings: Settings
let batchCalls: unknown[]

async function mockServer(input: Parameters<typeof fetch>[0], init?: RequestInit) {
  const req = input instanceof Request ? input : new Request(input, init)
  const url = new URL(req.url)
  const path = url.pathname
  if (path === '/api/auth/session') return Response.json({ authenticated: true })
  if (path === '/api/settings' && req.method === 'GET') return Response.json(settings)
  if (path === '/api/settings' && req.method === 'PATCH') {
    const patch = await req.json() as Partial<Settings>
    settings = { ...settings, ...patch }
    return Response.json(settings)
  }
  if (path === '/api/series/groups' && req.method === 'PUT') {
    const body = await req.json() as { seriesKey: string }
    if (!settings.groupedSeries.includes(body.seriesKey)) {
      settings = { ...settings, groupedSeries: [...settings.groupedSeries, body.seriesKey] }
    }
    return Response.json({ groupedSeries: settings.groupedSeries })
  }
  if (path.startsWith('/api/series/groups/') && req.method === 'DELETE') {
    const key = decodeURIComponent(path.slice('/api/series/groups/'.length))
    settings = { ...settings, groupedSeries: settings.groupedSeries.filter((k) => k !== key) }
    return Response.json({ groupedSeries: settings.groupedSeries })
  }
  if (path === '/api/platforms') return Response.json({ platforms: [] })
  if (path === '/api/works' && req.method === 'GET') return Response.json(works)
  if (path === '/api/works/w-s1') return Response.json(work1)
  if (path === '/api/works/w-s2') return Response.json(work2)
  if (path.endsWith('/rounds')) return Response.json({ rounds: [] })
  if (path === '/api/works/w-s1/series') {
    const saved2 = works.find((w) => w.id === 'w-s2')
    const body: SeriesResult = {
      seriesKey: 'tv:1399',
      title: '기묘한 이야기',
      grouped: settings.groupedSeries.includes('tv:1399'),
      items: [
        { type: 'tv', source: 'tmdb', sourceId: '1399-s1', title: '기묘한 이야기 시즌 1', releaseDate: '2016-07-15', workId: 'w-s1', status: 'done', rating: 9, current: true },
        { type: 'tv', source: 'tmdb', sourceId: '1399-s2', title: '기묘한 이야기 시즌 2', releaseDate: '2017-10-27', workId: saved2?.id, status: saved2?.status, current: false },
      ],
    }
    return Response.json(body)
  }
  if (path === '/api/works/w-s2/series') {
    const body: SeriesResult = {
      seriesKey: 'tv:1399',
      title: '기묘한 이야기',
      grouped: settings.groupedSeries.includes('tv:1399'),
      items: [
        { type: 'tv', source: 'tmdb', sourceId: '1399-s1', title: '기묘한 이야기 시즌 1', releaseDate: '2016-07-15', workId: 'w-s1', status: 'done', rating: 9, current: false },
        { type: 'tv', source: 'tmdb', sourceId: '1399-s2', title: '기묘한 이야기 시즌 2', releaseDate: '2017-10-27', workId: 'w-s2', status: 'wishlist', current: true },
      ],
    }
    return Response.json(body)
  }
  if (path === '/api/works/batch' && req.method === 'POST') {
    batchCalls.push(await req.json())
    if (!works.some((w) => w.id === 'w-s2')) works = [...works, work2]
    return Response.json({ works: [work2], createdCount: 1, skippedCount: 0, failedCount: 0 })
  }
  return Response.json({ status: 404 }, { status: 404 })
}

beforeEach(() => {
  works = [work1]
  settings = { libraryLayout: 'a', alwaysTitles: false, groupSeries: false, groupedSeries: [] }
  batchCalls = []
  vi.stubGlobal('fetch', vi.fn(mockServer))
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  vi.stubGlobal('scrollTo', vi.fn())
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

describe('시리즈물 연계 (MY-117)', () => {
  it('상세페이지에서 시리즈를 한번에 등록하고 다른 시리즈로 이동할 수 있다', async () => {
    const router = makeRouter(createMemoryHistory({ initialEntries: ['/works/w-s1'] }))
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)

    expect(await screen.findByRole('heading', { name: /기묘한 이야기 시리즈/ })).toBeTruthy()
    const batchBtn = screen.getByRole('button', { name: '나머지 1편 한번에 등록' })
    await userEvent.click(batchBtn)

    await waitFor(() => expect(batchCalls).toHaveLength(1))
    expect(batchCalls[0]).toEqual({
      status: 'wishlist',
      items: [{ type: 'tv', source: 'tmdb', sourceId: '1399-s2' }],
    })
    expect(await screen.findByText('1편을 등록했어요.')).toBeTruthy()

    await waitFor(() => {
      const link = screen.getByRole('link', { name: '기묘한 이야기 시즌 2' })
      expect(link.getAttribute('href')).toBe('/works/w-s2')
    })

    await userEvent.click(screen.getByRole('link', { name: '기묘한 이야기 시즌 2' }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/works/w-s2'))
    expect(await screen.findByRole('heading', { name: '기묘한 이야기 시즌 2' })).toBeTruthy()
  })

  it('상세페이지에서 특정 시리즈만 하나로 묶으면 보관함에서 그 시리즈만 합쳐지고 다른 시리즈는 유지된다', async () => {
    works = [work1, work2, other1, other2]
    const router = makeRouter(createMemoryHistory({ initialEntries: ['/works/w-s1'] }))
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)

    const groupBtn = await screen.findByRole('button', { name: '목록에서 하나로 묶기' })
    expect(groupBtn.getAttribute('aria-pressed')).toBe('false')

    await userEvent.click(groupBtn)
    expect(await screen.findByRole('button', { name: '하나로 묶여 있음' })).toBeTruthy()

    await userEvent.click(screen.getAllByRole('link', { name: '보관함' })[0]!)
    expect(await screen.findByText('3개 (총 4편)')).toBeTruthy()
    expect(screen.getByRole('link', { name: '기묘한 이야기' })).toBeTruthy()
    expect(screen.queryByRole('link', { name: '기묘한 이야기 시즌 1' })).toBeNull()
    expect(screen.getByRole('link', { name: '오징어 게임 시즌 1' })).toBeTruthy()
    expect(screen.getByRole('link', { name: '오징어 게임 시즌 2' })).toBeTruthy()
  })
})
