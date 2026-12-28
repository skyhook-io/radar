import { renderToString } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import type { GitOpsIssue } from '../../../types/gitops-insights'
import { GitOpsIssuesBand } from './GitOpsInsightViews'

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

    // AutoSyncBlockedEmpty renders humanized as well.
    const emptyGuardHtml = renderToString(<GitOpsIssuesBand issues={[{ reason: 'AutoSyncBlockedEmpty', scope: 'operation', severity: 'warning', message: 'Empty render blocked.' }]} />)
    expect(emptyGuardHtml).toContain('>Auto-sync blocked<')
    expect(emptyGuardHtml).not.toContain('>AutoSyncBlockedEmpty<')
  })
})
