import type { ReactNode } from 'react'
import { clsx } from 'clsx'
import {
  Activity,
  AlertTriangle,
  Boxes,
  Check,
  Copy,
  FileText,
  HardDrive,
  Link2,
  List,
  Network,
  RotateCcw,
  Server,
  Shield,
  Tag,
} from 'lucide-react'
import type {
  PodEnvironmentResponse,
  RBACSubjectResponse,
  Relationships,
  TimelineEvent,
} from '../../../types'
import type { PolicyResourceResponse } from '../../../types/policy'
import { Badge } from '../../ui/Badge'
import { ResourceBar } from '../../ui/ResourceBar'
import { Tooltip } from '../../ui/Tooltip'
import {
  AlertBanner,
  AnnotationsSection,
  AppInfoSection,
  CopyHandler,
  ExternalLinksSection,
  LabelsSection,
  MetadataSection,
  RelatedResourcesSection,
  ResourceLink,
  ResourceRefBadge,
} from '../../ui/drawer-components'
import { formatCPUNanocores, formatMemoryBytes, formatRelativeAgeTime } from '../../../utils/format'
import { getPodPhaseDisplay } from '../resource-utils'
import { detectBlastRadius } from '../../../utils/rbac-blast-radius'
import { SecondaryNetworksSection } from './SecondaryNetworksSection'
import type { NetworkAttachmentLookups } from '../../../utils/multus'
import { NamespaceLimitRangeLink } from './LimitRangeRenderer'
import {
  PodConditionsCompact,
  PodContainerSpecsSection,
  PodSchedulingSection,
  PodVolumesSection,
  buildPodVolumeRows,
  formatLastExitPill,
  getPodAggregateUsage,
  getPodRestartSummary,
} from './PodDetailHelpers'

export interface PodFullscreenSharedProps {
  data: any
  onCopy: CopyHandler
  copied: string | null
  onNavigate?: (ref: { kind: string; namespace: string; name: string }) => void
  onOpenLogs?: (podName: string, containerName: string) => void
  onEvaluateCapacity?: () => void
  relationships?: Relationships
  trackedBy?: string
  events?: TimelineEvent[]
  eventsLoading?: boolean
  eventsError?: Error | null
  leadContent?: ReactNode
  introContent?: ReactNode
  nodeFaultBanner?: ReactNode
  substrateWorkerBanner?: ReactNode
  onSwitchToConfig?: () => void
  onSwitchToMetrics?: () => void
  onSwitchToTimeline?: () => void
  onSwitchToLogs?: () => void
  metrics?: { containers?: any[]; timestamp?: string }
  metricsUnavailable?: boolean
  hideMetricsServer?: boolean
  environment?: PodEnvironmentResponse
  rbacData?: RBACSubjectResponse | null
  policyData?: PolicyResourceResponse | null
  namespaceLimitRangeNames?: string[] | null
  networkAttachmentLookups?: NetworkAttachmentLookups
  /** Rendered containers workbench (from PodRenderer so actions/modals stay wired once) */
  containersContent: ReactNode
  /** Optional fallback live usage (e.g. latest Prometheus sample when metrics-server is unavailable) */
  liveUsageFallback?: { cpuNano?: number; memBytes?: number; sampleTimestamp?: number }
  /** Rendered resource usage charts section (from PodRenderer) */
  resourceUsageContent: ReactNode
  /** Optional host-injected Prometheus CPU & Memory 1h overview charts */
  overviewCharts?: ReactNode
  /** Optional host-injected compact recent logs tail preview */
  overviewLogs?: ReactNode
  /** Rendered environment section (full, for Config tab) */
  environmentContent: ReactNode
  /** Rendered secrets store mounts section (for Config tab) */
  secretsStoreContent: ReactNode
  /** Rendered permissions section (for Config tab) */
  permissionsContent: ReactNode
  /** Rendered policy section (for Config tab) */
  policyContent: ReactNode
  /** Rendered log shipping section (for Config tab) */
  logShippingContent?: ReactNode
  /** Rendered extra footer content if any */
  extraFooter?: ReactNode
}

