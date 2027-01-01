// @vitest-environment jsdom
import { act, useEffect } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { onlineManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavCustomizationProvider, type DisabledFeature } from '../../context/NavCustomization'
import { ResourcesView } from './ResourcesView'

vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected', context: 'test' } }) }))
vi.mock('../dock', () => ({ useOpenLogs: () => () => {}, useOpenWorkloadLogs: () => () => {} }))
vi.mock('../../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => ({}) }))
vi.mock('../../context/clusterConnected', () => ({ useClusterConnected: () => true }))
vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

let lastAuditBadges: Record<string, { danger: number; warning: number; noMatchingNodes?: boolean }> | undefined
let selectedKind = { name: 'pods', kind: 'Pod', group: '' }

vi.mock('@skyhook-io/k8s-ui', async () => {
  const actual = await vi.importActual<typeof import('@skyhook-io/k8s-ui')>('@skyhook-io/k8s-ui')
  return {
    ...actual,
    ResourcesView: (props: {
      auditBadges?: Record<string, { danger: number; warning: number }>
      onSelectedKindChange?: (info: { name: string; kind: string; group: string } | null) => void
    }) => {
      const { onSelectedKindChange } = props
      useEffect(() => {
        onSelectedKindChange?.(selectedKind)
      }, [onSelectedKindChange])
      lastAuditBadges = props.auditBadges
      const keys = Object.keys(props.auditBadges ?? {})
      return <div data-testid="base-resources-view" data-audit-keys={keys.join(',')} />
    },
  }
})

let host: HTMLDivElement
let root: ReturnType<typeof createRoot>
let client: QueryClient
let wasOnline: boolean

beforeEach(() => {
  lastAuditBadges = undefined
  selectedKind = { name: 'pods', kind: 'Pod', group: '' }
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }))
  Element.prototype.scrollIntoView = vi.fn()
  host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  client.setQueryData(['api-resources'], [
    { name: 'pods', kind: 'Pod', group: '', version: 'v1', namespaced: true, verbs: ['get', 'list'], isCrd: false },
  ])
  client.setQueryData(['audit', [], 'badges'], {
    findings: [
      {
        checkID: 'broken-ref',
        kind: 'Pod',
        group: '',
        namespace: 'default',
        name: 'web-1',
        severity: 'danger',
        message: 'References missing Secret',
      },
    ],
    checks: { 'broken-ref': { id: 'broken-ref', badgeWorthy: true } },
    idleServices: [{ namespace: 'gpu', name: 'exporter' }],
  })
  wasOnline = onlineManager.isOnline()
  onlineManager.setOnline(false)
})

afterEach(async () => {
  await act(async () => root.unmount())
  host.remove()
  client.clear()
  onlineManager.setOnline(wasOnline)
  vi.unstubAllGlobals()
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})

async function renderView(disabledFeatures?: DisabledFeature[]) {
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <NavCustomizationProvider value={{ embedded: true, disabledFeatures }}>
          <MemoryRouter initialEntries={['/resources/pods']}>
            <ResourcesView namespaces={[]} selectedResource={null} onResourceClick={() => {}} onClearNamespaces={() => {}} />
          </MemoryRouter>
        </NavCustomizationProvider>
      </QueryClientProvider>,
    )
  })
}

describe('ResourcesView disabledFeatures', () => {
  it('marks a Service whose DaemonSet no node matches, without counting a finding', async () => {
    selectedKind = { name: 'services', kind: 'Service', group: '' }
    await renderView(undefined)
    expect(lastAuditBadges).toEqual({ 'gpu/exporter': { danger: 0, warning: 0, messages: [], noMatchingNodes: true } })
  })

  it('drops cached auditBadges immediately when checks becomes disabled in an open session', async () => {
    await renderView(undefined)
    expect(lastAuditBadges?.['default/web-1']?.danger).toBe(1)
    expect(host.querySelector('[data-testid="base-resources-view"]')?.getAttribute('data-audit-keys')).toBe('default/web-1')

    await renderView(['checks'])
    expect(lastAuditBadges).toBeUndefined()
    expect(host.querySelector('[data-testid="base-resources-view"]')?.getAttribute('data-audit-keys')).toBe('')
  })
})
