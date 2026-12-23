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
    if (typeof item === 'string' && item !== '') seen.add(item)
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
      const names = cleanStrings(value)
      if (rawContext && names.length > 0)
        namespaceEntries.push([rawContext, names])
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

function latestStored(): PinnedScopesState {
  if (typeof window !== 'undefined') {
    try {
      const raw = window.localStorage.getItem(PINNED_SCOPES_STORAGE_KEY)
      if (raw !== null) return parseStored(raw)
    } catch {
      // Fall back to the in-memory snapshot when storage cannot be read.
    }
  }
  return snapshot
}

function update(updater: (current: PinnedScopesState) => PinnedScopesState) {
  // Another tab may have written pins since this tab's last snapshot. Apply
  // this toggle to the latest stored record so its change is kept.
  const next = updater(latestStored())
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
    if (!context) return
    update((current) => ({
      ...current,
      contexts: toggled(current.contexts, context),
    }))
  }, [])

  const toggleNamespace = useCallback((context: string, namespace: string) => {
    if (!context || !namespace) return
    update((current) => {
      const currentNames = Object.prototype.hasOwnProperty.call(
        current.namespaces,
        context,
      )
        ? current.namespaces[context]
        : []
      const nextNames = toggled(currentNames, namespace)
      if (nextNames.length > 0) {
        return {
          ...current,
          namespaces: { ...current.namespaces, [context]: nextNames },
        }
      }
      return {
        ...current,
        namespaces: Object.fromEntries(
          Object.entries(current.namespaces).filter(([key]) => key !== context),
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