function CardShell({
  title,
  icon: Icon,
  badge,
  action,
  children,
  className,
}: {
  title: string
  icon?: React.ComponentType<{ className?: string }>
  badge?: ReactNode
  action?: ReactNode
  children: ReactNode
  className?: string
}) {
  return (
    <section
      className={clsx(
        'min-w-0 rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm',
        className,
      )}
    >
      <div className="mb-3 flex items-center justify-between gap-2">
        <div className="flex items-center gap-2 min-w-0">
          {Icon && <Icon className="w-4 h-4 shrink-0 text-theme-text-tertiary" />}
          <h2 className="text-xs font-semibold uppercase tracking-wide text-theme-text-secondary truncate">
            {title}
          </h2>
          {badge}
        </div>
        {action && <div className="shrink-0">{action}</div>}
      </div>
      {children}
    </section>
  )
}

export function PodFullscreenOverview({
  data,
  onCopy,
  copied,
  onNavigate,
  onOpenLogs,
  onEvaluateCapacity,
  relationships,
  trackedBy,
  events = [],
  eventsLoading,
  eventsError,
  leadContent,
  introContent,
  nodeFaultBanner,
  substrateWorkerBanner,
  onSwitchToConfig,
  onSwitchToMetrics,
  onSwitchToTimeline,
  metrics,
  metricsUnavailable,
  liveUsageFallback,
  environment,
  rbacData,
  policyData,
  networkAttachmentLookups,
  containersContent,
  resourceUsageContent,
  overviewCharts,
  overviewLogs,
  extraFooter,
}: PodFullscreenSharedProps) {
  const podName = data.metadata?.name || ''
  const phaseDisplay = getPodPhaseDisplay(data)
  const restartSummary = getPodRestartSummary(data)
  const baseUsage = getPodAggregateUsage(data, metrics)
  const fallbackCpuNano = !baseUsage.hasLiveCpu ? liveUsageFallback?.cpuNano : undefined
  const fallbackMemBytes = !baseUsage.hasLiveMem ? liveUsageFallback?.memBytes : undefined
  const usedFallback = fallbackCpuNano !== undefined || fallbackMemBytes !== undefined
  const hasLiveCpu = baseUsage.hasLiveCpu || fallbackCpuNano !== undefined
  const hasLiveMem = baseUsage.hasLiveMem || fallbackMemBytes !== undefined
  const hasLiveUsage = hasLiveCpu || hasLiveMem
  const usage = usedFallback
    ? {
        ...baseUsage,
        hasLive: hasLiveUsage,
        hasLiveCpu,
        hasLiveMem,
        liveCpuNano: baseUsage.hasLiveCpu ? baseUsage.liveCpuNano : (fallbackCpuNano ?? 0),
        liveMemBytes: baseUsage.hasLiveMem ? baseUsage.liveMemBytes : (fallbackMemBytes ?? 0),
        cpuLabel: baseUsage.hasLiveCpu
          ? baseUsage.cpuLabel
          : fallbackCpuNano !== undefined
            ? formatCPUNanocores(fallbackCpuNano)
            : null,
        memLabel: baseUsage.hasLiveMem
          ? baseUsage.memLabel
          : fallbackMemBytes !== undefined
            ? formatMemoryBytes(fallbackMemBytes)
            : null,
      }
    : baseUsage
  const isTerminal = data.status?.phase === 'Succeeded' || data.status?.phase === 'Failed'
  const podHasNeverRun =
    data.status?.phase === 'Pending' &&
    ![...(data.status?.containerStatuses ?? []), ...(data.status?.initContainerStatuses ?? [])].some(
      (s: any) => s.state?.running || s.state?.terminated || s.lastState?.terminated || (s.restartCount || 0) > 0,
    )
  const noLiveReason = isTerminal
    ? 'Pod ended'
    : podHasNeverRun
      ? 'Not running yet'
      : metricsUnavailable
        ? 'Metrics unavailable'
        : 'Usage unavailable'
  const lastExitText = formatLastExitPill(restartSummary.lastExit)

  const blastReasons = rbacData ? detectBlastRadius(rbacData) : []
  const hasBlastRadius = blastReasons.length > 0
  const policyViolations =
    (policyData?.counts?.fail ?? 0) + (policyData?.counts?.error ?? 0)

  const envUnavailableSources = environment
    ? environment.containers.reduce(
        (sum, c) =>
          sum +
          c.rows.filter(
            (v) => v.state === 'missing' || v.state === 'denied' || v.state === 'unavailable',
          ).length,
        0,
      )
    : 0
  const hasConfigAlerts = envUnavailableSources > 0 || hasBlastRadius || policyViolations > 0

  // Real Kubernetes events only — strip noisy synthetic informer "update" spam (those live in Timeline).
  const k8sEvents = events.filter(
    (e) => e.source === 'k8s_event' || e.eventType === 'Warning' || e.eventType === 'Normal',
  )
  const warningEvents = k8sEvents.filter((e) => e.eventType === 'Warning')
  const sortedK8sEvents = [...k8sEvents].sort((a, b) => {
    const aWarn = a.eventType === 'Warning' ? 1 : 0
    const bWarn = b.eventType === 'Warning' ? 1 : 0
    if (aWarn !== bWarn) return bWarn - aWarn
    return new Date(b.timestamp).getTime() - new Date(a.timestamp).getTime()
  })
  const visibleEvents = sortedK8sEvents.slice(0, 6)

  const exposingServices = relationships?.services ?? []
  const isEndpointReady =
    data.status?.phase === 'Running' &&
    (data.status?.conditions ?? []).some((c: any) => c.type === 'Ready' && c.status === 'True')

  const cpuPct =
    usage.hasLiveCpu && (usage.limCpuNano > 0 || usage.reqCpuNano > 0)
      ? Math.round((usage.liveCpuNano / (usage.limCpuNano || usage.reqCpuNano)) * 100)
      : null
  const memPct =
    usage.hasLiveMem && (usage.limMemBytes > 0 || usage.reqMemBytes > 0)
      ? Math.round((usage.liveMemBytes / (usage.limMemBytes || usage.reqMemBytes)) * 100)
      : null
  const staleFallbackTimestamp =
    usedFallback && liveUsageFallback?.sampleTimestamp
      ? liveUsageFallback.sampleTimestamp
      : undefined

  const statusSeverity: 'success' | 'warning' | 'error' | 'info' | 'neutral' =
    phaseDisplay.level === 'healthy'
      ? 'success'
      : phaseDisplay.level === 'unhealthy'
        ? 'error'
        : phaseDisplay.level === 'degraded'
          ? 'warning'
          : 'neutral'

  const saName = data.spec?.serviceAccountName || 'default'

  return (
    <div className="h-full overflow-auto bg-theme-base @container/pod-fs">
      <div className="space-y-4 p-4">
        {/* Top operational issues / host lead & intro */}
        {leadContent}
        {introContent}
        {nodeFaultBanner}
        {substrateWorkerBanner}

        {/* Karpenter pending shortcut when applicable */}
        {onEvaluateCapacity && (
          <AlertBanner
            variant="warning"
            title="Pod awaiting scheduling"
            message="Inspect scheduling constraints against Karpenter NodePools to see why no node matched."
            action={
              <button
                type="button"
                onClick={onEvaluateCapacity}
                className="text-xs font-medium text-accent-text hover:underline whitespace-nowrap"
              >
                Evaluate NodePools →
              </button>
            }
          />
        )}

        {/* ── 4-Tile Glance Strip aligned pixel-for-pixel with the 2-column body below ── */}
        <div className="grid grid-cols-1 gap-4 @[840px]/pod-fs:grid-cols-[minmax(0,1fr)_360px] @[1280px]/pod-fs:grid-cols-[minmax(0,1fr)_400px] @[1800px]/pod-fs:grid-cols-[minmax(0,1fr)_440px]">
          <div className="@container/pod-tiles min-w-0">
          <div className="grid grid-cols-1 @[380px]/pod-tiles:grid-cols-2 @[520px]/pod-tiles:grid-cols-3 gap-3 min-w-0">
            {/* Tile 1: Status & Readiness */}
            <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
              <div className="flex items-center justify-between gap-2">
                <span className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
                  Status
                </span>
                <Badge severity={statusSeverity} size="sm">
                  {restartSummary.readyCount}/{restartSummary.totalCount} ready
                </Badge>
              </div>
              <div className={clsx(
                'mt-1.5 text-sm font-semibold truncate',
                phaseDisplay.level === 'healthy'
                  ? 'text-emerald-600 dark:text-emerald-400'
                  : phaseDisplay.level === 'unhealthy'
                    ? 'text-red-600 dark:text-red-400'
                    : phaseDisplay.level === 'degraded'
                      ? 'text-amber-600 dark:text-amber-400'
                      : 'text-theme-text-primary',
              )}>
                {phaseDisplay.hint ? (
                  <Tooltip content={phaseDisplay.hint} position="bottom">
                    <span className="cursor-help">{phaseDisplay.text}</span>
                  </Tooltip>
                ) : (
                  phaseDisplay.text
                )}
              </div>
              <div className="mt-1 text-[11px] text-theme-text-tertiary">
                {data.status?.startTime
                  ? `Started ${formatRelativeAgeTime(data.status.startTime)}`
                  : data.metadata?.creationTimestamp
                    ? `Created ${formatRelativeAgeTime(data.metadata.creationTimestamp)}`
                    : 'Not yet started'}
              </div>
            </div>

            {/* Tile 2: Restarts & Last Exit */}
            <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
              <div className="flex items-center justify-between gap-2">
                <span className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
                  Restarts
                </span>
                {restartSummary.lastExit && onOpenLogs && (
                  <button
                    type="button"
                    onClick={() => onOpenLogs(podName, restartSummary.lastExit!.containerName)}
                    className="text-[11px] font-medium text-accent-text hover:underline"
                  >
                    Logs →
                  </button>
                )}
              </div>
              <div className="mt-1.5 flex items-baseline gap-2">
                <span
                  className={clsx(
                    'text-sm font-semibold font-mono',
                    restartSummary.totalRestarts > 0
                      ? 'text-amber-600 dark:text-amber-400'
                      : 'text-theme-text-primary',
                  )}
                >
                  {restartSummary.totalRestarts}
                </span>
                <span className="text-xs text-theme-text-tertiary">
                  {restartSummary.totalRestarts === 1 ? 'restart' : 'restarts'}
                </span>
              </div>
              {lastExitText ? (
                <Tooltip content={lastExitText} delay={150}>
                  <div className="mt-1 text-[11px] text-theme-text-tertiary truncate">
                    {lastExitText}
                  </div>
                </Tooltip>
              ) : (
                <div className="mt-1 text-[11px] text-theme-text-tertiary truncate">
                  <span className="inline-flex items-center gap-1">
                    <RotateCcw className="w-3 h-3" /> No recent crash exits
                  </span>
                </div>
              )}
            </div>

            {/* Tile 3: Compute (Live vs Req/Lim) */}
            <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
              <div className="flex items-center justify-between gap-2">
                <span className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
                  Compute
                </span>
                {onSwitchToMetrics && (
                  <button
                    type="button"
                    onClick={onSwitchToMetrics}
                    className="text-[11px] font-medium text-accent-text hover:underline"
                  >
                    Metrics →
                  </button>
                )}
              </div>
              {usage.hasLive ? (
                <div className="mt-1.5 space-y-1.5">
                  {cpuPct !== null && usage.cpuLabel ? (
                    <ResourceBar
                      used={`CPU ${usage.cpuLabel}`}
                      total={usage.limCpuLabel ? `${usage.limCpuLabel} lim` : `${usage.reqCpuLabel} req`}
                      percent={cpuPct}
                      colorScheme="utilization"
                    />
                  ) : (
                    <div className="flex items-baseline justify-between gap-2 text-xs font-mono">
                      <span className="text-theme-text-tertiary">CPU</span>
                      <span className="text-theme-text-primary font-medium">{usage.cpuLabel}</span>
                    </div>
                  )}
                  {memPct !== null && usage.memLabel ? (
                    <ResourceBar
                      used={`Mem ${usage.memLabel}`}
                      total={usage.limMemLabel ? `${usage.limMemLabel} lim` : `${usage.reqMemLabel} req`}
                      percent={memPct}
                      colorScheme="utilization"
                    />
                  ) : (
                    <div className="flex items-baseline justify-between gap-2 text-xs font-mono">
                      <span className="text-theme-text-tertiary">Mem</span>
                      <span className="text-theme-text-primary font-medium">{usage.memLabel}</span>
                    </div>
                  )}
                  {staleFallbackTimestamp && (
                    <div className="text-[10px] text-theme-text-tertiary">
                      Last sample {new Date(staleFallbackTimestamp * 1000).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}
                    </div>
                  )}
                </div>
              ) : (
                <div className="mt-1.5 space-y-0.5 text-xs">
                  <div className="font-mono text-theme-text-primary truncate">
                    {usage.reqCpuLabel || usage.reqMemLabel
                      ? `Req ${usage.reqCpuLabel ?? '—'} · ${usage.reqMemLabel ?? '—'}`
                      : 'No requests set'}
                  </div>
                  <div className="text-[11px] text-theme-text-tertiary truncate">
                    {usage.limCpuLabel || usage.limMemLabel
                      ? `Lim ${usage.limCpuLabel ?? '—'} · ${usage.limMemLabel ?? '—'} · ${noLiveReason}`
                      : noLiveReason}
                  </div>
                </div>
              )}
            </div>
          </div>
          </div>

          {/* Tile 4: Placement & Network (aligned directly over the right rail) */}
          <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
            <div className="flex items-center justify-between gap-2">
              <span className="text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
                Placement
              </span>
              {data.status?.qosClass && (
                <Badge severity="neutral" size="sm">{data.status.qosClass}</Badge>
              )}
            </div>
            <div className="mt-1.5 text-xs font-medium truncate">
              {data.spec?.nodeName ? (
                <ResourceLink name={data.spec.nodeName} kind="nodes" onNavigate={onNavigate} />
              ) : data.status?.nominatedNodeName && data.status?.phase === 'Pending' && !data.metadata?.deletionTimestamp ? (
                <span className="text-theme-text-secondary">
                  Nominated: <ResourceLink name={data.status.nominatedNodeName} kind="nodes" onNavigate={onNavigate} />
                </span>
              ) : (
                <span className="text-theme-text-tertiary">Unscheduled</span>
              )}
            </div>
            <div className="mt-1 flex items-center gap-2 text-[11px] text-theme-text-tertiary">
              {data.status?.podIP ? (
                <span className="inline-flex items-center gap-1 font-mono text-theme-text-secondary">
                  {data.status.podIP}
                  <button
                    type="button"
                    onClick={() => onCopy(data.status.podIP, 'pod-ip-tile')}
                    aria-label="Copy Pod IP"
                    className="rounded p-0.5 text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-primary"
                  >
                    {copied === 'pod-ip-tile' ? (
                      <Check className="w-3 h-3 text-emerald-500" />
                    ) : (
                      <Copy className="w-3 h-3" />
                    )}
                  </button>
                </span>
              ) : (
                <span>No Pod IP</span>
              )}
              <span>·</span>
              <span className="truncate">SA {saName}</span>
            </div>
          </div>
        </div>

        {/* ── Clean 2-wide asymmetric layout (1-col mobile → full-width 2-col desktop) ── */}
        <div className="grid grid-cols-1 gap-4 @[840px]/pod-fs:grid-cols-[minmax(0,1fr)_360px] @[1280px]/pod-fs:grid-cols-[minmax(0,1fr)_400px] @[1800px]/pod-fs:grid-cols-[minmax(0,1fr)_440px] items-start">
          {/* ── Primary Column (Left): Containers Workbench + CPU/Mem Charts + Recent Logs ── */}
          <div className="min-w-0 space-y-4">
            <div className="rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm [&>div:last-child]:border-0 [&>div:last-child]:pb-0 space-y-4">
              {containersContent}
            </div>

            {overviewCharts ?? (resourceUsageContent && (
              <div className="rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm [&>div]:border-0 [&>div]:pb-0">
                {resourceUsageContent}
              </div>
            ))}

            {overviewLogs}

            {extraFooter}
          </div>

          {/* ── Context Rail (Right): Alerts (when present) → Conditions → K8s Events → Connections ── */}
          <div className="min-w-0 space-y-4">
            {hasConfigAlerts && (
              <AlertBanner
                variant="warning"
                title="Config & Access Attention"
                className="rounded-xl shadow-theme-sm"
                action={
                  onSwitchToConfig ? (
                    <button
                      type="button"
                      onClick={onSwitchToConfig}
                      className="text-xs font-medium text-accent-text hover:underline shrink-0"
                    >
                      Inspect in Config →
                    </button>
                  ) : undefined
                }
              >
                <div className="mt-1.5 flex flex-wrap gap-1.5">
                  {envUnavailableSources > 0 && (
                    <Badge severity="warning" size="sm">
                      {envUnavailableSources} env source{envUnavailableSources === 1 ? '' : 's'} unavailable
                    </Badge>
                  )}
                  {hasBlastRadius && <Badge severity="warning" size="sm">SA blast radius</Badge>}
                  {policyViolations > 0 && (
                    <Badge severity="error" size="sm">
                      {policyViolations} policy violation{policyViolations === 1 ? '' : 's'}
                    </Badge>
                  )}
                </div>
              </AlertBanner>
            )}

            {/* Smart Conditions (1-line when healthy; auto-expanded if failing) */}
            <PodConditionsCompact
              conditions={data.status?.conditions}
              phase={data.status?.phase}
              framed
            />

            {/* Filtered Recent Kubernetes Events (Warnings first, no noisy informer update ticks) */}
            <CardShell
              title="Kubernetes Events"
              icon={Activity}
              badge={
                warningEvents.length > 0 ? (
                  <Badge severity="warning" size="sm">{warningEvents.length} warning{warningEvents.length === 1 ? '' : 's'}</Badge>
                ) : k8sEvents.length > 0 ? (
                  <Badge severity="neutral" size="sm">{k8sEvents.length}</Badge>
                ) : undefined
              }
              action={
                onSwitchToTimeline ? (
                  <button
                    type="button"
                    onClick={onSwitchToTimeline}
                    className="text-xs font-medium text-accent-text hover:underline"
                  >
                    Timeline →
                  </button>
                ) : undefined
              }
            >
              {eventsLoading && visibleEvents.length === 0 ? (
                <div className="text-xs text-theme-text-tertiary">Loading events…</div>
              ) : eventsError ? (
                <div className="text-xs text-red-500">Failed to load events: {eventsError.message}</div>
              ) : visibleEvents.length === 0 ? (
                <div className="text-xs text-theme-text-tertiary">
                  No recent Kubernetes events.{' '}
                  {onSwitchToTimeline && (
                    <button
                      type="button"
                      onClick={onSwitchToTimeline}
                      className="text-accent-text hover:underline"
                    >
                      View change history in Timeline →
                    </button>
                  )}
                </div>
              ) : (
                <div className="space-y-2">
                  {visibleEvents.map((ev) => {
                    const isWarn = ev.eventType === 'Warning'
                    return (
                      <div
                        key={ev.id}
                        className={clsx(
                          'rounded-lg border px-2.5 py-2 text-xs',
                          isWarn
                            ? 'border-amber-500/35 bg-amber-500/5'
                            : 'border-theme-border-subtle bg-theme-elevated/35',
                        )}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span className="font-medium text-theme-text-primary flex items-center gap-1.5 truncate">
                            {isWarn && <AlertTriangle className="w-3.5 h-3.5 shrink-0 text-amber-500" />}
                            {ev.reason || ev.eventType}
                          </span>
                          <span className="text-[11px] text-theme-text-tertiary shrink-0">
                            {formatRelativeAgeTime(ev.timestamp)}
                          </span>
                        </div>
                        {ev.message && (
                          <div className="mt-1 text-[11px] text-theme-text-secondary break-words line-clamp-3">
                            {ev.message}
                          </div>
                        )}
                      </div>
                    )
                  })}
                  {k8sEvents.length > visibleEvents.length && onSwitchToTimeline && (
                    <button
                      type="button"
                      onClick={onSwitchToTimeline}
                      className="text-xs font-medium text-accent-text hover:underline"
                    >
                      Show all {k8sEvents.length} events in Timeline →
                    </button>
                  )}
                </div>
              )}
            </CardShell>

            {/* Ownership & Services */}
            <CardShell
              title="Connections"
              icon={Link2}
              badge={
                exposingServices.length > 0 ? (
                  <Badge severity={isEndpointReady ? 'success' : 'warning'} size="sm">
                    {isEndpointReady ? 'Endpoint ready' : 'Not ready'}
                  </Badge>
                ) : undefined
              }
            >
              {exposingServices.length > 0 && (
                <div className="mb-3 rounded-lg border border-theme-border-subtle bg-theme-elevated/35 p-2.5">
                  <div className="text-[10px] font-medium uppercase tracking-wide text-theme-text-tertiary mb-1.5 flex items-center gap-1">
                    <Network className="w-3 h-3" /> Exposed via Services
                  </div>
                  <div className="flex flex-wrap gap-1.5">
                    {exposingServices.map((ref) => (
                      <ResourceRefBadge
                        key={`${ref.kind}-${ref.namespace}-${ref.name}`}
                        resourceRef={ref}
                        onClick={
                          onNavigate
                            ? () => onNavigate({ kind: ref.kind, namespace: ref.namespace || '', name: ref.name })
                            : undefined
                        }
                      />
                    ))}
                  </div>
                </div>
              )}
              <div className="[&>div]:border-0 [&>div]:pb-0 [&>div>button:first-child]:hidden">
                <RelatedResourcesSection
                  relationships={relationships}
                  onNavigate={onNavigate}
                  kind="pods"
                  trackedBy={trackedBy}
                />
              </div>
              {!relationships && (
                <div className="text-xs text-theme-text-tertiary">No related resources recorded.</div>
              )}
            </CardShell>

            <div className="min-w-0 rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm space-y-3 [&>div:last-child]:border-0 [&>div:last-child]:pb-0 empty:hidden">
              <AppInfoSection data={data} />
              <ExternalLinksSection data={data} />
            </div>

            <SecondaryNetworksSection
              pod={data}
              attachmentLookups={networkAttachmentLookups}
              onNavigate={onNavigate}
            />
          </div>
        </div>
      </div>
    </div>
  )
}

