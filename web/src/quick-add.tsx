import { keepPreviousData, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate } from '@tanstack/react-router'
import { Command } from 'cmdk'
import { ChevronDown, PenLine, Search, X } from 'lucide-react'
import { useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from 'react'
import type { KeyboardEvent, RefObject, SyntheticEvent } from 'react'
import { ApiError, registerWork, requestKey, searchQuery, undoRegistration, workQuery, worksQuery } from './api'
import type { RegisterRequest, SearchFailure, SearchItem, Work } from './api'
import { ArtLayer } from './artwork'
import { Stars } from './detail'
import { duration, statusLabel, workLabels } from './library'
import type { WorkType } from './library'

const openEvent = 'quick-add:open'
const debounceMs = 150
const toastMs = 8000
const youtubePattern = /^(?:https?:\/\/)?(?:[\w-]+\.)?(?:youtube\.com|youtube-nocookie\.com|youtu\.be)\//i
const groupOrder = ['movie', 'tv', 'book', 'youtube'] as const satisfies readonly WorkType[]
// Mobile result tabs; 유튜브 only appears for a link (or when results somehow include videos).
type Tab = 'all' | WorkType
const tabLabels = { all: '전체', movie: '영화', tv: '드라마', book: '책', youtube: '유튜브' } satisfies Record<Tab, string>
const mobileQuery = '(max-width: 560px)'
const failureReasons = { not_configured: '키 없음', timeout: '시간 초과', unavailable: '응답 없음', not_found: '찾지 못함' } satisfies Record<SearchFailure['reason'], string>

export function openQuickAdd() {
  window.dispatchEvent(new Event(openEvent))
}

export const isMac = () => typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform || navigator.userAgent)

type Rating = Work['rating']
type Pick =
  | { kind: 'item'; item: SearchItem }
  | { kind: 'manual'; title: string; type: WorkType; sourceId: string }
type Toast =
  | { kind: 'created'; work: Work; undoToken?: string; undo?: 'pending' | 'failed' }
  | { kind: 'existing'; work: Work }
  | { kind: 'message'; text: string; error?: boolean }

const itemValue = (item: SearchItem) => `${item.type}:${item.source}:${item.sourceId}`
const manualValue = '__manual'
const moreValue = '__more'
const composing = (event: KeyboardEvent) => event.nativeEvent.isComposing || event.keyCode === 229

function useDebounced(value: string, delay: number) {
  const [debounced, setDebounced] = useState(value)
  useEffect(() => {
    const timer = window.setTimeout(() => setDebounced(value), delay)
    return () => window.clearTimeout(timer)
  }, [value, delay])
  return delay ? debounced : value
}

// Mobile sheet: a fixed height from the visible viewport. Only when the keyboard
// or browser UI shrinks the visual viewport does it follow visualViewport, so the
// sheet and its save controls stay above the keyboard; otherwise CSS (100dvh) rules.
export function useSheetViewport(open: boolean, ref: RefObject<HTMLElement | null>) {
  useEffect(() => {
    const element = ref.current
    const viewport = window.visualViewport
    if (!open || !element || !viewport) return
    const clear = () => {
      element.style.removeProperty('--qa-vh')
      element.style.removeProperty('--qa-bottom')
    }
    const update = () => {
      const covered = Math.max(0, Math.round(window.innerHeight - viewport.height - viewport.offsetTop))
      if (window.innerHeight - viewport.height < 1) {
        clear()
        return
      }
      element.style.setProperty('--qa-vh', `${Math.round(viewport.height)}px`)
      element.style.setProperty('--qa-bottom', `${covered}px`)
    }
    update()
    viewport.addEventListener('resize', update)
    viewport.addEventListener('scroll', update)
    return () => {
      viewport.removeEventListener('resize', update)
      viewport.removeEventListener('scroll', update)
      clear()
    }
  }, [open, ref])
}

function mediaList() {
  return typeof window !== 'undefined' && typeof window.matchMedia === 'function' ? window.matchMedia(mobileQuery) : null
}
function subscribeMobile(change: () => void) {
  const list = mediaList()
  list?.addEventListener('change', change)
  return () => list?.removeEventListener('change', change)
}
export function useMobile() {
  return useSyncExternalStore(subscribeMobile, () => mediaList()?.matches ?? false, () => false)
}

const lockedProps = ['position', 'top', 'left', 'width', 'overflow', 'padding-right'] as const

