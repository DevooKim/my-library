import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { makeRouter } from './app'
import { galleryRows } from './artwork'
import { applyWorkEvent } from './events'
import { filterWorks, libraryPageSize } from './library'
import type { AISummary, AIStatus, AITestResult, EntryPatch, NewRound, Platform, Round, RoundPatch, Settings, SettingsPatch, Work } from './api'

const book: Work = {
  id: 'human-acts', type: 'book', title: '소년이 온다', creators: [], color: '#c07540', status: 'in_progress',
  rating: null, review: null, platform: null, startedAt: null, finishedAt: null, updatedAt: '2026-11-01T00:00:00Z',
}
const sampleWorks: Work[] = [
  { ...book, id: 'dune-2', type: 'movie', title: '듄: 파트 2', status: 'done', rating: 9, updatedAt: '2026-11-04T00:00:00Z', backdropUrl: '/art/dune.svg' },
  { ...book, id: 'the-bear', type: 'tv', title: '더 베어 시즌 3', status: 'wishlist' },
  book,
  { ...book, id: 'youtube-sample', type: 'youtube', title: '샘플 영상', status: 'wishlist', videoId: 'BMMT97_eSI8' },
]
const serverDay = '2026-11-28'
const unavailable = () => Response.json({ status: 500 }, { status: 500 })
let works: Work[]

async function persistWork(id: string, patch: EntryPatch) {
  const work = works.find((item) => item.id === id)
  if (!work) return Response.json({ status: 404 }, { status: 404 })
  const { status, ...fields } = patch
  const saved = { ...work, ...fields, ...(status === null ? { removed: true } : status ? { status, removed: false } : {}) }
  if (patch.status !== work.status && patch.status === 'done' && saved.finishedAt === null && patch.finishedAt === undefined) saved.finishedAt = serverDay
  if (patch.status !== work.status && patch.status === 'in_progress' && saved.startedAt === null && patch.startedAt === undefined) saved.startedAt = serverDay
  works = works.map((item) => item.id === id ? saved : item)
  return Response.json(saved)
}
const persist = vi.fn(persistWork)
let rounds: Record<string, Round[]>
const roundCalls: { method: string; body: NewRound | RoundPatch }[] = []
const failNextRound = { value: false }

async function roundsApi(request: Request, id: string, number?: string) {
  const list = rounds[id] ?? []
  if (request.method === 'GET') return Response.json({ rounds: list })
  if (request.method === 'DELETE') {
    const n = Number(number)
    const rest = list.filter((round) => round.number !== n)
      .map((round) => round.number > n ? { ...round, number: round.number - 1 } : round)
    rounds[id] = rest
    return Response.json({ rounds: rest })
  }
  const body: NewRound | RoundPatch = await request.json()
  roundCalls.push({ method: request.method, body })
  if (failNextRound.value) {
    failNextRound.value = false
    return unavailable()
  }
  const stamp = '2026-11-28T00:00:00Z'
  if (request.method === 'POST') {
    const add = body as NewRound
    if (!list.some((round) => round.number === 1)) return Response.json({ status: 409 }, { status: 409 })
    if (!add.requestId || !list.some((round) => round.createdAt === add.requestId)) {
      rounds[id] = [...list, { number: list.length + 1, finishedAt: add.finishedAt === undefined ? serverDay : add.finishedAt, rating: add.rating ?? null,
        platform: add.platform ?? null, createdAt: add.requestId ?? stamp, updatedAt: stamp }]
    }
  } else {
    rounds[id] = list.map((round) => String(round.number) === number ? { ...round, ...body as RoundPatch } as Round : round)
  }
  return Response.json({ rounds: rounds[id] })
}

// Server-side account settings: GET reads, PATCH merges only the sent fields.
let settings: Settings
const settingsCalls: SettingsPatch[] = []
const failNextSettings = { value: false }
async function settingsApi(request: Request) {
  if (request.method === 'GET') return Response.json(settings)
  const body: SettingsPatch = await request.json()
  settingsCalls.push(body)
  if (failNextSettings.value) {
    failNextSettings.value = false
    return unavailable()
  }
  settings = { ...settings, ...body }
  return Response.json(settings)
}

// AI configuration and connection test (the server never echoes keys or URLs).
let aiStatus: AIStatus
let aiTest: () => Promise<Response>
const aiTestCalls = { value: 0 }
const aiOff: AIStatus = { enabled: false, configured: false, missing: ['LLM_API_KEY', 'LLM_MODEL_FAST', 'LLM_MODEL_BATCH'], modelFast: '', modelBatch: '' }
const aiReady: AIStatus = { enabled: true, configured: true, missing: [], modelFast: 'fast-model', modelBatch: 'batch-model' }
const aiResult = (result: AITestResult) => async () => Response.json(result)

async function fetchLibrary(request: Request) {
  const path = new URL(request.url).pathname
  if (path === '/api/settings') return settingsApi(request)
  if (path === '/api/ai/status' && request.method === 'GET') return Response.json(aiStatus)
  if (path === '/api/ai/test' && request.method === 'POST') { aiTestCalls.value++; return aiTest() }
  if (request.method === 'GET' && path === '/api/works') return Response.json(works.filter((work) => !work.removed))
  const [, roundWork, roundNumber] = /^\/api\/works\/([^/]+)\/rounds(?:\/(\d+))?$/.exec(path) ?? []
  if (roundWork) return roundsApi(request, roundWork, roundNumber)
  const [, id, entry] = /^\/api\/works\/([^/]+)(\/entry)?$/.exec(path) ?? []
  if (request.method === 'GET' && id && !entry) {
    const work = works.find((item) => item.id === id)
    if (work) return Response.json(work)
  }
  if (request.method === 'PATCH' && id && entry) return persist(id, await request.json())
  return Response.json({ status: 404 }, { status: 404 })
}
const fetchMock = vi.fn(fetchLibrary)
const signedIn = (input: Parameters<typeof fetch>[0]) => String(input instanceof Request ? input.url : input).endsWith('/api/auth/session')
const fetchWithSession = (input: Parameters<typeof fetch>[0]) =>
  signedIn(input) ? Promise.resolve(Response.json({ authenticated: true })) : fetchMock(input as Request)

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => { resolve = done })
  return { promise, resolve }
}

beforeEach(() => {
  works = sampleWorks
  rounds = { 'dune-2': [{ number: 1, finishedAt: null, rating: 9, platform: null, createdAt: 'seed', updatedAt: 'seed' }] }
  roundCalls.length = 0
  failNextRound.value = false
  settings = { libraryLayout: 'a', alwaysTitles: false, groupSeries: false, groupedSeries: [] }
  settingsCalls.length = 0
  failNextSettings.value = false
  aiStatus = aiOff
  aiTest = aiResult({ state: 'disabled', attempts: 0, durationMs: 0 })
  aiTestCalls.value = 0
  persist.mockReset()
  fetchMock.mockReset()
  vi.stubGlobal('fetch', fetchWithSession)
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(720)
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
  const rendered = render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  return { ...rendered, router, client, user: userEvent.setup() }
}

describe('보관함', () => {
  it('홈 선반에서 타입 보관함으로 이동하고 상세에서 원래 탭으로 돌아온다', async () => {
    const { user, router } = open('/')
    expect(await screen.findByRole('heading', { name: '듄: 파트 2' })).toBeTruthy()
    expect(screen.getByRole('region', { name: '보는 중' })).toBeTruthy()
    expect(screen.getByRole('region', { name: '찜 목록' })).toBeTruthy()
    // The status shelves lead to the library with that status.
    expect(screen.getByRole('link', { name: '찜 목록 모두 보기' }).getAttribute('href')).toBe('/library?status=wishlist')
    expect(screen.getByRole('link', { name: '보는 중 모두 보기' }).getAttribute('href')).toBe('/library?status=in_progress')
    await user.click(screen.getByRole('link', { name: '책 모두 보기' }))
    const typeNav = await screen.findByRole('navigation', { name: '작품 유형' })
    expect(within(typeNav).getByRole('link', { name: '책', current: 'page' })).toBeTruthy()
    expect(within(typeNav).getAllByRole('link', { current: 'page' })).toHaveLength(1)
    expect(screen.queryByRole('link', { name: '더 베어 시즌 3' })).toBeNull()
    await user.click(screen.getByRole('link', { name: '소년이 온다' }))
    expect(await screen.findByRole('heading', { name: '소년이 온다' })).toBeTruthy()
    expect(screen.getByRole('button', { name: '읽는 중', pressed: true })).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '뒤로' }))
    expect(await screen.findByRole('heading', { name: '보관함' })).toBeTruthy()
    expect(router.state.location.search).toMatchObject({ type: 'book' })
  })

  it('A/B는 계정 설정을 따르고, 유형·상태·정렬·검색은 URL과 카드에 반영된다', async () => {
    let view = open('/library')
    await waitFor(() => expect(view.container.querySelector('[data-layout="a"] .card-landscape')).toBeTruthy())
    // The toolbar no longer switches layouts; an old ?layout=b link does not override the setting.
    expect(screen.queryByRole('group', { name: '전체 보기' })).toBeNull()
    expect(screen.queryByRole('button', { name: /갤러리/ })).toBeNull()
    cleanup()
    view = open('/library?layout=b')
    await waitFor(() => expect(view.container.querySelector('[data-layout="a"] .card-landscape')).toBeTruthy())
    cleanup()
    settings = { libraryLayout: 'b', alwaysTitles: false, groupSeries: false, groupedSeries: [] }
    const { user, container, router } = open('/library')
    await waitFor(() => expect(container.querySelector('[data-layout="b"] .card-video')).toBeTruthy())
    expect(container.querySelector('[data-layout="b"] .card-poster')).toBeTruthy()
    expect(container.querySelector('[data-layout="a"]')).toBeNull()
    await user.selectOptions(screen.getByRole('combobox', { name: '정렬' }), 'rating')
    await user.selectOptions(screen.getByRole('combobox', { name: '상태 필터' }), 'done')
    await user.type(screen.getByRole('searchbox'), '파트')
    await waitFor(() => expect(router.state.location.search).toMatchObject({ sort: 'rating', status: 'done', q: '파트' }))
    expect(router.state.location.search).not.toHaveProperty('layout')
    expect(container.querySelectorAll('.work-card')).toHaveLength(1)
    expect(screen.getByRole('link', { name: '듄: 파트 2' })).toBeTruthy()
    await user.click(screen.getByRole('link', { name: '유튜브' }))
    expect(await screen.findByText('조건에 맞는 작품이 없어요.')).toBeTruthy()
    expect(screen.queryByRole('group', { name: '전체 보기' })).toBeNull()
  })

  it('키보드 별점, V2 아이콘 상태, 한줄평을 즉시 반영한다', async () => {
    const { user } = open('/works/human-acts')
    const slider = await screen.findByRole('slider', { name: '별점' })
    slider.focus()
    act(() => {
      fireEvent.keyDown(slider, { key: '4' })
      fireEvent.keyDown(slider, { key: 'ArrowRight' })
    })
    await waitFor(() => expect(slider.getAttribute('aria-valuenow')).toBe('4.5'))
    await user.keyboard('{Delete}')
    await waitFor(() => expect(slider.getAttribute('aria-valuenow')).toBe('0'))
    await user.click(screen.getByRole('button', { name: '다 읽었어요' }))
    expect(screen.getByRole('button', { name: '다 읽었어요', pressed: true })).toBeTruthy()
    await waitFor(() => expect(screen.getByLabelText<HTMLInputElement>('완료일').value).toBe(serverDay))
    // Only the icon row remains: no view options, no V1/V3 switch, no status menu.
    expect(screen.queryByLabelText('보기 옵션')).toBeNull()
    expect(screen.queryByRole('radio', { name: /V\d/ })).toBeNull()
    expect(screen.queryByRole('combobox', { name: '상태' })).toBeNull()
    const group = screen.getByRole('group', { name: '상태' })
    expect(within(group).getAllByRole('button').map((button) => button.textContent)).toEqual(['읽고 싶어요', '읽는 중', '다 읽었어요', '중단'])
    expect(within(group).getAllByRole('button').every((button) => button.querySelector('svg'))).toBe(true)
    await user.click(within(group).getByRole('button', { name: '중단' }))
    expect(within(group).getByRole('button', { name: '중단', pressed: true })).toBeTruthy()
    await waitFor(() => expect(works.find((work) => work.id === book.id)?.status).toBe('dropped'))
    const review = screen.getByRole<HTMLInputElement>('textbox', { name: '한줄평' })
    await user.type(review, '긴 여운')
    expect(review.value).toBe('긴 여운')
    await waitFor(() => expect(works.find((work) => work.id === book.id)?.review).toBe('긴 여운'))
    await waitFor(() => expect(screen.queryByText('기록을 저장하는 중…')).toBeNull())
  })

  it('샘플 영상은 재생을 눌러야 privacy-enhanced iframe을 연다', async () => {
    const { user } = open('/works/youtube-sample')
    const play = await screen.findByRole('button', { name: '영상 재생' })
    expect(screen.queryByTitle('샘플 영상 재생')).toBeNull()
    await user.click(play)
    expect(screen.getByTitle('샘플 영상 재생').getAttribute('src')).toBe('https://www.youtube-nocookie.com/embed/BMMT97_eSI8?autoplay=1')
  })

  it('작동하지 않는 배경은 표지 블러로 바뀐다', async () => {
    const { container } = open('/library')
    await screen.findByRole('link', { name: '듄: 파트 2' })
    const backdrop = container.querySelector('img[src="/art/dune.svg"]')
    if (!backdrop) throw new Error('fixture backdrop missing')
    fireEvent.error(backdrop)
    expect(screen.getByRole('link', { name: '듄: 파트 2' }).querySelector('.inset-cover')).toBeTruthy()
  })
})

