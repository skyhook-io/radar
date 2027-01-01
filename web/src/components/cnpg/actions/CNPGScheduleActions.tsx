import { useState } from 'react'
import { useCNPGNavigate } from '../useCNPGNavigate'
import { cnpgDetailPath } from '../routes'
import { ActionConfirmDialog, CNPGSchedulePreviewFacts, FactGrid, Tooltip, objectActionClass, useDebouncedValue } from '@skyhook-io/k8s-ui'
import { CalendarClock, Pause, Play } from 'lucide-react'
import { useCNPGAction, useCNPGScheduleCapabilities, useCNPGSchedulePreview, type CNPGScheduleActionName } from '../../../api/cnpg'
import { actionDialogResult, capabilityReason } from '../../../api/actions'
import { useToast } from '../../ui/Toast'
import { useCNPGWriteGuard } from './useCNPGWriteGuard'
import { cnpgOperatorActionNote } from '../operatorStatus'
import { trackCNPGOperation } from '../operations/store'
import { CNPGScheduleInput } from '../protection/CNPGScheduleInput'
import { CNPGScheduleRepairButton } from '../protection/CNPGScheduleRepairButton'
import { DialogPresence } from '@skyhook-io/k8s-ui/components/ui/DialogPresence'

/** Suspend, resume, run a ScheduledBackup's settings once, or change its schedule. */
/** In a drawer only the buttons show: the summary carries the blocker, the buttons' tooltips the reason. */
export function CNPGScheduleActions({ namespace, name, compact = false }: { namespace: string; name: string; compact?: boolean }) {
  const caps = useCNPGScheduleCapabilities(namespace, name)
  const navigate = useCNPGNavigate()
  const [open, setOpen] = useState<CNPGScheduleActionName | null>(null)
  const data = caps.data
  if (!data) return null
  const btn = (id: CNPGScheduleActionName, label: string, Icon: typeof Play) => {
    const cap = data.actions[id]
    return (
      <Tooltip key={id} content={capabilityReason(cap)} position="bottom">
        <button type="button" className={objectActionClass('write')} aria-disabled={!cap.allowed} onClick={() => { if (cap.allowed) setOpen(id) }}>
          <Icon className="h-3.5 w-3.5" />
          {label}
        </button>
      </Tooltip>
    )
  }
  return (
    <div className="space-y-1.5">
      <div className="flex flex-nowrap items-center gap-1.5">
      {btn('run', 'Run now', Play)}
      {data.facts.suspended ? btn('resume', 'Resume', Play) : btn('suspend', 'Suspend', Pause)}
      {btn('setSchedule', 'Edit schedule', CalendarClock)}
      </div>
      {!compact && !data.actions.run.allowed && <div className="text-xs text-theme-text-secondary">{(() => {
        const reason = capabilityReason(data.actions.run) ?? ''
        const cluster = data.facts.cluster
        const destinationBlocked = data.actions.run.reasonCode === 'backup_destination'
        return <>{reason}{cluster && destinationBlocked && <button type="button" className="ml-1 text-accent-text hover:underline" onClick={() => navigate(cnpgDetailPath({ plural: 'clusters', namespace, name: cluster }, data.context, 'backups'))}>Cluster {cluster} Backups →</button>}</>
      })()}</div>}
      {!compact && data.actions.run.reasonCode === 'backup_destination' && <CNPGScheduleRepairButton namespace={namespace} name={name} />}
      <DialogPresence>{open === 'setSchedule' && <EditScheduleDialog namespace={namespace} name={name} onClose={() => setOpen(null)} />}</DialogPresence>
      <DialogPresence>{open && open !== 'setSchedule' && <ScheduleDialog kind={open} namespace={namespace} name={name} onClose={() => setOpen(null)} />}</DialogPresence>
    </div>
  )
}

