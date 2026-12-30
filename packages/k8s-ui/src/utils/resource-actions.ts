import type { Capabilities } from '../types/core'
import type {
  AutoscalerFactController,
  GitOpsFactController,
  KnownResourceActionID,
  ResourceActionClientAdapter,
  ResourceActionDelta,
  ResourceActionErrorEnvelope,
  ResourceActionFact,
  ResourceActionID,
  ResourceActionObjectRef,
  ResourceActionPreviewResponse,
  ResourceActionTarget,
  ResourceActionVerb,
} from '../types/resource-actions'
import type { ActionConfirmResult, ActionWrite } from '../components/shared/ActionConfirmDialog'
import { apiVersionToGroup } from './navigation'
import { gapReasonText } from './read-actions'

export const RESOURCE_ACTION_CONTRACT_VERSION = 1

export const RESOURCE_ACTION_IDS = {
  deploymentScale: 'apps/Deployment/scale',
  statefulSetScale: 'apps/StatefulSet/scale',
  rolloutScale: 'argoproj.io/Rollout/scale',
  deploymentPause: 'apps/Deployment/pause',
  deploymentResume: 'apps/Deployment/resume',
  cronJobSuspend: 'batch/CronJob/suspend',
  cronJobResume: 'batch/CronJob/resume',
  jobSuspend: 'batch/Job/suspend',
  jobResume: 'batch/Job/resume',
  deploymentRestart: 'apps/Deployment/restart',
  statefulSetRestart: 'apps/StatefulSet/restart',
  daemonSetRestart: 'apps/DaemonSet/restart',
  rolloutRestart: 'argoproj.io/Rollout/restart',
  deploymentRollback: 'apps/Deployment/rollback',
  statefulSetRollback: 'apps/StatefulSet/rollback',
  daemonSetRollback: 'apps/DaemonSet/rollback',
  cronJobTrigger: 'batch/CronJob/trigger',
  certificateRenew: 'cert-manager.io/Certificate/renew',
  podEvict: 'core/Pod/evict',
  scaledObjectPause: 'keda.sh/ScaledObject/pause',
  scaledObjectResume: 'keda.sh/ScaledObject/resume',
  sveltosClusterProfilePause: 'config.projectsveltos.io/ClusterProfile/pause',
  sveltosClusterProfileResume: 'config.projectsveltos.io/ClusterProfile/resume',
  sveltosProfilePause: 'config.projectsveltos.io/Profile/pause',
  sveltosProfileResume: 'config.projectsveltos.io/Profile/resume',
  scaledJobPause: 'keda.sh/ScaledJob/pause',
  scaledJobResume: 'keda.sh/ScaledJob/resume',
  kueueWorkloadStop: 'kueue.x-k8s.io/Workload/stop',
  kueueWorkloadResume: 'kueue.x-k8s.io/Workload/resume',
  externalSecretSync: 'external-secrets.io/ExternalSecret/sync',
  pushSecretSync: 'external-secrets.io/PushSecret/sync',
  nodeCordon: 'core/Node/cordon',
  nodeUncordon: 'core/Node/uncordon',
  nodeDrain: 'core/Node/drain',
} as const satisfies Record<string, KnownResourceActionID>

const COVERED_ACTION_ID_SET = new Set<string>(Object.values(RESOURCE_ACTION_IDS))

const CANONICAL_KIND_BY_NAME: Record<string, { group: string; kind: string }> = {
  deployment: { group: 'apps', kind: 'Deployment' },
  deployments: { group: 'apps', kind: 'Deployment' },
  statefulset: { group: 'apps', kind: 'StatefulSet' },
  statefulsets: { group: 'apps', kind: 'StatefulSet' },
  daemonset: { group: 'apps', kind: 'DaemonSet' },
  daemonsets: { group: 'apps', kind: 'DaemonSet' },
  rollout: { group: 'argoproj.io', kind: 'Rollout' },
  rollouts: { group: 'argoproj.io', kind: 'Rollout' },
  cronjob: { group: 'batch', kind: 'CronJob' },
  cronjobs: { group: 'batch', kind: 'CronJob' },
  job: { group: 'batch', kind: 'Job' },
  jobs: { group: 'batch', kind: 'Job' },
  pod: { group: '', kind: 'Pod' },
  pods: { group: '', kind: 'Pod' },
  node: { group: '', kind: 'Node' },
  nodes: { group: '', kind: 'Node' },
}

