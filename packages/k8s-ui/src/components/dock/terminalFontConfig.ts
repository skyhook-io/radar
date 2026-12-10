export interface TerminalFontPreferences {
  fontFamily: string
  fontSize: number
}

export const DEFAULT_TERMINAL_FONT: TerminalFontPreferences = {
  fontFamily: 'JetBrains Mono, Menlo, Monaco, monospace',
  fontSize: 13,
}

export const MIN_TERMINAL_FONT_SIZE = 8
export const MAX_TERMINAL_FONT_SIZE = 32
export const TERMINAL_FONT_STORAGE_KEY = 'radar:terminal:font'

export function normalizeTerminalFontFamily(value: unknown): string {
  if (typeof value !== 'string') return DEFAULT_TERMINAL_FONT.fontFamily
  const family = value.trim()
  return family ? family.slice(0, 200) : DEFAULT_TERMINAL_FONT.fontFamily
}

export function normalizeTerminalFontSize(value: unknown): number {
  const size = typeof value === 'number' ? value : Number(value)
  if (!Number.isFinite(size)) return DEFAULT_TERMINAL_FONT.fontSize
  return Math.min(MAX_TERMINAL_FONT_SIZE, Math.max(MIN_TERMINAL_FONT_SIZE, Math.round(size)))
}

export function parseTerminalFontPreferences(raw: string | null): TerminalFontPreferences {
  if (!raw) return { ...DEFAULT_TERMINAL_FONT }
  try {
    const value: unknown = JSON.parse(raw)
    if (!value || typeof value !== 'object') return { ...DEFAULT_TERMINAL_FONT }
    const stored = value as { fontFamily?: unknown; fontSize?: unknown }
    return {
      fontFamily: normalizeTerminalFontFamily(stored.fontFamily),
      fontSize: normalizeTerminalFontSize(stored.fontSize),
    }
  } catch {
    return { ...DEFAULT_TERMINAL_FONT }
  }
}
