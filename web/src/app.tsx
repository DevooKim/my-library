import {
  createRootRoute, createRoute, createRouter, Link, Navigate, notFound, Outlet, useElementScrollRestoration, useRouter, useRouterState,
} from '@tanstack/react-router'
import type { RouterHistory } from '@tanstack/react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { ArrowLeft, ArrowRight, Layers, LibraryBig, Plus } from 'lucide-react'
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { AccountMenu, BackupPage, LoginPage, OfflineBanner, ServerNeeded } from './account'
import { ApiError, catalogDetailQuery } from './api'
import { GalleryWall, WorkCard } from './artwork'
import { CuratorPage } from './curator'
import { CatalogDetails, WorkDetails } from './detail'
import { useWorkEvents } from './events'
import { HomeBanner } from './home-banner'
import { useExpiryWatch, useResetWhenSignedOut, useSession } from './session'
import { isMac, openQuickAdd, QuickAdd } from './quick-add'
import { saveSettings, SettingsPage, useSettings } from './settings'
import { currentMonth, StatsPage, validStatsPeriod } from './stats'
import type { StatsSearch } from './stats'
import { discardFailedSave, retryEntrySave, useEntrySaves } from './entry-saves'
import { collectionLabels, filterWorks, groupWorks, libraryPageSize, statuses, useWork, useWorks } from './library'
import type { Collection, GroupedWork, Sort, Status } from './library'

// The "전체" layout (A/B) is an account setting now, not a URL value: an old ?layout=b link
// would otherwise override what every device agreed on. Such links still open, as the setting says.
interface LibrarySearch {
  type?: Collection
  sort?: Sort
  status?: Status
  q?: string
}

const collections = ['all', 'screen', 'youtube', 'book'] as const
const shelves = ['screen', 'youtube', 'book'] as const
const statusFilters = { wishlist: '찜 목록', in_progress: '진행 중', done: '완료', dropped: '중단' } satisfies Record<Status, string>

// Personal screens only mount while signed in, so the event stream and quick-add close on sign-out.
function Root() {
  useExpiryWatch()
  const { state, session, refetch } = useSession()
  useResetWhenSignedOut(state === 'anon')
  const { pathname, href } = useRouterState({ select: (router) => router.location })
  if (pathname === '/login') return <Outlet />
  if (state === 'loading') return <p className="boot-message" role="status">확인하는 중…</p>
  if (state === 'offline') return <ServerNeeded retry={() => void refetch()} />
  if (state === 'anon') {
    return <Navigate to="/login" replace search={session?.ended === 'logout' || href === '/' ? { reason: session?.ended }
      : { next: href, reason: session?.ended }} />
  }
  return <AuthedShell />
}

function AuthedShell() {
  useWorkEvents()
  const { settings } = useSettings()
  return <div className={settings.alwaysTitles ? 'always-titles' : undefined}>
      <a className="skip-link" href="#content">본문 바로가기</a>
      <header className="topbar">
        <div className="shell topbar-inner">
          <Link to="/" className="brand" aria-label="my-library 홈"><LibraryBig size={22} aria-hidden="true" />my-library</Link>
          <nav className="main-nav" aria-label="주 메뉴">
            <Link to="/" activeOptions={{ exact: true }}>홈</Link>
            <Link to="/library">보관함</Link>
            <Link to="/stats">통계</Link>
            <Link to="/curator">추천</Link>
          </nav>
          <div className="header-actions">
            <AccountMenu />
            <AddButton className="add-button" shortcut />
          </div>
        </div>
      </header>
      <OfflineBanner />
      <main id="content" tabIndex={-1}><Outlet /></main>
      <SaveFeedback />
      <QuickAdd />
    </div>
}