export interface DeriveResourceActionIdInput {
  kind: string
  group?: string
  apiVersion?: string
  verb: ResourceActionVerb
}

/** Derives an exact `<group>/<Kind>/<verb>` ID for covered first-slice actions; returns null on collisions or uncovered verbs. */
export function deriveResourceActionId({ kind, group, apiVersion, verb }: DeriveResourceActionIdInput): KnownResourceActionID | null {
  const canonical = CANONICAL_KIND_BY_NAME[kind.trim().toLowerCase()]
  if (!canonical) return null
  const resolvedGroup =
    group !== undefined ? (group === 'core' ? '' : group) : apiVersion !== undefined ? apiVersionToGroup(apiVersion) : undefined
  if (resolvedGroup !== canonical.group) return null
  const candidate = `${canonical.group || 'core'}/${canonical.kind}/${verb}`
  return COVERED_ACTION_ID_SET.has(candidate) ? (candidate as KnownResourceActionID) : null
}

export function parseResourceActionId(id: string): { group: string; kind: string; verb: string } | null {
  const parts = id.split('/')
  if (parts.length !== 3 || !parts[0] || !parts[1] || !parts[2]) return null
  return { group: parts[0], kind: parts[1], verb: parts[2] }
}

export function supportsReviewedAction(
  capabilities: Pick<Capabilities, 'features' | 'reviewedActions'> | undefined,
  actionId: ResourceActionID | null | undefined,
): boolean {
  if (!actionId || capabilities?.features?.resourceActions !== true) return false
  const reviewed = capabilities.reviewedActions
  if (!reviewed || reviewed.contractVersion !== RESOURCE_ACTION_CONTRACT_VERSION) return false
  return reviewed.actions.includes(actionId)
}

export type ReviewedActionMode = 'd4' | 'unknown' | 'legacy'

export function resolveReviewedActionMode(
  adapter: ResourceActionClientAdapter | undefined,
  actionId: ResourceActionID | null | undefined,
): ReviewedActionMode {
  if (!adapter || !actionId) return 'legacy'
  if (adapter.support === 'supported' && adapter.supportsAction(actionId)) return 'd4'
  return adapter.support === 'unknown' ? 'unknown' : 'legacy'
}

export function buildResourceActionTarget(target: { namespace?: string; name: string }): ResourceActionTarget {
  const name = target.name.trim()
  const namespace = target.namespace?.trim()
  return namespace ? { namespace, name } : { name }
}

export function resourceActionLockKey(params: {
  actionId: ResourceActionID
  namespace?: string
  name: string
  uid?: string
  connectionId?: string
}): string {
  return JSON.stringify([params.actionId, params.namespace ?? '', params.name, params.uid ?? '', params.connectionId ?? ''])
}

export interface ResourceActionErrorShape {
  code?: string
  retry?: string
  dispatch?: string
  executionId?: string
  status?: number
  envelope?: ResourceActionErrorEnvelope
}

const str = (v: unknown) => (typeof v === 'string' ? v : undefined)

export function readResourceActionError(error: unknown): ResourceActionErrorShape | null {
  if (!error || typeof error !== 'object') return null
  const c = error as ResourceActionErrorShape & { data?: Record<string, unknown> }
  if (c.envelope && typeof c.envelope === 'object') {
    return { ...c.envelope, status: c.status, envelope: c.envelope }
  }
  if (typeof c.code === 'string' || typeof c.dispatch === 'string') {
    return { code: c.code, retry: c.retry, dispatch: c.dispatch, executionId: c.executionId, status: c.status }
  }
  if (c.data && typeof c.data === 'object') {
    return {
      code: str(c.data.code) ?? str(c.data.error_code),
      retry: str(c.data.retry),
      dispatch: str(c.data.dispatch),
      executionId: str(c.data.executionId),
      status: c.status,
    }
  }
  return null
}

/** True when an error means the write may already have been dispatched, keeping Confirm locked. */
export function isResourceActionDispatchUncertain(error: unknown): boolean {
  if (!error) return false
  const info = readResourceActionError(error)
  if (!info) return true
  if (info.code === 'dispatch_unknown') return true
  if (info.dispatch !== undefined) return info.dispatch !== 'not_dispatched'
  return info.status === undefined || info.status >= 500 || info.status === 408
}

export function requiresReapproval(error: unknown): boolean {
  const info = readResourceActionError(error)
  if (!info) return false
  if (info.code === 'target_replaced' || info.code === 'connection_changed') return false
  return info.retry === 'reapprove' && info.dispatch === 'not_dispatched'
}

