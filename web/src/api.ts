import { queryOptions } from '@tanstack/react-query'
import createClient from 'openapi-fetch'
import { notifyUnauthorized } from './auth'
import type { components, paths } from './generated/api'

export type Work = components['schemas']['Work']
export type WorkEvent = components['schemas']['WorkEvent']
export type EntryPatch = Omit<components['schemas']['EntryPatch'], '$schema'>

const api = createClient<paths>({
  baseUrl: window.location.origin,
  fetch: async (request) => {
    const response = await fetch(request)
    if (response.status === 401) notifyUnauthorized()
    return response
  },
})

// Retry keys for idempotent writes. randomUUID exists only in secure contexts,
// so plain-HTTP LAN access falls back to getRandomValues (available everywhere).
export function requestKey() {
  return crypto.randomUUID?.() ??
    Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, '0')).join('')
}

export class ApiError extends Error {
  constructor(readonly status: number) { super(`HTTP ${status}`) }
}

export const worksQuery = queryOptions({
  queryKey: ['works'],
  retry: false,
  queryFn: async ({ signal }) => {
    const { data, response } = await api.GET('/api/works', { signal })
    if (!response.ok) throw new ApiError(response.status)
    return data ?? []
  },
})

export const workQuery = (id: string) => queryOptions({
  queryKey: ['work', id],
  retry: false,
  queryFn: async ({ signal }) => {
    const { data, response } = await api.GET('/api/works/{id}', { params: { path: { id } }, signal })
    if (!data) throw new ApiError(response.status)
    return data
  },
})

export async function patchWork(id: string, body: EntryPatch) {
  const { data, response } = await api.PATCH('/api/works/{id}/entry', { params: { path: { id } }, body })
  if (!data) throw new ApiError(response.status)
  return data
}

export type SearchItem = components['schemas']['SearchItem']
export type SearchResult = components['schemas']['SearchResult']
export type SearchFailure = components['schemas']['SearchFailure']
export type RegisterRequest = Omit<components['schemas']['RegisterRequest'], '$schema'>
export type RegisterResult = components['schemas']['RegisterResult']

// The term travels with the result so the palette can tell stale rows from current ones.
export const searchQuery = (q: string) => queryOptions({
  queryKey: ['search', q],
  retry: false,
  staleTime: 60_000,
  queryFn: async ({ signal }) => {
    const { data, response } = await api.GET('/api/search', { params: { query: { q } }, signal })
    if (!data) throw new ApiError(response.status)
    return { ...data, term: q }
  },
})

export const catalogDetailQuery = (item: Pick<SearchItem, 'type' | 'source' | 'sourceId'>) => queryOptions({
  queryKey: ['catalog-detail', item.type, item.source, item.sourceId],
  staleTime: 5 * 60_000,
  retry: false,
  queryFn: async ({ signal }) => {
    const { type, source, sourceId } = item
    const { data, response } = await api.GET('/api/catalog/detail', { params: { query: { type, source, sourceId } }, signal })
    if (!data) throw new ApiError(response.status)
    return data
  },
})

export type PersonItem = components['schemas']['PersonItem']
export type PersonWorks = Omit<components['schemas']['PersonWorks'], '$schema'>
export type PersonWork = components['schemas']['PersonWork']

// Whose works to show. id is a TMDB person from a search; work is the TMDB item ("movie:496243") whose
// page names the person, so that someone else of the same name is not shown. A YouTube channel has neither.
export interface PersonRef { type: PersonItem['type'] | 'youtube'; name: string; id?: string; work?: string }

// Part of 'search': what refetches search results after a record changes refetches this too.
export const personQuery = ({ type, name, id, work }: PersonRef) => queryOptions({
  queryKey: ['search', 'person', type, name, id, work],
  staleTime: 5 * 60_000,
  retry: false,
  enabled: type !== 'youtube',
  queryFn: async ({ signal }): Promise<PersonWorks> => {
    const { data, response } = await api.GET('/api/catalog/person', { params: { query: { type: type === 'book' ? 'book' : 'screen', name, id, work } }, signal })
    if (!data) throw new ApiError(response.status)
    return data
  },
})

