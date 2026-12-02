import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { Bookmark, Check, Ellipsis, Pencil, Play, Plus, RefreshCw, Star, Trash2, X } from 'lucide-react'
import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import type { FormEvent, KeyboardEvent, PointerEvent, ReactNode, RefObject } from 'react'
import { ApiError, addRound, deleteWork, patchRound, refreshMetadata, registerWork, requestKey, roundsQuery, workQuery, worksQuery } from './api'
import type { Round, SearchItem, WatchProviders } from './api'
import { AISummaryBlock } from './ai-summary'
import { ArtLayer, Artwork, artworkColor } from './artwork'
import { catalogPosterUrl } from './catalog-preview'
import { useEditWork } from './entry-saves'
import { statusLabel, statuses, workLabels, youtubeMeta } from './library'
import type { Status, Work, WorkType } from './library'
import { PlatformMark, platformNames, usePlatforms } from './platforms'
import { useDismiss } from './popover'

const statusIcons = { wishlist: Bookmark, in_progress: Play, done: Check, dropped: X }

// Icon row (V2, chosen after review): bookmark, play, check, close with a small label; the current one is amber.
function StatusControl({ type, current, busy, change }: {
  type: WorkType; current?: Status; busy?: boolean; change: (status: Status) => void
}) {
  return <div className="status-control" role="group" aria-label="상태" aria-busy={busy || undefined}>
    {statuses.map((status) => {
      const Icon = statusIcons[status]
      return <button key={status} type="button" aria-pressed={current === status} disabled={busy} onClick={() => change(status)}>
        <Icon size={17} aria-hidden="true" />{statusLabel(type, status)}
      </button>
    })}
  </div>
}

type Rating = Work['rating']

export function Stars({ rating, change }: { rating: Rating; change: (next: (current: Rating) => Rating) => void }) {
  const [preview, setPreview] = useState<number | null>(null)
  const drag = useRef<number | null>(null)
  const shown = preview ?? rating ?? 0
  const label = (value: number) => value ? `${(value / 2).toFixed(1)}점` : '별점 없음'
  const fromPointer = (event: PointerEvent<HTMLDivElement>) => {
    const bounds = event.currentTarget.getBoundingClientRect()
    return Math.min(10, Math.max(1, Math.ceil(10 * (event.clientX - bounds.left) / bounds.width)))
  }
  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    const { key } = event
    const absolute = /^[1-5]$/.test(key) ? Number(key) * 2 : key === 'End' ? 10 : undefined
    const delta = key === 'ArrowRight' || key === 'ArrowUp' ? 1 : key === 'ArrowLeft' || key === 'ArrowDown' ? -1 : 0
    const clear = key === 'Home' || key === 'Delete' || key === 'Backspace'
    if (absolute === undefined && !delta && !clear) return
    event.preventDefault()
    setPreview(null)
    change((current) => clear ? null : absolute ?? (Math.max(0, Math.min(10, (current ?? 0) + delta)) || null))
  }
  return <div className="stars-row">
    <div className="stars" role="slider" tabIndex={0} aria-label="별점" aria-valuemin={0} aria-valuemax={5}
      aria-valuenow={(rating ?? 0) / 2} aria-valuetext={label(rating ?? 0)} aria-keyshortcuts="1 2 3 4 5 ArrowLeft ArrowRight" onKeyDown={onKeyDown}
      onPointerDown={(event) => {
        if (event.button !== 0 || !event.isPrimary) return
        drag.current = event.pointerId
        event.currentTarget.focus({ preventScroll: true })
        event.currentTarget.setPointerCapture(event.pointerId)
        setPreview(fromPointer(event))
      }}
      onPointerMove={(event) => {
        if (drag.current === event.pointerId || (drag.current === null && event.pointerType === 'mouse')) setPreview(fromPointer(event))
      }}
      onPointerUp={(event) => {
        if (drag.current !== event.pointerId) return
        const next = fromPointer(event)
        drag.current = null
        setPreview(null)
        change((current) => next === current ? null : next)
      }}
      onLostPointerCapture={() => { drag.current = null; setPreview(null) }}
      onPointerLeave={() => { if (drag.current === null) setPreview(null) }}>
      {[0, 1, 2, 3, 4].map((index) => <span className="star-unit" key={index} aria-hidden="true">
        <Star fill="currentColor" />
        <Star className="star-fill" fill="currentColor" style={{ clipPath: `inset(0 ${100 - Math.max(0, Math.min(2, shown - index * 2)) * 50}% 0 0)` }} />
      </span>)}
    </div>
    {shown > 0 && <span className="star-value" aria-hidden="true">{(shown / 2).toFixed(1)}</span>}
  </div>
}

