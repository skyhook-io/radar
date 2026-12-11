import { useCallback, useEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Play, Scale, Square } from 'lucide-react'
import {
  RESOURCE_ACTION_IDS,
  ReplicaStepper,
  ReviewedActionDialog,
  RowActionMenu,
  manualScaleBlockedReason,
  replicaScalers,
  useReviewedActionSession,
  type ResourceActionClientAdapter,
  type RowActionItem,
} from '@skyhook-io/k8s-ui'
import type { GPUWorkloadRow } from '../../api/gpus'
import { useResource } from '../../api/client'
import { getApiBase } from '../../api/config'
import { useCurrentConnectionId } from '../../api/connectionBinding'
import { checkResourceActionAccess, useResourceActionAdapter } from '../../api/resourceActions'
import {
  ACCESS_STALE_MS,
  isKueueWorkloadActionEligible,
  radarRefusalCopy,
  useKueueWorkloadActiveAction,
  type KueueWorkloadTarget,
} from '../resources/KueueWorkloadActiveAction'

const SCALE_ACTIONS: Record<string, { actionId: string; plural: string }> = {
  Deployment: { actionId: RESOURCE_ACTION_IDS.deploymentScale, plural: 'deployments' },
  StatefulSet: { actionId: RESOURCE_ACTION_IDS.statefulSetScale, plural: 'statefulsets' },
}

const supports = (adapter: ResourceActionClientAdapter, actionId: string) =>
  adapter.support === 'supported' && adapter.supportsAction(actionId)

type RowAction = 'scale' | 'kueue'
export type StartRowAction = (action: RowAction, row: GPUWorkloadRow) => void

/**
 * Holds the review dialog for the GPU Workloads list. The list refetches, sorts
 * and pages its rows, so a dialog owned by a row would vanish with it — mid-run,
 * or with an execute error that is shown only inline.
 */
export function useGPUWorkloadActionDialog() {
  const adapter = useResourceActionAdapter()
  const [active, setActive] = useState<{ action: RowAction; row: GPUWorkloadRow; seq: number } | null>(null)
  const start = useCallback<StartRowAction>((action, row) => setActive((prev) => ({ action, row, seq: (prev?.seq ?? 0) + 1 })), [])
  const done = useCallback(() => setActive(null), [])
  const Dialog = active?.action === 'scale' ? ScaleDialog : KueueDialog
  return {
    start,
    dialog: active && <Dialog key={active.seq} row={active.row} adapter={adapter} onDone={done} />,
  }
}

/** Per-row actions on the GPU Workloads table. Entries the connected Radar does not offer are left out. */
export function GPUWorkloadRowActions({ row, onStart }: { row: GPUWorkloadRow; onStart: StartRowAction }) {
  const adapter = useResourceActionAdapter()
  // Targets and access are read on first open, not for every row on the page.
  const [opened, setOpened] = useState(false)
  const scale = useScaleTarget(row, adapter, opened)
  const kueue = useKueueTarget(row, adapter, opened)
  const items = [scaleItem(scale, () => onStart('scale', row)), kueueItem(kueue, () => onStart('kueue', row))].filter(
    (item): item is RowActionItem => item !== null,
  )

  return (
    <RowActionMenu
      portal
      ariaLabel={`Actions for ${row.ref.name}`}
      items={items}
      onOpenChange={(open) => {
        if (!open) return
        // A denial or failed read from an earlier open shouldn't stick for
        // the life of the row; a fresh answer isn't asked for again.
        if (opened) {
          scale.recheck()
          kueue.recheck()
        }
        setOpened(true)
      }}
    />
  )
}

const REPLACED = { disabled: true, disabledReason: 'A different object now has this name. Wait for the list to refresh.' }

// The list names the object it saw by UID; an older Radar doesn't, and then the name alone binds.
const isReplaced = (expectedUid: string | undefined, uid: string | undefined) => !!expectedUid && !!uid && uid !== expectedUid

