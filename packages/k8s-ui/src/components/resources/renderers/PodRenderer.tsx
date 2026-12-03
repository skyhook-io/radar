import { useState, type ReactNode, type JSX } from 'react'
import { Server, HardDrive, Terminal as TerminalIcon, FileText, Activity, CirclePlay, FolderOpen, List, Eye, EyeOff, Shield, Info } from 'lucide-react'
import { clsx } from 'clsx'
import { PolicySection } from './PolicySection'
import { PodLogShippingSection, type PodLogShippingProps } from './PodLogShippingSection'
import type { PolicyResourceResponse } from '../../../types/policy'
import { Section, PropertyList, Property, ConditionsSection, CopyHandler, AlertBanner, ResourceLink, useOperationalIssuesShown, PodAggregateResources } from '../../ui/drawer-components'
import { SUBSTRATE_GROUP, SUBSTRATE_WORKER_POOL_LABEL } from '../resource-utils-agent-runtimes'
import { formatResources, formatDuration, getPodProblems, getPodPhaseDisplay, healthColors, SEVERITY_DOT_COLOR, getDefaultContainerName, getExecContainerNames, getRunningEphemeralContainers, formatAge, getInitContainerNames, getLogContainerNames } from '../resource-utils'
import { getResourceStatusColor, SEVERITY_BORDER } from '../../../utils/badge-colors'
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
  PodEnvironmentResponse,
  PodEnvironmentRevealResponse,
  ResolvedEnvFrom,
  RBACSubjectResponse,
  RBACPolicyRule,
} from '../../../types'
import { Tooltip } from '../../ui/Tooltip'
import { RadarUpgradeNote } from '../../ui/RadarUpgradeNote'
import { getRadarUpgradeRequirement, type RadarUpgradeRequirement } from '../../../types/fetch-error'
import { MetricsChart } from '../../ui/MetricsChart'
import { Badge } from '../../ui/Badge'
import { MetricsUnavailableNotice } from './MetricsUnavailableNotice'
import { ContainerEnvironmentSection } from './ContainerEnvironmentSection'
import { SecretsStoreMountsSection, type SecretsStoreMountsSectionProps } from './SecretsStoreRenderers'
import { formatRelativeAgeTime } from '../../../utils/format'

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
  onNavigate?: (ref: { kind: string; namespace: string; name: string }) => void
  /** When provided, container-level Logs buttons call this instead of onOpenLogsPanel */
  onOpenLogs?: (podName: string, containerName: string) => void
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
  onOpenLogsPanel?: (params: { namespace: string; podName: string; containers: string[]; containerName?: string; initContainers?: string[] }) => void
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
  /** Which Logging operator Flows ship this pod's logs. Undefined: the host
   *  didn't wire it (or the operator isn't installed); the section is omitted. */
  logShipping?: Omit<PodLogShippingProps, 'onNavigate'>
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
  onOpenLogs: onOpenLogsOverride,
  onEvaluateCapacity,
  canExec,
  canViewLogs,
  canPortForward,
  onOpenTerminal,
  onOpenEphemeralTerminal,
  onOpenLogsPanel,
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
  rbacData,
  rbacLoading,
  rbacError,
  policyData,
  policyLoading,
  policyError,
  logShipping,
  namespaceLimitRangeNames,
  networkAttachmentLookups,
  secretsStore,
}: PodRendererProps) {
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

  const handleOpenLogs = (containerName?: string) => {
    if (onOpenLogsOverride && podName && containerName) {
      onOpenLogsOverride(podName, containerName)
      return
    }
    if (namespace && podName) {
      onOpenLogsPanel?.({
        namespace,
        podName,
        containers: getLogContainerNames(data),
        containerName,
        initContainers: getInitContainerNames(data),
      })
    }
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

  return (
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

      {substrateWorkerContext ?? (substrateWorkerPool && (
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
      ))}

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

      {/* Status section */}
      <Section title="Status" icon={Server}>
        <PropertyList>
          {(() => {
            const phaseDisplay = getPodPhaseDisplay(data)
            const node = (
              <span className={clsx(healthColors[phaseDisplay.level])}>
                {phaseDisplay.text}
              </span>
            )
            return (
              <Property
                label="Phase"
                value={
                  phaseDisplay.hint ? (
                    <Tooltip content={phaseDisplay.hint} position="right">
                      {node}
                    </Tooltip>
                  ) : (
                    node
                  )
                }
              />
            )
          })()}
          <Property label="Node" value={
            data.spec?.nodeName ? <ResourceLink name={data.spec.nodeName} kind="nodes" onNavigate={onNavigate} /> : undefined
          } copyable onCopy={onCopy} copied={copied} />
          {/* A nomination outlives its meaning: the API server clears it on binding by
              default only from Kubernetes 1.35, and pod GC fails a terminating unbound
              Pod without clearing it. Only a Pending, unbound, live Pod can still use it. */}
          {data.status?.nominatedNodeName && !data.spec?.nodeName && data.status?.phase === 'Pending' && !data.metadata?.deletionTimestamp && (
            <Property
              label={
                <Tooltip content="The node this Pod is expected to run on, set by the scheduler or another component. It can change before the Pod is bound." position="right">
                  <span className="border-b border-dotted border-theme-text-tertiary cursor-help">Nominated Node</span>
                </Tooltip>
              }
              value={<ResourceLink name={data.status.nominatedNodeName} kind="nodes" onNavigate={onNavigate} />}
            />
          )}
          {data.spec?.priorityClassName && <Property label="Priority Class" value={
            <ResourceLink name={data.spec.priorityClassName} kind="priorityclasses" group="scheduling.k8s.io" onNavigate={onNavigate} />
          } />}
          {data.spec?.runtimeClassName && <Property label="Runtime Class" value={
            <ResourceLink name={data.spec.runtimeClassName} kind="runtimeclasses" group="node.k8s.io" onNavigate={onNavigate} />
          } />}
          <Property label="Pod IP" value={data.status?.podIP} copyable onCopy={onCopy} copied={copied} />
          <Property label="Host IP" value={data.status?.hostIP} />
          <Property
            label={
              <Tooltip
                content={
                  data.status?.qosClass === 'Guaranteed'
                    ? 'Guaranteed: Pod has exact resource requests=limits. Least likely to be evicted.'
                    : data.status?.qosClass === 'Burstable'
                    ? 'Burstable: Pod has some resource requests/limits. May be evicted if node is under pressure.'
                    : 'BestEffort: No resource requests/limits. First to be evicted under memory pressure.'
                }
                position="right"
              >
                <span className="border-b border-dotted border-theme-text-tertiary cursor-help">QoS Class</span>
              </Tooltip>
            }
            value={data.status?.qosClass}
          />
          <Property label="Service Account" value={
            data.spec?.serviceAccountName ? <ResourceLink name={data.spec.serviceAccountName} kind="serviceaccounts" namespace={data.metadata?.namespace || ''} onNavigate={onNavigate} /> : undefined
          } />
        </PropertyList>
      </Section>

      <SecondaryNetworksSection pod={data} attachmentLookups={networkAttachmentLookups} onNavigate={onNavigate} />

      {/* Init Containers - shown only when present */}
      {initContainers.length > 0 && (
        <Section title={`Init Containers (${initContainers.length})`} icon={CirclePlay} defaultExpanded>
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
                  'rounded-lg p-3 border-l-2',
                  isCompleted ? 'bg-theme-elevated/20' : 'bg-theme-elevated/30',
                  isCompleted ? SEVERITY_BORDER.success :
                  reportedFailure ? 'border-l-semantic-error' :
                  isInitRunning ? SEVERITY_BORDER.info :
                  SEVERITY_BORDER.neutral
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
                    {(container.resources?.requests || container.resources?.limits) && (
                      <div className="flex gap-4 mt-1">
                        {container.resources?.requests && (
                          <span>Requests: {formatResources(container.resources.requests)}</span>
                        )}
                        {container.resources?.limits && (
                          <span>Limits: {formatResources(container.resources.limits)}</span>
                        )}
                      </div>
                    )}
                  </div>
                </div>
              )
            })}
          </div>
        </Section>
      )}

      {/* Container Status */}
      {policyData !== undefined && (
        <PolicySection data={policyData} loading={policyLoading} error={policyError} />
      )}
      {logShipping && <PodLogShippingSection {...logShipping} onNavigate={onNavigate} />}

      {onOpenEphemeralTerminal && canExec && data.apiVersion === 'v1' && data.kind === 'Pod' && data.metadata?.uid && !data.metadata.deletionTimestamp && data.status?.phase === 'Running' && runningDebugContainers.length > 0 && (
        <Section title="Running debug containers" icon={TerminalIcon} defaultExpanded>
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
            </div>
          ))}</div>
        </Section>
      )}

      <Section title="Containers" icon={HardDrive} defaultExpanded>
        <div className="space-y-3">
          <PodAggregateResources resources={podResources} />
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

            return (
              <div key={container.name} className="card-inner-lg">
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
                    <div className="text-red-400 flex items-center gap-1">
                      <span className="font-medium">{currentWaiting.reason}</span>
                      {currentWaiting.message && (
                        <span className="text-theme-text-tertiary truncate" title={currentWaiting.message}>
                          — {currentWaiting.message.slice(0, 60)}{currentWaiting.message.length > 60 ? '...' : ''}
                        </span>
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
                  {(container.resources?.requests || container.resources?.limits) && (
                    <div className="flex gap-4 mt-1">
                      {container.resources?.requests && (
                        <span>Requests: {formatResources(container.resources.requests)}</span>
                      )}
                      {container.resources?.limits && (
                        <span>Limits: {formatResources(container.resources.limits)}</span>
                      )}
                    </div>
                  )}
                </div>
              </div>
            )
          })}
        </div>
        <NamespaceLimitRangeLink
          namespace={namespace || ''}
          names={namespaceLimitRangeNames}
          scope="pod"
          onNavigate={onNavigate}
        />
      </Section>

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

      {secretsStore && (
        <SecretsStoreMountsSection pod={data} {...secretsStore} onNavigate={onNavigate} />
      )}

      {/* Resource Usage (from metrics-server) — hidden when Prometheus has CPU/memory data */}
      {!hideMetricsServer && !!(showTerminalUsage || currentMetrics?.containers?.length || hasMetricsHistory || metricsHistory?.collectionError || showMetricsUnavailable || noUsageYet) && (
        <Section title="Resource Usage" icon={Activity} defaultExpanded>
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
                  <div key={historyContainer.name} className="card-inner-lg">
                    <div className="flex items-center justify-between mb-3">
                      <span className="text-sm font-medium text-theme-text-primary">{historyContainer.name}</span>
                    </div>

                    {dataPoints && dataPoints.length > 0 ? (
                      <div className="grid grid-cols-2 gap-6">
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
      )}

      {/* Sandbox teardown and lost serving readiness are expected after success;
          custom conditions retain their own meaning. */}
      <ConditionsSection
        conditions={data.status?.conditions}
        getConditionTone={(cond) =>
          data.status?.phase === 'Succeeded'
            && cond?.status === 'False'
            && ['Ready', 'ContainersReady', 'PodReadyToStartContainers'].includes(cond?.type)
            ? 'unknown'
            : undefined
        }
      />

      {/* Permissions (via ServiceAccount) — placed below the diagnostic-
       *  signal sections (status, containers, resource usage, conditions)
       *  because it answers an incident/audit question ("if this Pod is
       *  compromised, what does the attacker get?"), not a daily-browsing
       *  one. Only renders when the host wired the RBAC fetch. */}
      {rbacData !== undefined && (
        <PodPermissionsSection
          saName={data.spec?.serviceAccountName || 'default'}
          namespace={data.metadata?.namespace || ''}
          rbacData={rbacData}
          loading={!!rbacLoading}
          error={rbacError ?? null}
          onNavigate={onNavigate}
        />
      )}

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
      <Section title={title} icon={Shield}>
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
    <Section title={title} icon={Shield} defaultExpanded={hasBlastRadius}>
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
