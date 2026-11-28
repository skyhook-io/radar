import { useState, type ReactNode } from 'react'
import { Pause, Play } from 'lucide-react'
import { ActionConfirmDialog, type ActionConfirmResult } from './ActionConfirmDialog'
import { Tooltip } from '../ui/Tooltip'
import { isKueueQueuedJob } from '../resources/resource-utils'
import { isApiGroup } from '../resources/resource-utils-cnpg'
import { JOBSET_API_VERSION } from '../resources/resource-utils-jobset-lws'

const JOBSET_GROUP = JOBSET_API_VERSION.slice(0, JOBSET_API_VERSION.indexOf('/'))

function getJobSetControllerOwner(data: any): { name?: string } | undefined {
  const refs = data?.metadata?.ownerReferences
  if (!Array.isArray(refs)) return undefined
  return refs.find(
    (ref: any) => ref?.controller === true && ref?.kind === 'JobSet' && isApiGroup(ref?.apiVersion, JOBSET_GROUP),
  )
}

export type JobSuspendActionState =
  | { state: 'none' }
  | { state: 'managed'; suspended: boolean; reason: string }
  | { state: 'suspend'; activePods: number }
  | { state: 'resume'; activePods: number }

const TERMINAL_JOB_CONDITIONS = new Set(['Complete', 'Failed', 'SuccessCriteriaMet', 'FailureTarget'])

function isTerminalJob(data: any): boolean {
  const completionTime = data?.status?.completionTime
  if (typeof completionTime === 'string' && completionTime.trim() !== '') return true
  const conditions = Array.isArray(data?.status?.conditions) ? data.status.conditions : []
  return conditions.some((c: any) => c?.status === 'True' && TERMINAL_JOB_CONDITIONS.has(c?.type))
}

export function getJobSuspendActionState(data: any, kueueManaged = false): JobSuspendActionState {
  if (data?.kind !== 'Job') return { state: 'none' }
  if (data?.apiVersion && data.apiVersion !== 'batch/v1') return { state: 'none' }
  if (data?.metadata?.deletionTimestamp) return { state: 'none' }
  if (isTerminalJob(data)) return { state: 'none' }

  const suspended = data?.spec?.suspend === true
  const jobSetOwner = getJobSetControllerOwner(data)
  if (jobSetOwner) {
    const label = typeof jobSetOwner.name === 'string' && jobSetOwner.name.trim() !== '' ? `JobSet ${jobSetOwner.name}` : 'a JobSet'
    return {
      state: 'managed',
      suspended,
      reason: `Managed by ${label} — suspend or resume the JobSet instead.`,
    }
  }
  if (kueueManaged || isKueueQueuedJob(data)) {
    return {
      state: 'managed',
      suspended,
      reason: 'Managed by Kueue — suspend or resume this Job through Kueue instead.',
    }
  }

  const activePods = typeof data?.status?.active === 'number' && data.status.active > 0 ? data.status.active : 0
  return suspended ? { state: 'resume', activePods } : { state: 'suspend', activePods }
}

export interface JobSuspendActionProps {
  data: any
  namespace: string
  name: string
  kueueManaged?: boolean
  onSuspendJob?: (params: { namespace: string; name: string; uid: string }) => void | Promise<unknown>
  onResumeJob?: (params: { namespace: string; name: string; uid: string }) => void | Promise<unknown>
  isSuspendingJob?: boolean
  isResumingJob?: boolean
}