function Plot({ description }: { description: string }) {
  const [expanded, setExpanded] = useState(false)
  const [overflow, setOverflow] = useState(false)
  const ref = useRef<HTMLParagraphElement>(null)
  useLayoutEffect(() => {
    const paragraph = ref.current
    if (!paragraph || expanded) return
    const update = () => setOverflow(paragraph.scrollHeight > paragraph.clientHeight + 1)
    const observer = new ResizeObserver(update)
    update()
    observer.observe(paragraph)
    return () => observer.disconnect()
  }, [expanded])
  return <div className="plot">
    <p id="work-plot" ref={ref} className={expanded ? '' : 'clamped'}>{description}</p>
    {(overflow || expanded) && <button type="button" aria-controls="work-plot" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
      {expanded ? '접기' : '더보기'}
    </button>}
  </div>
}

function displayDate(date: string) {
  return date.replaceAll('-', '.')
}

function ReviewInput({ review, change }: { review: string | null; change: (review: string | null) => void }) {
  const [value, setValue] = useState(review ?? '')
  const [seenReview, setSeenReview] = useState(review)
  if (seenReview !== review) {
    setSeenReview(review)
    setValue(review ?? '')
  }
  return <input type="text" className="review" aria-label="한줄평" placeholder="한 줄 남기기…" maxLength={1000} value={value}
    onChange={(event) => {
      const next = event.currentTarget.value
      // Controlled text must update synchronously, before Query notifies its observers.
      setValue(next)
      change(next || null)
    }} />
}

function PlatformPicker({ platform, available, change }: {
  platform: string | null; available: ReadonlySet<string>; change: (platform: string | null) => void
}) {
  const choices = usePlatforms()
  const noteId = useId()
  // A value typed in before the list was fixed stays visible and can be cleared, never edited.
  const other = platform !== null && !choices.some((choice) => choice.name === platform)
  return <div className="platforms" role="group" aria-label="어디서 봤나요">
    {choices.map((choice) => {
      const offered = available.has(choice.key)
      return <button key={choice.key} type="button" aria-pressed={platform === choice.name} data-available={offered || undefined}
        aria-describedby={offered ? noteId : undefined} onClick={() => change(platform === choice.name ? null : choice.name)}>
        <PlatformMark logoUrl={choice.logoUrl} theater={choice.theater} />{choice.name}
      </button>
    })}
    {other && <button type="button" aria-pressed="true" onClick={() => change(null)}>{platform}</button>}
    {available.size > 0 && <span id={noteId} hidden>볼 수 있는 곳</span>}
  </div>
}

function WatchSection({ watch }: { watch: WatchProviders }) {
  const day = displayDate(watch.fetchedAt.slice(0, 10))
  return <section className="watch" aria-labelledby="watch-title">
    <h2 id="watch-title">볼 수 있는 곳</h2>
    {watch.items.length
      ? <ul className="watch-list">{watch.items.map((item) => <li key={item.key}>
        <PlatformMark logoUrl={item.logoUrl} />{item.name}
      </li>)}</ul>
      : <p className="watch-note">정액제로 볼 수 있는 곳이 없어요.</p>}
    <p className="watch-source">{watch.scope === 'series' && '시리즈 기준 · '}{day} 확인 · JustWatch 제공</p>
  </section>
}

function EntryDate({ label, value, change }: { label: string; value: string | null; change: (date: string | null) => void }) {
  return <div className="entry-date">
    <label>{label} <input type="date" min="0001-01-01" max="9999-12-31" value={value ?? ''} onChange={(event) => {
      if (event.currentTarget.validity.valid) change(event.currentTarget.value || null)
    }} /></label>
    {value && <button type="button" aria-label={`${label} 지우기`} onClick={() => change(null)}>지우기</button>}
  </div>
}

