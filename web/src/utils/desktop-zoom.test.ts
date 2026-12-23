// @vitest-environment jsdom
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { installDesktopZoom, installDesktopZoomShortcuts, zoomMenuItem } from './desktop-zoom'

const ZOOM_KEY = 'radar-desktop-zoom'

const key = (k: string, mods: Partial<KeyboardEventInit> = {}) =>
  ({ key: k, ctrlKey: true, altKey: false, metaKey: false, ...mods }) as KeyboardEvent

// Both installers add window listeners; each test drops the ones it added.
let added: Parameters<typeof window.removeEventListener>[] = []

beforeEach(() => {
  const add = window.addEventListener.bind(window)
  vi.spyOn(window, 'addEventListener').mockImplementation((...args: Parameters<typeof add>) => {
    added.push(args as (typeof added)[number])
    add(...args)
  })
})

afterEach(() => {
  added.forEach((args) => window.removeEventListener(...args))
  added = []
  vi.restoreAllMocks()
  sessionStorage.clear()
  window.history.replaceState(null, '', '/')
  document.body.removeAttribute('style')
  document.documentElement.removeAttribute('class')
  document.body.innerHTML = ''
  delete (window as unknown as { chrome?: unknown }).chrome
})

function inWebView2() {
  const postMessage = vi.fn()
  ;(window as unknown as { chrome: unknown }).chrome = { webview: { postMessage } }
  return postMessage
}

describe('zoomMenuItem', () => {
  it('maps Ctrl+= / Ctrl++ to Zoom In and Ctrl+- / Ctrl+_ to Zoom Out', () => {
    expect(zoomMenuItem(key('='))).toBe('View/Zoom In')
    expect(zoomMenuItem(key('+'))).toBe('View/Zoom In')
    expect(zoomMenuItem(key('-'))).toBe('View/Zoom Out')
    expect(zoomMenuItem(key('_'))).toBe('View/Zoom Out')
  })

  it('ignores other keys and modifier combinations', () => {
    expect(zoomMenuItem(key('0'))).toBeNull()
    expect(zoomMenuItem(key('=', { ctrlKey: false }))).toBeNull()
    expect(zoomMenuItem(key('=', { altKey: true }))).toBeNull()
    expect(zoomMenuItem(key('=', { metaKey: true }))).toBeNull()
  })
})

describe('installDesktopZoomShortcuts', () => {
  const press = (target: EventTarget, k: string) =>
    target.dispatchEvent(new KeyboardEvent('keydown', { key: k, ctrlKey: true, bubbles: true, cancelable: true }))

  it('runs the menu item inside WebView2, but not from a terminal', () => {
    const postMessage = inWebView2()
    installDesktopZoomShortcuts()

    press(document.body, '=')
    press(document.body, '-')
    expect(postMessage.mock.calls).toEqual([
      ['EE{"name":"radar:titlebar:invoke","data":["View/Zoom In"]}'],
      ['EE{"name":"radar:titlebar:invoke","data":["View/Zoom Out"]}'],
    ])
    // Desktop answers with the zoom to apply; the page doesn't guess it.
    expect(document.body.style.zoom).toBe('')

    document.body.innerHTML = '<div class="xterm"><textarea></textarea></div>'
    press(document.querySelector('textarea')!, '=')
    expect(postMessage).toHaveBeenCalledTimes(2)
  })

  it('leaves the keys to a browser', () => {
    installDesktopZoomShortcuts()
    expect(press(document.body, '=')).toBe(true)
  })
})

