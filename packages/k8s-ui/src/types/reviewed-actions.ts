// Portable wire contracts for Radar's unified resource action API:
// POST /api/resource-actions/{access,preview,execute}.
// Mirrors pkg/resourceactions (Go); both sides are verified against
// pkg/resourceactions/testdata/typed_review_fixtures.json.

export const SCALAR_RESOURCE_ACTION_IDS = [
  'apps/DaemonSet/restart',
  'apps/Deployment/pause',
  'apps/Deployment/restart',
  'apps/Deployment/resume',
  'apps/Deployment/scale',
  'apps/StatefulSet/restart',
  'apps/StatefulSet/scale',
  'argoproj.io/Rollout/restart',
  'argoproj.io/Rollout/scale',
  'batch/CronJob/resume',
  'batch/CronJob/suspend',
] as const

export type ScalarResourceActionID = (typeof SCALAR_RESOURCE_ACTION_IDS)[number]

export const TYPED_RESOURCE_ACTION_IDS = [
  'apps/Deployment/rollback',
  'batch/CronJob/trigger',
  'core/Pod/evict',
] as const

export type TypedResourceActionID = (typeof TYPED_RESOURCE_ACTION_IDS)[number]

export const RESOURCE_ACTION_IDS = [
  ...SCALAR_RESOURCE_ACTION_IDS,
  ...TYPED_RESOURCE_ACTION_IDS,
] as const

export type ResourceActionID = (typeof RESOURCE_ACTION_IDS)[number]

/** Capability projection published on GET /api/capabilities (`reviewedActions`). */
export interface ReviewedActionsCapability {
  contractVersion: number
  actions: string[]
}

// --- Request envelope types ---

/** Target object reference in a resource action request (group/kind come from actionId). */
export interface ActionTargetRef {
  /** Required for namespaced actions; omitted for cluster-scoped actions. */
  namespace?: string
  name: string
}

/** Preview binding required on execute requests and forbidden on access/preview. */
export interface ActionReviewBinding {
  uid: string
  token: string
  resourceVersion?: string
}

/** Shared request envelope for POST /api/resource-actions/{access,preview,execute}. */
export interface ResourceActionRequest {
  actionId: string
  target: ActionTargetRef
  parameters?: Record<string, unknown>
  review?: ActionReviewBinding
  requireUserIdentity?: boolean
}

// --- Target & access response types ---

/**
 * Verified Kubernetes object as observed prior to mutation.
 * On execute responses, `resourceVersion` and `generation` retain the pre-write
 * observed source while `result` carries post-write stored metadata.
 */
export interface ObservedActionTarget {
  /** Canonical Kubernetes API group ("" for the core API group). */
  group: string
  kind: string
  /** Omitted for cluster-scoped targets. */
  namespace?: string
  name: string
  uid: string
  resourceVersion: string
  generation?: number
}

export type ActionAccessVerdict = 'allowed' | 'denied' | 'unknown'

/** Wire response for POST /api/resource-actions/access. */
export interface ActionAccessResponse {
  actionId: string
  access: ActionAccessVerdict
}

/** Verified execution outcome reported by POST /api/resource-actions/execute. */
export type ActionOutcome = 'stored' | 'created' | 'accepted'

// --- Action-specific request/echoed parameters ---

export interface ScaleParams {
  replicas: number
}

export interface RestartExecuteParams {
  restartAt: string
}

export interface DeploymentRollbackParams {
  revision: number
}

export interface CronJobTriggerExecuteParams {
  jobName: string
}

// --- Action-specific preview changes ---

interface FieldChange {
  field: string
  before: unknown
  after: unknown
  effect?: string
}

export interface DeploymentRollbackPreviewChange {
  /** Selected historical revision number to restore. */
  revision: number
  replicaSetName: string
  replicaSetUID: string
  templateDigest: string
  /** Bounded, redacted field paths with no literal configuration/env/annotation values. */
  changedPaths: string[]
  /** True when additional changed paths were omitted beyond the wire bound. */
  changedPathsTruncated?: boolean
}

export interface CronJobTriggerPreviewChange {
  jobName: string
  payloadDigest: string
}

/** Display label identifying the Pod's managing controller. */
export interface PodControllerRef {
  kind: string
  name: string
}

