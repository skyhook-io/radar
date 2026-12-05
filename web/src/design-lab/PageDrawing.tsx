import { useId, type CSSProperties } from 'react'
import type { PageId } from '@skyhook-io/k8s-ui'
import { PAGE_DRAWINGS } from './drawings'

export type DrawingStyle = 'paper' | 'duo' | 'two-ink'

// The colour of each drawing's toned part.
const PAGE_TONE: Record<PageId, string> = {
  issues: 'var(--color-alert)',
  checks: 'var(--color-success)',
  upgrade: 'var(--color-info)',
  vulnerabilities: 'var(--color-error)',
  helm: 'var(--color-info)',
  gitops: 'var(--color-success)',
  applications: 'var(--color-info)',
  cost: 'var(--color-warning)',
  capacity: 'var(--color-info)',
  velero: 'var(--color-success)',
  cnpg: 'var(--color-info)',
  substrate: 'var(--color-info)',
  'agent-sandbox': 'var(--color-info)',
  kagent: 'var(--color-info)',
}

export function PageDrawing({ page, drawingStyle }: { page: PageId; drawingStyle: DrawingStyle }) {
  const filterId = `lab-paper-${useId().replace(/[^\w-]/g, '')}`
  const drawing = PAGE_DRAWINGS[page]
  return (
    <svg
      viewBox="0 0 96 96"
      aria-hidden
      className={`lab-art lab-art-${drawingStyle}`}
      style={{ '--c': PAGE_TONE[page], '--lab-paper': `url("#${filterId}")` } as CSSProperties}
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