// radarRefusal is set when Radar, not the person's own permissions, refuses the action.
function accessItemState(loading: boolean, access: string | undefined, radarRefusal: string | undefined, loadError: boolean, verb: string) {
  if (loading) return { pending: true }
  if (loadError) return { disabled: true, disabledReason: `Couldn't read this resource to ${verb} it.` }
  if (access !== 'allowed') {
    return {
      disabled: true,
      disabledReason: radarRefusal ?? (access === 'denied' ? `You don't have permission to ${verb} this.` : `Couldn't check your permission to ${verb} this.`),
    }
  }
  return {}
}

/** Shared by a row (for its menu entry) and the list's dialog, so both read the same cached queries. */
function useScaleTarget(row: GPUWorkloadRow, adapter: ResourceActionClientAdapter, enabled: boolean) {
  const spec = row.ref.group === 'apps' ? SCALE_ACTIONS[row.ref.kind] : undefined
  const supported = !!spec && supports(adapter, spec.actionId)
  const namespace = row.ref.namespace ?? ''
  const name = row.ref.name
  const active = supported && enabled

  const resource = useResource<{ apiVersion?: string; metadata?: { uid?: string }; spec?: { replicas?: number } }>(
    spec?.plural ?? '', namespace, name, 'apps', { enabled: active },
  )
  const currentUid = resource.data?.metadata?.uid ?? ''
  const replaced = isReplaced(row.uid, currentUid)
  const uid = replaced ? '' : currentUid
  const apiBase = getApiBase()
  const headerConnectionId = useCurrentConnectionId(apiBase)
  const connectionId = adapter.getConnectionId ? adapter.getConnectionId() : headerConnectionId
  const access = useQuery({
    queryKey: ['resource-action-access', spec?.actionId, apiBase, connectionId ?? '', namespace, name, uid],
    queryFn: ({ signal }) => checkResourceActionAccess(spec!.actionId, { namespace, name }, { apiBase, connectionId, signal }),
    enabled: active && !!uid,
    staleTime: ACCESS_STALE_MS,
    retry: false,
  })

  const locator = active ? JSON.stringify([connectionId ?? '', adapter.context ?? '', spec?.plural, namespace, name]) : null
  const scalers = replicaScalers(resource.relationships?.scalers)
  return {
    spec,
    supported,
    namespace,
    name,
    uid,
    replaced,
    blockedReason: scalers ? manualScaleBlockedReason(scalers) : undefined,
    resource,
    access,
    currentReplicas: resource.data?.spec?.replicas ?? 1,
    locator,
    // The session follows whatever object now has the name, so a refusal
    // because it was replaced stays on screen; the run itself binds `uid`.
    identity: locator && currentUid ? `${locator}/${currentUid}` : null,
    recheck: () => {
      if (!active) return
      if (resource.isError || replaced) void resource.refetch()
      if (uid && (access.isError || Date.now() - access.dataUpdatedAt >= ACCESS_STALE_MS)) void access.refetch()
    },
  }
}

function scaleItem(t: ReturnType<typeof useScaleTarget>, onClick: () => void): RowActionItem | null {
  if (!t.supported) return null
  return {
    key: 'scale',
    label: 'Scale',
    icon: Scale,
    onClick,
    ...(t.replaced
      ? REPLACED
      : t.blockedReason
      ? { disabled: true, disabledReason: t.blockedReason }
      : accessItemState(t.resource.isPending || (!!t.uid && t.access.isPending), t.access.data?.access, radarRefusalCopy(t.access.data), t.resource.isError, 'scale')),
  }
}

