import { WorkloadGPUTelemetryStrip } from '@skyhook-io/k8s-ui/components/resources/GPUTelemetryStrip'
import { workloadRequestsGpu } from '@skyhook-io/k8s-ui/utils/extended-resources'
import { useWorkloadGPUTelemetry } from '../../api/gpus'

export function WorkloadGPUTelemetry({ kind, namespace, name, resource }: {
  kind: string
  namespace: string
  name: string
  resource: any
}) {
  const requestsGpu = workloadRequestsGpu(resource)
  const query = useWorkloadGPUTelemetry(kind, namespace, name, requestsGpu)
  if (!requestsGpu || !query.supported) return null
  return (
    <section aria-label="GPU utilization" className="mb-4 space-y-2">
      <h3 className="text-[11px] font-semibold uppercase tracking-wider text-theme-text-tertiary">GPU utilization</h3>
      <WorkloadGPUTelemetryStrip input={{ data: query.data, loading: query.isLoading, error: query.error?.message }} />
    </section>
  )
}
