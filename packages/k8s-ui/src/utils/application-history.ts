import type { ResourceRef, TimelineEvent } from '../types/core'
import { getKindLabel } from './api-resources'
import type { AppHistory, AppHistoryAnchor, AppSourceRef } from './applications'
import { codeChangesOfEvent, RUNNING_CODE_CHANGED_REASON, type AppCodeChange } from './app-code'
import { isProblematicEvent } from './resource-hierarchy'

export type ApplicationHistoryCategory = 'deployment' | 'change' | 'problem'
export type ApplicationHistoryRange = '24h' | '7d' | '30d' | 'all'

export interface ApplicationHistoryItem {
  /** Source record shared by Timeline and Deploys. */
  delivery?: AppHistoryAnchor;
  id: string
  category: ApplicationHistoryCategory
  title: string
  timestamp: string
  detail?: string
  status?: string
  revision?: string
  initiatedBy?: string
  count?: number
  resource?: ResourceRef
  sourceRef?: AppSourceRef
  /** The running-code changes a RunningCodeChanged row records. */
  codeChanges?: AppCodeChange[]
}

const ROOT_RUNTIME_KINDS = new Set([
  'Deployment',
  'DaemonSet',
  'StatefulSet',
  'Rollout',
  'Job',
  'CronJob',
  'Workflow',
  'CronWorkflow',
])

const RELATED_RUNTIME_KINDS = new Set([
  'Service',
  'Ingress',
  'Gateway',
  'ListenerSet',
  'HTTPRoute',
  'GRPCRoute',
  'TCPRoute',
  'UDPRoute',
  'TLSRoute',
  'ConfigMap',
  'Secret',
  'SealedSecret',
  'HorizontalPodAutoscaler',
  'ScaledObject',
  'ScaledJob',
  'PersistentVolumeClaim',
  'PodDisruptionBudget',
  'NetworkPolicy',
  'ServiceAccount',
  'ServiceMonitor',
  'PodMonitor',
])

const NORMAL_BATCH_LIFECYCLE_REASONS = new Set([
  'started',
  'created',
  'completed',
  'complete',
  'successcriteriamet',
])

const CONFIG_DATA_KINDS = new Set(['ConfigMap', 'Secret', 'SealedSecret'])
const CONFIG_DATA_PATH = /^(?:spec\.)?(?:data|stringData|binaryData|encryptedData)(\W|$)/
const EPHEMERAL_RUN_KINDS = new Set(['Job', 'Workflow'])
const SOURCE_BURST_WINDOW_MS = 2 * 60 * 1000

const PROBLEM_TITLES: Record<string, string> = {
  failedscheduling: "Can't be scheduled",
  failedmount: "Volume can't be mounted",
  failedattachvolume: "Volume can't be attached",
  failedpull: 'Image pull failed',
  errimagepull: 'Image pull failed',
  imagepullbackoff: 'Image pull back-off',
  unhealthy: 'Health check failed',
}

function validTimestamp(value: string | undefined): value is string {
  return Boolean(value && !value.startsWith('0001-01-01T00:00:00') && Number.isFinite(new Date(value).getTime()))
}

function sourceMatchesEvent(source: AppSourceRef | undefined, event: TimelineEvent): boolean {
  if (!source) return false
  return source.kind.toLowerCase() === event.kind.toLowerCase()
    && source.namespace === event.namespace
    && source.name === event.name
}

function anchorItem(anchor: AppHistoryAnchor, sourceRef: AppSourceRef | undefined, index: number): ApplicationHistoryItem | null {
  if (!validTimestamp(anchor.timestamp)) return null
  return {
    id: `source:${anchor.type}:${anchor.timestamp}:${anchor.revision ?? index}`,
    category: anchor.type === 'condition' ? 'change' : 'deployment',
    delivery: anchor.type === sourceRef?.type && anchor.revision ? anchor : undefined,
    title: anchor.title,
    timestamp: anchor.timestamp,
    detail: anchor.source || anchor.message,
    status: anchor.status,
    revision: anchor.revision,
    initiatedBy: anchor.initiatedBy,
    sourceRef,
  }
}

function eventTitle(event: TimelineEvent, problem: boolean): string {
  const kind = getKindLabel(event.kind)
  if (problem) {
    const reason = event.reason?.toLowerCase()
    if (reason === 'podscheduled' && event.message?.includes('nodes are available')) return "Can't be scheduled"
    if (reason === 'failedcreate') {
      if (event.kind === 'CronJob' || event.kind === 'CronWorkflow') return 'Scheduled run could not be created'
      if (ROOT_RUNTIME_KINDS.has(event.kind)) return 'Pod could not be created'
      return `${kind} could not create a resource`
    }
    if (EPHEMERAL_RUN_KINDS.has(event.kind)) {
      if (reason === 'backofflimitexceeded') return `${kind} failed after repeated retries`
      if (reason === 'deadlineexceeded') return `${kind} exceeded its deadline`
      if (reason === 'failed') return `${kind} failed`
    }
    return PROBLEM_TITLES[reason ?? ''] ?? event.reason ?? `${kind} needs attention`
  }
  if (event.eventType === 'add') return `${kind} created`
  if (event.eventType === 'delete') return `${kind} deleted`
  if (event.reason === RUNNING_CODE_CHANGED_REASON) {
    return event.diff?.fields.some((f) => isRunningCodePath(f.path) && ([] as Array<{ transition?: string } | undefined>).concat(f.newValue as never)[0]?.transition === 'rolled_back')
      ? 'Running code rolled back'
      : 'Running code changed'
  }
  if (event.reason && event.reason !== 'Update' && event.reason !== 'Updated') return event.reason
  return `${kind} updated`
}

