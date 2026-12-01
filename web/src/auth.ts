import { queryOptions } from '@tanstack/react-query'

// Why a signed-out session ended; it decides the message the login page shows.
export interface Session { authenticated: boolean; expiresAt?: string; ended?: 'expired' | 'logout' }

// The server could not be asked (offline, down, bad reply). This is not the same as "signed out".
export class SessionUnavailable extends Error {}

const sessionUrl = () => new URL('/api/auth/session', window.location.origin).toString()
const post = (path: string, body?: unknown) => fetch(new URL(path, window.location.origin).toString(), {
  method: 'POST',
  credentials: 'same-origin',
  cache: 'no-store',
  headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
  body: body === undefined ? undefined : JSON.stringify(body),
})

export async function fetchSession(signal?: AbortSignal): Promise<Session> {
  let response: Response
  try {
    response = await fetch(sessionUrl(), { credentials: 'same-origin', cache: 'no-store', signal })
  } catch (error) {
    if (signal?.aborted) throw error
    throw new SessionUnavailable('offline')
  }
  if (!response.ok) throw new SessionUnavailable(`HTTP ${response.status}`)
  try {
    const value: unknown = await response.json()
    if (typeof value === 'object' && value !== null && typeof (value as Session).authenticated === 'boolean') {
      const { authenticated, expiresAt } = value as Session
      return { authenticated, expiresAt: typeof expiresAt === 'string' ? expiresAt : undefined }
    }
  } catch { /* fall through */ }
  throw new SessionUnavailable('bad reply')
}

export const sessionQuery = queryOptions({
  queryKey: ['session'],
  retry: false,
  staleTime: 60_000,
  queryFn: ({ signal }) => fetchSession(signal),
})

export type LoginResult =
  | { ok: true }
  | { ok: false; kind: 'wrong' | 'server' | 'offline' }
  | { ok: false; kind: 'limited'; retryAfter?: number }

// The password only lives in the form field and this request body; it is never stored.
export async function login(password: string): Promise<LoginResult> {
  let response: Response
  try {
    response = await post('/api/auth/login', { password })
  } catch {
    return { ok: false, kind: 'offline' }
  }
  if (response.status === 204 || response.status === 200) return { ok: true }
  if (response.status === 401) return { ok: false, kind: 'wrong' }
  if (response.status === 429) {
    const seconds = Number.parseInt(response.headers.get('Retry-After') ?? '', 10)
    return { ok: false, kind: 'limited', retryAfter: Number.isFinite(seconds) && seconds > 0 ? Math.min(seconds, 3600) : undefined }
  }
  return { ok: false, kind: 'server' }
}

// 401 means the session is already gone, which is what logging out wants anyway.
export async function logout(): Promise<boolean> {
  try {
    const response = await post('/api/auth/logout')
    return response.ok || response.status === 401
  } catch {
    return false
  }
}

const listeners = new Set<() => void>()
export function onUnauthorized(listener: () => void) {
  listeners.add(listener)
  return () => { listeners.delete(listener) }
}
export function notifyUnauthorized() {
  for (const listener of listeners) listener()
}

// Only same-origin app paths may be restored after login; anything else falls back to home.
export function safeNext(raw: unknown): string {
  if (typeof raw !== 'string' || !raw.startsWith('/') || raw.includes('\\')) return '/'
  const base = 'http://app.invalid'
  try {
    const url = new URL(raw, base)
    if (url.origin !== base) return '/'
    if (url.pathname === '/login' || url.pathname.startsWith('/login/') || url.pathname.startsWith('/api/')) return '/'
    return url.pathname + url.search + url.hash
  } catch {
    return '/'
  }
}

export function waitText(seconds?: number) {
  if (!seconds) return '잠시 뒤'
  return seconds < 60 ? `${seconds}초 뒤` : `${Math.ceil(seconds / 60)}분 뒤`
}
