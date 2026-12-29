// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToString } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import type { GitOpsIssue } from '../../../types/gitops-insights'
import { GitOpsDetailLayout } from '../GitOpsDetailLayout'
import { RollbackDialog } from '../RollbackDialog'
import { SyncOptionsDialog } from '../SyncOptionsDialog'
import { GitOpsIssuesBand } from './GitOpsInsightViews'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

const windowIssues: GitOpsIssue[] = [
  {
    reason: 'SyncWindowBlocked', scope: 'operation', severity: 'warning',
    message: "A sync window is holding this sync. Argo CD continues it when the AppProject's sync windows allow syncing.",
    action: 'Wait for the window, or terminate the operation to drop it. A terminated operation stays Terminating until a window allows syncing; it applies nothing more, and changes already applied stay.',
  },
  {
    reason: 'SyncWindowBlocked', scope: 'operation', severity: 'warning',
    message: 'This operation was terminated while a sync window held it. Argo CD completes the termination when a window allows syncing. It applies nothing more; changes already applied stay.',
    action: "Wait for the window to open, or change the AppProject's sync windows.",
  },
  {
    reason: 'SyncWaveBlocked', scope: 'operation', severity: 'warning',
    message: 'Wave 1 (2 resources) did not run because Deployment db in wave 0 failed.',
    action: 'Fix Deployment db in wave 0, then retry the sync to unblock later waves.',
  },
]

