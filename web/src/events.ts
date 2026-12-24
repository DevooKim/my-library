import { useQueryClient } from '@tanstack/react-query'
import type { QueryClient } from '@tanstack/react-query'
import { useEffect } from 'react'
import { aiSummaryQuery, homeBannersQuery, platformsQuery, settingsQuery, workQuery, worksQuery } from './api'
import { fetchSession, notifyUnauthorized } from './auth'
import type { WorkEvent } from './api'

const eventsUrl = '/api/events'
const retryDelays = [3000, 6000, 15000, 30000]

interface Source {
  readyState: number
  close(): void
  addEventListener(type: string, handler: (event: Event) => void): void
}
type SourceFactory = (url: string) => Source

function parseWorkEvent(data: unknown): WorkEvent | undefined {
  if (typeof data !== 'string') return
  try {
    const value: unknown = JSON.parse(data)
    if (typeof value !== 'object' || value === null) return
    const { workId, change } = value as Partial<WorkEvent>
    if (typeof workId !== 'string') return
    // Logo and settings updates are about no single work.
    if (change === 'platforms' || change === 'settings') return { workId: '', change }
    if (!workId) return
    if (change !== 'created' && change !== 'deleted' && change !== 'membership' && change !== 'image' && change !== 'metadata' && change !== 'ai') return
    return value as WorkEvent
  } catch {
    return
  }
}

// Optimistic entry edits live in the entry-saves overlay, so refetching never drops them.
export function applyWorkEvent(client: QueryClient, event: WorkEvent) {
  if (event.change === 'settings') {
    // Another device (or tab) changed the account settings.
    void client.invalidateQueries({ queryKey: settingsQuery.queryKey })
    return
  }
  if (event.change === 'platforms') {
    // A catalog run stores several logos in a row; join fetches in flight.
    void client.invalidateQueries({ queryKey: platformsQuery.queryKey }, { cancelRefetch: false })
    void client.invalidateQueries({ queryKey: ['work'] }, { cancelRefetch: false })
    return
  }
  const detailKey = workQuery(event.workId).queryKey
  const summaryKey = aiSummaryQuery(event.workId).queryKey
  if (event.change === 'ai') {
    // Only the summary block changes; the record itself is untouched.
    void client.invalidateQueries({ queryKey: summaryKey })
    return
  }
  if (event.change === 'deleted') {
    void client.cancelQueries({ queryKey: detailKey })
    client.removeQueries({ queryKey: detailKey })
    client.removeQueries({ queryKey: summaryKey })
    client.setQueryData(worksQuery.queryKey, (list) => list?.filter((work) => work.id !== event.workId))
    void client.invalidateQueries({ queryKey: homeBannersQuery.queryKey })
    void client.invalidateQueries({ queryKey: ['catalog-detail'] })
    void client.invalidateQueries({ queryKey: ['stats'] })
    return
  }
  if (event.change === 'membership') {
    void client.invalidateQueries({ queryKey: worksQuery.queryKey })
    void client.invalidateQueries({ queryKey: homeBannersQuery.queryKey })
    void client.invalidateQueries({ queryKey: detailKey })
    void client.invalidateQueries({ queryKey: ['search'] })
    void client.invalidateQueries({ queryKey: ['stats'] })
    void client.invalidateQueries({ queryKey: ['catalog-detail'] })
    return
  }
  if (event.change === 'created') {
    void client.invalidateQueries({ queryKey: ['catalog-detail'] })
    void client.invalidateQueries({ queryKey: ['stats'] })
  }
  if (event.change === 'image' && event.imageStatus !== 'done') return
  if (event.change === 'metadata') {
    // A backfill sends many of these; join a list fetch in flight instead of restarting it.
    void client.invalidateQueries({ queryKey: worksQuery.queryKey }, { cancelRefetch: false })
    void client.invalidateQueries({ queryKey: homeBannersQuery.queryKey }, { cancelRefetch: false })
    void client.invalidateQueries({ queryKey: detailKey })
    return
  }
  void client.invalidateQueries({ queryKey: worksQuery.queryKey })
  void client.invalidateQueries({ queryKey: homeBannersQuery.queryKey })
  if (event.change === 'image') void client.invalidateQueries({ queryKey: detailKey })
}

function refetchAll(client: QueryClient) {
  void client.invalidateQueries({ queryKey: worksQuery.queryKey })
  void client.invalidateQueries({ queryKey: homeBannersQuery.queryKey })
  void client.invalidateQueries({ queryKey: ['work'] })
  void client.invalidateQueries({ queryKey: ['ai-summary'] })
  void client.invalidateQueries({ queryKey: ['catalog-detail'] })
  void client.invalidateQueries({ queryKey: ['search'] })
  void client.invalidateQueries({ queryKey: ['stats'] })
  void client.invalidateQueries({ queryKey: platformsQuery.queryKey })
  void client.invalidateQueries({ queryKey: settingsQuery.queryKey })
}

// The server does not replay events, so every reconnect refetches what may have been missed.
export function subscribeWorkEvents(client: QueryClient, create: SourceFactory = (url) => new EventSource(url)) {
  let source: Source | undefined
  let timer: number | undefined
  let stopped = false
  let missed = false
  let failures = 0

  const connect = () => {
    const current = create(eventsUrl)
    source = current
    current.addEventListener('open', () => {
      failures = 0
      if (missed) refetchAll(client)
      missed = false
    })
    current.addEventListener('work', (event) => {
      const parsed = parseWorkEvent((event as MessageEvent).data)
      if (parsed) applyWorkEvent(client, parsed)
    })
    current.addEventListener('error', () => {
      missed = true
      if (stopped || current.readyState !== 2) return // CLOSED; otherwise the browser reconnects itself.
      current.close()
      // EventSource hides the status code; a closed stream may mean the session ended.
      void fetchSession().then((session) => { if (!session.authenticated && !stopped) notifyUnauthorized() }, () => undefined)
      timer = window.setTimeout(connect, retryDelays[Math.min(failures++, retryDelays.length - 1)])
    })
  }
  // A page kept for the back button would keep its connection too, and over HTTP/1.1 six of those block
  // the whole site. Let go when the page is left, and connect again if the browser brings it back.
  const leave = () => {
    missed = true
    window.clearTimeout(timer)
    source?.close()
  }
  const comeBack = (event: PageTransitionEvent) => { if (event.persisted) connect() }
  window.addEventListener('pagehide', leave)
  window.addEventListener('pageshow', comeBack)
  connect()
  return () => {
    stopped = true
    window.removeEventListener('pagehide', leave)
    window.removeEventListener('pageshow', comeBack)
    window.clearTimeout(timer)
    source?.close()
  }
}

export function useWorkEvents() {
  const client = useQueryClient()
  useEffect(() => {
    if (typeof EventSource === 'undefined') return
    return subscribeWorkEvents(client)
  }, [client])
}
