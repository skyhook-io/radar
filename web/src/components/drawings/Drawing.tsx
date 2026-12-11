import { useId, type CSSProperties, type ReactElement } from 'react'
import type { PageId } from '@skyhook-io/k8s-ui'
import { PAGE_DRAWINGS } from './pageDrawings'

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

/**
 * One drawing, styled for the theme: two inks out of register in light mode,
 * paper cut-outs in dark, where the paper reads better. `size` is the
 * rendered width and height in px.
 */
export function Drawing({ drawing, tone, size = 44, className }: {
  drawing: ReactElement
  tone: DrawingTone
  size?: number
  className?: string
}) {
  return (
    <>
      <span className="drawing-light-only"><SingleDrawing drawing={drawing} drawingStyle="two-ink" tone={tone} size={size} className={className} /></span>
      <span className="drawing-dark-only"><SingleDrawing drawing={drawing} drawingStyle="paper" tone={tone} size={size} className={className} /></span>
    </>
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

export function PageDrawing({ page }: { page: PageId }) {
  return <Drawing drawing={PAGE_DRAWINGS[page]} tone={PAGE_TONE[page]} />
}