function localToday() {
  const now = new Date()
  return `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, '0')}-${String(now.getDate()).padStart(2, '0')}`
}

type RoundValues = { finishedAt: string; rating: number | null; platform: string | null }

function RoundForm({ title, initial, withPlatform, save, close }: {
  title: string; initial: RoundValues; withPlatform: boolean; save: (values: RoundValues) => Promise<void>; close: () => void
}) {
  const [values, setValues] = useState(initial)
  const [state, setState] = useState<'idle' | 'busy' | 'failed'>('idle')
  // An older free-text value is kept as its own option until the user picks another.
  const kept = initial.platform !== null && !platformNames.includes(initial.platform) ? initial.platform : null
  const submit = async (event: FormEvent) => {
    event.preventDefault()
    if (state === 'busy' || !values.finishedAt) return
    setState('busy')
    try {
      await save(values)
    } catch {
      setState('failed')
    }
  }
  return <form className="round-form" aria-label={title} onSubmit={(event) => void submit(event)}
    onKeyDown={(event) => { if (event.key === 'Escape' && state !== 'busy') { event.stopPropagation(); close() } }}>
    <p className="round-form-title">{title}</p>
    <div className="round-fields">
      <label className="entry-date">완료일 <input type="date" required autoFocus min="0001-01-01" max="9999-12-31" value={values.finishedAt}
        onChange={(event) => setValues({ ...values, finishedAt: event.currentTarget.value })} /></label>
      <Stars rating={values.rating} change={(next) => setValues((current) => ({ ...current, rating: next(current.rating) }))} />
      {withPlatform && <label className="round-platform">어디서
        <select value={values.platform ?? ''} onChange={(event) => setValues({ ...values, platform: event.currentTarget.value || null })}>
          <option value="">선택 안 함</option>
          {platformNames.map((name) => <option key={name} value={name}>{name}</option>)}
          {kept && <option value={kept}>{kept}</option>}
        </select>
      </label>}
    </div>
    {state === 'failed' && <p className="round-error" role="alert">저장하지 못했어요. 다시 시도해 주세요.</p>}
    <div className="round-actions">
      <button type="submit" className="round-save" disabled={state === 'busy' || !values.finishedAt}>
        {state === 'busy' ? '저장 중…' : state === 'failed' ? '다시 시도' : '저장'}
      </button>
      <button type="button" disabled={state === 'busy'} onClick={close}>취소</button>
    </div>
  </form>
}

function RoundRow({ round, edit }: { round: Pick<Round, 'number' | 'finishedAt' | 'rating' | 'platform'>; edit?: () => void }) {
  return <li className="round">
    <span className="round-no">{round.number}회차</span>
    {round.finishedAt && <span className="round-date">{displayDate(round.finishedAt)}</span>}
    {round.rating !== null && <span className="round-rating" aria-label={`별점 ${(round.rating / 2).toFixed(1)}점`}>
      <Star size={14} fill="currentColor" aria-hidden="true" />{(round.rating / 2).toFixed(1)}
    </span>}
    {round.platform && <span className="round-where">{round.platform}</span>}
    {edit && <button type="button" className="round-edit" aria-label={`${round.number}회차 고치기`} onClick={edit}>
      <Pencil size={14} aria-hidden="true" />고치기
    </button>}
  </li>
}

