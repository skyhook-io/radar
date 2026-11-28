// Portable wire contracts for Radar's typed reviewed resource actions.
// Mirrors pkg/resourceactions (Go); both sides are verified against
// pkg/resourceactions/testdata/typed_review_fixtures.json.

/** Stable concrete action IDs served by POST /api/resource-actions/{group}/{kind}/{namespace}/{name}/{preview|execute}. */
export const TYPED_REVIEWED_ACTION_IDS = [
  'apps/Deployment/rollback',
  'batch/CronJob/trigger',
  'core/Pod/evict',
] as const

export type TypedReviewedActionID = (typeof TYPED_REVIEWED_ACTION_IDS)[number]

/** Capability projection published on GET /api/capabilities (`reviewedActions`). */
export interface ReviewedActionsCapability {
  contractVersion: number
  actions: string[]
}

/**
 * Verified original Kubernetes object as observed prior to mutation for a typed
 * reviewed action. On execute responses, `resourceVersion` and `generation`
 * retain the pre-write reviewed source while nested mutation results (such as
 * `DeploymentRollbackResult`) carry their post-write stored version.
 */
export interface ReviewedActionTarget {
  /** Canonical Kubernetes API group ("" for the core API group). */
  group: string
  kind: string
  namespace: string
  name: string
  uid: string
  resourceVersion: string
  generation?: number
}

// --- Action-specific request parameters ---

export interface DeploymentRollbackParams {
  revision: number
}

export interface CronJobTriggerExecuteParams {
  jobName: string
}

// --- Action-specific preview changes ---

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
}

export interface PodEvictResult {
  accepted: true
}

// --- Discriminated unions (discriminated solely by `actionId`) ---

/**
 * Token-free projection of a typed review preview containing only the portable
 * action facts (`actionId`, `target`, `change`). Used by Hub Web, which holds
 * its own approval token and never receives the cluster `reviewToken`.
 */
export interface TypedReviewDetailsEnvelope<ID extends TypedReviewedActionID, Change> {
  actionId: ID
  target: ReviewedActionTarget
  change: Change
}

export type DeploymentRollbackDetails = TypedReviewDetailsEnvelope<
  'apps/Deployment/rollback',
  DeploymentRollbackPreviewChange
>

export type CronJobTriggerDetails = TypedReviewDetailsEnvelope<
  'batch/CronJob/trigger',
  CronJobTriggerPreviewChange
>

export type PodEvictDetails = TypedReviewDetailsEnvelope<
  'core/Pod/evict',
  PodEvictPreviewChange
>

export type TypedReviewDetails =
  | DeploymentRollbackDetails
  | CronJobTriggerDetails
  | PodEvictDetails

export interface TypedReviewPreviewEnvelope<ID extends TypedReviewedActionID, Change>
  extends TypedReviewDetailsEnvelope<ID, Change> {
  reviewToken: string
}

export type DeploymentRollbackPreview = TypedReviewPreviewEnvelope<
  'apps/Deployment/rollback',
  DeploymentRollbackPreviewChange
>

export type CronJobTriggerPreview = TypedReviewPreviewEnvelope<
  'batch/CronJob/trigger',
  CronJobTriggerPreviewChange
>

export type PodEvictPreview = TypedReviewPreviewEnvelope<
  'core/Pod/evict',
  PodEvictPreviewChange
>

export type TypedReviewPreview =
  | DeploymentRollbackPreview
  | CronJobTriggerPreview
  | PodEvictPreview

export interface TypedReviewExecuteEnvelope<ID extends TypedReviewedActionID, Result> {
  actionId: ID
  target: ReviewedActionTarget
  result: Result
}

export type DeploymentRollbackExecuteResult = TypedReviewExecuteEnvelope<
  'apps/Deployment/rollback',
  DeploymentRollbackResult
>

