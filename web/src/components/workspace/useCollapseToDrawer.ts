import { useCallback } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { useConnection } from '../../context/ConnectionContext'
import { drawerReturnHistory, drawerReturnPath, fromDrawerState } from '../../utils/page-links'

/**
 * History state for a link that leaves the drawer showing now for an object's
 * page. It records the drawer for Collapse only when the URL can reopen it (a
 * workspace's ?drawer or a list's ?resource), not for a Topology or GitOps peek.
 */
export function useFromDrawerState(): (returnCtx?: string) => ReturnType<typeof fromDrawerState> {
  const { pathname, search, state } = useLocation()
  return useCallback((returnCtx?: string) => {
    const params = new URLSearchParams(search)
    return fromDrawerState(params.has('drawer') || params.has('resource') ? pathname + search : undefined, returnCtx, state)
  }, [pathname, search, state])
}

/**
 * Collapse for an object page opened from a drawer: back to the page and
 * drawer it came from. Undefined when the page was reached any other way
 * (a link, the list, a reload or a shared URL).
 */
export function useCollapseToDrawer(): (() => void) | undefined {
  const location = useLocation()
  const navigate = useNavigate()
  const { connection } = useConnection()
  const path = drawerReturnPath(location.state, connection.context || undefined)
  // Replaces the page's entry, as the regular drawer's collapse does, so Back
  // doesn't reopen the page.
  return path ? () => navigate(path, { replace: true, state: drawerReturnHistory(location.state) }) : undefined
}