export type SeriesItem = components['schemas']['SeriesItem']
export type SeriesResult = Omit<components['schemas']['SeriesResult'], '$schema'>
export type SetSeriesGroupRequest = Omit<components['schemas']['SetSeriesGroupRequest'], '$schema'>
export type BatchRegisterRequest = Omit<components['schemas']['BatchRegisterRequest'], '$schema'>
export type BatchRegisterResult = Omit<components['schemas']['BatchRegisterResult'], '$schema'>

export const workSeriesQuery = (id: string) => queryOptions({
  queryKey: ['work-series', id],
  staleTime: 5 * 60_000,
  retry: false,
  queryFn: async ({ signal }): Promise<SeriesResult> => {
    const { data, response } = await api.GET('/api/works/{id}/series', { params: { path: { id } }, signal })
    if (!data) throw new ApiError(response.status)
    return { seriesKey: data.seriesKey, title: data.title, grouped: data.grouped === true, items: Array.isArray(data.items) ? data.items : [] }
  },
})

export const catalogSeriesQuery = (item: Pick<SearchItem, 'type' | 'source' | 'sourceId'>) => queryOptions({
  queryKey: ['catalog-series', item.type, item.source, item.sourceId],
  staleTime: 5 * 60_000,
  retry: false,
  queryFn: async ({ signal }): Promise<SeriesResult> => {
    const { type, source, sourceId } = item
    const { data, response } = await api.GET('/api/catalog/series', { params: { query: { type, source, sourceId } }, signal })
    if (!data) throw new ApiError(response.status)
    return { seriesKey: data.seriesKey, title: data.title, grouped: data.grouped === true, items: Array.isArray(data.items) ? data.items : [] }
  },
})

export async function setSeriesGroup(body: SetSeriesGroupRequest): Promise<string[]> {
  const { data, response } = await api.PUT('/api/series/groups', { body })
  if (!data) throw new ApiError(response.status)
  return Array.isArray(data.groupedSeries) ? data.groupedSeries : []
}

export async function deleteSeriesGroup(seriesKey: string): Promise<string[]> {
  const { data, response } = await api.DELETE('/api/series/groups/{seriesKey}', { params: { path: { seriesKey } } })
  if (!data) throw new ApiError(response.status)
  return Array.isArray(data.groupedSeries) ? data.groupedSeries : []
}

export async function registerWork(body: RegisterRequest) {
  const { data, response } = await api.POST('/api/works', { body })
  if (!data) throw new ApiError(response.status)
  return data
}

export async function batchRegisterWorks(body: BatchRegisterRequest): Promise<BatchRegisterResult> {
  const { data, response } = await api.POST('/api/works/batch', { body })
  if (!data) throw new ApiError(response.status)
  return { ...data, works: Array.isArray(data.works) ? data.works : [] }
}

export type ImportReport = Omit<components['schemas']['ImportReport'], '$schema'>
export type ImportRow = components['schemas']['ImportRow']

// A refused import with the server's own reason (e.g. not UTF-8, missing columns).
export class ImportRefused extends Error {
  constructor(readonly status: number, readonly detail: string) { super(detail || `HTTP ${status}`) }
}

// Sends the file bytes as they are, so the server can tell UTF-8 from other encodings.
// commit false is a dry run: the server rolls everything back.
export async function importCSV(file: Blob, commit: boolean, signal?: AbortSignal): Promise<ImportReport> {
  const response = await fetch(`/api/import.csv${commit ? '?commit=true' : ''}`, {
    method: 'POST', headers: { 'Content-Type': 'text/csv' }, body: file, signal,
  })
  if (response.status === 401) notifyUnauthorized()
  if (!response.ok) {
    let detail = ''
    try {
      const body: unknown = await response.json()
      if (typeof body === 'object' && body !== null && 'detail' in body && typeof body.detail === 'string') detail = body.detail
    } catch {
      // Not JSON (e.g. a proxy error page).
    }
    throw new ImportRefused(response.status, detail)
  }
  const data = await response.json() as ImportReport
  return {
    ...data,
    rows: Array.isArray(data.rows) ? data.rows : [],
    columns: Array.isArray(data.columns) ? data.columns : [],
    missing: Array.isArray(data.missing) ? data.missing : [],
    ignored: Array.isArray(data.ignored) ? data.ignored : [],
  }
}