function Rounds({ work }: { work: Work }) {
  const client = useQueryClient()
  const query = useQuery(roundsQuery(work.id))
  const [form, setForm] = useState<{ number: number | null; requestId: string } | null>(null)
  const addButton = useRef<HTMLButtonElement>(null)
  const withPlatform = work.type === 'movie' || work.type === 'tv'
  const rounds = query.data ?? []
  // Round 1 mirrors the entry, so show the entry's (optimistic) values for it.
  const hasFirst = rounds.some((round) => round.number === 1) || work.finishedAt !== null || work.rating !== null || work.status === 'done'
  const later = rounds.filter((round) => round.number > 1)
  const close = () => {
    setForm(null)
    window.setTimeout(() => addButton.current?.focus())
  }
  const save = async (values: RoundValues) => {
    if (!form) return
    const next = form.number === null
      ? await addRound(work.id, { ...values, rating: values.rating ?? undefined, platform: values.platform ?? undefined, requestId: form.requestId })
      : await patchRound(work.id, form.number, values)
    await client.cancelQueries({ queryKey: roundsQuery(work.id).queryKey })
    client.setQueryData(roundsQuery(work.id).queryKey, next)
    void client.invalidateQueries({ queryKey: worksQuery.queryKey })
    close()
  }
  const editing = form?.number != null ? later.find((round) => round.number === form.number) : undefined
  return <section className="rounds" aria-labelledby="rounds-title">
    <h2 id="rounds-title">회차 기록</h2>
    {query.isPending ? <p className="rounds-note">회차를 불러오는 중…</p>
      : query.isError ? <p className="rounds-note" role="alert">회차를 불러오지 못했어요. <button type="button" className="rounds-retry" onClick={() => void query.refetch()}>다시 시도</button></p>
      : !hasFirst ? <p className="rounds-note">아직 1회차가 없어요. 위에서 별점이나 완료일을 남기면 1회차가 돼요.</p>
      : <ol className="round-list">
        <RoundRow round={{ number: 1, finishedAt: work.finishedAt, rating: work.rating, platform: work.platform }} />
        {later.map((round) => <RoundRow key={round.number} round={round}
          edit={form ? undefined : () => setForm({ number: round.number, requestId: '' })} />)}
      </ol>}
    {form && (form.number === null || editing)
      ? <RoundForm key={`${form.number ?? 'new'}-${form.requestId}`} withPlatform={withPlatform} save={save} close={close}
        title={form.number === null ? `${(rounds.at(-1)?.number ?? 1) + 1}회차 남기기` : `${form.number}회차 고치기`}
        initial={editing
          ? { finishedAt: editing.finishedAt ?? '', rating: editing.rating, platform: editing.platform }
          : { finishedAt: localToday(), rating: null, platform: null }} />
      : query.isSuccess && hasFirst && <button type="button" ref={addButton} className="round-add"
        onClick={() => setForm({ number: null, requestId: requestKey() })}><Plus size={15} aria-hidden="true" />새 회차</button>}
  </section>
}

// ⋯ menu for rarely used actions. Opening it focuses its first item. Closing follows the shared
// popover rules (useDismiss): Esc returns focus to the trigger; a tap outside or Tab just closes.
function DetailMenu({ trigger, onDelete, onRefresh }: { trigger: RefObject<HTMLButtonElement | null>; onDelete: () => void; onRefresh?: () => void }) {
  const [open, setOpen] = useState(false)
  const root = useRef<HTMLDivElement>(null)
  const menu = useRef<HTMLDivElement>(null)
  const menuId = useId()
  useDismiss(open, () => setOpen(false), root, trigger)
  useEffect(() => {
    if (open) menu.current?.querySelector<HTMLElement>('[role="menuitem"]')?.focus()
  }, [open])
  const onMenuKey = (event: KeyboardEvent<HTMLDivElement>) => {
    const items = [...(menu.current?.querySelectorAll<HTMLElement>('[role="menuitem"]') ?? [])]
    const index = items.findIndex((item) => item === document.activeElement)
    const move = { ArrowDown: index + 1, ArrowUp: index - 1, Home: 0, End: items.length - 1 }[event.key]
    // Tab is left alone: focus moves on and the focusin rule closes the menu.
    if (move !== undefined && items.length) {
      event.preventDefault()
      items[(move + items.length) % items.length]?.focus()
    }
  }
  return <div className="detail-menu" ref={root}>
    <button type="button" ref={trigger} className="detail-menu-trigger" aria-label="더보기" aria-haspopup="menu" aria-expanded={open}
      aria-controls={open ? menuId : undefined} onClick={() => setOpen(!open)}
      onKeyDown={(event) => { if (event.key === 'ArrowDown' && !open) { event.preventDefault(); setOpen(true) } }}>
      <Ellipsis size={20} aria-hidden="true" />
    </button>
    {open && <div className="detail-menu-list" role="menu" id={menuId} aria-label="더보기" ref={menu} onKeyDown={onMenuKey}>
      {onRefresh && <button type="button" role="menuitem" tabIndex={-1} onClick={() => { setOpen(false); onRefresh() }}>
        <RefreshCw size={15} aria-hidden="true" />작품 정보 새로 받기
      </button>}
      <button type="button" role="menuitem" tabIndex={-1} className="danger" onClick={() => { setOpen(false); onDelete() }}>
        <Trash2 size={15} aria-hidden="true" />기록 삭제
      </button>
    </div>}
  </div>
}

