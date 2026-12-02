import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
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
const vlog: Work = { ...recipe, id: 'w-vlog', type: 'youtube', title: '도쿄 브이로그', runtimeMin: undefined, durationSec: 1440 }
const interstellar: SearchItem = {
  type: 'movie', source: 'tmdb', sourceId: '157336', title: '인터스텔라', creators: ['크리스토퍼 놀란'], releaseDate: '2014-11-06', more: false,
  previewUrl: 'https://image.tmdb.org/t/p/w342/157336.jpg',
}
const glory: SearchItem = { type: 'tv', source: 'tmdb', sourceId: '78188', title: '나의 아저씨', creators: [], releaseDate: '2018-03-21', more: false }

function result(patch: Partial<CurateResult>): CurateResult {
  return { state: 'ok', mode: 'wishlist', message: '', tasteUsed: true, candidates: 0, picks: [], finds: [], dropped: 0, catalogFailed: false, ...patch }
}

const wishlistAnswer = result({
  message: '머리 비우기 좋은 걸로 골랐어요.', candidates: 3,
  filter: { types: ['movie', 'youtube'], maxRuntimeMin: 90, moodKeywords: ['가볍게'], preferShort: false, relaxed: [] },
  picks: [{ work: recipe, reason: '잔잔한 요리 영화예요.' }, { work: vlog, reason: '짧고 가벼워요.' }],
})
const discoverAnswer = result({ mode: 'discover', message: '새로 볼 만한 작품이에요.', finds: [
  { item: interstellar, reason: '여운 있는 SF예요.' }, { item: glory, reason: '잔잔한 드라마예요.' },
], dropped: 1 })

let status: AIStatus
let messages: AIMessage[]
let answers: (CurateResult | 'error' | 'down')[]
const curateBodies: unknown[] = []
const registered: unknown[] = []
let registerFails = 0
let fetches: string[] = []

async function fakeFetch(input: Parameters<typeof fetch>[0], init?: RequestInit) {
  const request = input instanceof Request ? input : new Request(String(input), init)
  const url = new URL(request.url)
  fetches.push(`${request.method} ${url.pathname}`)
  if (url.pathname === '/api/auth/session') return Response.json({ authenticated: true })
  if (url.pathname === '/api/ai/status') return Response.json(status)
  if (url.pathname === '/api/ai/messages') return Response.json({ messages })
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
  if (url.pathname === '/api/works' && request.method === 'POST') {
    const body = await request.json()
    registered.push(body)
    if (registerFails > 0) {
      registerFails -= 1
      return Response.json({ status: 500 }, { status: 500 })
    }
    return Response.json({ work: { ...recipe, id: 'w-new', title: '인터스텔라' }, created: true }, { status: 201 })
  }
  return Response.json([])
}

