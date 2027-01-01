import { podDebugAccessKey } from '../../api/podDebug'
import { SUBSTRATE_WORKER_POOL_LABEL } from '@skyhook-io/k8s-ui/components/resources/resource-utils-agent-runtimes'
import { SubstrateWorkerPodScope } from '../substrate/SubstrateWorkerPodContext'
import { PoolSpecStatus } from '../substrate/SubstratePoolSummary'
import { supportsWorkloadRevisions, WorkloadRevisionsButton } from './WorkloadRevisionsButton'
import { RelatedFindingsSection } from './RelatedFindingsSection'
import { decorateResourceDiagnose, resourceDetailRedirect, resourceDetailSlots, resourceIssueDetail, resourceLogs, resourceRendererOverrides } from '../../integrations/resourceHosts'
import { ApplicationEvidenceAction } from '../application-evidence/ApplicationEvidenceAction'
import { useMemo, useEffect, useCallback, useRef, useState, type ReactNode } from 'react'
import { useQueries, useQueryClient } from '@tanstack/react-query'
import { Navigate, useNavigate, useLocation, useSearchParams } from 'react-router-dom'
import { workloadPodAwaitsScheduling } from '../capacity/podDemandGate'
import { Gauge, Stethoscope } from 'lucide-react'
import {
  WorkloadView as BaseWorkloadView,
  SecretRevealProvider,
  type RevealSecret,
  WorkloadSourceSection,
  EditableYamlView,
  FetchResult,
  Section,
  type WorkloadDetailTab,
  type WorkloadExtraTab,
  type GitOpsOwnerRef,
  type HelmOwnerRef,
  type AppRow,
  type ResourceOwnershipContext,
  type ServingResourceDetail,
  type AuditFinding,
  dedupeResourceRefs,
  gitOpsRouteForOwner,
  gitOpsOwnerFromRelationships,
  isDiagnoseKind,
  isRolloutKind,
  canSetWorkloadImages,
  canPauseDeployment,
  canPatchWorkloadKind,
  canSubmitWorkflowTemplate,
  type WorkflowTemplateSubmission,
  canSuspendCronJob,
  canTriggerCronJob,
  isCoreBatchJob,
  type SetImageOwnership,
  SET_IMAGE_WRITES,
  setImageWrites,
  setImageSelectionKey,
  gitOpsWriteEvidencePaths,
  isRadarAccessReason,
  Badge,
  isCurrentExternalSecretRefreshIssue,
  isApiGroup,
  isCertificateIssuing,
  type AccessReason,
  offeredWorkloadWrites,
  deriveArgoSyncWindowState,
  useSyncWindowRefresh,
  type SetImageSelection,
  type WorkloadImageTarget,
} from '@skyhook-io/k8s-ui'
import type { ServicePortRenderProps } from '@skyhook-io/k8s-ui/components/resources/renderers/ServiceRenderer'
import { KedaPauseNotice } from '@skyhook-io/k8s-ui/components/resources/renderers/KedaPauseNotice'
import { getKedaPause } from '@skyhook-io/k8s-ui/components/resources/resource-utils-keda'
import { isJobSetV1Alpha2 } from '@skyhook-io/k8s-ui/components/resources/resource-utils-jobset-lws'
import { isCoreNode as isCoreNodeObject } from '@skyhook-io/k8s-ui/components/resources/resource-utils'
import { SUBSTRATE_GROUP } from '@skyhook-io/k8s-ui/components/resources/resource-utils-agent-runtimes'
import type { SelectedResource, ResourceRef, Relationships, ResourceWithRelationships } from '../../types'
import { CronJobSchedulingContext, CronJobSchedulingDetails } from './CronJobSchedulingEvidence'
import { NodeCertificateContext, NodeCertificateDetails, nodeCertificateContextVisible } from './NodeCertificateEvidence'
import { useHistoryPaging } from './historyPaging'
import { findInheritedGitOpsLookupRef, useResolvedGitOpsOwner } from '../../hooks/useResolvedGitOpsOwner'
import { useGitOpsWriteGuard } from '../../hooks/useGitOpsWriteGuard'
import {
  kindToPlural,
  kindToPluralWithGroup,
  apiVersionToGroup,
  withCrossViewParams,
  pluralToKind,
  relatedResourcePath,
  buildWorkloadPath,
  namespacesFromSearch,
  type NavigateToResource,
} from '../../utils/navigation'
import {
  useWorkloadHistory,
  fetchWorkloadHistoryPage,
  useChanges,
  useResourceWithRelationships,
  useTopology,
  useUpdateResource,
  usePreviewResources,
  useDeleteResource,
  useTriggerCronJob,
  useSuspendCronJob,
  useResumeCronJob,
  useSubmitWorkflowTemplate,
  useRestartWorkload,
  usePauseDeployment,
  useResumeDeployment,
  fetchWorkloadImages,
  fetchResourceWithRelationships,
  useSetWorkloadImages,
  useWorkloadRevisions,
  useRefreshRevisionsOnNewRollout,
  useRollbackWorkload,
  useRolloutAction,
  useRolloutCapabilities,
  type RolloutCapabilities,
  useWorkloadPods,
  useFluxReconcile,
  useFluxSyncWithSource,
  useFluxSuspend,
  useFluxResume,
  useArgoSync,
  useGitOpsActionCapabilities,
  useGitOpsInsights,
  useArgoRefresh,
  useArgoSuspend,
  useArgoResume,
  useCordonNode,
  useUncordonNode,
  useDrainNode,
  useNodeDrainActivity,
  useDrainPlan,
  useCascadeDeletePreview,
  useDeleteAccess,
  useResourceEvents,
  useResource,
  useWorkloadRuns,
  useApplications,
  fetchJSON,
  fetchYamlSchemas,
} from '../../api/client'
import { TIME_RANGES, PrometheusCharts, isPrometheusSupported } from '../resource/PrometheusCharts'
import { RightsizingStrip } from '../resource/RightsizingStrip'
import { WorkloadGPUTelemetry } from '../resource/WorkloadGPUTelemetry'
import { WorkloadServingMetrics } from '../resource/WorkloadServingMetrics'
import { workloadRequestsDcgmGpu } from '@skyhook-io/k8s-ui/utils/extended-resources'
import { PrometheusChartsGrid } from '../resource/PrometheusChartsGrid'
import { DatadogSetupHint, DatadogWorkloadCharts, useDatadogWorkloadCharts, WorkloadCostRightsizing } from '../resource/DatadogWorkloadCharts'
import { PodDebugAction, usePodDetailAccess, type PodDebugTarget } from '../resources/PodDebugAction'
import { PodEvictAction, podEvictAccessKey, type PodEvictTarget } from '../resources/PodEvictAction'
import { KueueWorkloadActiveAction, type KueueWorkloadTarget } from '../resources/KueueWorkloadActiveAction'
import { SveltosPauseAction, type SveltosProfile } from '../resources/SveltosPauseAction'
import { JobSuspendAction, type JobSuspendTarget } from '../resources/JobSuspendAction'
import { KedaPauseAction, kedaPauseAccessKey, type KedaScaler } from '../resources/KedaPauseAction'
import { useIsFeatureDisabled, useNavCustomization } from '../../context/NavCustomization'
import { useOptionalConnection } from '../../context/ConnectionContext'
import { RestartEventLane } from '../resource/RestartChart'
import { WorkloadCostTab } from '../cost/WorkloadCostTab'
import { isOpenCostWorkloadKind } from '../cost/kinds'
import { isRadarFeatureUnsupported } from '../../api/radarFeatures'
import { resourceActionAccessKey, useResourceActionAdapter } from '../../api/resourceActions'
import { getApiBase } from '../../api/config'
import { hasOpenObserveLinks, useOpenObserveLinks } from './useOpenObserveLinks'
import { WithStoredLogs } from '../logs/WithStoredLogs'
import {
  supportsWorkloadSource,
  toWorkloadSourceState,
  useWorkloadSource,
} from '../../api/workloadSource'
import { useTrafficAvailable } from '../../api/traffic'
import { useIssueExpansion, useIssueRowNotes } from '../issues/useIssueExpansion'
import { capacityActionForIssue } from '../issues/IssuesPane'
import { isNotFoundError, useResourceActiveChaos, useResourceAudit, useResourceIssues, useSubjectIssues, useRadarFeature, useTrace, fetchTraceWithProbes, fetchInClusterCapability, runInClusterMerged } from '../../api/client'
import { AuditAlerts, getRadarUpgradeRequirement, ResourceIssuesSection, ReachabilityView, TraceSummary, InClusterConsentDialog, traceFingerprint, staticPollUnreliable, summarizeInClusterTests, type Trace as NetworkTrace, type InClusterCapability, inClusterConsentGiven, consentRequestRows, getDefaultLogContainerName, getLogContainerNames, getInitContainerNames, getRestartedContainerNames } from '@skyhook-io/k8s-ui'
import { WorkloadLogsTab } from '../dock/WorkloadLogsTab'
import { WorkloadLogsViewer } from '../logs/WorkloadLogsViewer'
import { ScheduledWorkloadLogsViewer } from '../logs/ScheduledWorkloadLogsViewer'
import { LogsViewer } from '../logs/LogsViewer'
import { MultiPodLogsTab } from '../logs/MultiPodLogsTab'
import { RayClusterLogsTab } from '../logs/RayClusterLogsTab'
import { isKubeRayCluster } from '../logs/rayClusterPods'
import { useWorkflowStopAction } from '../../hooks/useWorkflowStopAction'
import { BatchExecutionFullscreen } from '../execution/BatchExecutionView'
import { workloadRunTimelineEvents } from '../execution/batch-timeline'
import {
  useCanUpdateSecrets,
  useCanNodeWrite,
  useNamespacedCapabilities,
  useCapabilitiesContext,
} from '../../contexts/CapabilitiesContext'
import { useOpenTerminal, useOpenLogs, useOpenWorkloadLogs, useOpenNodeTerminal } from '../dock'
import { PortForwardButton, PortForwardInlineButton } from '../portforward/PortForwardButton'
import {
  CurlButton,
  CurlPanel,
  isHttpishPort,
  defaultScheme,
  defaultPathForPort,
} from '../curl/ServiceCurlButton'
import { useToast } from '../ui/Toast'
import { CreateResourceDialog } from '../shared/CreateResourceDialog'
import { cleanYamlForDuplicate } from '../../utils/skeleton-yaml'
import { useDesktopDownload } from '../../hooks/useDesktopDownload'
import { useCompareLauncher } from '../compare/useCompareLauncher'
import { useDiagnoseCustomization } from '../../context/DiagnoseCustomization'
import { NodeDrainStatus } from './NodeDrainStatus'
import { ShareLinkButton } from '../share/ShareLinkButton'
import { drawerSharePath } from '../share/shareLink'
import { SubstrateHealthCharts } from '../resource/SubstrateHealthCharts'
import { SubstrateVerdictLine } from '../resource/SubstrateVerdictLine'
import { useAPIResources } from '../../api/apiResources'
import { recordUsageEvent } from '../../api/usage-data'
import { issueResourceOpener } from './issueResourceOpener'
import { isVeleroBackupKind } from '../velero/routes'

type TabType = WorkloadDetailTab

// The usage-report view a tab counts under. Timeline holds the resource's
// events (it replaced the Events tab), so it counts as panel:events.
const PANEL_USAGE_VIEWS: Readonly<Partial<Record<TabType, string>>> = {
  logs: 'panel:logs',
  yaml: 'panel:yaml',
  metrics: 'panel:metrics',
  timeline: 'panel:events',
}

const BATCH_EXECUTION_KINDS = new Set([
  'Job',
  'CronJob',
  'Workflow',
  'CronWorkflow',
  'WorkflowTemplate',
  'ClusterWorkflowTemplate',
  'ScaledJob',
  'JobSet',
])

export function supportsBatchExecution(kind: string, apiKind: string, group?: string, apiVersion?: string): boolean {
  if (!BATCH_EXECUTION_KINDS.has(kind)) return false
  if (kind === 'Job') return isCoreBatchJob(apiKind, group)
  if (kind === 'JobSet') {
    return group === 'jobset.x-k8s.io' && isJobSetV1Alpha2({ kind, apiVersion })
  }
  return true
}

// Longhorn serves a `nodes` plural whose objects are also Kind Node; node metrics
// only exist for the core Node.
const PROMETHEUS_KIND_GROUPS: Record<string, string> = {
  Pod: '',
  Node: '',
  Deployment: 'apps',
  StatefulSet: 'apps',
  DaemonSet: 'apps',
  ReplicaSet: 'apps',
  Job: 'batch',
  CronJob: 'batch',
}

export function isPrometheusMetricsAvailable(kind: string, resource: any, coreNodeRoute: boolean, group?: string): boolean {
  if (!isPrometheusSupported(kind)) return false
  if (group !== undefined) {
    const expected = PROMETHEUS_KIND_GROUPS[kind]
    if (expected !== undefined && group !== '' && group !== expected) return false
  }
  if (kind === 'Node') return coreNodeRoute && isCoreNodeObject(resource)
  return !(kind === 'Pod' && resource?.status?.phase === 'Pending')
}

// ============================================================================
// ROUTE WRAPPER — parses kind/ns/name from URL
// ============================================================================

interface WorkloadViewRouteProps {
  onNavigateToResource?: NavigateToResource
}

