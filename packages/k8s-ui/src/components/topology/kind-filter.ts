import type { NodeKind, TopologyNode } from '../../types'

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
 * standalone ones show though the kind is off.
 */
export function passesKindFilter(node: TopologyNode, visibleKinds: ReadonlySet<NodeKind>, standaloneByDefault: boolean): boolean {
  return visibleKinds.has(node.kind) || (standaloneByDefault && isStandaloneReplicaSet(node))
}