function ScaleDialog({ row, adapter, onDone }: { row: GPUWorkloadRow; adapter: ResourceActionClientAdapter; onDone: () => void }) {
  const t = useScaleTarget(row, adapter, true)
  const session = useReviewedActionSession(adapter, t.identity, t.locator)
  const [target, setTarget] = useState(t.currentReplicas)
  const [baseline, setBaseline] = useState(t.currentReplicas)
  useDialogLifetime(!!t.identity && !t.replaced && !t.blockedReason, !!session.draft, onDone, () => {
    if (!t.spec || !t.identity) return
    const replicas = t.currentReplicas
    setBaseline(replicas)
    setTarget(replicas)
    session.start({
      identity: t.identity,
      actionId: t.spec.actionId,
      kind: t.spec.plural,
      subjectKind: row.ref.kind,
      namespace: t.namespace,
      name: t.name,
      uid: t.uid,
      parameters: { replicas },
      title: `Scale ${t.name}`,
      fallbackEffect: `Set desired replicas from ${replicas} to ${replicas}.`,
      confirmLabel: 'Apply',
      pendingLabel: 'Scaling...',
      deferPreview: true,
      successMessage: (parameters) =>
        parameters.replicas === 0 ? 'Scaled to 0. It leaves this list once its Pods stop.' : undefined,
    })
  })

  const update = (next: number) => {
    const clamped = Math.min(10000, Math.max(0, next))
    setTarget(clamped)
    if (clamped === baseline) session.clearPreview({ replicas: clamped })
    else session.repreview({ replicas: clamped })
  }

  return (
    <ReviewedActionDialog
      session={session}
      adapter={adapter}
      fallbackEffect={`Set desired replicas from ${baseline} to ${target}.`}
      disruptive={target === 0}
      incompleteReason={t.blockedReason ?? (target === baseline ? 'Choose a different replica count' : undefined)}
    >
      <div className="space-y-2">
        <ReplicaStepper value={target} current={baseline} disabled={session.isExecuting} onChange={update} />
      </div>
    </ReviewedActionDialog>
  )
}

function useKueueTarget(row: GPUWorkloadRow, adapter: ResourceActionClientAdapter, enabled: boolean, stopSuccessMessage?: string) {
  const name = row.kueueWorkload ?? ''
  const namespace = row.ref.namespace ?? ''
  const supported =
    !!name && supports(adapter, RESOURCE_ACTION_IDS.kueueWorkloadStop) && supports(adapter, RESOURCE_ACTION_IDS.kueueWorkloadResume)
  const resource = useResource<KueueWorkloadTarget>('workloads', namespace, name, 'kueue.x-k8s.io', { enabled: supported && enabled })
  const replaced = isReplaced(row.kueueWorkloadUid, resource.data?.metadata?.uid)
  const workload = resource.data || { metadata: { namespace, name } }
  const action = useKueueWorkloadActiveAction(workload, adapter, supported && enabled, stopSuccessMessage, row.kueueWorkloadUid)
  const recheck = () => {
    if (!supported || !enabled) return
    if (resource.isError || replaced) void resource.refetch()
    action.recheckAccess()
  }
  return { supported, replaced, resource, action, recheck }
}

function kueueItem({ supported, replaced, resource, action }: ReturnType<typeof useKueueTarget>, onClick: () => void): RowActionItem | null {
  if (!supported) return null
  const eligible = isKueueWorkloadActionEligible(resource.data)
  const verb = action.stopping ? 'stop' : 'resume'
  return {
    key: 'kueue',
    label: action.stopping ? 'Stop in Kueue' : 'Resume in Kueue',
    icon: action.stopping ? Square : Play,
    onClick,
    ...(replaced
      ? REPLACED
      : resource.data && !eligible
      ? { disabled: true, disabledReason: 'This Kueue Workload has finished or is being deleted.' }
      : accessItemState(resource.isPending || action.checking, action.access, action.blockedReason, resource.isError, verb)),
  }
}

function KueueDialog({ row, adapter, onDone }: { row: GPUWorkloadRow; adapter: ResourceActionClientAdapter; onDone: () => void }) {
  const { replaced, resource, action } = useKueueTarget(row, adapter, true, 'Stopped in Kueue. It leaves this list once its Pods stop.')
  useDialogLifetime(!replaced && isKueueWorkloadActionEligible(resource.data), action.dialogOpen, onDone, action.openDialog)
  return action.dialog
}

/** Starts the session once its target is known, and reports when the dialog has closed. */
function useDialogLifetime(ready: boolean, open: boolean, onDone: () => void, start: () => void) {
  const started = useRef(false)
  const wasOpen = useRef(false)
  useEffect(() => {
    if (!ready || started.current) return
    started.current = true
    start()
    // eslint-disable-next-line react-hooks/exhaustive-deps -- once, when the target is first known
  }, [ready])
  useEffect(() => {
    if (open) wasOpen.current = true
    else if (wasOpen.current) onDone()
  }, [open, onDone])
}
