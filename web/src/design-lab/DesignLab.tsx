import { useCallback, useEffect, useState, type ReactNode } from 'react'
import { ChevronDown, FlaskConical } from 'lucide-react'
import { clsx } from 'clsx'
import { PageArtProvider, type PageArtRenderer } from '@skyhook-io/k8s-ui'
import { applyLabState, DEFAULT_LAB_STATE, LAB_LABELS, LAB_OPTIONS, loadLabState, RECOMMENDED_LAB_STATE, sameLabState, saveLabState, type LabKey, type LabState } from './labOptions'
import { PageDrawing } from './PageDrawing'
import { LabContext } from './labContext'
import './design-lab.css'

// Always on in the Radar binary, which is the only thing that mounts it; Radar
// Hub never does and gets today's look. Ctrl+Shift+L (Cmd+Shift+L on a Mac)
// folds the panel away.
export function DesignLab({ children }: { children: ReactNode }) {
  const [{ collapsed, state }, setLab] = useState(loadLabState)

  useEffect(() => {
    applyLabState(state)
    saveLabState(collapsed, state)
  }, [collapsed, state])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.shiftKey && e.key.toLowerCase() === 'l') {
        e.preventDefault()
        setLab((lab) => ({ ...lab, collapsed: !lab.collapsed }))
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  const art = state.art
  const render = useCallback<PageArtRenderer>(
    (page) =>
      art === 'off' ? null : art === 'mixed' ? (
        <PageDrawing page={page} drawingStyle="mixed" />
      ) : (
        <PageDrawing page={page} drawingStyle={art} />
      ),
    [art],
  )

  const set = (key: LabKey, value: string) => setLab((lab) => ({ ...lab, state: { ...lab.state, [key]: value } as LabState }))
  const preset = (next: LabState) => setLab((lab) => ({ ...lab, state: { ...next } }))
  const isRecommended = sameLabState(state, RECOMMENDED_LAB_STATE)
  const isToday = sameLabState(state, DEFAULT_LAB_STATE)

  return (
    <PageArtProvider render={render}>
      <LabContext.Provider value={state}>{children}</LabContext.Provider>
      <div className="fixed bottom-3 right-3 z-[9999] w-72 rounded-lg border border-theme-border bg-theme-raised text-theme-text-primary shadow-theme-lg">
        <button type="button" className="flex w-full items-center gap-2 px-3 py-2 text-left" onClick={() => setLab((lab) => ({ ...lab, collapsed: !lab.collapsed }))} aria-expanded={!collapsed}>
          <FlaskConical className="h-4 w-4 text-accent-text" />
          <span className="flex-1 text-sm font-semibold">Design lab</span>
          <span className="text-[11px] text-theme-text-tertiary">{isRecommended ? 'Recommended' : isToday ? 'Today’s look' : 'Custom'}</span>
          <ChevronDown className={clsx('h-4 w-4 text-theme-text-tertiary transition-transform', collapsed && 'rotate-180')} />
        </button>
        <div className="grid grid-cols-2 gap-1.5 px-3 pb-2.5">
          <PresetButton pressed={isRecommended} onClick={() => preset(RECOMMENDED_LAB_STATE)}>
            Recommended
          </PresetButton>
          <PresetButton pressed={isToday} onClick={() => preset(DEFAULT_LAB_STATE)}>
            Today (main)
          </PresetButton>
        </div>
        {!collapsed && (
          <div className="max-h-[60vh] space-y-2.5 overflow-y-auto border-t border-theme-border px-3 pb-3 pt-2.5">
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
                      {option.value === RECOMMENDED_LAB_STATE[key] && <span className="ml-1 opacity-60" title="Recommended">★</span>}
                    </button>
                  ))}
                </div>
              </div>
            ))}
            <p className="text-[11px] leading-snug text-theme-text-tertiary">★ marks the recommended option. Ctrl/⌘+Shift+L folds this panel.</p>
          </div>
        )}
      </div>
    </PageArtProvider>
  )
}

function PresetButton({ pressed, onClick, children }: { pressed: boolean; onClick: () => void; children: ReactNode }) {
  return (
    <button
      type="button"
      aria-pressed={pressed}
      onClick={onClick}
      className={clsx(
        'rounded-md border px-2 py-1.5 text-xs font-medium',
        pressed ? 'border-transparent bg-accent text-on-brand' : 'border-theme-border bg-theme-elevated text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary',
      )}
    >
      {children}
    </button>
  )
}
