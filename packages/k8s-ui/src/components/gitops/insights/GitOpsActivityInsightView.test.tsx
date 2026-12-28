// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'
import { renderToString } from 'react-dom/server'
import type { GitOpsInsight } from '../../../types'
import type { RadarUpgradeRequirement } from '../../../types/fetch-error'
import { GitOpsActivityInsightView } from './GitOpsInsightViews'

function render(insight: GitOpsInsight, rollbackUpgrade?: RadarUpgradeRequirement | null): string {
  return renderToString(<GitOpsActivityInsightView insight={insight} onRollback={() => {}} rollbackUpgrade={rollbackUpgrade} />).replace(/<!-- -->/g, '')
}

function rollbackButtons(insight: GitOpsInsight, rollbackUpgrade?: RadarUpgradeRequirement | null): { disabled: boolean }[] {
  const html = render(insight, rollbackUpgrade)
  return [...html.matchAll(/<button([^>]*)>Rollback<\/button>/g)].map((m) => ({ disabled: /\saria-disabled="true"/.test(m[1]) }))
}

function insight(autoSyncMode: string): GitOpsInsight {
  return {
    summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'guestbook', autoSyncMode },
    capabilities: { sync: true, refresh: true, terminate: true, suspend: true, resume: true, syncWithSource: false, selectiveSync: true, rollback: true },
    history: [
      { phase: 'Succeeded', revision: 'eee555' },
      { id: '2', revision: 'ccc333', rollbackable: true },
      { id: '1', revision: 'bbb222', rollbackable: false },
      { id: '0', revision: 'aaa111' },
    ],
  }
}

describe('GitOpsActivityInsightView rollback', () => {
  // The rollback API refuses an entry with no source, so its button is
  // disabled; the operation row has no id and gets no button.
  it('disables Rollback only on entries the backend marks not rollbackable', () => {
    expect(rollbackButtons(insight('Manual'))).toEqual([{ disabled: false }, { disabled: true }, { disabled: false }])
  })

  it('disables every Rollback while auto-sync is on', () => {
    expect(rollbackButtons(insight('Auto · prune'))).toEqual([{ disabled: true }, { disabled: true }, { disabled: true }])
  })

  // An older Radar writes a rollback the API server drops (and refuses id 0),
  // so a newer UI disables every entry and says which Radar it needs.
  describe('on a Radar without argoRollbackSync', () => {
    const upgrade = { feature: 'Argo CD rollbacks', currentVersion: 'v1.16.3', latestVersion: 'v1.17.0' }

    it('disables every Rollback and shows the upgrade note', () => {
      expect(rollbackButtons(insight('Manual'), upgrade)).toEqual([{ disabled: true }, { disabled: true }, { disabled: true }])
      // RadarUpgradeNote sets the feature in its own <span>.
      expect(render(insight('Manual'), upgrade)).toContain('Argo CD rollbacks</span> need the latest Radar (v1.17) on this cluster. It runs v1.16.3.')
    })

    it('shows no note when the Radar advertises the behavior', () => {
      expect(render(insight('Manual'), null)).not.toContain('Argo CD rollbacks need')
    })
  })
})

describe('Flux Activity rows', () => {
  it('shows runs, duration and events', () => {
    const html = render({
      summary: { tool: 'fluxcd', kind: 'Kustomization', namespace: 'team', name: 'app' },
      history: [
        { kind: 'revision', id: 'sha256:y', revision: 'main@sha1:ccc', phase: 'Applied', runs: 2, duration: '984.729484ms', deployedAt: '2026-11-08T10:00:00Z' },
        { kind: 'event', id: 'HealthCheckFailed', phase: 'Warning', message: 'timeout waiting for app', deployedAt: '2026-11-10T11:00:00Z' },
        { kind: 'revision', id: 'sha256:x', revision: 'main@sha1:bbb', phase: 'Applied', runs: 12, duration: '1.102930992s', firstAt: '2026-11-09T10:00:00Z', deployedAt: '2026-11-10T10:00:00Z' },
      ],
    })
    expect(html).toContain('>Applied<')
    expect(html).toContain('12 runs')
    expect(html).toContain('took 1.1s')
    expect(html).toContain('first ')
    expect(html).toContain('took 985ms')
    expect(html).not.toContain('984.729484ms')
    expect(html).toContain('HealthCheckFailed')
    expect(html).toContain('timeout waiting for app')
  })
})

describe('GitOpsActivityInsightView condition rows', () => {
  it('titles a failing condition by its type, not by the phase its chip repeats', () => {
    const html = render({
      summary: { tool: 'fluxcd', kind: 'Kustomization', namespace: 'flux-system', name: 'apps' },
      history: [{ kind: 'condition', id: 'Ready', phase: 'Failed', message: 'kustomize build failed' }],
    } as GitOpsInsight)
    expect(html).toContain('Ready condition')
    expect(html).not.toMatch(/>Failed<\/span>\s*<[^>]*>[^<]*Failed/)
  })
})