export function WorkloadViewRoute({ onNavigateToResource }: WorkloadViewRouteProps) {
  const { support: substrateWorkspace } = useRadarFeature('substrateWorkspace')
  const { support: kagentWorkspace } = useRadarFeature('kagentWorkspace')
  const location = useLocation()
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()

  // Parse /workload/:kind/:ns/:name from pathname. Segments are URL-encoded by
  // buildWorkloadPath; names can also contain literal slashes (e.g. some CRD names),
  // which survive encoding as %2F and reassemble correctly here.
  //
  // Cluster-scoped resources (Node, PersistentVolume, Namespace, …) have no
  // namespace: buildWorkloadPath encodes the namespace segment as '_'. Decode
  // that back to '' here, and tolerate a legacy empty segment ('//') and the
  // collapsed three-segment form (/workload/:kind/:name) for older links.
  const parts = location.pathname.replace(/^\//, '').split('/')
  const decode = (s: string): string => {
    try {
      return decodeURIComponent(s)
    } catch {
      return s
    }
  }
  const kind = decode(parts[1] ?? '')
  let namespace: string
  let name: string
  if (parts.length <= 3) {
    // /workload/:kind/:name — cluster-scoped link with no namespace segment.
    namespace = ''
    name = decode(parts[2] ?? '')
  } else {
    const nsSegment = parts[2] ?? ''
    namespace = nsSegment === '_' || nsSegment === '' ? '' : decode(nsSegment)
    name = parts.slice(3).map(decode).join('/')
  }
  const group = searchParams.get('apiGroup') || ''

  const handleBack = useCallback(() => {
    if (window.history.length > 1) {
      navigate(-1)
    } else {
      navigate('/')
    }
  }, [navigate])

  const handleNavigate = useCallback(
    (resource: SelectedResource) => {
      navigate(relatedResourcePath(resource))
    },
    [navigate],
  )

  // Hooks must run unconditionally — the invalid-URL guard comes after them.
  // Namespace is empty for cluster-scoped resources, so only kind + name are required.
  if (!kind || !name) {
    return (
      <div className="flex items-center justify-center h-full text-theme-text-tertiary">
        Invalid workload URL
      </div>
    )
  }

  const detailPath = resourceDetailRedirect({ kind, group, namespace, name }, searchParams, { substrateWorkspace, kagentWorkspace })
  if (detailPath) return <Navigate replace to={detailPath} state={location.state} />

  return (
    <WorkloadView
      kind={kind}
      namespace={namespace}
      name={name}
      group={group}
      onBack={handleBack}
      onNavigateToResource={onNavigateToResource || handleNavigate}
    />
  )
}

// The kinds the traffic map draws as a node of their own: those that own
// pods, which it groups under them.
const TRAFFIC_WORKLOAD_PLURALS = new Set(['deployments', 'statefulsets', 'daemonsets', 'rollouts', 'cronjobs', 'jobs'])

// ============================================================================
// WORKLOAD VIEW WRAPPER — injects data fetching hooks
// ============================================================================

interface WorkloadViewProps {
  kind: string
  namespace: string
  name: string
  onBack: () => void
  hideBackButton?: boolean
  compactHeader?: boolean
  onNavigateToResource?: NavigateToResource
  onCollapseToDrawer?: () => void
  expanded?: boolean
  /** false on the outgoing layer during an expand/collapse crossfade (default true) */
  active?: boolean
  onClose?: () => void
  onExpand?: (opts?: { yaml?: boolean }) => void
  onExpandIntent?: () => void
  onCancelExpandIntent?: () => void
  initialTab?: 'detail' | 'yaml'
  group?: string
  pushTabHistory?: boolean
  breadcrumb?: ReactNode
  extraTabs?: WorkloadExtraTab[]
  /** Shown at the top of the Overview tab, after operational issues (an
   *  application's Environments panel). */
  overviewLead?: ReactNode
  tabOrder?: string[]
  subheader?: ReactNode
  specTab?: { label?: string; icon?: ReactNode; lead?: ReactNode; render?: () => ReactNode }
  titlePrefix?: ReactNode
  workspaceHeader?: boolean
  namespaceNote?: ReactNode
  renderStatusBadge?: (resource: any) => ReactNode
  statusNote?: ReactNode
  onRefresh?: () => Promise<unknown>
  hideKindBadge?: boolean
  truncateName?: boolean
  /** 'page' (default): the address names this resource, so Copy link copies it.
   *  'drawer': the resource drawer, which is in the address only on /resources. */
  shareLink?: 'page' | 'drawer'
}

interface ImageTargetOwnershipContext {
  root: {
    resource: string
    namespace: string
    name: string
  }
  target: WorkloadImageTarget
  response: ResourceWithRelationships<Record<string, unknown>>
}

const issuingCertificateInterval = (cert: any) =>
  isApiGroup(cert.apiVersion, 'cert-manager.io') && isCertificateIssuing(cert) ? 15_000 : undefined

// rolloutActionAccess is the capabilities endpoint's verdict for the actions
// that may write the Rollout's workloadRef target rather than the Rollout.
function rolloutActionAccess(caps: RolloutCapabilities) {
  const access: Partial<Record<'setImage' | 'restart' | 'rollback', { allowed: boolean; reason?: AccessReason }>> = {}
  for (const action of ['setImage', 'restart', 'rollback'] as const) {
    if (caps[action] !== undefined) access[action] = { allowed: caps[action] === true, reason: caps.reasons?.[action] }
  }
  return access
}

function useActionsBarProps(
  kind: string,
  namespace: string,
  name: string,
  group: string | undefined,
  cascadeEnabled: boolean,
  nodeUID: string,
  pod?: PodDebugTarget & PodEvictTarget,
  reviewedActionsEnabled = true,
  kueueWorkload?: KueueWorkloadTarget,
  kedaScaler?: KedaScaler,
  job?: JobSuspendTarget,
  profile?: SveltosProfile,
) {
  const [deletePreviewOpen, setDeletePreviewOpen] = useState(false)
  const [argoSyncDialogOpen, setArgoSyncDialogOpen] = useState(false)
  const { showCopied } = useToast()
  const { features, impersonation, nodeDebug } = useCapabilitiesContext()
  const openTerminal = useOpenTerminal()
  const openLogs = useOpenLogs()
  const openWorkloadLogs = useOpenWorkloadLogs()
  const openNodeTerminal = useOpenNodeTerminal()
  const nsCaps = useNamespacedCapabilities(namespace)
  const { canViewLogs, showPortForward, workloadWritesPending } = nsCaps
  // A write the Radar ceiling refuses stays offered; the actions bar shows it
  // disabled with the reason instead of hiding it like the user's own denial.
  const workloadWrites = offeredWorkloadWrites(nsCaps.workloadWrites, nsCaps)
  const { canExec, debugImage, unverifiedReview, debugDenial, reviewStatus } = usePodDetailAccess(pod, nsCaps)
  const queryClient = useQueryClient()

  const deleteMutation = useDeleteResource()
  const resourceActionAdapter = useResourceActionAdapter()
  const restartWorkloadMutation = useRestartWorkload()
  const pauseDeploymentMutation = usePauseDeployment()
  const resumeDeploymentMutation = useResumeDeployment()
  const setWorkloadImagesMutation = useSetWorkloadImages()
  const rollbackMutation = useRollbackWorkload()
  // Only the revision dialog drives this one, and it explains a failed promote in place
  // with the retry — the generic action toast would be a second, vaguer voice.
  const rolloutDialogPromote = useRolloutAction({ reportErrors: false })
  const triggerCronJobMutation = useTriggerCronJob()
  const suspendCronJobMutation = useSuspendCronJob()
  const resumeCronJobMutation = useResumeCronJob()
  const workflowStop = useWorkflowStopAction(kind, group, namespace)
  const submitWorkflowTemplateMutation = useSubmitWorkflowTemplate()

  const isRolloutShape = isRolloutKind(kind)
  const isRollout = isRolloutShape && group === 'argoproj.io'
  const isRollbackKind = supportsWorkloadRevisions(kind, group)
  const { data: rolloutCapabilities, isPending: rolloutCapabilitiesPending } = useRolloutCapabilities(namespace, name, isRollout)
  // Restart and Rollback are the generic workload buttons, so a Rollout has to
  // withhold the callback the way promote-full does. Permissive until the probe
  // answers — withholding while it loads would flicker the shared buttons.
  const rolloutAllows = (verb: 'restart' | 'rollback' | 'setImage') =>
    !isRollout || !rolloutCapabilities || rolloutCapabilities[verb] === true || isRadarAccessReason(rolloutCapabilities.reasons?.[verb])
  // Restart and Rollback patch the workload, the verb workloadWrites checks.
  // A Rollout's probe checks the object each one really writes, which for a
  // workloadRef rollback is the referenced workload, not the Rollout.
  const canPatchWorkload = !workloadWritesPending && canPatchWorkloadKind({ name: kind, group }, workloadWrites)
  const canWrite = (verb: 'restart' | 'rollback') => (isRollout ? rolloutAllows(verb) : canPatchWorkload)
  const imageUpdatesSupported = features?.workloadImages === true
  const canSetImages = isRolloutShape
    ? imageUpdatesSupported && isRollout && !rolloutCapabilitiesPending && Boolean(rolloutCapabilities) && rolloutAllows('setImage')
    : !workloadWritesPending && canSetWorkloadImages({ name: kind, group }, workloadWrites, imageUpdatesSupported)
  const { support: replicaSetLogSupport } = useRadarFeature('replicaSetLogs')
  const isAppsReplicaSet = kind === 'replicasets' && group === 'apps'
  const { support: deploymentPauseSupport } = useRadarFeature('deploymentPause')
  const deploymentPauseAvailable =
    deploymentPauseSupport === 'supported' ||
    (resourceActionAdapter.support === 'supported' &&
      resourceActionAdapter.supportsAction('apps/Deployment/pause') &&
      resourceActionAdapter.supportsAction('apps/Deployment/resume'))
  const canPauseDeployments = !workloadWritesPending &&
    canPauseDeployment({ name: kind, group }, workloadWrites, deploymentPauseAvailable)
  const cronJobPermissionsReady = kind === 'cronjobs' && group === 'batch' && !workloadWritesPending
  const allowCronJobTrigger = cronJobPermissionsReady && canTriggerCronJob(workloadWrites)
  const allowCronJobSuspend = cronJobPermissionsReady && canSuspendCronJob(workloadWrites)
  const loadImages = useCallback(
    (params: { kind: string; namespace: string; name: string }) =>
      queryClient.fetchQuery({
        queryKey: ['workload-images', params.kind, params.namespace, params.name],
        queryFn: () => fetchWorkloadImages(params.kind, params.namespace, params.name),
        staleTime: 0,
      }),
    [queryClient],
  )
  const {
    data: revisionsList,
    isLoading: revisionsLoading,
    error: revisionsError,
  } = useWorkloadRevisions(kind.toLowerCase(), namespace, name, isRollbackKind)

  const fluxReconcileMutation = useFluxReconcile()
  const fluxSyncWithSourceMutation = useFluxSyncWithSource()
  const fluxSuspendMutation = useFluxSuspend()
  const fluxResumeMutation = useFluxResume()

  const { disabledReasons: gitOpsActionDisabledReasons } = useGitOpsActionCapabilities(kind, group, namespace, name)
  const isArgoApplication = kind === 'applications' && group === 'argoproj.io'
  const argoSyncInsightsQ = useGitOpsInsights(
    isArgoApplication && argoSyncDialogOpen ? 'applications' : '',
    namespace,
    isArgoApplication && argoSyncDialogOpen ? name : '',
    'argoproj.io',
  )
  useSyncWindowRefresh({
    appKey: JSON.stringify([getApiBase(), kind, group ?? '', namespace, name]),
    syncWindow: isArgoApplication && argoSyncDialogOpen ? argoSyncInsightsQ.data?.summary?.syncWindow : undefined,
    recheckAt: isArgoApplication && argoSyncDialogOpen ? argoSyncInsightsQ.data?.summary?.syncWindowRecheckAt : undefined,
    refetch: argoSyncInsightsQ.refetch,
  })
  const argoSyncMutation = useArgoSync()
  const argoRefreshMutation = useArgoRefresh()
  const argoSuspendMutation = useArgoSuspend()
  const argoResumeMutation = useArgoResume()
  const { upgrade: argoResumeUpgrade, blockedReason: argoResumeBlockedReason } = useRadarFeature('argoAutoSyncEnable')
  const { support: argoInheritanceSupport } = useRadarFeature('argoSyncInheritance')
  const { support: cronJobJobNameSupport } = useRadarFeature('cronJobTriggerJobName')
  const { support: workflowTemplateSubmitSupport, upgrade: workflowTemplateSubmitUpgrade } = useRadarFeature('workflowTemplateSubmit')
  const isArgoWorkflowTemplate = kind === 'workflowtemplates' && group === 'argoproj.io'
  const canSubmitTemplates = !workloadWritesPending &&
    canSubmitWorkflowTemplate({ name: kind, group }, workloadWrites, workflowTemplateSubmitSupport === 'supported')

  const {
    data: cascadePreview,
    isFetching: cascadeLoading,
    isError: cascadeError,
  } = useCascadeDeletePreview(
    kind,
    namespace,
    name,
    group,
    cascadeEnabled && deletePreviewOpen,
  )

  const { data: deleteAccess } = useDeleteAccess(kind, namespace, name, group, !isVeleroBackupKind(kind, group))

  const canNodeWrite = useCanNodeWrite()
  const cordonMutation = useCordonNode()
  const uncordonMutation = useUncordonNode()
  const drainMutation = useDrainNode(nodeUID)
  const { activity: drainActivity } = useNodeDrainActivity(name, nodeUID)
  const drainPlanMutation = useDrainPlan()

  const { renderAction: renderDiagnose } = useDiagnoseCustomization()

  return {
    canExec,
    canOpenNodeTerminal: nodeDebug,
    canViewLogs,
    canPortForward: showPortForward,
    onOpenTerminal: openTerminal,
    podDebugAction: pod && <PodDebugAction key={pod.metadata.uid} pod={pod} defaultImage={debugImage} unverifiedReview={unverifiedReview} debugDenial={debugDenial} reviewStatus={reviewStatus} />,
    podEvictAction: pod && <PodEvictAction pod={pod} adapter={resourceActionAdapter} enabled={reviewedActionsEnabled} />,
    kueueWorkloadAction: kueueWorkload && <KueueWorkloadActiveAction workload={kueueWorkload} adapter={resourceActionAdapter} enabled={reviewedActionsEnabled} />,
    integrationActions: job
      ? <JobSuspendAction job={job} adapter={resourceActionAdapter} enabled={reviewedActionsEnabled} />
      : kedaScaler
        ? <KedaPauseAction scaler={kedaScaler} adapter={resourceActionAdapter} enabled={reviewedActionsEnabled} />
        : profile && <SveltosPauseAction profile={profile} adapter={resourceActionAdapter} enabled={reviewedActionsEnabled} />,
    onOpenLogs: openLogs,
    onOpenWorkloadLogs: openWorkloadLogs,
    replicaSetLogs: isAppsReplicaSet && replicaSetLogSupport === 'supported',
    replicaSetLogTab: isAppsReplicaSet && replicaSetLogSupport !== 'unsupported',
    onOpenNodeTerminal: openNodeTerminal,
    onCopyCommand: (text: string, message: string, event: React.MouseEvent) =>
      showCopied(text, message, event),
    renderPortForward: ({
      type,
      namespace: ns,
      name: n,
      className,
    }: {
      type: 'pod' | 'service'
      namespace: string
      name: string
      className?: string
    }) => <PortForwardButton type={type} namespace={ns} name={n} className={className} />,
    renderDiagnose: decorateResourceDiagnose(renderDiagnose),
    // Deleting a Velero Backup object leaves the backup in storage and Velero
    // recreates the object; the Velero host offers Delete backup instead.
    onDelete: isVeleroBackupKind(kind, group)
      ? undefined
      : (
          params: Parameters<typeof deleteMutation.mutate>[0],
          callbacks?: { onSuccess?: () => void },
        ) => deleteMutation.mutate(params, { onSuccess: result => { if (!result.outcomeUnknown) callbacks?.onSuccess?.() } }),
    isDeleting: deleteMutation.isPending,
    deleteAccess,
    impersonation,
    // Until the namespace answer arrives, the cluster-wide reasons would wrongly
    // disable actions the namespace allows.
    capabilityReasons: workloadWritesPending ? undefined : nsCaps.reasons,
    capabilityNeeds: workloadWritesPending ? undefined : nsCaps.needs,
    workloadActionAccess: isRollout && rolloutCapabilities ? rolloutActionAccess(rolloutCapabilities) : undefined,
    onDeletePreviewOpenChange: setDeletePreviewOpen,
    cascadeDetail: cascadePreview,
    cascadeDependents: cascadePreview?.dependents,
    cascadeLoading,
    cascadeRootResolved: cascadePreview?.rootResolved,
    cascadePreviewFailed: Boolean(cascadeError),
    onRestart: canWrite('restart')
      ? (params: Parameters<typeof restartWorkloadMutation.mutate>[0]) =>
          restartWorkloadMutation.mutate(params)
      : undefined,
    isRestarting: restartWorkloadMutation.isPending,
    resourceActionAdapter,
    onPauseDeployment: canPauseDeployments
      ? (params: Parameters<typeof pauseDeploymentMutation.mutate>[0]) =>
          pauseDeploymentMutation.mutate(params)
      : undefined,
    onResumeDeployment: canPauseDeployments
      ? (params: Parameters<typeof resumeDeploymentMutation.mutate>[0]) =>
          resumeDeploymentMutation.mutate(params)
      : undefined,
    isPausingDeployment: pauseDeploymentMutation.isPending,
    isResumingDeployment: resumeDeploymentMutation.isPending,
    onLoadImages: canSetImages ? loadImages : undefined,
    onSetImages: canSetImages
      ? (params: Parameters<typeof setWorkloadImagesMutation.mutateAsync>[0]) =>
          setWorkloadImagesMutation.mutateAsync(params)
      : undefined,
    isSettingImages: setWorkloadImagesMutation.isPending,
    revisions: revisionsList,
    revisionsLoading,
    revisionsError: revisionsError ?? null,
    onRollback: canWrite('rollback')
      ? (
          params: Parameters<typeof rollbackMutation.mutate>[0],
          callbacks?: { onSuccess?: () => void },
        ) => rollbackMutation.mutate(params, { onSuccess: callbacks?.onSuccess })
      : undefined,
    isRollingBack: rollbackMutation.isPending,
    // Absent when promote-full is denied — the dialog reads the callback's
    // presence as the permission signal and hides the option.
    // mutateAsync, not mutate: the revision dialog awaits this before closing.
    onRolloutPromoteFull: rolloutCapabilities?.promoteFull
      ? (params: { namespace: string; name: string }) =>
          rolloutDialogPromote.mutateAsync({ action: 'promote-full', ...params })
      : undefined,
    // mutateAsync, not mutate: the Job name dialog stays open when this rejects.
    onTriggerCronJob: allowCronJobTrigger ? triggerCronJobMutation.mutateAsync : undefined,
    isTriggeringCronJob: triggerCronJobMutation.isPending,
    cronJobTriggerDialog: cronJobJobNameSupport === 'supported',
    onSuspendCronJob: allowCronJobSuspend ? suspendCronJobMutation.mutate : undefined,
    isSuspendingCronJob: suspendCronJobMutation.isPending,
    onResumeCronJob: allowCronJobSuspend ? resumeCronJobMutation.mutate : undefined,
    isResumingCronJob: resumeCronJobMutation.isPending,
    // mutateAsync, not mutate: the submit dialog stays open when this rejects.
    onSubmitWorkflowTemplate: canSubmitTemplates
      ? (submission: WorkflowTemplateSubmission) => submitWorkflowTemplateMutation.mutateAsync(submission)
      : undefined,
    isSubmittingWorkflowTemplate: submitWorkflowTemplateMutation.isPending,
    // Only a Radar known to lack the endpoint gets the upgrade note; a failed
    // capabilities probe is not evidence of an old Radar.
    workflowTemplateSubmitUpgrade: isArgoWorkflowTemplate && workflowTemplateSubmitSupport === 'unsupported' ? workflowTemplateSubmitUpgrade : null,
    gitOpsActionDisabledReasons,
    ...workflowStop,
    onFluxReconcile: (params: Parameters<typeof fluxReconcileMutation.mutate>[0]) =>
      fluxReconcileMutation.mutate(params),
    isFluxReconciling: fluxReconcileMutation.isPending,
    onFluxSyncWithSource: (params: Parameters<typeof fluxSyncWithSourceMutation.mutate>[0]) =>
      fluxSyncWithSourceMutation.mutate(params),
    isFluxSyncing: fluxSyncWithSourceMutation.isPending,
    onFluxSuspend: (params: Parameters<typeof fluxSuspendMutation.mutate>[0]) =>
      fluxSuspendMutation.mutate(params),
    isFluxSuspending: fluxSuspendMutation.isPending,
    onFluxResume: (params: Parameters<typeof fluxResumeMutation.mutate>[0]) =>
      fluxResumeMutation.mutate(params),
    isFluxResuming: fluxResumeMutation.isPending,
    onArgoSync: (params: Parameters<typeof argoSyncMutation.mutateAsync>[0]) =>
      argoSyncMutation.mutateAsync(params),
    isArgoSyncing: argoSyncMutation.isPending,
    argoSyncDialog: {
      pinsComparedRevision: argoInheritanceSupport === 'supported',
      syncWindow: argoSyncInsightsQ.isError ? undefined : argoSyncInsightsQ.data?.summary?.syncWindow,
      syncWindowState: isArgoApplication
        ? deriveArgoSyncWindowState(argoSyncInsightsQ, argoSyncDialogOpen)
        : undefined,
      onOpenChange: setArgoSyncDialogOpen,
    },
    onArgoRefresh: (params: Parameters<typeof argoRefreshMutation.mutate>[0]) =>
      argoRefreshMutation.mutate(params),
    isArgoRefreshing: argoRefreshMutation.isPending,
    onArgoSuspend: (params: Parameters<typeof argoSuspendMutation.mutate>[0]) =>
      argoSuspendMutation.mutate(params),
    isArgoSuspending: argoSuspendMutation.isPending,
    onArgoResume: (params: Parameters<typeof argoResumeMutation.mutate>[0]) =>
      argoResumeMutation.mutate(params),
    isArgoResuming: argoResumeMutation.isPending,
    argoResumeUpgrade,
    argoResumeBlockedReason,
    canNodeWrite,
    onCordonNode: (params: Parameters<typeof cordonMutation.mutate>[0]) =>
      cordonMutation.mutate(params),
    isCordoningNode: cordonMutation.isPending,
    onUncordonNode: (params: Parameters<typeof uncordonMutation.mutate>[0]) =>
      uncordonMutation.mutate(params),
    isUncordoningNode: uncordonMutation.isPending,
    onDrainNode: (params: Parameters<typeof drainMutation.mutate>[0]) =>
      drainMutation.mutate(params),
    isDrainingNode: nodeUID ? drainActivity?.status === 'pending' : drainMutation.isPending,
    onPlanDrain: (params: Parameters<typeof drainPlanMutation.mutate>[0]) =>
      drainPlanMutation.mutate(params),
    onPlanDrainReset: () => drainPlanMutation.reset(),
    drainPlan: drainPlanMutation.data ?? null,
    isPlanningDrain: drainPlanMutation.isPending,
    drainPlanError: drainPlanMutation.error?.message ?? null,
    drainPlanUpgrade: isRadarFeatureUnsupported(drainPlanMutation.error, 'drainPlan')
      ? getRadarUpgradeRequirement(drainPlanMutation.error)
      : null,
  }
}

export function WorkloadView({
  kind: kindProp,
  namespace,
  name,
  expanded = true,
  pushTabHistory = false,
  overviewLead,
  shareLink = 'page',
  ...rest
}: WorkloadViewProps) {
  const [searchParams, setSearchParams] = useSearchParams()
  const location = useLocation()
  const sharePath =
    shareLink === 'drawer'
      ? drawerSharePath({ kind: kindProp, group: rest.group, namespace, name }, location)
      : `${location.pathname}${location.search}`
  const viewNamespacesKey = namespacesFromSearch(searchParams).join(',')
  const viewNamespaces = useMemo(() => (viewNamespacesKey ? viewNamespacesKey.split(',') : []), [viewNamespacesKey])
  const apiKind = kindToPluralWithGroup(kindProp, rest.group ?? '')
  const queryClient = useQueryClient()
  const [imageTargetOwnership, setImageTargetOwnership] =
    useState<ImageTargetOwnershipContext | null>(null)
  const imageOwnershipRequestRef = useRef(0)
  // The image guard's evidence is read only once the user opens the dialog.
  const [imageGuardRequested, setImageGuardRequested] = useState(false)

  // Tab state from URL query param — migrate legacy tab names
  const rawTab = searchParams.get('tab')
  const migratedTab: TabType =
    rawTab === 'info'
      ? 'overview'
      : rawTab === 'events'
        ? 'timeline'
        : rawTab === 'diagnose'
          ? 'reachability' // the network tab was renamed Reachability
          : (rawTab as TabType) || 'overview'


  // A panel counts when someone switches to it. Counting renders instead would
  // recount the same open tab: the drawer mounts hidden WorkloadView layers
  // for expand-on-hover and crossfades.
  const handleTabChange = useCallback(
    (tab: TabType, opts?: { replace?: boolean }) => {
      const panel = Object.hasOwn(PANEL_USAGE_VIEWS, tab) ? PANEL_USAGE_VIEWS[tab] : undefined
      if (panel && tab !== migratedTab) recordUsageEvent({ type: 'view', name: panel })
      const params = new URLSearchParams(searchParams)
      if (tab === 'overview') {
        params.delete('tab')
      } else {
        params.set('tab', tab)
      }
      setSearchParams(params, { replace: opts?.replace ?? !pushTabHistory, state: location.state })
    },
    [migratedTab, pushTabHistory, searchParams, setSearchParams, location.state],
  )

  const selectedRunKey = searchParams.get('run') ?? ''
  const handleSelectedRunChange = useCallback(
    (runKey: string) => {
      const params = new URLSearchParams(searchParams)
      if (runKey) params.set('run', runKey)
      else params.delete('run')
      setSearchParams(params, { replace: true })
    },
    [searchParams, setSearchParams],
  )
  // A pushed entry, so Back returns to the graph.
  const handleSelectTopologyMember = useCallback(
    (memberKey: string) => {
      setSearchParams(memberOverviewParams(searchParams, memberKey), { state: location.state })
    },
    [searchParams, setSearchParams, location.state],
  )

  const drawerScopeKey = `${apiKind}|${namespace}|${name}|${rest.initialTab ?? 'detail'}`
  const [drawerViewState, setDrawerViewState] = useState<{
    scope: string
    view: 'overview' | 'yaml' | 'spec'
  }>(() => ({
    scope: drawerScopeKey,
    view: rest.initialTab === 'yaml' ? 'yaml' : 'overview',
  }))
  // The drawer reuses this view for the next resource and opens it on its first view.
  if (drawerViewState.scope !== drawerScopeKey) {
    setDrawerViewState({ scope: drawerScopeKey, view: rest.initialTab === 'yaml' ? 'yaml' : 'overview' })
  }
  const drawerView: 'overview' | 'yaml' | 'spec' =
    drawerViewState.scope === drawerScopeKey
      ? drawerViewState.view
      : rest.initialTab === 'yaml'
        ? 'yaml'
        : 'overview'
  const overviewVisible = expanded ? migratedTab === 'overview' : drawerView === 'overview'
  const yamlVisible = expanded ? migratedTab === 'yaml' : drawerView === 'yaml'
  const showsHPA = (apiKind === 'horizontalpodautoscalers' || apiKind === 'hpas') && (!rest.group || rest.group === 'autoscaling')

  const sveltosGroup = ['clusterconfigurations', 'clustersummaries', 'clusterprofiles', 'profiles'].includes(apiKind) ? 'config.projectsveltos.io'
    : ['sveltosclusters', 'classifiers', 'managementclusterclassifiers', 'sets', 'clustersets'].includes(apiKind) ? 'lib.projectsveltos.io' : undefined

  // Fetch resource with relationships
  const {
    data: resourceResponse,
    isLoading: resourceLoading,
    isFetching: resourceFetching,
    error: resourceError,
    refetch: refetchResource,
  } = useResourceWithRelationships<any>(apiKind, namespace, name, rest.group, {
    pollPendingOwnership: rest.active !== false,
    // An HPA is compared with its target's newest pod, and a new or resized pod
    // sends no event for the HPA. The controller itself checks every 15s. Not
    // in the YAML view, where new text would close a search.
    // A Certificate being issued ends its attempt on its own, and someone who
    // may read it but not list its kind gets no event for that. The header
    // shows the attempt on every tab.
    refetchInterval: rest.active === false
      ? undefined
      : sveltosGroup && overviewVisible ? (obj) => isApiGroup(obj.apiVersion, sveltosGroup) ? 30_000 : undefined
      : showsHPA && overviewVisible ? 15_000 : apiKind === 'certificates' && !yamlVisible ? issuingCertificateInterval : undefined,
  })
  const resource = resourceResponse?.resource
  const relationships = resourceResponse?.relationships
  useRefreshRevisionsOnNewRollout(
    apiKind.toLowerCase(),
    namespace,
    name,
    resource ? resource.metadata?.annotations?.['deployment.kubernetes.io/revision'] ?? '' : undefined,
  )
  const resourceGroup = useMemo(
    () => (resource?.apiVersion ? apiVersionToGroup(resource.apiVersion) : undefined),
    [resource?.apiVersion],
  )
  // The URL group arrives as '' when ?apiGroup is absent, which fails
  // isDiagnoseKind's group check for Gateway-API kinds (HTTPRoute/GRPCRoute/
  // Gateway) - an HTTPRoute page would then trace its serving Service instead
  // of itself. Fall back to the group derived from the fetched resource, then
  // to undefined (which the gate treats as "group unknown → allow").
  const effectiveGroup = rest.group || resourceGroup || undefined
  // The fetched resource's own group, once it has loaded: the route's group is
  // '' whenever a link left ?apiGroup out.
  const identityGroup = resource?.apiVersion ? resourceGroup : effectiveGroup
  const isNode = apiKind === 'nodes' && !effectiveGroup
  const { support: substrateWorkspace } = useRadarFeature('substrateWorkspace')
  const substratePodPool = apiKind === 'pods' && substrateWorkspace !== 'unsupported' ? resource?.metadata?.labels?.[SUBSTRATE_WORKER_POOL_LABEL] : undefined
  const isSubstrateWorkerPool = apiKind === 'workerpools' && effectiveGroup === SUBSTRATE_GROUP
  const isSveltosProfile = (apiKind === 'profiles' || apiKind === 'clusterprofiles') && effectiveGroup === sveltosGroup
  const isKedaScaler = effectiveGroup === 'keda.sh' && (apiKind === 'scaledobjects' || apiKind === 'scaledjobs')
  // Substrate's node charts are asked of Prometheus only on a cluster that serves it.
  const { data: apiResources } = useAPIResources()
  const servesSubstrate = isNode && apiResources?.some(r => r.group === SUBSTRATE_GROUP && r.name === 'workerpools') === true
  const { support: gpuTelemetrySupport } = useRadarFeature('gpuTelemetry')
  const batchKind = pluralToKind(apiKind)
  const batchExecution = supportsBatchExecution(batchKind, apiKind, effectiveGroup, resource?.apiVersion)
  const kedaPause = getKedaPause(resource)
  const showKedaPause = kedaPause.full || kedaPause.resumeRequested
  const batchRunsQuery = useWorkloadRuns(apiKind, namespace, name, expanded && batchExecution, {
    refetchActive: true,
    clusterScoped: batchKind === 'ClusterWorkflowTemplate',
    namespaces: viewNamespaces,
    ownerUID: batchKind === 'CronJob' ? resource?.metadata?.uid : undefined,
  })
  const relatedTimelineEvents = useMemo(
    () => batchKind === 'JobSet' ? [] : workloadRunTimelineEvents(batchRunsQuery.data?.runs ?? []),
    [batchKind, batchRunsQuery.data?.runs],
  )
  // Reachability for a workload IS the reachability of the Services in front of
  // it - a Deployment has no address of its own. Empty for a workload nothing
  // selects, which correctly leaves the tab hidden: there is no path to trace.
  // Entry kinds trace themselves and ignore this.
  const servingServices = useMemo(
    () => (isDiagnoseKind(apiKind, effectiveGroup) ? [] : (relationships?.services ?? [])),
    [apiKind, effectiveGroup, relationships],
  )
  const onRefresh = rest.onRefresh
  const refetchResourceAndRuns = useCallback(async () => {
    await Promise.all([
      refetchResource(),
      onRefresh?.(),
      ...(apiKind === 'pods' && !effectiveGroup && resource?.metadata?.uid ? [
        queryClient.invalidateQueries({queryKey: ['capabilities', namespace], exact: true}),
        queryClient.invalidateQueries({queryKey: podDebugAccessKey(namespace, name, resource.metadata.uid)}),
        queryClient.invalidateQueries({queryKey: podEvictAccessKey(namespace, name, resource.metadata.uid)}),
      ] : []),
      ...(isCoreBatchJob(apiKind, effectiveGroup) && resource?.metadata?.uid ? (['suspend', 'resume'] as const).map(verb =>
        queryClient.invalidateQueries({ queryKey: resourceActionAccessKey(`batch/Job/${verb}`, namespace, name, resource.metadata.uid) })) : []),
      ...(effectiveGroup === sveltosGroup ? ({ clustersummaries: ['clusterconfigurations', 'sveltosclusters'], sveltosclusters: ['clusterconfigurations'] }[apiKind] ?? [])
        .map(kind => queryClient.refetchQueries({ queryKey: ['resource', kind], type: 'active' })) : []),
      ...(isSveltosProfile && resource?.metadata?.uid ? (['pause', 'resume'] as const).map(verb =>
        queryClient.invalidateQueries({ queryKey: resourceActionAccessKey(`${effectiveGroup}/${resource.kind}/${verb}`, namespace, name, resource.metadata.uid) })) : []),
      ...(isKedaScaler && resource?.metadata?.uid ? (['pause', 'resume'] as const).map(verb =>
        queryClient.invalidateQueries({ queryKey: kedaPauseAccessKey(verb, resource.kind, namespace, name, resource.metadata.uid) })) : []),
      ...(apiKind === 'rayjobs' && effectiveGroup === 'ray.io' ? [
        queryClient.refetchQueries({ queryKey: ['resource', 'jobs', namespace, name, 'batch'], type: 'active' }),
        ...(resource?.spec?.clusterSelector?.['ray.io/cluster'] ? [queryClient.refetchQueries({ queryKey: ['resource', 'rayclusters', namespace, resource.spec.clusterSelector['ray.io/cluster'], 'ray.io'], type: 'active' })] : []),
      ] : []),
      queryClient.refetchQueries({ queryKey: ['kueue-admission', effectiveGroup, apiKind, namespace, name], type: 'active' }),
      queryClient.refetchQueries({
        queryKey: ['workload-runs', apiKind, namespace, name],
      }),
      queryClient.refetchQueries({
        queryKey: ['workload-pods', apiKind, namespace, name],
        ...(apiKind === 'rayclusters' ? { type: 'active' as const } : {}),
      }),
      queryClient.refetchQueries({
        queryKey: ['workload-source', getApiBase(), apiKind.toLowerCase(), namespace, name],
        type: 'active',
      }),
    ])
  }, [apiKind, effectiveGroup, isKedaScaler, isSveltosProfile, name, namespace, queryClient, refetchResource, resource?.kind, resource?.metadata?.uid, resource?.spec?.clusterSelector, sveltosGroup, onRefresh])
  const podWorkloadOwner = useMemo(
    () => podWorkloadOwnerFromRelationships(apiKind, namespace, relationships, resource),
    [apiKind, namespace, relationships, resource],
  )
  const podOwnerAppsQuery = useApplications(
    podWorkloadOwner?.namespace ? [podWorkloadOwner.namespace] : [],
    { enabled: Boolean(podWorkloadOwner?.namespace) },
  )
  const ownershipContext = useMemo(
    () => buildPodOwnershipContext(podWorkloadOwner, podOwnerAppsQuery.data?.applications),
    [podWorkloadOwner, podOwnerAppsQuery.data?.applications],
  )
  const certificateInfo = resourceResponse?.certificateInfo
  const certificateSigningRequest = resourceResponse?.certificateSigningRequest
  const sveltos = resourceResponse?.sveltos
  const secretValuesWithheld = resourceResponse?.secretValuesWithheld
  const hpaDiagnosis = resourceResponse?.hpaDiagnosis
  const activeImageTargetOwnership = useMemo(
    () =>
      imageTargetOwnership &&
      imageTargetOwnership.root.resource.toLowerCase() === apiKind.toLowerCase() &&
      imageTargetOwnership.root.namespace === namespace &&
      imageTargetOwnership.root.name === name
        ? imageTargetOwnership
        : null,
    [apiKind, imageTargetOwnership, name, namespace],
  )
  const workloadOwnership = useResolvedGitOpsOwner({
    kind: apiKind,
    group: rest.group,
    namespace,
    name,
    relationships,
    resource,
  })
  const {
    owner: gitopsOwner,
    ownerObject: gitopsOwnerObject,
    ownerVerified: gitOpsOwnerVerified,
    ownerPending: gitOpsOwnerPending,
    ownerSource: gitOpsOwnerSource,
    ownerStatus: gitOpsOwnerStatus,
    helmOwner,
    helmSource: helmOwnerSource,
  } = workloadOwnership
  const imageTargetOwnershipResolution = useResolvedGitOpsOwner({
    kind: activeImageTargetOwnership?.target.resource ?? '',
    group: activeImageTargetOwnership?.target.group,
    namespace: activeImageTargetOwnership?.target.namespace ?? '',
    name: activeImageTargetOwnership?.target.name ?? '',
    relationships: activeImageTargetOwnership?.response.relationships,
    resource: activeImageTargetOwnership?.response.resource,
    enabled: Boolean(activeImageTargetOwnership),
  })

  // Fetch topology for hierarchy building (only when expanded). Polled like
  // useTrace's "drawer feeling live" pattern — without this, a resource
  // whose status/labels/edges change without its node/edge identity changing
  // (a canary weight step, a Pod's traffic role flipping to stable, an
  // AnalysisRun finishing) never refreshes until something else forces a
  // remount; a genuinely stuck-looking Topology tab, not just a stale one.
  const { data: topology } = useTopology([namespace], 'resources', {
    enabled: expanded,
    refetchInterval: expanded ? 5000 : false,
  })

  // Always fetched so Recent Events populates on drawer open; allEvents below is
  // gated on expanded because it's namespace-wide and expensive.
  const {
    k8sEvents: resourceFocusedK8sEvents,
    updates: resourceFocusedUpdates,
    isLoading: resourceFocusedEventsLoading,
    k8sError: resourceFocusedK8sError,
    updatesError: resourceFocusedUpdatesError,
  } = useResourceEvents(apiKind, namespace, name, effectiveGroup)

  // This workload's history (only when expanded): the workload, what it owns,
  // K8s Events about those, and the resources attached to it. Older pages load
  // on demand and stay until the viewed workload changes.
  // The group settles from the route, or from the fetched resource when the
  // route has none; asking before then would key the history (and resolve a
  // colliding kind) under the wrong group and refetch once it settles.
  const historyGroupSettled = Boolean(rest.group) || resource !== undefined || resourceError != null
  const historyQuery = useWorkloadHistory(apiKind, namespace, name, effectiveGroup, expanded && historyGroupSettled)
  // A Radar without the scoped history endpoint gets the namespace's newest
  // changes instead, which the timeline filters to this workload.
  const historyFallback = isRadarFeatureUnsupported(historyQuery.error, 'workloadHistory')
  const namespaceChanges = useChanges({
    namespaces: [namespace],
    timeRange: 'all',
    includeK8sEvents: true,
    includeManaged: true,
    limit: 10000,
    enabled: expanded && historyFallback,
  })
  const {
    events: scopedEvents,
    truncated: historyTruncated,
    loadOlder: loadOlderHistory,
    loadingOlder: loadingOlderHistory,
    olderError: olderHistoryError,
  } = useHistoryPaging(
    `${effectiveGroup ?? ''}/${apiKind}/${namespace}/${name}`,
    historyFallback ? undefined : historyQuery.data,
    (beforeSeq) => fetchWorkloadHistoryPage(apiKind, namespace, name, effectiveGroup, beforeSeq),
  )
  const allEvents = historyFallback ? namespaceChanges.data : scopedEvents
  const eventsLoading = historyFallback
    ? namespaceChanges.isLoading
    : historyQuery.isLoading || (expanded && !historyGroupSettled)

  // RBAC
  const canUpdateSecrets = useCanUpdateSecrets()
  const { guard: guardSecretReveal } = useRadarFeature('secretReveal')
  const revealSecret: RevealSecret = ({ namespace, name, uid, resourceVersion }, scope, signal) =>
    guardSecretReveal(() => fetchJSON<Record<string, string>>(
      `/secrets/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/reveal`,
      {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ uid, resourceVersion, ...scope }),
        cache: 'no-store',
        signal,
      },
    ))
  const { features, karpenter, resources: resourcePermissions } = useCapabilitiesContext()
  const canListNodes = resourcePermissions?.nodes !== false
  const { support: kagentWorkspace } = useRadarFeature('kagentWorkspace')
  const { showPortForward: showServingPortForward, showCurl: showServingCurl, workloadWrites, workloadWritesPending } = useNamespacedCapabilities(namespace)
  // The Overview's scale control checks the same permission.
  const canScaleWorkload = !workloadWritesPending && canPatchWorkloadKind({ name: apiKind, group: effectiveGroup }, workloadWrites)
  const [servingCurl, setServingCurl] = useState<{
    namespace: string
    serviceName: string
    port: number
    closing: boolean
  } | null>(null)
  const closeServingCurl = useCallback(() => {
    setServingCurl((p) => (p ? { ...p, closing: true } : null))
    window.setTimeout(() => setServingCurl((p) => (p?.closing ? null : p)), 220)
  }, [])
  const renderServicePortAction = useCallback(
    (props: ServicePortRenderProps) => {
      const active =
        servingCurl?.namespace === props.namespace &&
        servingCurl?.serviceName === props.serviceName &&
        servingCurl?.port === props.port &&
        !servingCurl.closing
      return (
        <>
          {showServingCurl &&
            isHttpishPort(props.port, props.name, props.appProtocol, props.protocol) && (
              <CurlButton
                active={active}
                onClick={() => {
                  if (active) closeServingCurl()
                  else
                    setServingCurl({
                      namespace: props.namespace,
                      serviceName: props.serviceName,
                      port: props.port,
                      closing: false,
                    })
                }}
              />
            )}
          {showServingPortForward && (
            <PortForwardInlineButton
              namespace={props.namespace}
              serviceName={props.serviceName}
              port={props.port}
              protocol={props.protocol}
            />
          )}
        </>
      )
    },
    [closeServingCurl, servingCurl, showServingCurl, showServingPortForward],
  )
  const renderServicePortPanel = useCallback(
    (props: ServicePortRenderProps) => {
      const active =
        servingCurl?.namespace === props.namespace &&
        servingCurl?.serviceName === props.serviceName &&
        servingCurl?.port === props.port
      return active ? (
        <CurlPanel
          namespace={props.namespace}
          serviceName={props.serviceName}
          port={props.port}
          initialScheme={defaultScheme(props.port, props.name, props.appProtocol)}
          initialPath={defaultPathForPort(props.port, props.name, props.appProtocol)}
          open={!servingCurl.closing}
          onClose={closeServingCurl}
        />
      ) : null
    },
    [closeServingCurl, servingCurl],
  )
  const updateResource = useUpdateResource()
  const previewResources = usePreviewResources()
  const baseActionsBarProps = useActionsBarProps(
    apiKind,
    namespace,
    name,
    effectiveGroup,
    !resourceLoading && Boolean(resource),
    apiKind === 'nodes' && !effectiveGroup ? resource?.metadata?.uid ?? '' : '',
    apiKind === 'pods' && !effectiveGroup && resource?.apiVersion === 'v1' && resource?.kind === 'Pod' && resource?.metadata?.namespace === namespace && resource?.metadata?.name === name ? resource : undefined,
    rest.active !== false && !resourceLoading && !isNotFoundError(resourceError),
    apiKind === 'workloads' && effectiveGroup === 'kueue.x-k8s.io' && resource?.metadata?.namespace === namespace && resource?.metadata?.name === name ? resource : undefined,
    isKedaScaler && resource?.metadata?.namespace === namespace && resource?.metadata?.name === name ? resource : undefined,
    expanded && isCoreBatchJob(apiKind, effectiveGroup) && resource?.metadata?.namespace === namespace && resource?.metadata?.name === name ? resource : undefined,
    isSveltosProfile && (resource?.metadata?.namespace ?? '') === namespace && resource?.metadata?.name === name ? resource : undefined,
  )
  const desktopDownload = useDesktopDownload()

  // Live Operational Issues for this resource. Fetched here (not inside the lead
  // render-prop) so the count also gates `hasOperationalIssues` — which tells the
  // renderers to suppress their own status-derived problems and avoid duplicates.
  // Keyed on the stable API kind+group (same inputs as the resource fetch above),
  // NOT the manifest-derived ones: deriving kind/group from the loaded resource
  // would flip the query key when the manifest arrives, drop liveIssues, and flash
  // the renderer banners. The backend canonicalizes a plural kind via discovery,
  // so using the normalized API kind resolves direct links and app navigation alike.
  const isCronJob = apiKind === 'cronjobs' && (!effectiveGroup || effectiveGroup === 'batch')
  const isCoreNode = apiKind === 'nodes' && !effectiveGroup
  const hasChaosMeshCRDs = Boolean(apiResources?.some(r => r.group === 'chaos-mesh.org'))
  const chaosTarget = (() => {
    if (!namespace || !hasChaosMeshCRDs) return null
    if (!effectiveGroup && apiKind === 'pods') return { kind: 'Pod', group: '', namespace, name }
    if (!effectiveGroup && apiKind === 'services') return { kind: 'Service', group: '', namespace, name }
    if ((!effectiveGroup || effectiveGroup === 'apps') && apiKind === 'deployments') return { kind: 'Deployment', group: 'apps', namespace, name }
    if ((!effectiveGroup || effectiveGroup === 'apps') && apiKind === 'statefulsets') return { kind: 'StatefulSet', group: 'apps', namespace, name }
    if ((!effectiveGroup || effectiveGroup === 'apps') && apiKind === 'daemonsets') return { kind: 'DaemonSet', group: 'apps', namespace, name }
    if ((!effectiveGroup || effectiveGroup === 'apps') && apiKind === 'replicasets') return { kind: 'ReplicaSet', group: 'apps', namespace, name }
    if ((!effectiveGroup || effectiveGroup === 'batch') && apiKind === 'jobs') return { kind: 'Job', group: 'batch', namespace, name }
    return null
  })()
  const { support: coverageSupport } = useRadarFeature('resourceIssueCoverage')
  const useReportCoverage = (isCronJob || isCoreNode) && coverageSupport === 'supported'
  const issueObservation = resource ? JSON.stringify([resource.metadata?.uid, resource.metadata?.resourceVersion]) : undefined
  const ordinaryIssues = useResourceIssues(apiKind, rest.group, namespace, name,
    rest.active !== false && !useReportCoverage && !isNotFoundError(resourceError), issueObservation)
  const subjectIssues = useSubjectIssues(
    useReportCoverage
      ? isCoreNode
        ? { kind: 'Node', group: '', namespace: '', name, uid: resource?.metadata?.uid }
        : { kind: 'CronJob', group: 'batch', namespace, name, uid: resource?.metadata?.uid }
      : null,
    useReportCoverage && rest.active !== false && Boolean(resource),
  )
  const resourceChaos = useResourceActiveChaos(
    chaosTarget,
    !useReportCoverage && Boolean(chaosTarget) && rest.active !== false && !isNotFoundError(resourceError),
  )
  const liveIssues = useReportCoverage ? subjectIssues.data?.issues : ordinaryIssues.data
  const activeChaos = useReportCoverage
    ? (subjectIssues.error ? undefined : subjectIssues.data?.active_chaos)
    : (resourceChaos.error ? undefined : resourceChaos.data?.active_chaos)
  const issueExpansion = useIssueExpansion(() => {
    if (useReportCoverage) void subjectIssues.refetch()
    else void ordinaryIssues.refetch()
  }, { disableCrashEvidence: !effectiveGroup && apiKind === 'pods' })
  const issueRowNotes = useIssueRowNotes()
  const issuesPending = useReportCoverage ? subjectIssues.isPending : ordinaryIssues.isPending
  const schedulingEvidence = isCronJob && subjectIssues.data?.scheduling_report?.uid === resource?.metadata?.uid ? subjectIssues.data?.scheduling_report : undefined
  const certificateEvidence = isCoreNode && subjectIssues.data?.node_certificate_report?.uid === resource?.metadata?.uid ? subjectIssues.data?.node_certificate_report : undefined
  const hasCertificateIssue = Boolean(liveIssues?.some(issue => issue.kind === 'Node' && issue.reason === 'NodeCertificateExpiry'))
  const [reportTimelineFocus, setReportTimelineFocus] = useState<{ uid: string; id: string }>()
  const viewSchedulingReport = useCallback(() => {
    setReportTimelineFocus(schedulingEvidence?.event_id ? { uid: schedulingEvidence.uid, id: schedulingEvidence.event_id } : undefined)
    handleTabChange('timeline')
  }, [schedulingEvidence, handleTabChange])
  const viewCertificateReport = useCallback(() => {
    setReportTimelineFocus(certificateEvidence?.event_id ? { uid: certificateEvidence.uid, id: certificateEvidence.event_id } : undefined)
    handleTabChange('timeline')
  }, [certificateEvidence, handleTabChange])
  const costDisabled = useIsFeatureDisabled('cost')
  const checksDisabled = useIsFeatureDisabled('checks')
  const capacityDisabled = useIsFeatureDisabled('capacity')
  const { data: auditFindings } = useResourceAudit(apiKind, namespace, name, effectiveGroup, !checksDisabled)
  const hasOperationalIssues = Boolean(liveIssues?.length)
  const openIssueResource = issueResourceOpener(rest.onNavigateToResource)
  const {
    onCompareTo,
    onCompareAcrossClusters,
    picker: comparePicker,
  } = useCompareLauncher({
    kind: apiKind,
    namespace,
    name,
    // Prefer the URL-supplied group so Compare works even before the resource
    // fetch completes; fall back to the derived group for callers that don't
    // pass one.
    group: effectiveGroup,
  })
  const handleUpdateResource = useCallback(
    async (params: Parameters<typeof updateResource.mutateAsync>[0]) => {
      await updateResource.mutateAsync(params)
    },
    [updateResource],
  )
  const handlePreviewResource = useCallback(
    async (params: Parameters<typeof previewResources.mutateAsync>[0]) =>
      previewResources.mutateAsync(params),
    [previewResources],
  )

  const navigateRouter = useNavigate()
  const handleOpenGitOpsResource = useCallback(
    (ref: GitOpsOwnerRef) => {
      const params = new URLSearchParams()
      const namespaces = searchParams.get('namespaces')
      if (namespaces) params.set('namespaces', namespaces)
      navigateRouter({
        pathname: gitOpsRouteForOwner(ref),
        search: params.toString(),
      })
    },
    [navigateRouter, searchParams],
  )
  const handleNavigateGitOpsPath = useCallback(
    (path: string) => navigateRouter(withCrossViewParams(path, searchParams.toString())),
    [navigateRouter, searchParams],
  )
  // Offered for the kinds the traffic map draws as one node, and only once a
  // traffic source is known to be available on this cluster. A Job something
  // controls (a CronJob, a JobSet) is not one: the map groups its pods under
  // that owner, so it is offered only once the Job is known to have none.
  const isJob = apiKind.toLowerCase() === 'jobs'
  const controlledJob = isJob && (!resource ||
    (resource.metadata?.ownerReferences ?? []).some((ref: { controller?: boolean }) => ref.controller))
  const trafficKind = !!namespace && TRAFFIC_WORKLOAD_PLURALS.has(apiKind.toLowerCase()) && !controlledJob
  const trafficAvailable = useTrafficAvailable(trafficKind)
  const openLiveTraffic = useCallback(() => {
    const params = new URLSearchParams()
    const namespaces = searchParams.get('namespaces')
    if (namespaces) params.set('namespaces', namespaces)
    params.set('focus', `${namespace}/${name}`)
    navigateRouter({ pathname: '/traffic', search: params.toString() })
  }, [navigateRouter, searchParams, namespace, name])
  const offerLiveTraffic = trafficKind && trafficAvailable
  // Drawer TraceSummary CTA → open the full resource view ON the Reachability tab.
  // The generic onExpand navigates to the workload path but drops the query, so we
  // navigate directly to that path WITH ?tab=reachability - the deeplink the
  // expanded view reads to land on the right tab.
  const openReachability = useCallback(() => {
    const base = buildWorkloadPath({ kind: kindProp, namespace, name, group: rest.group })
    // autorun=1 tells the expanded view to immediately run the (proxy) reachability
    // test - the operator clicked "Open Reachability" to SEE results, not to land on
    // a static page and click Run again.
    navigateRouter(`${base}${base.includes('?') ? '&' : '?'}tab=reachability&autorun=1`)
  }, [navigateRouter, kindProp, namespace, name, rest.group])
  const handleOpenHelmRelease = useCallback(
    (ref: HelmOwnerRef) => {
      const params = new URLSearchParams()
      const namespaces = searchParams.get('namespaces')
      if (namespaces) params.set('namespaces', namespaces)
      params.set('release', `${ref.namespace}/${ref.name}`)
      navigateRouter({ pathname: '/helm', search: params.toString() })
    },
    [navigateRouter, searchParams],
  )
  const loadImagesWithTargetOwnership = useCallback(
    async (params: { kind: string; namespace: string; name: string }) => {
      const request = ++imageOwnershipRequestRef.current
      setImageGuardRequested(true)
      // Each open and refresh re-reads the evidence: the owner's sync policy
      // or ignore rules may have changed since the dialog last opened.
      void queryClient.invalidateQueries({ queryKey: ['gitops-write-evidence'] })
      const inventory = await baseActionsBarProps.onLoadImages!(params)
      const targetDiffers =
        inventory.target.resource.toLowerCase() !== params.kind.toLowerCase() ||
        inventory.target.namespace !== params.namespace ||
        inventory.target.name !== params.name
      if (!targetDiffers) {
        if (request === imageOwnershipRequestRef.current) {
          setImageTargetOwnership(null)
        }
        return inventory
      }

      const fetchRelationships = (
        resource: string,
        targetNamespace: string,
        targetName: string,
        group?: string,
      ) =>
        queryClient.fetchQuery({
          queryKey: ['resource', resource, targetNamespace, targetName, group],
          queryFn: () =>
            fetchResourceWithRelationships<Record<string, unknown>>(
              resource,
              targetNamespace,
              targetName,
              group,
            ),
          staleTime: 0,
        })
      const response = await fetchRelationships(
        inventory.target.resource,
        inventory.target.namespace,
        inventory.target.name,
        inventory.target.group,
      )
      const inheritedRef = findInheritedGitOpsLookupRef(
        response.relationships,
        gitOpsOwnerFromRelationships(response.relationships),
        {
          kind: inventory.target.kind,
          namespace: inventory.target.namespace,
          name: inventory.target.name,
          group: inventory.target.group,
        },
      )
      // Warm the cache the target's ownership resolution reads, so the
      // dialog doesn't open on a still-pending inherited lookup. A failed
      // read surfaces there as unknown ownership, not as a failed load.
      if (inheritedRef) {
        await fetchRelationships(
          kindToPluralWithGroup(inheritedRef.kind, inheritedRef.group ?? ''),
          inheritedRef.namespace,
          inheritedRef.name,
          inheritedRef.group,
        ).catch(() => undefined)
      }
      if (request === imageOwnershipRequestRef.current) {
        setImageTargetOwnership({
          root: {
            resource: params.kind,
            namespace: params.namespace,
            name: params.name,
          },
          target: inventory.target,
          response,
        })
      }
      return inventory
    },
    [baseActionsBarProps.onLoadImages, queryClient, setImageTargetOwnership],
  )
  const imageOwnershipSource = activeImageTargetOwnership ? imageTargetOwnershipResolution : workloadOwnership
  const imageGuardTarget = activeImageTargetOwnership
    ? {
        kind: activeImageTargetOwnership.target.kind,
        group: activeImageTargetOwnership.target.group,
        namespace: activeImageTargetOwnership.target.namespace,
        name: activeImageTargetOwnership.target.name,
      }
    : { kind: resource?.kind ?? pluralToKind(apiKind), group: effectiveGroup ?? '', namespace, name }
  // Once the dialog lists the containers, ask about each by name (so the
  // evidence can't predate the list) and judge the ones being changed.
  const [imageSelection, setImageSelection] = useState<SetImageSelection | null>(null)
  const imageWrites = useMemo(
    () =>
      imageSelection
        ? setImageWrites(imageSelection.changed.length ? imageSelection.changed : imageSelection.containers)
        : SET_IMAGE_WRITES,
    [imageSelection],
  )
  const imageEvidencePaths = useMemo(
    () => (imageSelection ? gitOpsWriteEvidencePaths(setImageWrites(imageSelection.containers)) : undefined),
    [imageSelection],
  )
  const { guard: imageGuard, ownership: imageGuardOwnership } = useGitOpsWriteGuard({
    target: imageGuardTarget,
    writes: imageWrites,
    evidencePaths: imageEvidencePaths,
    ownership: imageOwnershipSource,
    relationshipsUnavailable: activeImageTargetOwnership
      ? !activeImageTargetOwnership.response.relationships
      : Boolean(resource) && !relationships,
    enabled: imageGuardRequested,
  })
  const {
    owner: imageOwner,
    helmOwner: imageHelmOwner,
    ownerVerified: imageOwnerVerified,
  } = imageGuardOwnership
  const imageOwnership = useMemo<SetImageOwnership | undefined>(() => {
    if (!imageGuard) return undefined
    const owner = imageOwner
    const helmOwner = imageHelmOwner
    return {
      guard: imageGuard,
      onSelectionChange: setImageSelection,
      selectionKey: setImageSelectionKey(imageSelection),
      onOpenManager: handleOpenGitOpsResource,
      onOpenOwner: owner
        ? imageOwnerVerified
          ? () => handleOpenGitOpsResource(owner)
          : undefined
        : helmOwner
          ? () => handleOpenHelmRelease(helmOwner)
          : undefined,
    }
  }, [
    handleOpenGitOpsResource,
    handleOpenHelmRelease,
    imageGuard,
    imageOwner,
    imageHelmOwner,
    imageOwnerVerified,
    imageSelection,
  ])
  // A submitted run opens as a Workflow, as Argo's UI does: its full page from
  // the full page (the same run view, with the Workflow's own actions), and the
  // resource drawer from the drawer.
  const viewIdentity = `${apiKind}/${namespace}/${name}`
  const currentViewIdentity = useRef(viewIdentity)
  currentViewIdentity.current = viewIdentity
  useEffect(() => () => { currentViewIdentity.current = '' }, [])
  const navigateToResource = rest.onNavigateToResource
  const submitWorkflowTemplate = baseActionsBarProps.onSubmitWorkflowTemplate
  const submitAndOpenRun = useMemo(
    () => submitWorkflowTemplate
      ? async (submission: WorkflowTemplateSubmission) => {
          const submittedFrom = currentViewIdentity.current
          const run = await submitWorkflowTemplate(submission)
          // The user moved on while the request ran: don't pull them back.
          if (currentViewIdentity.current === submittedFrom) {
            const target = { kind: 'workflows', namespace: run.namespace, name: run.name, group: 'argoproj.io' }
            if (expanded) navigateRouter(buildWorkloadPath(target))
            else navigateToResource?.(target)
          }
          return run
        }
      : undefined,
    [expanded, navigateRouter, navigateToResource, submitWorkflowTemplate],
  )
  const actionsBarProps = useMemo(
    () => ({
      ...baseActionsBarProps,
      onLoadImages: baseActionsBarProps.onLoadImages
        ? loadImagesWithTargetOwnership
        : undefined,
      onSubmitWorkflowTemplate: submitAndOpenRun,
      onCompareTo,
      onCompareAcrossClusters,
      imageOwnership,
    }),
    [
      baseActionsBarProps,
      loadImagesWithTargetOwnership,
      submitAndOpenRun,
      imageOwnership,
      onCompareTo,
      onCompareAcrossClusters,
    ],
  )
  const handleOpenApplication = useCallback(
    (appKey: string) => {
      const params = new URLSearchParams()
      const namespaces = new Set(
        (searchParams.get('namespaces') ?? '')
          .split(',')
          .map((ns) => ns.trim())
          .filter(Boolean),
      )
      if (ownershipContext?.application?.key === appKey && ownershipContext.workload.namespace) {
        namespaces.add(ownershipContext.workload.namespace)
      }
      if (namespaces.size > 0) params.set('namespaces', Array.from(namespaces).join(','))
      params.set('app', appKey)
      navigateRouter({ pathname: '/applications', search: params.toString() })
    },
    [navigateRouter, ownershipContext, searchParams],
  )

  // Duplicate dialog
  const [duplicateDialogOpen, setDuplicateDialogOpen] = useState(false)
  const [duplicateYaml, setDuplicateYaml] = useState('')

  const handleDuplicate = useCallback(
    (params: { kind: string; namespace: string; name: string; yaml: string }) => {
      setDuplicateYaml(cleanYamlForDuplicate(params.yaml))
      setDuplicateDialogOpen(true)
    },
    [],
  )

  const handleDrawerViewChange = useCallback(
    (view: 'overview' | 'yaml' | 'spec') => {
      setDrawerViewState({ scope: drawerScopeKey, view })
    },
    [drawerScopeKey],
  )

  const supportsWorkloadPods = ['deployments', 'statefulsets', 'daemonsets', 'rollouts'].includes(apiKind)
  const workloadPodsQuery = useWorkloadPods(supportsWorkloadPods ? apiKind : '', namespace, name)
  const workloadSourceSupported = Boolean(namespace) && supportsWorkloadSource(apiKind, effectiveGroup)
  const workloadSourceEnabled =
    workloadSourceSupported &&
    Boolean(resource) &&
    rest.active !== false &&
    !isNotFoundError(resourceError) &&
    overviewVisible
  const workloadSourceUid =
    typeof resource?.metadata?.uid === 'string' && resource.metadata.uid ? resource.metadata.uid : undefined
  const workloadSourceQuery = useWorkloadSource(
    apiKind,
    namespace,
    name,
    workloadSourceEnabled,
    workloadSourceUid,
  )
  const workloadSource =
    workloadSourceSupported &&
    !isNotFoundError(resourceError) &&
    (workloadSourceEnabled || workloadSourceQuery.data || workloadSourceQuery.cachedData)
      ? toWorkloadSourceState(workloadSourceQuery)
      : undefined
  const workloadAwaitsCapacity =
    !capacityDisabled &&
    karpenter?.state === 'available' &&
    (workloadPodsQuery.data?.pods ?? []).some(workloadPodAwaitsScheduling)
  const servingRefs = useMemo(() => collectServingRefs(relationships), [relationships])
  const servingQueries = useQueries({
    queries: servingRefs.map((ref) => {
      const pluralKind = kindToPluralWithGroup(ref.kind, ref.group ?? '')
      const ns = ref.namespace || '_'
      const params = new URLSearchParams()
      if (ref.group) params.set('group', ref.group)
      const queryString = params.toString()
      return {
        queryKey: ['resource', pluralKind, ref.namespace, ref.name, ref.group],
        queryFn: () =>
          fetchJSON<any>(
            `/resources/${pluralKind}/${ns}/${ref.name}${queryString ? `?${queryString}` : ''}`,
          ),
        enabled: expanded && Boolean(ref.kind && ref.name),
        staleTime: 30000,
      }
    }),
  })
  const servingResources = useMemo<ServingResourceDetail[]>(
    () =>
      servingRefs.map((ref, index) => {
        const query = servingQueries[index]
        const data = query?.data?.resource ?? query?.data
        return {
          ref,
          resource: data,
          loading: query?.isLoading ?? false,
          error: (query?.error as Error | null) ?? null,
        }
      }),
    [servingRefs, servingQueries],
  )

  const connectionContext = useOptionalConnection()?.connection.context
  const yamlDraftScope = connectionContext
    ? JSON.stringify([getApiBase(), connectionContext])
    : undefined
  const { links: openObserveLinks, isLoading: openObserveLinksLoading } = useOpenObserveLinks({ kind: apiKind, namespace, name, enabled: hasOpenObserveLinks(apiKind, resource?.apiVersion) })
  const detailSlots = resourceDetailSlots({ kind: apiKind, group: identityGroup, namespace, name }, rest.extraTabs, { substrateWorkspace, kagentWorkspace })
  return (
    <SecretRevealProvider value={revealSecret}>
      <BaseWorkloadView
        kind={apiKind}
        namespace={namespace}
        name={name}
        expanded={expanded}
        {...rest}
        renderStatusBadge={!ordinaryIssues.error && liveIssues?.some(issue => isCurrentExternalSecretRefreshIssue(resource, issue))
          ? () => <Badge severity="warning" className="whitespace-nowrap">Refresh overdue</Badge>
          : rest.renderStatusBadge}
        renderShareAction={() => (
          <ShareLinkButton path={sharePath} subject={{ kind: resource?.kind ?? pluralToKind(apiKind), group: effectiveGroup, namespace, name }} />
        )}
        group={effectiveGroup}
        // Data
        resource={resource}
        relationships={relationships}
        ownershipContext={ownershipContext}
        onOpenApplication={handleOpenApplication}
        certificateInfo={certificateInfo}
        certificateSigningRequest={certificateSigningRequest}
        sveltos={sveltos}
        secretValuesWithheld={secretValuesWithheld}
        hpaDiagnosis={hpaDiagnosis}
        workloadPods={supportsWorkloadPods ? workloadPodsQuery.data?.pods : undefined}
        onEvaluateCapacity={
          workloadAwaitsCapacity
            ? () =>
                navigateRouter(
                  `/capacity/demand?owner=${encodeURIComponent(`${namespace}/${pluralToKind(apiKind)}/${name}`)}`,
                )
            : undefined
        }
        workloadPodsLoading={supportsWorkloadPods ? workloadPodsQuery.isLoading : false}
        workloadPodsError={supportsWorkloadPods ? (workloadPodsQuery.error as Error | null) : null}
        workloadSource={workloadSource}
        servingResources={servingResources}
        renderServicePortAction={renderServicePortAction}
        renderServicePortPanel={renderServicePortPanel}
        isLoading={resourceLoading}
        isFetching={resourceFetching}
        resourceError={resourceError}
        refetch={refetchResourceAndRuns}
        // Timeline
        allEvents={allEvents}
        timelineFocusEvent={reportTimelineFocus?.uid === resource?.metadata?.uid ? reportTimelineFocus : undefined}
        historyTruncated={!historyFallback && historyTruncated}
        onLoadOlderHistory={historyFallback ? undefined : loadOlderHistory}
        loadingOlderHistory={!historyFallback && loadingOlderHistory}
        olderHistoryError={historyFallback ? null : olderHistoryError}
        historyScoped={!historyFallback}
        historyIncomplete={!historyFallback && Boolean(historyQuery.data?.incomplete)}
        historyCoverage={historyFallback ? undefined : historyQuery.data?.historyCoverage}
        historyGaps={historyFallback ? undefined : historyQuery.data?.gaps}
        historyError={(historyFallback ? namespaceChanges.error : historyQuery.error) as Error | null}
        onRetryHistory={() => void (historyFallback ? namespaceChanges.refetch() : historyQuery.refetch())}
        relatedTimelineEvents={relatedTimelineEvents}
        eventsLoading={eventsLoading || (batchExecution && batchKind !== 'JobSet' && batchRunsQuery.isLoading)}
        topology={topology}
        resourceFocusedK8sEvents={resourceFocusedK8sEvents}
        resourceFocusedUpdates={resourceFocusedUpdates}
        resourceFocusedEventsLoading={resourceFocusedEventsLoading}
        resourceFocusedK8sError={resourceFocusedK8sError}
        resourceFocusedUpdatesError={resourceFocusedUpdatesError}
        // Capabilities
        canUpdateSecrets={canUpdateSecrets}
        // Mutations
        onUpdateResource={handleUpdateResource}
        isUpdatingResource={updateResource.isPending}
        updateResourceError={updateResource.error?.message ?? null}
        onPreviewResource={features?.yamlReview ? handlePreviewResource : undefined}
        isPreviewingResource={previewResources.isPending}
        previewResourceError={previewResources.error?.message ?? null}
        yamlSchemaLoader={features?.yamlSchemas ? fetchYamlSchemas : undefined}
        yamlDraftScope={yamlDraftScope}
        // Tab state (URL-synced)
        activeTab={migratedTab}
        extraTabsComplete={migratedTab === 'deploys' ? true : undefined}
        onTabChange={handleTabChange}
        onDrawerViewChange={handleDrawerViewChange}
        // Render props
        renderLogsTab={(props) => (
          <LogsTabContent
            {...props}
            storedLogsHref={openObserveLinks?.logs}
            replicaSetLogs={baseActionsBarProps.replicaSetLogs || (baseActionsBarProps.replicaSetLogTab && props.pods.length === 0)}
            resourceLoading={resourceLoading}
            resourceError={resourceError}
            group={effectiveGroup}
            selectedRunKey={selectedRunKey}
            onSelectRun={handleSelectedRunChange}
            viewNamespaces={viewNamespaces}
          />
        )}
        {...detailSlots}
        externalLinks={openObserveLinks?.traces ? [{ label: 'OpenObserve traces', href: openObserveLinks.traces, description: 'Traces from the last hour, in OpenObserve' }] : undefined}
        hasStoredLogs={!!openObserveLinks?.logs}
        storedLogsLoading={openObserveLinksLoading}
        breadcrumb={rest.breadcrumb ?? detailSlots.breadcrumb}
        onSelectTopologyMember={batchExecution && batchKind === 'JobSet' ? handleSelectTopologyMember : undefined}
        renderExpandedOverview={({ kind: k, apiKind, namespace: ns, name: n, resource: res, leadContent }) =>
          supportsBatchExecution(k, apiKind, effectiveGroup, res?.apiVersion) &&
          res ? (
            <BatchExecutionFullscreen
              kind={k}
              apiKind={apiKind}
              namespace={ns}
              name={n}
              resource={res}
              selectedRunKey={selectedRunKey}
              leadContent={
                workloadSource || showKedaPause ? (
                  <>
                    {leadContent}
                    {showKedaPause && <KedaPauseNotice data={res} className="" />}
                    {workloadSource && <WorkloadSourceSection state={workloadSource} variant="card" />}
                  </>
                ) : (
                  leadContent
                )
              }
              canViewLogs={baseActionsBarProps.canViewLogs}
              onSelectRun={handleSelectedRunChange}
              onSwitchToLogs={() => handleTabChange('logs')}
              onSwitchToTimeline={() => handleTabChange('timeline')}
              onNavigateToResource={rest.onNavigateToResource}
              viewNamespaces={viewNamespaces}
            />
          ) : null
        }
        renderRelatedYaml={(ref) => (
          <RelatedResourceYaml key={`${ref.kind}/${ref.namespace}/${ref.name}`} target={ref} />
        )}
        renderMetricsTab={({ kind, namespace: ns, name: n }) => isSubstrateWorkerPool ? (
          <SubstrateHealthCharts
            target={{ kind: 'workerpool', namespace: ns, name: n }}
            standalone
            collapsible={!expanded}
            workerPods={typeof resource?.status?.replicas === 'number' ? resource.status.replicas : undefined}
          />
        ) : substratePodPool ? (
          <div className="flex h-full min-h-0 flex-col gap-2">
            <SubstrateWorkerPodScope namespace={ns} pool={substratePodPool} pod={n} tab="metrics" />
            <div className="min-h-0 flex-1 overflow-auto">
              <MetricsTabContent
                kind={kind}
                group={effectiveGroup}
                namespace={ns}
                name={n}
                resource={resource}
                relationships={resourceError || (resourceLoading && !resourceResponse) ? null : (relationships ?? {})}
                onNavigateToResource={rest.onNavigateToResource}
                expanded={expanded}
              />
            </div>
          </div>
        ) : (
          <>
            <WorkloadGPUTelemetry kind={kind} namespace={ns} name={n} resource={resource} onOpenScale={canScaleWorkload ? () => handleTabChange('overview') : undefined} />
            {expanded && <WorkloadServingMetrics kind={kind} namespace={ns} name={n} resource={resource} />}
            <MetricsTabContent
              kind={kind}
              group={effectiveGroup}
              namespace={ns}
              name={n}
              resource={resource}
              relationships={resourceError || (resourceLoading && !resourceResponse) ? null : (relationships ?? {})}
              onNavigateToResource={rest.onNavigateToResource}
              expanded={expanded}
              fill={!(isNode && servesSubstrate) && !(gpuTelemetrySupport === 'supported' && workloadRequestsDcgmGpu(resource))}
            />
            {isNode && servesSubstrate && <div className="pt-4"><SubstrateHealthCharts target={{ kind: 'node', name: n }} collapsible={!expanded} /></div>}
          </>
        )}
        costTabLabel={costDisabled ? 'Rightsizing' : undefined}
        costTabIcon={costDisabled ? <Gauge className="w-4 h-4" /> : undefined}
        renderCostTab={({ kind, namespace: ns, name: n }) => (
          <div className="space-y-4">
            <WorkloadCostRightsizing
              kind={kind}
              group={effectiveGroup}
              namespace={ns}
              name={n}
              relationships={resourceError || (resourceLoading && !resourceResponse) ? null : (relationships ?? {})}
              onNavigateToResource={rest.onNavigateToResource}
            />
            {!costDisabled && <WorkloadCostTab kind={kind} namespace={ns} name={n} />}
          </div>
        )}
        reachableVia={servingServices}
        renderDiagnoseTab={({ namespace: ns, name: n }) => (
          // Key by resource identity so the tab REMOUNTS on A→B navigation - without
          // this, the first render with B's identity but A's still-set probeTrace
          // paints A's verdict under B for one commit before the reset effect runs.
          //
          // The kind comes from the loaded resource, else the URL's own singular
          // PascalCase kind - NEVER the base view's re-derived one: before the
          // resource (or CRD discovery) loads, de-pluralizing "httproutes" guessed
          // "Httproute", which fired the auto-probes once under the guessed kind
          // and again under the real one - two live probe runs per tab open.
          <WorkloadReachabilityTab
            key={`${resource?.kind ?? kindProp}/${ns}/${n}`}
            kind={resource?.kind ?? kindProp}
            namespace={ns}
            name={n}
            group={effectiveGroup}
            servingServices={servingServices}
            onNavigate={rest.onNavigateToResource}
          />
        )}
        isMetricsAvailable={(kind, res) =>
          isSubstrateWorkerPool || isPrometheusMetricsAvailable(kind, res, isNode, effectiveGroup)
        }
        isCostAvailable={(kind) => (!effectiveGroup || effectiveGroup === 'apps') && isOpenCostWorkloadKind(kind)}
        onDuplicate={handleDuplicate}
        onDownload={desktopDownload}
        actionsBarProps={actionsBarProps}
        rendererOverrides={resourceRendererOverrides}
        specTab={isSubstrateWorkerPool && resource ? { render: () => <PoolSpecStatus resource={resource} onNavigate={rest.onNavigateToResource} /> } : rest.specTab}
        renderOverviewIntro={isSubstrateWorkerPool && substrateWorkspace === 'unsupported'
          ? ({ namespace: ns, name: n }) => <SubstrateVerdictLine target={{ kind: 'workerpool', namespace: ns, name: n }} onOpenMetrics={expanded ? () => handleTabChange('metrics') : undefined} />
          : isNode && resource?.metadata?.uid
            ? () => (
              <div className="space-y-3">
                <NodeDrainStatus name={name} nodeUID={resource.metadata.uid} />
                {servesSubstrate && <SubstrateVerdictLine target={{ kind: 'node', name }} onOpenMetrics={expanded ? () => handleTabChange('metrics') : undefined} />}
              </div>
            )
            : undefined}
        timelineActions={(supportsWorkloadRevisions(apiKind, effectiveGroup) || rest.extraTabs?.some(tab => tab.id === 'deploys')) && (
          <div className="flex flex-wrap items-center gap-3 border-b border-theme-border px-4 py-2">
            <WorkloadRevisionsButton kind={apiKind} group={effectiveGroup} namespace={namespace} name={name} />
            {rest.extraTabs?.some(tab => tab.id === 'deploys') && <button type="button" className="text-xs text-accent-text hover:underline" onClick={() => handleTabChange('deploys')}>View application deploys</button>}
          </div>
        )}
        renderOverviewExtra={({ kind: k, namespace: ns, name: n, group: g, context }) => {
          // Network entry kinds (Service/Ingress/Route/Gateway) ARE the diagnosis
          // target: DiagnoseInlineSection renders in the drawer, no hint. Workload
          // kinds lead with DiagnoseFromWorkloadHint so a developer who opened a
          // failing workload finds the diagnose entry. The group disambiguates a CRD
          // sharing a core kind name (Knative Service, Istio Gateway).
          const isNetworkKind = isDiagnoseKind(k, g)
          const diagnoseInline = context === 'drawer' && isNetworkKind ? (
            <DiagnoseInlineSection kind={k} namespace={ns} name={n} group={g} onOpenReachability={openReachability} />
          ) : null
          const diagnoseHint = context === 'drawer' && !isNetworkKind ? (
            <DiagnoseFromWorkloadHint services={servingServices} onOpenReachability={openReachability} />
          ) : null
          const revisionsEl = supportsWorkloadRevisions(k, g) ? (
            context === 'expanded' ? (
              <div className="flex items-center justify-between gap-2 rounded-lg border border-theme-border bg-theme-surface px-4 py-2.5 shadow-theme-sm">
                <span className="text-[11px] font-semibold uppercase tracking-wide text-theme-text-secondary">Revision history</span>
                <WorkloadRevisionsButton kind={k} group={g} namespace={ns} name={n} />
              </div>
            ) : (
              <WorkloadRevisionsButton kind={k} group={g} namespace={ns} name={n} />
            )
          ) : null
          return (
          <>
            {revisionsEl}
            {diagnoseInline}
            <ApplicationEvidenceAction kind={k} namespace={ns} name={n} group={g} uid={resource?.metadata?.uid ?? ''} />
            {diagnoseHint}
            <RelatedFindingsSection
              data={resourceResponse?.relatedFindings}
              onResourceClick={openIssueResource}
            />
            {!checksDisabled && (
              <AuditOverviewSection
                findings={auditFindings ?? []}
                onViewAll={() => navigateRouter('/checks')}
              />
            )}
          </>
          )
        }}
        renderOverviewLead={() => (
          <div className="flex flex-col gap-4">
          <CronJobSchedulingContext evidence={schedulingEvidence} onViewTimeline={viewSchedulingReport} />
          <NodeCertificateContext evidence={certificateEvidence} hasIssue={hasCertificateIssue} onViewTimeline={viewCertificateReport} />
          <ResourceIssuesSection
            issues={liveIssues}
            activeChaos={activeChaos}
            renderDetailSection={({ issue }) => {
              if (schedulingEvidence?.state === 'reported' && issue.kind === 'CronJob' && issue.reason === schedulingEvidence.reason) return <CronJobSchedulingDetails evidence={schedulingEvidence} onViewTimeline={viewSchedulingReport} />
              if (certificateEvidence && issue.kind === 'Node' && issue.reason === 'NodeCertificateExpiry') return <NodeCertificateDetails evidence={certificateEvidence} onViewTimeline={viewCertificateReport} includeOriginalReport={false} />
              return resourceIssueDetail({ kind: apiKind, group: resource?.apiVersion ? resourceGroup : effectiveGroup, namespace, name }, { issue, resource })
            }}
            renderActions={({ issue }) => {
              const capacityAction = capacityActionForIssue(issue, !capacityDisabled && canListNodes && karpenter?.state === 'available')
              if (!capacityAction || !capacityAction.href.startsWith('/capacity/activity')) return null
              return (
                <button
                  type="button"
                  onClick={() => navigateRouter(capacityAction.href)}
                  className="rounded-md border border-theme-border px-2 py-1 text-xs font-medium text-accent-text transition-colors hover:bg-theme-hover"
                >
                  {capacityAction.label}
                </button>
              )
            }}
            compact={!expanded}
            subjectResource={{ kind: apiKind, namespace, name, group: identityGroup }}
            onResourceClick={openIssueResource}
            onOpenIssueChange={issueExpansion.onOpenIssueChange}
            expandedIssue={issueExpansion.expandedIssue}
            timelineLinks={issueExpansion.timelineLinks}
            rowChanges={issueRowNotes.rowChanges}
            onVisibleIssuesChange={issueRowNotes.onVisibleIssuesChange}
          />
          {overviewLead}
          </div>
        )}
        hasOverviewLead={Boolean(overviewLead) || hasOperationalIssues || Boolean(activeChaos?.experiments?.length) || Boolean(schedulingEvidence && schedulingEvidence.state !== 'reported') || nodeCertificateContextVisible(certificateEvidence, hasCertificateIssue)}
        hasOperationalIssues={hasOperationalIssues}
        operationalIssuesPending={issuesPending}
        // A manager answer's chip links only managers the server found; a
        // disagreement has no lead, so no owner object, but its managers link.
        onOpenGitOpsResource={gitopsOwnerObject || relationships?.ownership?.manager ? handleOpenGitOpsResource : undefined}
        resolvedGitOpsOwner={gitopsOwner}
        gitOpsOwnerVerified={gitOpsOwnerVerified}
        gitOpsOwnerPending={gitOpsOwnerPending}
        gitOpsOwnerSource={gitOpsOwnerSource}
        gitOpsOwnerStatus={gitOpsOwnerStatus}
        helmOwner={helmOwner}
        helmOwnerSource={helmOwnerSource}
        onOpenHelmRelease={handleOpenHelmRelease}
        onNavigateGitOpsPath={handleNavigateGitOpsPath}
        onOpenLiveTraffic={offerLiveTraffic ? openLiveTraffic : undefined}
      />
      <CreateResourceDialog
        open={duplicateDialogOpen}
        onClose={() => setDuplicateDialogOpen(false)}
        initialYaml={duplicateYaml}
        title="Duplicate Resource"
        onCreated={(result) => {
          const group = apiVersionToGroup(result.apiVersion)
          rest.onNavigateToResource?.({
            kind: kindToPluralWithGroup(result.kind, group),
            namespace: result.namespace,
            name: result.name,
            group,
          })
        }}
      />
      {comparePicker}
    </SecretRevealProvider>
  )
}