describe('installDesktopZoom', () => {
  const send = (zoom: number) => window.dispatchEvent(new CustomEvent('radar:desktop-zoom', { detail: zoom }))
  const applied = () => [document.body.style.zoom, document.body.style.getPropertyValue('--radar-zoom')]
  beforeEach(() => {
    inWebView2()
  })

  it('opens at the zoom in the address and removes it from there', () => {
    window.history.replaceState(null, '', '/?namespace=team-a#desktop-zoom=1.3')
    installDesktopZoom()
    expect(applied()).toEqual(['1.3', '1.3'])
    expect(window.location.href).toMatch(/\/\?namespace=team-a$/)
  })

  it('keeps the zoom when the page reloads itself', () => {
    installDesktopZoom()
    send(1.2)
    expect(applied()).toEqual(['1.2', '1.2'])

    document.body.removeAttribute('style')
    installDesktopZoom()
    expect(applied()).toEqual(['1.2', '1.2'])
  })

  it('takes the address over what the tab remembers, also at 100%', () => {
    sessionStorage.setItem(ZOOM_KEY, '1.5')
    window.history.replaceState(null, '', '/#desktop-zoom=1')
    installDesktopZoom()
    expect(applied()).toEqual(['', '1'])
    expect(sessionStorage.getItem(ZOOM_KEY)).toBe('1')
  })

  // 200% to 50% and 50% to 200% within one run.
  it.each(['0.25', '4'])('restores %s times the zoom Desktop started at', (copy) => {
    sessionStorage.setItem(ZOOM_KEY, copy)
    installDesktopZoom()
    expect(applied()).toEqual([copy, copy])
  })

  it.each(['', 'abc', '0', '5'])('leaves the page alone when the tab holds %j', (copy) => {
    sessionStorage.setItem(ZOOM_KEY, copy)
    installDesktopZoom()
    expect(applied()).toEqual(['', ''])
  })

  it('does nothing in a browser', () => {
    delete (window as unknown as { chrome?: unknown }).chrome
    window.history.replaceState(null, '', '/#desktop-zoom=2')
    installDesktopZoom()
    send(1.5)
    expect(applied()).toEqual(['', ''])
  })

  it('leaves a page Desktop did not open alone', () => {
    window.history.replaceState(null, '', '/resources/pods#logs')
    installDesktopZoom()
    expect(applied()).toEqual(['', ''])
    expect(window.location.hash).toBe('#logs')
  })
})

// Zooming the body scales vh with it. The title bar rules only apply on Windows,
// the one place the page scales itself.
describe('window heights in a zoomed page', () => {
  it('divide the zoom back out', () => {
    const css = readFileSync(join(dirname(fileURLToPath(import.meta.url)), '../index.css'), 'utf8')
    const heights = [...css.matchAll(/html\.radar-custom-titlebar[^{]*\{[^}]*\}/g)]
      .flatMap(([rule]) => rule.match(/height:[^;]*vh[^;]*/g) ?? [])
    expect(heights).toHaveLength(3)
    for (const height of heights) expect(height).toContain('100vh / var(--radar-zoom, 1) - var(--radar-titlebar-h)')
  })

  it('has the rules that keep the page from outgrowing the window', () => {
    const css = readFileSync(join(dirname(fileURLToPath(import.meta.url)), '../index.css'), 'utf8')
    expect(css.match(/html\.radar-custom-titlebar body \{[^}]*\}/)?.[0]).toContain('min-height: 0;')
    expect(css.match(/html\.radar-custom-titlebar #radar \{[^}]*\}/)?.[0]).toContain('overflow: clip;')
  })

  it('keeps the zoom change itself out of the reduced-motion transitions', () => {
    const css = readFileSync(join(dirname(fileURLToPath(import.meta.url)), '../index.css'), 'utf8')
    const reduced = css.slice(css.indexOf('*, *::before, *::after {\n    animation-duration: 0.01ms'))
    expect(reduced.slice(0, reduced.indexOf('\n}\n'))).toMatch(/\n {2}body \{\s*transition-property: none !important;/)
  })

  it('caps the confirm dialogs at a start zoom too, when the page is not scaling itself', () => {
    const css = readFileSync(join(dirname(fileURLToPath(import.meta.url)), '../index.css'), 'utf8')
    const cap = [...css.matchAll(/([^{}]*)\{\s*max-height: calc\(100vh[^}]*\}/g)].map(([, selectors]) => selectors.replace(/\/\*[\s\S]*?\*\//g, '').split(',\n').map((x) => x.trim())).flat()
    expect(cap).toContain('html.radar-custom-titlebar .confirm-dialog')
    for (const name of ['ActionConfirmDialog', 'ReviewedActionDialog']) {
      const source = readFileSync(join(dirname(fileURLToPath(import.meta.url)), `../../../packages/k8s-ui/src/components/shared/${name}.tsx`), 'utf8')
      expect(source).toMatch(/confirm-dialog flex/)
    }
  })

  it('caps other dialogs only while zoomed in', () => {
    inWebView2()
    installDesktopZoom()
    const zoomedIn = [0.9, 1.2, 1].map((zoom) => {
      window.dispatchEvent(new CustomEvent('radar:desktop-zoom', { detail: zoom }))
      return document.documentElement.classList.contains('radar-zoomed-in')
    })
    expect(zoomedIn).toEqual([false, true, false])
  })
})
