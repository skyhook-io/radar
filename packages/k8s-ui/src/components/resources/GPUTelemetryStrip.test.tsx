import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { NodeGPUTelemetryStrip, WorkloadGPUTelemetryStrip } from './GPUTelemetryStrip'
import type { GPUAdvisoryDevice, GPUAdvisoryResponse, GPUDeviceTelemetry, GPUTelemetryResponse } from '../../types/gpu-telemetry'
import type { GPUAdvisoryInput, NodeGPUAdvisoryInput } from './GPUTelemetryStrip'
// Captured from GET /api/prometheus/gpu/nodes/{name} against make gpu-metrics-demo.
import demoNodeResponse from './testdata/gpu-telemetry-node.json'

const GiB = 1024 * 1024 * 1024

const device = (overrides: Partial<GPUDeviceTelemetry> = {}): GPUDeviceTelemetry => ({
  node: 'gpu-node-1',
  gpu: '0',
  device: 'nvidia0',
  uuid: 'GPU-aaaa',
  modelName: 'NVIDIA A100-SXM4-40GB',
  sharing: 'exclusive',
  readingScope: 'pod',
  provenance: 'uid_verified',
  pod: { namespace: 'ml', name: 'trainer-0', uid: 'uid-1' },
  computePercent: 72.4,
  computeMetricFamily: 'gr_engine_util_ratio',
  fbUsedBytes: 12 * GiB,
  fbFreeBytes: 28 * GiB,
  fbTotalBytes: 40 * GiB,
  lastSampleTimestamp: 1_700_000_000,
  sampleAgeSeconds: 8,
  fresh: true,
  sampleCount: 1,
  ...overrides,
})

const response = (overrides: Partial<GPUTelemetryResponse> = {}): GPUTelemetryResponse => ({
  status: 'available',
  target: { scope: 'node', kind: 'Node', name: 'gpu-node-1' },
  schema: 'openmetrics',
  evaluatedAt: 1_700_000_008,
  observedPhysicalDeviceCount: 1,
  devices: [device()],
  ...overrides,
})

const unavailable = (status: string, reason: string, extra: Partial<GPUTelemetryResponse> = {}) =>
  response({ status, reason, schema: 'none', devices: [], ...extra })

const node = (data?: GPUTelemetryResponse, extra: { loading?: boolean; error?: string } = {}) =>
  renderToStaticMarkup(<NodeGPUTelemetryStrip input={{ data, ...extra }} />)
const workload = (data?: GPUTelemetryResponse, extra: { loading?: boolean; error?: string } = {}) =>
  renderToStaticMarkup(<WorkloadGPUTelemetryStrip input={{ data, ...extra }} />)

