import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { makeRouter } from './app'
import { catalogPosterUrl } from './catalog-preview'
import { useSheetViewport } from './modal'
import { aiTimeout } from './quick-add'
import { looksLikeSentence } from './quick-ai'
import type { QuickParseItem, QuickParseResult, RegisterRequest, SearchItem, SearchResult, Work } from './api'

const existing: Work = {
  id: 'human-acts', type: 'book', title: '소년이 온다', creators: ['한강'], color: '#c07540', status: 'done',
  rating: 8, review: '기존 한줄평', platform: null, startedAt: null, finishedAt: '2026-10-01', updatedAt: '2026-11-01T00:00:00Z',
}
const dune: SearchItem = {
  type: 'movie', source: 'tmdb', sourceId: '693134', title: '듄: 파트 2', creators: ['드니 빌뇌브'], releaseDate: '2024-02-28',
  previewUrl: 'https://image.tmdb.org/t/p/w185/dune.jpg', more: false,
}
const duneBook: SearchItem = { type: 'book', source: 'kakao', sourceId: '9788937462788', title: '듄', creators: ['프랭크 허버트'], previewUrl: 'https://search1.kakaocdn.net/dune.jpg', more: false }
const ownedBook: SearchItem = { type: 'book', source: 'kakao', sourceId: '9788936434120', title: '소년이 온다', creators: ['한강'], workId: existing.id, more: false }
const video: SearchItem = { type: 'youtube', source: 'youtube', sourceId: 'BMMT97_eSI8', title: '샘플 영상', creators: ['채널'], durationSec: 1065, more: false }

type Handler = (request: Request) => Promise<Response> | Response
let works: Work[]
let searches: Request[]
let registrations: RegisterRequest[]
let searchHandler: Handler
let registerHandler: Handler
let undoHandler: Handler
let aiStatusHandler: Handler
let parseHandler: Handler
let parses: { text: string }[]

const searchResponse = (items: SearchItem[], extra: Partial<SearchResult> = {}) => Response.json({ items, failures: [], mode: 'text', ...extra })

function created(body: RegisterRequest, id = 'new-work'): Work {
  const title = body.manual?.title ?? (body.sourceId === dune.sourceId ? dune.title : '등록 작품')
  const status = body.status ?? (body.rating ? 'done' : 'wishlist')
  return {
    id, type: body.type, title, creators: [], color: '', status, rating: body.rating ?? null,
    review: body.review ?? null, platform: null, startedAt: status === 'in_progress' ? '2026-12-01' : null,
    finishedAt: status === 'done' ? '2026-12-01' : null, updatedAt: '2026-12-01T00:00:00Z',
  }
}

async function fetchMock(request: Request) {
  const url = new URL(request.url)
  const path = url.pathname
  if (request.method === 'GET' && path === '/api/catalog/detail' && url.searchParams.get('sourceId') === dune.sourceId) {
    return Response.json({ ...dune, description: '사막 행성의 이야기예요.', genres: ['SF'], cast: [],
      workId: works.find((work) => work.title === dune.title)?.id })
  }
  if (request.method === 'GET' && path === '/api/works') return Response.json(works)
  if (request.method === 'GET' && path === '/api/search') {
    searches.push(request)
    return searchHandler(request)
  }
  if (request.method === 'POST' && path === '/api/works') {
    const body = await request.clone().json() as RegisterRequest
    registrations.push(body)
    return registerHandler(request)
  }
  if (request.method === 'POST' && /\/undo-registration$/.test(path)) return undoHandler(request)
  if (request.method === 'GET' && path === '/api/ai/status') return aiStatusHandler(request)
  if (request.method === 'POST' && path === '/api/ai/quick-parse') {
    parses.push(await request.clone().json() as { text: string })
    return parseHandler(request)
  }
  const [, id] = /^\/api\/works\/([^/]+)$/.exec(path) ?? []
  const work = works.find((item) => item.id === id)
  if (request.method === 'GET' && work) return Response.json(work)
  return Response.json({ status: 404 }, { status: 404 })
}