beforeEach(() => {
  status = { enabled: true, configured: true, missing: [], modelFast: 'fast', modelBatch: 'batch' }
  messages = []
  answers = [wishlistAnswer]
  curateBodies.length = 0
  registered.length = 0
  registerFails = 0
  fetches = []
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
  return { router, user: userEvent.setup() }
}

describe('AI 큐레이터', () => {
  it('주 메뉴에서 열린다', async () => {
    const { user, router } = open('/')
    const nav = await screen.findByRole('navigation', { name: '주 메뉴' })
    await user.click(within(nav).getByRole('link', { name: '추천' }))
    expect(await screen.findByRole('heading', { name: '뭘 볼까?', level: 1 })).toBeTruthy()
    expect(router.state.location.pathname).toBe('/curator')
    expect(screen.getByRole('button', { name: '내 찜 목록에서', pressed: true })).toBeTruthy()
    expect(fetches.filter((f) => f.endsWith('/api/ai/curate'))).toHaveLength(0)
  })

  it('찜 목록에서 고른 작품과 이유를 보여 주고 상세로 이동한다', async () => {
    const { user, router } = open('/curator')
    const input = await screen.findByRole('textbox', { name: '질문' })
    await user.type(input, '오늘 머리 쓰기 싫어{Enter}')
    expect(await screen.findByText('머리 비우기 좋은 걸로 골랐어요.')).toBeTruthy()
    expect(curateBodies).toEqual([{ prompt: '오늘 머리 쓰기 싫어', mode: 'wishlist' }])
    const cards = within(screen.getByRole('list', { name: '추천 작품' })).getAllByRole('listitem')
    expect(cards).toHaveLength(2)
    expect(cards[0]?.textContent).toContain('영화 · 1시간 25분')
    expect(cards[0]?.textContent).toContain('잔잔한 요리 영화예요.')
    expect(cards[1]?.textContent).toContain('유튜브 · 24:00')
    expect(screen.queryByRole('button', { name: /찜하기/ })).toBeNull()
    expect(screen.getByText('최근 대화가 이 서버에 남아요.')).toBeTruthy()
    await user.click(within(cards[0]!).getByRole('link'))
    expect(router.state.location.pathname).toBe('/works/w-recipe')
  })

  it('최근 추천은 펼치고 이전 대화는 질문과 날짜로 찾아 연다', async () => {
    messages = [
      { id: 8, createdAt: '2026-12-02T00:00:00.000Z', prompt: '최근 질문', result: wishlistAnswer },
      { id: 7, createdAt: '2026-12-01T00:00:00.000Z', prompt: '어제 물은 질문', result: discoverAnswer },
    ]
    const { user } = open('/curator')
    const recent = await screen.findByRole('region', { name: '최근 추천' })
    expect(within(recent).getByText('머리 비우기 좋은 걸로 골랐어요.')).toBeTruthy()
    const history = screen.getByRole('region', { name: '이전 대화' })
    const question = within(history).getByText(/어제 물은 질문/)
    const older = question.closest('details')!
    expect(older.open).toBe(false)
    expect(older.querySelector('time')?.dateTime).toBe('2026-12-01T00:00:00.000Z')
    await user.click(question)
    expect(older.open).toBe(true)
    expect(within(history).getByRole('list', { name: '추천 작품' })).toBeTruthy()
  })

  it('예시 칩은 바로 묻고, 모드를 바꾸면 새 작품 찾기로 묻는다', async () => {
    answers = [discoverAnswer]
    const { user, router } = open('/curator')
    await user.click(await screen.findByRole('button', { name: '새 작품 찾기' }))
    expect(screen.getByRole('button', { name: '새 작품 찾기', pressed: true })).toBeTruthy()
    expect(screen.getByRole('button', { name: '내 찜 목록에서', pressed: false })).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '새로 볼 만한 작품' }))
    expect(await screen.findByText('새로 볼 만한 작품이에요.')).toBeTruthy()
    expect(curateBodies).toEqual([{ prompt: '새로 볼 만한 작품', mode: 'discover' }])
    const cards = within(screen.getByRole('list', { name: '추천 작품' })).getAllByRole('listitem')
    expect(cards).toHaveLength(2)
    expect(cards[0]?.textContent).toContain('영화 · 2014 · 크리스토퍼 놀란')
    expect(cards[1]?.textContent).toContain('OTT · 2018')
    const poster = cards[0]?.querySelector('img')
    expect(poster?.getAttribute('src')).toBe('/api/catalog/posters/157336.jpg')
    expect(cards[1]?.querySelector('img')).toBeNull()
    fireEvent.error(poster!)
    expect(cards[0]?.querySelector('img')).toBeNull()

    expect(fetches).not.toContain('GET /api/catalog/detail')
    expect(within(cards[0]!).queryByText('상세 보기')).toBeNull()
    await user.click(within(cards[0]!).getByRole('link', { name: '인터스텔라' }))
    expect(await screen.findByRole('heading', { name: '인터스텔라', level: 1 })).toBeTruthy()
    expect(router.state.location.pathname).toBe('/catalog/movie/tmdb/157336')
    expect(screen.getByText('우주를 탐사하는 이야기예요.')).toBeTruthy()
    expect(screen.getByText('출연 매튜 매커너히')).toBeTruthy()
    expect(registered).toEqual([])
  })

  it('새 작품은 한 번에 찜 목록에 저장한다', async () => {
    answers = [discoverAnswer]
    registerFails = 1
    const { user } = open('/curator')
    await user.click(await screen.findByRole('button', { name: '새 작품 찾기' }))
    await user.type(screen.getByRole('textbox', { name: '질문' }), '여운 남는 영화{Enter}')
    const wish = await screen.findByRole('button', { name: '인터스텔라 찜하기' })
    await user.click(wish)
    expect((await screen.findByRole('alert')).textContent).toBe('찜하지 못했어요. 다시 눌러 주세요.')
    await user.click(screen.getByRole('button', { name: '인터스텔라 찜하기' }))
    expect(await screen.findByText('찜했어요')).toBeTruthy()
    expect(registered).toEqual([
      { type: 'movie', source: 'tmdb', sourceId: '157336', status: 'wishlist' },
      { type: 'movie', source: 'tmdb', sourceId: '157336', status: 'wishlist' },
    ])
    expect(screen.getByRole('link', { name: '인터스텔라' }).getAttribute('href')).toBe('/works/w-new')
    expect(screen.getByRole('button', { name: '나의 아저씨 찜하기' })).toBeTruthy()
  })

  it('찜 목록이 비었으면 안내하고 새 작품 찾기로 넘어간다', async () => {
    answers = [result({ state: 'empty', tasteUsed: false })]
    const { user } = open('/curator')
    await user.type(await screen.findByRole('textbox', { name: '질문' }), '뭐 볼까{Enter}')
    expect(await screen.findByText('찜 목록이 비어 있어요. 새 작품을 찾아 찜해 보세요.')).toBeTruthy()
    await user.click(screen.getAllByRole('button', { name: '새 작품 찾기' }).at(-1)!)
    expect(screen.getByRole('button', { name: '새 작품 찾기', pressed: true })).toBeTruthy()
  })

  it('조건을 풀었으면 알려 준다', async () => {
    answers = [result({ ...wishlistAnswer, filter: { ...wishlistAnswer.filter!, relaxed: ['runtime', 'type'] } })]
    const { user } = open('/curator')
    await user.click(await screen.findByRole('button', { name: '가볍게 90분 이내' }))
    expect(await screen.findByText('맞는 찜이 적어서 시간·유형 조건을 풀었어요.')).toBeTruthy()
  })

  it('AI가 꺼져 있거나 설정이 부족하면 묻지 않고 설정으로 안내한다', async () => {
    status = { ...status, enabled: false }
    open('/curator')
    expect(await screen.findByText(/AI가 꺼져 있어요/)).toBeTruthy()
    expect(screen.getByRole('link', { name: '설정 보기' }).getAttribute('href')).toBe('/settings')
    expect(screen.queryByRole('textbox', { name: '질문' })).toBeNull()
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
    answers = [result({ state: 'failed', errorKind: 'timeout', tasteUsed: false }), 'down', wishlistAnswer]
    const { user } = open('/curator')
    await user.type(await screen.findByRole('textbox', { name: '질문' }), '뭐 볼까{Enter}')
    expect((await screen.findByRole('alert')).textContent).toBe('추천을 받지 못했어요. 응답이 늦어요.')
    await user.click(screen.getByRole('button', { name: '다시 시도' }))
    expect((await screen.findByRole('alert')).textContent).toBe('추천을 받지 못했어요. 앱 서버에 연결할 수 없어요.')
    await user.click(screen.getByRole('button', { name: '다시 시도' }))
    expect(await screen.findByText('머리 비우기 좋은 걸로 골랐어요.')).toBeTruthy()
    expect(curateBodies).toHaveLength(3)
    expect(screen.getAllByRole('article')).toHaveLength(1)
  })

  it('작품 확인에 실패하면 다르게 묻기 대신 다시 시도를 안내한다', async () => {
    answers = [result({ mode: 'discover', dropped: 3, catalogFailed: true }), discoverAnswer]
    const { user } = open('/curator')
    await user.click(await screen.findByRole('button', { name: '새 작품 찾기' }))
    await user.type(screen.getByRole('textbox', { name: '질문' }), 'SF 추천{Enter}')
    expect((await screen.findByRole('alert')).textContent).toBe('작품 정보를 확인하지 못했어요. 잠시 뒤에 다시 해 주세요.')
    expect(screen.queryByText(/다르게 물어봐/)).toBeNull()
    await user.click(screen.getByRole('button', { name: '다시 시도' }))
    expect(await screen.findByRole('button', { name: '인터스텔라 찜하기' })).toBeTruthy()
    expect(curateBodies).toEqual([{ prompt: 'SF 추천', mode: 'discover' }, { prompt: 'SF 추천', mode: 'discover' }])
  })

  it('고르는 동안 aria-busy를 걸고 다시 보내지 않는다', async () => {
    let release: () => void = () => {}
    const gate = new Promise<void>((resolve) => { release = resolve })
    vi.stubGlobal('fetch', vi.fn(async (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(String(input), init)
      if (new URL(request.url).pathname === '/api/ai/curate') await gate
      return fakeFetch(request)
    }))
    const { user } = open('/curator')
    await user.type(await screen.findByRole('textbox', { name: '질문' }), '뭐 볼까{Enter}')
    expect((await screen.findByRole('status')).textContent).toBe('고르는 중…')
    expect(screen.getByRole('region', { name: '최근 추천' }).getAttribute('aria-busy')).toBe('true')
    expect(screen.getByRole('button', { name: '가볍게 90분 이내' }).hasAttribute('disabled')).toBe(true)
    release()
    expect(await screen.findByText('머리 비우기 좋은 걸로 골랐어요.')).toBeTruthy()
    expect(screen.getByRole('region', { name: '최근 추천' }).hasAttribute('aria-busy')).toBe(false)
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

  it('좁은 화면에서 줄바꿈하고 넘치지 않게 한다', () => {
    expect(rules).toMatch(/@media \(max-width: 560px\)[\s\S]*\.curator-card \{ grid-template-columns: 56px minmax\(0, 1fr\)/)
    expect(rules).toMatch(/\.curator-card \{[^}]*minmax\(0, 1fr\)/)
    expect(rules).toMatch(/\.curator-form input \{[^}]*min-width: 0/)
  })
})
