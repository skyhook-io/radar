import { useState, type ReactNode, type JSX } from 'react'
import { Server, HardDrive, Terminal as TerminalIcon, FileText, Activity, CirclePlay, FolderOpen, List, Eye, EyeOff, Shield, Info, HeartPulse, RotateCcw } from 'lucide-react'
import { clsx } from 'clsx'
import { PolicySection } from './PolicySection'
import type { PolicyResourceResponse } from '../../../types/policy'
import type { ResourceRef } from '../../../types'
import type { ContainerRequests } from '../../../utils/vpa'
import { Section, CopyHandler, AlertBanner, ResourceLink, useOperationalIssuesShown, PodAggregateResources } from '../../ui/drawer-components'
import { getPodResizeConditions, hasResourceRequirementsDiff } from '../../../utils/pod-resize'
import { SUBSTRATE_GROUP, SUBSTRATE_WORKER_POOL_LABEL } from '../resource-utils-agent-runtimes'
import { formatResources, formatDuration, getPodProblems, getPodPhaseDisplay, healthColors, SEVERITY_DOT_COLOR, getDefaultContainerName, getExecContainerNames, getRunningEphemeralContainers, formatAge, getInitContainerNames, getLogContainerNames } from '../resource-utils'
import { getResourceStatusColor } from '../../../utils/badge-colors'
import {
  rbacVerbBadgeClass,
  rbacResourceBadgeClass,
  rbacApiGroupBadgeClass,
} from '../../../utils/rbac-badges'
import { resolvedEnvFromKey } from '../../../utils/env-from'
import { detectBlastRadius, rulePermissivenessScore } from '../../../utils/rbac-blast-radius'
import { RBACErrorSection, isRBACUnavailable } from './RBACErrorSection'
import { NamespaceLimitRangeLink } from './LimitRangeRenderer'
import { SecondaryNetworksSection } from './SecondaryNetworksSection'
import type { NetworkAttachmentLookups } from '../../../utils/multus'
import type {
  PodCrashEvidenceResponse,
  PodEnvironmentResponse,
  PodEnvironmentRevealResponse,
  PodOpenLogsOptions,
  ResolvedEnvFrom,
  RBACSubjectResponse,
  RBACPolicyRule,
  Relationships,
  TimelineEvent,
} from '../../../types'
import { CrashLogExcerpt, crashEvidenceMatchesContainerStatus, crashLogsActionLabel } from './CrashLogExcerpt'
import { Tooltip } from '../../ui/Tooltip'
import { RadarUpgradeNote } from '../../ui/RadarUpgradeNote'
import { getRadarUpgradeRequirement, type RadarUpgradeRequirement } from '../../../types/fetch-error'
import { MetricsChart } from '../../ui/MetricsChart'
import { Badge } from '../../ui/Badge'
import { MetricsUnavailableNotice } from './MetricsUnavailableNotice'
import { ContainerEnvironmentSection } from './ContainerEnvironmentSection'
import { SecretsStoreMountsSection, type SecretsStoreMountsSectionProps } from './SecretsStoreRenderers'
import { formatCPUString, formatMemoryString, formatRelativeAgeTime } from '../../../utils/format'
import { Collapse, CollapseChevron, useDisclosure } from '../../ui/Collapse'
import { Copy, Check } from 'lucide-react'
import {
  PodConditionsCompact,
  PodVolumesSection,
  getContainerProbes,
  getPodAggregateUsage,
  getPodRestartSummary,
} from './PodDetailHelpers'
import { PodFullscreenConfig, PodFullscreenOverview } from './PodFullscreenView'
import type { Issue } from '../../issues/types'

function parseValidDate(dateStr: string): Date | null {
  const d = new Date(dateStr)
  return isNaN(d.getTime()) ? null : d
}

function formatMsAgo(dateStr: string): string | null {
  return parseValidDate(dateStr) ? formatRelativeAgeTime(dateStr) : null
}

function getRestartRecency(finishedAt: string | undefined, restarts: number): { color: string; label: string | null } {
  const d = finishedAt ? parseValidDate(finishedAt) : null
  const ms = d ? Date.now() - d.getTime() : null

  if (ms !== null) {
    let color = 'text-theme-text-tertiary'
    if (ms < 10 * 60 * 1000) color = 'text-red-400'
    else if (ms < 60 * 60 * 1000) color = 'text-yellow-400'
    const label = formatMsAgo(finishedAt!)
    return { color, label }
  }

  return { color: restarts > 5 ? 'text-red-400' : 'text-yellow-400', label: null }
}

function getRunDuration(startedAt: string, finishedAt: string): string | null {
  const start = parseValidDate(startedAt)
  const end = parseValidDate(finishedAt)
  if (!start || !end) return null
  const dur = end.getTime() - start.getTime()
  if (dur <= 0) return null
  return formatDuration(dur, true)
}

interface PodRendererProps {
  data: any
  onCopy: CopyHandler
  copied: string | null
  substrateWorkerContext?: ReactNode
  /** Node fault Issues of the node this Pod runs on, read as the caller. The
   *  host passes them only when the caller can read that Node. */
  nodeFaults?: Issue[]
  onNavigate?: (ref: { kind: string; namespace: string; name: string }) => void
  /** When provided, container-level Logs buttons call this instead of onOpenLogsPanel */
  onOpenLogs?: (podName: string, containerName: string, options?: PodOpenLogsOptions) => void
  /** Host-wired for pending pods on Karpenter clusters: opens the Capacity
   *  Demand view, which groups pending pods by scheduling signature and
   *  evaluates every NodePool against them. */
  onEvaluateCapacity?: () => void
  // Platform capabilities
  canExec?: boolean
  canViewLogs?: boolean
  canPortForward?: boolean
  // Dock actions
  onOpenTerminal?: (params: { namespace: string; podName: string; podUID?: string; containerName: string; containers: string[] }) => void
  onOpenEphemeralTerminal?: (name: string, image: string) => void
  /** Further actions on a running debug container, beside Open terminal. */
  renderEphemeralActions?: (name: string) => ReactNode
  onOpenLogsPanel?: (params: { namespace: string; podName: string; containers: string[]; containerName?: string; initContainers?: string[]; previous?: boolean }) => void
  /** Server-analyzed crash-log evidence for eligible failing containers on this Pod. */
  crashEvidence?: PodCrashEvidenceResponse
  crashEvidenceLoading?: boolean
  crashEvidenceError?: Error | null
  onRetryCrashEvidence?: () => void
  retryingCrashEvidence?: boolean
  // Port forward render prop
  renderPortAction?: (props: { namespace: string; podName: string; port: number; protocol: string; disabled?: boolean }) => ReactNode
  // Metrics data injection
  metrics?: { containers?: any[]; timestamp?: string }
  metricsHistory?: { metricsAPIReachable?: boolean; containers?: any[]; collectionError?: string; metricsUnavailableReason?: string; metricsUnavailableDiagnosis?: string }
  metricsHistoryLoading?: boolean
  metricsHistoryError?: Error | null
  metricsUnavailable?: boolean
  hideMetricsServer?: boolean
  // Filesystem browser render props
  renderImageBrowser?: (props: { image: string; namespace: string; podName: string; pullSecrets: string[]; onClose: () => void; onSwitchToPodFiles?: () => void }) => ReactNode
  renderPodBrowser?: (props: { namespace: string; podName: string; containers: string[]; initialContainer: string; onClose: () => void; onSwitchToImageFiles: (containerName?: string) => void }) => ReactNode
  /**
   * Resolved content for envFrom references.
   * When provided, expands ConfigMap/Secret keys inline instead of showing "(all keys)".
   */
  resolvedEnvFrom?: ResolvedEnvFrom
  environment?: PodEnvironmentResponse
  environmentLoading?: boolean
  environmentError?: Error | null
  onRevealEnvironment?: (container: string, variable: string) => Promise<PodEnvironmentRevealResponse>
  /** The recommendation of the VPA that targets this Pod's owner, per
   *  container. Undefined when the host didn't look or found none. */
  vpaRecommendation?: { vpa: ResourceRef; targets: ContainerRequests }
  /**
   * RBAC reverse-lookup for the Pod's ServiceAccount. Undefined means the host
   * didn't wire the fetch (Permissions section is omitted). Null means the
   * fetch failed; the section renders an inline error.
   */
  rbacData?: RBACSubjectResponse | null
  rbacLoading?: boolean
  rbacError?: Error | null
  /** Undefined means the host didn't wire the fetch; the section is omitted. */
  policyData?: PolicyResourceResponse | null
  policyLoading?: boolean
  policyError?: Error | null
  /** Names of the LimitRanges in this Pod's namespace. Absent while the lookup
   *  is pending or unreadable, which leaves the contextual link unrendered. */
  namespaceLimitRangeNames?: string[] | null
  /** Lookup results for the NetworkAttachmentDefinitions this Pod names, by
   *  `networkAttachmentKey`. Absent when the host didn't wire the lookup, which
   *  leaves the names unlinked. */
  networkAttachmentLookups?: NetworkAttachmentLookups
  /** Host-read Secrets Store CSI facts for this Pod's namespace. Undefined
   *  omits the section; the section also renders nothing for a Pod with no
   *  Secrets Store CSI volumes. */
  secretsStore?: Omit<SecretsStoreMountsSectionProps, 'pod' | 'onNavigate'>
  /** Fullscreen cockpit support */
  expanded?: boolean
  view?: 'overview' | 'config'
  relationships?: Relationships
  trackedBy?: string
  events?: TimelineEvent[]
  eventsLoading?: boolean
  eventsError?: Error | null
  leadContent?: ReactNode
  introContent?: ReactNode
  onSwitchToConfig?: () => void
  onSwitchToMetrics?: () => void
  onSwitchToTimeline?: () => void
  onSwitchToLogs?: () => void
  overviewCharts?: ReactNode
  overviewLogs?: ReactNode
  liveUsageFallback?: { cpuNano?: number; memBytes?: number; sampleTimestamp?: number }
  extraFooter?: ReactNode
}

