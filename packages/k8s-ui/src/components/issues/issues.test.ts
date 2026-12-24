import { afterEach, describe, it, expect, vi } from 'vitest'
import { createElement } from 'react'
import { renderToString } from 'react-dom/server'
import { compareIssues, issueSortAnchor, subjectRef, memberRef, normalizeImagePullMessage, issueMessageParts, type Issue } from './types'
import { categoryLabel, groupBadgeClass, groupLabel, issueTitle } from './severity'
import { IssueRow } from './IssuesView'
import { issueFirstSeenTitle, issueResourceCreatedTitle, issueTiming } from './issue-timing'

const base: Issue = {
  id: 'id-0',
  severity: 'warning',
  source: 'problem',
  category: 'crashloop',
  category_group: 'runtime',
  grouping_scope: 'workload',
  kind: 'Deployment',
  name: 'app',
  reason: 'CrashLoopBackOff',
}
const mk = (o: Partial<Issue>): Issue => ({ ...base, ...o })

afterEach(() => {
  vi.useRealTimers()
})

describe('compareIssues', () => {
  it('orders critical before warning regardless of observed age', () => {
    const warn = mk({ id: 'w', severity: 'warning', first_seen: '2026-05-01T00:00:00Z' }) // newer
    const crit = mk({ id: 'c', severity: 'critical', first_seen: '2026-01-01T00:00:00Z' }) // older
    expect([warn, crit].sort(compareIssues).map((i) => i.id)).toEqual(['c', 'w'])
  })

  it('breaks same-severity ties by first_seen DESC (newest observed issue first)', () => {
    const older = mk({ id: 'o', first_seen: '2026-01-01T00:00:00Z' })
    const newer = mk({ id: 'n', first_seen: '2026-05-01T00:00:00Z' })
    expect([older, newer].sort(compareIssues).map((i) => i.id)).toEqual(['n', 'o'])
  })

  it('compares sort anchors as instants across timezone formats', () => {
    const newerLocal = mk({ id: 'local', first_seen: '2026-08-09T23:00:00-07:00' })
    const olderUTC = mk({ id: 'utc', onset_unknown: true, resource_created_at: '2026-08-10T01:00:00Z' })
    expect([olderUTC, newerLocal].sort(compareIssues).map((i) => i.id)).toEqual(['local', 'utc'])
  })

  it('orders direct startup blockers before generic problem rows at same severity', () => {
    const generic = mk({ id: 'generic', source: 'problem', first_seen: '2026-05-01T00:00:00Z' })
    const blocker = mk({ id: 'blocker', source: 'scheduling', first_seen: '2026-01-01T00:00:00Z' })
    const missing = mk({ id: 'missing', source: 'missing_ref', first_seen: '2026-03-01T00:00:00Z' })
    expect([generic, blocker, missing].sort(compareIssues).map((i) => i.id)).toEqual(['blocker', 'missing', 'generic'])
  })

  it('does NOT reshuffle same-severity rows when only last_seen changes (anti-churn)', () => {
    // Two same-severity rows, same first_seen — order is the deterministic name tiebreak.
    const a = mk({ id: 'id-a', name: 'a', first_seen: '2026-01-01T00:00:00Z', last_seen: '2026-05-01T00:00:00Z' })
    const b = mk({ id: 'id-b', name: 'b', first_seen: '2026-01-01T00:00:00Z', last_seen: '2026-05-30T00:00:00Z' })
    const before = [a, b].sort(compareIssues).map((i) => i.id)
    expect(before).toEqual(['id-a', 'id-b'])
    // A refetch bumps a's last_seen to "now". Sorting on last_seen would flip the
    // order; keying on first_seen + identity must NOT — this is the whole point
    // of the first_seen-based sort.
    const aRefetched = mk({ ...a, last_seen: '2026-06-01T00:00:00Z' })
    const after = [aRefetched, b].sort(compareIssues).map((i) => i.id)
    expect(after).toEqual(before)
  })

  it('uses resource creation as the stable fallback only when onset is unknown', () => {
    const unknownOlder = mk({ id: 'unknown-old', name: 'unknown-old', onset_unknown: true, resource_created_at: '2026-01-01T00:00:00Z' })
    const unknownNewer = mk({ id: 'unknown-new', name: 'unknown-new', onset_unknown: true, resource_created_at: '2026-05-01T00:00:00Z' })
    const known = mk({ id: 'known', name: 'known', first_seen: '2026-03-01T00:00:00Z', resource_created_at: '2025-01-01T00:00:00Z' })
    const noMetadata = mk({ id: 'none', name: 'none', onset_unknown: true })

    expect(issueSortAnchor(known)).toBe('2026-03-01T00:00:00Z')
    expect([unknownOlder, noMetadata, known, unknownNewer].sort(compareIssues).map((i) => i.id)).toEqual([
      'unknown-new',
      'known',
      'unknown-old',
      'none',
    ])
  })
})

