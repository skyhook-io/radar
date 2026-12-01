// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it } from 'vitest'
import { VirtuosoMockContext } from 'react-virtuoso'
import type { TimelineEvent } from '../../types'
import { TimelineList } from './TimelineList'

const NOW = Date.now()
const REPO = 'https://github.com/acme/api'
const OLD = '8d2a797' + '0'.repeat(33)
const NEW = '3bddd44' + '0'.repeat(33)

const codeRow: TimelineEvent = {
  id: 'code',
  timestamp: new Date(NOW - 60_000).toISOString(),
  source: 'informer',
  kind: 'Deployment',
  apiVersion: 'apps/v1',
  namespace: 'shop',
  name: 'api',
  eventType: 'update',
  reason: 'RunningCodeChanged',
  diff: {
    summary: 'app: acme/api 8d2a797 → 3bddd44',
    fields: [{
      path: 'running.app',
      oldValue: [{ digest: 'r@sha256:' + 'a'.repeat(64), repository: { value: REPO }, revision: { value: OLD } }],
      newValue: { digest: 'r@sha256:' + 'b'.repeat(64), repository: { value: REPO }, revision: { value: NEW }, setBy: { manager: 'kubectl-client-side-apply' } },
    }],
  },
}
const fieldRow: TimelineEvent = {
  id: 'ready',
  timestamp: new Date(NOW - 30_000).toISOString(),
  source: 'informer',
  kind: 'Deployment',
  apiVersion: 'apps/v1',
  namespace: 'shop',
  name: 'api',
  eventType: 'update',
  diff: { summary: 'ready: 2→1', fields: [{ path: 'status.readyReplicas', oldValue: 2, newValue: 1 }] },
}

let container: HTMLDivElement
let root: Root

beforeEach(() => {
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
  container = document.createElement('div')
  root = createRoot(container)
})
afterEach(() => {
  act(() => root.unmount())
})

const render = (events: TimelineEvent[]) =>
  act(async () => root.render(
    <VirtuosoMockContext.Provider value={{ viewportHeight: 800, itemHeight: 100 }}>
      <TimelineList compact events={events} isLoading={false} />
    </VirtuosoMockContext.Provider>,
  ))

it('shows a running-code row as the change badge where other rows show their diff chip', async () => {
  await render([fieldRow, codeRow])
  const badges = container.querySelectorAll('[data-code-change-badge]')
  expect(badges).toHaveLength(1)
  const card = badges[0].closest('[data-event-id]')!
  expect(card.getAttribute('data-event-id')).toBe('code')
  expect(card.textContent).not.toContain('app: acme/api 8d2a797 → 3bddd44')
  expect(card.textContent).toContain('image set with kubectl')
  expect(card.querySelector(`a[href="${REPO}/compare/${OLD}..${NEW}"]`)).not.toBeNull()
  // The ordinary field change keeps its diff chip.
  expect(container.textContent).toContain('ready: 2→1')
})
