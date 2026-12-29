import { describe, expect, it } from 'vitest'
import type { EdgeType, HealthStatus, Topology, TopologyEdge, TopologyNode } from '../types/core'
import { BATCH_RUN_FANOUT_LIMIT } from './topology-neighborhood'
import {
  foldBatchRuns,
  RUN_GROUP_KIND,
  runGroupActionLabel,
  runGroupDefinition,
  runGroupRunKind,
  runGroupSummary,
  runGroupTitle,
} from './topology-run-folding'

const ARGO = 'argoproj.io/v1alpha1'
type Phase = 'Running' | 'Failed' | 'Succeeded'

const PHASE_STATUS: Record<Phase, HealthStatus> = { Running: 'unknown', Failed: 'unhealthy', Succeeded: 'healthy' }

function at(minute: number): string {
  return new Date(Date.UTC(2026, 0, 1, 0, minute)).toISOString()
}

function workflow(namespace: string, name: string, phase: Phase, minute: number): TopologyNode {
  return {
    id: `workflow/${namespace}/${name}`,
    kind: 'Workflow',
    name,
    status: PHASE_STATUS[phase],
    data: { namespace, apiVersion: ARGO, phase, startedAt: at(minute) },
  }
}

function job(namespace: string, name: string, phase: Phase, minute: number): TopologyNode {
  return {
    id: `job/${namespace}/${name}`,
    kind: 'Job',
    name,
    status: PHASE_STATUS[phase],
    data: {
      namespace,
      apiVersion: 'batch/v1',
      startTime: at(minute),
      ...(phase === 'Running' ? { active: 1 } : { completionTime: at(minute + 1) }),
    },
  }
}

function definition(kind: string, namespace: string, name: string, apiVersion: string): TopologyNode {
  return {
    id: `${kind.toLowerCase()}/${namespace}/${name}`,
    kind,
    name,
    status: 'healthy',
    data: { ...(namespace ? { namespace } : {}), apiVersion, labels: { 'app.kubernetes.io/name': name } },
  }
}

function pod(namespace: string, name: string, kind: 'Pod' | 'PodGroup' = 'Pod'): TopologyNode {
  return { id: `${kind.toLowerCase()}/${namespace}/${name}`, kind, name, status: 'healthy', data: { namespace } }
}

function edge(source: TopologyNode, target: TopologyNode, type: EdgeType, skipIfKindVisible?: string): TopologyEdge {
  return { id: `${source.id}-to-${target.id}`, source: source.id, target: target.id, type, ...(skipIfKindVisible ? { skipIfKindVisible } : {}) }
}

function runName(index: number): string {
  return `run-${String(index).padStart(2, '0')}`
}

/** `count` finished Workflows of one WorkflowTemplate, oldest first. Every third one failed. */
function templateSeries(count: number, namespace = 'ci'): { template: TopologyNode; runs: TopologyNode[]; topology: Topology } {
  const template = definition('WorkflowTemplate', namespace, 'build', ARGO)
  const runs = Array.from({ length: count }, (_, index) =>
    workflow(namespace, runName(index), index % 3 === 0 ? 'Failed' : 'Succeeded', index))
  return {
    template,
    runs,
    topology: { nodes: [template, ...runs], edges: runs.map((run) => edge(template, run, 'configures')) },
  }
}

function ids(topology: Topology): string[] {
  return topology.nodes.map((node) => node.id)
}

function boxes(topology: Topology): TopologyNode[] {
  return topology.nodes.filter((node) => node.kind === RUN_GROUP_KIND)
}

function danglingEdges(topology: Topology): TopologyEdge[] {
  const present = new Set(ids(topology))
  return topology.edges.filter((candidate) => !present.has(candidate.source) || !present.has(candidate.target))
}