/** The search params that open `memberKey` in the Overview: the member and
 *  the tab change in one write, since two writes from the same render would
 *  each start from the old params and the second would drop the first. */
export function memberOverviewParams(current: URLSearchParams, memberKey: string): URLSearchParams {
  const params = new URLSearchParams(current)
  params.set('run', memberKey)
  params.delete('tab')
  return params
}

export function collectServingRefs(relationships: Relationships | undefined): ResourceRef[] {
  if (!relationships) return []
  return dedupeResourceRefs([
    ...(relationships.services ?? []),
    ...(relationships.ingresses ?? []),
    ...(relationships.gateways ?? []),
    ...(relationships.routes ?? []),
    ...(relationships.routedFrom ?? []),
  ])
}

const POD_OWNERSHIP_WORKLOAD_KINDS = new Set([
  'deployments',
  'statefulsets',
  'daemonsets',
  'jobs',
  'cronjobs',
  'rollouts',
])

function podWorkloadOwnerFromRelationships(
  kind: string,
  namespace: string,
  relationships: Relationships | undefined,
  resource: any,
): ResourceRef | null {
  if (kindToPlural(kind).toLowerCase() !== 'pods') return null

  if (relationships?.deployment) return relationships.deployment

  const managedWorkload = relationships?.managedBy?.find((ref) => isPodOwnershipWorkloadRef(ref))
  if (managedWorkload) return managedWorkload

  if (relationships?.owner && isPodOwnershipWorkloadRef(relationships.owner))
    return relationships.owner

  return podControllerOwnerFromMetadata(namespace, resource)
}

