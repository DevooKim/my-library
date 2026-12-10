import { queryOptions, skipToken, useQuery, useQueryClient } from '@tanstack/react-query'
import type { QueryClient } from '@tanstack/react-query'
import { patchWork, roundsQuery, workQuery, worksQuery } from './api'
import type { EntryPatch, Work } from './api'

type Draft = { review: string | null; timer: number }
type EntrySave = { title: string; queue: EntryPatch[]; failed: boolean; draft?: Draft }
const emptySaves = new Map<string, EntrySave>()
const savesQuery = queryOptions<typeof emptySaves>({
  queryKey: ['entry-saves'],
  queryFn: skipToken,
  gcTime: Infinity,
})

export function useEntrySaves() {
  return useQuery(savesQuery).data ?? emptySaves
}

export function withEntryEdits(work: Work, save?: EntrySave) {
  if (!save) return work
  const patches = save.failed ? save.queue.slice(1) : save.queue
  const failedReview = save.failed ? save.queue[0]?.review : undefined
  const optimistic = patches.reduce<Work>((current, { status, ...patch }) => ({
    ...current, ...patch, ...(status === null ? { removed: true } : status ? { removed: false, status } : {}),
  }), failedReview === undefined ? work : { ...work, review: failedReview })
  return save.draft ? { ...optimistic, review: save.draft.review } : optimistic
}

function getSave(client: QueryClient, id: string) {
  return client.getQueryData(savesQuery.queryKey)?.get(id)
}

function setSave(client: QueryClient, id: string, save: EntrySave) {
  client.setQueryData(savesQuery.queryKey, (previous) => {
    const next = new Map(previous)
    if (save.queue.length || save.draft) next.set(id, save)
    else next.delete(id)
    return next
  })
}

// One writer per work; keep its queue in the client so leaving the route never drops an edit.
async function sendHead(client: QueryClient, id: string) {
  const save = getSave(client, id)
  const patch = save?.queue[0]
  if (!patch || save.failed) return
  let work: Work
  try {
    work = await patchWork(id, patch)
  } catch {
    const current = getSave(client, id)
    if (current) setSave(client, id, { ...current, failed: true })
    return
  }
  if (!getSave(client, id)) return // Signed out meanwhile: the reply must not refill a cleared cache.
  const detailKey = workQuery(id).queryKey
  const listKey = worksQuery.queryKey
  // Older GETs must not overwrite the PATCH response, including server-filled dates.
  await Promise.all([client.cancelQueries({ queryKey: detailKey }), client.cancelQueries({ queryKey: listKey })])
  const changedMembership = !!client.getQueryData(detailKey)?.removed !== !!work.removed
  client.setQueryData(detailKey, work)
  client.setQueryData(listKey, (list) => {
    if (work.removed) return list?.filter((item) => item.id !== id)
    return list?.some((item) => item.id === id)
      ? list.map((item) => item.id === id ? work : item)
      : list && [work, ...list]
  })
  if (!client.getQueryData(listKey)) void client.invalidateQueries({ queryKey: listKey })
  if (changedMembership) {
    void client.invalidateQueries({ queryKey: ['search'] })
  }
  if (changedMembership || patch.status !== undefined || patch.rating !== undefined || patch.platform !== undefined || patch.finishedAt !== undefined) {
    void client.invalidateQueries({ queryKey: ['stats'] })
  }
  // Round 1 follows the entry on the server.
  void client.invalidateQueries({ queryKey: roundsQuery(id).queryKey })
  advance(client, id)
}

function advance(client: QueryClient, id: string) {
  const save = getSave(client, id)
  if (!save) return
  setSave(client, id, { ...save, queue: save.queue.slice(1), failed: false })
  void sendHead(client, id)
}

export function retryEntrySave(client: QueryClient, id: string) {
  const save = getSave(client, id)
  if (!save?.failed) return
  setSave(client, id, { ...save, failed: false })
  void sendHead(client, id)
}

export function discardFailedSave(client: QueryClient, id: string) {
  if (getSave(client, id)?.failed) advance(client, id)
}

function enqueue(client: QueryClient, id: string, save: EntrySave, patch: EntryPatch) {
  setSave(client, id, { ...save, queue: [...save.queue, patch] })
  if (!save.queue.length) void sendHead(client, id)
}

// Signing out drops every unsent edit, including pending review-draft timers.
export function dropEntrySaves(client: QueryClient) {
  for (const save of client.getQueryData(savesQuery.queryKey)?.values() ?? []) window.clearTimeout(save.draft?.timer)
  client.removeQueries({ queryKey: savesQuery.queryKey })
}

export function useEditWork(id: string) {
  const client = useQueryClient()
  return (edit: EntryPatch | ((work: Work) => EntryPatch)) => {
    const work = client.getQueryData(workQuery(id).queryKey)
    if (!work) return
    const save: EntrySave = getSave(client, id) ?? { title: work.title, queue: [], failed: false }
    const visible = withEntryEdits(work, save)
    const { review, ...patch } = typeof edit === 'function' ? edit(visible) : edit
    if (Object.entries(patch).some(([key, value]) =>
      (key === 'status' && visible.removed ? null : visible[key as keyof typeof patch]) !== value)) enqueue(client, id, save, patch)
    if (review !== undefined && review !== visible.review) {
      const current = getSave(client, id) ?? save
      window.clearTimeout(current.draft?.timer)
      const timer = window.setTimeout(() => {
        const latest = getSave(client, id)
        if (latest?.draft) enqueue(client, id, { ...latest, draft: undefined }, { review: latest.draft.review })
      }, 400)
      setSave(client, id, { ...current, draft: { review, timer } })
    }
  }
}
