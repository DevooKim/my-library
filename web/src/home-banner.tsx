import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { ChevronLeft, ChevronRight, Sparkles } from 'lucide-react'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { MouseEvent, PointerEvent } from 'react'
import { homeBannersQuery } from './api'
import type { HomeBanner as Slide } from './api'
import { ArtLayer, artworkColor, RatingMark } from './artwork'
import type { Work } from './library'

export const defaultRotateMs = 8000

const maxSlides = 5

function workSlide(kind: Slide['kind'], eyebrow: string, work: Work, note?: string): Slide {
  return {
    id: `${kind}:${work.id}`, kind, source: 'rule', eyebrow, title: work.title, note,
    meta: [work.releaseDate?.slice(0, 4), ...work.creators].filter(Boolean).join(' · ') || undefined,
    rating: work.rating ?? undefined, color: work.color, backdropUrl: work.backdropUrl, posterUrl: work.posterUrl,
    target: { kind: 'work', workId: work.id },
  }
}

// Used while the server list is loading or unavailable: the latest record first, then one work per shelf.
export function fallbackBanners(works: Work[]): Slide[] {
  const [latest, ...others] = works
  if (!latest) return []
  const slides = [workSlide('recent', '최근 기록', latest, latest.review ?? undefined)]
  const watching = others.find((work) => work.status === 'in_progress')
  if (watching) slides.push(workSlide('in_progress', watching.type === 'book' ? '지금 읽는 중' : '지금 보는 중', watching))
  const wished = others.find((work) => work.status === 'wishlist')
  if (wished) slides.push(workSlide('wishlist', '찜해둔 작품', wished))
  const loved = others.find((work) => work.status !== 'wishlist' && (work.rating ?? 0) >= 8 && work !== watching)
  if (loved) slides.push(workSlide('favorite', '높게 평가한 작품', loved))
  return slides
}

// Server slides, kept in step with edits already on screen: a removed work drops out and ratings stay current.
function mergeBanners(items: Slide[], works: Work[]): Slide[] {
  const byId = new Map(works.map((work) => [work.id, work]))
  const merged: Slide[] = []
  for (const item of items.slice(0, maxSlides)) {
    if (item.target.kind !== 'work') { merged.push(item); continue }
    const work = item.target.workId ? byId.get(item.target.workId) : undefined
    if (work) merged.push({ ...item, title: work.title, rating: work.rating ?? undefined })
  }
  return merged.length ? merged : fallbackBanners(works)
}

function useReducedMotion() {
  const [reduced, setReduced] = useState(() => typeof window.matchMedia === 'function' && window.matchMedia('(prefers-reduced-motion: reduce)').matches)
  useEffect(() => {
    if (typeof window.matchMedia !== 'function') return
    const query = window.matchMedia('(prefers-reduced-motion: reduce)')
    const update = () => setReduced(query.matches)
    query.addEventListener('change', update)
    return () => query.removeEventListener('change', update)
  }, [])
  return reduced
}

function useTabHidden() {
  const [hidden, setHidden] = useState(() => document.visibilityState === 'hidden')
  useEffect(() => {
    const update = () => setHidden(document.visibilityState === 'hidden')
    document.addEventListener('visibilitychange', update)
    return () => document.removeEventListener('visibilitychange', update)
  }, [])
  return hidden
}

function SlideLink({ slide, tabIndex }: { slide: Slide; tabIndex?: number }) {
  const { target } = slide
  if (target.kind === 'work' && target.workId) {
    return <Link to="/works/$id" params={{ id: target.workId }} state={{ fromApp: true }} tabIndex={tabIndex} draggable={false}>{slide.title}</Link>
  }
  if (target.kind === 'stats') {
    return <Link to="/stats" search={{ period: target.period }} tabIndex={tabIndex} draggable={false}>{slide.title}</Link>
  }
  return <Link to="/curator" tabIndex={tabIndex} draggable={false}>{slide.title}</Link>
}