describe('NodeGPUTelemetryStrip', () => {
  it('renders an exclusive device with its Pod, provenance, measured metric and VRAM', () => {
    const html = node(response())
    expect(html).toContain('GPU 0')
    expect(html).toContain('NVIDIA A100-SXM4-40GB')
    expect(html).toContain('Exclusive')
    expect(html).toContain('ml/trainer-0')
    expect(html).toContain('UID verified')
    expect(html).toContain('72%')
    expect(html).toContain('graphics engine active')
    expect(html).toContain('12.0 GiB')
    expect(html).toContain('40.0 GiB')
    expect(html).toContain('Separate from the GPUs Kubernetes has allocated')
    expect(html).not.toContain('stale')
  })

  it('names the GPU_UTIL fallback and name-only attribution', () => {
    const html = node(response({ devices: [device({ computeMetricFamily: 'dev_gpu_util', provenance: 'pod_label_only', pod: { namespace: 'ml', name: 'p' } })] }))
    expect(html).toContain('GPU utilization')
    expect(html).not.toContain('graphics engine active')
    expect(html).toContain('Name matched')
  })

  it('keeps a fresh measured 0%', () => {
    expect(node(response({ devices: [device({ computePercent: 0 })] }))).toContain('0%')
  })

  it('never renders a missing compute or VRAM reading as 0', () => {
    const html = node(response({ devices: [device({ computePercent: undefined, computeMetricFamily: undefined, fbUsedBytes: undefined, fbTotalBytes: undefined })] }))
    expect(html).toContain('not reported')
    expect(html).not.toContain('0%')
    expect(html).not.toContain('0 B')
  })

  it('marks a stale reading with its age', () => {
    const html = node(response({ devices: [device({ fresh: false, sampleAgeSeconds: 720 })] }))
    expect(html).toContain('stale · 12m ago')
  })

  it('shows a shared device as device-scoped with its co-resident Pods', () => {
    const html = node(response({
      devices: [device({
        sharing: 'time_sliced', readingScope: 'device', provenance: 'device_only', pod: undefined,
        coResidentPods: [{ namespace: 'ml', name: 'a' }, { namespace: 'ml', name: 'b' }], coResidentWithheld: 2,
      })],
    }))
    expect(html).toContain('Time-sliced')
    expect(html).toContain('Shared by')
    expect(html).toContain('ml/a, ml/b')
    expect(html).toContain('+2 hidden')
    expect(html).toContain('Device only')
  })

  it('names only a count when every co-resident Pod is hidden', () => {
    const shared = (coResidentWithheld: number) => node(response({
      devices: [device({ sharing: 'time_sliced', readingScope: 'device', provenance: 'device_only', pod: undefined, coResidentPods: [], coResidentWithheld })],
    }))
    expect(shared(2)).toContain('Shared by 2 hidden Pods')
    expect(shared(1)).toContain('Shared by 1 hidden Pod<')
    expect(shared(2)).not.toContain('+2 hidden')
  })

  it('reads a response as the server sends it', () => {
    const html = node(demoNodeResponse as GPUTelemetryResponse)
    expect(html).toContain('radar-gpu-demo/train-uid')
    expect(html).toContain('UID verified')
    expect(html).toContain('Name matched')
    expect(html).toContain('83%')
    expect(html).toContain('Exclusive')
    expect(html).not.toContain('Sharing unknown')
  })

  it('says why a Pod is not shown when access is withheld or the UID mismatches', () => {
    expect(node(response({ devices: [device({ pod: undefined, provenance: 'device_only', readingScope: 'device', podAccessWithheld: true })] })))
      .toContain('Pod hidden')
    expect(node(response({ devices: [device({ pod: undefined, provenance: 'device_only', readingScope: 'device', attributionMismatch: true })] })))
      .toContain('does not match the live Pod')
  })

  it.each([
    ['mig', 'MIG 1g.5gb'],
    ['mps', 'MPS shared'],
    ['hami', 'Shared vGPU (HAMi)'],
    ['dra', 'DRA'],
    ['unknown', 'Sharing unknown'],
    ['something-new', 'Sharing unknown'],
  ])('labels sharing mode %s', (mode, label) => {
    expect(node(response({ devices: [device({ sharing: mode, migProfile: '1g.5gb', migInstanceId: '1' })] }))).toContain(label)
  })

  it.each([
    ['prometheus_unavailable', 'GPU activity not connected'],
    ['query_failed', 'GPU activity unavailable'],
    ['access_denied', 'GPU activity not permitted'],
    ['scope_unprovable', 'GPU activity withheld for this cluster'],
    ['no_dcgm_series', 'GPU activity not found: no DCGM Exporter metrics'],
    ['no_series_for_target', 'No GPU activity readings for this node'],
    ['no_gpu_requested', 'No GPU requested'],
    ['future_state', 'GPU activity state unknown'],
  ])('renders %s with its reason and no reading', (status, title) => {
    const html = node(unavailable(status, `reason for ${status}`))
    expect(html).toContain(title)
    expect(html).toContain(`reason for ${status}`)
    expect(html).not.toContain('%')
  })

  it('shows the reason an available answer left readings out', () => {
    const reason = 'Compute utilization series carrying the vgpu label were withheld; remaining readings are device-scoped.'
    const html = node(response({ reason }))
    expect(html).toContain(reason)
    expect(html).toContain('72%')
    expect(workload(response({ reason, target: { scope: 'workload', kind: 'Deployment', namespace: 'ml', name: 'trainer' }, pods: 1 }))).toContain(reason)
  })

  it('uses the cluster scope note when the scope was withheld', () => {
    const html = node(unavailable('scope_unprovable', 'r', { clusterScope: { state: 'several_clusters', note: 'Several clusters share this store.' } }))
    expect(html).toContain('data-cluster-scope="several_clusters"')
    expect(html).toContain('Several clusters share this store.')
  })

  it('renders loading and request errors without a reading', () => {
    expect(node(undefined, { loading: true })).toContain('Loading GPU activity')
    const html = node(undefined, { error: 'metrics connection changed; retry the request' })
    expect(html).toContain('GPU activity unavailable')
    expect(html).toContain('metrics connection changed')
  })
})

