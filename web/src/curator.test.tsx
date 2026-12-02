import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { makeRouter } from './app'
import type { AIMessage, AIStatus, CurateResult, SearchItem, Work } from './api'

const recipe: Work = {
  id: 'w-recipe', type: 'movie', title: '주말의 레시피', creators: ['감독'], runtimeMin: 85, color: '#3a2a1a', status: 'wishlist',
  rating: null, review: null, platform: null, startedAt: null, finishedAt: null, updatedAt: '2026-12-01T00:00:00Z', genres: [], cast: [],
}
const vlog: Work = { ...recipe, id: 'w-vlog', type: 'youtube', title: '도쿄 브이로그', runtimeMin: undefined, durationSec: 1440, posterUrl: '/api/art/vlog.jpg' }
const seen: Work = { ...recipe, id: 'w-seen', title: '이미 본 영화', status: 'done' }
const interstellar: SearchItem = {
  type: 'movie', source: 'tmdb', sourceId: '157336', title: '인터스텔라', creators: ['크리스토퍼 놀란'], releaseDate: '2014-11-06', more: false,
  previewUrl: 'https://image.tmdb.org/t/p/w342/157336.jpg',
}
const glory: SearchItem = { type: 'tv', source: 'tmdb', sourceId: '78188', title: '나의 아저씨', creators: [], releaseDate: '2018-03-21', more: false }

function result(patch: Partial<CurateResult>): CurateResult {
  return { state: 'ok', mode: 'auto', message: '', tasteUsed: true, candidates: 0, picks: [], finds: [], dropped: 0, catalogFailed: false, ...patch }
}

// The server ranks across both lists: the new find comes first here.
const mixedAnswer = result({
  message: '우주 이야기로 골랐어요.', candidates: 3,
  filter: { types: ['movie', 'youtube'], maxRuntimeMin: 90, moodKeywords: ['가볍게'], preferShort: false, relaxed: [] },
  picks: [{ work: recipe, reason: '잔잔한 요리 영화예요.', rank: 2 }, { work: vlog, reason: '짧고 가벼워요.', rank: 3 }],
  finds: [{ item: interstellar, reason: '여운 있는 SF예요.', rank: 1 }],
})
const wishlistAnswer = result({
  mode: 'wishlist', message: '머리 비우기 좋은 걸로 골랐어요.',
  picks: [{ work: recipe, reason: '잔잔한 요리 영화예요.', rank: 1 }, { work: vlog, reason: '짧고 가벼워요.', rank: 2 }],
})
const discoverAnswer = result({ mode: 'discover', message: '새로 볼 만한 작품이에요.', finds: [
  { item: interstellar, reason: '여운 있는 SF예요.', rank: 1 }, { item: glory, reason: '잔잔한 드라마예요.', rank: 2 },
], dropped: 1 })

let status: AIStatus
let messages: AIMessage[]
let works: Work[]
let answers: (CurateResult | 'error' | 'down')[]
const curateBodies: unknown[] = []
let fetches: string[] = []
let removeFails: boolean
const exampleQuestions = ['가볍게 90분 이내', '여운 남는 영화', '인터스텔라 같은 영화 찾아줘']
const dailyQuestions = ['퇴근 뒤 볼 짧은 영화', '잔잔한 SF 영화', '새로운 주말 드라마']
const suggestionPath = '/api/ai/suggestions'
let suggestions: string[] | 'error'
let suggestionGate: Promise<void> | undefined
const suggestionCalls = () => fetches.filter((request) => request === `GET ${suggestionPath}`)
const suggestionLabels = () => within(screen.getByRole('group', { name: '예시 질문' })).queryAllByRole('button').map((chip) => chip.textContent)

async function fakeFetch(input: Parameters<typeof fetch>[0], init?: RequestInit) {
  const request = input instanceof Request ? input : new Request(String(input), init)
  const url = new URL(request.url)
  fetches.push(`${request.method} ${url.pathname}`)
  if (url.pathname === '/api/auth/session') return Response.json({ authenticated: true })
  if (url.pathname === '/api/ai/status') return Response.json(status)
  if (url.pathname === suggestionPath) {
    await suggestionGate
    if (suggestions === 'error') return Response.json({ status: 503 }, { status: 503 })
    return Response.json({ source: 'ai', suggestions })
  }
  if (url.pathname === '/api/ai/messages') return Response.json({ messages })
  const removal = /^\/api\/ai\/messages\/(\d+)$/.exec(url.pathname)
  if (removal && request.method === 'DELETE') {
    if (removeFails) return Response.json({ status: 500 }, { status: 500 })
    messages = messages.filter((message) => message.id !== Number(removal[1]))
    return new Response(null, { status: 204 })
  }
  if (url.pathname === '/api/works' && request.method === 'GET') return Response.json(works)
  if (url.pathname === '/api/catalog/detail' && url.searchParams.get('sourceId') === '157336') {
    return Response.json({ ...interstellar, description: '우주를 탐사하는 이야기예요.', genres: ['SF'], cast: ['매튜 매커너히'] })
  }
  if (url.pathname === '/api/ai/curate') {
    curateBodies.push(await request.json())
    const next = answers.length > 1 ? answers.shift() : answers[0]
    if (next === 'error') return Response.json({ status: 500 }, { status: 500 })
    if (next === 'down') throw new TypeError('Failed to fetch')
    return Response.json(next)
  }
  return Response.json([])
}

// jsdom has no matchMedia; border-beam reads the colour scheme through it on every render.
function stubMedia(reducedMotion: boolean) {
  vi.stubGlobal('matchMedia', vi.fn((query: string) => ({
    matches: reducedMotion && query === '(prefers-reduced-motion: reduce)', media: query,
    addEventListener() {}, removeEventListener() {},
  })))
}

beforeEach(() => {
  stubMedia(false)
  status = { enabled: true, configured: true, missing: [], modelFast: 'fast', modelBatch: 'batch' }
  messages = []
  works = [recipe, seen, vlog]
  answers = [mixedAnswer]
  curateBodies.length = 0
  fetches = []
  removeFails = false
  suggestions = exampleQuestions
  suggestionGate = undefined
  vi.stubGlobal('fetch', vi.fn(fakeFetch))
  vi.stubGlobal('scrollTo', vi.fn())
  vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} })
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
  return { router, client, user: userEvent.setup() }
}

// Holds every call to one path until release() so the waiting state can be inspected.
function gateCurate(path = '/api/ai/curate') {
  let release: () => void = () => {}
  const gate = new Promise<void>((resolve) => { release = resolve })
  vi.stubGlobal('fetch', vi.fn(async (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
    const request = input instanceof Request ? input : new Request(String(input), init)
    if (new URL(request.url).pathname.startsWith(path) && request.method !== 'GET') await gate
    return fakeFetch(request)
  }))
  return () => release()
}

