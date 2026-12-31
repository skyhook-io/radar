import type { Query, QueryClient } from '@tanstack/react-query'
import { isGitOpsCountGroup } from '@skyhook-io/k8s-ui/components/gitops/gitops-count-group'
import { SVELTOS_CONFIG_GROUP } from '@skyhook-io/k8s-ui/components/resources/resource-utils-sveltos'

const FLUX_SOURCES = 'source.toolkit.fluxcd.io'

// Dependencies include Flux sources and the Sveltos objects that determine delivery.
const ROW_KINDS: Record<string, string> = {
  ClusterProfile: SVELTOS_CONFIG_GROUP,
  Profile: SVELTOS_CONFIG_GROUP,
  ClusterSummary: SVELTOS_CONFIG_GROUP,
  SveltosCluster: 'lib.projectsveltos.io',
  Cluster: 'cluster.x-k8s.io',
  Application: 'argoproj.io',
  ApplicationSet: 'argoproj.io',
  Kustomization: 'kustomize.toolkit.fluxcd.io',
  HelmRelease: 'helm.toolkit.fluxcd.io',
  ResourceSet: 'fluxcd.controlplane.io',
  GitRepository: FLUX_SOURCES,
  HelmRepository: FLUX_SOURCES,
  OCIRepository: FLUX_SOURCES,
  Bucket: FLUX_SOURCES,
}

/** Whether a resource change can alter a row of the GitOps table (its rows query is ['gitops-rows-main', …]). */
export function changesGitOpsRow(kind: string, group: string | undefined): boolean {
  return ROW_KINDS[kind] !== undefined && ROW_KINDS[kind] === group
}

/**
 * What a resource change makes stale in the GitOps table: its rows, and on an
 * add or delete its totals. A status update never changes a total.
 */
export function gitopsTableChange(kind: string, group: string | undefined, operation: string): { rows: boolean; counts: boolean } {
  const addsOrDeletes = operation === 'add' || operation === 'delete'
  return {
    rows: changesGitOpsRow(kind, group),
    counts: addsOrDeletes && isGitOpsCountGroup(group, kind),
  }
}

/**
 * Extracts the root resource namespace from `/gitops/detail/<kind>/<ns>/<name>`,
 * returning null for the list view or cluster-scoped routes (`_`).
 */
export function gitopsDetailNamespaceFromPath(pathname: string): string | null {
  const segments = pathname.replace(/^\//, '').split('/').filter(Boolean)
  if (segments[0] !== 'gitops' || segments[1] !== 'detail' || segments.length < 5) {
    return null
  }
  let ns = segments[3] ?? ''
  try {
    ns = decodeURIComponent(ns)
  } catch {
    // keep raw segment on malformed percent-escape
  }
  if (!ns || ns === '_') return null
  return ns
}

/**
 * Whether a `['gitops-insights', kind, namespace, ...]` query key targets a
 * root whose namespace received a Kubernetes Event frame.
 */
export function matchesGitOpsInsightEventNamespace(
  queryKey: readonly unknown[],
  eventNamespaces: string | ReadonlySet<string>,
): boolean {
  if (queryKey[0] !== 'gitops-insights') return false
  const rootNs = queryKey[2]
  if (typeof rootNs !== 'string' || !rootNs) return false
  return typeof eventNamespaces === 'string'
    ? rootNs === eventNamespaces
    : eventNamespaces.has(rootNs)
}

export interface GitOpsInsightsInvalidator {
  invalidate: (queryClient: QueryClient, predicate?: (query: Query) => boolean) => void
  markInactiveStale: (queryClient: QueryClient, predicate: (query: Query) => boolean) => void
  reset: () => void
}

/**
 * Coalesces SSE-driven `['gitops-insights']` refreshes without cancelling an
 * in-flight fetch: marks matching cached entries stale (active and inactive),
 * triggers a non-cancelling refetch for idle active queries, and queues at most
 * one trailing refetch when events arrive while a request is already running.
 */
export function createGitOpsInsightsInvalidator(): GitOpsInsightsInvalidator {
  const trailingHashes = new Set<string>()
  const attachedPromises = new WeakSet<Promise<unknown>>()
  const inactiveStalePromises = new WeakSet<Promise<unknown>>()
  let generation = 0

  const invalidate = (queryClient: QueryClient, predicate?: (query: Query) => boolean) => {
    const gen = generation
    // Mark all matching cached entries (active and inactive) stale in one pass
    // without cancelling any running fetch.
    void queryClient.invalidateQueries({
      queryKey: ['gitops-insights'],
      refetchType: 'none',
      predicate,
    })

    const activeQueries = queryClient
      .getQueryCache()
      .findAll({ queryKey: ['gitops-insights'], type: 'active', predicate })

    for (const q of activeQueries) {
      if (q.state.fetchStatus !== 'fetching') {
        void queryClient.refetchQueries({ queryKey: q.queryKey, exact: true }, { cancelRefetch: false })
        continue
      }

      trailingHashes.add(q.queryHash)
      const inFlight = q.promise
      if (inFlight && !attachedPromises.has(inFlight)) {
        attachedPromises.add(inFlight)
        const runTrailing = () => {
          if (generation !== gen) return
          if (!trailingHashes.delete(q.queryHash)) return
          if (!q.isActive()) {
            // Query unmounted while fetching: re-mark stale after the older
            // response settled so a quick remount fetches post-event data.
            void queryClient.invalidateQueries({ queryKey: q.queryKey, exact: true, refetchType: 'none' })
            return
          }
          void queryClient.refetchQueries({ queryKey: q.queryKey, exact: true }, { cancelRefetch: false })
        }
        void inFlight.then(runTrailing, runTrailing)
      }
    }
  }

  return {
    invalidate,
    markInactiveStale(queryClient, predicate) {
      const gen = generation
      void queryClient.invalidateQueries({
        queryKey: ['gitops-insights'],
        type: 'inactive',
        refetchType: 'none',
        predicate: (q) => !q.isStale() && predicate(q),
      })
      // If an unmounted query still has a non-aborted in-flight fetch, its
      // older response would clear the invalidation when it resolves. Re-mark
      // stale once that promise settles (or refetch once if it remounted).
      const fetchingInactive = queryClient
        .getQueryCache()
        .findAll({ queryKey: ['gitops-insights'], type: 'inactive', fetchStatus: 'fetching', predicate })
      for (const q of fetchingInactive) {
        const inFlight = q.promise
        if (inFlight && !inactiveStalePromises.has(inFlight)) {
          inactiveStalePromises.add(inFlight)
          const reMarkAfterSettle = () => {
            if (generation !== gen) return
            void queryClient.invalidateQueries({ queryKey: q.queryKey, exact: true, refetchType: 'none' })
            if (q.isActive()) {
              void queryClient.refetchQueries({ queryKey: q.queryKey, exact: true }, { cancelRefetch: false })
            }
          }
          void inFlight.then(reMarkAfterSettle, reMarkAfterSettle)
        }
      }
    },
    reset() {
      generation += 1
      trailingHashes.clear()
    },
  }
}
