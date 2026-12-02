import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { Heart, Send, Sparkles } from 'lucide-react'
import { useId, useRef, useState } from 'react'
import type { FormEvent } from 'react'
import { aiMessagesQuery, aiStatusQuery, ApiError, curate, registerWork, worksQuery } from './api'
import type { CurateMode, CurateResult, DiscoverPick, WishlistPick } from './api'
import { Artwork } from './artwork'
import { DiscoverPoster } from './catalog-preview'
import { duration, workLabels } from './library'
import { itemMeta } from './quick-ai'

type Kind = NonNullable<CurateResult['errorKind']>

const failureText: Record<Kind, string> = {
  invalid_output: '추천 형식이 맞지 않았어요.',
  truncated: '응답이 중간에 끊겼어요.',
  refused: '모델이 답하지 않았어요.',
  canceled: '요청이 취소됐어요.',
  timeout: '응답이 늦어요.',
  rate_limited: '요청이 많아요.',
  quota: '사용 한도를 넘었어요.',
  auth: 'AI 키를 확인해 주세요.',
  bad_request: '모델 설정을 확인해 주세요.',
  provider: 'AI 서버에 문제가 있어요.',
  network: 'AI 서버에 닿지 않아요.',
}

const modes = [
  { value: 'wishlist', label: '내 찜 목록에서' },
  { value: 'discover', label: '새 작품 찾기' },
] as const satisfies readonly { value: CurateMode; label: string }[]

const examples: Record<CurateMode, string[]> = {
  wishlist: ['가볍게 90분 이내', '여운 남는 영화', '짧은 유튜브'],
  discover: ['새로 볼 만한 작품', '여운 남는 영화', '잔잔한 드라마'],
}

const maxPrompt = 300

interface Turn {
  id: number
  mode: CurateMode
  prompt: string
  createdAt: string
  result?: CurateResult
  failed?: string
}

function minutesLabel(minutes: number) {
  return minutes < 60 ? `${minutes}분` : `${Math.floor(minutes / 60)}시간${minutes % 60 ? ` ${minutes % 60}분` : ''}`
}

function pickMeta(pick: WishlistPick) {
  const work = pick.work
  const time = work.type === 'movie' && work.runtimeMin ? minutesLabel(work.runtimeMin)
    : work.type === 'tv' && work.episodeRuntime ? `회당 ${minutesLabel(work.episodeRuntime)}`
      : work.type === 'youtube' && work.durationSec ? duration(work.durationSec)
        : work.type === 'book' && work.pageCount ? `${work.pageCount}쪽` : null
  return [workLabels[work.type], time].filter(Boolean).join(' · ')
}

function relaxedNote(result: CurateResult) {
  const relaxed = result.filter?.relaxed ?? []
  if (!relaxed.length) return null
  const parts = relaxed.map((value) => value === 'runtime' ? '시간' : '유형')
  return `맞는 찜이 적어서 ${parts.join('·')} 조건을 풀었어요.`
}

function WishlistCard({ pick }: { pick: WishlistPick }) {
  const work = pick.work
  return <li>
    <Link to="/works/$id" params={{ id: work.id }} state={{ fromApp: true }} className="curator-card">
      <div className={`curator-art ${work.type === 'youtube' ? 'video' : 'poster'}`}>
        <Artwork work={work} shape={work.type === 'youtube' ? 'video' : 'poster'} />
      </div>
      <div className="curator-body">
        <b>{work.title}</b>
        <span className="curator-meta">{pickMeta(pick)}</span>
        <p>{pick.reason}</p>
      </div>
    </Link>
  </li>
}

type SaveState = { kind: 'idle' } | { kind: 'busy' } | { kind: 'saved'; id: string; existed: boolean } | { kind: 'failed' }

