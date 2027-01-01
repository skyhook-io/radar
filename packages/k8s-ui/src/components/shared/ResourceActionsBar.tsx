import { isCoreNode } from '../resources/resource-utils'
import { getNodeLifecycle } from '../../utils/node-lifecycle'
import { resourceKey, resourceRefKey } from '../../utils/resource-refs'
import { useEffect, useLayoutEffect, useState, useRef, useId } from 'react'
import {
  RefreshCw,
  Terminal,
  FileText,
  Trash2,
  Play,
  Pause,
  Ban,
  AlertTriangle,
  Box,
  ChevronDown,
  History,
  GitCompare,
  FileCode2,
  X,
} from 'lucide-react'
import { clsx } from 'clsx'
import { RevisionDiffView } from './RevisionDiffView'
import { Tooltip } from '../ui/Tooltip'
import { ForceDeleteConfirmDialog, type CascadeDependent, type CascadeDetail } from '../ui/ForceDeleteConfirmDialog'
import { ConfirmDialog } from '../ui/ConfirmDialog'
import { AlertBanner } from '../ui/drawer-components'
import { DialogPortal } from '../ui/DialogPortal'
import type { AccessReason, CeilingNeed, DeleteAccess, GitOpsSyncWindowSummary, ImpersonationCapability, SelectedResource, WorkloadRevision } from '../../types'
import { accessReasonCopy, deniedAccessCopy, isRadarAccessReason, radarCapabilityCopy } from '../../utils/access-reason'
import type { RadarUpgradeRequirement } from '../../types/fetch-error'
import { displayKindName } from '../ui/drawer-components'
import { getDefaultContainerName, getDefaultLogContainerName, getExecContainerNames, getInitContainerNames, getLogContainerNames } from '../resources/resource-utils'
import { argoApplicationSyncOptions, argoComparedRevisionCurrent, isArgoAutoSyncEnabled, isArgoAutoSyncSwitchedOff, isArgoMultiSource, isArgoOperationInProgress } from '../resources/resource-utils-argo'
import { SyncOptionsDialog, type ArgoSyncOpts } from '../gitops/SyncOptionsDialog'
import { radarUpgradeNoteText } from '../ui/RadarUpgradeNote'
import { SetImageDialog, type SetImageOwnership } from './SetImageDialog'
import { DrainPlanDialog, DEFAULT_DRAIN_DIALOG_OPTIONS, type DrainDialogOptions, type DrainPlan } from './DrainPlanDialog'
import { ActionConfirmDialog } from './ActionConfirmDialog'
import { ReviewedActionContent, ReviewedActionDialog, useReviewedActionSession, type ReviewedActionStartConfig } from './ReviewedActionDialog'
import { WorkflowStopAction, type WorkflowStopStrategy } from './WorkflowStopDialog'
import { WorkflowTemplateSubmitDialog } from './WorkflowTemplateSubmitDialog'
import type { WorkflowTemplateSubmission } from '../../utils/workflow-template-submit'
import { Input } from '../ui/Input'
import { jobNameError, manualJobIndexRoom, suggestManualJobName } from '../../utils/job-name'
import type { WorkloadImageInventory, WorkloadImageUpdate } from '../../types/core'
import type { ResourceActionClientAdapter } from '../../types/resource-actions'
import { deriveResourceActionId, resolveReviewedActionMode } from '../../utils/resource-actions'
import { getGitOpsTool } from '../gitops/detail-helpers'
import { apiVersionToGroup } from '../../utils/navigation'
import { isApiGroup } from '../resources/resource-utils-cnpg'
import { parseGoDuration } from '../resources/resource-utils-rook'
import { FLUX_OPERATOR_GROUP, hasFluxOperatorActions, isFluxOperatorPaused } from '../resources/resource-utils-flux-operator'
import { isArgoRolloutResource } from '../../utils/workload-rollout'
import { isCoreBatchJob, supportsWorkloadLogAction } from '../../utils/api-resources'
import { formatRelativeAgeTime } from '../../utils/format'

// ============================================================================
// ACTIONS BAR - Interactive buttons that change based on resource kind
// ============================================================================

const FLUX_ACTION_KINDS = new Set(['gitrepositories', 'ocirepositories', 'helmrepositories', 'kustomizations', 'helmreleases', 'alerts'])

type ArgoSyncRequest = {
  namespace: string
  name: string
  applicationSyncOptions?: string[]
  isErrorShownInline?: () => boolean
} & Partial<ArgoSyncOpts>

// The capability key that gates writing each workload kind (restart, set
// image, pause, rollback).
const WORKLOAD_WRITE_KEYS: Record<string, string> = {
  deployments: 'workloadWrites.deployments',
  statefulsets: 'workloadWrites.statefulSets',
  daemonsets: 'workloadWrites.daemonSets',
  rollouts: 'workloadWrites.rollouts',
}

interface ResourceActionsBarProps {
  gitOpsActionDisabledReasons?: Record<string, string | undefined>
  resource: SelectedResource
  leadingActions?: React.ReactNode
  /** A control that switches what the drawer body shows, ahead of the object's actions. */
  viewSwitch?: React.ReactNode
  data: any
  onClose?: () => void
  hideLogs?: boolean
  /** Use denser trigger sizing (used in the narrow side drawer action bar). */
  compact?: boolean
  showYaml?: boolean
  onToggleYaml?: () => void

  /** When provided, renders a "Compare" button that opens the compare picker. */
  onCompareTo?: () => void

  /**
   * Host-supplied callback for cross-cluster compare. When set alongside
   * onCompareTo, the Compare button becomes a small dropdown offering both
   * scopes. When set alone, the button opens cross-cluster compare directly.
   * Only embedded hosts (Radar Hub) wire this; standalone Radar leaves it
   * undefined and the button stays single-cluster.
   */
  onCompareAcrossClusters?: () => void

  // Capabilities (injected by platform)
  canExec?: boolean
  /** Whether the node terminal can run; follows canExec when absent. */
  canOpenNodeTerminal?: boolean
  canViewLogs?: boolean
  canPortForward?: boolean

  // Dock actions (injected by platform)
  onOpenTerminal?: (params: { namespace: string; podName: string; podUID?: string; containerName: string; containers: string[] }) => void
  onOpenLogs?: (params: { namespace: string; podName: string; containers: string[]; containerName?: string; initContainers?: string[] }) => void
  replicaSetLogs?: boolean
  onOpenWorkloadLogs?: (params: { namespace: string; workloadKind: string; workloadName: string }) => void
  onCopyCommand?: (text: string, message: string, event: React.MouseEvent) => void

  podDebugAction?: React.ReactNode
  renderPodDebug?: (pod: any) => React.ReactNode
  podEvictAction?: React.ReactNode
  kueueWorkloadAction?: React.ReactNode
  /** An integration's own actions on this object, after the regular ones. */
  integrationActions?: React.ReactNode

  // Port forward render prop (injected by platform)
  renderPortForward?: (props: { type: 'pod' | 'service'; namespace: string; name: string; className?: string }) => React.ReactNode

  // Delete
  onDelete?: (params: { kind: string; group?: string; namespace: string; name: string; force: boolean }, callbacks?: { onSuccess?: () => void; onError?: (err: unknown) => void }) => void
  isDeleting?: boolean
  /** The caller's delete permission for this object; absent means unknown, and Delete stays enabled. */
  deleteAccess?: DeleteAccess
  /** Used for the reason copy when deleteAccess denies. */
  impersonation?: ImpersonationCapability
  /** Capabilities.reasons for this resource's namespace; a Radar-side reason disables the matching action with its copy. */
  capabilityReasons?: Record<string, AccessReason>
  /** Capabilities.needs for the same namespace, naming what the operator would grant. */
  capabilityNeeds?: Record<string, CeilingNeed>
  /** Per-action verdicts that override capabilityReasons, for a workload whose actions target more than itself (a Rollout's workloadRef). */
  workloadActionAccess?: Partial<Record<'setImage' | 'restart' | 'rollback', { allowed: boolean; reason?: AccessReason }>>
  cascadeDependents?: CascadeDependent[]
  cascadeLoading?: boolean
  onDeletePreviewOpenChange?: (open: boolean) => void
  cascadeDetail?: CascadeDetail
  cascadeRootResolved?: boolean
  cascadePreviewFailed?: boolean

  // Workload restart
  onRestart?: (params: { kind: string; namespace: string; name: string; uid?: string }, callbacks?: { onSuccess?: () => void; onError?: (err: unknown) => void }) => void
  isRestarting?: boolean
  /** Resource-action preview/execute bridge for covered workload & CronJob actions. */
  resourceActionAdapter?: ResourceActionClientAdapter

  // Deployment rollout pause. A host passes both callbacks only when the caller may patch Deployments.
  onPauseDeployment?: (params: { kind: string; namespace: string; name: string }) => void
  onResumeDeployment?: (params: { kind: string; namespace: string; name: string }) => void
  isPausingDeployment?: boolean
  isResumingDeployment?: boolean

  onLoadImages?: (params: { kind: string; namespace: string; name: string }) => Promise<WorkloadImageInventory>
  onSetImages?: (params: { kind: string; namespace: string; name: string; updates: WorkloadImageUpdate[] }) => Promise<unknown>
  isSettingImages?: boolean
  imageOwnership?: SetImageOwnership

  // Rollback
  revisions?: WorkloadRevision[]
  revisionsLoading?: boolean
  revisionsError?: Error | null
  onRollback?: (params: { kind: string; namespace: string; name: string; revision: number }, callbacks?: { onSuccess?: () => void; onError?: (err: unknown) => void }) => void
  isRollingBack?: boolean
  // A rolled-back Rollout re-enters its strategy: canary replays every step,
  // blueGreen parks the revision in preview. Absent when promote-full is denied.
  onRolloutPromoteFull?: (params: { namespace: string; name: string }) => void | Promise<unknown>

  // CronJob actions
  // May return a promise that settles with the request: the Job name dialog
  // then closes only once it resolves, and stays open with the name on failure.
  onTriggerCronJob?: (params: { namespace: string; name: string; jobName?: string }) => void | Promise<unknown>
  isTriggeringCronJob?: boolean
  // Set when the Radar accepts a Job name (cronJobTriggerJobName): Trigger
  // then opens a dialog to review it. Without it Trigger runs at once.
  cronJobTriggerDialog?: boolean
  onSuspendCronJob?: (params: { namespace: string; name: string }) => void
  isSuspendingCronJob?: boolean
  onResumeCronJob?: (params: { namespace: string; name: string }) => void
  isResumingCronJob?: boolean

  // Argo Workflow Stop / Terminate. A host passes the callback only when the
  // Radar serves the stop endpoint and the caller may patch Workflows, and
  // reports the outcome. The dialog closes when the promise resolves and stays
  // open with its choice when it rejects.
  onStopWorkflow?: (params: { namespace: string; name: string; uid: string; strategy: WorkflowStopStrategy }) => void | Promise<unknown>
  isStoppingWorkflow?: boolean
  // Set when the connected Radar predates the stop endpoint: Stop renders
  // disabled with the upgrade note instead.
  workflowStopUpgrade?: RadarUpgradeRequirement | null
  // Argo WorkflowTemplate Submit. A host passes the callback only when the
  // Radar serves the submit endpoint and the caller may create Workflows. The
  // dialog closes when the promise resolves and stays open with its values
  // when it rejects.
  onSubmitWorkflowTemplate?: (submission: WorkflowTemplateSubmission) => void | Promise<unknown>
  isSubmittingWorkflowTemplate?: boolean
  // Set when the connected Radar predates the submit endpoint: Submit renders
  // disabled with the upgrade note instead.
  workflowTemplateSubmitUpgrade?: RadarUpgradeRequirement | null

  // Flux actions
  onFluxReconcile?: (params: { kind: string; namespace: string; name: string }) => void
  isFluxReconciling?: boolean
  onFluxSyncWithSource?: (params: { kind: string; namespace: string; name: string }) => void
  isFluxSyncing?: boolean
  onFluxSuspend?: (params: { kind: string; namespace: string; name: string }) => void
  isFluxSuspending?: boolean
  onFluxResume?: (params: { kind: string; namespace: string; name: string }) => void
  isFluxResuming?: boolean

