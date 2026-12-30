import { describe, expect, it } from 'vitest'
import { renderToString, renderToStaticMarkup } from 'react-dom/server'
import { NodeRenderer } from './NodeRenderer'
import type { ResourceReadCoverage } from '../../../types/resource-coverage'

const node = {
  metadata: { name: 'kind-worker', labels: {} },
  spec: {},
  status: {
    nodeInfo: {
      osImage: 'Container-Optimized OS',
      architecture: 'amd64',
      kernelVersion: '6.1.0',
      containerRuntimeVersion: 'containerd://1.7',
      kubeletVersion: 'v1.33.0',
      kubeProxyVersion: 'v1.33.0',
    },
    capacity: { cpu: '4', memory: '8Gi', pods: '110' },
    allocatable: { cpu: '4', memory: '7Gi', pods: '110' },
    conditions: [],
  },
}

describe('NodeRenderer metrics', () => {
  it('renders a calm unavailable state when metrics-server is absent', () => {
    const html = renderToString(
      <NodeRenderer
        data={node}
        metricsUnavailable
        metricsHistory={{
          dataPoints: [],
          metricsUnavailableReason: 'the server could not find the requested resource',
        }}
      />,
    )

    expect(html).toContain('Resource Usage')
    expect(html).toContain('Metrics unavailable')
    expect(html).toContain('Radar cannot read metrics.k8s.io')
    expect(html).toContain('Metrics error details')
    expect(html).not.toContain('Install or repair metrics-server and its APIService')
    expect(html).not.toContain('Metrics collection error')
    expect(html).not.toContain('Collecting metrics data')
  })

  it('does not let stale live metrics hide an unavailable state', () => {
    const html = renderToString(
      <NodeRenderer
        data={node}
        metricsUnavailable
        metrics={{ usage: { cpu: '100m', memory: '256Mi' }, timestamp: '2026-06-30T00:00:00Z' }}
      />,
    )

    expect(html).toContain('Metrics unavailable')
    expect(html).not.toContain('100m')
    expect(html).not.toContain('Last updated')
  })

  it('keeps buffered historical charts visible under an unavailable notice', () => {
    const html = renderToString(
      <NodeRenderer
        data={node}
        metricsUnavailable
        metricsHistory={{
          dataPoints: [{ timestamp: '2026-06-30T00:00:00Z', cpu: 100000000, memory: 268435456 }],
        }}
      />,
    )

    expect(html).toContain('Metrics unavailable')
    expect(html).toContain('CPU')
    expect(html).toContain('Memory')
    expect(html).not.toContain('Last updated')
  })

  it('keeps non-absence collection errors visible', () => {
    const html = renderToString(
      <NodeRenderer
        data={node}
        metricsHistory={{ dataPoints: [], collectionError: 'forbidden: no access to nodes' }}
      />,
    )

    expect(html).toContain('Metrics collection error')
    expect(html).toContain('forbidden: no access to nodes')
  })

  it('warns about non-absence collection errors even when historical samples exist', () => {
    const html = renderToString(
      <NodeRenderer
        data={node}
        metricsHistory={{
          collectionError: 'forbidden: no access to nodes',
          dataPoints: [{ timestamp: '2026-06-30T00:00:00Z', cpu: 100000000, memory: 268435456 }],
        }}
      />,
    )

    expect(html).toContain('Metrics collection error')
    expect(html).toContain('forbidden: no access to nodes')
    expect(html).toContain('CPU')
  })
})

describe('NodeRenderer removal advice', () => {
  const removal = {
    ...node,
    spec: { unschedulable: true, taints: [{ key: 'ToBeDeletedByClusterAutoscaler', value: String(Math.floor(Date.now() / 1000) - 60), effect: 'NoSchedule' }] },
    status: { ...node.status, conditions: [{ type: 'Ready', status: 'Unknown', lastTransitionTime: new Date(Date.now() - 1000).toISOString(), message: 'Kubelet stopped posting' }] },
  }
  it('does not give an autoscaler removal an error or uncordon advice', () => {
    const html = renderToStaticMarkup(<NodeRenderer data={removal} />)
    expect(html).toContain('Removing (cluster autoscaler)')
    expect(html).not.toContain('Issues Detected')
    expect(html).not.toContain('Uncordon')
    expect(html).toContain('Pod and disruption-budget checks are not available')
  })
  it.each([
    ['UnschedulablePendingReplacement', 'Pending replacement (HyperPod)', 'drain the node'],
    ['UnschedulablePendingReboot', 'Pending reboot (HyperPod)', 'comes back afterwards'],
  ])('names HyperPod on a node labeled %s, and keeps the cordon banner', (value, title, advice) => {
    const data = { ...node, metadata: { ...node.metadata, labels: { 'sagemaker.amazonaws.com/node-health-status': value } }, spec: { unschedulable: true } }
    const html = renderToStaticMarkup(<NodeRenderer data={data} />)
    expect(html).toContain(title)
    expect(html).toContain(advice)
    expect(html).toContain('who cordoned it is not recorded')
    expect(html).not.toContain('marked for removal')
  })
  it('does not assert who caused a bare cordon', () => {
    const html = renderToStaticMarkup(<NodeRenderer data={{ ...node, spec: { unschedulable: true } }} />)
    expect(html).toContain('Cordoned')
    expect(html).toContain('who cordoned it is not recorded')
    expect(html).not.toContain('Uncordon to resume')
  })
  it('keeps observed readiness False neutral when it follows the removal start', () => {
    const html = renderToStaticMarkup(<NodeRenderer data={{ ...removal, status: { ...removal.status, conditions: [{ ...removal.status.conditions[0], status: 'False' }] } }} />)
    expect(html).toContain('Removing (cluster autoscaler)')
    expect(html).toContain('Kubelet stopped posting')
    expect(html).not.toContain('1 failing')
    expect(html).not.toContain('Issues Detected')
  })
  it('shows named possible PDB blockers and terminating pods without invented progress', () => {
    const html = renderToStaticMarkup(<NodeRenderer data={removal} removalPlan={{
      node: 'kind-worker', generatedAt: new Date().toISOString(), estimate: true,
      options: { ignoreDaemonSets: true, deleteEmptyDirData: true, force: true },
      summary: { evict: 1, skip: 0, mayBlock: 1 }, pdbsEvaluated: true,
      pods: [
        { namespace: 'shop', name: 'web', outcome: 'may-block', reason: 'PodDisruptionBudget shop/web allows no disruptions', pdb: 'shop/web', pdbChecked: true, emptyDir: false, terminating: false },
        { namespace: 'shop', name: 'old', outcome: 'evict', reason: 'already terminating', pdbChecked: false, emptyDir: false, terminating: true },
      ],
    }} />)
    expect(html).toContain('2 pods in the current snapshot')
    expect(html).toContain('1 terminating')
    expect(html).toContain('shop/web')
    expect(html).toContain('may block removal')
    expect(html).not.toContain('evicted')
  })
  it('uses warning tone for independent network failure during removal', () => {
    const html = renderToStaticMarkup(<NodeRenderer data={{ ...removal, status: { conditions: [
      ...removal.status.conditions,
      { type: 'NetworkUnavailable', status: 'True', lastTransitionTime: new Date(Date.now() - 180_000).toISOString() },
    ] } }} />)
    expect(html).toContain('Removing (cluster autoscaler) · Network unavailable')
    expect(html).toContain('bg-amber-50')
    expect(html).not.toContain('rounded-lg bg-red-50')
    expect(html).not.toContain('rounded-lg bg-sky-50')
  })
  it('describes skip outcomes as drain estimates', () => {
    const html = renderToStaticMarkup(<NodeRenderer data={removal} removalPlan={{
      node: 'kind-worker', generatedAt: new Date().toISOString(), estimate: true,
      options: { ignoreDaemonSets: true, deleteEmptyDirData: true, force: true },
      summary: { evict: 0, skip: 1, mayBlock: 0 }, pdbsEvaluated: true,
      pods: [{ namespace: 'shop', name: 'daemon', outcome: 'skip', reason: 'DaemonSet', pdbChecked: false, emptyDir: false, terminating: false }],
    }} />)
    expect(html).toContain('Skipped by drain estimate')
    expect(html).toContain('1 skipped by drain estimate')
    expect(html).not.toContain('Retained')
  })
  it('reports unavailable drain evidence as unavailable', () => {
    const html = renderToStaticMarkup(<NodeRenderer data={removal} removalPlanError="forbidden: cannot list pods" />)
    expect(html).toContain('Drain details unavailable')
    expect(html).toContain('forbidden: cannot list pods')
    expect(html).not.toContain('0 pods')
  })
  it('does not present a cached snapshot as current after a refresh fails', () => {
    const html = renderToStaticMarkup(<NodeRenderer data={removal} removalPlanError="forbidden: cannot list pods" removalPlan={{
      node: 'kind-worker', generatedAt: new Date().toISOString(), estimate: true,
      options: { ignoreDaemonSets: true, deleteEmptyDirData: true, force: true },
      summary: { evict: 0, skip: 0, mayBlock: 0 }, pdbsEvaluated: true, pods: [],
    }} />)
    expect(html).toContain('Drain details unavailable')
    expect(html).not.toContain('0 pods in the current snapshot')
  })
})