function DiscoverCard({ find }: { find: DiscoverPick }) {
  const client = useQueryClient()
  const [save, setSave] = useState<SaveState>({ kind: 'idle' })
  const noteId = useId()
  const item = find.item
  const wish = async () => {
    setSave({ kind: 'busy' })
    try {
      const { work, created } = await registerWork({ type: item.type, source: item.source, sourceId: item.sourceId, status: 'wishlist' })
      setSave({ kind: 'saved', id: work.id, existed: !created })
      void client.invalidateQueries({ queryKey: worksQuery.queryKey })
    } catch {
      setSave({ kind: 'failed' })
    }
  }
  return <li className="curator-card curator-discover">
    <div className="curator-art"><DiscoverPoster item={item} /></div>
    <div className="curator-body">
      <b>{save.kind === 'saved'
        ? <Link className="curator-title" to="/works/$id" params={{ id: save.id }} state={{ fromApp: true }}>{item.title}</Link>
        : <Link className="curator-title" to="/catalog/$type/$source/$sourceId"
          params={{ type: item.type, source: item.source, sourceId: item.sourceId }} state={{ fromApp: true }}>{item.title}</Link>}</b>
      <span className="curator-meta">{[workLabels[item.type], itemMeta(item)].filter(Boolean).join(' · ')}</span>
      <p>{find.reason}</p>
      <div className="curator-actions">
        {save.kind === 'saved'
          ? <span className="curator-saved" role="status"><Heart size={15} fill="currentColor" aria-hidden="true" />{save.existed ? '이미 보관함에 있어요' : '찜했어요'}</span>
          : <button type="button" className="button curator-wish" onClick={() => void wish()} disabled={save.kind === 'busy'}
          aria-busy={save.kind === 'busy' || undefined} aria-describedby={save.kind === 'failed' ? noteId : undefined}
          aria-label={`${item.title} 찜하기`}>
          <Heart size={15} aria-hidden="true" />{save.kind === 'busy' ? '저장하는 중…' : '찜하기'}
        </button>}
      </div>
      {save.kind === 'failed' && <p id={noteId} className="curator-error" role="alert">찜하지 못했어요. 다시 눌러 주세요.</p>}
    </div>
  </li>
}

function SettingsNote({ state }: { state: 'disabled' | 'not_configured' }) {
  return <div className="curator-note" role="status">
    <p>{state === 'disabled' ? 'AI가 꺼져 있어요.' : 'AI 설정이 부족해요.'} 기록은 그대로 쓸 수 있어요.</p>
    <Link to="/settings">설정 보기</Link>
  </div>
}

function Answer({ turn, retry, discover }: { turn: Turn; retry: () => void; discover: () => void }) {
  const result = turn.result
  if (turn.failed) return <div className="curator-note error">
    <p role="alert">추천을 받지 못했어요. {turn.failed}</p>
    <button type="button" className="button" onClick={retry}>다시 시도</button>
  </div>
  if (!result) return <p className="curator-note" role="status">고르는 중…</p>
  switch (result.state) {
    case 'disabled':
    case 'not_configured':
      return <SettingsNote state={result.state} />
    case 'failed':
      return <div className="curator-note error">
        <p role="alert">추천을 받지 못했어요. {failureText[result.errorKind ?? 'provider'] ?? failureText.provider}</p>
        <button type="button" className="button" onClick={retry}>다시 시도</button>
      </div>
    case 'empty':
      return <div className="curator-note" role="status">
        <p>찜 목록이 비어 있어요. 새 작품을 찾아 찜해 보세요.</p>
        <button type="button" className="button" onClick={discover}>새 작품 찾기</button>
      </div>
  }
  const relaxed = relaxedNote(result)
  const count = result.mode === 'wishlist' ? result.picks.length : result.finds.length
  return <div className="curator-answer">
    {result.message && <p className="curator-message">{result.message}</p>}
    {relaxed && <p className="curator-hint">{relaxed}</p>}
    {count === 0 && result.mode === 'discover' && result.catalogFailed ? <div className="curator-retry">
      <p className="curator-error" role="alert">작품 정보를 확인하지 못했어요. 잠시 뒤에 다시 해 주세요.</p>
      <button type="button" className="button" onClick={retry}>다시 시도</button>
    </div>
      : count === 0 ? <p className="curator-hint" role="status">{result.mode === 'wishlist' ? '맞는 작품을 찾지 못했어요. 다르게 물어봐 주세요.'
        : '확인된 새 작품이 없어요. 다르게 물어봐 주세요.'}</p>
      : <ul className="curator-cards" aria-label="추천 작품">
        {result.mode === 'wishlist' ? result.picks.map((pick) => <WishlistCard key={pick.work.id} pick={pick} />)
          : result.finds.map((find) => <DiscoverCard key={`${find.item.source}:${find.item.sourceId}`} find={find} />)}
      </ul>}
  </div>
}

const historyTime = new Intl.DateTimeFormat('ko-KR', { month: 'short', day: 'numeric', hour: 'numeric', minute: 'numeric' })
const modeLabel = (mode: CurateMode) => mode === 'wishlist' ? '찜 목록' : '새 작품'