function SaveFeedback() {
  const client = useQueryClient()
  const saves = useEntrySaves()
  const unsaved = saves.size > 0
  useEffect(() => {
    if (!unsaved) return
    const warn = (event: BeforeUnloadEvent) => { event.preventDefault(); event.returnValue = true }
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [unsaved])
  if (!unsaved) return null
  const failed = [...saves].filter(([, save]) => save.failed)
  return <div className="save-feedback">
    {saves.size > failed.length && <p role="status">기록을 저장하는 중…</p>}
    {failed.map(([id, save]) => <div key={id} className="save-error">
      <p role="alert">{save.title}: 저장하지 못했어요.</p>
      <button type="button" className="button" onClick={() => retryEntrySave(client, id)}>다시 저장</button>
      <button type="button" className="button" onClick={() => discardFailedSave(client, id)}>이번 변경 취소</button>
    </div>)}
  </div>
}

function LoadMessage({ error, retry }: { error: Error | null; retry: () => void }) {
  return <div className="shell page-message">
    {error ? <><p role="alert">작품을 불러오지 못했어요.</p><button type="button" className="button" onClick={retry}>다시 불러오기</button></>
      : <p role="status">작품을 불러오는 중…</p>}
  </div>
}

function AddButton({ className, shortcut = false }: { className: string; shortcut?: boolean }) {
  return <button type="button" className={className} aria-label="작품 기록" aria-keyshortcuts={shortcut ? (isMac() ? 'Meta+K' : 'Control+K') : undefined} onClick={openQuickAdd}>
    <Plus size={19} aria-hidden="true" />{shortcut && <span className="add-label" aria-hidden="true">기록 <kbd>{isMac() ? '⌘K' : 'Ctrl K'}</kbd></span>}
  </button>
}

function Empty({ message }: { message: string }) {
  return <div className="empty"><p>{message}</p><AddButton className="button" /></div>
}

function Shelf({ title, items, shape, scope, collection }: {
  title: string; items: GroupedWork[]; shape: 'landscape' | 'poster' | 'video'; scope: string; collection?: Collection;
}) {
  return <section className="shelf" aria-labelledby={`shelf-${scope}`}>
    <div className="shelf-heading">
      <h2 id={`shelf-${scope}`}>{title}</h2>
      {collection && <Link to="/library" search={{ type: collection }} aria-label={`${title} 모두 보기`}>모두 보기 <ArrowRight size={15} aria-hidden="true" /></Link>}
    </div>
    {items.length ? <div className={`shelf-rail rail-${shape}`} data-scroll-restoration-id={`rail-${scope}`}>
      {items.map((entry) => <WorkCard key={entry.work.id} work={entry.work} shape={shape} scope={scope}
        seriesCount={entry.seriesCount} seriesTitle={entry.seriesTitle} ratingOverride={entry.rating} />)}
    </div> : <Empty message="아직 작품이 없어요." />}
  </section>
}

function Home() {
  const { data, error, refetch } = useWorks()
  const { settings } = useSettings()
  if (!data) return <LoadMessage error={error} retry={() => void refetch()} />
  const works = filterWorks(data, 'all')
  const featured = works[0]
  return <>
    {featured ? <HomeBanner works={works} /> : <div className="shell page-message"><h1>홈</h1><Empty message="아직 작품이 없어요." /></div>}
    {featured && <div className="shell home-shelves">
      <Shelf title="보는 중" items={groupWorks(works.filter((work) => work.status === 'in_progress'), settings.groupSeries)} shape="landscape" scope="watching" />
      <Shelf title="찜 목록" items={groupWorks(works.filter((work) => work.status === 'wishlist'), settings.groupSeries)} shape="landscape" scope="wishlist" />
      {shelves.map((type) => <Shelf key={type} title={collectionLabels[type]} items={groupWorks(filterWorks(works, type), settings.groupSeries)}
        shape={type === 'youtube' ? 'video' : 'poster'} scope={`home-${type}`} collection={type} />)}
    </div>}
  </>
}

const visibleKey = 'library-visible:'

function readVisible(key: string) {
  try {
    const value = Number(sessionStorage.getItem(visibleKey + key))
    return Number.isInteger(value) && value > libraryPageSize ? value : libraryPageSize
  } catch {
    return libraryPageSize
  }
}

function writeVisible(key: string, count: number) {
  try { sessionStorage.setItem(visibleKey + key, String(count)) } catch { /* storage may be blocked */ }
}

// The router restores scroll once, right after render. A short page (data still loading, first batch
// only) would clamp it, so keep re-applying the saved offset while the page grows, until the user scrolls.
function useRestoreScroll(saved: number, hasMore: boolean, showMore: () => void) {
  const latest = useRef({ hasMore, showMore })
  useEffect(() => { latest.current = { hasMore, showMore } })
  useLayoutEffect(() => {
    if (saved <= 0) return
    let stopped = false
    // Growing waits for the observer: a child may still be measuring (the gallery wall) and look short.
    const apply = (grow = true) => {
      if (stopped) return
      const max = document.documentElement.scrollHeight - window.innerHeight
      if (max < saved - 1 && grow && latest.current.hasMore) latest.current.showMore()
      else window.scrollTo({ top: Math.min(saved, Math.max(max, 0)), behavior: 'instant' })
    }
    const stop = () => {
      stopped = true
      observer.disconnect()
      window.clearTimeout(timer)
      for (const type of interactions) window.removeEventListener(type, stop)
    }
    const interactions = ['wheel', 'touchstart', 'keydown', 'pointerdown'] as const
    const observer = new ResizeObserver(() => apply())
    const timer = window.setTimeout(stop, 3000)
    for (const type of interactions) window.addEventListener(type, stop, { passive: true })
    observer.observe(document.body)
    apply(false)
    return stop
  }, [saved])
}

function LibraryResults({ items, rawCount, total, type, layout, signature, reset }: {
  items: GroupedWork[]; rawCount: number; total: number; type: Collection; layout: 'a' | 'b'; signature: string; reset: () => void;
}) {
  const router = useRouter()
  const locationKey = () => router.latestLocation.state.__TSR_key ?? router.latestLocation.href
  const [view, setView] = useState(() => ({ signature, count: readVisible(locationKey()) }))
  const savedScroll = useElementScrollRestoration({ getElement: () => window })
  const [saved] = useState(savedScroll?.scrollY ?? 0)
  const count = view.signature === signature ? view.count : libraryPageSize
  if (view.signature !== signature) setView({ signature, count })
  const hasMore = count < items.length
  const showMore = useCallback(() => setView((previous) => ({ ...previous, count: previous.count + libraryPageSize })), [])
  const first = useRef(true)
  useEffect(() => {
    if (first.current) { first.current = false; return }
    window.scrollTo({ top: 0, behavior: 'instant' })
  }, [signature])
  useEffect(() => writeVisible(locationKey(), count))
  useRestoreScroll(saved, hasMore, showMore)
  const sentinel = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const node = sentinel.current
    if (!node || !hasMore || typeof IntersectionObserver === 'undefined') return
    const observer = new IntersectionObserver((entries) => { if (entries.some((entry) => entry.isIntersecting)) showMore() }, { rootMargin: '900px 0px' })
    observer.observe(node)
    return () => observer.disconnect()
  }, [hasMore, count, showMore])
  const shown = items.slice(0, count)
  const shape = type === 'all' ? 'landscape' : type === 'youtube' ? 'video' : 'poster'
  if (!items.length) return <div className="empty"><p>{total ? '조건에 맞는 작품이 없어요.' : '아직 작품이 없어요.'}</p>
    {total ? <button type="button" className="button" onClick={reset}>조건 지우기</button> : <AddButton className="button" />}</div>
  const groupedNote = items.length < rawCount ? ` (총 ${rawCount}편)` : ''
  return <>
    <p className="result-count" role="status">{items.length}개{hasMore ? ` 중 ${shown.length}개 표시` : ''}{groupedNote}</p>
    {type === 'all' && layout === 'b' ? <GalleryWall items={shown} />
      : <div className={`work-grid grid-${shape}`} data-layout={type === 'all' ? 'a' : undefined}>
        {shown.map((entry) => <WorkCard key={entry.work.id} work={entry.work} shape={shape} scope={`grid-${type}`}
          seriesCount={entry.seriesCount} seriesTitle={entry.seriesTitle} ratingOverride={entry.rating} />)}
      </div>}
    {hasMore && <div className="load-more" ref={sentinel}><button type="button" className="button" onClick={showMore}>더 보기</button></div>}
  </>
}

