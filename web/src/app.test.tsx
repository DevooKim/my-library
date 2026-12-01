import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { makeRouter } from './app'
import { galleryRows } from './artwork'
import { applyWorkEvent } from './events'
import { filterWorks, libraryPageSize } from './library'
import type { EntryPatch, NewRound, Round, RoundPatch, Work } from './api'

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
  const saved = { ...work, ...patch }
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
      rounds[id] = [...list, { number: list.length + 1, finishedAt: add.finishedAt ?? serverDay, rating: add.rating ?? null,
        platform: add.platform ?? null, createdAt: add.requestId ?? stamp, updatedAt: stamp }]
    }
  } else {
    rounds[id] = list.map((round) => String(round.number) === number ? { ...round, ...body as RoundPatch } as Round : round)
  }
  return Response.json({ rounds: rounds[id] })
}

async function fetchLibrary(request: Request) {
  const path = new URL(request.url).pathname
  if (request.method === 'GET' && path === '/api/works') return Response.json(works)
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
  persist.mockReset()
  fetchMock.mockReset()
  vi.stubGlobal('fetch', fetchWithSession)
  vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} })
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

  it('A/B, 유형, 상태, 정렬, 검색이 URL과 카드에 반영된다', async () => {
    const { user, container, router } = open('/library')
    expect(await screen.findByRole('button', { name: '가로 A', pressed: true })).toBeTruthy()
    expect(container.querySelector('[data-layout="a"] .card-landscape')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '갤러리 B' }))
    await waitFor(() => expect(container.querySelector('[data-layout="b"] .card-video')).toBeTruthy())
    expect(container.querySelector('[data-layout="b"] .card-poster')).toBeTruthy()
    await user.selectOptions(screen.getByRole('combobox', { name: '정렬' }), 'rating')
    await user.selectOptions(screen.getByRole('combobox', { name: '상태 필터' }), 'done')
    await user.type(screen.getByRole('searchbox'), '파트')
    await waitFor(() => expect(router.state.location.search).toMatchObject({ layout: 'b', sort: 'rating', status: 'done', q: '파트' }))
    expect(container.querySelectorAll('.work-card')).toHaveLength(1)
    expect(screen.getByRole('link', { name: '듄: 파트 2' })).toBeTruthy()
    await user.click(screen.getByRole('link', { name: '유튜브' }))
    expect(await screen.findByText('조건에 맞는 작품이 없어요.')).toBeTruthy()
    expect(screen.queryByRole('group', { name: '전체 보기' })).toBeNull()
  })

  it('키보드 별점, V1~V3 상태, 한줄평을 즉시 반영한다', async () => {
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
    await user.click(screen.getByLabelText('보기 옵션'))
    await user.click(screen.getByRole('radio', { name: 'V2 아이콘' }))
    expect(screen.getByRole('button', { name: '다 읽었어요', pressed: true }).querySelector('svg')).toBeTruthy()
    await user.click(screen.getByRole('radio', { name: 'V3 메뉴' }))
    const status = screen.getByRole('combobox', { name: '상태' })
    await user.selectOptions(status, 'dropped')
    expect((status as HTMLSelectElement).value).toBe('dropped')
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

it('존재하지 않는 상세는 404를 안내한다', async () => {
  open('/works/missing')
  expect(await screen.findByRole('heading', { name: '작품을 찾을 수 없어요.' })).toBeTruthy()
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
  function castApi(respond: () => Response) {
    const calls: string[] = []
    fetchMock.mockImplementation(async (request: Request) => {
      const path = new URL(request.url).pathname
      if (request.method === 'POST' && path.endsWith('/cast-refresh')) {
        calls.push(path)
        return respond()
      }
      return fetchLibrary(request)
    })
    return calls
  }

  it('상세에 출연진을 보여 주고, 새로 받으면 출연진만 바꾼다', async () => {
    works = [{ ...tmdbMovie, cast: ['예전 배우'] }]
    const calls = castApi(() => Response.json({ updated: true, work: { ...tmdbMovie, rating: 2, cast: ['티모시 샬라메', '젠데이아'] } }))
    const { user, client } = open('/works/dune-2')
    expect(await screen.findByText('출연 예전 배우')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '출연진 새로 받기' }))
    expect(await screen.findByText('출연 티모시 샬라메, 젠데이아')).toBeTruthy()
    expect(screen.getByRole('status').textContent).toContain('새로 받았어요')
    expect(calls).toEqual(['/api/works/dune-2/cast-refresh'])
    // Only cast is taken from the response; the record on screen is untouched.
    expect(client.getQueryData<Work>(['work', 'dune-2'])).toMatchObject({ rating: 9, platform: '극장', cast: ['티모시 샬라메', '젠데이아'] })
  })

  it('실패하거나 받을 정보가 없으면 기존 출연진을 그대로 둔다', async () => {
    works = [{ ...tmdbMovie, cast: ['예전 배우'] }]
    let fail = true
    castApi(() => fail ? Response.json({ status: 502 }, { status: 502 }) : Response.json({ updated: false, work: { ...tmdbMovie, cast: ['예전 배우'] } }))
    const { user } = open('/works/dune-2')
    await screen.findByText('출연 예전 배우')
    await user.click(screen.getByRole('button', { name: '출연진 새로 받기' }))
    expect((await screen.findByRole('alert')).textContent).toContain('받지 못했어요')
    expect(screen.getByText('출연 예전 배우')).toBeTruthy()
    fail = false
    await user.click(screen.getByRole('button', { name: '출연진 새로 받기' }))
    expect(await screen.findByText(/받을 출연진 정보가 없어요/)).toBeTruthy()
    expect(screen.getByText('출연 예전 배우')).toBeTruthy()
  })

  it('수동 작품과 책에는 출연진 받기를 두지 않는다', async () => {
    works = [{ ...tmdbMovie, source: 'manual' }, book]
    open('/works/dune-2')
    await screen.findByRole('heading', { name: '듄: 파트 2' })
    expect(screen.queryByRole('button', { name: '출연진 새로 받기' })).toBeNull()
    cleanup()
    open('/works/human-acts')
    await screen.findByRole('heading', { name: book.title })
    expect(screen.queryByRole('button', { name: '출연진 새로 받기' })).toBeNull()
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
})
