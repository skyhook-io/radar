import { useCallback, useEffect, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'
import { FolderTree, ShieldCheck, ChevronDown, Check } from 'lucide-react'
import { clsx } from 'clsx'
import type { TopologyMode, GroupingMode } from '../../types/core'
import { Tooltip } from '../ui/Tooltip'
import { useAnimatedUnmount } from '../../hooks/useAnimatedUnmount'
import { TRANSITION_MENU, overlayExitMs, overlayTransitionStyle } from '../../utils/animation'

interface TopologyControlsProps {
  viewMode: TopologyMode
  onViewModeChange: (mode: TopologyMode) => void
  groupingMode: GroupingMode
  onGroupingModeChange: (mode: GroupingMode) => void
  showNoGrouping?: boolean
  showPolicyEffect?: boolean
  onShowPolicyEffectChange?: (show: boolean) => void
  /**
   * When true, replaces the legacy "Network Flow" button with "Architecture" (requires /api/architecture).
   * Defaults to false so direct @skyhook-io/k8s-ui consumers keep Network Flow until opting in.
   */
  showArchitectureMode?: boolean
  /** Show the "Fleet" button (CAPI cluster management view) */
  showFleetMode?: boolean
  /**
   * Navigate to the observed-traffic view. When provided, the "Network Flow"
   * tooltip offers a link to it — disambiguating the config-derived flow graph
   * here from the live, observed Traffic view. Omitted by hosts without one.
   */
  onNavigateToTraffic?: () => void
  /** Optional leading element (e.g. a freshness/liveness indicator). */
  leadingSlot?: ReactNode
}

export function TopologyControls({
  viewMode,
  onViewModeChange,
  groupingMode,
  onGroupingModeChange,
  showNoGrouping = true,
  showPolicyEffect = false,
  onShowPolicyEffectChange,
  showArchitectureMode = false,
  showFleetMode = false,
  onNavigateToTraffic,
  leadingSlot,
}: TopologyControlsProps) {
  const [groupOpen, setGroupOpen] = useState(false)
  const { shouldRender: groupRender, isOpen: groupShown } = useAnimatedUnmount(groupOpen, overlayExitMs('menu'))
  const groupRef = useRef<HTMLDivElement>(null)
  const groupTriggerRef = useRef<HTMLButtonElement>(null)
  const groupItemRefs = useRef<(HTMLButtonElement | null)[]>([])

  const groupOptions: { value: GroupingMode; label: string }[] = [
    ...(showNoGrouping ? [{ value: 'none' as GroupingMode, label: 'No Grouping' }] : []),
    { value: 'namespace', label: 'By Namespace' },
    { value: 'app', label: 'By App Label' },
  ]
  const currentGroupLabel = groupOptions.find((o) => o.value === groupingMode)?.label ?? 'Grouping'

  const closeGroup = useCallback((restoreFocus = false) => {
    setGroupOpen(false)
    if (restoreFocus) groupTriggerRef.current?.focus()
  }, [])

  // On open, move focus onto the active option so the menu is keyboard-navigable.
  // The items exist only once the presence hook has mounted the menu, so this
  // waits for `groupRender`.
  useEffect(() => {
    if (!groupOpen || !groupRender) return
    const active = Math.max(0, groupOptions.findIndex((o) => o.value === groupingMode))
    groupItemRefs.current[active]?.focus()
    // groupOptions/groupingMode are read once at open; re-running on their
    // identity change would steal focus mid-interaction.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [groupOpen, groupRender])

  useEffect(() => {
    if (!groupOpen) return
    const onDown = (e: MouseEvent) => {
      if (groupRef.current && !groupRef.current.contains(e.target as Node)) setGroupOpen(false)
    }
    document.addEventListener('mousedown', onDown)
    return () => document.removeEventListener('mousedown', onDown)
  }, [groupOpen])

  const onGroupMenuKey = (e: KeyboardEvent<HTMLDivElement>) => {
    const items = groupItemRefs.current.filter(Boolean) as HTMLButtonElement[]
    const i = items.indexOf(document.activeElement as HTMLButtonElement)
    if (e.key === 'ArrowDown') { e.preventDefault(); items[(i + 1) % items.length]?.focus() }
    else if (e.key === 'ArrowUp') { e.preventDefault(); items[(i - 1 + items.length) % items.length]?.focus() }
    else if (e.key === 'Home') { e.preventDefault(); items[0]?.focus() }
    else if (e.key === 'End') { e.preventDefault(); items[items.length - 1]?.focus() }
    else if (e.key === 'Escape') { e.preventDefault(); closeGroup(true) }
  }

  return (
    // Layout-neutral (positioned by the host's overlay bar): `relative` anchors
    // its own dropdowns; `pointer-events-auto` inside the pointer-events-none bar.
    <div className="relative flex items-center gap-2 pointer-events-auto phone:flex-wrap phone:gap-1.5">
      {/* Freshness/liveness status — backed for legibility over the canvas but
          borderless + divided off, so it reads as a status, not another control. */}
      {leadingSlot && (
        <>
          <div className="flex items-center rounded-lg bg-theme-surface/80 px-2.5 py-1.5 backdrop-blur">
            {leadingSlot}
          </div>
          <div className="h-5 w-px bg-theme-border/70" />
        </>
      )}
      {/* Policy effect toggle (hidden in Architecture mode which uses its own layer controls) */}
      {viewMode !== 'architecture' && onShowPolicyEffectChange && (
        <button
          onClick={() => onShowPolicyEffectChange(!showPolicyEffect)}
          className={`flex items-center gap-1.5 px-2.5 py-1.5 text-xs rounded-lg border transition-colors ${
            showPolicyEffect
              ? 'bg-indigo-600 text-white border-indigo-600'
              : 'bg-theme-surface/90 backdrop-blur text-theme-text-secondary border-theme-border hover:text-theme-text-primary'
          }`}
          title="Show NetworkPolicy effects on edges"
        >
          <ShieldCheck className="w-3.5 h-3.5" />
          Policies
        </button>
      )}

      {/* Grouping selector — themed dropdown (not a native <select>). */}
      {viewMode !== 'architecture' && (
      <div ref={groupRef} className="relative">
        <button
          ref={groupTriggerRef}
          type="button"
          onClick={() => setGroupOpen((v) => !v)}
          aria-haspopup="menu"
          aria-expanded={groupOpen}
          className="flex items-center gap-1.5 px-2 py-1.5 bg-theme-surface/90 backdrop-blur border border-theme-border rounded-lg text-xs text-theme-text-primary hover:bg-theme-elevated transition-colors"
        >
          <FolderTree className="w-3.5 h-3.5 text-theme-text-secondary" />
          {currentGroupLabel}
          <ChevronDown className="w-3 h-3 text-theme-text-tertiary" />
        </button>
        {groupRender && (
          <div
            role="menu"
            onKeyDown={onGroupMenuKey}
            inert={!groupOpen}
            className={clsx(
              'absolute right-0 top-full mt-1 z-50 min-w-[160px] origin-top-right rounded-lg border border-theme-border bg-theme-raised py-1 shadow-xl',
              TRANSITION_MENU,
              groupShown ? 'opacity-100 translate-y-0 scale-100' : 'opacity-0 -translate-y-1 scale-[0.97]',
              !groupOpen && 'pointer-events-none',
            )}
            style={overlayTransitionStyle(groupShown, 'menu')}
          >
            {groupOptions.map((o, idx) => (
              <button
                key={o.value}
                ref={(el) => { groupItemRefs.current[idx] = el }}
                type="button"
                role="menuitemradio"
                aria-checked={groupingMode === o.value}
                onClick={() => { onGroupingModeChange(o.value); closeGroup(true) }}
                className="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary focus:bg-theme-hover focus:text-theme-text-primary focus:outline-none transition-colors"
              >
                <Check className={clsx('w-3.5 h-3.5 shrink-0', groupingMode === o.value ? 'opacity-100 text-skyhook-500' : 'opacity-0')} />
                <span className="truncate">{o.label}</span>
              </button>
            ))}
          </div>
        )}
      </div>
      )}

      {/* View mode toggle */}
      <div className="flex items-center gap-0.5 p-1 bg-theme-surface/90 backdrop-blur border border-theme-border rounded-lg">
        {showArchitectureMode ? (
          <Tooltip
            position="bottom"
            content={
              <div className="space-y-1.5 text-left">
                <p className="text-theme-text-secondary">
                  System architecture — hides cluster add-ons and Kubernetes plumbing, groups
                  services by app/namespace, and fuses live traffic with Ingress/Gateway routes and inferred links.
                </p>
                {onNavigateToTraffic && (
                  <p className="text-theme-text-tertiary">
                    Want raw observed flows, latencies &amp; error rates?{' '}
                    <button
                      type="button"
                      onClick={onNavigateToTraffic}
                      className="text-skyhook-600 dark:text-skyhook-400 hover:underline underline-offset-2 font-medium"
                    >
                      Open Live Traffic →
                    </button>
                  </p>
                )}
              </div>
            }
          >
            <button
              onClick={() => onViewModeChange('architecture')}
              className={`px-2.5 py-1 text-xs rounded-md transition-colors whitespace-nowrap ${
                viewMode === 'architecture'
                  ? 'bg-skyhook-600 text-on-brand'
                  : 'text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated'
              }`}
            >
              Architecture
            </button>
          </Tooltip>
        ) : (
          <Tooltip
            position="bottom"
            content="Network flow from Ingress, Gateway, and Service configuration (older Radar fallback)."
          >
            <button
              onClick={() => onViewModeChange('traffic')}
              className={`px-2.5 py-1 text-xs rounded-md transition-colors whitespace-nowrap ${
                viewMode === 'traffic'
                  ? 'bg-skyhook-600 text-on-brand'
                  : 'text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated'
              }`}
            >
              Network Flow
            </button>
          </Tooltip>
        )}
        <Tooltip
          position="bottom"
          content="Full Kubernetes ownership tree — Deployments, ReplicaSets, Pods, Services, ConfigMaps, PVCs, and NetworkPolicies."
        >
          <button
            onClick={() => onViewModeChange('resources')}
            className={`px-2.5 py-1 text-xs rounded-md transition-colors ${
              viewMode === 'resources'
                ? 'bg-skyhook-600 text-on-brand'
                : 'text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated'
            }`}
          >
            Resources
          </button>
        </Tooltip>
        {showFleetMode && (
          <Tooltip position="bottom" content="Cluster API fleet view — shows only CAPI resources and nodes">
            <button
              onClick={() => onViewModeChange('fleet')}
              className={`px-2.5 py-1 text-xs rounded-md transition-colors ${
                viewMode === 'fleet'
                  ? 'bg-skyhook-600 text-on-brand'
                  : 'text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated'
              }`}
            >
              Fleet
            </button>
          </Tooltip>
        )}
      </div>
    </div>
  )
}