/**
 * Matching PodDisruptionBudgets observed at preview time without promising
 * execute-time admission. Absence of `disruption` on `PodEvictPreviewChange`
 * means PDB status was not checked or unavailable (never zero matching budgets).
 */
export interface PodDisruptionContext {
  /** Plain PDB names in the Pod's namespace; `[]` means checked with zero matches. */
  podDisruptionBudgets: string[]
  truncated?: boolean
  /** Observational hint that at least one matching PDB currently allows zero disruptions. */
  mayBlock?: boolean
}

export interface PodEvictPreviewChange {
  controller: PodControllerRef
  /** Omitted when the Pod is not yet scheduled onto a node. */
  nodeName?: string
  disruption?: PodDisruptionContext
}

// --- Action-specific execute results ---

export interface FieldChangeResult {
  field: string
  before: unknown
  after: unknown
  effect?: string
  /** Post-write stored resourceVersion on the target object. */
  resourceVersion: string
  /** Post-write stored generation on the target object. */
  generation?: number
}

export interface DeploymentRollbackResult {
  /** Selected historical revision restored; Kubernetes assigns the active revision separately. */
  revision: number
  replicaSetName: string
  replicaSetUID: string
  templateDigest: string
  /** Post-write stored resourceVersion on the Deployment. */
  resourceVersion: string
  /** Post-write stored generation on the Deployment. */
  generation: number
}

export interface CronJobTriggerResult {
  jobNamespace: string
  jobName: string
  jobUID: string
  payloadDigest: string
  /** True when verified via read-only provenance lookup after an ambiguous create response. */
  recovered?: boolean
}

export interface PodEvictResult {
  accepted: true
}

// --- Discriminated unions (discriminated solely by `actionId`) ---

export interface ActionPreviewEnvelope<ID extends ResourceActionID, Change, Params = never> {
  actionId: ID
  target: ObservedActionTarget
  parameters?: Params
  previewToken: string
  change: Change
}

export interface ActionExecuteEnvelope<
  ID extends ResourceActionID,
  Outcome extends ActionOutcome,
  Result,
> {
  actionId: ID
  target: ObservedActionTarget
  outcome: Outcome
  result: Result
}

export type ScalarActionPreview = ActionPreviewEnvelope<
  ScalarResourceActionID,
  FieldChange,
  ScaleParams | RestartExecuteParams
>
export type DeploymentRollbackPreview = ActionPreviewEnvelope<
  'apps/Deployment/rollback',
  DeploymentRollbackPreviewChange,
  DeploymentRollbackParams
>
export type CronJobTriggerPreview = ActionPreviewEnvelope<
  'batch/CronJob/trigger',
  CronJobTriggerPreviewChange,
  CronJobTriggerExecuteParams
>
export type PodEvictPreview = ActionPreviewEnvelope<
  'core/Pod/evict',
  PodEvictPreviewChange
>

export type ActionPreview =
  | ScalarActionPreview
  | DeploymentRollbackPreview
  | CronJobTriggerPreview
  | PodEvictPreview

/**
 * Token-free projection of a preview containing only portable action facts
 * (`actionId`, `target`, optional `parameters`, `change`). Used by Hub Web,
 * which holds its own approval token and never receives `previewToken`.
 */
type PreviewDetails<T> = T extends ActionPreview ? Omit<T, 'previewToken' | 'parameters'> : never
export type ActionPreviewDetails = PreviewDetails<ActionPreview>

export type ScalarActionExecuteResult = ActionExecuteEnvelope<
  ScalarResourceActionID,
  'stored',
  FieldChangeResult
>
export type DeploymentRollbackExecuteResult = ActionExecuteEnvelope<
  'apps/Deployment/rollback',
  'stored',
  DeploymentRollbackResult
>
export type CronJobTriggerExecuteResult = ActionExecuteEnvelope<
  'batch/CronJob/trigger',
  'created',
  CronJobTriggerResult
>
export type PodEvictExecuteResult = ActionExecuteEnvelope<
  'core/Pod/evict',
  'accepted',
  PodEvictResult
>

export type ActionExecuteResult =
  | ScalarActionExecuteResult
  | DeploymentRollbackExecuteResult
  | CronJobTriggerExecuteResult
  | PodEvictExecuteResult

