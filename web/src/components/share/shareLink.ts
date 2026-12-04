import { kindToPluralWithGroup } from '@skyhook-io/k8s-ui/utils/navigation'
import { resourcePath } from '../../utils/navigation'

// Paths here are router-relative (no basename), the shape Radar's own links use.
export interface RouterLocation {
  pathname: string
  search: string
}

export interface ShareSubject {
  kind: string
  group?: string
  namespace?: string
  name: string
}

function withSearch(pathname: string, params: URLSearchParams): string {
  const query = params.toString()
  return query ? `${pathname}?${query}` : pathname
}

/**
 * The link for a resource shown in the side drawer. On /resources the drawer is
 * in the URL, so the address already names it and keeps the list's namespace and
 * filters. Elsewhere (a drawer opened over Topology, a GitOps page) the drawer
 * is not in the URL and the address names the page under it, so the link opens
 * the resource itself.
 */
export function drawerSharePath(subject: ShareSubject, location: RouterLocation): string {
  const params = new URLSearchParams(location.search)
  const plural = kindToPluralWithGroup(subject.kind, subject.group ?? '')
  const named = subject.namespace ? `${subject.namespace}/${subject.name}` : subject.name
  if (
    location.pathname === `/resources/${plural}` &&
    params.get('resource') === named &&
    (params.get('apiGroup') ?? '') === (subject.group ?? '')
  ) {
    return withSearch(location.pathname, params)
  }
  return resourcePath({ kind: subject.kind, group: subject.group, namespace: subject.namespace ?? '', name: subject.name })
}

export function issueSubjectParams(subject: ShareSubject) {
  return {
    kind: subject.kind,
    apiGroup: subject.group ?? '',
    resource: subject.namespace ? `${subject.namespace}/${subject.name}` : subject.name,
  }
}

/** Share a workload issue with its resource identity and the current namespace selection. */
export function issueSharePath(issueId: string, location: RouterLocation, subject?: ShareSubject): string {
  const current = new URLSearchParams(location.search)
  const params = location.pathname === '/issues' ? current : new URLSearchParams()
  const namespaces = current.get('namespaces')
  if (namespaces) params.set('namespaces', namespaces)
  if (subject) {
    for (const [key, value] of Object.entries(issueSubjectParams(subject))) params.set(key, value)
  }
  params.set('issue', issueId)
  return withSearch('/issues', params)
}

/**
 * True when the browser reached Radar on a loopback name, so a copied link opens
 * only on this computer. This is the browser's view, not the listener's: a
 * Radar bound to 0.0.0.0 but opened as localhost still hands out localhost links.
 */
export function isLoopbackHostname(hostname: string): boolean {
  const host = hostname.toLowerCase().replace(/^\[|\]$/g, '')
  if (host === 'localhost' || host.endsWith('.localhost')) return true
  if (host === '::1' || host === '0:0:0:0:0:0:0:1') return true
  return /^127\.\d{1,3}\.\d{1,3}\.\d{1,3}$/.test(host)
}

/**
 * The same view in Radar Cloud. Radar Cloud mounts this app under the cluster's
 * page (/c/<id>), so a Radar path maps onto it unchanged. Query parameters the
 * cluster URL already carries are kept. Anything that isn't a cluster page gets
 * no link.
 */
export function cloudViewUrl(clusterUrl: string, path: string): string | null {
  let base: URL
  try {
    base = new URL(clusterUrl)
  } catch {
    return null
  }
  const cluster = base.pathname.match(/^\/c\/[A-Za-z0-9_-]{1,64}/)?.[0]
  if (!cluster) return null
  const target = new URL(path, 'http://radar.invalid')
  const url = new URL(base.origin)
  url.pathname = `${cluster}${target.pathname === '/' ? '' : target.pathname}`
  const params = new URLSearchParams(base.search)
  // ctx pins a view to the local kubeconfig context; the cluster in Radar
  // Cloud reports its own context, and a page would refuse the local one.
  target.searchParams.forEach((value, key) => {
    if (key !== 'ctx') params.set(key, value)
  })
  url.search = params.toString()
  return url.toString()
}

// Hiding the Radar Cloud option is for good. When storage is blocked it still
// holds for as long as this page is open.
const HIDE_KEY = 'radar.share.cloudOption.hidden'
let hiddenInMemory = false

type StorageLike = Pick<Storage, 'getItem' | 'setItem'>

function defaultStorage(): StorageLike | undefined {
  try {
    return window.localStorage
  } catch {
    return undefined
  }
}

export function isCloudShareHidden(storage: StorageLike | undefined = defaultStorage()): boolean {
  if (hiddenInMemory) return true
  try {
    return storage?.getItem(HIDE_KEY) === 'true'
  } catch {
    return false
  }
}

// Every open share control drops the option at once, not on its next mount.
const listeners = new Set<() => void>()

export function subscribeCloudShareHidden(listener: () => void): () => void {
  listeners.add(listener)
  return () => listeners.delete(listener)
}

export function hideCloudShare(storage: StorageLike | undefined = defaultStorage()): void {
  hiddenInMemory = true
  try {
    storage?.setItem(HIDE_KEY, 'true')
  } catch {
    // Blocked storage: the in-memory flag above carries the choice.
  }
  listeners.forEach((listener) => listener())
}

// The Radar Cloud option rides along with a copy only a few times, then the
// icon just copies. Counted per browser; held in memory when storage is blocked.
const SHOWN_KEY = 'radar.share.cloudOption.shown'
export const CLOUD_SHARE_SHOWS = 3
let shownInMemory: number | null = null

export function cloudShareShows(storage: StorageLike | undefined = defaultStorage()): number {
  if (shownInMemory !== null) return shownInMemory
  try {
    const n = Number(storage?.getItem(SHOWN_KEY))
    return Number.isFinite(n) && n > 0 ? n : 0
  } catch {
    return 0
  }
}

export function noteCloudShareShown(storage: StorageLike | undefined = defaultStorage()): void {
  const n = cloudShareShows(storage) + 1
  shownInMemory = n
  try {
    storage?.setItem(SHOWN_KEY, String(n))
  } catch {
    // Blocked storage: the in-memory count above carries it.
  }
}

export function resetCloudShareHiddenForTests(): void {
  hiddenInMemory = false
  shownInMemory = null
}
