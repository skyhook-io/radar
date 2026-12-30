import { Minus, Plus } from 'lucide-react'

export function ReplicaStepper({ value, current, disabled, onChange }: {
  value: number
  /** Omit when the current count isn't known. */
  current?: number
  disabled: boolean
  onChange: (next: number) => void
}) {
  return (
    <>
      <div className="flex items-center justify-center gap-4">
        <button
          type="button"
          aria-label="Decrease replicas"
          onClick={() => onChange(value - 1)}
          className="p-2 rounded-lg bg-theme-elevated hover:bg-theme-hover text-theme-text-secondary hover:text-theme-text-primary transition-colors disabled:opacity-50"
          disabled={disabled || value <= 0}
        >
          <Minus className="w-5 h-5" />
        </button>
        <input
          type="number"
          min="0"
          max="10000"
          value={value}
          aria-label="Replicas"
          disabled={disabled}
          onChange={(e) => onChange(parseInt(e.target.value, 10) || 0)}
          className="w-20 text-center text-2xl font-semibold bg-theme-elevated border border-theme-border rounded-lg py-2 text-theme-text-primary focus:outline-none focus:border-blue-500"
          autoFocus
        />
        <button
          type="button"
          aria-label="Increase replicas"
          onClick={() => onChange(value + 1)}
          disabled={disabled || value >= 10000}
          className="p-2 rounded-lg bg-theme-elevated hover:bg-theme-hover text-theme-text-secondary hover:text-theme-text-primary transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
        >
          <Plus className="w-5 h-5" />
        </button>
      </div>
      {current !== undefined && (
        <div className="text-xs text-theme-text-tertiary text-center">
          Current: {current} replicas
          {value !== current && (
            <span className="text-theme-text-secondary">
              {' '}→ {value}
            </span>
          )}
        </div>
      )}
    </>
  )
}