describe('category/group label fallbacks', () => {
  it('covers both missing Secret and missing key failures in the credential Issue title', () => {
    expect(issueTitle({ category: 'agent_configuration', reason: 'KagentAPIKeySecretMissing' })).toBe('API key Secret or key missing')
  })

  it('gives Sveltos issue reasons specific titles instead of generic GitOps operation failed', () => {
    expect(issueTitle({ category: 'gitops_operation_failed', reason: 'SveltosFeatureFailed' })).toBe('Sveltos delivery failed')
    expect(issueTitle({ category: 'gitops_operation_failed', reason: 'SveltosSummaryFailure' })).toBe('Sveltos reconciliation failed')
    expect(issueTitle({ category: 'gitops_operation_failed', reason: 'SveltosReleaseFailed' })).toBe('Sveltos Helm release failed')
    expect(issueTitle({ category: 'gitops_operation_failed', reason: 'SveltosProfileFailedTarget' })).toBe('Sveltos profile failed on target')
    expect(issueTitle({ category: 'gitops_sync_failed', reason: 'SveltosDriftDetected' })).toBe('Sveltos drift not reconciled')
    expect(issueTitle({ category: 'operator_condition_failed', reason: 'SveltosClusterFailure' })).toBe('Sveltos cluster failure reported')
    expect(issueTitle({ category: 'operator_condition_failed', reason: 'SveltosClusterNotReady' })).toBe('Sveltos cluster not ready')
  })

  it('returns the mapped label, else humanizes (server-added category needs no frontend deploy)', () => {
    expect(categoryLabel('crashloop')).toBe('Crash loop')
    expect(categoryLabel('some_new_future_category')).toBe('Some new future category')
    expect(issueTitle({ category: 'backup_failed', reason: 'CNPGWALArchivingFailing' })).toBe('WAL archiving failing')
    expect(issueTitle({ category: 'backup_failed', reason: 'BackupFailed' })).toBe('Backup failed')
    expect(issueTitle({ category: 'pvc_resize_failed', reason: 'ModifyVolumeError' })).toBe('PVC attributes class change failed')
    expect(issueTitle({ category: 'pvc_resize_failed', reason: 'NodeResizeError' })).toBe('PVC resize failed')
  })
  it('humanizes an unmapped group', () => {
    expect(groupLabel('runtime')).toBe('Runtime')
    expect(groupLabel('some_future_group')).toBe('Some future group')
  })
  it('keeps ordinary group chips neutral and emphasizes control-plane/unknown groups', () => {
    expect(groupBadgeClass('runtime')).toContain('text-theme-text-secondary')
    expect(groupBadgeClass('runtime')).not.toContain('ring-theme-border-light')
    expect(groupBadgeClass('control_plane')).toContain('text-theme-text-primary')
    expect(groupBadgeClass('control_plane')).toContain('ring-theme-border-light')
    expect(groupBadgeClass('unknown')).toContain('ring-theme-border-light')
    expect(groupBadgeClass('some_future_group')).toContain('text-theme-text-secondary')
    expect(groupBadgeClass('some_future_group')).not.toContain('ring-theme-border-light')
  })
})

