import type { AccessReason } from './core'
// Generic resource-action wire contract types and shared UI adapter types.
// Matches Radar's /api/resource-actions/{group}/{kind}/{verb}/{access,preview,execute}
// endpoints. Kept pure so both @skyhook-io/k8s-ui and @skyhook-io/radar-app share one vocabulary.

export type KnownResourceActionID =
  | 'apps/Deployment/scale'
  | 'apps/StatefulSet/scale'
  | 'argoproj.io/Rollout/scale'
  | 'apps/Deployment/pause'
  | 'apps/Deployment/resume'
  | 'batch/CronJob/suspend'
  | 'batch/CronJob/resume'
  | 'batch/Job/suspend'
  | 'batch/Job/resume'
  | 'apps/Deployment/restart'
  | 'apps/StatefulSet/restart'
  | 'apps/DaemonSet/restart'
  | 'argoproj.io/Rollout/restart'
  | 'apps/Deployment/rollback'
  | 'apps/StatefulSet/rollback'
  | 'apps/DaemonSet/rollback'
  | 'batch/CronJob/trigger'
  | 'cert-manager.io/Certificate/renew'
  | 'core/Pod/evict'
  | 'keda.sh/ScaledObject/pause'
  | 'keda.sh/ScaledObject/resume'
  | 'config.projectsveltos.io/ClusterProfile/pause'
  | 'config.projectsveltos.io/ClusterProfile/resume'
  | 'config.projectsveltos.io/Profile/pause'
  | 'config.projectsveltos.io/Profile/resume'
  | 'keda.sh/ScaledJob/pause'
  | 'keda.sh/ScaledJob/resume'
  | 'kueue.x-k8s.io/Workload/stop'
  | 'kueue.x-k8s.io/Workload/resume'
  | 'external-secrets.io/ExternalSecret/sync'
  | 'external-secrets.io/PushSecret/sync'
  | 'core/Node/cordon'
  | 'core/Node/uncordon'
  | 'core/Node/drain'

export type ResourceActionID = KnownResourceActionID | (string & {})

export type ResourceActionVerb =
  | 'scale'
  | 'pause'
  | 'resume'
  | 'suspend'
  | 'restart'
  | 'rollback'
  | 'trigger'
  | 'renew'
  | 'evict'
  | 'sync'
  | 'cordon'
  | 'uncordon'
  | 'drain'

export type ResourceActionStage = 'access' | 'preview' | 'execute'

export interface ReviewedActionsCapability {
  contractVersion: number
  actions: ResourceActionID[]
}

/**
 * Target in request bodies. Group and kind are encoded in the URL path and never
 * appear here; namespace is required for namespaced kinds and omitted for cluster-scoped kinds.
 */
export interface ResourceActionTarget {
  namespace?: string
  name: string
}

export interface ResourceActionPreviewTarget {
  namespace?: string
  name: string
  uid: string
  apiVersion: string
}

export interface ResourceActionObjectRef {
  apiVersion: string
  kind: string
  namespace?: string
  name?: string
  uid?: string
}

export interface ResourceActionCallerIdentity {
  user: string
  groups?: string[]
}

export interface ResourceActionDelta {
  path: string
  before?: unknown
  after?: unknown
}

export type ResourceActionChangeType = 'update' | 'create' | 'evict'

export interface ResourceActionChange {
  object: ResourceActionObjectRef
  changeType: ResourceActionChangeType | (string & {})
  deltas?: ResourceActionDelta[]
}

export interface AutoscalerFactController {
  group: string
  kind: string
  namespace?: string
  name: string
}

export interface AutoscalerFactValue {
  controllers: AutoscalerFactController[]
}

export interface GitOpsFactController {
  group: string
  kind: string
  namespace?: string
  name: string
  auto?: boolean
  selfHeal?: boolean
  prune?: boolean
  suspended?: boolean
}

export interface GitOpsFactValue {
  controllers: GitOpsFactController[]
  via?: AutoscalerFactController
}

export type ResourceActionFact<T = unknown> =
  | { state: 'known'; value: T | null }
  | { state: 'incomplete'; reason: string }