  // Argo actions
  // May return a promise that settles with the request: the options dialog
  // then stays open, with its choices, when it rejects.
  onArgoSync?: (params: ArgoSyncRequest) => void | Promise<unknown>
  isArgoSyncing?: boolean
  // Set when onArgoSync forwards the options in its params: Sync then opens
  // the options dialog. Without it Sync syncs at once with the Application's
  // own options. pinsComparedRevision: the Radar pins an omitted revision
  // (argoSyncInheritance).
  argoSyncDialog?: {
    pinsComparedRevision: boolean
    syncWindow?: GitOpsSyncWindowSummary | null
    syncWindowState?: 'loading' | 'unknown' | 'ready'
    onOpenChange?: (open: boolean) => void
  }
  onArgoRefresh?: (params: { namespace: string; name: string; hard: boolean }) => void
  isArgoRefreshing?: boolean
  onArgoSuspend?: (params: { namespace: string; name: string }) => void
  isArgoSuspending?: boolean
  onArgoResume?: (params: { namespace: string; name: string }) => void
  isArgoResuming?: boolean
  // Set when the connected Radar is too old to turn auto-sync back on for an
  // Application with automated.enabled: false; Enable Auto-Sync renders disabled.
  argoResumeUpgrade?: RadarUpgradeRequirement | null
  argoResumeBlockedReason?: string

  // Node debug shell
  onOpenNodeTerminal?: (params: { nodeName: string }) => void

  // Node operations (cordon/uncordon/drain)
  canNodeWrite?: boolean
  onCordonNode?: (params: { name: string }) => void
  isCordoningNode?: boolean
  onUncordonNode?: (params: { name: string }) => void
  isUncordoningNode?: boolean
  onDrainNode?: (params: { name: string; options?: { deleteEmptyDirData?: boolean; force?: boolean } }) => void
  isDrainingNode?: boolean
  // Read-only drain plan (POST /nodes/{name}/drain-plan). When the host provides
  // onPlanDrain, the drain dialog shows the plan before enabling the destructive action.
  onPlanDrain?: (params: { name: string; options: DrainDialogOptions }) => void
  onPlanDrainReset?: () => void   // forget the last plan when the dialog closes, so a re-open never shows a stale one
  drainPlan?: DrainPlan | null
  isPlanningDrain?: boolean
  drainPlanError?: string | null
  // The connected Radar predates the drain-plan endpoint (a newer frontend
  // against an older Radar). The dialog falls back to the plan-less
  // acknowledgement-only mode instead of keeping Drain disabled on a dead
  // request, and names the Radar version that serves plans so the user knows a
  // preview exists.
  drainPlanUpgrade?: RadarUpgradeRequirement | null
}

