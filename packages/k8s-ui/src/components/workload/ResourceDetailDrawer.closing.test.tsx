// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import { ResourceDetailDrawer } from './ResourceDetailDrawer'

// A drawer link that opens another page (a Sandbox's "Pod logs") closes the
// drawer while that page loads. The closing drawer's view must be inactive, or
// its tab fallback rewrites the new page's ?tab=logs to its own Overview.
it('marks its view inactive while it closes', () => {
  const seen: boolean[] = []
  const host = document.createElement('div')
  const root = createRoot(host)
  const resource = { kind: 'Sandbox', namespace: 'ns', name: 's', group: 'agents.x-k8s.io' }
  const draw = (isOpen: boolean) => act(() => root.render(
    <ResourceDetailDrawer resource={resource} onClose={() => {}} isOpen={isOpen}>
      {({ active }) => { seen.push(active); return <div>view</div> }}
    </ResourceDetailDrawer>,
  ))
  draw(true)
  expect(seen.at(-1)).toBe(true)
  seen.length = 0
  draw(false)
  expect(seen.length === 0 || seen.every((a) => a === false)).toBe(true)
  act(() => root.unmount())
})
