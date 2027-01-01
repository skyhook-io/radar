import { useState, useRef, useEffect, useCallback } from 'react'
import { HelpCircle } from 'lucide-react'
import { clsx } from 'clsx'
import { isTouchIntent } from '@skyhook-io/k8s-ui'
import { PopoverSurface } from '@skyhook-io/k8s-ui/components/ui/PopoverSurface'

// The query operators recognized by the search engine (internal/search/parse.go).
const OPERATORS: { syntax: string; desc: string }[] = [
  { syntax: 'ns:prod', desc: 'filter by namespace' },
  { syntax: 'kind:Deployment', desc: 'filter by resource kind' },
  { syntax: 'kind:Event', desc: 'search Events by name' },
  { syntax: 'label:app=api', desc: 'filter by label' },
  { syntax: 'image:nginx', desc: 'match container image' },
  { syntax: 'redis cache', desc: 'multiple terms — all must match' },
]

// A "?" affordance that reveals the search query syntax on HOVER (a transient
// reference tooltip, not a second click-to-open panel stacked over the results).
// Self-contained + portaled to <body> so the header's stacking context can't
// trap it; a short close grace lets the pointer travel onto the card.
// A tap also fires mouseenter, and the "?" can sit right under the finger
// that just opened the search box, so hover ignores a tap's side effects. A
// click (a tap, or assistive-technology activation) toggles the card, except
// right after a mouse hover opened it; a tap elsewhere closes it.
export function SearchSyntaxHelp({ eventContentSearch = false }: { eventContentSearch?: boolean }) {
  const [open, setOpen] = useState(false)
  const btnRef = useRef<HTMLButtonElement>(null)
  const popRef = useRef<HTMLDivElement>(null)
  const closeTimer = useRef<ReturnType<typeof setTimeout>>(undefined)
  const [anchor, setAnchor] = useState<{ right: number; top: number } | null>(null)

  const show = useCallback(() => { clearTimeout(closeTimer.current); setOpen(true) }, [])
  const openedByHover = useRef(false)
  const scheduleHide = useCallback(() => {
    clearTimeout(closeTimer.current)
    closeTimer.current = setTimeout(() => setOpen(false), 120)
  }, [])

  useEffect(() => {
    if (!open) return
    const onDown = (e: globalThis.PointerEvent) => {
      const t = e.target as Node
      if (!btnRef.current?.contains(t) && !popRef.current?.contains(t)) setOpen(false)
    }
    document.addEventListener('pointerdown', onDown)
    return () => document.removeEventListener('pointerdown', onDown)
  }, [open])

  useEffect(() => () => clearTimeout(closeTimer.current), [])

  useEffect(() => {
    if (!open) { setAnchor(null); return }
    const update = () => {
      const el = btnRef.current
      if (el) { const r = el.getBoundingClientRect(); setAnchor({ right: window.innerWidth - r.right, top: r.bottom + 6 }) }
    }
    update()
    window.addEventListener('resize', update)
    window.addEventListener('scroll', update, true)
    return () => {
      window.removeEventListener('resize', update)
      window.removeEventListener('scroll', update, true)
    }
  }, [open])

  return (
    <>
      <button
        ref={btnRef}
        type="button"
        tabIndex={-1}
        aria-label="Search syntax help"
        aria-expanded={open}
        onMouseEnter={() => { if (!isTouchIntent()) { openedByHover.current = !open; show() } }}
        onMouseLeave={() => { openedByHover.current = false; scheduleHide() }}
        onClick={() => {
          if (openedByHover.current) { openedByHover.current = false; return }
          setOpen((o) => !o)
        }}
        onMouseDown={(e) => e.preventDefault()}
        className={clsx('shrink-0 rounded p-0.5 cursor-help transition-colors', open ? 'text-theme-text-secondary' : 'text-theme-text-tertiary hover:text-theme-text-secondary')}
      >
        <HelpCircle className="w-3.5 h-3.5" />
      </button>
      <PopoverSurface
        open={open && anchor !== null}
        origin="top-right"
        portal
        ref={popRef}
        onMouseEnter={show}
        onMouseLeave={scheduleHide}
        onMouseDown={(e) => e.stopPropagation()}
        style={{ position: 'fixed', top: anchor?.top, right: anchor?.right, width: 280 }}
        className="z-[130] dialog shadow-theme-lg p-3"
      >
        <div className="text-[10px] font-semibold uppercase tracking-wider text-theme-text-tertiary mb-2">Search syntax</div>
        <div className="space-y-1.5">
          {OPERATORS.map((op) => (
            <div key={op.syntax} className="flex items-baseline gap-2">
              <code className="shrink-0 rounded bg-theme-elevated border border-theme-border-light px-1.5 py-0.5 text-xs text-theme-text-primary">{op.syntax}</code>
              <span className="text-xs text-theme-text-secondary">{op.syntax === 'kind:Event' && eventContentSearch ? 'search Event reasons and messages' : op.desc}</span>
            </div>
          ))}
        </div>
        <div className="mt-2.5 pt-2 border-t border-theme-border text-[11px] text-theme-text-tertiary">
          Type <code className="text-theme-text-secondary">ns:</code> or <code className="text-theme-text-secondary">kind:</code> for value suggestions.
        </div>
      </PopoverSurface>
    </>
  )
}
