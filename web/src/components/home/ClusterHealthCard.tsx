import type { ReactNode } from 'react'
import type { DashboardResponse, DashboardMetrics, DashboardCRDCount } from '../../api/client'
import type { ReadNameSet } from '@skyhook-io/k8s-ui/types/read-coverage'
import { HealthRing } from './HealthRing'
import {
  AlertTriangle, CheckCircle, XCircle,
  Cpu, MemoryStick, Database, Container, Globe, Network as NetworkIcon, Briefcase, Clock,
  ArrowRight, Server, Boxes, Shield, Info,
} from 'lucide-react'
import { clsx } from 'clsx'
import { formatCPUMillicores, formatMemoryMiB } from '../../utils/format'
import { useCapabilitiesContext } from '../../contexts/CapabilitiesContext'
import { HomeAgentBlock } from './HomeAgentBlock'
import { assetUrl, pluralize, parseContextName, CertaintyGlyph, MiddleEllipsis, TruncatedText } from '@skyhook-io/k8s-ui'
import { Tooltip } from '../ui/Tooltip'
import { mcpEndpointUrl } from '../../api/config'
import { parseMajorMinor } from '../../utils/version'
import gkeIcon from '../../assets/platform-icons/google_kubernetes_engine.png'
import eksIcon from '../../assets/platform-icons/aws_eks.png'
import aksIcon from '../../assets/platform-icons/azure-aks.svg'

const gkeIconUrl = assetUrl(gkeIcon)
const eksIconUrl = assetUrl(eksIcon)
const aksIconUrl = assetUrl(aksIcon)

interface ClusterHealthCardProps {
  health: DashboardResponse['health']
  counts: DashboardResponse['resourceCounts']
  cluster: DashboardResponse['cluster']
  metrics: DashboardMetrics | null
  metricsServerAvailable: boolean
  selectedNamespaces?: string[]
  topCRDs?: DashboardCRDCount[] // Loaded lazily, may be undefined
  issueCount: number
  hasCriticalIssues: boolean
  nodeVersionSkew: DashboardResponse['nodeVersionSkew']
  onNavigateToKind: (kind: string, group?: string) => void
  onNavigateToView: () => void
  // Left unset in Cloud takeover mode, where /checks is owned by the host.
  onNavigateToUpgradeImpact?: () => void
  onWarningEventsClick?: () => void
  onIssuesClick?: () => void
  // Freshness/refresh control for the dashboard poll — rendered under the
  // cluster metadata so the overview carries a freshness signal without a band.
  freshness?: ReactNode
  radarVersion?: ReactNode
  vulnerabilityTools?: boolean
}

function getMetricsInstallHint(platform: string): string {
  const p = platform.toLowerCase()
  if (p.includes('minikube')) return 'minikube addons enable metrics-server'
  if (p.includes('gke') || p.includes('aks')) return 'metrics-server is usually pre-installed on this platform — check if it was disabled or removed'
  if (p.includes('eks')) return 'kubectl apply -f https://github.com/kubernetes-sigs/metrics-server/releases/latest/download/components.yaml'
  return 'kubectl apply -f https://github.com/kubernetes-sigs/metrics-server/releases/latest/download/components.yaml'
}

function MetricsUnavailableHint({ platform, metricsServerAvailable }: { platform: string; metricsServerAvailable: boolean }) {
  if (metricsServerAvailable) {
    return <span className="text-xs text-theme-text-tertiary">Waiting for metrics data...</span>
  }

  const hint = getMetricsInstallHint(platform)
  const isPreInstalled = platform.toLowerCase().includes('gke') || platform.toLowerCase().includes('aks')

  return (
    <Tooltip
      content={
        <div className="space-y-1">
          <div className="font-medium">How to fix</div>
          <div>{isPreInstalled ? hint : <>Install by running:<br /><code className="inline-code text-[10px] opacity-80">{hint}</code></>}</div>
        </div>
      }
      position="bottom"
      className="!whitespace-normal !max-w-sm"
    >
      <span className="flex items-center gap-1.5 text-xs text-theme-text-tertiary">
        <Info className="w-3 h-3 shrink-0" />
        <span>Requires <span className="text-theme-text-secondary">metrics-server</span> to display CPU & memory usage</span>
      </span>
    </Tooltip>
  )
}

