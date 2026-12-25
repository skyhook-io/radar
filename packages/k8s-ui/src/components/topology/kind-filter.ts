import type { NodeKind, TopologyNode } from '../../types'
import { RUN_GROUP_KIND, runGroupRunKind } from '../../utils/topology-run-folding'

/**
 * A ReplicaSet no Deployment or Rollout owns. The server draws it even when
 * ReplicaSets collapse into their workloads, because it is the workload: its
 * pods hang off it, and anything pointing at it needs a node. The ReplicaSet
 * kind is hidden by default to hide the intermediate ones, so until the user
 * chooses otherwise these are shown anyway.
 */
export function isStandaloneReplicaSet(node: TopologyNode): boolean {
  return node.kind === 'ReplicaSet' && (node.data as Record<string, unknown> | undefined)?.standalone === true
}

/**
 * Whether the kind filter shows node. standaloneByDefault: the user hasn't
 * chosen for ReplicaSets yet (the ReplicaSet toggle, Show all, Hide all), so
 * standalone ones show though the kind is off. A run group box stands for
 * Jobs or Workflows, so it follows that kind's toggle.
 */
export function passesKindFilter(node: TopologyNode, visibleKinds: ReadonlySet<NodeKind>, standaloneByDefault: boolean): boolean {
  if (node.kind === RUN_GROUP_KIND) {
    const runKind = runGroupRunKind(node.data)
    return runKind !== undefined && visibleKinds.has(runKind)
  }
  return visibleKinds.has(node.kind) || (standaloneByDefault && isStandaloneReplicaSet(node))
}