describe('IssueRow', () => {
  it('keeps relative age visible and adds deployment timing as a secondary tag', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-06-30T12:00:00Z'))

    const html = renderToString(createElement(IssueRow, {
      issue: mk({
        id: 'baseline',
        first_seen: '2026-06-28T12:00:00Z',
        issue_timing: 'started_at_resource_creation',
      }),
      open: false,
      onToggle: () => undefined,
    }))

    expect(html).toContain('2d')
    expect(html).toContain('since deploy')
  })

  it('promotes after-healthy timing in the collapsed row', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-06-30T12:00:00Z'))

    const html = renderToString(createElement(IssueRow, {
      issue: mk({
        id: 'regression',
        first_seen: '2026-06-30T10:00:00Z',
        issue_timing: 'started_after_resource_was_healthy',
        issue_timing_basis: 'condition',
      }),
      open: false,
      onToggle: () => undefined,
    }))

    expect(html).toContain('2h')
    expect(html).toContain('after healthy')
  })

  it('labels a stuck deletion by how long deletion has been pending', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-06-30T12:00:00Z'))

    const html = renderToString(createElement(IssueRow, {
      issue: mk({
        id: 'terminating',
        kind: 'VMAgent',
        group: 'operator.victoriametrics.com',
        category: 'termination_stuck',
        category_group: 'control_plane',
        reason: 'Terminating stuck',
        first_seen: '2026-06-30T11:30:00Z',
        issue_timing: 'started_at_resource_creation',
        issue_timing_basis: 'deletion',
      }),
      open: true,
      onToggle: () => undefined,
    }))

    expect(html).toContain('30m')
    expect(html).toContain('since deletion')
    expect(html).toContain('pending since deletion was requested')
    expect(html).not.toContain('since creation')
    expect(html).not.toContain('first reconciliation')
  })

  it('uses the category-group chip class in the queue row', () => {
    const html = renderToString(createElement(IssueRow, {
      issue: mk({ category_group: 'control_plane', kind: 'Node' }),
      open: false,
      onToggle: () => undefined,
    }))

    expect(html).toContain('Control plane')
    expect(html).toContain(groupBadgeClass('control_plane'))
  })

  it('does not fill collapsed rows with low-information unknown-onset labels', () => {
    const html = renderToString(createElement(IssueRow, {
      issue: mk({ onset_unknown: true }),
      open: false,
      onToggle: () => undefined,
    }))

    expect(html).not.toMatch(/onset unknown/i)
    expect(html).not.toContain('0s')
  })

  it('shows independent timing alongside an unknown onset', () => {
    const html = renderToString(createElement(IssueRow, {
      issue: mk({
        onset_unknown: true,
        issue_timing: 'started_at_resource_creation',
        issue_timing_basis: 'owner_condition',
      }),
      open: true,
      onToggle: () => undefined,
    }))

    expect(html).toContain('workload never healthy')
    expect(html).toContain('exact onset unknown; owner workload never became healthy after deployment')
    expect(html).not.toContain('since deploy')
  })

  it('qualifies a workload regression when the issue onset is unknown', () => {
    const html = renderToString(createElement(IssueRow, {
      issue: mk({
        onset_unknown: true,
        issue_timing: 'started_after_resource_was_healthy',
        issue_timing_basis: 'owner_condition',
      }),
      open: true,
      onToggle: () => undefined,
    }))

    expect(html).toContain('workload regressed')
    expect(html).toContain('onset unknown')
    expect(html).toContain('exact onset unknown; owner workload was healthy before its current health regression')
    expect(html).not.toContain('workload health regressed')
  })

  it('renders mixed groups as a lower-bound age and suppresses a group-wide timing claim', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-06-30T12:00:00Z'))

    const html = renderToString(createElement(IssueRow, {
      issue: mk({
        first_seen: '2026-06-30T10:00:00Z',
        onset_coverage: { known: 2, unknown: 1 },
        issue_timing: 'started_after_resource_was_healthy',
      }),
      open: true,
      onToggle: () => undefined,
    }))

    expect(html).toContain('≥')
    expect(html).toContain('timing unknown for 1 of 3 signals')
    expect(html).not.toContain('after healthy')
  })

  it('keeps onset-independent workload evidence visible on mixed groups', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-06-30T12:00:00Z'))

    const html = renderToString(createElement(IssueRow, {
      issue: mk({
        first_seen: '2026-06-30T10:00:00Z',
        onset_coverage: { known: 1, unknown: 1 },
        issue_timing: 'started_after_resource_was_healthy',
        issue_timing_basis: 'owner_condition',
      }),
      open: true,
      onToggle: () => undefined,
    }))

    expect(html).toContain('≥')
    expect(html).toContain('health regressed')
    expect(html).not.toContain('workload regressed')
    expect(html).not.toContain('workload regressed · onset unknown')
    expect(html).toContain('exact onset unknown for 1 of 2 signals')
    expect(html).toContain('some signals active at least 2h ago')
    expect(html).not.toContain('exact onset unknown;')
  })

  it('keeps lower-bound age, unknown count, and freshness for mixed creation groups', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-06-30T12:00:00Z'))

    const html = renderToString(createElement(IssueRow, {
      issue: mk({
        first_seen: '2026-06-30T10:00:00Z',
        last_seen: '2026-06-30T11:30:00Z',
        onset_coverage: { known: 1, unknown: 1 },
        issue_timing: 'started_at_resource_creation',
        issue_timing_basis: 'owner_condition',
      }),
      open: true,
      onToggle: () => undefined,
    }))

    expect(html).toContain('workload never healthy')
    expect(html).toContain('exact onset unknown for 1 of 2 signals')
    expect(html).toContain('some signals active at least 2h ago')
    expect(html).toContain('last seen 30m ago')
  })

  it('presents ordinary first-seen time as a conservative active lower bound', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-06-30T12:00:00Z'))

    const html = renderToString(createElement(IssueRow, {
      issue: mk({ first_seen: '2026-06-30T10:00:00Z' }),
      open: true,
      onToggle: () => undefined,
    }))

    expect(html).toContain('active at least 2h ago')
    expect(html).not.toContain('started 2h ago')
  })
})