describe('WorkloadGPUTelemetryStrip', () => {
  const target = { scope: 'workload' as const, kind: 'Deployment', namespace: 'ml', name: 'trainer' }

  it('shows per-Pod readings on exclusive GPUs', () => {
    const html = workload(response({
      target, pods: 2,
      devices: [device(), device({ gpu: '1', uuid: 'GPU-bbbb', pod: { namespace: 'ml', name: 'trainer-1', uid: 'uid-2' }, computePercent: 0 })],
    }))
    expect(html).toContain('trainer-0')
    expect(html).toContain('trainer-1')
    expect(html).toContain('72%')
    expect(html).toContain('0%')
    expect(html).toContain('on gpu-node-1')
    expect(html).not.toContain('whole device')
  })

  it('shows a device-scope notice on a shared GPU and does not split it between Pods', () => {
    const html = workload(response({
      target, pods: 2,
      devices: [device({
        sharing: 'mps', readingScope: 'device', provenance: 'device_only', pod: undefined, computePercent: 60,
        coResidentPods: [{ namespace: 'ml', name: 'trainer-0' }, { namespace: 'ml', name: 'trainer-1' }],
      })],
    }))
    expect(html).toContain('data-reading-scope="device"')
    expect(html).toContain('This GPU is shared')
    expect(html).toContain('Compute · whole device')
    expect(html).toContain('60%')
    expect(html).not.toContain('30%')
  })

  it('does not call a GPU shared when its sharing is unknown', () => {
    const html = workload(response({
      target, pods: 1,
      devices: [device({
        sharing: 'unknown', readingScope: 'device', provenance: 'device_only', pod: undefined,
        coResidentPods: [{ namespace: 'ml', name: 'trainer-0' }],
      })],
    }))
    expect(html).toContain('Radar could not confirm whether this GPU is shared, so its reading covers the whole device.')
    expect(html).toContain('Pods on this GPU')
    expect(html).not.toContain('This GPU is shared')
    expect(html).not.toContain('Shared by')
  })

  it('says whole slice, not whole device, on a shared MIG slice', () => {
    const html = workload(response({
      target, pods: 2,
      devices: [device({
        sharing: 'time_sliced', migInstanceId: '3', migProfile: '1g.10gb', readingScope: 'device', provenance: 'device_only', pod: undefined,
        coResidentPods: [{ namespace: 'ml', name: 'trainer-0' }, { namespace: 'ml', name: 'trainer-1' }],
      })],
    }))
    expect(html).toContain('This MIG slice is shared, so its reading covers the whole slice')
    expect(html).toContain('Compute · whole slice')
    expect(html).not.toContain('whole device')
  })

  it('warns that a Pod reading may include other Pods when sharing is unconfirmed', () => {
    expect(workload(response({ target, pods: 1, devices: [device({ sharing: 'unknown' })] }))).toContain('could not confirm this GPU is unshared')
    expect(workload(response({ target, pods: 1, devices: [device()] }))).not.toContain('could not confirm')
    expect(workload(response({ target, pods: 1, devices: [device({ sharing: 'mig', migInstanceId: '1' })] }))).not.toContain('could not confirm')
    expect(node(response({ devices: [device({ sharing: 'unknown' })] }))).toContain('could not confirm this GPU is unshared')
  })

  it('says when the Pod list was capped', () => {
    expect(workload(response({ target, pods: 500, podsTotal: 640 }))).toContain('Read for 500 of 640 Pods.')
  })

  it('distinguishes a workload with no Pods from one with no readings', () => {
    expect(workload(unavailable('no_series_for_target', 'r', { target, pods: 0 }))).toContain('It has no running Pods right now.')
    const html = workload(unavailable('no_series_for_target', 'No curated readings matched.', { target, pods: 3 }))
    expect(html).toContain('No GPU activity readings for this workload')
    expect(html).toContain('No curated readings matched.')
  })

  it('renders access_denied from a 403 body', () => {
    const html = workload(unavailable('access_denied', 'GPU telemetry for a workload requires permission.', { target, error: 'GPU telemetry for a workload requires permission.' }))
    expect(html).toContain('GPU activity not permitted')
    expect(html).not.toContain('%')
  })
})