describe('foldBatchRuns', () => {
  it('returns the same object when a series is at the limit', () => {
    const { topology } = templateSeries(BATCH_RUN_FANOUT_LIMIT)
    expect(foldBatchRuns(topology)).toBe(topology)
  })

  it('folds 30 finished runs of a WorkflowTemplate into the latest failed, the latest succeeded and one box', () => {
    const { template, topology } = templateSeries(30)
    const folded = foldBatchRuns(topology)
    const boxId = 'rungroup/workflowtemplate/ci/build/ci'

    // The box takes the place of the first hidden run.
    expect(ids(folded)).toEqual([template.id, boxId, 'workflow/ci/run-27', 'workflow/ci/run-29'])
    expect(boxes(folded)).toEqual([{
      id: boxId,
      kind: 'RunGroup',
      name: 'build',
      status: 'neutral',
      data: {
        namespace: 'ci',
        runKind: 'Workflow',
        labels: { 'app.kubernetes.io/name': 'build' },
        hiddenRuns: 28,
        activeRuns: 0,
        failedRuns: 9,
        definition: { kind: 'WorkflowTemplate', group: 'argoproj.io', namespace: 'ci', name: 'build' },
      },
    }])
    expect(folded.edges.map(({ source, target, type }) => ({ source, target, type }))).toEqual([
      { source: template.id, target: boxId, type: 'configures' },
      { source: template.id, target: 'workflow/ci/run-27', type: 'configures' },
      { source: template.id, target: 'workflow/ci/run-29', type: 'configures' },
    ])
  })

  it('links the box of a CronJob with a manages edge', () => {
    const cron = definition('CronJob', 'ops', 'backup', 'batch/v1')
    const runs = Array.from({ length: 12 }, (_, index) => job('ops', runName(index), 'Succeeded', index))
    const folded = foldBatchRuns({ nodes: [cron, ...runs], edges: runs.map((run) => edge(cron, run, 'manages')) })

    const [box] = boxes(folded)
    expect(box.data).toMatchObject({
      runKind: 'Job',
      hiddenRuns: 11,
      definition: { kind: 'CronJob', group: 'batch', namespace: 'ops', name: 'backup' },
    })
    expect(folded.edges.find((candidate) => candidate.target === box.id)).toMatchObject({ source: cron.id, type: 'manages' })
    expect(ids(folded)).toContain('job/ops/run-11')
  })

  it('shows every active run', () => {
    const template = definition('WorkflowTemplate', 'ci', 'build', ARGO)
    const runs = Array.from({ length: 30 }, (_, index) => workflow('ci', runName(index), index < 5 ? 'Running' : 'Succeeded', index))
    const folded = foldBatchRuns({ nodes: [template, ...runs], edges: runs.map((run) => edge(template, run, 'configures')) })

    for (const run of runs.slice(0, 5)) expect(ids(folded)).toContain(run.id)
    expect(boxes(folded)[0].data).toMatchObject({ hiddenRuns: 24, activeRuns: 0 })
  })

  it('counts the active runs it hides once more than the limit are active', () => {
    const template = definition('WorkflowTemplate', 'ci', 'build', ARGO)
    const runs = Array.from({ length: 32 }, (_, index) => workflow('ci', runName(index), index < 12 ? 'Running' : 'Succeeded', index))
    const folded = foldBatchRuns({ nodes: [template, ...runs], edges: runs.map((run) => edge(template, run, 'configures')) })

    expect(boxes(folded)[0].data).toMatchObject({ hiddenRuns: 23, activeRuns: 4 })
  })

  it('keeps a run the caller asks for', () => {
    const { topology } = templateSeries(30)
    const folded = foldBatchRuns(topology, { keep: new Set(['workflow/ci/run-03']) })

    expect(ids(folded)).toContain('workflow/ci/run-03')
    expect(boxes(folded)[0].data).toMatchObject({ hiddenRuns: 27, failedRuns: 8 })
  })

  it('keeps the run that owns a kept Pod', () => {
    const { runs, topology } = templateSeries(30)
    const kept = pod('ci', 'run-03-main')
    const withPod: Topology = { nodes: [...topology.nodes, kept], edges: [...topology.edges, edge(runs[3], kept, 'manages')] }
    const folded = foldBatchRuns(withPod, { keep: new Set([kept.id]) })

    expect(ids(folded)).toEqual(expect.arrayContaining(['workflow/ci/run-03', kept.id]))
    expect(folded.edges.map((candidate) => candidate.id)).toContain(`${runs[3].id}-to-${kept.id}`)
  })

  it('hides the Pods of hidden runs and keeps the Pods of shown runs', () => {
    const { runs, topology } = templateSeries(30)
    const pods = runs.map((run) => pod('ci', `${run.name}-main`))
    const folded = foldBatchRuns({
      nodes: [...topology.nodes, ...pods],
      edges: [...topology.edges, ...runs.map((run, index) => edge(run, pods[index], 'manages'))],
    })

    expect(folded.nodes.filter((node) => node.kind === 'Pod').map((node) => node.name)).toEqual(['run-27-main', 'run-29-main'])
    expect(danglingEdges(folded)).toEqual([])
  })

  it('keeps a PodGroup that a shown run also owns', () => {
    const { runs, topology } = templateSeries(30)
    const shared = pod('ci', 'shared', 'PodGroup')
    const folded = foldBatchRuns({
      nodes: [...topology.nodes, shared],
      edges: [...topology.edges, edge(runs[0], shared, 'manages'), edge(runs[29], shared, 'manages')],
    })

    expect(ids(folded)).toContain(shared.id)
    expect(folded.edges.filter((candidate) => candidate.target === shared.id).map((candidate) => candidate.source)).toEqual([runs[29].id])
  })

  it('does not count a shortcut edge as an owner', () => {
    const cron = definition('CronJob', 'ops', 'backup', 'batch/v1')
    const runs = Array.from({ length: 12 }, (_, index) => job('ops', runName(index), 'Succeeded', index))
    const pods = runs.map((run) => pod('ops', `${run.name}-pod`))
    const orphan = pod('ops', 'orphan')
    const folded = foldBatchRuns({
      nodes: [cron, ...runs, ...pods, orphan],
      edges: [
        ...runs.map((run) => edge(cron, run, 'manages')),
        ...runs.map((run, index) => edge(run, pods[index], 'manages')),
        ...pods.map((target) => edge(cron, target, 'manages', 'Job')),
        edge(cron, orphan, 'manages', 'Job'),
      ],
    })

    // The CronJob stays, but its shortcut does not hold the Pods of hidden Jobs.
    expect(folded.nodes.filter((node) => node.kind === 'Pod').map((node) => node.name)).toEqual(['run-11-pod', 'orphan'])
    expect(danglingEdges(folded)).toEqual([])
  })

  it('keeps a Workflow that a small CronWorkflow series shows while its template series folds', () => {
    const { template, runs, topology } = templateSeries(30)
    const cron = definition('CronWorkflow', 'ci', 'nightly', ARGO)
    const scheduled = [runs[1], runs[2], runs[4]]
    const folded = foldBatchRuns({
      nodes: [...topology.nodes, cron],
      edges: [...topology.edges, edge(template, cron, 'configures'), ...scheduled.map((run) => edge(cron, run, 'manages'))],
    })

    expect(ids(folded)).toEqual(expect.arrayContaining([cron.id, ...scheduled.map((run) => run.id)]))
    expect(boxes(folded).map((box) => box.id)).toEqual(['rungroup/workflowtemplate/ci/build/ci'])
    expect(boxes(folded)[0].data).toMatchObject({ hiddenRuns: 25 })
  })

  it('leaves the runs of a kind the caller will not draw, so their Pods stay', () => {
    const cron = definition('CronJob', 'ops', 'backup', 'batch/v1')
    const runs = Array.from({ length: 12 }, (_, index) => job('ops', runName(index), 'Succeeded', index))
    const pods = runs.map((run) => pod('ops', `${run.name}-pod`))
    const topology: Topology = {
      nodes: [cron, ...runs, ...pods],
      edges: [...runs.map((run) => edge(cron, run, 'manages')), ...runs.map((run, index) => edge(run, pods[index], 'manages'))],
    }

    expect(foldBatchRuns(topology, { shownKinds: new Set(['CronJob', 'Pod']) })).toBe(topology)
    expect(boxes(foldBatchRuns(topology, { shownKinds: new Set(['CronJob', 'Job', 'Pod']) }))).toHaveLength(1)
  })

  it('never hides or counts CronWorkflows', () => {
    const template = definition('WorkflowTemplate', 'ci', 'build', ARGO)
    const crons = Array.from({ length: 12 }, (_, index) => definition('CronWorkflow', 'ci', `nightly-${index}`, ARGO))
    const topology: Topology = { nodes: [template, ...crons], edges: crons.map((cron) => edge(template, cron, 'configures')) }

    expect(foldBatchRuns(topology)).toBe(topology)
  })

  it('adds one box per namespace for a ClusterWorkflowTemplate', () => {
    const template = definition('ClusterWorkflowTemplate', '', 'shared', ARGO)
    const runsIn = (namespace: string, count: number) =>
      Array.from({ length: count }, (_, index) => workflow(namespace, runName(index), 'Succeeded', index))
    const runs = [...runsIn('team-a', 10), ...runsIn('team-b', 12), ...runsIn('team-c', 3)]
    const folded = foldBatchRuns({ nodes: [template, ...runs], edges: runs.map((run) => edge(template, run, 'configures')) })

    expect(boxes(folded).map((box) => [box.id, box.data.hiddenRuns])).toEqual([
      ['rungroup/clusterworkflowtemplate//shared/team-a', 9],
      ['rungroup/clusterworkflowtemplate//shared/team-b', 11],
    ])
    expect(runGroupDefinition(boxes(folded)[0].data)).toEqual({ kind: 'ClusterWorkflowTemplate', group: 'argoproj.io', namespace: '', name: 'shared' })
    expect(folded.nodes.filter((node) => node.data.namespace === 'team-c')).toHaveLength(3)
  })

  it('folds once: a second pass returns its input', () => {
    const { topology } = templateSeries(30)
    const folded = foldBatchRuns(topology)
    expect(foldBatchRuns(folded)).toBe(folded)

    const kept = foldBatchRuns(topology, { keep: new Set(['workflow/ci/run-03']) })
    expect(foldBatchRuns(kept)).toBe(kept)
  })

  it('does not mutate its input', () => {
    const { runs, topology } = templateSeries(30)
    const pods = runs.map((run) => pod('ci', `${run.name}-main`))
    const input: Topology = {
      nodes: [...topology.nodes, ...pods],
      edges: [...topology.edges, ...runs.map((run, index) => edge(run, pods[index], 'manages'))],
      warnings: ['could not list secrets'],
    }
    const before = structuredClone(input)
    const folded = foldBatchRuns(input, { keep: new Set([pods[3].id]) })

    expect(input).toEqual(before)
    expect(folded).not.toBe(input)
    expect(folded.warnings).toEqual(['could not list secrets'])
  })
})

