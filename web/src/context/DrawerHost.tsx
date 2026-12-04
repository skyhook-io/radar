import { createContext, useContext } from 'react'
import { createPortal } from 'react-dom'
import type { ReactNode } from 'react'

/**
 * Where the app's drawers live: the body column that the resource and Helm
 * drawers are positioned in, below the header and clear of a docked panel.
 * A drawer a screen opens itself renders there too; positioned inside the
 * screen, it would take the screen's box and sit below the header twice.
 */
export interface DrawerHost {
  element: HTMLElement | null
  headerHeight?: number
  rightInset: number
}

const DrawerHostContext = createContext<DrawerHost | null>(null)

export const DrawerHostProvider = DrawerHostContext.Provider

export function useDrawerHost(): DrawerHost | null {
  return useContext(DrawerHostContext)
}

/** Renders a drawer in the app's drawer column; outside the app (tests), in place. */
export function InDrawerHost({ host, children }: { host: DrawerHost | null; children: ReactNode }) {
  return host?.element ? createPortal(children, host.element) : <>{children}</>
}
