import { isKueueQueuedJob } from '../components/resources/resource-utils'

interface PlannedResource {
  metadata?: {
    name?: string
    namespace?: string
    uid?: string
    labels?: Record<string, string>
    annotations?: Record<string, string>
    deletionTimestamp?: string
    ownerReferences?: Array<{ apiVersion?: string; kind?: string; name?: string; uid?: string; controller?: boolean }>
  }
  spec?: { suspend?: boolean; manualSelector?: boolean; managedBy?: string }
  status?: { phase?: string; conditions?: Array<{ type?: string; status?: string }> }
}

export interface BulkRestartPlan<T = PlannedResource> {
  eligible: T[]
  skipped: Array<{ resource: T; reason: string }>
  /** Pods: workloads whose every ready Pod is in this restart. */
  fullyRestarted: string[]
  /** Jobs: how many came from a CronJob. */
  fromCronJob: number
}

const controllerOf = (resource: PlannedResource) => resource.metadata?.ownerReferences?.find(ref => ref.controller)
const isFinishedPod = (pod: PlannedResource) => pod.status?.phase === 'Succeeded' || pod.status?.phase === 'Failed'
const isReadyPod = (pod: PlannedResource) => !pod.metadata?.deletionTimestamp && !isFinishedPod(pod)
  && !!pod.status?.conditions?.some(c => c.type === 'Ready' && c.status === 'True')
const groupOf = (apiVersion?: string) => apiVersion?.includes('/') ? apiVersion.slice(0, apiVersion.indexOf('/')) : ''

// The built-in controllers that replace a deleted Pod. Any other owner might
// not, and a Pod that never comes back is a deletion, not a restart.
const REPLACES_PODS = new Set(['apps/ReplicaSet', 'apps/StatefulSet', 'apps/DaemonSet', '/ReplicationController'])

export function planPodRestart<T extends PlannedResource>(selected: readonly T[], loaded: readonly PlannedResource[]): BulkRestartPlan<T> {
  const eligible: T[] = []
  const skipped: BulkRestartPlan<T>['skipped'] = []
  for (const pod of selected) {
    const reason = podSkipReason(pod)
    if (reason) skipped.push({ resource: pod, reason })
    else eligible.push(pod)
  }

  const ready = readyByWorkload(loaded)
  const fullyRestarted = [...readyByWorkload(eligible)]
    .filter(([key, { pods }]) => pods >= (ready.get(key)?.pods ?? 0))
    .map(([, { name }]) => name)
    .sort((a, b) => a.localeCompare(b))
  return { eligible, skipped, fullyRestarted, fromCronJob: 0 }
}

function readyByWorkload(pods: readonly PlannedResource[]): Map<string, { name: string; pods: number }> {
  const workloads = new Map<string, { name: string; pods: number }>()
  for (const pod of pods) {
    if (!controllerOf(pod) || !isReadyPod(pod)) continue
    const { key, name } = workloadOf(pod)
    workloads.set(key, { name, pods: (workloads.get(key)?.pods ?? 0) + 1 })
  }
  return workloads
}

function podSkipReason(pod: PlannedResource): string | null {
  if (pod.metadata?.deletionTimestamp) return 'Already being deleted.'
  const owner = controllerOf(pod)
  // A static Pod is owned by its Node, or by nothing on an old kubelet.
  if (owner?.kind === 'Node' || pod.metadata?.annotations?.['kubernetes.io/config.mirror']) {
    return 'Run by the node itself. Deleting it here does not restart it.'
  }
  if (!owner) return 'No controller, so nothing would bring it back. Use Delete to remove it.'
  if (owner.kind === 'Job') return `Belongs to Job ${owner.name}. Re-run the Job instead.`
  if (!REPLACES_PODS.has(`${groupOf(owner.apiVersion)}/${owner.kind}`)) {
    return `Run by ${owner.kind} ${owner.name}. Radar can't tell if it would be replaced.`
  }
  if (isFinishedPod(pod)) return 'Already finished.'
  return null
}

// During a rollout a Deployment's Pods sit in several ReplicaSets, so they are
// grouped by the Deployment.
function workloadOf(pod: PlannedResource): { key: string; name: string } {
  const owner = controllerOf(pod)
  const hash = pod.metadata?.labels?.['pod-template-hash']
  const name = owner?.name ?? ''
  const inDeployment = owner?.kind === 'ReplicaSet' && !!hash && name.endsWith(`-${hash}`)
  const workload = inDeployment ? name.slice(0, -hash.length - 1) : name
  const label = pod.metadata?.namespace ? `${pod.metadata.namespace}/${workload}` : workload
  return { key: `${groupOf(owner?.apiVersion)}/${inDeployment ? 'Deployment' : owner?.kind}/${label}`, name: label }
}

export function planJobRerun<T extends PlannedResource>(selected: readonly T[]): BulkRestartPlan<T> {
  const eligible: T[] = []
  const skipped: BulkRestartPlan<T>['skipped'] = []
  for (const job of selected) {
    const reason = jobSkipReason(job)
    if (reason) skipped.push({ resource: job, reason })
    else eligible.push(job)
  }
  return { eligible, skipped, fullyRestarted: [], fromCronJob: eligible.filter(job => controllerOf(job)).length }
}

function isKueueJob(job: PlannedResource): boolean {
  const prebuilt = 'kueue.x-k8s.io/prebuilt-workload-name'
  return isKueueQueuedJob(job) || !!job.metadata?.labels?.[prebuilt] || !!job.metadata?.annotations?.[prebuilt]
}

// Mirrors BuildJobRerun in pkg/k8score/workload_job.go, which decides again
// from the live Job.
function jobSkipReason(job: PlannedResource): string | null {
  if (job.metadata?.deletionTimestamp) return 'Already being deleted.'
  const finished = job.status?.conditions?.some(c => (c.type === 'Complete' || c.type === 'Failed') && c.status === 'True')
  if (!finished) return job.spec?.suspend && !isKueueJob(job) ? 'Suspended. Resume it instead.' : 'Not finished yet.'
  if (job.spec?.manualSelector) return 'Sets its own pod selector, so a copy would clash with it.'
  const managedBy = job.spec?.managedBy
  if (managedBy && managedBy !== 'kubernetes.io/job-controller') return `Run by ${managedBy}. Run it again from there.`
  if (isKueueJob(job)) return 'Queued by Kueue, which changed its settings. Submit it again instead.'
  const owner = controllerOf(job)
  if (owner && !(owner.kind === 'CronJob' && groupOf(owner.apiVersion) === 'batch')) {
    return `Run by ${owner.kind} ${owner.name}. Run it again from there.`
  }
  return null
}
