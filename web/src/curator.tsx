import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate, useRouter, useRouterState } from '@tanstack/react-router'
import { BorderBeam } from 'border-beam'
import { ArrowUp, Clock, RotateCw, Sparkles, X } from 'lucide-react'
import { useEffect, useId, useRef, useState, useSyncExternalStore } from 'react'
import { flushSync } from 'react-dom'
import type { FormEvent, KeyboardEvent, ReactNode, SyntheticEvent } from 'react'
import { aiMessagesQuery, aiStatusQuery, aiSuggestionsQuery, ApiError, curate, deleteAIMessage, worksQuery } from './api'
import type { AIMessage, CurateResult, SearchItem, Work } from './api'
import { ArtLayer, Artwork, artworkColor } from './artwork'
import { DiscoverPoster } from './catalog-preview'
import { duration, workLabels } from './library'
import { lockBodyScroll } from './modal'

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

const maxPrompt = 300
// The light belongs to the AI and appears only on the question box (SPEC §7.1 exception).
const beam = { colorVariant: 'colorful', strength: 1, theme: 'dark', borderRadius: 16 } as const

interface Turn {
  prompt: string
  result?: CurateResult
  failed?: string
  // Waiting for a fresh answer to a question that was already answered (다시 추천).
  again?: boolean
}

// An answer belongs to the history entry it arrived in: back/forward to that entry draws it
// again (ask → card → back is the usual path), while a new entry starts empty.
declare module '@tanstack/react-router' {
  interface HistoryState { curator?: { prompt: string; result: CurateResult } }
}

// History state outlives deploys and the router does not check it, so read it defensively.
function savedTurn(value: unknown): Turn | null {
  if (typeof value !== 'object' || value === null || !('prompt' in value) || !('result' in value)) return null
  const { prompt, result } = value
  if (typeof prompt !== 'string' || typeof result !== 'object' || result === null) return null
  if (!('state' in result) || result.state !== 'ok' || !('picks' in result) || !Array.isArray(result.picks)
    || !('finds' in result) || !Array.isArray(result.finds)) return null
  return { prompt, result: result as CurateResult }
}

// One list in the order the server chose: wishlist picks and new finds share one rank sequence.
type Entry =
  | { kind: 'pick'; key: string; rank: number; reason: string; work: Work }
  | { kind: 'find'; key: string; rank: number; reason: string; item: SearchItem }

function ranked(result: CurateResult): Entry[] {
  if (result.state !== 'ok') return []
  return [
    ...result.picks.map((pick): Entry => ({ kind: 'pick', key: `w:${pick.work.id}`, rank: pick.rank, reason: pick.reason, work: pick.work })),
    ...result.finds.map((find): Entry => ({
      kind: 'find', key: `c:${find.item.source}:${find.item.sourceId}`, rank: find.rank, reason: find.reason, item: find.item,
    })),
  ].sort((a, b) => a.rank - b.rank)
}

const motionQuery = '(prefers-reduced-motion: reduce)'
const motionMedia = () => typeof window.matchMedia === 'function' ? window.matchMedia(motionQuery) : null
function subscribeMotion(change: () => void) {
  const media = motionMedia()
  media?.addEventListener('change', change)
  return () => media?.removeEventListener('change', change)
}
// border-beam skips only its pulse on reduced motion; the rotating beam is CSS, so both are gated here.
function useReducedMotion() {
  return useSyncExternalStore(subscribeMotion, () => motionMedia()?.matches === true, () => false)
}

function minutesLabel(minutes: number) {
  return minutes < 60 ? `${minutes}분` : `${Math.floor(minutes / 60)}시간${minutes % 60 ? ` ${minutes % 60}분` : ''}`
}

function workMeta(work: Work) {
  const time = work.type === 'movie' && work.runtimeMin ? minutesLabel(work.runtimeMin)
    : work.type === 'tv' && work.episodeRuntime ? `회당 ${minutesLabel(work.episodeRuntime)}`
      : work.type === 'youtube' && work.durationSec ? duration(work.durationSec)
        : work.type === 'book' && work.pageCount ? `${work.pageCount}쪽` : null
  return [workLabels[work.type], time].filter(Boolean).join(' · ')
}

function itemMeta(item: SearchItem) {
  const detail = item.type === 'youtube' ? item.durationSec ? duration(item.durationSec) : null : item.releaseDate?.slice(0, 4)
  return [workLabels[item.type], detail].filter(Boolean).join(' · ')
}

