import { useCallback, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { AlertTriangle, Ban, Play } from 'lucide-react'
import {
  DEFAULT_DRAIN_DIALOG_OPTIONS,
  DrainPlanContent,
  RESOURCE_ACTION_IDS,
  ReviewedActionDialog,
  RowActionMenu,
  planMatches,
  useReviewedActionSession,
  type DrainDialogOptions,
  type DrainPlan,
  type ResourceActionClientAdapter,
  type RowActionItem,
} from '@skyhook-io/k8s-ui'
import { getNodeLifecycle } from '@skyhook-io/k8s-ui/utils/node-lifecycle'
import { nvsentinelDrainOwned, nvsentinelQuarantineActive } from '@skyhook-io/k8s-ui/utils/node-faults'
import { isConnectionChangedError, isResourceActionDispatchUncertain, isTargetReplacedError } from '@skyhook-io/k8s-ui/utils/resource-actions'
import type { GPUDeviceRow } from '../../api/gpus'
import { useResource } from '../../api/client'
import { getApiBase } from '../../api/config'
import { useCurrentConnectionId } from '../../api/connectionBinding'
import { checkResourceActionAccess, useResourceActionAdapter } from '../../api/resourceActions'
import { ACCESS_STALE_MS, radarRefusalCopy } from '../resources/KueueWorkloadActiveAction'
import { accessItemState, isReplaced, supports, useDialogLifetime } from './rowActionState'

export type NodeAction = 'cordon' | 'uncordon' | 'drain'
export type StartDeviceAction = (action: NodeAction, row: GPUDeviceRow) => void

export const NODE_ACTION_IDS: Record<NodeAction, string> = {
  cordon: RESOURCE_ACTION_IDS.nodeCordon,
  uncordon: RESOURCE_ACTION_IDS.nodeUncordon,
  drain: RESOURCE_ACTION_IDS.nodeDrain,
}

export interface NodeObject {
  metadata?: { name?: string; uid?: string; annotations?: Record<string, string>; labels?: Record<string, string>; deletionTimestamp?: string }
  spec?: { unschedulable?: boolean; taints?: unknown[] }
  status?: unknown
}

interface AccessState {
  pending: boolean
  value?: string
  radarRefusal?: string
}

export interface DeviceActionInput {
  supported: Record<NodeAction, boolean>
  nodeReadOnly: boolean
  rowUid?: string
  rowUnschedulable?: boolean
  node: { pending: boolean; error: boolean; data?: NodeObject }
  toggleAccess: AccessState
  drainAccess: AccessState
}

export interface DeviceActionEntry {
  action: NodeAction
  label: string
  danger?: boolean
  pending?: boolean
  disabled?: boolean
  disabledReason?: string
}

const disabled = (disabledReason: string) => ({ disabled: true, disabledReason })

// A node only waiting for replacement has no remover at work yet, so it keeps its actions.
function beingRemoved(node: NodeObject | undefined): boolean {
  const lifecycle = node && getNodeLifecycle(node)
  return !!lifecycle?.removing && !lifecycle.pending
}

const REMOVING_REASON = 'This node is being removed; its remover keeps Pods off it and drains it.'
// A second drain would race NVSentinel's own node-drainer.
const QUARANTINED_REASON = 'NVSentinel quarantined this node; its node-drainer evacuates it.'

/** The menu entries for one Devices row, from what the row, the node read and the access checks say. */
export function deviceRowActionEntries(input: DeviceActionInput): DeviceActionEntry[] {
  const data = input.node.data
  const cordoned = data ? !!data.spec?.unschedulable : !!input.rowUnschedulable
  const toggle: NodeAction = cordoned ? 'uncordon' : 'cordon'
  const actions = ([toggle, 'drain'] as const).filter((a) => input.supported[a])
  const replaced = isReplaced(input.rowUid, data?.metadata?.uid)
  // Removal and quarantine are read from the node, so they only apply once it is.
  const removing = beingRemoved(data)
  const quarantined = !!data && nvsentinelDrainOwned(data.metadata?.annotations, data.metadata?.labels)

  return actions.map((action) => {
    const entry = { action, label: action === 'drain' ? 'Drain' : cordoned ? 'Uncordon' : 'Cordon', danger: action === 'drain' }
    const access = action === 'drain' ? input.drainAccess : input.toggleAccess
    if (input.nodeReadOnly) return { ...entry, ...disabled("You don't have permission to read this node.") }
    if (input.node.pending || input.node.error) return { ...entry, ...accessItemState(input.node.pending, undefined, undefined, input.node.error, action) }
    if (replaced) return { ...entry, ...disabled('A different node now has this name. Wait for the list to refresh.') }
    if (removing) return { ...entry, ...disabled(REMOVING_REASON) }
    if (action === 'drain' && quarantined) return { ...entry, ...disabled(QUARANTINED_REASON) }
    return { ...entry, ...accessItemState(access.pending, access.value, access.radarRefusal, false, action, 'this node') }
  })
}

/** Shared by a row (for its menu entries) and the list's dialog, so both read the same cached queries. */
export function useNodeTarget(row: GPUDeviceRow, nodeReadOnly: boolean, adapter: ResourceActionClientAdapter, enabled: boolean) {
  const name = row.nodeName
  const supported: Record<NodeAction, boolean> = {
    cordon: supports(adapter, NODE_ACTION_IDS.cordon),
    uncordon: supports(adapter, NODE_ACTION_IDS.uncordon),
    drain: supports(adapter, NODE_ACTION_IDS.drain),
  }
  const available = !!name && row.nodeAccessible && (supported.cordon || supported.uncordon || supported.drain)
  const active = available && enabled && !nodeReadOnly

  const resource = useResource<NodeObject>('nodes', '', name, undefined, { enabled: active })
  const currentUid = resource.data?.metadata?.uid ?? ''
  const replaced = isReplaced(row.nodeUid, currentUid)
  const uid = replaced ? '' : currentUid
  const cordoned = resource.data ? !!resource.data.spec?.unschedulable : !!row.unschedulable
  const toggle: NodeAction = cordoned ? 'uncordon' : 'cordon'
  const apiBase = getApiBase()
  const headerConnectionId = useCurrentConnectionId(apiBase)
  const connectionId = adapter.getConnectionId ? adapter.getConnectionId() : headerConnectionId
  const accessQuery = (action: NodeAction) => ({
    queryKey: ['resource-action-access', NODE_ACTION_IDS[action], apiBase, connectionId ?? '', '', name, uid],
    queryFn: ({ signal }: { signal: AbortSignal }) =>
      checkResourceActionAccess(NODE_ACTION_IDS[action], { name }, { apiBase, connectionId, signal }),
    enabled: active && !!uid && supported[action],
    staleTime: ACCESS_STALE_MS,
    retry: false,
  })
  const toggleAccess = useQuery(accessQuery(toggle))
  const drainAccess = useQuery(accessQuery('drain'))

  const locator = active ? JSON.stringify([connectionId ?? '', adapter.context ?? '', 'nodes', '', name]) : null
  return {
    name,
    uid,
    available,
    resource,
    quarantined: nvsentinelQuarantineActive(resource.data?.metadata?.annotations),
    drainOwnedByNVSentinel: nvsentinelDrainOwned(resource.data?.metadata?.annotations, resource.data?.metadata?.labels),
    removing: beingRemoved(resource.data),
    locator,
    // The session follows whatever node now has the name, so a refusal
    // because it was replaced stays on screen; the run itself binds `uid`.
    identity: locator && currentUid ? `${locator}/${currentUid}` : null,
    entries: deviceRowActionEntries({
      supported,
      nodeReadOnly,
      rowUid: row.nodeUid,
      rowUnschedulable: row.unschedulable,
      node: { pending: resource.isPending, error: resource.isError, data: resource.data },
      toggleAccess: { pending: !!uid && toggleAccess.isPending, value: toggleAccess.data?.access, radarRefusal: radarRefusalCopy(toggleAccess.data) },
      drainAccess: { pending: !!uid && drainAccess.isPending, value: drainAccess.data?.access, radarRefusal: radarRefusalCopy(drainAccess.data) },
    }),
    // Called as the menu opens, before its queries are enabled.
    recheck: () => {
      if (!available || nodeReadOnly) return
      if (resource.isError || replaced) void resource.refetch()
      for (const [action, access] of [[toggle, toggleAccess], ['drain', drainAccess]] as const) {
        if (uid && supported[action] && (access.isError || Date.now() - access.dataUpdatedAt >= ACCESS_STALE_MS)) void access.refetch()
      }
    },
  }
}

const ICONS = { cordon: Ban, uncordon: Play, drain: AlertTriangle }

/**
 * Holds the review dialog for the GPU Devices list. The list refetches, sorts
 * and pages its rows, so a dialog owned by a row would vanish with it — mid-run,
 * or with an execute error that is shown only inline.
 */
export function useGPUDeviceActionDialog() {
  const adapter = useResourceActionAdapter()
  const [active, setActive] = useState<{ action: NodeAction; row: GPUDeviceRow; seq: number } | null>(null)
  const start = useCallback<StartDeviceAction>((action, row) => setActive((prev) => ({ action, row, seq: (prev?.seq ?? 0) + 1 })), [])
  const done = useCallback(() => setActive(null), [])
  const Dialog = active?.action === 'drain' ? DrainDialog : CordonDialog
  return {
    start,
    dialog: active && <Dialog key={active.seq} action={active.action} row={active.row} adapter={adapter} onDone={done} />,
  }
}

function CordonDialog({ action, row, adapter, onDone }: { action: NodeAction; row: GPUDeviceRow; adapter: ResourceActionClientAdapter; onDone: () => void }) {
  const t = useNodeTarget(row, false, adapter, true)
  const session = useReviewedActionSession(adapter, t.identity, t.locator)
  const cordon = action === 'cordon'
  useDialogLifetime(!!t.identity && !!t.uid, !!session.draft, onDone, () => {
    if (!t.identity) return
    session.start({
      identity: t.identity,
      actionId: NODE_ACTION_IDS[action],
      kind: 'nodes',
      subjectKind: 'Node',
      namespace: '',
      name: t.name,
      uid: t.uid,
      parameters: {},
      title: `${cordon ? 'Cordon' : 'Uncordon'} ${t.name}`,
      fallbackEffect: cordon ? 'Mark the node unschedulable so no new Pods are placed on it.' : 'Mark the node schedulable again.',
      confirmLabel: cordon ? 'Cordon' : 'Uncordon',
      pendingLabel: cordon ? 'Cordoning…' : 'Uncordoning…',
    })
  })
  return (
    <ReviewedActionDialog
      session={session}
      adapter={adapter}
      incompleteReason={t.removing ? REMOVING_REASON : undefined}
      notes={!cordon && t.quarantined ? ['NVSentinel quarantined this node and may cordon it again while the fault lasts.'] : undefined}
    />
  )
}

/** Per-row node actions on the GPU Devices table. Entries the connected Radar does not offer are left out. */
export function GPUDeviceRowActions({ row, nodeReadOnly, onStart }: { row: GPUDeviceRow; nodeReadOnly: boolean; onStart: StartDeviceAction }) {
  const adapter = useResourceActionAdapter()
  // The node and access are read while the menu is open, not for every row on the page.
  const [open, setOpen] = useState(false)
  const [opened, setOpened] = useState(false)
  const target = useNodeTarget(row, nodeReadOnly, adapter, open)
  if (!target.available) return null
  const items: RowActionItem[] = target.entries.map(({ action, ...entry }) => ({
    ...entry,
    key: action,
    icon: ICONS[action],
    onClick: () => onStart(action, row),
  }))

  return (
    <RowActionMenu
      portal
      ariaLabel={`Actions for ${row.nodeName}`}
      items={items}
      onOpenChange={(next) => {
        setOpen(next)
        if (!next) return
        if (opened) target.recheck()
        setOpened(true)
      }}
    />
  )
}

const REVIEWED_DRAIN_CAVEAT =
  'An estimate, not a guarantee: pods, budgets and permissions can change before the drain runs. ' +
  'The drain evicts only the pods in this plan (plus any already terminating) and evicts none if other pods it would evict have arrived on the node since. ' +
  'It waits up to 45 seconds for evictions and pod deletion, retrying when a disruption budget temporarily blocks eviction. ' +
  'A pod covered by more than one budget is refused outright.'

const isRecord = (v: unknown): v is Record<string, unknown> => !!v && typeof v === 'object' && !Array.isArray(v)

/** The drain plan in a drain preview's `detail`, or null when it is missing or not shaped like one. */
export function readDrainPlan(detail: unknown): DrainPlan | null {
  if (!isRecord(detail) || !isRecord(detail.options) || !isRecord(detail.summary)) return null
  const { options, summary } = detail
  const ok =
    typeof detail.node === 'string' &&
    typeof detail.generatedAt === 'string' &&
    typeof detail.pdbsEvaluated === 'boolean' &&
    typeof options.force === 'boolean' &&
    typeof options.deleteEmptyDirData === 'boolean' &&
    ['evict', 'skip', 'mayBlock'].every((k) => typeof summary[k] === 'number') &&
    Array.isArray(detail.pods) &&
    detail.pods.every((p) => isRecord(p) && typeof p.namespace === 'string' && typeof p.name === 'string' && typeof p.outcome === 'string')
  return ok ? (detail as unknown as DrainPlan) : null
}

function DrainDialog({ row, adapter, onDone }: { row: GPUDeviceRow; adapter: ResourceActionClientAdapter; onDone: () => void }) {
  const t = useNodeTarget(row, false, adapter, true)
  const session = useReviewedActionSession(adapter, t.identity, t.locator)
  const [options, setOptions] = useState<DrainDialogOptions>(DEFAULT_DRAIN_DIALOG_OPTIONS)
  useDialogLifetime(!!t.identity && !!t.uid, !!session.draft, onDone, () => {
    if (!t.identity) return
    session.start({
      identity: t.identity,
      actionId: NODE_ACTION_IDS.drain,
      kind: 'nodes',
      subjectKind: 'Node',
      namespace: '',
      name: t.name,
      uid: t.uid,
      parameters: { ...DEFAULT_DRAIN_DIALOG_OPTIONS },
      title: `Drain ${t.name}`,
      fallbackEffect: 'Cordon the node and evict the pods in the plan below.',
      confirmLabel: 'Drain',
      pendingLabel: 'Draining…',
      disruptive: true,
    })
  })

  const draft = session.draft
  const plan = readDrainPlan(draft?.preview?.detail)
  const unreadable = !!draft?.preview && !plan
  // Replacement, a connection change and an uncertain run stay locked; anything else can be previewed again.
  const previewFailed =
    !!draft?.error && !draft.preview && !draft.isPreviewing &&
    !isTargetReplacedError(draft.error) && !isConnectionChangedError(draft.error) && !isResourceActionDispatchUncertain(draft.error)
  // The node may change while the dialog is open; the menu's guards still hold.
  const incompleteReason = t.removing
    ? REMOVING_REASON
    : t.drainOwnedByNVSentinel
      ? QUARANTINED_REASON
      : !draft?.preview
        ? undefined
        : unreadable
          ? 'Could not read the drain plan'
          : !planMatches(plan, t.name, options)
            ? 'Waiting for a plan with these options'
            : undefined
  const changeOptions = (next: DrainDialogOptions) => {
    if (session.isExecuting) return
    setOptions(next)
    session.repreview({ ...next })
  }

  return (
    <ReviewedActionDialog session={session} adapter={adapter} incompleteReason={incompleteReason} dialogClassName="w-full max-w-3xl">
      <DrainPlanContent
        nodeName={t.name}
        plan={plan}
        loading={!!draft?.isPreviewing}
        error={unreadable ? 'Could not read the drain plan in the preview.' : previewFailed ? 'The preview request failed.' : null}
        options={options}
        onOptionsChange={changeOptions}
        planSupported
        onRefreshPlan={() => session.repreview({ ...options })}
        estimateCaveat={REVIEWED_DRAIN_CAVEAT}
      />
    </ReviewedActionDialog>
  )
}
