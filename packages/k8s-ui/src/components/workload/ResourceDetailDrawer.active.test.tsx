// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it } from 'vitest'
import { ResourceDetailDrawer } from './ResourceDetailDrawer'

let root: Root
let host: HTMLDivElement
beforeEach(() => {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
})
afterEach(() => {
  act(() => root.unmount())
  host.remove()
})

it('is active before its slide starts and while open, and not while it leaves', () => {
  const at = (isOpen: boolean, isLeaving?: boolean) => {
    act(() => root.render(
      <ResourceDetailDrawer resource={{ kind: 'pods', namespace: 'default', name: 'web' }} onClose={() => {}} isOpen={isOpen} isLeaving={isLeaving}>
        {({ active }) => <p>{active ? 'active' : 'inactive'}</p>}
      </ResourceDetailDrawer>,
    ))
    return host.querySelector('p')?.textContent ?? document.body.querySelector('p')?.textContent
  }
  expect(at(false, false)).toBe('active')
  expect(at(true, false)).toBe('active')
  expect(at(false, true)).toBe('inactive')
  // A caller that only passes isOpen.
  expect(at(true)).toBe('active')
  expect(at(false)).toBe('inactive')
})
