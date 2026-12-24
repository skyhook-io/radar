import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { WorkloadRenderer } from './WorkloadRenderer'
import { OperationalIssuesShownContext } from '../../ui/drawer-components'
import type { ResourceActionClientAdapter } from '../../../types/resource-actions'

const deployment = {
  metadata: { name: 'api', namespace: 'prod' },
  spec: { replicas: 3 },
  status: { readyReplicas: 3, availableReplicas: 3, updatedReplicas: 3 },
}

const reviewedActions: ResourceActionClientAdapter = {
  support: 'supported',
  supportsAction: () => true,
  getOutcomeError: () => null,
  preview: () => Promise.reject(new Error('not called')),
  execute: () => Promise.reject(new Error('not called')),
}

describe('WorkloadRenderer', () => {
  it('offers reviewed Scale only when the host passes onScale', () => {
    const scaleButton = /<button[^>]*>(?:(?!<\/button>).)*Scale<\/button>/s
    const data = { ...deployment, apiVersion: 'apps/v1' }
    const withheld = renderToString(<WorkloadRenderer kind="deployments" data={data} resourceActionAdapter={reviewedActions} />)
    const offered = renderToString(<WorkloadRenderer kind="deployments" data={data} resourceActionAdapter={reviewedActions} onScale={async () => {}} />)

    expect(withheld).not.toMatch(scaleButton)
    expect(offered).toMatch(scaleButton)
  })

  it('shows a calm rollout notice even when every desired replica remains ready', () => {
    const html = renderToString(
      <WorkloadRenderer
        kind="deployments"
        data={{
          ...deployment,
          metadata: { ...deployment.metadata, generation: 2 },
          status: { observedGeneration: 2, replicas: 4, readyReplicas: 4, availableReplicas: 4, updatedReplicas: 2 },
        }}
      />,
    )

    expect(html).toContain('Rolling out')
    expect(html).toContain('2/3 updated · 4 available')
    expect(html).not.toContain('Issues Detected')
  })

  it('uses new-revision Pod failure evidence in the rollout notice', () => {
    const html = renderToString(
      <WorkloadRenderer
        kind="deployments"
        data={{
          ...deployment,
          metadata: { ...deployment.metadata, generation: 2 },
          status: {
            observedGeneration: 2,
            replicas: 4,
            readyReplicas: 2,
            availableReplicas: 2,
            unavailableReplicas: 1,
            updatedReplicas: 1,
            conditions: [{ type: 'Progressing', status: 'False', message: 'Progress deadline exceeded' }],
          },
        }}
        workloadPods={[{
          name: 'api-new-revision',
          containers: ['api'],
          ready: false,
          healthLevel: 'unhealthy',
          reason: 'ImagePullBackOff',
          updatedRevision: true,
        }]}
      />,
    )

    expect(html).toContain('New revision cannot start')
    expect(html).toContain('ImagePullBackOff · Pod api-new-revision')
    expect(html).toContain('Issues Detected')
    expect(html).toContain('Progressing: Progress deadline exceeded')
    expect(html).not.toContain('Rolling out')
  })

  it('explains that OnDelete needs a manual Pod restart', () => {
    const html = renderToString(
      <WorkloadRenderer
        kind="statefulsets"
        data={{
          metadata: { name: 'db', namespace: 'prod', generation: 3 },
          spec: { replicas: 3, updateStrategy: { type: 'OnDelete' } },
          status: { observedGeneration: 3, replicas: 3, readyReplicas: 3, updatedReplicas: 0 },
        }}
      />,
    )

    expect(html).toContain('Waiting for Pod restart')
    expect(html).toContain('OnDelete strategy · 0/3 updated')
  })

  it('treats completed StatefulSet Recreate condition as healthy rather than failing', () => {
    const html = renderToString(
      <WorkloadRenderer
        kind="statefulsets"
        data={{
          metadata: { name: 'db', namespace: 'prod', generation: 3 },
          spec: { replicas: 3, updateStrategy: { type: 'Recreate' } },
          status: {
            observedGeneration: 3,
            replicas: 3,
            readyReplicas: 3,
            updatedReplicas: 3,
            currentRevision: 'db-new',
            updateRevision: 'db-new',
            conditions: [
              { type: 'Progressing', status: 'False', reason: 'RecreateCompleted', message: 'All pods recreated successfully' },
            ],
          },
        }}
      />,
    )

    expect(html).not.toContain('Issues Detected')
    expect(html).not.toContain('1 failing')
    expect(html).toContain('RecreateCompleted')
  })

  it('keeps the Replacing replicas notice visible while StatefulSet Recreate drains old Pods', () => {
    const html = renderToString(
      <WorkloadRenderer
        kind="statefulsets"
        data={{
          metadata: { name: 'db', namespace: 'prod', generation: 3 },
          spec: { replicas: 3, updateStrategy: { type: 'Recreate' } },
          status: {
            observedGeneration: 3,
            replicas: 2,
            readyReplicas: 2,
            updatedReplicas: 0,
            currentRevision: 'db-old',
            updateRevision: 'db-new',
          },
        }}
      />,
    )

    expect(html).toContain('Replacing replicas')
    expect(html).toContain('Waiting for old replicas to stop · 2/3 ready')
    expect(html).not.toContain('Issues Detected')
  })

  it('keeps replica shortfall problems visible for RollingUpdate StatefulSets waiting at zero updated replicas', () => {
    const html = renderToString(
      <WorkloadRenderer
        kind="statefulsets"
        data={{
          metadata: { name: 'db', namespace: 'prod', generation: 3 },
          spec: { replicas: 3, podManagementPolicy: 'OrderedReady', updateStrategy: { type: 'RollingUpdate' } },
          status: {
            observedGeneration: 3,
            replicas: 3,
            readyReplicas: 2,
            updatedReplicas: 0,
            currentRevision: 'db-old',
            updateRevision: 'db-new',
          },
        }}
      />,
    )

    expect(html).toContain('Issues Detected')
    expect(html).toContain('1 of 3 replicas are not ready')
  })

  it('shows a StatefulSet\'s PVC policy, Retain unless set', () => {
    const strategy = (spec: any) => renderToString(
      <WorkloadRenderer kind="statefulsets" data={{ metadata: { name: 'db', namespace: 'prod' }, spec: { replicas: 1, ...spec }, status: { replicas: 1, readyReplicas: 1 } }} />,
    ).replace(/<[^>]*>/g, ' ').replace(/\s+/g, ' ')
    const volumeClaimTemplates = [{ metadata: { name: 'data' } }]

    const scaled = strategy({ volumeClaimTemplates, persistentVolumeClaimRetentionPolicy: { whenScaled: 'Delete', whenDeleted: 'Retain' } })
    expect(scaled).toContain('PVC Policy on Scale-down Delete template claims of removed pods')
    expect(scaled).toContain('PVC Policy on Delete Retain')
    expect(strategy({ volumeClaimTemplates, persistentVolumeClaimRetentionPolicy: { whenDeleted: 'Delete' } })).toContain('PVC Policy on Delete Delete template claims')
    expect(strategy({ volumeClaimTemplates })).toContain('PVC Policy on Scale-down Retain')
    expect(strategy({})).not.toContain('PVC Policy')
  })

  it('names the pods a StatefulSet update partition leaves on the old template', () => {
    const strategy = (spec: any) => renderToString(
      <WorkloadRenderer kind="statefulsets" data={{ metadata: { name: 'db', namespace: 'prod' }, spec: { replicas: 5, ...spec }, status: {} }} />,
    ).replace(/<[^>]*>/g, ' ').replace(/\s+/g, ' ')
    const partitioned = (partition: number, type = 'RollingUpdate') => ({ updateStrategy: { type, rollingUpdate: { partition } } })

    expect(strategy(partitioned(3))).toContain('Update Partition 3: only pods numbered 3 and up are updated')
    // The partition counts replicas from the first ordinal, not from zero.
    expect(strategy({ ...partitioned(3), ordinals: { start: 5 } })).toMatch(/only pods numbered 8 and up are updated, counting from ordinals\.start 5.*First Pod Number 5/)
    expect(strategy(partitioned(5))).toContain('5: no pods are updated')
    expect(strategy(partitioned(0))).not.toContain('Update Partition')
    expect(strategy(partitioned(3, 'OnDelete'))).not.toContain('Update Partition')
  })

  it('keeps outage problems visible when an OnDelete workload has no update pending', () => {
    const html = renderToString(
      <WorkloadRenderer
        kind="statefulsets"
        data={{
          metadata: { name: 'db', namespace: 'prod', generation: 3 },
          spec: { replicas: 3, updateStrategy: { type: 'OnDelete' } },
          status: { observedGeneration: 3, replicas: 3, readyReplicas: 0, updatedReplicas: 3 },
        }}
      />,
    )

    expect(html).toContain('3 of 3 replicas are not ready')
  })

  it('enables manual scaling when no replica controller targets the workload', () => {
    const html = renderToString(
      <WorkloadRenderer kind="deployments" data={deployment} onScale={async () => {}} />,
    )

    expect(html).toContain('Scale')
    expect(html).not.toContain('disabled=""')
    expect(html).not.toContain('Manual scaling is disabled')
  })

  it('disables manual scaling with the reason Radar may not scale it', () => {
    const html = renderToString(
      <WorkloadRenderer kind="deployments" data={deployment} onScale={async () => {}} scaleDeniedReason="Not enabled for Radar on this cluster" />,
    )

    expect(html).toContain('disabled=""')
    expect(html).toContain('aria-label="Can&#x27;t scale: Not enabled for Radar on this cluster"')
  })

  it('disables manual scaling when an HPA or KEDA ScaledObject owns replicas', () => {
    const html = renderToString(
      <WorkloadRenderer
        kind="deployments"
        data={deployment}
        onScale={async () => {}}
        scaleBlockedBy={[
          { kind: 'HorizontalPodAutoscaler', namespace: 'prod', name: 'api' },
          { kind: 'ScaledObject', namespace: 'prod', name: 'api-queue' },
        ]}
      />,
    )

    expect(html).toContain('disabled=""')
    expect(html).toContain('Manual scaling is disabled')
    expect(html).not.toContain('title="Manual scaling is disabled')
    expect(html).toContain('Controlled by')
    expect(html).toContain('HorizontalPodAutoscaler prod/api')
    expect(html).toContain('ScaledObject prod/api-queue')
    expect(html).toContain('flex-wrap')
    expect(html).toContain('hpa<!-- -->/')
  })

  it('renders compact HPA diagnosis inline with the state badge first', () => {
    const html = renderToString(
      <WorkloadRenderer
        kind="deployments"
        data={deployment}
        onScale={async () => {}}
        scaleBlockedBy={[{ kind: 'HorizontalPodAutoscaler', namespace: 'prod', name: 'api' }]}
        scalerDiagnostics={[
          {
            ref: { kind: 'HorizontalPodAutoscaler', namespace: 'prod', name: 'api' },
            diagnosis: {
              state: 'limited_max',
              summary: 'HPA wants more replicas but is capped at maxReplicas=5',
              target: { kind: 'Deployment', name: 'api' },
              bounds: { min: 2, max: 5, current: 5, desired: 5 },
            },
          },
        ]}
      />,
    )

    expect(html.indexOf('Maxed')).toBeLessThan(html.indexOf('Wants more; capped at maxReplicas=5'))
    expect(html).toContain('Wants more; capped at maxReplicas=5')
    expect(html).not.toContain('HPA wants more replicas but is capped at maxReplicas=5')
    expect(html).toContain('px-2 py-1.5')
  })

  it('does not say an HPA wants more when its latest recommendation may be below the maximum', () => {
    const summary = 'HPA is capped at maxReplicas=5, following the highest recommendation in its scale-down stabilization window'
    const html = renderToString(
      <WorkloadRenderer
        kind="deployments"
        data={deployment}
        onScale={async () => {}}
        scaleBlockedBy={[{ kind: 'HorizontalPodAutoscaler', namespace: 'prod', name: 'api' }]}
        scalerDiagnostics={[
          {
            ref: { kind: 'HorizontalPodAutoscaler', namespace: 'prod', name: 'api' },
            diagnosis: {
              state: 'limited_max',
              summary,
              target: { kind: 'Deployment', name: 'api' },
              bounds: { min: 2, max: 5, current: 5, desired: 5 },
              reasons: [{ id: 'limited_max', message: 'HPA is capped at maxReplicas=5' }, { id: 'scale_down_stabilized', message: 'waiting' }],
            },
          },
        ]}
      />,
    )

    expect(html).toContain(summary)
    expect(html).not.toContain('Wants more')
  })

  it('uses compact missing-metrics copy in workload autoscaler context', () => {
    const html = renderToString(
      <WorkloadRenderer
        kind="deployments"
        data={deployment}
        onScale={async () => {}}
        scaleBlockedBy={[{ kind: 'HorizontalPodAutoscaler', namespace: 'prod', name: 'api' }]}
        scalerDiagnostics={[
          {
            ref: { kind: 'HorizontalPodAutoscaler', namespace: 'prod', name: 'api' },
            diagnosis: {
              state: 'metrics_unavailable',
              summary: 'Add memory requests to the target pods so HPA can compute replicas',
              target: { kind: 'Deployment', name: 'api' },
              bounds: { min: 2, max: 10, current: 3, desired: 3 },
              metrics: [{ type: 'Resource', name: 'memory', status: 'missing' }],
            },
          },
        ]}
      />,
    )

    expect(html).toContain('Metrics unavailable')
    expect(html).toContain('Add memory requests; HPA cannot compute replicas')
    expect(html).not.toContain('Add memory requests to the target pods')
  })

  it('uses compact pinned copy in workload autoscaler context', () => {
    const html = renderToString(
      <WorkloadRenderer
        kind="deployments"
        data={deployment}
        onScale={async () => {}}
        scaleBlockedBy={[{ kind: 'HorizontalPodAutoscaler', namespace: 'prod', name: 'api' }]}
        scalerDiagnostics={[
          {
            ref: { kind: 'HorizontalPodAutoscaler', namespace: 'prod', name: 'api' },
            diagnosis: {
              state: 'pinned',
              summary: 'HPA is configured for a fixed replica count of 3',
              target: { kind: 'Deployment', name: 'api' },
              bounds: { min: 3, max: 3, current: 3, desired: 3 },
            },
          },
        ]}
      />,
    )

    expect(html).toContain('Pinned')
    expect(html).toContain('Fixed at 3 replicas')
    expect(html).not.toContain('fixed replica count')
  })

  it('suppresses stalled rollout alert when Operational Issues already owns problem presentation, while keeping active progress visible', () => {
    const stalledHtml = renderToString(
      <OperationalIssuesShownContext.Provider value={true}>
        <WorkloadRenderer
          kind="deployments"
          data={{
            ...deployment,
            metadata: { ...deployment.metadata, generation: 2 },
            status: {
              observedGeneration: 2,
              replicas: 4,
              readyReplicas: 2,
              availableReplicas: 2,
              unavailableReplicas: 1,
              updatedReplicas: 1,
              conditions: [{ type: 'Progressing', status: 'False', message: 'Progress deadline exceeded' }],
            },
          }}
          workloadPods={[{
            name: 'api-new-revision',
            containers: ['api'],
            ready: false,
            healthLevel: 'unhealthy',
            reason: 'ImagePullBackOff',
            updatedRevision: true,
          }]}
        />
      </OperationalIssuesShownContext.Provider>,
    )
    expect(stalledHtml).not.toContain('New revision cannot start')
    expect(stalledHtml).not.toContain('Issues Detected')

    const progressingHtml = renderToString(
      <OperationalIssuesShownContext.Provider value={true}>
        <WorkloadRenderer
          kind="deployments"
          data={{
            ...deployment,
            metadata: { ...deployment.metadata, generation: 2 },
            status: { observedGeneration: 2, replicas: 4, readyReplicas: 4, availableReplicas: 4, updatedReplicas: 2 },
          }}
        />
      </OperationalIssuesShownContext.Provider>,
    )
    expect(progressingHtml).toContain('Rolling out')
  })
})
