import { hasDesktopMenu, runDesktopMenuItem } from '../desktop/WindowsTitleBar'
import { createTabStorage } from './tabStorage'

const ZOOM_KEY = 'radar-desktop-zoom'

// Radar Desktop owns the zoom and saves it (cmd/desktop/zoom.go). On Windows the
// web view starts at the saved zoom and can't change it while running, so after
// a change the page scales itself by the difference: Desktop sends an event, and
// puts the difference in the address it opens. The tab's copy is for the page
// reloading itself.
export function installDesktopZoom() {
  if (!hasDesktopMenu()) return
  const tab = createTabStorage()
  const applyZoom = (zoom: number) => {
    document.body.style.zoom = zoom === 1 ? '' : String(zoom)
    document.body.style.setProperty('--radar-zoom', String(zoom))
    document.documentElement.classList.toggle('radar-zoomed-in', zoom > 1)
    tab.set(ZOOM_KEY, String(zoom))
  }

  const opened = /^#desktop-zoom=([\d.]+)$/.exec(window.location.hash)?.[1]
  if (opened) window.history.replaceState(window.history.state, '', window.location.pathname + window.location.search)
  const zoom = Number(opened ?? tab.get(ZOOM_KEY))
  if (zoom >= 0.25 && zoom <= 4) applyZoom(zoom)

  window.addEventListener('radar:desktop-zoom', (e) => applyZoom((e as CustomEvent<number>).detail))
}

/** The page's own scale. Pointer positions and innerWidth ignore it. */
export const pageZoom = () => document.body.currentCSSZoom ?? 1

/** The window's width in the page's own pixels. */
export const pageWidth = () => window.innerWidth / pageZoom()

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
