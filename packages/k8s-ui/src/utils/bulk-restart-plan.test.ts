import { describe, expect, it } from 'vitest'
import { planJobRerun, planPodRestart } from './bulk-restart-plan'

const owner = (kind: string, name: string, apiVersion = 'apps/v1') => [{ apiVersion, kind, name, uid: `${name}-uid`, controller: true }]
const pod = (name: string, ownerReferences?: ReturnType<typeof owner>, extra: Record<string, unknown> = {}) => ({
  metadata: { name, namespace: 'shop', uid: name, labels: { 'pod-template-hash': 'abc12' }, ownerReferences, ...extra },
  status: { phase: 'Running', conditions: [{ type: 'Ready', status: 'True' }] },
})
const unready = (name: string, ownerReferences: ReturnType<typeof owner>) => ({
  ...pod(name, ownerReferences), status: { phase: 'Pending', conditions: [{ type: 'Ready', status: 'False' }] },
})
const reasons = (plan: { skipped: Array<{ resource: { metadata?: { name?: string } }; reason: string }> }) =>
  Object.fromEntries(plan.skipped.map(({ resource, reason }) => [resource.metadata?.name, reason]))

describe('planPodRestart', () => {
  it('restarts only Pods a built-in controller replaces', () => {
    const pods = [
      pod('web-1', owner('ReplicaSet', 'web-abc12')),
      pod('db-0', owner('StatefulSet', 'db')),
      pod('agent-x', owner('DaemonSet', 'agent')),
      pod('old-1', owner('ReplicationController', 'old', 'v1')),
      pod('bare'),
      pod('migrate-1', owner('Job', 'migrate', 'batch/v1')),
      pod('etcd', owner('Node', 'node-1', 'v1')),
      pod('pg-1', owner('Cluster', 'pg', 'postgresql.cnpg.io/v1')),
      pod('fake-1', owner('ReplicaSet', 'fake', 'example.com/v1')),
      pod('gone', owner('StatefulSet', 'db'), { deletionTimestamp: '2030-01-01T00:00:00Z' }),
      { ...pod('evicted', owner('ReplicaSet', 'web-abc12')), status: { phase: 'Failed' } },
    ]
    const plan = planPodRestart(pods, pods)
    expect(plan.eligible.map(p => p.metadata.name)).toEqual(['web-1', 'db-0', 'agent-x', 'old-1'])
    expect(reasons(plan)).toEqual({
      bare: 'No controller, so nothing would bring it back. Use Delete to remove it.',
      'migrate-1': 'Belongs to Job migrate. Re-run the Job instead.',
      etcd: 'Run by the node itself. Deleting it here does not restart it.',
      'pg-1': "Run by Cluster pg. Radar can't tell if it would be replaced.",
      'fake-1': "Run by ReplicaSet fake. Radar can't tell if it would be replaced.",
      gone: 'Already being deleted.',
      evicted: 'Already finished.',
    })
  })

  it('counts only ready Pods as keeping a workload up', () => {
    const only = pod('web-1', owner('ReplicaSet', 'web-abc12'))
    const starting = unready('web-2', owner('ReplicaSet', 'web-abc12'))
    expect(planPodRestart([only], [only, starting]).fullyRestarted).toEqual(['shop/web'])
    expect(planPodRestart([starting], [only, starting]).fullyRestarted).toEqual([])
    expect(planPodRestart([starting], [starting]).fullyRestarted).toEqual([])
  })

  it('names workloads that lose every ready Pod at once', () => {
    const web = [pod('web-1', owner('ReplicaSet', 'web-abc12')), pod('web-2', owner('ReplicaSet', 'web-abc12'))]
    const db = pod('db-0', owner('StatefulSet', 'db'))
    const evicted = { ...pod('web-0', owner('ReplicaSet', 'web-abc12')), status: { phase: 'Failed' } }
    const loaded = [...web, db, evicted]
    expect(planPodRestart([web[0], db], loaded).fullyRestarted).toEqual(['shop/db'])
    expect(planPodRestart([...web, db], loaded).fullyRestarted).toEqual(['shop/db', 'shop/web'])
  })
})

it('counts a Deployment across its ReplicaSets during a rollout', () => {
  const inSet = (name: string, hash: string) => pod(name, owner('ReplicaSet', `web-${hash}`), { labels: { 'pod-template-hash': hash } })
  const before = [inSet('web-1', 'abc12'), inSet('web-2', 'abc12')]
  const after = inSet('web-3', 'def34')
  const sameNameSet = pod('web-0', owner('StatefulSet', 'web'))
  const loaded = [...before, after, sameNameSet]
  expect(planPodRestart(before, loaded).fullyRestarted).toEqual([])
  expect(planPodRestart([...before, after], loaded).fullyRestarted).toEqual(['shop/web'])
})

describe('planJobRerun', () => {
  const job = (name: string, over: { spec?: object; type?: string; owner?: ReturnType<typeof owner>; deletionTimestamp?: string; labels?: Record<string, string> } = {}) => ({
    metadata: { name, namespace: 'shop', labels: over.labels, ownerReferences: over.owner, deletionTimestamp: over.deletionTimestamp },
    spec: over.spec ?? {},
    status: { conditions: over.type === 'none' ? [] : [{ type: over.type ?? 'Complete', status: 'True' }] },
  })

  it('re-runs finished Jobs, including those from a CronJob, and says why others are left', () => {
    const plan = planJobRerun([
      job('done'),
      job('failed', { type: 'Failed', spec: { suspend: true } }),
      job('nightly-1', { owner: owner('CronJob', 'nightly', 'batch/v1') }),
      job('running', { type: 'none' }),
      job('paused', { type: 'none', spec: { suspend: true } }),
      job('explicit', { spec: { managedBy: 'kubernetes.io/job-controller' } }),
      job('remote', { spec: { managedBy: 'kueue.x-k8s.io/multikueue' } }),
      job('waiting', { type: 'none', spec: { suspend: true }, labels: { 'kueue.x-k8s.io/queue-name': 'gpu' } }),
      job('queued', { labels: { 'kueue.x-k8s.io/queue-name': 'gpu' } }),
      job('pinned', { spec: { manualSelector: true } }),
      job('train-0', { owner: owner('JobSet', 'train', 'jobset.x-k8s.io/v1alpha2') }),
      job('gone', { deletionTimestamp: '2030-01-01T00:00:00Z' }),
    ])
    expect(plan.eligible.map(j => j.metadata.name)).toEqual(['done', 'failed', 'nightly-1', 'explicit'])
    expect(plan.fromCronJob).toBe(1)
    expect(reasons(plan)).toEqual({
      running: 'Not finished yet.',
      paused: 'Suspended. Resume it instead.',
      remote: 'Run by kueue.x-k8s.io/multikueue. Run it again from there.',
      waiting: 'Not finished yet.',
      queued: 'Queued by Kueue, which changed its settings. Submit it again instead.',
      pinned: 'Sets its own pod selector, so a copy would clash with it.',
      'train-0': 'Run by JobSet train. Run it again from there.',
      gone: 'Already being deleted.',
    })
  })
})
