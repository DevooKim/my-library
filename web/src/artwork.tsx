import { Link, useRouterState } from '@tanstack/react-router'
import { Layers, Star } from 'lucide-react'
import { useLayoutEffect, useRef, useState } from 'react'
import type { CSSProperties } from 'react'
import { workLabels, youtubeMeta } from './library'
import type { GroupedWork, Work } from './library'
import { PlatformName } from './platforms'

type Shape = 'poster' | 'video' | 'landscape'

export function artworkColor(work: { color?: string }): CSSProperties {
  return work.color && /^#[0-9a-f]{6}$/i.test(work.color) ? { '--art-color': work.color } as CSSProperties : {}
}

export function artworkName(scope: string, id: string) {
  return `art-${scope}-${encodeURIComponent(id).replace(/%/g, '_')}`
}

const localImage = (url?: string) => url?.startsWith('/') && !url.startsWith('//') && !/[\s\\]/.test(url) ? url : undefined

// The latest pictures shown, held in memory so that a list can be painted together with them when the
// person comes back to it. Fetched and decoded again, as new ones are, every card would flash empty first.
const shown = new Map<string, HTMLImageElement>()
const shownMax = 240

function keepShown(src: string) {
  const picture = shown.get(src) ?? Object.assign(new Image(), { src })
  shown.delete(src)
  shown.set(src, picture)
  const [oldest] = shown.keys()
  if (shown.size > shownMax && oldest) shown.delete(oldest)
}

function Picture({ src, eager, onError }: { src: string; eager: boolean; onError?: () => void }) {
  const [again] = useState(() => shown.has(src))
  return <img src={src} alt="" decoding={again ? 'sync' : 'async'} loading={eager ? 'eager' : 'lazy'} fetchPriority={eager ? 'high' : undefined}
    onLoad={() => keepShown(src)} onError={(event) => { event.currentTarget.hidden = true; onError?.() }} />
}

export function ArtLayer({ url, className = '', eager = false, onError }: { url?: string; className?: string; eager?: boolean; onError?: () => void }) {
  const src = localImage(url)
  return <div className={`art-layer ${className}`} aria-hidden="true">
    {src && <Picture key={src} src={src} eager={eager} onError={onError} />}
  </div>
}

export function Artwork({ work, shape, name, eager, children }: {
  work: Pick<Work, 'type' | 'backdropUrl' | 'posterUrl'> & { color?: string }; shape: Shape; name?: string; eager?: boolean; children?: React.ReactNode;
}) {
  const isBook = work.type === 'book'
  const isVideo = work.type === 'youtube'
  const landscape = shape === 'landscape'
  const still = landscape && !isBook && !isVideo ? localImage(work.backdropUrl) : undefined
  const [failedStill, setFailedStill] = useState<string>()
  const hasStill = still && failedStill !== still
  const insetCover = landscape && !isVideo && !hasStill
  const bookPoster = shape === 'poster' && isBook
  const image = hasStill ? still : localImage(work.posterUrl)
  return <div className={`artwork ${shape}${insetCover ? ' inset-cover' : ''}`} style={{ ...artworkColor(work), viewTransitionName: name }}>
    <ArtLayer url={image} className={insetCover || bookPoster ? 'blur-fill' : ''} eager={eager} onError={hasStill ? () => setFailedStill(still) : undefined} />
    {(insetCover || bookPoster) && <ArtLayer url={work.posterUrl} className={bookPoster ? 'book-cover' : 'landscape-cover'} eager={eager} />}
    {!image && (isVideo || (!landscape && !isBook)) && <div className={`art-placeholder ${isVideo ? 'video-bars' : ''}`} aria-hidden="true"><i /><i /></div>}
    {children}
  </div>
}

export function RatingMark({ rating }: { rating: number | null }) {
  if (!rating) return null
  return <span className="rating-mark" aria-label={`별점 ${(rating / 2).toFixed(1)}점`}><Star size={14} fill="currentColor" aria-hidden="true" />{(rating / 2).toFixed(1)}</span>
}

// Movies and TV show where they were watched (the user's own choice, never a provider guess).
// Without one, landscape cards say OTT for both; posters keep no type slot.
function screenPlatform(work: Work) {
  return (work.type === 'movie' || work.type === 'tv') && work.platform ? work.platform : null
}