function Library() {
  const { type = 'all', sort = 'recent', status, q = '' } = libraryRoute.useSearch()
  const navigate = libraryRoute.useNavigate()
  const client = useQueryClient()
  const { data, error, refetch } = useWorks()
  // Wait for the layout too: switching A to B after the first render would break scroll restoration.
  const { settings, ready } = useSettings()
  const layout = settings.libraryLayout
  // Only an active IME composition is local; completed input belongs to the current history entry.
  const [composition, setComposition] = useState<string>()
  const composing = useRef(false)
  const draft = composition ?? q
  const works = useMemo(() => data ? filterWorks(data, type, status, sort, draft) : [], [data, type, status, sort, draft])
  const grouped = useMemo(() => groupWorks(works, settings.groupSeries), [works, settings.groupSeries])
  if (!data || !ready) return <LoadMessage error={error} retry={() => void refetch()} />
  const setSearch = (patch: LibrarySearch) => void navigate({ search: (previous) => ({ ...previous, ...patch }), replace: true, resetScroll: false, viewTransition: false })
  const search = (value: string) => {
    if (composing.current) setComposition(value)
    else setSearch({ q: value || undefined })
  }
  const reset = () => {
    composing.current = false
    setComposition(undefined)
    void navigate({ search: (previous) => ({ type: previous.type }), replace: true, resetScroll: false, viewTransition: false })
  }
  return <div className="shell library-page">
    <h1>보관함</h1>
    <nav className="type-nav" aria-label="작품 유형">
      {collections.map((value) => <Link key={value} to="/library" search={(previous) => ({ ...previous, type: value === 'all' ? undefined : value })}
        activeOptions={{ exact: true, includeSearch: true }} aria-current={type === value ? 'page' : undefined}
        replace viewTransition={false} resetScroll={false}>{collectionLabels[value]}</Link>)}
    </nav>
    <div className="library-toolbar">
      <input type="search" aria-label="보관함 검색" placeholder="제목, 만든 사람, 한줄평" value={draft}
        onChange={(event) => search(event.target.value)}
        onCompositionStart={(event) => { composing.current = true; setComposition(event.currentTarget.value) }}
        onCompositionEnd={(event) => { composing.current = false; setComposition(undefined); search(event.currentTarget.value) }} />
      <div className="filters">
        <select aria-label="상태 필터" value={status ?? ''} onChange={(event) => setSearch({ status: statuses.find((item) => item === event.target.value) })}>
          <option value="">모든 상태</option>{statuses.map((item) => <option key={item} value={item}>{statusFilters[item]}</option>)}
        </select>
        <select aria-label="정렬" value={sort} onChange={(event) => {
          const value = event.target.value
          if (value === 'recent' || value === 'rating' || value === 'title') setSearch({ sort: value })
        }}><option value="recent">최신순</option><option value="rating">별점순</option><option value="title">제목순</option></select>
        <button type="button" className="group-toggle" aria-pressed={settings.groupSeries}
          onClick={() => void saveSettings(client, { groupSeries: !settings.groupSeries }).catch(() => undefined)}>
          <Layers size={15} aria-hidden="true" />시리즈 묶기
        </button>
      </div>
    </div>
    <LibraryResults items={grouped} rawCount={works.length} total={data.length} type={type} layout={layout}
      signature={`${type}|${status ?? ''}|${sort}|${draft}|${settings.groupSeries ? 'g' : 'f'}`} reset={reset} />
  </div>
}

