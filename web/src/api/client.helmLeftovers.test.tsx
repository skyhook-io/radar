// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

const toasts = vi.hoisted(() => ({ notice: vi.fn(), success: vi.fn() }))
vi.mock('@skyhook-io/k8s-ui', async (original) => ({
  ...(await original<typeof import('@skyhook-io/k8s-ui')>()),
  showApiNotice: toasts.notice,
  showApiSuccess: toasts.success,
}))

const { rollbackWithProgress, useHelmApplyValues } = await import('./client')
const { setBasename } = await import('./config')

let client: QueryClient
const showCluster = (context: string) => client.setQueryData(['cluster-info'], { context })

beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  toasts.notice.mockClear()
  toasts.success.mockClear()
  client = new QueryClient()
  showCluster('staging')
})
afterEach(() => {
  vi.unstubAllGlobals()
  setBasename('')
})

const budget = { kind: 'PodDisruptionBudget', apiVersion: 'policy/v1', namespace: 'shop', name: 'web-budget', error: 'forbidden' }
const answer = (body: string) => vi.stubGlobal('fetch', vi.fn(async () => {
  showCluster('production') // the tab switches while the change runs
  return new Response(body)
}))

const rollback = () => rollbackWithProgress(client, 'shop', 'web', 1, () => {})

async function applyValues() {
  let apply!: ReturnType<typeof useHelmApplyValues>['mutateAsync']
  function Probe() {
    apply = useHelmApplyValues().mutateAsync
    return null
  }
  const root = createRoot(document.createElement('div'))
  await act(async () => root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>))
  await act(async () => { await apply({ namespace: 'shop', name: 'web', values: {} }) })
  act(() => root.unmount())
}

it.each([
  ['a streamed change', rollback, (body: object) => `data: ${JSON.stringify({ type: 'complete', ...body })}\n\n`],
  ['applied values', applyValues, (body: object) => JSON.stringify({ status: 'success', ...body })],
])('%s keeps what Helm could not delete on screen', async (_, change, body) => {
  answer(body({ failedDeletions: [budget] }))
  await change()
  expect(toasts.notice).toHaveBeenCalledExactlyOnceWith(
    "Helm couldn't delete 1 resource",
    "shop/web on staging is updated and no longer includes:\n\nPodDisruptionBudget shop/web-budget: forbidden\n\nHelm won't try again, even on uninstall. If it's still there and nothing needs it, delete it or ask someone who can.",
    'warning',
    { duration: 0 },
  )
  expect(toasts.success).not.toHaveBeenCalled()

  toasts.notice.mockClear()
  answer(body({}))
  await change()
  expect(toasts.notice).not.toHaveBeenCalled()
  expect(toasts.success).toHaveBeenCalledTimes(change === applyValues ? 1 : 0)
})

it('lists every resource and leaves out the namespace of a cluster-wide one', async () => {
  const failedDeletions = Array.from({ length: 12 }, (_, i) => ({ kind: 'ClusterRole', namespace: '', name: `role-${i}`, error: 'forbidden' }))
  answer(`data: ${JSON.stringify({ type: 'complete', failedDeletions })}\n\n`)
  await rollback()
  const [title, detail] = toasts.notice.mock.calls[0]
  expect(title).toBe("Helm couldn't delete 12 resources")
  expect(detail).toContain('\nClusterRole role-0: forbidden\n')
  expect(detail).toContain('\nClusterRole role-11: forbidden\n')
})

it.each([
  ['gke_acme_us-east1_staging', '', 'shop/web on staging is updated'],
  ['in-cluster', '/c/staging-id', 'shop/web on staging-id is updated'],
  ['in-cluster', '/hub/c/staging-id', 'shop/web on staging-id is updated'],
  ['in-cluster', '', 'shop/web is updated'],
])('names the cluster of %s at "%s"', async (context, basename, text) => {
  setBasename(basename)
  showCluster(context)
  answer(`data: ${JSON.stringify({ type: 'complete', failedDeletions: [budget] })}\n\n`)
  await rollback()
  expect(toasts.notice.mock.calls[0][1]).toContain(text)
})