const advisoryDevice = (overrides: Partial<GPUAdvisoryDevice> = {}): GPUAdvisoryDevice => ({
  node: 'gpu-node-1',
  gpu: '0',
  sharing: 'exclusive',
  pod: { namespace: 'ml', name: 'trainer-0', uid: 'uid-1' },
  computeMetricFamily: 'gr_engine_util_ratio',
  fire: false,
  ...overrides,
})

const advisoryResponse = (devices: GPUAdvisoryDevice[], overrides: Partial<GPUAdvisoryResponse> = {}): GPUAdvisoryResponse => ({
  status: 'available', windowSeconds: 86400, thresholdPercent: 5, devices, ...overrides,
})

const withAdvisory = (advisory?: GPUAdvisoryInput) =>
  renderToStaticMarkup(<WorkloadGPUTelemetryStrip input={{ data: response() }} advisory={advisory} />)

const fired = advisoryDevice({ fire: true, p95Percent: 1.84, p50Percent: 0, vramUsedBytes: 12 * GiB, windowStart: 1_699_913_600, windowEnd: 1_700_000_000 })

describe('WorkloadGPUTelemetryStrip efficiency advisory', () => {
  it('shows nothing when the advisory is off', () => {
    expect(withAdvisory(undefined)).not.toContain('Efficiency advisory')
  })

  it('fires as compute-quiet with the measured metric, percentiles and VRAM as a fact', () => {
    const html = withAdvisory({ data: advisoryResponse([fired]) })
    expect(html).toContain('Efficiency advisory')
    expect(html).toContain('Compute-quiet: GPU compute under 5% for 24h')
    expect(html).toContain('Graphics engine active: p95 1.8%, p50 0%')
    expect(html).toContain('VRAM in use at the latest reading: 12.0 GiB')
    expect(html).not.toMatch(/memory-resident|waste/i)
    expect(html).not.toContain('Scale on Overview')
  })

  it('points to the scale action only when the server sent a reviewed scale action', () => {
    const onOpenScale = () => {}
    const pointer = [{ action_id: 'apps/Deployment/scale', target: { namespace: 'ml', name: 'trainer' }, evidence: ['gpu_advisory:compute_quiet'] }]
    expect(withAdvisory({ data: advisoryResponse([fired], { reviewedActions: pointer }), scaleKind: 'Deployment', onOpenScale })).toContain('If this Deployment is no longer needed, scaling it to 0 releases its GPUs.')
    expect(withAdvisory({ data: advisoryResponse([fired]), scaleKind: 'Deployment', onOpenScale })).not.toContain('Scale on Overview')
  })

  it.each([
    ['activity_above_threshold', 'was at or above 5% in the last 24h'],
    ['time_sliced', 'shared or partitioned: Time-sliced'],
    ['mig', 'shared or partitioned: MIG'],
    ['hami', 'shared or partitioned: Shared vGPU (HAMi)'],
    ['sharing_unknown', 'could not confirm this GPU is unshared'],
    ['window_incomplete', 'does not have 24h of readings'],
    ['sample_gap', 'stopped for more than ten minutes'],
    ['stale', 'older than five minutes'],
    ['pod_label_only', 'by name only'],
    ['device_only', 'not attributed to this Pod'],
    ['device_unknown', 'do not name the physical GPU'],
    ['pod_recreated', 'recreated in the last 24h'],
    ['migrated', 'moved to another GPU or node'],
    ['serving', 'Inference servers'],
  ])('names the %s suppression plainly in validation mode', (reason, text) => {
    const html = withAdvisory({ data: advisoryResponse([advisoryDevice({ reason })]), showReasons: true })
    expect(html).toContain('No advisory:')
    expect(html).toContain(text)
    expect(html).not.toContain('Compute-quiet')
  })

  it('shows only firing GPUs when the operator turned it on outside validation', () => {
    const html = withAdvisory({ data: advisoryResponse([fired, advisoryDevice({ gpu: '1', reason: 'activity_above_threshold' })]) })
    expect(html).toContain('Compute-quiet: GPU compute under 5% for 24h')
    expect(html).not.toContain('No advisory:')
    expect(html).not.toContain('GPU 1')
    expect(withAdvisory({ data: advisoryResponse([advisoryDevice({ reason: 'activity_above_threshold' })]) })).not.toContain('Efficiency advisory')
  })

  it('says what to configure when readings carry no pod_uid, in either mode, and names the GPU in validation', () => {
    const on = withAdvisory({ data: advisoryResponse([advisoryDevice({ reason: 'no_pod_uid' })]) })
    expect(on).toContain('--kubernetes-enable-pod-uid')
    expect(on).not.toContain('No advisory:')
    const html = withAdvisory({ data: advisoryResponse([advisoryDevice({ reason: 'no_pod_uid' })]), showReasons: true })
    expect(html).toContain('GPU efficiency advisories need Pod UIDs on GPU readings')
    expect(html).toContain('--kubernetes-enable-pod-uid')
    expect(html).toContain('dcgmExporter.env')
    expect(html).toContain('trainer-0 · GPU 0 on gpu-node-1')
    expect(html).toContain('No advisory: no Pod UID on readings.')
  })

  it('asks for Pod UIDs only about a GPU that has a Pod', () => {
    const html = withAdvisory({ data: advisoryResponse([advisoryDevice({ pod: undefined, reason: 'no_pod_uid' })]), showReasons: true })
    expect(html).not.toContain('--kubernetes-enable-pod-uid')
    expect(html).not.toContain('no Pod UID on readings')
    expect(html).toContain('No advisory: Readings are not attributed to any Pod.')
  })

  it('shows only decisions about a GPU and Pod the current readings show', () => {
    const replaced = withAdvisory({ data: advisoryResponse([advisoryDevice({ fire: true, pod: { namespace: 'ml', name: 'trainer-0', uid: 'uid-old' } })]) })
    expect(replaced).not.toContain('Compute-quiet')
    const elsewhere = withAdvisory({ data: advisoryResponse([advisoryDevice({ fire: true, gpu: '3', uuid: 'GPU-zzzz' })]) })
    expect(elsewhere).not.toContain('Compute-quiet')
  })

  it('drops the scale pointer when part of the advice no longer matches the readings', () => {
    const pointer = [{ action_id: 'apps/Deployment/scale', target: { namespace: 'ml', name: 'trainer' }, evidence: ['gpu_advisory:compute_quiet'] }]
    const gone = advisoryDevice({ fire: true, gpu: '1', uuid: 'GPU-gone', pod: { namespace: 'ml', name: 'trainer-1', uid: 'uid-2' } })
    const html = withAdvisory({ data: advisoryResponse([fired, gone], { reviewedActions: pointer }), scaleKind: 'Deployment', onOpenScale: () => {} })
    expect(html).toContain('Compute-quiet')
    expect(html).not.toContain('Scale on Overview')
  })

  it('drops the scale pointer when the readings show a GPU the advice did not judge', () => {
    const pointer = [{ action_id: 'apps/Deployment/scale', target: { namespace: 'ml', name: 'trainer' }, evidence: ['gpu_advisory:compute_quiet'] }]
    const busy = device({ gpu: '1', uuid: 'GPU-bbbb', pod: { namespace: 'ml', name: 'trainer-1', uid: 'uid-2' } })
    const html = renderToStaticMarkup(
      <WorkloadGPUTelemetryStrip input={{ data: response({ devices: [device(), busy] }) }} advisory={{ data: advisoryResponse([fired], { reviewedActions: pointer }), scaleKind: 'Deployment', onOpenScale: () => {} }} />,
    )
    expect(html).toContain('Compute-quiet')
    expect(html).not.toContain('Scale on Overview')
  })

  it('says a refresh failed and drops the scale pointer while the advice is stale', () => {
    const pointer = [{ action_id: 'apps/Deployment/scale', target: { namespace: 'ml', name: 'trainer' }, evidence: ['gpu_advisory:compute_quiet'] }]
    const html = withAdvisory({ data: advisoryResponse([fired], { reviewedActions: pointer }), stale: true, refreshNotice: <p>Last refresh failed</p>, scaleKind: 'Deployment', onOpenScale: () => {} })
    expect(html).toContain('Last refresh failed')
    expect(html).toContain('Compute-quiet')
    expect(html).not.toContain('Scale on Overview')
  })

  it('has no scale control for a caller who cannot scale', () => {
    const pointer = [{ action_id: 'apps/Deployment/scale', target: { namespace: 'ml', name: 'trainer' }, evidence: ['gpu_advisory:compute_quiet'] }]
    expect(withAdvisory({ data: advisoryResponse([fired], { reviewedActions: pointer }), scaleKind: 'Deployment' })).not.toContain('Scale on Overview')
  })

  it('adds nothing when the advisory read is not available', () => {
    expect(withAdvisory({ data: advisoryResponse([], { status: 'query_failed', reason: 'timeout' }) })).not.toContain('Efficiency advisory')
  })
})

