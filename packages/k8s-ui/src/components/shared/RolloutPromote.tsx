import { createContext, useContext, type ReactNode } from 'react'
import { clsx } from 'clsx'
import { SEVERITY_BADGE_BORDERED } from '../../utils/badge-colors'

/** An Argo Rollout waiting for a person, as a graph card showed it. `gate` is
 *  the pause it waited at; the server promotes only while it still waits
 *  there. */
export interface RolloutPromoteTarget {
  namespace: string
  name: string
  gate: string
  label: string
  detail?: string
}

/** Set by a host that can promote a Rollout from the GitOps tree and topology:
 *  it renders the card's Promote control (usually a `RolloutPromoteChip`, or
 *  nothing when the user may not promote). Without it the cards show the wait
 *  and no button. */
export const RolloutPromoteContext = createContext<((target: RolloutPromoteTarget) => ReactNode) | null>(null)

export function RolloutPromoteButton({ target }: { target: RolloutPromoteTarget }) {
  const render = useContext(RolloutPromoteContext)
  return render ? <>{render(target)}</> : null
}

export function RolloutPromoteChip({ onClick }: { onClick: () => void }) {
  return (
    <button
      type="button"
      // nodrag/nopan: React Flow would otherwise take the press as a drag;
      // stopPropagation keeps the card's own click (open the drawer) out of it.
      className={clsx('nodrag nopan shrink-0 rounded border px-1.5 py-px text-[10px] font-medium leading-4 hover:brightness-110', SEVERITY_BADGE_BORDERED.warning)}
      onClick={(e) => { e.stopPropagation(); onClick() }}
      onDoubleClick={(e) => e.stopPropagation()}
    >
      Promote
    </button>
  )
}
