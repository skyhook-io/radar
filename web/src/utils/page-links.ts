import { useLocation, useNavigate } from 'react-router-dom'

/**
 * The label for "← back" on the page a push lands on: the title of the page
 * being left, which Radar keeps in the document title.
 */
export function currentPageLabel(): string {
  return document.title.replace(/\s*·\s*Radar$/, '') || 'previous page'
}

/**
 * History state for leaving a drawer for an object's page. The page then
 * offers Collapse, back to drawerPath: the list or screen URL with the
 * drawer open, as the router knows it (no basename). It rides along when
 * the page rewrites its own URL, so Collapse never lands on an earlier tab.
 * drawerHistory is the drawer page's own history state, restored on Collapse:
 * a drawer on an object page keeps that page's return label and Collapse.
 */
export function fromDrawerState(drawerPath: string | undefined, returnCtx?: string, drawerHistory?: unknown): { returnLabel: string; returnCtx?: string; drawerPath?: string; drawerHistory?: unknown } {
  return { returnLabel: currentPageLabel(), returnCtx, ...(drawerPath ? { drawerPath, ...(drawerHistory ? { drawerHistory } : {}) } : {}) }
}

/** The drawer page's own history state, to restore with drawerReturnPath. */
export function drawerReturnHistory(state: unknown): unknown {
  return (state as { drawerHistory?: unknown } | null)?.drawerHistory ?? null
}

/** The drawer this page was opened from, in the same cluster context; undefined otherwise. */
export function drawerReturnPath(state: unknown, activeContext?: string): string | undefined {
  const s = state as { drawerPath?: unknown; returnCtx?: string } | null
  if (typeof s?.drawerPath !== 'string') return undefined
  return !s.returnCtx || !activeContext || s.returnCtx === activeContext ? s.drawerPath : undefined
}

/**
 * Radar's Issues page narrowed to all issues for one subject.
 * The subject travels as `resource=ns/name`, never `namespace=`: App reads a bare
 * `namespace` as the view filter, and a URL without `namespaces` clears it.
 */
export function issuesPathForSubject(subject: { kind: string; group?: string; namespace: string; name: string }, viewNamespaces?: string | null): string {
  const params = new URLSearchParams()
  if (viewNamespaces) params.set('namespaces', viewNamespaces)
  params.set('kind', subject.kind)
  if (subject.group) params.set('apiGroup', subject.group)
  params.set('resource', subject.namespace ? `${subject.namespace}/${subject.name}` : subject.name)
  return `/issues?${params}`
}

// A manual selection replaces the deep link so Back still returns to its origin.
export function useClearLinkedIssue() {
  const location = useLocation()
  const navigate = useNavigate()
  return () => {
    const params = new URLSearchParams(location.search)
    if (!params.has('issue')) return
    params.delete('issue')
    navigate({ pathname: location.pathname, search: params.toString(), hash: location.hash }, { replace: true, state: location.state })
  }
}

export const RIGHTSIZING_SCAN_PATH = '/cost/rightsizing'

export function isRightsizingScanPath(pathname: string): boolean {
  return pathname === RIGHTSIZING_SCAN_PATH || pathname === `${RIGHTSIZING_SCAN_PATH}/`
}
