import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { Bookmark, Check, Layers, Pencil, Play, Plus, Star, Undo2, X } from 'lucide-react'
import { Fragment, useId, useLayoutEffect, useRef, useState } from 'react'
import type { FormEvent, KeyboardEvent, PointerEvent, ReactNode } from 'react'
import { addRound, batchRegisterWorks, catalogDetailQuery, catalogSeriesQuery, defaultSettings, deleteRound, deleteSeriesGroup, patchRound, registerWork, requestKey, roundsQuery, setSeriesGroup, settingsQuery, workQuery, workSeriesQuery, worksQuery } from './api'
import type { Round, SearchItem, SeriesItem, SeriesResult, WatchProviders } from './api'
import { AISummaryBlock } from './ai-summary'
import { ArtLayer, Artwork, artworkColor } from './artwork'
import { catalogPosterUrl } from './catalog-preview'
import { useEditWork } from './entry-saves'
import { duration, statusLabel, statuses, workLabels } from './library'
import type { Status, Work, WorkType } from './library'
import { OwnSeries, ownSeriesKey } from './own-series'
import { useOpenPerson } from './person'
import { PlatformMark, joinPlatforms, platformNames, splitPlatforms, usePlatforms } from './platforms'
import { SelectBox } from './select-box'

const statusIcons = { wishlist: Bookmark, in_progress: Play, done: Check, dropped: X }

// Icon row (V2, chosen after review): bookmark, play, check, close with a small label; the current one is amber.
function StatusControl({ type, current, busy, change }: {
  type: WorkType; current?: Status; busy?: boolean; change: (status: Status) => void
}) {
  return <div className="status-control" role="group" aria-label="상태" aria-busy={busy || undefined}>
    {statuses.map((status) => {
      const Icon = statusIcons[status]
      const solid = current === status && (status === 'wishlist' || status === 'in_progress')
      return <button key={status} type="button" aria-pressed={current === status} disabled={busy} onClick={() => change(status)}>
        <Icon size={17} fill={solid ? 'currentColor' : 'none'} aria-hidden="true" />{statusLabel(type, status)}
      </button>
    })}
  </div>
}

type Rating = Work['rating']

