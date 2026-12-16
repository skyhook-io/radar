// @vitest-environment jsdom
import { act, type ReactNode } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { TrafficFlow, TrafficPolicyRef } from '../../types'
import { TrafficFlowList } from './TrafficFlowList'

vi.mock('react-virtuoso', () => ({
  Virtuoso: ({ data, itemContent }: { data: TrafficFlow[]; itemContent: (index: number, flow: TrafficFlow) => ReactNode }) =>
    <div>{data.map((flow, index) => <div key={index}>{itemContent(index, flow)}</div>)}</div>,
}))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let container: HTMLDivElement
let root: Root

beforeEach(() => {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})
afterEach(() => {
  act(() => root.unmount())
  container.remove()
})

// A Calico drop between two workloads, as the Calico source reports it.
function calicoDrop(deniedBy: TrafficPolicyRef[]): TrafficFlow {
  return {
    source: { name: 'client', namespace: 'demo', kind: 'Workload', workload: 'client', workloadKind: 'Deployment' },
    destination: { name: 'web', namespace: 'demo', kind: 'Workload', workload: 'web', workloadKind: 'Deployment' },
    protocol: 'tcp', port: 80, trafficDirection: 'egress', verdict: 'dropped',
    bytesSent: 60, bytesRecv: 0, connections: 1, lastSeen: '',
    policyVerdict: { deniedBy },
  }
}

function expandedText(flow: TrafficFlow): string {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  act(() => root.render(
    <QueryClientProvider client={queryClient}>
      <TrafficFlowList flows={[flow]} responsesCallerOriented={false} />
    </QueryClientProvider>,
  ))
  const row = Array.from(container.querySelectorAll('button')).find(b => b.textContent?.includes('client'))
  if (!row) throw new Error('flow row not rendered')
  act(() => row.click())
  return container.textContent ?? ''
}

describe('TrafficFlowList policy attribution', () => {
  it('names a Calico NetworkPolicy apart from a Kubernetes one', () => {
    const text = expandedText(calicoDrop([{ group: 'projectcalico.org', kind: 'NetworkPolicy', namespace: 'demo', name: 'lock-web' }]))
    expect(text).toContain('Blocked by Calico NetworkPolicy demo/lock-web')
    expect(text).not.toContain('default deny')
  })

  it("says a tier's default deny dropped it when no rule matched", () => {
    const text = expandedText(calicoDrop([{ group: 'projectcalico.org', kind: 'GlobalNetworkPolicy', name: 'only-dns', tierDefault: true }]))
    expect(text).toContain("Blocked by GlobalNetworkPolicy only-dns (no rule matched; its tier's default deny)")
  })
})

describe('TrafficFlowList columns', () => {
  const render = (flows: TrafficFlow[]) => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    act(() => root.render(
      <QueryClientProvider client={queryClient}>
        <TrafficFlowList flows={flows} responsesCallerOriented={false} />
      </QueryClientProvider>,
    ))
    return container.textContent ?? ''
  }

  it('leaves out Status and Latency when no flow has HTTP or DNS detail', () => {
    const text = render([calicoDrop([])])
    expect(text).not.toContain('Status')
    expect(text).not.toContain('Latency')
  })

  it('keeps them when a flow has HTTP detail', () => {
    const http: TrafficFlow = { ...calicoDrop([]), verdict: 'forwarded', l7Protocol: 'HTTP', httpMethod: 'GET', httpPath: '/', httpStatus: 200 }
    const text = render([http])
    expect(text).toContain('Status')
    expect(text).toContain('Latency')
  })
})