type ResultDetails<T> = T extends ActionExecuteResult ? Omit<T, 'outcome'> : never

/** Verified result facts returned by Hub alongside its workflow outcome. */
export type ActionResultDetails = ResultDetails<ActionExecuteResult>

// --- Runtime guards (additive-field-friendly on responses, strict on parameters & invariants) ---

const SHA256_DIGEST_RE = /^sha256:[0-9a-f]{64}$/
const PREVIEW_TOKEN_RE = /^[0-9a-fA-F]{64}$/
const DNS1123_LABEL_RE = /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/
const RFC3339_UTC_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/
const RFC3339_NANO_UTC_RE = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?Z$/
const MAX_SCALE_REPLICAS = 10000
const MAX_TRIGGER_JOB_NAME_LENGTH = 63
const MAX_ROLLBACK_CHANGED_PATHS = 32
const MAX_EVICT_DISRUPTION_BUDGETS = 16

const SCALE_PARAM_KEYS = new Set(['replicas'])
const RESTART_PARAM_KEYS = new Set(['restartAt'])
const ROLLBACK_PARAM_KEYS = new Set(['revision'])
const TRIGGER_PARAM_KEYS = new Set(['jobName'])

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function hasOnlyKeys(obj: Record<string, unknown>, allowed: ReadonlySet<string>): boolean {
  for (const key of Object.keys(obj)) {
    if (!allowed.has(key)) return false
  }
  return true
}

function isNonEmptyString(value: unknown): value is string {
  return typeof value === 'string' && value.trim().length > 0
}

function isValidJobName(value: unknown): value is string {
  if (typeof value !== 'string' || value.length === 0 || value.length > MAX_TRIGGER_JOB_NAME_LENGTH) {
    return false
  }
  return value.split('.').every((label) => DNS1123_LABEL_RE.test(label))
}

function isPositiveSafeInteger(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value > 0
}

function isNonNegativeSafeInteger(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0
}

function isStringArray(value: unknown): value is string[] {
  return Array.isArray(value) && value.every((item) => isNonEmptyString(item))
}

function isValidRestartMarker(actionId: ResourceActionID, value: unknown): value is string {
  if (typeof value !== 'string') return false
  const re = actionId === 'argoproj.io/Rollout/restart' ? RFC3339_UTC_RE : RFC3339_NANO_UTC_RE
  return re.test(value) && !Number.isNaN(Date.parse(value))
}

interface ActionMeta {
  group: string
  kind: string
  namespaced: boolean
  outcome: ActionOutcome
  family: 'scale' | 'bool-toggle' | 'restart' | 'rollback' | 'trigger' | 'evict'
}

const ACTION_META: Record<ResourceActionID, ActionMeta> = {
  'apps/DaemonSet/restart': { group: 'apps', kind: 'DaemonSet', namespaced: true, outcome: 'stored', family: 'restart' },
  'apps/Deployment/pause': { group: 'apps', kind: 'Deployment', namespaced: true, outcome: 'stored', family: 'bool-toggle' },
  'apps/Deployment/restart': { group: 'apps', kind: 'Deployment', namespaced: true, outcome: 'stored', family: 'restart' },
  'apps/Deployment/resume': { group: 'apps', kind: 'Deployment', namespaced: true, outcome: 'stored', family: 'bool-toggle' },
  'apps/Deployment/rollback': { group: 'apps', kind: 'Deployment', namespaced: true, outcome: 'stored', family: 'rollback' },
  'apps/Deployment/scale': { group: 'apps', kind: 'Deployment', namespaced: true, outcome: 'stored', family: 'scale' },
  'apps/StatefulSet/restart': { group: 'apps', kind: 'StatefulSet', namespaced: true, outcome: 'stored', family: 'restart' },
  'apps/StatefulSet/scale': { group: 'apps', kind: 'StatefulSet', namespaced: true, outcome: 'stored', family: 'scale' },
  'argoproj.io/Rollout/restart': { group: 'argoproj.io', kind: 'Rollout', namespaced: true, outcome: 'stored', family: 'restart' },
  'argoproj.io/Rollout/scale': { group: 'argoproj.io', kind: 'Rollout', namespaced: true, outcome: 'stored', family: 'scale' },
  'batch/CronJob/resume': { group: 'batch', kind: 'CronJob', namespaced: true, outcome: 'stored', family: 'bool-toggle' },
  'batch/CronJob/suspend': { group: 'batch', kind: 'CronJob', namespaced: true, outcome: 'stored', family: 'bool-toggle' },
  'batch/CronJob/trigger': { group: 'batch', kind: 'CronJob', namespaced: true, outcome: 'created', family: 'trigger' },
  'core/Pod/evict': { group: '', kind: 'Pod', namespaced: true, outcome: 'accepted', family: 'evict' },
}

