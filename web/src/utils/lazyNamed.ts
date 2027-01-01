import { lazy, type ComponentType, type LazyExoticComponent } from 'react'

/**
 * Wraps a named-export dynamic import for React.lazy so non-Home views,
 * drawers, overlays, and integration workspaces stay out of the startup bundle.
 *
 * `preload()` fetches the module early. A component that is already loaded then
 * renders without suspending: React holds a Suspense fallback for at least
 * 300ms once shown, even when the module arrives right away.
 */
export function lazyNamed<
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  T extends Record<K, ComponentType<any>>,
  K extends keyof T,
>(loader: () => Promise<T>, exportName: K): LazyExoticComponent<T[K]> & { preload: () => void } {
  type Loaded = { default: T[K] }
  let loaded: Loaded | undefined
  let pending: Promise<Loaded> | undefined
  const load = () => (pending ??= loader().then(
    (mod) => (loaded = { default: mod[exportName] }),
    (err) => {
      pending = undefined
      throw err
    },
  ))
  const component = lazy(() => {
    if (!loaded) return load()
    // React reads a lazy component's status right after calling then(), so one
    // that settles synchronously never suspends.
    const settled = loaded
    return { then: (resolve: (mod: Loaded) => void) => resolve(settled) } as unknown as Promise<Loaded>
  })
  return Object.assign(component, { preload: () => void load().catch(() => {}) })
}