it('목록 로딩, 조회 실패 재시도, 빈 응답을 안내한다', async () => {
  const response = deferred<Response>()
  fetchMock.mockImplementationOnce(() => response.promise)
  works = []
  const { user } = open('/library')
  expect(await screen.findByText('작품을 불러오는 중…')).toBeTruthy()
  response.resolve(unavailable())
  expect((await screen.findByRole('alert')).textContent).toBe('작품을 불러오지 못했어요.')
  await user.click(screen.getByRole('button', { name: '다시 불러오기' }))
  expect(await screen.findByText('아직 작품이 없어요.')).toBeTruthy()
})

it.each([
  ['/works/missing', '작품을 찾을 수 없어요.'],
  ['/catalog/song/tmdb/1', '작품을 찾을 수 없어요.'],
  ['/nowhere', '페이지를 찾을 수 없어요.'],
])('%s: 없는 작품과 주소를 안내하고 메뉴는 그대로 둔다', async (path, message) => {
  open(path)
  expect(await screen.findByRole('heading', { name: message })).toBeTruthy()
  expect(screen.getByRole('navigation', { name: '주 메뉴' })).toBeTruthy()
  expect(screen.getByRole('link', { name: '보관함으로' }).getAttribute('href')).toBe('/library')
})

it('연속 별점 변경을 낙관적으로 반영하고 이전 응답이 최신 값을 덮지 않는다', async () => {
  const first = deferred<void>()
  const second = deferred<void>()
  persist.mockImplementationOnce(async (...args) => { await first.promise; return persistWork(...args) })
    .mockImplementationOnce(async (...args) => { await second.promise; return persistWork(...args) })
  open('/works/human-acts')
  const slider = await screen.findByRole('slider', { name: '별점' })
  act(() => {
    fireEvent.keyDown(slider, { key: '4' })
    fireEvent.keyDown(slider, { key: 'ArrowRight' })
  })
  await waitFor(() => expect(slider.getAttribute('aria-valuenow')).toBe('4.5'))
  await waitFor(() => expect(persist.mock.calls).toEqual([[book.id, { rating: 8 }]]))
  first.resolve()
  await waitFor(() => expect(persist.mock.calls).toEqual([[book.id, { rating: 8 }], [book.id, { rating: 9 }]]))
  expect(works.find((work) => work.id === book.id)?.rating).toBe(8)
  expect(slider.getAttribute('aria-valuenow')).toBe('4.5')
  second.resolve()
  await waitFor(() => expect(screen.queryByText('기록을 저장하는 중…')).toBeNull())
  expect(works.find((work) => work.id === book.id)?.rating).toBe(9)
})

it('저장 실패 시 별점을 되돌리고 같은 변경을 다시 저장한다', async () => {
  const response = deferred<Response>()
  persist.mockImplementationOnce(() => response.promise)
  const { user } = open('/works/human-acts')
  const slider = await screen.findByRole('slider', { name: '별점' })
  fireEvent.keyDown(slider, { key: '3' })
  await waitFor(() => expect(slider.getAttribute('aria-valuenow')).toBe('3'))
  response.resolve(unavailable())
  expect((await screen.findByRole('alert')).textContent).toContain('저장하지 못했어요.')
  expect(slider.getAttribute('aria-valuenow')).toBe('0')
  await user.click(screen.getByRole('button', { name: '다시 저장' }))
  await waitFor(() => expect(slider.getAttribute('aria-valuenow')).toBe('3'))
  await waitFor(() => expect(screen.queryByText('기록을 저장하는 중…')).toBeNull())
  expect(persist.mock.calls).toEqual([[book.id, { rating: 6 }], [book.id, { rating: 6 }]])
  expect(works.find((work) => work.id === book.id)?.rating).toBe(6)
})

it('상태 전환의 서버 날짜를 받아오고 날짜를 수정하거나 명시적으로 지운다', async () => {
  const { user, unmount } = open('/works/the-bear')
  await user.click(await screen.findByRole('button', { name: '보는 중' }))
  const started = screen.getByLabelText<HTMLInputElement>('시작일')
  const finished = screen.getByLabelText<HTMLInputElement>('완료일')
  await waitFor(() => expect(started.value).toBe(serverDay))
  await user.click(screen.getByRole('button', { name: '봤어요' }))
  await waitFor(() => expect(finished.value).toBe(serverDay))
  fireEvent.change(finished, { target: { value: '2025-02-03' } })
  await user.click(screen.getByRole('button', { name: '시작일 지우기' }))
  expect(started.value).toBe('')
  await waitFor(() => expect(screen.queryByText('기록을 저장하는 중…')).toBeNull())
  expect(persist.mock.calls.map(([, patch]) => patch)).toEqual([
    { status: 'in_progress' }, { status: 'done' }, { finishedAt: '2025-02-03' }, { startedAt: null },
  ])
  unmount()
  open('/works/the-bear')
  expect((await screen.findByLabelText<HTMLInputElement>('완료일')).value).toBe('2025-02-03')
  expect(screen.getByLabelText<HTMLInputElement>('시작일').value).toBe('')
})

it('한줄평은 상세를 떠나도 마지막 입력만 전송하고 실패하면 보관함에서 재시도한다', async () => {
  persist.mockResolvedValueOnce(unavailable())
  const { user, unmount } = open('/works/human-acts')
  const review = await screen.findByRole<HTMLInputElement>('textbox', { name: '한줄평' })
  fireEvent.change(review, { target: { value: '긴' } })
  fireEvent.change(review, { target: { value: '긴 여운' } })
  expect(review.value).toBe('긴 여운')
  expect(persist).not.toHaveBeenCalled()
  await user.click(within(screen.getByRole('main')).getByRole('link', { name: '보관함' }))
  expect(await screen.findByRole('heading', { name: '보관함' })).toBeTruthy()
  expect((await screen.findByRole('alert')).textContent).toContain('저장하지 못했어요.')
  expect(persist.mock.calls).toEqual([[book.id, { review: '긴 여운' }]])
  await user.click(screen.getByRole('button', { name: '다시 저장' }))
  await waitFor(() => expect(works.find((work) => work.id === book.id)?.review).toBe('긴 여운'))
  await waitFor(() => expect(screen.queryByText('기록을 저장하는 중…')).toBeNull())
  unmount()
  open('/works/human-acts')
  expect((await screen.findByRole<HTMLInputElement>('textbox', { name: '한줄평' })).value).toBe('긴 여운')
})

it('갤러리 행은 폭과 무관하게 누락이나 중복 없이 순서를 유지한다', () => {
  const works: Work[] = Array.from({ length: 12 }, (_, i) => ({ ...book, id: String(i), type: i % 3 ? 'book' : 'youtube' }))
  for (const width of [328, 662, 1178]) {
    const rows = galleryRows(works, width)
    expect(rows.length).toBeGreaterThan(1)
    expect(rows.flat()).toEqual(works)
  }
})