function isPodOwnershipWorkloadRef(ref: ResourceRef): boolean {
  return POD_OWNERSHIP_WORKLOAD_KINDS.has(kindToPlural(ref.kind).toLowerCase())
}

function podControllerOwnerFromMetadata(namespace: string, resource: any): ResourceRef | null {
  const ownerRefs = resource?.metadata?.ownerReferences
  if (!Array.isArray(ownerRefs)) return null
  const owner = ownerRefs.find((ref) => ref?.controller === true) ?? null
  if (!owner?.kind || !owner?.name) return null
  if (
    !isPodOwnershipWorkloadRef({
      kind: owner.kind,
      namespace,
      name: owner.name,
    })
  )
    return null
  return {
    kind: owner.kind,
    namespace,
    name: owner.name,
    group: apiVersionToGroup(owner.apiVersion),
  }
}

function buildPodOwnershipContext(
  workload: ResourceRef | null,
  apps: AppRow[] | undefined,
): ResourceOwnershipContext | undefined {
  if (!workload) return undefined
  const matches = (apps ?? []).filter((app) =>
    (app.workloads ?? []).some((candidate) => sameWorkload(candidate, workload)),
  )
  const app = matches.length === 1 ? matches[0] : null
  return {
    workload,
    application: app ? { key: app.key, name: app.name } : undefined,
  }
}