describe('sync-window insights', () => {
  it.each(windowIssues)('shows the full message and action for $message', (issue) => {
    for (const issues of [[issue], [issue, { ...issue, reason: 'OtherIssue' }]]) {
      const html = renderToString(<GitOpsIssuesBand issues={issues} />)
      expect(html).toMatch(/<span class="[^"]*whitespace-normal break-words">/)
      expect(html).not.toMatch(/<span class="[^"]*truncate">/)
      expect(html).toContain(issue.message.replaceAll("'", '&#x27;'))
      expect(html).toContain(`>${issue.action!.replaceAll("'", '&#x27;')}</p>`)
    }
  })

  it('renders local-time pill only when syncWindow is currently blocked, and localizes embedded UTC timestamps without duplicating the pill', () => {
    const future = new Date(Date.now() + 2 * 60 * 60 * 1000).toISOString()
    const blockedHtml = renderToString(
      <GitOpsIssuesBand
        issues={[windowIssues[0]!]}
        syncWindow={{ project: 'prod', autoBlocked: true, manualBlocked: true, nextChange: future }}
      />,
    )
    expect(blockedHtml).toContain('>Sync window blocked<')
    expect(blockedHtml).not.toContain('>SyncWindowBlocked<')
    expect(blockedHtml).toContain('next change in 2h')

    // Proactive banner with an embedded UTC timestamp swaps to browser local time
    // in place instead of showing mixed UTC + local times or duplicating the pill.
    const proactiveHtml = renderToString(
      <GitOpsIssuesBand
        issues={[{
          reason: 'SyncWindowBlocked',
          scope: 'operation',
          severity: 'warning',
          message: 'Syncs are blocked by AppProject "prod" sync window until 14:00 UTC (2026-12-27).',
        }]}
        syncWindow={{ project: 'prod', autoBlocked: true, manualBlocked: true, nextChange: future }}
      />,
    )
    expect(proactiveHtml).not.toContain('14:00 UTC')
    expect(proactiveHtml).toContain('(in 2h)')
    expect(proactiveHtml).not.toContain('next change in 2h')

    // Window already open (nextChange is a future freeze start): do not show
    // tomorrow's freeze start as a reopening countdown on a stale controller hold.
    const openHtml = renderToString(
      <GitOpsIssuesBand
        issues={[windowIssues[0]!]}
        syncWindow={{ project: 'prod', autoBlocked: false, manualBlocked: false, nextChange: future }}
      />,
    )
    expect(openHtml).not.toContain('in 2h')
  })

  it('warns without promising delayed execution in SyncOptionsDialog for sync, dry-run, and selective validation', async () => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const root = createRoot(container)
    const blockedWindow = { project: 'prod', autoBlocked: true, manualBlocked: true, nextChange: new Date(Date.now() + 3600_000).toISOString() }

    await act(async () => {
      root.render(
        <SyncOptionsDialog
          open
          appLabel="argocd/billing"
          syncWindow={blockedWindow}
          onCancel={() => {}}
          onConfirm={() => {}}
        />,
      )
    })
    // Assert the immediate-execution caveat is visible OUTSIDE any collapsed disclosure.
    const visibleDialogText = () => {
      const clone = document.body.querySelector('[role="dialog"]')!.cloneNode(true) as HTMLElement
      clone.querySelectorAll('[inert]').forEach((el) => el.remove())
      return clone.textContent ?? ''
    }
    expect(visibleDialogText()).toContain('Sync window is blocking manual syncs')
    expect(visibleDialogText()).not.toContain('Argo CD 2.11+')
    expect(visibleDialogText()).toContain("run it immediately on controllers that don't enforce manual sync windows")
    expect(document.body.textContent).toContain('How Argo CD handles this')
    expect(document.body.textContent).toContain('Argo CD 2.11+ holds submitted operations as Running')
    expect(visibleDialogText()).toContain('Submit sync')
    expect(visibleDialogText()).not.toContain('Queue sync')

    // Loading and unknown sync-window states give honest feedback before policy resolves.
    await act(async () => {
      root.render(
        <SyncOptionsDialog
          open
          appLabel="argocd/billing"
          syncWindowState="loading"
          onCancel={() => {}}
          onConfirm={() => {}}
        />,
      )
    })
    expect(visibleDialogText()).toContain('Checking AppProject sync windows…')

    await act(async () => {
      root.render(
        <SyncOptionsDialog
          open
          appLabel="argocd/billing"
          syncWindowState="unknown"
          onCancel={() => {}}
          onConfirm={() => {}}
        />,
      )
    })
    expect(visibleDialogText()).toContain('Sync window status unknown')
    expect(visibleDialogText()).toContain("Radar couldn't verify this project's sync policy")

    // Inherited global blockingProjects names the owning global project(s) accurately.
    await act(async () => {
      root.render(
        <SyncOptionsDialog
          open
          appLabel="argocd/billing"
          syncWindow={{ ...blockedWindow, project: 'team-a', blockingProjects: ['global-freeze', 'team-a'] }}
          onCancel={() => {}}
          onConfirm={() => {}}
        />,
      )
    })
    expect(document.body.textContent).toContain('AppProjects global-freeze, team-a block manual syncs')

    // Invalid inherited window explains configuration repair with no false reopening time.
    await act(async () => {
      root.render(
        <SyncOptionsDialog
          open
          appLabel="argocd/billing"
          syncWindow={{ project: 'team-a', blockingProjects: ['global-broken'], autoBlocked: true, manualBlocked: true, invalidWindow: true }}
          onCancel={() => {}}
          onConfirm={() => {}}
        />,
      )
    })
    expect(document.body.textContent).toContain('Invalid sync window is blocking manual syncs')
    expect(document.body.textContent).toContain('AppProject global-broken has an invalid matching sync window with no scheduled reopening time')

    // Restore single-project window for the dry-run toggle check below.
    await act(async () => {
      root.render(
        <SyncOptionsDialog
          open
          appLabel="argocd/billing"
          syncWindow={blockedWindow}
          onCancel={() => {}}
          onConfirm={() => {}}
        />,
      )
    })

    // Checking Dry run must keep the warning and label the CTA "Submit dry-run".
    const dryRunToggle = [...document.querySelectorAll('label')]
      .find((l) => l.textContent?.startsWith('Dry run'))!
      .querySelector('input')!
    await act(async () => { dryRunToggle.click() })
    expect(visibleDialogText()).toContain('Sync window is blocking manual syncs')
    expect(visibleDialogText()).toContain("run immediately on controllers that don't enforce manual sync windows")
    expect(visibleDialogText()).toContain('Submit dry-run')
    expect(visibleDialogText()).not.toContain('Run dry-run')

    // Selective resource sync warns that Dry-run validation may also time out while pending.
    await act(async () => {
      root.render(
        <SyncOptionsDialog
          open
          appLabel="argocd/billing"
          resource={{ kind: 'Deployment', group: 'apps', namespace: 'prod', name: 'api' }}
          syncWindow={blockedWindow}
          onCancel={() => {}}
          onConfirm={() => {}}
          onValidate={() => {}}
        />,
      )
    })
    expect(document.body.textContent).toContain('Submit resource sync')
    expect(document.body.textContent).toContain('Dry-run may time out while leaving the operation pending')

    await act(async () => { root.unmount() })
    container.remove()
  })

  it('warns and labels CTA as Submit rollback in RollbackDialog when manualBlocked is true', async () => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const root = createRoot(container)
    await act(async () => {
      root.render(
        <RollbackDialog
          open
          appLabel="argocd/billing"
          revision="abc1234"
          historyId="2"
          syncWindow={{ project: 'prod', autoBlocked: true, manualBlocked: true, nextChange: new Date(Date.now() + 3600_000).toISOString(), nextState: 'allow' }}
          onCancel={() => {}}
          onConfirm={() => {}}
        />,
      )
    })
    const clone = document.body.querySelector('[role="dialog"]')!.cloneNode(true) as HTMLElement
    clone.querySelectorAll('[inert]').forEach((el) => el.remove())
    const visibleRollbackText = clone.textContent ?? ''
    expect(visibleRollbackText).toContain('Sync window is blocking manual syncs')
    expect(visibleRollbackText).not.toContain('Argo CD 2.11+')
    expect(visibleRollbackText).toContain("run it immediately on controllers that don't enforce manual sync windows")
    expect(visibleRollbackText).toContain('Submit rollback')
    expect(document.body.textContent).toContain('How Argo CD handles this')
    const dialogEl = document.body.querySelector('[role="dialog"]')!
    expect(dialogEl.className).toContain('max-h-[calc(100vh-2rem)]')
    expect(dialogEl.querySelector('.overflow-y-auto')).not.toBeNull()
    await act(async () => { root.unmount() })
    container.remove()
  })

  it('warns beside the one-click remediation button when a sync window blocks manual syncs', () => {
    const html = renderToString(
      <GitOpsIssuesBand
        issues={[{
          reason: 'SyncFailed',
          scope: 'operation',
          severity: 'critical',
          message: 'namespaces "payments" not found',
          remediation: { kind: 'create-namespace', target: 'payments', hint: 'Creates namespace payments and retries sync.' },
        }]}
        syncWindow={{ project: 'prod', autoBlocked: true, manualBlocked: true }}
        onRemediate={() => {}}
      />,
    )
    expect(html).toContain('Create namespace payments &amp; submit sync')
    expect(html).toContain('Creates the namespace, then submits a sync — Argo CD may hold it until the window opens')
    expect(html).not.toContain('Argo CD 2.11+')
  })

  it('hides Auto-sync paused header chip on manual-only apps while keeping Syncs blocked with transition-aware timing', () => {
    const baseProps = {
      identity: { kind: 'applications', group: 'argoproj.io', namespace: 'argocd', name: 'billing', kindLabel: 'Application', toolLabel: 'ArgoCD' },
      status: { sync: 'Synced' as const, health: 'Healthy' as const, suspended: false },
      terminating: false,
      terminatingChipTooltip: '',
      terminatingActionTooltip: '',
      detail: { autoSyncMode: 'Manual', project: 'prod' },
      insightLoading: false,
      isArgoApp: true,
      isFlux: false,
      isFluxWorkload: false,
      activeTab: 'topology' as const,
      onTabChange: () => {},
      fullscreen: false,
      onToggleFullscreen: () => {},
      renderTabBody: () => null,
      onNavigateRoot: () => {},
    }
    const autoOnlyHtml = renderToString(
      <GitOpsDetailLayout
        {...baseProps}
        insight={{
          summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'billing', autoSyncMode: 'Manual', syncWindow: { project: 'prod', autoBlocked: true, manualBlocked: false } },
          issues: [], changes: [], plan: [], history: [],
        }}
      />,
    )
    expect(autoOnlyHtml).toContain('Auto-sync off')
    expect(autoOnlyHtml).not.toContain('Auto-sync paused')

    const future = new Date(Date.now() + 2 * 60 * 60 * 1000).toISOString()
    const fullBlockHtml = renderToString(
      <GitOpsDetailLayout
        {...baseProps}
        insight={{
          summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'billing', autoSyncMode: 'Manual', syncWindow: { project: 'prod', autoBlocked: true, manualBlocked: true, nextChange: future, nextState: 'allow' } },
          issues: [], changes: [], plan: [], history: [],
        }}
      />,
    )
    expect(fullBlockHtml).toContain('Syncs blocked')
    expect(fullBlockHtml).toContain('until ')
    expect(fullBlockHtml).not.toContain('((')

    const manualOpensHtml = renderToString(
      <GitOpsDetailLayout
        {...baseProps}
        insight={{
          summary: { tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'billing', autoSyncMode: 'Auto', syncWindow: { project: 'prod', autoBlocked: true, manualBlocked: true, nextChange: future, nextState: 'manual_only' } },
          issues: [], changes: [], plan: [], history: [],
        }}
      />,
    )
    expect(manualOpensHtml).toContain('manual opens ')
  })

  it('promotes SyncWaveBlocked above per-resource Degraded issues without displacing critical app conditions', () => {
    const invalidSpec: GitOpsIssue = {
      reason: 'InvalidSpecError',
      scope: 'condition',
      severity: 'critical',
      message: 'Application spec is invalid',
    }
    const degraded: GitOpsIssue = {
      reason: 'Degraded',
      scope: 'resource',
      severity: 'critical',
      message: 'Job migrate-pre is Degraded',
    }
    const waveBlocked = windowIssues[2]!
    const html = renderToString(<GitOpsIssuesBand issues={[degraded, waveBlocked]} />)
    expect(html).toContain('>Sync wave blocked<')
    expect(html).not.toContain('>SyncWaveBlocked<')
    expect(html).toContain(waveBlocked.message)
    expect(html.indexOf('Sync wave blocked')).toBeLessThan(html.indexOf('Degraded'))

    // Critical app-level condition stays ahead of SyncWaveBlocked.
    const withConditionHtml = renderToString(<GitOpsIssuesBand issues={[invalidSpec, degraded, waveBlocked]} />)
    expect(withConditionHtml.indexOf('InvalidSpecError')).toBeLessThan(withConditionHtml.indexOf('Sync wave blocked'))
    expect(withConditionHtml.indexOf('Sync wave blocked')).toBeLessThan(withConditionHtml.indexOf('Degraded'))
  })

  it('folds SyncWaveBlocked into a generic Argo operation failure card with Inspect blocker action and cause', () => {
    const genericOp: GitOpsIssue = {
      reason: 'Failed',
      scope: 'operation',
      severity: 'critical',
      message: 'one or more synchronization tasks completed unsuccessfully',
      action: 'Open Activity for operation details.',
    }
    const waveBlocked: GitOpsIssue = {
      reason: 'SyncWaveBlocked',
      scope: 'operation',
      severity: 'warning',
      message: '3 resources in waves 0–1 did not run after PreSync Job migrate-pre failed.',
      cause: 'Job migrate-pre: Job has reached the specified backoff limit',
      action: 'Fix PreSync Job migrate-pre, then retry the sync to run the remaining resources.',
      refs: [{ group: 'batch', kind: 'Job', namespace: 'shop', name: 'migrate-pre' }],
    }
    const degraded: GitOpsIssue = {
      reason: 'Degraded',
      scope: 'resource',
      severity: 'critical',
      message: 'Job migrate-pre is Degraded',
    }
    const html = renderToString(<GitOpsIssuesBand issues={[genericOp, degraded, waveBlocked]} onSelectIssue={() => {}} />)
    expect(html).toContain('3 resources in waves 0–1 did not run after PreSync Job migrate-pre failed.')
    expect(html).toContain('Job migrate-pre: Job has reached the specified backoff limit')
    expect(html).toContain('Inspect blocker')
    expect(html).not.toContain('Open Activity for operation details.')
    expect(html).not.toContain('>Sync wave blocked<')
  })
})