describe('보관함 탐색', () => {
  const many = (count: number): Work[] => Array.from({ length: count }, (_, i) => ({
    ...book, id: `w${String(i).padStart(3, '0')}`, type: i % 2 ? 'movie' : 'book', title: `작품 ${String(i).padStart(3, '0')}`,
    creators: [i % 10 === 0 ? '봉준호' : '김영하'], review: i % 7 === 0 ? '밤에 다시 보고 싶다' : null,
    updatedAt: new Date(Date.UTC(2026, 0, 1) + (count - i) * 60_000).toISOString(),
  }))

  it('제목, 원제, 만든 사람, 한줄평을 한국어 부분 일치로 찾는다', () => {
    const list: Work[] = [
      { ...book, id: 'a', title: '듄: 파트 2', originalTitle: 'Dune: Part Two', creators: ['드니 빌뇌브'], review: '모래 폭풍' },
      { ...book, id: 'b', title: '채식주의자', creators: ['한강'], review: '조용한 파도' },
    ]
    const ids = (query: string) => filterWorks(list, 'all', undefined, 'recent', query).map((work) => work.id)
    expect(ids('파트')).toEqual(['a'])
    expect(ids('빌뇌')).toEqual(['a'])
    expect(ids('PART')).toEqual(['a'])
    expect(ids('폭풍')).toEqual(['a'])
    expect(ids('한강')).toEqual(['b'])
    expect(ids('파도')).toEqual(['b'])
    expect(ids('듄 모래')).toEqual(['a'])
    expect(ids('듄 파도')).toEqual([])
    expect(ids('  ')).toHaveLength(2)
    expect(ids('\u1103\u1172\u11ab')).toEqual(['a']) // 분리형(NFD) 입력도 맞는다
  })

  it('주연 출연진 이름으로도 찾는다', () => {
    const list: Work[] = [
      { ...book, id: 'a', type: 'movie', title: '듄: 파트 2', cast: ['티모시 샬라메', '젠데이아'] },
      { ...book, id: 'b', title: '채식주의자', creators: ['한강'] },
    ]
    const ids = (query: string) => filterWorks(list, 'all', undefined, 'recent', query).map((work) => work.id)
    expect(ids('샬라메')).toEqual(['a'])
    expect(ids('젠데')).toEqual(['a'])
    expect(ids('듄 젠데이아')).toEqual(['a'])
  })

  it('처음 한 묶음만 그리고 더 보기로 다음 묶음을 붙인다', async () => {
    works = many(130)
    const { user, container } = open('/library')
    await screen.findByRole('heading', { name: '보관함' })
    expect(container.querySelectorAll('.work-card')).toHaveLength(libraryPageSize)
    expect(screen.getByRole('status', { name: '' }).textContent).toContain(`130개 중 ${libraryPageSize}개 표시`)
    await user.click(screen.getByRole('button', { name: '더 보기' }))
    expect(container.querySelectorAll('.work-card')).toHaveLength(libraryPageSize * 2)
    await user.click(screen.getByRole('button', { name: '더 보기' }))
    expect(container.querySelectorAll('.work-card')).toHaveLength(libraryPageSize * 3 > 130 ? 130 : libraryPageSize * 3)
    expect(screen.queryByRole('button', { name: '더 보기' })).toBeNull()
  })

  it('검색어를 URL에 담고 한줄평·만든 사람으로 좁힌다', async () => {
    works = many(130)
    const { user, container, router } = open('/library')
    await screen.findByRole('heading', { name: '보관함' })
    await user.type(screen.getByRole('searchbox'), '봉준호')
    await waitFor(() => expect(router.state.location.search).toMatchObject({ q: '봉준호' }))
    expect(container.querySelectorAll('.work-card')).toHaveLength(13)
    await user.clear(screen.getByRole('searchbox'))
    await user.type(screen.getByRole('searchbox'), '밤에 다시')
    expect(container.querySelectorAll('.work-card')).toHaveLength(19)
    await user.type(screen.getByRole('searchbox'), ' 없는말')
    expect(await screen.findByText('조건에 맞는 작품이 없어요.')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '조건 지우기' }))
    await waitFor(() => expect(router.state.location.search.q).toBeUndefined())
    expect(screen.getByRole<HTMLInputElement>('searchbox').value).toBe('')
    expect(container.querySelectorAll('.work-card')).toHaveLength(libraryPageSize)
  })

  it('검색 직후 상세를 열어도 뒤로 갈 때 마지막 검색어를 되살린다', async () => {
    works = many(20)
    const { user, router } = open('/library')
    await screen.findByRole('heading', { name: '보관함' })
    await user.type(screen.getByRole('searchbox'), '작품 004')
    await user.click(screen.getByRole('link', { name: '작품 004' }))
    await screen.findByRole('heading', { name: '작품 004' })
    await user.click(screen.getByRole('button', { name: '뒤로' }))
    expect((await screen.findByRole<HTMLInputElement>('searchbox')).value).toBe('작품 004')
    expect(router.state.location.search.q).toBe('작품 004')
  })

  async function leaveAndReturn(height: { value: number }) {
    works = many(200).map((work) => ({ ...work, status: 'in_progress' }))
    const resizes: (() => void)[] = []
    vi.stubGlobal('ResizeObserver', class { constructor(callback: () => void) { resizes.push(callback) } observe() {} disconnect() {} })
    vi.spyOn(document.documentElement, 'scrollHeight', 'get').mockImplementation(() => height.value)
    vi.stubGlobal('innerHeight', 500)
    const view = open('/library?type=book&sort=title&status=in_progress')
    await screen.findByRole('heading', { name: '보관함' })
    await view.user.click(screen.getByRole('button', { name: '더 보기' }))
    expect(view.container.querySelectorAll('.work-card')).toHaveLength(libraryPageSize * 2)
    vi.stubGlobal('scrollY', 3000)
    document.dispatchEvent(new Event('scroll'))
    await view.user.click(screen.getByRole('link', { name: '작품 004' }))
    expect(await screen.findByRole('heading', { name: '작품 004' })).toBeTruthy()
    vi.mocked(window.scrollTo).mockClear()
    vi.stubGlobal('scrollY', 0)
    await view.user.click(screen.getByRole('button', { name: '뒤로' }))
    await screen.findByRole('heading', { name: '보관함' })
    return { ...view, resizes, scrollTo: vi.mocked(window.scrollTo) }
  }

  it('상세에서 뒤로 오면 필터, 보여 주던 묶음, 스크롤 위치를 되살린다', async () => {
    const { container, router, scrollTo } = await leaveAndReturn({ value: 5000 })
    expect(router.state.location.search).toMatchObject({ type: 'book', sort: 'title', status: 'in_progress' })
    expect(container.querySelectorAll('.work-card')).toHaveLength(libraryPageSize * 2)
    expect(scrollTo).toHaveBeenLastCalledWith(expect.objectContaining({ top: 3000 }))
  })

  it('페이지가 아직 짧거나 늦게 자라도 저장한 위치까지 묶음을 늘려 되살린다', async () => {
    const height = { value: 600 }
    const { container, resizes, scrollTo } = await leaveAndReturn(height)
    act(() => resizes.forEach((resize) => resize()))
    expect(container.querySelectorAll('.work-card').length).toBeGreaterThan(libraryPageSize * 2)
    scrollTo.mockClear()
    height.value = 5000
    act(() => resizes.forEach((resize) => resize()))
    expect(scrollTo).toHaveBeenLastCalledWith(expect.objectContaining({ top: 3000 }))
  })

  it('작품을 열 때는 누른 카드만 이어서 커지고, 뒤로 가면 전환 없이 바로 바뀐다', async () => {
    const { user } = open('/library')
    await screen.findByRole('link', { name: '듄: 파트 2' })
    const named = () => [...document.querySelectorAll<HTMLElement>('.artwork')].map((art) => art.style.viewTransitionName).filter(Boolean)
    const captured: string[][] = []
    // Like the browser: the old page is captured a moment later, then the update runs.
    const start = vi.fn((update: () => Promise<void>) => ({
      updateCallbackDone: new Promise((next) => setTimeout(next, 0)).then(async () => {
        captured.push(named())
        await update()
        captured.push(named())
      }),
    }))
    Object.defineProperty(document, 'startViewTransition', { configurable: true, value: start })
    try {
      await user.click(screen.getByRole('link', { name: '듄: 파트 2' }))
      await screen.findByRole('heading', { name: '듄: 파트 2', level: 1 })
      await waitFor(() => expect(captured).toEqual([['art-grid-all-dune-2'], ['art-grid-all-dune-2']]))
      await user.click(screen.getByRole('button', { name: '뒤로' }))
      await screen.findByRole('heading', { name: '보관함' })
      expect(start).toHaveBeenCalledTimes(1)
      expect(named()).toEqual([])
      // Links keep the transition after going back.
      await user.click(screen.getByRole('link', { name: '소년이 온다' }))
      await screen.findByRole('heading', { name: '소년이 온다', level: 1 })
      expect(start).toHaveBeenCalledTimes(2)
    } finally {
      Reflect.deleteProperty(document, 'startViewTransition')
    }
  })

  it('이미 본 그림은 돌아온 목록에서 카드와 함께 그린다', async () => {
    const { user, container } = open('/library')
    await screen.findByRole('link', { name: '듄: 파트 2' })
    const picture = () => container.querySelector<HTMLImageElement>('.work-card img[src="/art/dune.svg"]')
    expect(picture()?.getAttribute('decoding')).toBe('async')
    fireEvent.load(picture() as HTMLImageElement)
    await user.click(screen.getByRole('link', { name: '듄: 파트 2' }))
    await user.click(await screen.findByRole('button', { name: '뒤로' }))
    await screen.findByRole('heading', { name: '보관함' })
    expect(picture()?.getAttribute('decoding')).toBe('sync')
  })

  it('다른 화면에서 바뀐 작품을 보던 묶음을 유지한 채 반영한다', async () => {
    works = many(130)
    const { user, container, client } = open('/library')
    await screen.findByRole('heading', { name: '보관함' })
    await user.click(screen.getByRole('button', { name: '더 보기' }))
    expect(container.querySelectorAll('.work-card')).toHaveLength(libraryPageSize * 2)
    works = [{ ...book, id: 'fresh', type: 'movie', title: '방금 기록한 영화', updatedAt: '2030-01-01T00:00:00Z' }, ...works]
    act(() => applyWorkEvent(client, { workId: 'fresh', change: 'created' }))
    expect(await screen.findByRole('link', { name: '방금 기록한 영화' })).toBeTruthy()
    expect(container.querySelectorAll('.work-card')).toHaveLength(libraryPageSize * 2)
    works = works.filter((work) => work.id !== 'fresh')
    act(() => applyWorkEvent(client, { workId: 'fresh', change: 'deleted' }))
    await waitFor(() => expect(screen.queryByRole('link', { name: '방금 기록한 영화' })).toBeNull())
  })
})

describe('주연 출연진', () => {
  const tmdbMovie: Work = { ...book, id: 'dune-2', type: 'movie', title: '듄: 파트 2', source: 'tmdb', status: 'done', rating: 9, platform: '극장' }

  it('상세에 출연진을 보여 주고, 새로 받기 버튼은 두지 않는다', async () => {
    works = [{ ...tmdbMovie, cast: ['티모시 샬라메', '젠데이아'] }]
    open('/works/dune-2')
    expect((await screen.findByRole('button', { name: '젠데이아' })).closest('p')?.textContent).toBe('출연 티모시 샬라메, 젠데이아')
    expect(screen.queryByRole('button', { name: /출연진/ })).toBeNull()
  })

  it('백그라운드에서 출연진이 채워지면 상세가 다시 받아 보여 준다', async () => {
    works = [tmdbMovie]
    const { client } = open('/works/dune-2')
    await screen.findByRole('heading', { name: '듄: 파트 2' })
    expect(screen.queryByText(/^출연/)).toBeNull()
    works = [{ ...tmdbMovie, cast: ['배우'] }]
    act(() => applyWorkEvent(client, { workId: 'dune-2', change: 'metadata' }))
    expect(await screen.findByRole('button', { name: '배우' })).toBeTruthy()
  })
})

