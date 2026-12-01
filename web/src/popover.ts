import { useEffect, useRef } from 'react'
import type { RefObject } from 'react'

// Shared closing rules for every app-owned dropdown and popover. root holds the trigger and the
// panel. A press or touch outside, or focus landing outside (Tab included), closes quietly so the
// click or the new focus goes where the user meant. Escape closes and returns focus to the trigger.
// Native selects, dialogs and confirmations keep their own behavior.
export function useDismiss(open: boolean, close: () => void, root: RefObject<HTMLElement | null>, trigger: RefObject<HTMLElement | null>) {
  const latest = useRef(close)
  useEffect(() => { latest.current = close })
  useEffect(() => {
    if (!open) return
    const outside = (target: EventTarget | null) => !(target instanceof Node && root.current?.contains(target))
    // Capture: a press on another control closes this one before that control reacts.
    const onPointer = (event: PointerEvent) => { if (outside(event.target)) latest.current() }
    // focusin, not focusout: Safari does not focus a clicked button, so relatedTarget is no guide.
    const onFocus = (event: FocusEvent) => { if (outside(event.target)) latest.current() }
    // Bubble phase: a nested handler that already used Escape (and prevented it) wins.
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.defaultPrevented) return
      event.preventDefault()
      latest.current()
      trigger.current?.focus()
    }
    document.addEventListener('pointerdown', onPointer, true)
    document.addEventListener('focusin', onFocus)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('pointerdown', onPointer, true)
      document.removeEventListener('focusin', onFocus)
      document.removeEventListener('keydown', onKey)
    }
  }, [open, root, trigger])
}