export type CronJobTriggerExecuteResult = TypedReviewExecuteEnvelope<
  'batch/CronJob/trigger',
  CronJobTriggerResult
>

export type PodEvictExecuteResult = TypedReviewExecuteEnvelope<
  'core/Pod/evict',
  PodEvictResult
>

export type TypedReviewExecuteResult =
  | DeploymentRollbackExecuteResult
  | CronJobTriggerExecuteResult
  | PodEvictExecuteResult

// --- Runtime guards (parsed-object validation aligned with pkg/resourceactions) ---

const SHA256_DIGEST_RE = /^sha256:[0-9a-f]{64}$/
const REVIEW_TOKEN_RE = /^[0-9a-fA-F]{64}$/
const DNS1123_LABEL_RE = /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$/
const MAX_TRIGGER_JOB_NAME_LENGTH = 63
const MAX_ROLLBACK_CHANGED_PATHS = 32
const MAX_EVICT_DISRUPTION_BUDGETS = 16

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

const TARGET_KEYS = new Set(['group', 'kind', 'namespace', 'name', 'uid', 'resourceVersion', 'generation'])
const DETAILS_ENVELOPE_KEYS = new Set(['actionId', 'target', 'change'])
const PREVIEW_ENVELOPE_KEYS = new Set(['actionId', 'target', 'reviewToken', 'change'])
const EXECUTE_ENVELOPE_KEYS = new Set(['actionId', 'target', 'result'])
const ROLLBACK_PREVIEW_KEYS = new Set(['revision', 'replicaSetName', 'replicaSetUID', 'templateDigest', 'changedPaths', 'changedPathsTruncated'])
const ROLLBACK_RESULT_KEYS = new Set(['revision', 'replicaSetName', 'replicaSetUID', 'templateDigest', 'resourceVersion', 'generation'])
const TRIGGER_PREVIEW_KEYS = new Set(['jobName', 'payloadDigest'])
const TRIGGER_RESULT_KEYS = new Set(['jobNamespace', 'jobName', 'jobUID', 'payloadDigest'])
const EVICT_PREVIEW_KEYS = new Set(['controller', 'nodeName', 'disruption'])
const EVICT_CONTROLLER_KEYS = new Set(['kind', 'name'])
const EVICT_DISRUPTION_KEYS = new Set(['podDisruptionBudgets', 'truncated', 'mayBlock'])
const EVICT_RESULT_KEYS = new Set(['accepted'])

