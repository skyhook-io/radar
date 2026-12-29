import { connectionHeaderValue } from '../../../api/connectionBinding'
import { usePodDetailAccess } from '../PodDebugAction'
import { StopDebugContainer } from '../StopDebugContainer'
import { getApiBase } from '../../../api/config'
import { SUBSTRATE_WORKER_POOL_LABEL } from '@skyhook-io/k8s-ui/components/resources/resource-utils-agent-runtimes'
import { SubstrateWorkerPodContext } from '../../substrate/SubstrateWorkerPodContext'
import { hasPrometheusCharts } from '../../../api/prometheusCharts'
import { PodRenderer as BasePodRenderer } from '@skyhook-io/k8s-ui/components/resources/renderers/PodRenderer'
import type { CopyHandler } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import { getPodNetworks, uniqueNetworkAttachmentRefs } from '@skyhook-io/k8s-ui/utils/multus'
import { podCrashEvidenceFingerprint, podHasRecoveringCrashCandidate, podRecoveringCrashContainers, type PodCrashEvidenceResponse, type PodEnvironmentRevealResponse, type PodOpenLogsOptions, type Relationships, type ResolvedEnvFrom, type TimelineEvent } from '@skyhook-io/k8s-ui'
import { useCallback, useMemo, type ReactNode } from 'react'
import { PodOverviewPrometheusCharts, PodRecentLogsPreview, getLatestSeriesSample } from './PodOverviewWidgets'
import { useNavigate } from 'react-router-dom'
import { useOpenTerminal, useOpenLogs } from '../../dock'
import { useCapabilitiesContext, useNamespacedCapabilities } from '../../../contexts/CapabilitiesContext'
import { useIsFeatureDisabled } from '../../../context/NavCustomization'
import { getVisibleLiveMetrics, isLiveMetricsUnavailable, shouldFetchLiveMetrics, usePodCrashEvidence, usePodEnvironment, usePodMetrics, useNodeFaults, usePodMetricsHistory, usePrometheusResourceMetrics, usePrometheusStatus, useRadarFeature, useResourceEvents, useResources, useRevealPodEnvironment } from '../../../api/client'
import { toSecretsStoreRead } from '../../../api/secretsStore'
import {
  SECRETS_STORE_GROUP, SECRET_PROVIDER_CLASSES, SECRET_PROVIDER_CLASS_POD_STATUSES, getSecretsStoreVolumes,
} from '@skyhook-io/k8s-ui/components/resources/resource-utils-secrets-store'
import { useRBACSubject } from '../../../api/rbac'
import { usePodVPARecommendation } from '../../../api/podVPA'
import { usePolicyResource } from '../../../api/policy'
import { useNetworkAttachmentLookups } from '../../../api/networkAttachments'
import { podLimitRangeNames, useNamespaceLimitRanges } from '../../../api/quotas'
import { podAwaitsScheduling } from '../../capacity/podDemandGate'
import { PortForwardInlineButton } from '../../portforward/PortForwardButton'
import { ImageFilesystemModal } from '../ImageFilesystemModal'
import { PodFilesystemModal } from '../PodFilesystemModal'

interface PodRendererProps {
  data: any
  expanded?: boolean
  view?: 'overview' | 'config'
  onCopy: CopyHandler
  copied: string | null
  onNavigate?: (ref: { kind: string; namespace: string; name: string }) => void
  onOpenLogs?: (podName: string, containerName: string, options?: PodOpenLogsOptions) => void
  resolvedEnvFrom?: ResolvedEnvFrom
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
  extraFooter?: ReactNode
}

