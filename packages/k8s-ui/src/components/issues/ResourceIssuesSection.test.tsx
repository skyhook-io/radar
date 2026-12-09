import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { ResourceIssuesSection, sameResource } from './ResourceIssuesSection'
import { IssueRow } from './IssuesView'
import type { Issue } from './types'

const issue: Issue = {
  id: 'pvc-root',
  severity: 'critical',
  source: 'missing_ref',
  category: 'pvc_pending',
  category_group: 'storage',
  grouping_scope: 'pvc',
  kind: 'PersistentVolumeClaim',
  namespace: 'demo',
  name: 'data',
  reason: 'StorageClassMissing',
  cause: 'PVC demo/data references a StorageClass that does not exist.',
  diagnostic_context: {
    role: 'candidate',
    facts: [
      {
        type: 'pvc_blast_radius',
        confidence: 'high',
        message: 'Blocks pods that mount this claim.',
      },
    ],
  },
}

describe('ResourceIssuesSection', () => {
  it('uses the Issues row treatment and defaults collapsed', () => {
    const html = renderToString(<ResourceIssuesSection issues={[issue]} />)

    expect(html).toContain('Operational issues')
    expect(html).toContain('StorageClassMissing')
    expect(html).not.toContain('What&#x27;s wrong')
    expect(html).not.toContain('Context')
    expect(html).not.toContain('Blocked pods')
  })

  it('shows the Subject deep-link by default', () => {
    const html = renderToString(<IssueRow issue={issue} open onToggle={() => {}} onResourceClick={() => {}} />)
    expect(html).toContain('Subject')
  })

  it('suppresses the Subject deep-link when the issue subject is the embedding resource', () => {
    // apiKind (plural) must still resolve to the same identity as the wire kind.
    const html = renderToString(<IssueRow issue={issue} open onToggle={() => {}} onResourceClick={() => {}} hideSubject />)
    expect(html).not.toContain('Subject')
  })
})

// Under its own subject's drawer the header already names the resource, so
// the collapsed row does not repeat it; under any other resource it must.
describe('the collapsed row under the issue subject', () => {
  const crashing: Issue = { ...issue, kind: 'Deployment', group: 'apps', namespace: 'gl-crash-config', name: 'api', reason: 'CrashLoopBackOff', affected: { pods: 2 } }
  const row = (subjectResource: { kind: string; group?: string; namespace: string; name: string }) =>
    renderToString(<ResourceIssuesSection issues={[crashing]} subjectResource={subjectResource} />)

  it('leaves out the kind and name the drawer header shows', () => {
    const html = row({ kind: 'deployments', group: 'apps', namespace: 'gl-crash-config', name: 'api' })
    expect(html).not.toContain('gl-crash-config / ')
    expect(html).not.toContain('>Deployment<')
    expect(html).toContain('Affects 2 pods')
  })

  it('names the subject under another resource', () => {
    const html = row({ kind: 'pods', namespace: 'gl-crash-config', name: 'api-7c6f9c7bb9-jnv72' })
    expect(html).toContain('gl-crash-config / <!-- -->api')
    expect(html).toContain('>Deployment<')
    expect(html).not.toContain('Affects')
  })

  it('drops the line when nothing else is on it', () => {
    const html = renderToString(<IssueRow issue={{ ...crashing, affected: undefined }} open={false} onToggle={() => {}} hideSubject />)
    expect(html).not.toContain('>·<')
    expect(html).not.toContain('gl-crash-config')
  })
})