const entryTitle = (entry: Entry) => entry.kind === 'pick' ? entry.work.title : entry.item.title
const entryMeta = (entry: Entry) => entry.kind === 'pick' ? workMeta(entry.work) : itemMeta(entry.item)

// Only wishlist answers (older history) explain relaxed conditions. In auto mode relaxing
// is how the server gathers wishlist candidates, so the note would misread an all-new answer.
function relaxedNote(result: CurateResult) {
  if (result.mode !== 'wishlist') return null
  const relaxed = result.filter?.relaxed ?? []
  if (!relaxed.length) return null
  const parts = relaxed.map((value) => value === 'runtime' ? '시간' : '유형')
  return `맞는 찜이 적어서 ${parts.join('·')} 조건을 풀었어요.`
}

// A 2:3 frame for any work. YouTube thumbnails sit uncut on a blur of themselves, as book
// covers already do in Artwork (SPEC §7.3).
function WorkPoster({ work }: { work: Work }) {
  if (work.type !== 'youtube') return <Artwork work={work} shape="poster" />
  return <div className="artwork poster" style={artworkColor(work)}>
    <ArtLayer url={work.posterUrl} className="blur-fill" />
    <ArtLayer url={work.posterUrl} className="curator-fit" />
  </div>
}

function EntryArt({ entry }: { entry: Entry }) {
  return <span className="curator-art">{entry.kind === 'pick' ? <WorkPoster work={entry.work} /> : <DiscoverPoster item={entry.item} />}</span>
}

function EntryLink({ entry, className, children }: { entry: Entry; className: string; children: ReactNode }) {
  return entry.kind === 'pick'
    ? <Link to="/works/$id" params={{ id: entry.work.id }} state={{ fromApp: true }} className={className}>{children}</Link>
    : <Link to="/catalog/$type/$source/$sourceId" params={{ type: entry.item.type, source: entry.item.source, sourceId: entry.item.sourceId }}
      state={{ fromApp: true }} className={className}>{children}</Link>
}

const NewMark = ({ entry }: { entry: Entry }) => entry.kind === 'find' ? <span className="curator-new">새 작품</span> : null

function Card({ entry }: { entry: Entry }) {
  return <li>
    <EntryLink entry={entry} className="curator-card">
      <EntryArt entry={entry} />
      <span className="curator-body">
        <span className="curator-title">{entryTitle(entry)}<NewMark entry={entry} /></span>
        <span className="curator-meta">{entryMeta(entry)}</span>
        <span className="curator-why">{entry.reason}</span>
      </span>
    </EntryLink>
  </li>
}

function Skeleton() {
  return <ul className="curator-cards" aria-hidden="true">
    {[0, 1, 2, 3, 4].map((index) => <li key={index} className="curator-card">
      <span className="curator-sk curator-sk-art" />
      <span className="curator-body"><span className="curator-sk curator-sk-line" /><span className="curator-sk curator-sk-short" /></span>
    </li>)}
  </ul>
}

function SettingsNote({ state }: { state: 'disabled' | 'not_configured' }) {
  return <div className="curator-note" role="status">
    <p>{state === 'disabled' ? 'AI가 꺼져 있어요.' : 'AI 설정이 부족해요.'} 기록은 그대로 쓸 수 있어요.</p>
    <Link to="/settings">설정 보기</Link>
  </div>
}

function Failure({ text, retry }: { text: string; retry: () => void }) {
  return <div className="curator-note error">
    <p role="alert">추천을 받지 못했어요. {text}</p>
    <button type="button" className="button" onClick={retry}>다시 시도</button>
  </div>
}

// 다시 추천 shows on an arrived answer, with cards or with "no match"; failures already have 다시 시도.
function canAskAgain(turn: Turn) {
  if (turn.failed) return false
  if (!turn.result) return turn.again === true
  const result = turn.result
  return result.state === 'ok' && !(result.catalogFailed && ranked(result).length === 0)
}

// The asked sentence shrinks; the button stays on one line at its right end.
function AskedRow({ turn, busy, onAgain }: { turn: Turn; busy: boolean; onAgain: () => void }) {
  return <div className="curator-askrow">
    <p className="curator-asked">{turn.prompt}</p>
    {canAskAgain(turn) && <button type="button" className="curator-redo" disabled={busy} onClick={onAgain}>
      <RotateCw size={14} aria-hidden="true" />다시 추천
    </button>}
  </div>
}