beforeEach(() => {
  works = [existing]
  searches = []
  registrations = []
  parses = []
  // AI is unknown to most tests: the status call fails, so the AI row never shows.
  aiStatusHandler = () => Response.json({ status: 404 }, { status: 404 })
  parseHandler = () => Response.json({ status: 500 }, { status: 500 })
  searchHandler = () => searchResponse([dune, duneBook, ownedBook])
  registerHandler = async (request) => {
    const body = await request.json() as RegisterRequest
    const work = created(body)
    works = [work, ...works]
    return Response.json({ created: true, work, undoToken: 'token-1' }, { status: 201 })
  }
  undoHandler = () => {
    works = works.filter((work) => work.id !== 'new-work')
    return new Response(null, { status: 204 })
  }
  const quickFetch = vi.fn(fetchMock)
  vi.stubGlobal('fetch', (input: Parameters<typeof fetch>[0]) =>
    String(input instanceof Request ? input.url : input).endsWith('/api/auth/session')
      ? Promise.resolve(Response.json({ authenticated: true })) : quickFetch(input as Request))
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(720)
  Element.prototype.scrollIntoView = vi.fn()
  vi.stubGlobal('scrollTo', vi.fn())
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function open(path = '/') {
  const router = makeRouter(createMemoryHistory({ initialEntries: [path] }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  return { router, client, user: userEvent.setup() }
}

async function openPalette(user: ReturnType<typeof userEvent.setup>) {
  await screen.findByRole('heading', { name: existing.title })
  await user.keyboard('{Meta>}k{/Meta}')
  const input = await screen.findByRole('combobox')
  await waitFor(() => expect(document.activeElement).toBe(input))
  return input
}

const option = (name: RegExp | string) => screen.findByRole('option', { name }, { timeout: 3000 })

describe('빠른 기록', () => {
  it.each([
    ['click', '보고 싶어요', 'wishlist'],
    ['keyboard', '보는 중', 'in_progress'],
  ])('검색 결과(%s)의 상세에서 상태를 선택했을 때만 등록한다', async (method, label, status) => {
    const { user, router } = open()
    const input = await openPalette(user)
    await user.type(input, '듄')
    const row = await option(/듄: 파트 2/)
    if (method === 'click') await user.click(row)
    else await user.keyboard('{Shift>}{Enter}{/Shift}')
    expect(await screen.findByRole('heading', { name: dune.title, level: 1 })).toBeTruthy()
    expect(screen.getByText('사막 행성의 이야기예요.')).toBeTruthy()
    expect(router.state.location.pathname).toBe('/catalog/movie/tmdb/693134')
    expect(registrations).toEqual([])
    expect(screen.queryByRole('button', { name: '기록하기' })).toBeNull()
    expect(screen.queryByRole('button', { name: '더보기' })).toBeNull()
    const group = screen.getByRole('group', { name: '상태' })
    expect(within(group).getAllByRole('button', { pressed: false })).toHaveLength(4)
    await user.click(within(group).getByRole('button', { name: label }))
    expect(await screen.findByRole('slider', { name: '별점' })).toBeTruthy()
    expect(screen.getByRole('button', { name: label, pressed: true })).toBeTruthy()
    expect(router.state.location.pathname).toBe('/catalog/movie/tmdb/693134')
    expect(registrations).toEqual([{ type: 'movie', source: 'tmdb', sourceId: '693134', status }])
    await user.click(screen.getByRole('button', { name: '뒤로' }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/'))
  })

  it('상태 저장에 실패하면 상세에 남아 다른 상태로 다시 시도할 수 있다', async () => {
    const save = registerHandler
    registerHandler = () => Response.json({ status: 503 }, { status: 503 })
    const { user, router } = open('/catalog/movie/tmdb/693134')
    await user.click(await screen.findByRole('button', { name: '보는 중' }))
    expect((await screen.findByRole('alert')).textContent).toBe('저장하지 못했어요. 다시 눌러 주세요.')
    expect(router.state.location.pathname).toBe('/catalog/movie/tmdb/693134')
    registerHandler = save
    await user.click(screen.getByRole('button', { name: '보고 싶어요' }))
    expect(await screen.findByRole('slider', { name: '별점' })).toBeTruthy()
    expect(router.state.location.pathname).toBe('/catalog/movie/tmdb/693134')
    expect(registrations.map(({ status }) => status)).toEqual(['in_progress', 'wishlist'])
  })
  it('⌘K → 입력 → ↵ → 4 → → → ↵ 로 4.5점을 저장하고 즉시 반영한 뒤 되돌린다', async () => {
    const { user, client } = open()
    await openPalette(user)
    await user.keyboard('듄')
    expect(await option(/듄: 파트 2/)).toBeTruthy()
    expect(screen.getByRole('option', { name: /듄: 파트 2/ }).getAttribute('aria-selected')).toBe('true')
    // Remote previews are never requested by the browser.
    expect(document.querySelectorAll('img[src^="http"], img[src^="//"]').length).toBe(0)
    await user.keyboard('{Enter}')
    const slider = screen.getByRole('slider', { name: '별점' })
    await waitFor(() => expect(document.activeElement).toBe(slider))
    expect(screen.getByText('보고 싶어요')).toBeTruthy()
    await user.keyboard('4')
    await user.keyboard('{ArrowRight}')
    expect(slider.getAttribute('aria-valuenow')).toBe('4.5')
    expect(screen.getByText('봤어요')).toBeTruthy()
    await user.keyboard('{Enter}')

    await screen.findByText(/기록했어요/)
    expect(registrations).toEqual([{ type: 'movie', source: 'tmdb', sourceId: '693134', rating: 9 }])
    expect(screen.queryByRole('combobox')).toBeNull()
    expect(client.getQueryData<Work[]>(['works'])?.[0]).toMatchObject({ id: 'new-work', rating: 9, status: 'done' })
    expect(await screen.findByRole('heading', { name: '듄: 파트 2' })).toBeTruthy()

    await user.click(screen.getByRole('button', { name: '되돌리기' }))
    await screen.findByText(/기록을 지웠어요/)
    expect(client.getQueryData<Work[]>(['works'])?.some((work) => work.id === 'new-work')).toBe(false)
    expect(await screen.findByRole('heading', { name: existing.title })).toBeTruthy()
  })

  it('저장 알림을 누르면 그 작품의 상세로 가고, 뒤로 가면 보던 화면이다', async () => {
    const { user, router } = open()
    await openPalette(user)
    await user.keyboard('듄')
    await option(/듄: 파트 2/)
    await user.keyboard('{Enter}4{Enter}')
    await user.click(await screen.findByRole('link', { name: '‘듄: 파트 2’ 기록했어요.' }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/works/new-work'))
    expect(screen.queryByText(/기록했어요/)).toBeNull()
    await user.click(await screen.findByRole('button', { name: '뒤로' }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/'))
  })

  it('Tab으로 한줄평을 남기고 별점 없이 저장하면 찜으로 들어간다', async () => {
    const { user } = open()
    await openPalette(user)
    await user.keyboard('듄')
    await option(/프랭크 허버트/)
    await user.keyboard('{ArrowDown}{Enter}')
    await user.tab()
    expect(document.activeElement).toBe(screen.getByRole('textbox', { name: '한줄평 (선택)' }))
    await user.keyboard('다시 읽고 싶다{Enter}')
    await screen.findByText(/기록했어요/)
    expect(registrations).toEqual([{ type: 'book', source: 'kakao', sourceId: duneBook.sourceId, review: '다시 읽고 싶다' }])
  })

  it('이전 검색 요청을 취소하고 오래된 결과는 선택하지 않는다', async () => {
    let release!: () => void
    searchHandler = (request) => {
      const q = new URL(request.url).searchParams.get('q')
      if (q === '듄') return new Promise((resolve, reject) => {
        release = () => resolve(searchResponse([duneBook]))
        request.signal.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
      })
      return searchResponse([dune])
    }
    const { user } = open()
    await openPalette(user)
    await user.keyboard('듄')
    await waitFor(() => expect(searches).toHaveLength(1))
    await user.keyboard(' 파트')
    await waitFor(() => expect(searches).toHaveLength(2))
    expect(searches[0]?.signal.aborted).toBe(true)
    expect(new URL(searches[1]?.url ?? '').searchParams.get('q')).toBe('듄 파트')
    release()
    expect(await option(/듄: 파트 2/)).toBeTruthy()
    expect(screen.queryByRole('option', { name: /프랭크 허버트/ })).toBeNull()
  })

  it('검색 중에는 이전 결과에서 Enter로 고르지 않는다', async () => {
    let release!: () => void
    searchHandler = (request) => {
      const q = new URL(request.url).searchParams.get('q')
      if (q === '듄') return searchResponse([duneBook])
      return new Promise((resolve) => { release = () => resolve(searchResponse([dune])) })
    }
    const { user } = open()
    await openPalette(user)
    await user.keyboard('듄')
    await option(/프랭크 허버트/)
    await user.keyboard('2')
    await waitFor(() => expect(searches).toHaveLength(2))
    await user.keyboard('{Enter}')
    expect(screen.queryByRole('slider')).toBeNull()
    expect(screen.getByRole('status').textContent).toContain('찾는 중')
    await act(async () => release())
    expect(await option(/듄: 파트 2/)).toBeTruthy()
  })

  it('유튜브 링크는 그 영상 하나를 바로 미리 보여 준다', async () => {
    searchHandler = () => searchResponse([video], { mode: 'youtube' })
    const { user } = open()
    const input = await openPalette(user)
    await user.click(input)
    await user.paste('https://youtu.be/BMMT97_eSI8?si=abc')
    const row = await option(/샘플 영상/)
    expect(within(row).getByText('채널 · 17:45')).toBeTruthy()
    expect(row.getAttribute('aria-selected')).toBe('true')
    expect(searches).toHaveLength(1)
    expect(screen.queryByRole('option', { name: /직접 추가/ })).toBeNull()
  })

  it('공급자 키가 없어도 직접 추가하고, 응답을 잃은 뒤 재시도는 같은 sourceId로 자기 기록을 받는다', async () => {
    const ids = ['11111111-1111-4111-8111-111111111111', '22222222-2222-4222-8222-222222222222']
    vi.spyOn(crypto, 'randomUUID').mockImplementation(() => ids.shift() as `${string}-${string}-${string}-${string}-${string}`)
    searchHandler = () => searchResponse([], { failures: [
      { type: 'movie', source: 'tmdb', reason: 'not_configured' }, { type: 'book', source: 'kakao', reason: 'timeout' },
    ] })
    // Server stores by sourceId; the first response is lost after the insert, the retry hits the dedupe path.
    const stored = new Map<string, Work>()
    let attempts = 0
    registerHandler = async (request) => {
      attempts += 1
      const body = await request.json() as RegisterRequest
      const known = stored.get(body.sourceId ?? '')
      if (known) return Response.json({ created: false, work: known })
      const work = created(body, `manual-${attempts}`)
      stored.set(body.sourceId ?? '', work)
      works = [work, ...works]
      if (attempts === 1) throw new TypeError('response lost')
      return Response.json({ created: true, work, undoToken: 'token' }, { status: 201 })
    }
    const { user, client } = open()
    await openPalette(user)
    await user.keyboard('동네 영화')
    expect(await screen.findByText('영화 키 없음 · 책 시간 초과')).toBeTruthy()
    await user.keyboard('{Enter}')
    await user.keyboard('3{Enter}')
    expect(await screen.findByRole('alert')).toBeTruthy()
    expect(screen.getByRole('combobox', { name: '종류' })).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '다시 시도' }))
    await screen.findByText(/‘동네 영화’ 기록했어요/)
    expect(screen.queryByText(/이미 기록한/)).toBeNull()
    expect(registrations.map((body) => body.sourceId)).toEqual([ids0(), ids0()])
    expect(registrations[1]).toEqual({ type: 'movie', source: 'manual', sourceId: ids0(), rating: 6, manual: { title: '동네 영화' } })
    expect(client.getQueryData<Work[]>(['works'])?.[0]).toMatchObject({ id: 'manual-1', title: '동네 영화' })

    await user.keyboard('{Control>}k{/Control}')
    const reopened = await screen.findByRole('combobox')
    // Focus moves on the next frame; typing before it lands would be lost under load.
    await waitFor(() => expect(document.activeElement).toBe(reopened))
    await user.keyboard('동네 영화')
    await option(/직접 추가/)
    await user.keyboard('{Enter}{Enter}')
    await waitFor(() => expect(registrations).toHaveLength(3))
    expect(registrations[2]?.sourceId).toBe('22222222-2222-4222-8222-222222222222')
  })

  it('서버에 닿기 전 실패한 수동 등록도 같은 sourceId로 재시도한다', async () => {
    vi.spyOn(crypto, 'randomUUID').mockReturnValue('33333333-3333-4333-8333-333333333333')
    searchHandler = () => searchResponse([])
    let attempts = 0
    const success = registerHandler
    registerHandler = (request) => (++attempts === 1 ? Response.json({ status: 500 }, { status: 500 }) : success(request))
    const { user } = open()
    await openPalette(user)
    await user.keyboard('혼자 본 영화')
    await option(/직접 추가/)
    await user.keyboard('{Enter}{Enter}')
    expect(await screen.findByRole('alert')).toBeTruthy()
    await user.keyboard('{Enter}')
    await screen.findByText(/기록했어요/)
    expect(registrations.map((body) => body.sourceId)).toEqual(['33333333-3333-4333-8333-333333333333', '33333333-3333-4333-8333-333333333333'])
  })

  it('평문 LAN에서도 수동 등록에 안전한 요청 ID를 보낸다', async () => {
    vi.stubGlobal('crypto', { getRandomValues: crypto.getRandomValues.bind(crypto) })
    searchHandler = () => searchResponse([])
    const { user } = open()
    await openPalette(user)
    await user.keyboard('LAN 영화')
    await option(/직접 추가/)
    await user.keyboard('{Enter}{Enter}')
    await screen.findByText(/기록했어요/)
    expect(registrations[0]?.sourceId).toMatch(/^[0-9a-f]{32}$/)
  })

  it('종류는 서버가 준 순서대로 보여 주고 첫 결과를 고른다', async () => {
    const show: SearchItem = { type: 'tv', source: 'tmdb', sourceId: '1', title: '흑백요리사', creators: [], more: false }
    searchHandler = () => searchResponse([show, { ...dune, title: '흑백 소동' }, { ...duneBook, title: '흑백' }])
    const { user } = open()
    await openPalette(user)
    await user.keyboard('흑백')
    expect((await option(/흑백요리사/)).getAttribute('aria-selected')).toBe('true')
    expect([...document.querySelectorAll('[cmdk-group-heading]')].map((heading) => heading.textContent)).toEqual(['OTT', '영화', '책', '직접 추가'])
  })

  it('이미 있는 작품은 기존 기록을 바꾸지 않는다', async () => {
    registerHandler = () => Response.json({ created: false, work: existing })
    searchHandler = () => searchResponse([{ ...ownedBook, workId: undefined }])
    const { user, client, router } = open()
    await openPalette(user)
    await user.keyboard('소년')
    await option(/소년이 온다/)
    await user.keyboard('{Enter}5{Enter}')
    await screen.findByText(/이미 기록한 작품이에요/)
    expect(screen.queryByRole('button', { name: '되돌리기' })).toBeNull()
    expect(client.getQueryData<Work[]>(['works'])).toEqual([existing])
    await user.click(screen.getByRole('link', { name: '열기' }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/works/human-acts'))
  })

  it('기록된 검색 결과를 고르면 등록하지 않고 상세로 간다', async () => {
    const { user, router } = open()
    await openPalette(user)
    await user.keyboard('소년')
    const row = await option(/소년이 온다/)
    expect(within(row).getByText('기록됨')).toBeTruthy()
    await user.click(row)
    await waitFor(() => expect(router.state.location.pathname).toBe('/works/human-acts'))
    expect(registrations).toHaveLength(0)
  })

  it('Esc는 한 단계씩 돌아가고 닫히면 연 버튼으로 포커스를 돌려준다', async () => {
    const { user } = open()
    await screen.findByRole('heading', { name: existing.title })
    const trigger = screen.getAllByRole('button', { name: '작품 기록' })[0]
    if (!trigger) throw new Error('no trigger')
    await user.click(trigger)
    const input = await screen.findByRole('combobox')
    await waitFor(() => expect(document.activeElement).toBe(input))
    await user.keyboard('듄')
    await option(/듄: 파트 2/)
    await user.keyboard('{Enter}')
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('slider')))
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('slider')).toBeNull()
    expect(document.activeElement).toBe(input)
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('combobox')).toBeNull()
    expect(document.activeElement).toBe(trigger)
  })
})

describe('검색 결과 더 보기', () => {
  const season = (n: number, more: boolean): SearchItem => ({
    type: 'tv', source: 'tmdb', sourceId: `7-s${n}`, title: `데블스 플랜 시즌 ${n}`, creators: [], more,
  })
  const unrelated: SearchItem = { type: 'tv', source: 'tmdb', sourceId: '99', title: '생방송 방과 후 듄듄', creators: [], more: true }

  it('기본은 관련 결과만 보이고, 더 보기에서 숨긴 시즌과 후보를 고를 수 있다', async () => {
    searchHandler = () => searchResponse([season(2, false), season(3, false), season(1, true), unrelated])
    const { user } = open()
    await openPalette(user)
    await user.keyboard('데블스 플랜')
    await option(/시즌 3/)
    expect(screen.queryByRole('option', { name: /시즌 1/ })).toBeNull()
    expect(screen.queryByRole('option', { name: /듄듄/ })).toBeNull()
    const more = await option(/결과 더 보기/)
    expect(within(more).getByText('2개 더 있어요')).toBeTruthy()
    // Keyboard reaches 더 보기: ↓ past the two seasons, then ↵.
    await user.keyboard('{ArrowDown}{ArrowDown}{Enter}')
    expect(await option(/시즌 1/)).toBeTruthy()
    expect(screen.getByRole('option', { name: /듄듄/ })).toBeTruthy()
    expect(screen.queryByRole('option', { name: /결과 더 보기/ })).toBeNull()
    await user.hover(screen.getByRole('option', { name: /시즌 1/ }))
    await user.keyboard('{Enter}')
    await user.keyboard('{Enter}')
    await screen.findByText(/기록했어요/)
    expect(registrations).toEqual([{ type: 'tv', source: 'tmdb', sourceId: '7-s1' }])
  })

  it('새 검색어는 접힌 상태로 시작한다', async () => {
    searchHandler = () => searchResponse([dune, { ...duneBook, more: true }])
    const { user } = open()
    const input = await openPalette(user)
    await user.keyboard('듄')
    await user.click(await option(/결과 더 보기/))
    expect(await option(/프랭크 허버트/)).toBeTruthy()
    await user.clear(input)
    await user.keyboard('듄 2')
    expect(await option(/결과 더 보기/)).toBeTruthy()
    expect(screen.queryByRole('option', { name: /프랭크 허버트/ })).toBeNull()
  })

  it('딱 맞는 결과가 없으면 안내와 더 보기를 함께 보여 준다', async () => {
    searchHandler = () => searchResponse([unrelated])
    const { user } = open()
    await openPalette(user)
    await user.keyboard('듄')
    expect(await screen.findByText('딱 맞는 결과가 없어요.')).toBeTruthy()
    expect(screen.queryByText('검색 결과가 없어요.')).toBeNull()
    expect(await option(/결과 더 보기/)).toBeTruthy()
    expect(await option(/직접 추가/)).toBeTruthy()
  })
})

describe('모바일 시트 높이', () => {
  function Probe({ open }: { open: boolean }) {
    const ref = { current: document.getElementById('sheet') }
    useSheetViewport(open, ref)
    return null
  }

  it('키보드가 가리는 동안만 보이는 영역을 따르고, 닫히면 원래대로 돌아간다', () => {
    const listeners = new Map<string, () => void>()
    const viewport = { height: 740, offsetTop: 0, addEventListener: (type: string, fn: () => void) => listeners.set(type, fn), removeEventListener: (type: string) => listeners.delete(type) }
    vi.stubGlobal('visualViewport', viewport)
    vi.spyOn(window, 'innerHeight', 'get').mockReturnValue(740)
    const sheet = document.createElement('div')
    sheet.id = 'sheet'
    document.body.append(sheet)
    const { rerender, unmount } = render(<Probe open />)
    expect(sheet.style.getPropertyValue('--qa-vh')).toBe('')
    // Keyboard opens: 320px of the layout viewport is covered.
    viewport.height = 420
    act(() => listeners.get('resize')?.())
    expect(sheet.style.getPropertyValue('--qa-vh')).toBe('420px')
    expect(sheet.style.getPropertyValue('--qa-bottom')).toBe('320px')
    // iOS scrolls the visual viewport instead of shrinking the layout one.
    viewport.offsetTop = 100
    act(() => listeners.get('scroll')?.())
    expect(sheet.style.getPropertyValue('--qa-bottom')).toBe('220px')
    // Keyboard closes: back to the CSS height.
    viewport.height = 740
    viewport.offsetTop = 0
    act(() => listeners.get('resize')?.())
    expect(sheet.style.getPropertyValue('--qa-vh')).toBe('')
    viewport.height = 300
    act(() => listeners.get('resize')?.())
    rerender(<Probe open={false} />)
    expect(sheet.style.getPropertyValue('--qa-vh')).toBe('')
    expect(listeners.size).toBe(0)
    unmount()
    sheet.remove()
  })
})

function ids0() { return '11111111-1111-4111-8111-111111111111' }

describe('시트 배경 스크롤 잠금', () => {
  function pageAt(y: number) {
    vi.spyOn(window, 'scrollY', 'get').mockReturnValue(y)
    // Unrelated inline styles and one the lock touches must both survive.
    document.body.style.setProperty('position', 'relative')
    document.body.style.setProperty('color', 'red')
  }
  afterEach(() => document.body.removeAttribute('style'))

  const body = document.body.style
  function expectLocked(y: number) {
    expect(body.position).toBe('fixed')
    expect(body.top).toBe(`${-y}px`)
    expect(body.overflow).toBe('hidden')
    expect(body.color).toBe('red')
  }
  function expectRestored(y: number) {
    expect(body.position).toBe('relative')
    expect(body.top).toBe('')
    expect(body.overflow).toBe('')
    expect(body.width).toBe('')
    expect(body.color).toBe('red')
    expect(window.scrollTo).toHaveBeenLastCalledWith(expect.objectContaining({ top: y }))
  }
  async function reopen(user: ReturnType<typeof userEvent.setup>) {
    await user.keyboard('{Meta>}k{/Meta}')
    const input = await screen.findByRole('combobox')
    await waitFor(() => expect(document.activeElement).toBe(input))
    return input
  }

  it('열린 동안 배경을 고정하고, 목록을 양 끝까지 스크롤해도 배경은 그대로이며, 모든 닫기 경로에서 위치를 돌려준다', async () => {
    pageAt(1500)
    const { user } = open()
    await openPalette(user)
    expectLocked(1500)
    await user.keyboard('듄')
    await option(/듄: 파트 2/)
    const list = screen.getByRole('listbox')
    Object.defineProperty(list, 'scrollHeight', { configurable: true, value: 2000 })
    vi.mocked(window.scrollTo).mockClear()
    for (const top of [2000, 0, 2000]) {
      list.scrollTop = top
      list.dispatchEvent(new Event('scroll'))
      list.dispatchEvent(new Event('touchmove', { bubbles: true }))
      list.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: top ? 400 : -400 }))
      expectLocked(1500)
    }
    expect(window.scrollTo).not.toHaveBeenCalled()

    // Esc closes.
    await user.keyboard('{Escape}')
    expectRestored(1500)
    // A second open while already open does not re-read the (pinned) position.
    await reopen(user)
    await reopen(user)
    expectLocked(1500)
    // Close button.
    await user.click(screen.getByRole('button', { name: '닫기' }))
    expectRestored(1500)
    // Backdrop click.
    await reopen(user)
    const sheet = document.querySelector('dialog.quick-add')
    if (!(sheet instanceof HTMLElement)) throw new Error('no sheet')
    await user.click(sheet)
    expectRestored(1500)
    // Save.
    await reopen(user)
    await user.keyboard('듄')
    // The cached results turn current after the debounce and the first row is highlighted again.
    await waitFor(() => expect(screen.getByRole('option', { name: /듄: 파트 2/ }).getAttribute('aria-selected')).toBe('true'))
    await user.keyboard('{Enter}')
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('slider')))
    expectLocked(1500)
    await user.keyboard('{Enter}')
    await screen.findByText(/기록했어요/)
    expectRestored(1500)
    // Unmount while open.
    await reopen(user)
    expectLocked(1500)
    cleanup()
    expectRestored(1500)
  })

  it('기록된 작품으로 이동하면 원래 위치 복원이 새 화면의 스크롤보다 먼저 끝난다', async () => {
    pageAt(1500)
    const { user, router } = open()
    await openPalette(user)
    await user.keyboard('소년')
    const row = await option(/소년이 온다/)
    vi.mocked(window.scrollTo).mockClear()
    await user.click(row)
    await waitFor(() => expect(router.state.location.pathname).toBe('/works/human-acts'))
    await screen.findByRole('heading', { name: existing.title, level: 1 })
    expect(body.position).toBe('relative')
    const calls = vi.mocked(window.scrollTo).mock.calls
    expect(calls[0]?.[0]).toEqual(expect.objectContaining({ top: 1500 }))
    // The router's reset to the top of the detail page comes last.
    expect(calls.at(-1)?.[0]).toEqual(expect.objectContaining({ top: 0 }))
    expect(calls).toHaveLength(2)
  })
})

