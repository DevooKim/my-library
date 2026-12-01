import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { makeRouter } from './app'
import type { Stats } from './api'
import { currentMonth, validStatsPeriod } from './stats'

function emptyStats(period: string): Stats {
  const year = period.length === 4
  const y = Number(period.slice(0, 4))
  const m = year ? 1 : Number(period.slice(5, 7))
  const days = new Date(y, m, 0).getDate()
  const pad = (n: number) => String(n).padStart(2, '0')
  return {
    period, unit: year ? 'year' : 'month', from: `${y}-${pad(m)}-01`, to: '', rounds: 0, works: 0, timeSec: 0, timeUnknown: 0, pages: 0, pagesUnknown: 0,
    byType: (['movie', 'tv', 'youtube', 'book'] as const).map((type) => ({ type, rounds: 0, works: 0, timeSec: 0, timeUnknown: 0, pages: 0, pagesUnknown: 0 })),
    trend: year ? Array.from({ length: 12 }, (_, i) => ({ bucket: `${y}-${pad(i + 1)}`, rounds: 0 }))
      : Array.from({ length: days }, (_, i) => ({ bucket: `${y}-${pad(m)}-${pad(i + 1)}`, rounds: 0 })),
    ratings: Array.from({ length: 10 }, (_, i) => ({ rating: i + 1, rounds: 0 })),
    unrated: 0, platforms: [], platformUnknown: 0, undatedAllTime: 0,
  }
}

function december(): Stats {
  const stats = emptyStats('2026-12')
  stats.rounds = 5
  stats.works = 4
  stats.timeSec = 3 * 3600 + 30 * 60 + 40
  stats.timeUnknown = 1
  stats.pages = 320
  stats.pagesUnknown = 1
  stats.byType[0] = { type: 'movie', rounds: 3, works: 2, timeSec: 3 * 3600 + 30 * 60 + 40, timeUnknown: 1, pages: 0, pagesUnknown: 0 }
  stats.byType[3] = { type: 'book', rounds: 2, works: 2, timeSec: 0, timeUnknown: 0, pages: 320, pagesUnknown: 1 }
  stats.trend[0] = { bucket: '2026-12-01', rounds: 2 }
  stats.trend[30] = { bucket: '2026-12-31', rounds: 3 }
  stats.ratings[8] = { rating: 9, rounds: 3 }
  stats.unrated = 2
  stats.platforms = [{ platform: '넷플릭스', rounds: 2 }]
  stats.platformUnknown = 1
  stats.undatedAllTime = 4
  return stats
}

const requests: string[] = []
const failures = { value: 0 }
let data: Record<string, Stats>

async function fetchStats(input: Parameters<typeof fetch>[0]) {
  const url = new URL(input instanceof Request ? input.url : String(input))
  if (url.pathname === '/api/auth/session') return Response.json({ authenticated: true })
  if (url.pathname === '/api/stats') {
    const period = url.searchParams.get('period') ?? ''
    requests.push(period)
    if (failures.value > 0) {
      failures.value -= 1
      return Response.json({ status: 500 }, { status: 500 })
    }
    return Response.json(data[period] ?? emptyStats(period))
  }
  return Response.json([])
}

