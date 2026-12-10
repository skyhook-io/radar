import { createContext, useContext } from 'react'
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

/** Set by a host that can promote a Rollout from the GitOps tree and topology
 *  (behind its own confirmation). Without it the cards show the wait and no
 *  button. */
export const RolloutPromoteContext = createContext<((target: RolloutPromoteTarget) => void) | null>(null)

export function RolloutPromoteButton({ target }: { target: RolloutPromoteTarget }) {
  const onPromote = useContext(RolloutPromoteContext)
  if (!onPromote) return null
  return (
    <button
      type="button"
      // nodrag/nopan: React Flow would otherwise take the press as a drag;
      // stopPropagation keeps the card's own click (open the drawer) out of it.
      className={clsx('nodrag nopan shrink-0 rounded border px-1.5 py-px text-[10px] font-medium leading-4 hover:brightness-110', SEVERITY_BADGE_BORDERED.warning)}
      onClick={(e) => { e.stopPropagation(); onPromote(target) }}
      onDoubleClick={(e) => e.stopPropagation()}
    >
      Promote
    </button>
  )
}
