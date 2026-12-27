// @vitest-environment jsdom
import { act, type ReactElement } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { GitOpsChange, GitOpsInsight } from '../../../types'
import { GitOpsChangesView } from './GitOpsInsightViews'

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
})
