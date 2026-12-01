import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { Sparkles } from 'lucide-react'
import { useId, useState } from 'react'
import { aiSummaryQuery, requestAISummary } from './api'
import type { AISummary } from './api'

type Reason = NonNullable<AISummary['reason']>

const reasonText: Record<Reason, string> = {
  no_source: '자막과 설명이 없어 요약할 수 없어요.',
  not_youtube: '유튜브 영상만 요약할 수 있어요.',
  work_not_found: '작품을 찾을 수 없어요.',
  interrupted: '서버가 멈춰 중단됐어요.',
  internal: '다시 시도해 주세요.',
  disabled: 'AI가 꺼져 있어요.',
  not_configured: 'AI 설정이 부족해요.',
  invalid_output: '응답 형식이 맞지 않았어요.',
  truncated: '응답이 중간에 끊겼어요.',
  refused: '모델이 요약을 거절했어요.',
  canceled: '요약이 취소됐어요.',
  timeout: '응답이 늦어요. 잠시 뒤에 다시 해 주세요.',
  rate_limited: '요청이 많아요. 잠시 뒤에 다시 해 주세요.',
  quota: '사용 한도를 넘었어요.',
  auth: 'AI 키를 확인해 주세요.',
  bad_request: '모델 설정을 확인해 주세요.',
  provider: 'AI 서버에 문제가 있어요.',
  network: 'AI 서버에 닿지 않아요.',
}

function reasonOf(state: AISummary) {
  return (state.reason && reasonText[state.reason]) || reasonText.internal
}

function Tags({ state }: { state: AISummary }) {
  if (!state.aiTags.length && !state.userTags.length) return null
  return <div className="ai-tags">
    {state.userTags.length > 0 && <ul className="tag-chips" aria-label="내 태그">
      {state.userTags.map((tag) => <li key={tag} className="tag-user">#{tag}</li>)}
    </ul>}
    {state.aiTags.length > 0 && <ul className="tag-chips" aria-label="AI 태그">
      {state.aiTags.map((tag) => <li key={tag} className="tag-ai">
        <Sparkles size={13} aria-hidden="true" />#{tag}
      </li>)}
    </ul>}
  </div>
}

// The AI summary block of a YouTube work. It lives beside the record but never
// blocks it: loading, failing or a disabled AI only changes this block.
export function AISummaryBlock({ workId }: { workId: string }) {
  const client = useQueryClient()
  const query = useQuery(aiSummaryQuery(workId))
  const [sending, setSending] = useState(false)
  const [sendFailed, setSendFailed] = useState(false)
  const titleId = useId()
  const statusId = useId()
  const state = query.data
  if (query.isPending) return null
  if (!state) {
    return <section className="ai-summary" aria-labelledby={titleId}>
      <h2 id={titleId} className="ai-summary-title"><Sparkles size={15} aria-hidden="true" />AI 요약</h2>
      <p className="ai-summary-note" role="status">요약을 불러오지 못했어요. <button type="button" className="text-button" onClick={() => void query.refetch()}>다시 불러오기</button></p>
    </section>
  }
  const ready = state.availability === 'ready'
  const has = state.summary.length > 0
  const busy = state.status === 'queued' || state.status === 'running' || sending
  const send = async () => {
    setSending(true)
    setSendFailed(false)
    try {
      const next = await requestAISummary(workId, has)
      client.setQueryData(aiSummaryQuery(workId).queryKey, next)
    } catch {
      setSendFailed(true)
    } finally {
      setSending(false)
    }
  }
  const source = state.source === 'description' ? '설명 기반' : state.source === 'ytdlp' ? '자막 기반' : ''
  return <section className="ai-summary" aria-labelledby={titleId} aria-busy={busy || undefined}>
    <div className="ai-summary-head">
      <h2 id={titleId} className="ai-summary-title"><Sparkles size={15} aria-hidden="true" />AI 요약</h2>
      {has && source && <span className="ai-summary-meta">{source}</span>}
    </div>
    {has && <ol className="ai-summary-lines">{state.summary.map((line, index) => <li key={index}>{line}</li>)}</ol>}
    <Tags state={state} />
    {busy && <p id={statusId} className="ai-summary-note" role="status">
      {state.status === 'running' ? '요약하는 중…'
        : state.status === 'queued' && state.reason ? `${reasonOf(state)} 곧 다시 시도해요.` : '요약을 기다리는 중…'}
    </p>}
    {!busy && state.status === 'skipped' && <p id={statusId} className="ai-summary-note" role="status">{reasonOf(state)}</p>}
    {!busy && state.status === 'failed' && <p id={statusId} className="ai-summary-note error" role="alert">요약하지 못했어요. {reasonOf(state)}</p>}
    {sendFailed && <p className="ai-summary-note error" role="alert">요청하지 못했어요. 다시 시도해 주세요.</p>}
    {ready
      ? <button type="button" className="button ai-summary-button" disabled={busy} aria-busy={busy || undefined}
        aria-describedby={busy || state.status === 'failed' || state.status === 'skipped' ? statusId : undefined} onClick={() => void send()}>
        <Sparkles size={15} aria-hidden="true" />{has ? '다시 요약' : 'AI 요약 만들기'}
      </button>
      : <p className="ai-summary-note">
        {state.availability === 'disabled' ? 'AI가 꺼져 있어요.' : 'AI 설정이 부족해요.'} <Link to="/settings">설정 보기</Link>
      </p>}
  </section>
}