// Get platform display name and icon path
export function getPlatformInfo(platform: string): { name: string; icon: string | null } {
  const platformLower = platform.toLowerCase()
  if (platformLower.includes('gke') || platformLower.includes('google')) {
    return { name: 'Google Kubernetes Engine', icon: gkeIconUrl }
  }
  if (platformLower.includes('eks') || platformLower.includes('amazon') || platformLower.includes('aws')) {
    return { name: 'Amazon EKS', icon: eksIconUrl }
  }
  if (platformLower.includes('aks') || platformLower.includes('azure')) {
    return { name: 'Azure Kubernetes Service', icon: aksIconUrl }
  }
  if (platformLower.includes('openshift')) {
    return { name: 'OpenShift', icon: null }
  }
  if (platformLower.includes('rke2')) {
    return { name: 'RKE2', icon: null }
  }
  if (platformLower.includes('rancher')) {
    return { name: 'Rancher', icon: null }
  }
  if (platformLower.includes('k3s')) {
    return { name: 'K3s', icon: null }
  }
  if (platformLower.includes('kind')) {
    return { name: 'kind', icon: null }
  }
  if (platformLower.includes('minikube')) {
    return { name: 'Minikube', icon: null }
  }
  if (platformLower.includes('docker')) {
    return { name: 'Docker Desktop', icon: null }
  }
  if (platformLower === 'nkp') {
    return { name: 'Nutanix Kubernetes Platform', icon: null }
  }
  if (platformLower === 'nutanix') {
    return { name: 'Nutanix', icon: null }
  }
  // The Go backend returns "generic" for unrecognized platforms — that
  // literal string is no better than the empty case, so fall back to
  // the friendlier "Kubernetes" label for both. Only pass the platform
  // string through when it's actually a recognizable name.
  if (!platform || platformLower === 'generic') {
    return { name: 'Kubernetes', icon: null }
  }
  return { name: platform, icon: null }
}