describe('sameResource', () => {
  const subject = { kind: 'PersistentVolumeClaim', namespace: 'demo', name: 'data' }

  it('matches across singular kind vs plural API name', () => {
    expect(sameResource(subject, { kind: 'persistentvolumeclaims', namespace: 'demo', name: 'data' })).toBe(true)
  })

  it('treats a missing namespace as empty', () => {
    expect(sameResource({ kind: 'Node', name: 'n1' }, { kind: 'nodes', namespace: '', name: 'n1' })).toBe(true)
  })

  it('does not match a different name', () => {
    expect(sameResource(subject, { kind: 'persistentvolumeclaims', namespace: 'demo', name: 'other' })).toBe(false)
  })

  it('requires the same API group, a missing one being core', () => {
    const velero = { kind: 'Backup', group: 'velero.io', namespace: 'velero', name: 'nightly' }
    expect(sameResource(velero, { kind: 'backups', group: 'velero.io', namespace: 'velero', name: 'nightly' })).toBe(true)
    expect(sameResource(velero, { kind: 'backups', group: 'postgresql.cnpg.io', namespace: 'velero', name: 'nightly' })).toBe(false)
    // A core Pod's feed can hold an issue about a same-named owner in another group.
    expect(sameResource({ kind: 'Pod', group: 'example.com', namespace: 'demo', name: 'worker' }, { kind: 'pods', namespace: 'demo', name: 'worker' })).toBe(false)
    // An issue with no group under a non-core drawer keeps its name rather than risk hiding another's.
    expect(sameResource({ ...velero, group: undefined }, { kind: 'backups', group: 'velero.io', namespace: 'velero', name: 'nightly' })).toBe(false)
  })

  it('does not match a different kind', () => {
    expect(sameResource(subject, { kind: 'configmaps', namespace: 'demo', name: 'data' })).toBe(false)
  })
})

it('makes typed node corroboration discoverable without replacing the failure or adding causal labels', () => {
  const correlated: Issue = {
    ...issue, kind: 'Pod', name: 'worker', reason: 'IPExhaustion', cause: undefined,
    message: 'specific kubelet failure',
    diagnostic_context: { role: 'context', facts: [{ type: 'node_startup_corroboration', message: 'Three visible Pods across two workloads on node-a; including Pod demo/worker.', refs: [{ kind: 'Pod', namespace: 'demo', name: 'peer' }] }] },
  }
  const collapsed = renderToString(<ResourceIssuesSection issues={[correlated]} />)
  expect(collapsed).toContain('Same-node evidence')
  expect(collapsed).toContain('specific kubelet failure')
  const expanded = renderToString(<IssueRow issue={correlated} open onToggle={() => {}} resourceHref={ref => `/resources/${ref.kind}/${ref.namespace}/${ref.name}`} />)
  expect(expanded).toContain('Three visible Pods across two workloads')
  expect(expanded).toContain('/resources/Pod/demo/peer')
  expect(expanded).not.toContain('confidence')
  expect(expanded).not.toContain('Caused by')
  expect(renderToString(<IssueRow issue={{ ...correlated, diagnostic_context: undefined }} open onToggle={() => {}} />)).not.toContain('Same-node evidence')
})

it('keeps pod/template evidence in expanded neutral context with navigable witnesses', () => {
  const contextual: Issue = {
    ...issue, kind: 'Pod', name: 'worker', reason: 'OOMKilled', cause: 'Container was OOMKilled.',
    diagnostic_context: { role: 'context', facts: [{
      type: 'pod_template_divergence', message: 'Memory limit is 64Mi; template specifies 128Mi. Writer and timing are unknown.',
      refs: [{ kind: 'Pod', namespace: 'demo', name: 'worker' }, { kind: 'ReplicaSet', group: 'apps', namespace: 'demo', name: 'owner' }],
    }] },
  }
  const collapsed = renderToString(<ResourceIssuesSection issues={[contextual]} />)
  expect(collapsed).toContain('OOMKilled')
  expect(collapsed).not.toContain('Pod/template differences')
  const expanded = renderToString(<IssueRow issue={contextual} open onToggle={() => {}} resourceHref={ref => `/resources/${ref.kind}/${ref.namespace}/${ref.name}`} />)
  expect(expanded).toContain('Pod/template differences')
  expect(expanded).toContain('Writer and timing are unknown')
  expect(expanded).toContain('/resources/ReplicaSet/demo/owner')
  expect(expanded).not.toContain('confidence')
  expect(expanded).not.toContain('Caused by')
})

