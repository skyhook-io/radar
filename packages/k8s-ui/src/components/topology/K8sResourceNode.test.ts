import { describe, expect, it } from 'vitest'
import { baseSubtitle, knativeDomainsTooltipLines } from './K8sResourceNode'

describe('baseSubtitle', () => {
  it('explains earlier Job runs on grouped and loose Pods', () => {
    expect(baseSubtitle('PodGroup', { earlierJobRun: 'train-workers-0', terminating: 6 })).toBe('Earlier run • terminating')
    expect(baseSubtitle('Pod', { earlierJobRun: 'hook', terminating: 0 })).toBe('Earlier run')
    expect(baseSubtitle('Pod', { earlierJobRun: 'hook', terminating: 1 })).toBe('Earlier run • terminating')
  })

  it('counts terminating members on a collapsed Pod group', () => {
    const pods = (n: number) => Array.from({ length: 6 }, (_, i) => ({ terminating: i < n }))
    expect(baseSubtitle('PodGroup', { podCount: 6, healthy: 6, pods: pods(0) })).toBe('6 pods (6 healthy)')
    expect(baseSubtitle('PodGroup', { podCount: 6, healthy: 6, pods: pods(2) })).toBe('6 pods • 2 terminating')
    expect(baseSubtitle('PodGroup', { podCount: 6, healthy: 0, pods: pods(6) })).toBe('6 pods • all terminating')
    expect(baseSubtitle('PodGroup', { podCount: 6, healthy: 5, unhealthy: 1, pods: pods(2) })).toBe('6 pods • 1 unhealthy • 2 terminating')
  })

  it('lists the running and failed runs a run group box stands for', () => {
    expect(baseSubtitle('RunGroup', { hiddenRuns: 796, activeRuns: 3, failedRuns: 80, succeededRuns: 713 })).toBe('3 running • 80 failed')
    expect(baseSubtitle('RunGroup', { hiddenRuns: 20, succeededRuns: 20 })).toBe('')
  })

  it('names a Pod being deleted Terminating, not its Running phase', () => {
    expect(baseSubtitle('Pod', { phase: 'Running', terminating: 1 })).toBe('Terminating')
    expect(baseSubtitle('Pod', { phase: 'Running', terminating: 0 })).toBe('Running')
    expect(baseSubtitle('Pod', { phase: 'Running' })).toBe('Running')
    expect(baseSubtitle('Pod', { phase: 'Failed', terminating: 1 })).toBe('Failed • terminating')
    expect(baseSubtitle('Pod', { phase: 'Succeeded', terminating: 1 })).toBe('Succeeded • terminating')
  })
  it('describes workflow templates without dropping newer topology kinds', () => {
    expect(baseSubtitle('WorkflowTemplate', { entrypoint: 'main', templateCount: 3 })).toBe('main • 3 templates')
    expect(baseSubtitle('ClusterWorkflowTemplate', { templateCount: 2 })).toBe('2 templates')
    expect(baseSubtitle('ServiceAccount', {})).toBe('Workload identity')
    expect(baseSubtitle('ServiceMonitor', { endpointCount: 1 })).toBe('1 scrape endpoint')
  })

  it('describes a JobSet by its lifecycle and the Jobs it declares, not Jobs it has created', () => {
    const apiVersion = 'jobset.x-k8s.io/v1alpha2'
    expect(baseSubtitle('JobSet', { apiVersion, phase: 'Active', declaredJobs: 8 })).toBe('Active • 8 Jobs declared')
    expect(baseSubtitle('JobSet', { apiVersion, phase: 'Pending', declaredJobs: 1 })).toBe('Pending • 1 Job declared')
    expect(baseSubtitle('JobSet', { apiVersion, phase: 'Unknown' })).toBe('Unknown')
    expect(baseSubtitle('JobSet', { apiVersion })).toBe('')
    // Another group's JobSet has no lifecycle fields to describe.
    expect(baseSubtitle('JobSet', { apiVersion: 'jobset.example.com/v1' })).toBe('')
  })

  it('describes a Service by its first port, capping additional ports to a count', () => {
    expect(baseSubtitle('Service', { type: 'ClusterIP', ports: [] })).toBe('ClusterIP')
    expect(baseSubtitle('Service', { type: 'ClusterIP', ports: [{ port: 80 }] })).toBe('ClusterIP :80')
    expect(baseSubtitle('Service', {
      type: 'ClusterIP',
      ports: [{ port: 80 }, { port: 443 }, { port: 9153 }],
    })).toBe('ClusterIP :80 +2 more')
  })

  it('describes a domain-mapped Knative Service by its custom domain', () => {
    expect(baseSubtitle('KnativeService', { url: 'http://api.team.svc.cluster.local' })).toBe('api.team.svc.cluster.local')
    expect(baseSubtitle('KnativeService', { url: 'http://api.team.svc.cluster.local', mappedDomains: ['api.example.com'] })).toBe('api.example.com')
    expect(baseSubtitle('KnativeService', { mappedDomains: ['a.example.com', 'b.example.com'] })).toBe('a.example.com +1')
  })

  it('labels a mapped Knative Service URL by what it is', () => {
    const text = (data: Record<string, unknown>) => knativeDomainsTooltipLines(data).map((l) => l.text)
    // Private: the Service URL is the internal address, shown once.
    expect(text({ mappedDomains: ['api.example.com'], url: 'http://api.team.svc.cluster.local', internalUrl: 'http://api.team.svc.cluster.local' }))
      .toEqual(['api.example.com', 'Internal: http://api.team.svc.cluster.local'])
    // Public: its own URL isn't internal.
    expect(text({ mappedDomains: ['shop.example.com'], url: 'https://shop.team.example.org', internalUrl: 'http://shop.team.svc.cluster.local' }))
      .toEqual(['shop.example.com', 'Service URL: https://shop.team.example.org', 'Internal: http://shop.team.svc.cluster.local'])
    expect(text({ url: 'https://shop.team.example.org' })).toEqual([])
  })

  it('says Suspended for a suspended Flux object instead of its last Ready status', () => {
    expect(baseSubtitle('HelmRelease', { ready: 'True', revision: 3, suspended: true })).toBe('Suspended • rev 3')
    expect(baseSubtitle('Kustomization', { ready: 'True', resourceCount: 3, suspended: true })).toBe('Suspended • 3 resources')
    expect(baseSubtitle('GitRepository', { ready: 'True', branch: 'main', suspended: true })).toBe('Suspended • main')
    expect(baseSubtitle('HelmRelease', { ready: 'True', revision: 3 })).toBe('True • rev 3')
  })

  it('describes a Calico staged deletion as a removal, not as selecting everything', () => {
    // A staged deletion carries no selector, because the Calico API forbids one.
    // Falling through to the empty-selector default would label the broadest
    // possible protection onto a policy that is being taken away.
    expect(baseSubtitle('CalicoStagedNetworkPolicy', { stagedAction: 'Delete' })).toBe('staged deletion')
    expect(baseSubtitle('CalicoStagedGlobalNetworkPolicy', { stagedAction: 'Delete' })).toBe('staged deletion')
    expect(baseSubtitle('CalicoStagedNetworkPolicy', { stagedAction: 'Set', selector: "app == 'web'" })).toBe("app == 'web'")
    expect(baseSubtitle('CalicoNetworkPolicy', {})).toBe('all workloads')
  })
})