function AnswerBody({ turn, retry }: { turn: Turn; retry: () => void }) {
  const result = turn.result
  if (turn.failed) return <Failure text={turn.failed} retry={retry} />
  if (!result) return <>
    <p className="curator-status" role="status"><Sparkles size={15} fill="currentColor" aria-hidden="true" />고르는 중…</p>
    <Skeleton />
  </>
  switch (result.state) {
    case 'disabled':
    case 'not_configured':
      return <SettingsNote state={result.state} />
    case 'failed':
      return <Failure text={failureText[result.errorKind ?? 'provider'] ?? failureText.provider} retry={retry} />
    case 'empty':
      return <p className="curator-hint" role="status">찜 목록이 비어 있어요. 다르게 물어봐 주세요.</p>
  }
  const entries = ranked(result)
  const relaxed = relaxedNote(result)
  return <>
    {result.message && <p className="curator-message">{result.message}</p>}
    {relaxed && <p className="curator-hint">{relaxed}</p>}
    {entries.length > 0 ? <ul className="curator-cards" aria-label="추천 작품">{entries.map((entry) => <Card key={entry.key} entry={entry} />)}</ul>
      : result.catalogFailed ? <div className="curator-retry">
        <p className="curator-error" role="alert">작품 정보를 확인하지 못했어요. 잠시 뒤에 다시 해 주세요.</p>
        <button type="button" className="button" onClick={retry}>다시 시도</button>
      </div>
        : <p className="curator-hint" role="status">맞는 작품을 찾지 못했어요. 다르게 물어봐 주세요.</p>}
  </>
}

// Shown before the first question of a visit: the wishlist the AI picks from. No new API;
// the library list is already cached by the other pages.
function WishShelf({ works }: { works: Work[] }) {
  const headId = useId()
  const wished = works.filter((work) => work.status === 'wishlist')
  if (!wished.length) return null
  return <section className="curator-shelf" aria-labelledby={headId}>
    <h2 id={headId}>찜해 둔 {wished.length}편</h2>
    <ul className="curator-shelf-row">
      {wished.map((work) => <li key={work.id}>
        <Link to="/works/$id" params={{ id: work.id }} state={{ fromApp: true }} className="curator-shelf-item" aria-label={work.title}>
          <WorkPoster work={work} />
        </Link>
      </li>)}
    </ul>
  </section>
}

const historyTime = new Intl.DateTimeFormat('ko-KR', { month: 'short', day: 'numeric', hour: 'numeric', minute: 'numeric' })

function historyNote(result: CurateResult, count: number) {
  if (result.state === 'failed') return '추천을 받지 못했어요.'
  if (result.state === 'disabled' || result.state === 'not_configured') return 'AI가 쉬고 있었어요.'
  if (result.state === 'empty') return '찜 목록이 비어 있었어요.'
  if (result.message) return result.message
  return count ? '' : '맞는 작품을 찾지 못했어요.'
}

// The delete confirmation of one history item: asking, waiting for the server, or failed.
interface Removal { id: number; phase: 'confirm' | 'busy' | 'error' }

