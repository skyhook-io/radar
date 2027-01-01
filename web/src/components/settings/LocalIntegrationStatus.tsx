import { useMetricsRelayChecking, useOpenCostSummary, usePrometheusStatus, type useArgoStatus } from '../../api/client'
import { costIntegrationUnavailableMessage, costSourceLabel } from '../cost/source'
import { describeLokiLabels, useLokiStatus } from '../../api/loki'
import { metricsSourceLine, sourceNote } from './openobserveStatus'
import type { IntegrationKind, IntegrationProfile } from './LocalConnectionSettings'
import { Badge, Collapse } from '@skyhook-io/k8s-ui'
import { useRef } from 'react'

export function LocalIntegrationStatus({ kind, profile, argo, busy, changedAt }: {
  kind: IntegrationKind
  profile: IntegrationProfile
  argo: ReturnType<typeof useArgoStatus>
  busy: boolean
  changedAt: number
}) {
  const prom = usePrometheusStatus(kind === 'metrics')
  const cost = useOpenCostSummary(kind === 'cost')
  const loki = useLokiStatus(kind === 'loki')
  const metricsChecking = useMetricsRelayChecking()
  const query = kind === 'metrics' ? prom : kind === 'cost' ? cost : kind === 'loki' ? loki : argo
  // Background polls keep the last status; only the first load, or a result
  // older than the latest saved integration change, reads as "Checking…".
  const checking = busy || (kind === 'metrics' && metricsChecking) || query.isPlaceholderData || (query.isFetching && !query.data) ||
    Math.max(query.dataUpdatedAt, query.errorUpdatedAt) < changedAt
  let status = 'Checking…'
  let detail: string | undefined
  let sourceTone: 'success' | 'warning' | 'neutral' | undefined
  if (!checking) {
    if (query.isError) status = 'Status unavailable'
    else if (kind === 'metrics' && prom.data) {
      const line = metricsSourceLine(prom.data.source)
      if (line) {
        status = line.status
        detail = line.detail
        sourceTone = line.tone
      } else {
        status = prom.data.connected ? 'Connected' : prom.data.gkeSystemMetrics ? 'GKE system metrics' : prom.data.discovering ? 'Discovering…' : 'Not connected'
        detail = prom.data.connected ? !profile.url ? `Discovered: ${prom.data.address}` : undefined : prom.data.gkeSystemMetrics ? undefined : prom.data.error
        const note = sourceNote(prom.data.source)
        if (note) detail = detail ? `${detail} · ${note}` : note
      }
    } else if (kind === 'argocd' && argo.data) {
      status = argo.data.connected ? argo.data.anonymous ? 'Connected · no token needed' : 'Connected' : argo.data.connecting ? 'Connecting…' : 'Not connected'
      detail = argo.data.reason ?? (argo.data.connected && !profile.url ? `Discovered: ${argo.data.address}` : undefined)
    } else if (kind === 'cost' && cost.data) {
      status = cost.data.available ? `Available · ${costSourceLabel(cost.data.source)}`
        : ['no_prometheus', 'no_cost_source', 'no_metrics'].includes(cost.data.reason ?? '') ? 'No cost data' : 'Unavailable'
      detail = cost.data.reason ? costIntegrationUnavailableMessage(cost.data.reason) : undefined
    } else if (kind === 'loki' && loki.data) {
      const d = loki.data
      status = d.connected ? 'Connected' : d.discovering ? 'Discovering…' : 'Not connected'
      detail = d.connected
        ? [d.source === 'discovered' && `Discovered: ${d.address}`, d.labels && `Stream labels: ${describeLokiLabels(d.labels)}`, d.historyReason].filter(Boolean).join('. ')
        : d.error
    }
  }
  const lastDetail = useRef({ text: detail, visible: !!detail })
  if (!checking) lastDetail.current = { text: detail ?? lastDetail.current.text, visible: !!detail }
  const configured = !!(profile.url || profile.secretSet || profile.headerKeys.length || profile.clusterId || profile.mode === 'prometheus')
  const failed = !checking && (query.isError || configured && ['Not connected', 'Unavailable', 'No cost data'].includes(status))
  return (
    <div role="group" className="contents text-xs text-theme-text-secondary" aria-label="Current connection">
      <Badge severity={sourceTone ?? (status.startsWith('Connected') || status.startsWith('Available') ? 'success' : failed ? 'warning' : 'neutral')}>{status}</Badge>
      <Collapse open={lastDetail.current.visible} className="basis-full min-w-0">
        <p className={`break-words text-theme-text-tertiary ${checking ? 'invisible' : ''}`}>{lastDetail.current.text}</p>
      </Collapse>
    </div>
  )
}
