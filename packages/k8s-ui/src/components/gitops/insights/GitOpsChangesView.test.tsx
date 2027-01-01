// @vitest-environment jsdom
import { act, type ReactElement } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { GitOpsChange, GitOpsInsight } from '../../../types'
import { resolveGitOpsIssueSelection } from '../detail-helpers'
import { GitOpsChangesView, GitOpsIssuesBand } from './GitOpsInsightViews'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

function makeChange(overrides: Partial<GitOpsChange> = {}): GitOpsChange {
  return {
    ref: { group: 'apps', kind: 'Deployment', namespace: 'default', name: 'web' },
    category: 'OutOfSync',
    sync: 'OutOfSync',
    health: 'Healthy',
    hasDesired: false,
    hasLive: true,
    partial: false,
    ...overrides,
  }
}

function makeInsight(overrides: {
  summary?: Partial<GitOpsInsight['summary']>
  capabilities?: Partial<NonNullable<GitOpsInsight['capabilities']>>
  changes?: GitOpsChange[]
  plan?: GitOpsInsight['plan']
} = {}): GitOpsInsight {
  return {
    summary: {
      tool: 'argocd',
      kind: 'Application',
      namespace: 'argocd',
      name: 'demo',
      sync: 'OutOfSync',
      health: 'Healthy',
      ...overrides.summary,
    },
    capabilities: {
      sync: true,
      refresh: true,
      terminate: false,
      suspend: true,
      resume: true,
      syncWithSource: false,
      selectiveSync: true,
      rollback: true,
      argoDiffAvailable: false,
      argoConfigured: false,
      argoConnecting: false,
      ...overrides.capabilities,
    },
    changes: overrides.changes ?? [makeChange()],
    plan: overrides.plan,
  }
}

let cleanup: (() => Promise<void>) | null = null

afterEach(async () => {
  if (cleanup) {
    await cleanup()
    cleanup = null
  }
  document.body.innerHTML = ''
})

async function mount(element: ReactElement) {
  const container = document.createElement('div')
  document.body.appendChild(container)
  const root = createRoot(container)
  cleanup = async () => {
    await act(async () => root.unmount())
    container.remove()
  }
  await act(async () => {
    root.render(element)
  })
  return container
}

function findRowToggle(container: HTMLElement, label = 'Deployment / web'): HTMLButtonElement | undefined {
  return [...container.querySelectorAll('button')].find((b) => b.textContent?.includes(label))
}

function getPanel(toggle: HTMLButtonElement): HTMLElement | null {
  const id = toggle.getAttribute('aria-controls')
  return id ? document.getElementById(id) : null
}

function findPanelButton(panel: HTMLElement | null, text: string): HTMLButtonElement | undefined {
  if (!panel) return undefined
  return [...panel.querySelectorAll('button')].find((b) => b.textContent?.trim() === text)
}

