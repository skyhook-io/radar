import { useCallback, useEffect, useState, type ReactNode } from 'react'
import { FlaskConical, X } from 'lucide-react'
import { PageArtProvider, type PageArtRenderer } from '@skyhook-io/k8s-ui'
import { applyLabState, DEFAULT_LAB_STATE, LAB_LABELS, LAB_OPTIONS, loadLabState, saveLabState, type LabKey, type LabState } from './labOptions'
import { PageDrawing } from './PageDrawing'
import './design-lab.css'

// Turned on by ?design-lab in the URL or Ctrl+Shift+L (Cmd+Shift+L on a Mac).
// Off, every switch reads as today's look. Only the Radar binary mounts it.
export function DesignLab({ children }: { children: ReactNode }) {
  const [{ open, state }, setLab] = useState(() => {
    const loaded = loadLabState()
    return new URLSearchParams(window.location.search).has('design-lab') ? { ...loaded, open: true } : loaded
  })
  const [collapsed, setCollapsed] = useState(false)

  useEffect(() => {
    const effective = open ? state : DEFAULT_LAB_STATE
    applyLabState(effective)
    saveLabState(open, state)
  }, [open, state])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.shiftKey && e.key.toLowerCase() === 'l') {
        e.preventDefault()
        setLab((lab) => ({ ...lab, open: !lab.open }))
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  const art = open ? state.art : 'off'
  const render = useCallback<PageArtRenderer>(
    (page) =>
      art === 'off' ? null : art === 'mixed' ? (
        <>
          <span className="lab-light-only"><PageDrawing page={page} drawingStyle="two-ink" /></span>
          <span className="lab-dark-only"><PageDrawing page={page} drawingStyle="paper" /></span>
        </>
      ) : (
        <PageDrawing page={page} drawingStyle={art} />
      ),
    [art],
  )

  const set = (key: LabKey, value: string) => setLab((lab) => ({ ...lab, state: { ...lab.state, [key]: value } as LabState }))

  return (
    <PageArtProvider render={render}>
      {children}
      {open && (
        <div className="fixed bottom-3 right-3 z-[9999] w-72 rounded-lg border border-theme-border bg-theme-surface text-theme-text-primary shadow-theme-lg">
          <div className="flex items-center gap-2 px-3 py-2">
            <FlaskConical className="h-4 w-4 text-accent-text" />
            <button type="button" className="flex-1 text-left text-sm font-semibold" onClick={() => setCollapsed((c) => !c)}>
              Design lab
            </button>
            <button
              type="button"
              className="rounded p-0.5 text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-primary"
              aria-label="Close the design lab and restore today's look"
              onClick={() => setLab({ open: false, state: DEFAULT_LAB_STATE })}
            >
              <X className="h-4 w-4" />
            </button>
          </div>
          {!collapsed && (
            <div className="space-y-2.5 border-t border-theme-border px-3 pb-3 pt-2.5">
              {(Object.keys(LAB_OPTIONS) as LabKey[]).map((key) => (
                <div key={key}>
                  <div className="mb-1 text-xs text-theme-text-tertiary">{LAB_LABELS[key]}</div>
                  <div className="flex flex-wrap gap-1">
                    {LAB_OPTIONS[key].map((option) => (
                      <button
                        key={option.value}
                        type="button"
                        aria-pressed={state[key] === option.value}
                        onClick={() => set(key, option.value)}
                        className={
                          state[key] === option.value
                            ? 'rounded-md bg-accent px-2 py-1 text-xs font-medium text-on-brand'
                            : 'rounded-md bg-theme-elevated px-2 py-1 text-xs text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary'
                        }
                      >
                        {option.label}
                      </button>
                    ))}
                  </div>
                </div>
              ))}
              <p className="text-[11px] leading-snug text-theme-text-tertiary">Ctrl/⌘+Shift+L or × turns the lab off and restores today's look; the shortcut brings these choices back.</p>
            </div>
          )}
        </div>
      )}
    </PageArtProvider>
  )
}