export async function undoRegistration(id: string, undoToken: string) {
  const { response } = await api.POST('/api/works/{id}/undo-registration', { params: { path: { id } }, body: { undoToken } })
  if (!response.ok) throw new ApiError(response.status)
}

export type Round = components['schemas']['Round']
export type NewRound = Omit<components['schemas']['NewRoundBody'], '$schema'>
export type RoundPatch = Omit<components['schemas']['RoundPatch'], '$schema'>

// Rounds load only on the detail page; the list never carries them.
export const roundsQuery = (id: string) => queryOptions({
  queryKey: ['rounds', id],
  retry: false,
  queryFn: async ({ signal }) => {
    const { data, response } = await api.GET('/api/works/{id}/rounds', { params: { path: { id } }, signal })
    if (!data) throw new ApiError(response.status)
    return data.rounds
  },
})

export async function addRound(id: string, body: NewRound) {
  const { data, response } = await api.POST('/api/works/{id}/rounds', { params: { path: { id } }, body })
  if (!data) throw new ApiError(response.status)
  return data.rounds
}

export async function patchRound(id: string, number: number, body: RoundPatch) {
  const { data, response } = await api.PATCH('/api/works/{id}/rounds/{number}', { params: { path: { id, number } }, body })
  if (!data) throw new ApiError(response.status)
  return data.rounds
}

export async function deleteRound(id: string, number: number) {
  const { data, response } = await api.DELETE('/api/works/{id}/rounds/{number}', { params: { path: { id, number } } })
  if (!data) throw new ApiError(response.status)
  return data.rounds
}

export type Platform = components['schemas']['Platform']
export type WatchProviders = components['schemas']['WatchProviders']

// The fixed "어디서 봤나요" list with locally stored logos. Logos arrive after the first
// background run; a `platforms` event refetches it, and so does the next visit.
export const platformsQuery = queryOptions({
  queryKey: ['platforms'],
  retry: false,
  staleTime: 60_000,
  queryFn: async ({ signal }) => {
    const { data, response } = await api.GET('/api/platforms', { signal })
    if (!data) throw new ApiError(response.status)
    return data.platforms
  },
})

export type Stats = components['schemas']['Stats']

// One calendar month (YYYY-MM) or year (YYYY). The page sends the viewer's local month by default.
export const statsQuery = (period: string) => queryOptions({
  queryKey: ['stats', period],
  retry: false,
  queryFn: async ({ signal }) => {
    const { data, response } = await api.GET('/api/stats', { params: { query: { period } }, signal })
    if (!data) throw new ApiError(response.status)
    return data
  },
})

export type Settings = Omit<components['schemas']['Settings'], '$schema'>
export type SettingsPatch = Omit<components['schemas']['SettingsPatch'], '$schema'>

export const defaultSettings: Settings = { libraryLayout: 'a', alwaysTitles: false, groupSeries: false, groupedSeries: [] }

// The generated type is not a runtime check: anything but an explicit B reads as A.
export function normalizeSettings(value: Partial<Settings> | undefined): Settings {
  return {
    libraryLayout: value?.libraryLayout === 'b' ? 'b' : 'a',
    alwaysTitles: value?.alwaysTitles === true,
    groupSeries: value?.groupSeries === true,
    groupedSeries: Array.isArray(value?.groupedSeries) ? value.groupedSeries : [],
  }
}

// Account settings live on the server so every device shows the same library.
export const settingsQuery = queryOptions({
  queryKey: ['settings'],
  retry: false,
  queryFn: async ({ signal }) => {
    const { data, response } = await api.GET('/api/settings', { signal })
    if (!data) throw new ApiError(response.status)
    return normalizeSettings(data)
  },
})