export function ClusterHealthCard({
  health,
  counts,
  cluster,
  metrics,
  metricsServerAvailable,
  selectedNamespaces,
  topCRDs: _topCRDs,
  issueCount,
  hasCriticalIssues,
  nodeVersionSkew,
  onNavigateToKind,
  onNavigateToView,
  onNavigateToUpgradeImpact,
  onWarningEventsClick,
  onIssuesClick,
  freshness,
  radarVersion,
  vulnerabilityTools,
}: ClusterHealthCardProps) {
  void _topCRDs // Reserved for future CRD display

  const caps = useCapabilitiesContext()
  // Default to local mode when the backend doesn't ship a `deployment`
  // field (older Radar binaries pre-0.2.2). Local rendering is the safe
  // OSS-shape default — wrong-direction defaults would briefly suppress
  // chrome OSS users expect to see.
  const deployment = caps.deployment ?? { mode: 'local' as const }
  const mcpEnabled = caps.mcpEnabled
  const isCloud = deployment.mode === 'cloud'
  const isInCluster = deployment.mode === 'in-cluster' || deployment.mode === 'cloud'
  const mcpUrl = mcpEndpointUrl(caps.mcpReadOnly)
  // In Cloud, MCP is org-wide and PAT-authed (api.radarhq.io/mcp). The OSS
  // "this binary is your local MCP server" framing is wrong there — Cloud
  // surfaces MCP from the hub Home dashboard instead.
  const showLocalMcpCard = mcpEnabled && !isCloud

  const restricted = counts.restricted ?? []
  const isRestricted = (kind: string) => restricted.includes(kind)

  // Pods ring segments
  const podsTotal = health.healthy + health.warning + health.error
  const podsRingSegments = [
    { value: health.healthy, color: '#22c55e' }, // green-500
    { value: health.warning, color: '#eab308' }, // yellow-500
    { value: health.error, color: '#ef4444' },   // red-500
  ]

  // Deployments ring segments
  const deploymentsRingSegments = [
    { value: counts.deployments.available, color: '#22c55e' },
    { value: counts.deployments.unavailable, color: '#ef4444' },
  ]

  // Nodes ring segments
  const cordonedCount = counts.nodes.cordoned ?? 0
  const removingCount = counts.nodes.removing ?? 0
  const removingUnhealthyCount = counts.nodes.removingUnhealthy ?? 0
  const nodesRingSegments = [
    { value: counts.nodes.ready, color: '#22c55e' },
    { value: removingCount - removingUnhealthyCount, color: 'var(--text-secondary)' },
    { value: removingUnhealthyCount, color: 'var(--color-error)' },
    { value: cordonedCount, color: '#eab308' }, // amber for cordoned
    { value: counts.nodes.notReady, color: '#ef4444' },
  ]

  // Secondary resource counts
  // Show whichever networking type has more resources: Ingresses or Routes (Gateway API)
  const routeCount = counts.routes ?? 0
  const ingressCount = counts.ingresses ?? 0

  type SecondaryResource = { kind: string; group?: string; label: string; icon: typeof Globe; total: number; subtitle?: string; hasIssues?: boolean }
  const secondaryResources: SecondaryResource[] = [
    { kind: 'statefulsets', label: 'StatefulSets', icon: Database, total: counts.statefulSets.total, subtitle: `${counts.statefulSets.ready} ready`, hasIssues: counts.statefulSets.unready > 0 },
    { kind: 'daemonsets', label: 'DaemonSets', icon: Container, total: counts.daemonSets.total, subtitle: `${counts.daemonSets.ready} ready`, hasIssues: counts.daemonSets.unready > 0 },
    { kind: 'services', label: 'Services', icon: Globe, total: counts.services },
    routeCount > ingressCount
      ? { kind: 'httproutes', group: 'gateway.networking.k8s.io', label: 'Routes', icon: Globe, total: routeCount }
      : { kind: 'ingresses', label: 'Ingresses', icon: NetworkIcon, total: ingressCount },
    { kind: 'jobs', label: 'Jobs', icon: Briefcase, total: counts.jobs.total, subtitle: `${counts.jobs.active} active`, hasIssues: counts.jobs.failed > 0 },
    { kind: 'cronjobs', label: 'CronJobs', icon: Clock, total: counts.cronJobs.total, subtitle: `${counts.cronJobs.active} active` },
  ]
  const platformInfo = getPlatformInfo(cluster.platform)
  // Headline-name derivation has three branches, in priority order:
  //  1. Local-kubeconfig users get the parsed short clusterName from a
  //     string like `gke_koalabackend_us-east1-b_nonprod-cluster-us-east1`
  //     (the meaningful tail). Account/region are surfaced separately
  //     below as muted metadata, and the raw path is exposed via tooltip
  //     on the headline element.
  //  2. In-cluster mode (deployment.mode === 'in-cluster' OR 'cloud')
  //     has no meaningful kubeconfig context — bootstrap sets it to
  //     the literal "in-cluster" sentinel. Fall back to the platform
  //     label ("Google Kubernetes Engine") which IS recognizable.
  //  3. Last resort: the raw cluster.name, or "Cluster".
  // When the card is rendered embedded (cloud mode), the H2 itself is
  // suppressed below — the hub shell already shows the cluster name in
  // its top bar.
  const { raw: rawName, location, headline: rawHeadline } = clusterIdentity(cluster)
  const headlineName = isInCluster ? platformInfo.name : rawHeadline

  const requestsScope = resolveRequestsScope(metrics?.requestsNamespaces, selectedNamespaces)
  const requestsScopeLabel = requestsScope && requestsScope.count > 0 ? formatRequestsScopeLabel(requestsScope) : undefined
  const requestsScopeTooltip = requestsScope ? formatRequestsScopeTooltip(requestsScope) : undefined

  return (
    <div className="@container/cluster-health rounded-xl bg-theme-surface shadow-theme-sm overflow-hidden">
      <div className="px-6 py-5 border-b border-theme-border/50 @max-[1160px]/cluster-health:px-4">
        <div className="flex items-stretch gap-8 @max-[1160px]/cluster-health:gap-4 @max-[700px]/cluster-health:flex-col">
          {/* Left: Cluster info */}
          <div className="flex min-w-0 flex-col justify-center w-[300px] shrink-0 pr-8 border-r border-theme-border/50 @max-[1160px]/cluster-health:w-[min(28%,280px)] @max-[1160px]/cluster-health:pr-4 @max-[700px]/cluster-health:w-full @max-[700px]/cluster-health:border-r-0 @max-[700px]/cluster-health:pr-0">
            <div className="flex items-center gap-2 mb-1.5">
              {platformInfo.icon ? (
                <img src={platformInfo.icon} alt={platformInfo.name} className="w-5 h-5 object-contain" />
              ) : (
                <Server className="w-4 h-4 text-theme-text-tertiary" />
              )}
              <span className="text-xs text-theme-text-secondary truncate">{platformInfo.name}</span>
            </div>
            {/* In Cloud, the hub shell already shows the cluster name in
                its top bar; rendering it again here is redundant and
                makes the card feel like a label rather than content. */}
            {!isCloud && (
              // In-cluster mode's cluster.name is the literal "in-cluster"
              // sentinel, which would leak via the hover tooltip even though
              // the visible text falls back to the platform label. Render no
              // tooltip in that case; local mode keeps it so users can hover
              // to see the full kubeconfig context path.
              <Tooltip content={isInCluster ? '' : rawName} wrapperClassName="!block min-w-0">
              <h2 aria-label={isInCluster ? headlineName : rawName} className="text-xl font-semibold text-theme-text-primary leading-tight mb-1.5">
                {/* Generated contexts often share a long prefix and differ only at the end.
                    MiddleEllipsis exposes only the cut text to screen readers; aria-label keeps the full name. */}
                <MiddleEllipsis text={headlineName} />
              </h2>
              </Tooltip>
            )}
            <div className="flex flex-col gap-0.5 text-xs text-theme-text-tertiary">
              {location && (
                <Tooltip content={location} wrapperClassName="min-w-0">
                <span className="truncate font-mono">
                  {location}
                </span>
                </Tooltip>
              )}
              {cluster.version && (
                <KubernetesVersionLine
                  version={cluster.version}
                  reviewedThrough={cluster.upgradeReviewedThrough}
                  onNavigate={onNavigateToUpgradeImpact}
                />
              )}
              {radarVersion}
              <NamespaceCountLine count={counts.namespaces} restricted={isRestricted('namespaces')} />
            </div>
            {freshness && <div className="mt-2">{freshness}</div>}
            {nodeVersionSkew && (
              <Tooltip
                content={
                  <div className="space-y-1.5">
                    <div className="font-medium">Node version skew detected</div>
                    {Object.entries(nodeVersionSkew.versions).map(([version, nodes]) => (
                      <div key={version}>
                        <span className="font-mono font-medium">v{version}</span>
                        <span className="text-theme-text-tertiary"> — {pluralize(nodes.length, 'node')}</span>
                        <div className="text-[10px] text-theme-text-tertiary pl-2">{nodes.join(', ')}</div>
                      </div>
                    ))}
                  </div>
                }
                position="bottom"
                className="!whitespace-normal !max-w-sm"
              >
                <span className="flex items-center gap-1.5 mt-1 text-xs text-yellow-500">
                  <AlertTriangle className="w-3 h-3 shrink-0" />
                  Version skew: v{nodeVersionSkew.minVersion} — v{nodeVersionSkew.maxVersion}
                </span>
              </Tooltip>
            )}
            {/* OSS-only: in Cloud, MCP discovery lives at the hub level
                (org-wide endpoint, PAT-authed) rather than per-cluster, so this
                localhost/no-auth entry would mislead a Cloud user. */}
            {showLocalMcpCard && (
              <HomeAgentBlock mcpUrl={mcpUrl} readOnly={caps.mcpReadOnly} execTools={caps.mcpExecTools} httpTools={caps.mcpHttpTools} helmTools={caps.mcpHelmTools} vulnerabilityTools={vulnerabilityTools} applicationEvidenceAvailable={caps.mcpApplicationEvidence} />
            )}
          </div>

          {/* Center: Three health rings */}
          <div className="flex-1 flex items-center justify-center gap-12 @max-[1160px]/cluster-health:grid @max-[1160px]/cluster-health:min-w-0 @max-[1160px]/cluster-health:grid-cols-3 @max-[1160px]/cluster-health:content-center @max-[1160px]/cluster-health:items-start @max-[1160px]/cluster-health:gap-2 @max-[900px]/cluster-health:[&>button>svg]:size-18">
            {/* Pods Ring */}
            {isRestricted('pods') ? (
              <RestrictedRing label="Pods" />
            ) : (
              <button
                onClick={() => onNavigateToKind('pods')}
                className="flex min-w-0 flex-col items-center gap-2 hover:-translate-y-1 hover:scale-105 transition-all duration-200"
              >
                <HealthRing segments={podsRingSegments} size={88} strokeWidth={8} label={String(podsTotal)} />
                <span className="text-sm font-semibold uppercase tracking-wider text-theme-text-secondary @max-[900px]/cluster-health:text-[11px] @max-[900px]/cluster-health:tracking-wide">Pods</span>
                <div className="num flex items-center gap-2 text-xs font-mono @max-[1160px]/cluster-health:flex-wrap @max-[1160px]/cluster-health:justify-center @max-[1160px]/cluster-health:gap-y-0.5">
                  {health.healthy > 0 && (
                    <span className="flex items-center gap-0.5 text-green-500">
                      <CheckCircle className="w-3 h-3" />
                      {health.healthy}
                    </span>
                  )}
                  {health.warning > 0 && (
                    <span className="flex items-center gap-0.5 text-yellow-500">
                      <AlertTriangle className="w-3 h-3" />
                      {health.warning}
                    </span>
                  )}
                  {health.error > 0 && (
                    <span className="flex items-center gap-0.5 text-red-500">
                      <XCircle className="w-3 h-3" />
                      {health.error}
                    </span>
                  )}
                </div>
              </button>
            )}

            {/* Deployments Ring */}
            {isRestricted('deployments') ? (
              <RestrictedRing label="Deployments" />
            ) : (
              <button
                onClick={() => onNavigateToKind('deployments')}
                className="flex min-w-0 flex-col items-center gap-2 hover:-translate-y-1 hover:scale-105 transition-all duration-200"
              >
                <HealthRing segments={deploymentsRingSegments} size={88} strokeWidth={8} label={String(counts.deployments.total)} />
                <span className="text-sm font-semibold uppercase tracking-wider text-theme-text-secondary @max-[900px]/cluster-health:text-[11px] @max-[900px]/cluster-health:tracking-wide">Deployments</span>
                <div className="num flex items-center gap-2 text-xs font-mono @max-[1160px]/cluster-health:flex-wrap @max-[1160px]/cluster-health:justify-center @max-[1160px]/cluster-health:gap-y-0.5">
                  <span className="whitespace-nowrap text-green-500">{counts.deployments.available} available</span>
                  {counts.deployments.unavailable > 0 && (
                    <span className="whitespace-nowrap text-red-500">{counts.deployments.unavailable} unavailable</span>
                  )}
                </div>
              </button>
            )}

            {/* Nodes Ring */}
            {isRestricted('nodes') ? (
              <RestrictedRing label="Nodes" />
            ) : (
              <button
                onClick={() => onNavigateToKind('nodes')}
                className="flex min-w-0 flex-col items-center gap-2 hover:-translate-y-1 hover:scale-105 transition-all duration-200"
              >
                <HealthRing segments={nodesRingSegments} size={88} strokeWidth={8} label={String(counts.nodes.total)} />
                <span className="text-sm font-semibold uppercase tracking-wider text-theme-text-secondary @max-[900px]/cluster-health:text-[11px] @max-[900px]/cluster-health:tracking-wide">Nodes</span>
                <div className="num flex items-center gap-2 text-xs font-mono @max-[1160px]/cluster-health:flex-wrap @max-[1160px]/cluster-health:justify-center @max-[1160px]/cluster-health:gap-y-0.5">
                  <span className="text-green-500">{counts.nodes.ready} ready</span>
                  {cordonedCount > 0 && (
                    <span className="text-yellow-500">{cordonedCount} cordoned</span>
                  )}
                  {removingCount > 0 && (
                    <span className="text-theme-text-secondary">{removingCount} removing{removingUnhealthyCount > 0 ? ` (${removingUnhealthyCount} unhealthy)` : ''}</span>
                  )}
                  {counts.nodes.notReady > 0 && (
                    <span className="text-red-500">{counts.nodes.notReady} not ready</span>
                  )}
                </div>
              </button>
            )}
          </div>

          {/* Right: Resource utilization */}
          <div className="flex min-w-0 flex-col justify-center w-[300px] shrink-0 pl-8 border-l border-theme-border/50 @max-[1160px]/cluster-health:w-[min(30%,286px)] @max-[1160px]/cluster-health:pl-4 @max-[700px]/cluster-health:w-full @max-[700px]/cluster-health:border-l-0 @max-[700px]/cluster-health:border-t @max-[700px]/cluster-health:pl-0 @max-[700px]/cluster-health:pt-4">
            <div className="flex items-center gap-2 mb-3">
              <Boxes className="w-4 h-4 text-theme-text-tertiary" />
              <span className="text-[10px] uppercase tracking-wider text-theme-text-tertiary">Resource Utilization</span>
            </div>

            <div className="space-y-3">
              {metrics?.cpu && (
                <div className="space-y-2">
                  <div className="flex items-center gap-1.5 text-[10px] uppercase tracking-wider text-theme-text-tertiary">
                    <Cpu className="w-3.5 h-3.5 text-theme-text-tertiary" />
                    CPU
                  </div>
                  {metricsServerAvailable && (
                    <ResourceBar
                      label="Used"
                      scope={requestsScope ? 'whole cluster' : undefined}
                      used={formatCPUMillicores(metrics.cpu.usageMillis)}
                      total={formatCPUMillicores(metrics.cpu.capacityMillis)}
                      percent={metrics.cpu.usagePercent}
                    />
                  )}
                  {requestsScope && requestsScope.count === 0 ? (
                    <div className="text-[10px] text-theme-text-tertiary">
                      Requested: unavailable (no pods read in this scope)
                    </div>
                  ) : (
                    <ResourceBar
                      label="Requested"
                      scope={requestsScopeLabel}
                      scopeTooltip={requestsScopeTooltip}
                      used={formatCPUMillicores(metrics.cpu.requestsMillis)}
                      total={formatCPUMillicores(metrics.cpu.capacityMillis)}
                      percent={metrics.cpu.requestPercent}
                    />
                  )}
                </div>
              )}
              {metrics?.memory && (
                <div className="space-y-2">
                  <div className="flex items-center gap-1.5 text-[10px] uppercase tracking-wider text-theme-text-tertiary">
                    <MemoryStick className="w-3.5 h-3.5 text-theme-text-tertiary" />
                    Memory
                  </div>
                  {metricsServerAvailable && (
                    <ResourceBar
                      label="Used"
                      scope={requestsScope ? 'whole cluster' : undefined}
                      used={formatMemoryMiB(metrics.memory.usageMillis)}
                      total={formatMemoryMiB(metrics.memory.capacityMillis)}
                      percent={metrics.memory.usagePercent}
                    />
                  )}
                  {requestsScope && requestsScope.count === 0 ? (
                    <div className="text-[10px] text-theme-text-tertiary">
                      Requested: unavailable (no pods read in this scope)
                    </div>
                  ) : (
                    <ResourceBar
                      label="Requested"
                      scope={requestsScopeLabel}
                      scopeTooltip={requestsScopeTooltip}
                      used={formatMemoryMiB(metrics.memory.requestsMillis)}
                      total={formatMemoryMiB(metrics.memory.capacityMillis)}
                      percent={metrics.memory.requestPercent}
                    />
                  )}
                </div>
              )}
              {!metricsServerAvailable && (isRestricted('nodes') ? (
                // Capacity comes from Nodes, so installing metrics-server wouldn't help.
                <span className="flex items-center gap-1.5 text-xs text-theme-text-tertiary">
                  <Shield className="w-3 h-3 shrink-0" />
                  <span>CPU and memory need permission to list Nodes</span>
                </span>
              ) : (
                <MetricsUnavailableHint platform={cluster.platform} metricsServerAvailable={metricsServerAvailable} />
              ))}
            </div>

          </div>
        </div>
      </div>

      {/* Secondary resources row — matches top row's 3-column layout; stacked on phones */}
      <div className="flex items-stretch px-6 py-2.5 bg-theme-surface/30 phone:flex-col phone:gap-3 phone:px-4 phone:py-3">
        {/* Left column: Warning indicators (aligned with cluster info) */}
        <div className="flex flex-col justify-center gap-1 w-1/4 shrink-0 pr-4 border-r border-theme-border/50 phone:w-auto phone:flex-row phone:flex-wrap phone:pr-0 phone:border-r-0">
          {health.warningEvents > 0 && (
            <Tooltip content="Native Kubernetes Warning events (e.g., ImagePullBackOff, FailedScheduling)" wrapperClassName="w-fit">
            <button
              onClick={onWarningEventsClick}
              className="badge status-degraded w-fit gap-1.5 hover:opacity-80 transition-opacity"
            >
              <AlertTriangle className="w-3.5 h-3.5 shrink-0" />
              <span><span className="num font-mono">{health.warningEvents}</span> Warning Events</span>
            </button>
            </Tooltip>
          )}
          {issueCount > 0 && (
            <Tooltip content="View grouped live operational issues" wrapperClassName="w-fit">
            <button
              onClick={onIssuesClick}
              className={clsx('badge w-fit gap-1.5 hover:opacity-80 transition-opacity', hasCriticalIssues ? 'status-unhealthy' : 'status-degraded')}
            >
              <AlertTriangle className="w-3.5 h-3.5 shrink-0" />
              <span>{pluralize(issueCount, 'Active Issue')}</span>
            </button>
            </Tooltip>
          )}
        </div>

        {/* Center column: Resources (aligned with health rings) */}
        <div className="w-1/2 grid grid-cols-3 items-center justify-items-center px-4 phone:w-auto phone:flex phone:flex-wrap phone:gap-x-1 phone:px-0">
          {secondaryResources.map((res) => (
            <button
              key={res.kind}
              onClick={() => onNavigateToKind(res.kind, res.group)}
              className="flex items-center gap-1.5 px-2 py-1 rounded hover:bg-theme-hover transition-colors text-sm whitespace-nowrap @max-[900px]/cluster-health:gap-1 @max-[900px]/cluster-health:px-1 @max-[900px]/cluster-health:text-xs"
            >
              {isRestricted(res.kind) ? (
                <>
                  <Shield className="w-3.5 h-3.5 text-amber-400/60" />
                  <span className="text-theme-text-disabled">{res.label}</span>
                </>
              ) : (
                <>
                  <res.icon className={clsx('w-3.5 h-3.5', res.hasIssues ? 'text-yellow-500' : 'text-theme-text-tertiary')} />
                  <span className="num text-theme-text-primary font-medium font-mono">{res.total}</span>
                  <span className="text-theme-text-secondary">{res.label}</span>
                </>
              )}
            </button>
          ))}
        </div>

        {/* Right column: Browse All (aligned with resource utilization) */}
        <div className="flex items-center justify-center w-1/4 shrink-0 pl-4 border-l border-theme-border/50 phone:w-auto phone:justify-start phone:pl-0 phone:border-l-0">
          <button
            onClick={onNavigateToView}
            className="flex items-center gap-2 text-base font-medium text-theme-text-secondary hover:text-theme-text-primary transition-colors"
          >
            Browse All Resources
            <ArrowRight className="w-5 h-5" />
          </button>
        </div>
      </div>
    </div>
  )
}