function eventDetail(event: TimelineEvent): string | undefined {
  const message = event.message?.trim()
  const summary = event.diff?.summary?.trim()
  if (message && summary && message !== summary) return `${message} · ${summary}`
  return message || summary || undefined
}

// Recorded running-code rows carry running.<container> instead of a spec path.
function isRunningCodePath(path: string): boolean {
  return path.startsWith('running.')
}

function hasDesiredStateChange(event: TimelineEvent): boolean {
  return Boolean(event.diff?.fields.some(({ path }) => {
    if (path === 'spec' || path.startsWith('spec.')) return true
    if (event.reason === RUNNING_CODE_CHANGED_REASON && isRunningCodePath(path)) return true
    if (!CONFIG_DATA_KINDS.has(event.kind)) return false
    return path === 'immutable' || (event.kind === 'Secret' && path === 'type') || CONFIG_DATA_PATH.test(path)
  }))
}

function hasConfigurationDataChange(event: TimelineEvent): boolean {
  return CONFIG_DATA_KINDS.has(event.kind) && Boolean(event.diff?.fields.some(({ path }) =>
    path === 'immutable' || CONFIG_DATA_PATH.test(path),
  ))
}

function isEphemeralRun(event: TimelineEvent): boolean {
  return EPHEMERAL_RUN_KINDS.has(event.kind) && Boolean(event.owner)
}

function historyEventItem(event: TimelineEvent): ApplicationHistoryItem | null {
  if (!validTimestamp(event.timestamp)) return null
  const unhealthy = event.healthState === 'degraded' || event.healthState === 'unhealthy'
  const leafRuntimeResource = event.kind === 'Pod' || event.kind === 'ReplicaSet'
  const reason = event.reason?.toLowerCase()
  const normalBatchLifecycle = EPHEMERAL_RUN_KINDS.has(event.kind)
    && event.eventType !== 'Warning'
    && Boolean(reason && NORMAL_BATCH_LIFECYCLE_REASONS.has(reason))
  const problem = !normalBatchLifecycle
    && (isProblematicEvent(event) || (unhealthy && (!leafRuntimeResource || Boolean(event.message?.trim()))))
  if (!problem && event.source === 'k8s_event') return null
  if (event.kind === 'Pod' || event.kind === 'ReplicaSet') {
    if (!problem) return null
  } else if (!problem && !ROOT_RUNTIME_KINDS.has(event.kind) && !RELATED_RUNTIME_KINDS.has(event.kind)) {
    return null
  }
  if (!problem && event.eventType === 'update' && !hasDesiredStateChange(event)) return null
  if (!problem && (event.eventType === 'add' || event.eventType === 'delete') && isEphemeralRun(event)) return null
  const resource = problem && event.owner
    ? {
        kind: event.owner.kind,
        namespace: event.namespace,
        name: event.owner.name,
      }
    : {
        kind: event.kind,
        namespace: event.namespace,
        name: event.name,
        group: event.apiVersion?.includes('/') ? event.apiVersion.split('/')[0] : undefined,
      }
  // A code change shows its badge; the summary text would repeat it.
  const codeChanges = !problem ? codeChangesOfEvent(event) : []
  return {
    id: `event:${event.id}`,
    category: problem ? 'problem' : 'change',
    title: eventTitle(event, problem),
    timestamp: event.timestamp,
    detail: codeChanges.length > 0 ? undefined : eventDetail(event),
    count: event.count,
    resource,
    ...(codeChanges.length > 0 ? { codeChanges } : {}),
  }
}

function warningKey(item: ApplicationHistoryItem): string {
  const resource = item.resource
  return `${item.title}\u0000${resource?.kind ?? ''}\u0000${resource?.namespace ?? ''}\u0000${resource?.name ?? ''}\u0000${item.detail ?? ''}`
}

/** One record per change: Argo CD reports its latest sync in both status.history and operationState. */
export function coalesceHistoryAnchors(records: AppHistoryAnchor[]): AppHistoryAnchor[] {
  const anchorsByChange = new Map<string, AppHistoryAnchor>()
  for (const anchor of records) {
    const key = `${anchor.type}\u0000${anchor.title}\u0000${anchor.timestamp}\u0000${anchor.revision ?? ''}`
    const existing = anchorsByChange.get(key)
    if (!existing) {
      anchorsByChange.set(key, anchor)
      continue
    }
    anchorsByChange.set(key, {
      ...existing,
      status: anchor.status ?? existing.status,
      source: existing.source ?? anchor.source,
      git: existing.git ?? anchor.git,
      message: anchor.message ?? existing.message,
      initiatedBy: anchor.initiatedBy ?? existing.initiatedBy,
      startedAt: existing.startedAt ?? anchor.startedAt,
    })
  }
  return [...anchorsByChange.values()]
}

