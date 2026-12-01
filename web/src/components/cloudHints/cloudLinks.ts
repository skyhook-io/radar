import { kindToPluralWithGroup } from '../../utils/navigation'
import type { CloudAlertSubject } from './cloudHints'

// Deep links from a Radar that already knows its Radar Cloud cluster.

// Radar Cloud cluster URLs are <origin>/c/<clusterId>.
export function clusterIdFromUrl(url: string | undefined): string | undefined {
  if (!url) return undefined
  try {
    const m = new URL(url).pathname.match(/^\/c\/([A-Za-z0-9_-]{1,64})(?:\/|$)/)
    return m?.[1]
  } catch {
    return undefined
  }
}

// The same resource inside the cluster's page in Radar Cloud, where the team
// can open it. The cluster URL may already carry a query (tracking tags),
// which is kept. Anything that isn't a Radar Cloud cluster page gets no deep
// link.
export function cloudResourceUrl(clusterUrl: string, subject: CloudAlertSubject): string | null {
  const clusterId = clusterIdFromUrl(clusterUrl)
  if (!clusterId) return null
  const url = new URL(clusterUrl)
  const plural = kindToPluralWithGroup(subject.kind, subject.group ?? '')
  url.pathname = `/c/${clusterId}/resources/${encodeURIComponent(plural)}`
  url.searchParams.set('resource', subject.namespace ? `${subject.namespace}/${subject.name}` : subject.name)
  if (subject.group) url.searchParams.set('apiGroup', subject.group)
  else url.searchParams.delete('apiGroup')
  return url.toString()
}