export type KnownResourceActionWarningSeverity = 'warn'
export type ResourceActionWarningSeverity = KnownResourceActionWarningSeverity | (string & {})

export interface ResourceActionWarning {
  code: string
  severity: ResourceActionWarningSeverity
  message: string
}

/** Opaque to clients; echoed verbatim on execute requests. */
export interface ResourceActionFromPreview {
  digest: string
  actionVersion: number
  apiVersion: string
  preconditions: readonly unknown[]
  [key: string]: unknown
}

export interface ResourceActionPreviewResponse {
  actionId: ResourceActionID
  actionVersion: number
  target: ResourceActionPreviewTarget
  previewedAs?: ResourceActionCallerIdentity
  summary: string
  changes: ResourceActionChange[]
  facts?: Record<string, ResourceActionFact>
  warnings?: ResourceActionWarning[]
  detail?: Record<string, unknown>
  fromPreview: ResourceActionFromPreview
}

export type ResourceActionOutcome = 'applied' | 'noop' | 'accepted'

export interface ResourceActionExecuteResponse {
  executionId: string
  outcome: ResourceActionOutcome
  executedAs?: ResourceActionCallerIdentity
}

export type ResourceActionAccessVerdict = 'allowed' | 'denied' | 'unknown'

export interface ResourceActionAccessRequest {
  target: ResourceActionTarget
}

export interface ResourceActionAccessResponse {
  access: ResourceActionAccessVerdict
  /** Why access is denied, when the server says (constrained impersonation). */
  reasonCode?: AccessReason
}

export type ResourceActionErrorCode =
  | 'invalid_request'
  | 'preview_required'
  | 'identity_required'
  | 'forbidden'
  | 'action_not_found'
  | 'target_not_found'
  | 'connection_changed'
  | 'preview_mismatch'
  | 'target_replaced'
  | 'action_version_mismatch'
  | 'api_version_unavailable'
  | 'execution_conflict'
  | 'action_not_applicable'
  | 'temporarily_unavailable'
  | 'dispatch_unknown'

export type ResourceActionRetry =
  | 'none'
  | 'reapprove'
  | 'later'

export type ResourceActionDispatch = 'not_dispatched' | 'unknown'

export interface ResourceActionErrorEnvelope {
  code: ResourceActionErrorCode | (string & {})
  message: string
  retry: ResourceActionRetry
  executionId?: string
  dispatch: ResourceActionDispatch
}

export interface ResourceActionExecuteResult {
  status: 'completed' | 'reapprove'
  response?: ResourceActionExecuteResponse
  preview?: ResourceActionPreviewResponse
  reason?: string
}

/**
 * Host-supplied resource-action preview/execute bridge consumed by shared k8s-ui controls
 * (WorkloadRenderer, ResourceActionsBar, ResourcesView) and PodEvictAction.
 */
export interface ResourceActionClientAdapter {
  context?: string
  getConnectionId?: () => string | undefined
  support: 'supported' | 'unsupported' | 'unknown'
  blockedReason?: string
  supportsAction: (actionId: ResourceActionID) => boolean
  getOutcomeError: (lockKey: string) => Error | null
  preview: <P extends Record<string, unknown> = Record<string, unknown>>(params: {
    actionId: ResourceActionID
    target: ResourceActionTarget
    parameters?: P
    connectionId?: string
  }) => Promise<ResourceActionPreviewResponse>
  execute: <P extends Record<string, unknown> = Record<string, unknown>>(params: {
    actionId: ResourceActionID
    kind: string
    target: ResourceActionTarget
    uid?: string
    parameters?: P
    preview: ResourceActionPreviewResponse
    connectionId?: string
    lockKey: string
    suppressToast?: boolean
    successMessage?: string
  }) => Promise<ResourceActionExecuteResult>
  invalidateBulk?: () => void
  reportBulkResult?: (params: {
    action: 'restart' | 'scale'
    requested: number
    succeeded: number
    noopCount: number
    failedMessages: string[]
    unknownCount: number
  }) => void
}
