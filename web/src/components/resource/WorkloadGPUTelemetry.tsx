import { WorkloadGPUTelemetryStrip } from '@skyhook-io/k8s-ui/components/resources/GPUTelemetryStrip'
import { workloadRequestsDcgmGpu } from '@skyhook-io/k8s-ui/utils/extended-resources'
import { useWorkloadGPUTelemetry } from '../../api/gpus'
import { RefreshFailedNotice } from '../workspace/layout'

export function WorkloadGPUTelemetry({ kind, namespace, name, resource }: {
  kind: string
  namespace: string
  name: string
  resource: any
}) {
  const requestsGpu = workloadRequestsDcgmGpu(resource)
  const query = useWorkloadGPUTelemetry(kind, namespace, name, requestsGpu)
  if (!requestsGpu || !query.supported) return null
  return (
    <section aria-label="GPU utilization" className="mb-4 space-y-2">
      <h3 className="text-[11px] font-semibold uppercase tracking-wider text-theme-text-tertiary">GPU utilization</h3>
      <WorkloadGPUTelemetryStrip input={{ data: query.data, loading: query.isLoading, error: query.error?.message, refreshNotice: <RefreshFailedNotice queries={[query]} />, updatedAt: query.dataUpdatedAt }} />
    </section>
  )
}