describe('run group box text', () => {
  it('counts the hidden runs in the title', () => {
    expect(runGroupTitle({ hiddenRuns: 796 })).toBe('796 more runs')
    expect(runGroupTitle({ hiddenRuns: 1 })).toBe('1 more run')
    expect(runGroupTitle({ hiddenRuns: 1112 })).toBe('1,112 more runs')
  })

  it('lists only the running and failed counts that are not zero', () => {
    expect(runGroupSummary({ activeRuns: 3, failedRuns: 80 })).toBe('3 running • 80 failed')
    expect(runGroupSummary({ activeRuns: 0, failedRuns: 80 })).toBe('80 failed')
    expect(runGroupSummary({ activeRuns: 3, failedRuns: 0 })).toBe('3 running')
    expect(runGroupSummary({ activeRuns: 0, failedRuns: 0 })).toBe('')
    expect(runGroupSummary({ failedRuns: 1200 })).toBe('1,200 failed')
  })

  it('names the definition in the action label', () => {
    expect(runGroupActionLabel('nightly-build')).toBe('Open run history of nightly-build')
  })

  it('reads the definition and the run kind only from well-formed data', () => {
    expect(runGroupRunKind({ runKind: 'Job' })).toBe('Job')
    expect(runGroupRunKind({ runKind: 'Pod' })).toBeUndefined()
    expect(runGroupDefinition({ definition: { kind: 'CronJob', group: 'batch', namespace: 'ops', name: 'backup' } }))
      .toEqual({ kind: 'CronJob', group: 'batch', namespace: 'ops', name: 'backup' })
    expect(runGroupDefinition({ definition: { kind: 'CronJob' } })).toBeUndefined()
    expect(runGroupDefinition({})).toBeUndefined()
  })
})