function EditScheduleDialog({ namespace, name, onClose }: { namespace: string; name: string; onClose: () => void }) {
  const caps = useCNPGScheduleCapabilities(namespace, name)
  const mutation = useCNPGAction('scheduledbackups', namespace, name, caps.data?.context)
  const { showSuccess } = useToast()
  const data = caps.data!
  const current = data.facts.schedule
  const [draft, setDraft] = useState(current)
  const debounced = useDebouncedValue(draft.trim(), 300)
  const preview = useCNPGSchedulePreview(namespace, name, debounced, debounced !== '')
  const guard = useCNPGWriteGuard({ namespace, name, scope: { kind: 'spec', paths: ['spec.schedule'] }, targetKind: 'ScheduledBackup' })
  const operatorNote = cnpgOperatorActionNote(data.operator)
  const next = draft.trim()
  const settled = debounced === next && preview.data?.schedule === next && !preview.isFetching
  const p = settled ? preview.data : undefined
  const disabledReason = !data.actions.setSchedule.allowed ? data.actions.setSchedule.reason : preview.error ? 'The schedule could not be checked' : undefined
  const incompleteReason =
    next === ''
      ? 'Enter a schedule'
      : next === current
        ? 'The schedule is unchanged'
        : !settled
          ? 'Checking the schedule…'
          : p && !p.valid
            ? 'The operator cannot run this schedule'
            : undefined
  const warnings = [...(operatorNote?.tone === 'warning' ? [operatorNote.text] : []), ...(p?.valid && p.runsImmediately ? [p.clock?.declared ? 'The declared operator clock indicates a due run: saving can create one backup right away.' : 'The UTC estimate indicates a due run. The operator clock is not verified, so saving may create one backup right away.'] : [])]
  return (
    <ActionConfirmDialog
      open
      onClose={onClose}
      onConfirm={() =>
        mutation.mutate(
          {
            action: 'setSchedule',
            request: { reviewedContext: data.context, uid: data.uid, facts: data.facts, params: { schedule: next } },
          },
          {
            onSuccess: () => {
              showSuccess(`${name} now runs on ${next}.`)
              onClose()
            },
          },
        )
      }
      title={`Edit ${name}'s schedule`}
      subject={{ kind: 'ScheduledBackup', namespace, name }}
      context={data.context}
      effect={`Backups of ${data.facts.cluster} are taken on the new schedule. Method, target and other settings are unchanged.`}
      notes={operatorNote?.tone === 'info' ? [operatorNote.text] : []}
      warnings={warnings}
      writes={[{ summary: `patch ScheduledBackup ${namespace}/${name}`, detail: `spec.schedule = "${next}" (was "${current}")` }]}
      guard={guard.node}
      guardSatisfied={guard.satisfied}
      confirmLabel="Save schedule"
      isLoading={mutation.isPending}
      result={actionDialogResult(mutation.outcomeError ?? mutation.error, { unknown: "An earlier write to this ScheduledBackup may have taken effect" })}
      disabledReason={disabledReason}
      incompleteReason={incompleteReason}
    >
      <div className="space-y-2">
        <CNPGScheduleInput value={draft} onChange={setDraft} />
        {preview.error && next !== '' && (
          <div className="text-xs text-theme-text-tertiary">The schedule could not be checked: {preview.error instanceof Error ? preview.error.message : 'unknown error'}</div>
        )}
        {preview.data && next !== '' && (
          <div className={settled ? undefined : 'opacity-60'}>
            <FactGrid>
              <CNPGSchedulePreviewFacts preview={preview.data} />
            </FactGrid>
          </div>
        )}
        <div className="text-[11.5px] text-theme-text-tertiary">Checked by Radar with the parser CloudNativePG uses; the operator's admission webhook checks it again on save.</div>
      </div>
    </ActionConfirmDialog>
  )
}

