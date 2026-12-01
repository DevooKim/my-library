import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { makeRouter } from './app'
import type { GenerateReportResult, Report, ReportList, Stats } from './api'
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

// A stored report whose SQL snapshot deliberately differs from december(): the
// card must show the snapshot, not the live stats.
function storedReport(period: string, headline: string): Report {
  return {
    period, unit: period.length === 4 ? 'year' : 'month', model: 'batch-model', promptVersion: 1,
    createdAt: '2027-01-01T00:00:00.000Z', updatedAt: '2027-01-01T00:00:00.000Z',
    stats: {
      ...emptyStats(period), rounds: 14, works: 12, timeSec: 31 * 3600, rated: 10, avgStars: 3.9, highRated: 5,
      topTags: [{ name: 'SF', works: 4 }],
      topWorks: [{ id: 'w-dune', type: 'movie', title: '듄', rating: 10, color: '#334455', posterUrl: '/api/images/dune.jpg' }],
      lowWorks: [{ id: 'w-low', type: 'book', title: '아쉬운 책', rating: 4, color: '#223344' }],
      reviews: [],
    },
    narrative: { headline, persona: '사운드에 진심인 관객', summary: '묵직한 SF에 빠졌어.', highlights: ['듄을 가장 높게 줬어.'], keywords: ['SF', '영상미'] },
  }
}

const requests: string[] = []
const failures = { value: 0 }
let data: Record<string, Stats>
let reportList: ReportList
let reports: Record<string, Report>
let generated: (GenerateReportResult | number | Promise<GenerateReportResult>)[]
const generateBodies: unknown[] = []