function sameWorkload(
  candidate: { kind: string; namespace: string; name: string },
  workload: ResourceRef,
): boolean {
  return (
    kindToPlural(candidate.kind).toLowerCase() === kindToPlural(workload.kind).toLowerCase() &&
    candidate.namespace === workload.namespace &&
    candidate.name === workload.name
  )
}

// ============================================================================
// LOGS TAB — platform-specific (uses data-fetching hooks)
// ============================================================================

const WORKLOAD_LOG_KINDS = new Set(['Deployment', 'StatefulSet', 'DaemonSet', 'Job', 'Workflow'])
const SCHEDULED_LOG_KINDS = new Set([
  'CronJob',
  'CronWorkflow',
  'WorkflowTemplate',
  'ClusterWorkflowTemplate',
  'ScaledJob',
  'JobSet',
])

function LogsTabContent({ storedLogsHref, ...props }: LogSourceProps & { storedLogsHref?: string }) {
  return <WithStoredLogs href={storedLogsHref}><LogSource {...props} /></WithStoredLogs>
}

interface LogSourceProps {
  replicaSetLogs: boolean
  kind: string
  apiKind: string
  group?: string
  namespace: string
  name: string
  resource: any
  pods: ResourceRef[]
  selectedPod: string | null
  onSelectPod: (name: string | null) => void
  initialContainer: string | null
  onConsumeInitialContainer: () => void
  initialPrevious?: boolean
  logsRequestNonce?: number
  selectedRunKey: string
  onSelectRun: (runKey: string) => void
  viewNamespaces: string[]
  resourceLoading: boolean
  resourceError: Error | null
}