// The AI curator. Questions and answers are stored on the server (newest 40).
export function CuratorPage() {
  const client = useQueryClient()
  const status = useQuery(aiStatusQuery)
  const history = useQuery(aiMessagesQuery)
  const [mode, setMode] = useState<CurateMode>('wishlist')
  const [text, setText] = useState('')
  const [turns, setTurns] = useState<Turn[]>([])
  const [seeded, setSeeded] = useState(false)
  const [busy, setBusy] = useState(false)
  const next = useRef(-1)
  const inputId = useId()
  const off = status.data && (!status.data.enabled || !status.data.configured)
    ? (status.data.enabled ? 'not_configured' : 'disabled') : null
  if (!seeded && !history.isPending && !history.isFetching) {
    setSeeded(true)
    setTurns((history.data ?? []).map((message) => ({
      id: message.id, mode: message.result.mode, prompt: message.prompt, createdAt: message.createdAt, result: message.result,
    })))
  }

  const ask = async (prompt: string, askMode: CurateMode, replace?: number) => {
    const trimmed = prompt.trim()
    if (!trimmed || busy || !seeded) return
    const id = replace ?? next.current--
    const turn: Turn = { id, mode: askMode, prompt: trimmed, createdAt: new Date().toISOString() }
    setTurns((previous) => [turn, ...previous.filter((item) => item.id !== id)].slice(0, 40))
    setBusy(true)
    let done: Turn
    try {
      done = { ...turn, result: await curate(trimmed, askMode) }
    } catch (error) {
      done = { ...turn, failed: error instanceof ApiError ? '잠시 뒤에 다시 해 주세요.' : '앱 서버에 연결할 수 없어요.' }
    }
    setTurns((previous) => previous.map((item) => item.id === id ? done : item))
    setBusy(false)
    if (done.result) void client.invalidateQueries({ queryKey: aiMessagesQuery.queryKey })
    if (done.result?.state === 'disabled' || done.result?.state === 'not_configured') void status.refetch()
  }
  const submit = (event: FormEvent) => {
    event.preventDefault()
    const value = text
    setText('')
    void ask(value, mode)
  }

  const [latest, ...older] = turns
  const answer = (turn: Turn) => <Answer turn={turn} retry={() => void ask(turn.prompt, turn.mode, turn.id)} discover={() => setMode('discover')} />

  return <div className="shell curator-page">
    <p className="eyebrow"><Sparkles size={14} aria-hidden="true" /> AI 큐레이터</p>
    <h1>뭘 볼까?</h1>
    <div className="type-nav curator-modes" role="group" aria-label="추천 범위">
      {modes.map((item) => <button key={item.value} type="button" aria-pressed={mode === item.value} onClick={() => setMode(item.value)}>{item.label}</button>)}
    </div>
    <p className="curator-lead">{mode === 'wishlist' ? '찜해 둔 작품 중에서만 골라요.' : '보관함에 없는 영화·드라마를 찾아 실제로 있는 것만 보여 줘요.'}</p>
    {history.isError && <p className="curator-hint" role="status">이전 대화를 불러오지 못했어요.</p>}
    {off ? <SettingsNote state={off} /> : !seeded ? <p className="curator-hint" role="status">대화를 불러오는 중…</p> : <>
      <div className="curator-chips" role="group" aria-label="예시 질문">
        {examples[mode].map((example) => <button key={example} type="button" className="curator-chip" disabled={busy}
          onClick={() => void ask(example, mode)}>{example}</button>)}
      </div>
      <form className="curator-form" onSubmit={submit}>
        <label htmlFor={inputId} className="sr-only">질문</label>
        <input id={inputId} type="text" value={text} maxLength={maxPrompt} autoComplete="off"
          placeholder={mode === 'wishlist' ? '예: 오늘 머리 쓰기 싫어, 짧게 볼 거' : '예: 인터스텔라 같은 영화'}
          onChange={(event) => setText(event.target.value.replace(/[\r\n]/g, ' '))} />
        <button type="submit" className="button curator-send" disabled={busy || !text.trim()} aria-busy={busy || undefined}>
          <Send size={16} aria-hidden="true" />{busy ? '고르는 중…' : '묻기'}
        </button>
      </form>
    </>}
    {latest && <section className="curator-turns" aria-label="최근 추천" aria-busy={busy || undefined}>
      <article key={latest.id} className="curator-turn">
        <p className="curator-question"><span className="curator-mode">{modeLabel(latest.mode)}</span>{latest.prompt}</p>
        {answer(latest)}
      </article>
    </section>}
    {older.length > 0 && <section className="curator-history" aria-label="이전 대화">
      <h2>이전 대화</h2>
      {older.map((turn) => <details key={turn.id} className="curator-history-turn">
        <summary>
          <span className="curator-mode">{modeLabel(turn.mode)}</span>{turn.prompt}
          <time dateTime={turn.createdAt}>{historyTime.format(new Date(turn.createdAt))}</time>
        </summary>
        {answer(turn)}
      </details>)}
    </section>}
    {turns.length > 0 && <p className="curator-foot">최근 대화가 이 서버에 남아요.</p>}
  </div>
}
