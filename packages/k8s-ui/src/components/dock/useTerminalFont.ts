import { useCallback, useSyncExternalStore } from 'react'
import {
  DEFAULT_TERMINAL_FONT,
  TERMINAL_FONT_STORAGE_KEY,
  normalizeTerminalFontFamily,
  normalizeTerminalFontSize,
  parseTerminalFontPreferences,
  type TerminalFontPreferences,
} from './terminalFontConfig'

let current: TerminalFontPreferences = readStoredPreferences()
const listeners = new Set<() => void>()

function readStoredPreferences(): TerminalFontPreferences {
  if (typeof window === 'undefined') return { ...DEFAULT_TERMINAL_FONT }
  try {
    return parseTerminalFontPreferences(window.localStorage.getItem(TERMINAL_FONT_STORAGE_KEY))
  } catch {
    return { ...DEFAULT_TERMINAL_FONT }
  }
}

function subscribe(listener: () => void) {
  listeners.add(listener)
  return () => listeners.delete(listener)
}

function setPreferences(next: TerminalFontPreferences) {
  current = next
  try {
    window.localStorage.setItem(TERMINAL_FONT_STORAGE_KEY, JSON.stringify(current))
  } catch {
    // Keep the in-memory preference when storage is unavailable.
  }
  listeners.forEach((listener) => listener())
}

export function useTerminalFont() {
  const preferences = useSyncExternalStore(subscribe, () => current, () => DEFAULT_TERMINAL_FONT)
  const setFontFamily = useCallback((family: string) => {
    setPreferences({ ...current, fontFamily: normalizeTerminalFontFamily(family) })
  }, [])
  const setFontSize = useCallback((size: string) => {
    setPreferences({ ...current, fontSize: normalizeTerminalFontSize(size) })
  }, [])
  const resetFont = useCallback(() => {
    setPreferences({ ...DEFAULT_TERMINAL_FONT })
  }, [])

  return { ...preferences, setFontFamily, setFontSize, resetFont }
}
