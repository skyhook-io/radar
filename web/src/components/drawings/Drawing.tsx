import { Children, cloneElement, Fragment, isValidElement, useSyncExternalStore, type CSSProperties, type ReactElement, type ReactNode } from 'react'

export type DrawingTone = 'ok' | 'info' | 'warn' | 'alert' | 'crit' | 'quiet'

export const TONE_COLOR: Record<DrawingTone, string> = {
  ok: 'var(--color-success)',
  info: 'var(--color-info)',
  warn: 'var(--color-warning)',
  alert: 'var(--color-alert)',
  crit: 'var(--color-error)',
  quiet: 'var(--text-tertiary)',
}

const PAPER_SHADOW_TRANSFORM = 'translate(0.8 1.8)'
const paperShadowCache = new WeakMap<ReactElement, ReactNode>()

function paperShadowClass(className: string | undefined): string | null {
  if (!className) return null
  const classes = className.split(/\s+/)
  const has = (c: string) => classes.includes(c)
  if (has('shk')) return has('arm') ? 'vsh-stroke-4' : 'vsh-stroke-6'
  if (has('kd') && (has('karc') || has('legs'))) return 'vsh-stroke-4'
  if (has('b') || has('b2') || has('k') || has('k2') || has('hole')) return 'vsh-fill'
  return null
}

function interleavePaperShadows(node: ReactNode): ReactNode {
  return Children.map(node, (child, index) => {
    if (!isValidElement(child)) return child
    if (child.type === Fragment) {
      const props = child.props as { children?: ReactNode }
      return <Fragment key={child.key ?? index}>{interleavePaperShadows(props.children)}</Fragment>
    }
    const props = child.props as { className?: string; transform?: string; children?: ReactNode }
    const shadowClass = typeof child.type === 'string' ? paperShadowClass(props.className) : null
    if (!shadowClass) {
      if (props.children !== undefined) {
        return cloneElement(child as ReactElement<{ children?: ReactNode }>, undefined, interleavePaperShadows(props.children))
      }
      return child
    }
    const transform = props.transform ? `${PAPER_SHADOW_TRANSFORM} ${props.transform}` : PAPER_SHADOW_TRANSFORM
    const shadow = cloneElement(
      child as ReactElement<{ id?: string; className?: string; transform?: string }>,
      { key: `vsh-${child.key ?? index}`, id: undefined, className: shadowClass, transform },
    )
    const original = cloneElement(child, { key: `fg-${child.key ?? index}` })
    return [shadow, original]
  })
}

function withPaperShadows(drawing: ReactElement): ReactNode {
  let cached = paperShadowCache.get(drawing)
  if (cached === undefined) {
    cached = interleavePaperShadows(drawing)
    paperShadowCache.set(drawing, cached)
  }
  return cached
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
 * Mounts only the active theme's SVG, following `html.dark` (the same source
 * of truth used by theme CSS and embedding hosts like Radar Hub).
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
  return (
    <svg
      viewBox="0 0 96 96"
      aria-hidden
      className={`drawing drawing-${drawingStyle} ${className ?? ''}`}
      style={{ width: size, height: size, '--c': TONE_COLOR[tone] } as CSSProperties}
    >
      {drawingStyle === 'two-ink' ? (
        <>
          <g className="lay-c" transform="translate(3 2.4)">{drawing}</g>
          <g className="lay-i">{drawing}</g>
        </>
      ) : (
        withPaperShadows(drawing)
      )}
    </svg>
  )
}