/** Identified releases and syncs for the application's delivery source, newest first. */
export function applicationDeliveryRecords(history: AppHistory | undefined): AppHistoryAnchor[] {
  if (!history?.sourceRef) return []
  return coalesceHistoryAnchors((history.anchors ?? []).filter(record =>
    record.type === history.sourceRef?.type && Boolean(record.revision) && validTimestamp(record.timestamp),
  )).sort((a, b) => Date.parse(b.timestamp!) - Date.parse(a.timestamp!))
}

const IMAGE_EDIT_PATH = /^spec\.template\.spec\.(?:initC|c)ontainers\b.*\bimage$/
const IMAGE_EDIT_LOOKBACK_MS = 60 * 60 * 1000

// An image edit and the Pods starting to run the new image are two rows on
// purpose: a stuck rollout has the edit and no running change. The code row
// names the edit it followed so the two read as one story.
function linkCodeChangesToImageEdits(items: ApplicationHistoryItem[], events: TimelineEvent[]) {
  // Only edits that are rows on screen; one folded into a sync isn't.
  const shown = new Set(items.map((i) => i.id))
  const edits = events
    .filter((e) => shown.has(`event:${e.id}`) && e.eventType === 'update' && e.reason !== RUNNING_CODE_CHANGED_REASON && e.diff?.fields.some((f) => IMAGE_EDIT_PATH.test(f.path)))
    .map((e) => ({ key: `${e.kind}/${e.namespace}/${e.name}`, at: new Date(e.timestamp).getTime() }))
  if (edits.length === 0) return
  const codeEvents = new Map(events.filter((e) => e.reason === RUNNING_CODE_CHANGED_REASON).map((e) => [`event:${e.id}`, e]))
  for (const item of items) {
    const event = codeEvents.get(item.id)
    if (!event) continue
    // A rebuilt change's time is only a lower bound: it can't be placed after an edit.
    if (item.codeChanges?.some((c) => c.approximateTime)) continue
    const at = new Date(item.timestamp).getTime()
    const key = `${event.kind}/${event.namespace}/${event.name}`
    const edit = edits
      .filter((x) => x.key === key && x.at <= at && at - x.at <= IMAGE_EDIT_LOOKBACK_MS)
      .sort((x, y) => y.at - x.at)[0]
    if (!edit) continue
    const when = new Date(edit.at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
    item.detail = item.detail ? `${item.detail} · after the image edit at ${when}` : `After the image edit at ${when}`
  }
}

export function buildApplicationHistoryItems(
  history: AppHistory | undefined,
  events: TimelineEvent[],
): ApplicationHistoryItem[] {
  const anchors = coalesceHistoryAnchors((history?.anchors ?? []).filter((anchor) => validTimestamp(anchor.timestamp)))
    .map((anchor, index) => anchorItem(anchor, history?.sourceRef, index))
    .filter((item): item is ApplicationHistoryItem => item !== null)
  const hasAnchors = anchors.length > 0
  const anchorTimes = anchors.map(({ timestamp }) => new Date(timestamp).getTime())
  const warningItems = new Map<string, ApplicationHistoryItem>()
  const runtimeItems: ApplicationHistoryItem[] = []

  for (const event of events) {
    const item = historyEventItem(event)
    if (!item) continue
    if (item.category !== 'problem' && sourceMatchesEvent(history?.sourceRef, event)) continue
    if (item.category !== 'problem') {
      const eventTime = new Date(item.timestamp).getTime()
      if (!hasConfigurationDataChange(event)
        && event.reason !== RUNNING_CODE_CHANGED_REASON
        && hasAnchors
        && anchorTimes.some((anchorTime) => Math.abs(eventTime - anchorTime) <= SOURCE_BURST_WINDOW_MS)) continue
      runtimeItems.push(item)
      continue
    }
    const key = warningKey(item)
    const existing = warningItems.get(key)
    if (!existing) {
      warningItems.set(key, item)
      continue
    }
    existing.count = Math.max(existing.count ?? 1, item.count ?? 1)
    if (new Date(item.timestamp).getTime() > new Date(existing.timestamp).getTime()) {
      existing.timestamp = item.timestamp
      existing.id = item.id
    }
  }

  linkCodeChangesToImageEdits(runtimeItems, events)

  return [...anchors, ...runtimeItems, ...warningItems.values()].sort((a, b) => {
    const byTime = new Date(b.timestamp).getTime() - new Date(a.timestamp).getTime()
    return byTime || a.id.localeCompare(b.id)
  })
}
