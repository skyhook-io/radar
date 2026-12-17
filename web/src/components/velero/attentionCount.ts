import type {
  VeleroKindCoverage,
  VeleroLocationReading,
  VeleroScheduleReading,
  VeleroWorkspaceKey,
  VeleroWorkspaceResponse,
} from '@skyhook-io/k8s-ui'
import { INCOMPLETE_COVERAGE_STATES } from '../workspace/coverage'

export function readInPart(cov: VeleroKindCoverage | undefined): boolean {
  return !cov || INCOMPLETE_COVERAGE_STATES.has(cov.state)
}

/** Narrows rows to the selected installation. */
export function inInstallation<T extends { namespace: string }>(rows: T[], installation: string | null): T[] {
  return installation === null ? rows : rows.filter((r) => r.namespace === installation)
}

export interface VeleroAttentionBuckets {
  down: { namespace: string; deployment: string | undefined; late: VeleroScheduleReading[] }[]
  disabled: { namespace: string; deployment: string | undefined; schedules: VeleroScheduleReading[] }[]
  schedules: VeleroScheduleReading[]
  locations: VeleroLocationReading[]
  issues: VeleroWorkspaceResponse['issues']
  downIn: Set<string>
}

/**
 * Single partitioning pass shared by both the full attention list and the
 * lightweight attention counter so counts and rows never diverge.
 */
export function partitionVeleroAttention(data: VeleroWorkspaceResponse, installation: string | null): VeleroAttentionBuckets {
  const issues = installation === null ? data.issues : data.issues.filter((i) => (i.namespace ?? '') === installation)
  const downInstallations = data.installations.filter((i) => (installation === null || i.namespace === installation) && i.server.replicas === 0)
  const downIn = new Set(downInstallations.map((i) => i.namespace))
  const lateWhileDown = (s: VeleroScheduleReading) => downIn.has(s.namespace) && s.state === 'late'
  const attentionSchedules = inInstallation(data.schedules, installation).filter((s) => s.attention)
  // A stopped server is the one fault there; backups disabled is said once it runs.
  const disabled = data.installations
    .filter((i) => (installation === null || i.namespace === installation) && !downIn.has(i.namespace) && i.server.backupsDisabled === true)
    .map((i) => ({
      namespace: i.namespace,
      deployment: i.server.deployment,
      schedules: data.schedules.filter((s) => s.namespace === i.namespace && s.state !== 'paused'),
    }))
    .filter((d) => d.schedules.length > 0)
  const disabledIn = new Set(disabled.map((d) => d.namespace))
  const heldWhileDisabled = (s: VeleroScheduleReading) => disabledIn.has(s.namespace) && s.state === 'held'
  return {
    down: downInstallations.map((i) => ({
      namespace: i.namespace,
      deployment: i.server.deployment,
      late: attentionSchedules.filter((s) => s.namespace === i.namespace && lateWhileDown(s)),
    })),
    disabled,
    schedules: attentionSchedules.filter((s) => !lateWhileDown(s) && !heldWhileDisabled(s)),
    locations: inInstallation(data.locations, installation).filter(
      (l) => l.attention && !(l.reason === 'serverDown' && downIn.has(l.namespace)),
    ),
    issues,
    downIn,
  }
}

export interface VeleroAttentionCount {
  /** `null` when nothing was found but the read was partial, so zero would claim too much. */
  count: number | null
  lowerBound: boolean
  title: string
}

/** The Issues the server counted but did not send (it sends the newest 50 per installation). */
export function cappedIssues(data: VeleroWorkspaceResponse): number {
  return Object.entries(data.issueTotals ?? {}).reduce(
    (n, [ns, total]) => n + Math.max(0, total - data.issues.filter((i) => (i.namespace ?? '') === ns).length),
    0,
  )
}

const OVERVIEW_KINDS: readonly VeleroWorkspaceKey[] = ['schedules', 'backups', 'restores', 'backupStorageLocations', 'backupRepositories']

/**
 * Whether Needs attention may be missing rows: a kind read in part, or a
 * server Deployment Radar could not read, which hides a stopped server and
 * disabled backups. `installation` narrows it as veleroAttention does.
 */
export function veleroAttentionPartial(data: VeleroWorkspaceResponse, installation: string | null): boolean {
  return OVERVIEW_KINDS.some((k) => readInPart(data.coverage[k])) || inInstallation(data.installations, installation).some((i) => i.server.source === 'unread')
}

/**
 * Rows that may fold into one where a server Deployment is unread: a stopped
 * server takes the late schedules into its row, disabled backups the held
 * ones. Subtracted, the count stays a lower bound whichever is true.
 */
function foldableWhileServerUnread(data: VeleroWorkspaceResponse): number {
  return data.installations
    .filter((i) => i.server.source === 'unread')
    .reduce((n, i) => {
      const rows = data.schedules.filter((s) => s.namespace === i.namespace && s.attention)
      const late = rows.filter((s) => s.state === 'late').length
      const held = rows.filter((s) => s.state === 'held').length
      return n + Math.max(late - 1, held - 1, 0)
    }, 0)
}

/**
 * The Overview's sidebar badge: how many rows Needs attention lists. Issues
 * the server capped still count: it sends their total. A count over data read
 * only in part is a lower bound, and its zero is unknown.
 */
export function veleroAttentionCount(data: VeleroWorkspaceResponse): VeleroAttentionCount {
  const buckets = partitionVeleroAttention(data, null)
  const problemCount = buckets.down.length + buckets.disabled.length + buckets.schedules.length + buckets.locations.length + buckets.issues.length
  const count = problemCount + cappedIssues(data) - foldableWhileServerUnread(data)
  const partial = veleroAttentionPartial(data, null)
  if (partial && count === 0) {
    return { count: null, lowerBound: true, title: 'Unknown: some Velero data could not be read, so nothing found does not mean nothing needs attention.' }
  }
  const note = partial ? ' Some Velero data could not be read, so there may be more.' : ''
  return { count, lowerBound: partial, title: `${partial ? 'At least ' : ''}${count} in Needs attention.${note}` }
}
