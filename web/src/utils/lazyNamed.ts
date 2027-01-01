import { createElement, lazy, useState, type ComponentProps, type ComponentType } from 'react'

/**
 * Wraps a named-export dynamic import for React.lazy so non-Home views,
 * drawers, overlays, and integration workspaces stay out of the startup bundle.
 *
 * `preload()` fetches the module early. An instance mounted after that renders
 * the component directly instead of suspending: React holds a Suspense fallback
 * for at least 300ms once shown, even when the module arrives right away.
 */
export function lazyNamed<
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  T extends Record<K, ComponentType<any>>,
  K extends keyof T,
>(loader: () => Promise<T>, exportName: K): ComponentType<ComponentProps<T[K]>> & { preload: () => void } {
  let loaded: T[K] | undefined
  let pending: Promise<{ default: T[K] }> | undefined
  const load = () => (pending ??= loader().then(
    (mod) => ({ default: (loaded = mod[exportName]) }),
    (err) => {
      pending = undefined
      throw err
    },
  ))
  const Lazy = lazy(load)
  function LazyNamed(props: ComponentProps<T[K]>) {
    // Chosen once per mount: swapping the type later would remount the content.
    const [Component] = useState(() => (loaded ?? Lazy) as ComponentType<ComponentProps<T[K]>>)
    return createElement(Component, props)
  }
  return Object.assign(LazyNamed, { preload: () => void load().catch(() => {}) })
}
