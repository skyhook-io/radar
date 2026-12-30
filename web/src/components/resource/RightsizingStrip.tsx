import type { ReactNode } from 'react'
import { Link, useLocation } from 'react-router-dom'
import { ExternalLink, Gauge, HelpCircle } from 'lucide-react'
import { RightsizingScanLink } from '../rightsizing/RightsizingScanLink'
import {
  RightsizingEvidence,
  RightsizingEmptyState as EmptyState,
} from '@skyhook-io/k8s-ui/components/rightsizing/RightsizingEvidence'
import { ClusterScopeNote } from '@skyhook-io/k8s-ui/components/ui/ClusterScopeNote'
import { isClusterScopeWithheld } from '@skyhook-io/k8s-ui/types/cluster-scope'
import type { Relationships } from '@skyhook-io/k8s-ui'
import {
  usePrometheusRightsizing,
  usePrometheusStatus,
  useAutoPromConnect,
  type PrometheusRightsizing,
} from '../../api/client'
import { useVPARecommendation, type VPARecommendation } from '../../api/podVPA'
import { refToSelectedResource, resourcePath, withCrossViewParams, type NavigateToResource } from '../../utils/navigation'
import { Tooltip } from '../ui/Tooltip'
import { metricsSourceLine } from '../settings/openobserveStatus'

const RIGHTSIZING_KINDS = new Set(['Deployment', 'StatefulSet', 'DaemonSet'])
export const RIGHTSIZING_DOCS_URL = 'https://radarhq.io/docs/features/rightsizing'
export const RIGHTSIZING_SUMMARY =
  'Evidence-based guidance for this workload, not a savings estimate or automatic change.'
export const RIGHTSIZING_METHODOLOGY =
  'Uses seven days of 5-minute samples: CPU P95 and memory maximum, plus 15% headroom. Reductions are staged and rounded to practical values; memory reductions also require verifiable restart history. Radar does not change requests.'

interface RightsizingProps {
  kind: string
  group?: string
  namespace: string
  name: string
  relationships?: Relationships | null
  onNavigateToResource?: NavigateToResource
}

export function useRightsizingSource() {
  useAutoPromConnect()
  const { data: status, isLoading: statusLoading } = usePrometheusStatus()
  const sourceName = metricsSourceLine(status?.source) ? 'OpenObserve' : 'Prometheus'
  return { connected: status?.connected === true, statusLoading, sourceName }
}

function useRightsizingEvidence({ kind, group, namespace, name, relationships }: RightsizingProps) {
  const source = useRightsizingSource()
  const supported = RIGHTSIZING_KINDS.has(kind) && (!group || group === 'apps')
  const query = usePrometheusRightsizing(kind, namespace, name, source.connected && supported)
  const vpa = useVPARecommendation(
    source.connected && supported ? { kind, group: 'apps', namespace, name } : undefined,
    relationships,
  )
  return { ...source, supported, vpa, ...query }
}

export function RightsizingPanel(props: RightsizingProps) {
  const state = useRightsizingEvidence(props)
  if (!state.supported) return null
  return (
    <RightsizingSection
      state={state}
      onNavigateToResource={props.onNavigateToResource}
      action={
        <RightsizingScanLink className="text-xs font-medium text-accent-text hover:underline">
          Scan visible workloads
        </RightsizingScanLink>
      }
    />
  )
}

export function RightsizingSection({ state, action, note, onNavigateToResource }: {
  state: RightsizingBodyState & { sourceName: string }
  action?: ReactNode
  note?: ReactNode
  onNavigateToResource?: NavigateToResource
}) {
  return (
    <section className="mx-auto w-full max-w-[1600px] rounded-lg border border-theme-border bg-theme-surface/50">
      <header className="flex flex-wrap items-start justify-between gap-3 border-b border-theme-border px-4 py-3">
        <div className="flex items-start gap-2">
          <Gauge className="mt-0.5 h-4 w-4 text-theme-text-tertiary" />
          <div>
            <div className="flex items-center gap-1.5">
              <h3 className="text-sm font-semibold text-theme-text-primary">
                Rightsizing · {state.sourceName}
              </h3>
              <Tooltip content={RIGHTSIZING_METHODOLOGY}>
                <HelpCircle className="h-3.5 w-3.5 text-theme-text-tertiary" />
              </Tooltip>
            </div>
            <p className="text-xs text-theme-text-tertiary">
              {RIGHTSIZING_SUMMARY}{' '}
              <a
                href={RIGHTSIZING_DOCS_URL}
                target="_blank"
                rel="noreferrer"
                className="inline-flex items-center gap-1 text-accent-text hover:underline"
              >
                How it works
                <ExternalLink className="h-3 w-3" />
              </a>
            </p>
          </div>
        </div>
        <div className="flex items-center gap-3">
          {!state.error && state.data && <RightsizingContext data={state.data} />}
          {action}
        </div>
      </header>
      <div className="p-4">
        <RightsizingBody state={state} compact={false} onNavigateToResource={onNavigateToResource} />
        {note}
      </div>
    </section>
  )
}