beforeEach(() => {
  requests.length = 0
  failures.value = 0
  data = { '2026-12': december() }
  vi.stubGlobal('fetch', vi.fn(fetchStats))
  vi.stubGlobal('scrollTo', vi.fn())
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function open(path: string) {
  const router = makeRouter(createMemoryHistory({ initialEntries: [path] }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  return { router, user: userEvent.setup() }
}

describe('통계', () => {
  it('주 메뉴에서 열면 기기의 이번 달을 요청한다', async () => {
    const { user, router } = open('/')
    const nav = await screen.findByRole('navigation', { name: '주 메뉴' })
    await user.click(within(nav).getByRole('link', { name: '통계' }))
    expect(await screen.findByRole('heading', { name: '통계', level: 1 })).toBeTruthy()
    expect(router.state.location.pathname).toBe('/stats')
    expect(within(nav).getByRole('link', { name: '통계', current: 'page' })).toBeTruthy()
    expect(requests).toEqual([currentMonth()])
  })

  it('숫자와 누락 기준을 글자로 보여 준다', async () => {
    open('/stats?period=2026-12')
    expect(await screen.findByRole('heading', { name: '2026년 12월' })).toBeTruthy()
    expect(await screen.findByText('3시간 31분')).toBeTruthy()
    expect(screen.getByText('길이 모르는 1회차 빼고')).toBeTruthy()
    expect(screen.getByText('쪽수 모르는 1회차 빼고')).toBeTruthy()
    expect(screen.getByText('완료일이 없는 회차 4개는 어느 기간에도 넣지 않았어요.')).toBeTruthy()
    const ratings = screen.getByRole('list', { name: '별점 분포' })
    expect(within(ratings).getAllByRole('listitem')).toHaveLength(10)
    expect(within(ratings).getAllByRole('listitem')[1]?.textContent).toBe('★4.53회차')
    expect(screen.getByText(/별점 없는 2회차는 빼고 셌어요/)).toBeTruthy()
    expect(within(screen.getByRole('list', { name: '플랫폼별 회차' })).getByText('넷플릭스')).toBeTruthy()
    expect(screen.getByText('플랫폼을 안 남긴 영화·OTT 1회차는 빼고 셌어요.')).toBeTruthy()
    const days = within(screen.getByRole('list', { name: '일별 회차' })).getAllByRole('listitem')
    expect(days).toHaveLength(31)
    expect(days[30]?.textContent).toBe('12월 31일3회차')
  })

  it('월·연을 바꾸고 앞뒤로 옮기면 그 기간을 요청한다', async () => {
    const { user, router } = open('/stats?period=2026-12')
    await screen.findByText('3시간 31분')
    await user.click(screen.getByRole('button', { name: '다음 달' }))
    expect(await screen.findByRole('heading', { name: '2027년 1월' })).toBeTruthy()
    expect(await screen.findByText('이 달에 끝낸 기록이 없어요.')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '이전 달' }))
    await user.click(screen.getByRole('button', { name: '이전 달' }))
    expect(await screen.findByRole('heading', { name: '2026년 11월' })).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '연' }))
    expect(await screen.findByRole('heading', { name: '2026년' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '연', pressed: true })).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '이전 해' }))
    expect(await screen.findByText('이 해에 끝낸 기록이 없어요.')).toBeTruthy()
    expect(router.state.location.search).toEqual({ period: '2025' })
    expect(requests).toEqual(['2026-12', '2027-01', '2026-12', '2026-11', '2026', '2025']) // a revisited period refetches (staleTime 0)
  })

  it('연 주소(?period=2026)를 그대로 연다', async () => {
    open('/stats?period=2026')
    expect(await screen.findByRole('heading', { name: '2026년' })).toBeTruthy()
    expect(requests).toEqual(['2026'])
  })

  it('불러오지 못하면 다시 시도한다', async () => {
    failures.value = 1
    const { user } = open('/stats?period=2026-12')
    expect((await screen.findByRole('alert')).textContent).toBe('통계를 불러오지 못했어요.')
    await user.click(screen.getByRole('button', { name: '다시 시도' }))
    expect(await screen.findByText('3시간 31분')).toBeTruthy()
  })

  it('잘못된 기간 주소는 이번 달로 연다', async () => {
    expect(validStatsPeriod('2026-13')).toBeUndefined()
    expect(validStatsPeriod('9999')).toBeUndefined()
    expect(validStatsPeriod('2026')).toBe('2026')
    expect(validStatsPeriod(2026)).toBe('2026')
    expect(validStatsPeriod(2026.5)).toBeUndefined()
    expect(currentMonth(new Date(2026, 11, 31, 23, 59))).toBe('2026-12')
    open('/stats?period=2026-13')
    await screen.findByRole('heading', { name: '통계', level: 1 })
    await vi.waitFor(() => expect(requests).toEqual([currentMonth()]))
  })
})