describe('onset provenance copy', () => {
  it('describes a known first-seen value as an active lower bound', () => {
    const title = issueFirstSeenTitle(mk({ first_seen: '2026-06-30T10:00:00Z' }))

    expect(title).toContain('Active at least since')
    expect(title).not.toContain('started')
  })

  it('labels a one-member workload rollup as affected-resource context', () => {
    const title = issueResourceCreatedTitle(mk({
      kind: 'Deployment',
      count: 1,
      members: [{ kind: 'Pod', namespace: 'prod', name: 'web-abc' }],
      resource_created_at: '2026-06-30T10:00:00Z',
    }))

    expect(title).toContain('Affected resource created')
  })
})

describe('issueTiming', () => {
  it('keeps deployment wording for deployment-like creation failures', () => {
    expect(issueTiming(mk({
      kind: 'Deployment',
      group: 'apps',
      issue_timing: 'started_at_resource_creation',
      issue_timing_basis: 'condition',
    }))).toMatchObject({
      kind: 'creation',
      chip: 'since deploy',
      meta: 'present since deployment or first reconciliation',
    })

    expect(issueTiming(mk({
      kind: 'Rollout',
      group: 'argoproj.io',
      issue_timing: 'started_at_resource_creation',
      issue_timing_basis: 'condition',
    }))).toMatchObject({
      kind: 'creation',
      chip: 'since deploy',
      meta: 'present since deployment or first reconciliation',
    })
  })

  it('uses deployment wording for pod issues only when workload timing evidence is present', () => {
    expect(issueTiming(mk({
      kind: 'Pod',
      issue_timing: 'started_at_resource_creation',
      issue_timing_basis: 'pod_creation',
    }))).toMatchObject({
      kind: 'creation',
      chip: 'since deploy',
    })

    expect(issueTiming(mk({
      kind: 'Pod',
      issue_timing: 'started_at_resource_creation',
      issue_timing_basis: 'phase',
    }))).toMatchObject({
      kind: 'creation',
      chip: 'since creation',
    })
  })

  it('uses self-explanatory copy when exact onset and independent timing have different scopes', () => {
    expect(issueTiming(mk({
      kind: 'Pod',
      onset_unknown: true,
      issue_timing: 'started_at_resource_creation',
      issue_timing_basis: 'pod_creation',
    }))).toMatchObject({
      chip: 'pod failed at startup',
      meta: 'exact onset unknown; affected pod failed during workload startup',
    })

    expect(issueTiming(mk({
      kind: 'Rollout',
      group: 'argoproj.io',
      onset_unknown: true,
      issue_timing: 'started_at_resource_creation',
      issue_timing_basis: 'spec',
    }))).toMatchObject({
      chip: 'invalid at first reconcile',
      meta: 'exact onset unknown; initial spec was failing from first reconciliation',
    })
  })

  it('uses group-safe pod timing copy for multiple contributing signals', () => {
    expect(issueTiming(mk({
      kind: 'Deployment',
      onset_coverage: { known: 0, unknown: 3 },
      issue_timing: 'started_at_resource_creation',
      issue_timing_basis: 'pod_creation',
    }))).toMatchObject({
      chip: 'startup pod failures',
      meta: 'exact onset unknown; failures occurred in pods created during workload startup',
    })

    expect(issueTiming(mk({
      kind: 'Deployment',
      onset_coverage: { known: 0, unknown: 3 },
      issue_timing: 'started_after_resource_was_healthy',
      issue_timing_basis: 'pod_creation',
    }))).toMatchObject({
      chip: 'new pods failed after healthy',
      meta: 'exact onset unknown; failing pods were created after an earlier healthy period',
    })
  })

  it('uses resource creation wording for non-deployment creation failures', () => {
    expect(issueTiming(mk({
      kind: 'PersistentVolumeClaim',
      issue_timing: 'started_at_resource_creation',
      issue_timing_basis: 'phase',
    }))).toMatchObject({
      kind: 'creation',
      chip: 'since creation',
      meta: 'present since creation or first reconciliation',
    })
  })

  it('times stuck deletions from the deletion request, however soon after creation it came', () => {
    for (const timing of ['started_at_resource_creation', 'started_after_resource_was_healthy'] as const) {
      for (const kind of ['Pod', 'VMAgent']) {
        const display = issueTiming(mk({
          kind,
          category: 'termination_stuck',
          issue_timing: timing,
          issue_timing_basis: 'deletion',
        }))
        expect(display).toMatchObject({
          kind: 'deletion',
          chip: 'since deletion',
          meta: 'pending since deletion was requested',
        })
        expect(`${display?.chip} ${display?.meta} ${display?.tooltip}`).not.toMatch(/creation|healthy|deploy/i)
      }
    }
  })

  it('describes direct after-healthy timing without coupling it to first_seen', () => {
    const display = issueTiming(mk({
      first_seen: '2026-06-30T10:00:00Z',
      issue_timing: 'started_after_resource_was_healthy',
      issue_timing_basis: 'condition',
    }))

    expect(display).toMatchObject({
      kind: 'regression',
      chip: 'after healthy',
      meta: 'failing evidence followed a healthy period',
    })
    expect(`${display?.chip} ${display?.meta} ${display?.tooltip}`).not.toContain('2h')
    expect(`${display?.chip} ${display?.meta} ${display?.tooltip}`).not.toMatch(/baseline|safe|ignore/i)
  })

  it('names when the monitor reported a node fault instead of a bare after-healthy chip', () => {
    const display = issueTiming(mk({
      category: 'node_fault',
      kind: 'Node',
      reason: 'GpuXidError',
      issue_timing: 'started_after_resource_was_healthy',
      issue_timing_basis: 'condition',
    }))

    expect(display).toMatchObject({
      kind: 'regression',
      chip: 'fault reported',
      meta: 'fault reported well after the node was registered',
      tooltip: 'The health monitor has reported this condition as a fault since this time.',
    })
  })

  it('presents owner-condition timing as workload-level rather than cause-specific', () => {
    const display = issueTiming(mk({
      first_seen: '2026-06-30T10:00:00Z',
      issue_timing: 'started_after_resource_was_healthy',
      issue_timing_basis: 'owner_condition',
    }))

    expect(display).toMatchObject({
      kind: 'regression',
      chip: 'health regressed',
      meta: 'workload health regressed',
    })
    expect(display?.tooltip).toContain('does not date or attribute this specific issue')
    expect(`${display?.chip} ${display?.meta} ${display?.tooltip}`).not.toContain('2h')
  })

  it('returns null when there is no confident timing signal', () => {
    expect(issueTiming(mk({ issue_timing: undefined, issue_timing_basis: undefined }))).toBeNull()
  })
})

