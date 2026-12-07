import type { CSSProperties } from 'react'

// The rail is a 2px ring laid over the card's outline, solid down the left
// side and fading out around the top and bottom corners, so the colour takes
// the outline's place and is gone where each curve ends. A closed card's
// outline is its 1px border, so the ring covers it and 1px inside; an open
// card's is the border plus a 1px ring outside it, so the ring covers both.
// Each radius is the card's (rounded-xl = 12px or rounded-lg = 8px) widened by
// how far the ring sits outside the padding edge (11px or 7px).
function ringStyle(radius: string | number, outset: number): CSSProperties {
  const r = typeof radius === 'number' ? `${radius}px` : radius
  return {
    inset: -outset,
    padding: 2,
    borderRadius: r,
    background: `linear-gradient(to right, var(--rail) 0, var(--rail) 2px, transparent ${r})`,
    mask: 'linear-gradient(#000 0 0) content-box, linear-gradient(#000 0 0)',
    maskComposite: 'exclude',
    WebkitMask: 'linear-gradient(#000 0 0) content-box, linear-gradient(#000 0 0)',
    WebkitMaskComposite: 'xor',
  }
}

const STYLES = {
  xl: { closed: ringStyle(12, 1), open: ringStyle(13, 2) },
  // Derive lg from --radius-lg (which apps may override, e.g. 10px vs Tailwind's 8px):
  // closed rail sits over the 1px border (radius = --radius-lg), open rail adds 1px ring outside.
  lg: {
    closed: ringStyle('var(--radius-lg, 0.5rem)', 1),
    open: ringStyle('calc(var(--radius-lg, 0.5rem) + 1px)', 2),
  },
}

/**
 * A card's left severity rail. The card must be `relative isolate rounded-xl
 * border` (or `rounded-lg` with `radius="lg"`), with `ring-1` when open, and
 * must not clip: the rail paints over the border, so the card's contents go in
 * an inner `overflow-hidden rounded-[11px]` (or `rounded-[7px]`) wrapper
 * instead. `isolate` keeps the rail's `z-10` (above the open body, which is
 * positioned) inside the card. `className` sets the rail's colour as `--rail`.
 */
export function SeverityRail({ open, className, radius = 'xl' }: { open: boolean; className: string; radius?: 'lg' | 'xl' }) {
  const pair = STYLES[radius]
  return <span aria-hidden className={`pointer-events-none absolute z-10 ${className}`} style={open ? pair.open : pair.closed} />
}

/** A card header's left padding: the 1px of a closed card's rail inside the border, plus the header's own 12px. */
export const SEVERITY_RAIL_HEADER_INSET_CLASS = 'pl-[13px]'
