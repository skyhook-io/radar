// @vitest-environment jsdom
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
  document.body.innerHTML = ''
  delete (window as unknown as { chrome?: unknown }).chrome
})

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
    const postMessage = vi.fn()
    ;(window as unknown as { chrome: unknown }).chrome = { webview: { postMessage } }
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

  it.each(['', 'abc', '0', '5'])('leaves the page alone when the tab holds %j', (copy) => {
    sessionStorage.setItem(ZOOM_KEY, copy)
    installDesktopZoom()
    expect(applied()).toEqual(['', ''])
  })

  it('leaves a page Desktop did not open alone', () => {
    window.history.replaceState(null, '', '/resources/pods#logs')
    installDesktopZoom()
    expect(applied()).toEqual(['', ''])
    expect(window.location.hash).toBe('#logs')
  })
})
