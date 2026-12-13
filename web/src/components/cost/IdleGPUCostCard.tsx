import type { ReactNode } from 'react'
import { ArrowRight, Cpu, Info } from 'lucide-react'
import { CertaintyGlyph } from '@skyhook-io/k8s-ui'
import { STATE_TITLES } from '@skyhook-io/k8s-ui/components/resources/GPUTelemetryStrip'
import { useCapabilities } from '../../api/client'
import { useGPUAdvisories, useGPUSidebarDiscovery } from '../../api/gpus'
import { useIsFeatureDisabled } from '../../context/NavCustomization'
import { advisoryWindowLabel, formatComputeQuietCount, formatWithheldReasons } from '../gpus/advisory'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { formatCostPerHour, formatCost, COST_HOURS_PER_MONTH } from './format'
import { Tooltip } from '../ui/Tooltip'

export const GPU_ADVISORY_DOCS_URL = 'https://github.com/skyhook-io/radar/blob/main/docs/gpu-telemetry.md#efficiency-advisory'

/**
 * The Cost tab's compute-quiet GPU figure: GPUs the efficiency advisory found
 * compute-quiet and their hourly price, on one line with the caveats in a
 * hint. A card of its own, never added to or netted against the allocated,
 * unallocated or unused-request figures.
 */
export function IdleGPUCostCard() {
  const gpusDisabled = useIsFeatureDisabled('gpus')
  const discovery = useGPUSidebarDiscovery({ enabled: !gpusDisabled })
  const discovered = discovery.data?.discovered === true
  const advisories = useGPUAdvisories({ enabled: discovered, prices: true })
  const { data: capabilities } = useCapabilities()
  const navigate = useWorkspaceNavigate()
  if (gpusDisabled || !discovered || !advisories.supported) return null

  const advisory = advisories.current
  const window = advisory ? advisoryWindowLabel(advisory) : '24h'
  const title = `Compute-quiet GPUs (${window})`

  let body: ReactNode
  if (capabilities?.gpuAdvisory !== true) {
    body = (
      <span data-idle-gpus="advisory-off" className="text-xs text-theme-text-secondary">
        Turn on the GPU efficiency advisory to count GPUs that sat compute-quiet for 24 hours and price them. Your Radar operator turns it on
        with <code>RADAR_GPU_ADVISORY=on</code>.{' '}
        <a href={GPU_ADVISORY_DOCS_URL} target="_blank" rel="noreferrer" className="text-accent hover:underline">
          How the advisory works
        </a>
      </span>
    )
  } else if (!advisory) {
    body = (
      <span className="text-xs text-theme-text-tertiary">{advisories.isLoading ? 'Loading…' : 'The GPU efficiency advisory could not be read.'}</span>
    )
  } else if (advisory.status === 'pod_cache_scoped') {
    body = (
      <span className="text-xs text-theme-text-tertiary">
        Radar watches Pods in some namespaces only, so it cannot prove a GPU is unshared. GPU activity is not judged.
      </span>
    )
  } else if (advisory.status === 'prometheus_unavailable') {
    body = <span className="text-xs text-theme-text-tertiary">{STATE_TITLES.prometheus_unavailable}. GPU activity is not judged.</span>
  } else {
    body = <IdleGPUFigure advisory={advisory} advisories={advisories} window={window} />
  }

  return (
    <div data-idle-gpus-card className="flex flex-wrap items-center gap-x-3 gap-y-1 rounded-lg border border-theme-border bg-theme-surface/50 px-4 py-3">
      <span className="flex items-center gap-1.5 text-xs font-medium text-theme-text-secondary">
        <Cpu className="h-3.5 w-3.5 text-theme-text-tertiary" />
        {title}
      </span>
      <span className="flex min-w-0 flex-1 flex-wrap items-center gap-x-1.5 gap-y-0.5">{body}</span>
      <button
        type="button"
        onClick={() => navigate('/gpus')}
        className="inline-flex items-center gap-1 text-xs font-medium text-accent-text hover:text-theme-text-primary transition-colors"
      >
        View GPUs
        <ArrowRight className="h-3 w-3" />
      </button>
    </div>
  )
}