export function HomeBanner({ works, rotateMs = defaultRotateMs }: { works: Work[]; rotateMs?: number }) {
  const { data } = useQuery(homeBannersQuery)
  const slides = useMemo(() => data && data.items.length ? mergeBanners(data.items, works) : fallbackBanners(works), [data, works])
  const trackRef = useRef<HTMLDivElement>(null)
  const [index, setIndex] = useState(0)
  const [hover, setHover] = useState(false)
  const [focus, setFocus] = useState(false)
  const [touching, setTouching] = useState(false)
  const [dragging, setDragging] = useState(false)
  const hidden = useTabHidden()
  const reduced = useReducedMotion()
  const count = slides.length
  const current = count ? Math.min(index, count - 1) : 0
  const scrollTarget = useRef<{ index: number; until: number } | null>(null)
  const drag = useRef<{ id: number; startX: number; startScroll: number; moved: boolean } | null>(null)
  const suppressClick = useRef(false)

  const goTo = useCallback((next: number, instant = false) => {
    if (!count) return
    const target = ((next % count) + count) % count
    setIndex(target)
    const track = trackRef.current
    if (!track) return
    const width = track.clientWidth
    if (width <= 0) return
    scrollTarget.current = { index: target, until: Date.now() + 700 }
    if (typeof track.scrollTo === 'function') {
      track.scrollTo({ left: target * width, behavior: instant || reduced ? 'instant' : 'smooth' })
    } else {
      track.scrollLeft = target * width
    }
  }, [count, reduced])

  useEffect(() => {
    if (count < 2 || hover || focus || touching || dragging || hidden || reduced) return
    const timer = window.setInterval(() => goTo(current + 1), rotateMs)
    return () => window.clearInterval(timer)
  }, [count, hover, focus, touching, dragging, hidden, reduced, rotateMs, current, goTo])

  // Keep the track aligned to the active slide across viewport resizes.
  useEffect(() => {
    const track = trackRef.current
    if (!track || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(() => {
      if (drag.current?.moved || track.clientWidth <= 0) return
      track.scrollLeft = current * track.clientWidth
    })
    observer.observe(track)
    return () => observer.disconnect()
  }, [current])

  if (!count) return null

  const handleScroll = () => {
    if (drag.current?.moved) return
    const track = trackRef.current
    if (!track || track.clientWidth <= 0) return
    const computed = Math.max(0, Math.min(count - 1, Math.round(track.scrollLeft / track.clientWidth)))
    const pending = scrollTarget.current
    if (pending && Date.now() < pending.until) {
      if (computed === pending.index) scrollTarget.current = null
      return
    }
    scrollTarget.current = null
    if (computed !== current) setIndex(computed)
  }

  // Touch and trackpad swipe natively via scroll-snap; mouse users can drag horizontally too.
  const handlePointerDown = (event: PointerEvent<HTMLDivElement>) => {
    scrollTarget.current = null
    if (event.pointerType !== 'mouse' || event.button !== 0 || count < 2) return
    const track = trackRef.current
    if (!track) return
    drag.current = { id: event.pointerId, startX: event.clientX, startScroll: track.scrollLeft, moved: false }
  }

  const handlePointerMove = (event: PointerEvent<HTMLDivElement>) => {
    const state = drag.current
    const track = trackRef.current
    if (!state || !track || state.id !== event.pointerId) return
    const dx = event.clientX - state.startX
    if (!state.moved && Math.abs(dx) > 6) {
      state.moved = true
      setDragging(true)
      track.setPointerCapture?.(event.pointerId)
    }
    if (state.moved) track.scrollLeft = state.startScroll - dx
  }

  const handlePointerEnd = (event: PointerEvent<HTMLDivElement>) => {
    const state = drag.current
    const track = trackRef.current
    if (!state || state.id !== event.pointerId) return
    drag.current = null
    if (!state.moved || !track) return
    setDragging(false)
    suppressClick.current = true
    window.setTimeout(() => { suppressClick.current = false }, 0)
    const dx = event.clientX - state.startX
    const threshold = Math.min(60, Math.max(24, track.clientWidth * 0.12))
    if (dx <= -threshold && current < count - 1) goTo(current + 1)
    else if (dx >= threshold && current > 0) goTo(current - 1)
    else goTo(current)
  }

  const handleClickCapture = (event: MouseEvent<HTMLDivElement>) => {
    if (!suppressClick.current) return
    event.preventDefault()
    event.stopPropagation()
    suppressClick.current = false
  }

  return <section className="hero" aria-labelledby="hero-title" aria-roledescription={count > 1 ? 'carousel' : undefined}
    onMouseEnter={() => setHover(true)} onMouseLeave={() => setHover(false)}
    onFocus={() => setFocus(true)} onBlur={(event) => { if (!event.currentTarget.contains(event.relatedTarget)) setFocus(false) }}>
    <div ref={trackRef} className={`hero-track${dragging ? ' is-dragging' : ''}`}
      onScroll={handleScroll} onPointerDown={handlePointerDown} onPointerMove={handlePointerMove}
      onPointerUp={handlePointerEnd} onPointerCancel={handlePointerEnd} onClickCapture={handleClickCapture}
      onTouchStart={() => { scrollTarget.current = null; setTouching(true) }}
      onTouchEnd={() => setTouching(false)} onTouchCancel={() => setTouching(false)}>
      {slides.map((slide, i) => {
        const active = i === current
        return <article key={slide.id} className="hero-slide" style={artworkColor(slide)}
          data-active={active ? 'true' : undefined} aria-hidden={active ? undefined : true}>
          <div className="hero-backdrop"><ArtLayer url={slide.backdropUrl || slide.posterUrl} className={`hero-fill${slide.backdropUrl ? '' : ' hero-fill-soft'}`} eager={active} /></div>
          <div className="shell hero-content">
            <p className="eyebrow">{slide.source === 'ai' && <Sparkles size={13} aria-hidden="true" />}{slide.eyebrow}</p>
            {active ? <h1 id="hero-title"><SlideLink slide={slide} /></h1>
              : <p className="hero-heading"><SlideLink slide={slide} tabIndex={-1} /></p>}
            {slide.note && <p className="hero-note">{slide.note}</p>}
            {(slide.meta || slide.rating) && <div className="hero-meta">
              <span>{slide.meta}</span>
              <RatingMark rating={slide.rating ?? null} />
            </div>}
          </div>
        </article>
      })}
    </div>
    <div className="shell hero-chrome">
      <div className="hero-foot">
        <Link to="/curator" className="hero-curator"><Sparkles size={15} aria-hidden="true" />뭘 볼까? AI에게 묻기</Link>
        {count > 1 && <div className="hero-nav">
          <button type="button" className="hero-nav-btn" aria-label="이전 배너" onClick={() => goTo(current - 1)}><ChevronLeft size={18} aria-hidden="true" /></button>
          <div className="hero-dots">
            {slides.map((slide, i) => <button key={slide.id} type="button" className="hero-dot" aria-label={`${i + 1}번 배너: ${slide.eyebrow}`}
              aria-current={i === current ? 'true' : undefined} onClick={() => goTo(i)}><span aria-hidden="true" /></button>)}
          </div>
          <button type="button" className="hero-nav-btn" aria-label="다음 배너" onClick={() => goTo(current + 1)}><ChevronRight size={18} aria-hidden="true" /></button>
        </div>}
      </div>
    </div>
  </section>
}
