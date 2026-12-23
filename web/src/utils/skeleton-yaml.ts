import { VELERO_GROUP } from '../components/velero/routes'
import { findAPIResourceForRoute, getSkeletonYaml, type APIResource } from '@skyhook-io/k8s-ui'

export { getSkeletonYaml, cleanYamlForDuplicate } from '@skyhook-io/k8s-ui'

/**
 * Kind and starter YAML for a listed kind, at the version and scope the
 * cluster's discovery reports. It creates in `namespace`, else in the one
 * viewed namespace. Velero reads its objects only where it is installed, which
 * the viewed namespaces don't say, so its kinds use only `namespace`.
 */
export function starterFor(selected: { name: string; kind: string; group: string }, apiResources: APIResource[] | undefined, { viewed = [], namespace }: { viewed?: string[]; namespace?: string } = {}): { kind: string; yaml: string } {
  const resource = apiResources?.find(r => r.name === selected.name && r.group === selected.group)
    ?? findAPIResourceForRoute(apiResources, selected.name, selected.group)
  const { kind, group } = resource ?? selected
  const viewedNamespace = viewed.length === 1 && group !== VELERO_GROUP ? viewed[0] : undefined
  return { kind, yaml: getSkeletonYaml(kind, group, { version: resource?.version, namespaced: resource?.namespaced, namespace: namespace ?? viewedNamespace }) }
}
