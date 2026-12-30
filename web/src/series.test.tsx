import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { cleanup, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { makeRouter } from './app'
import type { SeriesResult, SetSeriesGroupRequest, Settings, Work } from './api'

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
let groupCalls: SetSeriesGroupRequest[]
let failNextGroup: boolean

function leaveSeries(key: string) {
  works = works.map((w) => w.seriesKey === key ? { ...w, seriesKey: undefined, seriesTitle: undefined } : w)
}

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
    const body = await req.json() as SetSeriesGroupRequest
    groupCalls.push(body)
    if (failNextGroup) {
      failNextGroup = false
      return Response.json({ status: 500 }, { status: 500 })
    }
    // The list is the whole series: works left out of it leave.
    if (body.seriesKey.startsWith('manual:')) {
      leaveSeries(body.seriesKey)
      works = works.map((w) => body.workIds?.includes(w.id) ? { ...w, seriesKey: body.seriesKey, seriesTitle: body.title } : w)
    }
    if (!settings.groupedSeries.includes(body.seriesKey)) {
      settings = { ...settings, groupedSeries: [...settings.groupedSeries, body.seriesKey] }
    }
    return Response.json({ groupedSeries: settings.groupedSeries })
  }
  if (path.startsWith('/api/series/groups/') && req.method === 'DELETE') {
    const key = decodeURIComponent(path.slice('/api/series/groups/'.length))
    if (key.startsWith('manual:')) leaveSeries(key)
    settings = { ...settings, groupedSeries: settings.groupedSeries.filter((k) => k !== key) }
    return Response.json({ groupedSeries: settings.groupedSeries })
  }
  if (path === '/api/platforms') return Response.json({ platforms: [] })
  if (path === '/api/works' && req.method === 'GET') return Response.json(works)
  const work = works.find((w) => path === `/api/works/${w.id}`)
  if (work) return Response.json(work)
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
  groupCalls = []
  failNextGroup = false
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

describe('시리즈 직접 묶기', () => {
  function open(path: string) {
    const router = makeRouter(createMemoryHistory({ initialEntries: [path] }))
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
    return userEvent.setup()
  }
  const ticked = (dialog: HTMLElement) => within(dialog).getAllByRole<HTMLInputElement>('checkbox')
    .filter((box) => box.checked).map((box) => box.closest('label')?.querySelector('b')?.textContent)
  const closed = () => waitFor(() => expect(screen.queryByRole('dialog', { name: /시리즈/ })).toBeNull())

  it('작품을 골라 이름을 붙여 묶고, 구성을 바꾸고, 풀 수 있다', async () => {
    works = [work1, other1, other2]
    const user = open('/works/w-o1')
    await user.click(await screen.findByRole('button', { name: '시리즈 직접 묶기' }))
    let dialog = await screen.findByRole('dialog', { name: '시리즈 직접 묶기' })
    expect(ticked(dialog)).toEqual(['오징어 게임 시즌 1'])
    expect(within(dialog).getByRole<HTMLButtonElement>('button', { name: '두 편 이상 골라 주세요' }).disabled).toBe(true)

    // What is ticked in a search stays ticked, and in sight, after it.
    const search = within(dialog).getByRole('searchbox', { name: '작품 찾기' })
    await user.type(search, '기묘')
    expect(within(dialog).getAllByRole('checkbox')).toHaveLength(1)
    await user.click(within(dialog).getByRole('checkbox', { name: /기묘한 이야기 시즌 1/ }))
    await user.clear(search)
    expect(ticked(dialog)).toEqual(['기묘한 이야기 시즌 1', '오징어 게임 시즌 1'])

    const name = within(dialog).getByRole('textbox', { name: '시리즈 이름' })
    await user.clear(name)
    expect(within(dialog).getByRole('button', { name: '이름을 적어 주세요' })).toBeTruthy()
    await user.type(name, '겨울 정주행')
    failNextGroup = true
    await user.click(within(dialog).getByRole('button', { name: '2편 묶기' }))
    expect(await within(dialog).findByRole('alert')).toBeTruthy()
    await user.click(within(dialog).getByRole('button', { name: '2편 묶기' }))
    await closed()
    const made = groupCalls[1]!
    expect(made).toEqual({ seriesKey: expect.stringMatching(/^manual:[0-9a-f-]{32,36}$/), title: '겨울 정주행', workIds: ['w-o1', 'w-s1'] })
    // Trying again must not make a second series.
    expect(groupCalls[0]).toEqual(made)
    const section = screen.getByRole('region', { name: '겨울 정주행' })
    expect(within(section).getAllByRole('link').map((link) => link.getAttribute('href'))).toEqual(['/works/w-s1', '/works/w-o1'])

    await user.click(within(section).getByRole('button', { name: '시리즈 편집' }))
    dialog = await screen.findByRole('dialog', { name: '시리즈 편집' })
    await user.click(within(dialog).getByRole('checkbox', { name: /기묘한 이야기 시즌 1/ }))
    await user.click(within(dialog).getByRole('checkbox', { name: /오징어 게임 시즌 2/ }))
    await user.click(within(dialog).getByRole('button', { name: '2편 묶기' }))
    await closed()
    expect(groupCalls[2]).toEqual({ ...made, workIds: ['w-o1', 'w-o2'] })

    await user.click(screen.getByRole('button', { name: '시리즈 편집' }))
    dialog = await screen.findByRole('dialog', { name: '시리즈 편집' })
    await user.click(within(dialog).getByRole('button', { name: '묶음 풀기' }))
    expect(within(dialog).getByText(/작품과 기록은 그대로/)).toBeTruthy()
    expect(settings.groupedSeries).toHaveLength(1)
    await user.click(within(dialog).getByRole('button', { name: '묶음 풀기' }))
    await closed()
    expect(settings.groupedSeries).toHaveLength(0)
    expect(screen.getByRole('button', { name: '시리즈 직접 묶기' })).toBeTruthy()
  })

  it('이미 만든 묶음에 넣으면 있던 작품과 함께 저장하고, TMDB 시리즈의 묶기 버튼은 감춘다', async () => {
    const own = { seriesKey: 'manual:0b4ff1f4-5c1c-4b39-9a55-8f3e0c5b7f01', seriesTitle: '한국 드라마' }
    works = [work1, work2, { ...other1, ...own }, { ...other2, ...own }]
    settings = { ...settings, groupedSeries: [own.seriesKey] }
    const user = open('/works/w-s1')
    expect(await screen.findByRole('button', { name: '목록에서 하나로 묶기' })).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '시리즈 직접 묶기' }))
    const dialog = await screen.findByRole('dialog', { name: '시리즈 직접 묶기' })
    await user.selectOptions(within(dialog).getByRole('combobox', { name: '묶을 곳' }), '한국 드라마')
    expect(ticked(dialog)).toHaveLength(3)
    await user.click(within(dialog).getByRole('button', { name: '3편 묶기' }))
    await closed()
    expect(groupCalls).toEqual([{ seriesKey: own.seriesKey, title: '한국 드라마', workIds: ['w-s1', 'w-o1', 'w-o2'] }])
    expect(screen.getByRole('region', { name: '한국 드라마' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: '목록에서 하나로 묶기' })).toBeNull()

    await user.click(screen.getAllByRole('link', { name: '보관함' })[0]!)
    expect(await screen.findByText('2개 (총 4편)')).toBeTruthy()
    expect(screen.getByRole('link', { name: '한국 드라마' })).toBeTruthy()
    expect(screen.getByRole('link', { name: '기묘한 이야기 시즌 2' })).toBeTruthy()
  })
})