// Works whose stored provider can be asked again. Manual works (and Aladin, whose API ended) cannot.
export function refreshable(work: Pick<Work, 'type' | 'source'>) {
  switch (work.source) {
    case 'tmdb': return work.type === 'movie' || work.type === 'tv'
    case 'youtube': return work.type === 'youtube'
    case 'kakao': case 'naver': return work.type === 'book'
    default: return false
  }
}

const changedNames: Record<string, string> = {
  title: '제목', originalTitle: '원제', creators: '만든 사람', releaseDate: '공개일', runtimeMin: '러닝타임', episodeCount: '회차 수',
  episodeRuntime: '회당 러닝타임', durationSec: '길이', pageCount: '쪽수', description: '줄거리', url: '출처 링크', genres: '장르', cast: '출연',
}

// Provider metadata only: the record fields (and their unsaved edits) are never replaced.
function metadataOf(work: Work) {
  return {
    title: work.title, originalTitle: work.originalTitle, creators: work.creators, releaseDate: work.releaseDate, runtimeMin: work.runtimeMin,
    episodeCount: work.episodeCount, episodeRuntime: work.episodeRuntime, durationSec: work.durationSec, pageCount: work.pageCount,
    description: work.description, sourceUrl: work.sourceUrl, genres: work.genres, cast: work.cast,
  }
}

type RefreshState = { id: string; step: 'busy' } | { id: string; step: 'done' | 'failed'; text: string }

function refreshFailure(error: unknown) {
  const status = error instanceof ApiError ? error.status : 0
  if (status === 404) return '작품을 찾을 수 없어요.'
  if (status === 422) return '이 작품은 새로 받을 수 없어요.'
  if (status === 503) return '공급자가 아직 연결되지 않았어요. 저장된 정보는 그대로예요.'
  return '작품 정보를 받지 못했어요. 저장된 정보는 그대로예요.'
}

// Runs only when the person picks the menu item; one request at a time per work.
function useMetadataRefresh(id: string) {
  const client = useQueryClient()
  const [state, setState] = useState<RefreshState | null>(null)
  const run = async () => {
    if (state?.id === id && state.step === 'busy') return
    setState({ id, step: 'busy' })
    try {
      const result = await refreshMetadata(id)
      const meta = metadataOf(result.work)
      client.setQueryData(workQuery(id).queryKey, (prev) => prev && { ...prev, ...meta })
      client.setQueryData(worksQuery.queryKey, (list) => list?.map((item) => item.id === id ? { ...item, ...meta } : item))
      const names = result.changed.map((key) => changedNames[key]).filter(Boolean)
      const text = names.length
        ? `새로 받았어요: ${names.join(', ')}${result.artworkQueued ? ' 이미지도 받는 중이에요.' : ''}`
        : result.artworkQueued ? '이미지를 받는 중이에요.' : '새로 받을 정보가 없었어요.'
      setState({ id, step: 'done', text })
    } catch (error) {
      setState({ id, step: 'failed', text: refreshFailure(error) })
    }
  }
  return { state: state?.id === id ? state : null, run, clear: () => setState(null) }
}

function RefreshNote({ state, clear }: { state: RefreshState; clear: () => void }) {
  if (state.step === 'busy') return <p className="refresh-note" role="status">작품 정보를 받는 중…</p>
  return <p className={`refresh-note${state.step === 'failed' ? ' failed' : ''}`} role={state.step === 'failed' ? 'alert' : 'status'}>
    <span>{state.text}</span>
    <button type="button" aria-label="알림 닫기" onClick={clear}><X size={15} aria-hidden="true" /></button>
  </p>
}