// iOS ignores overflow:hidden on body, so the page is pinned with position:fixed at its current
// offset. Only the properties it touches are saved and restored, then the scroll position comes back.
export function lockBodyScroll(): () => void {
  const body = document.body
  const x = window.scrollX
  const y = window.scrollY
  const saved = lockedProps.map((name) => [name, body.style.getPropertyValue(name), body.style.getPropertyPriority(name)] as const)
  const scrollbar = window.innerWidth - document.documentElement.clientWidth
  body.style.setProperty('position', 'fixed')
  body.style.setProperty('top', `${-y}px`)
  body.style.setProperty('left', `${-x}px`)
  body.style.setProperty('width', '100%')
  body.style.setProperty('overflow', 'hidden')
  // Desktop scrollbars disappear with the fixed body; pad so the page behind doesn't shift.
  if (scrollbar > 0) body.style.setProperty('padding-right', `${scrollbar}px`)
  let done = false
  return () => {
    if (done) return
    done = true
    for (const [name, value, priority] of saved) {
      if (value) body.style.setProperty(name, value, priority)
      else body.style.removeProperty(name)
    }
    window.scrollTo({ left: x, top: y, behavior: 'instant' })
  }
}

function today() {
  const now = new Date()
  return `${now.getFullYear()}.${String(now.getMonth() + 1).padStart(2, '0')}.${String(now.getDate()).padStart(2, '0')}`
}

function itemMeta(item: SearchItem) {
  if (item.type === 'youtube') return [...item.creators, item.durationSec ? duration(item.durationSec) : null].filter(Boolean).join(' · ')
  return [item.releaseDate?.slice(0, 4), ...item.creators.slice(0, 2)].filter(Boolean).join(' · ')
}

// Search previews never load remote images; registered works show same-origin artwork instead.
function Thumb({ type, large = false }: { type: WorkType; large?: boolean }) {
  return <span className={`qa-thumb ${type === 'youtube' ? 'video' : 'poster'}${large ? ' large' : ''}`} aria-hidden="true"><i /><i /></span>
}

function ResultRow({ item }: { item: SearchItem }) {
  const meta = itemMeta(item)
  return <>
    <Thumb type={item.type} large={item.type === 'youtube'} />
    <span className="qa-text"><b>{item.title}</b>{meta && <span>{meta}</span>}</span>
    {item.workId && <span className="qa-tag">기록됨</span>}
  </>
}