function isReviewedActionTarget(
  value: unknown,
  expectedGroup: string,
  expectedKind: string,
): value is ReviewedActionTarget {
  if (!isRecord(value) || !hasOnlyKeys(value, TARGET_KEYS)) return false
  if (value.group !== expectedGroup || value.kind !== expectedKind) return false
  if (
    !isNonEmptyString(value.namespace) ||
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

function expectedGroupKind(actionId: TypedReviewedActionID): [string, string] {
  switch (actionId) {
    case 'apps/Deployment/rollback':
      return ['apps', 'Deployment']
    case 'batch/CronJob/trigger':
      return ['batch', 'CronJob']
    case 'core/Pod/evict':
      return ['', 'Pod']
  }
}

export function isTypedReviewedActionID(value: unknown): value is TypedReviewedActionID {
  return (
    typeof value === 'string' &&
    (TYPED_REVIEWED_ACTION_IDS as readonly string[]).includes(value)
  )
}

function hasValidTypedReviewTargetAndChange(value: Record<string, unknown>): boolean {
  if (!isTypedReviewedActionID(value.actionId)) return false
  const [group, kind] = expectedGroupKind(value.actionId)
  if (!isReviewedActionTarget(value.target, group, kind)) return false
  if (!isRecord(value.change)) return false

  const c = value.change
  switch (value.actionId) {
    case 'apps/Deployment/rollback':
      return (
        hasOnlyKeys(c, ROLLBACK_PREVIEW_KEYS) &&
        isPositiveSafeInteger(c.revision) &&
        isNonEmptyString(c.replicaSetName) &&
        isNonEmptyString(c.replicaSetUID) &&
        typeof c.templateDigest === 'string' &&
        SHA256_DIGEST_RE.test(c.templateDigest) &&
        isStringArray(c.changedPaths) &&
        c.changedPaths.length > 0 &&
        c.changedPaths.length <= MAX_ROLLBACK_CHANGED_PATHS &&
        (c.changedPathsTruncated === undefined || typeof c.changedPathsTruncated === 'boolean')
      )
    case 'batch/CronJob/trigger':
      return (
        hasOnlyKeys(c, TRIGGER_PREVIEW_KEYS) &&
        isValidJobName(c.jobName) &&
        typeof c.payloadDigest === 'string' &&
        SHA256_DIGEST_RE.test(c.payloadDigest)
      )
    case 'core/Pod/evict': {
      if (!hasOnlyKeys(c, EVICT_PREVIEW_KEYS)) return false
      if (
        !isRecord(c.controller) ||
        !hasOnlyKeys(c.controller, EVICT_CONTROLLER_KEYS) ||
        !isNonEmptyString(c.controller.kind) ||
        !isNonEmptyString(c.controller.name)
      ) {
        return false
      }
      if (c.nodeName !== undefined && !isNonEmptyString(c.nodeName)) return false
      if (c.disruption !== undefined) {
        if (!isRecord(c.disruption) || !hasOnlyKeys(c.disruption, EVICT_DISRUPTION_KEYS)) return false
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
      return true
    }
  }
}

export function isTypedReviewDetails(value: unknown): value is TypedReviewDetails {
  return (
    isRecord(value) &&
    hasOnlyKeys(value, DETAILS_ENVELOPE_KEYS) &&
    hasValidTypedReviewTargetAndChange(value)
  )
}

export function isTypedReviewPreview(value: unknown): value is TypedReviewPreview {
  return (
    isRecord(value) &&
    hasOnlyKeys(value, PREVIEW_ENVELOPE_KEYS) &&
    typeof value.reviewToken === 'string' &&
    REVIEW_TOKEN_RE.test(value.reviewToken) &&
    hasValidTypedReviewTargetAndChange(value)
  )
}

export function isTypedReviewExecuteResult(value: unknown): value is TypedReviewExecuteResult {
  if (!isRecord(value) || !hasOnlyKeys(value, EXECUTE_ENVELOPE_KEYS) || !isTypedReviewedActionID(value.actionId)) return false
  const [group, kind] = expectedGroupKind(value.actionId)
  if (!isReviewedActionTarget(value.target, group, kind)) return false
  if (!isRecord(value.result)) return false

  const r = value.result
  switch (value.actionId) {
    case 'apps/Deployment/rollback':
      return (
        hasOnlyKeys(r, ROLLBACK_RESULT_KEYS) &&
        isPositiveSafeInteger(r.revision) &&
        isNonEmptyString(r.replicaSetName) &&
        isNonEmptyString(r.replicaSetUID) &&
        typeof r.templateDigest === 'string' &&
        SHA256_DIGEST_RE.test(r.templateDigest) &&
        isNonEmptyString(r.resourceVersion) &&
        isPositiveSafeInteger(r.generation)
      )
    case 'batch/CronJob/trigger':
      return (
        hasOnlyKeys(r, TRIGGER_RESULT_KEYS) &&
        r.jobNamespace === value.target.namespace &&
        isValidJobName(r.jobName) &&
        isNonEmptyString(r.jobUID) &&
        r.jobUID !== value.target.uid &&
        typeof r.payloadDigest === 'string' &&
        SHA256_DIGEST_RE.test(r.payloadDigest)
      )
    case 'core/Pod/evict':
      return hasOnlyKeys(r, EVICT_RESULT_KEYS) && r.accepted === true
  }
}