// `name` is the kubeconfig context. A renamed cloud context
// (`aws eks update-kubeconfig --alias`) no longer parses, but its kubeconfig
// cluster entry still carries the account and region.
export function clusterIdentity(cluster: Pick<DashboardResponse['cluster'], 'name' | 'kubeconfigCluster'>) {
  const raw = cluster.name || ''
  const parsed = parseContextName(raw)
  const located = parsed.provider ? parsed : parseContextName(cluster.kubeconfigCluster || '')
  const location = [located.account, located.region].filter(Boolean).join(' · ')
  return { raw, headline: parsed.clusterName || raw || 'Cluster', location }
}

// How many minors the running version trails the newest one the upgrade-impact
// catalog covers. Cross-major comparisons return 0 — better a missing hint than
// a wrong count on an exotic version string.
export function minorsBehind(current: string, reviewedThrough?: string): number {
  const cur = parseMajorMinor(current)
  const latest = reviewedThrough ? parseMajorMinor(reviewedThrough) : null
  if (!cur || !latest || latest.major !== cur.major) return 0
  return Math.max(0, latest.minor - cur.minor)
}

export function KubernetesVersionLine({
  version,
  reviewedThrough,
  onNavigate,
}: {
  version: string
  reviewedThrough?: string
  onNavigate?: () => void
}) {
  if (!onNavigate) {
    return <span>Kubernetes {version}</span>
  }

  const behind = minorsBehind(version, reviewedThrough)

  return (
    <Tooltip
      content={
        behind > 0
          ? `Radar's upgrade checks cover Kubernetes through ${reviewedThrough}. Click to assess the next minor upgrade.`
          : 'Assess the next minor Kubernetes upgrade.'
      }
      wrapperClassName="w-fit"
    >
      {/* Inline text, not flex: flex items shrink and wrap separately, which
          splits a long distribution version and the link into two columns. */}
      <button
        onClick={onNavigate}
        className="group text-left hover:text-theme-text-secondary transition-colors"
      >
        Kubernetes {version}
        {behind > 0 && (
          <> · <span className="whitespace-nowrap">Upgrade impact</span></>
        )}
        <ArrowRight className="inline-block w-3 h-3 ml-1 align-[-2px] opacity-0 group-hover:opacity-100 transition-opacity" />
      </button>
    </Tooltip>
  )
}