describe('플랫폼과 볼 수 있는 곳', () => {
  const tmdbMovie: Work = { ...book, id: 'dune-2', type: 'movie', title: '듄: 파트 2', source: 'tmdb', status: 'done', rating: 9 }
  const platformList = [
    { key: 'netflix', name: '넷플릭스', logoUrl: `/api/images/${'a'.repeat(64)}.jpg` }, { key: 'tving', name: '티빙' },
    { key: 'coupangplay', name: '쿠팡플레이' }, { key: 'wavve', name: '웨이브', logoUrl: `/api/images/${'b'.repeat(64)}.jpg` },
    { key: 'disneyplus', name: '디즈니+' }, { key: 'watcha', name: '왓챠' }, { key: 'appletvplus', name: 'Apple TV+' },
    { key: 'theater', name: '극장', theater: true },
  ]
  function withPlatforms() {
    fetchMock.mockImplementation(async (request: Request) => {
      if (new URL(request.url).pathname === '/api/platforms') return Response.json({ platforms: platformList })
      return fetchLibrary(request)
    })
  }

  it('고정 목록을 로고와 이름으로 보여 주고, 직접 입력은 없다', async () => {
    withPlatforms()
    works = [tmdbMovie]
    const { user, container } = open('/works/dune-2')
    const group = await screen.findByRole('group', { name: '플랫폼' })
    const names = within(group).getAllByRole('button').map((button) => button.textContent)
    expect(names).toEqual(['넷플릭스', '티빙', '쿠팡플레이', '웨이브', '디즈니+', '왓챠', 'Apple TV+', '극장'])
    await waitFor(() => expect(container.querySelector(`.platforms img[src="${platformList[0]?.logoUrl}"]`)).toBeTruthy())
    // Logos are decorative; the visible name is the accessible name.
    expect(within(group).getByRole('button', { name: '넷플릭스' }).querySelector('img')?.getAttribute('alt')).toBe('')
    expect(screen.queryByText(/직접 입력/)).toBeNull()
    expect(screen.queryByRole('textbox', { name: /직접 입력/ })).toBeNull()
    await user.click(within(group).getByRole('button', { name: '웨이브' }))
    await waitFor(() => expect(persist).toHaveBeenLastCalledWith('dune-2', { platform: '웨이브' }))
    await user.click(within(group).getByRole('button', { name: '극장' }))
    await waitFor(() => expect(persist).toHaveBeenLastCalledWith('dune-2', { platform: '웨이브,극장' }))
    expect(within(group).getByRole('button', { name: '웨이브' }).getAttribute('aria-pressed')).toBe('true')
    expect(within(group).getByRole('button', { name: '극장' }).getAttribute('aria-pressed')).toBe('true')
  })

  it('목록을 받지 못해도 이름만으로 고를 수 있다', async () => {
    works = [tmdbMovie]
    const { container } = open('/works/dune-2')
    const group = await screen.findByRole('group', { name: '플랫폼' })
    expect(within(group).getAllByRole('button')).toHaveLength(8)
    expect(container.querySelector('.platforms img')).toBeNull()
  })

  it('예전에 직접 입력한 값은 보여 주고 해제할 수 있다', async () => {
    works = [{ ...tmdbMovie, platform: '동네 비디오' }]
    const { user } = open('/works/dune-2')
    const group = await screen.findByRole('group', { name: '플랫폼' })
    const kept = within(group).getByRole('button', { name: '동네 비디오' })
    expect(kept.getAttribute('aria-pressed')).toBe('true')
    await user.click(kept)
    await waitFor(() => expect(persist).toHaveBeenLastCalledWith('dune-2', { platform: null }))
    await waitFor(() => expect(within(group).queryByRole('button', { name: '동네 비디오' })).toBeNull())
  })

  it('회차 편집은 예전 값을 유지하고, 새 회차에는 직접 입력이 없다', async () => {
    rounds['dune-2']?.push({ number: 2, finishedAt: '2026-01-02', rating: 6, platform: '동네 비디오', createdAt: 'a', updatedAt: 'a' })
    const { user } = open('/works/dune-2')
    await user.click(await screen.findByRole('button', { name: '2회차 고치기' }))
    const form = screen.getByRole('form', { name: '2회차 고치기' })
    const select = within(form).getByRole<HTMLSelectElement>('combobox')
    expect(select.value).toBe('동네 비디오')
    expect(within(form).queryByRole('textbox')).toBeNull()
    await user.click(within(form).getByRole('button', { name: '저장' }))
    await waitFor(() => expect(screen.queryByRole('form')).toBeNull())
    expect(roundCalls.at(-1)?.body).toMatchObject({ platform: '동네 비디오' })
    await user.click(screen.getByRole('button', { name: '2회차 고치기' }))
    await user.selectOptions(within(screen.getByRole('form')).getByRole('combobox'), '')
    await user.click(within(screen.getByRole('form')).getByRole('button', { name: '저장' }))
    await waitFor(() => expect(roundCalls.at(-1)?.body).toMatchObject({ platform: null }))
    await waitFor(() => expect(screen.queryByRole('form')).toBeNull())
    await user.click(screen.getByRole('button', { name: '새 회차' }))
    const options = within(screen.getByRole('form', { name: '3회차 남기기' })).getAllByRole('option').map((option) => option.textContent)
    expect(options).toEqual(['선택 안 함', '넷플릭스', '티빙', '쿠팡플레이', '웨이브', '디즈니+', '왓챠', 'Apple TV+', '극장'])
  })

  it('볼 수 있는 곳은 출처와 확인 날짜를 함께 보여 주고, 내 기록은 바꾸지 않는다', async () => {
    withPlatforms()
    works = [{ ...tmdbMovie, platform: '극장', watchProviders: { region: 'KR', scope: 'title', fetchedAt: '2026-11-30T03:00:00.000Z', items: [
      { key: 'netflix', name: '넷플릭스', platform: '넷플릭스', logoUrl: platformList[0]?.logoUrl },
      { key: 'tmdb-999', name: 'Some Service' },
    ] } }]
    open('/works/dune-2')
    const section = await screen.findByRole('region', { name: '볼 수 있는 곳' })
    expect(within(section).getAllByRole('listitem').map((item) => item.textContent)).toEqual(['넷플릭스', 'Some Service'])
    expect(section.textContent).toContain('2026.11.30 확인 · JustWatch 제공')
    expect(section.textContent).not.toContain('시리즈')
    const group = screen.getByRole('group', { name: '플랫폼' })
    await waitFor(() => expect(within(group).getByRole('button', { name: '넷플릭스' }).hasAttribute('data-available')).toBe(true))
    expect(within(group).getByRole('button', { name: '극장' }).getAttribute('aria-pressed')).toBe('true')
    expect(persist).not.toHaveBeenCalled()
  })

  it('로고가 나중에 저장되면 열린 상세의 칩과 볼 수 있는 곳에 바로 붙는다', async () => {
    const logo = platformList[0]?.logoUrl
    let served: Platform[] = platformList.map(({ key, name, theater }) => ({ key, name, theater }))
    fetchMock.mockImplementation(async (request: Request) => {
      if (new URL(request.url).pathname === '/api/platforms') return Response.json({ platforms: served })
      return fetchLibrary(request)
    })
    const providers = (logoUrl?: string) => ({ region: 'KR', scope: 'title' as const, fetchedAt: '2026-11-30T03:00:00.000Z', items: [
      { key: 'netflix', name: '넷플릭스', platform: '넷플릭스', logoUrl },
    ] })
    works = [{ ...tmdbMovie, watchProviders: providers() }]
    const { client, container } = open('/works/dune-2')
    const section = await screen.findByRole('region', { name: '볼 수 있는 곳' })
    const group = screen.getByRole('group', { name: '플랫폼' })
    await waitFor(() => expect(within(group).getByRole('button', { name: '넷플릭스' }).hasAttribute('data-available')).toBe(true))
    expect(container.querySelector(`img[src="${logo}"]`)).toBeNull()
    served = platformList
    works = [{ ...tmdbMovie, watchProviders: providers(logo) }]
    act(() => applyWorkEvent(client, { workId: '', change: 'platforms' }))
    await waitFor(() => expect(within(group).getByRole('button', { name: '넷플릭스' }).querySelector(`img[src="${logo}"]`)).toBeTruthy())
    await waitFor(() => expect(section.querySelector(`img[src="${logo}"]`)).toBeTruthy())
    expect(persist).not.toHaveBeenCalled()
  })

  it('시즌은 시리즈 기준임을, 빈 결과는 없음을 알린다', async () => {
    works = [{ ...tmdbMovie, type: 'tv', watchProviders: { region: 'KR', scope: 'series', fetchedAt: '2026-11-30T03:00:00.000Z', items: [] } }]
    open('/works/dune-2')
    const section = await screen.findByRole('region', { name: '볼 수 있는 곳' })
    expect(section.textContent).toContain('정액제로 볼 수 있는 곳이 없어요.')
    expect(section.textContent).toContain('시리즈 기준')
    cleanup()
    works = [tmdbMovie]
    open('/works/dune-2')
    await screen.findByRole('heading', { name: '듄: 파트 2' })
    expect(screen.queryByRole('region', { name: '볼 수 있는 곳' })).toBeNull()
  })
})

describe('상세에서 상태 해제', () => {
  it('현재 상태를 다시 누르면 같은 상세에서 빠지고, 다시 선택하면 기록이 복구된다', async () => {
    works = [{ ...sampleWorks[0]!, source: 'tmdb', review: '보존할 한줄평' }, book]
    const { user, router } = open('/works/dune-2')
    const done = await screen.findByRole('button', { name: '봤어요', pressed: true })
    expect(screen.queryByRole('button', { name: '더보기' })).toBeNull()
    await user.click(done)
    await waitFor(() => expect(works[0]?.removed).toBe(true))
    expect(screen.getByRole('button', { name: '봤어요', pressed: false })).toBeTruthy()
    expect(screen.queryByRole('textbox', { name: '한줄평' })).toBeNull()
    expect(router.state.location.pathname).toBe('/works/dune-2')
    await user.click(screen.getByRole('button', { name: '봤어요' }))
    await waitFor(() => expect(works[0]?.removed).toBe(false))
    expect(screen.getByRole('button', { name: '봤어요', pressed: true })).toBeTruthy()
    expect(screen.getByRole('textbox', { name: '한줄평' })).toHaveProperty('value', '보존할 한줄평')
    expect(persist.mock.calls).toEqual([['dune-2', { status: null }], ['dune-2', { status: 'done' }]])
    expect(router.state.location.pathname).toBe('/works/dune-2')
  })

  it('빼면 뺐다고 알리고, 되돌리기는 빼기 전 상태로 돌려놓는다', async () => {
    works = [{ ...sampleWorks[0]!, status: 'dropped' }]
    const { user } = open('/works/dune-2')
    expect(screen.queryByText('보관함에서 뺐어요.')).toBeNull()
    await user.click(await screen.findByRole('button', { name: '하차', pressed: true }))
    expect(screen.getByText('보관함에서 뺐어요.')).toBeTruthy()
    await waitFor(() => expect(works[0]?.removed).toBe(true))
    await user.click(screen.getByRole('button', { name: '되돌리기' }))
    await waitFor(() => expect(works[0]?.removed).toBe(false))
    expect(screen.getByRole('button', { name: '하차', pressed: true })).toBeTruthy()
    expect(screen.queryByText('보관함에서 뺐어요.')).toBeNull()
    expect(persist.mock.calls).toEqual([['dune-2', { status: null }], ['dune-2', { status: 'dropped' }]])
  })
})

