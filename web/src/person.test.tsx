import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { act, cleanup, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { makeRouter } from './app'
import { libraryPageSize } from './library'
import type { PersonItem, PersonWork, Work } from './api'

const base: Work = {
  id: '', type: 'movie', title: '', creators: [], color: '', status: 'done', rating: null, review: null,
  platform: null, startedAt: null, finishedAt: null, updatedAt: '2026-12-01T00:00:00Z',
}
const parasite: Work = { ...base, id: 'parasite', source: 'tmdb', sourceId: '496243', title: '기생충', creators: ['봉준호'], cast: ['송강호', '이선균'], rating: 10 }
const snowpiercer: Work = { ...base, id: 'snowpiercer', source: 'tmdb', sourceId: '110415', title: '설국열차', creators: ['봉준호'], cast: ['송강호'], rating: 8 }
const essay: Work = { ...base, id: 'essay', type: 'book', title: '봉준호의 책', creators: ['봉준호'] }
const video: Work = { ...base, id: 'video', type: 'youtube', source: 'youtube', sourceId: 'BMMT97_eSI8', title: '첫 영상', creators: ['채널'], durationSec: 1065, status: 'wishlist' }
const video2: Work = { ...video, id: 'video-2', sourceId: 'BMMT97_eSI9', title: '둘째 영상' }

const host: PersonWork = { type: 'movie', source: 'tmdb', sourceId: '1255', title: '괴물', creators: [], releaseDate: '2006-07-27', role: 'director', more: false }
const owned: PersonWork = { ...host, sourceId: '496243', title: '기생충', workId: 'parasite' }
const bong: PersonItem = { type: 'screen', id: '21684', name: '봉준호', role: 'director', knownFor: ['기생충', '설국열차'] }

let works: Work[]
let people: URLSearchParams[]
let personHandler: () => Response

function mockServer(input: Parameters<typeof fetch>[0]) {
  const request = input as Request
  const url = new URL(input instanceof Request ? input.url : String(input), 'http://localhost')
  if (url.pathname === '/api/auth/session') return Response.json({ authenticated: true })
  if (url.pathname === '/api/works' && request.method === 'GET') return Response.json(works)
  if (url.pathname === '/api/catalog/person') {
    people.push(url.searchParams)
    return personHandler()
  }
  if (url.pathname === '/api/catalog/detail') return Response.json({ ...host, cast: [], genres: [] })
  if (url.pathname === '/api/search') return Response.json({ items: [], people: [bong], failures: [], mode: 'text' })
  if (url.pathname.endsWith('/rounds')) return Response.json({ rounds: [] })
  const work = works.find((item) => url.pathname === `/api/works/${item.id}`)
  return work ? Response.json(work) : Response.json({ status: 404 }, { status: 404 })
}

beforeEach(() => {
  works = [parasite, snowpiercer, essay, video, video2]
  people = []
  personHandler = () => Response.json({ name: '봉준호', role: 'director', items: [host, owned], more: true })
  vi.stubGlobal('fetch', async (input: Parameters<typeof fetch>[0]) => mockServer(input))
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  vi.stubGlobal('scrollTo', vi.fn())
  Element.prototype.scrollIntoView = vi.fn()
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

const view = (name: string) => screen.findByRole('dialog', { name })
const titles = (element: HTMLElement) => within(element).getAllByRole('link').map((link) => link.querySelector('.person-title')?.textContent)

describe('인물 보기', () => {
  it('상세에서 이름을 누르면 내 작품과 다른 작품을 보여 주고, 작품에서 뒤로 오면 다시 열려 있다', async () => {
    const { router, user } = open('/works/parasite')
    await user.click(await screen.findByRole('button', { name: '봉준호' }))

    const dialog = await view('봉준호')
    const others = await within(dialog).findByRole('region', { name: '다른 작품' })
    // The work's own credits tell two people of one name apart.
    expect(Object.fromEntries(people[0]!)).toEqual({ type: 'screen', name: '봉준호', work: 'movie:496243' })
    expect(within(dialog).getByText('감독')).toBeTruthy()
    // A book of that name belongs to an author, who may be someone else.
    expect(titles(within(dialog).getByRole('region', { name: '내 보관함' })).sort()).toEqual(['기생충', '설국열차'])
    expect(titles(others)).toEqual(['괴물'])
    expect(within(others).getByText('2006 · 감독')).toBeTruthy()
    expect(within(dialog).getByText('많이 알려진 작품만 보여 줘요.')).toBeTruthy()

    await user.click(within(others).getByRole('link', { name: /괴물/ }))
    await screen.findByRole('heading', { name: '괴물', level: 1 })
    expect(router.state.location.pathname).toBe('/catalog/movie/tmdb/1255')
    expect(screen.queryByRole('dialog', { name: '봉준호' })).toBeNull()

    act(() => router.history.back())
    await user.click(within(await view('봉준호')).getByRole('button', { name: '닫기' }))
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '봉준호' })).toBeNull())
    expect(router.state.location.pathname).toBe('/works/parasite')
  })

  it('다른 작품을 못 받아도 내 보관함은 보여 주고 다시 시도할 수 있다', async () => {
    const answer = personHandler
    personHandler = () => Response.json({ status: 502 }, { status: 502 })
    const { user } = open('/works/parasite')
    await user.click(await screen.findByRole('button', { name: '송강호' }))
    const dialog = await view('송강호')
    expect(titles(await within(dialog).findByRole('region', { name: '내 보관함' }))).toHaveLength(2)
    const alert = await within(dialog).findByRole('alert')
    personHandler = answer
    await user.click(within(alert).getByRole('button', { name: '다시 시도' }))
    expect(titles(await within(dialog).findByRole('region', { name: '다른 작품' }))).toEqual(['괴물'])
    expect(within(dialog).queryByRole('alert')).toBeNull()
  })

  it('유튜브 채널은 보관함에 있는 영상만 보여 준다', async () => {
    const { user } = open('/works/video')
    const channel = await screen.findByRole('button', { name: '채널' })
    expect(channel.closest('p')?.textContent).toBe('채널 · 17:45')
    await user.click(channel)
    expect(titles(await within(await view('채널')).findByRole('region', { name: '내 보관함' }))).toEqual(['첫 영상', '둘째 영상'])
    expect(people).toHaveLength(0)
  })

  it('⌘K의 인물을 고르면 작품이 열리고, 보관함은 펼친 만큼 그대로 돌아온다', async () => {
    works = Array.from({ length: libraryPageSize + 1 }, (_, index) => ({ ...parasite, id: `w-${index}`, title: `작품 ${index}` }))
    const { router, user } = open('/library?type=movie')
    await user.click(await screen.findByRole('button', { name: '더 보기' }))
    const cards = () => document.querySelectorAll('.work-grid > *').length
    expect(cards()).toBe(libraryPageSize + 1)

    await user.keyboard('{Meta>}k{/Meta}')
    await user.type(await screen.findByPlaceholderText(/유튜브 링크/), '봉준호')
    await user.click(await screen.findByText('감독 · 기생충, 설국열차', {}, { timeout: 3000 }))
    const dialog = await view('봉준호')
    expect(Object.fromEntries(people[0]!)).toEqual({ type: 'screen', name: '봉준호', id: '21684' })
    await user.click(await within(dialog).findByRole('link', { name: /괴물/ }))
    await screen.findByRole('heading', { name: '괴물', level: 1 })

    act(() => router.history.back())
    await user.click(within(await view('봉준호')).getByRole('button', { name: '닫기' }))
    await waitFor(() => expect(screen.queryByRole('dialog', { name: '봉준호' })).toBeNull())
    expect(cards()).toBe(libraryPageSize + 1)
  })
})