// jsdom never ends the fade-out animation border-beam waits for; finish it by hand. Without
// AnimationEvent in jsdom, React listens for the webkit-prefixed name.
function finishFades() {
  for (const beam of document.querySelectorAll('[data-beam][data-fading]')) {
    for (const type of ['animationend', 'webkitAnimationEnd']) {
      const end = new Event(type, { bubbles: true })
      Object.defineProperty(end, 'animationName', { value: 'beam-fade-out' })
      act(() => { beam.dispatchEvent(end) })
    }
  }
}
const beams = (state: 'active' | 'any') => document.querySelectorAll(state === 'active' ? '[data-beam][data-active]' : '[data-beam]')
const cardsOf = () => within(screen.getByRole('list', { name: '추천 작품' })).getAllByRole('listitem')
const historyMessages: AIMessage[] = [
  { id: 8, createdAt: '2026-12-02T00:00:00.000Z', prompt: '최근 질문', result: mixedAnswer },
  { id: 7, createdAt: '2026-12-01T00:00:00.000Z', prompt: '어제 물은 질문', result: wishlistAnswer },
  { id: 6, createdAt: '2026-11-30T00:00:00.000Z', prompt: '그제 물은 질문', result: discoverAnswer },
]

describe('AI 큐레이터', () => {
  it('주 메뉴에서 열리고 범위 탭이 없다', async () => {
    const { user, router } = open('/')
    const nav = await screen.findByRole('navigation', { name: '주 메뉴' })
    await user.click(within(nav).getByRole('link', { name: '추천' }))
    expect(await screen.findByRole('heading', { name: '뭘 볼까?', level: 1 })).toBeTruthy()
    expect(router.state.location.pathname).toBe('/curator')
    expect(screen.queryByRole('button', { name: '내 찜 목록에서' })).toBeNull()
    expect(screen.queryByRole('button', { name: '새 작품 찾기' })).toBeNull()
    expect(screen.getByRole('textbox', { name: '질문' }).getAttribute('placeholder')).toBe('오늘은 뭘 볼까')
    expect(screen.getByRole('button', { name: '묻기' })).toBeTruthy()
    expect(fetches.filter((f) => f.endsWith('/api/ai/curate'))).toHaveLength(0)
  })

  it('처음 화면에는 찜 선반만 있고 지난 답은 펼치지 않는다', async () => {
    messages = historyMessages
    const { user, router } = open('/curator')
    const shelf = await screen.findByRole('region', { name: '찜해 둔 2편' })
    const links = within(shelf).getAllByRole('link')
    expect(links.map((link) => link.getAttribute('aria-label'))).toEqual(['주말의 레시피', '도쿄 브이로그'])
    expect(screen.queryByText('우주 이야기로 골랐어요.')).toBeNull()
    expect(screen.queryByRole('list', { name: '추천 작품' })).toBeNull()
    await user.click(links[0]!)
    expect(router.state.location.pathname).toBe('/works/w-recipe')
  })

  it('찜이 없으면 선반을 그리지 않는다', async () => {
    works = [seen]
    const { client } = open('/curator')
    await screen.findByRole('textbox', { name: '질문' })
    await vi.waitFor(() => expect(client.getQueryData(['works'])).toEqual([seen]))
    expect(screen.queryByText(/찜해 둔/)).toBeNull()
  })

  it('mode 없이 묻고, 섞인 답을 rank 순서로 보여 주며 카드 전체가 상세로 간다', async () => {
    const { user, router } = open('/curator')
    await user.type(await screen.findByRole('textbox', { name: '질문' }), '우주 영화{Enter}')
    expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
    expect(curateBodies).toEqual([{ prompt: '우주 영화' }])
    expect(screen.getByText('우주 영화')).toBeTruthy()
    expect(screen.queryByRole('region', { name: /찜해 둔/ })).toBeNull()
    const cards = cardsOf()
    expect(cards.map((card) => card.querySelector('.curator-title')?.textContent)).toEqual(['인터스텔라새 작품', '주말의 레시피', '도쿄 브이로그'])
    expect(within(cards[0]!).getByText('새 작품')).toBeTruthy()
    expect(within(cards[1]!).queryByText('새 작품')).toBeNull()
    expect(cards[0]?.textContent).toContain('영화 · 2014')
    expect(cards[1]?.textContent).toContain('영화 · 1시간 25분')
    expect(cards[1]?.textContent).toContain('잔잔한 요리 영화예요.')
    expect(cards[2]?.textContent).toContain('유튜브 · 24:00')
    expect(screen.queryByRole('button', { name: /찜하기/ })).toBeNull()
    expect(cards[0]?.querySelector('img')?.getAttribute('src')).toBe('/api/catalog/posters/157336.jpg')
    // YouTube sits uncut in the 2:3 frame on a blur of itself.
    expect(cards[2]?.querySelector('.artwork.poster .blur-fill')).toBeTruthy()
    expect(cards[2]?.querySelector('.curator-fit img')?.getAttribute('src')).toBe('/api/art/vlog.jpg')
    const links = cards.map((card) => within(card).getByRole('link'))
    expect(links.map((link) => link.getAttribute('href'))).toEqual(['/catalog/movie/tmdb/157336', '/works/w-recipe', '/works/w-vlog'])
    await user.click(links[0]!)
    expect(await screen.findByRole('heading', { name: '인터스텔라', level: 1 })).toBeTruthy()
    expect(router.state.location.pathname).toBe('/catalog/movie/tmdb/157336')
  })

  it('묻기 전엔 숨쉬는 빛, 기다릴 땐 도는 빛, 답이 오면 빛을 끈다', async () => {
    const release = gateCurate()
    const { user } = open('/curator')
    await user.type(await screen.findByRole('textbox', { name: '질문' }), '뭐 볼까{Enter}')
    // Before the first question only the outer pulse was on; asking switches to the inner beam.
    expect((await screen.findByRole('status')).textContent).toBe('고르는 중…')
    expect(beams('any')).toHaveLength(2)
    expect(beams('active')).toHaveLength(1)
    expect(beams('active')[0]?.classList.contains('curator-field')).toBe(true)
    expect(screen.getByRole('region', { name: '추천' }).getAttribute('aria-busy')).toBe('true')
    expect((await screen.findByRole('button', { name: '가볍게 90분 이내' })).hasAttribute('disabled')).toBe(false)
    expect(screen.getByRole('button', { name: '묻기' }).hasAttribute('disabled')).toBe(true)
    expect(document.querySelectorAll('.curator-sk-art')).toHaveLength(3)
    release()
    expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
    expect(screen.getByRole('region', { name: '추천' }).hasAttribute('aria-busy')).toBe(false)
    await vi.waitFor(() => expect(beams('active')).toHaveLength(0))
    expect(curateBodies).toHaveLength(1)
  })

  it('처음 화면에서는 바깥 빛만 켜져 있다', async () => {
    open('/curator')
    await screen.findByRole('textbox', { name: '질문' })
    expect(beams('active')).toHaveLength(1)
    expect(beams('active')[0]?.classList.contains('curator-field')).toBe(false)
  })

  it('동작 줄이기에서는 빛을 켜지 않고 글자로만 알린다', async () => {
    stubMedia(true)
    const release = gateCurate()
    const { user } = open('/curator')
    const input = await screen.findByRole('textbox', { name: '질문' })
    expect(beams('any')).toHaveLength(2)
    expect(beams('active')).toHaveLength(0)
    await user.type(input, '뭐 볼까{Enter}')
    expect((await screen.findByRole('status')).textContent).toBe('고르는 중…')
    expect(screen.getByRole('region', { name: '추천' }).getAttribute('aria-busy')).toBe('true')
    expect(beams('active')).toHaveLength(0)
    release()
    expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
  })

  it('카드로 상세에 갔다가 뒤로 오면 물은 문장과 답을 다시 그리고, 묻기 전 빛은 켜지 않는다', async () => {
    const { user, router } = open('/curator')
    await user.type(await screen.findByRole('textbox', { name: '질문' }), '우주 영화{Enter}')
    expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
    await vi.waitFor(() => expect(router.state.location.state.curator?.prompt).toBe('우주 영화'))
    await user.click(within(cardsOf()[1]!).getByRole('link'))
    await vi.waitFor(() => expect(router.state.location.pathname).toBe('/works/w-recipe'))
    router.history.back()
    expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
    expect(router.state.location.pathname).toBe('/curator')
    expect(within(screen.getByRole('region', { name: '추천' })).getByText('우주 영화')).toBeTruthy()
    expect(cardsOf()).toHaveLength(3)
    expect(screen.queryByRole('region', { name: /찜해 둔/ })).toBeNull()
    expect(beams('active')).toHaveLength(0)
    expect(curateBodies).toHaveLength(1)
    // Forward and back again land on the same entries.
    router.history.forward()
    await vi.waitFor(() => expect(router.state.location.pathname).toBe('/works/w-recipe'))
    router.history.back()
    expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
  })

  it('상단 메뉴로 새로 들어오면 답 없이 처음 화면이다', async () => {
    const { user, router } = open('/curator')
    await user.type(await screen.findByRole('textbox', { name: '질문' }), '우주 영화{Enter}')
    expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
    await vi.waitFor(() => expect(router.state.location.state.curator).toBeTruthy())
    await user.click(within(screen.getByRole('navigation', { name: '주 메뉴' })).getByRole('link', { name: '추천' }))
    expect(await screen.findByRole('region', { name: '찜해 둔 2편' })).toBeTruthy()
    expect(screen.queryByText('우주 이야기로 골랐어요.')).toBeNull()
    finishFades()
    await vi.waitFor(() => expect(beams('active')).toHaveLength(1))
    // The previous entry still holds its answer.
    router.history.back()
    expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
  })

  it('실패한 답은 히스토리에 남기지 않는다', async () => {
    answers = [result({ state: 'failed', errorKind: 'timeout', tasteUsed: false })]
    const { user, router } = open('/curator')
    await user.type(await screen.findByRole('textbox', { name: '질문' }), '뭐 볼까{Enter}')
    expect(await screen.findByRole('alert')).toBeTruthy()
    expect(router.state.location.state.curator).toBeUndefined()
    await router.navigate({ to: '/works/$id', params: { id: 'w-recipe' } })
    router.history.back()
    expect(await screen.findByRole('region', { name: '찜해 둔 2편' })).toBeTruthy()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('서버 예시 칩은 추천 요청 없이 입력창에 문장을 넣고 끝에 커서를 둔다', async () => {
    suggestions = dailyQuestions
    const { user } = open('/curator')
    const input = await screen.findByRole<HTMLInputElement>('textbox', { name: '질문' })
    await user.type(input, '있던 글자')
    await user.click(await screen.findByRole('button', { name: dailyQuestions[0] }))
    expect(suggestionLabels()).toEqual(dailyQuestions)
    expect(input.value).toBe(dailyQuestions[0])
    expect(document.activeElement).toBe(input)
    expect([input.selectionStart, input.selectionEnd]).toEqual([dailyQuestions[0]!.length, dailyQuestions[0]!.length])
    expect(curateBodies).toEqual([])
    expect(fetches.filter((f) => f.endsWith('/api/ai/curate'))).toHaveLength(0)
    expect(screen.queryByRole('region', { name: '추천' })).toBeNull()
    // Filling the box is not a question: the pre-question light on the first visit stays on.
    expect(beams('active')).toHaveLength(1)
    expect(beams('active')[0]?.classList.contains('curator-field')).toBe(false)
    // The person can edit the sentence, then send it with Enter.
    await user.type(input, ' 추천해줘{Enter}')
    expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
    expect(curateBodies).toEqual([{ prompt: `${dailyQuestions[0]} 추천해줘` }])
    expect(input.value).toBe('')
    expect(suggestionLabels()).toEqual(dailyQuestions)
    expect(suggestionCalls()).toHaveLength(1)
  })

  it('응답을 기다리는 동안에는 고정 예시를 먼저 띄우지 않는다', async () => {
    suggestions = dailyQuestions
    let release = () => {}
    suggestionGate = new Promise<void>((resolve) => { release = resolve })
    open('/curator')
    await vi.waitFor(() => expect(suggestionCalls()).toHaveLength(1))
    expect(suggestionLabels()).toEqual([])
    release()
    await screen.findByRole('button', { name: dailyQuestions[0] })
    expect(suggestionLabels()).toEqual(dailyQuestions)
  })

  it('예시 요청에 실패하면 고정 문장을 쓴다', async () => {
    suggestions = 'error'
    open('/curator')
    await screen.findByRole('button', { name: exampleQuestions[0] })
    expect(suggestionLabels()).toEqual(exampleQuestions)
    expect(suggestionCalls()).toHaveLength(1)
  })

  it('한 방문 동안 예시를 유지하고 한 시간이 지난 뒤 다시 들어와야 새로 읽는다', async () => {
    const { client, router } = open('/curator')
    await screen.findByRole('button', { name: exampleQuestions[0] })
    suggestions = dailyQuestions
    const leave = () => act(() => router.navigate({ to: '/works/$id', params: { id: 'w-recipe' } }))
    const enter = () => act(() => router.navigate({ to: '/curator' }))
    await leave()
    await enter()
    await screen.findByRole('button', { name: exampleQuestions[0] })
    expect(suggestionCalls()).toHaveLength(1)

    const now = Date.now.bind(Date)
    vi.spyOn(Date, 'now').mockImplementation(() => now() + 60 * 60 * 1000 + 1)
    fireEvent.focus(window)
    // Even a change elsewhere in the shared cache doesn't alter the mounted chips.
    act(() => client.setQueryData(['ai-suggestions'], dailyQuestions, { updatedAt: now() }))
    expect(suggestionLabels()).toEqual(exampleQuestions)
    expect(suggestionCalls()).toHaveLength(1)
    await leave()
    await enter()
    await screen.findByRole('button', { name: dailyQuestions[0] })
    expect(suggestionLabels()).toEqual(dailyQuestions)
    expect(suggestionCalls()).toHaveLength(2)
  })

  it('칩은 묻는 중에도 눌러 입력창에 넣을 수 있고, 묻기 버튼은 잠겨 있다', async () => {
    const release = gateCurate()
    const { user } = open('/curator')
    const input = await screen.findByRole<HTMLInputElement>('textbox', { name: '질문' })
    await user.type(input, '첫 질문{Enter}')
    await screen.findByText('고르는 중…')
    const chip = await screen.findByRole('button', { name: '여운 남는 영화' })
    expect(chip.hasAttribute('disabled')).toBe(false)
    await user.click(chip)
    expect(input.value).toBe('여운 남는 영화')
    expect(document.activeElement).toBe(input)
    expect(screen.getByRole('button', { name: '묻기' }).hasAttribute('disabled')).toBe(true)
    await user.keyboard('{Enter}')
    release()
    expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
    expect(curateBodies).toEqual([{ prompt: '첫 질문' }])
    expect(input.value).toBe('여운 남는 영화')
  })

  it('기록 서랍은 접힌 채 열리고, 한 번에 하나만 펼치며 Esc로 닫힌다', async () => {
    messages = historyMessages
    const { user } = open('/curator')
    const button = await screen.findByRole('button', { name: '추천 기록' })
    await user.click(button)
    const drawer = screen.getByRole('dialog', { name: '기록' })
    expect(within(drawer).getByText('최근 40개까지 이 서버에 남아요.')).toBeTruthy()
    const heads = within(drawer).getAllByRole('button', { expanded: false })
    expect(heads).toHaveLength(3)
    expect(heads[0]?.querySelector('time')?.dateTime).toBe('2026-12-02T00:00:00.000Z')
    expect(heads[0]?.querySelectorAll('.curator-trio .curator-art')).toHaveLength(3)

    await user.click(heads[0]!)
    expect(heads[0]?.getAttribute('aria-expanded')).toBe('true')
    expect(within(drawer).getByText('우주 이야기로 골랐어요.')).toBeTruthy()
    const posters = within(within(drawer).getByRole('group', { name: '그때 추천받은 작품' })).getAllByRole('button')
    expect(posters.map((poster) => poster.getAttribute('aria-label'))).toEqual(['인터스텔라', '주말의 레시피', '도쿄 브이로그'])
    expect(posters[0]?.getAttribute('aria-pressed')).toBe('true')
    expect(within(drawer).getByText('여운 있는 SF예요.')).toBeTruthy()
    expect(within(drawer).getByRole('link', { name: '인터스텔라' }).getAttribute('href')).toBe('/catalog/movie/tmdb/157336')
    await user.click(posters[1]!)
    expect(posters[1]?.getAttribute('aria-pressed')).toBe('true')
    expect(posters[0]?.getAttribute('aria-pressed')).toBe('false')
    expect(within(drawer).queryByText('여운 있는 SF예요.')).toBeNull()
    expect(within(drawer).getByText('잔잔한 요리 영화예요.')).toBeTruthy()
    expect(within(drawer).getByRole('link', { name: '주말의 레시피' }).getAttribute('href')).toBe('/works/w-recipe')

    // An older discover answer opens the same way; the first one folds.
    await user.click(heads[2]!)
    expect(heads[0]?.getAttribute('aria-expanded')).toBe('false')
    expect(heads[2]?.getAttribute('aria-expanded')).toBe('true')
    expect(within(drawer).getAllByRole('group', { name: '그때 추천받은 작품' })).toHaveLength(1)
    expect(within(drawer).getByText('새로 볼 만한 작품이에요.')).toBeTruthy()

    await user.keyboard('{Escape}')
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(document.activeElement).toBe(button)
  })

  it('서랍이 열린 동안 Tab은 서랍 안에서 돌고 뒤 페이지는 스크롤되지 않는다', async () => {
    messages = historyMessages
    const { user } = open('/curator')
    await user.click(await screen.findByRole('button', { name: '추천 기록' }))
    const drawer = screen.getByRole('dialog', { name: '기록' })
    const close = within(drawer).getByRole('button', { name: '닫기' })
    const heads = within(drawer).getAllByRole('button', { expanded: false })
    expect(document.activeElement).toBe(close)
    expect(document.body.style.position).toBe('fixed')
    heads.at(-1)!.focus()
    await user.tab()
    expect(document.activeElement).toBe(close)
    await user.tab({ shift: true })
    expect(document.activeElement).toBe(heads.at(-1))
    await user.tab({ shift: true })
    expect(document.activeElement).toBe(heads.at(-2))
    await user.keyboard('{Escape}')
    expect(document.body.style.position).toBe('')
  })

  it('서랍 바깥을 누르면 닫힌다', async () => {
    const { user } = open('/curator')
    await user.click(await screen.findByRole('button', { name: '추천 기록' }))
    const drawer = screen.getByRole('dialog', { name: '기록' })
    expect(within(drawer).getByText('물어본 질문이 여기에 남아요.')).toBeTruthy()
    fireEvent.click(drawer)
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('지금 다시 묻기는 서랍을 닫고 같은 질문을 다시 보낸다', async () => {
    messages = historyMessages
    const { user } = open('/curator')
    await user.click(await screen.findByRole('button', { name: '추천 기록' }))
    const drawer = screen.getByRole('dialog', { name: '기록' })
    await user.click(within(drawer).getByRole('button', { name: /어제 물은 질문/ }))
    await user.click(within(drawer).getByRole('button', { name: '지금 다시 묻기' }))
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
    expect(curateBodies).toEqual([{ prompt: '어제 물은 질문' }])
    expect(within(screen.getByRole('region', { name: '추천' })).getByText('어제 물은 질문')).toBeTruthy()
  })

  it('찜 목록 답에서 조건을 풀었으면 알려 준다', async () => {
    answers = [result({ ...wishlistAnswer, filter: { ...mixedAnswer.filter!, relaxed: ['runtime', 'type'] } })]
    const { user } = open('/curator')
    await user.click(await screen.findByRole('button', { name: '가볍게 90분 이내' }))
    await user.keyboard('{Enter}')
    expect(await screen.findByText('맞는 찜이 적어서 시간·유형 조건을 풀었어요.')).toBeTruthy()
  })

  it('auto 답에는 조건을 풀었어도 안내하지 않는다', async () => {
    // e.g. "인터스텔라 같은 영화 찾아줘": three new finds, while relaxing gathered wishlist candidates.
    answers = [result({ ...discoverAnswer, mode: 'auto', filter: { ...mixedAnswer.filter!, relaxed: ['type'] } })]
    const { user } = open('/curator')
    await user.click(await screen.findByRole('button', { name: '인터스텔라 같은 영화 찾아줘' }))
    await user.keyboard('{Enter}')
    expect(await screen.findByText('새로 볼 만한 작품이에요.')).toBeTruthy()
    expect(cardsOf()).toHaveLength(2)
    expect(screen.queryByText(/조건을 풀었어요/)).toBeNull()
  })

  it('맞는 작품이 없으면 다르게 물어보라고 한다', async () => {
    answers = [result({ message: '' })]
    const { user } = open('/curator')
    await user.type(await screen.findByRole('textbox', { name: '질문' }), '뭐 볼까{Enter}')
    expect(await screen.findByText('맞는 작품을 찾지 못했어요. 다르게 물어봐 주세요.')).toBeTruthy()
    expect(screen.queryByRole('list', { name: '추천 작품' })).toBeNull()
  })

  it('AI가 꺼져 있거나 설정이 부족하면 묻지 않고 설정으로 안내한다', async () => {
    status = { ...status, enabled: false }
    open('/curator')
    expect(await screen.findByText(/AI가 꺼져 있어요/)).toBeTruthy()
    expect(screen.getByRole('link', { name: '설정 보기' }).getAttribute('href')).toBe('/settings')
    expect(screen.queryByRole('textbox', { name: '질문' })).toBeNull()
    expect(screen.getByRole('button', { name: '추천 기록' })).toBeTruthy()
    cleanup()
    status = { ...status, enabled: true, configured: false, missing: ['LLM_API_KEY'] }
    open('/curator')
    expect(await screen.findByText(/AI 설정이 부족해요/)).toBeTruthy()
    expect(fetches.filter((f) => f.endsWith('/api/ai/curate'))).toHaveLength(0)
  })

  it('서버가 꺼짐을 알리면 같은 안내를 보여 준다', async () => {
    answers = [result({ state: 'not_configured', tasteUsed: false })]
    const { user } = open('/curator')
    await user.type(await screen.findByRole('textbox', { name: '질문' }), '뭐 볼까{Enter}')
    expect(await screen.findByText(/AI 설정이 부족해요/)).toBeTruthy()
  })

  it('실패하면 이유를 알리고 다시 시도한다', async () => {
    answers = [result({ state: 'failed', errorKind: 'timeout', tasteUsed: false }), 'down', mixedAnswer]
    const { user } = open('/curator')
    await user.type(await screen.findByRole('textbox', { name: '질문' }), '뭐 볼까{Enter}')
    expect((await screen.findByRole('alert')).textContent).toBe('추천을 받지 못했어요. 응답이 늦어요.')
    await user.click(screen.getByRole('button', { name: '다시 시도' }))
    expect((await screen.findByRole('alert')).textContent).toBe('추천을 받지 못했어요. 앱 서버에 연결할 수 없어요.')
    await user.click(screen.getByRole('button', { name: '다시 시도' }))
    expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
    expect(curateBodies).toEqual([{ prompt: '뭐 볼까' }, { prompt: '뭐 볼까' }, { prompt: '뭐 볼까' }])
  })

  it('작품 확인에 실패하면 다르게 묻기 대신 다시 시도를 안내한다', async () => {
    answers = [result({ dropped: 3, catalogFailed: true }), mixedAnswer]
    const { user } = open('/curator')
    await user.type(await screen.findByRole('textbox', { name: '질문' }), 'SF 추천{Enter}')
    expect((await screen.findByRole('alert')).textContent).toBe('작품 정보를 확인하지 못했어요. 잠시 뒤에 다시 해 주세요.')
    expect(screen.queryByText(/다르게 물어봐/)).toBeNull()
    await user.click(screen.getByRole('button', { name: '다시 시도' }))
    expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
    expect(curateBodies).toEqual([{ prompt: 'SF 추천' }, { prompt: 'SF 추천' }])
  })
  describe('다시 추천', () => {
    const second = result({ message: '이번엔 다르게 골랐어요.', finds: [{ item: glory, reason: '잔잔한 드라마예요.', rank: 1 }] })
    const again = () => screen.getByRole('button', { name: '다시 추천' })

    it('같은 질문을 mode 없이 다시 보내고, 기다리는 동안 묻는 중과 같으며, 답과 히스토리 state를 바꾼다', async () => {
      answers = [mixedAnswer, second]
      const { user, router } = open('/curator')
      await user.type(await screen.findByRole('textbox', { name: '질문' }), '우주 영화{Enter}')
      expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
      await vi.waitFor(() => expect(router.state.location.state.curator?.result.message).toBe('우주 이야기로 골랐어요.'))
      // The button sits on the asked sentence's row, after the sentence.
      const row = screen.getByText('우주 영화').parentElement!
      expect(row.lastElementChild).toBe(again())
      expect(again().querySelector('svg')).toBeTruthy()

      await vi.waitFor(() => expect(beams('active')).toHaveLength(0))
      finishFades()
      const release = gateCurate()
      answers = [second]
      await user.click(again())
      expect((await screen.findByRole('status')).textContent).toBe('고르는 중…')
      expect(document.querySelectorAll('.curator-sk-art')).toHaveLength(3)
      expect(beams('active')).toHaveLength(1)
      expect(beams('active')[0]?.classList.contains('curator-field')).toBe(true)
      expect(screen.getByRole('region', { name: '추천' }).getAttribute('aria-busy')).toBe('true')
      expect(again().hasAttribute('disabled')).toBe(true)
      expect(screen.getByText('우주 영화')).toBeTruthy()
      release()
      expect(await screen.findByText('이번엔 다르게 골랐어요.')).toBeTruthy()
      expect(screen.queryByText('우주 이야기로 골랐어요.')).toBeNull()
      expect(cardsOf()).toHaveLength(1)
      expect(curateBodies).toEqual([{ prompt: '우주 영화' }, { prompt: '우주 영화' }])
      expect(again().hasAttribute('disabled')).toBe(false)
      await vi.waitFor(() => expect(router.state.location.state.curator?.result.message).toBe('이번엔 다르게 골랐어요.'))
      expect(router.state.location.state.curator?.prompt).toBe('우주 영화')
      expect(fetches.filter((f) => f === 'POST /api/ai/curate')).toHaveLength(2)
    })

    it('뒤로 가기로 복원된 답에서도 다시 받을 수 있고, 돌아와도 새 답이 남는다', async () => {
      answers = [mixedAnswer, second]
      const { user, router } = open('/curator')
      await user.type(await screen.findByRole('textbox', { name: '질문' }), '우주 영화{Enter}')
      expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
      await vi.waitFor(() => expect(router.state.location.state.curator).toBeTruthy())
      await user.click(within(cardsOf()[1]!).getByRole('link'))
      await vi.waitFor(() => expect(router.state.location.pathname).toBe('/works/w-recipe'))
      router.history.back()
      expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
      expect(curateBodies).toHaveLength(1)
      await user.click(again())
      expect(await screen.findByText('이번엔 다르게 골랐어요.')).toBeTruthy()
      expect(curateBodies).toEqual([{ prompt: '우주 영화' }, { prompt: '우주 영화' }])
      await vi.waitFor(() => expect(router.state.location.state.curator?.result.message).toBe('이번엔 다르게 골랐어요.'))
      await user.click(within(cardsOf()[0]!).getByRole('link'))
      await vi.waitFor(() => expect(router.state.location.pathname).toMatch(/^\/catalog\//))
      router.history.back()
      expect(await screen.findByText('이번엔 다르게 골랐어요.')).toBeTruthy()
      expect(screen.queryByText('우주 이야기로 골랐어요.')).toBeNull()
    })

    it('다시 받는 동안 다른 항목으로 가면 그 항목의 state는 건드리지 않고 원래 항목은 이전 답을 지킨다', async () => {
      answers = [mixedAnswer, second]
      const { user, router } = open('/curator')
      await user.type(await screen.findByRole('textbox', { name: '질문' }), '우주 영화{Enter}')
      expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
      await vi.waitFor(() => expect(router.state.location.state.curator).toBeTruthy())
      await vi.waitFor(() => expect(beams('active')).toHaveLength(0))
      finishFades()
      const release = gateCurate()
      answers = [second]
      await user.click(again())
      await screen.findByText('고르는 중…')
      // A new /curator entry while the request is in flight.
      await user.click(within(screen.getByRole('navigation', { name: '주 메뉴' })).getByRole('link', { name: '추천' }))
      await vi.waitFor(() => expect(router.state.location.state.curator).toBeUndefined())
      release()
      expect(await screen.findByText('이번엔 다르게 골랐어요.')).toBeTruthy()
      // The new answer was shown but not written into the entry that never asked it.
      expect(router.state.location.state.curator).toBeUndefined()
      router.history.back()
      expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
      expect(screen.queryByText('이번엔 다르게 골랐어요.')).toBeNull()
      expect(router.state.location.state.curator?.result.message).toBe('우주 이야기로 골랐어요.')
      expect(curateBodies).toEqual([{ prompt: '우주 영화' }, { prompt: '우주 영화' }])
    })

    it('맞는 작품 없음에도 있고, 실패·작품 확인 실패·꺼짐·묻는 중에는 없다', async () => {
      answers = [result({ message: '' })]
      const { user } = open('/curator')
      await user.type(await screen.findByRole('textbox', { name: '질문' }), '뭐 볼까{Enter}')
      expect(await screen.findByText('맞는 작품을 찾지 못했어요. 다르게 물어봐 주세요.')).toBeTruthy()
      expect(again()).toBeTruthy()
      cleanup()

      answers = [result({ state: 'failed', errorKind: 'timeout', tasteUsed: false })]
      const failed = open('/curator')
      await failed.user.type(await screen.findByRole('textbox', { name: '질문' }), '뭐 볼까{Enter}')
      expect(await screen.findByRole('button', { name: '다시 시도' })).toBeTruthy()
      expect(screen.queryByRole('button', { name: '다시 추천' })).toBeNull()
      cleanup()

      answers = [result({ dropped: 3, catalogFailed: true })]
      const catalog = open('/curator')
      await catalog.user.type(await screen.findByRole('textbox', { name: '질문' }), '뭐 볼까{Enter}')
      expect(await screen.findByRole('button', { name: '다시 시도' })).toBeTruthy()
      expect(screen.queryByRole('button', { name: '다시 추천' })).toBeNull()
      cleanup()

      answers = [result({ state: 'not_configured', tasteUsed: false })]
      const off = open('/curator')
      await off.user.type(await screen.findByRole('textbox', { name: '질문' }), '뭐 볼까{Enter}')
      expect(await screen.findByText(/AI 설정이 부족해요/)).toBeTruthy()
      expect(screen.queryByRole('button', { name: '다시 추천' })).toBeNull()
      cleanup()

      status = { ...status, enabled: false }
      open('/curator')
      expect(await screen.findByText(/AI가 꺼져 있어요/)).toBeTruthy()
      expect(screen.queryByRole('button', { name: '다시 추천' })).toBeNull()
    })

    it('처음 묻는 중에는 버튼이 없고, 다시 받다 실패하면 다시 시도만 남는다', async () => {
      answers = [mixedAnswer, 'down']
      const release = gateCurate()
      const { user } = open('/curator')
      await user.type(await screen.findByRole('textbox', { name: '질문' }), '우주 영화{Enter}')
      await screen.findByText('고르는 중…')
      expect(screen.queryByRole('button', { name: '다시 추천' })).toBeNull()
      release()
      expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
      await user.click(again())
      expect((await screen.findByRole('alert')).textContent).toBe('추천을 받지 못했어요. 앱 서버에 연결할 수 없어요.')
      expect(screen.queryByRole('button', { name: '다시 추천' })).toBeNull()
      expect(screen.getByRole('button', { name: '다시 시도' })).toBeTruthy()
    })
  })

  describe('기록 삭제', () => {
    const openDrawer = async () => {
      messages = [...historyMessages]
      const view = open('/curator')
      await view.user.click(await screen.findByRole('button', { name: '추천 기록' }))
      const drawer = screen.getByRole('dialog', { name: '기록' })
      return { ...view, drawer }
    }
    const head = (drawer: HTMLElement, name: RegExp) => within(drawer).getByRole('button', { name })

    it('삭제는 바로 지우지 않고 확인 줄로 바뀌며, 취소하면 삭제 버튼으로 돌아온다', async () => {
      const { user, drawer } = await openDrawer()
      expect(within(drawer).queryByRole('button', { name: '삭제' })).toBeNull()
      await user.click(head(drawer, /어제 물은 질문/))
      const remove = within(drawer).getByRole('button', { name: '삭제' })
      expect(within(drawer).getByRole('button', { name: '지금 다시 묻기' })).toBeTruthy()
      // 삭제 follows 지금 다시 묻기 on the same row.
      expect(remove.previousElementSibling).toBe(within(drawer).getByRole('button', { name: '지금 다시 묻기' }))
      await user.click(remove)
      expect(fetches.filter((f) => f.startsWith('DELETE'))).toHaveLength(0)
      const group = within(drawer).getByRole('group', { name: /이 기록을 지울까요\?$/ })
      // The group is named after the question it would delete, then the confirmation.
      expect(within(drawer).getByRole('group', { name: '어제 물은 질문 이 기록을 지울까요?' })).toBe(group)
      expect(within(group).getByRole('button', { name: '지우기' })).toBeTruthy()
      expect(within(drawer).queryByRole('button', { name: '지금 다시 묻기' })).toBeNull()
      expect(within(drawer).queryByRole('button', { name: '삭제' })).toBeNull()
      expect(document.activeElement).toBe(within(group).getByRole('button', { name: '취소' }))
      await user.click(within(group).getByRole('button', { name: '취소' }))
      expect(within(drawer).queryByRole('group', { name: /이 기록을 지울까요\?$/ })).toBeNull()
      expect(document.activeElement).toBe(within(drawer).getByRole('button', { name: '삭제' }))
      expect(fetches.filter((f) => f.startsWith('DELETE'))).toHaveLength(0)
      expect(within(drawer).getAllByRole('listitem')).toHaveLength(3)
    })

    it('Esc는 서랍을 닫기 전에 확인부터 취소한다', async () => {
      const { user, drawer } = await openDrawer()
      await user.click(head(drawer, /어제 물은 질문/))
      await user.click(within(drawer).getByRole('button', { name: '삭제' }))
      expect(within(drawer).getByRole('group', { name: /이 기록을 지울까요\?$/ })).toBeTruthy()
      await user.keyboard('{Escape}')
      expect(screen.getByRole('dialog', { name: '기록' })).toBeTruthy()
      expect(within(drawer).queryByRole('group', { name: /이 기록을 지울까요\?$/ })).toBeNull()
      expect(document.activeElement).toBe(within(drawer).getByRole('button', { name: '삭제' }))
      // A browser may send the dialog's cancel event right after the same key press; it must not close it.
      await user.click(within(drawer).getByRole('button', { name: '삭제' }))
      fireEvent.keyDown(drawer, { key: 'Escape' })
      fireEvent(drawer, new Event('cancel', { cancelable: true }))
      expect(screen.getByRole('dialog', { name: '기록' })).toBeTruthy()
      expect(within(drawer).queryByRole('group', { name: /이 기록을 지울까요\?$/ })).toBeNull()
      await new Promise((done) => setTimeout(done, 5))
      await user.keyboard('{Escape}')
      expect(screen.queryByRole('dialog')).toBeNull()
      expect(fetches.filter((f) => f.startsWith('DELETE'))).toHaveLength(0)
    })

    it('지우기는 요청하는 동안 두 버튼을 잠그고, 성공하면 목록에서 빠지며 포커스는 다음 항목으로 간다', async () => {
      const release = gateCurate('/api/ai/messages/')
      messages = [...historyMessages]
      const { user } = open('/curator')
      await user.click(await screen.findByRole('button', { name: '추천 기록' }))
      const drawer = screen.getByRole('dialog', { name: '기록' })
      await user.click(head(drawer, /최근 질문/))
      await user.click(within(drawer).getByRole('button', { name: '삭제' }))
      await user.click(within(drawer).getByRole('button', { name: '지우기' }))
      expect(within(drawer).getByRole('button', { name: '지우기' }).hasAttribute('disabled')).toBe(true)
      expect(within(drawer).getByRole('button', { name: '취소' }).hasAttribute('disabled')).toBe(true)
      // Esc does not close the drawer or hide the pending delete.
      await user.keyboard('{Escape}')
      expect(screen.getByRole('dialog', { name: '기록' })).toBeTruthy()
      expect(within(drawer).getByRole('group', { name: /이 기록을 지울까요\?$/ })).toBeTruthy()
      release()
      await vi.waitFor(() => expect(within(drawer).queryByText('최근 질문')).toBeNull())
      expect(fetches).toContain('DELETE /api/ai/messages/8')
      expect(within(drawer).getAllByRole('listitem')).toHaveLength(2)
      expect(document.activeElement).toBe(head(drawer, /어제 물은 질문/))
      expect(head(drawer, /어제 물은 질문/).getAttribute('aria-expanded')).toBe('false')
    })

    it('삭제 요청 중에는 다른 항목 펼침이 무시되고, 서랍을 닫아도 응답 뒤 목록에서 빠진다', async () => {
      const release = gateCurate('/api/ai/messages/')
      messages = [...historyMessages]
      const { user, client } = open('/curator')
      await user.click(await screen.findByRole('button', { name: '추천 기록' }))
      const drawer = screen.getByRole('dialog', { name: '기록' })
      const first = head(drawer, /최근 질문/)
      const other = head(drawer, /어제 물은 질문/)
      await user.click(first)
      await user.click(within(drawer).getByRole('button', { name: '삭제' }))
      await user.click(within(drawer).getByRole('button', { name: '지우기' }))
      await user.click(other)
      expect(other.getAttribute('aria-expanded')).toBe('false')
      expect(first.getAttribute('aria-expanded')).toBe('true')
      expect(within(drawer).getByRole('group', { name: /이 기록을 지울까요\?$/ })).toBeTruthy()
      // The close button is not locked; the delete finishes without the drawer.
      await user.click(within(drawer).getByRole('button', { name: '닫기' }))
      expect(screen.queryByRole('dialog')).toBeNull()
      release()
      await vi.waitFor(() => expect(client.getQueryData<AIMessage[]>(['ai-messages'])?.map((message) => message.id)).toEqual([7, 6]))
      await user.click(screen.getByRole('button', { name: '추천 기록' }))
      const again = screen.getByRole('dialog', { name: '기록' })
      expect(within(again).queryByText('최근 질문')).toBeNull()
      expect(within(again).getAllByRole('listitem')).toHaveLength(2)
    })

    it('마지막 항목을 지우면 이전 항목으로, 하나뿐이면 닫기 버튼으로 포커스가 가고 빈 상태가 된다', async () => {
      const { user, drawer } = await openDrawer()
      await user.click(head(drawer, /그제 물은 질문/))
      await user.click(within(drawer).getByRole('button', { name: '삭제' }))
      await user.click(within(drawer).getByRole('button', { name: '지우기' }))
      await vi.waitFor(() => expect(within(drawer).queryByText('그제 물은 질문')).toBeNull())
      expect(document.activeElement).toBe(head(drawer, /어제 물은 질문/))

      for (const name of [/어제 물은 질문/, /최근 질문/]) {
        await user.click(head(drawer, name))
        await user.click(within(drawer).getByRole('button', { name: '삭제' }))
        await user.click(within(drawer).getByRole('button', { name: '지우기' }))
        await vi.waitFor(() => expect(within(drawer).queryByRole('button', { name })).toBeNull())
      }
      expect(await within(drawer).findByText('물어본 질문이 여기에 남아요.')).toBeTruthy()
      expect(document.activeElement).toBe(within(drawer).getByRole('button', { name: '닫기' }))
      expect(within(drawer).queryByRole('list')).toBeNull()
      expect(within(drawer).getByText('최근 40개까지 이 서버에 남아요.')).toBeTruthy()
    })

    it('실패하면 확인 줄 아래에 안내하고 다시 누를 수 있다', async () => {
      const { user, drawer } = await openDrawer()
      await user.click(head(drawer, /어제 물은 질문/))
      await user.click(within(drawer).getByRole('button', { name: '삭제' }))
      removeFails = true
      await user.click(within(drawer).getByRole('button', { name: '지우기' }))
      expect((await within(drawer).findByRole('alert')).textContent).toBe('지우지 못했어요. 다시 해 주세요.')
      expect(within(drawer).getByRole('group', { name: /이 기록을 지울까요\?$/ })).toBeTruthy()
      expect(within(drawer).getAllByRole('listitem')).toHaveLength(3)
      const yes = within(drawer).getByRole('button', { name: '지우기' })
      expect(yes.hasAttribute('disabled')).toBe(false)
      expect(within(drawer).getByRole('button', { name: '취소' }).hasAttribute('disabled')).toBe(false)
      expect(document.activeElement).toBe(yes)
      removeFails = false
      await user.click(yes)
      await vi.waitFor(() => expect(within(drawer).queryByText('어제 물은 질문')).toBeNull())
      expect(within(drawer).queryByRole('alert')).toBeNull()
      expect(within(drawer).getAllByRole('listitem')).toHaveLength(2)
    })

    it('실패·포스터 없음·예전 wishlist, discover 기록도 지울 수 있다', async () => {
      const failed = result({ state: 'failed', errorKind: 'timeout', tasteUsed: false })
      messages = [
        { id: 12, createdAt: '2026-12-02T01:00:00.000Z', prompt: '실패한 질문', result: failed },
        { id: 11, createdAt: '2026-12-02T00:30:00.000Z', prompt: '빈 답 질문', result: result({ message: '' }) },
        { id: 10, createdAt: '2026-12-02T00:20:00.000Z', prompt: '옛 찜 질문', result: wishlistAnswer },
        { id: 9, createdAt: '2026-12-02T00:10:00.000Z', prompt: '옛 새 작품 질문', result: discoverAnswer },
      ]
      const { user } = open('/curator')
      await user.click(await screen.findByRole('button', { name: '추천 기록' }))
      const drawer = screen.getByRole('dialog', { name: '기록' })
      for (const [name, id] of [[/실패한 질문/, 12], [/빈 답 질문/, 11], [/옛 찜 질문/, 10], [/옛 새 작품 질문/, 9]] as const) {
        await user.click(head(drawer, name))
        await user.click(within(drawer).getByRole('button', { name: '삭제' }))
        await user.click(within(drawer).getByRole('button', { name: '지우기' }))
        await vi.waitFor(() => expect(fetches).toContain(`DELETE /api/ai/messages/${id}`))
        await vi.waitFor(() => expect(within(drawer).queryByRole('button', { name })).toBeNull())
      }
      expect(await within(drawer).findByText('물어본 질문이 여기에 남아요.')).toBeTruthy()
    })

    it('지금 화면에 떠 있는 답은 기록을 지워도 그대로다', async () => {
      messages = [{ id: 21, createdAt: '2026-12-02T02:00:00.000Z', prompt: '우주 영화', result: mixedAnswer }]
      const { user, router } = open('/curator')
      await user.type(await screen.findByRole('textbox', { name: '질문' }), '우주 영화{Enter}')
      expect(await screen.findByText('우주 이야기로 골랐어요.')).toBeTruthy()
      await vi.waitFor(() => expect(router.state.location.state.curator).toBeTruthy())
      await user.click(screen.getByRole('button', { name: '추천 기록' }))
      const drawer = screen.getByRole('dialog', { name: '기록' })
      await user.click(await within(drawer).findByRole('button', { name: /우주 영화/ }))
      await user.click(within(drawer).getByRole('button', { name: '삭제' }))
      await user.click(within(drawer).getByRole('button', { name: '지우기' }))
      await vi.waitFor(() => expect(within(drawer).queryByRole('list')).toBeNull())
      await user.keyboard('{Escape}')
      expect(screen.queryByRole('dialog')).toBeNull()
      expect(screen.getByText('우주 이야기로 골랐어요.')).toBeTruthy()
      expect(cardsOf()).toHaveLength(3)
      expect(router.state.location.state.curator?.result.message).toBe('우주 이야기로 골랐어요.')
    })
  })

})

// jsdom cannot measure layout; the 360/720/1280px widths were checked in headless Chrome
// (see the result file). This guards the rules those checks rely on.
describe('AI 큐레이터 스타일', () => {
  const css = readFileSync(resolve(process.cwd(), 'src/styles.css'), 'utf8')
  const rules = css.slice(css.indexOf('/* AI curator'))

  it('토큰 색과 반경만 쓰고 13px 미만 글자가 없다', () => {
    expect(rules.length).toBeGreaterThan(100)
    expect(rules).not.toMatch(/#[0-9a-f]{3,8}\b/i)
    expect(rules).not.toMatch(/rgba?\(/)
    expect(rules).not.toMatch(/border-radius:\s*\d/)
    for (const [, size] of rules.matchAll(/font-size:\s*(\d+)px/g)) expect(Number(size)).toBeGreaterThanOrEqual(13)
  })

  it('넓은 화면은 3열, 폰 폭에서는 옆으로 넘기고 페이지는 넘치지 않는다', () => {
    expect(rules).toMatch(/\.curator-cards \{[^}]*grid-template-columns: repeat\(3, minmax\(0, 1fr\)\)/)
    expect(rules).toMatch(/@media \(max-width: 520px\)[\s\S]*\.curator-cards \{[^}]*overflow-x: auto; scroll-snap-type: x mandatory/)
    expect(rules).toMatch(/@media \(max-width: 520px\)[\s\S]*\.curator-cards > li \{ flex: 0 0 62%/)
    // Bleeding rows use the page gutter itself, so they never stick out past the viewport.
    expect(rules).toMatch(/\.curator-cards \{[^}]*margin: -18px calc\(-1 \* var\(--gutter\)\)/)
    expect(rules).toMatch(/\.curator-form input \{[^}]*min-width: 0/)
    // The pulse glow blooms about 30px outside the box; at 360px that is wider than the gutter.
    expect(rules).toMatch(/\.curator-page \{[^}]*overflow-x: clip/)
  })

  it('동작 줄이기에서 스켈레톤과 서랍 움직임을 멈춘다', () => {
    expect(rules).toMatch(/@media \(prefers-reduced-motion: reduce\) \{[^}]*\.curator-sk, \.curator-drawer \{ animation: none/)
  })
})
