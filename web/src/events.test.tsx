import { QueryClient } from '@tanstack/react-query'
import { describe, expect, it, vi } from 'vitest'
import { aiSummaryQuery, platformsQuery, workQuery, worksQuery } from './api'
import type { Work } from './api'
import { subscribeWorkEvents } from './events'

const work: Work = {
  id: 'dune', type: 'movie', title: '듄', creators: [], color: '#000000', status: 'wishlist',
  rating: null, review: null, platform: null, startedAt: null, finishedAt: null, updatedAt: '2026-11-01T00:00:00Z',
}

class FakeSource {
  readyState = 1
  closed = false
  private handlers = new Map<string, ((event: Event) => void)[]>()
  addEventListener(type: string, handler: (event: Event) => void) { this.handlers.set(type, [...this.handlers.get(type) ?? [], handler]) }
  close() { this.closed = true; this.readyState = 2 }
  emit(type: string, data?: string) { this.handlers.get(type)?.forEach((handler) => handler(data === undefined ? new Event(type) : new MessageEvent(type, { data }))) }
}

function setup() {
  const sources: FakeSource[] = []
  const client = new QueryClient()
  client.setQueryData(worksQuery.queryKey, [work])
  client.setQueryData(workQuery('dune').queryKey, work)
  const invalidate = vi.spyOn(client, 'invalidateQueries')
  const stop = subscribeWorkEvents(client, () => { const source = new FakeSource(); sources.push(source); return source })
  return { sources, client, invalidate, stop }
}
const at = (sources: FakeSource[], index: number) => {
  const source = sources[index]
  if (!source) throw new Error(`source ${index} missing`)
  return source
}
const send = (source: FakeSource, data: object) => source.emit('work', JSON.stringify(data))

describe('작품 이벤트', () => {
  it('이미지 완료 시 목록과 상세를 다시 조회하고, 실패는 무시한다', () => {
    const { sources, invalidate } = setup()
    send(at(sources, 0), { workId: 'dune', change: 'image', imageKind: 'poster', imageStatus: 'failed' })
    expect(invalidate).not.toHaveBeenCalled()
    send(at(sources, 0), { workId: 'dune', change: 'image', imageKind: 'poster', imageStatus: 'done' })
    expect(invalidate).toHaveBeenCalledWith({ queryKey: worksQuery.queryKey })
    expect(invalidate).toHaveBeenCalledWith({ queryKey: workQuery('dune').queryKey })
  })

  it('삭제 시 캐시에서 제거하고 잘못된 데이터는 무시한다', () => {
    const { sources, client } = setup()
    at(sources, 0).emit('work', 'not json')
    send(at(sources, 0), { workId: 5, change: 'deleted' })
    expect(client.getQueryData(worksQuery.queryKey)).toHaveLength(1)
    send(at(sources, 0), { workId: 'dune', change: 'deleted' })
    expect(client.getQueryData(worksQuery.queryKey)).toEqual([])
    expect(client.getQueryData(workQuery('dune').queryKey)).toBeUndefined()
  })

  it('로고 저장 시 플랫폼 목록과 열린 상세를 다시 조회하고, 작품 목록은 그대로 둔다', () => {
    const { sources, invalidate } = setup()
    send(at(sources, 0), { workId: '', change: 'metadata' })
    expect(invalidate).not.toHaveBeenCalled()
    send(at(sources, 0), { workId: '', change: 'platforms' })
    expect(invalidate).toHaveBeenCalledWith({ queryKey: platformsQuery.queryKey }, { cancelRefetch: false })
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['work'] }, { cancelRefetch: false })
    expect(invalidate).not.toHaveBeenCalledWith(expect.objectContaining({ queryKey: worksQuery.queryKey }), expect.anything())
    expect(invalidate).toHaveBeenCalledTimes(2)
  })

  it('AI 요약 이벤트는 그 작품의 요약만 다시 조회하고, 삭제되면 요약도 지운다', () => {
    const { sources, client, invalidate } = setup()
    send(at(sources, 0), { workId: 'dune', change: 'ai', aiStatus: 'done' })
    expect(invalidate).toHaveBeenCalledWith({ queryKey: aiSummaryQuery('dune').queryKey })
    expect(invalidate).toHaveBeenCalledTimes(1)
    client.setQueryData(aiSummaryQuery('dune').queryKey, { availability: 'ready', status: 'done', summary: [], aiTags: [], userTags: [] })
    send(at(sources, 0), { workId: 'dune', change: 'deleted' })
    expect(client.getQueryData(aiSummaryQuery('dune').queryKey)).toBeUndefined()
  })

  it('HTTP 오류로 닫히면 다시 연결하고, 연결되면 목록을 다시 조회한다', () => {
    vi.useFakeTimers()
    const { sources, invalidate, stop } = setup()
    at(sources, 0).readyState = 2
    at(sources, 0).emit('error')
    expect(at(sources, 0).closed).toBe(true)
    vi.advanceTimersByTime(3000)
    expect(sources).toHaveLength(2)
    expect(invalidate).not.toHaveBeenCalled()
    at(sources, 1).emit('open')
    expect(invalidate).toHaveBeenCalledWith({ queryKey: worksQuery.queryKey })
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['work'] })
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['ai-summary'] })
    expect(invalidate).toHaveBeenCalledWith({ queryKey: platformsQuery.queryKey })
    stop()
    expect(at(sources, 1).closed).toBe(true)
    vi.useRealTimers()
  })

  it('페이지를 떠나면 연결을 놓고, 뒤로 가기로 되살아나면 다시 연결해 목록을 다시 조회한다', () => {
    const { sources, invalidate, stop } = setup()
    window.dispatchEvent(Object.assign(new Event('pageshow'), { persisted: false }))
    expect(sources).toHaveLength(1)
    window.dispatchEvent(new Event('pagehide'))
    expect(at(sources, 0).closed).toBe(true)
    window.dispatchEvent(Object.assign(new Event('pageshow'), { persisted: true }))
    expect(sources).toHaveLength(2)
    at(sources, 1).emit('open')
    expect(invalidate).toHaveBeenCalledWith({ queryKey: worksQuery.queryKey })
    stop()
    window.dispatchEvent(Object.assign(new Event('pageshow'), { persisted: true }))
    expect(sources).toHaveLength(2)
  })
})