describe('모바일 결과 분류 탭', () => {
  const show: SearchItem = { type: 'tv', source: 'tmdb', sourceId: '7', title: '듄: 프로퍼시', creators: [], more: false }
  const hiddenMovie: SearchItem = { type: 'movie', source: 'tmdb', sourceId: '841', title: '듄 1984', creators: [], more: true }
  let listeners: Set<() => void>
  beforeEach(() => {
    listeners = new Set()
    vi.stubGlobal('matchMedia', (query: string) => ({
      matches: query === '(max-width: 560px)', media: query,
      addEventListener: (_: string, fn: () => void) => listeners.add(fn), removeEventListener: (_: string, fn: () => void) => listeners.delete(fn),
    }))
    searchHandler = () => searchResponse([dune, show, duneBook, hiddenMovie])
  })
  const tab = (name: RegExp) => screen.getByRole('tab', { name })
  const names = () => screen.queryAllByRole('option').map((item) => item.textContent ?? '')

  it('개수와 선택 상태를 보여 주고, 탭을 바꿔도 입력 포커스와 ↑↓·↵·별점 키가 그대로다', async () => {
    const { user } = open()
    const input = await openPalette(user)
    expect(screen.queryByRole('tablist')).toBeNull()
    await user.keyboard('듄')
    await option(/듄: 파트 2/)
    expect(screen.getAllByRole('tab').map((item) => item.getAttribute('aria-label'))).toEqual(['전체 3개', 'OTT 1개', '영화 1개', '책 1개'])
    expect(tab(/^전체/).getAttribute('aria-selected')).toBe('true')
    expect(screen.getByRole('option', { name: /듄: 파트 2/ }).getAttribute('aria-selected')).toBe('true')

    await user.click(tab(/^책/))
    expect(document.activeElement).toBe(input)
    expect(tab(/^책/).getAttribute('aria-selected')).toBe('true')
    // The movie that was selected is gone; Enter picks the visible book, never the hidden movie.
    await waitFor(() => expect(names().filter((name) => !/직접 추가/.test(name))).toEqual([expect.stringMatching(/프랭크 허버트/)]))
    expect(screen.queryByRole('option', { name: /결과 더 보기/ })).toBeNull()
    await waitFor(() => expect(screen.getByRole('option', { name: /프랭크 허버트/ }).getAttribute('aria-selected')).toBe('true'))
    await user.keyboard('{ArrowDown}{ArrowUp}{Enter}')
    const slider = screen.getByRole('slider', { name: '별점' })
    await waitFor(() => expect(document.activeElement).toBe(slider))
    expect(screen.getByRole('tablist').hasAttribute('inert')).toBe(true)
    await user.keyboard('5')
    expect(slider.getAttribute('aria-valuenow')).toBe('5')
    await user.keyboard('{Enter}')
    await screen.findByText(/기록했어요/)
    expect(registrations).toEqual([{ type: 'book', source: 'kakao', sourceId: duneBook.sourceId, rating: 10 }])
  })

  it('더 보기는 펼친 상태와 개수를 맞추고, 빈 탭과 새 검색어·재오픈 초기화를 지킨다', async () => {
    const { user } = open()
    const input = await openPalette(user)
    await user.keyboard('듄')
    await option(/듄: 파트 2/)
    await user.click(tab(/^영화/))
    const more = await option(/결과 더 보기/)
    expect(within(more).getByText('1개 더 있어요')).toBeTruthy()
    await user.click(more)
    expect(await option(/듄 1984/)).toBeTruthy()
    expect(tab(/^영화/).getAttribute('aria-label')).toBe('영화 2개')
    expect(tab(/^전체/).getAttribute('aria-label')).toBe('전체 4개')
    // Original order is kept inside the tab.
    expect(names().slice(0, 2)).toEqual([expect.stringMatching(/파트 2/), expect.stringMatching(/1984/)])

    // Tab focus: one stop, arrows move and select.
    tab(/^영화/).focus()
    await user.keyboard('{ArrowLeft}')
    expect(document.activeElement).toBe(tab(/^OTT/))
    expect(tab(/^OTT/).getAttribute('aria-selected')).toBe('true')
    expect(screen.getByRole('option', { name: /프로퍼시/ })).toBeTruthy()
    expect(screen.queryByRole('option', { name: /파트 2/ })).toBeNull()
    await user.keyboard('{End}{Enter}')
    expect(tab(/^책/).getAttribute('aria-selected')).toBe('true')
    expect(screen.queryByRole('slider')).toBeNull()

    // A term with no TV results: 0 tab is dimmed and says so.
    searchHandler = () => searchResponse([dune, duneBook])
    await user.clear(input)
    await user.keyboard('듄 2')
    await waitFor(() => expect(tab(/^전체/).getAttribute('aria-label')).toBe('전체 2개'))
    expect(tab(/^전체/).getAttribute('aria-selected')).toBe('true')
    expect(tab(/^OTT/).className).toContain('qa-tab-empty')
    await user.click(tab(/^OTT/))
    expect(screen.getByText('OTT 결과가 없어요.')).toBeTruthy()
    expect(screen.getByRole('option', { name: /직접 추가/ })).toBeTruthy()

    await user.keyboard('{Escape}')
    await user.keyboard('{Meta>}k{/Meta}')
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('combobox')))
    await user.keyboard('듄 2')
    await waitFor(() => expect(tab(/^전체/).getAttribute('aria-selected')).toBe('true'))
    expect(screen.getByRole('option', { name: /듄: 파트 2/ }).getAttribute('aria-selected')).toBe('true')
  })

  it('유튜브 링크는 유튜브 탭을 더하고, 공급자 오류와 결과 없음도 탭과 함께 보인다', async () => {
    searchHandler = () => searchResponse([video], { mode: 'youtube' })
    const { user } = open()
    const input = await openPalette(user)
    await user.paste('https://youtu.be/BMMT97_eSI8')
    await option(/샘플 영상/)
    expect(screen.getAllByRole('tab').map((item) => item.getAttribute('aria-label'))).toEqual(['전체 1개', 'OTT 0개', '영화 0개', '책 0개', '유튜브 1개'])
    await user.click(tab(/^유튜브/))
    expect(screen.getByRole('option', { name: /샘플 영상/ }).getAttribute('aria-selected')).toBe('true')

    searchHandler = () => searchResponse([], { failures: [{ type: 'movie', source: 'tmdb', reason: 'timeout' }] })
    await user.clear(input)
    await user.keyboard('없는 제목')
    expect(await screen.findByText('검색 결과가 없어요.')).toBeTruthy()
    expect(screen.getByText(/영화 시간 초과/)).toBeTruthy()
    expect(screen.getAllByRole('tab')).toHaveLength(4)
  })

  it('바로 기록은 상세로 가지 않고 별점을 열고, 취소는 누른 버튼으로 돌아간다', async () => {
    searchHandler = () => searchResponse([dune, duneBook, ownedBook])
    const { user, router } = open()
    await openPalette(user)
    await user.keyboard('듄')
    await option(/듄: 파트 2/)
    // A recorded work already has its own page, so its row has no shortcut.
    expect(screen.getAllByRole('button', { name: /바로 기록$/ }).map((item) => item.getAttribute('aria-label'))).toEqual(['듄: 파트 2 바로 기록', '듄 바로 기록'])
    const quick = screen.getByRole('button', { name: '듄: 파트 2 바로 기록' })
    await user.click(quick)
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('slider', { name: '별점' })))
    expect(router.state.location.pathname).toBe('/')
    await user.click(screen.getByRole('button', { name: '취소' }))
    expect(screen.queryByRole('slider', { name: '별점' })).toBeNull()
    expect(document.activeElement).toBe(quick)
    expect(registrations).toEqual([])
    await user.click(quick)
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('slider', { name: '별점' })))
    await user.keyboard('4')
    await user.click(screen.getByRole('button', { name: '저장' }))
    await screen.findByText(/기록했어요/)
    expect(registrations).toEqual([{ type: 'movie', source: 'tmdb', sourceId: dune.sourceId, rating: 8 }])
  })

  it('손잡이를 조금 내리면 제자리로 오고, 충분히 내리면 닫힌다', async () => {
    HTMLElement.prototype.setPointerCapture = vi.fn()
    const { user } = open()
    await openPalette(user)
    const sheet = screen.getByRole('dialog', { name: '작품 기록' })
    const grip = sheet.querySelector('.qa-grip')
    if (!grip) throw new Error('no grip')
    const pull = (distance: number) => {
      fireEvent.pointerDown(grip, { button: 0, isPrimary: true, pointerId: 1, clientY: 100 })
      fireEvent.pointerMove(grip, { pointerId: 1, clientY: 100 + distance })
      expect(sheet.style.transform).toBe(`translateY(${Math.max(0, distance)}px)`)
      fireEvent.pointerUp(grip, { pointerId: 1, clientY: 100 + distance })
    }
    pull(-40)
    pull(20)
    await waitFor(() => expect(sheet.style.transform).toBe(''))
    expect(screen.getByRole('combobox')).toBeTruthy()
    pull(160)
    await waitFor(() => expect(screen.queryByRole('combobox')).toBeNull())
    expect(sheet.style.transform).toBe('')
  })

  it('고르던 작품의 별점과 한줄평은 다시 골라도 남고, 다른 작품으로는 넘어가지 않는다', async () => {
    const { user } = open()
    await openPalette(user)
    await user.keyboard('듄')
    await option(/듄: 파트 2/)
    const pickRow = async (name: string) => {
      await user.click(screen.getByRole('button', { name: `${name} 바로 기록` }))
      return screen.getByRole('slider', { name: '별점' })
    }
    const review = () => screen.getByRole<HTMLInputElement>('textbox', { name: /한줄평/ })
    ;(await pickRow('듄: 파트 2')).focus()
    await user.keyboard('5')
    await user.type(review(), '사막')
    await user.click(screen.getByRole('button', { name: '취소' }))
    expect((await pickRow('듄: 파트 2')).getAttribute('aria-valuenow')).toBe('5')
    expect(review().value).toBe('사막')
    await user.keyboard('{Escape}')
    expect((await pickRow('듄')).getAttribute('aria-valuenow')).toBe('0')
    expect(review().value).toBe('')
  })
})