function hasRightsizingDiagnostic(data: PrometheusRightsizing): boolean {
  if (isClusterScopeWithheld(data.clusterScope)) return true
  if (data.rows.some((row) => Boolean(row.queryError) || row.liveInventoryUnavailable === true)) {
    return true
  }
  return Boolean(
    data.warnings?.some(
      (warning) =>
        warning.code === 'owner_metrics_query_failed' ||
        warning.code === 'pod_resize_infeasible' ||
        warning.code === 'pod_resize_error' ||
        warning.code === 'pod_resize_pending' ||
        warning.code.startsWith('cpu_') ||
        warning.code.startsWith('memory_'),
    ),
  )
}

export function RightsizingStrip(props: RightsizingProps) {
  const state = useRightsizingEvidence(props)
  if (!state.supported || !state.connected || (state.isLoading && !state.data)) return null
  if (!state.error) {
    if (!state.data) return null
    if (
      !hasRightsizingDiagnostic(state.data) &&
      (!state.data.sampleAvailable || state.data.rows.length === 0)
    ) {
      return null
    }
  }
  return (
    <section className="mb-3 rounded-lg border border-theme-border bg-theme-surface/40 p-3">
      <header className="mb-2 flex items-center justify-between gap-3">
        <div className="flex items-center gap-1.5">
          <h3 className="text-sm font-medium text-theme-text-primary">Rightsizing · {state.sourceName}</h3>
          <Tooltip content={RIGHTSIZING_METHODOLOGY}>
            <HelpCircle className="h-3.5 w-3.5 text-theme-text-tertiary" />
          </Tooltip>
        </div>
        {!state.error && state.data && <RightsizingContext data={state.data} compact />}
      </header>
      <RightsizingBody state={state} compact onNavigateToResource={props.onNavigateToResource} />
    </section>
  )
}

type RightsizingBodyState = Pick<
  ReturnType<typeof useRightsizingEvidence>,
  'statusLoading' | 'connected' | 'isLoading' | 'error' | 'data'
> & { vpa?: VPARecommendation }

export function RightsizingBody({
  state,
  compact,
  onNavigateToResource,
}: {
  state: RightsizingBodyState
  compact: boolean
  onNavigateToResource?: NavigateToResource
}) {
  if (state.statusLoading) {
    return <EmptyState text="Checking Prometheus connection…" loading />
  }
  if (!state.connected) {
    return <EmptyState text="Connect Prometheus to compare requests with observed demand." />
  }
  if (state.isLoading && !state.data) {
    return <EmptyState text="Analyzing seven days of workload demand…" loading />
  }
  if (state.error) {
    const message = state.error instanceof Error ? state.error.message : String(state.error)
    return <EmptyState text={`Rightsizing unavailable — ${message}`} />
  }
  if (!state.data) return null
  if (isClusterScopeWithheld(state.data.clusterScope)) {
    return <ClusterScopeNote scope={state.data.clusterScope} title="Recommendations withheld" />
  }
  const vpa = state.vpa && {
    ...state.vpa,
    label: <VPALink vpa={state.vpa.vpa} onNavigateToResource={onNavigateToResource} />,
  }
  return <RightsizingEvidence data={state.data} compact={compact} vpa={vpa} />
}

function VPALink({
  vpa,
  onNavigateToResource,
}: {
  vpa: VPARecommendation['vpa']
  onNavigateToResource?: NavigateToResource
}) {
  const { search } = useLocation()
  return (
    <Link
      to={withCrossViewParams(resourcePath(vpa), search)}
      onClick={(e) => {
        if (!onNavigateToResource || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) {
          return
        }
        e.preventDefault()
        onNavigateToResource(refToSelectedResource(vpa))
      }}
      className="text-accent-text hover:underline"
    >
      {vpa.name}
    </Link>
  )
}

function RightsizingContext({
  data,
  compact = false,
}: {
  data: PrometheusRightsizing
  compact?: boolean
}) {
  const evidence = data.ownerCoverage === 'ksm_history' ? 'retained ownership' : 'current pods only'
  return (
    <span className="text-[11px] text-theme-text-tertiary">
      {compact ? data.window : `Last ${data.window} · ${evidence}`}
    </span>
  )
}
