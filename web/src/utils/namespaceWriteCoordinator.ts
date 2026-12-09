import { useSyncExternalStore } from 'react'
import { getApiBase } from '../api/config'

export interface NamespaceWriteIntent<T = unknown> {
  namespaces: string[]
  run: () => Promise<T>
  shouldRun?: () => boolean
}

interface QueuedEntry {
  intent: NamespaceWriteIntent<unknown>
  resolve: (value: unknown) => void
  reject: (reason?: unknown) => void
}

interface CoordinatorState {
  inFlight: boolean
  inFlightKey: string | null
  pending: QueuedEntry | null
  listeners: Set<() => void>
}

const states = new Map<string, CoordinatorState>()

function getState(apiBase: string): CoordinatorState {
  let state = states.get(apiBase)
  if (!state) {
    state = {
      inFlight: false,
      inFlightKey: null,
      pending: null,
      listeners: new Set(),
    }
    states.set(apiBase, state)
  }
  return state
}

function notify(state: CoordinatorState) {
  for (const listener of state.listeners) {
    listener()
  }
}

export function canonicalNamespacesKey(namespaces: string[]): string {
  return [...namespaces].sort().join(',')
}

async function drain(apiBase: string, state: CoordinatorState, first: QueuedEntry) {
  state.inFlight = true
  let current: QueuedEntry | null = first
  try {
    while (current) {
      // Never dispatch a queued write after Hub has switched to another
      // cluster's apiBase — useSetActiveNamespace() reads getApiBase() at
      // dispatch time, so running a stale entry would mutate the wrong cluster.
      if (getApiBase() !== apiBase) {
        current.resolve(undefined)
        if (state.pending) {
          const dropped = state.pending
          state.pending = null
          dropped.resolve(undefined)
        }
        break
      }
      if (current.intent.shouldRun && !current.intent.shouldRun()) {
        current.resolve(undefined)
      } else {
        state.inFlightKey = canonicalNamespacesKey(current.intent.namespaces)
        notify(state)
        try {
          const result = await current.intent.run()
          current.resolve(result)
        } catch (err) {
          // Error toasts are owned by useSetActiveNamespace(); resolve callers
          // that explicitly await the promise via reject only if observed.
          current.reject(err)
        }
      }
      const queued = state.pending
      state.pending = null
      if (!queued) break
      current = queued
    }
  } finally {
    state.inFlight = false
    state.inFlightKey = null
    notify(state)
    if (state.pending) {
      const next = state.pending
      state.pending = null
      if (getApiBase() === apiBase) {
        void drain(apiBase, state, next)
      } else {
        next.resolve(undefined)
      }
    }
  }
}

/**
 * Serializes and coalesces namespace preference writes per cluster (apiBase)
 * across all entry points (URL/history sync, App controls, and header
 * NamespaceSwitcher). When a write is already in flight, any newer intent
 * replaces the pending slot at origination time so an older queued write can
 * never dispatch after a newer picker, clear, or navigation choice. Queued
 * writes are discarded automatically if getApiBase() switches to another
 * cluster before dispatch.
 */
export function enqueueNamespaceWrite<T = unknown>(
  intent: NamespaceWriteIntent<T>,
  apiBase = getApiBase(),
): Promise<T | undefined> {
  const state = getState(apiBase)
  if (getApiBase() !== apiBase) {
    return Promise.resolve(undefined)
  }
  return new Promise<T | undefined>((resolve, reject) => {
    const entry: QueuedEntry = {
      intent: intent as NamespaceWriteIntent<unknown>,
      resolve: resolve as (value: unknown) => void,
      reject,
    }
    if (state.inFlight) {
      if (state.pending) {
        state.pending.resolve(undefined)
      }
      state.pending = entry
      notify(state)
      return
    }
    void drain(apiBase, state, entry)
  })
}

/** Drops any queued (not yet dispatched) namespace write for the given cluster. */
export function cancelPendingNamespaceWrites(apiBase = getApiBase()): void {
  const state = states.get(apiBase)
  if (!state || !state.pending) return
  const dropped = state.pending
  state.pending = null
  dropped.resolve(undefined)
  notify(state)
}

export function getInFlightNamespaceKey(apiBase = getApiBase()): string | null {
  return states.get(apiBase)?.inFlightKey ?? null
}

export function isNamespaceWriteActive(apiBase = getApiBase()): boolean {
  const state = states.get(apiBase)
  return Boolean(state && (state.inFlight || state.pending !== null))
}

export function useIsNamespaceWriteActive(apiBase = getApiBase()): boolean {
  return useSyncExternalStore(
    (onStoreChange) => {
      const state = getState(apiBase)
      state.listeners.add(onStoreChange)
      return () => {
        state.listeners.delete(onStoreChange)
      }
    },
    () => isNamespaceWriteActive(apiBase),
    () => false,
  )
}
