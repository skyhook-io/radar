import { findAPIResourceForRoute, getSkeletonYaml, type APIResource } from '@skyhook-io/k8s-ui'

export { getSkeletonYaml, cleanYamlForDuplicate } from '@skyhook-io/k8s-ui'

/** Kind and starter YAML for a listed kind, at the version and scope the cluster's discovery reports. */
export function starterFor(selected: { name: string; kind: string; group: string }, apiResources: APIResource[] | undefined, namespace?: string): { kind: string; yaml: string } {
  const resource = apiResources?.find(r => r.name === selected.name && r.group === selected.group)
    ?? findAPIResourceForRoute(apiResources, selected.name, selected.group)
  const { kind, group } = resource ?? selected
  return { kind, yaml: getSkeletonYaml(kind, group, { version: resource?.version, namespaced: resource?.namespaced, namespace }) }
}
