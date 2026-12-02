import { useState } from 'react'
import type { SearchItem } from './api'

export function catalogPosterUrl(item: SearchItem) {
  // The browser only asks our server for a filename, never the upstream CDN.
  const name = /^https:\/\/image\.tmdb\.org\/t\/p\/(?:w\d+|original)\/([a-zA-Z0-9_-]{1,64}\.jpg)$/.exec(item.previewUrl ?? '')?.[1]
  if (item.source === 'tmdb' && name) return `/api/catalog/posters/${name}`
}

export function DiscoverPoster({ item }: { item: SearchItem }) {
  const src = catalogPosterUrl(item)
  return <span className="qa-thumb poster large" aria-hidden="true"><i /><i />
    {src && <Poster key={src} src={src} />}
  </span>
}

function Poster({ src }: { src: string }) {
  const [failed, setFailed] = useState(false)
  return failed ? null : <img className="catalog-poster" src={src} alt="" loading="lazy" onError={() => setFailed(true)} />
}