// Sends only the changed fields; the reply carries every setting.
export async function patchSettings(body: SettingsPatch) {
  const { data, response } = await api.PATCH('/api/settings', { body })
  if (!data) throw new ApiError(response.status)
  return normalizeSettings(data)
}

export type AIStatus = Omit<components['schemas']['AIStatus'], '$schema'>
export type AITestResult = Omit<components['schemas']['AITestResult'], '$schema'>

// Secret-free AI configuration (names of missing variables, model names).
export const aiStatusQuery = queryOptions({
  queryKey: ['ai-status'],
  retry: false,
  queryFn: async ({ signal }) => {
    const { data, response } = await api.GET('/api/ai/status', { signal })
    if (!data) throw new ApiError(response.status)
    return { enabled: data.enabled === true, configured: data.configured === true, missing: Array.isArray(data.missing) ? data.missing : [],
      modelFast: data.modelFast ?? '', modelBatch: data.modelBatch ?? '' } satisfies AIStatus
  },
})

// Only on an explicit press: the server sends one fixed synthetic message.
export async function testAIConnection() {
  const { data, response } = await api.POST('/api/ai/test')
  if (!data) throw new ApiError(response.status)
  return data
}

export type AISummary = Omit<components['schemas']['AISummaryState'], '$schema'>

// A YouTube work's AI summary. A request in flight is also refreshed by the
// `ai` event; the slow poll only covers a stream that dropped meanwhile.
export const aiSummaryQuery = (id: string) => queryOptions<AISummary, Error, AISummary, string[]>({
  queryKey: ['ai-summary', id],
  retry: false,
  refetchInterval: (query) => {
    const status = query.state.data?.status
    return status === 'queued' || status === 'running' ? 15_000 : false
  },
  queryFn: async ({ signal }): Promise<AISummary> => {
    const { data, response } = await api.GET('/api/works/{id}/ai/summary', { params: { path: { id } }, signal })
    if (!data) throw new ApiError(response.status)
    return data
  },
})

// Only the detail page's button calls this; the server never summarizes on its own.
export async function requestAISummary(id: string, regenerate: boolean): Promise<AISummary> {
  const { data, response } = await api.POST('/api/works/{id}/ai/summary', { params: { path: { id } }, body: { regenerate } })
  if (!data) throw new ApiError(response.status)
  return data
}

export type QuickParseResult = Omit<components['schemas']['QuickParseResult'], '$schema'>
export type QuickParseItem = components['schemas']['QuickParseItem']

// Only when the person picks "AI로 해석"; typing never calls this. Nothing is stored until a save.
export async function quickParse(text: string, signal?: AbortSignal): Promise<QuickParseResult> {
  const { data, response } = await api.POST('/api/ai/quick-parse', { body: { text }, signal })
  if (!data) throw new ApiError(response.status)
  return { ...data, items: Array.isArray(data.items) ? data.items.map((item) => ({ ...item, candidates: item.candidates ?? [] })) : [] }
}

export type CurateResult = Omit<components['schemas']['CurateResult'], '$schema'>
export type WishlistPick = components['schemas']['WishlistPick']
export type DiscoverPick = components['schemas']['DiscoverPick']
export type AIMessage = Omit<components['schemas']['AiMessage'], '$schema'>

function curateResult(data: CurateResult): CurateResult {
  return { ...data, picks: Array.isArray(data.picks) ? data.picks : [], finds: Array.isArray(data.finds) ? data.finds : [] }
}

// "뭘 볼까?": one question, one answer. The server keeps the newest 40.
// No mode: the server's default (auto) mixes wishlist picks and new finds.
export async function curate(prompt: string, signal?: AbortSignal): Promise<CurateResult> {
  const { data, response } = await api.POST('/api/ai/curate', { body: { prompt }, signal })
  if (!data) throw new ApiError(response.status)
  return curateResult(data)
}

