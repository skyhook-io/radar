import { clsx } from 'clsx'
import { StatusDot, type StatusTone } from '../ui/status-tone'

export function SveltosStateFilter<State extends string>({ label, items, selected, onSelect }: {
  label: string
  items: readonly { state: State; label: string; count: number; tone: StatusTone }[]
  selected: State | undefined
  onSelect: (state: State | undefined) => void
}) {
  return (
    <div className="flex flex-wrap gap-1.5" role="group" aria-label={label}>
      {items.map(item => (
        <button
          key={item.state}
          type="button"
          aria-pressed={selected === item.state}
          onClick={() => onSelect(selected === item.state ? undefined : item.state)}
          className={clsx(
            'inline-flex items-center gap-1.5 rounded-full border px-2 py-0.5 text-xs',
            selected === item.state ? 'border-accent text-theme-text-primary' : 'border-theme-border text-theme-text-secondary hover:text-theme-text-primary',
          )}
        >
          <StatusDot tone={item.tone} />
          {item.count} {item.label}
        </button>
      ))}
    </div>
  )
}
