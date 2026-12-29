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
  it('shows runs, duration, events, and preserves Flux revision headings without Argo #id formatting', () => {
    const html = render({
      summary: { tool: 'fluxcd', kind: 'Kustomization', namespace: 'team', name: 'app' },
      history: [
        { kind: 'revision', id: 'sha256:y', revision: 'main@sha1:ccc', phase: 'Applied', runs: 2, duration: '984.729484ms', deployedAt: '2026-11-08T10:00:00Z' },
        { kind: 'event', id: 'HealthCheckFailed', phase: 'Warning', message: 'timeout waiting for app', deployedAt: '2026-11-10T11:00:00Z' },
        { kind: 'revision', id: 'sha256:x', revision: 'main@sha1:bbb', phase: 'Applied', runs: 12, duration: '1.102930992s', firstAt: '2026-11-09T10:00:00Z', deployedAt: '2026-11-10T10:00:00Z' },
      ],
    })
    expect(html).toContain('>main@sha1:ccc<')
    expect(html).not.toContain('#sha256:y')
    expect(html).toContain('>Applied<')
    expect(html).toContain('12 runs')
    expect(html).toContain('took 1.1s')
    expect(html).toContain('first ')
    expect(html).toContain('took 985ms')
    expect(html).not.toContain('984.729484ms')
    expect(html).toContain('HealthCheckFailed')
    expect(html).toContain('timeout waiting for app')

    const helmHtml = render({
      summary: { tool: 'fluxcd', kind: 'HelmRelease', namespace: 'team', name: 'chart' },
      history: [
        { kind: 'revision', id: '3', revision: '1.2.3 · release 3', phase: 'Deployed', deployedAt: '2026-11-10T10:00:00Z' },
      ],
    })
    expect(helmHtml).toContain('>1.2.3 · release 3<')
    expect(helmHtml).not.toContain('#3 ·')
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
    const shortSha1 = sha1.slice(0, 7)
    await act(async () => { root.render(<GitOpsActivityInsightView insight={mixed('app-a')} onRollback={() => {}} />) })
    const filterButtons = () => [...element.querySelectorAll('[aria-label="Filter activity"] button')].map((b) => b.textContent)
    expect(filterButtons()).toEqual(['All', 'Syncs', 'Events (1)'])

    const syncsBtn = [...element.querySelectorAll('button')].find((b) => b.textContent === 'Syncs')!
    await act(async () => { syncsBtn.click() })
    expect(element.textContent).toContain(shortSha1)
    expect(element.textContent).not.toContain('SyncError')

    const eventsBtn = [...element.querySelectorAll('button')].find((b) => b.textContent === 'Events (1)')!
    await act(async () => { eventsBtn.click() })
    expect(element.textContent).toContain('SyncError')
    expect(element.textContent).not.toContain(shortSha1)
    // Redundant per-row "Event" tag is omitted when Events filter is active.
    expect(element.textContent).not.toContain('Event·')

    // When events expire and later return, filter must have reset to All (not silently hide history).
    await act(async () => { root.render(<GitOpsActivityInsightView insight={mixed('app-a', false)} onRollback={() => {}} />) })
    expect(element.querySelector('[aria-label="Filter activity"]')).toBeNull()
    await act(async () => { root.render(<GitOpsActivityInsightView insight={mixed('app-a', true)} onRollback={() => {}} />) })
    expect(element.textContent).toContain('SyncError')
    expect(element.textContent).toContain(shortSha1)

    // Switching apps resets filter back to All.
    await act(async () => {
      const evBtn = [...element.querySelectorAll('button')].find((b) => b.textContent === 'Events (1)')!
      evBtn.click()
    })
    await act(async () => { root.render(<GitOpsActivityInsightView insight={mixed('app-b')} onRollback={() => {}} />) })
    expect(element.textContent).toContain('SyncError')
    expect(element.textContent).toContain(shortSha1)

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
    expect(deniedHtml).toContain('No recorded history yet.')
    expect(deniedHtml).not.toContain('No recorded activity yet.')
    expect(deniedHtml).not.toContain('No deployments yet.')

    const deniedAppHtml = render({
      summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'guestbook', rootEventsStatus: 'denied' },
      history: [],
    })
    expect(deniedAppHtml).toContain('No sync history recorded yet.')
    expect(deniedAppHtml).not.toContain('No recorded activity yet.')

    const pendingEmptyHtml = render({
      summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'guestbook', rootEventsStatus: 'pending' },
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
    expect(element.textContent).toContain(sha1.slice(0, 7))
    const retryBtn = [...element.querySelectorAll('button')].find((b) => b.textContent?.includes('Retry'))!
    await act(async () => { retryBtn.click() })
    expect(onRetry).toHaveBeenCalledTimes(1)
    await act(async () => root.unmount())
    element.remove()
  })
})

