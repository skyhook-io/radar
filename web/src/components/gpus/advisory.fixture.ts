import type { GPUAdvisoriesResponse, GPUAdvisoryRow } from '../../api/gpus'

export const ADVISORY_CLASS = 'gpu/nvidia/nvidia-l4/exclusive/nvidia.com-gpu'

export function firingGPU(pod: string, uuid: string, p95 = 1.2) {
  return {
    node: 'gpu-1', gpu: '0', uuid, modelName: 'NVIDIA L4', sharing: 'exclusive', fire: true,
    pod: { namespace: 'ml', name: pod, uid: `uid-${pod}` }, p50Percent: 0, p95Percent: p95,
    windowStart: 1_700_000_000, windowEnd: 1_700_086_400, evaluatedAt: 1_700_086_400,
  }
}

export const trainerRow: GPUAdvisoryRow = {
  workloadId: 'apps/Deployment/ml/trainer',
  workload: { kind: 'Deployment', group: 'apps', namespace: 'ml', name: 'trainer' },
  computeQuietGpus: 2,
  gpus: [firingGPU('trainer-0', 'GPU-a', 0.4), firingGPU('trainer-1', 'GPU-b', 1.2)],
}

export function advisoryFixture(overrides: Partial<GPUAdvisoriesResponse> = {}): GPUAdvisoriesResponse {
  return {
    context: 'test', generatedAt: '2026-12-11T00:00:00Z', status: 'available', mode: 'on',
    windowSeconds: 86_400, thresholdPercent: 5, refreshIntervalSeconds: 600,
    computeQuietGpus: 2, lowerBound: false,
    coverage: { judged: 3, total: 7, oldestEvaluatedAt: Math.floor(Date.now() / 1000) - 120 },
    classSplit: 'available',
    classes: [{ classId: ADVISORY_CLASS, requested: 7, active: 1, computeQuiet: 2, notJudged: 4, notJudgedByReason: { window_incomplete: 3, serving: 1 }, lowerBound: false }],
    rows: [trainerRow], rowsTotal: 1, selectedNamespaces: [],
    ...overrides,
  }
}

/** A firing GPU from a Radar that prices idle GPUs: rate, or null with why. */
export function pricedGPU(pod: string, uuid: string, rate: number | null, withheld?: string) {
  return {
    ...firingGPU(pod, uuid),
    idleGpuHourlyRate: rate,
    ...(withheld ? { idleGpuHourlyRateWithheld: withheld } : {}),
    basis: 'opencost_node_gpu_hourly_cost',
    currency: 'USD',
  }
}

export function idleGPUsFixture(overrides: Partial<NonNullable<GPUAdvisoriesResponse['idleGpus']>> = {}): NonNullable<GPUAdvisoriesResponse['idleGpus']> {
  return {
    quietGpus: 2, pricedGpus: 2, pricedHourlySubtotal: 5, currency: 'USD', withheldByReason: {},
    basis: 'opencost_node_gpu_hourly_cost',
    coverage: { status: 'available', lowerBound: false, judged: 3, total: 7 },
    ...overrides,
  }
}
