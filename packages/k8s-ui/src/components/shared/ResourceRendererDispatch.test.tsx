import { HEALTH_BADGE_COLORS } from '../../utils/badge-colors'
import { getGenericResourceStatus } from '../resources/generic-status'
import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { ResourceRendererDispatch, diagnoseHealthHint, getResourceStatus, type RendererOverrides } from './ResourceRendererDispatch'
import { getCellFilterValue } from '../resources/resource-utils'
import type { ResourceRef } from '../../types'
import * as kargoFixtures from '../resources/kargo-test-fixtures'

function renderWithScalers(scalers: ResourceRef[]): string {
  const overrides: RendererOverrides = {
    WorkloadRenderer: ({ scaleBlockedBy }) => (
      <span>{scaleBlockedBy?.map((ref) => ref.kind).join(',') || 'none'}</span>
    ),
  }

  return renderToString(
    <ResourceRendererDispatch
      resource={{ kind: 'deployments', namespace: 'prod', name: 'api' }}
      data={{ metadata: { name: 'api', namespace: 'prod' } }}
      relationships={{ scalers }}
      onCopy={() => {}}
      copied={null}
      rendererOverrides={overrides}
      showCommonSections={false}
    />,
  )
}

describe('ResourceRendererDispatch', () => {
  it('blocks manual replica scaling for HPA and KEDA ScaledObject scalers only', () => {
    const html = renderWithScalers([
      { kind: 'VerticalPodAutoscaler', namespace: 'prod', name: 'api-vpa' },
      { kind: 'HorizontalPodAutoscaler', namespace: 'prod', name: 'api-hpa' },
      { kind: 'ScaledObject', namespace: 'prod', name: 'api-keda' },
    ])

    expect(html).toContain('HorizontalPodAutoscaler,ScaledObject')
    expect(html).not.toContain('VerticalPodAutoscaler')
  })

  describe('native mutating admission policy dispatch', () => {
    it.each(['v1', 'v1beta1', 'v1alpha1'])('shows both patch forms and the binding for %s', version => {
      const apiVersion = `admissionregistration.k8s.io/${version}`
      const html = renderKind('mutatingadmissionpolicies', { apiVersion, kind: 'MutatingAdmissionPolicy', metadata: { name: 'defaults' }, spec: {
        reinvocationPolicy: 'IfNeeded', mutations: [
          { patchType: 'ApplyConfiguration', applyConfiguration: { expression: 'Object{spec: Object.spec{replicas: 2}}' } },
          { patchType: 'JSONPatch', jsonPatch: { expression: '[JSONPatch{op: "add"}]' } },
        ],
      } })
      expect(html.indexOf('Object.spec{replicas: 2}')).toBeGreaterThan(0)
      expect(html.indexOf('JSONPatch{op:')).toBeGreaterThan(html.indexOf('Object.spec{replicas: 2}'))
      expect(html).toContain('IfNeeded')
      expect(getResourceStatus('mutatingadmissionpolicies', { apiVersion })).toBeNull()
      expect(getResourceStatus('mutatingadmissionpolicybindings', { apiVersion })).toBeNull()
      expect(html).not.toContain('Type-check Warnings')

      const binding = renderKind('mutatingadmissionpolicybindings', { apiVersion, kind: 'MutatingAdmissionPolicyBinding',
        metadata: { name: 'teams' }, spec: { policyName: 'defaults', matchResources: { namespaceSelector: { matchLabels: { tier: 'frontend' } } } } })
      expect(binding).toContain('defaults')
      expect(binding).toContain('frontend')
      expect(binding).not.toContain('Validation Actions')
    })

    it.each(['mutatingadmissionpolicies', 'mutatingadmissionpolicybindings'])('uses the generic renderer for a foreign %s', kind => {
      expect(renderKind(kind, { apiVersion: 'custom.example/v1', kind: 'ForeignPolicy', metadata: { name: 'foreign' },
        spec: { collisionProbe: COLLISION_PROBE } })).toContain(COLLISION_PROBE)
    })
  })

  describe('ValidatingAdmissionPolicy dispatch', () => {
    it('uses dedicated renderers only for the exact native API group', () => {
      const nativePolicy = renderKind('validatingadmissionpolicies', {
        apiVersion: 'admissionregistration.k8s.io/v1',
        kind: 'ValidatingAdmissionPolicy',
        metadata: { name: 'native', generation: 1 },
        spec: { validations: [{ expression: 'true', message: 'native validation' }] },
      })
      expect(nativePolicy).toContain('Failure Policy')
      expect(nativePolicy).toContain('native validation')

      const nativeBinding = renderKind('validatingadmissionpolicybindings', {
        apiVersion: 'admissionregistration.k8s.io/v1',
        kind: 'ValidatingAdmissionPolicyBinding',
        metadata: { name: 'native-binding' },
        spec: { policyName: 'native', validationActions: ['Warn'] },
      })
      expect(nativeBinding).toContain('Validation Actions')
      expect(nativeBinding).toContain('This binding adds no filters')

      for (const kind of ['validatingadmissionpolicies', 'validatingadmissionpolicybindings']) {
        const foreign = renderKind(kind, {
          apiVersion: 'policies.example.io/v1',
          kind: 'ForeignPolicy',
          metadata: { name: 'foreign' },
          spec: { collisionProbe: COLLISION_PROBE },
        })
        expect(foreign).toContain(COLLISION_PROBE)
        expect(foreign).not.toContain('Failure Policy')
        expect(foreign).not.toContain('Validation Actions')
      }
    })
  })

  describe('Flux artifact dispatch', () => {
    it('uses the Flux drawers only for the exact Flux groups', () => {
      const flux = renderKind('externalartifacts', {
        apiVersion: 'source.toolkit.fluxcd.io/v1', kind: 'ExternalArtifact', metadata: { name: 'app', namespace: 'ns' },
        spec: { sourceRef: { kind: 'ArtifactGenerator', name: 'gen' } }, status: {},
      })
      expect(flux).toContain('Generated by')
      const generator = renderKind('artifactgenerators', {
        apiVersion: 'source.extensions.fluxcd.io/v1beta1', kind: 'ArtifactGenerator', metadata: { name: 'gen', namespace: 'ns' },
        spec: { sources: [] }, status: {},
      })
      expect(generator).toContain('Artifacts')
      for (const kind of ['externalartifacts', 'artifactgenerators']) {
        const data = { apiVersion: 'example.com/v1', kind: 'Foreign', metadata: { name: 'foreign' }, spec: { collisionProbe: COLLISION_PROBE } }
        const foreign = renderKind(kind, data)
        expect(foreign).toContain(COLLISION_PROBE)
        expect(foreign).not.toContain('Generated by')
        expect(foreign).not.toContain('Copy rules')
        expect(getResourceStatus(kind, data)).toBeNull()
      }
    })
  })

  describe('Flux Operator dispatch', () => {
    it('uses the Flux Operator drawers only for fluxcd.controlplane.io', () => {
      const own = renderKind('fluxreports', { apiVersion: 'fluxcd.controlplane.io/v1', kind: 'FluxReport', metadata: { name: 'flux', namespace: 'flux-system' }, spec: { reconcilers: [] }, status: {} })
      expect(own).toContain('Reconcilers')
      for (const kind of ['resourcesets', 'fluxinstances', 'fluxreports', 'resourcesetinputproviders']) {
        const data = { apiVersion: 'example.com/v1', kind: 'Foreign', metadata: { name: 'foreign' }, spec: { collisionProbe: COLLISION_PROBE } }
        const foreign = renderKind(kind, data)
        expect(foreign).toContain(COLLISION_PROBE)
        expect(foreign).not.toContain('Reconcilers')
        expect(foreign).not.toContain('Distribution')
        expect(getResourceStatus(kind, data)).toBeNull()
      }
    })
  })

  it('does not block manual replica scaling for VPA-only relationships', () => {
    const html = renderWithScalers([
      { kind: 'VerticalPodAutoscaler', namespace: 'prod', name: 'api-vpa' },
    ])

    expect(html).toContain('none')
  })
})

function renderKind(kind: string, data: any, namespace = '', onNavigate?: (ref: ResourceRef) => void): string {
  return renderToString(
    <ResourceRendererDispatch
      resource={{ kind, namespace, name: data?.metadata?.name || 'x' }}
      data={data}
      onCopy={() => {}}
      copied={null}
      onNavigate={onNavigate}
      showCommonSections={false}
    />,
  )
}

describe('ClusterPolicy kind collision (nvidia.com vs kyverno.io)', () => {
  it('routes nvidia.com ClusterPolicy to the GPU Operator renderer', () => {
    const html = renderKind('clusterpolicies', {
      apiVersion: 'nvidia.com/v1',
      kind: 'ClusterPolicy',
      metadata: { name: 'cluster-policy' },
      spec: { driver: { enabled: true }, devicePlugin: { enabled: true } },
      status: { state: 'ready' },
    })
    expect(html).toContain('Operator Status')
    expect(html).not.toContain('Rules')
  })

  it('routes kyverno.io ClusterPolicy to the Kyverno renderer', () => {
    const html = renderKind('clusterpolicies', {
      apiVersion: 'kyverno.io/v1',
      kind: 'ClusterPolicy',
      metadata: { name: 'require-labels' },
      spec: { rules: [{ name: 'check-labels' }] },
    })
    expect(html).not.toContain('Operator Status')
  })
})

describe('DRA renderers dispatch', () => {
  it('renders ResourceClaim with allocation sections (not GenericRenderer)', () => {
    const html = renderKind('resourceclaims', {
      apiVersion: 'resource.k8s.io/v1',
      kind: 'ResourceClaim',
      metadata: { name: 'gpu-claim', namespace: 'ml' },
      spec: { devices: { requests: [{ name: 'gpu', exactly: { deviceClassName: 'gpu.nvidia.com', count: 1 } }] } },
      status: {
        allocation: { devices: { results: [{ request: 'gpu', driver: 'gpu.nvidia.com', pool: 'node-1', device: 'gpu-0' }] } },
        reservedFor: [{ resource: 'pods', name: 'train-1' }],
      },
    }, 'ml')
    expect(html).toContain('Device Requests')
    expect(html).toContain('gpu.nvidia.com')
    expect(html).toContain('Reserved For')
  })

  it('does not treat an empty allocation block as allocated', () => {
    const html = renderKind('resourceclaims', {
      apiVersion: 'resource.k8s.io/v1',
      kind: 'ResourceClaim',
      metadata: { name: 'partial-claim', namespace: 'ml' },
      spec: { devices: { requests: [{ name: 'gpu', exactly: { deviceClassName: 'gpu.example.com' } }] } },
      status: { allocation: {} },
    }, 'ml')
    expect(html).toContain('Not allocated')
    expect(html).not.toContain('Allocated but unreserved')
  })

  it('reads v1beta1 request shape (deviceClassName at request level)', () => {
    const html = renderKind('resourceclaims', {
      apiVersion: 'resource.k8s.io/v1beta1',
      kind: 'ResourceClaim',
      metadata: { name: 'old-claim', namespace: 'ml' },
      spec: { devices: { requests: [{ name: 'gpu', deviceClassName: 'gpu.example.com' }] } },
    }, 'ml')
    expect(html).toContain('gpu.example.com')
  })

  it('renders ResourceSlice with device inventory', () => {
    const html = renderKind('resourceslices', {
      apiVersion: 'resource.k8s.io/v1',
      kind: 'ResourceSlice',
      metadata: { name: 'node-1-gpus' },
      spec: {
        driver: 'gpu.nvidia.com',
        pool: { name: 'node-1' },
        nodeName: 'node-1',
        devices: [{ name: 'gpu-0', attributes: { productName: { string: 'H100' } } }],
      },
    })
    expect(html).toContain('Slice Info')
    expect(html).toContain('H100')
  })

  it('renders DeviceClass selectors', () => {
    const html = renderKind('deviceclasses', {
      apiVersion: 'resource.k8s.io/v1',
      kind: 'DeviceClass',
      metadata: { name: 'gpu.nvidia.com' },
      spec: { selectors: [{ cel: { expression: "device.driver == 'gpu.nvidia.com'" } }] },
    })
    expect(html).toContain('Selectors (1)')
    expect(html).toContain('device.driver')
  })
})