export function isResourceActionID(value: unknown): value is ResourceActionID {
  return typeof value === 'string' && Object.prototype.hasOwnProperty.call(ACTION_META, value)
}

function isObservedActionTarget(
  value: unknown,
  meta: ActionMeta,
): value is ObservedActionTarget {
  if (!isRecord(value)) return false
  if (value.group !== meta.group || value.kind !== meta.kind) return false
  if (meta.namespaced) {
    if (!isNonEmptyString(value.namespace)) return false
  } else if (value.namespace !== undefined) {
    return false
  }
  if (
    !isNonEmptyString(value.name) ||
    !isNonEmptyString(value.uid) ||
    !isNonEmptyString(value.resourceVersion)
  ) {
    return false
  }
  if (value.generation !== undefined && !isNonNegativeSafeInteger(value.generation)) {
    return false
  }
  return true
}

function hasValidFieldChange(actionId: ResourceActionID, meta: ActionMeta, c: Record<string, unknown>): boolean {
  if (!isNonEmptyString(c.field)) return false
  if (c.effect !== undefined && typeof c.effect !== 'string') return false
  switch (meta.family) {
    case 'scale':
      return isNonNegativeSafeInteger(c.after) && c.after <= MAX_SCALE_REPLICAS
    case 'bool-toggle':
      return typeof c.after === 'boolean'
    case 'restart':
      return isValidRestartMarker(actionId, c.after)
    default:
      return false
  }
}

function hasValidPreviewParameters(
  actionId: ResourceActionID,
  meta: ActionMeta,
  params: unknown,
  change: Record<string, unknown>,
): boolean {
  switch (meta.family) {
    case 'scale':
      return (
        isRecord(params) &&
        hasOnlyKeys(params, SCALE_PARAM_KEYS) &&
        isNonNegativeSafeInteger(params.replicas) &&
        params.replicas <= MAX_SCALE_REPLICAS &&
        params.replicas === change.after
      )
    case 'restart':
      return (
        isRecord(params) &&
        hasOnlyKeys(params, RESTART_PARAM_KEYS) &&
        isValidRestartMarker(actionId, params.restartAt) &&
        params.restartAt === change.after
      )
    case 'rollback':
      return (
        isRecord(params) &&
        hasOnlyKeys(params, ROLLBACK_PARAM_KEYS) &&
        isPositiveSafeInteger(params.revision) &&
        params.revision === change.revision
      )
    case 'trigger':
      return (
        isRecord(params) &&
        hasOnlyKeys(params, TRIGGER_PARAM_KEYS) &&
        isValidJobName(params.jobName) &&
        params.jobName === change.jobName
      )
    case 'bool-toggle':
    case 'evict':
      return params === undefined
  }
}

