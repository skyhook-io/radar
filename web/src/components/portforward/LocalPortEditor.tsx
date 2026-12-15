import { useRef, useState } from 'react'
import type { FocusEvent } from 'react'
import { Check, X } from 'lucide-react'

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

function isAnotherControl(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false
  return (
    target.closest(
      'button, a[href], input, select, textarea, [role="button"], [role="link"]',
    ) !== null
  )
}

// Inline local-port editor for a running forward. Enter, the check button, and
// moving focus out of the editor all apply the value; Escape and the cancel
// button discard it. An invalid value never replaces the running forward.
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

  const apply = (fromBlur = false) => {
    if (settledRef.current) return
    const port = parsePort(value)
    if (port === null) {
      onInvalid()
      if (fromBlur) cancel()
      return
    }
    settledRef.current = true
    onApply(port)
  }

  const handleBlur = (event: FocusEvent<HTMLDivElement>) => {
    const next = event.relatedTarget
    // Focus moving between the input and the two buttons stays inside the
    // editor. Moving to another control (copy, network toggle, stop, or a
    // field elsewhere) keeps the edit open: applying here would start a
    // DELETE+POST that races the action the click is about to run. The value
    // stays visible until the user applies or cancels it. Leaving for a
    // non-interactive area, or the browser chrome, applies the value.
    if (event.currentTarget.contains(next as Node | null)) return
    if (isAnotherControl(next)) return
    apply(true)
  }

  return (
    <div
      className="flex items-center gap-1 text-xs"
      onBlur={handleBlur}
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
      <button
        type="button"
        aria-label="Apply local port"
        onMouseDown={(e) => e.preventDefault()}
        onClick={() => apply()}
        className="p-1 rounded text-green-400 hover:bg-green-500/15"
      >
        <Check className="w-3.5 h-3.5" />
      </button>
      <button
        type="button"
        aria-label="Cancel local port edit"
        onMouseDown={(e) => e.preventDefault()}
        onClick={cancel}
        className="p-1 rounded text-theme-text-disabled hover:text-theme-text-primary hover:bg-theme-hover"
      >
        <X className="w-3.5 h-3.5" />
      </button>
    </div>
  )
}