// ============================================================================
// COLLIDING CRD PLURALS — `clusters` (CNPG / CAPI / third parties) and
// `backups` (CNPG / Velero). Both used to be resolved with a negative guard,
// so any third operator's CRD inherited whichever branch was the fallback.
// ============================================================================

// The spec field is a probe: GenericRenderer renders spec into a Specification
// section, so its value appearing in the output is proof the fall-through
// reached a renderer. A blank drawer is not an empty string — the surrounding
// wrapper still emits ~50 characters of markup — so asserting non-emptiness
// passes even when the drawer shows the user nothing.
const COLLISION_PROBE = 'collision-probe-value'

function renderCollidingKind(kind: string, apiVersion: string): string {
  return renderToString(
    <ResourceRendererDispatch
      resource={{ kind, namespace: 'default', name: 'thing' }}
      data={{
        apiVersion,
        kind: 'Cluster',
        metadata: { name: 'thing', namespace: 'default' },
        spec: { collisionProbe: COLLISION_PROBE },
        status: {},
      }}
      onCopy={() => {}}
      copied={null}
      showCommonSections={false}
    />,
  )
}

describe('LimitRange dispatch', () => {
  const limitRange = {
    apiVersion: 'v1',
    kind: 'LimitRange',
    metadata: { name: 'team-limits', namespace: 'dev' },
    spec: { limits: [{ type: 'Container', defaultRequest: { cpu: '100m' }, default: { cpu: '500m' } }] },
  }

  it('renders the declared rules instead of the generic fallback', () => {
    const html = renderKind('limitranges', limitRange, 'dev')
    expect(html).toContain('Defaults &amp; Constraints')
    expect(html).toContain('100m')
  })

  // A LimitRange has no status. Reporting one would be an invention, and the
  // drawer header would disagree with the object.
  it('reports no health for a kind that has none', () => {
    expect(getResourceStatus('limitranges', limitRange)).toBeNull()
  })
})

describe('getResourceStatus — workload rollout activity', () => {
  const steadyDegraded = {
    metadata: { generation: 4 },
    spec: { replicas: 3 },
    status: { observedGeneration: 4, replicas: 3, updatedReplicas: 3, readyReplicas: 2, availableReplicas: 2 },
  }

  it('keeps steady-state availability as health instead of rollout activity', () => {
    expect(getResourceStatus('deployments', steadyDegraded)).toMatchObject({ text: '2/3', level: 'degraded' })
    expect(getCellFilterValue(steadyDegraded, 'status', 'deployments')).toBe('Degraded')
  })

  it('uses the rollout label consistently while a revision is moving', () => {
    const rolling = {
      metadata: { generation: 4 },
      spec: { replicas: 3 },
      status: { observedGeneration: 4, replicas: 4, updatedReplicas: 2, readyReplicas: 3, availableReplicas: 3 },
    }
    expect(getResourceStatus('deployments', rolling)?.text).toBe('Rolling out')
    expect(getCellFilterValue(rolling, 'status', 'deployments')).toBe('Rolling out')
  })

  it('keeps scaled-to-zero workloads neutral', () => {
    const scaled = { metadata: { generation: 2 }, spec: { replicas: 0 }, status: { observedGeneration: 2 } }
    expect(getResourceStatus('deployments', scaled)).toMatchObject({ text: 'Scaled to 0', level: 'neutral' })
    expect(getCellFilterValue(scaled, 'status', 'deployments')).toBe('Scaled to 0')
  })

  it('treats a foreign Rollout CRD as unknown', () => {
    const rollout = {
      apiVersion: 'rollouts.kruise.io/v1alpha1',
      kind: 'Rollout',
      metadata: { name: 'foreign' },
      spec: { replicas: 3 },
      status: { readyReplicas: 3, availableReplicas: 3, updatedReplicas: 3 },
    }
    expect(getResourceStatus('rollouts', rollout)).toMatchObject({ text: 'Unknown', level: 'unknown' })
  })

  it('uses merged rollout and serving health for Argo Rollouts', () => {
    const rollout = {
      apiVersion: 'argoproj.io/v1alpha1',
      metadata: { generation: 2 },
      spec: { replicas: 3 },
      status: {
        observedGeneration: '2',
        phase: 'Progressing',
        updatedReplicas: 1,
        readyReplicas: 0,
        availableReplicas: 0,
      },
    }

    expect(getResourceStatus('rollouts', rollout)).toMatchObject({ text: 'Degraded · Rolling out', level: 'degraded' })
  })
})

describe('Rollout kind collision', () => {
  it('routes foreign Rollouts to the generic renderer', () => {
    const html = renderKind('rollouts', {
      apiVersion: 'rollouts.kruise.io/v1alpha1',
      kind: 'Rollout',
      metadata: { name: 'foreign', namespace: 'default' },
      spec: { collisionProbe: COLLISION_PROBE },
      status: {},
    }, 'default')

    expect(html).toContain(COLLISION_PROBE)
    expect(html).not.toContain('Rollout Strategy')
  })
})

describe('getResourceStatus — colliding plurals', () => {
  it('fabricates no PostgreSQL status for a third-party clusters CRD', () => {
    // KubeBlocks, Redis/Valkey operators and friends all ship `clusters`. With
    // no status of their own they get nothing; with a phase they get the
    // generic phase badge, never a CNPG-derived one.
    expect(getResourceStatus('clusters', { apiVersion: 'apps.kubeblocks.io/v1alpha1', status: {} })).toBeNull()
    expect(getResourceStatus('clusters', { apiVersion: 'apps.kubeblocks.io/v1alpha1', status: { phase: 'Running' } }))
      .toMatchObject({ text: 'Running' })
    // CNPG would have rendered "Not Ready" from the absent instance counts.
    expect(getResourceStatus('clusters', { apiVersion: 'redis.redis.opstreelabs.in/v1beta2', spec: { instances: 3 }, status: {} })).toBeNull()
  })

  it('still resolves both known clusters engines positively', () => {
    expect(getResourceStatus('clusters', {
      apiVersion: 'postgresql.cnpg.io/v1',
      spec: { instances: 2 },
      status: { phase: 'Cluster in healthy state', readyInstances: 2 },
    })).toMatchObject({ text: 'Healthy' })

    expect(getResourceStatus('clusters', {
      apiVersion: 'cluster.x-k8s.io/v1beta1',
      status: { phase: 'Provisioned' },
    })).not.toBeNull()
  })

  it('reads an Argo Rollouts Experiment with the AnalysisPhase vocabulary', () => {
    expect(getResourceStatus('experiments', {
      apiVersion: 'argoproj.io/v1alpha1',
      status: { phase: 'Successful' },
    })).toMatchObject({ text: 'Successful', level: 'healthy' })

    expect(getResourceStatus('experiments', {
      apiVersion: 'argoproj.io/v1alpha1',
      status: { phase: 'Running' },
    })).toMatchObject({ level: 'degraded' })
  })

  // Katib ships its own Experiment at kubeflow.org sharing this plural, and it
  // does not report AnalysisPhase. Falling through to the generic reader is
  // fine; being scored with Argo's vocabulary is not, because that attaches a
  // HealthLevel derived from a phase Katib never reports.
  it('does not score a Katib Experiment with the Argo vocabulary', () => {
    const katib = { apiVersion: 'kubeflow.org/v1beta1', status: { conditions: [{ type: 'Running', status: 'True' }] } }
    // Read the way any unrelated CRD with the same status would be.
    expect(getResourceStatus('experiments', katib)).toEqual(getResourceStatus('trainingruns', katib))
  })

  it('fabricates no engine status for a third-party backups CRD', () => {
    expect(getResourceStatus('backups', { apiVersion: 'kubevirt.io/v1', status: {} })).toBeNull()
    expect(getResourceStatus('backups', { apiVersion: 'kubevirt.io/v1', status: { phase: 'Running' } }))
      .toMatchObject({ text: 'Running' })
  })

  it('still resolves both known backups engines positively', () => {
    expect(getResourceStatus('backups', {
      apiVersion: 'postgresql.cnpg.io/v1',
      status: { phase: 'completed' },
    })).toMatchObject({ text: 'Completed' })

    expect(getResourceStatus('backups', {
      apiVersion: 'velero.io/v1',
      status: { phase: 'Completed' },
    })).not.toBeNull()
  })

  it('gives no CNPG badge to third-party scheduledbackups and poolers', () => {
    // CNPG's Pooler getter would have said "Not Scheduled" from spec.instances.
    expect(getResourceStatus('poolers', { apiVersion: 'other.io/v1', spec: { instances: 2 }, status: {} })).toBeNull()
    expect(getResourceStatus('scheduledbackups', { apiVersion: 'other.io/v1', spec: {}, status: {} })).toBeNull()
  })
})

describe('ResourceRendererDispatch — colliding plurals fall through', () => {
  // These plurals are in KNOWN_KINDS, which suppresses the generic renderer.
  // Making every render line apiVersion-gated without an explicit fall-through
  // renders a blank drawer for a foreign CRD — the trap the Crossplane
  // collision block documents.
  it.each([
    ['clusters', 'apps.kubeblocks.io/v1alpha1'],
    ['backups', 'kubevirt.io/v1'],
    ['scheduledbackups', 'other.io/v1'],
    ['poolers', 'other.io/v1'],
    // The CNPG declarative kinds and the barman-cloud store extend the same
    // list. `databases` and `publications` ship with several database
    // operators, `objectstores` is a generic plural, and `subscriptions` is
    // Knative's as well — every one of them was blank until this fall-through
    // covered it.
    ['objectstores', 'other.io/v1'],
    ['databases', 'mysql.oracle.com/v2'],
    ['publications', 'other.io/v1'],
    ['subscriptions', 'operators.coreos.com/v1alpha1'],
    ['imagecatalogs', 'other.io/v1'],
    ['clusterimagecatalogs', 'other.io/v1'],
    ['policies', 'operators.coreos.com/v1'],
    // Velero's BackupRepository joined KNOWN_KINDS when it got a renderer, so
    // it needs the same fall-through as its siblings.
    ['backuprepositories', 'other.io/v1'],
    ['pushsecrets', 'other.io/v1'],
  ])('renders something for a foreign %s CRD', (kind, apiVersion) => {
    expect(renderCollidingKind(kind, apiVersion)).toContain(COLLISION_PROBE)
  })

  it('renders the PushSecret page for an external-secrets.io pushsecrets', () => {
    const html = renderCollidingKind('pushsecrets', 'external-secrets.io/v1alpha1')
    expect(html).toContain('Source and Destination')
    expect(html).not.toContain(COLLISION_PROBE)
  })

  // A Velero BackupRepository must reach its own renderer, not the generic one.
  // It raises BackupRepositoryNotReady, and the reason Velero recorded is only
  // on the dedicated page.
  it('renders the Velero repository page for a velero.io backuprepositories', () => {
    const html = renderCollidingKind('backuprepositories', 'velero.io/v1')
    expect(html).toContain('Volume Namespace')
    expect(html).not.toContain(COLLISION_PROBE)
  })

  // Both owners of `subscriptions` still get their own renderer.
  it.each([
    ['messaging.knative.dev/v1', 'Subscriber'],
    ['postgresql.cnpg.io/v1', 'Applied'],
  ])('still renders the owning engine for subscriptions/%s', (apiVersion, marker) => {
    expect(renderCollidingKind('subscriptions', apiVersion)).toContain(marker)
  })

  it('does not double-render when a known engine matches', () => {
    const html = renderCollidingKind('clusters', 'postgresql.cnpg.io/v1')
    expect(html).toContain('Cluster Overview')
    // The generic renderer's raw-spec dump must not appear alongside it.
    expect(html.match(/Cluster Overview/g)).toHaveLength(1)
  })
})