// ── Env vars section — extracted to use hooks (useState for reveal) ──────────

function SecretValueCell({ value }: { value: string }) {
  const [revealed, setRevealed] = useState(false)
  return (
    <span className="flex items-center gap-1 min-w-0">
      <span className={clsx('break-all text-amber-700 dark:text-yellow-400/80', !revealed && 'blur-[3px] select-none')}>
        {value || '•••'}
      </span>
      <button
        onClick={() => setRevealed(r => !r)}
        className="shrink-0 text-theme-text-tertiary hover:text-amber-700 dark:hover:text-yellow-400 transition-colors"
        title={revealed ? 'Hide value' : 'Reveal value'}
      >
        {revealed ? <EyeOff className="w-3 h-3" /> : <Eye className="w-3 h-3" />}
      </button>
    </span>
  )
}

function EnvRowShell({ name, children }: { name: string; children: ReactNode }) {
  return (
    <div className="flex items-start gap-1 text-xs font-mono py-0.5 border-b border-theme-border/30 last:border-0">
      <span className="text-theme-text-secondary shrink-0 break-all">{name}</span>
      <span className="text-theme-text-tertiary shrink-0">=</span>
      {children}
    </div>
  )
}

function EnvRow({ name, value, isSecret }: { name: string; value: string; isSecret: boolean }) {
  return (
    <EnvRowShell name={name}>
      {isSecret
        ? <SecretValueCell value={value} />
        : <span className="text-theme-text-primary break-all min-w-0">{value}</span>
      }
    </EnvRowShell>
  )
}

function resolveEnvValueNode(env: any): JSX.Element {
  if (env.valueFrom?.secretKeyRef) {
    const { name, key } = env.valueFrom.secretKeyRef
    return <span className="text-amber-700 dark:text-yellow-400/60 text-[10px] shrink-0 self-center px-1 py-0.5 bg-amber-500/10 dark:bg-yellow-500/10 rounded">secret:{name}[{key}]</span>
  }
  if (env.valueFrom?.configMapKeyRef) {
    const { name, key } = env.valueFrom.configMapKeyRef
    return <span className="text-blue-700 dark:text-blue-400/80 text-[10px] shrink-0 self-center px-1 py-0.5 bg-blue-500/10 rounded">configmap:{name}[{key}]</span>
  }
  if (env.valueFrom?.fieldRef) {
    return <span className="text-purple-700 dark:text-purple-400/80 break-all">field:{env.valueFrom.fieldRef.fieldPath}</span>
  }
  if (env.valueFrom?.resourceFieldRef) {
    return <span className="text-purple-700 dark:text-purple-400/80 break-all">resource:{env.valueFrom.resourceFieldRef.resource}</span>
  }
  return <span className="text-theme-text-primary break-all min-w-0">{env.value ?? ''}</span>
}

function EnvVarRow({ env }: { env: any }) {
  return (
    <EnvRowShell name={env.name}>
      {resolveEnvValueNode(env)}
    </EnvRowShell>
  )
}

function EnvVarsSection({
  initContainers,
  containers,
  resolvedEnvFrom,
  upgrade,
}: {
  initContainers: any[]
  containers: any[]
  resolvedEnvFrom?: ResolvedEnvFrom
  upgrade?: RadarUpgradeRequirement | null
}) {
  const allContainers = [...initContainers, ...containers]
  const containersWithEnv = allContainers.filter((c: any) => c.env?.length > 0 || c.envFrom?.length > 0)
  const multiContainer = containersWithEnv.length > 1
  const totalVars = allContainers.reduce((sum: number, c: any) => sum + (c.env?.length || 0) + (c.envFrom?.length || 0), 0)
  const subtitle = multiContainer ? `${totalVars} vars across ${containersWithEnv.length} containers` : `${totalVars} vars`

  return (
    <Section title={`Environment Variables  ·  ${subtitle}`} icon={List} defaultExpanded={false}>
      <div className="space-y-4">
        {upgrade && <RadarUpgradeNote requirement={upgrade} />}
        {allContainers.map((container: any) => {
          const envVars: any[] = container.env || []
          const envFrom: any[] = container.envFrom || []
          if (!envVars.length && !envFrom.length) return null
          return (
            <div key={container.name}>
              {/* Only show container name label when there are multiple containers with env vars */}
              {multiContainer && (
                <div className="text-xs font-medium text-theme-text-tertiary mb-2 uppercase tracking-wide">
                  {container.name}
                </div>
              )}
              <div className="space-y-1">
                {/* envFrom — ConfigMap / Secret bulk injections */}
                {envFrom.map((ef: any, i: number) => {
                  const isSecret = !!ef.secretRef
                  const sourceName = ef.configMapRef?.name ?? ef.secretRef?.name ?? 'unknown'
                  const prefix = ef.configMapRef ? 'ConfigMap' : ef.secretRef ? 'Secret' : 'Source'
                  const sourceKey = ef.configMapRef
                    ? resolvedEnvFromKey('configmap', sourceName)
                    : ef.secretRef
                      ? resolvedEnvFromKey('secret', sourceName)
                      : undefined
                  const resolved = sourceKey ? resolvedEnvFrom?.[sourceKey] : undefined
                  return (
                    <div key={i} className="mb-1">
                      <div className="flex items-center gap-1.5 text-xs font-mono py-0.5">
                        <span className={clsx(
                          'shrink-0 px-1 py-0.5 rounded text-[10px]',
                          isSecret ? 'bg-amber-500/10 dark:bg-yellow-500/10 text-amber-700 dark:text-yellow-400' : 'bg-blue-500/10 text-blue-700 dark:text-blue-400/80'
                        )}>
                          {prefix}
                        </span>
                        <span className="text-theme-text-secondary">{sourceName}</span>
                        {!resolved && <span className="text-theme-text-tertiary">(all keys)</span>}
                      </div>
                      {resolved && resolved.keys.length > 0 && (
                        <div className="ml-2 mt-0.5">
                          {resolved.keys.map((key) => (
                            <EnvRow
                              key={key}
                              name={key}
                              value={resolved.values[key] ?? ''}
                              isSecret={isSecret}
                            />
                          ))}
                        </div>
                      )}
                    </div>
                  )
                })}

                {/* Individual env vars */}
                {envVars.map((env: any) => (
                  <EnvVarRow key={env.name} env={env} />
                ))}
              </div>
            </div>
          )
        })}
      </div>
    </Section>
  )
}