export function QuickAdd() {
  const client = useQueryClient()
  const navigate = useNavigate()
  const dialog = useRef<HTMLDialogElement>(null)
  const input = useRef<HTMLInputElement>(null)
  const stage = useRef<HTMLDivElement>(null)
  const opener = useRef<Element | null>(null)
  // Unconfirmed manual registrations keep their request ID, so a retry after a lost response reuses it.
  const pendingManual = useRef(new Map<string, string>())
  // Registrations whose last attempt failed; their response may have been lost after the server saved.
  const failedAttempts = useRef(new Set<string>())
  const [open, setOpen] = useState(false)
  const [term, setTerm] = useState('')
  const [pick, setPick] = useState<Pick | null>(null)
  // The list's highlighted row (cmdk value), held here so a tab switch never leaves it on a removed row.
  const [highlight, setHighlight] = useState('')
  const [rating, setRating] = useState<Rating>(null)
  const [review, setReview] = useState('')
  const [saving, setSaving] = useState(false)
  const [saveError, setSaveError] = useState(false)
  const [toast, setToast] = useState<Toast | null>(null)
  // 더 보기 belongs to one search term; a new term starts collapsed.
  const [moreFor, setMoreFor] = useState<string | null>(null)
  const [tab, setTab] = useState<Tab>('all')
  const tabList = useRef<HTMLDivElement>(null)
  const unlockScroll = useRef<(() => void) | null>(null)
  const mobile = useMobile()
  const closeToast = useCallback(() => setToast(null), [])
  useSheetViewport(open, dialog)

  const releaseScroll = useCallback(() => {
    unlockScroll.current?.()
    unlockScroll.current = null
  }, [])
  // Background scroll is locked while the sheet is open; cleanup covers every close path and unmount.
  useLayoutEffect(() => {
    if (!open) return
    unlockScroll.current ??= lockBodyScroll()
    return releaseScroll
  }, [open, releaseScroll])

  const trimmed = term.trim()
  const youtube = youtubePattern.test(trimmed)
  const query = useDebounced(trimmed, youtube ? 0 : debounceMs)
  const search = useQuery({ ...searchQuery(query), enabled: open && query !== '', placeholderData: keepPreviousData })
  const result = search.data
  const current = result?.term === trimmed && trimmed !== '' && !search.isPlaceholderData
  const stale = !current
  const searchFailed = search.isError && query === trimmed
  const allItems = trimmed ? result?.items ?? [] : []
  const showMore = moreFor !== null && moreFor === trimmed
  const items = showMore ? allItems : allItems.filter((item) => !item.more)
  const linkMode = youtube || (current && result.mode === 'youtube')
  const showTabs = mobile && trimmed !== ''
  const tabs: Tab[] = ['all', 'movie', 'tv', 'book', ...(linkMode || items.some((item) => item.type === 'youtube') ? ['youtube' as const] : [])]
  const activeTab: Tab = showTabs && tabs.includes(tab) ? tab : 'all'
  const inTab = (item: SearchItem, which: Tab = activeTab) => which === 'all' || item.type === which
  // Filtered items are not rendered at all, so cmdk can never move to or Enter-select them.
  const visible = items.filter((item) => inTab(item))
  const hiddenCount = current && !showMore ? allItems.filter((item) => item.more && inTab(item)).length : 0

  const reset = useCallback(() => {
    setTerm('')
    setMoreFor(null)
    setTab('all')
    setPick(null)
    setRating(null)
    setReview('')
    setSaving(false)
    setSaveError(false)
  }, [])

  const show = useCallback(() => {
    const element = dialog.current
    if (!element) return
    if (!element.open) {
      opener.current = document.activeElement
      if (typeof element.showModal === 'function') element.showModal()
      else element.setAttribute('open', '')
    }
    setOpen(true)
    window.requestAnimationFrame(() => input.current?.focus())
  }, [])

  const hide = useCallback(() => {
    const element = dialog.current
    if (element?.open) {
      if (typeof element.close === 'function') element.close()
      else element.removeAttribute('open')
    }
    // Restore the page now, before a following navigation resets its scroll.
    releaseScroll()
    setOpen(false)
    reset()
    const back = opener.current
    opener.current = null
    if (back instanceof HTMLElement && back.isConnected) back.focus()
  }, [reset, releaseScroll])

  useEffect(() => {
    const onKey = (event: globalThis.KeyboardEvent) => {
      if (event.isComposing || event.key.toLowerCase() !== 'k' || !(event.metaKey || event.ctrlKey) || event.altKey || event.shiftKey) return
      event.preventDefault()
      show()
    }
    window.addEventListener('keydown', onKey)
    window.addEventListener(openEvent, show)
    return () => {
      window.removeEventListener('keydown', onKey)
      window.removeEventListener(openEvent, show)
    }
  }, [show])

  useEffect(() => {
    if (pick) stage.current?.querySelector<HTMLElement>('[role="slider"]')?.focus()
  }, [pick])

  const choose = (item: SearchItem) => {
    if (item.workId) {
      hide()
      void navigate({ to: '/works/$id', params: { id: item.workId }, state: { fromApp: true } })
      return
    }
    setPick({ kind: 'item', item })
    setSaveError(false)
  }

  const manualKey = (type: WorkType, title: string) => `${type}\n${title}`
  const chooseManual = (type: WorkType = 'movie') => {
    const sourceId = pendingManual.current.get(manualKey(type, trimmed)) ?? requestKey()
    setPick({ kind: 'manual', title: trimmed, type, sourceId })
    setSaveError(false)
  }

  const back = () => {
    if (saving) return
    setPick(null)
    setSaveError(false)
    input.current?.focus()
  }

  const save = async () => {
    if (!pick || saving) return
    const text = review.trim()
    const body: RegisterRequest = pick.kind === 'manual'
      ? { type: pick.type, source: 'manual', sourceId: pick.sourceId, manual: { title: pick.title } }
      : { type: pick.item.type, source: pick.item.source, sourceId: pick.item.sourceId }
    if (rating) body.rating = rating
    if (text) body.review = text
    const key = pick.kind === 'manual' ? manualKey(pick.type, pick.title) : ''
    if (pick.kind === 'manual') pendingManual.current.set(key, pick.sourceId)
    const attempt = pick.kind === 'manual' ? `manual:${pick.sourceId}` : itemValue(pick.item)
    setSaving(true)
    setSaveError(false)
    let saved
    try {
      saved = await registerWork(body)
    } catch {
      failedAttempts.current.add(attempt)
      setSaving(false)
      setSaveError(true)
      return
    }
    if (key) pendingManual.current.delete(key)
    const retried = failedAttempts.current.delete(attempt)
    const { work, created, undoToken } = saved
    // A retry that finds its own earlier, unacknowledged insert is still this form's success.
    if (created || retried) {
      await client.cancelQueries({ queryKey: worksQuery.queryKey })
      client.setQueryData(worksQuery.queryKey, (list) => list && [work, ...list.filter((item) => item.id !== work.id)])
      if (!client.getQueryData(worksQuery.queryKey)) void client.invalidateQueries({ queryKey: worksQuery.queryKey })
      client.setQueryData(workQuery(work.id).queryKey, work)
      setToast({ kind: 'created', work, undoToken })
    } else {
      setToast({ kind: 'existing', work })
    }
    void client.invalidateQueries({ queryKey: ['search'] })
    hide()
  }

  const undo = async (work: Work, undoToken: string) => {
    setToast({ kind: 'created', work, undoToken, undo: 'pending' })
    try {
      await undoRegistration(work.id, undoToken)
    } catch (error) {
      if (error instanceof ApiError && [400, 404, 409].includes(error.status)) {
        setToast({ kind: 'message', text: error.status === 409 ? '이미 고친 기록이라 되돌릴 수 없어요.' : '되돌릴 시간이 지났어요.', error: true })
      } else {
        setToast({ kind: 'created', work, undoToken, undo: 'failed' })
      }
      return
    }
    await client.cancelQueries({ queryKey: worksQuery.queryKey })
    client.setQueryData(worksQuery.queryKey, (list) => list?.filter((item) => item.id !== work.id))
    client.removeQueries({ queryKey: workQuery(work.id).queryKey })
    void client.invalidateQueries({ queryKey: ['search'] })
    setToast({ kind: 'message', text: `‘${work.title}’ 기록을 지웠어요.` })
  }

  const onDialogKey = (event: KeyboardEvent<HTMLDialogElement>) => {
    if (event.key !== 'Escape' || composing(event)) return
    event.preventDefault()
    if (pick) back()
    else hide()
  }

  const onStageKey = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key !== 'Enter' || composing(event)) return
    const target = event.target as HTMLElement
    if (target.tagName === 'BUTTON' || target.tagName === 'SELECT') return
    event.preventDefault()
    void save()
  }

  const onCancel = (event: SyntheticEvent<HTMLDialogElement>) => {
    event.preventDefault()
    if (pick) back()
    else hide()
  }

  const onTabKey = (event: KeyboardEvent<HTMLDivElement>) => {
    // cmdk's root handles Enter/Home/End for the list; keys on a tab stay with the tabs.
    if (event.key === 'Enter' || event.key === ' ') {
      event.stopPropagation()
      return
    }
    const index = tabs.indexOf(activeTab)
    const next = { ArrowLeft: index - 1, ArrowRight: index + 1, Home: 0, End: tabs.length - 1 }[event.key]
    if (next === undefined) return
    event.preventDefault()
    event.stopPropagation()
    const target = tabs[(next + tabs.length) % tabs.length] ?? 'all'
    setTab(target)
    tabList.current?.querySelector<HTMLElement>(`[data-tab="${target}"]`)?.focus()
  }

  const grouped = groupOrder.map((type) => [type, visible.filter((item) => item.type === type)] as const).filter(([, list]) => list.length)
  const failures = current ? result.failures : []
  const showManual = trimmed !== '' && result?.mode !== 'youtube' && !youtube && (current || searchFailed)
  const pickedType = pick ? pick.kind === 'manual' ? pick.type : pick.item.type : 'movie'
  const pickedTitle = pick ? pick.kind === 'manual' ? pick.title : pick.item.title : ''
  const status = statusLabel(pickedType, rating ? 'done' : 'wishlist')
  const pickedValue = pick ? pick.kind === 'manual' ? manualValue : itemValue(pick.item) : undefined
  // Rows in screen order. When the highlighted row is gone (tab switch, results that turned
  // current while already on screen), the first row is highlighted instead, as cmdk does on mount.
  const rows = [...grouped.flatMap(([, list]) => list.map(itemValue)), ...(hiddenCount ? [moreValue] : []), ...(showManual ? [manualValue] : [])]
  const selected = pickedValue ?? (current && !rows.includes(highlight) ? rows[0] ?? '' : highlight)

  return <>
    <dialog ref={dialog} className="quick-add" aria-label="작품 기록" onKeyDown={onDialogKey} onCancel={onCancel}
      onClick={(event) => { if (event.target === event.currentTarget) hide() }}>
      {open && <div className="qa-panel">
        <Command shouldFilter={false} loop label="작품 검색" className="qa-command" value={selected}
          onValueChange={(value) => { if (!pick) setHighlight(value) }}>
          <div className="qa-input">
            <Search size={18} aria-hidden="true" />
            <Command.Input ref={input} value={term} placeholder="제목이나 유튜브 링크" aria-describedby="qa-hint"
              onValueChange={(value) => { setTerm(value); setMoreFor(null); setTab('all'); if (pick) back() }}
              onFocus={() => { if (pick && !saving) setPick(null) }} />
            <button type="button" className="qa-close" onClick={hide} aria-label="닫기"><kbd>esc</kbd><X size={18} aria-hidden="true" /></button>
          </div>
          {showTabs && <div className={stale ? 'qa-tabs qa-stale' : 'qa-tabs'} role="tablist" aria-label="결과 분류" ref={tabList}
            inert={!!pick} onKeyDown={onTabKey}>
            {tabs.map((value) => {
              const count = items.filter((item) => inTab(item, value)).length
              const active = value === activeTab
              return <button key={value} type="button" role="tab" data-tab={value} aria-selected={active} tabIndex={active ? 0 : -1}
                aria-label={`${tabLabels[value]} ${count}개`} className={count ? 'qa-tab' : 'qa-tab qa-tab-empty'}
                // Keep focus (and the phone keyboard) in the search input when tapping a tab.
                onMouseDown={(event) => event.preventDefault()} onClick={() => setTab(value)}>
                {tabLabels[value]}<span className="qa-count num">{count}</span>
              </button>
            })}
          </div>}
          <Command.List label="검색 결과" className="qa-list" inert={!!pick} aria-busy={search.isFetching}>
            {!trimmed && <p className="qa-note">영화, 드라마, 책을 한 번에 찾아요.</p>}
            {trimmed && stale && !searchFailed && <p className="qa-note" role="status">찾는 중…</p>}
            {searchFailed && <div className="qa-note qa-error"><p role="alert">검색하지 못했어요.</p>
              <button type="button" className="button" onClick={() => void search.refetch()}>다시 검색</button></div>}
            {current && !allItems.length && <p className="qa-note">{result.mode === 'youtube' ? '영상을 찾지 못했어요.' : '검색 결과가 없어요.'}</p>}
            {current && !visible.length && !!hiddenCount && <p className="qa-note">딱 맞는 결과가 없어요.</p>}
            {current && !!allItems.length && activeTab !== 'all' && !visible.length && !hiddenCount &&
              <p className="qa-note">{tabLabels[activeTab]} 결과가 없어요.</p>}
            {grouped.map(([type, list]) => <Command.Group key={type} heading={workLabels[type]} className={stale ? 'qa-stale' : undefined}>
              {list.map((item) => <Command.Item key={itemValue(item)} value={itemValue(item)} disabled={stale} onSelect={() => choose(item)}
                className={item.type === 'youtube' ? 'qa-item qa-video' : 'qa-item'}>
                <ResultRow item={item} />
                <kbd className="qa-enter" aria-hidden="true">↵</kbd>
              </Command.Item>)}
            </Command.Group>)}
            {!!hiddenCount && <Command.Item value={moreValue} onSelect={() => setMoreFor(trimmed)} className="qa-item qa-more">
              <span className="qa-thumb poster manual" aria-hidden="true"><ChevronDown size={16} /></span>
              <span className="qa-text"><b>결과 더 보기</b><span>{hiddenCount}개 더 있어요</span></span>
              <kbd className="qa-enter" aria-hidden="true">↵</kbd>
            </Command.Item>}
            {showManual && <Command.Group heading="직접 추가">
              <Command.Item value={manualValue} onSelect={() => chooseManual()} className="qa-item">
                <span className="qa-thumb poster manual" aria-hidden="true"><PenLine size={16} /></span>
                <span className="qa-text"><b>‘{trimmed}’ 직접 추가</b><span>검색 없이 제목만 기록해요</span></span>
                <kbd className="qa-enter" aria-hidden="true">↵</kbd>
              </Command.Item>
            </Command.Group>}
            {!!failures.length && <p className="qa-note qa-failures">
              {failures.map((failure) => `${workLabels[failure.type]} ${failureReasons[failure.reason]}`).join(' · ')}
            </p>}
          </Command.List>
        </Command>
        {pick ? <div className="qa-stage" ref={stage} role="group" aria-label={`${pickedTitle} 기록`} onKeyDown={onStageKey}>
          <div className="qa-foot">
            <Stars rating={rating} change={(next) => setRating((value) => next(value))} />
            <span>상태 <b>{status}</b></span>
            {!!rating && <span>완료일 <b className="num">{today()}</b></span>}
          </div>
          <div className="qa-extra">
            <input type="text" className="qa-review" aria-label="한줄평 (선택)" placeholder="한 줄 남기기… (선택)" maxLength={1000} value={review}
              onChange={(event) => setReview(event.currentTarget.value)} />
            {pick.kind === 'manual' && <select className="qa-type" aria-label="종류" value={pick.type} onChange={(event) => {
              const type = groupOrder.find((value) => value === event.currentTarget.value)
              if (type) chooseManual(type)
            }}>{groupOrder.map((type) => <option key={type} value={type}>{workLabels[type]}</option>)}</select>}
            <button type="button" className="button qa-save" onClick={() => void save()} disabled={saving}>
              {saving ? '저장 중…' : saveError ? '다시 시도' : '저장'}
            </button>
          </div>
          {saveError && <p className="qa-save-error" role="alert">저장하지 못했어요. 다시 시도해 주세요.</p>}
          <p className="qa-keys" id="qa-hint"><kbd>1</kbd>~<kbd>5</kbd> 별점 · <kbd>←</kbd><kbd>→</kbd> 0.5 · <kbd>Tab</kbd> 한줄평 · <kbd>↵</kbd> 저장 · <kbd>esc</kbd> 뒤로</p>
        </div> : <p className="qa-keys" id="qa-hint"><kbd>↑</kbd><kbd>↓</kbd> 이동 · <kbd>↵</kbd> 선택 · <kbd>esc</kbd> 닫기</p>}
      </div>}
    </dialog>
    {toast && <QuickToast toast={toast} close={closeToast} undo={undo} />}
  </>
}