export function isConnectionChangedError(error: unknown): boolean {
  return readResourceActionError(error)?.code === 'connection_changed'
}

export function isTargetReplacedError(error: unknown): boolean {
  return readResourceActionError(error)?.code === 'target_replaced'
}

export function createTargetReplacedError(): Error {
  return Object.assign(new Error('A different object now has this name. Close and reselect it before trying again.'), {
    code: 'target_replaced',
    retry: 'none',
    dispatch: 'not_dispatched',
    status: 409,
  })
}

export const previewWarnings = (p: ResourceActionPreviewResponse | null | undefined): string[] =>
  (p?.warnings ?? []).map((w) => w.message?.trim() || w.code?.trim() || 'Review action warning before confirming.')

export function previewVisibleWarnings(p: ResourceActionPreviewResponse | null | undefined): string[] {
  if (!p) return []
  return [...new Set([...previewWarnings(p), ...previewFactItems(p.facts).warnings])]
}

export const previewHasWarnings = (p: ResourceActionPreviewResponse | null | undefined): boolean =>
  previewVisibleWarnings(p).length > 0

export interface PreviewDeltaLine {
  object: string
  changeType: string
  path: string
  before?: string
  after?: string
}

export function formatResourceActionObject(ref: ResourceActionObjectRef): string {
  const where = [ref.namespace, ref.name].filter(Boolean).join('/')
  return [ref.kind, where].filter(Boolean).join(' ')
}

// The server's stand-in for a time it only picks when the action runs.
const GENERATED_AT_EXECUTE = '<generated-at-execute>'

export function formatPreviewValue(value: unknown): string {
  if (value === undefined) return 'unset'
  if (value === GENERATED_AT_EXECUTE) return 'the time you confirm'
  if (value === null) return 'null'
  if (typeof value === 'string') return value
  if (typeof value === 'number' || typeof value === 'boolean') return String(value)
  try {
    return JSON.stringify(value)
  } catch {
    return String(value)
  }
}

function formatDelta(d: ResourceActionDelta): { path: string; before?: string; after?: string } {
  return {
    path: d.path.replace(/~1/g, '/').replace(/~0/g, '~'),
    before: d.before == null ? undefined : formatPreviewValue(d.before),
    after: d.after == null ? undefined : formatPreviewValue(d.after),
  }
}

export function previewDeltaLines(preview: ResourceActionPreviewResponse | null | undefined): PreviewDeltaLine[] {
  if (!preview?.changes?.length) return []
  return preview.changes.flatMap((change) => {
    const object = formatResourceActionObject(change.object)
    if (!change.deltas?.length) return [{ object, changeType: change.changeType, path: '' }]
    return change.deltas.map((d) => ({ object, changeType: change.changeType, ...formatDelta(d) }))
  })
}

export function previewWrites(preview: ResourceActionPreviewResponse | null | undefined): ActionWrite[] {
  if (!preview?.changes?.length) return []
  return preview.changes.map((change) => {
    const summary = `${change.changeType} ${formatResourceActionObject(change.object)}`.trim()
    const detail = (change.deltas ?? [])
      .map(formatDelta)
      .map(({ path, before, after }) => {
        if (before !== undefined && after !== undefined) return `${path}: ${before} -> ${after}`
        if (after !== undefined) return `${path} = ${after}`
        if (before !== undefined) return `${path}: ${before} -> unset`
        return path
      })
      .join('\n')
    return detail ? { summary, detail } : { summary }
  })
}

const FACT_LABELS: Record<string, string> = {
  autoscaler: 'autoscaler ownership',
  gitops: 'GitOps ownership',
}

function formatControllerRef(ref: { kind?: unknown; namespace?: unknown; name?: unknown }): string | null {
  const kind = str(ref.kind)
  const name = str(ref.name)
  if (!kind || !name) return null
  const ns = str(ref.namespace)
  return `${kind} ${ns ? `${ns}/${name}` : name}`
}

function readControllers(value: unknown): unknown[] | null {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null
  const controllers = (value as { controllers?: unknown }).controllers
  return Array.isArray(controllers) ? controllers : null
}

function formatAutoscalerFact(value: unknown): string[] {
  const controllers = readControllers(value)
  if (!controllers?.length) return []
  const out: string[] = []
  for (const item of controllers) {
    if (!item || typeof item !== 'object') continue
    const ctrl = item as AutoscalerFactController
    const ref = formatControllerRef(ctrl)
    if (!ref) continue
    out.push(`Managed by ${ref}`)
  }
  return out
}