export function ResourceActionsBar({
  resource, data, leadingActions, viewSwitch, onClose, hideLogs, compact, showYaml, onToggleYaml,
  onCompareTo,
  onCompareAcrossClusters,
  canExec, canOpenNodeTerminal, canViewLogs, canPortForward,
  onOpenTerminal, onOpenLogs: openLogs, onOpenWorkloadLogs: openWorkloadLogs, replicaSetLogs, onCopyCommand,
  renderPortForward,
  onDelete, isDeleting, deleteAccess, impersonation, capabilityReasons, capabilityNeeds, workloadActionAccess, onDeletePreviewOpenChange, cascadeDetail, cascadeDependents, cascadeLoading, cascadeRootResolved, cascadePreviewFailed,
  onRestart, isRestarting, resourceActionAdapter,
  onPauseDeployment, onResumeDeployment, isPausingDeployment, isResumingDeployment,
  onLoadImages, onSetImages, isSettingImages, imageOwnership,
  revisions: revisionsList, revisionsLoading, revisionsError, onRollback, isRollingBack,
  onRolloutPromoteFull,
  onTriggerCronJob, isTriggeringCronJob, cronJobTriggerDialog,
  onSuspendCronJob, isSuspendingCronJob,
  onResumeCronJob, isResumingCronJob,
  onSubmitWorkflowTemplate, isSubmittingWorkflowTemplate, workflowTemplateSubmitUpgrade,
  gitOpsActionDisabledReasons,
  onStopWorkflow, isStoppingWorkflow, workflowStopUpgrade,
  onFluxReconcile, isFluxReconciling,
  onFluxSyncWithSource, isFluxSyncing,
  onFluxSuspend, isFluxSuspending,
  onFluxResume, isFluxResuming,
  onArgoSync, isArgoSyncing, argoSyncDialog,
  onArgoRefresh, isArgoRefreshing,
  onArgoSuspend, isArgoSuspending,
  onArgoResume, isArgoResuming, argoResumeUpgrade, argoResumeBlockedReason,
  onOpenNodeTerminal,
  canNodeWrite,
  onCordonNode, isCordoningNode,
  onUncordonNode, isUncordoningNode,
  onDrainNode, isDrainingNode,
  onPlanDrain, onPlanDrainReset, drainPlan, isPlanningDrain, drainPlanError, drainPlanUpgrade,
  renderPodDebug, podDebugAction, podEvictAction, kueueWorkloadAction, integrationActions,
}: ResourceActionsBarProps) {
  const kind = resource.kind.toLowerCase()
  const dataGroup = apiVersionToGroup(data?.apiVersion)
  const isFluxAction = (FLUX_ACTION_KINDS.has(kind) && getGitOpsTool(kind, dataGroup) === 'flux') || hasFluxOperatorActions(kind, dataGroup)
  const coreBatchJob = isCoreBatchJob(kind, resource.group)
  const supportsWorkloadActions = ['deployments', 'statefulsets', 'daemonsets'].includes(kind) ||
    (kind === 'rollouts' && isArgoRolloutResource(data))
  const canOpenWorkloadLogs = Boolean(
    canViewLogs &&
    !hideLogs &&
    openWorkloadLogs &&
    supportsWorkloadLogAction(kind, resource.group || apiVersionToGroup(data?.apiVersion), replicaSetLogs)
  )

  // Delete confirmation state
  const [showDeleteConfirm, setShowDeleteConfirm] = useState(false)
  const deleteDeniedCopy = deniedAccessCopy(deleteAccess?.delete, impersonation)
  // Force delete patches finalizers away only when there are some; without
  // them it is a plain delete, so delete access is enough.
  const forceNeedsPatch = (data?.metadata?.finalizers?.length ?? 0) > 0
  const forceDeleteDeniedCopy = deniedAccessCopy(forceNeedsPatch ? deleteAccess?.forceDelete : deleteAccess?.delete, impersonation)
  const deleteMounted = useRef(true)
  useEffect(() => {
    deleteMounted.current = true
    return () => { deleteMounted.current = false }
  }, [])
  const resourceTarget = { key: resourceRefKey(resource), uid: data?.metadata?.uid }
  const currentDeleteTarget = useRef(resourceTarget)
  currentDeleteTarget.current = resourceTarget
  useEffect(() => { onDeletePreviewOpenChange?.(showDeleteConfirm) }, [showDeleteConfirm, onDeletePreviewOpenChange])

  // Node operation confirmation state
  const [showCordonConfirm, setShowCordonConfirm] = useState(false)
  const [showDrainConfirm, setShowDrainConfirm] = useState(false)
  const [drainOptions, setDrainOptions] = useState<DrainDialogOptions>(DEFAULT_DRAIN_DIALOG_OPTIONS)

  // A backend without the plan endpoint stays unsupported for as long as the dialog is
  // open: the host reports it through a mutation error, which the next request clears,
  // so without latching every option change would refire a request known to 404 and
  // bounce the dialog out of its fallback mode.
  const [planUpgrade, setPlanUpgrade] = useState<RadarUpgradeRequirement | null>(null)
  useEffect(() => {
    if (drainPlanUpgrade) setPlanUpgrade(drainPlanUpgrade)
  }, [drainPlanUpgrade])
  useEffect(() => {
    if (!showDrainConfirm) setPlanUpgrade(null)
  }, [showDrainConfirm])
  const planUnsupported = planUpgrade !== null
  const planSupported = Boolean(onPlanDrain) && !planUnsupported

  // Fetch (and refetch on option changes) the read-only plan while the drain dialog is open.
  useEffect(() => {
    if (showDrainConfirm && onPlanDrain && !planUnsupported) {
      onPlanDrain({ name: resource.name, options: drainOptions })
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [showDrainConfirm, drainOptions.force, drainOptions.deleteEmptyDirData, resource.name, planUnsupported])

  // Rollback dialog state
  const [showRevisions, setShowRevisions] = useState(false)
  const [showSetImage, setShowSetImage] = useState(false)
  const [triggerDraft, setTriggerDraft] = useState<{ target: typeof resourceTarget; jobName: string } | null>(null)
  const [triggerPending, setTriggerPending] = useState(false)
  const triggerJobNameId = useId()
  const canNameTrigger = kind === 'cronjobs' && Boolean(onTriggerCronJob && cronJobTriggerDialog)
  if (triggerDraft && (!canNameTrigger || triggerDraft.target.key !== resourceTarget.key || triggerDraft.target.uid !== resourceTarget.uid)) {
    setTriggerDraft(null)
  }
  const cronJobIndexRoom = manualJobIndexRoom(data?.spec?.jobTemplate?.spec)
  const trimmedTriggerJobName = triggerDraft?.jobName.trim() ?? ''
  const triggerJobNameError = triggerDraft ? jobNameError(trimmedTriggerJobName, cronJobIndexRoom) : null
  const confirmTrigger = () => {
    if (!triggerDraft || !onTriggerCronJob || triggerJobNameError || triggerPending) return
    setTriggerPending(true)
    // A rejection keeps the dialog; the host's mutation meta reports the error.
    Promise.resolve(onTriggerCronJob({ namespace: resource.namespace, name: resource.name, jobName: trimmedTriggerJobName }))
      .then(() => setTriggerDraft(null), () => {})
      .finally(() => setTriggerPending(false))
  }
  // The dialog reviews the template as it was when opened, and closes if the
  // page moves to another object.
  const isWorkflowTemplate = kind === 'workflowtemplates' && (resource.group || apiVersionToGroup(data?.apiVersion)) === 'argoproj.io'
  const [submitDraft, setSubmitDraft] = useState<{ target: typeof resourceTarget; template: any; opening: number } | null>(null)
  const [submitOpen, setSubmitOpen] = useState(false)
  const [submitPending, setSubmitPending] = useState(false)
  if (submitOpen && !submitPending && (!onSubmitWorkflowTemplate || !submitDraft || submitDraft.target.key !== resourceTarget.key || submitDraft.target.uid !== resourceTarget.uid)) {
    setSubmitOpen(false)
  }
  const confirmSubmit = (submission: WorkflowTemplateSubmission) => {
    if (!onSubmitWorkflowTemplate || submitPending) return Promise.resolve()
    setSubmitPending(true)
    return Promise.resolve(onSubmitWorkflowTemplate(submission))
      .then(() => setSubmitOpen(false))
      .finally(() => setSubmitPending(false))
  }
  const isRollbackKind = ['deployments', 'statefulsets', 'daemonsets', 'rollouts'].includes(kind)
  const hasMultipleRevisions = (revisionsList?.length ?? 0) > 1

  const resolvedActionGroup =
    resource.group !== undefined && resource.group !== ''
      ? resource.group
      : data?.apiVersion
        ? apiVersionToGroup(data.apiVersion)
        : resource.group

  const actionIdentity = `${resourceTarget.key}/${resourceTarget.uid ?? ''}`
  const reviewedAction = useReviewedActionSession(resourceActionAdapter, actionIdentity, resourceTarget.key)

  const startReviewedAction = (
    config: Omit<ReviewedActionStartConfig, 'identity' | 'kind' | 'namespace' | 'name' | 'uid'>,
  ) => {
    reviewedAction.start({
      ...config,
      identity: actionIdentity,
      kind: resource.kind,
      namespace: resource.namespace,
      name: resource.name,
      uid: data?.metadata?.uid as string | undefined,
    })
  }

  const actionIdFor = (verb: 'restart' | 'pause' | 'resume' | 'trigger' | 'suspend') =>
    deriveResourceActionId({
      kind: resource.kind,
      group: resolvedActionGroup,
      apiVersion: data?.apiVersion,
      verb,
    })

  const restartActionId = actionIdFor('restart')
  const restartMode = resolveReviewedActionMode(resourceActionAdapter, restartActionId)
  const restartUnknown = restartMode === 'unknown'
  const radarBlocked = (key: string | undefined) =>
    key ? radarCapabilityCopy({ reasons: capabilityReasons, needs: capabilityNeeds, impersonation }, key) : undefined
  const workloadWriteBlocked = radarBlocked(WORKLOAD_WRITE_KEYS[kind])
  const workloadActionBlocked = (action: 'setImage' | 'restart' | 'rollback') => {
    const verdict = workloadActionAccess?.[action]
    if (verdict?.allowed) return undefined
    const reason = verdict?.reason
    return (isRadarAccessReason(reason) ? accessReasonCopy(reason, impersonation) : undefined) ?? workloadWriteBlocked
  }
  const setImageBlocked = workloadActionBlocked('setImage')
  const restartBlocked = workloadActionBlocked('restart')
  const rollbackBlocked = workloadActionBlocked('rollback')
  const cronTriggerBlocked = kind === 'cronjobs' ? radarBlocked('workloadWrites.createJobs') : undefined
  const cronSuspendBlocked = kind === 'cronjobs' ? radarBlocked('workloadWrites.cronJobs') : undefined
  const submitBlocked = isWorkflowTemplate ? radarBlocked('workloadWrites.createWorkflows') : undefined
  const blockedLabel = (action: string, reason: string | undefined) => reason ? `Can't ${action}: ${reason}` : undefined
  const pauseActionId = actionIdFor('pause')
  const resumeActionId = actionIdFor('resume')
  const deploymentPaused = data?.spec?.paused === true
  const deploymentPauseActionId = deploymentPaused ? resumeActionId : pauseActionId
  const deploymentPauseMode = resolveReviewedActionMode(resourceActionAdapter, deploymentPauseActionId)
  const deploymentPauseUnknown = deploymentPauseMode === 'unknown'
  const cronTriggerActionId = actionIdFor('trigger')
  const cronSuspendActionId = actionIdFor('suspend')
  const cronTriggerMode = resolveReviewedActionMode(resourceActionAdapter, cronTriggerActionId)
  const cronTriggerUnknown = cronTriggerMode === 'unknown'
  const cronResumeMode = resolveReviewedActionMode(resourceActionAdapter, resumeActionId)
  const cronResumeUnknown = cronResumeMode === 'unknown'
  const cronSuspendMode = resolveReviewedActionMode(resourceActionAdapter, cronSuspendActionId)
  const cronSuspendUnknown = cronSuspendMode === 'unknown'
  const supportUnknownReason = resourceActionAdapter?.blockedReason ?? "Checking this cluster's Radar…"
  const supportUnknownId = useId()

  const effectiveRestarting = Boolean(isRestarting || reviewedAction.isBusy('restart'))
  const effectivePausingDeployment = Boolean(isPausingDeployment || reviewedAction.isBusy('pause'))
  const effectiveResumingDeployment = Boolean(isResumingDeployment || reviewedAction.isBusy('resume'))
  const effectiveTriggeringCronJob = Boolean(isTriggeringCronJob || triggerPending || reviewedAction.isBusy('trigger'))
  const effectiveSuspendingCronJob = Boolean(isSuspendingCronJob || reviewedAction.isBusy('suspend'))
  const effectiveResumingCronJob = Boolean(isResumingCronJob || reviewedAction.isBusy('cronjob-resume'))

  function handleDeleteConfirm(force: boolean) {
    const target = currentDeleteTarget.current
    setShowDeleteConfirm(false)
    onDelete?.(
      { kind: resource.kind, group: resource.group, namespace: resource.namespace, name: resource.name, force },
      {
        onSuccess: () => {
          if (deleteMounted.current && currentDeleteTarget.current.key === target.key && currentDeleteTarget.current.uid === target.uid) onClose?.()
        },
      }
    )
  }

  const nodeLifecycle = kind === 'nodes' && isCoreNode(data) ? getNodeLifecycle(data) : undefined
  const isRunning = kind === 'pods' ? data?.status?.phase === 'Running' : true
  const containers = data?.spec?.containers?.map((c: any) => c.name) || []
  const logContainers = getLogContainerNames(data)
  const initContainers = getInitContainerNames(data)

  const handleOpenTerminal = () => {
    if (resource.namespace && resource.name && containers.length > 0) {
      onOpenTerminal?.({
        podUID: data?.metadata?.uid,
        namespace: resource.namespace,
        podName: resource.name,
        containerName: getDefaultContainerName(data) || containers[0],
        containers: getExecContainerNames(data),
      })
    }
  }

  const handleOpenLogs = (containerName?: string) => {
    if (resource.namespace && resource.name && logContainers.length > 0) {
      openLogs?.({
        namespace: resource.namespace,
        podName: resource.name,
        containers: logContainers,
        containerName: containerName || getDefaultLogContainerName(data),
        initContainers,
      })
    }
  }

  const [showLogsMenu, setShowLogsMenu] = useState(false)
  const logsMenuTimeout = useRef<ReturnType<typeof setTimeout> | null>(null)

  const [showCompareMenu, setShowCompareMenu] = useState(false)
  const compareMenuTimeout = useRef<ReturnType<typeof setTimeout> | null>(null)
  const handleCompareMouseEnter = () => {
    if (compareMenuTimeout.current) clearTimeout(compareMenuTimeout.current)
    if (onCompareTo && onCompareAcrossClusters) setShowCompareMenu(true)
  }
  const handleCompareMouseLeave = () => {
    compareMenuTimeout.current = setTimeout(() => setShowCompareMenu(false), 150)
  }

  const handleLogsMouseEnter = () => {
    if (logsMenuTimeout.current) clearTimeout(logsMenuTimeout.current)
    if (logContainers.length > 1) setShowLogsMenu(true)
  }
  const handleLogsMouseLeave = () => {
    logsMenuTimeout.current = setTimeout(() => setShowLogsMenu(false), 150)
  }

  const portForwardClassName = compact
    ? '!px-2 !py-1 !text-[11px] !rounded-md'
    : '!px-3 !py-1.5 !text-xs'

  return (
    <div className={clsx(
      'flex items-center flex-wrap',
      compact
        ? 'gap-1 px-4 py-1.5 [&>[data-action-group]>button]:!px-2 [&>[data-action-group]>button]:!py-1 [&>[data-action-group]>button]:!text-[11px] [&>[data-action-group]>button]:!rounded-md [&>[data-action-group]>span>button]:!px-2 [&>[data-action-group]>span>button]:!py-1 [&>[data-action-group]>span>button]:!text-[11px] [&>[data-action-group]>span>button]:!rounded-md [&>[data-action-group]>div>button]:!px-2 [&>[data-action-group]>div>button]:!py-1 [&>[data-action-group]>div>button]:!text-[11px] [&>[data-action-group]>div>button]:!rounded-md [&>[data-action-group]>div>span>button]:!px-2 [&>[data-action-group]>div>span>button]:!py-1 [&>[data-action-group]>div>span>button]:!text-[11px] [&>[data-action-group]>div>span>button]:!rounded-md'
        : 'gap-1.5 px-4 py-2',
    )}>
      {viewSwitch}
      <div className="flex min-w-0 flex-wrap items-center gap-1.5 empty:hidden" data-action-group="object">
      {leadingActions}
      {/* Kind-specific actions (left) */}
      {kind === 'pods' && (
        <>
          {isRunning && canExec && onOpenTerminal && (
            <button
              onClick={handleOpenTerminal}
              className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand rounded-lg"
            >
              <Terminal className="w-3.5 h-3.5" />
              Terminal
            </button>
          )}
          {podDebugAction ?? (isRunning && canExec && data?.apiVersion === 'v1' && data?.kind === 'Pod' && !data.metadata?.deletionTimestamp && renderPodDebug?.(data))}
          {canViewLogs && !hideLogs && openLogs && (
            <div
              className="relative"
              onMouseEnter={handleLogsMouseEnter}
              onMouseLeave={handleLogsMouseLeave}
            >
              <button
                onClick={() => handleOpenLogs()}
                className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand-muted rounded-lg"
              >
                <FileText className="w-3.5 h-3.5" />
                Logs
                {logContainers.length > 1 && <ChevronDown className="w-3 h-3 ml-0.5" />}
              </button>
              {showLogsMenu && logContainers.length > 1 && (
                <div className="absolute top-full left-0 mt-1 min-w-[160px] py-1 bg-theme-raised border border-theme-border rounded-lg shadow-lg z-50">
                  {logContainers.map((container: string) => (
                    <button
                      key={container}
                      onClick={() => {
                        handleOpenLogs(container)
                        setShowLogsMenu(false)
                      }}
                      className="flex items-center gap-2 w-full px-3 py-1.5 text-xs text-theme-text-primary hover:bg-theme-hover transition-colors text-left"
                    >
                      <Box className="w-3 h-3 text-theme-text-tertiary shrink-0" />
                      <span className="truncate">{container}</span>
                      {initContainers.includes(container) && <span className="ml-auto shrink-0 text-theme-text-tertiary">init</span>}
                    </button>
                  ))}
                </div>
              )}
            </div>
          )}
          {isRunning && canPortForward && resource.namespace && resource.name && renderPortForward && (
            renderPortForward({
              type: 'pod',
              namespace: resource.namespace,
              name: resource.name,
              className: portForwardClassName,
            })
          )}
          {podEvictAction}
        </>
      )}

      {/* Node actions */}
      {kind === 'nodes' && isCoreNode(data) && (
        <>
          {(canOpenNodeTerminal ?? canExec) && onOpenNodeTerminal && (
            <button
              onClick={() => onOpenNodeTerminal({ nodeName: resource.name })}
              className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand-muted rounded-lg"
            >
              <Terminal className="w-3.5 h-3.5" />
              Debug Shell
            </button>
          )}

          {canNodeWrite && (!nodeLifecycle?.removing || nodeLifecycle.pending) && (
            <>
              {data?.spec?.unschedulable ? (
                onUncordonNode && (
                  <button
                    onClick={() => onUncordonNode({ name: resource.name })}
                    disabled={isUncordoningNode || isDrainingNode}
                    className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium text-white bg-emerald-600 hover:bg-emerald-700 rounded-lg transition-colors disabled:opacity-50"
                  >
                    <Play className={`w-3.5 h-3.5 ${isUncordoningNode ? 'animate-pulse' : ''}`} />
                    {isUncordoningNode ? 'Uncordoning...' : 'Uncordon'}
                  </button>
                )
              ) : (
                onCordonNode && (
                  <button
                    onClick={() => setShowCordonConfirm(true)}
                    disabled={isCordoningNode}
                    className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium text-white bg-amber-600 hover:bg-amber-700 rounded-lg transition-colors disabled:opacity-50"
                  >
                    <Ban className={`w-3.5 h-3.5 ${isCordoningNode ? 'animate-pulse' : ''}`} />
                    {isCordoningNode ? 'Cordoning...' : 'Cordon'}
                  </button>
                )
              )}

              {onDrainNode && (
                <button
                  onClick={() => setShowDrainConfirm(true)}
                  disabled={isDrainingNode}
                  className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium text-white bg-red-600 hover:bg-red-700 rounded-lg transition-colors disabled:opacity-50"
                >
                  <AlertTriangle className={`w-3.5 h-3.5 ${isDrainingNode ? 'animate-pulse' : ''}`} />
                  {isDrainingNode ? 'Draining...' : 'Drain'}
                </button>
              )}
            </>
          )}
        </>
      )}

      {/* Service actions */}
      {kind === 'services' && data?.apiVersion === 'v1' && canPortForward && resource.namespace && resource.name && renderPortForward && (
        renderPortForward({
          type: 'service',
          namespace: resource.namespace,
          name: resource.name,
          className: portForwardClassName,
        })
      )}

      {/* Workload actions - restart, rollback, and logs */}
      {supportsWorkloadActions && (
        <>
          {onLoadImages && onSetImages && !data?.metadata?.deletionTimestamp && (
            <Tooltip content={setImageBlocked} disabled={!setImageBlocked} delay={150}>
              <button
                onClick={() => setShowSetImage(true)}
                disabled={!!setImageBlocked}
                aria-label={blockedLabel('set image', setImageBlocked)}
                className="flex items-center gap-1.5 px-2 py-1.5 text-xs font-medium btn-brand-muted rounded-lg disabled:opacity-50 disabled:cursor-not-allowed"
              >
                <Box className="w-3.5 h-3.5" />
                Set image
              </button>
            </Tooltip>
          )}
          {onRestart && (
            <>
              <Tooltip content={restartBlocked ?? supportUnknownReason} disabled={!restartUnknown && !restartBlocked} delay={150}>
                <button
                  onClick={() => {
                    if (restartUnknown || restartBlocked) return
                    if (restartMode === 'd4' && restartActionId) {
                      const subjectKind = displayKindName(resource.kind, data?.kind)
                      startReviewedAction({
                        slot: 'restart',
                        actionId: restartActionId,
                        subjectKind,
                        title: `Restart ${resource.name}`,
                        fallbackEffect: `Triggers a rolling restart of ${subjectKind} ${resource.namespace}/${resource.name}.`,
                        confirmLabel: 'Restart',
                        pendingLabel: 'Restarting...',
                      })
                      return
                    }
                    onRestart({
                      kind: resource.kind,
                      namespace: resource.namespace,
                      name: resource.name,
                      uid: data?.metadata?.uid,
                    })
                  }}
                  disabled={effectiveRestarting || restartUnknown || !!restartBlocked}
                  aria-label={blockedLabel('restart', restartBlocked)}
                  aria-busy={effectiveRestarting}
                  aria-describedby={restartUnknown ? supportUnknownId : undefined}
                  className="flex items-center gap-1.5 px-2 py-1.5 text-xs font-medium btn-brand-muted rounded-lg disabled:opacity-50 disabled:cursor-not-allowed"
                >
                  <RefreshCw className={`w-3.5 h-3.5 ${effectiveRestarting ? 'animate-spin' : ''}`} />
                  Restart
                </button>
              </Tooltip>
              <span className="sr-only" aria-live="polite">
                {effectiveRestarting ? 'Restarting workload' : ''}
              </span>
            </>
          )}
          {onPauseDeployment && onResumeDeployment && kind === 'deployments' && isApiGroup(data?.apiVersion, 'apps') && !data?.metadata?.deletionTimestamp && (
            <DeploymentPauseButton
              paused={deploymentPaused}
              busy={effectivePausingDeployment || effectiveResumingDeployment}
              disabledReason={deploymentPauseUnknown ? supportUnknownReason : workloadWriteBlocked}
              disabledReasonId={deploymentPauseUnknown ? supportUnknownId : undefined}
              onClick={() => {
                if (deploymentPauseUnknown || workloadWriteBlocked) return
                if (deploymentPauseMode === 'd4' && deploymentPauseActionId) {
                  startReviewedAction({
                    slot: deploymentPaused ? 'resume' : 'pause',
                    actionId: deploymentPauseActionId,
                    subjectKind: 'Deployment',
                    title: deploymentPaused ? `Resume rollout for ${resource.name}` : `Pause rollout for ${resource.name}`,
                    fallbackEffect: deploymentPaused
                      ? 'Resumes the Deployment rollout so held pod template changes take effect.'
                      : 'Pauses the Deployment rollout so pod template changes are held until resumed.',
                    confirmLabel: deploymentPaused ? 'Resume rollout' : 'Pause rollout',
                    autoExecuteIfClean: true,
                  })
                  return
                }
                const target = { kind: resource.kind, namespace: resource.namespace, name: resource.name }
                if (deploymentPaused) onResumeDeployment(target)
                else onPauseDeployment(target)
              }}
            />
          )}
          {isRollbackKind && onRollback && (
            <Tooltip content={rollbackBlocked ?? (hasMultipleRevisions ? 'View revision history and rollback' : 'Only one revision exists')} delay={150}>
              <button
                onClick={() => setShowRevisions(true)}
                disabled={!hasMultipleRevisions || !!rollbackBlocked}
                aria-label={blockedLabel('roll back', rollbackBlocked)}
                className={clsx(
                  "flex items-center gap-1.5 px-2 py-1.5 text-xs font-medium rounded-lg transition-colors",
                  hasMultipleRevisions && !rollbackBlocked
                    ? "text-white bg-amber-600 hover:bg-amber-700"
                    : "text-theme-text-disabled bg-theme-elevated"
                )}
              >
                <History className="w-3.5 h-3.5" />
                Rollback
              </button>
            </Tooltip>
          )}
        </>
      )}

      {isWorkflowTemplate && (onSubmitWorkflowTemplate ? (
        <Tooltip content={submitBlocked ?? 'Start a run of this template'} delay={150}>
          <button
            onClick={() => {
              setSubmitDraft({ target: resourceTarget, template: data, opening: (submitDraft?.opening ?? 0) + 1 })
              setSubmitOpen(true)
            }}
            disabled={isSubmittingWorkflowTemplate || submitPending || !data || !!submitBlocked}
            aria-label={blockedLabel('submit', submitBlocked)}
            aria-busy={isSubmittingWorkflowTemplate || submitPending}
            className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand rounded-lg"
          >
            <Play className={`w-3.5 h-3.5 ${isSubmittingWorkflowTemplate || submitPending ? 'animate-pulse' : ''}`} />
            Submit…
          </button>
        </Tooltip>
      ) : workflowTemplateSubmitUpgrade && (
        <Tooltip content={radarUpgradeNoteText(workflowTemplateSubmitUpgrade)} delay={150}>
          <button disabled className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand rounded-lg disabled:cursor-not-allowed disabled:opacity-50">
            <Play className="w-3.5 h-3.5" />
            Submit…
          </button>
        </Tooltip>
      ))}

      {/* CronJob actions */}
      {kind === 'cronjobs' && (
        <>
          {onTriggerCronJob && (
            <Tooltip content={cronTriggerBlocked ?? supportUnknownReason} disabled={!cronTriggerUnknown && !cronTriggerBlocked} delay={150}>
              <button
                onClick={() => {
                  if (cronTriggerUnknown || cronTriggerBlocked) return
                  if (cronTriggerMode === 'd4' && cronTriggerActionId) {
                    startReviewedAction({
                      slot: 'trigger',
                      actionId: cronTriggerActionId,
                      subjectKind: 'CronJob',
                      title: 'Trigger CronJob',
                      fallbackEffect: "Creates a Job from the CronJob's template now, outside its schedule.",
                      confirmLabel: 'Trigger',
                      autoExecuteIfClean: false,
                    })
                    return
                  }
                  if (canNameTrigger) {
                    setTriggerDraft({ target: resourceTarget, jobName: suggestManualJobName(resource.name, cronJobIndexRoom) })
                  } else {
                    void Promise.resolve(onTriggerCronJob({ namespace: resource.namespace, name: resource.name })).catch(() => {})
                  }
                }}
                disabled={effectiveTriggeringCronJob || cronTriggerUnknown || !!cronTriggerBlocked}
                aria-label={blockedLabel('trigger', cronTriggerBlocked)}
                aria-describedby={cronTriggerUnknown ? supportUnknownId : undefined}
                className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand rounded-lg disabled:opacity-50 disabled:cursor-not-allowed"
              >
                <Play className={`w-3.5 h-3.5 ${effectiveTriggeringCronJob ? 'animate-pulse' : ''}`} />
                {effectiveTriggeringCronJob ? 'Triggering...' : 'Trigger'}
              </button>
            </Tooltip>
          )}
          {data?.spec?.suspend ? (
            onResumeCronJob && (
              <Tooltip content={cronSuspendBlocked ?? supportUnknownReason} disabled={!cronResumeUnknown && !cronSuspendBlocked} delay={150}>
                <button
                  onClick={() => {
                    if (cronResumeUnknown || cronSuspendBlocked) return
                    if (cronResumeMode === 'd4' && resumeActionId) {
                      startReviewedAction({
                        slot: 'cronjob-resume',
                        actionId: resumeActionId,
                        subjectKind: 'CronJob',
                        title: `Resume ${resource.name}`,
                        fallbackEffect: 'Resumes scheduled runs for this CronJob.',
                        confirmLabel: 'Resume',
                        autoExecuteIfClean: true,
                      })
                      return
                    }
                    onResumeCronJob({
                      namespace: resource.namespace,
                      name: resource.name,
                    })
                  }}
                  disabled={effectiveResumingCronJob || cronResumeUnknown || !!cronSuspendBlocked}
                  aria-label={blockedLabel('resume', cronSuspendBlocked)}
                  aria-describedby={cronResumeUnknown ? supportUnknownId : undefined}
                  className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium text-white bg-green-600 hover:bg-green-700 rounded-lg transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
                >
                  <Play className="w-3.5 h-3.5" />
                  {effectiveResumingCronJob ? 'Resuming...' : 'Resume'}
                </button>
              </Tooltip>
            )
          ) : (
            onSuspendCronJob && (
              <Tooltip content={cronSuspendBlocked ?? supportUnknownReason} disabled={!cronSuspendUnknown && !cronSuspendBlocked} delay={150}>
                <button
                  onClick={() => {
                    if (cronSuspendUnknown || cronSuspendBlocked) return
                    if (cronSuspendMode === 'd4' && cronSuspendActionId) {
                      startReviewedAction({
                        slot: 'suspend',
                        actionId: cronSuspendActionId,
                        subjectKind: 'CronJob',
                        title: `Suspend ${resource.name}`,
                        fallbackEffect: 'Suspends future scheduled runs for this CronJob until resumed.',
                        confirmLabel: 'Suspend',
                        autoExecuteIfClean: true,
                      })
                      return
                    }
                    onSuspendCronJob({
                      namespace: resource.namespace,
                      name: resource.name,
                    })
                  }}
                  disabled={effectiveSuspendingCronJob || cronSuspendUnknown || !!cronSuspendBlocked}
                  aria-label={blockedLabel('suspend', cronSuspendBlocked)}
                  aria-describedby={cronSuspendUnknown ? supportUnknownId : undefined}
                  className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand-muted rounded-lg disabled:opacity-50 disabled:cursor-not-allowed"
                >
                  <Pause className="w-3.5 h-3.5" />
                  {effectiveSuspendingCronJob ? 'Suspending...' : 'Suspend'}
                </button>
              </Tooltip>
            )
          )}
        </>
      )}

      {/* FluxCD actions */}
      {isFluxAction && (
        <FluxActions
          disabledReasons={gitOpsActionDisabledReasons}
          resource={resource}
          data={data}
          onReconcile={onFluxReconcile}
          isReconciling={isFluxReconciling}
          onSyncWithSource={onFluxSyncWithSource}
          isSyncing={isFluxSyncing}
          onSuspend={onFluxSuspend}
          isSuspending={isFluxSuspending}
          onResume={onFluxResume}
          isResuming={isFluxResuming}
        />
      )}

      {/* ArgoCD actions */}
      {kind === 'applications' && isApiGroup(data?.apiVersion, 'argoproj.io') && (
        <ArgoActions
          disabledReasons={gitOpsActionDisabledReasons}
          resource={resource}
          data={data}
          onSync={onArgoSync}
          isSyncing={isArgoSyncing}
          syncDialog={argoSyncDialog}
          onRefresh={onArgoRefresh}
          isRefreshing={isArgoRefreshing}
          onSuspend={onArgoSuspend}
          isSuspending={isArgoSuspending}
          onResume={onArgoResume}
          isResuming={isArgoResuming}
          resumeUpgrade={argoResumeUpgrade}
          resumeBlockedReason={argoResumeBlockedReason}
        />
      )}

      {canOpenWorkloadLogs && (
        <button
          onClick={() => openWorkloadLogs?.({
            namespace: resource.namespace,
            workloadKind: kind,
            workloadName: resource.name,
          })}
          className="flex items-center gap-1.5 px-2 py-1.5 text-xs font-medium btn-brand-muted rounded-lg"
        >
          <FileText className="w-3.5 h-3.5" />
          Logs
        </button>
      )}

      {/* Job logs */}
      {coreBatchJob && onCopyCommand && (!canViewLogs || !openWorkloadLogs) && (
        <button
          onClick={(e) => onCopyCommand(
            `kubectl logs job/${resource.name} -n ${resource.namespace} -f`,
            'Logs command copied',
            e
          )}
          className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand-muted rounded-lg"
        >
          <FileText className="w-3.5 h-3.5" />
          Logs
        </button>
      )}

      {kind === 'workloads' && isApiGroup(data?.apiVersion, 'kueue.x-k8s.io') && kueueWorkloadAction}

      {kind === 'workflows' && (
        <WorkflowStopAction
          data={data}
          namespace={resource.namespace}
          name={resource.name}
          onStopWorkflow={onStopWorkflow}
          isStoppingWorkflow={isStoppingWorkflow}
          workflowStopUpgrade={workflowStopUpgrade}
        />
      )}

      {kind === 'workflows' && onCopyCommand && (!canViewLogs || !openWorkloadLogs) && (
        <button
          onClick={(e) => onCopyCommand(
            `argo logs ${resource.name} -n ${resource.namespace}`,
            'Logs command copied',
            e
          )}
          className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand-muted rounded-lg"
        >
          <FileText className="w-3.5 h-3.5" />
          Logs
        </button>
      )}

      {integrationActions}

      </div>
      <div className="ml-auto flex flex-wrap items-center gap-1.5" data-action-group="utility">

      {/* Universal actions (right-aligned). The AI/Diagnose action is NOT here — it
          lives in the detail header chrome (see WorkloadView), set apart from these
          imperative ops. */}
      {onToggleYaml && (
        <Tooltip content="Toggle YAML view" delay={150}>
          <button
            onClick={onToggleYaml}
            aria-pressed={showYaml}
            className={clsx(
              'flex items-center gap-1.5 px-2 py-1.5 text-xs font-medium rounded-lg transition-colors',
              showYaml
                ? 'btn-brand'
                : 'text-theme-text-secondary hover:text-theme-text-primary border border-theme-border-light hover:bg-theme-elevated'
            )}
          >
            <FileCode2 className="w-3.5 h-3.5" />
            YAML
          </button>
        </Tooltip>
      )}

      {(onCompareTo || onCompareAcrossClusters) && (
        <div
          className="relative"
          onMouseEnter={handleCompareMouseEnter}
          onMouseLeave={handleCompareMouseLeave}
        >
          <Tooltip
            content={
              onCompareTo && onCompareAcrossClusters
                ? `Compare ${displayKindName(resource.kind, data?.kind).toLowerCase()}`
                : onCompareAcrossClusters
                  ? `Compare across clusters`
                  : `Compare to another ${displayKindName(resource.kind, data?.kind).toLowerCase()}`
            }
          >
            <button
              onClick={onCompareTo ?? onCompareAcrossClusters}
              aria-label={
                onCompareTo && onCompareAcrossClusters
                  ? `Compare ${displayKindName(resource.kind, data?.kind).toLowerCase()}`
                  : onCompareAcrossClusters
                    ? `Compare across clusters`
                    : `Compare to another ${displayKindName(resource.kind, data?.kind).toLowerCase()}`
              }
              className="p-1.5 text-theme-text-secondary border border-theme-border-light rounded-lg hover:text-theme-text-primary hover:bg-theme-elevated transition-colors flex items-center"
            >
              <GitCompare className="w-3.5 h-3.5" />
              {onCompareTo && onCompareAcrossClusters && (
                <ChevronDown className="w-3 h-3 ml-0.5" />
              )}
            </button>
          </Tooltip>
          {showCompareMenu && onCompareTo && onCompareAcrossClusters && (
            <div className="absolute top-full right-0 mt-1 min-w-[220px] py-1 bg-theme-raised border border-theme-border rounded-lg shadow-theme-lg z-50">
              <button
                onClick={() => { onCompareTo(); setShowCompareMenu(false) }}
                className="flex items-center gap-2 w-full px-3 py-1.5 text-xs text-theme-text-primary hover:bg-theme-hover transition-colors text-left"
              >
                <GitCompare className="w-3 h-3 text-theme-text-tertiary shrink-0" />
                <span>Compare in this cluster</span>
              </button>
              <button
                onClick={() => { onCompareAcrossClusters(); setShowCompareMenu(false) }}
                className="flex items-center gap-2 w-full px-3 py-1.5 text-xs text-theme-text-primary hover:bg-theme-hover transition-colors text-left"
              >
                <GitCompare className="w-3 h-3 text-theme-text-tertiary shrink-0" />
                <span>Compare across clusters</span>
              </button>
            </div>
          )}
        </div>
      )}

      {onDelete && !((kind === 'node' || kind === 'nodes') && isCoreNode(data) && data?.metadata?.deletionTimestamp) && (
        <Tooltip content={isDeleting ? 'Deleting resource' : deleteDeniedCopy ? `Can't delete: ${deleteDeniedCopy}` : 'Delete resource'}>
          <button
            aria-label={isDeleting ? 'Deleting resource' : deleteDeniedCopy ? `Can't delete: ${deleteDeniedCopy}` : 'Delete resource'}
            disabled={isDeleting || !!deleteDeniedCopy}
            onClick={() => setShowDeleteConfirm(true)}
            className="p-1.5 text-theme-text-secondary border border-theme-border-light rounded-lg hover:text-red-400 hover:border-red-400/50 hover:bg-red-500/10 transition-colors disabled:opacity-50 disabled:cursor-not-allowed disabled:hover:text-theme-text-secondary disabled:hover:border-theme-border-light disabled:hover:bg-transparent"
          >
            {isDeleting ? <RefreshCw className="w-3.5 h-3.5 animate-spin" /> : <Trash2 className="w-3.5 h-3.5" />}
          </button>
        </Tooltip>
      )}

      </div>

      <ForceDeleteConfirmDialog
        open={showDeleteConfirm}
        onClose={() => setShowDeleteConfirm(false)}
        onConfirm={handleDeleteConfirm}
        resourceName={resource.name}
        resourceData={data}
        resourceKind={displayKindName(resource.kind, data?.kind)}
        namespaceName={resource.namespace}
        isLoading={isDeleting ?? false}
        cascadeDetail={cascadeDetail}
        cascadeDependents={cascadeDependents}
        cascadeLoading={cascadeLoading}
        cascadeRootResolved={cascadeRootResolved}
        cascadePreviewFailed={cascadePreviewFailed}
        forceDisabledReason={forceDeleteDeniedCopy}
      />

      {onLoadImages && onSetImages && (
        <SetImageDialog
          open={showSetImage}
          workloadLabel={`${displayKindName(resource.kind, data?.kind)} ${resource.namespace}/${resource.name}`}
          workloadName={resource.name}
          workloadResource={resource.kind}
          ownership={imageOwnership}
          pending={isSettingImages}
          onClose={() => setShowSetImage(false)}
          onLoad={() => onLoadImages({ kind: resource.kind, namespace: resource.namespace, name: resource.name })}
          onConfirm={(updates) => onSetImages({ kind: resource.kind, namespace: resource.namespace, name: resource.name, updates })}
        />
      )}

      {onSubmitWorkflowTemplate && isWorkflowTemplate && submitDraft && (
        <WorkflowTemplateSubmitDialog
          key={submitDraft.opening}
          open={submitOpen}
          onClose={() => setSubmitOpen(false)}
          template={submitDraft.template}
          onConfirm={confirmSubmit}
          isLoading={submitPending}
        />
      )}

      {(restartUnknown || deploymentPauseUnknown || cronTriggerUnknown || cronResumeUnknown || cronSuspendUnknown) && (
        <span id={supportUnknownId} className="sr-only">{supportUnknownReason}</span>
      )}
      <ReviewedActionDialog session={reviewedAction} adapter={resourceActionAdapter} />

      {canNameTrigger && cronTriggerMode === 'legacy' && (
        <ActionConfirmDialog
          open={triggerDraft !== null}
          onClose={() => setTriggerDraft(null)}
          onConfirm={confirmTrigger}
          isLoading={triggerPending}
          title="Trigger CronJob"
          subject={{ kind: 'CronJob', namespace: resource.namespace, name: resource.name }}
          effect="Creates a Job from the CronJob's template now, outside its schedule."
          confirmLabel="Trigger"
          incompleteReason={triggerJobNameError ? (trimmedTriggerJobName ? 'Use a valid Job name' : 'Enter a Job name') : undefined}
        >
          <label className="block">
            <span className="text-xs text-theme-text-secondary">Job name</span>
            <Input
              aria-label="Job name"
              value={triggerDraft?.jobName ?? ''}
              onChange={(e) => {
                if (triggerDraft) setTriggerDraft({ ...triggerDraft, jobName: e.target.value })
              }}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault()
                  confirmTrigger()
                }
              }}
              autoFocus
              spellCheck={false}
              aria-invalid={triggerJobNameError !== null}
              aria-describedby={triggerJobNameError ? triggerJobNameId : undefined}
              className="mt-1 w-full rounded-lg border border-theme-border bg-theme-field px-3 py-1.5 font-mono text-sm text-theme-text-primary focus:outline-none focus:ring-2 focus:ring-skyhook-500"
            />
          </label>
          {triggerJobNameError && <p id={triggerJobNameId} className="text-xs text-warning-text">{triggerJobNameError}</p>}
        </ActionConfirmDialog>
      )}

      {/* Node cordon confirmation */}
      <ConfirmDialog
        open={showCordonConfirm}
        onClose={() => setShowCordonConfirm(false)}
        onConfirm={() => {
          onCordonNode?.({ name: resource.name })
          setShowCordonConfirm(false)
        }}
        title="Cordon Node"
        message={`Mark node "${resource.name}" as unschedulable? No new pods will be scheduled on this node.`}
        confirmLabel="Cordon"
        variant="warning"
        isLoading={isCordoningNode}
      />

      {/* Node drain: read-only plan first, then the destructive action with explicit options */}
      <DrainPlanDialog
        open={showDrainConfirm}
        nodeName={resource.name}
        plan={drainPlan}
        loading={Boolean(isPlanningDrain)}
        error={planSupported ? drainPlanError : null}
        options={drainOptions}
        onOptionsChange={setDrainOptions}
        planSupported={planSupported}
        planUpgrade={planUpgrade}
        onRefreshPlan={planSupported ? () => onPlanDrain?.({ name: resource.name, options: drainOptions }) : undefined}
        isDraining={Boolean(isDrainingNode)}
        onClose={() => {
          setShowDrainConfirm(false)
          setDrainOptions(DEFAULT_DRAIN_DIALOG_OPTIONS)
          onPlanDrainReset?.()
        }}
        onConfirm={(opts) => {
          onDrainNode?.({
            name: resource.name,
            options: { deleteEmptyDirData: opts.deleteEmptyDirData, force: opts.force },
          })
          setShowDrainConfirm(false)
          setDrainOptions(DEFAULT_DRAIN_DIALOG_OPTIONS)
          onPlanDrainReset?.()
        }}
      />

      {showRevisions && isRollbackKind && (
        <RevisionHistoryDialog
          // Keyed by locator, not UID: the reviewed session keeps its
          // target_replaced guidance across a same-name UID refetch, and the
          // dialog resets its own inline state when the UID changes.
          key={resourceTarget.key}
          kind={resource.kind}
          group={resolvedActionGroup}
          apiVersion={data?.apiVersion}
          uid={data?.metadata?.uid}
          namespace={resource.namespace}
          name={resource.name}
          open={showRevisions}
          onClose={() => setShowRevisions(false)}
          revisions={revisionsList}
          isLoading={revisionsLoading}
          error={revisionsError}
          onRollback={onRollback}
          isRollingBack={isRollingBack}
          onRolloutPromoteFull={onRolloutPromoteFull}
          resourceActionAdapter={resourceActionAdapter}
        />
      )}
    </div>
  )
}

