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

const renderWithBoundary = (events: TimelineEvent[], atMs: number) =>
  act(async () => root.render(
    <VirtuosoMockContext.Provider value={{ viewportHeight: 800, itemHeight: 100 }}>
      <TimelineList
        compact
        events={events}
        isLoading={false}
        historyBoundary={{ atMs, label: 'Recording started at 13:00 · earlier changes may be missing', tooltip: 'Radar keeps history in memory by default.' }}
      />
    </VirtuosoMockContext.Provider>,
  ))

it('draws the history start as a divider between newer and older rows', async () => {
  const older: TimelineEvent = { ...fieldRow, id: 'older', timestamp: new Date(NOW - 3 * 3600_000).toISOString() }
  await renderWithBoundary([fieldRow, older], NOW - 3600_000)
  const divider = container.querySelector('[data-history-boundary]')
  expect(divider?.textContent).toContain('Recording started at 13:00 · earlier changes may be missing')
  const order = [...container.querySelectorAll('[data-event-id], [data-history-boundary]')].map((el) => el.getAttribute('data-event-id') ?? 'divider')
  expect(order).toEqual(['ready', 'divider', 'older'])
})

it('draws no divider when nothing older than the history start is listed', async () => {
  await renderWithBoundary([fieldRow], NOW - 3600_000)
  expect(container.querySelector('[data-history-boundary]')).toBeNull()
})

it('never draws the divider inside an open fold', async () => {
  const HOUR = 3600_000
  const crash = (id: string, ago: number): TimelineEvent => ({
    id, timestamp: new Date(NOW - ago).toISOString(), source: 'informer',
    kind: 'Pod', namespace: 'shop', name: 'api-1', eventType: 'update', healthState: 'unhealthy',
  })
  const oldDeploy: TimelineEvent = { ...fieldRow, id: 'old-deploy', timestamp: new Date(NOW - 4 * HOUR).toISOString() }
  const events = [crash('newest', 1.5 * HOUR), crash('older', 3 * HOUR), oldDeploy]
  const boundary = { atMs: NOW - 2 * HOUR, label: 'Recording started · earlier changes may be missing' }
  const draw = () => act(async () => root.render(
    <VirtuosoMockContext.Provider value={{ viewportHeight: 800, itemHeight: 100 }}>
      <TimelineList compact events={events} isLoading={false} foldPerResource={(e) => e.kind === 'Pod'} historyBoundary={boundary} />
    </VirtuosoMockContext.Provider>,
  ))
  await draw()
  const fold = [...container.querySelectorAll('button')].find((b) => /more on this Pod/.test(b.textContent ?? ''))!
  await act(async () => fold.click())
  await draw()
  const order = [...container.querySelectorAll('[data-event-id], [data-history-boundary]')].map((el) => el.getAttribute('data-event-id') ?? 'divider')
  expect(order).toContain('older')
  expect(order.indexOf('divider')).toBeGreaterThan(order.indexOf('older'))
  expect(order.indexOf('divider')).toBeLessThan(order.indexOf('old-deploy'))
})

it('flags a kubectl image edit as not from Git on a GitOps-managed workload, collapsed and expanded', async () => {
  await act(async () => root.render(
    <VirtuosoMockContext.Provider value={{ viewportHeight: 800, itemHeight: 100 }}>
      <TimelineList compact events={[codeRow]} isLoading={false} gitopsManaged />
    </VirtuosoMockContext.Provider>,
  ))
  expect(container.textContent).toContain('image set with kubectl, not from Git')
  const toggle = container.querySelector<HTMLButtonElement>('button[aria-label="Expand changes"]')!
  await act(async () => toggle.click())
  expect(container.textContent?.match(/not from Git/g)?.length).toBe(2)
})

it('marks an approximate rebuilt code change in the Timeline', async () => {
  const approx: TimelineEvent = {
    ...codeRow,
    id: 'approx',
    diff: { summary: '', fields: [{ path: 'running.app', oldValue: [{ image: 'r/api:v41' }], newValue: { image: 'r/api:v42', reconstructed: true, approximateTime: true } }] },
  }
  await act(async () => root.render(
    <VirtuosoMockContext.Provider value={{ viewportHeight: 800, itemHeight: 100 }}>
      <TimelineList compact events={[approx]} isLoading={false} />
    </VirtuosoMockContext.Provider>,
  ))
  const card = container.querySelector('[data-event-id="approx"]')!
  expect(card.querySelector('[data-time-approximate]')).not.toBeNull()
  expect(card.textContent).toMatch(/after /)
  const toggle = container.querySelector<HTMLButtonElement>('button[aria-label="Expand changes"]')!
  await act(async () => toggle.click())
  expect(container.querySelectorAll('[data-time-approximate]')).toHaveLength(2)
})
