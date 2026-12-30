import { useRef, useState } from 'react'
import { Check, X } from 'lucide-react'
import { Tooltip } from '../ui/Tooltip'

interface LocalPortEditorProps {
  listenAddress: string
  initialPort: number
  onInteraction: () => void
  onInvalid: () => void
  onApply: (port: number) => void
  onCancel: () => void
}

function parsePort(value: string): number | null {
  if (value.trim() === '') return null
  const port = Number(value)
  if (!Number.isInteger(port) || port < 1 || port > 65535) return null
  return port
}

// Inline local-port editor for a running forward. Enter and the check button
// apply the value; Escape and the cancel button discard it. Losing focus does
// neither: Safari and Firefox on macOS don't focus a clicked button, so a blur
// can't tell a click on Stop from a click on empty space, and applying there
// would race that button's own restart of the same forward.
export function LocalPortEditor({
  listenAddress,
  initialPort,
  onInteraction,
  onInvalid,
  onApply,
  onCancel,
}: LocalPortEditorProps) {
  const [value, setValue] = useState(String(initialPort))
  const settledRef = useRef(false)

  const cancel = () => {
    if (settledRef.current) return
    settledRef.current = true
    onCancel()
  }

  const apply = () => {
    if (settledRef.current) return
    const port = parsePort(value)
    if (port === null) {
      onInvalid()
      return
    }
    settledRef.current = true
    onApply(port)
  }

  return (
    <div
      className="flex items-center gap-1 text-xs"
      onKeyDown={(event) => {
        if (event.key === 'Escape') {
          event.stopPropagation()
          cancel()
        }
      }}
    >
      <div className="flex items-center bg-theme-base rounded text-accent-text font-mono">
        <span className="pl-2 py-1 text-theme-text-disabled select-none">
          {listenAddress === '0.0.0.0' ? '0.0.0.0' : 'localhost'}:
        </span>
        <input
          type="number"
          autoFocus
          min={1}
          max={65535}
          inputMode="numeric"
          aria-label="Local port"
          value={value}
          onChange={(e) => {
            // Any keystroke is a deliberate user action — keep the panel open.
            onInteraction()
            setValue(e.target.value)
          }}
          onKeyDown={(e) => {
            if (e.key === 'Enter') {
              e.preventDefault()
              apply()
            }
          }}
          className="w-16 bg-transparent border-none px-0 pr-2 py-1 text-accent-text font-mono text-xs outline-none [appearance:textfield] [&::-webkit-outer-spin-button]:appearance-none [&::-webkit-inner-spin-button]:appearance-none"
        />
      </div>
      <Tooltip content="Apply (Enter)" delay={300} position="bottom">
      <button
        type="button"
        aria-label="Apply local port"
        onMouseDown={(e) => e.preventDefault()}
        onClick={() => apply()}
        className="p-1 rounded text-green-400 hover:bg-theme-hover"
      >
        <Check className="w-3.5 h-3.5" />
      </button>
      </Tooltip>
      <Tooltip content="Cancel (Esc)" delay={300} position="bottom">
      <button
        type="button"
        aria-label="Cancel local port edit"
        onMouseDown={(e) => e.preventDefault()}
        onClick={cancel}
        className="p-1 rounded text-theme-text-disabled hover:text-theme-text-primary hover:bg-theme-hover"
      >
        <X className="w-3.5 h-3.5" />
      </button>
      </Tooltip>
    </div>
  )
}