function hasValidPreviewTargetChange(value: Record<string, unknown>, requireParameters: boolean): boolean {
  if (!isResourceActionID(value.actionId)) return false
  const meta = ACTION_META[value.actionId]
  if (!isObservedActionTarget(value.target, meta)) return false
  if (!isRecord(value.change)) return false

  const c = value.change
  let changeValid = false
  switch (meta.family) {
    case 'scale':
    case 'bool-toggle':
    case 'restart':
      changeValid = hasValidFieldChange(value.actionId, meta, c)
      break
    case 'rollback':
      changeValid = (
        isPositiveSafeInteger(c.revision) &&
        isNonEmptyString(c.replicaSetName) &&
        isNonEmptyString(c.replicaSetUID) &&
        typeof c.templateDigest === 'string' &&
        SHA256_DIGEST_RE.test(c.templateDigest) &&
        isStringArray(c.changedPaths) &&
        c.changedPaths.length > 0 &&
        c.changedPaths.length <= MAX_ROLLBACK_CHANGED_PATHS &&
        c.changedPaths.every((p) => !/[\r\n]/.test(p)) &&
        (c.changedPathsTruncated === undefined || typeof c.changedPathsTruncated === 'boolean')
      )
      break
    case 'trigger':
      changeValid = (
        isValidJobName(c.jobName) &&
        typeof c.payloadDigest === 'string' &&
        SHA256_DIGEST_RE.test(c.payloadDigest)
      )
      break
    case 'evict': {
      if (
        !isRecord(c.controller) ||
        !isNonEmptyString(c.controller.kind) ||
        !isNonEmptyString(c.controller.name)
      ) {
        return false
      }
      if (c.nodeName !== undefined && !isNonEmptyString(c.nodeName)) return false
      if (c.disruption !== undefined) {
        if (!isRecord(c.disruption)) return false
        if (
          !isStringArray(c.disruption.podDisruptionBudgets) ||
          c.disruption.podDisruptionBudgets.length > MAX_EVICT_DISRUPTION_BUDGETS
        ) {
          return false
        }
        if (c.disruption.truncated !== undefined && typeof c.disruption.truncated !== 'boolean') {
          return false
        }
        if (c.disruption.mayBlock !== undefined && typeof c.disruption.mayBlock !== 'boolean') {
          return false
        }
      }
      changeValid = true
      break
    }
  }
  if (!changeValid) return false
  return !requireParameters || hasValidPreviewParameters(value.actionId, meta, value.parameters, c)
}

export function isActionPreviewDetails(value: unknown): value is ActionPreviewDetails {
  if (!isRecord(value)) return false
  if (value.previewToken !== undefined || value.reviewToken !== undefined || value.parameters !== undefined) return false
  return hasValidPreviewTargetChange(value, false)
}

export function isActionPreview(value: unknown): value is ActionPreview {
  return (
    isRecord(value) &&
    typeof value.previewToken === 'string' &&
    PREVIEW_TOKEN_RE.test(value.previewToken) &&
    hasValidPreviewTargetChange(value, true)
  )
}

export function isActionResultDetails(value: unknown): value is ActionResultDetails {
  if (!isRecord(value) || !isResourceActionID(value.actionId)) return false
  const meta = ACTION_META[value.actionId]
  if (!isObservedActionTarget(value.target, meta)) return false
  if (!isRecord(value.result)) return false

  const r = value.result
  switch (meta.family) {
    case 'scale':
    case 'bool-toggle':
    case 'restart':
      return (
        hasValidFieldChange(value.actionId, meta, r) &&
        isNonEmptyString(r.resourceVersion) &&
        (r.generation === undefined || isNonNegativeSafeInteger(r.generation))
      )
    case 'rollback':
      return (
        isPositiveSafeInteger(r.revision) &&
        isNonEmptyString(r.replicaSetName) &&
        isNonEmptyString(r.replicaSetUID) &&
        typeof r.templateDigest === 'string' &&
        SHA256_DIGEST_RE.test(r.templateDigest) &&
        isNonEmptyString(r.resourceVersion) &&
        isPositiveSafeInteger(r.generation)
      )
    case 'trigger':
      return (
        r.jobNamespace === value.target.namespace &&
        isValidJobName(r.jobName) &&
        isNonEmptyString(r.jobUID) &&
        r.jobUID !== value.target.uid &&
        typeof r.payloadDigest === 'string' &&
        SHA256_DIGEST_RE.test(r.payloadDigest) &&
        (r.recovered === undefined || typeof r.recovered === 'boolean')
      )
    case 'evict':
      return r.accepted === true
  }
}

export function isActionExecuteResult(value: unknown): value is ActionExecuteResult {
  if (!isRecord(value)) return false
  const { outcome } = value
  return isActionResultDetails(value) && outcome === ACTION_META[value.actionId].outcome
}

export function isActionAccessResponse(value: unknown): value is ActionAccessResponse {
  return (
    isRecord(value) &&
    isNonEmptyString(value.actionId) &&
    (value.access === 'allowed' || value.access === 'denied' || value.access === 'unknown')
  )
}