function DetailFrame({ children }: { children: ReactNode }) {
  const router = useRouter()
  const fromApp = useRouterState({ select: (state) => state.location.state.fromApp })
  return <div className="detail-wrap">
    <div className="shell detail-nav">
      {fromApp ? <button type="button" className="back-link" onClick={() => router.history.back()}><ArrowLeft size={18} aria-hidden="true" />뒤로</button>
        : <Link className="back-link" to="/library"><ArrowLeft size={18} aria-hidden="true" />보관함</Link>}
    </div>
    {children}
  </div>
}

function StoredDetails({ id, artwork }: { id: string; artwork?: string }) {
  const { data: work, error, refetch } = useWork(id)
  if (error instanceof ApiError && error.status === 404) throw notFound()
  return work ? <WorkDetails key={id} work={work} artwork={artwork} /> : <LoadMessage error={error} retry={() => void refetch()} />
}

function DetailRoute() {
  const { id } = workRoute.useParams()
  const artwork = useRouterState({ select: (state) => state.location.state.artwork })
  return <DetailFrame><StoredDetails id={id} artwork={artwork} /></DetailFrame>
}

function CatalogRoute() {
  const { type, source, sourceId } = catalogRoute.useParams()
  const { data: item, error, refetch } = useQuery(catalogDetailQuery({ type, source, sourceId }))
  if (error instanceof ApiError && error.status === 404) throw notFound()
  return <DetailFrame>
    {item?.workId ? <StoredDetails id={item.workId} />
      : item ? <CatalogDetails key={`${type}:${source}:${sourceId}`} item={item} />
        : <LoadMessage error={error} retry={() => void refetch()} />}
  </DetailFrame>
}

