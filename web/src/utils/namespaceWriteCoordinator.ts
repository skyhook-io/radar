import { useSyncExternalStore } from 'react'
import { getApiBase } from '../api/config'

export interface NamespaceWriteIntent {
  namespaces: string[]
  run: () => Promise<unknown>
  shouldRun?: () => boolean
}

interface CoordinatorState {
  inFlight: boolean
  inFlightKey: string | null
  pending: NamespaceWriteIntent | null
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

async function drain(apiBase: string, state: CoordinatorState, first: NamespaceWriteIntent) {
  state.inFlight = true
  let current: NamespaceWriteIntent | null = first
  try {
    while (current) {
      state.inFlightKey = canonicalNamespacesKey(current.namespaces)
      notify(state)
      try {
        await current.run()
      } catch {
        // Error handling and toasts are owned by useSetActiveNamespace().
      }
      const queued = state.pending
      state.pending = null
      if (!queued) break
      if (queued.shouldRun && !queued.shouldRun()) {
        break
      }
      current = queued
    }
  } finally {
    state.inFlight = false
    state.inFlightKey = null
    notify(state)
    if (state.pending) {
      const next = state.pending
      state.pending = null
      if (!next.shouldRun || next.shouldRun()) {
        void drain(apiBase, state, next)
      }
    }
  }
}

/**
 * Serializes and coalesces namespace preference writes per cluster (apiBase)
 * across all entry points (URL/history sync in App.tsx and header
 * NamespaceSwitcher). When a write is already in flight, any newer intent
 * replaces the pending slot at origination time so an older queued write can
 * never dispatch after a newer picker or navigation choice.
 */
export function enqueueNamespaceWrite(
  intent: NamespaceWriteIntent,
  apiBase = getApiBase(),
): void {
  const state = getState(apiBase)
  if (state.inFlight) {
    state.pending = intent
    notify(state)
    return
  }
  void drain(apiBase, state, intent)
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