// The delete confirmation. It opens with focus on 취소, so a held or repeated
// Enter from the menu can never confirm by itself.
function DeleteConfirm({ work, close }: { work: Work; close: () => void }) {
  const [step, setStep] = useState<'confirm' | 'busy' | 'failed'>('confirm')
  const cancel = useRef<HTMLButtonElement>(null)
  const client = useQueryClient()
  const navigate = useNavigate()
  useEffect(() => { cancel.current?.focus() }, [])
  const remove = async () => {
    setStep('busy')
    try {
      await deleteWork(work.id)
    } catch {
      setStep('failed')
      return
    }
    await client.cancelQueries({ queryKey: worksQuery.queryKey })
    client.setQueryData(worksQuery.queryKey, (list) => list?.filter((item) => item.id !== work.id))
    client.removeQueries({ queryKey: workQuery(work.id).queryKey })
    void client.invalidateQueries({ queryKey: ['search'] })
    void navigate({ to: '/', replace: true })
  }
  return <div className="delete-work" role="group" aria-label="기록 삭제 확인"
    onKeyDown={(event) => { if (event.key === 'Escape' && step !== 'busy') { event.stopPropagation(); close() } }}>
    <span role={step === 'failed' ? 'alert' : undefined}>{step === 'failed' ? '삭제하지 못했어요. 다시 시도할까요?' : `‘${work.title}’ 기록을 지울까요? 되돌릴 수 없어요.`}</span>
    <button type="button" className="danger" disabled={step === 'busy'} onClick={() => void remove()}>삭제</button>
    <button type="button" ref={cancel} disabled={step === 'busy'} onClick={close}>취소</button>
  </div>
}

type DetailWork = Pick<Work, 'type' | 'title' | 'originalTitle' | 'releaseDate' | 'creators' | 'cast' | 'genres'
  | 'description' | 'runtimeMin' | 'episodeCount' | 'episodeRuntime' | 'pageCount' | 'durationSec' | 'videoId'
  | 'posterUrl' | 'backdropUrl'> & { color?: string }

function DetailLayout({ work, artwork, menu, notice, children, afterPlot }: {
  work: DetailWork; artwork?: string; menu?: ReactNode; notice?: ReactNode; children?: ReactNode; afterPlot?: ReactNode
}) {
  const [playing, setPlaying] = useState(false)
  const video = work.type === 'youtube'
  const screenWork = work.type === 'movie' || work.type === 'tv'
  const videoId = work.videoId && /^[\w-]{11}$/.test(work.videoId) ? work.videoId : null
  const creator = work.creators.join(', ')
  const minutes = work.runtimeMin
  const runtime = minutes ? [minutes >= 60 ? `${Math.floor(minutes / 60)}시간` : '', minutes % 60 ? `${minutes % 60}분` : ''].filter(Boolean).join(' ') : ''
  const metadata = video
    ? [youtubeMeta(work), work.releaseDate && displayDate(work.releaseDate)]
    : [work.originalTitle, work.releaseDate?.slice(0, 4), runtime, work.episodeCount && `${work.episodeCount}회`, work.episodeRuntime && `회당 ${work.episodeRuntime}분`, work.pageCount && `${work.pageCount}쪽`]
  return <article className={`detail-page${video ? ' detail-video' : ''}`} style={artworkColor(work)}>
    <div className="detail-backdrop" aria-hidden="true"><ArtLayer url={work.backdropUrl || work.posterUrl} className="detail-blur" eager /></div>
    <div className="shell detail-inner">
      <div className="detail-art">
        {playing && videoId ? <iframe className="video-player" title={`${work.title} 재생`} allow="autoplay; encrypted-media; fullscreen; picture-in-picture"
          referrerPolicy="strict-origin-when-cross-origin" src={`https://www.youtube-nocookie.com/embed/${videoId}?autoplay=1`} allowFullScreen />
          : <Artwork work={work} shape={video ? 'video' : 'poster'} name={artwork} eager>
            {video && videoId && <button type="button" className="play-trigger" aria-label="영상 재생" onClick={() => setPlaying(true)}>
              <span><Play size={24} fill="currentColor" aria-hidden="true" /></span>
            </button>}
          </Artwork>}
      </div>
      <div className="detail-heading">
        <div className="detail-top">
          <p className="eyebrow">{workLabels[work.type]}</p>
          {menu}
        </div>
        <h1>{work.title}</h1>
        {metadata.some(Boolean) && <p className="detail-meta">{metadata.filter(Boolean).join(' · ')}</p>}
        {!video && creator && <p className="detail-meta">{creator}</p>}
        {screenWork && !!work.cast?.length && <p className="detail-meta detail-cast">출연 {work.cast.join(', ')}</p>}
        {notice}
      </div>
      <div className="detail-body">
        {children}
        {work.description && <Plot description={work.description} />}
        {!!work.genres?.length && <ul className="genres" aria-label="장르">{work.genres.map((genre) => <li key={genre}>{genre}</li>)}</ul>}
        {afterPlot}
      </div>
    </div>
  </article>
}

