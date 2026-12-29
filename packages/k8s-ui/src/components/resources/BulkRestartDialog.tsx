import { useRef } from 'react'
import { ConfirmDialog } from '../ui/ConfirmDialog'
import type { BulkRestartPlan } from '../../utils/bulk-restart-plan'

const count = (n: number, noun: string) => `${n} ${noun}${n === 1 ? '' : 's'}`
const label = (resource: { metadata?: { namespace?: string; name?: string } }) =>
  `${resource.metadata?.namespace ? `${resource.metadata.namespace}/` : ''}${resource.metadata?.name ?? ''}`

interface BulkRestartDialogProps {
  open: boolean
  kind: 'pods' | 'jobs'
  plan: BulkRestartPlan
  isLoading: boolean
  onClose: () => void
  onConfirm: () => void
}

/** Confirms restarting Pods (delete, and their controller replaces them) or Jobs (run again as new Jobs). */
export function BulkRestartDialog({ open, kind, plan, isLoading, onClose, onConfirm }: BulkRestartDialogProps) {
  const noun = kind === 'pods' ? 'Pod' : 'Job'
  const verb = kind === 'pods' ? 'Restart' : 'Re-run'
  // The selection clears as the dialog closes; keep its text through the exit.
  const shown = useRef(plan)
  if (open) shown.current = plan
  const { eligible, skipped, fullyRestarted, fromCronJob } = shown.current
  const n = eligible.length
  const message = n === 0
    ? `None of the selected ${noun}s can be ${kind === 'pods' ? 'restarted' : 're-run'}.`
    : kind === 'pods'
      ? 'Each Pod is deleted and its controller starts a new one. Data kept only inside a Pod is lost.'
      : `Each Job does its work again as a new Job with the same settings.${fromCronJob > 0 ? '' : ' The original stays.'}`
  const hasNotes = n === 0 || skipped.length > 0 || fullyRestarted.length > 0 || fromCronJob > 0

  return (
    <ConfirmDialog
      open={open}
      onClose={onClose}
      onConfirm={onConfirm}
      title={n === 0 ? `Nothing to ${verb.toLowerCase()}` : `${verb} ${count(n, noun)}?`}
      message={message}
      details={eligible.map(label).join('\n')}
      confirmLabel={`${verb} ${count(n, noun)}`}
      confirmDisabled={n === 0}
      variant="warning"
      showWarning={false}
      isLoading={isLoading}
      isClosable
    >
      {hasNotes && (
        <div className="space-y-4 text-sm">
          {fullyRestarted.length > 0 && (
            <p className="text-theme-text-secondary">
              <span className="font-medium text-theme-text-primary">Possible downtime.</span>{' '}
              This restarts every running Pod of {summarize(fullyRestarted)} at once. For a gradual restart, restart the workload instead.
            </p>
          )}
          {fromCronJob > 0 && (
            <p className="text-theme-text-secondary">
              {fromCronJob} came from a CronJob. {fromCronJob === 1 ? 'It uses' : 'They use'} the settings from that run, and the schedule does not change. The new run counts toward the CronJob's history limit, so older runs and their logs may be removed.
            </p>
          )}
          {skipped.length > 0 && (
            <div>
              <h4 className="font-medium text-theme-text-primary">{count(skipped.length, noun)} left alone</h4>
              <ul className="mt-2 max-h-48 space-y-2 overflow-y-auto">
                {skipped.map(({ resource, reason }) => (
                  <li key={resource.metadata?.uid ?? label(resource)}>
                    <span className="font-mono text-xs text-theme-text-primary [overflow-wrap:anywhere]">{label(resource)}</span>
                    <span className="block text-xs text-theme-text-secondary">{reason}</span>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
      )}
    </ConfirmDialog>
  )
}

function summarize(names: string[]): string {
  if (names.length === 1) return names[0]
  if (names.length <= 3) return `${names.slice(0, -1).join(', ')} and ${names[names.length - 1]}`
  return `${names.slice(0, 2).join(', ')} and ${names.length - 2} more workloads`
}