async function fetchStats(input: Parameters<typeof fetch>[0], init?: RequestInit) {
  const request = input instanceof Request ? input : new Request(String(input), init)
  const url = new URL(request.url)
  if (url.pathname === '/api/auth/session') return Response.json({ authenticated: true })
  if (url.pathname === '/api/ai/reports') return Response.json(reportList)
  if (url.pathname === '/api/ai/reports/generate') {
    generateBodies.push(await request.json())
    const next = generated.length > 1 ? generated.shift() : generated[0]
    if (typeof next === 'number') return Response.json({ status: next, detail: 'x' }, { status: next })
    const res = await next
    if (res?.state === 'ok' && res.report) {
      reports[res.period] = res.report
      reportList = { ...reportList, reports: [{ period: res.period, unit: res.report.unit, headline: res.report.narrative.headline, rounds: res.report.stats.rounds, updatedAt: res.report.updatedAt }] }
    }
    return Response.json(res)
  }
  if (url.pathname.startsWith('/api/ai/reports/')) {
    const stored = reports[url.pathname.slice('/api/ai/reports/'.length)]
    return stored ? Response.json(stored) : Response.json({ status: 404 }, { status: 404 })
  }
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
  reportList = { availability: 'ready', reports: [] }
  reports = {}
  generated = []
  generateBodies.length = 0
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

describe('AI 리포트', () => {
  it('저장된 리포트는 저장된 SQL 숫자와 AI 문장을 보여 준다', async () => {
    reports['2026-12'] = storedReport('2026-12', '묵직한 SF에 푹 빠진 한 달')
    reports['2026-11'] = storedReport('2026-11', '조용한 11월')
    reportList.reports = [
      { period: '2026-12', unit: 'month', headline: '묵직한 SF에 푹 빠진 한 달', rounds: 14, updatedAt: '2027-01-01T00:00:00.000Z' },
      { period: '2026-11', unit: 'month', headline: '조용한 11월', rounds: 14, updatedAt: '2026-12-01T00:00:00.000Z' },
    ]
    const { user, router } = open('/stats?period=2026-12')
    const card = await screen.findByRole('article', { name: /묵직한 SF에 푹 빠진 한 달/ })
    expect(within(card).getByText('2026년 12월 리포트')).toBeTruthy()
    expect(within(card).getByText('사운드에 진심인 관객')).toBeTruthy()
    const numbers = within(card).getByLabelText('기록에서 계산한 숫자')
    // Snapshot numbers (14 rounds, 31 h), not the live stats (5 rounds, 3 h 31 min).
    expect(numbers.textContent).toBe('회차14시간31시간평균 별점3.9★4.5 이상SQL5')
    expect(within(card).getByText('LLM')).toBeTruthy()
    expect(within(card).getByText('묵직한 SF에 빠졌어.')).toBeTruthy()
    expect(within(within(card).getByRole('list', { name: '키워드' })).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['#SF', '#영상미'])
    expect(within(card).getByText('듄')).toBeTruthy()
    expect(within(card).getByText('아쉬운 책')).toBeTruthy()
    expect(await screen.findByText('3시간 31분')).toBeTruthy()

    const saved = screen.getByRole('navigation', { name: '저장된 리포트' })
    expect(within(saved).getByRole('button', { name: '2026년 12월' }).getAttribute('aria-current')).toBe('true')
    await user.click(within(saved).getByRole('button', { name: '2026년 11월' }))
    expect(await screen.findByRole('article', { name: /조용한 11월/ })).toBeTruthy()
    expect(router.state.location.search).toEqual({ period: '2026-11' })
  })

  it('리포트 만들기는 진행 중을 알리고 결과를 띄운다', async () => {
    let finish: (value: GenerateReportResult) => void = () => {}
    generated = [new Promise<GenerateReportResult>((resolve) => { finish = resolve })]
    const { user } = open('/stats?period=2026-12')
    expect(await screen.findByText('2026년 12월 리포트가 아직 없어요.')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '리포트 만들기' }))
    const section = screen.getByRole('region', { name: 'AI 리포트' })
    await vi.waitFor(() => expect(section.getAttribute('aria-busy')).toBe('true'))
    expect(screen.getByText('리포트를 만드는 중이에요. 1분쯤 걸릴 수 있어요.')).toBeTruthy()
    expect((screen.getByRole('button', { name: '만드는 중…' }) as HTMLButtonElement).disabled).toBe(true)
    finish({ state: 'ok', period: '2026-12', report: storedReport('2026-12', '새로 만든 리포트') })
    expect(await screen.findByRole('article', { name: /새로 만든 리포트/ })).toBeTruthy()
    expect(section.getAttribute('aria-busy')).toBeNull()
    expect(generateBodies).toEqual([{ period: '2026-12' }])
  })

  it('다시 만들기는 저장된 리포트를 새 결과로 바꾼다', async () => {
    reports['2026-12'] = storedReport('2026-12', '처음 리포트')
    generated = [{ state: 'ok', period: '2026-12', report: storedReport('2026-12', '다시 쓴 리포트') }]
    const { user } = open('/stats?period=2026-12')
    await screen.findByRole('article', { name: /처음 리포트/ })
    await user.click(screen.getByRole('button', { name: '다시 만들기' }))
    expect(await screen.findByRole('article', { name: /다시 쓴 리포트/ })).toBeTruthy()
    expect(generateBodies).toEqual([{ period: '2026-12' }])
  })

  it('AI가 꺼져 있으면 설정으로 안내하고 버튼을 막는다', async () => {
    reportList = { availability: 'disabled', reports: [] }
    reports['2026-11'] = storedReport('2026-11', '예전 리포트')
    const { router } = open('/stats?period=2026-12')
    expect(await screen.findByText('AI가 꺼져 있어서 리포트를 만들 수 없어요.')).toBeTruthy()
    expect(screen.queryByRole('button', { name: '리포트 만들기' })).toBeNull()
    expect(screen.getByRole('link', { name: '설정 보기' }).getAttribute('href')).toBe('/settings')
    await router.navigate({ to: '/stats', search: { period: '2026-11' } })
    const card = await screen.findByRole('article', { name: /예전 리포트/ })
    expect((within(card).getByRole('button', { name: '다시 만들기' }) as HTMLButtonElement).disabled).toBe(true)
    expect(generateBodies).toEqual([])
  })

  it('끝낸 기록이 없으면 만들 수 없다고 알린다', async () => {
    generated = [{ state: 'empty', period: '2026-12' }]
    const { user } = open('/stats?period=2027-01')
    expect(await screen.findByText('이 달에 끝낸 기록이 없어서 리포트를 만들 수 없어요.')).toBeTruthy()
    expect(screen.queryByRole('button', { name: '리포트 만들기' })).toBeNull()
    // The server's answer also counts: data may have changed since the stats loaded.
    await user.click(screen.getByRole('button', { name: '이전 달' }))
    await user.click(await screen.findByRole('button', { name: '리포트 만들기' }))
    expect(await screen.findByText('이 달에 끝낸 기록이 없어서 리포트를 만들 수 없어요.')).toBeTruthy()
  })

  it('실패하면 이유와 다시 시도를 보여 준다', async () => {
    generated = [{ state: 'failed', errorKind: 'quota', period: '2026-12' }, 409, { state: 'ok', period: '2026-12', report: storedReport('2026-12', '세 번째에 성공') }]
    const { user } = open('/stats?period=2026-12')
    await user.click(await screen.findByRole('button', { name: '리포트 만들기' }))
    expect((await screen.findByRole('alert')).textContent).toBe('리포트를 만들지 못했어요. 사용 한도를 넘었어요.')
    await user.click(screen.getByRole('button', { name: '다시 시도' }))
    expect((await screen.findByRole('alert')).textContent).toContain('이미 다른 리포트를 만드는 중이에요.')
    await user.click(screen.getByRole('button', { name: '다시 시도' }))
    expect(await screen.findByRole('article', { name: /세 번째에 성공/ })).toBeTruthy()
    expect(screen.queryByRole('alert')).toBeNull()
  })
})
