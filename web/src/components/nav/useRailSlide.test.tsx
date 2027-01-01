// @vitest-environment jsdom
import { act, useState } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { useRailSlide } from './useRailSlide'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let root: Root
let shell: HTMLElement
let zoom: number
let calm: boolean
let controlsHidden: boolean
// Where the running slide has each element now, on top of its laid-out place.
let offsets: Map<Element, number>
const slides: { id: string; from: string; finish: () => void; cancelled: boolean }[] = []

function Shell() {
  const [pinned, setPinned] = useState(true)
  const [column, setColumn] = useState<HTMLElement | null>(null)
  const capture = useRailSlide(pinned, column)
  return (
    <div>
      <aside data-width={pinned ? 176 : 56}>
        <button onClick={() => { capture(); setPinned((p) => !p) }} />
      </aside>
      <div id="column" ref={setColumn}>
        <div data-rail-slide="right" id="controls" />
        <div style={{ position: 'absolute' }} id="drawer" />
        <p id="text" />
      </div>
    </div>
  )
}

beforeEach(async () => {
  zoom = 1
  calm = false
  controlsHidden = false
  offsets = new Map()
  slides.length = 0
  Object.defineProperty(document.body, 'currentCSSZoom', { configurable: true, get: () => zoom })
  vi.stubGlobal('matchMedia', () => ({ matches: calm }))
  // A 1000px window: the column starts where the sidebar ends, and the drawer and
  // the controls (which gain a button on the wider page) end at the right edge.
  vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
    const rail = Number(shell.querySelector('aside')!.dataset.width)
    const place = { column: [rail, 1000], controls: [rail === 56 ? 760 : 800, 1000], drawer: [600, 1000] }[this.id] ?? [0, 0]
    if (this.id === 'controls' && controlsHidden) return new DOMRect()
    const moved = offsets.get(this) ?? 0
    const left = (place[0] + moved) * zoom
    const right = (place[1] + moved) * zoom
    return { left, right, width: right - left } as DOMRect
  })
  Element.prototype.animate = vi.fn(function (this: Element, frames: Keyframe[]) {
    const slide = { id: this.id, from: String(frames[0].transform), finish: () => {}, cancelled: false }
    const finished = new Promise<void>((resolve, reject) => {
      slide.finish = resolve
      Object.assign(slide, { reject })
    })
    slides.push(slide)
    return {
      finished,
      finish: () => slide.finish(),
      cancel: () => {
        slide.cancelled = true
        offsets.delete(this)
        ;(slide as unknown as { reject: () => void }).reject()
      },
    } as unknown as Animation
  }) as unknown as Element['animate']
  const host = document.body.appendChild(document.createElement('div'))
  root = createRoot(host)
  shell = host
  await act(async () => root.render(<Shell />))
  shell = host.firstElementChild as HTMLElement
})

afterEach(async () => {
  await act(async () => root.unmount())
  document.body.replaceChildren()
  delete (Element.prototype as { animate?: unknown }).animate
  delete (document.body as { currentCSSZoom?: number }).currentCSSZoom
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const toggle = () => shell.querySelector('button')!.click()
const started = () => slides.filter((s) => !s.cancelled).map((s) => [s.id, s.from])
const both = [
  ['column', 'translateX(120px)'],
  ['drawer', 'translateX(-120px)'],
  ['controls', 'translateX(-120px)'],
]

it('slides the page from where it was and keeps what is pinned right in place', async () => {
  await act(async () => toggle())
  expect(started()).toEqual(both)
  expect(shell).toHaveProperty('dataset.railSliding', '')
  await act(async () => slides.forEach((s) => s.finish()))
  expect(shell.dataset.railSliding).toBeUndefined()
})

it('measures in the page’s own pixels when the desktop app is zoomed', async () => {
  zoom = 1.5
  await act(async () => toggle())
  expect(started()).toEqual(both)
})

it('carries on from where the page is when toggled mid-slide', async () => {
  await act(async () => toggle())
  offsets.set(document.getElementById('column')!, 40)
  await act(async () => toggle())
  expect(started()[0]).toEqual(['column', 'translateX(-80px)'])
  // The interrupted slide ending must not undress the one now running.
  expect(shell.dataset.railSliding).toBe('')
})

it('settles at once on a key or press, unless it is the sidebar being used', async () => {
  const button = shell.querySelector('button')!
  const text = document.getElementById('text')!
  const key = (name: string) => new KeyboardEvent('keydown', { key: name, bubbles: true })
  const press = () => new MouseEvent('pointerdown', { bubbles: true })
  const settles = async (on: Element, event: Event) => {
    await act(async () => toggle())
    await act(async () => on.dispatchEvent(event))
    const settled = shell.dataset.railSliding === undefined
    await act(async () => slides.forEach((s) => s.finish()))
    return settled
  }
  expect(await settles(button, key('Enter'))).toBe(false)
  expect(await settles(button, press())).toBe(false)
  // The toggle still has focus when a shortcut follows the click on it.
  expect(await settles(button, key('k'))).toBe(true)
  expect(await settles(text, key('Enter'))).toBe(true)
  expect(await settles(text, press())).toBe(true)
})

it('does not fly in a header part that only shows on the wider page', async () => {
  controlsHidden = true
  // Shown once the click has been handled, as the wider layout shows it.
  document.body.addEventListener('click', () => { controlsHidden = false }, { once: true })
  await act(async () => toggle())
  expect(started()).toEqual(both.slice(0, 2))
})

it('does not slide with reduced motion', async () => {
  calm = true
  await act(async () => toggle())
  expect(slides).toEqual([])
  expect(shell.dataset.railSliding).toBeUndefined()
})
