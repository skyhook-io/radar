import { useCallback, useState, type ReactNode } from 'react'
import { ConfirmDialog, RolloutPromoteChip, RolloutPromoteContext, type RolloutPromoteTarget } from '@skyhook-io/k8s-ui'
import { useRadarFeature, useRolloutAction, useRolloutCapabilities } from '../../api/client'

/** Lets the GitOps tree and topology promote an Argo Rollout that waits for a
 *  person, behind a confirmation. The promote names the pause the card showed,
 *  so a card drawn before the Rollout moved on cannot lift a later pause. A
 *  Radar that can't bind a promote to a pause gets no button, and neither does
 *  a user who may not promote that Rollout. */
export function RolloutPromoteHost({ children }: { children: ReactNode }) {
  const { support } = useRadarFeature('rolloutPromoteGate')
  const [target, setTarget] = useState<RolloutPromoteTarget | null>(null)
  const open = target !== null
  const { data: capabilities, isLoading } = useRolloutCapabilities(target?.namespace ?? '', target?.name ?? '', open)
  const promote = useRolloutAction()
  const renderPromote = useCallback((t: RolloutPromoteTarget) => <PromoteIfAllowed target={t} onOpen={setTarget} />, [])

  const denied = capabilities && (!capabilities.promote || capabilities.terminating)
    ? capabilities.terminating
      ? 'This Rollout is being deleted.'
      : 'You are not allowed to promote this Rollout.'
    : null

  return (
    <RolloutPromoteContext.Provider value={support === 'unsupported' ? null : renderPromote}>
      {children}
      {target && (
        <ConfirmDialog
          open={open}
          onClose={() => setTarget(null)}
          onConfirm={() => promote.mutate(
            { action: 'promote', namespace: target.namespace, name: target.name, gate: target.gate },
            { onSettled: () => setTarget(null) },
          )}
          title={`Promote ${target.name}?`}
          message={`${target.label}${target.detail ? ` · ${target.detail}` : ''}`}
          confirmLabel="Promote"
          variant="default"
          isLoading={promote.isPending}
          confirmDisabled={isLoading || Boolean(denied)}
        >
          <p className="text-sm text-theme-text-secondary">
            {denied ?? 'Promoting lifts this pause and the rollout continues to its next step. If it has moved on since this card was drawn, nothing is changed.'}
          </p>
        </ConfirmDialog>
      )}
    </RolloutPromoteContext.Provider>
  )
}

// Shares its cache entry with the drawer and the dialog, so each waiting
// Rollout is asked about once.
function PromoteIfAllowed({ target, onOpen }: { target: RolloutPromoteTarget; onOpen: (t: RolloutPromoteTarget) => void }) {
  const { data } = useRolloutCapabilities(target.namespace, target.name)
  if (!data?.promote || data.terminating) return null
  return <RolloutPromoteChip onClick={() => onOpen(target)} />
}
