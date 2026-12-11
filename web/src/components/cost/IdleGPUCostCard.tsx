import type { ReactNode } from 'react'
import { ArrowRight, Cpu } from 'lucide-react'
import { CertaintyGlyph } from '@skyhook-io/k8s-ui'
import { STATE_TITLES } from '@skyhook-io/k8s-ui/components/resources/GPUTelemetryStrip'
import { useCapabilities } from '../../api/client'
import { useGPUAdvisories, useGPUSidebarDiscovery } from '../../api/gpus'
import { useIsFeatureDisabled } from '../../context/NavCustomization'
import { advisoryWindowLabel, formatComputeQuietCount, formatWithheldReasons } from '../gpus/advisory'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { formatCostPerHour } from './format'

export const GPU_ADVISORY_DOCS_URL = 'https://github.com/skyhook-io/radar/blob/main/docs/gpu-telemetry.md#efficiency-advisory'

/**
 * The Cost tab's idle-GPU figure: GPUs the efficiency advisory found
 * compute-quiet and their hourly price. A card of its own, never added to or
 * netted against the allocated, unallocated or unused-request figures.
 */
export function IdleGPUCostCard() {
  const gpusDisabled = useIsFeatureDisabled('gpus')
  const discovery = useGPUSidebarDiscovery({ enabled: !gpusDisabled })
  const discovered = discovery.data?.discovered === true
  const advisories = useGPUAdvisories({ enabled: discovered })
  const { data: capabilities } = useCapabilities()
  const navigate = useWorkspaceNavigate()
  if (gpusDisabled || !discovered || !advisories.supported) return null

  const advisory = advisories.current
  const window = advisory ? advisoryWindowLabel(advisory) : '24h'
  const title = `Idle GPUs (compute-quiet ${window})`
  const openGPUs = (
    <button
      type="button"
      onClick={() => navigate('/gpus')}
      className="inline-flex items-center gap-1 text-xs font-medium text-accent-text hover:text-theme-text-primary transition-colors"
    >
      View GPUs
      <ArrowRight className="h-3 w-3" />
    </button>
  )

  let body: ReactNode
  if (capabilities?.gpuAdvisory !== true) {
    body = (
      <p data-idle-gpus="advisory-off" className="text-xs text-theme-text-secondary">
        Turn on the GPU efficiency advisory to count GPUs that sat compute-quiet for 24 hours and price them. Your Radar operator turns it on
        with <code>RADAR_GPU_ADVISORY=on</code>.{' '}
        <a href={GPU_ADVISORY_DOCS_URL} target="_blank" rel="noreferrer" className="text-accent hover:underline">
          How the advisory works
        </a>
      </p>
    )
  } else if (!advisory) {
    body = (
      <p className="text-xs text-theme-text-tertiary">{advisories.isLoading ? 'Loading…' : 'The GPU efficiency advisory could not be read.'}</p>
    )
  } else if (advisory.status === 'pod_cache_scoped') {
    body = (
      <p className="text-xs text-theme-text-tertiary">
        Radar watches Pods in some namespaces only, so it cannot prove a GPU is unshared. GPU activity is not judged.
      </p>
    )
  } else if (advisory.status === 'prometheus_unavailable') {
    body = <p className="text-xs text-theme-text-tertiary">{STATE_TITLES.prometheus_unavailable}. GPU activity is not judged.</p>
  } else {
    body = <IdleGPUFigure advisory={advisory} pricing={advisories.pricing} window={window} />
  }

  return (
    <div data-idle-gpus-card className="rounded-lg border border-theme-border bg-theme-surface/50 p-4">
      <div className="mb-2 flex items-center justify-between gap-2">
        <span className="flex items-center gap-1.5 text-xs font-medium text-theme-text-secondary">
          <Cpu className="h-3.5 w-3.5 text-theme-text-tertiary" />
          {title}
        </span>
        {openGPUs}
      </div>
      {body}
    </div>
  )
}

function IdleGPUFigure({
  advisory,
  pricing,
  window,
}: {
  advisory: NonNullable<ReturnType<typeof useGPUAdvisories>['current']>
  pricing: boolean
  window: string
}) {
  const idle = pricing ? advisory.idleGpus : undefined
  const quiet = advisory.computeQuietGpus
  const lb = advisory.lowerBound
  if (quiet === 0) {
    const { judged, total } = advisory.coverage
    return (
      <p data-idle-gpus="none" className="text-xs text-theme-text-tertiary">
        {judged === 0
          ? 'No GPU has been judged yet. GPUs shows why.'
          : `None of ${lb ? '≥' : ''}${judged.toLocaleString()} judged GPUs${total != null ? ` (of ${lb ? '≥' : ''}${total.toLocaleString()})` : ''} was compute-quiet for ${window}.`}
      </p>
    )
  }
  const withheld = idle ? formatWithheldReasons(idle.withheldByReason) : ''
  return (
    <div className="space-y-1.5">
      <div className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5">
        <span className="text-sm font-semibold tabular-nums text-theme-text-primary">{formatComputeQuietCount(quiet, lb)}</span>
        {lb && <CertaintyGlyph certainty="lower_bound" title="Pod visibility is partial, so the count is at least its value." />}
        {!idle ? (
          <span data-idle-gpus="no-pricing" className="text-xs text-theme-text-tertiary">
            Hourly prices need a newer Radar.
          </span>
        ) : idle.pricedHourlySubtotal != null ? (
          <span data-idle-gpus="priced" className="text-xs text-theme-text-secondary tabular-nums">
            <span className="text-sm font-semibold text-theme-text-primary">{formatCostPerHour(idle.pricedHourlySubtotal, idle.currency)}</span>{' '}
            for {idle.pricedGpus.toLocaleString()} of {idle.quietGpus.toLocaleString()} GPUs
          </span>
        ) : (
          <span data-idle-gpus="withheld" className="text-xs text-theme-text-tertiary">
            Price withheld: {withheld}
          </span>
        )}
      </div>
      <p className="text-xs text-theme-text-tertiary tabular-nums">
        Judged {lb ? '≥' : ''}
        {advisory.coverage.judged.toLocaleString()}
        {advisory.coverage.total != null && <> of {lb ? '≥' : ''}{advisory.coverage.total.toLocaleString()}</>} GPUs.
      </p>
      {idle && idle.pricedHourlySubtotal != null && idle.pricedGpus < idle.quietGpus && (
        <p className="text-xs text-theme-text-tertiary">Withheld: {withheld}</p>
      )}
      {idle && (
        <p className="text-[11px] text-theme-text-tertiary">
          Each GPU is priced once at its node's OpenCost per-GPU rate. Separate from the other figures here and in no total; an hourly
          price, not savings.
        </p>
      )}
    </div>
  )
}