describe('subjectRef / memberRef', () => {
  it('subjectRef defaults empty group/namespace and threads cluster_id', () => {
    const issue = mk({ cluster_id: 'cl_1', kind: 'Deployment', name: 'web' }) // no group/namespace
    expect(subjectRef(issue)).toEqual({ cluster_id: 'cl_1', group: '', kind: 'Deployment', namespace: '', name: 'web' })
  })
  it('memberRef threads the issue cluster_id onto a member', () => {
    const issue = mk({ cluster_id: 'cl_2' })
    const member = { group: 'apps', kind: 'Pod', namespace: 'ns', name: 'p1' }
    expect(memberRef(issue, member)).toEqual({ ...member, cluster_id: 'cl_2' })
  })
})

describe('image-pull message normalization', () => {
  const notFound =
    'Back-off pulling image "reg.io/team/api:v2": ErrImagePull: rpc error: code = NotFound desc = failed to pull and unpack image "reg.io/team/api:v2": failed to resolve reference "reg.io/team/api:v2": "reg.io/team/api:v2": not found'

  it('extracts cause + single image ref from the verbose CRI string', () => {
    expect(normalizeImagePullMessage(notFound)).toBe('Image not found: reg.io/team/api:v2')
  })
  it('classifies the common failure modes', () => {
    expect(normalizeImagePullMessage('pull access denied for image "x:1", repository does not exist or may require authorization')).toBe('Not authorized to pull image: x:1')
    expect(normalizeImagePullMessage('failed to pull image "x:1": dial tcp: lookup reg.io: no such host')).toBe('Registry unreachable: x:1')
    expect(normalizeImagePullMessage('toomanyrequests: rate limit exceeded for image "x:1"')).toBe('Registry rate-limited: x:1')
  })
  it('returns null for shapes it does not recognize (caller keeps raw)', () => {
    expect(normalizeImagePullMessage('some novel kubelet error')).toBeNull()
    expect(normalizeImagePullMessage('')).toBeNull()
  })

  it.each([
    ['Namespace:/platform-baseline', 'Namespace platform-baseline'],
    ['ClusterRole:/system:aggregate-to-view', 'ClusterRole system:aggregate-to-view'],
    ['RoleBinding:apps/system:reader', 'RoleBinding apps/system:reader'],
  ])('names the conflicting resource %s and uses only the readable owner fact', (resource, label) => {
    const raw = `fleet/spoke-a: A conflict was detected while deploying resource ${resource}. The Sveltos profile currently deploying this resource is another profile.`
    const issue = mk({ reason: 'SveltosResourceConflict', message: raw })
    expect(issueMessageParts(issue)).toEqual({
      headline: `fleet/spoke-a: Another profile already manages ${label}.`,
      detail: raw,
    })
    expect(issueMessageParts({
      ...issue,
      diagnostic_context: { facts: [{ type: 'sveltos_conflict_owner', refs: [{ kind: 'ClusterProfile', name: 'baseline' }] }] },
    }).headline).toBe(`fleet/spoke-a: ClusterProfile baseline already manages ${label}.`)
  })

  it('issueMessageParts normalizes image-pull headline and keeps raw as detail', () => {
    const parts = issueMessageParts(mk({ category: 'image_pull_failed', reason: 'ImagePullBackOff', message: notFound }))
    expect(parts.headline).toBe('Image not found: reg.io/team/api:v2')
    expect(parts.detail).toBe(notFound)
  })
  it('does NOT mislabel a non-image "not found" message (gating)', () => {
    // missing_config_ref carries 'secret "x" not found' — must stay verbatim, no detail split.
    const parts = issueMessageParts(mk({ category: 'missing_config_ref', reason: 'Missing Secret', message: 'secret "project-infra" not found' }))
    expect(parts.headline).toBe('secret "project-infra" not found')
    expect(parts.detail).toBe('')
  })
})

