import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { QueryClient } from '@tanstack/react-query'
import { useEffect, useState } from 'react'
import { onUnauthorized, sessionQuery } from './auth'
import type { Session } from './auth'
import { dropEntrySaves } from './entry-saves'

const legacyApiCache = 'library-api'
const privateCaches = ['library-images', 'library-catalog-posters']

// Steps 1-5 cached API replies in the shared service-worker cache. Remove it for good.
export async function dropApiCache() {
  try {
    if (typeof caches !== 'undefined') await caches.delete(legacyApiCache)
  } catch { /* cache storage may be blocked */ }
}

// Signed-out browsers must not keep cached personal artwork.
export async function dropPrivateCaches() {
  try {
    if (typeof caches === 'undefined') return
    await Promise.all([legacyApiCache, ...privateCaches].map((name) => caches.delete(name)))
  } catch { /* cache storage may be blocked */ }
}

const notSession = (query: { queryKey: readonly unknown[] }) => query.queryKey[0] !== sessionQuery.queryKey[0]

// Everything personal goes: cached records, search results, unsent edits, and artwork caches. Event
// streams and the quick-add sheet live in components that only mount while signed in, so they close on their own.
export function resetPrivateState(client: QueryClient) {
  dropEntrySaves(client)
  void client.cancelQueries({ predicate: notSession })
  client.removeQueries({ predicate: notSession })
  void dropPrivateCaches()
}

// Only flips the session. The signed-in screens unmount first, then Root clears the data; clearing
// earlier would let a still-mounted query refetch itself back into the cache.
export function endSession(client: QueryClient, ended: NonNullable<Session['ended']>) {
  client.setQueryData<Session>(sessionQuery.queryKey, { authenticated: false, ended })
}

export function useResetWhenSignedOut(signedOut: boolean) {
  const client = useQueryClient()
  useEffect(() => { if (signedOut) resetPrivateState(client) }, [signedOut, client])
}

export function useSession() {
  const query = useQuery(sessionQuery)
  const state = query.data ? (query.data.authenticated ? 'authed' : 'anon') : query.isError ? 'offline' : 'loading'
  return { state, session: query.data, refetch: query.refetch } as const
}

// Any 401 from the API means the cookie is gone or expired.
export function useExpiryWatch() {
  const client = useQueryClient()
  useEffect(() => onUnauthorized(() => {
    if (client.getQueryData(sessionQuery.queryKey)?.authenticated === false) return
    endSession(client, 'expired')
  }), [client])
}

export function useOnline() {
  const [online, setOnline] = useState(() => typeof navigator === 'undefined' || navigator.onLine)
  useEffect(() => {
    const update = () => setOnline(navigator.onLine)
    window.addEventListener('online', update)
    window.addEventListener('offline', update)
    return () => {
      window.removeEventListener('online', update)
      window.removeEventListener('offline', update)
    }
  }, [])
  return online
}
