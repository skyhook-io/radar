import { useId, useSyncExternalStore, type CSSProperties, type ReactElement } from 'react'

export type DrawingTone = 'ok' | 'info' | 'warn' | 'alert' | 'crit' | 'quiet'

export const TONE_COLOR: Record<DrawingTone, string> = {
  ok: 'var(--color-success)',
  info: 'var(--color-info)',
  warn: 'var(--color-warning)',
  alert: 'var(--color-alert)',
  crit: 'var(--color-error)',
  quiet: 'var(--text-tertiary)',
}

const darkClassListeners = new Set<() => void>()
let darkClassObserver: MutationObserver | null = null

function subscribeDarkClass(listener: () => void): () => void {
  if (typeof document === 'undefined' || typeof MutationObserver === 'undefined') {
    return () => {}
  }
  darkClassListeners.add(listener)
  if (!darkClassObserver) {
    darkClassObserver = new MutationObserver(() => {
      for (const cb of darkClassListeners) cb()
    })
    darkClassObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['class'] })
  }
  return () => {
    darkClassListeners.delete(listener)
    if (darkClassListeners.size === 0 && darkClassObserver) {
      darkClassObserver.disconnect()
      darkClassObserver = null
    }
  }
}

function getDocumentDarkSnapshot(): boolean {
  return typeof document !== 'undefined' && document.documentElement.classList.contains('dark')
}

function getServerDarkSnapshot(): boolean {
  return false
}

/**
 * One drawing, styled for the theme: two inks out of register in light mode,
 * paper cut-outs in dark, where the paper reads better. `size` is the
 * rendered width and height in px.
 *
 * Mounts only the active theme's SVG (following `html.dark`, the same source
 * of truth used by theme CSS and embedding hosts like Radar Hub) instead of
 * hiding the inactive theme via CSS.
 */
export function Drawing({ drawing, tone, size = 44, className }: {
  drawing: ReactElement
  tone: DrawingTone
  size?: number
  className?: string
}) {
  const isDark = useSyncExternalStore(subscribeDarkClass, getDocumentDarkSnapshot, getServerDarkSnapshot)
  return (
    <SingleDrawing
      drawing={drawing}
      drawingStyle={isDark ? 'paper' : 'two-ink'}
      tone={tone}
      size={size}
      className={className}
    />
  )
}

function SingleDrawing({ drawing, drawingStyle, tone, size, className }: {
  drawing: ReactElement
  drawingStyle: 'paper' | 'two-ink'
  tone: DrawingTone
  size: number
  className?: string
}) {
  const filterId = `drawing-paper-${useId().replace(/[^\w-]/g, '')}`
  return (
    <svg
      viewBox="0 0 96 96"
      aria-hidden
      className={`drawing drawing-${drawingStyle} ${className ?? ''}`}
      style={{ width: size, height: size, '--c': TONE_COLOR[tone], '--drawing-paper': `url("#${filterId}")` } as CSSProperties}
    >
      {drawingStyle === 'paper' && (
        <defs>
          <filter id={filterId} x="-20%" y="-20%" width="140%" height="150%">
            <feDropShadow dx=".8" dy="1.8" stdDeviation=".7" floodColor="#0B1020" floodOpacity=".45" />
          </filter>
        </defs>
      )}
      {drawingStyle === 'two-ink' ? (
        <>
          <g className="lay-c" transform="translate(3 2.4)">{drawing}</g>
          <g className="lay-i">{drawing}</g>
        </>
      ) : (
        drawing
      )}
    </svg>
  )
}
