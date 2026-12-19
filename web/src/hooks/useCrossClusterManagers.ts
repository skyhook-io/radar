import { useQuery, useQueryClient, type Query } from '@tanstack/react-query'
import { getApiBase } from '../api/config'
import { useNavCustomization, type CrossClusterManagerRef } from '../context/NavCustomization'

const loggedQueries = new WeakSet<Query>()

export function useCrossClusterManagers(ref: CrossClusterManagerRef | undefined) {
  const { crossClusterManagers } = useNavCustomization()
  const client = useQueryClient()
  const queryKey = ['cross-cluster-managers', getApiBase(), ref]
  const query = useQuery({
    queryKey,
    enabled: Boolean(crossClusterManagers && ref),
    staleTime: 30_000,
    retry: false,
    queryFn: async () => {
      if (!crossClusterManagers || !ref) return []
      try {
        return await crossClusterManagers(ref)
      } catch (error) {
        const entry = client.getQueryCache().find({ queryKey, exact: true })
        if (entry && !loggedQueries.has(entry)) {
          loggedQueries.add(entry)
          console.warn('Cross-cluster manager lookup failed')
        }
        throw error
      }
    },
  })
  return crossClusterManagers && ref && !query.isError ? query.data : undefined
}

export function crossClusterHelmRef(namespace: string, name: string): CrossClusterManagerRef {
  return { kind: 'HelmRelease', group: 'helm.sh', namespace, name }
}

export function useResourceCrossClusterManagers(ref: CrossClusterManagerRef | undefined, copiedSveltosClaim = false) {
  const annotations = ref?.annotations
  const releaseName = annotations?.['meta.helm.sh/release-name']
  const releaseNamespace = annotations?.['meta.helm.sh/release-namespace'] || ref?.namespace
  const helm = useCrossClusterManagers(releaseName && releaseNamespace ? crossClusterHelmRef(releaseNamespace, releaseName) : undefined)
  const raw = useCrossClusterManagers(ref && !copiedSveltosClaim && annotations?.['projectsveltos.io/owner-kind'] ? {
    ...ref,
    annotations: Object.fromEntries(Object.entries(annotations).filter(([key]) => [
      'projectsveltos.io/owner-kind', 'projectsveltos.io/owner-name', 'projectsveltos.io/cluster', 'projectsveltos.io/deploymenttype',
    ].includes(key))),
  } : undefined)
  return { helm, raw }
}
