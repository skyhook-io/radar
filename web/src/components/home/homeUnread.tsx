import { createContext, useCallback, useContext, useLayoutEffect, useMemo, useState, type ReactNode } from 'react'
import { Tooltip } from '@skyhook-io/k8s-ui/components/ui/Tooltip'

export interface UnreadArea {
  title: string
  why: string
}

type Register = (area: UnreadArea) => () => void

const UnreadContext = createContext<Register | null>(null)

/**
 * Collects the areas Radar could read nothing of. With nothing to show, a card
 * would only repeat "Couldn't check" on every visit for a user whose access
 * stays the same, so it gives way to one line that names it.
 */
export function UnreadAreasProvider({ children, render }: { children: ReactNode; render: (areas: UnreadArea[]) => ReactNode }) {
  const [areas, setAreas] = useState<UnreadArea[]>([])
  const register = useCallback<Register>((area) => {
    setAreas((prev) => (prev.some((a) => a.title === area.title && a.why === area.why) ? prev : [...prev, area]))
    return () => setAreas((prev) => prev.filter((a) => a.title !== area.title || a.why !== area.why))
  }, [])
  return (
    <UnreadContext.Provider value={register}>
      {children}
      {render(areas)}
    </UnreadContext.Provider>
  )
}

/** Names an area in the line, while the calling card renders nothing. Outside a provider it returns false, and the card renders itself. */
export function useUnreadArea(area: UnreadArea | undefined): boolean {
  const register = useContext(UnreadContext)
  const title = area?.title
  const why = area?.why
  // Before paint, so a card and its line entry never show together.
  useLayoutEffect(() => {
    if (!register || !title || !why) return
    return register({ title, why })
  }, [register, title, why])
  return !!register && !!area
}

export function UnreadAreasLine({ areas }: { areas: UnreadArea[] }) {
  const sorted = useMemo(() => [...areas].sort((a, b) => a.title.localeCompare(b.title)), [areas])
  if (!sorted.length) return null
  return (
    <p className="w-full text-xs text-theme-text-tertiary">
      Not readable here:{' '}
      {sorted.map((a, i) => (
        <span key={`${a.title}/${a.why}`}>
          <Tooltip content={a.why}>
            <span className="cursor-default underline decoration-dotted underline-offset-2">{a.title}</span>
          </Tooltip>
          {i < sorted.length - 1 ? ', ' : '.'}
        </span>
      ))}
    </p>
  )
}