// ============================================================================
// FLUX ACTIONS
// ============================================================================

function DeploymentPauseButton({ paused, busy, disabledReason, disabledReasonId, onClick }: { paused: boolean; busy?: boolean; disabledReason?: string; disabledReasonId?: string; onClick: () => void }) {
  const Icon = paused ? Play : Pause
  const label = paused ? 'Resume rollout' : 'Pause rollout'
  return (
    <>
      <Tooltip content={disabledReason || (paused ? 'Roll out any pod template changes held while paused' : 'Hold pod template changes until the rollout is resumed')} delay={150}>
        <button
          onClick={onClick}
          disabled={busy || Boolean(disabledReason)}
          aria-busy={busy}
          aria-describedby={disabledReasonId}
          aria-label={disabledReason && !disabledReasonId ? `Can't ${label.toLowerCase()}: ${disabledReason}` : undefined}
          className="flex items-center gap-1.5 px-2 py-1.5 text-xs font-medium btn-brand-muted rounded-lg disabled:opacity-50 disabled:cursor-not-allowed"
        >
          <Icon className={`w-3.5 h-3.5 ${busy ? 'animate-pulse' : ''}`} />
          {label}
        </button>
      </Tooltip>
      <span className="sr-only" aria-live="polite">
        {busy ? (paused ? 'Resuming rollout' : 'Pausing rollout') : ''}
      </span>
    </>
  )
}