describe('Argo Activity cross-revision Compare', () => {
  const sha0 = '0'.repeat(40)
  const sha1 = '1'.repeat(40)
  const sha2 = '2'.repeat(40)

  it('supports inline Compare defaulting to previous revision, chronological #0, swap direction, appKey reset, and survives incoming rows', async () => {
    const element = document.createElement('div')
    document.body.appendChild(element)
    const root = createRoot(element)
    const renderDiff = vi.fn(({ base, target }) => (
      <div data-testid="history-diff">{`${base.id}->${target.id}:${base.revision.slice(0, 4)}->${target.revision.slice(0, 4)}`}</div>
    ))
    const baseInsight = (extraRows: GitOpsInsight['history'] = [], appName = 'guestbook'): GitOpsInsight => ({
      summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: appName, autoSyncMode: 'Manual' },
      capabilities: { sync: true, refresh: true, terminate: true, suspend: true, resume: true, syncWithSource: false, selectiveSync: true, rollback: true },
      history: [
        ...(extraRows ?? []),
        { id: '2', revision: sha2, deployedAt: '2026-11-10T12:00:00Z', git: { repoURL: 'https://github.com/acme/repo', renderable: true } },
        { id: '1', revision: sha1, deployedAt: '2026-11-10T11:00:00Z', git: { repoURL: 'https://github.com/acme/repo', renderable: true } },
        { id: '0', revision: sha0, deployedAt: '2026-11-10T10:00:00Z', git: { repoURL: 'https://github.com/acme/repo', renderable: true } },
      ],
    })

    await act(async () => {
      root.render(<GitOpsActivityInsightView insight={baseInsight()} renderHistoryDiff={renderDiff} />)
    })
    expect(element.textContent).toContain(`#2 · ${sha2.slice(0, 7)}`)
    const compareButtons = [...element.querySelectorAll('button')].filter((b) => b.textContent?.includes('Compare'))
    expect(compareButtons).toHaveLength(3)

    // Open Compare on row #2 → defaults to previous older revision #1, and labels Rollback with target ID.
    await act(async () => { compareButtons[0]!.click() })
    expect(element.querySelector('[data-testid="history-diff"]')?.textContent).toBe('1->2:1111->2222')
    expect(element.innerHTML).toContain(`https://github.com/acme/repo/compare/${sha1}..${sha2}`)
    expect(element.querySelector('select')?.getAttribute('aria-label')).toBe('From: compare base revision')

    // Swap direction flips 1 -> 2 into 2 -> 1 and moves the select to the target slot.
    const swapBtn = element.querySelector('button[aria-label="Swap comparison direction"]') as HTMLButtonElement
    await act(async () => { swapBtn.click() })
    expect(element.querySelector('[data-testid="history-diff"]')?.textContent).toBe('2->1:2222->1111')
    expect(element.querySelector('select')?.getAttribute('aria-label')).toBe('To: compare target revision')
    expect(element.innerHTML).toContain(`https://github.com/acme/repo/compare/${sha2}..${sha1}`)
    await act(async () => { swapBtn.click() })
    expect(element.querySelector('[data-testid="history-diff"]')?.textContent).toBe('1->2:1111->2222')

    // Switch base to #0 (non-adjacent 0 → 2), then collapse & reopen to confirm selection persists.
    const select = element.querySelector('select') as HTMLSelectElement
    await act(async () => {
      select.value = '0'
      select.dispatchEvent(new Event('change', { bubbles: true }))
    })
    expect(element.querySelector('[data-testid="history-diff"]')?.textContent).toBe('0->2:0000->2222')
    await act(async () => { compareButtons[0]!.click() })
    await act(async () => { compareButtons[0]!.click() })
    expect(element.querySelector('[data-testid="history-diff"]')?.textContent).toBe('0->2:0000->2222')

    // A new row arrives at index 0: stable keys preserve open panel & #0 base selection!
    await act(async () => {
      root.render(
        <GitOpsActivityInsightView
          insight={baseInsight([{ phase: 'Running', revision: sha2, startedAt: '2026-11-10T12:05:00Z' }])}
          renderHistoryDiff={renderDiff}
        />,
      )
    })
    expect(element.querySelector('[data-testid="history-diff"]')?.textContent).toBe('0->2:0000->2222')

    // Evict #0 from retained history: show an explicit expiration notice instead of silently switching to #1 → #2.
    renderDiff.mockClear()
    const evicted: GitOpsInsight = {
      ...baseInsight(),
      history: baseInsight().history!.filter((h) => h.id !== '0'),
    }
    await act(async () => {
      root.render(<GitOpsActivityInsightView insight={evicted} renderHistoryDiff={renderDiff} />)
    })
    expect(renderDiff).not.toHaveBeenCalled()
    expect(element.querySelector('[data-testid="history-diff"]')).toBeNull()
    expect(element.textContent).toContain('Revision #0 is no longer in retained history.')

    // Explicitly selecting remaining revision #1 resumes diff rendering.
    const evictedSelect = element.querySelector('select') as HTMLSelectElement
    await act(async () => {
      evictedSelect.value = '1'
      evictedSelect.dispatchEvent(new Event('change', { bubbles: true }))
    })
    expect(element.querySelector('[data-testid="history-diff"]')?.textContent).toBe('1->2:1111->2222')

    // Reusing numeric history IDs for different commits (e.g. recreated Application) must not silently compare unrelated SHAs.
    const sha3 = '3'.repeat(40)
    const sha4 = '4'.repeat(40)
    renderDiff.mockClear()
    await act(async () => {
      root.render(
        <GitOpsActivityInsightView
          insight={{
            ...baseInsight(),
            history: [
              { id: '2', revision: sha4, deployedAt: '2026-11-11T12:00:00Z', git: { repoURL: 'https://github.com/acme/repo', renderable: true } },
              { id: '1', revision: sha3, deployedAt: '2026-11-11T11:00:00Z', git: { repoURL: 'https://github.com/acme/repo', renderable: true } },
            ],
          }}
          renderHistoryDiff={renderDiff}
        />,
      )
    })
    expect(renderDiff).not.toHaveBeenCalled()
    expect(element.querySelector('[data-testid="history-diff"]')).toBeNull()

    // Switching to another app resets Compare panel state cleanly.
    await act(async () => {
      root.render(<GitOpsActivityInsightView insight={baseInsight([], 'other-app')} renderHistoryDiff={renderDiff} />)
    })
    expect(element.querySelector('[data-testid="history-diff"]')).toBeNull()

    // Open Compare on oldest entry #0: defaults chronologically forward (#0 → #1).
    const buttonsAgain = [...element.querySelectorAll('button')].filter((b) => b.textContent?.includes('Compare'))
    await act(async () => { buttonsAgain[2]!.click() })
    expect(element.querySelector('[data-testid="history-diff"]')?.textContent).toBe('0->1:0000->1111')

    await act(async () => root.unmount())
    element.remove()
  })

  it('omits rollback from the History header hint while auto-sync blocks rollback', async () => {
    const element = document.createElement('div')
    document.body.appendChild(element)
    const root = createRoot(element)
    await act(async () => {
      root.render(
        <GitOpsActivityInsightView
          insight={{
            summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'guestbook', autoSyncMode: 'Auto · prune' },
            capabilities: { sync: true, refresh: true, terminate: true, suspend: true, resume: true, syncWithSource: false, selectiveSync: true, rollback: true },
            history: [
              { id: '1', revision: sha1, git: { repoURL: 'https://github.com/acme/repo', renderable: true } },
              { id: '0', revision: sha0, git: { repoURL: 'https://github.com/acme/repo', renderable: true } },
            ],
          }}
          onRollback={() => {}}
          renderHistoryDiff={() => <div />}
        />,
      )
    })
    const infoTrigger = element.querySelector('h2 + span') as HTMLElement
    expect(infoTrigger).not.toBeNull()
    vi.useFakeTimers()
    await act(async () => {
      infoTrigger.dispatchEvent(new MouseEvent('mouseover', { bubbles: true }))
      vi.advanceTimersByTime(200)
    })
    const tooltip = document.body.querySelector('[role="tooltip"]')?.textContent ?? ''
    expect(tooltip).toBe('Compare single-source revisions with matching source settings inline.')
    await act(async () => root.unmount())
    element.remove()
    vi.useRealTimers()
  })

  it('keeps Rollback label stable while Compare is open and explains changed source settings', async () => {
    const element = document.createElement('div')
    document.body.appendChild(element)
    const root = createRoot(element)
    await act(async () => {
      root.render(
        <GitOpsActivityInsightView
          insight={{
            summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'guestbook', autoSyncMode: 'Manual' },
            capabilities: { sync: true, refresh: true, terminate: true, suspend: true, resume: true, syncWithSource: false, selectiveSync: true, rollback: true, argoDiffAvailable: true },
            history: [
              { id: '2', revision: sha2, git: { repoURL: 'https://github.com/acme/repo', renderable: true } },
              { id: '1', revision: sha1, git: { repoURL: 'https://github.com/acme/repo', renderable: true } },
              { id: '0', revision: sha0, git: { repoURL: 'https://github.com/acme/repo', renderable: false } },
            ],
          }}
          onRollback={() => {}}
          renderHistoryDiff={() => <div data-testid="diff" />}
        />,
      )
    })
    const compareBtn = [...element.querySelectorAll('button')].find((b) => b.textContent?.includes('Compare'))!
    await act(async () => { compareBtn.click() })
    // Rollback keeps a stable label so opening Compare never shifts Compare left under the cursor.
    expect([...element.querySelectorAll('button')].some((b) => b.textContent === 'Rollback')).toBe(true)
    expect(element.textContent).toContain('Only revisions matching the Application')

    // Changed source settings (1 current renderable revision + earlier non-matching revision) explains inline
    await act(async () => {
      root.render(
        <GitOpsActivityInsightView
          insight={{
            summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'changed-src' },
            capabilities: { sync: true, refresh: true, terminate: true, suspend: true, resume: true, syncWithSource: false, selectiveSync: true, rollback: false, argoDiffAvailable: true },
            history: [
              { id: '2', revision: sha2, git: { repoURL: 'https://github.com/acme/repo', renderable: true } },
              { id: '1', revision: sha1, git: { repoURL: 'https://github.com/acme/repo', renderable: false } },
            ],
          }}
          renderHistoryDiff={() => <div />}
        />,
      )
    })
    expect(element.textContent).toContain('Inline Compare is unavailable because earlier revisions used different source settings.')
    await act(async () => root.unmount())
    element.remove()
  })

  it('hides Compare when fewer than two distinct renderable revisions exist', () => {
    const html = renderToString(
      <GitOpsActivityInsightView
        insight={{
          summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'guestbook' },
          history: [
            { id: '2', revision: sha0, git: { repoURL: 'https://github.com/acme/repo', renderable: true } },
            { id: '1', revision: sha0, git: { repoURL: 'https://github.com/acme/repo', renderable: true } },
          ],
        }}
        renderHistoryDiff={() => <div />}
      />,
    )
    expect(html).not.toContain('Compare')
  })
})