describe('IssueRow diagnosis raw messages', () => {
  it('shows raw_message when cleaned issue copy has no parsed cause', () => {
    const issue = mk({
      category: 'gitops_operation_failed',
      category_group: 'configuration',
      severity: 'critical',
      reason: 'OperationFailed',
      message: 'app path does not exist',
      raw_message: 'rpc error: code = Unknown desc = app path does not exist',
    })

    const html = renderToString(createElement(IssueRow, { issue, open: true, onToggle: () => undefined, as: 'div' }))

    expect(html).toContain('app path does not exist')
    expect(html).toContain('rpc error: code = Unknown desc = app path does not exist')
  })

  it("doesn't present Radar's own summary as a raw error", () => {
    const base = {
      category: 'network_policy_denied',
      category_group: 'networking',
      severity: 'warning' as const,
      reason: 'NetworkPolicy denies all ingress',
      message: 'Would block all inbound traffic to the 2 pods behind Service recommendation',
      cause: 'NetworkPolicy deny-all leaves the 2 pods behind Service recommendation with no allowed inbound traffic.',
    }
    const radar = renderToString(createElement(IssueRow, {
      issue: mk({
        ...base,
        message_source: 'radar',
        diagnostic_context: { role: 'candidate', facts: [{ type: 'network_policy_isolates', confidence: 'high', refs: [{ kind: 'Service', namespace: 'shop', name: 'recommendation' }] }] },
      }),
      open: true, onToggle: () => undefined, as: 'div',
    }))
    expect(radar).not.toContain('Raw error')
    expect(radar).toContain('leaves the 2 pods behind Service recommendation')
    expect(radar).toContain('Affected resources')

    // Without the marker the message is still treated as detector output.
    const unmarked = renderToString(createElement(IssueRow, { issue: mk(base), open: true, onToggle: () => undefined, as: 'div' }))
    expect(unmarked).toContain('Raw error')
  })
})