function LogSource({
  replicaSetLogs,
  kind,
  apiKind,
  group,
  namespace,
  name,
  resource,
  pods,
  selectedPod,
  onSelectPod,
  initialContainer,
  onConsumeInitialContainer,
  initialPrevious,
  logsRequestNonce,
  selectedRunKey,
  onSelectRun,
  viewNamespaces,
  resourceLoading,
  resourceError,
}: LogSourceProps) {
  if (SCHEDULED_LOG_KINDS.has(kind) && supportsBatchExecution(kind, apiKind, group, resource?.apiVersion)) {
    return (
      <div className="h-full">
        <ScheduledWorkloadLogsViewer
          kind={apiKind}
          namespace={namespace}
          name={name}
          selectedRunKey={selectedRunKey}
          onSelectRun={onSelectRun}
          viewNamespaces={viewNamespaces}
        />
      </div>
    )
  }

  const integrationLogs = resourceLogs({ kind, group, namespace, name }, resource)
  if (integrationLogs) return integrationLogs

  if (isKubeRayCluster(kind, group, resource?.apiVersion)) {
    return (
      <RayClusterLogsTab
        namespace={namespace}
        name={name}
        uid={resource?.metadata?.uid}
        suspendRequested={resource?.spec?.suspend === true}
        rootLoading={resourceLoading}
        rootError={resourceError}
        historyPods={pods}
        selectedPod={selectedPod}
        onSelectPod={onSelectPod}
      />
    )
  }

  if (replicaSetLogs) return <WorkloadLogsTab namespace={namespace} workloadKind={apiKind} workloadName={name} />

  if (WORKLOAD_LOG_KINDS.has(kind) && (kind !== 'Job' || isCoreBatchJob(apiKind, group))) {
    return (
      <div className="h-full">
        <WorkloadLogsViewer
          kind={apiKind}
          namespace={namespace}
          name={name}
          autoStream={shouldAutoStreamWorkloadLogs(kind, resource)}
        />
      </div>
    )
  }

  // Individual Pod — use LogsViewer with container list from resource data
  if (kind === 'Pod') {
    return (
      <PodLogsTab
        namespace={namespace}
        name={name}
        resource={resource}
        initialContainer={initialContainer}
        onConsumeInitialContainer={onConsumeInitialContainer}
        initialPrevious={initialPrevious}
        logsRequestNonce={logsRequestNonce}
      />
    )
  }

  // Other resources with associated Pods offer their individual logs.
  return (
    <MultiPodLogsTab
      pods={pods}
      namespace={namespace}
      selectedPod={selectedPod}
      onSelectPod={onSelectPod}
      initialContainer={initialContainer}
    />
  )
}