function HistoryItem({ message, open, busy, removal, onToggle, onAgain, onRemove, onConfirm, onKeep }: {
  message: AIMessage; open: boolean; busy: boolean; removal: Removal | null;
  onToggle: () => void; onAgain: () => void; onRemove: () => void; onConfirm: () => void; onKeep: () => void;
}) {
  const bodyId = useId()
  const askId = useId()
  const promptId = useId()
  const removing = removal?.phase === 'busy'
  const [selected, setSelected] = useState(0)
  const entries = ranked(message.result)
  const chosen = entries[selected] ?? entries[0]
  const note = historyNote(message.result, entries.length)
  return <li className={`curator-hitem${open ? ' open' : ''}`}>
    <button type="button" className="curator-hhead" data-head={message.id} aria-expanded={open} aria-controls={open ? bodyId : undefined} onClick={onToggle}>
      <span className="curator-htext">
        <span id={promptId} className="curator-hq">{message.prompt}</span>
        <time dateTime={message.createdAt}>{historyTime.format(new Date(message.createdAt))}</time>
      </span>
      {!open && entries.length > 0 && <span className="curator-trio" aria-hidden="true">
        {entries.slice(0, 3).map((entry) => <EntryArt key={entry.key} entry={entry} />)}
      </span>}
    </button>
    {open && <div id={bodyId} className="curator-hbody">
      {note && <p className="curator-hmsg">{note}</p>}
      {entries.length > 0 && <div className="curator-hposters" role="group" aria-label="그때 추천받은 작품">
        {entries.map((entry, index) => <button key={entry.key} type="button" className="curator-hposter"
          aria-pressed={entry === chosen} aria-label={entryTitle(entry)} onClick={() => setSelected(index)}>
          <EntryArt entry={entry} />
        </button>)}
      </div>}
      {chosen && <div className="curator-hwhy">
        <span className="curator-title"><EntryLink entry={chosen} className="curator-hlink">{entryTitle(chosen)}</EntryLink><NewMark entry={chosen} /></span>
        <span className="curator-meta">{entryMeta(chosen)}</span>
        <p className="curator-why">{chosen.reason}</p>
      </div>}
      {removal ? <div className="curator-hactions" role="group" aria-labelledby={`${promptId} ${askId}`}>
        <span id={askId} className="curator-hconfirm">이 기록을 지울까요?</span>
        <span className="curator-hconfirm-buttons">
          <button type="button" className="curator-yes" data-confirm={message.id} disabled={removing} onClick={onConfirm}>지우기</button>
          <button type="button" className="curator-no" data-keep={message.id} disabled={removing} onClick={onKeep}>취소</button>
        </span>
      </div> : <div className="curator-hactions">
        <button type="button" className="curator-again" disabled={busy} onClick={onAgain}>지금 다시 묻기</button>
        <button type="button" className="curator-del" data-del={message.id} onClick={onRemove}>삭제</button>
      </div>}
      {removal?.phase === 'error' && <p className="curator-error" role="alert">지우지 못했어요. 다시 해 주세요.</p>}
    </div>}
  </li>
}

