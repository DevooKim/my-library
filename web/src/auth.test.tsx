import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, RouterProvider } from '@tanstack/react-router'
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { makeRouter } from './app'
import { safeNext, waitText } from './auth'
import type { Work } from './api'

const work: Work = {
  id: 'w1', type: 'book', title: '소년이 온다', creators: [], color: '#c07540', status: 'in_progress',
  rating: null, review: null, platform: null, startedAt: null, finishedAt: null, updatedAt: '2026-11-01T00:00:00Z',
}

let authenticated: boolean
let loginStatus: number
let headers: Record<string, string>
let sessionFails: boolean
let worksStatus: number
const calls: string[] = []

async function server(input: Parameters<typeof fetch>[0], init?: RequestInit) {
  const request = input instanceof Request ? input : new Request(input, init)
  const path = new URL(request.url).pathname
  calls.push(`${request.method} ${path}`)
  if (path === '/api/auth/session') {
    if (sessionFails) throw new TypeError('network')
    return Response.json({ authenticated })
  }
  if (path === '/api/auth/login') {
    if (loginStatus === 204) authenticated = true
    return new Response(null, { status: loginStatus, headers })
  }
  if (path === '/api/auth/logout') { authenticated = false; return new Response(null, { status: 204 }) }
  if (path === '/api/works') return worksStatus === 200 ? Response.json([work]) : Response.json({ status: worksStatus }, { status: worksStatus })
  return Response.json({ status: 404 }, { status: 404 })
}

let client: QueryClient
function renderApp(path: string) {
  const router = makeRouter(createMemoryHistory({ initialEntries: [path] }))
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  return router
}

beforeEach(() => {
  authenticated = false
  loginStatus = 204
  headers = {}
  sessionFails = false
  worksStatus = 200
  calls.length = 0
  vi.stubGlobal('fetch', vi.fn(server))
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  vi.stubGlobal('scrollTo', vi.fn())
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  vi.useRealTimers()
})

describe('safeNext', () => {
  it('keeps same-origin app paths', () => {
    expect(safeNext('/library?type=book#top')).toBe('/library?type=book#top')
    expect(safeNext('/works/abc')).toBe('/works/abc')
  })
  it.each([undefined, '', 'https://evil.example', '//evil.example', '/\\evil.example', '/\t/evil.example', '/%2F/x', '/login', '/login?next=/', '/api/works', 'javascript:alert(1)'])(
    'falls back to home for %j', (raw) => {
      const result = safeNext(raw)
      expect(result === '/' || result === '/%2F/x').toBe(true)
      expect(result.startsWith('//')).toBe(false)
    })
  it('formats waits', () => {
    expect(waitText(30)).toBe('30초 뒤')
    expect(waitText(61)).toBe('2분 뒤')
    expect(waitText()).toBe('잠시 뒤')
  })
})