function shouldAutoStreamWorkloadLogs(kind: string, resource: any): boolean {
  if (kind === 'Job') {
    return (resource?.status?.active ?? 0) > 0
  }
  if (kind === 'Workflow') {
    const phase = resource?.status?.phase
    return phase === 'Running' || phase === 'Pending'
  }
  return true
}

function PodLogsTab({
  namespace,
  name,
  resource,
  initialContainer,
  onConsumeInitialContainer,
  initialPrevious,
  logsRequestNonce,
}: {
  namespace: string
  name: string
  resource: any
  initialContainer?: string | null
  onConsumeInitialContainer?: () => void
  initialPrevious?: boolean
  logsRequestNonce?: number
}) {
  const containers = useMemo(() => getLogContainerNames(resource), [resource])
  const initContainers = useMemo(() => getInitContainerNames(resource), [resource])
  const restartedContainers = useMemo(() => getRestartedContainerNames(resource), [resource])

  // A terminated pod has nothing to follow — only stream live ones. Wait for
  // the phase to be known so a completed pod isn't briefly streamed while the
  // resource is still loading.
  const phase = resource?.status?.phase
  const autoStream = !!phase && phase !== 'Succeeded' && phase !== 'Failed'

  const targetContainer = initialContainer || getDefaultLogContainerName(resource)
  const runRequest = useMemo(
    () =>
      initialContainer && logsRequestNonce
        ? { container: initialContainer, previous: Boolean(initialPrevious), nonce: logsRequestNonce }
        : undefined,
    [initialContainer, initialPrevious, logsRequestNonce],
  )

  useEffect(() => {
    if (initialContainer && containers.includes(initialContainer)) {
      onConsumeInitialContainer?.()
    }
  }, [initialContainer, containers, onConsumeInitialContainer])

  const { support: substrateWorkspace } = useRadarFeature('substrateWorkspace')
  const pool = resource?.metadata?.labels?.[SUBSTRATE_WORKER_POOL_LABEL]
  return (
    <div className="flex h-full min-h-0 flex-col">
      {pool && substrateWorkspace !== 'unsupported' && <div className="border-b-subtle px-4 py-2"><SubstrateWorkerPodScope namespace={namespace} pool={pool} pod={name} tab="logs" /></div>}
      <div className="min-h-0 flex-1">
        <LogsViewer
          key={resource?.metadata?.uid || `${namespace}/${name}`}
          namespace={namespace}
          podName={name}
          containers={containers}
          initialContainer={targetContainer}
          initContainers={initContainers}
          restartedContainers={restartedContainers}
          initialPrevious={initialPrevious}
          runRequest={runRequest}
          autoStream={autoStream}
        />
      </div>
    </div>
  )
}

function AuditOverviewSection({
  findings,
  onViewAll,
}: {
  findings: AuditFinding[]
  onViewAll: () => void
}) {
  if (findings.length === 0) return null
  return <AuditAlerts findings={findings} onViewAll={onViewAll} />
}

// DiagnoseFromWorkloadHint surfaces the Diagnose entry point for app
// developers who open a failing workload (Deployment, StatefulSet, Pod,
// etc.) and don't know that diagnosis lives on the fronting Service.
// Without this card the operator has to navigate the topology themselves
// to find the right Service. Renders only when the workload has at
// least one Service in its relationships; on isolated workloads (no
// Service in front) the card stays hidden because no entry-point exists
// to link to. Services are handed down from the drawer's own relationships
// fetch rather than re-fetched here: re-fetching by singular Kind missed
// both the plural and the API group, which 404s for a CRD whose plural
// collides with another CRD's (CNPG vs CAPI `clusters`).
function DiagnoseFromWorkloadHint({
  services,
  onOpenReachability,
}: {
  services: ResourceRef[]
  onOpenReachability: () => void
}) {
  if (services.length === 0) return null
  return (
    <Section title="Trace network path">
      <div className="flex items-start gap-2 text-xs text-theme-text-secondary">
        <Stethoscope className="w-4 h-4 mt-0.5 shrink-0 text-theme-text-tertiary" aria-hidden />
        <div className="flex-1 min-w-0">
          {services.length === 1 ? 'Exposed by Service ' : 'Exposed by Services '}
          {services.map((svc, i) => (
            <span key={`${svc.namespace ?? ''}/${svc.name}`}>
              <span className="font-medium text-theme-text-primary">{svc.name}</span>
              {i < services.length - 1 ? <span className="text-theme-text-tertiary">{', '}</span> : null}
            </span>
          ))}
          {/* Opens the workload's OWN Reachability tab, which traces that
              Service in place. Linking to the Service instead made the operator
              navigate away and restart the investigation somewhere else. */}
          <span className="text-theme-text-tertiary">. </span>
          <button type="button" onClick={onOpenReachability} className="font-medium text-accent-text hover:underline">
            Trace the traffic path →
          </button>
        </div>
      </div>
    </Section>
  )
}

// DiagnoseTabContent binds the static-trace polling hook + the one-shot probe
// fetch to the presentational ReachabilityView. Probe results are held in local
// state and keep showing until the resource or the tested path changes - or
// until a static poll reports that the underlying cluster state changed since
// the test ran, at which point the staleness mask below drops them (with a
// notice) so a frozen snapshot is never presented as current truth.
// useProbeRun owns the one-shot reachability-probe state for a focused
// resource. A per-resource token guards every async resolution: navigating to
// a different resource (props change) does NOT unmount this component, so an
// aliveRef-only guard would let an in-flight probe for resource A resolve and
// paint A's verdict onto resource B - a confident-wrong verdict on the wrong
// resource. The token is bumped on every resource change (and unmount); a late
// then/catch whose captured token no longer matches simply bails.
function useProbeRun(kind: string, namespace: string, name: string) {
  const [probeTrace, setProbeTrace] = useState<NetworkTrace | undefined>(undefined)
  const [probeError, setProbeError] = useState<Error | null>(null)
  const [running, setRunning] = useState(false)
  const tokenRef = useRef(0)
  // runningRef mirrors `running` so runProbes' in-flight guard reads LIVE state, not a
  // value captured at render. applyProbePath calls resetProbe() then runProbes()
  // synchronously; the closed-over `running` would still be true and bail the new run,
  // whereas resetProbe clears runningRef immediately so the guard sees it's free.
  const runningRef = useRef(false)
  useEffect(() => {
    tokenRef.current += 1
    setProbeTrace(undefined)
    setProbeError(null)
    runningRef.current = false
    setRunning(false)
  }, [kind, namespace, name])
  useEffect(() => () => { tokenRef.current += 1 }, [])
  const runProbes = useCallback((path?: string) => {
    if (runningRef.current) return
    const token = tokenRef.current
    runningRef.current = true
    setRunning(true)
    setProbeError(null)
    fetchTraceWithProbes(kind, namespace, name, path)
      .then((result) => { if (tokenRef.current === token) setProbeTrace(result) })
      .catch((e: unknown) => { if (tokenRef.current === token) setProbeError(e instanceof Error ? e : new Error(String(e))) })
      .finally(() => { if (tokenRef.current === token) { runningRef.current = false; setRunning(false) } })
  }, [kind, namespace, name])
  // resetProbe drops the current probe trace AND bumps the token so an in-flight
  // probe for the OLD path can't resolve and repaint. Used when the tested path
  // changes: the prior path's verdict must not linger under the new path's label.
  const resetProbe = useCallback(() => {
    tokenRef.current += 1
    setProbeTrace(undefined)
    setProbeError(null)
    runningRef.current = false
    setRunning(false)
  }, [])
  return { probeTrace, probeError, running, runProbes, resetProbe }
}

// useInClusterTest runs the WHOLE-subject in-cluster test in one click. The server
// runs every route's live probe and folds them in via the canonical
// trace.ApplyInClusterResults, returning the FINALIZED trace - so this hook just
// displays it, never reimplementing a weaker merge that could falsely confirm a
// sibling route or leave stale diagnosis/netpol beside a live-verified route. The
// result resets whenever the base trace changes (a fresh proxy run), so stale
// in-cluster data never lingers.
function useInClusterTest(base: NetworkTrace | undefined, kind: string, namespace: string, name: string) {
  const [running, setRunning] = useState(false)
  // undefined = the capability SSAR has not answered yet. Starting at `false`
  // made the in-cluster capsule claim "not permitted" for the first frames of
  // every load - a definitive denial for a check still in flight, which is the
  // one thing this view must never do. Consumers gate on `=== false`, so an
  // unknown answer now reads as unknown.
  const [allowed, setAllowed] = useState<boolean | undefined>(undefined)
  const [cap, setCap] = useState<InClusterCapability | undefined>(undefined)
  const [merged, setMerged] = useState<NetworkTrace | undefined>(undefined)
  const [error, setError] = useState<string | undefined>(undefined)
  const [fallback, setFallback] = useState<string | undefined>(undefined)
  const [partial, setPartial] = useState(false)
  const [evidenceOnly, setEvidenceOnly] = useState(false)
  const [evidence, setEvidence] = useState<string | undefined>(undefined)
  // Per-resource token: bumped whenever the base trace changes (navigation / fresh
  // proxy run) and on unmount, so an in-flight run that resolves AFTER the operator
  // navigated to another resource never paints resource A's verdict onto resource B.
  const tokenRef = useRef(0)
  useEffect(() => {
    let alive = true
    // A fetch ERROR is not a denial: `false` is reserved for the server
    // definitively saying no, and consumers render `=== false` as "not
    // permitted". A 503 while the cache warms or a network blip must leave the
    // answer unknown, not paint a permanent RBAC denial.
    fetchInClusterCapability(kind, namespace, name).then((c) => { if (alive) { setAllowed(!!c.allowed); setCap(c) } }).catch(() => {})
    return () => { alive = false }
  }, [kind, namespace, name])
  useEffect(() => {
    tokenRef.current++
    setMerged(undefined); setError(undefined); setFallback(undefined); setPartial(false); setEvidenceOnly(false); setEvidence(undefined); setRunning(false)
  }, [base])
  // Invalidate an in-flight run on unmount. Kept as a separate []-effect: bumping
  // the ref in a deps-driven cleanup trips react-hooks/exhaustive-deps (the ref
  // changes between re-runs), and the base-change case is already covered by the
  // body bump above.
  useEffect(() => () => { tokenRef.current++ }, [])
  const run = useCallback(async (path: string = '/') => {
    if (!base || running) return
    const token = tokenRef.current
    setRunning(true)
    setError(undefined)
    setFallback(undefined)
    try {
      const { trace, inClusterTests } = await runInClusterMerged(kind, namespace, name, path)
      if (tokenRef.current !== token) return // navigated away / base changed mid-run
      setMerged(trace)
      // A per-route in-cluster failure (Job couldn't start, timed out, RBAC) comes
      // back as HTTP 200 with an error status + a fallback command inside
      // inClusterTests. A row can also carry a message with NO fallback command -
      // nothing eligible to test (e.g. a Gateway subject), the per-call pod cap,
      // or an exhausted request time budget. Surface both - otherwise the run
      // vanishes as if nothing happened - and mark whether OTHER rows still
      // produced results, so the banner can say "partially completed" instead of
      // the false "couldn't run" over a merged trace that folded live results.
      const summary = summarizeInClusterTests(inClusterTests)
      setError(summary.error)
      setFallback(summary.fallback)
      setPartial(summary.partial)
      setEvidenceOnly(summary.evidenceOnly)
      setEvidence(summary.evidence)
    } catch (e: unknown) {
      if (tokenRef.current !== token) return
      setError(e instanceof Error ? e.message : String(e))
      setFallback(undefined)
      setPartial(false)
      setEvidenceOnly(false)
      setEvidence(undefined)
    } finally {
      if (tokenRef.current === token) setRunning(false)
    }
  }, [base, running, kind, namespace, name])
  return { run, running, allowed, cap, merged, error, fallback, partial, evidenceOnly, evidence }
}

/**
 * Reachability for a resource that has no address of its own.
 *
 * A Deployment cannot be dialled; what can be dialled is the Service in front of
 * it, so this traces that Service while keeping the workload as the thing the
 * operator opened. Previously a workload offered only a link to the Service,
 * which meant navigating away and restarting the investigation - the workload
 * half of "Service/workload reachability" did not exist as a journey.
 *
 * An entry kind traces itself and never reaches the picker below.
 */
function WorkloadReachabilityTab({
  kind,
  namespace,
  name,
  group,
  servingServices,
  onNavigate,
}: {
  kind: string
  namespace: string
  name: string
  group?: string
  servingServices: ResourceRef[]
  onNavigate?: NavigateToResource
}) {
  const tracesItself = isDiagnoseKind(kind, group)
  const [pick, setPick] = useState(0)
  if (tracesItself) {
    return <DiagnoseTabContent kind={kind} namespace={namespace} name={name} onNavigate={onNavigate} />
  }
  const svc = servingServices[pick] ?? servingServices[0]
  if (!svc) return null
  return (
    <div className="flex h-full min-h-0 flex-col gap-2">
      {/* Only when there is a CHOICE to make. A full-width band to say "this
          Deployment has no address" spent a row of height on a sentence, and the
          workload now names the Pods at the end of the path in the graph itself -
          which is where the reader is already looking. */}
      {servingServices.length > 1 && (
        <div className="flex flex-wrap items-center gap-2 px-1 text-[11.5px] text-theme-text-tertiary">
          <span>Reached through:</span>
          {servingServices.map((s, i) => (
            <button
              key={`${s.namespace ?? ''}/${s.name}`}
              type="button"
              onClick={() => setPick(i)}
              className={`rounded px-1.5 py-0.5 font-mono text-[11px] ${
                i === pick ? 'bg-theme-hover font-semibold text-theme-text-primary' : 'text-accent-text hover:underline'
              }`}
            >
              {s.name}
            </button>
          ))}
        </div>
      )}
      <div className="min-h-0 flex-1">
        <DiagnoseTabContent
          key={`${svc.namespace ?? namespace}/${svc.name}`}
          kind="Service"
          namespace={svc.namespace ?? namespace}
          name={svc.name}
          onNavigate={onNavigate}
        />
      </div>
    </div>
  )
}