// Without patch access the user can't disable auto-sync either, so the role
// reason comes before the auto-sync advice.
it('names a role denial ahead of the auto-sync advice on Rollback', async () => {
  vi.useFakeTimers()
  const element = document.createElement('div')
  document.body.appendChild(element)
  const root = createRoot(element)
  const role = "Kubernetes denied permission to patch Argo CD Applications in argocd."
  const onRollback = vi.fn()
  await act(async () => { root.render(<GitOpsActivityInsightView insight={insight('Auto · prune')} onRollback={onRollback} rollbackDisabledReason={role} />) })
  const button = [...element.querySelectorAll('button')].find((b) => b.textContent === 'Rollback')!
  expect(button.disabled).toBe(false)
  expect(button.getAttribute('aria-disabled')).toBe('true')
  expect(document.getElementById(button.getAttribute('aria-describedby')!)?.textContent).toBe(role)
  expect(element.textContent).not.toContain('Each revision can be rolled back to.')
  await act(async () => {
    button.focus()
    button.click()
    vi.advanceTimersByTime(1000)
  })
  expect(document.activeElement).toBe(button)
  expect(document.body.querySelector('[role="tooltip"]')?.textContent).toBe(role)
  expect(onRollback).not.toHaveBeenCalled()
  await act(async () => root.unmount())
  element.remove()
  vi.useRealTimers()
})

