import { useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Play, Scale, Square } from 'lucide-react'
import {
  RESOURCE_ACTION_IDS,
  ReplicaStepper,
  ReviewedActionDialog,
  RowActionMenu,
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
  isKueueWorkloadActionEligible,
  useKueueWorkloadActiveAction,
  type KueueWorkloadTarget,
} from '../resources/KueueWorkloadActiveAction'

const SCALE_ACTIONS: Record<string, { actionId: string; plural: string }> = {
  Deployment: { actionId: RESOURCE_ACTION_IDS.deploymentScale, plural: 'deployments' },
  StatefulSet: { actionId: RESOURCE_ACTION_IDS.statefulSetScale, plural: 'statefulsets' },
}

const supports = (adapter: ResourceActionClientAdapter, actionId: string) =>
  adapter.support === 'supported' && adapter.supportsAction(actionId)

/** Per-row actions on the GPU Workloads table. Entries the connected Radar does not offer are left out. */
export function GPUWorkloadRowActions({ row }: { row: GPUWorkloadRow }) {
  const adapter = useResourceActionAdapter()
  // Targets and access are read on first open, then kept so a dialog outlives the menu.
  const [opened, setOpened] = useState(false)
  const scale = useRowScale(row, adapter, opened)
  const kueue = useRowKueue(row, adapter, opened)
  const items = [scale.item, kueue.item].filter((item): item is RowActionItem => item !== null)

  // The dialogs portal out of the row, but React still bubbles their clicks to it.
  return (
    <div className="contents" onClick={(e) => e.stopPropagation()}>
      <RowActionMenu
        portal
        ariaLabel={`Actions for ${row.ref.name}`}
        items={items}
        onOpenChange={(open) => open && setOpened(true)}
      />
      {scale.dialog}
      {kueue.dialog}
    </div>
  )
}

function accessItemState(loading: boolean, access: string | undefined, loadError: boolean, verb: string) {
  if (loading) return { pending: true }
  if (loadError) return { disabled: true, disabledReason: `Couldn't read this resource to ${verb} it.` }
  if (access !== 'allowed') {
    return {
      disabled: true,
      disabledReason: access === 'denied' ? `You don't have permission to ${verb} this.` : `Couldn't check your permission to ${verb} this.`,
    }
  }
  return {}
}

function useRowScale(row: GPUWorkloadRow, adapter: ResourceActionClientAdapter, opened: boolean) {
  const spec = row.ref.group === 'apps' ? SCALE_ACTIONS[row.ref.kind] : undefined
  const supported = !!spec && supports(adapter, spec.actionId)
  const namespace = row.ref.namespace ?? ''
  const name = row.ref.name
  const enabled = supported && opened

  const resource = useResource<{ apiVersion?: string; metadata?: { uid?: string }; spec?: { replicas?: number } }>(
    spec?.plural ?? '', namespace, name, 'apps', { enabled },
  )
  const uid = resource.data?.metadata?.uid ?? ''
  const apiBase = getApiBase()
  const headerConnectionId = useCurrentConnectionId(apiBase)
  const connectionId = adapter.getConnectionId ? adapter.getConnectionId() : headerConnectionId
  const access = useQuery({
    queryKey: ['resource-action-access', spec?.actionId, apiBase, connectionId ?? '', namespace, name, uid],
    queryFn: async ({ signal }) => (await checkResourceActionAccess(spec!.actionId, { namespace, name }, { apiBase, connectionId, signal })).access,
    enabled: enabled && !!uid,
    staleTime: 15_000,
    retry: false,
  })

  const currentReplicas = resource.data?.spec?.replicas ?? 1
  const locator = enabled ? JSON.stringify([connectionId ?? '', adapter.context ?? '', spec?.plural, namespace, name]) : null
  const identity = locator && uid ? `${locator}/${uid}` : null
  const session = useReviewedActionSession(adapter, identity, locator)
  const [target, setTarget] = useState(currentReplicas)
  const [baseline, setBaseline] = useState(currentReplicas)
  const targetRef = useRef(currentReplicas)

  if (!supported || !spec) return { item: null, dialog: null }

  const update = (next: number) => {
    const clamped = Math.min(10000, Math.max(0, next))
    targetRef.current = clamped
    setTarget(clamped)
    if (clamped === baseline) session.clearPreview({ replicas: clamped })
    else session.repreview({ replicas: clamped })
  }

  const open = () => {
    if (!identity) return
    setBaseline(currentReplicas)
    setTarget(currentReplicas)
    targetRef.current = currentReplicas
    session.start({
      identity,
      actionId: spec.actionId,
      kind: spec.plural,
      subjectKind: row.ref.kind,
      namespace,
      name,
      uid,
      parameters: { replicas: currentReplicas },
      title: `Scale ${name}`,
      fallbackEffect: `Set desired replicas from ${currentReplicas} to ${currentReplicas}.`,
      confirmLabel: 'Apply',
      pendingLabel: 'Scaling...',
      deferPreview: true,
      successMessage: (parameters) =>
        parameters.replicas === 0 ? 'Scaled to 0. It no longer uses GPUs, so it leaves this list.' : undefined,
    })
  }

  const item: RowActionItem = {
    key: 'scale',
    label: 'Scale',
    icon: Scale,
    onClick: open,
    ...accessItemState(resource.isPending || (!!uid && access.isPending), access.data, resource.isError, 'scale'),
  }
  if (session.isBusy()) item.pending = true

  return {
    item,
    dialog: (
      <ReviewedActionDialog
        session={session}
        adapter={adapter}
        fallbackEffect={`Set desired replicas from ${baseline} to ${target}.`}
        disruptive={target === 0}
        incompleteReason={target === baseline ? 'Choose a different replica count' : undefined}
      >
        <div className="space-y-2">
          <ReplicaStepper value={target} current={baseline} disabled={session.isExecuting} onChange={update} />
        </div>
      </ReviewedActionDialog>
    ),
  }
}

function useRowKueue(row: GPUWorkloadRow, adapter: ResourceActionClientAdapter, opened: boolean) {
  const name = row.kueueWorkload ?? ''
  const namespace = row.ref.namespace ?? ''
  const supported =
    !!name && supports(adapter, RESOURCE_ACTION_IDS.kueueWorkloadStop) && supports(adapter, RESOURCE_ACTION_IDS.kueueWorkloadResume)
  const resource = useResource<KueueWorkloadTarget>('workloads', namespace, name, 'kueue.x-k8s.io', { enabled: supported && opened })
  const workload = resource.data ?? { metadata: { namespace, name } }
  const action = useKueueWorkloadActiveAction(
    workload,
    adapter,
    supported && opened,
    'Stopped in Kueue. It no longer uses GPUs, so it leaves this list.',
  )

  if (!supported) return { item: null, dialog: null }

  const eligible = isKueueWorkloadActionEligible(resource.data)
  const verb = action.stopping ? 'stop' : 'resume'
  const item: RowActionItem = {
    key: 'kueue',
    label: action.stopping ? 'Stop in Kueue' : 'Resume in Kueue',
    icon: action.stopping ? Square : Play,
    onClick: action.openDialog,
    ...(resource.data && !eligible
      ? { disabled: true, disabledReason: 'This Kueue Workload has finished or is being deleted.' }
      : accessItemState(resource.isPending || action.checking, action.access, resource.isError, verb)),
  }
  if (action.busy) item.pending = true
  return { item, dialog: action.dialog }
}
