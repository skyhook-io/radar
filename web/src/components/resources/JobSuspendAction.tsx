import { useQuery } from '@tanstack/react-query'
import { CirclePause, CirclePlay } from 'lucide-react'
import {
  RESOURCE_ACTION_IDS,
  ReviewedActionDialog,
  objectActionClass,
  useReviewedActionSession,
  type ResourceActionClientAdapter,
} from '@skyhook-io/k8s-ui'
import { isJobTerminatingOrTerminal, isKueueQueuedJob } from '@skyhook-io/k8s-ui/components/resources/resource-utils'
import { isApiGroup } from '@skyhook-io/k8s-ui/components/resources/resource-primitives'
import { useKueueAdmission } from '../../api/client'
import { getApiBase } from '../../api/config'
import { useCurrentConnectionId } from '../../api/connectionBinding'
import { checkResourceActionAccess, resourceActionAccessKey } from '../../api/resourceActions'
import { ACCESS_STALE_MS } from './KueueWorkloadActiveAction'

export interface JobSuspendTarget {
  kind?: string
  apiVersion?: string
  metadata?: {
    namespace?: string
    name?: string
    uid?: string
    labels?: Record<string, string>
    annotations?: Record<string, string>
    ownerReferences?: Array<{ controller?: boolean; kind?: string; apiVersion?: string }>
    deletionTimestamp?: string
  }
  spec?: { suspend?: boolean; managedBy?: string }
  status?: { conditions?: Array<{ type: string; status: string }> }
}

function eligible(job: JobSuspendTarget) {
  if (job.apiVersion !== 'batch/v1' || job.kind !== 'Job' || isJobTerminatingOrTerminal(job)) return false
  if (job.spec?.managedBy != null && job.spec.managedBy !== 'kubernetes.io/job-controller') return false
  const prebuilt = 'kueue.x-k8s.io/prebuilt-workload-name'
  if (isKueueQueuedJob(job) || job.metadata?.labels?.[prebuilt] || job.metadata?.annotations?.[prebuilt]) return false
  return !job.metadata?.ownerReferences?.some(ref => ref.controller && (ref.kind !== 'CronJob' || !isApiGroup(ref.apiVersion, 'batch')))
}

export function JobSuspendAction({ job, adapter, enabled }: {
  job: JobSuspendTarget
  adapter: ResourceActionClientAdapter
  enabled: boolean
}) {
  const { namespace = '', name = '', uid = '' } = job.metadata ?? {}
  const resume = job.spec?.suspend === true
  const actionId = resume ? RESOURCE_ACTION_IDS.jobResume : RESOURCE_ACTION_IDS.jobSuspend
  const apiBase = getApiBase()
  const headerConnectionId = useCurrentConnectionId(apiBase)
  const connectionId = adapter.getConnectionId ? adapter.getConnectionId() : headerConnectionId
  const check = enabled && !!namespace && !!name && !!uid && eligible(job) &&
    adapter.support === 'supported' && adapter.supportsAction(actionId)
  const access = useQuery({
    queryKey: resourceActionAccessKey(actionId, namespace, name, uid, apiBase, connectionId),
    queryFn: ({ signal }) => checkResourceActionAccess(actionId, { namespace, name }, { apiBase, connectionId, signal }),
    enabled: check,
    staleTime: ACCESS_STALE_MS,
    refetchInterval: query => query.state.data?.access === 'unknown' ? ACCESS_STALE_MS : false,
    retry: false,
  })
  const allowed = check && access.isSuccess && access.data.access === 'allowed'
  const admission = useKueueAdmission(namespace, name, allowed ? uid : undefined, { isJob: true })
  const offered = allowed && admission.isSuccess && admission.data.uid === uid && !admission.data.workloads.length

  const locator = enabled ? JSON.stringify([connectionId, adapter.context, namespace, name]) : null
  const identity = locator && uid ? locator + uid : null
  const session = useReviewedActionSession(adapter, identity, locator)
  if (!offered && !session.draft) return null
  const Icon = resume ? CirclePlay : CirclePause
  const label = resume ? 'Resume' : 'Suspend'
  const review = () => {
    if (!identity || !offered) return
    session.start({
      identity, actionId, kind: 'jobs', subjectKind: 'Job', namespace, name, uid,
      title: `${label} Job ${name}`,
      fallbackEffect: resume
        ? 'New Pods can start for the remaining work. Any active deadline starts over.'
        : 'Running Pods will stop. Any unfinished work they haven’t saved is lost.',
      confirmLabel: label,
      pendingLabel: resume ? 'Resuming…' : 'Suspending…',
      disruptive: !resume,
    })
  }
  return (
    <>
      {offered && (
        <button type="button" className={objectActionClass('write')} onClick={review} disabled={session.isBusy()} aria-busy={session.isBusy()}>
          <Icon className="h-3.5 w-3.5" aria-hidden />
          {label}
        </button>
      )}
      <ReviewedActionDialog session={session} adapter={adapter} />
    </>
  )
}