it('renders repeated Sveltos affected-cluster facts once and keeps distinct targets', () => {
  const target = { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' }
  const fact = { type: 'sveltos_affected_clusters', refs: [target] }
  const sveltos: Issue = {
    ...issue,
    kind: 'ClusterProfile',
    diagnostic_context: { facts: [fact, { ...fact, refs: [{ ...target }] }, { ...fact, refs: [{ ...target, name: 'spoke-a' }] }] },
  }
  const html = renderToString(<IssueRow issue={sveltos} open onToggle={() => {}} resourceHref={ref => `/resources/${ref.kind}/${ref.namespace}/${ref.name}`} />)
  expect(html.match(/href="\/resources\/SveltosCluster\/fleet\/spoke-b"/g)).toHaveLength(1)
  expect(html).toContain('href="/resources/SveltosCluster/fleet/spoke-a"')
})

it('wraps a compact Pod scheduling cause separately and retains the full message in details', () => {
  const raw = '0/2 nodes are available: 2 Too many pods. preemption: 0/2 nodes are available: 2 No preemption victims found for incoming pod.'
  const pod: Issue = { ...issue, kind: 'Pod', reason: 'Unschedulable', cause: raw, message: raw }
  const html = renderToString(<IssueRow issue={pod} compact open onToggle={() => {}} />)
  expect(html).toContain('break-words text-xs text-theme-text-secondary')
  expect(html).toContain('both nodes have reached their Pod limit')
  expect(html).toContain(raw)
  const producerMessage = '2 node(s) insufficient pods (0/2 nodes available)'
  const reported = renderToString(<IssueRow issue={{ ...pod, cause: undefined, message: producerMessage }} compact open onToggle={() => {}} />)
  expect(reported).toContain('both nodes have reached their Pod limit')
  expect(reported).toContain(producerMessage)
  const regular = renderToString(<IssueRow issue={pod} open={false} onToggle={() => {}} />)
  expect(regular).not.toContain('both nodes have reached their Pod limit')
})

it.each(['Cluster', 'Deployment'])('wraps compact scheduling causes aggregated under %s', (kind) => {
  const raw = '2 node(s) insufficient pods (0/2 nodes available)'
  const aggregated: Issue = { ...issue, kind, reason: 'Unschedulable', cause: raw, message: raw }
  const collapsed = renderToString(<IssueRow issue={aggregated} compact open={false} onToggle={() => {}} />)
  expect(collapsed).toContain('<div class="break-words text-xs text-theme-text-secondary">both nodes have reached their Pod limit</div>')
  expect(collapsed).not.toContain(raw)
  const expanded = renderToString(<IssueRow issue={aggregated} compact open onToggle={() => {}} />)
  expect(expanded).toContain(raw)
  const regular = renderToString(<IssueRow issue={aggregated} open={false} onToggle={() => {}} />)
  expect(regular).toContain('Unschedulable')
  expect(regular).not.toContain('both nodes have reached their Pod limit')
})

it('keeps severity badge on row 1 and wraps the message to 2 lines with full title in narrow containers while preserving the wide row', () => {
  const sveltosIssue: Issue = {
    ...issue,
    severity: 'warning',
    category: 'gitops_operation_failed',
    category_group: 'control_plane',
    kind: 'ClusterProfile',
    namespace: '',
    name: 'canary-config',
    reason: 'SveltosFeatureFailed',
    message: 'ClusterProfile canary-config failed to deploy Helm release podinfo on spoke-a: chart version not found.',
  }
  const collapsed = renderToString(<ResourceIssuesSection issues={[sveltosIssue]} compact />)
  const fullReason = 'SveltosFeatureFailed — ClusterProfile canary-config failed to deploy Helm release podinfo on spoke-a: chart version not found.'
  // Wide row keeps the inline single-line truncated reason hidden below @2xl/issue.
  expect(collapsed).toContain('hidden @2xl/issue:block min-w-0 flex-1 truncate')
  // Narrow row puts severity badge on row 1 (before the wrapped row-2 message) and clamps the message to 2 lines with full title.
  expect(collapsed).toContain('ml-auto shrink-0 self-center @2xl/issue:hidden phone:hidden')
  expect(collapsed).toContain(`title="${fullReason}" class="line-clamp-2 break-words text-xs text-theme-text-tertiary"`)
  expect(collapsed.indexOf('ml-auto shrink-0 self-center @2xl/issue:hidden phone:hidden')).toBeLessThan(
    collapsed.indexOf('class="line-clamp-2 break-words text-xs text-theme-text-tertiary"'),
  )
  // Expanded card drops the narrow row-2 preview since the full cause is open below.
  const expanded = renderToString(<IssueRow issue={sveltosIssue} compact open onToggle={() => {}} />)
  expect(expanded).not.toContain('line-clamp-2')
})