const defaultSuggestions = ['가볍게 90분 이내', '여운 남는 영화', '인터스텔라 같은 영화 찾아줘']
const suggestionInterval = 60 * 60 * 1000

export const aiSuggestionsQuery = queryOptions({
  queryKey: ['ai-suggestions'],
  staleTime: suggestionInterval,
  gcTime: suggestionInterval,
  networkMode: 'always',
  retry: false,
  queryFn: async ({ signal }) => {
    try {
      const { data, response } = await api.GET('/api/ai/suggestions', { signal })
      if (!response.ok || !Array.isArray(data?.suggestions) || data.suggestions.length !== 3 ||
        !data.suggestions.every((text) => typeof text === 'string' && text.trim())) {
        return defaultSuggestions
      }
      return data.suggestions
    } catch (error) {
      if (signal.aborted) throw error
      // Cache failures too, so returning immediately doesn't repeatedly retry.
      return defaultSuggestions
    }
  },
})

export type HomeBanner = components['schemas']['HomeBanner']
export type HomeBannerSet = Omit<components['schemas']['HomeBannerSet'], '$schema'>
export type HomeBannerTarget = components['schemas']['HomeBannerTarget']

// Slides for the home banner. A failed read is cached as null: the page then builds its own slides from the library.
export const homeBannersQuery = queryOptions({
  queryKey: ['home-banners'],
  retry: false,
  queryFn: async ({ signal }): Promise<HomeBannerSet | null> => {
    try {
      const { data, response } = await api.GET('/api/home/banners', { signal })
      if (!response.ok || !data || !Array.isArray(data.items)) return null
      return { items: data.items, slot: data.slot, aiSourced: data.aiSourced === true }
    } catch (error) {
      if (signal.aborted) throw error
      return null
    }
  },
})

export const aiMessagesQuery = queryOptions({
  queryKey: ['ai-messages'],
  retry: false,
  queryFn: async ({ signal }): Promise<AIMessage[]> => {
    const { data, response } = await api.GET('/api/ai/messages', { signal })
    if (!data) throw new ApiError(response.status)
    return (data.messages ?? []).map((message) => ({ ...message, result: curateResult(message.result) }))
  },
})

// One stored answer. The server answers 204 even when it is already gone.
export async function deleteAIMessage(id: number): Promise<void> {
  const { response } = await api.DELETE('/api/ai/messages/{id}', { params: { path: { id } } })
  if (!response.ok) throw new ApiError(response.status)
}

export type ReportList = Omit<components['schemas']['ReportList'], '$schema'>
export type Report = Omit<components['schemas']['Report'], '$schema'>
export type ReportStats = components['schemas']['ReportStats']
export type GenerateReportResult = Omit<components['schemas']['GenerateResult'], '$schema'>

// Stored AI reports (newest period first) and whether one can be made now.
export const reportsQuery = queryOptions({
  queryKey: ['reports'],
  retry: false,
  queryFn: async ({ signal }) => {
    const { data, response } = await api.GET('/api/ai/reports', { signal })
    if (!data) throw new ApiError(response.status)
    return { availability: data.availability, reports: Array.isArray(data.reports) ? data.reports : [] } satisfies ReportList
  },
})

// One stored report; null when none exists for the period yet.
export const reportQuery = (period: string) => queryOptions({
  queryKey: ['report', period],
  retry: false,
  queryFn: async ({ signal }): Promise<Report | null> => {
    const { data, response } = await api.GET('/api/ai/reports/{period}', { params: { path: { period } }, signal })
    if (response.status === 404) return null
    // A body without the stored snapshot is an error, never a half-rendered card.
    if (!data || typeof data.stats !== 'object' || data.stats === null || typeof data.narrative !== 'object' || data.narrative === null) {
      throw new ApiError(response.status)
    }
    return data
  },
})

// Makes or remakes one report. 409 means one is already being made.
export async function generateReport(period: string): Promise<GenerateReportResult> {
  const { data, response } = await api.POST('/api/ai/reports/generate', { body: { period } })
  if (!data) throw new ApiError(response.status)
  return data
}
