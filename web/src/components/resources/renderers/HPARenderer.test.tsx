// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider, focusManager, useQuery } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ApiError } from '../../../api/client'
import { HPARenderer } from './HPARenderer'

vi.mock('../../resource/HPACharts', () => ({ HPACharts: () => null }))

const hpa = { apiVersion: 'autoscaling/v2', kind: 'HorizontalPodAutoscaler', metadata: { namespace: 'shop', name: 'web' }, spec: { scaleTargetRef: { kind: 'Deployment', name: 'web' }, maxReplicas: 3 }, status: {} }
const diagnosis: any = { state: 'ok', summary: 'Fine', target: {}, bounds: { min: 1, max: 3, current: 1, desired: 1 }, metrics: [] }

const read = vi.fn()
let client: QueryClient
let root: ReturnType<typeof createRoot>

function Open({ kind, name, shown }: { kind: string; name: string; shown: boolean }) {
  useQuery({ queryKey: ['resource', kind, 'shop', name, 'autoscaling'], queryFn: read, retry: false })
  return shown ? <HPARenderer data={hpa} hpaDiagnosis={diagnosis} /> : null
}
const open = (props: Partial<Parameters<typeof Open>[0]> = {}) => act(async () => {
  root.render(<QueryClientProvider client={client}><Open kind="horizontalpodautoscalers" name="web" shown {...props} /></QueryClientProvider>)
  await vi.advanceTimersByTimeAsync(0)
})
const wait = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })

beforeEach(() => {
  (globalThis as any).IS_REACT_ACT_ENVIRONMENT = true
  vi.useFakeTimers()
  read.mockReset().mockResolvedValue({ resource: hpa })
  client = new QueryClient()
  root = createRoot(document.createElement('div'))
})
afterEach(() => {
  act(() => root.unmount())
  focusManager.setFocused(undefined)
  client.clear()
  vi.useRealTimers()
})

it.each(['horizontalpodautoscalers', 'hpas'])('re-reads the open HPA (%s) every 15 seconds', async (kind) => {
  await open({ kind })
  await wait(30_000)
  expect(read).toHaveBeenCalledTimes(3)
})

it('stops while the HPA is not rendered, as in its YAML view, or the tab is hidden', async () => {
  await open({ shown: false })
  await wait(30_000)
  expect(read).toHaveBeenCalledTimes(1)
  await open()
  focusManager.setFocused(false)
  await wait(30_000)
  expect(read).toHaveBeenCalledTimes(1)
})

it('leaves other HPAs and a deleted one alone', async () => {
  await open({ name: 'api' })
  await wait(15_000)
  expect(read).toHaveBeenCalledTimes(1)
  read.mockRejectedValue(new ApiError('hpa "web" not found', 404))
  await open()
  await wait(30_000)
  expect(read).toHaveBeenCalledTimes(2)
})
