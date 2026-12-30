import { VELERO_GROUP } from '../components/velero/routes'
import { findAPIResourceForRoute, getSkeletonYaml, type APIResource } from '@skyhook-io/k8s-ui'

export { getSkeletonYaml, cleanYamlForDuplicate } from '@skyhook-io/k8s-ui'

/**
 * Kind and starter YAML for a listed kind, at the version and scope the
 * cluster's discovery reports. It creates in `namespace`, else in the one
 * viewed namespace. Velero reads its objects only where it is installed, which
 * the viewed namespaces don't say, so its kinds ask for that instead.
 */
export function starterFor(selected: { name: string; kind: string; group: string }, apiResources: APIResource[] | undefined, { viewed = [], namespace }: { viewed?: string[]; namespace?: string } = {}): { kind: string; yaml: string } {
  // Only a built-in kind may be found without its group: any other match by name could be another API's kind.
  const resource = apiResources?.find(r => r.name === selected.name && r.group === selected.group)
    ?? findAPIResourceForRoute(undefined, selected.name, selected.group)
  const { kind, group } = resource ?? selected
  const viewedNamespace = viewed.length === 1 ? viewed[0] : undefined
  const fallback = group === VELERO_GROUP ? '<velero-installation-namespace>' : viewedNamespace
  return { kind, yaml: getSkeletonYaml(kind, group, { version: resource?.version, namespaced: resource?.namespaced, namespace: namespace ?? fallback }) }
}
