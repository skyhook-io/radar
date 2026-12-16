import type { ReactNode } from 'react'
import { openCloudFunnel, type CloudHintEntry } from './cloudHints'

// The "Radar Cloud" words in a hint sentence, as a faint link: the sentence's
// own colour with a quiet underline, so the hint stays a remark rather than a
// call to action. Opens the one Cloud dialog. Hints whose action is a button
// name Radar Cloud as plain text instead. Callers gate on useCloudHintsEnabled.
export function CloudHintLink({
  entry,
  children = 'Radar Cloud',
  onBeforeOpen,
}: {
  entry: CloudHintEntry
  children?: ReactNode
  // Lets a host close its own dialog first (through its close guard) and open
  // the Cloud dialog only once that has happened.
  onBeforeOpen?: (open: () => void) => void
}) {
  const open = () => openCloudFunnel(entry)
  return (
    <button
      type="button"
      onClick={() => (onBeforeOpen ? onBeforeOpen(open) : open())}
      className="underline decoration-theme-border underline-offset-2 hover:text-theme-text-primary"
    >
      {children}
    </button>
  )
}