describe('찜한 작품의 상세', () => {
  it('별점을 주면 봤어요로 바꾸고, 그 전에는 날짜와 회차를 묻지 않는다', async () => {
    works = [{ ...book, id: 'the-bear', type: 'tv', title: '더 베어 시즌 3', status: 'wishlist' }]
    const { user } = open('/works/the-bear')
    const slider = await screen.findByRole('slider', { name: '별점' })
    expect(screen.queryByLabelText('시작일')).toBeNull()
    expect(screen.queryByLabelText('완료일')).toBeNull()
    expect(screen.queryByRole('region', { name: '회차 기록' })).toBeNull()
    slider.focus()
    await user.keyboard('4')
    expect(screen.getByRole('button', { name: '봤어요', pressed: true })).toBeTruthy()
    await waitFor(() => expect(persist.mock.calls).toEqual([['the-bear', { rating: 8, status: 'done' }]]))
    await waitFor(() => expect(screen.getByLabelText<HTMLInputElement>('완료일').value).toBe(serverDay))
    expect(screen.getByRole('region', { name: '회차 기록' })).toBeTruthy()
    // Only the wishlist moves: a rating never changes any other status.
    await user.click(screen.getByRole('button', { name: '하차' }))
    slider.focus()
    await user.keyboard('2')
    await waitFor(() => expect(persist).toHaveBeenLastCalledWith('the-bear', { rating: 4 }))
    expect(screen.getByRole('button', { name: '하차', pressed: true })).toBeTruthy()
  })

  it('이미 적어 둔 날짜는 찜이어도 보여 준다', async () => {
    works = [{ ...book, status: 'wishlist', startedAt: '2026-10-01' }]
    open('/works/human-acts')
    expect((await screen.findByLabelText<HTMLInputElement>('시작일')).value).toBe('2026-10-01')
  })
})

describe('한줄평 입력', () => {
  it('붙여 넣은 줄바꿈은 빈칸으로 바꾸고, Enter는 줄을 바꾸지 않고 입력을 마친다', async () => {
    const { user } = open('/works/human-acts')
    const review = await screen.findByRole<HTMLTextAreaElement>('textbox', { name: '한줄평' })
    await user.click(review)
    await user.paste('첫 줄\r\n둘째 줄')
    expect(review.value).toBe('첫 줄 둘째 줄')
    await user.keyboard('{Enter}')
    expect(review.value).toBe('첫 줄 둘째 줄')
    expect(document.activeElement).not.toBe(review)
    await waitFor(() => expect(works.find((work) => work.id === book.id)?.review).toBe('첫 줄 둘째 줄'))
  })
})

describe('폰 화면', () => {
  beforeEach(() => {
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: query === '(max-width: 560px)', media: query, addEventListener() {}, removeEventListener() {},
    }))
  })
  const tabs = () => screen.findByRole('navigation', { name: '주 메뉴' })

  it('메뉴는 아래 탭 막대 하나에 있고, 가운데 버튼이 빠른 기록을 연다', async () => {
    const { user, router } = open('/')
    const bar = await tabs()
    expect(within(bar).getAllByRole('link').map((link) => link.textContent)).toEqual(['홈', '보관함', '통계', '추천'])
    // 기록 in the middle is an icon only; its name is for screen readers.
    expect([...bar.children].map((item) => item.textContent)).toEqual(['홈', '보관함', '', '통계', '추천'])
    expect(screen.getAllByRole('navigation', { name: '주 메뉴' })).toHaveLength(1)
    expect(within(bar).getByRole('link', { current: 'page' }).textContent).toBe('홈')
    await user.click(within(bar).getByRole('link', { name: '보관함' }))
    expect(await screen.findByRole('heading', { name: '보관함', level: 1 })).toBeTruthy()
    expect(router.state.location.pathname).toBe('/library')
    await waitFor(() => expect(within(bar).getByRole('link', { current: 'page' }).textContent).toBe('보관함'))
    await user.click(within(bar).getByRole('button', { name: '작품 기록' }))
    expect(await screen.findByRole('combobox', { name: /검색|제목/ })).toBeTruthy()
  })

  it('작품 화면에는 위 막대 대신 뒤로 가기만 있고, 설정은 온 화면으로 돌아간다', async () => {
    const { user, router } = open('/library?type=book')
    await user.click(await screen.findByRole('button', { name: '계정 메뉴' }))
    await user.click(screen.getByRole('link', { name: '설정' }))
    expect(await screen.findByRole('heading', { name: '설정', level: 1 })).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '뒤로' }))
    await screen.findByRole('navigation', { name: '작품 유형' })
    expect(router.state.location.search).toMatchObject({ type: 'book' })
    await user.click(await screen.findByRole('link', { name: '소년이 온다' }))
    expect(await screen.findByRole('heading', { name: '소년이 온다', level: 1 })).toBeTruthy()
    await waitFor(() => expect(screen.queryByRole('button', { name: '계정 메뉴' })).toBeNull())
    expect(screen.getAllByRole('button', { name: '뒤로' })).toHaveLength(1)
    expect(await tabs()).toBeTruthy()
    cleanup()
    // Opened by its address: nothing to go back to, so it leads to a fixed page.
    open('/settings')
    await screen.findByRole('heading', { name: '설정', level: 1 })
    expect(within(screen.getByRole('banner')).getByRole('link', { name: '홈' }).getAttribute('href')).toBe('/')
    cleanup()
    open('/works/human-acts')
    await screen.findByRole('heading', { name: '소년이 온다', level: 1 })
    const main = screen.getByRole('main')
    expect(within(main).getByRole('link', { name: '보관함' }).getAttribute('href')).toBe('/library')
  })

  it('지금 탭을 다시 누르면 맨 위로 가고, 맨 위에서 누르면 조건을 지운다', async () => {
    const { user, router } = open('/library?status=done')
    const library = within(await tabs()).getByRole('link', { name: '보관함' })
    await screen.findByRole('link', { name: '듄: 파트 2' })
    vi.stubGlobal('scrollY', 900)
    const scrollTo = vi.mocked(window.scrollTo)
    scrollTo.mockClear()
    await user.click(library)
    expect(scrollTo).toHaveBeenCalledWith({ top: 0, behavior: 'smooth' })
    expect(router.state.location.search).toMatchObject({ status: 'done' })
    vi.stubGlobal('scrollY', 0)
    await user.click(library)
    await waitFor(() => expect(router.state.location.search).not.toHaveProperty('status', 'done'))
    expect(await screen.findByRole('link', { name: '소년이 온다' })).toBeTruthy()
  })

  it('보관함은 조건 옆에 개수를 두고, 검색은 버튼으로 열고 닫으면 검색어를 지운다', async () => {
    const { user, router } = open('/library')
    await screen.findByRole('link', { name: '듄: 파트 2' })
    expect(screen.getByRole('status').textContent).toBe('4개')
    expect(screen.queryByRole('searchbox')).toBeNull()
    await user.click(screen.getByRole('button', { name: '보관함 검색' }))
    const input = screen.getByRole('searchbox', { name: '보관함 검색' })
    expect(document.activeElement).toBe(input)
    await user.type(input, '소년')
    await waitFor(() => expect(screen.getByRole('status').textContent).toBe('1개'))
    expect(router.state.location.search).toMatchObject({ q: '소년' })
    // Enter only puts the keyboard away; the results are already there.
    await user.keyboard('{Enter}')
    expect(document.activeElement).not.toBe(input)
    screen.getByRole('button', { name: '검색 닫기' }).focus()
    await user.keyboard('{Enter}')
    await waitFor(() => expect(screen.queryByRole('searchbox')).toBeNull())
    expect(router.state.location.search).not.toHaveProperty('q', '소년')
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: '보관함 검색' })))
    await waitFor(() => expect(screen.getByRole('status').textContent).toBe('4개'))
    cleanup()
    // A search in the address is open from the start.
    open('/library?q=%EC%86%8C%EB%85%84')
    expect(await screen.findByRole('searchbox')).toHaveProperty('value', '소년')
  })
})