describe('NodeRenderer allocated extended resources', () => {
  const gpuNode = {
    ...node,
    metadata: { name: 'demo-a100-1', uid: 'uid-a100-1', labels: { 'nvidia.com/gpu.product': 'NVIDIA-A100-SXM4-80GB' } },
    status: {
      ...node.status,
      capacity: { cpu: '96', memory: '1100Gi', pods: '110', 'ephemeral-storage': '100Gi', 'nvidia.com/gpu': '8' },
      allocatable: { cpu: '96', memory: '1100Gi', pods: '110', 'ephemeral-storage': '90Gi', 'nvidia.com/gpu': '8' },
    },
  }

  const migNode = {
    ...node,
    metadata: { name: 'mig-a100-1', uid: 'uid-mig-1', labels: {} },
    status: {
      ...node.status,
      capacity: { cpu: '64', memory: '512Gi', pods: '110', 'nvidia.com/mig-1g.5gb': '4', 'nvidia.com/mig-3g.20gb': '2' },
      allocatable: { cpu: '64', memory: '512Gi', pods: '110', 'nvidia.com/mig-1g.5gb': '4', 'nvidia.com/mig-3g.20gb': '2' },
    },
  }

  it('shows CPU and Memory Requested rows distinct from In Use on CPU-only nodes with no Accelerators sub-group', () => {
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        metrics={{ usage: { cpu: '500m', memory: '1Gi' } }}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'exact',
          requests: { cpu: '1', memory: '2Gi', pods: '4' },
          requestingPods: { cpu: 4, memory: 4, pods: 4 },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    expect(html).not.toContain('Accelerators')
    expect(html).toContain('In Use')
    expect(html).toContain('0.50 cores')
    expect(html).toContain('Requested')
    expect(html).toContain('1 cores')
    expect(html).toContain('(25%)')
    expect(html).toContain('2.00 GiB')
    expect(html).toContain('(29%)')
    expect(html).toContain('tabindex="0" role="note" aria-label="CPU requested: 1 cores (Scheduled non-terminal Pod requests · 25% of allocatable (4 Pods))"')
    expect(html).toContain('tabindex="0" role="note" aria-label="Memory requested: 2.00 GiB (Scheduled non-terminal Pod requests · 29% of allocatable (4 Pods))"')
  })

  it('shows CPU and Memory Requested rows even when metrics-server is unavailable', () => {
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        metricsUnavailable
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'exact',
          requests: { cpu: '1500m', memory: '3584Mi' },
          requestingPods: { cpu: 3, memory: 3 },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    expect(html).toContain('Usage unavailable')
    expect(html).toContain('Requested')
    expect(html).toContain('1.5 cores')
    expect(html).toContain('(38%)')
    expect(html).toContain('3.50 GiB')
    expect(html).toContain('(50%)')
  })

  it('omits CPU and Memory Requested rows cleanly on older Radar servers without fabricating 0', () => {
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        metrics={{ usage: { cpu: '500m', memory: '1Gi' } }}
        allocatedLoading
        allocatedUnsupported
        allocatedUpgrade={{ feature: 'Node allocated resources', minimumVersion: 'v1.24.0' }}
      />,
    )

    expect(html).not.toContain('Requested')
    expect(html).not.toContain('Needs newer Radar')
    expect(html).not.toContain('>0 cores')
    expect(html).not.toContain('>0 B')
  })

  it('shows a calm loading placeholder on CPU and Memory Requested rows while allocated data is in flight', () => {
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        metrics={{ usage: { cpu: '500m', memory: '1Gi' } }}
        allocatedLoading
      />,
    )

    expect(html).toContain('Requested')
    expect(html).toContain('<span aria-hidden="true">–</span><span class="sr-only">CPU requested: loading</span>')
    expect(html).toContain('<span aria-hidden="true">–</span><span class="sr-only">Memory requested: loading</span>')
    expect(html).not.toContain('>0 cores')
    expect(html).not.toContain('Unavailable')
  })

  it('preserves 0%, <1%, 99.9%, 100%, and >100% boundaries on exact Requested percentages and reports (0 Pods) for exact zero', () => {
    const renderReq = (cpu: string, memory: string, requestingPods?: Record<string, number>) => renderToStaticMarkup(
      <NodeRenderer
        data={node}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'exact',
          requests: { cpu, memory },
          requestingPods,
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    const zeroHtml = renderReq('0', '0')
    expect(zeroHtml).toContain('0 cores')
    expect(zeroHtml).toContain('(0%)')
    expect(zeroHtml).toContain('aria-label="CPU requested: 0 cores (Scheduled non-terminal Pod requests · 0% of allocatable (0 Pods))"')
    expect(zeroHtml).toContain('aria-label="Memory requested: 0 B (Scheduled non-terminal Pod requests · 0% of allocatable (0 Pods))"')

    const tinyHtml = renderReq('1m', '1Mi', { cpu: 1, memory: 1 })
    expect(tinyHtml).toContain('(&lt;1%)')
    expect(tinyHtml).toContain('· &lt;1% of allocatable (1 Pod)')
    expect(tinyHtml).not.toContain('(0%)')

    // Values between 0.5% and 1% (e.g. 30m/4 = 0.75%, 50Mi/7Gi = 0.70%) must stay <1% rather than rounding up to 1%.
    const subOneHtml = renderReq('30m', '50Mi', { cpu: 1, memory: 1 })
    expect(subOneHtml).toContain('(&lt;1%)')
    expect(subOneHtml).not.toContain('(1%)')

    const justUnderHtml = renderReq('3999m', '7167Mi', { cpu: 3, memory: 3 })
    expect(justUnderHtml).toContain('(99.9%)')
    expect(justUnderHtml).toContain('· 99.9% of allocatable (3 Pods)')

    const exactFullHtml = renderReq('4', '7Gi', { cpu: 4, memory: 4 })
    expect(exactFullHtml).toContain('(100%)')
    expect(exactFullHtml).not.toContain('99.9%')
    expect(exactFullHtml).not.toContain('&gt;100%')

    const justOverHtml = renderReq('4001m', '7169Mi', { cpu: 5, memory: 5 })
    expect(justOverHtml).toContain('(&gt;100%)')
    expect(justOverHtml).toContain('· &gt;100% of allocatable (5 Pods)')
  })

  it('renders CPU and Memory Requested as lower bound without exact percentage under partial Pod visibility', () => {
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        metrics={{ usage: { cpu: '500m', memory: '1Gi' } }}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'lower_bound',
          requests: { cpu: '1', memory: '2Gi' },
          requestingPods: { cpu: 2, memory: 2 },
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            narrowedBy: ['user_access'],
            read: { type: 'namespaces', namespaces: { count: 1, names: ['team-a'] } },
            gaps: [{ code: 'user_forbidden', namespaces: { count: 2, names: ['secret-a', 'secret-b'] } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    expect(html).toContain('Requested')
    expect(html).toContain('>≥<')
    expect(html).toContain('1 cores')
    expect(html).toContain('2.00 GiB')
    expect(html).not.toContain('(25%)')
    expect(html).not.toContain('(29%)')
    expect(html).toContain('CPU requested: at least 1 cores. Pods in 2 namespaces aren&#x27;t visible to you.')
    expect(html).toContain('Memory requested: at least 2.00 GiB. Pods in 2 namespaces aren&#x27;t visible to you.')

    // Lower bounds must never round upward (1060m -> 1 cores, not 1.1; 11223Mi -> 10.9 GiB, not 11.0)
    // and tiny CPU lower bounds must not render "≥ <0.01 cores".
    const edgeHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'lower_bound',
          requests: { cpu: '1060m', memory: '11223Mi' },
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            narrowedBy: ['user_access'],
            read: { type: 'namespaces', namespaces: { count: 1, names: ['team-a'] } },
            gaps: [{ code: 'user_forbidden', namespaces: { count: 1, names: ['secret-a'] } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(edgeHtml).toContain('>1 cores<')
    expect(edgeHtml).not.toContain('1.1 cores')
    expect(edgeHtml).toContain('>10.9 GiB<')
    expect(edgeHtml).not.toContain('11.0 GiB')

    const tinyCpuHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'lower_bound',
          requests: { cpu: '6m', memory: '512Ki' },
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            narrowedBy: ['user_access'],
            read: { type: 'namespaces', namespaces: { count: 1, names: ['team-a'] } },
            gaps: [{ code: 'user_forbidden', namespaces: { count: 1, names: ['secret-a'] } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(tinyCpuHtml).toContain('>6m<')
    expect(tinyCpuHtml).not.toContain('&lt;0.01 cores')

    // Exact decimal multiples like 290m and 1100m must not lose a unit to float drift.
    const exactDecHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'lower_bound',
          requests: { cpu: '290m', memory: '256Mi' },
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            narrowedBy: ['user_access'],
            read: { type: 'namespaces', namespaces: { count: 1, names: ['team-a'] } },
            gaps: [{ code: 'user_forbidden', namespaces: { count: 1, names: ['secret-a'] } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(exactDecHtml).toContain('>0.29 cores<')
    expect(exactDecHtml).not.toContain('0.28 cores')

    const exactTenthHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'lower_bound',
          requests: { cpu: '1100m', memory: '2Gi' },
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            narrowedBy: ['user_access'],
            read: { type: 'namespaces', namespaces: { count: 1, names: ['team-a'] } },
            gaps: [{ code: 'user_forbidden', namespaces: { count: 1, names: ['secret-a'] } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(exactTenthHtml).toContain('>1.1 cores<')
    expect(exactTenthHtml).not.toContain('>1 cores<')

    // A scoped read with zero visible requests must not render as "≥ 0 cores" (which looks like an idle Node).
    const partialZeroHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'lower_bound',
          requests: {},
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            narrowedBy: ['user_access'],
            read: { type: 'namespaces', namespaces: { count: 1, names: ['team-a'] } },
            gaps: [{ code: 'user_forbidden', namespaces: { count: 2, names: ['secret-a', 'secret-b'] } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(partialZeroHtml).toContain('None visible')
    expect(partialZeroHtml).not.toContain('≥')
    expect(partialZeroHtml).toContain('CPU requested: none visible. Pods in 2 namespaces aren&#x27;t visible to you.')
    expect(partialZeroHtml).toContain('Memory requested: none visible. Pods in 2 namespaces aren&#x27;t visible to you.')
    expect(partialZeroHtml).not.toContain('>0 cores<')
    expect(partialZeroHtml).not.toContain('>0 B<')
  })

  it('renders CPU and Memory Requested as Unavailable with tooltip when Pods are denied or fetch fails', () => {
    const deniedHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'unknown',
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            gaps: [{ code: 'user_forbidden', namespaces: { extent: 'all' } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    expect(deniedHtml).toContain('Requested')
    expect(deniedHtml).toContain('>?<')
    expect(deniedHtml).toContain('Unavailable')
    expect(deniedHtml).toContain('Pods could not be read — your permissions exclude listing pods on this cluster.')
    expect(deniedHtml).not.toContain('0 cores')
    expect(deniedHtml).not.toContain('0 B')

    const errHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        allocatedUnavailable
        allocatedError="503 Service Unavailable"
      />,
    )
    expect(errHtml).toContain('Requested')
    expect(errHtml).toContain('>?<')
    expect(errHtml).toContain('Unavailable')
    expect(errHtml).toContain('Pod requests unavailable: 503 Service Unavailable')
    expect(errHtml).not.toContain('0 cores')
  })

  it('omits percentage on CPU/Memory Requested when status.allocatable is missing', () => {
    const noAllocCpuNode = {
      ...node,
      status: {
        ...node.status,
        capacity: { cpu: '4', memory: '8Gi', pods: '110' },
        allocatable: { pods: '110' },
      },
    }
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={noAllocCpuNode}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'exact',
          requests: { cpu: '1', memory: '2Gi' },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    expect(html).toContain('cap 4 cores')
    expect(html).toContain('>- <span class="text-xs font-normal text-theme-text-tertiary">alloc</span>')
    expect(html).not.toContain('4 cores <span class="text-xs font-normal text-theme-text-tertiary">alloc</span>')
    expect(html).toContain('1 cores')
    expect(html).toContain('2.00 GiB')
    expect(html).not.toContain('NaN')
    expect(html).not.toContain('(25%)')

    // Missing allocatable with live metrics must still display the measured In Use values rather than "No live usage".
    const withMetricsHtml = renderToStaticMarkup(
      <NodeRenderer
        data={noAllocCpuNode}
        metrics={{ usage: { cpu: '500m', memory: '1Gi' } }}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'exact',
          requests: { cpu: '1', memory: '2Gi' },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(withMetricsHtml).toContain('In Use')
    expect(withMetricsHtml).toContain('0.50 cores')
    expect(withMetricsHtml).toContain('1.00 GiB')
    expect(withMetricsHtml).toContain('- alloc')
    expect(withMetricsHtml).not.toContain('No live usage')

    // Explicit zero allocatable with live metrics must show 0 cores / 0 B alloc rather than "- alloc".
    const zeroAllocNode = {
      ...node,
      status: {
        ...node.status,
        capacity: { cpu: '4', memory: '8Gi', pods: '110' },
        allocatable: { cpu: '0', memory: '0', pods: '110' },
      },
    }
    const zeroAllocHtml = renderToStaticMarkup(
      <NodeRenderer
        data={zeroAllocNode}
        metrics={{ usage: { cpu: '500m', memory: '1Gi' } }}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'exact',
          requests: { cpu: '1', memory: '2Gi' },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(zeroAllocHtml).toContain('0 cores alloc')
    expect(zeroAllocHtml).toContain('0 B alloc')
    expect(zeroAllocHtml).not.toContain('- alloc')
  })

  it('renders Accelerators sub-group with Requested label, uncommitted count, discrete device cells, and Pod source caption', () => {
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={gpuNode}
        metrics={{ usage: { cpu: '12', memory: '200Gi' } }}
        allocated={{
          node: 'demo-a100-1',
          nodeUid: 'uid-a100-1',
          certainty: 'exact',
          requests: { 'nvidia.com/gpu': '6', cpu: '64', memory: '500Gi', pods: '5' },
          requestingPods: { 'nvidia.com/gpu': 2, cpu: 5 },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    expect(html).toContain('Accelerators')
    expect(html).toContain('nvidia.com/gpu')
    expect(html).toContain('Requested')
    expect(html).toContain('6 of 8')
    expect(html).toContain('2 uncommitted')
    expect(html).toContain('from Pod requests · 2 Pods')
    expect(html).toContain('aria-label="nvidia.com/gpu: 6 of 8 requested"')
    expect(html).toContain('12 cores')
    expect(html).toContain('64 cores')
    expect(html).toContain('(67%)')
    expect(html).toContain('500.0 GiB')
    expect(html).toContain('(45%)')
    expect(html).not.toContain('free to schedule')
    expect(html).not.toContain('≥')
  })

  it('shows explicit Unavailable state with error detail when fetching scheduled requests fails', () => {
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={gpuNode}
        allocatedUnavailable
        allocatedError="503 Service Unavailable"
      />,
    )

    expect(html).toContain('Unavailable')
    expect(html).toContain('Pod requests unavailable: 503 Service Unavailable')
    expect(html).toContain('aria-label="nvidia.com/gpu: requested count unavailable of 8"')
    expect(html).not.toContain('needs newer Radar')
    expect(html).not.toContain('– of 8')
    expect(html).not.toContain('0 of 8')
  })

  it('does not fabricate uncommitted headroom when allocatable is missing or requests exceed allocatable', () => {
    const degradedGpuNode = {
      ...gpuNode,
      status: {
        ...gpuNode.status,
        capacity: { cpu: '96', memory: '1100Gi', pods: '110', 'nvidia.com/gpu': '8' },
        allocatable: { cpu: '96', memory: '1100Gi', pods: '110', 'nvidia.com/gpu': '4' },
      },
    }
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={degradedGpuNode}
        allocated={{
          node: 'demo-a100-1',
          nodeUid: 'uid-a100-1',
          certainty: 'exact',
          requests: { 'nvidia.com/gpu': '6' },
          requestingPods: { 'nvidia.com/gpu': 2 },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    expect(html).toContain('6 of 4')
    expect(html).toContain('aria-label="nvidia.com/gpu: 6 of 4 requested"')
    expect(html).not.toContain('uncommitted')

    // Missing status.allocatable must never substitute status.capacity into "of <capacity>".
    const noAllocNode = {
      ...gpuNode,
      status: {
        ...gpuNode.status,
        capacity: { cpu: '96', memory: '1100Gi', pods: '110', 'nvidia.com/gpu': '8' },
        allocatable: { cpu: '96', memory: '1100Gi', pods: '110' },
      },
    }
    const noAllocHtml = renderToStaticMarkup(
      <NodeRenderer
        data={noAllocNode}
        allocated={{
          node: 'demo-a100-1',
          nodeUid: 'uid-a100-1',
          certainty: 'exact',
          requests: { 'nvidia.com/gpu': '4' },
          requestingPods: { 'nvidia.com/gpu': 1 },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(noAllocHtml).toContain('>4<')
    expect(noAllocHtml).not.toContain('4 of 8')
    expect(noAllocHtml).not.toContain('uncommitted')
  })

  it('does not fabricate Requested 0 on non-Pod-requested extended keys like attachable-volumes-*', () => {
    const ebsNode = {
      ...node,
      metadata: { name: 'eks-cpu-1', uid: 'uid-eks-1', labels: {} },
      status: {
        ...node.status,
        capacity: { cpu: '4', memory: '8Gi', pods: '110', 'attachable-volumes-aws-ebs': '25' },
        allocatable: { cpu: '4', memory: '7Gi', pods: '110', 'attachable-volumes-aws-ebs': '25' },
      },
    }
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={ebsNode}
        allocated={{
          node: 'eks-cpu-1',
          nodeUid: 'uid-eks-1',
          certainty: 'exact',
          requests: { cpu: '1', pods: '5' },
          requestingPods: { cpu: 5, pods: 5 },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    expect(html).toContain('attachable-volumes-aws-ebs')
    expect(html).toContain('25')
    expect(html).not.toContain('0 of 25')
    expect(html).not.toContain('Accelerators')
    // CPU and Memory still show Requested rows.
    expect(html).toContain('1 cores')
    expect(html).toContain('(25%)')
  })

  it('shows 0 of 1 requested and 1 uncommitted on an idle GPU node when Pod coverage is exact', () => {
    const idleNode = {
      ...gpuNode,
      metadata: { name: 'idle-l4-1', uid: 'uid-idle-1', labels: {} },
      status: {
        ...gpuNode.status,
        capacity: { cpu: '16', memory: '64Gi', pods: '110', 'nvidia.com/gpu': '1' },
        allocatable: { cpu: '16', memory: '64Gi', pods: '110', 'nvidia.com/gpu': '1' },
      },
    }
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={idleNode}
        allocated={{
          node: 'idle-l4-1',
          nodeUid: 'uid-idle-1',
          certainty: 'exact',
          requests: {},
          requestingPods: {},
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    expect(html).toContain('0 of 1')
    expect(html).toContain('1 uncommitted')
    expect(html).toContain('from Pod requests · 0 Pods')
    expect(html).not.toContain('≥')
  })

  it('renders per-profile requested counts on MIG-partitioned nodes', () => {
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={migNode}
        allocated={{
          node: 'mig-a100-1',
          nodeUid: 'uid-mig-1',
          certainty: 'exact',
          requests: { 'nvidia.com/mig-1g.5gb': '3', 'nvidia.com/mig-3g.20gb': '1' },
          requestingPods: { 'nvidia.com/mig-1g.5gb': 2, 'nvidia.com/mig-3g.20gb': 1 },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    expect(html).toContain('nvidia.com/mig-1g.5gb')
    expect(html).toContain('3 of 4')
    expect(html).toContain('nvidia.com/mig-3g.20gb')
    expect(html).toContain('1 of 2')
  })

  it('renders partial Pod visibility as lower bound with striped unknown slots and up-to-M note', () => {
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={gpuNode}
        allocated={{
          node: 'demo-a100-1',
          nodeUid: 'uid-a100-1',
          certainty: 'lower_bound',
          requests: { 'nvidia.com/gpu': '4' },
          requestingPods: { 'nvidia.com/gpu': 1 },
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            narrowedBy: ['user_access'],
            read: { type: 'namespaces', namespaces: { count: 1, names: ['ml-research'] } },
            gaps: [{ code: 'user_forbidden', namespaces: { count: 2, names: ['secret-a', 'secret-b'] } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    expect(html).toContain('>≥<')
    expect(html).toContain('>4 of 8<')
    expect(html).not.toContain('≥ 4 of 8')
    expect(html).toContain('repeating-linear-gradient')
    expect(html).toContain("Pods in 2 namespaces aren&#x27;t visible to you; up to 4 more within allocatable.")
    expect(html).not.toContain('uncommitted')
  })

  it('shows ? of N (never 0) when Pods are denied', () => {
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={gpuNode}
        allocated={{
          node: 'demo-a100-1',
          nodeUid: 'uid-a100-1',
          certainty: 'unknown',
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            gaps: [{ code: 'user_forbidden', namespaces: { extent: 'all' } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    expect(html).toContain('>?<')
    expect(html).toContain('>of 8<')
    expect(html).not.toContain('? of 8')
    expect(html).toContain('Pods could not be read')
    expect(html).not.toContain('0 of 8')
  })

  it('shows Needs newer Radar badge on older Radar agents under Hub', () => {
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={gpuNode}
        allocatedUnsupported
        allocatedUpgrade={{ feature: 'Node allocated resources', minimumVersion: 'v1.24.0' }}
      />,
    )

    expect(html).toContain('Needs newer Radar')
    expect(html).toContain('v1.24.0')
    expect(html).not.toContain('0 of 8')
  })

  it('labels Neuron/TPU/Gaudi as non-GPU accelerators and shows sharing badge + proportional bar when time-sliced or >16 units', () => {
    const specialNode = {
      ...node,
      metadata: {
        name: 'special-1',
        uid: 'uid-special',
        labels: { 'nvidia.com/gpu.sharing-strategy': 'time-slicing', 'nvidia.com/gpu.replicas': '4' },
      },
      status: {
        ...node.status,
        capacity: { cpu: '64', memory: '256Gi', pods: '110', 'nvidia.com/gpu.shared': '32', 'aws.amazon.com/neuron': '4' },
        allocatable: { cpu: '64', memory: '256Gi', pods: '110', 'nvidia.com/gpu.shared': '32', 'aws.amazon.com/neuron': '4' },
      },
    }
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={specialNode}
        allocated={{
          node: 'special-1',
          nodeUid: 'uid-special',
          certainty: 'exact',
          requests: { 'nvidia.com/gpu.shared': '16', 'aws.amazon.com/neuron': '2' },
          requestingPods: { 'nvidia.com/gpu.shared': 4, 'aws.amazon.com/neuron': 1 },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    expect(html).toContain('Neuron accelerator · not a GPU')
    expect(html).toContain('Time-sliced (4×)')
    expect(html).toContain('16 of 32')
    expect(html).toContain('2 of 4')
  })

  it('ignores mismatched node name or UID when switching or recreating nodes', () => {
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={gpuNode}
        allocated={{
          node: 'demo-a100-1',
          nodeUid: 'uid-stale-node',
          certainty: 'exact',
          requests: { 'nvidia.com/gpu': '8', cpu: '64', memory: '500Gi' },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    expect(html).toContain('– of 8')
    expect(html).not.toContain('8 of 8')
    expect(html).toContain('<span aria-hidden="true">–</span><span class="sr-only">CPU requested: loading</span>')
    expect(html).toContain('<span aria-hidden="true">–</span><span class="sr-only">Memory requested: loading</span>')
    expect(html).not.toContain('64 cores')
    expect(html).not.toContain('500.0 GiB')
  })

  it('renders HAMi / vGPU fractional keys inside Accelerators with Shared vGPU badge', () => {
    const vgpuNode = {
      ...node,
      metadata: { name: 'hami-gpu-1', uid: 'uid-hami-1', labels: {} },
      status: {
        ...node.status,
        capacity: { cpu: '64', memory: '256Gi', pods: '110', 'nvidia.com/gpumem': '80000' },
        allocatable: { cpu: '64', memory: '256Gi', pods: '110', 'nvidia.com/gpumem': '80000' },
      },
    }
    const html = renderToStaticMarkup(
      <NodeRenderer
        data={vgpuNode}
        allocated={{
          node: 'hami-gpu-1',
          nodeUid: 'uid-hami-1',
          certainty: 'exact',
          requests: { 'nvidia.com/gpumem': '20000' },
          requestingPods: { 'nvidia.com/gpumem': 2 },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )

    expect(html).toContain('Accelerators')
    expect(html).toContain('nvidia.com/gpumem')
    expect(html).toContain('Shared vGPU')
    expect(html).toContain('20000 of 80000')

    // HAMi node annotation on nvidia.com/gpu renders Shared vGPU (HAMi) badge and proportional bar (not discrete cells).
    const hamiAnnotatedNode = {
      ...gpuNode,
      metadata: {
        ...gpuNode.metadata,
        annotations: { 'hami.io/node-nvidia-register': 'GPU-1:80000' },
      },
    }
    const hamiHtml = renderToStaticMarkup(
      <NodeRenderer
        data={hamiAnnotatedNode}
        allocated={{
          node: 'demo-a100-1',
          nodeUid: 'uid-a100-1',
          certainty: 'exact',
          requests: { 'nvidia.com/gpu': '4' },
          requestingPods: { 'nvidia.com/gpu': 4 },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(hamiHtml).toContain('Shared vGPU (HAMi)')
    expect(hamiHtml).toContain('rounded-full')
  })

  it('explains user_namespace_not_visible and outside_namespace_pin in the unknown branch', () => {
    const hiddenHtml = renderToStaticMarkup(
      <NodeRenderer
        data={gpuNode}
        allocated={{
          node: 'demo-a100-1',
          nodeUid: 'uid-a100-1',
          certainty: 'unknown',
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            gaps: [{ code: 'user_namespace_not_visible', namespaces: { extent: 'all' } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(hiddenHtml).toContain('no namespaces are visible to you')

    const pinHtml = renderToStaticMarkup(
      <NodeRenderer
        data={gpuNode}
        allocated={{
          node: 'demo-a100-1',
          nodeUid: 'uid-a100-1',
          certainty: 'unknown',
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            gaps: [{ code: 'outside_namespace_pin', namespaces: { extent: 'all' } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(pinHtml).toContain('--namespace-scope')
  })

  it('wires exact Requested markerPercent onto CPU and Memory ResourceBars, clamps overcommit to 100%, and omits markers when uncertain or zero', () => {
    const exactHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        metrics={{ usage: { cpu: '500m', memory: '1Gi' } }}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'exact',
          requests: { cpu: '1', memory: '3584Mi', pods: '4' },
          requestingPods: { cpu: 4, memory: 4, pods: 4 },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(exactHtml).toContain('data-marker-percent="25"')
    expect(exactHtml).toContain('data-marker-percent="50"')

    // Overcommitted exact requests (>100%) clamp marker to 100 while preserving >100% text in Requested row.
    const overcommitHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        metrics={{ usage: { cpu: '500m', memory: '1Gi' } }}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'exact',
          requests: { cpu: '5', memory: '8Gi', pods: '4' },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(overcommitHtml.match(/data-marker-percent="100"/g)?.length).toBe(2)
    expect(overcommitHtml).toContain('(125%)')
    expect(overcommitHtml).toContain('(114%)')

    // Zero exact requests, lower_bound, unknown, loading, and stale UID must never draw a marker.
    const zeroHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        metrics={{ usage: { cpu: '500m', memory: '1Gi' } }}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'exact',
          requests: { cpu: '0', memory: '0' },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(zeroHtml).not.toContain('data-marker-percent=')

    const lowerBoundHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        metrics={{ usage: { cpu: '500m', memory: '1Gi' } }}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'lower_bound',
          requests: { cpu: '1', memory: '2Gi' },
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            narrowedBy: ['user_access'],
            read: { type: 'namespaces', namespaces: { count: 1, names: ['team-a'] } },
            gaps: [{ code: 'user_forbidden', namespaces: { count: 2, names: ['secret-a', 'secret-b'] } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(lowerBoundHtml).not.toContain('data-marker-percent=')

    const unknownHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        metrics={{ usage: { cpu: '500m', memory: '1Gi' } }}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'unknown',
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            gaps: [{ code: 'user_forbidden', namespaces: { extent: 'all' } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(unknownHtml).not.toContain('data-marker-percent=')
  })

  it('feeds the Pods capacity card from cluster-wide allocated.requests.pods across exact, lower_bound, unknown, unavailable, loading, and older-Radar fallback states', () => {
    // Exact cluster-wide count takes precedence over UI-namespace-scoped relationships.pods.
    const exactHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        relationships={{ pods: [{ metadata: { name: 'ui-only-pod' } }] }}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'exact',
          requests: { cpu: '1', memory: '2Gi', pods: '4' },
          requestingPods: { cpu: 4, memory: 4, pods: 4 },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(exactHtml).toContain('aria-label="Pods scheduled: 4 of 110 (Scheduled non-terminal Pods · 4% of allocatable)"')
    expect(exactHtml).toContain('scheduled · 4%')
    expect(exactHtml).not.toContain('observed in scope')

    // Handles Kubernetes SI-formatted pod counts like "1k" cleanly.
    const highMaxPodsNode = {
      ...node,
      status: {
        ...node.status,
        capacity: { ...node.status.capacity, pods: '1k' },
        allocatable: { ...node.status.allocatable, pods: '1k' },
      },
    }
    const siHtml = renderToStaticMarkup(
      <NodeRenderer
        data={highMaxPodsNode}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'exact',
          requests: { pods: '1' },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(siHtml).toContain('cap 1000')
    expect(siHtml).toContain('/ 1000 alloc')
    expect(siHtml).toContain('scheduled · &lt;1%')

    // Lower bound with visible pods shows >= N without implying an upper bound; zero visible pods shows None visible (never 0).
    const lowerHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        relationships={{ pods: [{ metadata: { name: 'ui-only-pod' } }] }}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'lower_bound',
          requests: { pods: '4' },
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            narrowedBy: ['user_access'],
            read: { type: 'namespaces', namespaces: { count: 1, names: ['team-a'] } },
            gaps: [{ code: 'user_forbidden', namespaces: { count: 2, names: ['secret-a', 'secret-b'] } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(lowerHtml).toContain('Pods scheduled: at least 4. Pods in 2 namespaces aren&#x27;t visible to you.')
    expect(lowerHtml).not.toContain('up to 106 more')
    expect(lowerHtml).toContain('>visible in scope<')
    expect(lowerHtml).not.toContain('>observed in scope<')

    const lowerZeroHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'lower_bound',
          requests: {},
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            narrowedBy: ['user_access'],
            read: { type: 'namespaces', namespaces: { count: 1, names: ['team-a'] } },
            gaps: [{ code: 'user_forbidden', namespaces: { count: 2, names: ['secret-a', 'secret-b'] } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(lowerZeroHtml).toContain('Pods scheduled: none visible. Pods in 2 namespaces aren&#x27;t visible to you.')
    expect(lowerZeroHtml).not.toContain('up to 110 more')

    // Unknown (RBAC denied) and unavailable (fetch error) show ? Unavailable and never fall back to relationships.pods.
    const deniedHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        relationships={{ pods: [{ metadata: { name: 'ui-pod-1' } }, { metadata: { name: 'ui-pod-2' } }] }}
        allocated={{
          node: 'kind-worker',
          nodeUid: 'uid-kind-worker',
          certainty: 'unknown',
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            gaps: [{ code: 'user_forbidden', namespaces: { extent: 'all' } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(deniedHtml).toContain('Unavailable')
    expect(deniedHtml).toContain('110 alloc')
    expect(deniedHtml).not.toContain('observed in scope')

    // Loading / refreshing shows calm placeholder rather than relationships.pods or 0.
    const loadingHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        relationships={{ pods: [{ metadata: { name: 'ui-pod-1' } }] }}
        allocatedLoading
      />,
    )
    expect(loadingHtml).toContain('<span aria-hidden="true">–</span><span class="sr-only">Pods scheduled: loading</span>')
    expect(loadingHtml).not.toContain('observed in scope')

    // Older Radar (allocatedUnsupported) falls back cleanly to relationships.pods ("observed in scope").
    const unsupportedHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        relationships={{ pods: [{ metadata: { name: 'ui-pod-1' } }, { metadata: { name: 'ui-pod-2' } }] }}
        allocatedUnsupported
        allocatedUpgrade={{ feature: 'Node allocated resources', minimumVersion: 'v1.24.0' }}
      />,
    )
    expect(unsupportedHtml).toContain('2<span class="text-xs font-normal text-theme-text-tertiary"> / 110 alloc</span>')
    expect(unsupportedHtml).toContain('observed in scope')
  })

  it('shows ephemeral-storage Requested row on the Storage card across exact, lower_bound, unknown, loading, and older-Radar states', () => {
    const exactHtml = renderToStaticMarkup(
      <NodeRenderer
        data={gpuNode}
        allocated={{
          node: 'demo-a100-1',
          nodeUid: 'uid-a100-1',
          certainty: 'exact',
          requests: { cpu: '16', memory: '100Gi', 'ephemeral-storage': '10Gi', pods: '3' },
          requestingPods: { cpu: 3, memory: 3, 'ephemeral-storage': 2, pods: 3 },
          podCoverage: { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(exactHtml).toContain('10.0 GiB')
    expect(exactHtml).toContain('(11%)')
    expect(exactHtml).toContain('aria-label="Ephemeral storage requested: 10.0 GiB (Scheduled non-terminal Pod requests · 11% of allocatable (2 Pods))"')

    const lowerHtml = renderToStaticMarkup(
      <NodeRenderer
        data={gpuNode}
        allocated={{
          node: 'demo-a100-1',
          nodeUid: 'uid-a100-1',
          certainty: 'lower_bound',
          requests: { 'ephemeral-storage': '11223Mi' },
          podCoverage: {
            status: 'partial',
            scope: { type: 'all_namespaces' },
            narrowedBy: ['user_access'],
            read: { type: 'namespaces', namespaces: { count: 1, names: ['team-a'] } },
            gaps: [{ code: 'user_forbidden', namespaces: { count: 1, names: ['secret-a'] } }],
          },
          generatedAt: '2026-12-06T00:00:00Z',
        }}
      />,
    )
    expect(lowerHtml).toContain('Ephemeral storage requested: at least 10.9 GiB. Pods in 1 namespace aren&#x27;t visible to you.')
    expect(lowerHtml).not.toContain('11.0 GiB')

    const loadingHtml = renderToStaticMarkup(
      <NodeRenderer
        data={gpuNode}
        allocatedLoading
      />,
    )
    expect(loadingHtml).toContain('<span aria-hidden="true">–</span><span class="sr-only">Ephemeral storage requested: loading</span>')

    const unsupportedHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        allocatedUnsupported
      />,
    )
    expect(unsupportedHtml).not.toContain('Ephemeral storage requested')
  })

  it('adds a metrics-server tooltip note on In Use via WithTooltip without native title attributes', () => {
    const withAllocHtml = renderToStaticMarkup(
      <NodeRenderer
        data={node}
        metrics={{ usage: { cpu: '500m', memory: '1Gi' } }}
      />,
    )
    expect(withAllocHtml).toContain('aria-label="In Use: Live whole-node usage from metrics-server vs. allocatable (includes system daemons)."')
    expect(withAllocHtml).not.toContain(' title="')

    const noAllocNode = {
      ...node,
      status: {
        ...node.status,
        allocatable: { pods: '110' },
      },
    }
    const noAllocHtml = renderToStaticMarkup(
      <NodeRenderer
        data={noAllocNode}
        metrics={{ usage: { cpu: '500m', memory: '1Gi' } }}
      />,
    )
    expect(noAllocHtml).toContain('aria-label="In Use: Live whole-node usage from metrics-server (includes system daemons)."')
    expect(noAllocHtml).not.toContain(' title="')
  })
})

describe('NodeRenderer health monitor faults', () => {
  const withConditions = (...conditions: { type: string; status: string }[]) => renderToStaticMarkup(
    <NodeRenderer data={{ ...node, status: { ...node.status, conditions } }} />,
  )
  const toneOf = (html: string, type: string) => {
    const cls = html.match(new RegExp(`class="font-medium text-\\[13px\\] ([^"]*)">${type}<`))?.[1] ?? ''
    if (cls.includes('text-red-600')) return 'fail'
    if (cls.includes('text-amber-600')) return 'warning'
    if (cls.includes('text-theme-text-primary')) return 'ok'
    return 'unknown'
  }

  it('reads a known fault in its fault status with the table level', () => {
    const html = withConditions({ type: 'GpuMemWatch', status: 'True' }, { type: 'NVLinkStatusInactive', status: 'True' }, { type: 'AcceleratedHardwareReady', status: 'False' })
    expect(toneOf(html, 'GpuMemWatch')).toBe('fail')
    expect(toneOf(html, 'NVLinkStatusInactive')).toBe('warning')
    expect(toneOf(html, 'AcceleratedHardwareReady')).toBe('fail')
    expect(html).toContain('2 failing')
  })

  it('reads the same conditions in their non-fault status as healthy', () => {
    const html = withConditions({ type: 'GpuMemWatch', status: 'False' }, { type: 'NVLinkStatusInactive', status: 'False' }, { type: 'AcceleratedHardwareReady', status: 'True' })
    expect(toneOf(html, 'GpuMemWatch')).toBe('ok')
    expect(toneOf(html, 'NVLinkStatusInactive')).toBe('ok')
    expect(toneOf(html, 'AcceleratedHardwareReady')).toBe('ok')
    expect(html).not.toContain('failing')
  })

  it('keeps Unknown and unlisted conditions as before', () => {
    const html = withConditions({ type: 'GpuMemWatch', status: 'Unknown' }, { type: 'MemoryPressure', status: 'True' }, { type: 'CustomProbe', status: 'True' })
    expect(toneOf(html, 'GpuMemWatch')).toBe('unknown')
    expect(toneOf(html, 'MemoryPressure')).toBe('fail')
    expect(toneOf(html, 'CustomProbe')).toBe('ok')
  })

  it('names NVSentinel when it cordoned the node', () => {
    const html = renderToStaticMarkup(<NodeRenderer data={{ ...node, metadata: { ...node.metadata, annotations: { quarantineHealthEvent: '{"checkName":"GpuMemWatch"}', quarantineHealthEventIsCordoned: 'True' } }, spec: { unschedulable: true } }} />)
    expect(html).toContain('Cordoned by NVSentinel')
    expect(html).not.toContain('who cordoned it is not recorded')
  })

  it('ignores a leftover NVSentinel quarantine on a schedulable node', () => {
    const html = renderToStaticMarkup(<NodeRenderer data={{ ...node, metadata: { ...node.metadata, annotations: { quarantineHealthEvent: '{}' } } }} />)
    expect(html).not.toContain('Cordoned')
  })

  it.each([
    ['a cordon that was already there', { quarantineHealthEvent: '{}', quarantineHealthEventIsCordoned: 'True', quarantineHealthEventCordonPreExisting: 'True' }],
    ['a quarantine that only taints', { quarantineHealthEvent: '{}' }],
    ['an empty quarantine', { quarantineHealthEvent: '[]', quarantineHealthEventIsCordoned: 'True' }],
  ])('does not credit NVSentinel for %s', (_name, annotations) => {
    const html = renderToStaticMarkup(<NodeRenderer data={{ ...node, metadata: { ...node.metadata, annotations }, spec: { unschedulable: true } }} />)
    expect(html).toContain('Cordoned')
    expect(html).not.toContain('Cordoned by NVSentinel')
  })

  it('does not credit NVSentinel for a cordon with only its leftover cordon-by label', () => {
    const html = renderToStaticMarkup(<NodeRenderer data={{ ...node, metadata: { ...node.metadata, labels: { 'k8saas.nvidia.com/cordon-by': 'NVSentinel' } }, spec: { unschedulable: true } }} />)
    expect(html).toContain('Cordoned')
    expect(html).not.toContain('Cordoned by NVSentinel')
  })

  it('keeps the Cordoned label and renders a separate timestamped drain report for kubectl drain conditions', () => {
    const reportedAt = new Date(Date.now() - 5 * 60 * 1000).toISOString()
    const drainingHtml = renderToStaticMarkup(<NodeRenderer data={{
      ...node,
      spec: { unschedulable: true },
      status: {
        ...node.status,
        conditions: [
          { type: 'Ready', status: 'True' },
          { type: 'DrainInProgress', status: 'True', reason: 'KubectlDrainStarted', message: 'Kubectl drain is in progress', lastTransitionTime: reportedAt },
          { type: 'Drained', status: 'False', reason: 'KubectlDrainStarted' },
        ],
      },
    }} />)
    expect(drainingHtml).toContain('Cordoned')
    expect(drainingHtml).toContain('Drain condition reported in progress')
    expect(drainingHtml).toContain('Kubectl drain is in progress')
    expect(drainingHtml).toContain('reported 5m ago')
    expect(drainingHtml).not.toContain('Issues Detected')

    const drainedHtml = renderToStaticMarkup(<NodeRenderer data={{
      ...node,
      spec: { unschedulable: true },
      status: {
        ...node.status,
        conditions: [
          { type: 'Ready', status: 'True' },
          { type: 'DrainInProgress', status: 'False', reason: 'KubectlDrainCompleted' },
          { type: 'Drained', status: 'True', reason: 'KubectlDrainCompleted', lastTransitionTime: reportedAt },
        ],
      },
    }} />)
    expect(drainedHtml).toContain('Cordoned')
    expect(drainedHtml).toContain('Drain condition reported completed')
    expect(drainedHtml).toContain('reported 5m ago')
    expect(drainedHtml).toContain('Check remaining pods before removing this node')
    expect(drainedHtml).not.toContain('Issues Detected')

    const staleDrainingHtml = renderToStaticMarkup(<NodeRenderer data={{
      ...node,
      spec: { unschedulable: false },
      status: {
        ...node.status,
        conditions: [
          { type: 'Ready', status: 'True' },
          { type: 'DrainInProgress', status: 'True', reason: 'KubectlDrainStarted', message: 'Kubectl drain is in progress', lastTransitionTime: reportedAt },
        ],
      },
    }} />)
    expect(staleDrainingHtml).not.toContain('Drain condition reported in progress')

    const failedDrainHtml = renderToStaticMarkup(<NodeRenderer data={{
      ...node,
      spec: { unschedulable: true },
      status: {
        ...node.status,
        conditions: [
          { type: 'Ready', status: 'True' },
          { type: 'DrainInProgress', status: 'False', reason: 'KubectlDrainFailed', lastTransitionTime: reportedAt },
          { type: 'Drained', status: 'False', reason: 'KubectlDrainFailed' },
        ],
      },
    }} />)
    expect(failedDrainHtml).toContain('Cordoned')
    expect(failedDrainHtml).toContain('Last kubectl drain did not finish')
    expect(failedDrainHtml).toContain('reported 5m ago')

    const nvSentinelDrainedHtml = renderToStaticMarkup(<NodeRenderer data={{
      ...node,
      metadata: {
        ...node.metadata,
        annotations: {
          quarantineHealthEvent: '{"id":"evt-1"}',
          quarantineHealthEventIsCordoned: 'True',
        },
      },
      spec: { unschedulable: true },
      status: {
        ...node.status,
        conditions: [
          { type: 'Ready', status: 'True' },
          { type: 'Drained', status: 'True', reason: 'KubectlDrainCompleted', lastTransitionTime: reportedAt },
        ],
      },
    }} />)
    expect(nvSentinelDrainedHtml).toContain('Cordoned by NVSentinel')
    expect(nvSentinelDrainedHtml).toContain('Drain condition reported completed')
    expect(nvSentinelDrainedHtml).toContain('NVSentinel cordons a node when it finds a fault')
  })
})

describe('NodeRenderer accelerators not allocatable', () => {
  const gpuNode = (capacity: string, allocatable: string, key = 'nvidia.com/gpu') => ({
    ...node,
    status: { ...node.status, capacity: { ...node.status.capacity, [key]: capacity }, allocatable: { ...node.status.allocatable, [key]: allocatable } },
  })

  it('states devices held back from allocatable as a neutral fact', () => {
    const html = renderToStaticMarkup(<NodeRenderer data={gpuNode('8', '6')} />)
    expect(html).toContain('<span class="text-theme-text-tertiary"> · 2 of 8 not allocatable</span>')
    expect(html).not.toContain('Issues Detected')
  })

  it('says nothing when every device is allocatable', () => {
    expect(renderToStaticMarkup(<NodeRenderer data={gpuNode('8', '8')} />)).not.toContain('not allocatable')
  })

  it('applies to non-GPU accelerators and skips fractional keys', () => {
    expect(renderToStaticMarkup(<NodeRenderer data={gpuNode('16', '12', 'aws.amazon.com/neuroncore')} />)).toContain('not allocatable')
    expect(renderToStaticMarkup(<NodeRenderer data={gpuNode('80', '60', 'nvidia.com/gpumem')} />)).not.toContain('not allocatable')
  })

  it('states each key on its own, including MIG profiles and none allocatable', () => {
    const mig = 'nvidia.com/mig-1g.5gb'
    const gpu = gpuNode('8', '0')
    const data = { ...gpu, status: { ...gpu.status, capacity: { ...gpu.status.capacity, [mig]: '7' }, allocatable: { ...gpu.status.allocatable, [mig]: '4' } } }
    const html = renderToStaticMarkup(<NodeRenderer data={data} />)
    expect(html).toContain(' · 8 of 8 not allocatable')
    expect(html).toContain(' · 3 of 7 not allocatable')
  })
})

describe('NodeRenderer Pod limits', () => {
  const exactCoverage: ResourceReadCoverage = { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] }
  const partialCoverage: ResourceReadCoverage = {
    status: 'partial',
    scope: { type: 'all_namespaces' },
    narrowedBy: ['user_access'],
    read: { type: 'namespaces', namespaces: { count: 1, names: ['team-a'] } },
    gaps: [{ code: 'user_forbidden', namespaces: { count: 2, names: ['secret-a', 'secret-b'] } }],
  }
  const render = (props: Partial<React.ComponentProps<typeof NodeRenderer>>) => renderToStaticMarkup(
    <NodeRenderer data={node} metrics={{ usage: { cpu: '500m', memory: '1Gi' } }} showLimits {...props} />,
  )

  it('shows exact limits with their share of allocatable, over 100% without a warning, and Pods with no limit', () => {
    const html = render({
      allocated: {
        node: 'kind-worker', nodeUid: '', certainty: 'exact', generatedAt: '2026-12-06T00:00:00Z', podCoverage: exactCoverage,
        requests: { cpu: '1', memory: '2Gi' },
        limits: { cpu: '10', memory: '3584Mi' },
        unlimitedPods: { cpu: 2, memory: 0 },
      },
    })
    expect(html).toContain('>Limits</span>')
    expect(html).toContain('aria-label="CPU limits: 10 cores (Summed Pod limits. Limits can exceed allocatable; they are not enforced per node. 250% of allocatable.)"')
    expect(html).toContain('aria-label="Memory limits: 3.50 GiB (Summed Pod limits. Limits can exceed allocatable; they are not enforced per node. 50% of allocatable.)"')
    expect(html).toContain('2 Pods have no limit')
    expect(html.match(/no limit/g)).toHaveLength(1)
    const limitsRow = html.slice(html.indexOf('>Limits</span>'), html.indexOf('2 Pods have no limit'))
    expect(limitsRow).not.toMatch(/red|amber|orange|warning|danger|alert/)
    // The usage bars keep only the requests line.
    expect(html.match(/data-marker-percent/g)).toHaveLength(2)
  })

  it('shows a lower bound with ≥, None visible for zero, and at least N Pods with no limit', () => {
    const html = render({
      allocated: {
        node: 'kind-worker', nodeUid: '', certainty: 'lower_bound', generatedAt: '2026-12-06T00:00:00Z', podCoverage: partialCoverage,
        requests: { cpu: '1', memory: '2Gi' },
        limits: { cpu: '2', memory: '0' },
        unlimitedPods: { cpu: 1, memory: 3 },
      },
    })
    expect(html).toContain('CPU limits: at least 2 cores.')
    expect(html).not.toContain('(50%)')
    expect(html).toContain('Memory limits: none visible.')
    expect(html).toContain('At least 1 Pod has no limit')
    expect(html).toContain('At least 3 Pods have no limit')
  })

  it('shows Unavailable when Pods cannot be read or the request fails, and a placeholder while loading', () => {
    const unknown = render({
      allocated: { node: 'kind-worker', nodeUid: '', certainty: 'unknown', generatedAt: '2026-12-06T00:00:00Z', podCoverage: { status: 'partial', scope: { type: 'all_namespaces' }, gaps: [{ code: 'user_forbidden' }] } },
    })
    expect(unknown.match(/>Limits</g)).toHaveLength(2)
    expect(unknown.match(/Unavailable/g)?.length).toBeGreaterThanOrEqual(4)
    expect(render({ allocatedUnavailable: true, allocatedError: 'boom' })).toContain('Pod limits unavailable: boom')
    const loading = render({ allocatedLoading: true })
    expect(loading).toContain('<span class="sr-only">CPU limits: loading</span>')
    expect(loading).toContain('<span class="sr-only">Memory limits: loading</span>')
  })

  it('shows no limits row for an older Radar, its payload, or an unsupported endpoint', () => {
    const allocated = {
      node: 'kind-worker', nodeUid: '', certainty: 'exact' as const, generatedAt: '2026-12-06T00:00:00Z', podCoverage: exactCoverage,
      requests: { cpu: '1', memory: '2Gi' },
      limits: { cpu: '10', memory: '1Gi' },
    }
    expect(render({ allocated, showLimits: false })).not.toContain('Limits')
    expect(render({ allocated: { ...allocated, limits: undefined } })).not.toContain('Limits')
    expect(render({ allocated: { ...allocated, limits: undefined } })).toContain('Requested')
    expect(render({ allocatedLoading: true, allocatedUnsupported: true })).not.toContain('Limits')
  })
})