describe('Argo Activity events', () => {
  const sha1 = '1'.repeat(40)

  it('renders Argo event rows with transition headings, occurrence span, neutral Normal events, and no Rollback on events', () => {
    const html = render({
      summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'guestbook', autoSyncMode: 'Manual' },
      capabilities: { sync: true, refresh: true, terminate: true, suspend: true, resume: true, syncWithSource: false, selectiveSync: true, rollback: true },
      history: [
        { kind: 'event', reason: 'SyncError', phase: 'Warning', message: 'repo unreachable', runs: 3, firstAt: '2026-11-10T11:20:00Z', deployedAt: '2026-11-10T11:30:00Z' },
        { kind: 'event', reason: 'ResourceUpdated', phase: 'Normal', message: 'Updated health status: Healthy -> Degraded', deployedAt: '2026-11-10T11:28:00Z' },
        { kind: 'event', reason: 'ResourceUpdated', phase: 'Normal', message: 'Updated sync status: -> OutOfSync', deployedAt: '2026-11-10T11:26:00Z' },
        { kind: 'event', reason: 'ResourceUpdated', phase: 'Normal', message: 'Updated health status: error cleared', deployedAt: '2026-11-10T11:25:00Z' },
        { kind: 'event', id: 'LegacyEventID', phase: 'Warning', message: 'legacy event row', deployedAt: '2026-11-10T11:20:00Z' },
        { id: '1', revision: sha1, rollbackable: true, deployedAt: '2026-11-10T11:00:00Z' },
      ],
    })
    expect(html).toContain('>Activity<')
    expect(html).toContain('SyncError')
    expect(html).toContain('>Event<')
    expect(html).toContain('×3')
    expect(html).toContain('last ')
    expect(html).toContain('first ')
    expect(html).toContain('repo unreachable')
    expect(html).toContain('Health: Healthy → Degraded')
    expect(html).toContain('Sync: OutOfSync')
    expect(html).not.toContain('Updated sync status: -> OutOfSync')
    expect(html).toContain('LegacyEventID')
    expect(html).toContain('Includes recent Kubernetes events for this Application')
    // Normal event mentioning "error" must NOT receive a red Failed chip.
    expect(html).not.toContain('>Failed<')
    // Only the real revision entry (#1) should carry a Rollback button.
    expect([...html.matchAll(/<button[^>]*>Rollback<\/button>/g)]).toHaveLength(1)
  })

  it('filters between All, Syncs/History, and Events with counts and resets when events expire or app changes', async () => {
    const element = document.createElement('div')
    document.body.appendChild(element)
    const root = createRoot(element)
    const mixed = (name: string, withEvents = true): GitOpsInsight => ({
      summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name, autoSyncMode: 'Manual' },
      capabilities: { sync: true, refresh: true, terminate: true, suspend: true, resume: true, syncWithSource: false, selectiveSync: true, rollback: true },
      history: [
        ...(withEvents ? [{ kind: 'event' as const, reason: 'SyncError', phase: 'Warning', message: 'repo unreachable', runs: 2, deployedAt: '2026-11-10T11:30:00Z' }] : []),
        { id: '1', revision: sha1, rollbackable: true, deployedAt: '2026-11-10T11:00:00Z' },
      ],
    })
    await act(async () => { root.render(<GitOpsActivityInsightView insight={mixed('app-a')} onRollback={() => {}} />) })
    const filterButtons = () => [...element.querySelectorAll('[aria-label="Filter activity"] button')].map((b) => b.textContent)
    expect(filterButtons()).toEqual(['All', 'Syncs', 'Events (1)'])

    const syncsBtn = [...element.querySelectorAll('button')].find((b) => b.textContent === 'Syncs')!
    await act(async () => { syncsBtn.click() })
    expect(element.textContent).toContain(sha1)
    expect(element.textContent).not.toContain('SyncError')

    const eventsBtn = [...element.querySelectorAll('button')].find((b) => b.textContent === 'Events (1)')!
    await act(async () => { eventsBtn.click() })
    expect(element.textContent).toContain('SyncError')
    expect(element.textContent).not.toContain(sha1)
    // Redundant per-row "Event" tag is omitted when Events filter is active.
    expect(element.textContent).not.toContain('Event·')

    // When events expire and later return, filter must have reset to All (not silently hide history).
    await act(async () => { root.render(<GitOpsActivityInsightView insight={mixed('app-a', false)} onRollback={() => {}} />) })
    expect(element.querySelector('[aria-label="Filter activity"]')).toBeNull()
    await act(async () => { root.render(<GitOpsActivityInsightView insight={mixed('app-a', true)} onRollback={() => {}} />) })
    expect(element.textContent).toContain('SyncError')
    expect(element.textContent).toContain(sha1)

    // Switching apps resets filter back to All.
    await act(async () => {
      const evBtn = [...element.querySelectorAll('button')].find((b) => b.textContent === 'Events (1)')!
      evBtn.click()
    })
    await act(async () => { root.render(<GitOpsActivityInsightView insight={mixed('app-b')} onRollback={() => {}} />) })
    expect(element.textContent).toContain('SyncError')
    expect(element.textContent).toContain(sha1)

    // Flux with condition + event labels the middle filter "History" (never "Syncs").
    await act(async () => {
      root.render(
        <GitOpsActivityInsightView
          insight={{
            summary: { tool: 'fluxcd', kind: 'Kustomization', namespace: 'flux-system', name: 'apps' },
            history: [
              { kind: 'event', id: 'HealthCheckFailed', phase: 'Warning', message: 'timeout' },
              { kind: 'condition', id: 'Ready', phase: 'Failed', message: 'kustomize build failed' },
            ],
          }}
        />,
      )
    })
    expect(filterButtons()).toEqual(['All', 'History', 'Events (1)'])

    await act(async () => root.unmount())
    element.remove()
  })

  it('discloses inline root-event coverage, truncation, stale refresh errors, and accurate empty states', async () => {
    const deniedHtml = render({
      summary: { tool: 'argocd', kind: 'ApplicationSet', namespace: 'argocd', name: 'fleet', rootEventsStatus: 'denied' },
      history: [],
    })
    expect(deniedHtml).toContain('>Activity<')
    expect(deniedHtml).toContain('Kubernetes events unavailable — requires permission to list events in <code')
    expect(deniedHtml).toContain('argocd')
    expect(deniedHtml).toContain('No recorded activity yet.')
    expect(deniedHtml).not.toContain('No deployments yet.')

    const pendingEmptyHtml = render({
      summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'guestbook', rootEventsStatus: 'pending', rootEventsPending: true },
      history: [],
    })
    expect(pendingEmptyHtml).toContain('Loading Kubernetes events…')

    const truncatedHtml = render({
      summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'guestbook', rootEventsStatus: 'ok', rootEventsTruncated: true, rootEventsCap: 20 },
      history: [{ kind: 'event', reason: 'SyncError', phase: 'Warning', message: 'boom', deployedAt: '2026-11-10T11:30:00Z' }],
    })
    expect(truncatedHtml).toContain('Showing 20 notable events for this Application (warnings prioritized)')

    // Flux and remote Argo apps must not claim managed-resource events appear under Resources.
    const fluxFooterHtml = render({
      summary: { tool: 'fluxcd', kind: 'Kustomization', namespace: 'flux-system', name: 'apps', rootEventsStatus: 'ok' },
      history: [{ kind: 'event', id: 'HealthCheckFailed', phase: 'Warning', message: 'timeout', deployedAt: '2026-11-10T11:30:00Z' }],
    })
    expect(fluxFooterHtml).toContain("events for managed resources aren&#x27;t shown here")
    expect(fluxFooterHtml).not.toContain('appear under Resources')

    // Older Radar backend omitting rootEventsStatus with zero events must not claim event coverage.
    const legacyHtml = render({
      summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'guestbook' },
      history: [{ id: '1', revision: sha1, deployedAt: '2026-11-10T11:00:00Z' }],
    })
    expect(legacyHtml).not.toContain('Includes recent Kubernetes events')

    const onRetry = vi.fn()
    const element = document.createElement('div')
    document.body.appendChild(element)
    const root = createRoot(element)
    await act(async () => {
      root.render(
        <GitOpsActivityInsightView
          insight={{
            summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'guestbook' },
            history: [{ id: '1', revision: sha1, deployedAt: '2026-11-10T11:00:00Z' }],
          }}
          error={new Error('503 Service Unavailable')}
          onRetry={onRetry}
        />,
      )
    })
    expect(element.textContent).toContain("Activity couldn't refresh — showing last loaded data.")
    expect(element.textContent).toContain(sha1)
    const retryBtn = [...element.querySelectorAll('button')].find((b) => b.textContent?.includes('Retry'))!
    await act(async () => { retryBtn.click() })
    expect(onRetry).toHaveBeenCalledTimes(1)
    await act(async () => root.unmount())
    element.remove()
  })
})
