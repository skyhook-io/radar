import { clsx } from 'clsx'

/**
 * A labelled action in an object's action row, in a drawer or on a page.
 * The same rule as the regular resource actions: a write is a filled brand
 * button, opening or showing something is the muted one. A disabled action
 * keeps its place, dimmed, and says why in its tooltip.
 */
export function objectActionClass(variant: 'write' | 'open' = 'open', className?: string): string {
  return clsx(
    'inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap rounded-lg px-3 py-1.5 text-xs font-medium disabled:cursor-not-allowed disabled:opacity-50 aria-disabled:cursor-not-allowed aria-disabled:opacity-50',
    variant === 'write' ? 'btn-brand' : 'btn-brand-muted',
    className,
  )
}