function QuickToast({ toast, close, undo }: { toast: Toast; close: () => void; undo: (work: Work, token: string) => Promise<void> }) {
  const [held, setHeld] = useState(false)
  const busy = toast.kind === 'created' && toast.undo === 'pending'
  useEffect(() => {
    if (held || busy) return
    const timer = window.setTimeout(close, toastMs)
    return () => window.clearTimeout(timer)
  }, [toast, held, busy, close])
  // The list refetches on the artwork event, so the toast picks up the stored poster when it lands.
  const listed = useQuery({ ...worksQuery, enabled: false }).data
  const work = toast.kind === 'message' ? undefined : listed?.find((item) => item.id === toast.work.id) ?? toast.work
  return <div className="qa-toast" onMouseEnter={() => setHeld(true)} onMouseLeave={() => setHeld(false)}
    onFocus={() => setHeld(true)} onBlur={(event) => { if (!event.currentTarget.contains(event.relatedTarget)) setHeld(false) }}>
    {work && <span className={`qa-toast-art${work.type === 'youtube' ? ' video' : ''}`}><ArtLayer url={work.posterUrl} /></span>}
    {toast.kind === 'created' && <>
      <p role="status">‘{toast.work.title}’ 기록했어요.{toast.undo === 'failed' && <span className="qa-toast-error"> 되돌리지 못했어요.</span>}</p>
      {toast.undoToken && <button type="button" className="button" disabled={busy} onClick={() => { if (toast.undoToken) void undo(toast.work, toast.undoToken) }}>
        {toast.undo === 'failed' ? '다시 되돌리기' : '되돌리기'}
      </button>}
    </>}
    {toast.kind === 'existing' && <>
      <p role="status">이미 기록한 작품이에요. 기존 기록은 그대로예요.</p>
      <Link className="button" to="/works/$id" params={{ id: toast.work.id }} state={{ fromApp: true }} onClick={close}>열기</Link>
    </>}
    {toast.kind === 'message' && <p role={toast.error ? 'alert' : 'status'} className={toast.error ? 'qa-toast-error' : undefined}>{toast.text}</p>}
    <button type="button" className="qa-toast-close" aria-label="알림 닫기" onClick={close}><X size={16} aria-hidden="true" /></button>
  </div>
}