describe('Calico IPPool collision handling', () => {
  it.each(['crd.projectcalico.org/v1', 'projectcalico.org/v3'])('renders IPPool details for %s', (apiVersion) => {
    const html = renderKind('ippools', {
      apiVersion,
      kind: 'IPPool',
      metadata: { name: 'workloads' },
      spec: {
        allowedUses: ['Workload', 'Tunnel'],
        assignmentMode: 'Automatic',
        blockSize: 26,
        cidr: '172.16.0.0/16',
        ipipMode: 'CrossSubnet',
        vxlanMode: 'Never',
        natOutgoing: true,
        disabled: false,
        disableBGPExport: true,
        nodeSelector: 'all()',
        namespaceSelector: "environment == 'production'",
      },
    })

    expect(html).toContain('IP Pool')
    expect(html).toContain('Allowed Uses')
    expect(html).toContain('Workload, Tunnel')
    expect(html).toContain('Assignment Mode')
    expect(html).toContain('Automatic')
    expect(html).toContain('Block Size')
    expect(html).toContain('26')
    expect(html).toContain('CIDR')
    expect(html).toContain('172.16.0.0/16')
    expect(html).toContain('IP-in-IP Mode')
    expect(html).toContain('CrossSubnet')
    expect(html).toContain('VXLAN Mode')
    expect(html).toContain('Never')
    expect(html).toContain('NAT Outgoing')
    expect(html).toContain('Yes')
    expect(html).toContain('Disabled')
    expect(html).toContain('No')
    expect(html).toContain('BGP Export Disabled')
    expect(html).toContain('Node Selector')
    expect(html).toContain('all()')
    expect(html).toContain('Namespace Selector')
    expect(html).toContain('environment == &#x27;production&#x27;')
  })

  it('renders documented defaults when fields are omitted', () => {
    const html = renderKind('ippools', {
      apiVersion: 'projectcalico.org/v3',
      kind: 'IPPool',
      metadata: { name: 'default-ipv6' },
      spec: { cidr: 'fd00::/48' },
    })

    expect(html).toContain('Workload, Tunnel')
    expect(html).toContain('Automatic')
    expect(html).toContain('122')
    expect(html.match(/Never/g)).toHaveLength(2)
    expect(html.match(/>No</g)).toHaveLength(3)
    expect(html).toContain('all()')
  })

  it.each(['networking.example.io/v1', 'extension.projectcalico.org/v1'])('uses the generic renderer for %s', (apiVersion) => {
    const html = renderKind('ippools', {
      apiVersion,
      kind: 'IPPool',
      metadata: { name: 'foreign-pool' },
      spec: { providerSpecificField: 'preserved' },
    })

    expect(html).toContain('Specification')
    expect(html).toContain('Provider Specific Field')
    expect(html).not.toContain('IP Pool')
  })
})

describe('Calico HostEndpoint collision handling', () => {
  it.each(['crd.projectcalico.org/v1', 'projectcalico.org/v3'])('renders HostEndpoint details for %s', (apiVersion) => {
    const html = renderKind('hostendpoints', {
      apiVersion,
      kind: 'HostEndpoint',
      metadata: { name: 'infra-1' },
      spec: {
        expectedIPs: ['172.20.16.133', '172.16.199.199'],
        interfaceName: '*',
        node: 'gdn-test-k8s-infra-1',
        profiles: ['projectcalico-default-allow'],
        ports: [{ name: 'ssh', protocol: 'TCP', port: 22 }],
      },
    }, '', () => {})

    expect(html).toContain('Host Endpoint')
    expect(html).toContain('Expected IPs')
    expect(html).toContain('172.20.16.133')
    expect(html).toContain('172.16.199.199')
    expect(html).toContain('Interface Name')
    expect(html).toContain('Node')
    expect(html).toContain('<button')
    expect(html).toContain('gdn-test-k8s-infra-1')
    expect(html).toContain('Profiles')
    expect(html).toContain('projectcalico-default-allow')
    expect(html).toContain('Named Ports')
    expect(html).toContain('ssh: TCP/22')
  })

  it.each(['networking.example.io/v1', 'extension.projectcalico.org/v1'])('uses the generic renderer for %s', (apiVersion) => {
    const html = renderKind('hostendpoints', {
      apiVersion,
      kind: 'HostEndpoint',
      metadata: { name: 'foreign-endpoint' },
      spec: { providerSpecificField: 'preserved' },
    })

    expect(html).toContain('Specification')
    expect(html).toContain('Provider Specific Field')
    expect(html).not.toContain('Host Endpoint')
  })
})

describe('Calico Tier collision handling', () => {
  it.each(['crd.projectcalico.org/v1', 'projectcalico.org/v3'])('renders Tier details for %s', (apiVersion) => {
    const html = renderKind('tiers', {
      apiVersion,
      kind: 'Tier',
      metadata: { name: 'default' },
      spec: { defaultAction: 'Deny', order: 1000000 },
    })

    expect(html).toContain('Tier')
    expect(html).toContain('Default Action')
    expect(html).toContain('Deny')
    expect(html).toContain('Order')
    expect(html).toContain('1000000')
  })

  it('renders documented defaults when fields are omitted', () => {
    const html = renderKind('tiers', {
      apiVersion: 'projectcalico.org/v3',
      kind: 'Tier',
      metadata: { name: 'default' },
      spec: {},
    })

    expect(html).toContain('Deny')
    expect(html).toContain('Last (lowest precedence)')
  })

  it.each(['networking.example.io/v1', 'extension.projectcalico.org/v1'])('uses the generic renderer for %s', (apiVersion) => {
    const html = renderKind('tiers', {
      apiVersion,
      kind: 'Tier',
      metadata: { name: 'foreign-tier' },
      spec: { providerSpecificField: 'preserved' },
    })

    expect(html).toContain('Specification')
    expect(html).toContain('Provider Specific Field')
    expect(html).not.toContain('Default Action')
  })
})

describe('Calico network policy collision handling', () => {
  const calicoPolicies = [
    ['NetworkPolicy', 'networkpolicies', 'CalicoNetworkPolicy'],
    ['GlobalNetworkPolicy', 'globalnetworkpolicies', 'CalicoGlobalNetworkPolicy'],
    ['StagedNetworkPolicy', 'stagednetworkpolicies', 'CalicoStagedNetworkPolicy'],
    ['StagedGlobalNetworkPolicy', 'stagedglobalnetworkpolicies', 'CalicoStagedGlobalNetworkPolicy'],
    ['StagedKubernetesNetworkPolicy', 'stagedkubernetesnetworkpolicies', 'CalicoStagedKubernetesNetworkPolicy'],
  ] as const

  it.each(calicoPolicies)('renders %s for both supported Calico groups', (kind, plural, label) => {
    for (const apiVersion of ['crd.projectcalico.org/v1', 'projectcalico.org/v3']) {
      const spec = kind === 'StagedKubernetesNetworkPolicy'
        ? {
            podSelector: { matchLabels: { app: 'api' } },
            policyTypes: ['Ingress'],
            stagedAction: 'Deny',
            ingress: [{ from: [{ ipBlock: { cidr: '10.0.0.0/8' } }] }],
          }
        : {
            selector: "app == 'api'",
            tier: 'security',
            order: 100,
            types: ['Ingress'],
            stagedAction: 'Deny',
            ingress: [{ action: 'Log', protocol: 'TCP', source: { nets: ['10.0.0.0/8'] } }],
          }
      const html = renderKind(plural, {
        apiVersion,
        kind,
        metadata: { name: 'policy', namespace: 'default' },
        spec,
      }, 'default')

      if (kind === 'StagedKubernetesNetworkPolicy') {
        expect(html).toContain('Applies to')
        expect(html).toContain('Allowed inbound')
        expect(html).toContain('Applies to')
        expect(html).toContain('Staged preview')
        expect(html).toContain('Evaluated but not enforced')
        expect(html).toContain('border-dashed')
        expect(html).not.toContain('CalicoStagedKubernetesNetworkPolicy')
        expect(html).not.toMatch(/>Allow</)
      } else {
        expect(html).toContain(label)
        expect(html).toContain('security')
        expect(html).toContain('Log')
      }
      expect(html).toContain('10.0.0.0/8')
      if (kind.startsWith('Staged') && kind !== 'StagedKubernetesNetworkPolicy') expect(html).toContain('Deny')
    }
  })

  it('keeps core networking.k8s.io NetworkPolicy on the core renderer', () => {
    const html = renderKind('networkpolicies', {
      apiVersion: 'networking.k8s.io/v1',
      kind: 'NetworkPolicy',
      metadata: { name: 'core', namespace: 'default' },
      spec: { podSelector: {}, policyTypes: ['Ingress'], ingress: [] },
    }, 'default')

    expect(html).toContain('Applies to')
    expect(html).toContain('No inbound traffic allowed by this policy')
    expect(html).not.toContain('Calico NetworkPolicy')
  })

  it('uses the native staged Kubernetes presentation without an Allow action', () => {
    const html = renderKind('stagedkubernetesnetworkpolicies', {
      apiVersion: 'projectcalico.org/v3',
      kind: 'StagedKubernetesNetworkPolicy',
      metadata: { name: 'staged', namespace: 'default' },
      spec: {
        podSelector: { matchLabels: { app: 'api' } },
        policyTypes: ['Ingress'],
        ingress: [{}],
      },
    }, 'default')

    expect(html).toContain('Applies to')
    expect(html).toContain('Allowed inbound')
    expect(html).toContain('Any source')
    expect(html).toContain('Staged preview')
    expect(html).toContain('Evaluated but not enforced')
    expect(html).toContain('border-dashed')
    expect(html).not.toMatch(/>Allow</)
  })

  it.each([
    ['networkpolicies', 'other.example.io/v1', 'NetworkPolicy'],
    ['networkpolicies', 'extension.projectcalico.org/v1', 'NetworkPolicy'],
    ['globalnetworkpolicies', 'other.example.io/v1', 'GlobalNetworkPolicy'],
    ['stagednetworkpolicies', 'other.example.io/v1', 'StagedNetworkPolicy'],
    ['stagedglobalnetworkpolicies', 'other.example.io/v1', 'StagedGlobalNetworkPolicy'],
    ['stagedkubernetesnetworkpolicies', 'other.example.io/v1', 'StagedKubernetesNetworkPolicy'],
  ])('uses GenericRenderer for foreign %s/%s', (plural, apiVersion, kind) => {
    const html = renderKind(plural, {
      apiVersion,
      kind,
      metadata: { name: 'foreign', namespace: 'default' },
      spec: { providerSpecificField: 'preserved' },
    }, 'default')

    expect(html).toContain('Specification')
    expect(html).toContain('Provider Specific Field')
    expect(html).not.toContain('Calico')
  })
})

describe('colliding plurals — near-match API groups', () => {
  // A substring guard would hand these to CNPG/Velero. They are different groups.
  it.each([
    ['clusters', 'extension.postgresql.cnpg.io/v1'],
    ['clusters', 'barmancloud.cnpg.io/v1'],
    ['backups', 'extension.postgresql.cnpg.io/v1'],
    ['backups', 'backup.velero.io/v1'],
    ['poolers', 'sub.postgresql.cnpg.io/v1'],
    ['scheduledbackups', 'sub.postgresql.cnpg.io/v1'],
  ])('does not give %s/%s an engine-specific status', (kind, apiVersion) => {
    const s = getResourceStatus(kind, { apiVersion, spec: { instances: 2 }, status: { phase: 'completed' } })
    // The generic fallback echoes the phase verbatim; the CNPG/Velero getters
    // would have mapped it to "Completed" or read the instance counts.
    expect(s?.text).not.toBe('Completed')
    expect(s?.text).not.toBe('Not Scheduled')
    expect(s?.text).not.toBe('Not Ready')
  })

  it.each([
    ['clusters', 'extension.postgresql.cnpg.io/v1'],
    ['backups', 'backup.velero.io/v1'],
  ])('falls %s/%s through to the generic renderer', (kind, apiVersion) => {
    const html = renderCollidingKind(kind, apiVersion)
    expect(html.trim()).not.toBe('')
    expect(html).not.toContain('Cluster Overview')
  })
})