export function WorkCard({ work, shape, scope, gallery = false, seriesCount = 1, seriesTitle, ratingOverride }: {
  work: Work; shape: Shape; scope: string; gallery?: boolean; seriesCount?: number; seriesTitle?: string; ratingOverride?: number | null
}) {
  const name = artworkName(scope, work.id)
  const grouped = seriesCount > 1
  const displayTitle = grouped && seriesTitle ? seriesTitle : work.title
  const rating = ratingOverride !== undefined ? ratingOverride : work.rating
  const meta = shape === 'video' ? youtubeMeta(work) : ''
  const platform = screenPlatform(work)
  // Landscape cards always had a type slot; posters show one only for a chosen platform.
  const typeSlot = shape === 'landscape' || platform !== null
  const typeLabel = work.type === 'movie' || work.type === 'tv' ? 'OTT' : workLabels[work.type]
  // Only the pressed card grows into its page. With a name on each, every card is drawn on its own, over the tab bar.
  const pressed = useRouterState({ select: (state) => state.location.state.artwork === name })
  return <Link to="/works/$id" params={{ id: work.id }} state={{ artwork: name, fromApp: true }}
    className={`work-card card-${shape}${gallery ? ' gallery-card' : ''}${grouped ? ' is-series' : ''}`} aria-label={displayTitle}
    aria-description={[grouped ? `시리즈 ${seriesCount}편` : '', meta, platform, rating ? `별점 ${(rating / 2).toFixed(1)}점` : ''].filter(Boolean).join(' · ') || undefined}>
    <Artwork work={work} shape={shape} name={pressed ? name : undefined}>
      <div className="card-overlay" aria-hidden="true">
        {typeSlot && <span className="overlay-type" data-platform={platform ? '' : undefined}>
          {platform ? <PlatformName platform={platform} /> : typeLabel}
        </span>}
        <span className="overlay-title">{displayTitle}</span>
        {(rating || grouped) && <span className="card-stats">
          <RatingMark rating={rating} />
          {grouped && <span className="series-count"><Layers size={13} aria-hidden="true" />{seriesCount}편</span>}
        </span>}
      </div>
    </Artwork>
    <div className="card-caption">
      <span className="caption-title">{displayTitle}</span>
      {meta && <span className="caption-meta">{meta}</span>}
      {/* Touch devices have no hover overlay: the poster's chosen platform shows here instead. */}
      {platform && shape === 'poster' && <span className="caption-platform"><PlatformName platform={platform} /></span>}
      {(rating || grouped) && <span className="card-stats">
        <RatingMark rating={rating} />
        {grouped && <span className="series-count"><Layers size={13} aria-hidden="true" />{seriesCount}편</span>}
      </span>}
    </div>
  </Link>
}

const aspect = (work: Work) => work.type === 'youtube' ? 16 / 9 : 2 / 3
const gap = 10

export function galleryRows(works: Work[], width: number) {
  const target = Math.max(124, Math.min(width / 3.5, 232))
  const rows: Work[][] = []
  let row: Work[] = []
  let ratio = 0
  for (const work of works) {
    row.push(work)
    ratio += aspect(work)
    if (target * ratio + gap * (row.length - 1) >= width) {
      rows.push(row)
      row = []
      ratio = 0
    }
  }
  if (row.length) {
    const previous = rows.at(-1)
    if (previous && ratio * target < width / 2) previous.push(...row)
    else rows.push(row)
  }
  return rows
}

export function GalleryWall({ works, items }: { works?: Work[]; items?: GroupedWork[] }) {
  const entries: GroupedWork[] = items ?? (works ?? []).map((work) => ({ work, seriesCount: 1, rating: work.rating }))
  const byId = new Map(entries.map((entry) => [entry.work.id, entry]))
  const list = entries.map((entry) => entry.work)
  const ref = useRef<HTMLDivElement>(null)
  const [width, setWidth] = useState(0)
  useLayoutEffect(() => {
    const wall = ref.current
    if (!wall) return
    const update = () => setWidth(wall.clientWidth)
    const observer = new ResizeObserver(update)
    update()
    observer.observe(wall)
    return () => observer.disconnect()
  }, [])
  return <div className="gallery-wall" data-layout="b" ref={ref}>
    {width > 0 && galleryRows(list, width).map((row) => <div className="gallery-row" key={row[0]?.id}
      style={{ gap, maxWidth: row.reduce((sum, work) => sum + 320 * aspect(work), gap * (row.length - 1)), gridTemplateColumns: row.map((work) => `minmax(0, ${aspect(work)}fr)`).join(' ') }}>
      {row.map((work) => {
        const entry = byId.get(work.id)
        return <WorkCard key={work.id} work={work} shape={work.type === 'youtube' ? 'video' : 'poster'} scope="wall" gallery
          seriesCount={entry?.seriesCount} seriesTitle={entry?.seriesTitle} ratingOverride={entry?.rating} />
      })}
    </div>)}
  </div>
}