describe('검색 결과 그림 주소', () => {
  it('우리 서버의 정해진 경로로만 바꾸고, 모르는 주소는 쓰지 않는다', () => {
    const url = (source: SearchItem['source'], sourceId: string, previewUrl?: string) => catalogPosterUrl({ source, sourceId, previewUrl })
    expect(url('tmdb', '1', 'https://image.tmdb.org/t/p/w185/dune_2-a.jpg')).toBe('/api/catalog/posters/dune_2-a.jpg')
    expect(url('kakao', '9788937462788', 'https://t1.daumcdn.net/lbook/image/1467038?timestamp=20261124161115')).toBe('/api/catalog/covers/1467038-20261124161115.jpg')
    expect(url('youtube', 'BMMT97_eSI8')).toBe('/api/catalog/videos/BMMT97_eSI8.jpg')
    expect(url('tmdb', '1')).toBeUndefined()
    expect(url('tmdb', '1', 'https://image.tmdb.org.example.com/t/p/w185/dune.jpg')).toBeUndefined()
    expect(url('kakao', '1', 'https://search1.kakaocdn.net/thumb/R120x174.jpg')).toBeUndefined()
    expect(url('kakao', '1', 'https://t1.daumcdn.net/lbook/image/../secret?timestamp=20261124161115')).toBeUndefined()
    expect(url('youtube', '../../etc')).toBeUndefined()
  })
})