export function Stars({ rating, change }: { rating: Rating; change: (next: (current: Rating) => Rating) => void }) {
  const [preview, setPreview] = useState<number | null>(null)
  // The focus ring is for keys. A finger or mouse already sees the stars change.
  const [byPointer, setByPointer] = useState(false)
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
    setByPointer(false)
    setPreview(null)
    change((current) => clear ? null : absolute ?? (Math.max(0, Math.min(10, (current ?? 0) + delta)) || null))
  }
  return <div className="stars-row">
    <div className="stars" role="slider" tabIndex={0} aria-label="별점" aria-valuemin={0} aria-valuemax={5}
      aria-valuenow={(rating ?? 0) / 2} aria-valuetext={label(rating ?? 0)} aria-keyshortcuts="1 2 3 4 5 ArrowLeft ArrowRight" data-pointer={byPointer || undefined} onKeyDown={onKeyDown}
      onBlur={() => setByPointer(false)}
      onPointerDown={(event) => {
        if (event.button !== 0 || !event.isPrimary) return
        drag.current = event.pointerId
        setByPointer(true)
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
  // One line of text that wraps: a long review stays readable, and Enter finishes instead of breaking the line.
  return <div className="review-box" data-value={value}>
    <textarea className="review" rows={1} aria-label="한줄평" placeholder="한 줄 남기기…" maxLength={1000} enterKeyHint="done" value={value}
      onKeyDown={(event) => {
        if (event.key !== 'Enter' || event.nativeEvent.isComposing) return
        event.preventDefault()
        event.currentTarget.blur()
      }}
      onChange={(event) => {
        const next = event.currentTarget.value.replace(/[\r\n]+/g, ' ')
        // Controlled text must update synchronously, before Query notifies its observers.
        setValue(next)
        change(next || null)
      }} />
  </div>
}

function PlatformPicker({ platform, available, change }: {
  platform: string | null; available: ReadonlySet<string>; change: (platform: string | null) => void
}) {
  const choices = usePlatforms()
  const labelId = useId()
  const noteId = useId()
  const selected = splitPlatforms(platform)
  const known = new Set(choices.map((choice) => choice.name))
  // A value typed in before the list was fixed stays visible and can be cleared, never edited.
  const extras = selected.filter((name) => !known.has(name))
  const toggle = (name: string) => change(joinPlatforms(selected.includes(name) ? selected.filter((item) => item !== name) : [...selected, name]))
  return <div className="platform-picker">
    <p className="field-label"><span id={labelId}>플랫폼</span>
      {choices.some((choice) => available.has(choice.key)) && <span id={noteId} className="platform-legend">볼 수 있는 곳</span>}
    </p>
    <div className="platforms" role="group" aria-labelledby={labelId}>
      {choices.map((choice) => {
        const offered = available.has(choice.key)
        return <button key={choice.key} type="button" aria-pressed={selected.includes(choice.name)} data-available={offered || undefined}
          aria-describedby={offered ? noteId : undefined} onClick={() => toggle(choice.name)}>
          <PlatformMark logoUrl={choice.logoUrl} theater={choice.theater} />{choice.name}
        </button>
      })}
      {extras.map((name) => <button key={name} type="button" aria-pressed="true" onClick={() => toggle(name)}>{name}</button>)}
    </div>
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
    <label><span>{label}</span> <input type="date" min="0001-01-01" max="9999-12-31" value={value ?? ''} onChange={(event) => {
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
    if (state === 'busy') return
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
      <label className="entry-date">완료일 <input type="date" autoFocus min="0001-01-01" max="9999-12-31" value={values.finishedAt}
        onChange={(event) => setValues({ ...values, finishedAt: event.currentTarget.value })} /></label>
      {values.finishedAt && <button type="button" aria-label="완료일 지우기" onClick={() => setValues({ ...values, finishedAt: '' })}>지우기</button>}
      <Stars rating={values.rating} change={(next) => setValues((current) => ({ ...current, rating: next(current.rating) }))} />
      {withPlatform && <label className="round-platform">플랫폼
        <SelectBox value={values.platform ?? ''} onChange={(event) => setValues({ ...values, platform: event.currentTarget.value || null })}>
          <option value="">선택 안 함</option>
          {platformNames.map((name) => <option key={name} value={name}>{name}</option>)}
          {kept && <option value={kept}>{kept}</option>}
        </SelectBox>
      </label>}
    </div>
    {state === 'failed' && <p className="round-error" role="alert">저장하지 못했어요. 다시 시도해 주세요.</p>}
    <div className="round-actions">
      <button type="submit" className="round-save" disabled={state === 'busy'}>
        {state === 'busy' ? '저장 중…' : state === 'failed' ? '다시 시도' : '저장'}
      </button>
      <button type="button" disabled={state === 'busy'} onClick={close}>취소</button>
    </div>
  </form>
}

function RoundRow({ round, edit, remove, confirmRemove }: {
  round: Pick<Round, 'number' | 'finishedAt' | 'rating' | 'platform'>
  edit?: () => void
  remove?: () => void
  confirmRemove?: boolean
}) {
  return <li className="round">
    <span className="round-no">{round.number}회차</span>
    {round.finishedAt && <span className="round-date">{displayDate(round.finishedAt)}</span>}
    {round.rating !== null && <span className="round-rating" aria-label={`별점 ${(round.rating / 2).toFixed(1)}점`}>
      <Star size={14} fill="currentColor" aria-hidden="true" />{(round.rating / 2).toFixed(1)}
    </span>}
    {round.platform && <span className="round-where">{round.platform}</span>}
    {(edit || remove) && <span className="round-tools">
      {edit && <button type="button" className="round-edit" aria-label={`${round.number}회차 고치기`} onClick={edit}>
        <Pencil size={14} aria-hidden="true" />고치기
      </button>}
      {remove && <button type="button" className={confirmRemove ? 'round-delete confirm' : 'round-delete'} aria-label={confirmRemove ? `${round.number}회차 정말 지우기` : `${round.number}회차 지우기`} onClick={remove}>
        {confirmRemove ? '정말 지우기' : '지우기'}
      </button>}
    </span>}
  </li>
}

function Rounds({ work }: { work: Work }) {
  const client = useQueryClient()
  const query = useQuery(roundsQuery(work.id))
  const [form, setForm] = useState<{ number: number | null; requestId: string } | null>(null)
  const [pendingDelete, setPendingDelete] = useState<number | null>(null)
  const [deleteError, setDeleteError] = useState(false)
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
    const finishedAt = values.finishedAt || null
    const next = form.number === null
      ? await addRound(work.id, { finishedAt, rating: values.rating ?? undefined, platform: values.platform ?? undefined, requestId: form.requestId })
      : await patchRound(work.id, form.number, { finishedAt, rating: values.rating, platform: values.platform })
    await client.cancelQueries({ queryKey: roundsQuery(work.id).queryKey })
    client.setQueryData(roundsQuery(work.id).queryKey, next)
    void client.invalidateQueries({ queryKey: worksQuery.queryKey })
    void client.invalidateQueries({ queryKey: ['stats'] })
    close()
  }
  const remove = async (number: number) => {
    if (pendingDelete !== number) {
      setDeleteError(false)
      setPendingDelete(number)
      return
    }
    setDeleteError(false)
    try {
      const next = await deleteRound(work.id, number)
      await client.cancelQueries({ queryKey: roundsQuery(work.id).queryKey })
      client.setQueryData(roundsQuery(work.id).queryKey, next)
      void client.invalidateQueries({ queryKey: worksQuery.queryKey })
      void client.invalidateQueries({ queryKey: ['stats'] })
      setPendingDelete(null)
    } catch {
      setDeleteError(true)
    }
  }
  const editing = form?.number != null ? later.find((round) => round.number === form.number) : undefined
  // Nothing to count yet on the wishlist; rounds kept from an earlier viewing still show.
  if (work.status === 'wishlist' && !hasFirst) return null
  const canAdd = query.isSuccess && hasFirst && !(form && (form.number === null || editing))
  return <section className="rounds" aria-labelledby="rounds-title">
    <div className="rounds-head">
      <h2 id="rounds-title">회차 기록</h2>
      {canAdd && <button type="button" ref={addButton} className="round-add"
        onClick={() => setForm({ number: null, requestId: requestKey() })}><Plus size={15} aria-hidden="true" />새 회차</button>}
    </div>
    {query.isPending ? <p className="rounds-note">회차를 불러오는 중…</p>
      : query.isError ? <p className="rounds-note" role="alert">회차를 불러오지 못했어요. <button type="button" className="rounds-retry" onClick={() => void query.refetch()}>다시 시도</button></p>
      : !hasFirst ? <p className="rounds-note">아직 1회차가 없어요. 위에서 별점이나 완료일을 남기면 1회차가 돼요.</p>
      : <ol className="round-list">
        <RoundRow round={{ number: 1, finishedAt: work.finishedAt, rating: work.rating, platform: work.platform }} />
        {later.map((round) => <RoundRow key={round.number} round={round}
          edit={form ? undefined : () => { setPendingDelete(null); setForm({ number: round.number, requestId: '' }) }}
          confirmRemove={pendingDelete === round.number}
          remove={form ? undefined : () => void remove(round.number)} />)}
      </ol>}
    {form && (form.number === null || editing)
      ? <RoundForm key={`${form.number ?? 'new'}-${form.requestId}`} withPlatform={withPlatform} save={save} close={close}
        title={form.number === null ? `${(rounds.at(-1)?.number ?? 1) + 1}회차 남기기` : `${form.number}회차 고치기`}
        initial={editing
          ? { finishedAt: editing.finishedAt ?? '', rating: editing.rating, platform: editing.platform }
          : { finishedAt: localToday(), rating: null, platform: null }} />
      : canAdd && deleteError && <p className="rounds-note" role="alert">회차를 지우지 못했어요.</p>}
  </section>
}

type DetailWork = Pick<Work, 'type' | 'source' | 'sourceId' | 'title' | 'originalTitle' | 'releaseDate' | 'creators' | 'cast' | 'genres'
  | 'description' | 'runtimeMin' | 'episodeCount' | 'episodeRuntime' | 'pageCount' | 'durationSec' | 'videoId'
  | 'posterUrl' | 'backdropUrl'> & { color?: string }

// Each name opens the works of that person, or of that channel, over the page.
function Names({ work, names }: { work: DetailWork; names: string[] }) {
  const openPerson = useOpenPerson()
  const type = work.type === 'book' || work.type === 'youtube' ? work.type : 'screen'
  const credits = type === 'screen' && work.source === 'tmdb' && work.sourceId ? `${work.type}:${work.sourceId}` : undefined
  return <>{names.map((name, index) => <Fragment key={index}>{index > 0 && ', '}
    <button type="button" className="name-link" aria-haspopup="dialog" onClick={() => openPerson({ type, name, work: credits })}>{name}</button>
  </Fragment>)}</>
}

function DetailLayout({ work, artwork, children, afterPlot }: {
  work: DetailWork; artwork?: string; children?: ReactNode; afterPlot?: ReactNode
}) {
  const [playing, setPlaying] = useState(false)
  const video = work.type === 'youtube'
  const screenWork = work.type === 'movie' || work.type === 'tv'
  const videoId = work.videoId && /^[\w-]{11}$/.test(work.videoId) ? work.videoId : null
  const minutes = work.runtimeMin
  const runtime = minutes ? [minutes >= 60 ? `${Math.floor(minutes / 60)}시간` : '', minutes % 60 ? `${minutes % 60}분` : ''].filter(Boolean).join(' ') : ''
  const metadata = (video
    ? [work.durationSec && duration(work.durationSec), work.releaseDate && displayDate(work.releaseDate)]
    : [work.originalTitle, work.releaseDate?.slice(0, 4), runtime, work.episodeCount && `${work.episodeCount}회`, work.episodeRuntime && `회당 ${work.episodeRuntime}분`, work.pageCount && `${work.pageCount}쪽`]
  ).filter(Boolean).join(' · ')
  const creators = work.creators.length > 0 && <Names work={work} names={work.creators} />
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
        {video ? <p className="detail-meta">{creators}{creators && metadata && ' · '}{metadata}</p>
          : <>{metadata && <p className="detail-meta">{metadata}</p>}{creators && <p className="detail-meta">{creators}</p>}</>}
        {screenWork && !!work.cast?.length && <p className="detail-meta">출연 <Names work={work} names={work.cast} /></p>}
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

function shortSeriesLabel(item: SeriesItem, seriesTitle: string) {
  if (item.type === 'tv' && seriesTitle && item.title.startsWith(`${seriesTitle} `)) {
    const suffix = item.title.slice(seriesTitle.length + 1).trim()
    if (suffix) return suffix
  }
  return item.title
}

function SeriesSection({ series, type, groupable = true, onBatchSaved }: {
  series?: SeriesResult
  type: WorkType
  groupable?: boolean
  onBatchSaved?: (works: Work[]) => void
}) {
  const client = useQueryClient()
  const [batchStatus, setBatchStatus] = useState<Status>('wishlist')
  const [notice, setNotice] = useState<string | null>(null)
  const batch = useMutation({
    mutationFn: (items: SeriesItem[]) => batchRegisterWorks({
      items: items.map(({ type: t, source, sourceId }) => ({ type: t, source, sourceId })),
      status: batchStatus,
    }),
    onSuccess: (res) => {
      for (const w of res.works) client.setQueryData(workQuery(w.id).queryKey, w)
      void client.invalidateQueries({ queryKey: worksQuery.queryKey })
      void client.invalidateQueries({ queryKey: ['work-series'] })
      void client.invalidateQueries({ queryKey: ['catalog-series'] })
      void client.invalidateQueries({ queryKey: ['search'] })
      void client.invalidateQueries({ queryKey: ['stats'] })
      onBatchSaved?.(res.works)
      if (res.createdCount > 0) {
        setNotice(res.failedCount > 0
          ? `${res.createdCount}편을 등록했어요. (${res.failedCount}편 실패)`
          : `${res.createdCount}편을 등록했어요.`)
      } else if (res.failedCount > 0) {
        setNotice('일부 작품을 등록하지 못했어요.')
      }
    },
  })
  const toggleGroup = useMutation({
    mutationFn: (next: boolean) => {
      if (!series?.seriesKey) return Promise.resolve([])
      if (next) {
        const workIds = series.items.map((it) => it.workId).filter((id): id is string => Boolean(id))
        return setSeriesGroup({ seriesKey: series.seriesKey, title: series.title, workIds })
      }
      return deleteSeriesGroup(series.seriesKey)
    },
    onSuccess: (groupedSeries, next) => {
      client.setQueryData(settingsQuery.queryKey, (current) => ({ ...(current ?? defaultSettings), groupedSeries }))
      void client.invalidateQueries({ queryKey: ['work-series'] })
      void client.invalidateQueries({ queryKey: ['catalog-series'] })
      void client.invalidateQueries({ queryKey: worksQuery.queryKey })
      setNotice(next ? '이 시리즈를 목록에서 하나로 묶어 보여 줘요.' : '이 시리즈 묶기를 해제했어요.')
    },
  })
  if (!series || series.items.length < 2) return null
  const missing = series.items.filter((item) => !item.workId)
  const savedCount = series.items.length - missing.length
  const canToggleGroup = groupable && Boolean(series.seriesKey) && (savedCount >= 2 || series.grouped)
  const heading = series.title
    ? (series.title.endsWith('시리즈') ? series.title : `${series.title} 시리즈`)
    : '시리즈'
  const allMissing = missing.length === series.items.length
  return <section className="series-section" aria-labelledby="series-title">
    <div className="series-head">
      <h2 id="series-title"><Layers size={16} aria-hidden="true" />{heading}</h2>
      <div className="series-actions">
        {canToggleGroup && <button type="button" className="button series-group-btn" aria-pressed={series.grouped}
          disabled={toggleGroup.isPending}
          onClick={() => { setNotice(null); toggleGroup.mutate(!series.grouped) }}>
          <Layers size={14} aria-hidden="true" />
          {series.grouped ? '하나로 묶여 있음' : '목록에서 하나로 묶기'}
        </button>}
        {missing.length > 0 && <div className="series-batch">
          <SelectBox aria-label="시리즈 일괄 등록 상태" value={batchStatus} disabled={batch.isPending}
            onChange={(event) => {
              const next = statuses.find((s) => s === event.currentTarget.value)
              if (next) setBatchStatus(next)
            }}>
            <option value="wishlist">{statusLabel(type, 'wishlist')}</option>
            <option value="done">{statusLabel(type, 'done')}</option>
            <option value="in_progress">{statusLabel(type, 'in_progress')}</option>
          </SelectBox>
          <button type="button" className="button series-batch-btn" disabled={batch.isPending}
            onClick={() => { setNotice(null); batch.mutate(missing) }}>
            {batch.isPending ? '등록 중…' : allMissing ? `전체 ${missing.length}편 한번에 등록` : `나머지 ${missing.length}편 한번에 등록`}
          </button>
        </div>}
      </div>
    </div>
    {(batch.isError || toggleGroup.isError) && <p className="series-note error" role="alert">요청을 처리하지 못했어요. 다시 시도해 주세요.</p>}
    {notice && <p className="series-note" role="status">{notice}</p>}
    <ul className="series-list">
      {series.items.map((item) => {
        const label = shortSeriesLabel(item, series.title)
        const year = item.releaseDate?.slice(0, 4)
        const meta = item.workId
          ? (item.rating ? `★ ${(item.rating / 2).toFixed(1)}` : item.status ? statusLabel(item.type, item.status) : '기록됨')
          : '미등록'
        const content = <>
          <span className="series-item-title">{label}</span>
          <span className="series-item-meta">
            {year && <span>{year}</span>}
            <span className={item.workId ? 'series-badge saved' : 'series-badge'}>{meta}</span>
          </span>
        </>
        const className = `series-item${item.current ? ' is-current' : ''}${item.workId ? ' is-saved' : ''}`
        return <li key={`${item.type}:${item.source}:${item.sourceId}`}>
          {item.workId
            ? <Link to="/works/$id" params={{ id: item.workId }} state={{ fromApp: true }} className={className}
              aria-current={item.current ? 'page' : undefined} aria-label={item.title}>{content}</Link>
            : <Link to="/catalog/$type/$source/$sourceId" params={{ type: item.type, source: item.source, sourceId: item.sourceId }}
              state={{ fromApp: true }} className={className} aria-current={item.current ? 'page' : undefined} aria-label={item.title}>{content}</Link>}
        </li>
      })}
    </ul>
  </section>
}

export function CatalogDetails({ item }: { item: SearchItem & Pick<Work, 'cast' | 'genres'> }) {
  const client = useQueryClient()
  const { type, source, sourceId } = item
  const supportsSeries = (type === 'movie' || type === 'tv') && source === 'tmdb'
  const series = useQuery({ ...catalogSeriesQuery(item), enabled: supportsSeries })
  const registration = useMutation({
    mutationFn: (status: Status) => registerWork({ type, source, sourceId, status }),
    onSuccess: ({ work }) => {
      client.setQueryData(workQuery(work.id).queryKey, work)
      client.setQueryData(catalogDetailQuery(item).queryKey, (data) => data && { ...data, workId: work.id })
      void client.invalidateQueries({ queryKey: worksQuery.queryKey })
      void client.invalidateQueries({ queryKey: ['work-series'] })
      void client.invalidateQueries({ queryKey: ['catalog-series'] })
      void client.invalidateQueries({ queryKey: ['search'] })
      void client.invalidateQueries({ queryKey: ['stats'] })
    },
  })
  return <DetailLayout work={{ ...item, posterUrl: catalogPosterUrl(item), videoId: type === 'youtube' ? sourceId : undefined }}
    afterPlot={supportsSeries && <SeriesSection series={series.data} type={type} onBatchSaved={() => {
      void client.invalidateQueries({ queryKey: catalogDetailQuery(item).queryKey })
    }} />}>
    <StatusControl type={type} current={registration.isPending ? registration.variables : undefined} busy={registration.isPending} change={(status) => registration.mutate(status)} />
    {registration.isError && <div className="save-error"><p role="alert">저장하지 못했어요. 다시 눌러 주세요.</p></div>}
  </DetailLayout>
}

export function WorkDetails({ work, artwork }: { work: Work; artwork?: string }) {
  const available = new Set(work.watchProviders?.items.map((item) => item.key))
  const update = useEditWork(work.id)
  const screenWork = work.type === 'movie' || work.type === 'tv'
  const series = useQuery({ ...workSeriesQuery(work.id), enabled: screenWork && work.source === 'tmdb' })

  // A rating on a wishlist work means it was watched: the same rule as quick add (SPEC §7.8).
  const rate = (next: (current: Rating) => Rating) => update((current) => {
    const rating = next(current.rating)
    return rating && current.status === 'wishlist' ? { rating, status: 'done' } : { rating }
  })
  const dated = work.status !== 'wishlist' || work.startedAt !== null || work.finishedAt !== null

  return <DetailLayout work={work} artwork={artwork}
    afterPlot={<>
      {screenWork && work.watchProviders && <WatchSection watch={work.watchProviders} />}
      {/* The user's own series decides how this work is listed, so the switch for TMDB's would do nothing. */}
      {screenWork && work.source === 'tmdb' && <SeriesSection series={series.data} type={work.type} groupable={!ownSeriesKey(work)} />}
      {!work.removed && <OwnSeries work={work} />}
    </>}>
    <StatusControl type={work.type} current={work.removed ? undefined : work.status}
      change={(status) => update((current) => ({ status: !current.removed && current.status === status ? null : status }))} />
    {/* Pressing the current status again takes the work out, so say so and offer the way back. */}
    {work.removed && <div className="removed-note">
      <p role="status">보관함에서 뺐어요.</p>
      <button type="button" className="button" onClick={() => update({ status: work.status })}><Undo2 size={16} aria-hidden="true" />되돌리기</button>
    </div>}
    {!work.removed && <>
      <Stars rating={work.rating} change={rate} />
      <ReviewInput review={work.review} change={(review) => update({ review })} />
      {screenWork && <PlatformPicker platform={work.platform} available={available} change={(platform) => update({ platform })} />}
      {dated && <div className="entry-dates">
        <EntryDate label="시작일" value={work.startedAt} change={(startedAt) => update({ startedAt })} />
        <EntryDate label="완료일" value={work.finishedAt} change={(finishedAt) => update({ finishedAt })} />
      </div>}
      <Rounds work={work} />
      {work.type === 'youtube' && <AISummaryBlock workId={work.id} />}
    </>}
  </DetailLayout>
}