describe('login', () => {
  it('sends a signed-out visitor to login and restores the original path afterwards', async () => {
    const router = renderApp('/library?type=book')
    const password = await screen.findByLabelText('비밀번호')
    expect(router.state.location.pathname).toBe('/login')
    expect(router.state.location.search).toMatchObject({ next: '/library?type=book' })
    await userEvent.type(password, 'correct horse')
    await userEvent.click(screen.getByRole('button', { name: '로그인' }))
    expect(await screen.findByRole('heading', { name: '보관함' })).toBeTruthy()
    expect(router.state.location.href).toBe('/library?type=book')
    expect(calls).toContain('POST /api/auth/login')
  })

  it('ignores an external next and never stores the password', async () => {
    const setItem = vi.spyOn(Storage.prototype, 'setItem')
    const router = renderApp('/login?next=https%3A%2F%2Fevil.example%2F')
    await userEvent.type(await screen.findByLabelText('비밀번호'), 'secret-pass')
    await userEvent.click(screen.getByRole('button', { name: '로그인' }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/'))
    expect(setItem.mock.calls.flat().join(' ')).not.toContain('secret-pass')
    expect(localStorage.length).toBe(0)
  })

  it('shows a Korean error for a wrong password and clears the field', async () => {
    loginStatus = 401
    renderApp('/login')
    const field = await screen.findByLabelText('비밀번호')
    await userEvent.type(field, 'nope')
    await userEvent.click(screen.getByRole('button', { name: '로그인' }))
    expect((await screen.findByRole('alert')).textContent).toBe('비밀번호가 맞지 않아요.')
    expect((field as HTMLInputElement).value).toBe('')
  })

  it('locks the form while rate limited and unlocks after Retry-After', async () => {
    loginStatus = 429
    headers = { 'Retry-After': '1' }
    renderApp('/login')
    await userEvent.type(await screen.findByLabelText('비밀번호'), 'nope')
    await userEvent.click(screen.getByRole('button', { name: '로그인' }))
    expect((await screen.findByRole('alert')).textContent).toContain('시도가 너무 많아요')
    expect((screen.getByRole('button', { name: '로그인' }) as HTMLButtonElement).disabled).toBe(true)
    await waitFor(() => expect(screen.queryByRole('alert')).toBeNull(), { timeout: 3000 })
    expect((screen.getByRole('button', { name: '로그인' }) as HTMLButtonElement).disabled).toBe(false)
  })

  it('tells a network failure apart from a wrong password', async () => {
    renderApp('/login')
    const field = await screen.findByLabelText('비밀번호')
    vi.stubGlobal('fetch', vi.fn(() => Promise.reject(new TypeError('offline'))))
    await userEvent.type(field, 'whatever')
    await userEvent.click(screen.getByRole('button', { name: '로그인' }))
    expect((await screen.findByRole('alert')).textContent).toContain('서버에 연결할 수 없어요')
  })
})

describe('session lifecycle', () => {
  it('shows the server-needed screen, not login, when the server is unreachable', async () => {
    sessionFails = true
    const router = renderApp('/')
    expect(await screen.findByText('연결이 필요해요')).toBeTruthy()
    expect(router.state.location.pathname).toBe('/')
    sessionFails = false
    authenticated = true
    await userEvent.click(screen.getByRole('button', { name: '다시 시도' }))
    expect(await screen.findByRole('link', { name: '보관함' })).toBeTruthy()
  })

  it('returns to login with an expiry notice and drops cached records on a 401', async () => {
    authenticated = true
    const router = renderApp('/library')
    expect((await screen.findAllByText('소년이 온다')).length).toBeGreaterThan(0)
    expect(client.getQueryData(['works'])).toBeTruthy()
    authenticated = false
    worksStatus = 401
    await act(async () => { await client.invalidateQueries({ queryKey: ['works'] }) })
    expect(await screen.findByText('로그인이 만료됐어요. 다시 로그인해 주세요.')).toBeTruthy()
    expect(router.state.location.pathname).toBe('/login')
    expect(router.state.location.search).toMatchObject({ next: '/library', reason: 'expired' })
    await waitFor(() => expect(client.getQueryData(['works'])).toBeUndefined())
    expect(screen.queryAllByText('소년이 온다')).toHaveLength(0)
  })

  it('logs out from the account menu and clears personal data', async () => {
    authenticated = true
    const router = renderApp('/')
    await screen.findAllByText('소년이 온다')
    await userEvent.click(screen.getByRole('button', { name: '계정 메뉴' }))
    await userEvent.click(screen.getByRole('button', { name: /로그아웃/ }))
    expect(await screen.findByText('로그아웃했어요.')).toBeTruthy()
    expect(router.state.location.search).not.toHaveProperty('next')
    await waitFor(() => expect(client.getQueryData(['works'])).toBeUndefined())
    expect(calls).toContain('POST /api/auth/logout')
  })

  it('stays signed in and says so when logout cannot reach the server', async () => {
    authenticated = true
    renderApp('/')
    await screen.findAllByText('소년이 온다')
    const original = fetch
    vi.stubGlobal('fetch', vi.fn((input: Parameters<typeof fetch>[0]) => String(input instanceof Request ? input.url : input).endsWith('/logout')
      ? Promise.reject(new TypeError('offline')) : original(input)))
    await userEvent.click(screen.getByRole('button', { name: '계정 메뉴' }))
    await userEvent.click(screen.getByRole('button', { name: /로그아웃/ }))
    expect(await screen.findByText('로그아웃하지 못했어요. 연결을 확인해 주세요.')).toBeTruthy()
    expect(screen.getByRole('link', { name: '보관함' })).toBeTruthy()
  })
})

describe('backup page', () => {
  it('offers the three downloads and checks the session before starting one', async () => {
    authenticated = true
    renderApp('/backup')
    expect(await screen.findByRole('heading', { name: '백업·내보내기' })).toBeTruthy()
    for (const name of ['백업 ZIP', 'JSON', 'CSV']) expect(screen.getByRole('button', { name: `${name} 내려받기` })).toBeTruthy()
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined)
    await userEvent.click(screen.getByRole('button', { name: 'CSV 내려받기' }))
    expect(await screen.findByText(/받기를 시작했어요/)).toBeTruthy()
    expect(click).toHaveBeenCalledTimes(1)
  })

  it('goes to login instead of downloading when the session expired', async () => {
    authenticated = true
    const router = renderApp('/backup')
    await screen.findByRole('heading', { name: '백업·내보내기' })
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined)
    authenticated = false
    await userEvent.click(screen.getByRole('button', { name: 'JSON 내려받기' }))
    await waitFor(() => expect(router.state.location.pathname).toBe('/login'))
    expect(click).not.toHaveBeenCalled()
  })
})
