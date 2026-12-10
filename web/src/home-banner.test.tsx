import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { makeRouter } from './app'
import type { HomeBanner, HomeBannerSet, Work } from './api'

const base: Work = {
  id: 'dune-2', type: 'movie', title: '듄: 파트 2', creators: ['드니 빌뇌브'], releaseDate: '2024-02-28', color: '#c07540', status: 'done',
  rating: 9, review: null, platform: null, startedAt: null, finishedAt: null, updatedAt: '2026-11-04T00:00:00Z',
}
const watching: Work = { ...base, id: 'human-acts', type: 'book', title: '소년이 온다', creators: ['한강'], status: 'in_progress', rating: null, updatedAt: '2026-11-01T00:00:00Z' }
const wished: Work = { ...base, id: 'the-bear', type: 'tv', title: '더 베어 시즌 3', status: 'wishlist', rating: null, updatedAt: '2026-10-01T00:00:00Z' }

const slide = (partial: Partial<HomeBanner> & Pick<HomeBanner, 'id' | 'kind' | 'eyebrow' | 'title'>): HomeBanner => ({
  source: 'rule', color: '#24242d', target: { kind: 'work', workId: base.id }, ...partial,
})
const served: HomeBannerSet = {
  slot: '2026-12-07T12', aiSourced: true,
  items: [
    slide({ id: 'ai_pick:the-bear', kind: 'ai_pick', source: 'ai', eyebrow: '주말 밤 찜 추천', title: '더 베어 시즌 3', note: '조용한 밤에 어울리는 시리즈예요', target: { kind: 'work', workId: 'the-bear' } }),
    slide({ id: 'recent:dune-2', kind: 'recent', eyebrow: '최근 기록', title: '듄: 파트 2', meta: '2024 · 드니 빌뇌브', rating: 9 }),
    slide({ id: 'in_progress:human-acts', kind: 'in_progress', eyebrow: '지금 읽는 중', title: '소년이 온다', target: { kind: 'work', workId: 'human-acts' } }),
    slide({ id: 'favorite:dune-2', kind: 'favorite', eyebrow: '다시 꺼내 보는 인생작', title: '듄: 파트 2', note: '사운드가 압도적인 작품', target: { kind: 'work', workId: 'dune-2' } }),
  ],
}

let library: Work[]
let banners: () => Response