describe('CAPI Machine kind collisions', () => {
  const foreignApiVersion = 'extension.cluster.x-k8s.io/v1'

  it.each([
    ['machines', 'Machine', 'Role'],
    ['machinesets', 'MachineSet', 'Delete Policy'],
  ])('routes a foreign %s CRD through the generic renderer only', (plural, kind, capiMarker) => {
    const html = renderKind(plural, {
      apiVersion: foreignApiVersion,
      kind,
      metadata: {
        name: 'foreign',
        namespace: 'default',
        labels: { 'topology.cluster.x-k8s.io/owned': '' },
      },
      spec: { collisionProbe: COLLISION_PROBE },
      status: { phase: 'provisioned' },
    }, 'default')

    expect(html).toContain(COLLISION_PROBE)
    expect(html).not.toContain(capiMarker)
    expect(html).not.toContain('Topology-controlled')
    expect(getResourceStatus(plural, {
      apiVersion: foreignApiVersion,
      status: { phase: 'provisioned' },
    })?.text).toBe('provisioned')
  })

  it.each([
    ['machines', 'Machine', 'Role'],
    ['machinesets', 'MachineSet', 'Delete Policy'],
  ])('keeps exact-group CAPI %s resources on the dedicated path', (plural, kind, capiMarker) => {
    const html = renderKind(plural, {
      apiVersion: 'cluster.x-k8s.io/v1beta1',
      kind,
      metadata: {
        name: 'capi',
        namespace: 'default',
        labels: { 'topology.cluster.x-k8s.io/owned': '' },
      },
      spec: { collisionProbe: COLLISION_PROBE },
      status: { phase: 'provisioned' },
    }, 'default')

    expect(html).toContain(capiMarker)
    expect(html).toContain('Topology-controlled')
    expect(html).not.toContain(COLLISION_PROBE)
    expect(getResourceStatus(plural, {
      apiVersion: 'cluster.x-k8s.io/v1beta1',
      status: { phase: 'provisioned' },
    })?.text).toBe('Provisioned')
  })

  it.each([
    ['kubeadmcontrolplanes', 'KubeadmControlPlane', 'controlplane.cluster.x-k8s.io/v1beta1'],
    ['awsmanagedcontrolplanes', 'AWSManagedControlPlane', 'controlplane.cluster.x-k8s.io/v1beta2'],
    ['awsmanagedmachinepools', 'AWSManagedMachinePool', 'infrastructure.cluster.x-k8s.io/v1beta2'],
    ['awsmachines', 'AWSMachine', 'infrastructure.cluster.x-k8s.io/v1beta2'],
  ])('keeps the topology-owned warning for %s', (plural, kind, apiVersion) => {
    const html = renderKind(plural, {
      apiVersion,
      kind,
      metadata: {
        name: 'topology-owned',
        namespace: 'default',
        labels: { 'topology.cluster.x-k8s.io/owned': '' },
      },
      spec: {},
      status: {},
    }, 'default')

    expect(html).toContain('Topology-controlled')
  })
})

describe('shared plurals — the status path collides too', () => {
  // The renderer and the status badge are two separate switches over the same
  // plural, and fixing one leaves the other reading a foreign CRD's conditions
  // as if they were Knative's.
  // Phase-only on purpose. Knative reports a bare "Unknown" for a resource with
  // no conditions, while the generic path reports the phase — so this fixture
  // tells the two apart. A Ready=False condition would not: both paths surface
  // the same text for it, and pinning which of phase/conditions wins is a
  // separate concern that generic-status.test.ts owns.
  it('does not give a foreign subscriptions CRD a Knative status', () => {
    const s = getResourceStatus('subscriptions', {
      apiVersion: 'operators.coreos.com/v1alpha1',
      status: { phase: 'AtLatestKnown' },
    })
    expect(s?.text).toBe('AtLatestKnown')
  })

  it('still routes a Knative subscription to the Knative status', () => {
    const s = getResourceStatus('subscriptions', {
      apiVersion: 'messaging.knative.dev/v1',
      status: { phase: 'AtLatestKnown' },
    })
    expect(s?.text).toBe('Unknown')
  })

  it('still gives Knative its own status', () => {
    const s = getResourceStatus('subscriptions', {
      apiVersion: 'messaging.knative.dev/v1',
      status: { conditions: [{ type: 'Ready', status: 'True' }] },
    })
    expect(s?.text).toBe('Ready')
  })

  // The legacy namespaced Kyverno kind is served as `policies`, which several
  // operators also use.
  it('gives a Kyverno Policy its policy status and a foreign one the generic', () => {
    const kyverno = getResourceStatus('policies', {
      apiVersion: 'kyverno.io/v1',
      spec: { validationFailureAction: 'Audit' },
      status: { conditions: [{ type: 'Ready', status: 'True', reason: 'Succeeded' }] },
    })
    expect(kyverno?.text).toBeTruthy()
    const foreign = getResourceStatus('policies', {
      apiVersion: 'operators.coreos.com/v1',
      status: { phase: 'Installed' },
    })
    expect(foreign?.text).toBe('Installed')
  })
})

// A BackupRepository has custom table columns and raises its own issue, but no
// detail renderer — so it renders generically. Its status still has to resolve
// through the Velero mapping, or the drawer header prints the raw phase next to
// a table cell showing the human label for the same object.
describe('Velero BackupRepository status', () => {
  const repo = (phase: string) => ({
    apiVersion: 'velero.io/v1',
    kind: 'BackupRepository',
    metadata: { name: 'r', namespace: 'velero' },
    spec: { repositoryType: 'kopia' },
    status: { phase },
  })

  it('resolves through the Velero mapping, not the raw phase', () => {
    expect(getResourceStatus('backuprepositories', repo('NotReady'))?.text).toBe('Not ready')
    expect(getResourceStatus('backuprepositories', repo('Ready'))?.text).toBe('Ready')
  })

  // The plural is not Velero's alone; another group's repository must not pick
  // up Velero's mapping.
  it('leaves a foreign backuprepositories kind alone', () => {
    const foreign = { ...repo('NotReady'), apiVersion: 'example.com/v1' }
    expect(getResourceStatus('backuprepositories', foreign)?.text).not.toBe('Not ready')
  })
})

describe('GPU ecosystem kind collisions', () => {
  it('routes Volcano Jobs away from the core JobRenderer to GenericRenderer', () => {
    const html = renderKind('jobs', {
      apiVersion: 'batch.volcano.sh/v1alpha1',
      kind: 'Job',
      metadata: { name: 'train', namespace: 'ml' },
      spec: { queue: 'gpu-queue', minAvailable: 4 },
      status: { state: { phase: 'Running' } },
    }, 'ml')
    expect(html).toContain('Min Available')
    expect(html).toContain('gpu-queue')
    expect(html).not.toContain('Completions')
  })

  it('routes status for queues by group (Volcano vs KAI)', () => {
    const volcano = getResourceStatus('queues', {
      apiVersion: 'scheduling.volcano.sh/v1beta1',
      status: { state: 'Open' },
    })
    const kai = getResourceStatus('queues', {
      apiVersion: 'scheduling.run.ai/v2',
      spec: { priority: 100 },
    })
    expect(volcano?.text).toBe('Open')
    expect(kai?.text).not.toBe('Open')
  })

  it('routes status for podgroups by group (Volcano vs KAI)', () => {
    const volcano = getResourceStatus('podgroups', {
      apiVersion: 'scheduling.volcano.sh/v1beta1',
      status: { phase: 'Running' },
    })
    expect(volcano?.text).toBe('Running')
  })

  it('routes Kueue Workload status only for the kueue group', () => {
    const admitted = getResourceStatus('workloads', {
      apiVersion: 'kueue.x-k8s.io/v1beta2',
      status: { conditions: [{ type: 'Admitted', status: 'True' }] },
    })
    expect(admitted?.text).toBe('Admitted')
    const foreign = getResourceStatus('workloads', {
      apiVersion: 'scheduling.k8s.io/v1alpha2',
      status: { conditions: [{ type: 'Admitted', status: 'True' }] },
    })
    expect(foreign?.text).toBe('Admitted')
    expect(foreign?.color).not.toBe(admitted?.color)
  })

  it('does not assign Volcano or core Job semantics to foreign collisions', () => {
    const foreign = {
      apiVersion: 'example.io/v1',
      kind: 'Job',
      metadata: { name: 'foreign', namespace: 'default' },
      spec: { collisionProbe: COLLISION_PROBE },
      status: { state: { phase: 'Running' } },
    }
    expect(getResourceStatus('jobs', foreign)).toBeNull()
    const html = renderKind('jobs', foreign, 'default')
    expect(html).toContain(COLLISION_PROBE)
    expect(html).not.toContain('Completions')
  })

  it('keeps typed core Jobs on the core path when TypeMeta is absent', () => {
    const core = {
      kind: 'Job',
      metadata: { name: 'core', namespace: 'default' },
      spec: { completions: 1, parallelism: 1 },
      status: { succeeded: 1, conditions: [{ type: 'Complete', status: 'True' }] },
    }
    expect(getResourceStatus('jobs', core)?.text).toBe('Complete')
    const html = renderKind('jobs', core, 'default')
    expect(html).toContain('Completions')
  })

  it('leaves foreign Queues and PodGroups on generic status handling', () => {
    expect(getResourceStatus('queues', { apiVersion: 'example.io/v1', status: {} })).toBeNull()
    expect(getResourceStatus('podgroups', { apiVersion: 'example.io/v1', status: {} })).toBeNull()
  })

  it('accepts the current llm-d InferenceObjective group', () => {
    expect(getResourceStatus('inferenceobjectives', {
      apiVersion: 'llm-d.ai/v1alpha2',
      status: { conditions: [{ type: 'Ready', status: 'True' }] },
    })?.text).toBe('Accepted')
  })

  it('routes KAITO Workspace status only for the kaito group', () => {
    const ws = getResourceStatus('workspaces', {
      apiVersion: 'kaito.sh/v1beta1',
      status: { conditions: [{ type: 'ResourceReady', status: 'False' }] },
    })
    expect(ws).not.toBeNull()
  })
})

describe('GPU ecosystem status edge cases', () => {
  it('dispatches the current JobSet API to typed detail', () => {
    const html = renderKind('jobsets', {
      apiVersion: 'jobset.x-k8s.io/v1alpha2',
      kind: 'JobSet',
      metadata: { name: 'training', namespace: 'ml' },
      spec: { replicatedJobs: [{ name: 'workers', replicas: 2, template: { spec: {} } }] },
      status: { replicatedJobsStatus: [{ name: 'workers', active: 1, ready: 1, succeeded: 0, failed: 0, suspended: 0 }] },
    }, 'ml')

    expect(html).toContain('JobSet status')
    expect(html).toContain('Replicated jobs (1)')
    expect(html).not.toContain('Specification')
  })

  it.each(['jobset.x-k8s.io/v1alpha1', 'batch.example.io/v1'])(
    'keeps unsupported or foreign JobSet collisions generic for %s',
    (apiVersion) => {
      const data = {
        apiVersion,
        kind: 'JobSet',
        metadata: { name: 'foreign', namespace: 'ml' },
        spec: { collisionProbe: COLLISION_PROBE },
      }
      const html = renderKind('jobsets', data, 'ml')

      expect(html).toContain(COLLISION_PROBE)
      expect(html).not.toContain('JobSet status')
      expect(getResourceStatus('jobsets', data)).toBeNull()
    },
  )

  it('JobSet distinguishes observed inactivity from active child Jobs', () => {
    const fresh = getResourceStatus('jobsets', {
      apiVersion: 'jobset.x-k8s.io/v1alpha2',
      kind: 'JobSet',
      status: { replicatedJobsStatus: [{ name: 'w', active: 0, ready: 0 }] },
    })
    const live = getResourceStatus('jobsets', {
      apiVersion: 'jobset.x-k8s.io/v1alpha2',
      kind: 'JobSet',
      status: { replicatedJobsStatus: [{ name: 'w', active: 1, ready: 1 }] },
    })
    expect(fresh?.text).toBe('Pending')
    expect(live?.text).toBe('Active')
  })

  it('keeps a wrong-kind object generic even at the supported JobSet API version', () => {
    const data = {
      apiVersion: 'jobset.x-k8s.io/v1alpha2',
      kind: 'OtherSet',
      metadata: { name: 'collision', namespace: 'ml' },
      spec: { collisionProbe: COLLISION_PROBE },
    }
    const html = renderKind('jobsets', data, 'ml')

    expect(html).toContain(COLLISION_PROBE)
    expect(html).not.toContain('JobSet status')
    expect(getResourceStatus('jobsets', data)).toBeNull()
  })

  it('InferencePool with only an empty-parentRef default entry reads Not referenced', () => {
    const pool = getResourceStatus('inferencepools', {
      apiVersion: 'inference.networking.x-k8s.io/v1alpha2',
      status: { parent: [{ parentRef: {}, conditions: [{ type: 'Accepted', status: 'Unknown' }] }] },
    })
    expect(pool?.text).toBe('Not referenced')
  })
})