function IdleGPUFigure({
  advisory,
  advisories,
  window,
}: {
  advisory: NonNullable<ReturnType<typeof useGPUAdvisories>['current']>
  advisories: Pick<ReturnType<typeof useGPUAdvisories>, 'pricesSupported' | 'pricing' | 'pricesFailed'>
  window: string
}) {
  const idle = advisories.pricing ? advisory.idleGpus : undefined
  const quiet = advisory.computeQuietGpus
  const lb = advisory.lowerBound
  const { judged, total } = advisory.coverage
  const judgedText = `Judged ${lb ? '≥' : ''}${judged.toLocaleString()}${total != null ? ` of ${lb ? '≥' : ''}${total.toLocaleString()}` : ''} GPUs.`
  if (quiet === 0) {
    return (
      <span data-idle-gpus="none" className="text-xs text-theme-text-tertiary">
        {judged === 0
          ? 'No GPU has been judged yet. GPUs shows why.'
          : `None of ${lb ? '≥' : ''}${judged.toLocaleString()} judged GPUs${total != null ? ` (of ${lb ? '≥' : ''}${total.toLocaleString()})` : ''} was compute-quiet for ${window}.`}
      </span>
    )
  }
  const withheld = idle ? formatWithheldReasons(idle.withheldByReason) : ''
  const hint = [
    judgedText,
    idle && idle.pricedHourlySubtotal != null && idle.pricedGpus < idle.quietGpus && `Withheld: ${withheld}.`,
    idle && "Each GPU is priced once at its node's OpenCost per-GPU rate. Separate from the other figures here and in no total; an hourly price, not savings.",
    idle && idle.pricedHourlySubtotal != null &&
      `The monthly figure assumes these GPUs stay compute-quiet all month at today's price (× ${COST_HOURS_PER_MONTH} hours).`,
  ]
    .filter(Boolean)
    .join(' ')
  return (
    <>
      <span className="text-sm font-semibold tabular-nums text-theme-text-primary">{formatComputeQuietCount(quiet, lb)}</span>
      {lb && <CertaintyGlyph certainty="lower_bound" title="Pod visibility is partial, so the count is at least its value." />}
      {!advisories.pricesSupported ? (
        <span data-idle-gpus="no-pricing" className="text-xs text-theme-text-tertiary">
          · Hourly prices need a newer Radar.
        </span>
      ) : advisories.pricesFailed ? (
        <span data-idle-gpus="price-failed" className="text-xs text-theme-text-tertiary">
          · Prices could not be read.
        </span>
      ) : !idle ? null : idle.pricedHourlySubtotal != null ? (
        <span data-idle-gpus="priced" className="text-xs text-theme-text-secondary tabular-nums">
          ·{' '}
          <span className="text-sm font-semibold text-theme-text-primary">{formatCostPerHour(idle.pricedHourlySubtotal, idle.currency)}</span>{' '}
          (≈ {formatCost(idle.pricedHourlySubtotal * COST_HOURS_PER_MONTH, idle.currency)}/mo) for {idle.pricedGpus.toLocaleString()} of{' '}
          {idle.quietGpus.toLocaleString()} priced
        </span>
      ) : (
        <span data-idle-gpus="withheld" className="text-xs text-theme-text-tertiary">
          · Price withheld: {withheld}
        </span>
      )}
      <Tooltip content={hint} className="max-w-[320px] whitespace-normal text-left" delay={150}>
        <button type="button" data-idle-gpus-hint aria-label={hint} className="flex items-center text-theme-text-tertiary hover:text-theme-text-secondary">
          <Info className="h-3.5 w-3.5" />
        </button>
      </Tooltip>
    </>
  )
}