describe('NodeGPUTelemetryStrip efficiency advisory', () => {
  const nodeDevices = [device(), device({ gpu: '1', uuid: 'GPU-bbbb', pod: { namespace: 'ml', name: 'busy-0', uid: 'uid-2' } })]
  const nodeAdvisory = (devices: GPUAdvisoryDevice[]) => advisoryResponse(devices)
  const quiet = advisoryDevice({ uuid: 'GPU-aaaa', fire: true, pod: { namespace: 'ml', name: 'trainer-0', uid: 'uid-1' }, workload: { kind: 'Deployment', group: 'apps', name: 'trainer' } })
  const busy = advisoryDevice({ gpu: '1', uuid: 'GPU-bbbb', pod: { namespace: 'ml', name: 'busy-0', uid: 'uid-2' }, reason: 'activity_above_threshold' })
  const withNodeAdvisory = (advisory?: NodeGPUAdvisoryInput) =>
    renderToStaticMarkup(<NodeGPUTelemetryStrip input={{ data: response({ devices: nodeDevices }) }} advisory={advisory} />)
  const row = (html: string, gpu: string) => html.split(`data-gpu-device="${gpu}"`)[1]?.split('data-gpu-device=')[0] ?? ''

  it('shows no badge while the advisory is off', () => {
    expect(withNodeAdvisory(undefined)).not.toContain('compute-quiet')
  })

  it('badges the firing device, names its Pod and links to its workload', () => {
    const html = withNodeAdvisory({ data: nodeAdvisory([quiet, busy]), onOpenTarget: () => {} })
    expect(row(html, '0')).toContain('compute-quiet 24h')
    expect(row(html, '0')).toContain('Compute-quiet: GPU compute under 5% for 24h')
    expect(row(html, '0')).toContain('ml/trainer-0')
    expect(row(html, '0')).toContain('Open Deployment trainer')
    expect(row(html, '1')).not.toContain('compute-quiet')
    expect(html).not.toContain('No advisory:')
  })

  it('does not label a Pod that took the GPU after the advisory was read', () => {
    const html = renderToStaticMarkup(<NodeGPUTelemetryStrip input={{ data: response({ devices: [device({ pod: { namespace: 'ml', name: 'newcomer', uid: 'uid-9' } })] }) }} advisory={{ data: nodeAdvisory([quiet]), onOpenTarget: () => {} }} />)
    expect(html).not.toContain('compute-quiet')
  })

  it('links to the Pod when it has no workload', () => {
    const html = withNodeAdvisory({ data: nodeAdvisory([{ ...quiet, workload: undefined }]), onOpenTarget: () => {} })
    expect(row(html, '0')).toContain('Open Pod trainer-0')
  })

  it('says why each other device did not fire in validation mode', () => {
    const denied = advisoryDevice({ gpu: '1', uuid: 'GPU-bbbb', pod: undefined, reason: 'access_denied' })
    expect(row(withNodeAdvisory({ data: nodeAdvisory([quiet, busy]), showReasons: true }), '1')).toContain('No advisory: GPU compute (graphics engine active) was at or above 5%')
    expect(row(withNodeAdvisory({ data: nodeAdvisory([quiet, denied]), showReasons: true }), '1')).toContain('No advisory: Its Pod is outside your access.')
  })

  it('matches each MIG slice to its own decision', () => {
    const slices = [device({ migInstanceId: '1', migComputeInstanceId: '0', gpu: '0' }), device({ migInstanceId: '2', migComputeInstanceId: '0', gpu: '0' })]
    const html = renderToStaticMarkup(<NodeGPUTelemetryStrip input={{ data: response({ devices: slices }) }} advisory={{ showReasons: true, data: advisoryResponse([
      advisoryDevice({ uuid: 'GPU-aaaa', migInstanceId: '1', migComputeInstanceId: '0', reason: 'mig' }),
      advisoryDevice({ uuid: 'GPU-aaaa', migInstanceId: '2', migComputeInstanceId: '0', reason: 'stale' }),
    ]) }} />)
    expect(html).toContain('shared or partitioned: MIG')
    expect(html).toContain('older than five minutes')
  })

  it('shows the Pod UID setup hint once, in either mode, and a line per GPU in validation', () => {
    const noUID = [advisoryDevice({ uuid: 'GPU-aaaa', reason: 'no_pod_uid' }), { ...busy, reason: 'no_pod_uid' }]
    for (const showReasons of [false, true]) {
      const html = withNodeAdvisory({ data: nodeAdvisory(noUID), showReasons })
      expect(html.split('--kubernetes-enable-pod-uid').length).toBe(2)
      expect(html.split('No advisory: no Pod UID on readings.').length).toBe(showReasons ? 3 : 1)
    }
  })

  it('asks for Pod UIDs only about a GPU that has a Pod', () => {
    const idle = advisoryDevice({ gpu: '1', uuid: 'GPU-bbbb', pod: undefined, reason: 'no_pod_uid' })
    const html = renderToStaticMarkup(<NodeGPUTelemetryStrip input={{ data: response({ devices: [device(), device({ gpu: '1', uuid: 'GPU-bbbb', pod: undefined, provenance: 'device_only' })] }) }} advisory={{ data: nodeAdvisory([quiet, idle]), showReasons: true }} />)
    expect(html).not.toContain('--kubernetes-enable-pod-uid')
    expect(row(html, '1')).toContain('No advisory: Readings are not attributed to any Pod.')
  })

  it('says a refresh of the advisory failed', () => {
    expect(withNodeAdvisory({ data: nodeAdvisory([quiet, busy]), refreshNotice: <p>Last refresh failed</p> })).toContain('Last refresh failed')
  })

  it('adds nothing when the advisory read is not available', () => {
    expect(withNodeAdvisory({ data: advisoryResponse([], { status: 'query_failed' }), showReasons: true })).not.toContain('advisory')
  })
})
