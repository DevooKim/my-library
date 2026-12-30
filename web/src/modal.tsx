import { X } from 'lucide-react'
import { useEffect, useLayoutEffect, useRef } from 'react'
import type { PointerEvent, ReactNode, RefObject } from 'react'
import { useMobile } from './mobile'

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

// The grip of the phone sheet. Pulled down far or fast enough it closes the sheet; let go sooner and it returns.
export function SheetGrip({ sheet, close }: { sheet: RefObject<HTMLElement | null>; close: () => void }) {
  const start = useRef<{ y: number; time: number } | null>(null)
  const release = async (event: PointerEvent<HTMLDivElement>, cancelled = false) => {
    const from = start.current
    const element = sheet.current
    start.current = null
    if (!from || !element) return
    const pulled = Math.max(0, event.clientY - from.y)
    const closes = !cancelled && (pulled > 96 || (pulled > 24 && pulled / Math.max(1, event.timeStamp - from.time) > 0.5))
    const calm = window.matchMedia('(prefers-reduced-motion: reduce)').matches
    if (pulled && !calm && typeof element.animate === 'function') {
      const move = element.animate([{ transform: `translateY(${pulled}px)` }, { transform: closes ? 'translateY(100%)' : 'none' }], { duration: 160, easing: 'ease-out' })
      if (closes) await move.finished.catch(() => undefined)
    }
    element.style.removeProperty('transform')
    if (closes) close()
  }
  return <div className="qa-grip" aria-hidden="true"
    onPointerDown={(event) => {
      if (event.button !== 0 || !event.isPrimary) return
      event.currentTarget.setPointerCapture(event.pointerId)
      start.current = { y: event.clientY, time: event.timeStamp }
    }}
    onPointerMove={(event) => {
      if (start.current) sheet.current?.style.setProperty('transform', `translateY(${Math.max(0, event.clientY - start.current.y)}px)`)
    }}
    onPointerUp={(event) => void release(event)} onPointerCancel={(event) => void release(event, true)} />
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

// A panel over the page: in the middle of wide screens, a sheet from the bottom on phones. Esc, a press
// outside, the close button and the grip close it. Focus then returns to where it was, as the browser does.
export function Modal({ label, head, close, children }: { label: string; head: ReactNode; close: () => void; children: ReactNode }) {
  const dialog = useRef<HTMLDialogElement>(null)
  const mobile = useMobile()
  useSheetViewport(true, dialog)
  // Before paint, and undone before the router puts the page behind back to its place.
  useLayoutEffect(() => {
    const element = dialog.current
    if (!element) return
    if (typeof element.showModal === 'function') element.showModal()
    else element.setAttribute('open', '')
    const unlock = lockBodyScroll()
    return () => {
      if (typeof element.close === 'function') element.close()
      unlock()
    }
  }, [])
  return <dialog ref={dialog} className="modal" aria-label={label}
    onCancel={(event) => { event.preventDefault(); close() }}
    onClick={(event) => { if (event.target === event.currentTarget) close() }}>
    {mobile && <SheetGrip sheet={dialog} close={close} />}
    <div className="modal-head">
      {head}
      <button type="button" className="modal-close" aria-label="닫기" onClick={close}><X size={20} aria-hidden="true" /></button>
    </div>
    {children}
  </dialog>
}
