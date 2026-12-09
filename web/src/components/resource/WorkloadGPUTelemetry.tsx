import { WorkloadGPUTelemetryStrip } from '@skyhook-io/k8s-ui/components/resources/GPUTelemetryStrip'
import { workloadRequestsDcgmGpu } from '@skyhook-io/k8s-ui/utils/extended-resources'
import { useWorkloadGPUAdvisory, useWorkloadGPUTelemetry } from '../../api/gpus'
import { RefreshFailedNotice } from '../workspace/layout'

// Kinds whose Overview carries a scale action that can take them to 0.
const SCALABLE_KINDS = new Set(['deployment', 'statefulset'])

export function WorkloadGPUTelemetry({ kind, namespace, name, resource, onOpenScale }: {
  kind: string
  namespace: string
  name: string
  resource: any
  onOpenScale?: () => void
}) {
  const requestsGpu = workloadRequestsDcgmGpu(resource)
  const query = useWorkloadGPUTelemetry(kind, namespace, name, requestsGpu)
  const advisory = useWorkloadGPUAdvisory(kind, namespace, name, requestsGpu && query.data?.status === 'available')
  if (!requestsGpu || !query.supported) return null
  const scaleKind = SCALABLE_KINDS.has(kind.toLowerCase()) ? (resource?.kind ?? kind) : undefined
  return (
    <section aria-label="GPU activity" className="mb-4 space-y-2">
      <h3 className="text-[11px] font-semibold uppercase tracking-wider text-theme-text-tertiary">GPU activity</h3>
      <WorkloadGPUTelemetryStrip
        input={{ data: query.data, loading: query.isLoading, error: query.error?.message, refreshNotice: <RefreshFailedNotice queries={[query]} />, updatedAt: query.dataUpdatedAt }}
        advisory={advisory.on ? { data: advisory.data, scaleKind, onOpenScale, showReasons: advisory.validation } : undefined}
      />
    </section>
  )
}
