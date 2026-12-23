import { hasDesktopMenu, runDesktopMenuItem } from '../desktop/WindowsTitleBar'

// Radar Desktop owns the zoom and saves it (cmd/desktop/zoom.go). On Windows
// and Linux its web view can't be zoomed from outside, so Desktop sends the
// zoom and the page scales itself. The copy kept here only lets the next load
// start at the right size; Desktop sends the real value after every load.
const ZOOM_KEY = 'radar-desktop-zoom'

function applyZoom(zoom: number) {
  document.body.style.zoom = zoom === 1 ? '' : String(zoom)
  document.body.style.setProperty('--radar-zoom', String(zoom))
}

export function installDesktopZoom() {
  let copy = NaN
  try {
    copy = Number(localStorage.getItem(ZOOM_KEY))
  } catch { /* storage blocked: Desktop sends the zoom after the load */ }
  if (copy >= 0.5 && copy <= 2) applyZoom(copy)

  window.addEventListener('radar:desktop-zoom', (e) => {
    const zoom = (e as CustomEvent<number>).detail
    applyZoom(zoom)
    try {
      if (zoom === 1) localStorage.removeItem(ZOOM_KEY)
      else localStorage.setItem(ZOOM_KEY, String(zoom))
    } catch { /* storage blocked: the next load starts at 100% until Desktop sends the zoom */ }
  })
}

/** The View menu item a Windows zoom key stands for, if any. */
export function zoomMenuItem(e: Pick<KeyboardEvent, 'key' | 'ctrlKey' | 'altKey' | 'metaKey'>): string | null {
  if (!e.ctrlKey || e.altKey || e.metaKey) return null
  if (e.key === '=' || e.key === '+') return 'View/Zoom In'
  if (e.key === '-' || e.key === '_') return 'View/Zoom Out'
  return null
}

// Ctrl+= / Ctrl+- for the Windows desktop app. The View menu registers these
// accelerators, but Wails' Windows key table has no entry for "=" or "-", so
// they are silently dropped, and WebView2's own zoom keys are off. The page
// runs the menu item instead. Elsewhere the native accelerators work, so this
// only runs inside WebView2.
//
// Inside a terminal Ctrl+- is readline's undo, so the key is left to xterm
// there; View → Zoom still works.
export function installDesktopZoomShortcuts() {
  if (!hasDesktopMenu()) return
  window.addEventListener('keydown', (e) => {
    const item = zoomMenuItem(e)
    if (!item || (e.target as Element | null)?.closest?.('.xterm')) return
    e.preventDefault()
    runDesktopMenuItem(item)
  }, true)
}
