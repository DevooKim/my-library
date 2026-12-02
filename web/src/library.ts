import { useQuery, useQueryClient } from '@tanstack/react-query'
import { workQuery, worksQuery } from './api'
import type { Work } from './api'
import { useEntrySaves, withEntryEdits } from './entry-saves'

export type { Work } from './api'
export const statuses = ['wishlist', 'in_progress', 'done', 'dropped'] as const satisfies readonly Work['status'][]
export type Status = Work['status']
export type WorkType = Work['type']
export type Collection = 'all' | 'screen' | 'youtube' | 'book'
export type Sort = 'recent' | 'rating' | 'title'

export const collectionLabels = { all: '전체', screen: '영화·OTT', youtube: '유튜브', book: '책' } satisfies Record<Collection, string>
export const workLabels = { movie: '영화', tv: 'OTT', youtube: '유튜브', book: '책' } satisfies Record<WorkType, string>

export function statusLabel(type: WorkType, status: Status) {
  switch (status) {
    case 'wishlist': return type === 'book' ? '읽고 싶어요' : type === 'youtube' ? '나중에 볼 영상' : '보고 싶어요'
    case 'in_progress': return type === 'book' ? '읽는 중' : '보는 중'
    case 'done': return type === 'book' ? '다 읽었어요' : '봤어요'
    case 'dropped': return type === 'book' ? '중단' : '하차'
  }
}

export function useWorks() {
  const { data, error, refetch } = useQuery(worksQuery)
  const saves = useEntrySaves()
  return { data: data?.map((work) => withEntryEdits(work, saves.get(work.id))).filter((work) => !work.removed), error, refetch }
}

export function useWork(id: string) {
  const client = useQueryClient()
  const { data, error, refetch } = useQuery({
    ...workQuery(id),
    initialData: () => client.getQueryData(worksQuery.queryKey)?.find((work) => work.id === id),
    initialDataUpdatedAt: () => client.getQueryState(worksQuery.queryKey)?.dataUpdatedAt,
  })
  const save = useEntrySaves().get(id)
  return { data: data && withEntryEdits(data, save), error, refetch }
}

export function inCollection(work: Work, collection: Collection) {
  if (collection === 'all') return true
  if (collection === 'screen') return work.type === 'movie' || work.type === 'tv'
  return work.type === collection
}

export const libraryPageSize = 48

const fold = (text: string) => text.normalize('NFC').toLocaleLowerCase('ko')

// Every space-separated term must appear (partial match) in the title, original title, creators, cast or review.
export function filterWorks(works: Work[], collection: Collection, status?: Status, sort: Sort = 'recent', query = '') {
  const terms = fold(query).split(/\s+/).filter(Boolean)
  return works.filter((work) => {
    if (!inCollection(work, collection) || (status && status !== work.status)) return false
    if (!terms.length) return true
    const fields = [work.title, work.originalTitle, ...work.creators, ...(work.cast ?? []), work.review].map((field) => fold(field ?? ''))
    return terms.every((term) => fields.some((field) => field.includes(term)))
  }).sort((a, b) => {
    if (sort === 'title') return a.title.localeCompare(b.title, 'ko')
    if (sort === 'rating' && a.rating !== b.rating) return (b.rating ?? 0) - (a.rating ?? 0)
    return b.updatedAt.localeCompare(a.updatedAt)
  })
}

export function duration(seconds: number) {
  const minutes = Math.floor(seconds / 60)
  const tail = String(seconds % 60).padStart(2, '0')
  return minutes < 60 ? `${minutes}:${tail}` : `${Math.floor(minutes / 60)}:${String(minutes % 60).padStart(2, '0')}:${tail}`
}

export function youtubeMeta(work: Pick<Work, 'durationSec' | 'creators'>) {
  return [...work.creators, work.durationSec ? duration(work.durationSec) : null].filter(Boolean).join(' · ')
}