function ScheduleDialog({ kind, namespace, name, onClose }: { kind: CNPGScheduleActionName; namespace: string; name: string; onClose: () => void }) {
  const caps = useCNPGScheduleCapabilities(namespace, name)
  const mutation = useCNPGAction('scheduledbackups', namespace, name, caps.data?.context)
  const { showSuccess } = useToast()
  const data = caps.data!
  const overdue = !!data.facts.nextScheduleTime && Date.parse(data.facts.nextScheduleTime) < Date.now()
  const spec =
    kind === 'run'
      ? {
          title: `Create a backup using ${name}'s settings?`,
          confirm: 'Create Backup',
          effect: `Creates one Backup of ${data.facts.cluster} with this schedule's method, plugin, online and target settings. The schedule itself is not changed and its next run still happens on time.`,
          writes: [{ summary: `create Backup ${namespace}/${name}-manual-<timestamp>`, detail: 'spec copied from the ScheduledBackup (method, pluginConfiguration, online, onlineConfiguration, target)' }],
          notes: ['This Backup is not owned by the schedule, so it outlives it.'],
          scope: { kind: 'create-child' as const },
        }
      : kind === 'suspend'
        ? {
            title: `Suspend ${name}?`,
            confirm: 'Suspend',
            effect: `No new backups of ${data.facts.cluster} are taken on this schedule until it is resumed.`,
            writes: [{ summary: `patch ScheduledBackup ${namespace}/${name}`, detail: 'spec.suspend = true' }],
            notes: [] as string[],
            scope: { kind: 'spec' as const, paths: ['spec.suspend'] },
          }
        : {
            title: `Resume ${name}?`,
            confirm: 'Resume',
            effect: `Backups of ${data.facts.cluster} are taken on this schedule again.`,
            writes: [{ summary: `patch ScheduledBackup ${namespace}/${name}`, detail: 'spec.suspend = false' }],
            notes: overdue ? ['The next run is overdue, so the operator takes one catch-up backup right away. Missed runs are not replayed.'] : [],
            scope: { kind: 'spec' as const, paths: ['spec.suspend'] },
          }
  const guard = useCNPGWriteGuard({ namespace, name, scope: spec.scope, targetKind: 'ScheduledBackup' })
  const operatorNote = cnpgOperatorActionNote(data.operator)
  return (
    <ActionConfirmDialog
      open
      onClose={onClose}
      onConfirm={() =>
        mutation.mutate(
          { action: kind, request: { reviewedContext: data.context, uid: data.uid, facts: data.facts } },
          {
            onSuccess: (r) => {
              if (kind === 'run' && r.backup) {
                trackCNPGOperation({
                  kind: 'run',
                  label: `Backup ${r.backup} (from ${name})`,
                  context: data.context,
                  namespace,
                  cluster: data.facts.cluster,
                  clusterUID: data.facts.clusterUID,
                  target: { name: r.backup },
                  link: { kind: 'Backup', group: 'postgresql.cnpg.io', name: r.backup },
                })
              }
              showSuccess(kind === 'run' ? `Backup ${r.backup ?? ''} requested.` : kind === 'suspend' ? `${name} suspended.` : `${name} resumed.`)
              onClose()
            },
          },
        )
      }
      title={spec.title}
      subject={{ kind: 'ScheduledBackup', namespace, name }}
      context={data.context}
      effect={spec.effect}
      notes={operatorNote?.tone === 'info' ? [...spec.notes, operatorNote.text] : spec.notes}
      warnings={operatorNote?.tone === 'warning' ? [operatorNote.text] : undefined}
      writes={spec.writes}
      guard={guard.node}
      guardSatisfied={guard.satisfied}
      confirmLabel={spec.confirm}
      isLoading={mutation.isPending}
      result={actionDialogResult(mutation.outcomeError ?? mutation.error, { unknown: "An earlier write to this ScheduledBackup may have taken effect" })}
      disabledReason={data.actions[kind].allowed ? undefined : data.actions[kind].reason}
    />
  )
}