function DiagnoseTabContent({
  kind,
  namespace,
  name,
  onNavigate,
}: {
  kind: string
  namespace: string
  name: string
  onNavigate?: NavigateToResource
}) {
  const { data: staticTrace, isLoading, error, refetch } = useTrace(kind, namespace, name)
  const { probeTrace, probeError, running, runProbes, resetProbe } = useProbeRun(kind, namespace, name)
  const baseTrace = probeTrace ?? staticTrace
  const { run: runInClusterTest, running: inClusterRunning, allowed: inClusterAllowed, cap: inClusterCap, merged: inClusterTrace, error: inClusterError, fallback: inClusterFallback, partial: inClusterPartial, evidenceOnly: inClusterEvidenceOnly, evidence: inClusterEvidenceNote } = useInClusterTest(baseTrace, kind, namespace, name)
  // Gate the merged in-cluster trace on a live probe trace: when the staleness
  // mask below clears probeTrace, useInClusterTest resets `merged` one effect
  // pass later - without the gate that pass would still paint the stale
  // in-cluster verdict for a frame.
  const displayTrace = (probeTrace !== undefined ? inClusterTrace : undefined) ?? baseTrace
  // Staleness mask for the probe snapshot: probe/in-cluster results are a
  // snapshot of the moment they ran, while the static trace keeps polling
  // underneath. The baseline is the fingerprint of THE RESULT TRACE ITSELF:
  // a ?probe=true response (and the in-cluster merged trace) embeds the same
  // static-derived content the probes actually ran against, and
  // traceFingerprint covers only probe-invariant fields - so it exists at the
  // instant of adoption (no race with the separate static query: a probe that
  // beats the static fetch, or a cluster change mid-run, can't baseline on
  // post-change state). When a later static poll fingerprints DIFFERENTLY,
  // drop the snapshot (the view falls back to the live static trace) and say
  // why - keeping the old verdict up would present stale evidence as current
  // truth. An adopted in-cluster merged trace re-baselines: it reflects the
  // (possibly newer) state its run observed.
  const staticFp = useMemo(() => (staticTrace ? traceFingerprint(staticTrace) : undefined), [staticTrace])
  // Only a FULLY-BUILT, healthy static poll is trustworthy staleness evidence. A
  // budget-timeout partial (fewer hops) or a transient pod-lister failure
  // (endpointSource=unknown) still returns HTTP 200 but fingerprints DIFFERENTLY -
  // comparing against it would drop a good snapshot and cry "cluster changed" though
  // nothing did. Skip the comparison for such polls; a poll we couldn't fully build
  // is not evidence of change.
  const staticPollDegraded = useMemo(() => (staticTrace ? staticPollUnreliable(staticTrace) : false), [staticTrace])
  const resultsTrace = inClusterTrace ?? probeTrace
  const snapshotFp = useRef<string | undefined>(undefined)
  const snapshotOf = useRef<NetworkTrace | undefined>(undefined)
  const [clusterChanged, setClusterChanged] = useState(false)
  useEffect(() => { setClusterChanged(false) }, [kind, namespace, name])
  useEffect(() => {
    if (resultsTrace === undefined) {
      snapshotOf.current = undefined
      snapshotFp.current = undefined
      return
    }
    if (resultsTrace !== snapshotOf.current) {
      // A run just adopted results: baseline on the state embedded in the
      // result itself.
      snapshotOf.current = resultsTrace
      snapshotFp.current = traceFingerprint(resultsTrace)
      setClusterChanged(false)
      return
    }
    if (staticFp !== undefined && staticFp !== snapshotFp.current) {
      // A partial/degraded poll fingerprints differently for reasons that aren't a
      // real cluster change - keep the snapshot rather than fire a false banner.
      if (staticPollDegraded) return
      resetProbe()
      setClusterChanged(true)
    }
  }, [resultsTrace, staticFp, staticPollDegraded, resetProbe])
  // Consent gate for the mutating in-cluster test: it spawns a Job/pod, so the first
  // run per cluster asks the operator to confirm - naming the cluster it lands in -
  // unless they chose "don't ask again" for that cluster. Permission is already
  // enforced upstream (the button only renders when the capability SSAR allows), so
  // this is a safety confirm, not an authz check.
  const [pendingRunPath, setPendingRunPath] = useState<string | null>(null)
  const requestInClusterRun = useCallback((path: string) => {
    if (inClusterConsentGiven(inClusterCap?.clusterKey)) runInClusterTest(path)
    else setPendingRunPath(path)
  }, [inClusterCap, runInClusterTest])
  const confirmInClusterRun = useCallback(() => {
    const path = pendingRunPath ?? '/'
    setPendingRunPath(null)
    runInClusterTest(path)
  }, [pendingRunPath, runInClusterTest])
  // The HTTP path the probes request (default "/"). Editable via the "what to
  // test" menu; the buttons re-run with the current path, the form applies a new
  // one. Applies to BOTH the reachability and in-cluster tests.
  const [probePath, setProbePath] = useState('/')
  // When the tested path actually changes, drop the prior path's probe trace
  // BEFORE re-running so displayTrace falls back to the static trace (config-only)
  // during the probe window - never the old path's verdict under the new label.
  const applyProbePath = useCallback((p: string) => {
    // Reset synchronously BEFORE runProbes - a reset inside the setProbePath updater is
    // deferred to the next render, so it would bump the token AFTER runProbes captured
    // the old one (dropping the result) and leave the stale running-guard set.
    if (p !== probePath) resetProbe()
    setProbePath(p)
    runProbes(p)
  }, [probePath, runProbes, resetProbe])
  // Bump a nonce every time a run produces a new result object (proxy or in-cluster),
  // so the view can flash "updated just now" even when the values are unchanged.
  // testedAt dates the displayed results ("tested HH:MM:SS") so even a kept
  // snapshot is honestly dated; it clears when the results do.
  const [runNonce, setRunNonce] = useState(0)
  const [testedAt, setTestedAt] = useState<Date | undefined>(undefined)
  // Bump ONLY when a NEW result is adopted (a fresh object reference), never when a
  // result is DROPPED. Without this, a mask-driven resetProbe() clears probeTrace
  // while inClusterTrace is still (transiently) truthy, so `probeTrace||inClusterTrace`
  // stays true and the effect would re-date testedAt + flash "updated just now" at the
  // exact moment results are being thrown away, beside "Cluster state changed".
  const prevResultsRef = useRef<{ probe?: NetworkTrace; inCluster?: NetworkTrace }>({})
  useEffect(() => {
    const prev = prevResultsRef.current
    const adopted = (probeTrace !== undefined && probeTrace !== prev.probe) || (inClusterTrace !== undefined && inClusterTrace !== prev.inCluster)
    prevResultsRef.current = { probe: probeTrace, inCluster: inClusterTrace }
    if (adopted) {
      setRunNonce((n) => n + 1)
      setTestedAt(new Date())
    } else if (!probeTrace && !inClusterTrace) {
      setTestedAt(undefined)
    }
  }, [probeTrace, inClusterTrace])
  // Auto-run the (proxy) reachability test once per resource when the tab loads - the
  // operator opened Reachability to SEE results, not a static page they must click Run
  // on. Only the proxy test auto-runs; the in-cluster test (which spawns a Job) stays a
  // deliberate manual action. Keyed by resource so navigating to a new one re-runs; the
  // stale ?autorun=1 deeplink flag (now redundant) is stripped to keep the URL clean.
  const [searchParams, setSearchParams] = useSearchParams()
  const autorunKey = useRef<string>('')
  useEffect(() => {
    const key = `${kind}/${namespace}/${name}`
    if (autorunKey.current === key) return
    autorunKey.current = key
    runProbes()
    if (searchParams.get('autorun')) {
      const next = new URLSearchParams(searchParams)
      next.delete('autorun')
      setSearchParams(next, { replace: true })
    }
  }, [kind, namespace, name, runProbes, searchParams, setSearchParams])
  // What the in-cluster job will ACTUALLY send, mirroring the server: a bare "/"
  // is the untouched default, so each route keeps its OWN declared path
  // (internal/server/reachability_run.go) - anything else overrides every route.
  // The consent dialog previously showed a single "GET /", which was wrong in
  // precisely the default case, and counted only `routes`, omitting the declared
  // paths that landed in `notTested`.
  const pendingPath = pendingRunPath ?? probePath
  const override = pendingPath && pendingPath !== '/' ? pendingPath : ''
  const consentRequests = useMemo(
    () => consentRequestRows(displayTrace?.routes ?? [], override),
    [displayTrace, override],
  )
  const consentUntestedCount = useMemo(() => {
    const derivable = new Set((displayTrace?.routes ?? []).filter((r) => r.inClusterRequest).map((r) => r.route))
    const declared = new Set<string>([
      ...(displayTrace?.routes ?? []).map((r) => r.route),
      ...(displayTrace?.notTested ?? []).map((s) => s.route).filter((x): x is string => !!x),
    ])
    return [...declared].filter((r) => !derivable.has(r)).length
  }, [displayTrace])
  // The full-view Reachability tab fills its pane: the shell supplies the
  // padding and this stays a full-height flex column so the board's three
  // panes can scroll independently instead of the whole page scrolling.
  return (
    <div className="flex h-full min-h-0 flex-col">
      <ReachabilityView
        trace={displayTrace}
        isLoading={isLoading || running}
        error={error as Error | null}
        probeError={probeError}
        onRefresh={() => void refetch()}
        probeRequested={running}
        probed={probeTrace !== undefined || inClusterTrace !== undefined}
        onRunProbes={() => runProbes(probePath)}
        onRunInCluster={() => requestInClusterRun(probePath)}
        inClusterRunning={inClusterRunning}
        // Permission only - never fold readiness in: `allowed && !probeTrace`
        // evaluated to false, which every consumer renders as a definitive
        // "not permitted". A missing base trace (probe failed, re-run in
        // flight, staleness mask) is not a denial; run() already no-ops
        // harmlessly until the base exists.
        inClusterAllowed={inClusterAllowed}
        inClusterDeniedReason={inClusterCap?.reason}
        inClusterError={inClusterError}
        inClusterPartial={inClusterPartial}
        inClusterFallback={inClusterFallback}
        inClusterEvidenceOnly={inClusterEvidenceOnly}
        inClusterEvidenceNote={inClusterEvidenceNote}
        probePath={probePath}
        onApplyProbePath={applyProbePath}
        runNonce={runNonce}
        testedAt={testedAt}
        clusterChangedSinceTest={clusterChanged}
        onNavigateToResource={
          onNavigate
            ? (ref) =>
                onNavigate({
                  kind: kindToPluralWithGroup(ref.kind, ref.group ?? ''),
                  namespace: ref.namespace ?? '',
                  name: ref.name,
                  group: ref.group ?? '',
                })
            : undefined
        }
      />
      <InClusterConsentDialog
        open={pendingRunPath !== null}
        cluster={inClusterCap?.cluster}
        clusterKey={inClusterCap?.clusterKey}
        namespace={inClusterCap?.namespace ?? namespace}
        requests={consentRequests}
        untestedCount={consentUntestedCount}
        maxProbes={inClusterCap?.maxProbes}
        onClose={() => setPendingRunPath(null)}
        onConfirm={confirmInClusterRun}
      />
    </div>
  )
}

// DiagnoseInlineSection is the drawer-mode glance: a passive TraceSummary, NOT the
// full panel. The full route matrix, active probes, per-route localization, path
// topology and the in-cluster test all live on the Reachability tab - reached via
// the "Open Reachability →" CTA, which deeplinks to ?tab=reachability and expands.
// The useTrace hook is gated on enabled so non-traceable kinds short-circuit.
function DiagnoseInlineSection({ kind, namespace, name, group, onOpenReachability }: { kind: string; namespace: string; name: string; group?: string; onOpenReachability: () => void }) {
  // Gate on (kind, group) so a CRD sharing a core kind name (Knative Service,
  // Istio Gateway) never enables the trace against the wrong (core) object.
  const enabled = isDiagnoseKind(kind, group)
  const { data: staticTrace } = useTrace(kind, namespace, name, enabled)
  if (!enabled || !staticTrace) return null
  // Wrap in Section so the surface matches the rest of the drawer (Ports /
  // Selector / Related Resources / Metadata) - chevron, title, divider.
  return (
    <Section title="Reachability · Network Path">
      <TraceSummary trace={staticTrace} onOpenReachability={onOpenReachability} />
    </Section>
  )
}

// Drawer mode: single chart + category tabs (compact for ~500px width).
// Full-screen mode: multi-chart grid so CPU + Memory + Network can be
// compared side-by-side without tab switching.
export function MetricsTabContent({
  kind,
  group,
  namespace,
  name,
  resource,
  relationships,
  onNavigateToResource,
  expanded,
  fill = true,
}: {
  kind: string
  group?: string
  namespace: string
  name: string
  resource: any
  relationships?: Relationships | null
  onNavigateToResource?: NavigateToResource
  expanded: boolean
  /** False when content follows, so the tab scrolls everything as one. */
  fill?: boolean
}) {
  const [params] = useSearchParams()
  const range = TIME_RANGES.find((option) => option.value === params.get('metricsRange'))?.value ?? '1h'
  const workload = { kind, group, namespace, name, relationships, onNavigateToResource }
  const { embedded = false } = useNavCustomization()
  const { charts, rightsizing, checking, configured, setup } = useDatadogWorkloadCharts(workload, range, embedded)
  if (configured) {
    const workloadTotals = (
      <DatadogWorkloadCharts charts={charts.data?.configured ? charts.data.charts : undefined}
        loading={charts.isLoading} error={charts.error} onRetry={() => void charts.refetch()} />
    )
    if (rightsizing) return (
      <div className={fill ? 'h-full overflow-auto' : undefined}>
        <PrometheusChartsGrid {...workload} resource={resource} workloadTotals={workloadTotals} fill={false} showRightsizing={false} />
        <div className="px-4 pb-4">{rightsizing}</div>
      </div>
    )
    return <PrometheusChartsGrid {...workload} resource={resource} workloadTotals={workloadTotals} fill={fill} />
  }
  if (checking) return <p role="status" className="p-4 text-sm text-theme-text-secondary">Loading workload metrics…</p>

  const setupHint = setup && <DatadogSetupHint owner={setup === 'owner'} />
  if (rightsizing || !expanded) {
    return (
      <div className={fill ? 'h-full overflow-auto' : undefined}>
        {setupHint}
        {expanded
          ? <PrometheusChartsGrid {...workload} resource={resource} fill={false} showRightsizing={false} />
          : <DrawerMetricsContent {...workload} resource={resource} />}
        <div className="px-4 pb-4 empty:hidden">{rightsizing ?? <RightsizingStrip {...workload} />}</div>
      </div>
    )
  }
  if (!fill) return <>{setupHint}<PrometheusChartsGrid {...workload} resource={resource} fill={false} /></>
  return (
    <div className="flex flex-col h-full">
      {setupHint}
      <div className="flex-1 min-h-0">
        <PrometheusChartsGrid {...workload} resource={resource} />
      </div>
    </div>
  )
}

function DrawerMetricsContent({
  kind,
  group,
  namespace,
  name,
  resource,
}: {
  kind: string
  group?: string
  namespace: string
  name: string
  resource: any
}) {
  const [chartRange, setChartRange] = useState<import('../../api/client').PrometheusTimeRange>('1h')
  const showRestartLane = isPrometheusSupported(kind) && kind !== 'Node'
  const navigate = useNavigate()

  return (
    <div className="flex flex-col">
      {(!group || group === 'apps') && ['Deployment', 'StatefulSet', 'DaemonSet'].includes(kind) && (
        <div className="px-4 pt-3">
          <button className="text-xs text-accent hover:underline" onClick={() => navigate(`${buildWorkloadPath({ kind, namespace, name })}?tab=metrics&metricsRange=${chartRange}`)}>
            Open request and resource dashboard →
          </button>
        </div>
      )}
      <div className="px-4 pt-3 empty:hidden">
        <WorkloadServingMetrics kind={kind} namespace={namespace} name={name} range={chartRange} resource={resource} />
      </div>
      <PrometheusCharts
        kind={kind}
        namespace={namespace}
        name={name}
        showEmptyState
        resource={resource}
        onTimeRangeChange={setChartRange}
      />
      {showRestartLane && (
        <div className="px-4 pb-4">
          <RestartEventLane kind={kind} namespace={namespace} name={name} range={chartRange} />
        </div>
      )}
    </div>
  )
}

// Read-only manifest view for an object in the workload's neighborhood (the
// YAML tab's object rail). Read-only by design — editing an arbitrary related
// object belongs on that resource's own page.
function RelatedResourceYaml({
  target,
}: {
  target: { kind: string; namespace: string; name: string; group?: string }
}) {
  const { data, isLoading, error } = useResource<any>(
    kindToPluralWithGroup(target.kind, target.group ?? ''),
    target.namespace,
    target.name,
    target.group,
  )
  const [copied, setCopied] = useState(false)
  const handleCopy = useCallback((text: string) => {
    navigator.clipboard.writeText(text)
    setCopied(true)
    setTimeout(() => setCopied(false), 1500)
  }, [])
  if (!data)
    return <FetchResult loading={isLoading} error={error as Error | null} className="h-32" />
  return (
    <EditableYamlView
      resource={{
        kind: kindToPluralWithGroup(target.kind, target.group ?? ''),
        namespace: target.namespace,
        name: target.name,
        group: target.group,
      }}
      data={data}
      onCopy={handleCopy}
      copied={copied}
      readOnly
    />
  )
}