// A restricted count covers only the namespaces Radar reads, so it is a lower
// bound, and zero means unknown rather than none.
export function NamespaceCountLine({ count, restricted }: { count: number; restricted: boolean }) {
  if (!restricted) {
    return <span><span className="num font-mono">{count}</span> namespaces</span>
  }
  if (count === 0) {
    return <span>Namespaces restricted</span>
  }
  return (
    <span className="flex items-center gap-1">
      <CertaintyGlyph certainty="lower_bound" title="Namespaces can't be listed here, so this counts only the ones in view. The cluster may have more." />
      <span><span className="num font-mono">{count}</span> {count === 1 ? 'namespace' : 'namespaces'}</span>
    </span>
  )
}

function RestrictedRing({ label }: { label: string }) {
  const radius = 36
  const circumference = 2 * Math.PI * radius
  const arcLength = 0.75 * circumference
  const gapLength = circumference - arcLength
  return (
    <div className="flex flex-col items-center gap-2">
      <div className="relative size-22 flex items-center justify-center @max-[900px]/cluster-health:size-18">
        <svg width={88} height={88} viewBox="0 0 88 88" className="absolute inset-0 size-full">
          <circle
            cx={44}
            cy={44}
            r={radius}
            fill="none"
            stroke="currentColor"
            strokeWidth={8}
            strokeDasharray={`6 4 ${arcLength - 10} ${gapLength + 10}`}
            strokeLinecap="round"
            transform="rotate(135 44 44)"
            className="text-theme-border"
          />
        </svg>
        <Shield className="w-6 h-6 text-amber-400" />
      </div>
      <span className="text-xs font-semibold uppercase tracking-wider text-theme-text-secondary">{label}</span>
      <span className="text-[11px] text-amber-400">Restricted</span>
    </div>
  )
}