function StatsRoute() {
  const { period } = statsRoute.useSearch()
  const navigate = statsRoute.useNavigate()
  return <StatsPage period={period ?? currentMonth()} onPeriod={(next) => void navigate({ search: { period: next }, resetScroll: false, viewTransition: false })} />
}

function NotFound() {
  return <div className="shell page-message"><h1>작품을 찾을 수 없어요.</h1><Link to="/library">보관함으로</Link></div>
}

const rootRoute = createRootRoute({ component: Root, notFoundComponent: NotFound })
const homeRoute = createRoute({ getParentRoute: () => rootRoute, path: '/', component: Home })
const libraryRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/library',
  component: Library,
  validateSearch: (search: Record<string, unknown>): LibrarySearch => ({
    type: shelves.find((value) => value === search.type),
    sort: search.sort === 'rating' || search.sort === 'title' ? search.sort : undefined,
    status: statuses.find((value) => value === search.status),
    q: typeof search.q === 'string' ? search.q : undefined,
  }),
})
const workRoute = createRoute({ getParentRoute: () => rootRoute, path: '/works/$id', component: DetailRoute })
const catalogRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/catalog/$type/$source/$sourceId',
  params: {
    parse: ({ type, source, sourceId }) => {
      const kind = (['tv', 'movie', 'youtube', 'book'] as const).find((value) => value === type)
      const provider = (['tmdb', 'youtube', 'kakao', 'naver'] as const).find((value) => value === source)
      if (!kind || !provider) throw notFound()
      return { type: kind, source: provider, sourceId }
    },
  },
  component: CatalogRoute,
})
const statsRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/stats',
  component: StatsRoute,
  validateSearch: (search: Record<string, unknown>): StatsSearch => ({ period: validStatsPeriod(search.period) }),
})
const curatorRoute = createRoute({ getParentRoute: () => rootRoute, path: '/curator', component: CuratorPage })
const backupRoute = createRoute({ getParentRoute: () => rootRoute, path: '/backup', component: BackupPage })
const settingsRoute = createRoute({ getParentRoute: () => rootRoute, path: '/settings', component: SettingsPage })
const loginRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/login',
  component: LoginPage,
  validateSearch: (search: Record<string, unknown>): { next?: string; reason?: 'expired' | 'logout' } => ({
    next: typeof search.next === 'string' ? search.next : undefined,
    reason: search.reason === 'expired' || search.reason === 'logout' ? search.reason : undefined,
  }),
})
const routeTree = rootRoute.addChildren([homeRoute, libraryRoute, workRoute, catalogRoute, statsRoute, curatorRoute, backupRoute, settingsRoute, loginRoute])

export function makeRouter(history?: RouterHistory) {
  return createRouter({ routeTree, history, scrollRestoration: true, defaultViewTransition: true })
}

declare module '@tanstack/react-router' {
  interface Register { router: ReturnType<typeof makeRouter> }
  interface HistoryState { artwork?: string; fromApp?: boolean }
}
