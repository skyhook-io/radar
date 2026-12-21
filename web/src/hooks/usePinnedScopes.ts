import { useCallback, useSyncExternalStore } from 'react'

export const PINNED_SCOPES_STORAGE_KEY = 'radar-pinned-scopes'

interface PinnedScopesState {
  contexts: string[]
  namespaces: Record<string, string[]>
}

const EMPTY_NAMESPACES: string[] = []
const EMPTY: PinnedScopesState = { contexts: [], namespaces: {} }
const listeners = new Set<() => void>()

function cleanStrings(value: unknown): string[] {
  if (!Array.isArray(value)) return []
  const seen = new Set<string>()
  for (const item of value) {
    if (typeof item !== 'string') continue
    const trimmed = item.trim()
    if (trimmed) seen.add(trimmed)
  }
  return [...seen]
}

function parseStored(raw: string | null): PinnedScopesState {
  if (!raw) return EMPTY
  let data: unknown
  try {
    data = JSON.parse(raw)
  } catch {
    return EMPTY
  }
  if (!data || typeof data !== 'object' || Array.isArray(data)) return EMPTY
  const record = data as { contexts?: unknown; namespaces?: unknown }
  const contexts = cleanStrings(record.contexts)
  const namespaceEntries: [string, string[]][] = []
  if (
    record.namespaces &&
    typeof record.namespaces === 'object' &&
    !Array.isArray(record.namespaces)
  ) {
    for (const [rawContext, value] of Object.entries(
      record.namespaces as Record<string, unknown>,
    )) {
      const context = rawContext.trim()
      const names = cleanStrings(value)
      if (context && names.length > 0) namespaceEntries.push([context, names])
    }
  }
  return { contexts, namespaces: Object.fromEntries(namespaceEntries) }
}

function readStored(): PinnedScopesState {
  if (typeof window === 'undefined') return EMPTY
  try {
    return parseStored(window.localStorage.getItem(PINNED_SCOPES_STORAGE_KEY))
  } catch {
    return EMPTY
  }
}

let snapshot = readStored()
let storageListenerBound = false

function getSnapshot(): PinnedScopesState {
  return snapshot
}

function getServerSnapshot(): PinnedScopesState {
  return EMPTY
}

function onStorage(event: StorageEvent) {
  if (event.key !== null && event.key !== PINNED_SCOPES_STORAGE_KEY) return
  snapshot = readStored()
  listeners.forEach((listener) => listener())
}

function subscribe(listener: () => void) {
  listeners.add(listener)
  if (!storageListenerBound && typeof window !== 'undefined') {
    window.addEventListener('storage', onStorage)
    storageListenerBound = true
  }
  return () => {
    listeners.delete(listener)
  }
}

function update(updater: (current: PinnedScopesState) => PinnedScopesState) {
  const next = updater(snapshot)
  snapshot = next
  if (typeof window !== 'undefined') {
    try {
      window.localStorage.setItem(
        PINNED_SCOPES_STORAGE_KEY,
        JSON.stringify(next),
      )
    } catch {
      // Keep the in-memory pins for this session when storage is unavailable.
    }
  }
  listeners.forEach((listener) => listener())
}

function toggled(values: string[], value: string): string[] {
  return values.includes(value)
    ? values.filter((item) => item !== value)
    : [...values, value]
}

export function usePinnedScopes() {
  const scopes = useSyncExternalStore(subscribe, getSnapshot, getServerSnapshot)

  const toggleContext = useCallback((context: string) => {
    const name = context.trim()
    if (!name) return
    update((current) => ({
      ...current,
      contexts: toggled(current.contexts, name),
    }))
  }, [])

  const toggleNamespace = useCallback((context: string, namespace: string) => {
    const contextKey = context.trim()
    const name = namespace.trim()
    if (!contextKey || !name) return
    update((current) => {
      const currentNames = Object.prototype.hasOwnProperty.call(
        current.namespaces,
        contextKey,
      )
        ? current.namespaces[contextKey]
        : []
      const nextNames = toggled(currentNames, name)
      if (nextNames.length > 0) {
        return {
          ...current,
          namespaces: { ...current.namespaces, [contextKey]: nextNames },
        }
      }
      return {
        ...current,
        namespaces: Object.fromEntries(
          Object.entries(current.namespaces).filter(
            ([key]) => key !== contextKey,
          ),
        ),
      }
    })
  }, [])

  const pinnedNamespacesFor = useCallback(
    (context: string): string[] => {
      return Object.prototype.hasOwnProperty.call(scopes.namespaces, context)
        ? scopes.namespaces[context]
        : EMPTY_NAMESPACES
    },
    [scopes.namespaces],
  )

  return {
    pinnedContexts: scopes.contexts,
    toggleContext,
    toggleNamespace,
    pinnedNamespacesFor,
  }
}

/** Test hook: clear the snapshot and saved pins. */
export function resetPinnedScopesForTest(): void {
  snapshot = EMPTY
  if (typeof window !== 'undefined') {
    try {
      window.localStorage.removeItem(PINNED_SCOPES_STORAGE_KEY)
    } catch {
      // Ignore storage failures in tests.
    }
  }
  listeners.forEach((listener) => listener())
}