function FluxActions({ disabledReasons, resource, data, onReconcile, isReconciling, onSyncWithSource, isSyncing, onSuspend, isSuspending, onResume, isResuming }: {
  disabledReasons?: Record<string, string | undefined>
  resource: SelectedResource; data: any
  onReconcile?: (params: { kind: string; namespace: string; name: string }) => void; isReconciling?: boolean
  onSyncWithSource?: (params: { kind: string; namespace: string; name: string }) => void; isSyncing?: boolean
  onSuspend?: (params: { kind: string; namespace: string; name: string }) => void; isSuspending?: boolean
  onResume?: (params: { kind: string; namespace: string; name: string }) => void; isResuming?: boolean
}) {
  const descriptionId = useId()
  const isFluxOperator = isApiGroup(data?.apiVersion, FLUX_OPERATOR_GROUP)
  const isSuspended = isFluxOperator ? isFluxOperatorPaused(data) : data?.spec?.suspend === true
  // One schedule without a window makes Flux Operator run every request.
  const schedule: any[] = (isFluxOperator && data?.spec?.schedule) || []
  const reconcileHint = schedule.length > 0 && schedule.every((s) => parseGoDuration(s?.window))
    ? 'Trigger reconciliation. Flux Operator skips it outside the schedule windows'
    : 'Trigger reconciliation'
  const hasSource = resource.kind === 'kustomizations' || resource.kind === 'helmreleases'

  return (
    <>
      {onReconcile && (
        <Tooltip preserveWords content={disabledReasons?.reconcile || (isSuspended ? 'Cannot reconcile while suspended' : reconcileHint)} delay={150}>
          {disabledReasons?.reconcile && <span id={`${descriptionId}-reconcile`} className="sr-only">{disabledReasons.reconcile}</span>}
          <button
            onClick={() => !isSuspended && !disabledReasons?.reconcile && onReconcile({
              kind: resource.kind,
              namespace: resource.namespace,
              name: resource.name,
            })}
            disabled={isReconciling || (isSuspended && !disabledReasons?.reconcile)}
            aria-disabled={isReconciling || isSuspended || !!disabledReasons?.reconcile}
            aria-describedby={disabledReasons?.reconcile ? `${descriptionId}-reconcile` : undefined}
            className="aria-disabled:opacity-50 aria-disabled:cursor-not-allowed flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand rounded-lg"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${isReconciling ? 'animate-spin' : ''}`} />
            {isReconciling ? 'Reconciling...' : 'Reconcile'}
          </button>
        </Tooltip>
      )}

      {hasSource && onSyncWithSource && (
        <Tooltip preserveWords content={disabledReasons?.['sync-with-source'] || (isSuspended ? 'Cannot sync while suspended' : 'Fetch latest from source, then reconcile')} delay={150}>
          {disabledReasons?.['sync-with-source'] && <span id={`${descriptionId}-sync-with-source`} className="sr-only">{disabledReasons['sync-with-source']}</span>}
          <button
            onClick={() => !isSuspended && !disabledReasons?.['sync-with-source'] && onSyncWithSource({
              kind: resource.kind,
              namespace: resource.namespace,
              name: resource.name,
            })}
            disabled={isSyncing || (isSuspended && !disabledReasons?.['sync-with-source'])}
            aria-disabled={isSyncing || isSuspended || !!disabledReasons?.['sync-with-source']}
            aria-describedby={disabledReasons?.['sync-with-source'] ? `${descriptionId}-sync-with-source` : undefined}
            className="aria-disabled:opacity-50 aria-disabled:cursor-not-allowed flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand rounded-lg"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${isSyncing ? 'animate-spin' : ''}`} />
            {isSyncing ? 'Syncing...' : 'Sync with Source'}
          </button>
        </Tooltip>
      )}

      {isSuspended ? (
        onResume && (
          <Tooltip preserveWords content={disabledReasons?.resume} disabled={!disabledReasons?.resume}>
            {disabledReasons?.resume && <span id={`${descriptionId}-resume`} className="sr-only">{disabledReasons.resume}</span>}
            <button
              onClick={() => !disabledReasons?.resume && onResume({
                kind: resource.kind,
                namespace: resource.namespace,
                name: resource.name,
              })}
              disabled={isResuming}
              aria-disabled={isResuming || !!disabledReasons?.resume}
              aria-describedby={disabledReasons?.resume ? `${descriptionId}-resume` : undefined}
              className="aria-disabled:opacity-50 aria-disabled:cursor-not-allowed flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand rounded-lg"
            >
              <Play className="w-3.5 h-3.5" />
              {isResuming ? 'Resuming...' : 'Resume'}
            </button>
          </Tooltip>
        )
      ) : (
        onSuspend && (
          <Tooltip preserveWords content={disabledReasons?.suspend} disabled={!disabledReasons?.suspend}>
            {disabledReasons?.suspend && <span id={`${descriptionId}-suspend`} className="sr-only">{disabledReasons.suspend}</span>}
            <button
              onClick={() => !disabledReasons?.suspend && onSuspend({
                kind: resource.kind,
                namespace: resource.namespace,
                name: resource.name,
              })}
              disabled={isSuspending}
              aria-disabled={isSuspending || !!disabledReasons?.suspend}
              aria-describedby={disabledReasons?.suspend ? `${descriptionId}-suspend` : undefined}
              className="aria-disabled:opacity-50 aria-disabled:cursor-not-allowed flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand-muted rounded-lg"
            >
              <Pause className="w-3.5 h-3.5" />
              {isSuspending ? 'Suspending...' : 'Suspend'}
            </button>
          </Tooltip>
        )
      )}
    </>
  )
}

