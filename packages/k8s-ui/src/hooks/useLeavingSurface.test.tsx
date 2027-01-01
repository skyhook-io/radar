// @vitest-environment jsdom
import { act, useRef } from 'react'
import { createPortal } from 'react-dom'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it } from 'vitest'
import { useAnimatedUnmount } from './useAnimatedUnmount'
import { useLeavingSurface } from './useLeavingSurface'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

function Drawer({ open }: { open: boolean }) {
  const ref = useRef<HTMLDivElement>(null)
  const { shouldRender, isLeaving } = useAnimatedUnmount(open, 300)
  const surface = useLeavingSurface(ref, isLeaving)
  return shouldRender && <div ref={ref} data-drawer {...surface}><button>inside</button>{createPortal(<button id="confirm">confirm</button>, document.body)}</div>
}

let root: Root
const render = (open: boolean) => act(async () => root.render(<><button id="row">row</button><Drawer open={open} /></>))
const drawer = () => document.querySelector('[data-drawer]')!
const row = () => document.getElementById('row')!
const inside = () => drawer().querySelector('button')!

beforeEach(() => {
  const host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
})
afterEach(async () => {
  await act(async () => root.unmount())
  document.body.replaceChildren()
})

it('takes input from the moment it opens, and none once it closes, even before it has slid in', async () => {
  await render(true)
  expect(drawer().hasAttribute('inert')).toBe(false)
  await render(false)
  expect(drawer().hasAttribute('inert')).toBe(true)
  await render(true)
  expect(drawer().hasAttribute('inert')).toBe(false)
})

it('gives focus back to where it came from as it closes', async () => {
  await render(true)
  row().focus()
  inside().focus()
  await render(false)
  expect(document.activeElement).toBe(row())
})

it('leaves focus alone when it is somewhere else', async () => {
  await render(true)
  row().focus()
  inside().focus()
  const other = document.createElement('input')
  document.body.appendChild(other)
  other.focus()
  await render(false)
  expect(document.activeElement).toBe(other)
})

it('remembers where focus came from across a dialog opened inside it', async () => {
  await render(true)
  row().focus()
  inside().focus()
  document.getElementById('confirm')!.focus()
  inside().focus()
  await render(false)
  expect(document.activeElement).toBe(row())
})

it('gives focus back when a dialog opened inside it closes along with it', async () => {
  await render(true)
  row().focus()
  inside().focus()
  document.getElementById('confirm')!.focus()
  await render(false)
  expect(document.activeElement).toBe(row())
})