describe('Kueue Workload detail dispatch', () => {
  it.each(['kueue.x-k8s.io/v1beta1', 'kueue.x-k8s.io/v1beta2'])('renders %s with curated admission detail', (apiVersion) => {
    expect(renderKind('workloads', { apiVersion, kind: 'Workload', spec: { podSets: [] } })).toContain('No PodSets declared')
  })
  it.each(['example.com/v1', 'fake.kueue.x-k8s.io/v1', undefined])('leaves %s generic', (apiVersion) => {
    const data = { apiVersion, kind: 'Workload', spec: { uniqueForeignField: 'visible' } }
    const html = renderKind('workloads', data)
    expect(html).not.toContain('No PodSets declared')
    expect(html).toContain('visible')
    expect(getResourceStatus('workloads', data)).toBeNull()
  })
})

describe('Kueue queue detail dispatch', () => {
  it.each(['localqueues', 'clusterqueues'])('curates supported %s and preserves foreign and future versions', (kind) => {
    for (const version of ['v1beta1', 'v1beta2']) {
      expect(renderKind(kind, { apiVersion: `kueue.x-k8s.io/${version}`, spec: {} })).toContain('Reported by controller')
    }
    for (const apiVersion of ['example.com/v1', 'fake.kueue.x-k8s.io/v1', 'kueue.x-k8s.io/v99']) {
      const html = renderKind(kind, { apiVersion, spec: { foreignField: 'preserved-value' } })
      expect(html).not.toContain('Reported by controller')
      expect(html).toContain('preserved-value')
    }
  })
})

describe('Kueue provisioning detail identity', () => {
  it('dispatches supported versions only, preserving foreign same-kind generic rendering', () => {
    for (const [kind, group, versions, title] of [
      ['admissionchecks', 'kueue.x-k8s.io', ['v1beta1', 'v1beta2'], 'Check Controller'],
      ['provisioningrequests', 'autoscaling.x-k8s.io', ['v1beta1', 'v1'], 'Requested Pod Sets'],
    ] as const) {
      for (const version of versions) {
        const html = renderKind(kind, { apiVersion: `${group}/${version}`, spec: { controllerName: 'test-controller', provisioningClassName: 'test-class' } })
        expect(html).toContain(title)
        expect(html).not.toContain('This resource type doesn')
        expect(html).not.toContain('Configuration')
      }
      expect(renderKind(kind, { apiVersion: 'foreign.io/v1', spec: {} })).not.toContain(title)
      expect(renderKind(kind, { apiVersion: `${group}/v99`, spec: {} })).not.toContain(title)
    }
  })
})

describe('RayService native detail identity', () => {
  it('renders the exact supported version once and leaves foreign/future resources generic', () => {
    const data = { apiVersion: 'ray.io/v1', kind: 'RayService', spec: { customField: 'preserved-value' } }
    const html = renderKind('rayservices', data)
    expect(html).toContain('Serving and Rollout')
    expect(html).not.toContain('preserved-value')
    expect(html).not.toContain('No specialized view')
    for (const apiVersion of ['foreign.io/v1', 'fake.ray.io/v1', 'ray.io/v99', 'ray.io/v1alpha1']) {
      const foreign = { ...data, apiVersion }
      expect(renderKind('rayservices', foreign)).not.toContain('Serving and Rollout')
      expect(renderKind('rayservices', foreign)).toContain('preserved-value')
      expect(getResourceStatus('rayservices', foreign)).toBeNull()
    }
  })
})

it('uses native RayCluster detail only for ray.io/v1', () => {
  for (const apiVersion of ['ray.io/v1', 'foreign.io/v1', 'ray.io/v9']) {
    const html = renderKind('rayclusters', { apiVersion, kind: 'RayCluster', metadata: { name: 'cluster', namespace: 'ml' }, spec: { rayVersion: '2.55.0' } }, 'ml')
    expect(html.includes('Runtime Health')).toBe(apiVersion === 'ray.io/v1')
    if (apiVersion !== 'ray.io/v1') expect(html).toContain('2.55.0')
  }
})

it('uses RayJob native detail only for the supported exact API', () => {
  for (const apiVersion of ['ray.io/v1', 'foreign.io/v1', 'ray.io/v99', 'ray.io/v1alpha1']) {
    const data = { apiVersion, kind: 'RayJob', metadata: { name: 'train', namespace: 'ml' }, spec: { customField: 'native-fallback' } }
    const html = renderKind('rayjobs', data, 'ml')
    expect(html.includes('RayJob execution')).toBe(apiVersion === 'ray.io/v1')
    if (apiVersion !== 'ray.io/v1') { expect(html).toContain('native-fallback'); expect(getResourceStatus('rayjobs', data)).toBeNull() }
  }
})

describe('API group identity', () => {
  it.each([
    ['applications', 'app.k8s.io/v1beta1', 'Application'],
    ['applications', 'notargoproj.io/v1alpha1', 'Application'],
    ['services', 'vendor.serving.knative.dev/v1', 'Service'],
    ['ingresses', 'vendor.networking.internal.knative.dev/v1alpha1', 'Ingress'],
    ['certificates', 'vendor.networking.internal.knative.dev/v1alpha1', 'Certificate'],
    ['gateways', 'vendor.networking.istio.io/v1', 'Gateway'],
  ])('keeps %s in %s generic', (plural, apiVersion, kind) => {
    const data = { apiVersion, kind, metadata: { name: 'foreign', namespace: 'test' }, spec: { vendorSetting: 'custom-value' }, status: { phase: 'VendorReady' } }
    expect(renderKind(plural, data, 'test')).toContain('custom-value')
    expect(getResourceStatus(plural, data)?.text).toBe('VendorReady')
  })

  it('retains Argo CD status for its exact Application group', () => {
    const data = { apiVersion: 'argoproj.io/v1alpha1', kind: 'Application', metadata: { name: 'real' }, status: { sync: { status: 'Synced' }, health: { status: 'Healthy' } } }
    expect(renderKind('applications', data)).toContain('Synced')
    expect(getResourceStatus('applications', data)?.text).toBe('Healthy')
  })

  it('retains Knative Service status and core Service presentation', () => {
    expect(getResourceStatus('services', { apiVersion: 'serving.knative.dev/v1', status: { conditions: [{ type: 'Ready', status: 'True' }] } })?.text).toBe('Ready')
    expect(renderKind('services', { apiVersion: 'v1', metadata: { name: 'core' }, spec: { type: 'ClusterIP', clusterIP: '10.0.0.1' } })).toContain('10.0.0.1')
  })
})

describe('Flux kind collisions', () => {
  it.each([
    ['gitrepositories', 'source.toolkit.fluxcd.io'],
    ['ocirepositories', 'source.toolkit.fluxcd.io'],
    ['helmrepositories', 'source.toolkit.fluxcd.io'],
    ['kustomizations', 'kustomize.toolkit.fluxcd.io'],
    ['helmreleases', 'helm.toolkit.fluxcd.io'],
    ['alerts', 'notification.toolkit.fluxcd.io'],
  ])('keeps foreign %s generic and preserves its real Flux renderer', (kind, group) => {
    const resource = {
      apiVersion: `${group}/v1`, metadata: { name: 'example', namespace: 'test' },
      spec: { vendorSetting: 'custom-value' }, status: { phase: 'VendorReady' },
    }
    expect(renderKind(kind, resource, 'test')).not.toContain('custom-value')
    expect(getResourceStatus(kind, resource)?.text).not.toBe('VendorReady')
    for (const apiVersion of ['vendor.io/v1', `foreign.${group}/v1`, 'argoproj.io/v1alpha1']) {
      const foreign = { ...resource, apiVersion }
      expect(renderKind(kind, foreign, 'test')).toContain('custom-value')
      expect(getResourceStatus(kind, foreign)?.text).toBe('VendorReady')
    }
  })
})

describe('Strimzi KafkaConnector exact group', () => {
  const data = {apiVersion: 'kafka.strimzi.io/v1', kind: 'KafkaConnector', metadata: {name:'connector',generation:1}, spec: {class:'Example'}, status:{observedGeneration:1,conditions:[{type:'Ready',status:'True'}],connectorStatus:{connector:{state:'RUNNING'},tasks:[{id:0,state:'FAILED'}]}}}
  it('shows failed tasks despite Ready=True', () => {
    expect(getResourceStatus('kafkaconnectors', data)?.text).toBe('Tasks failed')
    expect(renderKind('kafkaconnectors', data)).toContain('Reported Runtime')
  })
  it('leaves unrelated and lookalike groups generic', () => {
    for (const apiVersion of ['other.io/v1', 'fake.kafka.strimzi.io/v1']) {
      const other = {...data,apiVersion}
      expect(getResourceStatus('kafkaconnectors',other)?.text).not.toBe('Tasks failed')
      expect(renderKind('kafkaconnectors',other)).not.toContain('Reported Runtime')
    }
  })
})

describe('Strimzi Kafka and KafkaNodePool exact group', () => {
  const kafka = {apiVersion: 'kafka.strimzi.io/v1', kind: 'Kafka', metadata: {name:'main',generation:1}, spec: {kafka: {version:'4.0.0'}}, status:{observedGeneration:1,conditions:[{type:'NotReady',status:'True'}]}}
  const pool = {apiVersion: 'kafka.strimzi.io/v1', kind: 'KafkaNodePool', metadata: {name:'brokers',generation:1}, spec: {replicas:3}, status:{observedGeneration:1,conditions:[{type:'Warning',status:'True',reason:'KafkaStorage'}]}}
  it('renders curated drawers and Strimzi status', () => {
    expect(getResourceStatus('kafkas', kafka)?.text).toBe('Not ready')
    expect(renderKind('kafkas', kafka)).toContain('Kafka Cluster')
    expect(getResourceStatus('kafkanodepools', pool)?.text).toBe('Warnings')
    expect(renderKind('kafkanodepools', pool)).toContain('Node IDs')
  })
  it('leaves unrelated and lookalike groups generic', () => {
    for (const apiVersion of ['other.io/v1', 'fake.kafka.strimzi.io/v1']) {
      for (const [kind, data, marker, curated] of [['kafkas', kafka, 'Kafka Cluster', 'Not ready'], ['kafkanodepools', pool, 'Node IDs', 'Warnings']] as const) {
        const other = {...data, apiVersion}
        expect(getResourceStatus(kind, data)?.text).toBe(curated)
        expect(getResourceStatus(kind, other)?.text).not.toBe(curated)
        expect(renderKind(kind, other)).not.toContain(marker)
      }
    }
  })
})

