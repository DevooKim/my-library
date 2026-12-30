import { useQuery } from '@tanstack/react-query'
import { Link, useNavigate, useRouter, useRouterState } from '@tanstack/react-router'
import { UserRound } from 'lucide-react'
import type { ComponentProps, ReactNode } from 'react'
import { personQuery } from './api'
import type { PersonItem, PersonRef } from './api'
import { Artwork, RatingMark } from './artwork'
import { catalogPosterUrl, Thumb } from './catalog-preview'
import { inCollection, statusLabel, useWorks } from './library'
import { Modal } from './modal'

declare module '@tanstack/react-router' {
  interface HistoryState { person?: PersonRef }
}

type Role = NonNullable<PersonItem['role']>
const jobs = { director: '감독', creator: '제작', writer: '작가', cast: '배우' } satisfies Record<Role, string>
const parts = { director: '감독', creator: '제작', writer: '각본', cast: '출연' } satisfies Record<Role, string>

export function jobLabel(type: PersonRef['type'], role?: Role) {
  return type === 'book' ? '저자' : type === 'youtube' ? '채널' : role && jobs[role]
}

export function PersonPhoto({ url }: { url?: string }) {
  const src = catalogPosterUrl({ source: 'tmdb', sourceId: '', previewUrl: url })
  return src ? <Thumb type="movie" src={src} /> : <span className="qa-thumb poster manual" aria-hidden="true"><UserRound size={16} /></span>
}

// Shows a person's works over the current page, as a history entry of its own: back closes them, and
// coming back from one of the works finds them open again.
export function useOpenPerson() {
  const navigate = useNavigate()
  return (person: PersonRef) => void navigate({
    to: '.', search: true, state: (previous) => ({ ...previous, person }), resetScroll: false, viewTransition: false,
  })
}

export function PersonView() {
  const person = useRouterState({ select: (state) => state.location.state.person })
  const router = useRouter()
  // History state outlives deploys and the router does not check it.
  if (typeof person?.name !== 'string') return null
  return <PersonDialog key={`${person.type}:${person.id}:${person.name}`} person={person} close={() => router.history.back()} />
}

function PersonDialog({ person, close }: { person: PersonRef; close: () => void }) {
  const { data: works = [] } = useWorks()
  const found = useQuery(personQuery(person))
  const items = found.data?.items ?? []
  const recorded = new Set(items.map((item) => item.workId))
  // By name first, so they show before the provider answers and without it.
  const mine = works.filter((work) => inCollection(work, person.type)
    && (work.creators.includes(person.name) || work.cast?.includes(person.name) || recorded.has(work.id)))
  const others = items.filter((item) => !item.workId)
  const job = jobLabel(person.type, found.data?.role)
  return <Modal label={person.name} close={close} head={<>
    {person.type === 'screen' && <PersonPhoto url={found.data?.previewUrl} />}
    <div className="person-name"><h2>{person.name}</h2>{job && <p>{job}</p>}</div>
  </>}>
    <div className="modal-body">
      {mine.length > 0 && <Section title="내 보관함" count={mine.length}>
        {mine.map((work) => <li key={work.id}>
          <Link to="/works/$id" params={{ id: work.id }} state={{ fromApp: true }} className="person-work">
            <Card work={work} title={work.title}>{work.rating ? <RatingMark rating={work.rating} /> : statusLabel(work.type, work.status)}</Card>
          </Link>
        </li>)}
      </Section>}
      {others.length > 0 && <Section title={mine.length ? '다른 작품' : '작품'} count={others.length}>
        {others.map((item) => <li key={`${item.type}:${item.sourceId}`}>
          <Link to="/catalog/$type/$source/$sourceId" params={{ type: item.type, source: item.source, sourceId: item.sourceId }}
            state={{ fromApp: true }} className="person-work">
            <Card work={{ type: item.type, posterUrl: catalogPosterUrl(item) }} title={item.title}>
              {[item.releaseDate?.slice(0, 4), person.type === 'screen' && parts[item.role]].filter(Boolean).join(' · ')}
            </Card>
          </Link>
        </li>)}
      </Section>}
      {found.isLoading && <p className="person-note" role="status">작품을 찾는 중…</p>}
      {found.isError && <p className="person-note" role="alert">다른 작품을 불러오지 못했어요. <button type="button" onClick={() => void found.refetch()}>다시 시도</button></p>}
      {found.data?.more && <p className="person-note">많이 알려진 작품만 보여 줘요.</p>}
      {!mine.length && !others.length && !found.isLoading && !found.isError && <p className="person-note">찾은 작품이 없어요.</p>}
    </div>
  </Modal>
}

function Section({ title, count, children }: { title: string; count: number; children: ReactNode }) {
  return <section className="person-section" aria-label={title}>
    <h3>{title} <span>{count}편</span></h3>
    <ul className="person-works">{children}</ul>
  </section>
}

function Card({ work, title, children }: { work: ComponentProps<typeof Artwork>['work']; title: string; children: ReactNode }) {
  return <>
    <Artwork work={work} shape={work.type === 'youtube' ? 'video' : 'poster'} />
    <span className="person-title">{title}</span>
    <span className="person-meta">{children}</span>
  </>
}