export function PodRenderer({
  data,
  onCopy,
  copied,
  onNavigate,
  substrateWorkerContext,
  nodeFaults,
  onOpenLogs: onOpenLogsOverride,
  onEvaluateCapacity,
  canExec,
  canViewLogs,
  canPortForward,
  onOpenTerminal,
  onOpenEphemeralTerminal,
  renderEphemeralActions,
  onOpenLogsPanel,
  crashEvidence,
  crashEvidenceLoading,
  crashEvidenceError,
  onRetryCrashEvidence,
  retryingCrashEvidence,
  renderPortAction,
  metrics,
  metricsHistory,
  metricsHistoryLoading,
  metricsHistoryError,
  metricsUnavailable,
  hideMetricsServer,
  renderImageBrowser,
  renderPodBrowser,
  resolvedEnvFrom,
  environment,
  environmentLoading,
  environmentError,
  onRevealEnvironment,
  vpaRecommendation,
  rbacData,
  rbacLoading,
  rbacError,
  policyData,
  policyLoading,
  policyError,
  namespaceLimitRangeNames,
  networkAttachmentLookups,
  secretsStore,
  expanded,
  view = 'overview',
  relationships,
  trackedBy,
  events,
  eventsLoading,
  eventsError,
  leadContent,
  introContent,
  onSwitchToConfig,
  onSwitchToMetrics,
  onSwitchToTimeline,
  onSwitchToLogs,
  overviewCharts,
  overviewLogs,
  liveUsageFallback,
  extraFooter,
}: PodRendererProps) {
  const [showCompletedInits, setShowCompletedInits] = useState(false)
  const completedInitsDisclosure = useDisclosure(showCompletedInits)
  const containerStatuses = data.status?.containerStatuses || []
  const containers = data.spec?.containers || []
  const initContainers = data.spec?.initContainers || []
  const runningDebugContainers = getRunningEphemeralContainers(data)
  const podResources = data.spec?.resources
  const initContainerStatuses = data.status?.initContainerStatuses || []
  const hasEnvironmentDeclarations = [...initContainers, ...containers].some(
    (container: any) => container.env?.length > 0 || container.envFrom?.length > 0,
  )
  const hasResolvedEnvironmentRows = environment?.containers.some(
    container => container.rows.length > 0 || container.truncated,
  ) ?? false
  // An older Radar can't resolve variable sources; fall back to the spec view.
  const environmentUpgrade = getRadarUpgradeRequirement(environmentError)

  const namespace = data.metadata?.namespace
  const podName = data.metadata?.name
  const isRunning = data.status?.phase === 'Running'
  const isTerminal = data.status?.phase === 'Succeeded' || data.status?.phase === 'Failed'
  const podResizeConditions = getPodResizeConditions(data.status?.conditions, data.status?.phase, {
    deletionTimestamp: data.metadata?.deletionTimestamp,
    generation: data.metadata?.generation,
  })
  const hasActiveResize = podResizeConditions.length > 0

  // Check for problems. Suppressed when the detail already shows the dedicated
  // Operational Issues section (the Issues pipeline covers the same pod failures,
  // richer) — avoids showing the same crashloop twice.
  const operationalIssuesShown = useOperationalIssuesShown()
  const podProblems = getPodProblems(data)
  const hasProblems = podProblems.length > 0 && !operationalIssuesShown
  const notRunning = data.status?.phase === 'Pending' && ![...containerStatuses, ...initContainerStatuses].some((s: any) => s.state?.running)
  const noUsageYet = notRunning && metricsHistory?.metricsAPIReachable === true && !metricsHistory.collectionError && !metricsHistory.containers?.length && !metrics?.containers?.length
  const showMetricsUnavailable = !isTerminal && !!metricsUnavailable && !metricsHistory?.collectionError && !noUsageYet
  const hasMetricsHistory = !!metricsHistory?.containers?.length
  const showTerminalUsage = isTerminal && (metricsHistory !== undefined || metricsHistoryLoading || !!metricsHistoryError || !!metrics || metricsUnavailable)
  const currentMetrics = isTerminal || metricsUnavailable ? undefined : metrics

  // Image filesystem modal state
  const [selectedImage, setSelectedImage] = useState<string | null>(null)
  const imagePullSecrets = data.spec?.imagePullSecrets?.map((s: { name: string }) => s.name) || []

  // Pod filesystem modal state
  const [podFilesContainer, setPodFilesContainer] = useState<string | null>(null)

  // A sidecar can be running while the pod is still Pending, and a stopped
  // container has no live files, so match the image against running containers.
  const runningImageContainer = selectedImage
    ? getExecContainerNames(data).find((name) => {
        const spec = [...containers, ...initContainers].find((c: any) => c.name === name)
        const status = [...containerStatuses, ...initContainerStatuses].find((st: any) => st.name === name)
        return spec?.image === selectedImage && !!status?.state?.running
      })
    : undefined

  const handleOpenTerminal = (containerName?: string) => {
    const container = containerName || getDefaultContainerName(data)
    if (namespace && podName && container) {
      onOpenTerminal?.({
        podUID: data?.metadata?.uid,
        namespace,
        podName,
        containerName: container,
        containers: getExecContainerNames(data),
      })
    }
  }

  const handleOpenLogs = (containerName?: string, options?: PodOpenLogsOptions) => {
    if (onOpenLogsOverride && podName && containerName) {
      if (options?.previous !== undefined) {
        onOpenLogsOverride(podName, containerName, options)
      } else {
        onOpenLogsOverride(podName, containerName)
      }
      return
    }
    if (namespace && podName) {
      onOpenLogsPanel?.({
        namespace,
        podName,
        containers: getLogContainerNames(data),
        containerName,
        initContainers: getInitContainerNames(data),
        ...(options?.previous !== undefined ? { previous: options.previous } : {}),
      })
    }
  }

  const crashEvidenceMatchesPod = Boolean(
    crashEvidence &&
    (!data?.metadata?.uid || !crashEvidence.podUID || crashEvidence.podUID === data.metadata.uid),
  )
  const crashEvidenceByContainer = new Map(
    crashEvidenceMatchesPod
      ? (crashEvidence?.evidence ?? []).map((entry) => [entry.container, entry])
      : [],
  )
  const allMainContainersTerminated =
    containers.length > 0 &&
    containers.every((c: any) =>
      containerStatuses.some((s: any) => s.name === c.name && Boolean(s.state?.terminated)),
    )

  const renderContainerCrashEvidence = (
    containerName: string,
    status: any,
    activelyFailing: boolean,
    isOOM: boolean,
  ) => {
    const entry = crashEvidenceByContainer.get(containerName)
    if (entry && crashEvidenceMatchesContainerStatus(entry, status)) {
      return (
        <CrashLogExcerpt
          entry={entry}
          activelyFailing={activelyFailing}
          neutralHeading={entry.exitCode === 0}
          canViewLogs={canViewLogs}
          onOpenLogs={(previous) => handleOpenLogs(containerName, { previous })}
          onRetry={onRetryCrashEvidence}
          retrying={retryingCrashEvidence}
        />
      )
    }
    if (!activelyFailing || isOOM) return null
    if (crashEvidenceLoading) {
      return (
        <div className="mt-1.5 text-xs text-theme-text-tertiary" data-crash-evidence="loading">
          Checking crash log…
        </div>
      )
    }
    if (crashEvidenceError) {
      const openPrevious = !status?.state?.terminated
      const logSource = openPrevious ? 'previous' : 'current'
      return (
        <div className="mt-1.5 flex flex-wrap items-center gap-2 text-xs text-theme-text-tertiary" data-crash-evidence="error">
          <span>{"Couldn't read crash log."}</span>
          {onRetryCrashEvidence && (
            <button
              type="button"
              onClick={onRetryCrashEvidence}
              disabled={retryingCrashEvidence}
              className="inline-flex items-center gap-1 font-medium text-accent-text hover:underline disabled:opacity-60"
            >
              <RotateCcw className="w-3 h-3" aria-hidden />
              Retry
            </button>
          )}
          {canViewLogs && (
            <button
              type="button"
              onClick={() => handleOpenLogs(containerName, { previous: openPrevious })}
              className="font-medium text-accent-text hover:underline"
              data-crash-open-logs={logSource}
            >
              {crashLogsActionLabel(logSource)}
            </button>
          )}
        </div>
      )
    }
    if (!entry && crashEvidenceMatchesPod && crashEvidence?.truncated) {
      const openPrevious = !status?.state?.terminated
      const logSource = openPrevious ? 'previous' : 'current'
      return (
        <div className="mt-1.5 flex flex-wrap items-center gap-2 text-xs text-theme-text-tertiary" data-crash-evidence="truncated">
          <span>Previews are limited to 4 failing containers.</span>
          {canViewLogs && (
            <button
              type="button"
              onClick={() => handleOpenLogs(containerName, { previous: openPrevious })}
              className="font-medium text-accent-text hover:underline"
              data-crash-open-logs={logSource}
            >
              {crashLogsActionLabel(logSource)}
            </button>
          )}
        </div>
      )
    }
    return null
  }

  // Render image name — clickable when renderImageBrowser is provided
  const renderImageName = (image: string) => {
    if (renderImageBrowser) {
      return (
        <Tooltip content="Browse image filesystem from registry" delay={150} position="bottom">
          <button
            className="truncate text-blue-400 hover:text-blue-300 hover:underline text-left w-full"
            onClick={() => setSelectedImage(image)}
          >
            Image: {image}
          </button>
        </Tooltip>
      )
    }
    return (
      <div className="truncate text-theme-text-secondary">
        Image: {image}
      </div>
    )
  }

  const substrateWorkerPool = data.metadata?.labels?.[SUBSTRATE_WORKER_POOL_LABEL]
  const containerMetricsMap = new Map<string, any>(
    (currentMetrics?.containers ?? []).map((m: any) => [m.name, m]),
  )
  const allInitsCompletedNonSidecar = initContainers.length > 0 && initContainers.every((c: any) => {
    if (c.restartPolicy === 'Always') return false
    const st = initContainerStatuses.find((s: any) => s.name === c.name)
    return st?.state?.terminated?.exitCode === 0
  })

  const renderDrawerKpiStrip = () => {
    const rs = getPodRestartSummary(data)
    const agg = getPodAggregateUsage(data, currentMetrics)
    const allReady = rs.totalCount > 0 && rs.readyCount === rs.totalCount
    return (
      <div className="mb-3 grid grid-cols-3 gap-2">
        <div className="rounded-lg border border-theme-border-subtle bg-theme-elevated/45 px-2.5 py-2">
          <div className="text-[10px] font-medium uppercase tracking-wide text-theme-text-tertiary">Ready</div>
          <div className={clsx('mt-0.5 text-sm font-semibold font-mono', allReady ? 'text-emerald-600 dark:text-emerald-400' : 'text-amber-600 dark:text-amber-400')}>
            {rs.readyCount}/{rs.totalCount}
          </div>
        </div>
        <div className="rounded-lg border border-theme-border-subtle bg-theme-elevated/45 px-2.5 py-2">
          <div className="text-[10px] font-medium uppercase tracking-wide text-theme-text-tertiary">Restarts</div>
          <div className={clsx('mt-0.5 text-sm font-semibold font-mono truncate', rs.totalRestarts > 0 ? 'text-amber-600 dark:text-amber-400' : 'text-theme-text-primary')}>
            {rs.totalRestarts}
            {rs.lastExit?.reason && rs.totalRestarts > 0 && (
              <span className="ml-1 text-[10px] font-normal text-theme-text-tertiary">· {rs.lastExit.reason}</span>
            )}
          </div>
        </div>
        <div className="rounded-lg border border-theme-border-subtle bg-theme-elevated/45 px-2.5 py-2 min-w-0">
          <div className="text-[10px] font-medium uppercase tracking-wide text-theme-text-tertiary">
            {agg.hasLive ? 'Live Usage' : 'Requests'}
          </div>
          {agg.hasLive ? (
            <div className="mt-0.5 space-y-0.5 text-[11px] font-semibold font-mono text-theme-text-primary leading-tight">
              <div className="truncate">{agg.cpuLabel ?? '—'}</div>
              <div className="truncate text-theme-text-secondary font-normal">{agg.memLabel ?? '—'}</div>
            </div>
          ) : (agg.reqCpuLabel || agg.reqMemLabel) ? (
            <div className="mt-0.5 space-y-0.5 text-[11px] font-semibold font-mono text-theme-text-primary leading-tight">
              <div className="truncate">{agg.reqCpuLabel ?? '—'}</div>
              <div className="truncate text-theme-text-secondary font-normal">{agg.reqMemLabel ?? '—'}</div>
            </div>
          ) : (
            <div className="mt-0.5 text-xs font-mono text-theme-text-tertiary">—</div>
          )}
        </div>
      </div>
    )
  }

  const renderCompactStatusSection = () => {
    const phaseDisplay = getPodPhaseDisplay(data)
    const phaseNode = (
      <span className={clsx('font-medium', healthColors[phaseDisplay.level], phaseDisplay.hint && 'cursor-help')}>
        {phaseDisplay.text}
      </span>
    )
    const qosTooltip =
      data.status?.qosClass === 'Guaranteed'
        ? 'Guaranteed: Pod has exact resource requests=limits. Least likely to be evicted.'
        : data.status?.qosClass === 'Burstable'
          ? 'Burstable: Pod has some resource requests/limits. May be evicted if node is under pressure.'
          : 'BestEffort: Pod has no resource requests or limits. First to be evicted under pressure.'
    const rows: Array<{ key: string; label: ReactNode; value: ReactNode; copy?: string }> = [
      {
        key: 'Phase',
        label: 'Phase',
        value: phaseDisplay.hint ? (
          <Tooltip content={phaseDisplay.hint} position="right">
            {phaseNode}
          </Tooltip>
        ) : (
          phaseNode
        ),
      },
      ...(data.spec?.nodeName ? [{
        key: 'Node',
        label: 'Node',
        value: <ResourceLink name={data.spec.nodeName} kind="nodes" onNavigate={onNavigate} />,
        copy: data.spec.nodeName,
      }] : []),
      ...(data.status?.nominatedNodeName && !data.spec?.nodeName && data.status?.phase === 'Pending' && !data.metadata?.deletionTimestamp ? [{
        key: 'Nominated Node',
        label: 'Nominated Node',
        value: (
          <Tooltip content="The node this Pod is expected to run on, set by the scheduler or another component. It can change before the Pod is bound." position="right">
            <span><ResourceLink name={data.status.nominatedNodeName} kind="nodes" onNavigate={onNavigate} /></span>
          </Tooltip>
        ),
      }] : []),
      ...(data.status?.podIP ? [{ key: 'Pod IP', label: 'Pod IP', value: <span className="font-mono">{data.status.podIP}</span>, copy: data.status.podIP }] : []),
      ...(data.status?.hostIP ? [{ key: 'Host IP', label: 'Host IP', value: <span className="font-mono">{data.status.hostIP}</span> }] : []),
      ...(data.status?.qosClass ? [{
        key: 'QoS',
        label: (
          <Tooltip content={qosTooltip} position="right">
            <span className="border-b border-dotted border-theme-text-tertiary cursor-help">QoS</span>
          </Tooltip>
        ),
        value: data.status.qosClass,
      }] : []),
      ...(data.spec?.serviceAccountName ? [{
        key: 'Service Account',
        label: 'Service Account',
        value: <ResourceLink name={data.spec.serviceAccountName} kind="serviceaccounts" namespace={data.metadata?.namespace || ''} onNavigate={onNavigate} />,
      }] : []),
      ...(data.spec?.priorityClassName ? [{
        key: 'Priority',
        label: 'Priority',
        value: <ResourceLink name={data.spec.priorityClassName} kind="priorityclasses" group="scheduling.k8s.io" onNavigate={onNavigate} />,
      }] : []),
      ...(data.spec?.runtimeClassName ? [{
        key: 'Runtime',
        label: 'Runtime',
        value: <ResourceLink name={data.spec.runtimeClassName} kind="runtimeclasses" group="node.k8s.io" onNavigate={onNavigate} />,
      }] : []),
    ]
    return (
      <Section title="Placement & Identity" icon={Server} defaultExpanded>
        <div className="space-y-1.5 text-xs">
          {rows.map((r) => (
            <div key={r.key} className="flex items-baseline gap-3 min-w-0">
              <span className="w-28 shrink-0 text-theme-text-tertiary">{r.label}</span>
              <span className="min-w-0 flex-1 break-words text-theme-text-primary inline-flex items-center gap-1">
                <span className="min-w-0 break-words">{r.value}</span>
                {r.copy && (
                  <button
                    type="button"
                    onClick={() => onCopy(r.copy!, r.key)}
                    aria-label={`Copy ${r.key}`}
                    className="p-0.5 text-theme-text-tertiary hover:text-theme-text-primary rounded hover:bg-theme-hover shrink-0"
                  >
                    {copied === r.key ? <Check className="w-3 h-3 text-emerald-500" /> : <Copy className="w-3 h-3" />}
                  </button>
                )}
              </span>
            </div>
          ))}
        </div>
      </Section>
    )
  }

  const substrateWorkerBanner = substrateWorkerContext ?? (substrateWorkerPool ? (
    <AlertBanner
      variant="info"
      icon={Info}
      title="Agent Substrate worker"
      message={<>
        A worker in WorkerPool{' '}
        <ResourceLink name={substrateWorkerPool} kind="workerpools" group={SUBSTRATE_GROUP} namespace={data.metadata?.namespace || ''} onNavigate={onNavigate} />.
        {' '}Substrate places actors on this Pod in turn, so its logs, metrics and restarts are shared by every actor it has hosted.
      </>}
    />
  ) : null)

  const nodeFaultBanner = nodeFaults?.length && data.spec?.nodeName ? (
    <AlertBanner
      variant={nodeFaults.some((f) => f.severity === 'critical') ? 'error' : 'warning'}
      title={<>This Pod's node <ResourceLink name={data.spec.nodeName} kind="nodes" onNavigate={onNavigate} /> reports {nodeFaults.length === 1 ? 'a fault' : 'faults'}</>}
      items={nodeFaults.map((f) => (
        <>{f.message || f.reason}{f.first_seen && <span className="text-theme-text-tertiary">, since {formatRelativeAgeTime(f.first_seen)}</span>}</>
      ))}
    />
  ) : null

  const policyBlock = policyData !== undefined ? (
    <PolicySection data={policyData} loading={policyLoading} error={policyError} />
  ) : null

  const legacyLeadAndStatus = (
    <>
      {/* Problems alert - shown at top when there are issues */}
      {hasProblems && (
        <AlertBanner variant="error" title="Issues Detected">
          <ul className="text-xs space-y-1">
            {podProblems.map((p, i) => (
              <li key={i} className="flex items-start gap-1.5">
                <span className={clsx('w-1.5 h-1.5 rounded-full shrink-0 mt-1', SEVERITY_DOT_COLOR[p.severity])} />
                <span className="min-w-0 break-words text-red-600 dark:text-red-400">
                  {p.message}
                  {p.detail && <span className="text-theme-text-secondary">: {p.detail}</span>}
                </span>
              </li>
            ))}
          </ul>
        </AlertBanner>
      )}

      {nodeFaultBanner}
      {substrateWorkerBanner}

      {onEvaluateCapacity && (
        <div className="mb-3">
          <button
            type="button"
            onClick={onEvaluateCapacity}
            className="text-xs font-medium text-accent-text hover:underline"
          >
            Evaluate against Karpenter NodePools →
          </button>
        </div>
      )}

      {renderDrawerKpiStrip()}
    </>
  )

  const containersBlock = (
    <>
      {/* Init Containers — fold completed non-sidecar init containers into a 1-line summary */}
      {initContainers.length > 0 && allInitsCompletedNonSidecar ? (
        <div className="border-b-subtle pb-3">
          <button
            type="button"
            {...completedInitsDisclosure.buttonProps}
            onClick={() => setShowCompletedInits((v) => !v)}
            className="flex w-full items-center gap-2 text-left text-xs text-theme-text-secondary hover:text-theme-text-primary transition-colors"
          >
            <CollapseChevron open={showCompletedInits} className="w-3.5 h-3.5 shrink-0" />
            <CirclePlay className="w-3.5 h-3.5 shrink-0 text-emerald-500" />
            <span className="font-medium">Init Containers</span>
            <Badge severity="success" size="sm">{initContainers.length}/{initContainers.length} completed</Badge>
          </button>
          <Collapse open={showCompletedInits} id={completedInitsDisclosure.panelId}>
            <div className="mt-2 space-y-2 pl-5">
              {initContainers.map((container: any, index: number) => (
                <div key={container.name} className="card-inner flex items-center justify-between gap-2 text-xs">
                  <div className="min-w-0 flex-1">
                    <span className="font-mono text-[10px] text-theme-text-tertiary mr-1.5">{index + 1}/{initContainers.length}</span>
                    <span className="font-medium text-theme-text-primary">{container.name}</span>
                    <div className="truncate text-theme-text-tertiary mt-0.5">{container.image}</div>
                  </div>
                  <div className="flex items-center gap-1.5 shrink-0">
                    {canViewLogs && (
                      <button type="button" onClick={() => handleOpenLogs(container.name)} className="p-1 text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-hover rounded" aria-label={`Logs for ${container.name}`}>
                        <FileText className="w-3.5 h-3.5" />
                      </button>
                    )}
                    <Badge severity="info" size="sm">Completed</Badge>
                  </div>
                </div>
              ))}
            </div>
          </Collapse>
        </div>
      ) : initContainers.length > 0 && (
        <Section title={`Init Containers (${initContainers.length})`} icon={CirclePlay} defaultExpanded contentClassName="">
          <div className="space-y-3">
            {initContainers.map((container: any, index: number) => {
              const status = initContainerStatuses.find((s: any) => s.name === container.name)
              const state = status?.state
              const stateKey = state ? Object.keys(state)[0] : 'unknown'
              const restarts = status?.restartCount || 0

              // Determine completion status
              const exitCode = state?.terminated?.exitCode
              const isCompleted = stateKey === 'terminated' && exitCode === 0
              const isFailed = stateKey === 'terminated' && exitCode != null && exitCode !== 0
              const isWaiting = stateKey === 'waiting'
              const isInitRunning = stateKey === 'running'
              const isSidecar = container.restartPolicy === 'Always'

              // Status label and color
              let statusLabel: string
              if (isCompleted) {
                statusLabel = 'Completed'
              } else if (isFailed) {
                statusLabel = `Exit ${exitCode}`
              } else if (isInitRunning) {
                statusLabel = 'Running'
              } else if (isWaiting) {
                statusLabel = state?.waiting?.reason || 'Waiting'
              } else {
                statusLabel = 'Not started'
              }
              const reportedFailure = isFailed || !!(isWaiting && state?.waiting?.reason && !['ContainerCreating', 'PodInitializing'].includes(state.waiting.reason))
              const statusColor = getResourceStatusColor(
                isCompleted ? 'succeeded' : reportedFailure ? 'failed' : isInitRunning ? 'running' : 'unknown'
              )

              // Build command string
              const command = container.command || container.args
                ? [...(container.command || []), ...(container.args || [])].join(' ')
                : null

              return (
                <div key={container.name} className={clsx(
                  'rounded-lg p-3 border border-theme-border-subtle',
                  isCompleted ? 'bg-theme-elevated/20' : 'bg-theme-elevated/30',
                  reportedFailure ? 'border-l-2 border-l-semantic-error' :
                  isInitRunning ? 'border-l-2 border-l-sky-500' :
                  undefined,
                )}>
                  <div className="flex items-center justify-between mb-2">
                    <div className="flex items-center gap-2">
                      <span className="text-[10px] font-mono text-theme-text-tertiary bg-theme-elevated rounded px-1.5 py-0.5">
                        {index + 1}/{initContainers.length}
                      </span>
                      <span className="text-sm font-medium text-theme-text-primary">{container.name}</span>
                    </div>
                    <div className="flex items-center gap-2">
                      {isSidecar && isInitRunning && canExec && onOpenTerminal && (
                        <Tooltip content="Terminal" delay={150}>
                          <button
                            onClick={() => handleOpenTerminal(container.name)}
                            className="p-1 text-slate-400 hover:text-blue-400 hover:bg-slate-600/50 rounded transition-colors"
                          >
                            <TerminalIcon className="w-4 h-4" />
                          </button>
                        </Tooltip>
                      )}
                      {isSidecar && isInitRunning && canExec && renderPodBrowser && (
                        <Tooltip content="Browse files" delay={150}>
                          <button
                            onClick={() => setPodFilesContainer(container.name)}
                            className="p-1 text-slate-400 hover:text-blue-400 hover:bg-slate-600/50 rounded transition-colors"
                          >
                            <FolderOpen className="w-4 h-4" />
                          </button>
                        </Tooltip>
                      )}
                      {canViewLogs && (
                        <Tooltip content="Logs" delay={150}>
                          <button
                            onClick={() => handleOpenLogs(container.name)}
                            className="p-1 text-slate-400 hover:text-blue-400 hover:bg-slate-600/50 rounded transition-colors"
                          >
                            <FileText className="w-4 h-4" />
                          </button>
                        </Tooltip>
                      )}
                      <span className={clsx('badge', statusColor)}>
                        {statusLabel}
                      </span>
                    </div>
                  </div>
                  <div className="text-xs text-theme-text-secondary space-y-1">
                    {renderImageName(container.image)}
                    {command && (
                      <div className="text-theme-text-tertiary font-mono break-all">
                        $ {command}
                      </div>
                    )}
                    {restarts > 0 && (
                      <div className={restarts > 5 ? 'text-red-400' : 'text-yellow-400'}>
                        Restarts: {restarts}
                      </div>
                    )}
                    {/* Waiting reason detail */}
                    {isWaiting && state?.waiting?.reason && !['ContainerCreating', 'PodInitializing'].includes(state.waiting.reason) && (
                      <div className="text-red-400 flex items-center gap-1">
                        <span className="font-medium">{state.waiting.reason}</span>
                        {state.waiting.message && (
                          <span className="text-theme-text-tertiary truncate" title={state.waiting.message}>
                            — {state.waiting.message.slice(0, 60)}{state.waiting.message.length > 60 ? '...' : ''}
                          </span>
                        )}
                      </div>
                    )}
                    {/* Failed termination detail */}
                    {isFailed && (
                      <div className="text-red-400 flex items-center gap-1">
                        <span className="font-medium">
                          {state?.terminated?.reason || 'Failed'}
                        </span>
                        {state?.terminated?.message && (
                          <span className="text-theme-text-tertiary truncate" title={state.terminated.message}>
                            — {state.terminated.message.slice(0, 80)}{state.terminated.message.length > 80 ? '...' : ''}
                          </span>
                        )}
                      </div>
                    )}
                    {renderContainerCrashEvidence(
                      container.name,
                      status,
                      (isFailed || state?.waiting?.reason === 'CrashLoopBackOff') &&
                        !(container.restartPolicy === 'Always' && Boolean(state?.terminated) && allMainContainersTerminated),
                      state?.terminated?.reason === 'OOMKilled' || (!state?.terminated && status?.lastState?.terminated?.reason === 'OOMKilled'),
                    )}
                    {(container.resources?.requests || container.resources?.limits || vpaRecommendation?.targets[container.name]) && (() => {
                      const initAppliedDiffers = hasActiveResize && hasResourceRequirementsDiff(container.resources, status?.resources)
                      const vpaTarget = vpaRecommendation?.targets[container.name]
                      return (
                        <div className="space-y-0.5 mt-1">
                          <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
                            {container.resources?.requests && (
                              <span>{initAppliedDiffers ? 'Desired requests' : 'Requests'}: {formatResources(container.resources.requests)}</span>
                            )}
                            {container.resources?.limits && (
                              <span>{initAppliedDiffers ? 'Desired limits' : 'Limits'}: {formatResources(container.resources.limits)}</span>
                            )}
                            {vpaTarget && vpaRecommendation && (
                              <VPATargetChip vpa={vpaRecommendation.vpa} target={vpaTarget} onNavigate={onNavigate} />
                            )}
                          </div>
                          {initAppliedDiffers && (
                            <div className="flex gap-4 text-theme-text-tertiary">
                              {status?.resources?.requests && (
                                <span>Applied requests: {formatResources(status.resources.requests)}</span>
                              )}
                              {status?.resources?.limits && (
                                <span>Applied limits: {formatResources(status.resources.limits)}</span>
                              )}
                            </div>
                          )}
                        </div>
                      )
                    })()}
                  </div>
                </div>
              )
            })}
          </div>
        </Section>
      )}

      {onOpenEphemeralTerminal && canExec && data.apiVersion === 'v1' && data.kind === 'Pod' && data.metadata?.uid && !data.metadata.deletionTimestamp && data.status?.phase === 'Running' && runningDebugContainers.length > 0 && (
        <Section title="Running debug containers" icon={TerminalIcon} defaultExpanded contentClassName="">
          <div className="space-y-2">{runningDebugContainers.map(container => (
            <div key={container.name} className="card-inner flex items-center gap-2 p-3">
              <div className="min-w-0 flex-1">
                <div className="break-all font-mono text-sm text-theme-text-primary">{container.name}</div>
                <div className="break-all text-xs text-theme-text-secondary">{container.image}{container.startedAt && <> · started {formatAge(container.startedAt)} ago</>}{container.targetContainerName && <> · Target: {container.targetContainerName}</>}</div>
              </div>
              <button type="button" className="btn-secondary flex shrink-0 items-center gap-1.5 px-2 py-1 text-xs"
                aria-label={`Open terminal in ${container.name}`} onClick={() => onOpenEphemeralTerminal(container.name, container.image)}>
                <TerminalIcon className="h-3.5 w-3.5" />Open terminal
              </button>
              {renderEphemeralActions?.(container.name)}
            </div>
          ))}</div>
        </Section>
      )}

      <Section title={`Containers${containers.length > 1 ? ` (${containers.length})` : ''}`} icon={HardDrive} defaultExpanded contentClassName="">
        <div className="space-y-3">
          {podResizeConditions.length > 0 && (
            <div className="rounded-lg border border-theme-border bg-theme-elevated/40 p-2.5 space-y-1.5 text-xs">
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="font-medium text-theme-text-primary">In-place resize</span>
                {podResizeConditions.map((cond) => (
                  <Badge key={cond.state} severity={cond.severity} size="sm">{cond.label}</Badge>
                ))}
              </div>
              {podResizeConditions.map((cond) => (
                cond.message ? (
                  <div
                    key={`${cond.state}-msg`}
                    className={clsx(
                      'break-words',
                      cond.severity === 'error'
                        ? 'text-red-600 dark:text-red-400'
                        : cond.severity === 'warning'
                          ? 'text-amber-600 dark:text-amber-400'
                          : 'text-theme-text-secondary',
                    )}
                  >
                    {podResizeConditions.length > 1 ? `${cond.label}: ` : ''}{cond.message}
                  </div>
                ) : null
              ))}
            </div>
          )}
          <PodAggregateResources
            resources={podResources}
            statusResources={hasActiveResize ? data.status?.resources : undefined}
          />
          <div className={clsx(
            expanded && containers.length > 1
              ? 'grid grid-cols-1 @[1250px]/pod-fs:grid-cols-2 gap-3'
              : 'space-y-3',
          )}>
          {containers.map((container: any) => {
            const status = containerStatuses.find((s: any) => s.name === container.name)
            const state = status?.state
            const stateKey = state ? Object.keys(state)[0] : 'unknown'
            const isReady = status?.ready
            const restarts = status?.restartCount || 0

            // Get last termination info for troubleshooting
            const lastTermination = status?.lastState?.terminated
            const currentWaiting = status?.state?.waiting
            const currentTerminated = status?.state?.terminated
            // A container that exited 0 (a completed Job pod) is a success, not a
            // failure — tone its badges/text sky, not red, so the drawer agrees
            // with the calm "Completed" table badge instead of screaming red.
            const terminatedOk = currentTerminated?.exitCode === 0
            const reportedFailure = !!((currentTerminated?.exitCode != null && currentTerminated.exitCode !== 0) || (currentWaiting?.reason && !['ContainerCreating', 'PodInitializing'].includes(currentWaiting.reason)))

            const containerMetric = containerMetricsMap.get(container.name)
            return (
              <div key={container.name} className={clsx(
                'card-inner-lg',
                !isReady && (
                  terminatedOk ? 'border-l-2 border-l-sky-500' :
                  reportedFailure ? 'border-l-2 border-l-semantic-error' :
                  stateKey === 'running' ? 'border-l-2 border-l-semantic-warning' :
                  undefined
                ),
              )}>
                <div className="flex items-center justify-between mb-2">
                  <span className="text-sm font-medium text-theme-text-primary">{container.name}</span>
                  <div className="flex items-center gap-2">
                    {stateKey === 'running' && canExec && onOpenTerminal && (
                      <Tooltip content="Terminal" delay={150}>
                        <button
                          onClick={() => handleOpenTerminal(container.name)}
                          className="p-1 text-slate-400 hover:text-blue-400 hover:bg-slate-600/50 rounded transition-colors"
                        >
                          <TerminalIcon className="w-4 h-4" />
                        </button>
                      </Tooltip>
                    )}
                    {stateKey === 'running' && canExec && renderPodBrowser && (
                      <Tooltip content="Browse files" delay={150}>
                        <button
                          onClick={() => setPodFilesContainer(container.name)}
                          className="p-1 text-slate-400 hover:text-blue-400 hover:bg-slate-600/50 rounded transition-colors"
                        >
                          <FolderOpen className="w-4 h-4" />
                        </button>
                      </Tooltip>
                    )}
                    {canViewLogs && (
                      <Tooltip content="Logs" delay={150}>
                        <button
                          onClick={() => handleOpenLogs(container.name)}
                          className="p-1 text-slate-400 hover:text-blue-400 hover:bg-slate-600/50 rounded transition-colors"
                        >
                          <FileText className="w-4 h-4" />
                        </button>
                      </Tooltip>
                    )}
                    <Badge severity={isReady ? 'success' : terminatedOk ? 'info' : reportedFailure ? 'error' : stateKey === 'running' && isReady === false ? 'warning' : 'neutral'}>
                      {isReady ? 'Ready' : terminatedOk ? 'Completed' : !stateKey || stateKey === 'unknown' ? 'Not started' : 'Not Ready'}
                    </Badge>
                    {stateKey !== 'unknown' && <Badge severity={stateKey === 'running' ? 'success' : terminatedOk ? 'info' : reportedFailure ? 'error' : 'neutral'}>
                      {stateKey}
                    </Badge>}
                  </div>
                </div>
                <div className="text-xs text-theme-text-secondary space-y-1">
                  {renderImageName(container.image)}
                  {restarts > 0 && (() => {
                    const { color, label } = getRestartRecency(lastTermination?.finishedAt, restarts)
                    return (
                      <div className={color}>
                        Restarts: {restarts}{label ? ` (last: ${label})` : ''}
                      </div>
                    )
                  })()}
                  {/* Show current waiting reason (e.g., CrashLoopBackOff) */}
                  {currentWaiting?.reason && !['ContainerCreating', 'PodInitializing'].includes(currentWaiting.reason) && (
                    <div className="mt-1.5 rounded-md border border-red-500/30 bg-red-500/10 px-2.5 py-1.5 text-xs">
                      <div className="font-semibold text-red-600 dark:text-red-400">{currentWaiting.reason}</div>
                      {currentWaiting.message && (
                        <div className="mt-0.5 break-words text-theme-text-secondary">{currentWaiting.message}</div>
                      )}
                    </div>
                  )}
                  {/* Show current terminated reason — sky for a clean exit-0
                      completion, red only for a genuine failure. */}
                  {currentTerminated?.reason && (
                    <div className={clsx('flex items-center gap-1', terminatedOk ? 'text-sky-500 dark:text-sky-400' : 'text-red-400')}>
                      <span className="font-medium">Terminated: {currentTerminated.reason}</span>
                      {currentTerminated.exitCode !== undefined && currentTerminated.exitCode !== 0 && (
                        <span className="text-theme-text-tertiary">(exit code {currentTerminated.exitCode})</span>
                      )}
                    </div>
                  )}
                  {/* Show last termination info if container restarted */}
                  {lastTermination && restarts > 0 && !currentTerminated && (
                    <div className="text-amber-400/80 space-y-0.5">
                      <div className="flex items-center gap-1">
                        <span className="font-medium">Last exit: {lastTermination.reason || 'Error'}</span>
                        {lastTermination.exitCode !== undefined && lastTermination.exitCode !== 0 && (
                          <span className="text-theme-text-tertiary">(code {lastTermination.exitCode})</span>
                        )}
                        {lastTermination.reason === 'OOMKilled' && (container.resources?.limits?.memory || podResources?.limits?.memory) && (
                          <span className="text-theme-text-tertiary">
                            — {[
                              container.resources?.limits?.memory && `limit: ${container.resources.limits.memory}`,
                              podResources?.limits?.memory && `pod limit: ${podResources.limits.memory}`,
                            ].filter(Boolean).join(', ')}
                          </span>
                        )}
                      </div>
                      {lastTermination.finishedAt && (() => {
                        const agoLabel = formatMsAgo(lastTermination.finishedAt)
                        if (!agoLabel) return null
                        const runDur = lastTermination.startedAt
                          ? getRunDuration(lastTermination.startedAt, lastTermination.finishedAt)
                          : null
                        return (
                          <div className="text-theme-text-tertiary flex items-center gap-1">
                            <span>Terminated {agoLabel}</span>
                            {runDur && <span>(ran {runDur})</span>}
                          </div>
                        )
                      })()}
                    </div>
                  )}
                  {renderContainerCrashEvidence(
                    container.name,
                    status,
                    currentWaiting?.reason === 'CrashLoopBackOff' || Boolean(currentTerminated && !terminatedOk),
                    currentTerminated
                      ? currentTerminated.reason === 'OOMKilled'
                      : lastTermination?.reason === 'OOMKilled',
                  )}
                  {container.ports && container.ports.length > 0 && (
                    <div className="flex items-center gap-2 flex-wrap">
                      <span>Ports:</span>
                      {container.ports.map((p: any) => (
                        canPortForward && renderPortAction ? (
                          <span key={`${p.name || ''}-${p.containerPort}-${p.protocol || 'TCP'}`} className="inline-flex items-center gap-1">
                            {p.name && <span className="text-theme-text-tertiary">{p.name}:</span>}
                            {renderPortAction({
                              namespace,
                              podName,
                              port: p.containerPort,
                              protocol: p.protocol || 'TCP',
                              disabled: !isRunning,
                            })}
                          </span>
                        ) : (
                          <span key={`${p.name || ''}-${p.containerPort}-${p.protocol || 'TCP'}`} className="text-theme-text-tertiary">
                            {p.name ? `${p.name}: ` : ''}{p.containerPort}/{p.protocol || 'TCP'}
                          </span>
                        )
                      ))}
                    </div>
                  )}
                  {(container.resources?.requests || container.resources?.limits || containerMetric?.usage || vpaRecommendation?.targets[container.name]) && (() => {
                    const vpaTarget = vpaRecommendation?.targets[container.name]
                    const containerAppliedDiffers = hasActiveResize && hasResourceRequirementsDiff(container.resources, status?.resources)
                    return (
                      <div className="mt-2 space-y-1.5">
                        <div className="flex flex-wrap gap-1.5">
                          {containerMetric?.usage?.cpu && (
                            <span className="inline-flex items-center gap-1 rounded bg-theme-elevated px-1.5 py-0.5 font-mono text-[11px] text-theme-text-primary">
                              <span className="text-theme-text-tertiary">CPU</span>
                              {formatCPUString(containerMetric.usage.cpu)}
                            </span>
                          )}
                          {containerMetric?.usage?.memory && (
                            <span className="inline-flex items-center gap-1 rounded bg-theme-elevated px-1.5 py-0.5 font-mono text-[11px] text-theme-text-primary">
                              <span className="text-theme-text-tertiary">Mem</span>
                              {formatMemoryString(containerMetric.usage.memory)}
                            </span>
                          )}
                          {container.resources?.requests && (
                            <span className="inline-flex items-center gap-1 rounded bg-theme-elevated px-1.5 py-0.5 font-mono text-[11px] text-theme-text-secondary">
                              <span className="text-theme-text-tertiary">{containerAppliedDiffers ? 'Desired Req' : 'Req'}</span>
                              {formatResources(container.resources.requests)}
                            </span>
                          )}
                          {container.resources?.limits && (
                            <span className="inline-flex items-center gap-1 rounded bg-theme-elevated px-1.5 py-0.5 font-mono text-[11px] text-theme-text-secondary">
                              <span className="text-theme-text-tertiary">{containerAppliedDiffers ? 'Desired Lim' : 'Lim'}</span>
                              {formatResources(container.resources.limits)}
                            </span>
                          )}
                          {vpaTarget && vpaRecommendation && (
                            <VPATargetChip vpa={vpaRecommendation.vpa} target={vpaTarget} onNavigate={onNavigate} />
                          )}
                        </div>
                        {containerAppliedDiffers && (
                          <div className="flex flex-wrap gap-1.5">
                            {status?.resources?.requests && (
                              <span className="inline-flex items-center gap-1 rounded bg-theme-elevated/60 px-1.5 py-0.5 font-mono text-[11px] text-theme-text-tertiary">
                                <span>Applied Req</span>
                                {formatResources(status.resources.requests)}
                              </span>
                            )}
                            {status?.resources?.limits && (
                              <span className="inline-flex items-center gap-1 rounded bg-theme-elevated/60 px-1.5 py-0.5 font-mono text-[11px] text-theme-text-tertiary">
                                <span>Applied Lim</span>
                                {formatResources(status.resources.limits)}
                              </span>
                            )}
                          </div>
                        )}
                      </div>
                    )
                  })()}
                  {(() => {
                    const probes = getContainerProbes(container)
                    const mountCount = container.volumeMounts?.length ?? 0
                    const envCount = (container.env?.length ?? 0) + (container.envFrom?.length ?? 0)
                    if (probes.length === 0 && !(expanded && onSwitchToConfig && (mountCount > 0 || envCount > 0))) return null
                    return (
                      <div className="mt-2 flex flex-wrap items-center gap-1.5">
                        {probes.map((p) => (
                          <Tooltip key={p.kind} content={`${p.kind} probe: ${p.action} (${p.timing})`} delay={150}>
                            <span className={clsx(
                              'inline-flex items-center gap-1 rounded border px-1.5 py-0.5 text-[11px]',
                              p.kind === 'Readiness' && stateKey === 'running' && isReady === false
                                ? 'border-amber-500/40 bg-amber-500/10 text-amber-600 dark:text-amber-400'
                                : 'border-theme-border-subtle bg-theme-base/60 text-theme-text-secondary',
                            )}>
                              <HeartPulse className="w-3 h-3 shrink-0 text-theme-text-tertiary" />
                              <span className="font-medium">{p.kind}</span>
                              <span className="font-mono text-[10px] text-theme-text-tertiary truncate max-w-[11rem]">{p.action}</span>
                            </span>
                          </Tooltip>
                        ))}
                        {expanded && onSwitchToConfig && (mountCount > 0 || envCount > 0) && (
                          <button
                            type="button"
                            onClick={onSwitchToConfig}
                            className="inline-flex items-center gap-1 rounded border border-theme-border-subtle bg-theme-base/60 px-1.5 py-0.5 text-[11px] text-accent-text hover:bg-theme-hover transition-colors"
                          >
                            {[mountCount > 0 && `${mountCount} mount${mountCount === 1 ? '' : 's'}`, envCount > 0 && `${envCount} env`].filter(Boolean).join(' · ')} →
                          </button>
                        )}
                      </div>
                    )
                  })()}
                </div>
              </div>
            )
          })}
          </div>
        </div>
        {!expanded && (
          <NamespaceLimitRangeLink
            namespace={namespace || ''}
            names={namespaceLimitRangeNames}
            scope="pod"
            onNavigate={onNavigate}
          />
        )}
      </Section>
    </>
  )

  const environmentBlock = (
    <>
      {/* Environment Variables */}
      {environment && hasResolvedEnvironmentRows && (
        <ContainerEnvironmentSection
          environment={environment}
          namespace={namespace}
          onNavigate={onNavigate}
          onReveal={onRevealEnvironment}
          onCopy={onCopy}
          copied={copied}
        />
      )}
      {hasEnvironmentDeclarations && environmentLoading && !environment && (
        <Section title="Environment Variables" icon={List} defaultExpanded={false}>
          <div className="text-xs text-theme-text-tertiary">Loading variable sources…</div>
        </Section>
      )}
      {hasEnvironmentDeclarations && environmentError && !environment && !environmentUpgrade && (
        <Section title="Environment Variables" icon={List} defaultExpanded={false}>
          <div className="space-y-2 text-xs">
            <p className="text-theme-text-secondary">Variable sources could not be loaded.</p>
            <p className="text-theme-text-tertiary">{environmentError.message}</p>
          </div>
        </Section>
      )}
      {(!environment || !hasResolvedEnvironmentRows) && !environmentLoading && (!environmentError || environmentUpgrade) && hasEnvironmentDeclarations && (
        <EnvVarsSection
          initContainers={initContainers}
          containers={containers}
          resolvedEnvFrom={resolvedEnvFrom}
          upgrade={environmentUpgrade}
        />
      )}
    </>
  )

  const secretsStoreBlock = secretsStore ? (
    <SecretsStoreMountsSection pod={data} {...secretsStore} onNavigate={onNavigate} />
  ) : null

  const resourceUsageBlock = !hideMetricsServer && !!(showTerminalUsage || currentMetrics?.containers?.length || hasMetricsHistory || metricsHistory?.collectionError || showMetricsUnavailable || noUsageYet) ? (
        <Section title="Resource Usage" icon={Activity} defaultExpanded contentClassName="">
          {isTerminal && (
            <div className="mb-3 text-sm text-theme-text-tertiary">
              Live resource usage has ended for this Pod.{metricsHistory && !hasMetricsHistory && !metricsHistoryLoading && !metricsHistoryError && ' No recorded usage is available.'}
            </div>
          )}
          {isTerminal && metricsHistoryLoading && (
            <p className="mb-3 text-sm text-theme-text-tertiary">Loading recorded usage...</p>
          )}
          {isTerminal && metricsHistoryError && (
            <AlertBanner
              variant="warning"
              title={metricsHistory ? 'Recorded usage could not be refreshed' : 'Recorded usage could not be loaded'}
              message={metricsHistoryError.message}
            />
          )}
          {noUsageYet && <MetricsUnavailableNotice noUsageYet />}
          {showMetricsUnavailable && (
            <MetricsUnavailableNotice rawError={metricsHistory?.metricsUnavailableReason} diagnosis={metricsHistory?.metricsUnavailableDiagnosis} />
          )}
          {metricsHistory?.collectionError && (
            <div className="mb-3 rounded-lg border border-yellow-500/30 bg-yellow-500/5 px-3 py-2 text-xs text-yellow-400">
              <span className="font-medium">{isTerminal ? 'Current cluster metrics collection error:' : 'Metrics collection error:'}</span>{' '}
              <span className="break-all">{metricsHistory.collectionError}</span>
            </div>
          )}
          {(hasMetricsHistory || !showMetricsUnavailable) && (
            <div className="space-y-4">
              {(metricsHistory?.containers || currentMetrics?.containers || []).map((historyContainer) => {
                // Find current metrics for this container
                const currentContainerMetrics = currentMetrics?.containers?.find(c => c.name === historyContainer.name)
                // Find the container spec to compare against limits. Native
                // sidecars live in initContainers (restartPolicy Always), so
                // fall through to them or their chart shows no limit line.
                const containerSpec = containers.find((c: any) => c.name === historyContainer.name)
                  || initContainers.find((c: any) => c.name === historyContainer.name && c.restartPolicy === 'Always')
                // A container without its own limit is still bounded by the pod-level one.
                const limits = { ...podResources?.limits, ...containerSpec?.resources?.limits }
                const requests = containerSpec?.resources?.requests

                // Get historical data points (from history or empty)
                const dataPoints = 'dataPoints' in historyContainer ? historyContainer.dataPoints : []

                return (
                  <div key={historyContainer.name} className="@container/pod-metrics card-inner-lg">
                    <div className="flex items-center justify-between mb-3">
                      <span className="text-sm font-medium text-theme-text-primary">{historyContainer.name}</span>
                    </div>

                    {dataPoints && dataPoints.length > 0 ? (
                      <div className="grid grid-cols-1 @[460px]/pod-metrics:grid-cols-2 gap-6">
                        <div>
                          <div className="text-xs text-theme-text-tertiary mb-2">CPU</div>
                          <MetricsChart
                            dataPoints={dataPoints}
                            type="cpu"
                            height={80}
                            showAxis={true}
                            limit={limits?.cpu}
                            request={requests?.cpu}
                          />
                        </div>
                        <div>
                          <div className="text-xs text-theme-text-tertiary mb-2">Memory</div>
                          <MetricsChart
                            dataPoints={dataPoints}
                            type="memory"
                            height={80}
                            showAxis={true}
                            limit={limits?.memory}
                            request={requests?.memory}
                          />
                        </div>
                      </div>
                    ) : currentContainerMetrics ? (
                      /* Fallback to simple display if no history yet */
                      <div className="grid grid-cols-2 gap-4 text-xs">
                        <div>
                          <div className="text-theme-text-tertiary mb-1">CPU</div>
                          <div className="flex items-baseline gap-1">
                            <span className="text-sm font-medium text-blue-400">{currentContainerMetrics.usage.cpu}</span>
                            {limits?.cpu && (
                              <span className="text-theme-text-tertiary">/ {limits.cpu} limit</span>
                            )}
                          </div>
                        </div>
                        <div>
                          <div className="text-theme-text-tertiary mb-1">Memory</div>
                          <div className="flex items-baseline gap-1">
                            <span className="text-sm font-medium text-purple-400">{currentContainerMetrics.usage.memory}</span>
                            {limits?.memory && (
                              <span className="text-theme-text-tertiary">/ {limits.memory} limit</span>
                            )}
                          </div>
                        </div>
                      </div>
                    ) : (
                      <div className="text-xs text-theme-text-tertiary">Collecting metrics data...</div>
                    )}
                  </div>
                )
              })}
            </div>
          )}
          {!showMetricsUnavailable && currentMetrics?.timestamp && (
            <div className="mt-2 text-xs text-theme-text-tertiary">
              Last updated: {new Date(currentMetrics.timestamp).toLocaleTimeString()}
            </div>
          )}
        </Section>
  ) : null

  const permissionsBlock = rbacData !== undefined ? (
    <PodPermissionsSection
      saName={data.spec?.serviceAccountName || 'default'}
      namespace={data.metadata?.namespace || ''}
      rbacData={rbacData}
      loading={!!rbacLoading}
      error={rbacError ?? null}
      onNavigate={onNavigate}
    />
  ) : null

  const modalsBlock = (
    <>
      {/* Image Filesystem Modal (via render prop) */}
      {selectedImage && renderImageBrowser && renderImageBrowser({
        image: selectedImage,
        namespace: namespace || '',
        podName: podName || '',
        pullSecrets: imagePullSecrets,
        onClose: () => setSelectedImage(null),
        onSwitchToPodFiles: canExec && renderPodBrowser && (isRunning || runningImageContainer) ? () => {
          setPodFilesContainer(runningImageContainer || containers[0]?.name)
        } : undefined,
      })}

      {/* Pod Filesystem Modal (via render prop) */}
      {podFilesContainer && renderPodBrowser && renderPodBrowser({
        namespace: namespace || '',
        podName: podName || '',
        containers: getExecContainerNames(data),
        initialContainer: podFilesContainer,
        onClose: () => setPodFilesContainer(null),
        onSwitchToImageFiles: (containerName?: string) => {
          const selected = containerName || podFilesContainer
          const match = [...containers, ...initContainers].find((c: any) => c.name === selected)
          if (match?.image) setSelectedImage(match.image)
        },
      })}
    </>
  )

  if (expanded) {
    const sharedFullscreenProps = {
      data,
      onCopy,
      copied,
      onNavigate,
      onOpenLogs: onOpenLogsOverride,
      onEvaluateCapacity,
      relationships,
      trackedBy,
      events,
      eventsLoading,
      eventsError,
      leadContent: leadContent ?? (hasProblems ? (
        <AlertBanner variant="error" title="Issues Detected">
          <ul className="text-xs space-y-1">
            {podProblems.map((p, i) => (
              <li key={i} className="flex items-start gap-1.5">
                <span className={clsx('w-1.5 h-1.5 rounded-full shrink-0 mt-1', SEVERITY_DOT_COLOR[p.severity])} />
                <span className="min-w-0 break-words text-red-600 dark:text-red-400">
                  {p.message}
                  {p.detail && <span className="text-theme-text-secondary">: {p.detail}</span>}
                </span>
              </li>
            ))}
          </ul>
        </AlertBanner>
      ) : null),
      introContent,
      nodeFaultBanner,
      substrateWorkerBanner,
      onSwitchToConfig,
      onSwitchToMetrics,
      onSwitchToTimeline,
      onSwitchToLogs,
      metrics: currentMetrics,
      metricsUnavailable,
      liveUsageFallback,
      hideMetricsServer,
      environment,
      rbacData,
      policyData,
      namespaceLimitRangeNames,
      networkAttachmentLookups,
      containersContent: containersBlock,
      resourceUsageContent: resourceUsageBlock,
      overviewCharts,
      overviewLogs,
      environmentContent: hasEnvironmentDeclarations || (environment && hasResolvedEnvironmentRows) ? environmentBlock : null,
      secretsStoreContent: secretsStoreBlock,
      permissionsContent: permissionsBlock,
      policyContent: policyBlock,
      extraFooter,
    }

    return (
      <>
        {view === 'config' ? (
          <PodFullscreenConfig {...sharedFullscreenProps} />
        ) : (
          <PodFullscreenOverview {...sharedFullscreenProps} />
        )}
        {modalsBlock}
      </>
    )
  }

  return (
    <>
      {legacyLeadAndStatus}
      {containersBlock}

      {/* Compact Placement & Identity + Volumes below Containers */}
      {renderCompactStatusSection()}
      <SecondaryNetworksSection pod={data} attachmentLookups={networkAttachmentLookups} onNavigate={onNavigate} />
      <PodVolumesSection
        data={data}
        namespace={namespace || ''}
        onNavigate={onNavigate}
        defaultExpanded={false}
      />

      {environmentBlock}
      {secretsStoreBlock}
      {resourceUsageBlock}

      {/* Sandbox teardown and lost serving readiness are expected after success;
          custom conditions retain their own meaning. */}
      <PodConditionsCompact
        conditions={data.status?.conditions}
        phase={data.status?.phase}
      />

      {policyBlock}
      {permissionsBlock}
      {modalsBlock}
    </>
  )
}

// ============================================================================
// POD PERMISSIONS SECTION (via ServiceAccount)
// ============================================================================
// Frames the SA's permissions in attacker terms — "if this Pod is compromised,
// here's what the attacker gets". No OSS dashboard surfaces this view cleanly
// today; the goal is to make blast radius legible without leaving the Pod page.

interface PodPermissionsSectionProps {
  saName: string
  namespace: string
  rbacData: RBACSubjectResponse | null
  loading: boolean
  error: Error | null
  onNavigate?: (ref: { kind: string; namespace: string; name: string }) => void
}

// Verb categorization for the permissiveness scorer + blast-radius detector.
// Badge colors come from the shared rbacVerbBadgeClass (theme-aware).
// Blast-radius detection and scoring shared with Workload / ServiceAccount
// renderers — see utils/rbac-blast-radius.ts.

function PodPermissionsSection({
  saName,
  namespace,
  rbacData,
  loading,
  error,
  onNavigate,
}: PodPermissionsSectionProps) {
  const title = `Permissions via ServiceAccount: ${saName}`

  if (loading) {
    return (
      <Section key="loading" title={title} icon={Shield} defaultExpanded={false}>
        <div className="text-sm text-theme-text-tertiary">Loading RBAC graph…</div>
      </Section>
    )
  }
  if (error) {
    // Permissions is a bonus section here; when RBAC is simply not available
    // (cluster-static) or forbidden, hide it rather than repeat a note on every
    // Pod. Genuine faults still surface.
    if (isRBACUnavailable(error)) return null
    return <RBACErrorSection title={title} error={error} />
  }
  if (!rbacData) return null

  const direct = rbacData.direct ?? []
  const inheritedAll = (rbacData.inheritedFromGroups ?? []).flatMap((g) => g.bindings)
  const inheritedCount = inheritedAll.length
  const directCount = direct.length
  const ruleCount = rbacData.flat?.length ?? 0

  const blastReasons = detectBlastRadius(rbacData)

  // Top-5 most-permissive rules across the full flat set.
  const sortedRules = [...(rbacData.flat ?? [])].sort(
    (a, b) => rulePermissivenessScore(b) - rulePermissivenessScore(a),
  )
  const previewRules = sortedRules.slice(0, 5)
  const moreCount = Math.max(0, sortedRules.length - previewRules.length)

  // Default collapsed: most operators opening a Pod want Status / Containers
  // / Resource Usage / Events, not "what could this Pod do if compromised".
  // That's an incident-response question, not daily-browsing. Auto-expand
  // when something *is* risky so the page still shouts when it should.
  const hasBlastRadius = blastReasons.length > 0
  return (
    <Section key="ready" title={title} icon={Shield} defaultExpanded={hasBlastRadius}>
      {/* Blast-radius alert — only when something risky was detected. */}
      {blastReasons.length > 0 && (
        <AlertBanner variant="warning" title="Blast radius">
          <div className="text-xs">
            If this Pod is compromised, the attacker inherits the
            ServiceAccount's permissions, which include:
          </div>
          <ul className="mt-1.5 text-xs space-y-1">
            {blastReasons.map((r, i) => (
              <li key={i}>
                <span className="text-theme-text-secondary">
                  {r.binding.binding.kind} <span className="font-medium">{r.binding.binding.name}</span>
                </span>{' '}
                <span className="text-theme-text-tertiary">{r.reason}</span>
              </li>
            ))}
          </ul>
        </AlertBanner>
      )}

      {/* One-line summary */}
      <div className="text-xs text-theme-text-tertiary mb-3">
        {directCount} direct binding{directCount === 1 ? '' : 's'} ·{' '}
        {inheritedCount} inherited via group
        {inheritedCount === 1 ? '' : 's'} ·{' '}
        {ruleCount} distinct rule{ruleCount === 1 ? '' : 's'}
        {rbacData.truncated && <span className="text-orange-400"> (truncated)</span>}
      </div>

      {/* Top-N most-permissive rules. When the SA has zero permissions,
       *  call that out explicitly — silence would look like a fetch error. */}
      {previewRules.length === 0 ? (
        <div className="text-sm text-theme-text-tertiary">
          This ServiceAccount has no effective permissions in the cluster.
        </div>
      ) : (
        <div className="space-y-1">
          {previewRules.map((r, i) => (
            <PodRulePreviewLine key={i} rule={r} />
          ))}
          {moreCount > 0 && (
            <div className="text-xs text-theme-text-tertiary">
              +{moreCount} more rule{moreCount === 1 ? '' : 's'} — open the
              ServiceAccount to see the full grant.
            </div>
          )}
        </div>
      )}

      {/* Footer link to the SA detail page where Effective Permissions
       *  has the per-binding provenance + full rules. */}
      <div className="mt-3 text-xs">
        <ResourceLink
          name={saName}
          kind="serviceaccounts"
          namespace={namespace}
          label="View full permissions →"
          onNavigate={onNavigate}
        />
      </div>
    </Section>
  )
}

function PodRulePreviewLine({ rule }: { rule: RBACPolicyRule }) {
  const verbs = rule.verbs ?? []
  const resources = rule.resources ?? []
  const nonResourceURLs = rule.nonResourceURLs ?? []
  const groups = rule.apiGroups ?? []
  const isNonResource = resources.length === 0 && nonResourceURLs.length > 0
  return (
    <div className="flex items-center gap-1 flex-wrap text-xs">
      {verbs.map((v) => (
        <span key={v} className={clsx('badge', rbacVerbBadgeClass(v))}>{v}</span>
      ))}
      <span className="text-theme-text-secondary">on</span>
      {isNonResource ? (
        nonResourceURLs.map((u) => (
          <span key={u} className="badge font-mono bg-theme-elevated text-theme-text-secondary">{u}</span>
        ))
      ) : (
        resources.map((r) => (
          <span key={r} className={clsx('badge', rbacResourceBadgeClass)}>
            {r === '*' ? '*' : r}
          </span>
        ))
      )}
      {!isNonResource && groups.length > 0 && groups.some((g) => g !== '') && (
        <>
          <span className="text-theme-text-secondary">in</span>
          {groups.map((g) => (
            <span key={g} className={clsx('badge', rbacApiGroupBadgeClass)}>
              {g === '' ? 'core' : g}
            </span>
          ))}
        </>
      )}
    </div>
  )
}

function VPATargetChip({ vpa, target, onNavigate }: { vpa: ResourceRef; target: ContainerRequests[string]; onNavigate?: PodRendererProps['onNavigate'] }) {
  return (
    <button
      type="button"
      onClick={() => onNavigate?.(vpa)}
      title={`Target recommended by VerticalPodAutoscaler ${vpa.name}`}
      className="inline-flex items-center gap-1 rounded bg-theme-elevated px-1.5 py-0.5 font-mono text-[11px] text-theme-text-secondary hover:bg-theme-hover"
    >
      <span className="text-theme-text-tertiary">VPA</span>
      {formatResources(target)}
    </button>
  )
}
