import { useCallback } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { useConnection } from '../../context/ConnectionContext'
import { drawerReturnPath, fromDrawerState } from '../../utils/page-links'

/** History state for a link that leaves the drawer showing now for an object's page. */
export function useFromDrawerState(): (returnCtx?: string) => ReturnType<typeof fromDrawerState> {
  const { pathname, search } = useLocation()
  return useCallback((returnCtx?: string) => fromDrawerState(pathname + search, returnCtx), [pathname, search])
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
  return path ? () => navigate(path) : undefined
}
