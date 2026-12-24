import { useState } from 'react'
import type { SearchItem } from './api'

// The browser only asks our server, by the image's own name, never the upstream CDN.
export function catalogPosterUrl({ source, sourceId, previewUrl = '' }: Pick<SearchItem, 'source' | 'sourceId' | 'previewUrl'>) {
  if (source === 'tmdb') {
    const name = /^https:\/\/image\.tmdb\.org\/t\/p\/(?:w\d+|original)\/([a-zA-Z0-9_-]{1,64}\.jpg)$/.exec(previewUrl)?.[1]
    if (name) return `/api/catalog/posters/${name}`
  }
  if (source === 'kakao') {
    const [, id, stamp] = /^https:\/\/t1\.daumcdn\.net\/lbook\/image\/(\d{1,12})\?timestamp=(\d{8,14})$/.exec(previewUrl) ?? []
    if (id && stamp) return `/api/catalog/covers/${id}-${stamp}.jpg`
  }
  if (source === 'youtube' && /^[\w-]{11}$/.test(sourceId)) return `/api/catalog/videos/${sourceId}.jpg`
}

export function DiscoverPoster({ item }: { item: SearchItem }) {
  return <Thumb type={item.type} src={catalogPosterUrl(item)} large />
}

// The bars stand in for a missing or broken picture.
export function Thumb({ type, src, large = false }: { type: SearchItem['type']; src?: string; large?: boolean }) {
  return <span className={`qa-thumb ${type === 'youtube' ? 'video' : 'poster'}${large ? ' large' : ''}`} aria-hidden="true"><i /><i />
    {src && <Poster key={src} src={src} />}
  </span>
}

function Poster({ src }: { src: string }) {
  const [failed, setFailed] = useState(false)
  return failed ? null : <img className="catalog-poster" src={src} alt="" loading="lazy" onError={() => setFailed(true)} />
}
