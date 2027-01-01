// @vitest-environment jsdom
import { describe, expect, it, vi } from 'vitest'
import { renderToString } from 'react-dom/server'
import type { Issue } from '@skyhook-io/k8s-ui'
import { ProblemsPanel } from './HomeView'
import { uncheckedSourceNotice } from '../issues/uncheckedSources'
import type { IssuesResponse } from '../../api/client'

vi.mock('../diagnose/LocalDiagnoseAction', () => ({ IssueDiagnoseButton: () => null, useIssueDiagnoseShown: () => true }))

const line = "Helm releases couldn't be checked, so failed or stuck releases may be missing."
const generic = "Some issue checks couldn't run, so issues may be missing."
const helm = [{ source: 'helm', reason: 'read_failed' }]
const issue: Issue = {
  id: 'pod-failed', severity: 'critical' as const, source: 'problem', category: 'workload', category_group: 'workload', grouping_scope: 'resource',
  kind: 'Pod', group: '', namespace: 'db', name: 'pg-1', reason: 'CrashLoopBackOff', message: 'The selected Pod keeps crashing',
}

function render(props: { issues?: Issue[]; unchecked?: IssuesResponse['unchecked_sources']; visibility?: { impact?: string } }) {
  const issues = props.issues ?? []
  return renderToString(
    <ProblemsPanel
      issues={issues}
      issueCount={issues.length}
      uncheckedNotice={uncheckedSourceNotice(props.unchecked)}
      onRetryIssues={() => {}}
      visibility={props.visibility}
      hasData
      isLoading={false}
      isRefreshing={false}
      error={null}
      totalReturned={issues.length}
      onNavigateToIssues={() => {}}
      onResourceClick={() => {}}
    />,
  ).replaceAll('<!-- -->', '').replace(/&#x27;|&#39;/g, "'")
}

describe('Home Active Issues when Radar could not read Helm releases', () => {
  const protectedHelm = { source: 'helm', reason: 'radar_namespace_protected', namespaces: ['radar'] }

  it('explains an expected Helm exclusion without a failed-check warning', () => {
    const html = render({ unchecked: [protectedHelm] })
    expect(html).toContain('No visible active issues')
    expect(html).toContain('Radar skips Helm checks in its protected namespace (radar).')
    expect(html).not.toContain('text-amber-500')
    expect(html).not.toContain('Retry')
  })

  it('still warns about a separate failure alongside namespace protection', () => {
    const html = render({ unchecked: [protectedHelm, { source: 'resources', reason: 'read_failed' }] })
    expect(html).not.toContain('Radar skips Helm checks')
    expect(html).toContain("Some resources couldn't be checked")
    expect(html).toContain('text-amber-500')
  })

  it('gives no all-clear when nothing else was found', () => {
    const html = render({ unchecked: helm })
    expect(html).toContain('No issues found')
    expect(html).toContain(line)
    expect(html).not.toContain('No active issues')
    expect(html).not.toContain('status-healthy')
    expect(html).not.toContain('text-green-500')
  })

  it('keeps the line when limited visibility owns the empty state', () => {
    const html = render({ unchecked: helm, visibility: { impact: 'Pods are not readable.' } })
    expect(html).toContain('No visible active issues')
    expect(html).toContain(line)
  })

  it('says so above the rows when there are other issues', () => {
    const html = render({ issues: [issue], unchecked: helm })
    expect(html).toContain(line)
  })

  it('keeps the all-clear when the field is absent', () => {
    const html = render({})
    expect(html).toContain('No active issues')
    expect(html).toContain('status-healthy')
    expect(html).not.toContain('couldn')
  })

  it('gives no all-clear for a source this version does not know, and says so generically', () => {
    const html = render({ unchecked: [{ source: 'some-new-source', reason: 'read_failed' }] })
    expect(html).toContain('No issues found')
    expect(html).toContain(generic)
    expect(html).not.toContain('some-new-source')
    expect(html).not.toContain('No active issues')
    expect(html).not.toContain('status-healthy')
    expect(html).not.toContain('text-green-500')
  })

  it('shows one line per source above the rows, without repeats', () => {
    const html = render({
      issues: [issue],
      unchecked: [...helm, { source: 'a', reason: 'x' }, { source: 'b', reason: 'y' }, ...helm],
    })
    expect(html.split(line).length - 1).toBe(1)
    expect(html.split(generic).length - 1).toBe(1)
  })
})

describe('Home Active Issues row', () => {
  it('gives keyboard and screen-reader users the reason the tooltip shows', () => {
    const html = render({ issues: [issue] })
    expect(html).toMatch(/class="sr-only">: CrashLoopBackOff - The selected Pod keeps crashing</)
  })

  it('shows what the cluster said under a few issues, and keeps it on hover for a long list', () => {
    const many = (n: number) => Array.from({ length: n }, (_, i) => ({ ...issue, id: `i${i}`, name: `pg-${i}` }))
    const visible = (html: string) => (html.match(/line-clamp-2[^>]*>The selected Pod keeps crashing</g) ?? []).length
    expect(visible(render({ issues: many(8) }))).toBe(8)
    expect(visible(render({ issues: many(9) }))).toBe(0)
  })

  it('windows long lists above 24 issues with set-size semantics and a bottom spacer', () => {
    const many = Array.from({ length: 30 }, (_, i) => ({ ...issue, id: `i${i}`, name: `pg-${i}` }))
    const html = render({ issues: many })
    expect((html.match(/role="listitem"/g) ?? []).length).toBe(24)
    expect(html).toContain('aria-setsize="30"')
    expect(html).toContain('aria-posinset="1"')
    expect(html).toContain('height:288px')
    expect(html).toContain('overflow-anchor:none')
  })
})

describe('Home Active Issues warning events line', () => {
  const panel = (warningEvents: number) => renderToString(
    <ProblemsPanel issues={[]} issueCount={0} onRetryIssues={() => {}} hasData isLoading={false} isRefreshing={false} error={null} totalReturned={0} onNavigateToIssues={() => {}} onResourceClick={() => {}} warningEvents={warningEvents} onNavigateToWarningEvents={() => {}} />,
  ).replaceAll('<!-- -->', '')
  const text = (html: string) => {
    const host = document.createElement('div')
    host.innerHTML = html
    return host.textContent ?? ''
  }

  it('says how many warning events the cluster holds, as a button to the Timeline', () => {
    const html = panel(1234)
    expect(text(html)).toContain('1,234 recent warning eventsTimeline →')
    const button = html.split('<button').find((b) => b.includes('recent warning events'))
    expect(button).toContain('Timeline →')
  })

  it('reads one event in the singular', () => {
    expect(text(panel(1))).toContain('1 recent warning event')
    expect(text(panel(1))).not.toContain('warning events')
  })

  it('leaves the line out when there are none', () => {
    expect(text(panel(0))).not.toContain('warning event')
    expect(text(panel(0))).not.toContain('Timeline')
  })
})

describe('Home Active Issues kind labels', () => {
  it('abbreviates only the kinds operators already call by initials', () => {
    const html = render({ issues: [
      { ...issue, id: 'hpa', kind: 'HorizontalPodAutoscaler', name: 'web' },
      { ...issue, id: 'bsl', kind: 'BackupStorageLocation', name: 'default' },
    ] })
    expect(html).toContain('>HPA<')
    expect(html).not.toContain('HorizontalPodAutoscaler')
    expect(html).toContain('BackupStorageLocation')
    expect(html).not.toContain('>BSL<')
  })
})

describe('Home Active Issues while Radar is still loading', () => {
  const loading: IssuesResponse['unchecked_sources'] = [
    { source: 'kueue', reason: 'kind_sync_pending', kinds: [{ group: 'kueue.x-k8s.io', kind: 'ClusterQueue' }] },
  ]

  it('says so in one quiet line above the rows, not as a warning', () => {
    const html = render({ issues: [issue], unchecked: loading })
    expect(html).toContain('Still loading')
    expect(html).toContain('so their issues may not show yet.')
    expect(html).toContain('loading-border')
    expect(html).not.toContain('bg-amber-500/10')
    expect(html).not.toContain('Why is this shown?')
  })

  it('reads an empty list as not found yet', () => {
    const html = render({ unchecked: loading })
    expect(html).toContain('No issues found yet')
    expect(html).not.toContain('text-amber-500')
    expect(html).not.toContain('No active issues')
  })
})

it('keeps unrelated problems visible alongside one link for overdue ExternalSecrets', () => {
  const late = Array.from({ length: 30 }, (_, n) => ({
    ...issue, id: 'es-' + n, name: 'es-' + n, kind: 'ExternalSecret', group: 'external-secrets.io',
    severity: 'warning' as const, category: 'secret_refresh_overdue',
  }))
  const html = render({ issues: [issue, ...late] })
  expect(html).toContain('30 ExternalSecret refreshes overdue')
  expect(html).toContain('pod-failed')
  expect(html).not.toContain('data-issue-id="es-')
  expect(render({ issues: late })).not.toContain('No active issues')
  expect(render({ issues: [late[0]] })).toContain('data-issue-id="es-0"')
})
