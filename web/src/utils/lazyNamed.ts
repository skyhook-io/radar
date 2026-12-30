import { lazy, type ComponentType, type LazyExoticComponent } from 'react'

/**
 * Wraps a named-export dynamic import for React.lazy so non-Home views,
 * drawers, overlays, and integration workspaces stay out of the startup bundle.
 */
export function lazyNamed<
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  T extends Record<K, ComponentType<any>>,
  K extends keyof T,
>(loader: () => Promise<T>, exportName: K): LazyExoticComponent<T[K]> {
  return lazy(() => loader().then((mod) => ({ default: mod[exportName] })))
}