// Past questions. A side panel on wide screens and a bottom sheet on phones (CSS). The native
// modal dialog keeps focus inside and makes the page behind inert.
function HistoryDrawer({ messages, failed, busy, onClose, onAgain }: {
  messages: AIMessage[] | undefined; failed: boolean; busy: boolean; onClose: () => void; onAgain: (prompt: string) => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const close = useRef<HTMLButtonElement>(null)
  const headId = useId()
  const client = useQueryClient()
  const [open, setOpen] = useState<number | null>(null)
  const [removal, setRemoval] = useState<Removal | null>(null)
  // Where focus goes once the next render has put the element there (a button that is replaced
  // or removed would otherwise drop it on the page behind the drawer).
  const focusNext = useRef<string | null>(null)
  const keepCancel = useRef(false)
  useEffect(() => {
    const selector = focusNext.current
    const target = selector ? dialog.current?.querySelector<HTMLElement>(selector) : null
    if (!target) return
    focusNext.current = null
    target.focus()
  })
  useEffect(() => {
    const element = dialog.current
    if (!element) return
    if (!element.open) {
      if (typeof element.showModal === 'function') element.showModal()
      else element.setAttribute('open', '')
    }
    close.current?.focus()
    // The wheel over a drawer that does not scroll would otherwise move the page behind it.
    const unlock = lockBodyScroll()
    return () => {
      if (element.open) {
        if (typeof element.close === 'function') element.close()
        else element.removeAttribute('open')
      }
      unlock()
    }
  }, [])
  const ask = (id: number) => {
    focusNext.current = `[data-keep="${id}"]`
    setRemoval({ id, phase: 'confirm' })
  }
  const keep = (id: number) => {
    focusNext.current = `[data-del="${id}"]`
    setRemoval(null)
  }
  const remove = async (id: number) => {
    setRemoval({ id, phase: 'busy' })
    try {
      await deleteAIMessage(id)
    } catch {
      focusNext.current = `[data-confirm="${id}"]`
      setRemoval({ id, phase: 'error' })
      return
    }
    // Focus goes to the next entry, then the previous one, then the close button.
    const list = messages ?? []
    const at = list.findIndex((message) => message.id === id)
    const neighbor = list[at + 1] ?? list[at - 1]
    focusNext.current = neighbor ? `[data-head="${neighbor.id}"]` : '[data-close]'
    setRemoval(null)
    setOpen((current) => current === id ? null : current)
    client.setQueryData<AIMessage[]>(aiMessagesQuery.queryKey, (old) => old?.filter((message) => message.id !== id))
    void client.invalidateQueries({ queryKey: aiMessagesQuery.queryKey })
  }
  // Esc backs out of a delete confirmation before it closes the drawer. A request already in
  // flight swallows it.
  const escape = () => {
    if (!removal) return false
    if (removal.phase !== 'busy') keep(removal.id)
    return true
  }
  const onCancel = (event: SyntheticEvent<HTMLDialogElement>) => {
    event.preventDefault()
    if (keepCancel.current || escape()) return
    onClose()
  }
  const onKeyDown = (event: KeyboardEvent<HTMLDialogElement>) => {
    if (event.key === 'Escape') {
      event.preventDefault()
      if (escape()) {
        // A browser may still send the dialog's cancel event for the same key press.
        keepCancel.current = true
        setTimeout(() => { keepCancel.current = false }, 0)
        return
      }
      onClose()
      return
    }
    // A modal dialog still lets Tab leave for the browser UI; wrap around inside instead.
    if (event.key !== 'Tab') return
    const focusable = [...event.currentTarget.querySelectorAll<HTMLElement>('a[href], button:not(:disabled)')]
    const first = focusable[0]
    const last = focusable.at(-1)
    if (!first || !last) return
    const edge = event.shiftKey ? first : last
    if (document.activeElement !== edge) return
    event.preventDefault()
    const wrap = event.shiftKey ? last : first
    wrap.focus()
  }
  return <dialog ref={dialog} className="curator-drawer" aria-labelledby={headId} onCancel={onCancel} onKeyDown={onKeyDown}
    onClick={(event) => { if (event.target === event.currentTarget) onClose() }}>
    <div className="curator-drawer-in">
      <div className="curator-drawer-head">
        <h2 id={headId}>기록</h2>
        <button ref={close} type="button" className="curator-x" data-close aria-label="닫기" onClick={onClose}><X size={18} aria-hidden="true" /></button>
      </div>
      {failed && <p className="curator-hint" role="status">기록을 불러오지 못했어요.</p>}
      {!messages && !failed && <p className="curator-hint" role="status">불러오는 중…</p>}
      {messages && messages.length === 0 && <p className="curator-hint">물어본 질문이 여기에 남아요.</p>}
      {messages && messages.length > 0 && <ul className="curator-hlist">
        {messages.map((message) => <HistoryItem key={message.id} message={message} open={open === message.id} busy={busy}
          removal={removal?.id === message.id ? removal : null}
          onToggle={() => {
            if (removal?.phase === 'busy') return
            setRemoval(null)
            setOpen(open === message.id ? null : message.id)
          }}
          onAgain={() => onAgain(message.prompt)} onRemove={() => ask(message.id)}
          onConfirm={() => void remove(message.id)} onKeep={() => keep(message.id)} />)}
      </ul>}
      <p className="curator-foot">최근 40개까지 이 서버에 남아요.</p>
    </div>
  </dialog>
}

function SuggestionChips({ ready, onFill }: { ready: boolean; onFill: (text: string) => void }) {
  const client = useQueryClient()
  const [suggestions, setSuggestions] = useState<string[]>()
  useEffect(() => {
    if (!ready) return
    let current = true
    // Read once per visit. Focus, cache updates and asking a question cannot change these chips.
    void client.fetchQuery(aiSuggestionsQuery).then((texts) => {
      if (current) setSuggestions(texts)
    }, () => { /* The auth boundary can cancel queries when leaving the protected app. */ })
    return () => { current = false }
  }, [client, ready])
  return <div className="curator-chips" role="group" aria-label="예시 질문">
    {suggestions?.map((text) => <button key={text} type="button" className="curator-chip"
      onClick={() => onFill(text)}>{text}</button>)}
  </div>
}

// The AI curator: one question box, the answer below it. Questions and answers stay on the
// server (newest 40) and are read back only from the 기록 drawer.
export function CuratorPage() {
  const client = useQueryClient()
  const status = useQuery(aiStatusQuery)
  const works = useQuery(worksQuery)
  const history = useQuery(aiMessagesQuery)
  const reduced = useReducedMotion()
  const [text, setText] = useState('')
  const router = useRouter()
  const navigate = useNavigate()
  const entry = useRouterState({ select: (state) => state.location.state.__TSR_key })
  const saved = useRouterState({ select: (state) => state.location.state.curator })
  // A question in flight, or an answer that is not kept in history (failures, AI off).
  const [pending, setPending] = useState<Turn | null>(null)
  const [busy, setBusy] = useState(false)
  const [seenEntry, setSeenEntry] = useState(entry)
  if (entry !== seenEntry) {
    setSeenEntry(entry)
    if (!busy) setPending(null)
  }
  const turn = pending ?? savedTurn(saved)
  const [drawer, setDrawer] = useState(false)
  const drawerButton = useRef<HTMLButtonElement>(null)
  const drawerWasOpen = useRef(false)
  const inputId = useId()
  const field = useRef<HTMLInputElement>(null)
  const off = status.data && (!status.data.enabled || !status.data.configured)
    ? (status.data.enabled ? 'not_configured' : 'disabled') : null

  useEffect(() => {
    if (drawer) drawerWasOpen.current = true
    else if (drawerWasOpen.current) {
      drawerWasOpen.current = false
      drawerButton.current?.focus({ preventScroll: true })
    }
  }, [drawer])

  const ask = async (prompt: string, again = false) => {
    const trimmed = prompt.trim()
    if (!trimmed || busy) return
    const startedIn = router.state.location.state.__TSR_key
    setPending({ prompt: trimmed, again })
    setBusy(true)
    let done: Turn
    try {
      done = { prompt: trimmed, result: await curate(trimmed) }
    } catch (error) {
      done = { prompt: trimmed, failed: error instanceof ApiError ? '잠시 뒤에 다시 해 주세요.' : '앱 서버에 연결할 수 없어요.' }
    }
    const location = router.state.location
    const result = done.result
    if (result?.state === 'ok' && location.pathname === '/curator' && location.state.__TSR_key === startedIn) {
      // Replace keeps the page and its scroll; only the entry's state gains the answer.
      await navigate({ to: '/curator', replace: true, resetScroll: false, viewTransition: false,
        state: (previous) => ({ ...previous, curator: { prompt: trimmed, result } }) })
      setPending(null)
    } else setPending(done)
    setBusy(false)
    if (done.result) void client.invalidateQueries({ queryKey: aiMessagesQuery.queryKey })
    if (done.result?.state === 'disabled' || done.result?.state === 'not_configured') void status.refetch()
  }
  const submit = (event: FormEvent) => {
    event.preventDefault()
    if (busy || !text.trim()) return
    const value = text
    setText('')
    void ask(value)
  }
  // A chip only fills the box: the person may edit the sentence before sending it.
  const fill = (example: string) => {
    flushSync(() => setText(example))
    const input = field.current
    if (!input) return
    input.focus()
    input.setSelectionRange(example.length, example.length)
  }
  const again = (prompt: string) => {
    setDrawer(false)
    void ask(prompt)
  }

  const glow = !reduced
  return <div className="shell curator-page">
    <div className="curator-bar">
      <button ref={drawerButton} type="button" className="curator-history-button" aria-label="추천 기록" aria-haspopup="dialog" onClick={() => setDrawer(true)}>
        <Clock size={15} aria-hidden="true" />기록
      </button>
    </div>
    <div className="curator-hero">
      <p className="eyebrow"><Sparkles size={14} fill="currentColor" aria-hidden="true" />AI 큐레이터</p>
      <h1>뭘 볼까?</h1>
    </div>
    {off ? <SettingsNote state={off} /> : <div className="curator-composer">
      <BorderBeam {...beam} size="pulse-outside" active={glow && turn === null}>
        <BorderBeam {...beam} size="md" active={glow && busy} className="curator-field">
          <form className="curator-form" onSubmit={submit}>
            <label htmlFor={inputId} className="sr-only">질문</label>
            <input ref={field} id={inputId} type="text" value={text} maxLength={maxPrompt} autoComplete="off" placeholder="오늘은 뭘 볼까"
              onChange={(event) => setText(event.target.value.replace(/[\r\n]/g, ' '))} />
            <button type="submit" className="curator-send" aria-label="묻기" disabled={busy} aria-busy={busy || undefined}>
              <ArrowUp size={18} aria-hidden="true" />
            </button>
          </form>
        </BorderBeam>
      </BorderBeam>
      <SuggestionChips ready={!status.isPending} onFill={fill} />
    </div>}
    {turn && !off ? <section className="curator-results" aria-label="추천" aria-busy={busy || undefined}>
      <AskedRow turn={turn} busy={busy} onAgain={() => void ask(turn.prompt, true)} />
      <AnswerBody turn={turn} retry={() => void ask(turn.prompt)} />
    </section> : !turn && <WishShelf works={works.data ?? []} />}
    {drawer && <HistoryDrawer messages={history.data} failed={history.isError} busy={busy}
      onClose={() => setDrawer(false)} onAgain={again} />}
  </div>
}