function gitOpsToolPrefix(group: unknown): string {
  if (typeof group !== 'string') return ''
  if (group === 'argoproj.io') return 'Argo CD '
  if (group.endsWith('.toolkit.fluxcd.io') && group.length > '.toolkit.fluxcd.io'.length) return 'Flux '
  return ''
}

function formatGitOpsFact(value: unknown): string[] {
  const controllers = readControllers(value)
  if (!controllers?.length) return []
  const viaRaw = (value as { via?: unknown }).via
  const viaRef = viaRaw && typeof viaRaw === 'object' ? formatControllerRef(viaRaw as Record<string, unknown>) : null
  const viaSuffix = viaRef ? ` via ${viaRef}` : ''
  const out: string[] = []
  for (const item of controllers) {
    if (!item || typeof item !== 'object') continue
    const ctrl = item as GitOpsFactController
    const ref = formatControllerRef(ctrl)
    if (!ref) continue
    const toolPrefix = gitOpsToolPrefix(ctrl.group)
    const flags = [
      ctrl.auto === true && 'auto-sync on',
      ctrl.selfHeal === true && 'selfHeal on',
      ctrl.prune === true && 'prune on',
      ctrl.suspended === true && 'suspended',
    ].filter(Boolean) as string[]
    out.push(`Managed by ${toolPrefix}${ref}${viaSuffix}${flags.length ? ` (${flags.join(', ')})` : ''}`)
  }
  return out
}

export function previewFactItems(facts: Record<string, ResourceActionFact> | undefined): { warnings: string[]; notes: string[] } {
  const warnings: string[] = []
  const notes: string[] = []
  if (!facts) return { warnings, notes }
  for (const [name, fact] of Object.entries(facts)) {
    if (fact.state === 'incomplete') {
      notes.push(`Could not check ${FACT_LABELS[name] ?? name} (${gapReasonText(fact.reason)}).`)
    } else if (fact.state === 'known' && fact.value != null) {
      if (name === 'autoscaler') warnings.push(...formatAutoscalerFact(fact.value))
      else if (name === 'gitops') warnings.push(...formatGitOpsFact(fact.value))
    }
  }
  return { warnings, notes }
}

const ERROR_TITLES: Record<string, string> = {
  identity_required: 'User identity required',
  forbidden: 'Permission denied',
  target_replaced: 'Target changed',
  preview_mismatch: 'Target changed',
}

const CONNECTION_CHANGED_GUIDANCE = 'Reload or reconnect this view before trying again.'
const TARGET_REPLACED_GUIDANCE = 'Close and reselect it before trying again.'

export function formatResourceActionErrorMessage(error: Error): string {
  if (isResourceActionDispatchUncertain(error)) {
    return error.message || 'Inspect the current state in Kubernetes first, then reload this page and review the action again.'
  }
  if (isConnectionChangedError(error)) {
    const base = error.message?.trim()
    if (!base) return `The active cluster connection changed. ${CONNECTION_CHANGED_GUIDANCE}`
    return /\b(reload|reconnect)\b/i.test(base) ? base : `${base} ${CONNECTION_CHANGED_GUIDANCE}`
  }
  if (isTargetReplacedError(error)) {
    const base = error.message?.trim()
    if (!base) return `A different object now has this name. ${TARGET_REPLACED_GUIDANCE}`
    return /reselect/i.test(base) ? base : `${base} ${TARGET_REPLACED_GUIDANCE}`
  }
  const code = readResourceActionError(error)?.code
  return error.message || (code === 'identity_required' ? 'Sign in with a human user identity to run this action.' : '')
}

export function resourceActionDialogResult(error: Error | null | undefined): ActionConfirmResult | undefined {
  if (!error) return undefined
  const message = formatResourceActionErrorMessage(error)
  if (isResourceActionDispatchUncertain(error)) {
    return {
      state: 'unknown',
      title: 'Radar could not tell whether this took effect',
      message,
    }
  }
  if (isConnectionChangedError(error)) {
    return {
      state: 'error',
      title: 'Cluster connection changed',
      message,
    }
  }
  const code = readResourceActionError(error)?.code
  const title = code ? ERROR_TITLES[code] : undefined
  return title ? { state: 'error', title, message } : { state: 'error', message }
}