// ============================================================================
// ARGO ACTIONS
// ============================================================================

function ArgoActions({ disabledReasons, resource, data, onSync, isSyncing, syncDialog, onRefresh, isRefreshing, onSuspend, isSuspending, onResume, isResuming, resumeUpgrade, resumeBlockedReason }: {
  disabledReasons?: Record<string, string | undefined>
  resource: SelectedResource; data: any
  onSync?: (params: ArgoSyncRequest) => void | Promise<unknown>; isSyncing?: boolean
  syncDialog?: {
    pinsComparedRevision: boolean
    syncWindow?: GitOpsSyncWindowSummary | null
    syncWindowState?: 'loading' | 'unknown' | 'ready'
    onOpenChange?: (open: boolean) => void
  }
  onRefresh?: (params: { namespace: string; name: string; hard: boolean }) => void; isRefreshing?: boolean
  onSuspend?: (params: { namespace: string; name: string }) => void; isSuspending?: boolean
  onResume?: (params: { namespace: string; name: string }) => void; isResuming?: boolean
  resumeUpgrade?: RadarUpgradeRequirement | null
  resumeBlockedReason?: string
}) {
  const descriptionId = useId()
  const autoSyncEnabled = isArgoAutoSyncEnabled(data)
  // A newer Radar is needed before any role grant can help, so its reason comes first.
  const resumeReason = (isArgoAutoSyncSwitchedOff(data)
    ? resumeBlockedReason || (resumeUpgrade ? radarUpgradeNoteText(resumeUpgrade) : undefined)
    : undefined) || disabledReasons?.resume

  // The drawer can switch Applications under an open dialog; its choices
  // belong to the one it was opened for, so it closes on any other.
  const appKey = `${resource.namespace}/${resource.name}`
  const [syncSelection, setSyncSelection] = useState<{ appKey: string } | null>(null)
  if (syncSelection && syncSelection.appKey !== appKey) setSyncSelection(null)
  const dialog = syncSelection?.appKey === appKey ? syncSelection : null
  const syncDialogOpen = dialog !== null
  const activeSyncDialog = useRef<typeof dialog>(null)
  useLayoutEffect(() => {
    activeSyncDialog.current = dialog
    return () => { activeSyncDialog.current = null }
  }, [dialog])
  const onSyncDialogOpenChangeRef = useRef(syncDialog?.onOpenChange)
  onSyncDialogOpenChangeRef.current = syncDialog?.onOpenChange
  useEffect(() => {
    onSyncDialogOpenChangeRef.current?.(syncDialogOpen)
    return () => {
      if (syncDialogOpen) onSyncDialogOpenChangeRef.current?.(false)
    }
  }, [syncDialogOpen])
  const [syncError, setSyncError] = useState<(Error & { rawDetail?: string }) | null>(null)
  const operationRunning = isArgoOperationInProgress(data)
  const applicationSyncOptions = argoApplicationSyncOptions(data)
  const sync = (opts?: ArgoSyncOpts, isErrorShownInline?: () => boolean) => Promise.resolve(onSync?.({
    namespace: resource.namespace,
    name: resource.name,
    applicationSyncOptions,
    ...opts,
    ...(isErrorShownInline && { isErrorShownInline }),
  }))

  return (
    <>
      {onSync && (
        <Tooltip preserveWords content={disabledReasons?.sync || (operationRunning ? 'Wait for the current Argo operation to finish.' : syncDialog ? 'Apply manifests from Git to the cluster. Opens an options dialog (prune, dry-run, revision).' : "Syncs with the Application's own sync options, without pruning. For prune, dry run or a revision, use Sync… on its GitOps page.")} delay={150}>
          {disabledReasons?.sync && <span id={`${descriptionId}-sync`} className="sr-only">{disabledReasons.sync}</span>}
          <button
            onClick={() => {
              if (operationRunning || disabledReasons?.sync) return
              if (!syncDialog) return void sync().catch(() => {})
              setSyncError(null)
              setSyncSelection({ appKey })
            }}
            disabled={isSyncing || (operationRunning && !disabledReasons?.sync)}
            aria-disabled={isSyncing || operationRunning || !!disabledReasons?.sync}
            aria-describedby={disabledReasons?.sync ? `${descriptionId}-sync` : undefined}
            className="aria-disabled:opacity-50 aria-disabled:cursor-not-allowed flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand rounded-lg"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${isSyncing ? 'animate-spin' : ''}`} />
            {isSyncing ? 'Syncing...' : syncDialog ? 'Sync…' : 'Sync'}
          </button>
        </Tooltip>
      )}
      {onSync && syncDialog && (
        <SyncOptionsDialog
          key={appKey}
          open={dialog !== null}
          appLabel={`${resource.namespace}/${resource.name}`}
          multiSource={isArgoMultiSource(data)}
          comparedRevision={data?.status?.sync?.revision}
          pinsComparedRevision={syncDialog.pinsComparedRevision && argoComparedRevisionCurrent(data)}
          applicationSyncOptions={applicationSyncOptions}
          pending={isSyncing}
          autoSyncEnabled={isArgoAutoSyncEnabled(data)}
          operationInProgress={operationRunning}
          syncError={syncError?.message}
          syncRawError={syncError?.rawDetail}
          syncWindow={syncDialog.syncWindow}
          syncWindowState={syncDialog.syncWindowState}
          disabledReason={disabledReasons?.sync}
          onCancel={() => setSyncSelection(null)}
          onConfirm={(opts) => {
            if (!dialog) return
            const isCurrentDialog = () => activeSyncDialog.current === dialog
            setSyncError(null)
            void sync(opts, isCurrentDialog).then(
              () => { if (isCurrentDialog()) setSyncSelection(null) },
              (error: unknown) => {
                if (isCurrentDialog()) setSyncError(error instanceof Error ? error : new Error('the request was refused'))
              },
            )
          }}
        />
      )}

      {onRefresh && (
        <Tooltip preserveWords content={disabledReasons?.refresh || 'Refresh (re-read from git)'} delay={150}>
          {disabledReasons?.refresh && <span id={`${descriptionId}-refresh`} className="sr-only">{disabledReasons.refresh}</span>}
          <button
            onClick={() => !disabledReasons?.refresh && onRefresh({
              namespace: resource.namespace,
              name: resource.name,
              hard: false,
            })}
            disabled={isRefreshing}
            aria-disabled={isRefreshing || !!disabledReasons?.refresh}
            aria-describedby={disabledReasons?.refresh ? `${descriptionId}-refresh` : undefined}
            className="aria-disabled:opacity-50 aria-disabled:cursor-not-allowed flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand-muted rounded-lg"
          >
            <RefreshCw className={`w-3.5 h-3.5 ${isRefreshing ? 'animate-spin' : ''}`} />
            {isRefreshing ? 'Refreshing...' : 'Refresh'}
          </button>
        </Tooltip>
      )}

      {autoSyncEnabled ? (
        onSuspend && (
          <Tooltip preserveWords content={disabledReasons?.suspend} disabled={!disabledReasons?.suspend}>
            {disabledReasons?.suspend && <span id={`${descriptionId}-suspend`} className="sr-only">{disabledReasons.suspend}</span>}
            <button
              onClick={() => !disabledReasons?.suspend && onSuspend({
                namespace: resource.namespace,
                name: resource.name,
              })}
              disabled={isSuspending}
              aria-disabled={isSuspending || !!disabledReasons?.suspend}
              aria-describedby={disabledReasons?.suspend ? `${descriptionId}-suspend` : undefined}
              className="aria-disabled:opacity-50 aria-disabled:cursor-not-allowed flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand-muted rounded-lg"
            >
              <Pause className="w-3.5 h-3.5" />
              {isSuspending ? 'Suspending...' : 'Suspend'}
            </button>
          </Tooltip>
        )
      ) : (
        onResume && (
          <Tooltip preserveWords content={resumeReason} disabled={!resumeReason}>
            {resumeReason && <span id={`${descriptionId}-resume`} className="sr-only">{resumeReason}</span>}
            <button
              onClick={() => !resumeReason && onResume({
                namespace: resource.namespace,
                name: resource.name,
              })}
              disabled={isResuming}
              aria-disabled={isResuming || !!resumeReason}
              aria-describedby={resumeReason ? `${descriptionId}-resume` : undefined}
              className="aria-disabled:opacity-50 aria-disabled:cursor-not-allowed flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand rounded-lg"
            >
              <Play className="w-3.5 h-3.5" />
              {isResuming ? 'Enabling...' : 'Enable Auto-Sync'}
            </button>
          </Tooltip>
        )
      )}
    </>
  )
}

// ============================================================================
// REVISION HISTORY DIALOG
// ============================================================================

function RevisionImage({ image, displayImage }: { image: string; displayImage: string }) {
  const ref = useRef<HTMLSpanElement>(null)
  const [isTruncated, setIsTruncated] = useState(false)

  useEffect(() => {
    const element = ref.current
    if (!element) return

    const measure = () => setIsTruncated(element.scrollWidth > element.clientWidth)
    measure()

    const observer = new ResizeObserver(measure)
    observer.observe(element)
    return () => observer.disconnect()
  }, [displayImage])

  return (
    <Tooltip
      content={image}
      delay={300}
      disabled={!isTruncated}
      preserveWrapperWhenDisabled
      wrapperClassName="w-full min-w-0"
    >
      <span ref={ref} className="block truncate">{displayImage}</span>
    </Tooltip>
  )
}

// Accepts both the singular Kind and the plural route segment.
export function isRolloutKind(kind: string): boolean {
  return kind.toLowerCase().startsWith('rollout')
}

// Deliberately not strategy-gated: canary replays its steps and blueGreen parks
// the revision in preview, so both need promote-full to land a rollback.
export function offersPromoteAfterRollback(kind: string, hasPromoteFull: boolean): boolean {
  return isRolloutKind(kind) && hasPromoteFull
}

export interface RevisionRoleBadge {
  label: 'Stable' | 'Current' | 'Rolling out'
  tone: 'status-healthy' | 'status-degraded'
  tip?: string
}

// Mid-canary a Rollout's current revision is not yet the stable one; for every
// other workload kind the two always coincide.
export function revisionRoleBadges(rev: WorkloadRevision, isRollout: boolean): RevisionRoleBadge[] {
  const badges: RevisionRoleBadge[] = []
  if (rev.isStable && !rev.isCurrent) {
    badges.push({ label: 'Stable', tone: 'status-healthy', tip: 'The controller identifies this as the stable revision. An abort reverts here.' })
  }
  if (rev.isCurrent) {
    const settled = rev.isStable || !isRollout
    badges.push({ label: settled ? 'Current' : 'Rolling out', tone: settled ? 'status-healthy' : 'status-degraded' })
  }
  return badges
}

// Awaits promote-full so the dialog cannot close on a half-landed rollback, and reports
// whether it landed: the rollback has already succeeded by this point, so a failure here
// leaves the Rollout replaying its canary steps and the operator has to be told which
// half of the pair still needs them.
export interface PromoteFailure {
  message: string
  // Only a lagging controller clears on its own. The status cannot say that — a lost
  // cluster connection also answers 503 — so this reads the error code the server sends.
  controllerLagging: boolean
}

// What the operator is told when the rollback landed and the promotion did not. Kept
// apart from the markup so the wording and the retry decision can be tested.
export function promoteFailureGuidance(failure: PromoteFailure): {
  body: string
  canRetry: boolean
} {
  const shared =
    'The rollback is live and is re-running the canary steps you asked to skip. ' +
    'If any of them is a manual pause it will stop there until someone promotes it.'
  if (failure.controllerLagging) {
    return {
      body: `${shared} The Argo Rollouts controller had not caught up yet, which usually clears within a few seconds.`,
      canRetry: true,
    }
  }
  return {
    body: `${shared} Promote full is also available from the rollout page once this is resolved.`,
    canRetry: false,
  }
}

export async function completePromoteAfterRollback(
  promote: () => void | Promise<unknown>,
  setPending: (pending: boolean) => void,
): Promise<{ promoted: boolean; error?: PromoteFailure }> {
  setPending(true)
  try {
    await promote()
    return { promoted: true }
  } catch (err) {
    const code = (err as { data?: { error_code?: string } })?.data?.error_code
    return {
      promoted: false,
      error: {
        message: err instanceof Error ? err.message : String(err),
        controllerLagging: code === 'controller_not_caught_up',
      },
    }
  } finally {
    setPending(false)
  }
}

export function RevisionHistoryDialog({ kind, group, apiVersion, uid, namespace, name, open, onClose, revisions, isLoading, error, onRollback, isRollingBack, onRolloutPromoteFull, resourceActionAdapter }: {
  kind: string
  group?: string
  apiVersion?: string
  uid?: string
  namespace: string
  name: string
  open: boolean
  onClose: () => void
  revisions?: WorkloadRevision[]
  isLoading?: boolean
  error?: Error | null
  onRollback?: (params: { kind: string; namespace: string; name: string; revision: number }, callbacks?: { onSuccess?: () => void; onError?: (err: unknown) => void }) => void
  isRollingBack?: boolean
  onRolloutPromoteFull?: (params: { namespace: string; name: string }) => void | Promise<unknown>
  resourceActionAdapter?: ResourceActionClientAdapter
}) {
  const titleId = useId()
  const reviewTitleId = useId()
  const [confirmRevision, setConfirmRevision] = useState<number | null>(null)
  const [diffRevision, setDiffRevision] = useState<number | null>(null)
  const [promoteAfterRollback, setPromoteAfterRollback] = useState(false)
  const [promotingFull, setPromotingFull] = useState(false)
  const [promoteError, setPromoteError] = useState<PromoteFailure | null>(null)
  const retryButtonRef = useRef<HTMLButtonElement>(null)
  const step1HeadingRef = useRef<HTMLHeadingElement>(null)
  const reviewHeadingRef = useRef<HTMLHeadingElement>(null)
  const reviewOpenerRef = useRef<HTMLButtonElement | null>(null)

  const rollbackActionId = deriveResourceActionId({ kind, group, apiVersion, verb: 'rollback' })
  const rollbackMode = resolveReviewedActionMode(resourceActionAdapter, rollbackActionId)
  const rollbackUnknown = rollbackMode === 'unknown'
  const reviewedRollbackActive = rollbackMode === 'd4'
  const rollbackUnknownReason = resourceActionAdapter?.blockedReason ?? "Checking this cluster's Radar…"
  const rollbackUnknownId = useId()
  const resolvedGroup = group !== undefined && group !== '' ? group : apiVersion ? apiVersionToGroup(apiVersion) : ''
  const targetLocator = resourceKey(resolvedGroup, kind, namespace, name)
  const targetIdentity = `${targetLocator}/${uid ?? ''}`
  const [stateIdentity, setStateIdentity] = useState(targetIdentity)
  if (stateIdentity !== targetIdentity) {
    setStateIdentity(targetIdentity)
    setConfirmRevision(null)
    setDiffRevision(null)
    setPromoteAfterRollback(false)
    setPromotingFull(false)
    setPromoteError(null)
  }
  const rollbackSession = useReviewedActionSession(
    resourceActionAdapter,
    open ? targetIdentity : null,
    open ? targetLocator : null,
  )
  const inReviewStep = Boolean(rollbackSession.draft?.open)

  // The dialog must not close while promote-full is still in flight, or a rollback
  // that only half-landed reads as complete.
  const busy = Boolean(isRollingBack) || promotingFull || rollbackSession.isExecuting

  const openReviewedRollback = (revision: number) => {
    if (!rollbackActionId) return
    const subjectKind = displayKindName(kind)
    rollbackSession.start({
      identity: targetIdentity,
      actionId: rollbackActionId,
      kind,
      subjectKind,
      namespace,
      name,
      uid,
      parameters: { revision },
      title: `Roll back ${name} to revision #${revision}?`,
      fallbackEffect: `Rolls back ${subjectKind} ${namespace}/${name} to revision #${revision}.`,
      confirmLabel: 'Rollback',
      pendingLabel: 'Rolling back...',
      disruptive: true,
      onCompleted: () => {
        setDiffRevision(null)
        onClose()
      },
    })
  }

  const handleBack = () => {
    if (busy) return
    rollbackSession.close()
  }

  const handleClose = () => {
    if (busy) return
    rollbackSession.close()
    setDiffRevision(null)
    onClose()
  }

  const prevInReviewStepRef = useRef(inReviewStep)
  useLayoutEffect(() => {
    const wasInReviewStep = prevInReviewStepRef.current
    prevInReviewStepRef.current = inReviewStep
    if (inReviewStep && !wasInReviewStep) {
      reviewHeadingRef.current?.focus()
      return
    }
    if (!inReviewStep && wasInReviewStep && open) {
      const opener = reviewOpenerRef.current
      if (opener?.isConnected && !opener.disabled) opener.focus()
      else step1HeadingRef.current?.focus()
    }
  }, [inReviewStep, open])

  const isRollout = isRolloutKind(kind)
  const canPromoteAfterRollback = offersPromoteAfterRollback(kind, Boolean(onRolloutPromoteFull))

  // The Confirm button unmounts when the panel appears, so focus would land on <body>
  // and a keyboard user would have to tab the whole dialog to reach the retry.
  useEffect(() => {
    if (promoteError) retryButtonRef.current?.focus()
  }, [promoteError])

  const currentRevision = revisions?.find(r => r.isCurrent)
  const selectedRevision = revisions?.find(r => r.number === diffRevision)
  // Rollback compares its target to current. Read-only inspection compares each
  // revision to the closest older snapshot Kubernetes still retains.
  const previousOf = (revision: WorkloadRevision) => revisions?.reduce<WorkloadRevision | undefined>((previous, candidate) =>
    candidate.number < revision.number && (!previous || candidate.number > previous.number) ? candidate : previous,
  undefined)
  const diffBase = onRollback ? currentRevision : selectedRevision && previousOf(selectedRevision)
  const hasDiffData = diffBase?.template && selectedRevision?.template

  function handleRollback(revision: number) {
    setPromoteError(null)
    onRollback?.(
      { kind, namespace, name, revision },
      {
        onSuccess: async () => {
          if (canPromoteAfterRollback && promoteAfterRollback && onRolloutPromoteFull) {
            const outcome = await completePromoteAfterRollback(
              () => onRolloutPromoteFull({ namespace, name }),
              setPromotingFull,
            )
            if (!outcome.promoted) {
              // Closing here would leave the operator with a green "rollback initiated"
              // toast and a canary still running every step they asked to skip.
              setPromoteError(outcome.error ?? { message: 'The promotion did not go through.', controllerLagging: false })
              setConfirmRevision(null)
              return
            }
          }
          setConfirmRevision(null)
          setDiffRevision(null)
          onClose()
        },
      }
    )
  }

  async function retryPromoteFull() {
    if (!onRolloutPromoteFull) return
    const outcome = await completePromoteAfterRollback(
      () => onRolloutPromoteFull({ namespace, name }),
      setPromotingFull,
    )
    if (outcome.promoted) {
      setPromoteError(null)
      setDiffRevision(null)
      onClose()
      return
    }
    setPromoteError(outcome.error ?? { message: 'The promotion did not go through.', controllerLagging: false })
  }

  function getImageTag(image: string): string {
    if (!image) return '-'
    const parts = image.split(':')
    if (parts.length > 1) return parts[parts.length - 1]
    const slashParts = image.split('/')
    return slashParts[slashParts.length - 1]
  }

  return (
    <DialogPortal
      ariaLabelledBy={inReviewStep ? reviewTitleId : titleId}
      open={open}
      onClose={handleClose}
      closable={!busy}
      className={clsx(
        'flex max-h-[85vh] w-[calc(100vw-2rem)] flex-col',
        inReviewStep ? 'max-w-xl' : 'max-w-5xl',
      )}
    >
      {/* Hidden, not unmounted, during the review so Back returns to the same diff and scroll position. */}
      <div className={inReviewStep ? 'hidden' : 'contents'}>
          <div className="flex items-center justify-between p-4 border-b border-theme-border shrink-0">
            <div className="flex items-center gap-2">
              <History className="w-5 h-5 text-amber-500" />
              <h3 id={titleId} ref={step1HeadingRef} tabIndex={-1} className="text-lg font-semibold text-theme-text-primary outline-none">Revisions · {name}</h3>
              {diffRevision && diffBase && (
                <span className="badge ml-2 bg-blue-500/15 text-blue-400">
                  <GitCompare className="w-3 h-3" />
                  #{diffBase.number} vs #{diffRevision}
                </span>
              )}
            </div>
            <Tooltip content="Close" delay={150}>
              <button
                onClick={handleClose}
                disabled={busy}
                aria-label="Close revision history"
                className="p-1 text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded disabled:opacity-50"
              >
                <X className="w-5 h-5" />
              </button>
            </Tooltip>
          </div>

          <div className="flex-1 min-h-0 flex flex-col overflow-hidden">
            <div className={clsx("min-h-0 overflow-x-hidden overflow-y-auto p-4", diffRevision ? "max-h-48 shrink-0" : "max-h-[65vh]")}>
              {isLoading && (
                <div className="flex items-center justify-center py-8 text-theme-text-secondary text-sm">
                  Loading revisions…
                </div>
              )}

              {error && (
                <div className="flex items-center justify-center py-8 text-red-400 text-sm">
                  Failed to load revisions: {error instanceof Error ? error.message : 'Unknown error'}
                </div>
              )}

              {revisions && revisions.length === 0 && (
                <div className="flex items-center justify-center py-8 text-theme-text-secondary text-sm">
                  No retained revisions
                </div>
              )}

              {revisions && revisions.length > 0 && (
                <table className="w-full table-fixed text-sm">
                  <colgroup>
                    <col className="w-16" />
                    <col />
                    <col className="w-24" />
                    <col className="w-44" />
                  </colgroup>
                  <thead>
                    <tr className="text-theme-text-secondary text-left text-xs uppercase tracking-wider">
                      <th className="pb-2 pr-3 font-medium">Rev</th>
                      <th className="pb-2 pr-3 font-medium">Image</th>
                      <th className="pb-2 pr-3 font-medium">Age</th>
                      <th className="pb-2 font-medium text-right">Action</th>
                    </tr>
                  </thead>
                  <tbody>
                    {revisions.map((rev: WorkloadRevision) => (
                      <tr
                        key={rev.number}
                        className={clsx(
                          "border-t border-theme-border/50",
                          diffRevision === rev.number && "bg-blue-500/10"
                        )}
                      >
                        <td className="py-2 pr-3 text-theme-text-primary font-mono">
                          #{rev.number}
                        </td>
                        <td className="min-w-0 py-2 pr-3 text-theme-text-secondary font-mono">
                          <RevisionImage image={rev.image} displayImage={getImageTag(rev.image)} />
                          {rev.readyReplicas !== undefined && <div className="text-xs text-theme-text-tertiary">{rev.readyReplicas}/{rev.replicas} ready</div>}
                          {rev.changeCause && <div className="break-words text-xs text-theme-text-secondary">Change note: {rev.changeCause}</div>}
                          {rev.matchesDesired && <span className="text-xs text-accent-text">Desired template</span>}
                          {isRollout && rev.serving === true && <span className="text-xs text-accent-text">Active Service</span>}
                        </td>
                        <td className="py-2 pr-3 text-theme-text-secondary whitespace-nowrap">
                          {formatRelativeAgeTime(rev.createdAt)}
                        </td>
                        <td className="py-2 text-right">
                          <div className="flex items-center gap-1 justify-end">
                            {(onRollback ? !rev.isCurrent && currentRevision?.template : previousOf(rev)?.template) && confirmRevision !== rev.number && rev.template && (
                              <Tooltip content={onRollback ? "Compare with current revision" : "Compare with previous retained revision"} delay={150}>
                                <button
                                  onClick={() => setDiffRevision(diffRevision === rev.number ? null : rev.number)}
                                  className={clsx(
                                    "px-2 py-0.5 text-xs font-medium rounded transition-colors flex items-center gap-1",
                                    diffRevision === rev.number
                                      ? "bg-blue-500/20 text-blue-400 border border-blue-400/50"
                                      : "text-blue-400 hover:text-blue-300 hover:bg-blue-500/10 border border-transparent"
                                  )}
                                >
                                  <GitCompare className="w-3 h-3" />
                                  Diff
                                </button>
                              </Tooltip>
                            )}
                            {(onRollback || isRollout || rev.matchesDesired === undefined ? revisionRoleBadges(rev, isRollout) : []).map(({ label, tone, tip }) =>
                              tip ? (
                                <Tooltip key={label} content={tip} delay={150}>
                                  <span className={clsx('badge', tone)}>{label}</span>
                                </Tooltip>
                              ) : (
                                <span key={label} className={clsx('badge', tone)}>{label}</span>
                              )
                            )}
                            {!onRollback || rev.isCurrent ? null : !reviewedRollbackActive && confirmRevision === rev.number ? (
                              <>
                                <button
                                  onClick={() => handleRollback(rev.number)}
                                  disabled={busy}
                                  className="px-2 py-0.5 text-xs font-medium text-white bg-amber-600 hover:bg-amber-700 rounded transition-colors disabled:opacity-50"
                                >
                                  {promotingFull
                                    ? 'Waiting for the controller…'
                                    : isRollingBack
                                      ? 'Rolling back...'
                                      : 'Confirm'}
                                </button>
                                <button
                                  onClick={() => setConfirmRevision(null)}
                                  disabled={busy}
                                  className="px-2 py-0.5 text-xs font-medium text-theme-text-secondary hover:text-theme-text-primary rounded transition-colors disabled:opacity-50"
                                >
                                  Cancel
                                </button>
                              </>
                            ) : (
                              <Tooltip content={rollbackUnknownReason} disabled={!rollbackUnknown} delay={150}>
                                <button
                                  onClick={(e) => {
                                    if (rollbackUnknown) return
                                    reviewOpenerRef.current = e.currentTarget
                                    if (reviewedRollbackActive) openReviewedRollback(rev.number)
                                    else setConfirmRevision(rev.number)
                                  }}
                                  disabled={busy || rollbackUnknown}
                                  aria-describedby={rollbackUnknown ? rollbackUnknownId : undefined}
                                  className="px-2 py-0.5 text-xs font-medium text-amber-400 hover:text-white hover:bg-amber-600 border border-amber-400/50 hover:border-amber-600 rounded transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
                                >
                                  Rollback
                                </button>
                              </Tooltip>
                            )}
                          </div>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
            </div>

            {diffRevision && hasDiffData && (
              <RevisionDiffView
                baseTemplate={diffBase!.template!}
                targetTemplate={selectedRevision!.template!}
                baseLabel={`Revision #${diffBase!.number}${onRollback ? " (current)" : ""}`}
                targetLabel={`Revision #${diffRevision}`}
              />
            )}
          </div>

          {promoteError && (
            <div className="mx-4 shrink-0" role="alert">
              <AlertBanner
                variant="warning"
                title="Rolled back, but not promoted"
                message={
                  <>
                    {promoteFailureGuidance(promoteError).body}
                    <span className="block mt-1 text-theme-text-tertiary break-words">
                      {promoteError.message}
                    </span>
                  </>
                }
              >
                {promoteFailureGuidance(promoteError).canRetry && (
                  <button
                    ref={retryButtonRef}
                    onClick={retryPromoteFull}
                    disabled={busy}
                    className="mt-2 px-2 py-0.5 text-xs font-medium text-white bg-amber-600 hover:bg-amber-700 rounded transition-colors disabled:opacity-50"
                  >
                    {promotingFull ? 'Waiting for the controller…' : 'Promote fully'}
                  </button>
                )}
              </AlertBanner>
            </div>
          )}

          <div className="flex items-center justify-between gap-4 p-4 border-t border-theme-border shrink-0">
            {canPromoteAfterRollback ? (
              <label className="flex items-center gap-2 text-sm text-theme-text-secondary">
                <input
                  type="checkbox"
                  checked={promoteAfterRollback}
                  onChange={(e) => setPromoteAfterRollback(e.target.checked)}
                  disabled={busy}
                  className="rounded border-theme-border"
                />
                Promote fully after rollback — skip pauses, steps, and analysis (emergency hotfix)
              </label>
            ) : <span />}
            <button
              onClick={handleClose}
              disabled={busy}
              className="px-4 py-2 text-sm font-medium text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded-lg transition-colors disabled:opacity-50"
            >
              Close
            </button>
          </div>
          {rollbackUnknown && <span id={rollbackUnknownId} className="sr-only">{rollbackUnknownReason}</span>}
      </div>
      {inReviewStep && (
        <ReviewedActionContent
          session={rollbackSession}
          adapter={resourceActionAdapter}
          onClose={handleClose}
          onBack={handleBack}
          backLabel="Back to revisions"
          titleId={reviewTitleId}
          titleRef={reviewHeadingRef}
        />
      )}
    </DialogPortal>
  )
}