describe('MetalLB exact group', () => {
  const pool = {apiVersion: 'metallb.io/v1beta1', kind: 'IPAddressPool', metadata: {name: 'public', namespace: 'metallb-system'}, spec: {addresses: ['172.18.255.200-172.18.255.201']}, status: {assignedIPv4: 2, availableIPv4: 0, assignedIPv6: 0, availableIPv6: 0}}
  const l2 = {apiVersion: 'metallb.io/v1beta1', kind: 'L2Advertisement', metadata: {name: 'l2', namespace: 'metallb-system'}, spec: {ipAddressPools: ['public']}}
  const bgpAdv = {apiVersion: 'metallb.io/v1beta1', kind: 'BGPAdvertisement', metadata: {name: 'bgp', namespace: 'metallb-system'}, spec: {peers: ['router']}}
  const peer = {apiVersion: 'metallb.io/v1beta2', kind: 'BGPPeer', metadata: {name: 'router', namespace: 'metallb-system'}, spec: {myASN: 64500, peerASN: 64501, peerAddress: '172.18.0.5', password: 's3cret-md5'}}
  const state = {apiVersion: 'metallb.io/v1beta1', kind: 'ConfigurationState', metadata: {name: 'controller', namespace: 'metallb-system', labels: {'metallb.io/component-type': 'controller'}}, status: {result: 'Invalid', errorSummary: 'invalid pool'}}
  it('renders curated drawers and statuses', () => {
    expect(getResourceStatus('ipaddresspools', pool)?.text).toBe('Exhausted')
    expect(renderKind('ipaddresspools', pool, 'metallb-system')).toContain('Auto assign')
    expect(getResourceStatus('l2advertisements', l2)).toBeNull()
    expect(renderKind('l2advertisements', l2, 'metallb-system')).toContain('IP address pools')
    expect(getResourceStatus('bgpadvertisements', bgpAdv)).toBeNull()
    expect(renderKind('bgpadvertisements', bgpAdv, 'metallb-system')).toContain('Aggregation length')
    expect(getResourceStatus('bgppeers', peer)).toBeNull()
    const peerHtml = renderKind('bgppeers', peer, 'metallb-system')
    expect(peerHtml).toContain('Peer ASN')
    expect(peerHtml).toContain('Set inline (not shown)')
    expect(peerHtml).not.toContain('s3cret-md5')
    expect(getResourceStatus('configurationstates', state)?.text).toBe('Invalid')
    expect(renderKind('configurationstates', state, 'metallb-system')).toContain('invalid pool')
  })
  it('leaves Calico BGPPeers and lookalike groups generic', () => {
    const calicoPeer = {apiVersion: 'crd.projectcalico.org/v1', kind: 'BGPPeer', metadata: {name: 'router'}, spec: {peerIP: '10.0.0.1', asNumber: 64512}}
    // A marker only the curated MetalLB peer shows: the generic renderer also prints fields like myASN as "My ASN".
    expect(renderKind('bgppeers', peer)).toContain('179 (default)')
    expect(renderKind('bgppeers', calicoPeer)).not.toContain('179 (default)')
    expect(renderKind('bgppeers', {...calicoPeer, apiVersion: 'projectcalico.org/v3'})).not.toContain('179 (default)')
    for (const apiVersion of ['fake.metallb.io/v1beta1', 'metallb.io.example.com/v1']) {
      for (const [kind, data, marker] of [['ipaddresspools', pool, 'Auto assign'], ['l2advertisements', l2, 'IP address pools'], ['bgpadvertisements', bgpAdv, 'Aggregation length'], ['bgppeers', peer, '179 (default)'], ['configurationstates', state, 'Other failures leave the result Valid']] as const) {
        expect(renderKind(kind, {...data, apiVersion})).not.toContain(marker)
      }
      expect(getResourceStatus('ipaddresspools', {...pool, apiVersion})?.text).not.toBe('Exhausted')
    }
  })
})

describe('Rook Ceph exact group', () => {
  const cluster = {apiVersion: 'ceph.rook.io/v1', kind: 'CephCluster', metadata: {name: 'rook-ceph', namespace: 'rook-ceph'}, spec: {mon: {count: 3}}, status: {phase: 'Progressing', message: 'failed to start ceph monitors', conditions: [{type: 'Progressing', status: 'False'}]}}
  const pool = {apiVersion: 'ceph.rook.io/v1', kind: 'CephBlockPool', metadata: {name: 'replicapool', namespace: 'rook-ceph'}, spec: {failureDomain: 'host', replicated: {size: 3}}, status: {phase: 'Failure', message: 'Failed to create the block pool.'}}
  it('renders curated drawers and Rook status', () => {
    expect(getResourceStatus('cephclusters', cluster)?.text).toBe('Reconcile failed')
    expect(renderKind('cephclusters', cluster, 'rook-ceph')).toContain('Ceph Health')
    expect(getResourceStatus('cephblockpools', pool)?.text).toBe('Failure')
    expect(renderKind('cephblockpools', pool, 'rook-ceph')).toContain('Data Protection')
  })
  it('leaves lookalike groups generic', () => {
    for (const apiVersion of ['fake.ceph.rook.io/v1', 'ceph.example.com/v1']) {
      expect(renderKind('cephclusters', {...cluster, apiVersion})).not.toContain('Ceph Health')
      expect(renderKind('cephblockpools', {...pool, apiVersion})).not.toContain('Data Protection')
      expect(getResourceStatus('cephclusters', {...cluster, apiVersion})?.text).not.toBe('Reconcile failed')
    }
  })
})

describe('CSI VolumeSnapshot exact group', () => {
  const snapshot = {apiVersion: 'snapshot.storage.k8s.io/v1', kind: 'VolumeSnapshot', metadata: {name: 'data-snap', namespace: 'demo'}, spec: {source: {persistentVolumeClaimName: 'data'}}, status: {error: {message: 'class not found'}}}
  const content = {apiVersion: 'snapshot.storage.k8s.io/v1', kind: 'VolumeSnapshotContent', metadata: {name: 'snapcontent-1'}, spec: {driver: 'hostpath.csi.k8s.io', deletionPolicy: 'Retain', source: {volumeHandle: 'v'}, volumeSnapshotRef: {name: 'data-snap', namespace: 'demo', uid: 'u'}}, status: {readyToUse: true}}
  const snapshotClass = {apiVersion: 'snapshot.storage.k8s.io/v1', kind: 'VolumeSnapshotClass', metadata: {name: 'csi'}, driver: 'hostpath.csi.k8s.io', deletionPolicy: 'Delete'}
  it('renders curated drawers and snapshot status', () => {
    expect(getResourceStatus('volumesnapshots', snapshot)?.text).toBe('Error')
    expect(renderKind('volumesnapshots', snapshot, 'demo')).toContain('Source PVC')
    expect(getResourceStatus('volumesnapshotcontents', content)?.text).toBe('Ready')
    expect(renderKind('volumesnapshotcontents', content)).toContain('Deletion policy')
    expect(getResourceStatus('volumesnapshotclasses', snapshotClass)).toBeNull()
    expect(renderKind('volumesnapshotclasses', snapshotClass)).toContain('Default class')
  })
  it('leaves unrelated and lookalike groups generic', () => {
    for (const apiVersion of ['volumesnapshot.external-storage.k8s.io/v1', 'fake.snapshot.storage.k8s.io/v1']) {
      for (const [kind, data, marker] of [['volumesnapshots', snapshot, 'Source PVC'], ['volumesnapshotcontents', content, 'Deletion policy'], ['volumesnapshotclasses', snapshotClass, 'Default class']] as const) {
        const other = {...data, apiVersion}
        expect(renderKind(kind, other)).not.toContain(marker)
      }
      expect(getResourceStatus('volumesnapshots', {...snapshot, apiVersion})?.text).not.toBe('Error')
      expect(getResourceStatus('volumesnapshotcontents', {...content, apiVersion})?.text).not.toBe('Ready')
    }
  })
})

describe('VolumeAttachment exact group', () => {
  const attachment = {apiVersion: 'storage.k8s.io/v1', kind: 'VolumeAttachment', metadata: {name: 'csi-1'}, spec: {attacher: 'ebs.csi.aws.com', nodeName: 'node-1', source: {persistentVolumeName: 'pv-1'}}, status: {attached: true}}
  it('renders the Kubernetes kind and its status', () => {
    expect(getResourceStatus('volumeattachments', attachment)?.text).toBe('Attached')
    expect(renderKind('volumeattachments', attachment)).toContain('Attacher')
  })
  it('keeps the Longhorn kind of the same name on the generic view', () => {
    const longhorn = {apiVersion: 'longhorn.io/v1beta2', kind: 'VolumeAttachment', metadata: {name: 'pvc-1', namespace: 'longhorn-system'}, spec: {volume: 'longhorn-sentinel', attachmentTickets: {}}, status: {attached: true}}
    const html = renderKind('volumeattachments', longhorn, 'longhorn-system')
    expect(html).toContain('longhorn-sentinel')
    expect(html).not.toContain('Attacher')
    expect(getResourceStatus('volumeattachments', longhorn)?.text).not.toBe('Attached')
  })
})

it('keeps foreign customresourcedefinitions on generic renderer and status', () => {
  const data = { apiVersion: 'foreign.io/v1', kind: 'CustomResourceDefinition', metadata: { name: 'foreign' }, spec: { example: 'generic-sentinel' }, status: { conditions: [{ type: 'Established', status: 'True' }] } }
  const html = renderToString(<ResourceRendererDispatch resource={{ kind: 'customresourcedefinitions', name: 'foreign', namespace: '' }} data={data} onCopy={() => {}} copied={null} showCommonSections={false} />)
  expect(html).toContain('generic-sentinel')
  expect(html).not.toContain('Names &amp; conversion')
  expect(getGenericResourceStatus(data)).toEqual({ text: 'Established', tone: 'unknown' })
  expect(getResourceStatus('customresourcedefinitions', data)).toEqual({ text: 'Established', color: HEALTH_BADGE_COLORS.unknown })
})

it('gives Diagnose the CRD health the header badge shows', () => {
  const crd = (conditions: any[], extra: any = {}) => ({ apiVersion: 'apiextensions.k8s.io/v1', kind: 'CustomResourceDefinition', metadata: { name: 'widgets.example.io', ...extra }, status: { conditions } })
  expect(diagnoseHealthHint('customresourcedefinitions', crd([{ type: 'Established', status: 'True' }]))).toBe('healthy')
  expect(diagnoseHealthHint('customresourcedefinitions', crd([{ type: 'NamesAccepted', status: 'False', reason: 'ListKindConflict' }]))).toBe('problem')
  expect(diagnoseHealthHint('customresourcedefinitions', crd([{ type: 'Established', status: 'True' }], { deletionTimestamp: '2026-01-01T00:00:00Z' }))).toBe('problem')
  expect(diagnoseHealthHint('customresourcedefinitions', crd([]))).toBe('unknown')
})