describe('회차 기록', () => {
  it('1회차가 없으면 안내만 보이고, 첫 완료 뒤에 1회차가 생긴다', async () => {
    const { user } = open('/works/human-acts')
    expect(await screen.findByText(/아직 1회차가 없어요/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: '새 회차' })).toBeNull()
    rounds[book.id] = [{ number: 1, finishedAt: serverDay, rating: null, platform: null, createdAt: 'x', updatedAt: 'x' }]
    await user.click(screen.getByRole('button', { name: '다 읽었어요' }))
    const timeline = await screen.findByRole('list')
    expect(within(timeline).getByText('1회차')).toBeTruthy()
    expect(await screen.findByRole('button', { name: '새 회차' })).toBeTruthy()
  })

  it('새 회차를 오늘 날짜로 저장하고, 실패하면 같은 요청으로 다시 시도한다', async () => {
    const { user } = open('/works/dune-2')
    await user.click(await screen.findByRole('button', { name: '새 회차' }))
    const form = screen.getByRole('form', { name: '2회차 남기기' })
    const now = new Date()
    const today = `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, '0')}-${String(now.getDate()).padStart(2, '0')}`
    expect(within(form).getByLabelText<HTMLInputElement>('완료일').value).toBe(today)
    const slider = within(form).getByRole('slider', { name: '별점' })
    slider.focus()
    await user.keyboard('4')
    await user.keyboard('{ArrowLeft}')
    await user.selectOptions(within(form).getByRole('combobox'), '왓챠')
    failNextRound.value = true
    await user.click(within(form).getByRole('button', { name: '저장' }))
    expect(await within(form).findByRole('alert')).toBeTruthy()
    await user.click(within(form).getByRole('button', { name: '다시 시도' }))
    await waitFor(() => expect(screen.queryByRole('form')).toBeNull())
    expect(roundCalls).toHaveLength(2)
    const [first, second] = roundCalls
    expect(first?.body).toEqual(second?.body)
    expect(first?.body).toMatchObject({ finishedAt: today, rating: 7, platform: '왓챠' })
    expect((first?.body as NewRound).requestId).toMatch(/^[\w-]+$/)
    const timeline = screen.getByRole('list')
    expect(within(timeline).getByText('2회차')).toBeTruthy()
    expect(within(timeline).getByLabelText('별점 3.5점')).toBeTruthy()
    // The entry itself is untouched.
    expect(works.find((work) => work.id === 'dune-2')?.rating).toBe(9)
    expect(persist).not.toHaveBeenCalled()
  })

  it('randomUUID가 없는 평문 HTTP에서도 새 회차를 열고, 재시도는 같은 키를 쓴다', async () => {
    // Plain-HTTP LAN pages are not secure contexts: crypto.randomUUID is missing there.
    const original = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(crypto), 'randomUUID')
    Object.defineProperty(crypto, 'randomUUID', { value: undefined, configurable: true })
    try {
      const { user } = open('/works/dune-2')
      await user.click(await screen.findByRole('button', { name: '새 회차' }))
      const form = screen.getByRole('form', { name: '2회차 남기기' })
      failNextRound.value = true
      await user.click(within(form).getByRole('button', { name: '저장' }))
      expect(await within(form).findByRole('alert')).toBeTruthy()
      await user.click(within(form).getByRole('button', { name: '다시 시도' }))
      await waitFor(() => expect(screen.queryByRole('form')).toBeNull())
      const [first, second] = roundCalls.map((call) => (call.body as NewRound).requestId)
      expect(first).toMatch(/^[0-9a-f]{32}$/)
      expect(second).toBe(first)
      expect(rounds['dune-2']).toHaveLength(2)
    } finally {
      delete (crypto as { randomUUID?: unknown }).randomUUID
      if (original && !('randomUUID' in crypto)) Object.defineProperty(crypto, 'randomUUID', original)
    }
  })

  it('추가 회차를 고치고 Esc로 닫는다', async () => {
    rounds['dune-2']?.push({ number: 2, finishedAt: '2026-01-02', rating: 6, platform: '극장', createdAt: 'a', updatedAt: 'a' })
    const { user } = open('/works/dune-2')
    expect(screen.queryByRole('button', { name: '1회차 고치기' })).toBeNull()
    await user.click(await screen.findByRole('button', { name: '2회차 고치기' }))
    let form = screen.getByRole('form', { name: '2회차 고치기' })
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('form')).toBeNull()
    await user.click(screen.getByRole('button', { name: '2회차 고치기' }))
    form = screen.getByRole('form', { name: '2회차 고치기' })
    const date = within(form).getByLabelText<HTMLInputElement>('완료일')
    expect(date.value).toBe('2026-01-02')
    fireEvent.change(date, { target: { value: '2026-02-03' } })
    await user.click(within(form).getByRole('button', { name: '저장' }))
    await waitFor(() => expect(screen.queryByRole('form')).toBeNull())
    expect(roundCalls).toEqual([{ method: 'PATCH', body: { finishedAt: '2026-02-03', rating: 6, platform: '극장' } }])
    expect(screen.getByText('2026.02.03')).toBeTruthy()
  })

  it('날짜 없이 회차를 남기고, 확인 뒤에 지운다', async () => {
    rounds['dune-2']?.push({ number: 2, finishedAt: '2026-01-02', rating: 6, platform: '극장', createdAt: 'a', updatedAt: 'a' })
    const { user } = open('/works/dune-2')
    await user.click(await screen.findByRole('button', { name: '새 회차' }))
    const form = screen.getByRole('form', { name: '3회차 남기기' })
    await user.click(within(form).getByRole('button', { name: '완료일 지우기' }))
    await user.click(within(form).getByRole('button', { name: '저장' }))
    await waitFor(() => expect(screen.queryByRole('form')).toBeNull())
    expect(roundCalls.at(-1)?.body).toMatchObject({ finishedAt: null })
    await user.click(screen.getByRole('button', { name: '2회차 지우기' }))
    expect(screen.queryByText('2회차')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '2회차 정말 지우기' }))
    await waitFor(() => expect(screen.queryByText('2026.01.02')).toBeNull())
    expect(within(screen.getByRole('list')).getByText('2회차')).toBeTruthy()
  })
})

