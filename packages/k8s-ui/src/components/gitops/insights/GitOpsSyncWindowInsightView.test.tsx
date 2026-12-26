// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToString } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import type { GitOpsIssue } from '../../../types/gitops-insights'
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

  it('renders local-time pill when syncWindow.nextChange is supplied on SyncWindowBlocked', () => {
    const future = new Date(Date.now() + 2 * 60 * 60 * 1000).toISOString()
    const html = renderToString(
      <GitOpsIssuesBand
        issues={[windowIssues[0]!]}
        syncWindow={{ project: 'prod', autoBlocked: true, manualBlocked: true, nextChange: future }}
      />,
    )
    expect(html).toContain('in 2h')
  })

  it('warns and labels primary CTA as Queue sync in SyncOptionsDialog when manualBlocked is true', async () => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const root = createRoot(container)
    await act(async () => {
      root.render(
        <SyncOptionsDialog
          open
          appLabel="argocd/billing"
          syncWindow={{ project: 'prod', autoBlocked: true, manualBlocked: true, nextChange: new Date(Date.now() + 3600_000).toISOString() }}
          onCancel={() => {}}
          onConfirm={() => {}}
        />,
      )
    })
    expect(document.body.textContent).toContain('Sync window is currently blocking manual syncs')
    expect(document.body.textContent).toContain('Queue sync')
    await act(async () => { root.unmount() })
    container.remove()
  })
})