describe('ListenerSet, BackendTLSPolicy and ReferenceGrant', () => {
  const GATEWAY_API = 'gateway.networking.k8s.io/v1'
  const kinds = [['listenersets', 'ListenerSet', 'Waiting for a Controller'], ['backendtlspolicies', 'BackendTLSPolicy', 'No Status Reported'], ['referencegrants', 'ReferenceGrant', 'has no status']]
  const render = (kind: string, data: any) => renderToString(
    <ResourceRendererDispatch resource={{ kind, namespace: 'default', name: 'x' }} data={data} onCopy={() => {}} copied={null} showCommonSections={false} />,
  )
  const object = (apiVersion: string, kind: string, status?: any) => ({ apiVersion, kind, metadata: { name: 'x', namespace: 'default' }, spec: { collisionProbe: COLLISION_PROBE }, status })

  it.each(kinds)('gives %s its own page, and a foreign CRD of the same name the generic one', (plural, kind, own) => {
    expect(render(plural, object(GATEWAY_API, kind))).toContain(own)
    const foreign = render(plural, object('example.io/v1', kind))
    expect(foreign).toContain(COLLISION_PROBE)
    expect(foreign).not.toContain(own)
  })

  it('keeps the generic page for a v1alpha2 BackendTLSPolicy, whose fields have other names', () => {
    const page = render('backendtlspolicies', object('gateway.networking.k8s.io/v1alpha2', 'BackendTLSPolicy'))
    expect(page).toContain(COLLISION_PROBE)
    expect(page).not.toContain('No Status Reported')
  })

  it('tells Diagnose about a refused set and a rejected policy', () => {
    const refused = { type: 'Accepted', status: 'False', reason: 'NotAllowed' }
    expect(diagnoseHealthHint('listenersets', object(GATEWAY_API, 'ListenerSet', { conditions: [refused] }))).toBe('problem')
    expect(diagnoseHealthHint('backendtlspolicies', object(GATEWAY_API, 'BackendTLSPolicy', { ancestors: [{ ancestorRef: { name: 'gw' }, conditions: [refused] }] }))).toBe('problem')
    expect(diagnoseHealthHint('listenersets', object(GATEWAY_API, 'ListenerSet'))).toBe('unknown')
    expect(getResourceStatus('referencegrants', object(GATEWAY_API, 'ReferenceGrant'))).toBeNull()
  })
})

describe('Gateway API route plural collision', () => {
  const routeData = (apiVersion: string, kind: string) => ({
    apiVersion,
    kind,
    metadata: { name: 'shop', namespace: 'default' },
    spec: { parentRefs: [{ name: 'main-gw' }], hostnames: ['shop.example.com'], collisionProbe: COLLISION_PROBE },
    status: {},
  })
  const render = (kind: string, data: any) => {
    const reads: string[] = []
    const overrides: RendererOverrides = {
      HTTPRouteRenderer: ({ data }) => {
        reads.push(data.metadata.name)
        return <span>gateway-lookup-override</span>
      },
    }
    const html = renderToString(
      <ResourceRendererDispatch
        resource={{ kind, namespace: 'default', name: 'shop' }}
        data={data}
        onCopy={() => {}}
        copied={null}
        rendererOverrides={overrides}
        showCommonSections={false}
      />,
    )
    return { html, reads }
  }

  it('gives a foreign httproutes resource the generic renderer, with no Gateway lookups or host buttons', () => {
    const { html, reads } = render('httproutes', routeData('routes.example.io/v1', 'HTTPRoute'))
    expect(reads).toEqual([])
    expect(html).toContain(COLLISION_PROBE)
    expect(html).not.toContain('aria-label="Copy')
  })

  it('gives a foreign grpcroutes resource the generic renderer, with no Copy button', () => {
    const { html } = render('grpcroutes', routeData('routes.example.io/v1', 'GRPCRoute'))
    expect(html).toContain(COLLISION_PROBE)
    expect(html).not.toContain('aria-label="Copy')
  })

  it('keeps the Gateway API renderers for gateway.networking.k8s.io routes', () => {
    const http = render('httproutes', routeData('gateway.networking.k8s.io/v1', 'HTTPRoute'))
    expect(http.reads).toEqual(['shop'])
    const grpc = render('grpcroutes', routeData('gateway.networking.k8s.io/v1', 'GRPCRoute'))
    expect(grpc.html).toContain('aria-label="Copy hostname shop.example.com"')
  })

  it('reads no route status for a foreign httproutes or grpcroutes resource', () => {
    for (const kind of ['httproutes', 'grpcroutes']) {
      expect(getResourceStatus(kind, { apiVersion: 'routes.example.io/v1', status: {} })).toBeNull()
      expect(getResourceStatus(kind, { apiVersion: 'gateway.networking.k8s.io/v1', status: {} })).not.toBeNull()
    }
  })
})

describe('Traefik kind collisions', () => {
  const draw = (kind: string, apiVersion: string, overrides?: RendererOverrides) => renderToString(
    <ResourceRendererDispatch resource={{ kind, namespace: 'shop', name: 'x' }} rendererOverrides={overrides}
      data={{ apiVersion, kind: 'Middleware', metadata: { name: 'x', namespace: 'shop' }, spec: { collisionProbe: COLLISION_PROBE, routes: [] } }}
      onCopy={() => {}} copied={null} showCommonSections={false} />,
  ).replace(/<!-- -->/g, '')
  it('renders a foreign middlewares CRD generically', () => {
    expect(draw('middlewares', 'example.com/v1')).toContain(COLLISION_PROBE)
  })
  it('uses the Traefik renderer for the legacy traefik.containo.us group', () => {
    expect(draw('middlewares', 'traefik.containo.us/v1alpha1')).not.toContain(COLLISION_PROBE)
  })
  it('lets an override replace the IngressRoute renderer', () => {
    const html = draw('ingressroutes', 'traefik.io/v1alpha1', { TraefikIngressRouteRenderer: () => <div>override-probe</div> })
    expect(html).toContain('override-probe')
  })
})

describe('HelmChart kind collision (helm.cattle.io vs source.toolkit.fluxcd.io)', () => {
  const helmChart = (apiVersion: string) => ({
    apiVersion, kind: 'HelmChart', metadata: { name: 'traefik', namespace: 'kube-system' },
    spec: { chart: 'traefik', collisionProbe: COLLISION_PROBE },
    status: { jobName: 'helm-install-traefik', conditions: [{ type: 'JobCreated', status: 'True' }] },
  })
  const draw = (apiVersion: string) => renderToString(
    <ResourceRendererDispatch resource={{ kind: 'helmcharts', namespace: 'kube-system', name: 'traefik' }} data={helmChart(apiVersion)} onCopy={() => {}} copied={null} showCommonSections={false} />,
  ).replace(/<!-- -->/g, '')

  it('routes helm.cattle.io HelmChart to the k3s renderer', () => {
    const html = draw('helm.cattle.io/v1')
    expect(html).toContain('Install job')
    expect(html).not.toContain(COLLISION_PROBE)
    expect(getResourceStatus('helmcharts', helmChart('helm.cattle.io/v1'))?.text).toBe('Job created')
  })

  it('keeps a Flux HelmChart on the generic renderer and status', () => {
    const html = draw('source.toolkit.fluxcd.io/v1')
    expect(html).toContain(COLLISION_PROBE)
    expect(html).not.toContain('Install job')
    expect(getResourceStatus('helmcharts', helmChart('source.toolkit.fluxcd.io/v1'))?.text).not.toBe('Job created')
  })
})

describe('Longhorn kind collisions', () => {
  const nodeOverride: RendererOverrides = { NodeRenderer: () => <span>CORE-NODE-RENDERER</span> }
  const renderNode = (apiVersion: string | undefined) => renderToString(
    <ResourceRendererDispatch
      resource={{ kind: 'nodes', namespace: '', name: 'n1' }}
      data={{ apiVersion, kind: 'Node', metadata: { name: 'n1' }, spec: { collisionProbe: COLLISION_PROBE }, status: {} }}
      onCopy={() => {}}
      copied={null}
      showCommonSections={false}
      rendererOverrides={nodeOverride}
    />,
  )

  it('keeps the core Node renderer and status for a core Node', () => {
    expect(renderNode('v1')).toContain('CORE-NODE-RENDERER')
    expect(renderNode(undefined)).toContain('CORE-NODE-RENDERER')
    const ready = { apiVersion: 'v1', kind: 'Node', metadata: { name: 'n1' }, status: { conditions: [{ type: 'Ready', status: 'True' }] } }
    expect(getResourceStatus('nodes', ready)?.text).toBe('Ready')
  })

  it('gives a Longhorn Node neither the core Node renderer nor its status', () => {
    const html = renderNode('longhorn.io/v1beta2')
    expect(html).not.toContain('CORE-NODE-RENDERER')
    expect(html).toContain(COLLISION_PROBE)
    const lhNode = { apiVersion: 'longhorn.io/v1beta2', kind: 'Node', metadata: { name: 'n1' }, spec: { unschedulable: true }, status: { conditions: [{ type: 'Ready', status: 'True' }] } }
    const coreReading = getResourceStatus('nodes', { ...lhNode, apiVersion: 'v1' })?.text
    expect(getResourceStatus('nodes', lhNode)?.text).toBe(getGenericResourceStatus(lhNode)?.text)
    expect(getResourceStatus('nodes', lhNode)?.text).not.toBe(coreReading)
  })

  it('offers the metrics panel to a core Node only', () => {
    const renderWithMetrics = (apiVersion: string) => renderToString(
      <ResourceRendererDispatch
        resource={{ kind: 'nodes', namespace: '', name: 'n1' }}
        data={{ apiVersion, kind: 'Node', metadata: { name: 'n1' }, status: {} }}
        onCopy={() => {}}
        copied={null}
        rendererOverrides={nodeOverride}
        renderMetrics={() => <span>METRICS-PANEL</span>}
      />,
    )
    expect(renderWithMetrics('v1')).toContain('METRICS-PANEL')
    expect(renderWithMetrics('longhorn.io/v1beta2')).not.toContain('METRICS-PANEL')
  })

  it('renders a Longhorn Volume with its own drawer and status', () => {
    const volume = { apiVersion: 'longhorn.io/v1beta2', kind: 'Volume', metadata: { name: 'pvc-1', namespace: 'longhorn-system' }, spec: { size: '10737418240', numberOfReplicas: 3 }, status: { state: 'attached', robustness: 'degraded', currentNodeID: 'worker-1' } }
    const html = renderToString(
      <ResourceRendererDispatch resource={{ kind: 'volumes', namespace: 'longhorn-system', name: 'pvc-1' }} data={volume} onCopy={() => {}} copied={null} showCommonSections={false} />,
    )
    expect(html).toContain('Robustness')
    expect(getResourceStatus('volumes', volume)?.text).toBe('Degraded')
  })

  it('leaves another group\'s volumes kind generic', () => {
    expect(renderCollidingKind('volumes', 'storage.example.com/v1')).toContain(COLLISION_PROBE)
  })
})

describe('Plan kind collision (upgrade.cattle.io vs other plans CRDs)', () => {
  const planData = (apiVersion: string) => ({
    apiVersion, kind: 'Plan', metadata: { name: 'p', namespace: 'system-upgrade' },
    spec: { version: 'v1', collisionProbe: COLLISION_PROBE }, status: { conditions: [{ type: 'Complete', status: 'True' }] },
  })
  const draw = (apiVersion: string) => renderToString(
    <ResourceRendererDispatch resource={{ kind: 'plans', namespace: 'system-upgrade', name: 'p' }} data={planData(apiVersion)} onCopy={() => {}} copied={null} showCommonSections={false} />,
  ).replace(/<!-- -->/g, '')

  it('routes upgrade.cattle.io Plan to the Plan renderer and a foreign plans CRD to the generic one', () => {
    const ours = draw('upgrade.cattle.io/v1')
    expect(ours).toContain('Target')
    expect(ours).not.toContain(COLLISION_PROBE)
    expect(draw('example.com/v1')).toContain(COLLISION_PROBE)
  })

  it('gives a foreign plans CRD no Plan status', () => {
    // A Plan applying to a Node is in progress even when Complete=True is still set.
    const applying = (apiVersion: string) => ({ ...planData(apiVersion), status: { applying: ['n1'], conditions: [{ type: 'Complete', status: 'True' }] } })
    expect(getResourceStatus('plans', applying('upgrade.cattle.io/v1'))?.text).toBe('In progress')
    expect(getResourceStatus('plans', applying('example.com/v1'))?.text).not.toBe('In progress')
  })
})


