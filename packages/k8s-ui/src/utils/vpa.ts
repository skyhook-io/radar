import type { ResourceRef } from '../types'
import { CORE_RESOURCES } from './api-resources'
import { objectReferenceToResourceRef } from './navigation'
import { isApiGroup } from '../components/resources/resource-utils-cnpg'

export type ContainerRequests = Record<string, { cpu?: string; memory?: string }>

/** The workload a VPA's targetRef names, with built-in groups filled in. */
export function vpaTargetRef(vpa: any): ResourceRef | null {
  const targetRef = vpa?.spec?.targetRef || {}
  const builtin = !targetRef.apiVersion ? CORE_RESOURCES.find(resource => resource.kind === targetRef.kind) : undefined
  const builtinAPIVersion = builtin
    ? (builtin.group ? `${builtin.group}/${builtin.version}` : builtin.version)
    : targetRef.kind === 'ReplicationController' ? 'v1' : undefined
  return objectReferenceToResourceRef({
    ...targetRef,
    apiVersion: targetRef.apiVersion || builtinAPIVersion,
    namespace: vpa?.metadata?.namespace,
  })
}

/** Declared requests per container of a VPA's target, or undefined when the
 * target doesn't carry a pod template Radar can read. These are what the spec
 * asks for; pods an updating VPA has resized may differ. */
export function vpaTargetRequests(target: any): ContainerRequests | undefined {
  if (!target?.spec) return undefined
  if (target.kind === 'Cluster' && isApiGroup(target.apiVersion, 'postgresql.cnpg.io')) {
    return { postgres: pick(target.spec.resources?.requests) }
  }
  const podSpec = target.spec.template?.spec
  if (!Array.isArray(podSpec?.containers)) return undefined
  // Init containers too: sidecars (restartPolicy Always) are among them.
  const containers = [...(podSpec.initContainers ?? []), ...podSpec.containers]
  return Object.fromEntries(containers.map((c: any) => [c.name, pick(c.resources?.requests)]))
}

function pick(requests: any): { cpu?: string; memory?: string } {
  const out: { cpu?: string; memory?: string } = {}
  if (requests?.cpu) out.cpu = String(requests.cpu)
  if (requests?.memory) out.memory = String(requests.memory)
  return out
}

/** A VPA's recommended target per container, from its status. */
export function vpaRecommendedTargets(vpa: any): ContainerRequests {
  const recs = vpa?.status?.recommendation?.containerRecommendations
  if (!Array.isArray(recs)) return {}
  return Object.fromEntries(recs.filter((r: any) => r?.containerName && r.target).map((r: any) => [r.containerName, pick(r.target)]))
}
