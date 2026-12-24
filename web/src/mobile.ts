import { useSyncExternalStore } from 'react'

// Phones, the same width as the stylesheet's phone block. Only for places whose markup differs there;
// anything CSS can do alone stays in styles.css.
const mobileQuery = '(max-width: 560px)'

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