export function CatalogDetails({ item }: { item: SearchItem & Pick<Work, 'cast' | 'genres'> }) {
  const client = useQueryClient()
  const navigate = useNavigate()
  const { type, source, sourceId } = item
  const registration = useMutation({
    mutationFn: (status: Status) => registerWork({ type, source, sourceId, status }),
    onSuccess: ({ work }) => {
      client.setQueryData(workQuery(work.id).queryKey, work)
      void client.invalidateQueries({ queryKey: worksQuery.queryKey })
      void client.invalidateQueries({ queryKey: ['search'] })
    },
  })
  const change = (status: Status) => registration.mutate(status, {
    onSuccess: ({ work }) => void navigate({
      to: '/works/$id', params: { id: work.id }, replace: true, resetScroll: false,
      state: ({ fromApp }) => ({ fromApp }),
    }),
  })
  return <DetailLayout work={{ ...item, posterUrl: catalogPosterUrl(item), videoId: type === 'youtube' ? sourceId : undefined }}>
    <StatusControl type={type} current={registration.isPending ? registration.variables : undefined} busy={registration.isPending} change={change} />
    {registration.isError && <div className="save-error"><p role="alert">저장하지 못했어요. 다시 눌러 주세요.</p></div>}
  </DetailLayout>
}

export function WorkDetails({ work, artwork }: { work: Work; artwork?: string }) {
  const [deleting, setDeleting] = useState<string | null>(null)
  const menuTrigger = useRef<HTMLButtonElement>(null)
  const available = new Set(work.watchProviders?.items.map((item) => item.key))
  const update = useEditWork(work.id)
  const refresh = useMetadataRefresh(work.id)
  const screenWork = work.type === 'movie' || work.type === 'tv'

  return <DetailLayout work={work} artwork={artwork}
    menu={<DetailMenu trigger={menuTrigger} onDelete={() => setDeleting(work.id)}
      onRefresh={refreshable(work) ? () => void refresh.run() : undefined} />}
    notice={<>
      {refresh.state && <RefreshNote state={refresh.state} clear={refresh.clear} />}
      {deleting === work.id && <DeleteConfirm key={work.id} work={work} close={() => { setDeleting(null); menuTrigger.current?.focus() }} />}
    </>}
    afterPlot={screenWork && work.watchProviders && <WatchSection watch={work.watchProviders} />}>
    <Stars rating={work.rating} change={(next) => update((current) => ({ rating: next(current.rating) }))} />
    <StatusControl type={work.type} current={work.status} change={(status) => update({ status })} />
    <ReviewInput review={work.review} change={(review) => update({ review })} />
    {screenWork && <PlatformPicker platform={work.platform} available={available} change={(platform) => update({ platform })} />}
    <div className="entry-dates">
      <EntryDate label="시작일" value={work.startedAt} change={(startedAt) => update({ startedAt })} />
      <EntryDate label="완료일" value={work.finishedAt} change={(finishedAt) => update({ finishedAt })} />
    </div>
    <Rounds work={work} />
    {work.type === 'youtube' && <AISummaryBlock workId={work.id} />}
  </DetailLayout>
}
