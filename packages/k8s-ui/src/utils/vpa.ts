import type { ResourceRef } from '../types'
import { CORE_RESOURCES } from './api-resources'
import { objectReferenceToResourceRef } from './navigation'
import { parseQuantity } from './format'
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
  const out: ContainerRequests = {}
  for (const r of recs) {
    if (!r?.containerName || !r.target) continue
    const picked = pick(r.target)
    if (picked.cpu || picked.memory) out[r.containerName] = picked
  }
  return out
}

/** A VPA target in the units rightsizing rows use (the server's FormatObservedValue). */
export function formatVPATarget(resource: 'cpu' | 'memory', target: string): string {
  const value = parseQuantity(target)
  if (value === null) return target
  if (resource === 'cpu' && value < 0.001) return '<1m'
  if (resource === 'cpu') return value < 1 ? `${Math.round(value * 1000)}m` : value.toFixed(2)
  const mib = value / 1024 ** 2
  return mib < 1024 ? `${Math.round(mib)}Mi` : `${(mib / 1024).toFixed(2)}Gi`
}