export function JobSuspendAction({
  data,
  namespace,
  name,
  kueueManaged = false,
  onSuspendJob,
  onResumeJob,
  isSuspendingJob,
  isResumingJob,
}: JobSuspendActionProps) {
  const actionState = getJobSuspendActionState(data, kueueManaged)
  const target = { key: `${namespace}/${name}`, uid: data?.metadata?.uid as string | undefined }
  const [draft, setDraft] = useState<{ target: typeof target; namespace: string; name: string; activePods: number } | null>(null)
  const [open, setOpen] = useState(false)
  const [suspendPending, setSuspendPending] = useState(false)
  const [resumePending, setResumePending] = useState(false)
  const [dialogResult, setDialogResult] = useState<ActionConfirmResult | undefined>(undefined)

  const targetMatches = draft !== null && draft.target.key === target.key && draft.target.uid === target.uid
  if (open && !suspendPending && (!onSuspendJob || actionState.state !== 'suspend' || !targetMatches)) {
    setOpen(false)
    setDialogResult(undefined)
  }

  const handleConfirmSuspend = () => {
    const uid = draft?.target.uid
    if (!open || !draft || !onSuspendJob || !uid || suspendPending) return
    setSuspendPending(true)
    setDialogResult(undefined)
    Promise.resolve(onSuspendJob({ namespace: draft.namespace, name: draft.name, uid }))
      .then(() => {
        setOpen(false)
        setDialogResult(undefined)
      })
      .catch((error: unknown) => {
        const message = error instanceof Error ? error.message : 'Could not suspend this Job.'
        setDialogResult({ state: 'error', title: 'Could not suspend Job', message })
      })
      .finally(() => setSuspendPending(false))
  }

  const handleResume = () => {
    const uid = target.uid
    if (!onResumeJob || !uid || resumePending || isResumingJob) return
    setResumePending(true)
    Promise.resolve(onResumeJob({ namespace, name, uid }))
      .catch(() => {})
      .finally(() => setResumePending(false))
  }

  const suspendBusy = Boolean(isSuspendingJob || suspendPending)
  const resumeBusy = Boolean(isResumingJob || resumePending)
  const dialogActivePods = draft?.activePods ?? (actionState.state === 'suspend' ? actionState.activePods : 0)

  let control: ReactNode = null
  if (actionState.state === 'managed') {
    const hasCallback = actionState.suspended ? Boolean(onResumeJob) : Boolean(onSuspendJob)
    if (hasCallback) {
      control = (
        <Tooltip content={actionState.reason} delay={150}>
          <button
            type="button"
            disabled
            className="flex items-center gap-1.5 px-2.5 py-1.5 text-xs font-medium btn-brand-muted rounded-lg disabled:cursor-not-allowed disabled:opacity-50"
          >
            {actionState.suspended ? <Play className="w-3.5 h-3.5" /> : <Pause className="w-3.5 h-3.5" />}
            {actionState.suspended ? 'Resume' : 'Suspend…'}
          </button>
        </Tooltip>
      )
    }
  } else if (actionState.state === 'resume' && onResumeJob) {
    control = (
      <>
        <Tooltip content="Resume this suspended Job so Kubernetes can schedule Pods again" delay={150}>
          <button
            type="button"
            onClick={handleResume}
            disabled={resumeBusy || !target.uid}
            aria-busy={resumeBusy}
            className="flex items-center gap-1.5 px-2.5 py-1.5 text-xs font-medium btn-brand rounded-lg disabled:opacity-50"
          >
            <Play className={`w-3.5 h-3.5 ${resumeBusy ? 'animate-pulse' : ''}`} />
            {resumeBusy ? 'Resuming…' : 'Resume'}
          </button>
        </Tooltip>
        <span className="sr-only" aria-live="polite">
          {resumeBusy ? 'Resuming Job' : ''}
        </span>
      </>
    )
  } else if (actionState.state === 'suspend' && onSuspendJob) {
    control = (
      <>
        <Tooltip content="Suspend this Job and terminate active Pods" delay={150}>
          <button
            type="button"
            onClick={() => {
              setDraft({ target, namespace, name, activePods: actionState.activePods })
              setDialogResult(undefined)
              setOpen(true)
            }}
            disabled={suspendBusy || !target.uid}
            aria-busy={suspendBusy}
            className="flex items-center gap-1.5 px-2.5 py-1.5 text-xs font-medium btn-brand-muted rounded-lg disabled:opacity-50"
          >
            <Pause className={`w-3.5 h-3.5 ${suspendBusy ? 'animate-pulse' : ''}`} />
            {suspendBusy ? 'Suspending…' : 'Suspend…'}
          </button>
        </Tooltip>
        <span className="sr-only" aria-live="polite">
          {suspendBusy ? 'Suspending Job' : ''}
        </span>
      </>
    )
  }

  if (!control && !draft) return null

  return (
    <>
      {control}
      {draft && (
        <ActionConfirmDialog
          open={open}
          onClose={() => {
            setOpen(false)
            setDialogResult(undefined)
          }}
          onConfirm={handleConfirmSuspend}
          isLoading={suspendPending}
          title="Suspend Job"
          subject={{ kind: 'Job', namespace: draft.namespace, name: draft.name }}
          effect={dialogActivePods > 0
            ? `Suspending this Job terminates its ${dialogActivePods} active ${dialogActivePods === 1 ? 'Pod' : 'Pods'} and stops new Pods from starting until you resume it.`
            : 'Suspending this Job terminates any active Pods and stops new Pods from starting until you resume it.'}
          warnings={dialogActivePods > 0 ? ['In-progress work in those Pods may be lost.'] : undefined}
          confirmLabel="Suspend Job"
          disruptive
          result={dialogResult}
        />
      )}
    </>
  )
}
