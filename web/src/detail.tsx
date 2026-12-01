import { useQuery, useQueryClient } from '@tanstack/react-query'
import { useNavigate } from '@tanstack/react-router'
import { Bookmark, Check, Pencil, Play, Plus, RefreshCw, Star, Trash2, X } from 'lucide-react'
import { createContext, useContext, useLayoutEffect, useRef, useState } from 'react'
import type { FormEvent, KeyboardEvent, PointerEvent } from 'react'
import { addRound, deleteWork, patchRound, refreshCast, requestKey, roundsQuery, workQuery, worksQuery } from './api'
import type { Round } from './api'
import { ArtLayer, Artwork, artworkColor } from './artwork'
import { useEditWork } from './entry-saves'
import { statusLabel, statuses, workLabels, youtubeMeta } from './library'
import type { Status, Work } from './library'

export type StatusView = 'v1' | 'v2' | 'v3'
export const StatusViewContext = createContext<StatusView>('v1')
const statusIcons = { wishlist: Bookmark, in_progress: Play, done: Check, dropped: X }

function StatusControl({ work, change }: { work: Work; change: (status: Status) => void }) {
  const view = useContext(StatusViewContext)
  if (view === 'v3') return <select className="status-chip" aria-label="상태" value={work.status} onChange={(event) => {
    const status = statuses.find((value) => value === event.currentTarget.value)
    if (status) change(status)
  }}>
    {statuses.map((status) => <option key={status} value={status}>{statusLabel(work.type, status)}</option>)}
  </select>
  return <div className={`status-control ${view}`} role="group" aria-label="상태">
    {statuses.map((status) => {
      const Icon = statusIcons[status]
      return <button key={status} type="button" aria-pressed={work.status === status} onClick={() => change(status)}>
        {view === 'v2' && <Icon size={17} aria-hidden="true" />}{statusLabel(work.type, status)}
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

const platforms = ['넷플릭스', '티빙', '쿠팡플레이', '웨이브', '디즈니+', '왓챠', 'Apple TV+', '극장']

function PlatformPicker({ platform, change }: { platform: string | null; change: (platform: string | null) => void }) {
  const [custom, setCustom] = useState(false)
  const [draft, setDraft] = useState('')
  const other = platform !== null && !platforms.includes(platform)
  const choices = other ? [...platforms, platform] : platforms
  const commit = () => {
    const value = draft.trim().slice(0, 40)
    if (value) change(value)
    setCustom(false)
    setDraft('')
  }
  return <div className="platforms" role="group" aria-label="어디서 봤나요">
    {choices.map((name) => <button key={name} type="button" aria-pressed={platform === name}
      onClick={() => change(platform === name ? null : name)}>{name}</button>)}
    {custom
      ? <input type="text" aria-label="직접 입력" placeholder="직접 입력" maxLength={40} autoFocus value={draft}
        onChange={(event) => setDraft(event.currentTarget.value)} onBlur={commit}
        onKeyDown={(event) => { if (event.key === 'Enter') commit(); if (event.key === 'Escape') { setCustom(false); setDraft('') } }} />
      : <button type="button" className="platform-add" onClick={() => setCustom(true)}>＋ 직접 입력</button>}
  </div>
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
const customPlatform = '__custom'

function RoundForm({ title, initial, withPlatform, save, close }: {
  title: string; initial: RoundValues; withPlatform: boolean; save: (values: RoundValues) => Promise<void>; close: () => void
}) {
  const [values, setValues] = useState(initial)
  const [custom, setCustom] = useState(false)
  const [state, setState] = useState<'idle' | 'busy' | 'failed'>('idle')
  const known = values.platform === null || platforms.includes(values.platform)
  const submit = async (event: FormEvent) => {
    event.preventDefault()
    if (state === 'busy' || !values.finishedAt) return
    setState('busy')
    try {
      await save({ ...values, platform: values.platform?.trim().slice(0, 40) || null })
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
        <select value={custom || !known ? customPlatform : values.platform ?? ''} onChange={(event) => {
          const value = event.currentTarget.value
          setCustom(value === customPlatform)
          if (value !== customPlatform) setValues({ ...values, platform: value || null })
        }}>
          <option value="">선택 안 함</option>
          {platforms.map((name) => <option key={name} value={name}>{name}</option>)}
          <option value={customPlatform}>직접 입력</option>
        </select>
        {(custom || !known) && <input type="text" aria-label="플랫폼 직접 입력" placeholder="직접 입력" maxLength={40} value={values.platform ?? ''}
          onChange={(event) => setValues({ ...values, platform: event.currentTarget.value || null })} />}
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

// Fills or updates the billed cast of a TMDB movie or TV work. Only the cast changes.
function CastRefresh({ work }: { work: Work }) {
  const client = useQueryClient()
  const [state, setState] = useState<'idle' | 'busy' | 'done' | 'empty' | 'failed'>('idle')
  const run = async () => {
    setState('busy')
    let result
    try {
      result = await refreshCast(work.id)
    } catch {
      setState('failed')
      return
    }
    // Only cast comes from the server here; pending entry edits stay as they are.
    const cast = result.work.cast
    client.setQueryData(workQuery(work.id).queryKey, (current) => current && { ...current, cast })
    client.setQueryData(worksQuery.queryKey, (list) => list?.map((item) => item.id === work.id ? { ...item, cast } : item))
    setState(result.updated ? 'done' : 'empty')
  }
  const message = { idle: '', busy: '', done: '출연진을 새로 받았어요.', empty: '받을 출연진 정보가 없어요. 기존 정보는 그대로예요.', failed: '받지 못했어요. 기존 정보는 그대로예요.' }[state]
  return <div className="cast-refresh">
    <button type="button" disabled={state === 'busy'} onClick={() => void run()}>
      <RefreshCw size={15} aria-hidden="true" />{state === 'busy' ? '받는 중…' : '출연진 새로 받기'}
    </button>
    {message && <span role={state === 'failed' ? 'alert' : 'status'} className={state === 'failed' ? 'cast-error' : undefined}>{message}</span>}
  </div>
}

function DeleteWork({ work }: { work: Work }) {
  const [step, setStep] = useState<'idle' | 'confirm' | 'busy' | 'failed'>('idle')
  const client = useQueryClient()
  const navigate = useNavigate()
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
  if (step === 'idle') return <div className="delete-work">
    <button type="button" onClick={() => setStep('confirm')}><Trash2 size={15} aria-hidden="true" />기록 삭제</button>
  </div>
  return <div className="delete-work" role="group" aria-label="기록 삭제 확인">
    <span>{step === 'failed' ? '삭제하지 못했어요. 다시 시도할까요?' : `‘${work.title}’ 기록을 지울까요? 되돌릴 수 없어요.`}</span>
    <button type="button" className="danger" disabled={step === 'busy'} onClick={() => void remove()}>삭제</button>
    <button type="button" disabled={step === 'busy'} onClick={() => setStep('idle')}>취소</button>
  </div>
}

export function WorkDetails({ work, artwork }: { work: Work; artwork?: string }) {
  const [playing, setPlaying] = useState(false)
  const update = useEditWork(work.id)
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
        <p className="eyebrow">{workLabels[work.type]}</p>
        <h1>{work.title}</h1>
        {metadata.some(Boolean) && <p className="detail-meta">{metadata.filter(Boolean).join(' · ')}</p>}
        {!video && creator && <p className="detail-meta">{creator}</p>}
        {screenWork && !!work.cast?.length && <p className="detail-meta detail-cast">출연 {work.cast.join(', ')}</p>}
      </div>
      <div className="detail-body">
        <Stars rating={work.rating} change={(next) => update((current) => ({ rating: next(current.rating) }))} />
        <StatusControl work={work} change={(status) => update({ status })} />
        <ReviewInput review={work.review} change={(review) => update({ review })} />
        {(work.type === 'movie' || work.type === 'tv') && <PlatformPicker platform={work.platform} change={(platform) => update({ platform })} />}
        <div className="entry-dates">
          <EntryDate label="시작일" value={work.startedAt} change={(startedAt) => update({ startedAt })} />
          <EntryDate label="완료일" value={work.finishedAt} change={(finishedAt) => update({ finishedAt })} />
        </div>
        <Rounds work={work} />
        {work.description && <Plot description={work.description} />}
        {!!work.genres?.length && <ul className="genres" aria-label="장르">{work.genres.map((genre) => <li key={genre}>{genre}</li>)}</ul>}
        {screenWork && work.source === 'tmdb' && <CastRefresh key={work.id} work={work} />}
        <DeleteWork work={work} />
      </div>
    </div>
  </article>
}
