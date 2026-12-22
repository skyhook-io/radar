import { findAPIResourceForRoute, getSkeletonYaml, type APIResource } from '@skyhook-io/k8s-ui'

export { getSkeletonYaml, cleanYamlForDuplicate } from '@skyhook-io/k8s-ui'

/** Starter YAML for a listed kind, at the version and scope the cluster's discovery reports. */
export function starterYaml(kind: { name: string; kind: string; group: string }, apiResources: APIResource[] | undefined, namespace?: string): string {
  const resource = findAPIResourceForRoute(apiResources, kind.name, kind.group)
  return getSkeletonYaml(resource?.kind ?? kind.kind, kind.group, { version: resource?.version, namespaced: resource?.namespaced, namespace })
}
