// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { HostFeatures, KindListProps } from './resourceHost'

const mocked = vi.hoisted(() => ({
  cnpgLoads: 0,
  sandboxLoads: 0,
  failCnpg: false,
  usageEvents: [] as Array<{ type: string; name: string }>,
}))

vi.mock('../api/usage-data', () => ({
  recordUsageEvent: (event: { type: string; name: string }) => {
    mocked.usageEvents.push(event)
  },
}))

vi.mock('../components/cnpg/CNPGKindList', () => {
  mocked.cnpgLoads += 1
  return {
    CNPGKindList: ({ namespaces }: KindListProps) => {
      if (mocked.failCnpg) {
        throw new Error('Failed to fetch dynamically imported module: CNPGKindList')
      }
      return <div data-testid="cnpg-kind-list">CNPG:{namespaces.join(',')}</div>
    },
  }
})

vi.mock('../components/agentsandbox/AgentSandboxKindLists', () => {
  mocked.sandboxLoads += 1
  return {
    SandboxesKindList: ({ namespaces }: KindListProps) => (
      <div data-testid="sandboxes-kind-list">Sandboxes:{namespaces.join(',')}</div>
    ),
    SandboxClaimsKindList: () => <div data-testid="claims-kind-list">Claims</div>,
    SandboxWarmPoolsKindList: () => <div data-testid="warmpools-kind-list">WarmPools</div>,
  }
})

import { ErrorBoundary } from '../components/ui/ErrorBoundary'
import { renderResourceKindList } from './resourceHostMeta'
import { cnpgHost } from '../components/cnpg/host'
import { renderCNPGSummary } from '../components/cnpg/CNPGSummaryHost'
import { CNPG_DETAIL_KINDS, hasCNPGSummary } from '../components/cnpg/routes'
import { veleroResourceHost } from '../components/velero/host'
import { renderVeleroSummary } from '../components/velero/VeleroPages'
import { VELERO_DETAIL_KINDS } from '../components/velero/routes'
import { agentSandboxResourceHost } from '../components/agentsandbox/host'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

describe('lazy resource kind lists and detail slots', () => {
  let host: HTMLDivElement
  let root: Root

  beforeEach(() => {
    mocked.failCnpg = false
    mocked.usageEvents.length = 0
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
  })

  afterEach(() => {
    act(() => root.unmount())
    host.remove()
    vi.restoreAllMocks()
  })

  const supported: HostFeatures = { cnpgWorkspace: 'supported', veleroWorkspace: 'supported', substrateWorkspace: 'supported', kagentWorkspace: 'supported' }
  const unknown: HostFeatures = { cnpgWorkspace: 'unknown' }
  const listProps: KindListProps = { namespaces: ['prod'], inspected: null, onInspect: vi.fn(), onClearNamespaces: vi.fn(), onCreate: vi.fn() }

  it('mounts lazy kind lists on demand and lets chunk errors bubble to the screen ErrorBoundary', async () => {
    expect(renderResourceKindList({ name: 'pods', group: '' }, supported, false, listProps)).toBeNull()
    expect(renderResourceKindList(null, supported, false, listProps)).toBeNull()

    const waitEl = renderResourceKindList({ name: 'clusters', group: 'postgresql.cnpg.io' }, unknown, true, listProps)
    expect(waitEl).not.toBeNull()
    act(() => root.render(waitEl))
    expect(host.textContent).toContain('Loading…')
    expect(mocked.cnpgLoads).toBe(0)

    await act(async () => {
      root.render(
        <ErrorBoundary resetKey="sandboxes" usageLabel="Resources">
          {renderResourceKindList({ name: 'sandboxes', group: 'agents.x-k8s.io' }, {}, false, listProps)}
        </ErrorBoundary>,
      )
    })
    expect(mocked.sandboxLoads).toBe(1)
    expect(host.querySelector('[data-testid="sandboxes-kind-list"]')?.textContent).toBe('Sandboxes:prod')

    const errSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    mocked.failCnpg = true
    await act(async () => {
      root.render(
        <ErrorBoundary resetKey="cnpg" usageLabel="Resources">
          {renderResourceKindList({ name: 'clusters', group: 'postgresql.cnpg.io' }, supported, false, listProps)}
        </ErrorBoundary>,
      )
    })
    expect(mocked.cnpgLoads).toBe(1)
    expect(host.textContent).toContain('Reload')
    expect(mocked.usageEvents).toEqual([{ type: 'ui', name: 'ui_error:Resources' }])
    errSpy.mockRestore()
  })

  it('keeps synchronous null summary guards in step with CNPG, Velero, and AgentSandbox summary renderers', () => {
    const slotArgs = (kind: string, apiKind: string, group: string, resource: Record<string, unknown>) => ({
      kind,
      apiKind,
      group,
      namespace: 'default',
      name: 'demo',
      resource,
      context: 'drawer' as const,
      onNavigate: vi.fn(),
    })

    // CNPG: every kind in CNPG_DETAIL_KINDS passes hasCNPGSummary and produces a non-null summary element.
    for (const [plural, spec] of Object.entries(CNPG_DETAIL_KINDS)) {
      const data = { kind: spec.kind, apiVersion: `${spec.group}/v1`, metadata: { name: 'demo', namespace: 'default' } }
      expect(hasCNPGSummary(data, spec.group)).toBe(true)
      expect(renderCNPGSummary(slotArgs(spec.kind, plural, spec.group, data))).not.toBeNull()
    }
    const cnpgSlots = cnpgHost.detailSlots('default', 'demo', 'postgresql.cnpg.io')
    expect(cnpgSlots.renderSummary?.(slotArgs('Cluster', 'clusters', 'postgresql.cnpg.io', { kind: 'Cluster', apiVersion: 'example.io/v1' }))).toBeNull()

    // Velero: every kind in VELERO_DETAIL_KINDS produces a non-null summary element, while unlisted kinds return null synchronously.
    for (const [plural, spec] of Object.entries(VELERO_DETAIL_KINDS)) {
      const data = { kind: spec.kind, apiVersion: 'velero.io/v1', metadata: { name: 'demo', namespace: 'velero' } }
      expect(renderVeleroSummary(slotArgs(spec.kind, plural, 'velero.io', data))).not.toBeNull()
    }
    const veleroSlots = veleroResourceHost.detailSlots?.({ kind: 'Backup', group: 'velero.io', namespace: 'velero', name: 'b1' })
    expect(veleroSlots?.renderSummary?.(slotArgs('PodVolumeBackup', 'podvolumebackups', 'velero.io', { kind: 'PodVolumeBackup' }))).toBeNull()
    expect(veleroSlots?.renderSummary?.(slotArgs('Backup', 'backups', 'velero.io', { kind: 'Backup' }))).not.toBeNull()

    // AgentSandbox: summary returns null synchronously when fetched payload kind mismatches.
    const sandboxSlots = agentSandboxResourceHost.detailSlots?.({ kind: 'Sandbox', group: 'agents.x-k8s.io', namespace: 'default', name: 'sb1' })
    expect(sandboxSlots?.renderSummary?.(slotArgs('Sandbox', 'sandboxes', 'agents.x-k8s.io', { kind: 'OtherKind' }))).toBeNull()
    expect(sandboxSlots?.renderSummary?.(slotArgs('Sandbox', 'sandboxes', 'agents.x-k8s.io', { kind: 'Sandbox' }))).not.toBeNull()
  })
})
