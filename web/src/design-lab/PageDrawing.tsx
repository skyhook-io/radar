import { useId, type CSSProperties, type ReactElement } from 'react'
import type { PageId } from '@skyhook-io/k8s-ui'
import { PAGE_DRAWINGS } from './drawings'

export type DrawingStyle = 'paper' | 'duo' | 'two-ink'
export type DrawingTone = 'ok' | 'info' | 'warn' | 'alert' | 'crit' | 'quiet'

export const TONE_COLOR: Record<DrawingTone, string> = {
  ok: 'var(--color-success)',
  info: 'var(--color-info)',
  warn: 'var(--color-warning)',
  alert: 'var(--color-alert)',
  crit: 'var(--color-error)',
  quiet: 'var(--text-tertiary)',
}

// The colour of each page drawing's toned part.
const PAGE_TONE: Record<PageId, DrawingTone> = {
  issues: 'alert',
  checks: 'ok',
  upgrade: 'info',
  vulnerabilities: 'crit',
  helm: 'info',
  gitops: 'ok',
  applications: 'info',
  cost: 'warn',
  capacity: 'info',
  velero: 'ok',
  cnpg: 'info',
  substrate: 'info',
  'agent-sandbox': 'info',
  kagent: 'info',
}

/** One drawing in one style. `size` is the rendered width and height in px. */
export function Drawing({ drawing, drawingStyle, tone, size = 44, className }: {
  drawing: ReactElement
  drawingStyle: DrawingStyle | 'mixed'
  tone: DrawingTone
  size?: number
  className?: string
}) {
  if (drawingStyle === 'mixed') {
    return (
      <>
        <span className="lab-light-only"><Drawing drawing={drawing} drawingStyle="two-ink" tone={tone} size={size} className={className} /></span>
        <span className="lab-dark-only"><Drawing drawing={drawing} drawingStyle="paper" tone={tone} size={size} className={className} /></span>
      </>
    )
  }
  return <SingleDrawing drawing={drawing} drawingStyle={drawingStyle} tone={tone} size={size} className={className} />
}

function SingleDrawing({ drawing, drawingStyle, tone, size, className }: {
  drawing: ReactElement
  drawingStyle: DrawingStyle
  tone: DrawingTone
  size: number
  className?: string
}) {
  const filterId = `lab-paper-${useId().replace(/[^\w-]/g, '')}`
  return (
    <svg
      viewBox="0 0 96 96"
      aria-hidden
      className={`lab-art lab-art-${drawingStyle} ${className ?? ''}`}
      style={{ width: size, height: size, '--c': TONE_COLOR[tone], '--lab-paper': `url("#${filterId}")` } as CSSProperties}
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

export function PageDrawing({ page, drawingStyle }: { page: PageId; drawingStyle: DrawingStyle | 'mixed' }) {
  return <Drawing drawing={PAGE_DRAWINGS[page]} drawingStyle={drawingStyle} tone={PAGE_TONE[page]} />
}