describe('GitOpsChangesView Argo CD diff prompt', () => {
  it('expands a case 2 out-of-sync row and shows the Connect Argo CD prompt without toggling on click', async () => {
    const onOpenSettings = vi.fn()
    const onOpenResource = vi.fn()
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight()}
        onOpenSettings={onOpenSettings}
        onOpenResource={onOpenResource}
      />,
    )

    const toggle = findRowToggle(container)!
    expect(toggle).toBeDefined()
    expect(toggle.getAttribute('aria-expanded')).toBe('false')

    await act(async () => { toggle.click() })
    expect(toggle.getAttribute('aria-expanded')).toBe('true')
    expect(onOpenResource).not.toHaveBeenCalled()

    const panel = getPanel(toggle)!
    expect(panel).not.toBeNull()
    expect(panel.textContent).toContain(
      "Argo CD marks this resource out of sync, but Radar can't see which fields differ.",
    )
    expect(panel.textContent).toContain("to see Argo's own diff here.")

    const btn = findPanelButton(panel, 'Connect Argo CD')!
    expect(btn).toBeDefined()
    await act(async () => { btn.click() })
    expect(onOpenSettings).toHaveBeenCalledTimes(1)
    expect(toggle.getAttribute('aria-expanded')).toBe('true')
  })

  it('shows the configured variant, settingsNote, and recent events in case 2', async () => {
    const onOpenSettings = vi.fn()
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight({
          capabilities: { argoConfigured: true, argoDiffAvailable: false },
          changes: [makeChange({
            recentEvents: [{ type: 'Warning', reason: 'FailedSync', message: 'webhook denied', lastTimestamp: '2026-12-09T10:00:00Z' }],
          })],
        })}
        onOpenSettings={onOpenSettings}
        settingsNote="Connections are now saved per cluster."
      />,
    )

    const toggle = findRowToggle(container)!
    await act(async () => { toggle.click() })

    const panel = getPanel(toggle)!
    expect(panel.textContent).toContain(
      "Argo CD's diff isn't available right now (the connection is down or the token isn't authorized).",
    )
    expect(panel.textContent).toContain('Connections are now saved per cluster.')
    expect(panel.textContent).toContain('Recent events')
    expect(panel.textContent).toContain('FailedSync')

    const btn = findPanelButton(panel, 'Check Argo CD in Settings')!
    expect(btn).toBeDefined()
    await act(async () => { btn.click() })
    expect(onOpenSettings).toHaveBeenCalledTimes(1)
    expect(toggle.getAttribute('aria-expanded')).toBe('true')
  })

  it('shows the muted footnote under DriftPanel in case 1 for both unconfigured and configured states', async () => {
    const onOpenSettings = vi.fn()
    const driftChange = makeChange({
      hasDesired: true,
      drift: {
        source: 'lastAppliedAnnotation',
        entries: [{ path: 'spec.replicas', op: 'changed', desired: '3', live: '2' }],
      },
    })

    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight({ changes: [driftChange] })}
        onOpenSettings={onOpenSettings}
      />,
    )

    const toggle = findRowToggle(container)!
    await act(async () => { toggle.click() })

    const panel = getPanel(toggle)!
    expect(panel.textContent).toContain('Field diff')
    expect(panel.textContent).toContain("From the last apply, so it can miss Git changes that haven't synced yet.")
    expect(panel.textContent).toContain("for Argo's own diff.")
    expect(panel.textContent).not.toContain('without the last-applied record')

    const btn = findPanelButton(panel, 'Connect Argo CD')!
    expect(btn).toBeDefined()
    await act(async () => { btn.click() })
    expect(onOpenSettings).toHaveBeenCalledTimes(1)
    expect(toggle.getAttribute('aria-expanded')).toBe('true')

    await cleanup!()
    cleanup = null

    const configuredContainer = await mount(
      <GitOpsChangesView
        insight={makeInsight({
          capabilities: { argoConfigured: true, argoDiffAvailable: false },
          changes: [driftChange],
        })}
        onOpenSettings={onOpenSettings}
      />,
    )
    const configuredToggle = findRowToggle(configuredContainer)!
    await act(async () => { configuredToggle.click() })
    const configuredPanel = getPanel(configuredToggle)!
    expect(configuredPanel.textContent).toContain("From the last apply, so it can miss Git changes that haven't synced yet.")
    expect(findPanelButton(configuredPanel, 'Check Argo CD in Settings')).toBeDefined()
  })

  it('describes managedFields fallback as ownership, not a last-applied Git diff', async () => {
    const driftChange = makeChange({
      hasDesired: true,
      drift: {
        source: 'managedFields',
        entries: [{ path: 'spec.replicas', op: 'added', live: '5' }],
      },
    })
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight({ changes: [driftChange] })}
        onOpenSettings={vi.fn()}
      />,
    )

    const toggle = findRowToggle(container)!
    await act(async () => { toggle.click() })

    const panel = getPanel(toggle)!
    expect(panel.textContent).toContain('via managedFields')
    expect(panel.textContent).toContain(
      "From the GitOps controller's current field ownership; it cannot show removed desired fields or overwritten values.",
    )
    expect(panel.textContent).not.toContain("From the last apply, so it can miss Git changes that haven't synced yet.")
  })

  it('shows no prompt when argoDiffAvailable is true', async () => {
    const renderResourceDiff = vi.fn(() => <div>Argo full diff</div>)
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight({ capabilities: { argoDiffAvailable: true, argoConfigured: true } })}
        onOpenSettings={vi.fn()}
        renderResourceDiff={renderResourceDiff}
      />,
    )

    const toggle = findRowToggle(container)!
    await act(async () => { toggle.click() })
    const panel = getPanel(toggle)!
    expect(panel.textContent).toContain('Argo full diff')
    expect(panel.textContent).not.toContain('Connect Argo CD')
    expect(panel.textContent).not.toContain('Check Argo CD in Settings')
  })

  it('shows no prompt when argoConnecting is true', async () => {
    const onOpenResource = vi.fn()
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight({ capabilities: { argoConnecting: true, argoConfigured: true } })}
        onOpenSettings={vi.fn()}
        onOpenResource={onOpenResource}
      />,
    )

    const toggle = findRowToggle(container)!
    expect(toggle.getAttribute('aria-expanded')).toBeNull()
    await act(async () => { toggle.click() })
    expect(onOpenResource).toHaveBeenCalledTimes(1)
    expect(getPanel(toggle)).toBeNull()
  })

  it('shows no prompt for Flux resources', async () => {
    const onOpenResource = vi.fn()
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight({ summary: { tool: 'fluxcd', kind: 'Kustomization' } })}
        onOpenSettings={vi.fn()}
        onOpenResource={onOpenResource}
      />,
    )

    const toggle = findRowToggle(container)!
    expect(toggle.getAttribute('aria-expanded')).toBeNull()
    await act(async () => { toggle.click() })
    expect(onOpenResource).toHaveBeenCalledTimes(1)
    expect(getPanel(toggle)).toBeNull()
  })

  it('shows no prompt when the row is Synced', async () => {
    const onOpenResource = vi.fn()
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight({ changes: [makeChange({ category: 'Synced', sync: 'Synced' })] })}
        onOpenSettings={vi.fn()}
        onOpenResource={onOpenResource}
      />,
    )

    const toggle = findRowToggle(container)!
    expect(toggle.getAttribute('aria-expanded')).toBeNull()
    await act(async () => { toggle.click() })
    expect(onOpenResource).toHaveBeenCalledTimes(1)
    expect(getPanel(toggle)).toBeNull()
  })

  it('shows no prompt when app-level sync is Unknown', async () => {
    const onOpenResource = vi.fn()
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight({ summary: { sync: 'Unknown' } })}
        onOpenSettings={vi.fn()}
        onOpenResource={onOpenResource}
      />,
    )

    const toggle = findRowToggle(container)!
    expect(toggle.getAttribute('aria-expanded')).toBeNull()
    await act(async () => { toggle.click() })
    expect(onOpenResource).toHaveBeenCalledTimes(1)
    expect(getPanel(toggle)).toBeNull()
  })

  it('shows no prompt when onOpenSettings is absent', async () => {
    const onOpenResource = vi.fn()
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight()}
        onOpenResource={onOpenResource}
      />,
    )

    const toggle = findRowToggle(container)!
    expect(toggle.getAttribute('aria-expanded')).toBeNull()
    await act(async () => { toggle.click() })
    expect(onOpenResource).toHaveBeenCalledTimes(1)
    expect(getPanel(toggle)).toBeNull()
  })

  it('explains sync-window pause on OutOfSync rows instead of saying auto-sync will reconcile within minutes', async () => {
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight({
          summary: {
            autoSyncMode: 'Auto · prune',
            syncWindow: { project: 'prod', autoBlocked: true, manualBlocked: false },
          },
          changes: [makeChange({ sync: 'OutOfSync' })],
        })}
      />,
    )
    expect(container.textContent).toContain('Auto-sync is paused by an AppProject sync window (manual sync is allowed).')
    expect(container.textContent).not.toContain('Auto-sync should reconcile this within a few minutes')
  })

  it('explains full sync-window pause on OutOfSync rows for manual-only apps', async () => {
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight({
          summary: {
            autoSyncMode: 'Manual',
            syncWindow: { project: 'prod', autoBlocked: true, manualBlocked: true },
          },
          changes: [makeChange({ sync: 'OutOfSync' })],
        })}
      />,
    )
    expect(container.textContent).toContain('Syncs are paused by an AppProject sync window.')
    expect(container.textContent).not.toContain('Review the desired changes and sync policy before deciding whether to sync.')
  })

  it('annotates wave headers with clickable gating blockers and compact grouped vs explicit sorted explanations', async () => {
    const dbRef = { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'db' }
    const apiRef = { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'api' }
    const onOpenResource = vi.fn()
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight({
          summary: { operationPhase: 'Failed' },
          changes: [
            makeChange({ ref: dbRef, sync: 'OutOfSync' }),
            makeChange({ ref: apiRef, sync: 'OutOfSync' }),
          ],
          plan: [
            // Zero wave values may be omitted on the wire when waveSet is true.
            { ref: dbRef, waveSet: true, order: 1 },
            { ref: apiRef, wave: 1, waveSet: true, order: 2, blockedBy: [dbRef] },
          ],
        })}
        onOpenResource={onOpenResource}
      />,
    )
    expect(container.textContent).toContain('Wave 0')
    expect(container.textContent).not.toContain('Wave undefined')
    expect(container.textContent).toContain('Wave 1')
    expect(container.textContent).toContain('Blocked by')
    expect(container.textContent).toContain('Deployment/db')
    // Clicking the blocker name in the wave header opens the blocker resource directly.
    const blockerBtn = [...container.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Deployment/db')!
    expect(blockerBtn).toBeDefined()
    await act(async () => { blockerBtn.click() })
    expect(onOpenResource).toHaveBeenCalledWith(dbRef)
    // Blocked Wave 1 row (api) uses compact copy under the Wave 1 header instead of repeating the blocker name.
    const apiRow = [...container.querySelectorAll('.grid')].find((el) => el.textContent?.includes('Deployment / api'))
    expect(apiRow?.textContent).toContain('Did not run — blocked by failed step above.')
    expect(apiRow?.textContent).not.toContain('the last sync operation failed')

    // Sorting by Name hides wave headers, so the row badge + full blocker name preserve wave-gating context.
    const sortByName = [...container.querySelectorAll('button')].find((b) => b.getAttribute('aria-label') === 'Sort by Resource')!
    await act(async () => { sortByName.click() })
    expect(container.textContent).toContain('Blocked by wave')
    expect(container.textContent).toContain('Did not run after Deployment/db failed.')
  })

  it('shows Wave 0 (default) header for unwaved apps gated by a PreSync hook without dead-end links for absent hooks', async () => {
    const hookRef = { group: 'batch', kind: 'Job', namespace: 'shop', name: 'migrate' }
    const apiRef = { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'api' }
    const onOpenResource = vi.fn()
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight({
          summary: { operationPhase: 'Failed' },
          changes: [makeChange({ ref: apiRef, sync: 'OutOfSync' })],
          plan: [{ ref: apiRef, waveSet: false, order: 1, blockedBy: [hookRef] }],
        })}
        onOpenResource={onOpenResource}
      />,
    )
    expect(container.textContent).toContain('Wave 0 (default)')
    expect(container.textContent).toContain('Blocked by')
    expect(container.textContent).toContain('Job/migrate')
    expect(container.textContent).toContain('Did not run — blocked by failed step above.')
    // Hook is absent from live changes/tree so it renders as text, not a dead-end drawer link.
    expect([...container.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Job/migrate')).toBeUndefined()

    // Even if a stale tree node claims the blocker exists, confirmed absence in changes takes precedence.
    await cleanup!()
    cleanup = null
    const staleTreeContainer = await mount(
      <GitOpsChangesView
        insight={makeInsight({
          summary: { operationPhase: 'Failed' },
          changes: [
            makeChange({ ref: hookRef, sync: 'OutOfSync', health: 'Missing', missing: true, hasLive: false }),
            makeChange({ ref: apiRef, sync: 'OutOfSync' }),
          ],
          plan: [
            { ref: hookRef, phase: 'PreSync', hook: 'PreSync', waveSet: false, order: 1 },
            { ref: apiRef, phase: 'Sync', waveSet: false, order: 2, blockedBy: [hookRef] },
          ],
        })}
        tree={{
          root: { id: 'root', tool: 'argocd', role: 'root', ref: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'demo' } },
          nodes: [{ id: 'hook', tool: 'argocd', role: 'declared', ref: hookRef, health: 'Degraded', missing: false }],
          edges: [],
        }}
        onOpenResource={onOpenResource}
      />,
    )
    expect([...staleTreeContainer.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Job/migrate')).toBeUndefined()
  })

  it('explains missing later-wave rows as waiting on the earlier wave and unifies mixed Wave 0 headers', async () => {
    const cmRef = { group: '', kind: 'ConfigMap', namespace: 'shop', name: 'cfg' }
    const dbRef = { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'db' }
    const apiRef = { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'api' }
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight({
          summary: { operationPhase: 'Failed' },
          changes: [
            makeChange({ ref: cmRef, sync: 'Synced', health: 'Healthy' }),
            makeChange({ ref: dbRef, sync: 'OutOfSync', health: 'Degraded' }),
            makeChange({ ref: apiRef, sync: 'OutOfSync', health: 'Missing', missing: true, hasLive: false }),
          ],
          plan: [
            { ref: cmRef, waveSet: false, order: 1 },
            { ref: dbRef, wave: 0, waveSet: true, order: 2 },
            { ref: apiRef, wave: 1, waveSet: true, order: 3, blockedBy: [dbRef] },
          ],
        })}
      />,
    )
    // Mixed default wave 0 and explicit wave 0 share one Wave 0 header.
    expect(container.textContent).toContain('Wave 0')
    expect(container.textContent).not.toContain('Wave 0 (default)')
    const apiRow = [...container.querySelectorAll('.grid')].find((el) => el.textContent?.includes('Deployment / api'))
    expect(apiRow?.textContent).toContain('Not present — blocked by failed step above.')
  })

  it('resolves issue clicks with group-aware focus and safe fallback for namespace-less operation errors', () => {
    const changes: GitOpsChange[] = [
      makeChange({ ref: { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'db' } }),
      makeChange({ ref: { group: '', kind: 'Service', namespace: 'shop', name: 'api' } }),
      makeChange({ ref: { group: 'serving.knative.dev', kind: 'Service', namespace: 'shop', name: 'api' } }),
    ]

    // Operation failure omits namespace/group: focuses the unique namespaced Deployment row rather than opening an empty-namespace drawer.
    expect(resolveGitOpsIssueSelection(
      { reason: 'Failed', refs: [{ kind: 'Deployment', name: 'db' }] },
      changes,
    )).toEqual({ kind: 'focus-change', focusKey: 'apps/Deployment/shop/db' })

    // Missing namespace-less operation ref never opens an empty-namespace drawer.
    expect(resolveGitOpsIssueSelection(
      { reason: 'Failed', refs: [{ kind: 'Deployment', name: 'deleted' }] },
      changes,
    )).toEqual({ kind: 'show-changes' })

    // SyncWaveBlocked for core Service (group omitted) disambiguates from Knative Service in the same namespace.
    expect(resolveGitOpsIssueSelection(
      { reason: 'SyncWaveBlocked', refs: [{ kind: 'Service', namespace: 'shop', name: 'api' }] },
      changes,
    )).toEqual({ kind: 'focus-change', focusKey: '/Service/shop/api' })

    // Resource-scoped issue for core Service (group omitted) also disambiguates from Knative Service.
    expect(resolveGitOpsIssueSelection(
      { reason: 'Missing', scope: 'resource', refs: [{ kind: 'Service', namespace: 'shop', name: 'api' }] },
      changes,
    )).toEqual({ kind: 'focus-change', focusKey: '/Service/shop/api' })

    // Operation-only PreSync hook absent from changes opens the resource drawer directly.
    const hookRef = { group: 'batch', kind: 'Job', namespace: 'shop', name: 'db-migrate' }
    expect(resolveGitOpsIssueSelection(
      { reason: 'SyncWaveBlocked', refs: [hookRef] },
      changes,
    )).toEqual({ kind: 'open-resource', ref: hookRef })
  })

  it('separates PreSync hook headers from waiting Sync wave 0 and marks only blocked rows in mixed waves', async () => {
    const hookRef = { group: 'batch', kind: 'Job', namespace: 'shop', name: 'migrate' }
    const syncedRef = { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'steady' }
    const waitingRef = { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'api' }
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight({
          summary: { operationPhase: 'Failed' },
          changes: [
            makeChange({ ref: hookRef, sync: 'OutOfSync', hookPhase: 'PreSync', syncError: 'Job migrate failed' }),
            makeChange({ ref: syncedRef, sync: 'Synced', health: 'Healthy' }),
            makeChange({ ref: waitingRef, sync: 'OutOfSync', health: 'Healthy' }),
          ],
          plan: [
            { ref: hookRef, phase: 'PreSync', hook: 'PreSync', waveSet: false, order: 1 },
            { ref: syncedRef, phase: 'Sync', waveSet: false, order: 2 },
            { ref: waitingRef, phase: 'Sync', waveSet: false, order: 3, blockedBy: [hookRef] },
          ],
        })}
      />,
    )
    // PreSync hook gets its own phase header without claiming it is blocked by itself.
    const headers = [...container.querySelectorAll('.uppercase')].map((el) => el.textContent?.trim() ?? '')
    expect(headers.some((h) => h.startsWith('PreSync') && !h.includes('Blocked by'))).toBe(true)
    expect(headers.some((h) => h.includes('Wave 0 (default)') && h.includes('1 of 2 blocked by') && h.includes('Job/migrate'))).toBe(true)

    const steadyRow = [...container.querySelectorAll('.grid')].find((el) => el.textContent?.includes('Deployment / steady'))
    const apiRow = [...container.querySelectorAll('.grid')].find((el) => el.textContent?.includes('Deployment / api'))
    expect(steadyRow?.textContent).not.toContain('Blocked by wave')
    expect(apiRow?.textContent).toContain('Blocked by wave')
  })

  it('groups generated tree resources under Generated resources in All mode without splitting declared Wave 0 or skewing counts', async () => {
    const hookRef = { group: 'batch', kind: 'Job', namespace: 'shop', name: 'migrate' }
    const apiRef = { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'api' }
    const podRef = { group: '', kind: 'Pod', namespace: 'shop', name: 'api-xyz' }
    const ingRef = { group: 'networking.k8s.io', kind: 'Ingress', namespace: 'shop', name: 'web' }
    const container = await mount(
      <GitOpsChangesView
        insight={makeInsight({
          summary: { operationPhase: 'Failed' },
          changes: [
            makeChange({ ref: apiRef, sync: 'OutOfSync' }),
            makeChange({ ref: ingRef, sync: 'Synced', health: 'Healthy' }),
          ],
          plan: [
            // Generated Pod has plan order 2 between declared Deployment (1) and declared Ingress (3).
            { ref: apiRef, phase: 'Sync', waveSet: false, order: 1, blockedBy: [hookRef] },
            { ref: podRef, phase: 'Sync', waveSet: false, order: 2 },
            { ref: ingRef, phase: 'Sync', waveSet: false, order: 3 },
          ],
        })}
        tree={{
          root: { id: 'root', tool: 'argocd', role: 'root', ref: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'demo' } },
          nodes: [
            { id: 'api', tool: 'argocd', role: 'declared', ref: apiRef },
            { id: 'pod', tool: 'argocd', role: 'generated', ref: podRef, health: 'Healthy' },
            { id: 'ing', tool: 'argocd', role: 'declared', ref: ingRef },
          ],
          edges: [],
        }}
      />,
    )
    const allBtn = [...container.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'All')!
    await act(async () => { allBtn.click() })
    const headers = [...container.querySelectorAll('.uppercase')].map((el) => el.textContent?.trim() ?? '')
    const wave0Headers = headers.filter((h) => h.includes('Wave 0 (default)'))
    expect(wave0Headers).toHaveLength(1)
    expect(wave0Headers[0]).toContain('1 of 2 blocked by')
    expect(wave0Headers[0]).toContain('Job/migrate')
    expect(headers.some((h) => h === 'Generated resources')).toBe(true)
  })

  it('hides derivative wave-blocker and waiting-wave Missing resource rows under unified SyncWaveBlocked card while preserving unrelated issues and RBAC fallback', async () => {
    const blockerRef = { group: 'batch', kind: 'Job', namespace: 'shop', name: 'migrate-pre' }
    const waitingRef = { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'web-api' }
    const unrelatedRef = { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'legacy-worker' }
    const plan = [
      { ref: blockerRef, phase: 'PreSync', wave: -1, waveSet: true, order: 0 },
      { ref: waitingRef, phase: 'Sync', wave: 1, waveSet: true, order: 1, blockedBy: [blockerRef] },
    ]
    const resourceIssues = [
      { severity: 'critical' as const, scope: 'resource' as const, reason: 'Error', message: 'Job migrate-pre is Degraded', refs: [blockerRef] },
      { severity: 'critical' as const, scope: 'resource' as const, reason: 'ImagePullBackOff', message: 'Job migrate-pre image pull failed', cause: 'Back-off pulling image', refs: [blockerRef] },
      { severity: 'critical' as const, scope: 'resource' as const, reason: 'Missing', message: 'Deployment web-api is Missing', refs: [waitingRef] },
      { severity: 'critical' as const, scope: 'resource' as const, reason: 'Degraded', message: 'Deployment legacy-worker is Degraded', refs: [unrelatedRef] },
    ]
    const withWave = await mount(
      <GitOpsIssuesBand
        plan={plan}
        issues={[
          { severity: 'critical', scope: 'operation', reason: 'Failed', message: 'one or more synchronization tasks completed unsuccessfully' },
          { severity: 'warning', scope: 'operation', reason: 'SyncWaveBlocked', message: '1 resource in wave 1 did not run after PreSync Job migrate-pre failed.', refs: [blockerRef] },
          ...resourceIssues,
        ]}
      />,
    )
    expect(withWave.textContent).toContain('PreSync Job migrate-pre failed')
    expect(withWave.textContent).not.toContain('Job migrate-pre is Degraded')
    expect(withWave.textContent).toContain('Job migrate-pre image pull failed')
    expect(withWave.textContent).not.toContain('Deployment web-api is Missing')
    expect(withWave.textContent).toContain('Deployment legacy-worker is Degraded')

    // When SyncWaveBlocked is withheld (e.g. caller RBAC), per-resource issues remain visible.
    const withoutWave = await mount(
      <GitOpsIssuesBand
        plan={plan}
        issues={[
          { severity: 'critical', scope: 'operation', reason: 'Failed', message: 'one or more synchronization tasks completed unsuccessfully' },
          ...resourceIssues,
        ]}
      />,
    )
    expect(withoutWave.textContent).toContain('Job migrate-pre is Degraded')
  })
})
