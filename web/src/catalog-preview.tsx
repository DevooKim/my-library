import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { catalogDetailQuery } from './api'
import type { SearchItem } from './api'
import { duration, workLabels } from './library'

export function DiscoverPoster({ item }: { item: SearchItem }) {
  // The browser only asks our server for a filename, never the upstream CDN.
  const name = /^https:\/\/image\.tmdb\.org\/t\/p\/(?:w\d+|original)\/([a-zA-Z0-9_-]{1,64}\.jpg)$/.exec(item.previewUrl ?? '')?.[1]
  return <span className="qa-thumb poster large" aria-hidden="true"><i /><i />
    {item.source === 'tmdb' && name && <Poster key={name} name={name} />}
  </span>
}

function Poster({ name }: { name: string }) {
  const [failed, setFailed] = useState(false)
  return failed ? null : <img className="catalog-poster" src={`/api/catalog/posters/${name}`} alt="" loading="lazy" onError={() => setFailed(true)} />
}

export function CatalogDetails({ item }: { item: SearchItem }) {
  const [open, setOpen] = useState(false)
  const query = useQuery({ ...catalogDetailQuery(item), enabled: open })
  const data = query.data
  const work = data ?? item
  const meta = [workLabels[work.type], work.releaseDate,
    work.runtimeMin && `${work.runtimeMin}분`, work.episodeCount && `${work.episodeCount}화`,
    work.episodeRuntime && `회당 ${work.episodeRuntime}분`, work.durationSec && duration(work.durationSec),
    work.pageCount && `${work.pageCount}쪽`, ...(data?.genres ?? [])].filter(Boolean).join(' · ')

  return <details className="catalog-preview" onToggle={(event) => setOpen(event.currentTarget.open)}>
    <summary>상세 보기<span className="sr-only">: {item.title}</span></summary>
    {open && <>
      <h3>{work.title}</h3>
      {work.originalTitle && work.originalTitle !== work.title && <p>{work.originalTitle}</p>}
      <p>{meta}</p>
      {work.creators.length > 0 && <p>{work.creators.join(', ')}</p>}
      {!!data?.cast.length && <p>출연: {data.cast.join(', ')}</p>}
      {work.description && <p className="catalog-copy">{work.description}</p>}
      {query.isFetching && !data && <p role="status">상세 정보를 불러오는 중…</p>}
      {query.isError && <p>상세 정보를 불러오지 못했어요. <button className="button" type="button" onClick={() => void query.refetch()}>다시 시도</button></p>}
    </>}
  </details>
}