describe('AI로 해석', () => {
  const sentence = '어제 듄 파트2 다 봤음. 영상미 미쳤고 사운드 대박. 4.5점'
  const aiOn = () => Response.json({ enabled: true, configured: true, missing: [], modelFast: 'fast', modelBatch: 'batch' })
  const parsed = (items: QuickParseItem[], extra: Partial<QuickParseResult> = {}) =>
    Response.json({ state: 'ok', today: '2026-12-02', items, ...extra } satisfies QuickParseResult)
  const duneItem: QuickParseItem = {
    title: '듄 파트 2', type: 'movie', status: 'done', rating: 9, review: '영상미 미쳤고 사운드 대박', date: '2026-12-01',
    matched: dune, candidates: [{ ...dune, sourceId: '438631', title: '듄', releaseDate: '2021-10-20' }],
  }
  beforeEach(() => {
    aiStatusHandler = aiOn
    parseHandler = () => parsed([duneItem])
    searchHandler = () => searchResponse([dune, duneBook])
  })
  afterEach(() => { aiTimeout.ms = 18_000 })
  const aiRow = () => screen.queryByRole('option', { name: /AI로 해석/ })

  it('문장처럼 보이는 입력만 고른다', () => {
    for (const text of [sentence, '소년이 온다 다 읽었다', '더 글로리 하차함', '어제 기생충 봤어', '듄 별 넷 반', '인터스텔라 9/10 최고',
      '지난주 토요일에 본 영화 듄', '나중에 볼 것 오펜하이머', '주말에 친구랑 영화관 가서 웡카 보고 옴. 귀여움!']) {
      expect(looksLikeSentence(text), text).toBe(true)
    }
    for (const text of ['듄', '듄 파트 2', '듄: 파트 2', '해리 포터와 마법사의 돌', '반지의 제왕: 왕의 귀환', '최고의 이혼', '봄날은 간다',
      '오늘의 집', 'Mr. Robot', 'https://youtu.be/BMMT97_eSI8', 'youtube.com/watch?v=BMMT97_eSI8 봤음', '2001 스페이스 오디세이', '1987']) {
      expect(looksLikeSentence(text), text).toBe(false)
    }
  })

  it('타이핑만으로는 해석하지 않고, 켜져 있을 때 문장에만 항목을 띄운다', async () => {
    const { user } = open()
    const input = await openPalette(user)
    await user.keyboard(sentence)
    const row = await option(/AI로 해석/)
    expect(row.getAttribute('aria-selected')).toBe('true')
    // Normal search still runs right away, under the AI row.
    expect(await option(/듄: 파트 2/)).toBeTruthy()
    expect(parses).toHaveLength(0)

    await user.clear(input)
    await user.keyboard('듄 파트 2')
    await option(/듄: 파트 2/)
    expect(aiRow()).toBeNull()
    await user.clear(input)
    await user.paste('https://youtu.be/BMMT97_eSI8')
    await waitFor(() => expect(searches.at(-1)?.url).toContain('youtu.be'))
    expect(aiRow()).toBeNull()
    expect(parses).toHaveLength(0)
  })

  it('AI가 꺼져 있거나 상태를 모르면 항목이 없다', async () => {
    for (const handler of [
      () => Response.json({ enabled: false, configured: true, missing: [], modelFast: '', modelBatch: '' }),
      () => Response.json({ enabled: true, configured: false, missing: ['LLM_API_KEY'], modelFast: '', modelBatch: '' }),
      () => Response.json({ status: 500 }, { status: 500 }),
    ]) {
      aiStatusHandler = handler
      const { user } = open()
      await openPalette(user)
      await user.keyboard(sentence)
      await option(/듄: 파트 2/)
      expect(aiRow()).toBeNull()
      // ↵ keeps the normal 3초 기록.
      await user.keyboard('{Enter}')
      await waitFor(() => expect(screen.getByRole('slider', { name: '별점' })).toBeTruthy())
      cleanup()
    }
    expect(parses).toHaveLength(0)
  })

  it('고르면 해석하고, 프리뷰에서 ↵로 저장해 보관함에 반영한 뒤 되돌린다', async () => {
    const { user, client } = open()
    await openPalette(user)
    await user.keyboard(sentence)
    await option(/AI로 해석/)
    await user.keyboard('{Enter}')
    const preview = await screen.findByRole('group', { name: 'AI 해석 확인' })
    expect(parses).toEqual([{ text: sentence }])
    const card = within(preview).getByRole('group', { name: '듄: 파트 2 기록' })
    expect(within(card).getByText('✓ 매칭됨')).toBeTruthy()
    expect((within(card).getByRole('combobox', { name: '작품' }) as HTMLSelectElement).value).toBe('0')
    expect((within(card).getByRole('combobox', { name: '상태' }) as HTMLSelectElement).value).toBe('done')
    expect((within(card).getByLabelText('완료일') as HTMLInputElement).value).toBe('2026-12-01')
    expect((within(card).getByRole('textbox', { name: '한줄평' }) as HTMLInputElement).value).toBe('영상미 미쳤고 사운드 대박')
    const slider = within(card).getByRole('slider', { name: '별점' })
    expect(slider.getAttribute('aria-valuenow')).toBe('4.5')
    await waitFor(() => expect(document.activeElement).toBe(slider))
    expect(document.querySelectorAll('img[src^="http"], img[src^="//"]').length).toBe(0)
    // Editable before saving: 4점, then ↵.
    await user.keyboard('4{Enter}')

    await screen.findByText(/‘듄: 파트 2’ 기록했어요/)
    expect(registrations).toEqual([{ type: 'movie', source: 'tmdb', sourceId: '693134', status: 'done', rating: 8, review: '영상미 미쳤고 사운드 대박', date: '2026-12-01' }])
    expect(screen.queryByRole('combobox')).toBeNull()
    expect(client.getQueryData<Work[]>(['works'])?.[0]).toMatchObject({ id: 'new-work', rating: 8 })
    await user.click(screen.getByRole('button', { name: '되돌리기' }))
    await screen.findByText(/기록을 지웠어요/)
    expect(parses).toHaveLength(1)
  })

  it('여러 작품을 후보를 바꾸고 하나는 빼고 한 번에 저장한다', async () => {
    const ids = ['aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa', 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb', 'cccccccc-cccc-4ccc-8ccc-cccccccccccc']
    vi.spyOn(crypto, 'randomUUID').mockImplementation(() => ids.shift() as `${string}-${string}-${string}-${string}-${string}`)
    let n = 0
    registerHandler = async (request) => {
      const body = await request.json() as RegisterRequest
      const work = created(body, `work-${++n}`)
      works = [work, ...works]
      return Response.json({ created: true, work, undoToken: `token-${n}` }, { status: 201 })
    }
    parseHandler = () => parsed([
      { ...duneItem, status: undefined, rating: 8, review: undefined, date: undefined },
      { title: '듄', type: 'book', status: 'in_progress', matched: duneBook, candidates: [{ ...duneBook, sourceId: '9788937462795', title: '듄 2' }] },
      { title: '동네 영화', status: 'wishlist', candidates: [] },
    ])
    const { user, client } = open()
    await openPalette(user)
    await user.keyboard('듄 파트2 8점, 듄 소설 읽는 중, 동네 영화 보고 싶다')
    await user.click(await option(/AI로 해석/))
    const preview = await screen.findByRole('group', { name: 'AI 해석 확인' })
    expect(within(preview).getAllByRole('group')).toHaveLength(3)
    const book = within(preview).getByRole('group', { name: '듄 기록' })
    await user.selectOptions(within(book).getByRole('combobox', { name: '작품' }), '1')
    expect(within(preview).getByRole('group', { name: '듄 2 기록' })).toBeTruthy()
    const manual = within(preview).getByRole('group', { name: '동네 영화 기록' })
    expect(within(manual).getByText('직접 추가')).toBeTruthy()
    await user.selectOptions(within(manual).getByRole('combobox', { name: '종류' }), 'tv')
    const first = within(preview).getByRole('group', { name: '듄: 파트 2 기록' })
    // Rated with no status → done, finished today (no date sent).
    expect((within(first).getByRole('combobox', { name: '상태' }) as HTMLSelectElement).value).toBe('done')
    await user.click(within(preview).getByRole('button', { name: '듄: 파트 2 빼기' }))
    expect(within(preview).getAllByRole('group')).toHaveLength(2)
    await user.click(within(preview).getByRole('button', { name: '저장' }))

    await screen.findByText('‘듄 2’ 외 1개를 기록했어요.')
    expect(registrations).toEqual([
      { type: 'book', source: 'kakao', sourceId: '9788937462795', status: 'in_progress' },
      { type: 'tv', source: 'manual', sourceId: 'cccccccc-cccc-4ccc-8ccc-cccccccccccc', manual: { title: '동네 영화' }, status: 'wishlist' },
    ])
    expect(client.getQueryData<Work[]>(['works'])?.slice(0, 2).map((work) => work.id)).toEqual(['work-2', 'work-1'])
    expect(screen.queryByRole('button', { name: '되돌리기' })).toBeNull()
  })

  it('일부만 실패하면 남은 것만 다시 저장한다', async () => {
    let n = 0
    const success = registerHandler
    registerHandler = (request) => (++n === 2 ? Response.json({ status: 502 }, { status: 502 }) : success(request))
    parseHandler = () => parsed([duneItem, { title: '듄', type: 'book', matched: duneBook, candidates: [] }])
    const { user } = open()
    await openPalette(user)
    await user.keyboard('어제 듄 파트2 봤고 듄 책도 읽고 싶다')
    await user.keyboard('{Tab}')
    const preview = await screen.findByRole('group', { name: 'AI 해석 확인' })
    await user.click(within(preview).getByRole('button', { name: '저장' }))
    expect(await within(preview).findByRole('alert')).toBeTruthy()
    expect(within(within(preview).getByRole('group', { name: '듄: 파트 2 기록' })).getByText('기록함')).toBeTruthy()
    await user.click(within(preview).getByRole('button', { name: '다시 시도' }))
    await screen.findByText('‘듄: 파트 2’ 외 1개를 기록했어요.')
    expect(registrations.map((body) => body.sourceId)).toEqual(['693134', duneBook.sourceId, duneBook.sourceId])
  })

  it('실패하거나 시간이 지나면 입력과 일반 검색으로 돌아간다', async () => {
    parseHandler = () => Response.json({ state: 'failed', errorKind: 'timeout', today: '2026-12-02', items: [] })
    const { user } = open()
    const input = await openPalette(user)
    await user.keyboard(sentence)
    await option(/듄: 파트 2/)
    await user.keyboard('{Enter}')
    expect(await screen.findByText('AI 응답이 늦어요. 검색 결과에서 골라 주세요.')).toBeTruthy()
    expect((input as HTMLInputElement).value).toBe(sentence)
    expect(aiRow()).toBeNull()
    await waitFor(() => expect(screen.getByRole('option', { name: /듄: 파트 2/ }).getAttribute('aria-selected')).toBe('true'))
    await user.keyboard('{Enter}')
    await waitFor(() => expect(screen.getByRole('slider', { name: '별점' })).toBeTruthy())
    await user.keyboard('{Escape}')

    // A server error, and a request that never answers within the client limit.
    parseHandler = () => Response.json({ status: 500 }, { status: 500 })
    await user.type(input, ' 굿')
    await option(/AI로 해석/)
    await user.keyboard('{Enter}')
    expect(await screen.findByText('AI로 해석하지 못했어요. 검색 결과에서 골라 주세요.')).toBeTruthy()

    aiTimeout.ms = 50
    parseHandler = (request) => new Promise((_, reject) => request.signal.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError'))))
    await user.type(input, '!')
    await option(/AI로 해석/)
    await user.keyboard('{Enter}')
    expect(await screen.findByText('AI 응답이 늦어요. 검색 결과에서 골라 주세요.')).toBeTruthy()
    expect(screen.queryByRole('group', { name: 'AI 해석 확인' })).toBeNull()
    expect(await option(/듄: 파트 2/)).toBeTruthy()
    expect(registrations).toHaveLength(0)
  })

  it('해석 중에 입력을 바꾸면 요청을 취소하고, Esc는 프리뷰에서 목록으로 돌아간다', async () => {
    let aborted = false
    parseHandler = (request) => new Promise((_, reject) => request.signal.addEventListener('abort', () => {
      aborted = true
      reject(new DOMException('aborted', 'AbortError'))
    }))
    const { user } = open()
    const input = await openPalette(user)
    await user.keyboard(sentence)
    await user.keyboard('{Enter}')
    expect(await option(/해석하는 중/)).toBeTruthy()
    await user.keyboard('!')
    await waitFor(() => expect(aborted).toBe(true))
    expect(await option(/AI로 해석/)).toBeTruthy()
    expect(screen.queryByText(/해석하지 못했어요/)).toBeNull()

    parseHandler = () => parsed([duneItem])
    await user.keyboard('{Enter}')
    await screen.findByRole('group', { name: 'AI 해석 확인' })
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('group', { name: 'AI 해석 확인' })).toBeNull()
    expect(document.activeElement).toBe(input)
    expect((input as HTMLInputElement).value).toBe(`${sentence}!`)
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('combobox')).toBeNull()
    expect(registrations).toHaveLength(0)
  })

  it('문장에서 작품을 못 찾으면 안내만 하고 검색은 그대로다', async () => {
    parseHandler = () => parsed([])
    const { user } = open()
    await openPalette(user)
    await user.keyboard('어제 뭔가 봤는데 기억이 안 남')
    await user.keyboard('{Enter}')
    expect(await screen.findByText('문장에서 작품을 찾지 못했어요.')).toBeTruthy()
    expect(await option(/직접 추가/)).toBeTruthy()
  })
})