beforeEach(() => {
  library = [base, watching, wished]
  banners = () => Response.json(served)
  vi.stubGlobal('fetch', async (input: Parameters<typeof fetch>[0]) => {
    const request = input instanceof Request ? input : new Request(String(input))
    const path = new URL(request.url).pathname
    if (path === '/api/auth/session') return Response.json({ authenticated: true })
    if (path === '/api/works') return Response.json(library)
    if (path === '/api/home/banners') return banners()
    if (path === '/api/settings') return Response.json({ libraryLayout: 'a', alwaysTitles: false })
    return Response.json({ status: 404 }, { status: 404 })
  })
  vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} })
  vi.stubGlobal('scrollTo', vi.fn())
})
afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function openHome() {
  const router = makeRouter(createMemoryHistory({ initialEntries: ['/'] }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  return { router, user: userEvent.setup() }
}

const activeSlide = () => document.querySelector<HTMLElement>('.hero-slide[data-active="true"]')
const eyebrow = () => activeSlide()?.querySelector('.eyebrow')?.textContent

describe('홈 배너', () => {
  it('서버가 준 배너를 보여 주고 대상 링크로 이어 준다', async () => {
    const { router, user } = openHome()
    expect(await screen.findByRole('heading', { name: '더 베어 시즌 3' })).toBeTruthy()
    expect(eyebrow()).toBe('주말 밤 찜 추천')
    expect(activeSlide()?.querySelector('.eyebrow svg')).toBeTruthy()
    expect(screen.getByText('조용한 밤에 어울리는 시리즈예요')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: '2번 배너: 최근 기록' }))
    expect(eyebrow()).toBe('최근 기록')
    expect(activeSlide()?.querySelector('.eyebrow svg')).toBeNull()
    expect(activeSlide()?.textContent).toContain('2024 · 드니 빌뇌브')
    expect(activeSlide()?.querySelector('.rating-mark')?.getAttribute('aria-label')).toBe('별점 4.5점')
    await user.click(screen.getByRole('button', { name: '4번 배너: 다시 꺼내 보는 인생작' }))
    const slide4 = activeSlide()
    if (!slide4) throw new Error('active slide missing')
    await user.click(within(slide4).getByRole('link', { name: '듄: 파트 2' }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/works/dune-2'))
  })

  it('이전·다음 버튼과 점으로 넘기고 끝에서 처음으로 돌아간다', async () => {
    const { user } = openHome()
    await screen.findByRole('heading', { name: '더 베어 시즌 3' })
    await user.click(screen.getByRole('button', { name: '이전 배너' }))
    expect(eyebrow()).toBe('다시 꺼내 보는 인생작')
    await user.click(screen.getByRole('button', { name: '다음 배너' }))
    expect(eyebrow()).toBe('주말 밤 찜 추천')
    await user.click(screen.getByRole('button', { name: '다음 배너' }))
    expect(eyebrow()).toBe('최근 기록')
    expect(screen.getByRole('button', { name: '2번 배너: 최근 기록' }).getAttribute('aria-current')).toBe('true')
  })

  it('가로 스크롤 스와이프와 마우스 드래그로 슬라이드를 넘긴다', async () => {
    openHome()
    await screen.findByRole('heading', { name: '더 베어 시즌 3' })
    const track = document.querySelector<HTMLDivElement>('.hero-track')
    if (!track) throw new Error('hero track missing')
    Object.defineProperty(track, 'clientWidth', { value: 400, configurable: true })

    // Native scroll-snap swipe (touch / trackpad)
    track.scrollLeft = 800
    fireEvent.scroll(track)
    expect(eyebrow()).toBe('지금 읽는 중')
    expect(screen.getByRole('button', { name: '3번 배너: 지금 읽는 중' }).getAttribute('aria-current')).toBe('true')

    // Mouse drag swipe right -> previous slide
    fireEvent.pointerDown(track, { pointerType: 'mouse', button: 0, pointerId: 1, clientX: 100 })
    fireEvent.pointerMove(track, { pointerType: 'mouse', pointerId: 1, clientX: 220 })
    fireEvent.pointerUp(track, { pointerType: 'mouse', pointerId: 1, clientX: 220 })
    expect(eyebrow()).toBe('최근 기록')
  })

  describe('자동 넘김', () => {
    beforeEach(() => {
      vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ['setInterval', 'clearInterval'] })
      vi.stubGlobal('matchMedia', (query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {} }))
    })

    it('일정 시간마다 다음 배너로 넘기고, 마우스를 올리면 멈춘다', async () => {
      openHome()
      await screen.findByRole('heading', { name: '더 베어 시즌 3' })
      act(() => { vi.advanceTimersByTime(8000) })
      await waitFor(() => expect(eyebrow()).toBe('최근 기록'))
      const hero = document.querySelector('.hero')
      if (!hero) throw new Error('hero missing')
      fireEvent.mouseEnter(hero)
      act(() => { vi.advanceTimersByTime(30000) })
      expect(eyebrow()).toBe('최근 기록')
      fireEvent.mouseLeave(hero)
      act(() => { vi.advanceTimersByTime(8000) })
      await waitFor(() => expect(eyebrow()).toBe('지금 읽는 중'))
    })

    it('움직임 줄이기를 켜 두면 저절로 넘기지 않는다', async () => {
      vi.stubGlobal('matchMedia', (query: string) => ({ matches: query.includes('reduce'), media: query, addEventListener() {}, removeEventListener() {} }))
      openHome()
      await screen.findByRole('heading', { name: '더 베어 시즌 3' })
      act(() => { vi.advanceTimersByTime(60000) })
      expect(eyebrow()).toBe('주말 밤 찜 추천')
    })
  })

  it('배너를 받지 못하면 보관함의 최근 기록으로 시작한다', async () => {
    banners = () => Response.json({ status: 500 }, { status: 500 })
    openHome()
    expect(await screen.findByRole('heading', { name: '듄: 파트 2' })).toBeTruthy()
    expect(eyebrow()).toBe('최근 기록')
    expect(screen.getByRole('button', { name: '2번 배너: 지금 읽는 중' })).toBeTruthy()
  })

  it('작품이 하나뿐이면 넘김 버튼을 두지 않는다', async () => {
    library = [base]
    banners = () => Response.json({ status: 404 }, { status: 404 })
    openHome()
    expect(await screen.findByRole('heading', { name: '듄: 파트 2' })).toBeTruthy()
    expect(document.querySelector('.hero-nav')).toBeNull()
    expect(screen.queryByRole('button', { name: '다음 배너' })).toBeNull()
  })
})