describe('kagent collision handling', () => {
  const kagentAgent = {
    apiVersion: 'api.kagent.dev/v1alpha3',
    kind: 'Agent',
    metadata: { name: 'triage', namespace: 'agents', generation: 1 },
    spec: { template: { inline: { modelConfig: { name: 'gpt-4o' } } }, harnessRef: { name: 'default' } },
    status: {
      observedGeneration: 1,
      latestSuccessfulRevision: 'a1b2c3d4e5f6a1b2c3d4e5f6',
      conditions: [{ type: 'Ready', status: 'True', reason: 'Ready', observedGeneration: 1 }],
    },
  }

  it('renders kagent’s Agent with its own renderer and status', () => {
    const html = renderKind('agents', kagentAgent)
    expect(html).toContain('Conversation outcomes')
    expect(html).toContain('Not visible to Radar')
    expect(html).toContain('revision a1b2c3d4e5f6')
    expect(getResourceStatus('agents', kagentAgent)?.text).toBe('Ready')
  })

  it('keeps another group’s Agent generic', () => {
    const elastic = { apiVersion: 'agent.k8s.elastic.co/v1alpha1', kind: 'Agent', metadata: { name: 'fleet', namespace: 'elastic' }, spec: { mode: 'fleet' }, status: { health: 'green' } }
    const html = renderKind('agents', elastic)
    expect(html).toContain('Specification')
    expect(html).not.toContain('Conversation outcomes')
    expect(getResourceStatus('agents', elastic)?.text).not.toBe('Ready')
  })

  it('reads a kagent SandboxTemplate’s status and leaves Agent Sandbox’s alone', () => {
    const conditions = [{ type: 'Ready', status: 'False', reason: 'WorkerPoolNotFound', message: 'The referenced sandbox WorkerPool does not exist', observedGeneration: 1 }]
    const kagentTemplate = { apiVersion: 'api.kagent.dev/v1alpha3', kind: 'SandboxTemplate', metadata: { name: 'python', namespace: 'agents', generation: 1 }, spec: { substrate: { workerPoolRef: { name: 'pool' } } }, status: { observedGeneration: 1, conditions } }
    const sandboxTemplate = { ...kagentTemplate, apiVersion: 'extensions.agents.x-k8s.io/v1beta1' }
    expect(getResourceStatus('sandboxtemplates', kagentTemplate)?.text).toBe('Blocked')
    expect(getResourceStatus('sandboxtemplates', sandboxTemplate)?.text).toBe('WorkerPoolNotFound')
  })

  it('never renders a literal header value in a RemoteMCPServer’s generic drawer', () => {
    const html = renderKind('remotemcpservers', {
      apiVersion: 'api.kagent.dev/v1alpha3', kind: 'RemoteMCPServer', metadata: { name: 'github', namespace: 'agents' },
      spec: { url: 'https://mcp.example.com/', headersFrom: [{ name: 'X-Api-Key', value: 'literal-t0ken' }] },
    })
    expect(html).not.toContain('literal-t0ken')
  })
})

describe('KAI Scheduler vs Volcano collision handling', () => {
  it('renders KAI Queue (scheduling.run.ai/v2) with KaiQueueRenderer and Volcano Queue with GenericRenderer', () => {
    const kaiQueue = {
      apiVersion: 'scheduling.run.ai/v2',
      kind: 'Queue',
      metadata: { name: 'team-a' },
      spec: { parentQueue: 'default', priority: 100, resources: { gpu: { quota: 4, limit: 8 } } },
      status: { allocated: { 'nvidia.com/gpu': '2' } },
    }
    const kaiHtml = renderKind('queues', kaiQueue)
    expect(kaiHtml).toContain('Quota &amp; Limits')
    expect(kaiHtml).toContain('Deserved Quota')

    const volcanoQueue = {
      apiVersion: 'scheduling.volcano.sh/v1beta1',
      kind: 'Queue',
      metadata: { name: 'volcano-default' },
      spec: { weight: 1, reclaimable: true },
      status: { state: 'Open' },
    }
    const volHtml = renderKind('queues', volcanoQueue)
    expect(volHtml).not.toContain('Deserved Quota')
    expect(volHtml).toContain('Specification')
    expect(volHtml).toContain('Reclaimable')
  })

  it('renders KAI PodGroup (scheduling.run.ai/v2alpha2) with KaiPodGroupRenderer and Volcano PodGroup with GenericRenderer', () => {
    const kaiPG = {
      apiVersion: 'scheduling.run.ai/v2alpha2',
      kind: 'PodGroup',
      metadata: { name: 'pg-train', namespace: 'ml' },
      spec: { queue: 'team-a', minMember: 2, priorityClassName: 'train' },
      status: { phase: 'Running' },
    }
    const kaiHtml = renderKind('podgroups', kaiPG)
    expect(kaiHtml).toContain('Min Members')
    expect(kaiHtml).toContain('Priority Class')
    expect(kaiHtml).toContain('team-a')

    const volcanoPG = {
      apiVersion: 'scheduling.volcano.sh/v1beta1',
      kind: 'PodGroup',
      metadata: { name: 'volcano-pg', namespace: 'ml' },
      spec: { minMember: 2, queue: 'default' },
      status: { phase: 'Running' },
    }
    const volHtml = renderKind('podgroups', volcanoPG)
    expect(volHtml).not.toContain('Priority Class')
    expect(volHtml).toContain('Specification')
  })
})

describe('GAIE InferencePool/InferenceObjective and LeaderWorkerSet collision handling', () => {
  it('renders native drawers for exact GAIE/llm-d/LWS groups and keeps foreign CRDs generic', () => {
    const pool = {
      apiVersion: 'inference.networking.k8s.io/v1',
      kind: 'InferencePool',
      metadata: { name: 'llama-pool', namespace: 'serving' },
      spec: { targetPorts: [{ number: 8000 }], endpointPickerRef: { name: 'llama-epp' } },
    }
    expect(renderKind('inferencepools', pool)).toContain('Inference Pool')
    const foreignPool = { ...pool, apiVersion: 'example.com/v1' }
    const foreignPoolHtml = renderKind('inferencepools', foreignPool)
    expect(foreignPoolHtml).not.toContain('Inference Pool')
    expect(foreignPoolHtml).toContain('Specification')

    const obj = {
      apiVersion: 'llm-d.ai/v1alpha2',
      kind: 'InferenceObjective',
      metadata: { name: 'chat', namespace: 'serving' },
      spec: { poolRef: { name: 'llama-pool' }, priority: 5 },
    }
    expect(renderKind('inferenceobjectives', obj)).toContain('Inference Objective')
    const foreignObj = { ...obj, apiVersion: 'example.com/v1' }
    expect(renderKind('inferenceobjectives', foreignObj)).not.toContain('Inference Objective')
    expect(renderKind('inferenceobjectives', foreignObj)).toContain('Specification')

    const lws = {
      apiVersion: 'leaderworkerset.x-k8s.io/v1',
      kind: 'LeaderWorkerSet',
      metadata: { name: 'vllm-dist', namespace: 'serving' },
      spec: { replicas: 2, leaderWorkerTemplate: { size: 4 } },
    }
    expect(renderKind('leaderworkersets', lws)).toContain('Ready Groups')
    const foreignLws = { ...lws, apiVersion: 'example.com/v1' }
    expect(renderKind('leaderworkersets', foreignLws)).not.toContain('Ready Groups')
    expect(renderKind('leaderworkersets', foreignLws)).toContain('Specification')
  })
})

describe('Agentgateway, NVIDIA Dynamo, and KubeAI collision & redaction handling', () => {
  it('routes agentgateway.dev/v1alpha1 to native safe drawers and keeps foreign CRDs generic', () => {
    const agw = {
      apiVersion: 'agentgateway.dev/v1alpha1',
      kind: 'AgentgatewayBackend',
      metadata: { name: 'openai', namespace: 'gateway' },
      spec: { ai: { provider: { openai: { model: 'gpt-4o' } } }, policies: { auth: { key: 'agw-secret-999' } } },
    }
    const html = renderKind('agentgatewaybackends', agw)
    expect(html).toContain('Agentgateway Backend')
    expect(html).not.toContain('agw-secret-999')

    const foreign = { ...agw, apiVersion: 'example.com/v1' }
    const foreignHtml = renderKind('agentgatewaybackends', foreign)
    expect(foreignHtml).not.toContain('Agentgateway Backend')
    expect(foreignHtml).toContain('Specification')
  })

  it('routes Dynamo and KubeAI Model by exact group/version and keeps foreign models generic', () => {
    const dgd = {
      apiVersion: 'nvidia.com/v1beta1',
      kind: 'DynamoGraphDeployment',
      metadata: { name: 'llama', namespace: 'serving' },
      spec: { backendFramework: 'vllm' },
      status: { state: 'successful' },
    }
    expect(renderKind('dynamographdeployments', dgd)).toContain('Dynamo Graph Deployment')
    expect(getResourceStatus('dynamographdeployments', dgd)?.text).toBe('successful')

    const kubeaiModel = {
      apiVersion: 'kubeai.org/v1',
      kind: 'Model',
      metadata: { name: 'gemma', namespace: 'serving' },
      spec: { engine: 'VLLM', url: 'hf://google/gemma' },
      status: { replicas: { all: 0, ready: 0 } },
    }
    expect(renderKind('models', kubeaiModel)).toContain('KubeAI Model')
    expect(getResourceStatus('models', kubeaiModel)?.text).toBe('Scaled to zero')

    const foreignModel = {
      apiVersion: 'ml.example.com/v1',
      kind: 'Model',
      metadata: { name: 'custom-model', namespace: 'serving' },
      spec: { flavor: 'onnx' },
    }
    const foreignHtml = renderKind('models', foreignModel)
    expect(foreignHtml).not.toContain('KubeAI Model')
    expect(foreignHtml).toContain('Specification')
  })
})

// Stage, Promotion and Warehouse are common kind names (Tekton and CI tools ship
// their own), so every Kargo branch is gated on the exact kargo.akuity.io group.
describe('Kargo dispatch', () => {
  it('renders the Kargo drawers and status for kargo.akuity.io', () => {
    expect(renderKind('stages', kargoFixtures.uatStage, 'kargo-demo')).toContain('Verification of the current Freight failed')
    expect(renderKind('promotions', kargoFixtures.erroredPromotion, 'kargo-demo')).toContain('Kargo could not run step 6')
    expect(renderKind('freights', kargoFixtures.newFreight, 'kargo-demo')).toContain('illocutionary-skunk')
    expect(renderKind('warehouses', kargoFixtures.warehouse, 'kargo-demo')).toContain('Picks ^1.29.0')
    expect(getResourceStatus('stages', kargoFixtures.testStage)).toMatchObject({ text: 'Promotion errored', level: 'unhealthy' })
    expect(getResourceStatus('promotions', kargoFixtures.erroredPromotion)).toMatchObject({ text: 'Errored', level: 'unhealthy' })
    expect(getResourceStatus('warehouses', kargoFixtures.warehouse)).toMatchObject({ text: 'Ready', level: 'healthy' })
    expect(getResourceStatus('freights', kargoFixtures.newFreight)).toBeNull()
    expect(diagnoseHealthHint('stages', kargoFixtures.uatStage)).toBe('problem')
  })

  it.each(['stages', 'freights', 'promotions', 'warehouses'])('gives a foreign %s CRD the generic drawer and status', kind => {
    const data = {
      apiVersion: 'example.com/v1',
      kind: 'Foreign',
      metadata: { name: 'foreign', namespace: 'default' },
      spec: { collisionProbe: COLLISION_PROBE },
      status: { phase: 'Running' },
    }
    const html = renderKind(kind, data)
    expect(html).toContain(COLLISION_PROBE)
    expect(html).not.toContain('Current Freight')
    expect(html).not.toContain('Subscriptions')
    expect(html).not.toContain('As Kargo records them')
    expect(getResourceStatus(kind, data)).toMatchObject({ text: 'Running' })
  })

  it('does not claim a group that merely contains kargo.akuity.io', () => {
    const data = { ...kargoFixtures.uatStage, apiVersion: 'mirror.kargo.akuity.io/v1alpha1', spec: { ...kargoFixtures.uatStage.spec, collisionProbe: COLLISION_PROBE } }
    const html = renderKind('stages', data)
    expect(html).toContain(COLLISION_PROBE)
    expect(html).not.toContain('Current Freight')
  })
})
