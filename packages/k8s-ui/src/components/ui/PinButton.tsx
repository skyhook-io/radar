import { Pin } from 'lucide-react'

interface PinButtonProps {
  pinned: boolean
  label: string
  onClick: () => void
  className?: string
}

// Row-level pin toggle shared by the cluster and namespace pickers. The button
// stops propagation so hosts that wrap a row in another click target can keep
// pinning separate from selecting.
export function PinButton({
  pinned,
  label,
  onClick,
  className = '',
}: PinButtonProps) {
  return (
    <button
      type="button"
      aria-label={label}
      aria-pressed={pinned}
      onClick={(event) => {
        event.stopPropagation()
        onClick()
      }}
      className={`shrink-0 rounded p-1.5 transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent ${
        pinned
          ? 'text-theme-text-secondary hover:bg-theme-hover'
          : 'text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-primary'
      } ${className}`}
    >
      <Pin className={`h-3.5 w-3.5 ${pinned ? 'fill-current' : ''}`} />
    </button>
  )
}
