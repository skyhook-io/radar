import type { GitOpsResourceTree, GitOpsTreeNode, GitOpsTreeRef } from '../../../types/gitops-tree'

// mergeGitOpsTrees joins the two answers Radar Hub has for an Argo CD
// Application that deploys to another cluster:
//
//   controller:  the Argo CD cluster's /api/gitops/tree. The resources Argo CD
//                recorded in the Application, with their sync state.
//   destination: the workload cluster's /api/gitops/managed-resources. A flat
//                list of live objects carrying the Application's tracking
//                metadata, with what each is doing right now.
//
// What Argo CD recorded decides which resources belong to the Application: the
// instance label is also Helm's release-name label, and operators copy it, so
// the destination can return objects Argo CD doesn't manage. When Argo CD has
// recorded nothing, as when it lost access to the destination, the live objects
// are all there is to show, so they are shown with an unknown sync state.

// MergedNodeSource is the value of `node.data._source` after merge.
// Reading it from `data` (the documented extension point on
// GitOpsTreeNode) keeps the canonical type stable while giving
// consumers an explicit, type-checkable routing signal.
export type MergedNodeSource = 'controller' | 'destination'

// Key in node.data for the source tag. Exported so consumers don't
// hard-code the string; if it ever changes, both sides update together.
export const MERGED_NODE_SOURCE_KEY = '_source' as const

function refKey(ref: GitOpsTreeRef): string {
  return `${ref.group ?? ''}/${ref.kind}/${ref.namespace ?? ''}/${ref.name}`
}

// withSource returns a shallow copy of `node` whose data field carries
// the given source tag. Other data keys pass through unchanged.
function withSource(node: GitOpsTreeNode, source: MergedNodeSource): GitOpsTreeNode {
  return {
    ...node,
    data: { ...(node.data ?? {}), [MERGED_NODE_SOURCE_KEY]: source },
  }
}

// What a controller is doing right now (utils/node-activity), and whether the
// object is being deleted, are read on the cluster the object lives on, so for
// a matched node the destination's reading replaces the controller's, absent
// keys included: the controller cluster can't see a remote rollout move, and
// a card being torn down must not read as rolling out.
const LIVE_KEYS = ['rollout', 'awaiting', 'inFlight', 'deletionTimestamp', 'finalizers'] as const

function withLiveActivity(controller: GitOpsTreeNode['data'], destination: GitOpsTreeNode['data']): GitOpsTreeNode['data'] {
  const data = { ...(controller ?? {}) }
  for (const key of LIVE_KEYS) {
    if (destination?.[key] !== undefined) data[key] = destination[key]
    else delete data[key]
  }
  return data
}

export function mergeGitOpsTrees(
  controller: GitOpsResourceTree,
  destination: GitOpsResourceTree | null | undefined,
): GitOpsResourceTree {
  if (!destination) return controller

  const warnings = [...(controller.warnings ?? []), ...(destination.warnings ?? [])]
  const root = withSource(controller.root, 'controller')
  const live = destination.nodes.filter((n) => n.role !== 'root')
  const result = {
    root,
    warnings: warnings.length > 0 ? warnings : undefined,
    // GitOpsTreeGraph recomputes it from the merged nodes.
    summary: undefined,
  }

  if (!controller.nodes.some((n) => n.role === 'declared')) {
    // The prefix keeps ids distinct when an Application deploys another of the
    // same name and namespace.
    const nodes = live.map((n) => withSource({ ...n, id: `dest:${n.id}`, sync: 'Unknown' }, 'destination'))
    return {
      ...result,
      nodes: [root, ...nodes],
      edges: nodes.map((n) => ({ source: root.id, target: n.id, type: 'owns' })),
    }
  }

  const liveByKey = new Map(live.map((n) => [refKey(n.ref), n]))
  const nodes = controller.nodes.map((n) => {
    const dest = liveByKey.get(refKey(n.ref))
    if (!dest) return withSource(n, 'controller')
    // Health provenance travels with the health it describes: when the
    // destination's live health wins, so do its source/reason/message.
    const healthFrom = dest.health ? dest : n
    return withSource({
      ...n,
      health: healthFrom.health,
      healthSource: healthFrom.healthSource,
      healthReason: healthFrom.healthReason,
      healthMessage: healthFrom.healthMessage,
      healthSeverity: healthFrom.healthSeverity,
      info: dest.info ?? n.info,
      topologyStatus: dest.topologyStatus ?? n.topologyStatus,
      data: withLiveActivity(n.data, dest.data),
    }, 'controller')
  })
  return { ...result, nodes, edges: controller.edges }
}