function resolveRequestsScope(
  serverScope: ReadNameSet | undefined,
  selectedNamespaces?: string[],
): ReadNameSet | null {
  if (serverScope) return serverScope
  // An older Radar omits requestsNamespaces; fall back to the picker selection
  // the UI sent so picked namespaces still show their scope.
  if (selectedNamespaces && selectedNamespaces.length > 0) {
    const unique = [...new Set(selectedNamespaces)].sort()
    return { count: unique.length, names: unique }
  }
  return null
}

function formatRequestsScopeLabel(scope: ReadNameSet): string {
  if (scope.count === 1 && scope.names?.length === 1) {
    return `in ${scope.names[0]}`
  }
  return `in ${pluralize(scope.count, 'namespace')}`
}

function formatRequestsScopeTooltip(scope: ReadNameSet): string | undefined {
  if (!scope.names || scope.names.length <= 1) return undefined
  const maxShown = 8
  if (scope.names.length <= maxShown) return scope.names.join(', ')
  return `${scope.names.slice(0, maxShown).join(', ')} and ${scope.count - maxShown} more`
}

function ResourceBar({
  label,
  scope,
  scopeTooltip,
  used,
  total,
  percent,
}: {
  label: string
  scope?: string
  scopeTooltip?: string
  used: string
  total: string
  percent: number
}) {
  const barColor = percent > 85 ? 'bg-red-500' : percent > 60 ? 'bg-yellow-500' : 'bg-green-500'

  return (
    <div>
      {scope ? (
        <div className="mb-0.5 space-y-0.5">
          <TruncatedText
            text={`${label} (${scope})`}
            tooltip={scopeTooltip}
            className="text-[10px] text-theme-text-secondary"
          >
            <span>{label}</span>{' '}
            <span className="text-theme-text-tertiary">({scope})</span>
          </TruncatedText>
          <div className="flex justify-between items-baseline">
            <span className="num text-[10px] text-theme-text-tertiary font-mono">{used} / {total}</span>
            <span className="text-[10px] font-medium text-theme-text-secondary font-mono">{percent}%</span>
          </div>
        </div>
      ) : (
        <div className="flex justify-between items-baseline mb-0.5 @max-[1160px]/cluster-health:gap-1">
          <span className="text-[10px] text-theme-text-tertiary font-mono">{label}: <span className="whitespace-nowrap">{used} / {total}</span></span>
          <span className="text-[10px] font-medium text-theme-text-secondary font-mono">{percent}%</span>
        </div>
      )}
      <div className="h-2 bg-theme-border rounded overflow-hidden">
        <div
          className={clsx('h-full transition-all', barColor)}
          style={{ width: `${Math.min(percent, 100)}%` }}
        />
      </div>
    </div>
  )
}