export function PodRenderer({
  data,
  expanded,
  view,
  onCopy,
  copied,
  onNavigate,
  onOpenLogs,
  resolvedEnvFrom,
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
  extraFooter,
}: PodRendererProps) {
  const namespace = data.metadata?.namespace
  const podName = data.metadata?.name
  const { support: substrateWorkspace } = useRadarFeature('substrateWorkspace')
  const substratePool = data.metadata?.labels?.[SUBSTRATE_WORKER_POOL_LABEL]
  const isTerminal = data.status?.phase === 'Succeeded' || data.status?.phase === 'Failed'
  const environmentEnabled = [...(data.spec?.initContainers ?? []), ...(data.spec?.containers ?? [])]
    .some((container: any) => container.env?.length > 0 || container.envFrom?.length > 0)
  const environmentQuery = usePodEnvironment(namespace ?? '', podName ?? '', environmentEnabled)
  const revealEnvironment = useRevealPodEnvironment()
  const nodeFaults = useNodeFaults(data.spec?.nodeName)

  const openTerminal = useOpenTerminal()
  const openLogsPanel = useOpenLogs()
  const navigate = useNavigate()

  // Unscheduled pod on a Karpenter cluster -> bridge into the Capacity Demand
  // view (the purpose-built surface for "why is this pod pending").
  const capacityDisabled = useIsFeatureDisabled('capacity')
  const karpenterState = useCapabilitiesContext().karpenter?.state
  const karpenterAvailable = !capacityDisabled && karpenterState === 'available'
  const awaitsScheduling = podAwaitsScheduling(data)

  // Capabilities (namespace-scoped: re-checks RBAC if globally denied)
  const nsCaps = useNamespacedCapabilities(namespace)
  const { canViewLogs, logsUnknown, showPortForward } = nsCaps
  const { canExec, canOpenEphemeralTerminal } = usePodDetailAccess(data, nsCaps)

  // Lazy server-analyzed crash-log excerpts for actively failing containers.
  const crashFingerprint = useMemo(() => podCrashEvidenceFingerprint(data), [data])
  const isRecoveringCrash = useMemo(() => podHasRecoveringCrashCandidate(data), [data])
  const shouldPollCrashEvidence = useCallback(
    (resp: PodCrashEvidenceResponse | undefined) => {
      const recovering = podRecoveringCrashContainers(data, Date.now())
      if (recovering.length === 0) return false
      if (!resp) return true
      const evidenceContainers = new Set(resp.evidence.map((e) => e.container))
      return recovering.some((name) => evidenceContainers.has(name))
    },
    [data],
  )
  const crashEvidenceEnabled = Boolean(crashFingerprint) && !(expanded && view === 'config') && canViewLogs && !logsUnknown
  const crashEvidenceQuery = usePodCrashEvidence(
    namespace ?? '',
    podName ?? '',
    crashFingerprint,
    crashEvidenceEnabled,
    isRecoveringCrash ? 60_000 : undefined,
    isRecoveringCrash ? shouldPollCrashEvidence : undefined,
  )
  const crashEvidenceStatus = (crashEvidenceQuery.error as { status?: unknown } | null)?.status
  const crashEvidenceRevokedOrMissing =
    crashEvidenceStatus === 401 || crashEvidenceStatus === 403 || crashEvidenceStatus === 404 || crashEvidenceStatus === 409
  const visibleCrashEvidence =
    crashEvidenceEnabled && !crashEvidenceRevokedOrMissing ? crashEvidenceQuery.data : undefined
  const visibleCrashEvidenceError =
    crashEvidenceEnabled && crashEvidenceQuery.error && !crashEvidenceRevokedOrMissing
      ? (crashEvidenceQuery.error as Error)
      : null

  // Metrics
  const metricsHistoryQuery = usePodMetricsHistory(namespace, podName)
  const { data: metricsHistory } = metricsHistoryQuery
  const historyMetricsUnavailable = metricsHistory?.metricsUnavailable === true
  const liveMetricsEnabled = !isTerminal && shouldFetchLiveMetrics(metricsHistoryQuery.isFetched || metricsHistoryQuery.isError, historyMetricsUnavailable)
  const { data: metrics } = usePodMetrics(namespace, podName, { enabled: liveMetricsEnabled })
  const metricsUnavailable = historyMetricsUnavailable || isLiveMetricsUnavailable(liveMetricsEnabled, metrics)
  const visibleMetrics = getVisibleLiveMetrics(liveMetricsEnabled, metricsUnavailable, metrics)

  const podHasNeverRun =
    data.status?.phase === 'Pending' &&
    ![...(data.status?.containerStatuses ?? []), ...(data.status?.initContainerStatuses ?? [])].some(
      (s: any) => s.state?.running || s.state?.terminated || s.lastState?.terminated || (s.restartCount || 0) > 0,
    )
  const showOverviewWidgets = Boolean(expanded && view !== 'config')

  // Hide metrics-server section when Prometheus has CPU data
  const { data: prometheusStatus } = usePrometheusStatus()
  const prometheusConnected = hasPrometheusCharts(prometheusStatus)
  const { data: prometheusCPU, isLoading: prometheusCPULoading, error: prometheusCPUError } = usePrometheusResourceMetrics(
    'Pod', namespace ?? '', podName ?? '', 'cpu', '1h', prometheusConnected,
  )
  const { data: prometheusMemory, isLoading: prometheusMemoryLoading, error: prometheusMemoryError } = usePrometheusResourceMetrics(
    'Pod', namespace ?? '', podName ?? '', 'memory', '1h', prometheusConnected && showOverviewWidgets && !podHasNeverRun,
  )
  const prometheusHasCPU = !prometheusCPUError && (prometheusCPU?.result?.series?.some(
    s => s.dataPoints?.length > 0,
  ) ?? false)
  const prometheusHasMemory = !prometheusMemoryError && (prometheusMemory?.result?.series?.some(
    s => s.dataPoints?.length > 0,
  ) ?? false)
  const hideMetricsServer = prometheusHasCPU || (prometheusConnected && prometheusCPULoading)

  // On Prometheus-only clusters (metrics-server unavailable), feed latest
  // Prometheus samples into the Compute tile so it agrees with the charts below.
  // If the newest sample is stale (> 5m before window end), surface its timestamp
  // so old data is never mistaken for current live usage.
  const liveUsageFallback = useMemo(() => {
    if (!showOverviewWidgets || podHasNeverRun || isTerminal) return undefined
    const hasMetricsServerCpu = Boolean(visibleMetrics?.containers?.some((c) => Boolean(c.usage?.cpu)))
    const hasMetricsServerMem = Boolean(visibleMetrics?.containers?.some((c) => Boolean(c.usage?.memory)))
    if (hasMetricsServerCpu && hasMetricsServerMem) return undefined
    const cpuSample = !hasMetricsServerCpu && prometheusHasCPU
      ? getLatestSeriesSample(prometheusCPU?.result?.series ?? [])
      : null
    const memSample = !hasMetricsServerMem && prometheusHasMemory
      ? getLatestSeriesSample(prometheusMemory?.result?.series ?? [])
      : null
    if (!cpuSample && !memSample) return undefined
    const latestTs = Math.max(cpuSample?.timestamp ?? 0, memSample?.timestamp ?? 0)
    const windowEnd = Math.max(
      cpuSample ? (prometheusCPU?.end ?? 0) : 0,
      memSample ? (prometheusMemory?.end ?? 0) : 0,
    )
    const staleThreshold = Math.max((prometheusCPU?.stepSeconds ?? prometheusMemory?.stepSeconds ?? 60) * 3, 300)
    const isStale = windowEnd > 0 && latestTs > 0 && windowEnd - latestTs > staleThreshold
    return {
      cpuNano: cpuSample ? cpuSample.value * 1e9 : undefined,
      memBytes: memSample ? memSample.value : undefined,
      sampleTimestamp: isStale ? latestTs : undefined,
    }
  }, [showOverviewWidgets, podHasNeverRun, isTerminal, visibleMetrics, prometheusHasCPU, prometheusCPU, prometheusHasMemory, prometheusMemory])

  // RBAC reverse-lookup for the Pod's ServiceAccount. Defaults to "default" —
  // that's the SA every Pod uses when spec.serviceAccountName is unset, which
  // is itself a useful signal (operators often don't realize "default" still
  // has whatever permissions the namespace's defaults grant).
  const saName = data.spec?.serviceAccountName || 'default'
  const vpaRecommendation = usePodVPARecommendation(relationships)
  const { data: rbacData, isLoading: rbacLoading, error: rbacError } = useRBACSubject(
    'ServiceAccount', namespace ?? '', saName, !!namespace,
  )

  const { data: policyData, isLoading: policyLoading, error: policyError } = usePolicyResource(
    'pods', namespace ?? '', podName, !!namespace && !!podName,
  )

  const { data: limitRanges, isSuccess: limitRangesReady } = useNamespaceLimitRanges(namespace ?? '', !!namespace)

  const networkAttachmentRefs = useMemo(() => uniqueNetworkAttachmentRefs(getPodNetworks(data).rows), [data])
  const networkAttachmentLookups = useNetworkAttachmentLookups(networkAttachmentRefs)

  // Secrets Store CSI: read only for a Pod that mounts such a volume.
  const usesSecretsStore = !!namespace && getSecretsStoreVolumes(data).length > 0
  const providerClasses = useResources<any>(SECRET_PROVIDER_CLASSES, namespace, SECRETS_STORE_GROUP, { enabled: usesSecretsStore })
  const providerStatuses = useResources<any>(SECRET_PROVIDER_CLASS_POD_STATUSES, namespace, SECRETS_STORE_GROUP, { enabled: usesSecretsStore })
  // The query the detail view's Events section already runs, so it shares that cache.
  const podEvents = useResourceEvents(usesSecretsStore ? 'pods' : '', namespace ?? '', podName ?? '', '')

  return (
    <BasePodRenderer
      data={data}
      expanded={expanded}
      view={view}
      relationships={relationships}
      trackedBy={trackedBy}
      events={events}
      eventsLoading={eventsLoading}
      eventsError={eventsError}
      leadContent={leadContent}
      introContent={introContent}
      onSwitchToConfig={onSwitchToConfig}
      onSwitchToMetrics={onSwitchToMetrics}
      onSwitchToTimeline={onSwitchToTimeline}
      onSwitchToLogs={onSwitchToLogs}
      liveUsageFallback={liveUsageFallback}
      overviewCharts={
        showOverviewWidgets && !podHasNeverRun && prometheusConnected && (prometheusHasCPU || prometheusHasMemory || prometheusCPULoading || prometheusMemoryLoading) ? (
          <PodOverviewPrometheusCharts
            data={data}
            cpuResponse={prometheusCPU}
            memoryResponse={prometheusMemory}
            cpuLoading={prometheusCPULoading}
            memoryLoading={prometheusMemoryLoading}
            onOpenMetrics={onSwitchToMetrics}
          />
        ) : undefined
      }
      overviewLogs={
        showOverviewWidgets ? (
          <PodRecentLogsPreview
            data={data}
            canViewLogs={canViewLogs}
            onOpenLogs={onOpenLogs}
            onSwitchToLogs={onSwitchToLogs}
          />
        ) : undefined
      }
      extraFooter={extraFooter}
      substrateWorkerContext={substrateWorkspace !== 'unsupported' && substratePool && namespace && podName ? <SubstrateWorkerPodContext namespace={namespace} pool={substratePool} pod={podName} resource={data} framed={expanded} /> : undefined}
      nodeFaults={nodeFaults}
      onCopy={onCopy}
      copied={copied}
      onNavigate={onNavigate}
      onOpenLogs={onOpenLogs}
      onEvaluateCapacity={
        karpenterAvailable && awaitsScheduling
          ? () =>
              navigate(
                `/capacity/demand?pod=${encodeURIComponent(`${data.metadata?.namespace ?? ''}/${data.metadata?.name ?? ''}`)}`,
              )
          : undefined
      }
      resolvedEnvFrom={resolvedEnvFrom}
      environment={environmentQuery.data}
      environmentLoading={environmentQuery.isLoading}
      environmentError={environmentQuery.error as Error | null}
      onRevealEnvironment={(container, variable): Promise<PodEnvironmentRevealResponse> => revealEnvironment.mutateAsync({
        namespace: namespace ?? '',
        podName: podName ?? '',
        container,
        variable,
      })}
      vpaRecommendation={vpaRecommendation}
      rbacData={rbacData ?? null}
      rbacLoading={rbacLoading}
      rbacError={rbacError as Error | null}
      policyData={policyData ?? null}
      policyLoading={policyLoading}
      policyError={policyError as Error | null}
      namespaceLimitRangeNames={limitRangesReady ? podLimitRangeNames(limitRanges) : undefined}
      networkAttachmentLookups={networkAttachmentLookups}

      secretsStore={usesSecretsStore ? {
        classes: toSecretsStoreRead({ data: providerClasses.data, coverage: providerClasses.coverage, error: providerClasses.error, isLoading: providerClasses.isLoading }),
        statuses: toSecretsStoreRead({ data: providerStatuses.data, coverage: providerStatuses.coverage, error: providerStatuses.error, isLoading: providerStatuses.isLoading }),
        events: podEvents.k8sError ? undefined : podEvents.k8sEvents,
      } : undefined}
      canExec={canExec}
      canViewLogs={canViewLogs}
      canPortForward={showPortForward}
      onOpenTerminal={(params) => openTerminal(params)}
      onOpenEphemeralTerminal={canOpenEphemeralTerminal ? (name, image) => openTerminal({
        namespace, podName, containerName: name, containers: [name],
        debugSession: { podUID: data.metadata.uid, image, connectionId: connectionHeaderValue(), apiBase: getApiBase() },
      }) : undefined}
      renderEphemeralActions={container => <StopDebugContainer pod={data.metadata} container={container} />}
      onOpenLogsPanel={(params) => openLogsPanel(params)}
      crashEvidence={visibleCrashEvidence}
      crashEvidenceLoading={crashEvidenceEnabled && crashEvidenceQuery.isPending && crashEvidenceQuery.fetchStatus === 'fetching'}
      crashEvidenceError={visibleCrashEvidenceError}
      onRetryCrashEvidence={() => { void crashEvidenceQuery.refetch() }}
      retryingCrashEvidence={crashEvidenceQuery.isFetching}
      renderPortAction={({ namespace: ns, podName: pod, port, protocol, disabled }) => (
        <PortForwardInlineButton
          namespace={ns}
          podName={pod}
          port={port}
          protocol={protocol}
          disabled={disabled}
        />
      )}
      metrics={visibleMetrics}
      metricsHistory={metricsHistory}
      metricsHistoryLoading={metricsHistoryQuery.isLoading}
      metricsHistoryError={metricsHistoryQuery.error}
      metricsUnavailable={metricsUnavailable}
      hideMetricsServer={hideMetricsServer}
      renderImageBrowser={({ image, namespace: ns, podName: pod, pullSecrets, onClose, onSwitchToPodFiles }) => (
        <ImageFilesystemModal
          open={true}
          onClose={onClose}
          image={image}
          namespace={ns}
          podName={pod}
          pullSecrets={pullSecrets}
          onSwitchToPodFiles={onSwitchToPodFiles}
        />
      )}
      renderPodBrowser={({ namespace: ns, podName: pod, containers, initialContainer, onClose, onSwitchToImageFiles }) => (
        <PodFilesystemModal
          open={true}
          onClose={onClose}
          namespace={ns}
          podName={pod}
          containers={containers}
          initialContainer={initialContainer}
          onSwitchToImageFiles={onSwitchToImageFiles}
          pod={data}
        />
      )}
    />
  )
}