export function PodFullscreenConfig({
  data,
  onNavigate,
  namespaceLimitRangeNames,
  environmentContent,
  secretsStoreContent,
  permissionsContent,
  policyContent,
  logShippingContent,
}: PodFullscreenSharedProps) {
  const namespace = data.metadata?.namespace || ''
  const volumeRows = buildPodVolumeRows(data)

  return (
    <div className="h-full overflow-auto bg-theme-base @container/pod-cfg">
      <div className="grid grid-cols-1 gap-4 p-4 @[1040px]/pod-cfg:grid-cols-2 items-start">
        {/* Left column: Container runtime spec, Environment, Volumes */}
        <div className="min-w-0 space-y-4">
          <CardShell title="Environment Variables" icon={List}>
            {environmentContent ? (
              <div className="[&>div]:border-0 [&>div]:pb-0">{environmentContent}</div>
            ) : (
              <div className="text-xs text-theme-text-tertiary">
                No environment variables declared on this Pod.
              </div>
            )}
          </CardShell>

          <CardShell
            title="Volumes & Mounts"
            icon={HardDrive}
            badge={volumeRows.length > 0 ? <Badge severity="neutral" size="sm">{volumeRows.length}</Badge> : undefined}
          >
            {volumeRows.length > 0 ? (
              <PodVolumesSection
                data={data}
                namespace={namespace}
                onNavigate={onNavigate}
                bare
              />
            ) : (
              <div className="text-xs text-theme-text-tertiary">No volumes declared.</div>
            )}
            {secretsStoreContent && (
              <div className="mt-3 [&>div]:border-0 [&>div]:pb-0">{secretsStoreContent}</div>
            )}
          </CardShell>

          <CardShell title="Container Specs, Probes & Security" icon={Boxes}>
            <PodContainerSpecsSection data={data} />
          </CardShell>
        </div>

        {/* Right column: Scheduling, Access & Policies, Metadata */}
        <div className="min-w-0 space-y-4">
          <CardShell title="Scheduling & Lifecycle" icon={Server}>
            <PodSchedulingSection data={data} onNavigate={onNavigate} />
            {namespaceLimitRangeNames && namespaceLimitRangeNames.length > 0 && (
              <div className="mt-3 pt-2.5 border-t border-theme-border-subtle">
                <NamespaceLimitRangeLink
                  namespace={namespace}
                  names={namespaceLimitRangeNames}
                  scope="pod"
                  onNavigate={onNavigate}
                />
              </div>
            )}
          </CardShell>

          {(permissionsContent || policyContent) && (
            <CardShell title="Access & Policies" icon={Shield}>
              <div className="space-y-4 [&>div]:border-0 [&>div]:pb-0">
                {permissionsContent}
                {policyContent}
              </div>
            </CardShell>
          )}

          {logShippingContent && (
            <CardShell title="Logging" icon={FileText}>
              <div className="[&>div]:border-0 [&>div]:pb-0">{logShippingContent}</div>
            </CardShell>
          )}

          <CardShell title="Labels, Annotations & Metadata" icon={Tag}>
            <div className="space-y-3 [&>div:last-child]:border-0 [&>div:last-child]:pb-0">
              <LabelsSection data={data} />
              <AnnotationsSection data={data} />
              <MetadataSection data={data} onNavigate={onNavigate} />
            </div>
          </CardShell>
        </div>
      </div>
    </div>
  )
}