describe('계정 설정', () => {
  it('계정 메뉴에서 설정으로 가고, 전체 보기와 제목 표시를 바꾼 필드만 서버에 저장한다', async () => {
    const { user, container } = open('/')
    await screen.findByRole('heading', { name: '듄: 파트 2' })
    await user.click(screen.getByRole('button', { name: '계정 메뉴' }))
    await user.click(screen.getByRole('link', { name: '설정' }))
    expect(await screen.findByRole('heading', { name: '설정', level: 1 })).toBeTruthy()
    // The menu closed on navigation.
    expect(screen.queryByRole('link', { name: '백업·내보내기' })).toBeNull()
    const layout = screen.getByRole('group', { name: '‘전체’ 탭 보기' })
    await waitFor(() => expect(within(layout).getByRole<HTMLInputElement>('radio', { name: /가로 카드/ }).checked).toBe(true))
    const titles = screen.getByRole<HTMLInputElement>('checkbox', { name: /제목 항상 표시/ })
    expect(titles.checked).toBe(false)
    expect(container.querySelector('.always-titles')).toBeNull()
    await user.click(within(layout).getByRole('radio', { name: /갤러리 벽/ }))
    await waitFor(() => expect(settings.libraryLayout).toBe('b'))
    await user.click(titles)
    await waitFor(() => expect(settings.alwaysTitles).toBe(true))
    expect(settingsCalls).toEqual([{ libraryLayout: 'b' }, { alwaysTitles: true }])
    expect(container.querySelector('.always-titles')).toBeTruthy()
    await user.click(screen.getByRole('link', { name: '보관함' }))
    await waitFor(() => expect(container.querySelector('[data-layout="b"] .card-poster')).toBeTruthy())
  })

  it('정보에 TMDB 로고와 공식 문구, JustWatch 출처를 둔다', async () => {
    open('/settings')
    const about = await screen.findByRole('region', { name: '정보' })
    expect(within(about).getByRole('img', { name: 'TMDB' }).getAttribute('src')).toBeTruthy()
    expect(within(about).getByText('This product uses the TMDB API but is not endorsed or certified by TMDB.').getAttribute('lang')).toBe('en')
    expect(about.textContent).toContain('JustWatch 제공')
  })

  it('새 클라이언트는 서버에 저장된 값으로 시작한다', async () => {
    settings = { libraryLayout: 'b', alwaysTitles: true, groupSeries: false, groupedSeries: [] }
    const { container } = open('/library')
    await waitFor(() => expect(container.querySelector('[data-layout="b"]')).toBeTruthy())
    expect(container.querySelector('.always-titles')).toBeTruthy()
  })

  it('알 수 없는 값은 A와 기본값으로 본다', async () => {
    settings = JSON.parse('{"libraryLayout":"gallery","alwaysTitles":"yes"}') as Settings
    const { container } = open('/library')
    await waitFor(() => expect(container.querySelector('[data-layout="a"] .card-landscape')).toBeTruthy())
    expect(container.querySelector('.always-titles')).toBeNull()
  })

  it('설정을 받기 전에는 전체 탭을 그리지 않고, 받지 못하면 A로 보여 준다', async () => {
    const gate = deferred<void>()
    fetchMock.mockImplementation(async (request: Request) => {
      if (new URL(request.url).pathname === '/api/settings') {
        await gate.promise
        return unavailable()
      }
      return fetchLibrary(request)
    })
    const { container } = open('/library')
    expect(await screen.findByText('작품을 불러오는 중…')).toBeTruthy()
    await new Promise((done) => setTimeout(done, 20))
    expect(container.querySelector('.work-card')).toBeNull()
    gate.resolve()
    await waitFor(() => expect(container.querySelector('[data-layout="a"] .card-landscape')).toBeTruthy())
    expect(settingsCalls).toEqual([])
  })

  it('저장에 실패하면 이 변경만 되돌리고, 다시 시도는 같은 값을 보낸다', async () => {
    const { user } = open('/settings')
    const layout = await screen.findByRole('group', { name: '‘전체’ 탭 보기' })
    const a = within(layout).getByRole<HTMLInputElement>('radio', { name: /가로 카드/ })
    const b = within(layout).getByRole<HTMLInputElement>('radio', { name: /갤러리 벽/ })
    await waitFor(() => expect(a.checked).toBe(true))
    failNextSettings.value = true
    await user.click(b)
    expect((await screen.findByRole('alert')).textContent).toContain('설정을 저장하지 못했어요.')
    await waitFor(() => expect(a.checked).toBe(true))
    expect(settings.libraryLayout).toBe('a')
    await user.click(screen.getByRole('button', { name: '다시 시도' }))
    await waitFor(() => expect(b.checked).toBe(true))
    expect(settings.libraryLayout).toBe('b')
    expect(settingsCalls).toEqual([{ libraryLayout: 'b' }, { libraryLayout: 'b' }])
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('다른 기기에서 바꾸면 settings 이벤트로 다시 받는다', async () => {
    const { client, container } = open('/library')
    await waitFor(() => expect(container.querySelector('[data-layout="a"]')).toBeTruthy())
    settings = { libraryLayout: 'b', alwaysTitles: false, groupSeries: false, groupedSeries: [] }
    act(() => applyWorkEvent(client, { workId: '', change: 'settings' }))
    await waitFor(() => expect(container.querySelector('[data-layout="b"]')).toBeTruthy())
  })
})

describe('AI 설정', () => {
  it('꺼져 있으면 이유와 빈 변수 이름을 보여 주고 연결 테스트를 막는다', async () => {
    open('/settings')
    const section = await screen.findByRole('region', { name: 'AI' })
    await waitFor(() => expect(within(section).getByText('꺼짐')).toBeTruthy())
    expect(section.textContent).toContain('LLM_ENABLED를 켜면')
    for (const name of ['LLM_API_KEY', 'LLM_MODEL_FAST', 'LLM_MODEL_BATCH']) expect(within(section).getByText(name).tagName).toBe('CODE')
    expect(within(section).getAllByText('없음')).toHaveLength(2)
    expect(within(section).getByRole<HTMLButtonElement>('button', { name: '연결 테스트' }).disabled).toBe(true)
    expect(aiTestCalls.value).toBe(0)
    // The rest of the settings page still works.
    expect(screen.getByRole('group', { name: '‘전체’ 탭 보기' })).toBeTruthy()
  })

  it('켰지만 설정이 부족하면 부족한 항목을 알려 준다', async () => {
    aiStatus = { enabled: true, configured: false, missing: ['LLM_API_KEY'], modelFast: 'fast-model', modelBatch: 'batch-model' }
    open('/settings')
    const section = await screen.findByRole('region', { name: 'AI' })
    await waitFor(() => expect(within(section).getByText('설정 부족')).toBeTruthy())
    expect(within(section).getByRole('status').textContent).toContain('서버 설정이 부족해요.')
    expect(within(section).getByText('LLM_API_KEY')).toBeTruthy()
    expect(within(section).getByText('fast-model')).toBeTruthy()
    expect(within(section).getByRole<HTMLButtonElement>('button', { name: '연결 테스트' }).disabled).toBe(true)
  })

  it('연결 테스트는 누를 때만 보내고 진행·성공을 알린다', async () => {
    aiStatus = aiReady
    const gate = deferred<void>()
    aiTest = async () => { await gate.promise; return Response.json({ state: 'ok', model: 'fast-model', attempts: 1, durationMs: 1234 } satisfies AITestResult) }
    const { user } = open('/settings')
    const section = await screen.findByRole('region', { name: 'AI' })
    const button = await within(section).findByRole<HTMLButtonElement>('button', { name: '연결 테스트' })
    await waitFor(() => expect(button.disabled).toBe(false))
    expect(aiTestCalls.value).toBe(0)
    await user.click(button)
    const busy = within(section).getByRole<HTMLButtonElement>('button', { name: '확인하는 중…' })
    expect(busy.disabled).toBe(true)
    expect(busy.getAttribute('aria-busy')).toBe('true')
    expect(within(section).getByRole('status').textContent).toContain('연결하는 중')
    gate.resolve()
    await waitFor(() => expect(within(section).getByRole('status').textContent).toBe('연결됐어요. fast-model · 1.2초'))
    expect(aiTestCalls.value).toBe(1)
    expect(within(section).getByRole('button', { name: '연결 테스트' }).getAttribute('aria-describedby')).toBeTruthy()
  })

  it('실패하면 종류에 맞는 짧은 이유를 alert로 알리고 다시 시도할 수 있다', async () => {
    aiStatus = aiReady
    aiTest = aiResult({ state: 'failed', errorKind: 'auth', model: 'fast-model', attempts: 1, durationMs: 40 })
    const { user } = open('/settings')
    const section = await screen.findByRole('region', { name: 'AI' })
    const button = await within(section).findByRole<HTMLButtonElement>('button', { name: '연결 테스트' })
    await waitFor(() => expect(button.disabled).toBe(false))
    await user.click(button)
    expect((await within(section).findByRole('alert')).textContent).toBe('연결하지 못했어요. 키가 맞지 않아요. LLM_API_KEY를 확인해 주세요.')
    aiTest = async () => Response.json({ status: 409 }, { status: 409 })
    await user.click(within(section).getByRole('button', { name: '연결 테스트' }))
    await waitFor(() => expect(within(section).getByRole('alert').textContent).toContain('이미 확인하는 중이에요.'))
    aiTest = aiResult({ state: 'failed', errorKind: 'timeout', attempts: 1, durationMs: 30000 })
    await user.click(within(section).getByRole('button', { name: '연결 테스트' }))
    await waitFor(() => expect(within(section).getByRole('alert').textContent).toContain('응답이 늦어요.'))
    expect(aiTestCalls.value).toBe(3)
  })

  it('AI 상태를 못 받아도 설정 화면과 보관함은 그대로 쓴다', async () => {
    fetchMock.mockImplementation(async (request: Request) =>
      new URL(request.url).pathname.startsWith('/api/ai/') ? unavailable() : fetchLibrary(request))
    const { user } = open('/settings')
    const section = await screen.findByRole('region', { name: 'AI' })
    await waitFor(() => expect(section.textContent).toContain('AI 상태를 불러오지 못했어요.'))
    expect(within(section).queryByRole('alert')).toBeNull()
    expect(within(section).queryByRole('button', { name: '연결 테스트' })).toBeNull()
    await user.click(screen.getByRole('link', { name: '보관함' }))
    expect(await screen.findByRole('link', { name: '듄: 파트 2' })).toBeTruthy()
  })
})

describe('유튜브 AI 요약', () => {
  const empty: AISummary = { availability: 'ready', status: 'none', summary: [], aiTags: [], userTags: [] }
  const lines = ['첫날은 아사쿠사 위주로 걷는 동선', '둘째 날 숙소를 옮겨 이동을 줄인 팁', '마지막 날 공항 근처 맛집']
  let summary: AISummary
  let posts: { regenerate?: boolean }[]
  let nextPost: (() => Response) | undefined

  beforeEach(() => {
    summary = empty
    posts = []
    nextPost = undefined
    fetchMock.mockImplementation(async (request: Request) => {
      const path = new URL(request.url).pathname
      if (path === '/api/works/youtube-sample/ai/summary') {
        if (request.method === 'GET') return Response.json(summary)
        posts.push(await request.json())
        if (nextPost) return nextPost()
        summary = { ...summary, status: 'queued', jobId: 'j1', reason: undefined }
        return Response.json(summary, { status: 202 })
      }
      return fetchLibrary(request)
    })
  })

  const block = async () => screen.findByRole('region', { name: 'AI 요약' })

  it('누를 때만 요청하고 대기·진행·완료를 이벤트로 갱신한다', async () => {
    const { user, client } = open('/works/youtube-sample')
    const section = await block()
    const button = await within(section).findByRole('button', { name: 'AI 요약 만들기' })
    expect(posts).toHaveLength(0)
    await user.click(button)
    await waitFor(() => expect(within(section).getByRole('status').textContent).toBe('요약을 기다리는 중…'))
    expect(posts).toEqual([{ regenerate: false }])
    expect(section.getAttribute('aria-busy')).toBe('true')
    expect(within(section).getByRole<HTMLButtonElement>('button', { name: 'AI 요약 만들기' }).disabled).toBe(true)

    summary = { ...summary, status: 'running' }
    act(() => applyWorkEvent(client, { workId: 'youtube-sample', change: 'ai', aiStatus: 'running' }))
    await waitFor(() => expect(within(section).getByRole('status').textContent).toBe('요약하는 중…'))

    summary = { ...summary, status: 'done', summary: lines, aiTags: ['도쿄', '맛집'], userTags: ['여행'], source: 'ytdlp', model: 'batch-model' }
    act(() => applyWorkEvent(client, { workId: 'youtube-sample', change: 'ai', aiStatus: 'done' }))
    await waitFor(() => expect(within(section).getAllByRole('listitem').map((item) => item.textContent)).toContain('첫날은 아사쿠사 위주로 걷는 동선'))
    expect(section.getAttribute('aria-busy')).toBeNull()
    expect(within(section).getByText('자막 기반')).toBeTruthy()
    // Tags: mine and AI's are separate lists with distinct chips.
    const mine = within(section).getByRole('list', { name: '내 태그' })
    const ai = within(section).getByRole('list', { name: 'AI 태그' })
    expect(within(mine).getByText('#여행').className).toBe('tag-user')
    expect(within(ai).getAllByRole('listitem').map((item) => [item.textContent, item.className])).toEqual([['#도쿄', 'tag-ai'], ['#맛집', 'tag-ai']])

    await user.click(within(section).getByRole('button', { name: '다시 요약' }))
    expect(posts.at(-1)).toEqual({ regenerate: true })
  })

  it('실패는 alert로, 건너뜀은 status로 이유를 짧게 알린다', async () => {
    summary = { ...empty, status: 'failed', reason: 'quota' }
    const { client } = open('/works/youtube-sample')
    const section = await block()
    await waitFor(() => expect(within(section).getByRole('alert').textContent).toBe('요약하지 못했어요. 사용 한도를 넘었어요.'))
    expect(within(section).getByRole('button', { name: 'AI 요약 만들기' }).getAttribute('aria-describedby')).toBe(within(section).getByRole('alert').id)
    summary = { ...empty, status: 'skipped', reason: 'no_source' }
    act(() => applyWorkEvent(client, { workId: 'youtube-sample', change: 'ai', aiStatus: 'skipped' }))
    await waitFor(() => expect(within(section).getByRole('status').textContent).toBe('자막과 설명이 없어 요약할 수 없어요.'))
    expect(within(section).queryByRole('alert')).toBeNull()
  })

  it('다시 누르는 동안에는 이전 이유 대신 대기만 알리고, 재시도 대기는 이유를 함께 알린다', async () => {
    summary = { ...empty, status: 'failed', reason: 'quota' }
    const sent = deferred<Response>()
    const { user } = open('/works/youtube-sample')
    const section = await block()
    fetchMock.mockImplementationOnce(() => sent.promise)
    await user.click(await within(section).findByRole('button', { name: 'AI 요약 만들기' }))
    await waitFor(() => expect(within(section).getByRole('status').textContent).toBe('요약을 기다리는 중…'))
    summary = { ...empty, status: 'queued', reason: 'rate_limited', jobId: 'j1' }
    await act(async () => { sent.resolve(Response.json(summary, { status: 202 })) })
    await waitFor(() => expect(within(section).getByRole('status').textContent).toBe('요청이 많아요. 잠시 뒤에 다시 해 주세요. 곧 다시 시도해요.'))
  })

  it('요청이 실패하면 알리고 다시 누를 수 있다', async () => {
    nextPost = unavailable
    const { user } = open('/works/youtube-sample')
    const section = await block()
    await user.click(await within(section).findByRole('button', { name: 'AI 요약 만들기' }))
    await waitFor(() => expect(within(section).getByRole('alert').textContent).toBe('요청하지 못했어요. 다시 시도해 주세요.'))
    expect(within(section).getByRole<HTMLButtonElement>('button', { name: 'AI 요약 만들기' }).disabled).toBe(false)
  })

  it('AI가 꺼져 있거나 설정이 부족하면 버튼 대신 설정 링크를 둔다', async () => {
    summary = { ...empty, availability: 'disabled', status: 'done', summary: lines, aiTags: ['도쿄'], source: 'description' }
    const { client } = open('/works/youtube-sample')
    const section = await block()
    await waitFor(() => expect(section.textContent).toContain('AI가 꺼져 있어요.'))
    expect(within(section).queryByRole('button')).toBeNull()
    expect(within(section).getByRole('link', { name: '설정 보기' }).getAttribute('href')).toBe('/settings')
    // A stored summary stays visible.
    expect(within(section).getByText('둘째 날 숙소를 옮겨 이동을 줄인 팁')).toBeTruthy()
    expect(within(section).getByText('설명 기반')).toBeTruthy()
    summary = { ...empty, availability: 'not_configured' }
    await act(() => client.invalidateQueries({ queryKey: ['ai-summary'] }))
    await waitFor(() => expect(section.textContent).toContain('AI 설정이 부족해요.'))
    expect(posts).toHaveLength(0)
  })

  it('요약을 못 받아도 별점과 상태는 그대로 바꾼다', async () => {
    fetchMock.mockImplementation(async (request: Request) =>
      new URL(request.url).pathname.endsWith('/ai/summary') ? unavailable() : fetchLibrary(request))
    open('/works/youtube-sample')
    const section = await block()
    await waitFor(() => expect(section.textContent).toContain('요약을 불러오지 못했어요.'))
    expect(within(section).queryByRole('alert')).toBeNull()
    const slider = screen.getByRole('slider', { name: '별점' })
    slider.focus()
    fireEvent.keyDown(slider, { key: '4' })
    fireEvent.click(screen.getByRole('button', { name: /봤어요/ }))
    await waitFor(() => expect(works.find((work) => work.id === 'youtube-sample')).toMatchObject({ rating: 8, status: 'done' }))
  })

  it('유튜브가 아닌 상세에는 요약 블록이 없다', async () => {
    open('/works/dune-2')
    await screen.findByRole('heading', { name: '듄: 파트 2' })
    expect(screen.queryByRole('region', { name: 'AI 요약' })).toBeNull()
    expect(fetchMock.mock.calls.some(([request]) => new URL((request as Request).url).pathname.includes('/ai/summary'))).toBe(false)
  })
})

describe('메뉴 닫기', () => {
  it('계정 메뉴는 바깥 누름과 Tab에 조용히 닫히고, Esc일 때만 버튼으로 돌아간다', async () => {
    const { user } = open('/')
    await screen.findByRole('heading', { name: '듄: 파트 2' })
    const trigger = screen.getByRole('button', { name: '계정 메뉴' })
    expect(trigger.getAttribute('aria-expanded')).toBe('false')
    expect(screen.queryByRole('link', { name: '설정' })).toBeNull()

    await user.click(trigger)
    expect(trigger.getAttribute('aria-expanded')).toBe('true')
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('link', { name: '설정' })).toBeNull()
    expect(document.activeElement).toBe(trigger)

    await user.click(trigger)
    await user.click(screen.getByRole('heading', { name: '듄: 파트 2' }))
    expect(screen.queryByRole('link', { name: '설정' })).toBeNull()
    expect(document.activeElement).not.toBe(trigger)

    // Tab walks through the items, then leaving the panel closes it and focus stays where it went.
    trigger.focus()
    await user.keyboard('{Enter}')
    await user.tab()
    expect(document.activeElement).toBe(screen.getByRole('link', { name: '설정' }))
    await user.tab()
    await user.tab()
    expect(document.activeElement).toBe(screen.getByRole('button', { name: /로그아웃/ }))
    await user.tab()
    expect(screen.queryByRole('link', { name: '설정' })).toBeNull()
    expect(document.activeElement).toBe(screen.getByRole('button', { name: '작품 기록' }))
    expect(trigger.getAttribute('aria-expanded')).toBe('false')
  })

  it('계정 메뉴의 바깥 링크는 한 번 눌러도 바로 이동한다', async () => {
    const { user, router } = open('/')
    await screen.findByRole('heading', { name: '듄: 파트 2' })
    await user.click(screen.getByRole('button', { name: '계정 메뉴' }))
    await user.click(within(screen.getByRole('navigation', { name: '주 메뉴' })).getByRole('link', { name: '통계' }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/stats'))
    expect(screen.queryByRole('link', { name: '설정' })).toBeNull()
  })

})

describe('카드의 플랫폼 표기', () => {
  const netflixLogo = `/api/images/${'c'.repeat(64)}.jpg`
  const list: Platform[] = [
    { key: 'netflix', name: '넷플릭스', logoUrl: netflixLogo }, { key: 'tving', name: '티빙' },
    { key: 'theater', name: '극장', theater: true },
  ]
  const cards: Work[] = [
    { ...book, id: 'm-netflix', type: 'movie', title: '넷플 영화', status: 'in_progress', platform: '넷플릭스', updatedAt: '2026-11-09T00:00:00Z' },
    { ...book, id: 't-theater', type: 'tv', title: '극장 시리즈', status: 'in_progress', platform: '극장', updatedAt: '2026-11-08T00:00:00Z' },
    { ...book, id: 't-legacy', type: 'tv', title: '옛 입력', status: 'in_progress', platform: '동네 비디오', updatedAt: '2026-11-07T00:00:00Z' },
    { ...book, id: 't-nologo', type: 'tv', title: '로고 없음', status: 'in_progress', platform: '티빙', updatedAt: '2026-11-06T00:00:00Z' },
    { ...book, id: 'm-none', type: 'movie', title: '그냥 영화', status: 'in_progress', updatedAt: '2026-11-05T00:00:00Z' },
    { ...book, id: 't-none', type: 'tv', title: '그냥 시리즈', status: 'in_progress', updatedAt: '2026-11-04T00:00:00Z' },
    { ...book, id: 'b-odd', type: 'book', title: '책 기록', status: 'in_progress', platform: '넷플릭스', updatedAt: '2026-11-03T00:00:00Z' },
  ]
  const slot = (scope: ParentNode, title: string) => within(scope as HTMLElement).getByRole('link', { name: title }).querySelector('.overlay-type')

  beforeEach(() => {
    works = cards
    fetchMock.mockImplementation(async (request: Request) => {
      if (new URL(request.url).pathname === '/api/platforms') return Response.json({ platforms: list })
      return fetchLibrary(request)
    })
  })

  it('홈의 가로 카드와 포스터 카드에 고른 플랫폼을 로고와 이름으로 보여 준다', async () => {
    open('/')
    const watching = await screen.findByRole('region', { name: '보는 중' })
    await waitFor(() => expect(slot(watching, '넷플 영화')?.querySelector(`img[src="${netflixLogo}"]`)).toBeTruthy())
    expect(slot(watching, '넷플 영화')?.textContent).toBe('넷플릭스')
    expect(slot(watching, '넷플 영화')?.querySelector('img')?.getAttribute('alt')).toBe('')
    expect(slot(watching, '극장 시리즈')?.textContent).toBe('극장')
    expect(slot(watching, '극장 시리즈')?.querySelector('svg')).toBeTruthy()
    expect(slot(watching, '옛 입력')?.textContent).toBe('동네 비디오')
    expect(slot(watching, '옛 입력')?.querySelector('img, svg')).toBeNull()
    expect(slot(watching, '로고 없음')?.textContent).toBe('티빙')
    expect(slot(watching, '로고 없음')?.querySelector('img, svg')).toBeNull()
    // Nothing chosen: movies and TV both read OTT on landscape cards.
    expect(slot(watching, '그냥 영화')?.textContent).toBe('OTT')
    expect(slot(watching, '그냥 시리즈')?.textContent).toBe('OTT')
    expect(slot(watching, '책 기록')?.textContent).toBe('책')
    expect(within(watching).getByRole('link', { name: '넷플 영화' }).getAttribute('aria-description')).toBe('넷플릭스')

    const screenShelf = screen.getByRole('region', { name: '영화·OTT' })
    expect(slot(screenShelf, '넷플 영화')?.textContent).toBe('넷플릭스')
    // Posters gain a slot only for a chosen platform, and repeat it in the caption for touch screens.
    expect(slot(screenShelf, '그냥 시리즈')).toBeNull()
    const caption = (scope: ParentNode, title: string) => within(scope as HTMLElement).getByRole('link', { name: title }).querySelector('.caption-platform')
    expect(caption(screenShelf, '넷플 영화')?.textContent).toBe('넷플릭스')
    expect(caption(screenShelf, '넷플 영화')?.querySelector(`img[src="${netflixLogo}"]`)).toBeTruthy()
    expect(caption(screenShelf, '극장 시리즈')?.querySelector('svg')).toBeTruthy()
    expect(caption(screenShelf, '그냥 영화')).toBeNull()
    expect(caption(watching, '넷플 영화')).toBeNull()
    const bookShelf = screen.getByRole('region', { name: '책' })
    expect(slot(bookShelf, '책 기록')).toBeNull()
  })

  it('보관함 전체 A/B와 영화·OTT 탭에도 같은 표기를 쓴다', async () => {
    let view = open('/library')
    await waitFor(() => expect(view.container.querySelector('[data-layout="a"]')).toBeTruthy())
    expect(slot(view.container, '극장 시리즈')?.textContent).toBe('극장')
    cleanup()
    settings = { libraryLayout: 'b', alwaysTitles: false, groupSeries: false, groupedSeries: [] }
    view = open('/library')
    await waitFor(() => expect(view.container.querySelector('[data-layout="b"] .card-poster')).toBeTruthy())
    expect(slot(view.container, '넷플 영화')?.textContent).toBe('넷플릭스')
    expect(slot(view.container, '책 기록')).toBeNull()
    expect(view.container.querySelector('a[aria-label="넷플 영화"] .caption-platform')?.textContent).toBe('넷플릭스')
    cleanup()
    view = open('/library?type=screen')
    await waitFor(() => expect(view.container.querySelector('.grid-poster')).toBeTruthy())
    expect(slot(view.container, '옛 입력')?.textContent).toBe('동네 비디오')
    expect(slot(view.container, '그냥 영화')).toBeNull()
    expect(view.container.querySelector('a[aria-label="옛 입력"] .caption-platform')?.textContent).toBe('동네 비디오')
  })
})

describe('CSV 가져오기', () => {
  type Sent = { url: string; body: unknown; type: string | null }
  function importApi(reply: (commit: boolean) => Response) {
    const sent: Sent[] = []
    vi.stubGlobal('fetch', async (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
      const url = String(input instanceof Request ? input.url : input)
      if (url.includes('/api/import.csv')) {
        sent.push({ url, body: init?.body, type: new Headers(init?.headers).get('Content-Type') })
        return reply(url.includes('commit=true'))
      }
      return fetchWithSession(input)
    })
    return sent
  }
  const report = (commit: boolean) => ({
    committed: commit, total: 3, added: 1, duplicates: 1, invalid: 1, rounds: 1, columns: [], missing: ['platform', 'rounds', 'cast'], ignored: [],
    rows: [{ line: 3, title: '깨진 행', outcome: 'invalid', reason: '별점(rating)은 1~10 정수여야 해요(2 = 별 하나).' },
      { line: 4, title: '듄', outcome: 'duplicate', reason: '같은 작품이 이미 있어요.' }],
  })

  it('미리 보기로 건너뛸 행과 이유를 보여 주고, 확인해야 저장한다', async () => {
    const sent = importApi((commit) => Response.json(report(commit)))
    const { user } = open('/backup')
    const file = new File(['\uFEFFid,type\n'], 'my-library.csv', { type: 'text/csv' })
    await user.upload(await screen.findByLabelText('CSV 파일 고르기'), file)
    expect(await screen.findByText('미리 보기예요. 아직 저장하지 않았어요.')).toBeTruthy()
    expect(sent).toHaveLength(1)
    expect(sent[0]?.url).not.toContain('commit=true')
    expect(sent[0]?.body).toBe(file)
    expect(sent[0]?.type).toBe('text/csv')
    const rows = screen.getByRole('list', { name: '행별 결과' })
    expect(within(rows).getByText('3행 · 건너뜀')).toBeTruthy()
    expect(within(rows).getByText(/1~10 정수/)).toBeTruthy()
    expect(screen.getByText(/예전 형식이라 플랫폼·회차·출연 열이 없어요/)).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '1개 가져오기' }))
    expect((await screen.findByText('1개를 가져왔어요.')).getAttribute('role')).toBe('status')
    expect(sent).toHaveLength(2)
    expect(sent[1]?.url).toContain('commit=true')
  })

  it('파일 전체를 거부하면 서버의 이유를 알리고 아무것도 저장하지 않는다', async () => {
    const sent = importApi(() => Response.json({ status: 422, detail: 'UTF-8 CSV만 가져올 수 있어요.' }, { status: 422 }))
    const { user } = open('/backup')
    await user.upload(await screen.findByLabelText('CSV 파일 고르기'), new File(['x'], 'bad.csv', { type: 'text/csv' }))
    expect((await screen.findByRole('alert')).textContent).toBe('UTF-8 CSV만 가져올 수 있어요.')
    expect(sent.every((item) => !item.url.includes('commit=true'))).toBe(true)
    expect(screen.queryByRole('button', { name: /가져오기$/ })).toBeNull()
  })

  it('5MB를 넘는 파일은 보내지 않는다', async () => {
    const sent = importApi((commit) => Response.json(report(commit)))
    const { user } = open('/backup')
    const big = new File(['a'], 'big.csv', { type: 'text/csv' })
    Object.defineProperty(big, 'size', { value: 5 * 1024 * 1024 + 1 })
    await user.upload(await screen.findByLabelText('CSV 파일 고르기'), big)
    expect((await screen.findByRole('alert')).textContent).toContain('5MB')
    expect(sent).toEqual([])
  })
})
