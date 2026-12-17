import {
  veleroLocationReasonText,
  veleroScheduleReasonText,
  veleroScheduleStateLabel,
  veleroScheduleTone,
} from '@skyhook-io/k8s-ui/components/velero/reading'
import type {
  VeleroLocationReading,
  VeleroScheduleReading,
  VeleroWorkspaceKey,
  VeleroWorkspaceResponse,
  WorkspaceProblem,
} from '@skyhook-io/k8s-ui'
import { cappedIssues, partitionVeleroAttention, readInPart, veleroAttentionCount, veleroAttentionPartial, type VeleroAttentionCount } from './attentionCount'
export { readInPart, veleroAttentionCount, veleroAttentionPartial, type VeleroAttentionCount }
import { VELERO_GROUP } from './routes'
import { VELERO_CHECK_HELD_BACKUP, VELERO_CHECK_SERVER, VELERO_DELETE_OBJECT, VELERO_SHORTEN_NAME, VELERO_START_SERVER, VELERO_WRITABLE_LOCATION, namesAndMore, veleroIssueProblem } from './shared'

/**
 * What the Velero views can say about deleting objects. `deleteObject`: the
 * connected Radar binds a delete to the reviewed object
 * (resourceDeletePreconditions) and reports schedule runs' storageLocation,
 * both of which Delete object rests on.
 */
export interface VeleroAttentionOptions {
  deleteObject?: boolean
}

/**
 * Whether the run holding a schedule is one Velero never started and gave no
 * location, whose page offers Delete object (backupDelete.tsx).
 */
function unstoredBlocker(s: Partial<Pick<VeleroScheduleReading, 'blocker'>>, opts: VeleroAttentionOptions): boolean {
  const b = s.blocker
  return !!opts.deleteObject && !!b && (!b.phase || b.phase === 'New') && !b.storageLocation
}

/** What to do about a schedule that needs attention, in one plain line. */
export function veleroScheduleNextStep(s: Pick<VeleroScheduleReading, 'state' | 'reason'> & Partial<Pick<VeleroScheduleReading, 'blocker'>>, opts: VeleroAttentionOptions = {}): string | undefined {
  if (s.reason === 'serverDown') return VELERO_START_SERVER
  switch (s.state) {
    case 'cannotRun':
      return s.reason === 'locationReadOnly' ? VELERO_WRITABLE_LOCATION : VELERO_SHORTEN_NAME
    case 'alwaysDue':
      return 'Change the cron expression to one with a future time'
    case 'rejected':
      return 'Fix what Velero rejected in the schedule; Velero validates it again when it changes'
    case 'held':
      return unstoredBlocker(s, opts)
        ? `Check that the Velero server is running with its backup controller enabled, or open the queued backup and use ${VELERO_DELETE_OBJECT}: nothing of it is in storage.`
        : VELERO_CHECK_HELD_BACKUP
    case 'late':
    case 'probablyLate':
    case 'lateOrHeld':
      return 'Check that the Velero server is running with its schedule controller, and read its logs'
    case 'notValidated':
      return VELERO_CHECK_SERVER
  }
  return undefined
}

function scheduleProblem(s: VeleroScheduleReading, serverShown: boolean, opts: VeleroAttentionOptions): WorkspaceProblem {
  const tone = veleroScheduleTone(s)
  return {
    id: `schedule:${s.namespace}/${s.name}`,
    category: 'schedule',
    title: veleroScheduleStateLabel(s.state),
    detail: veleroScheduleReasonText(s, { serverShown }),
    nextStep: veleroScheduleNextStep(s, opts),
    subject: { kind: 'Schedule', group: VELERO_GROUP, namespace: s.namespace, name: s.name },
    ...(s.state === 'held' && s.blocker
      ? { related: { lead: 'Queued backup:', refs: [{ kind: 'Backup', group: VELERO_GROUP, namespace: s.namespace, name: s.blocker.name }] } }
      : {}),
    source: 'reading',
    tone: tone === 'healthy' ? 'neutral' : tone,
  }
}

function serverProblem(namespace: string, deployment: string | undefined, late: VeleroScheduleReading[]): WorkspaceProblem {
  const missed =
    late.length === 0
      ? ''
      : ` ${late.length === 1 ? '1 schedule has' : `${late.length} schedules have`} missed runs: ${namesAndMore(late.map((s) => s.name))}.`
  return {
    id: `server:${namespace}`,
    category: 'server',
    title: 'Velero server not running',
    // The subject link below names the Deployment.
    detail: `No pods, so no new scheduled backups are submitted and no storage location is validated.${missed}`,
    nextStep: VELERO_START_SERVER,
    subject: { kind: 'Deployment', group: 'apps', namespace, name: deployment ?? 'velero' },
    source: 'reading',
    tone: 'unhealthy',
  }
}

function backupsDisabledProblem(namespace: string, deployment: string | undefined, schedules: VeleroScheduleReading[]): WorkspaceProblem {
  return {
    id: `backups-disabled:${namespace}`,
    category: 'server',
    title: 'Velero backups disabled',
    detail: `The server runs without its backup controller (--restore-only, or --disable-controllers naming backup or backup-queue), so no backup runs: ${
      schedules.length === 1 ? 'schedule' : `${schedules.length} schedules,`
    } ${namesAndMore(schedules.map((s) => s.name))} ${schedules.length === 1 ? 'backs' : 'back'} up nothing.`,
    nextStep: 'Enable the backup controller on the Velero server, or pause the schedules',
    subject: { kind: 'Deployment', group: 'apps', namespace, name: deployment ?? 'velero' },
    source: 'reading',
    tone: 'unhealthy',
  }
}

function locationProblem(l: VeleroLocationReading): WorkspaceProblem {
  return {
    id: `location:${l.namespace}/${l.name}`,
    category: 'location',
    title: l.neverValidated ? 'Never validated' : 'Validation overdue',
    detail: veleroLocationReasonText(l) || undefined,
    nextStep: l.reason === 'serverDown' ? VELERO_START_SERVER : VELERO_CHECK_SERVER,
    subject: { kind: 'BackupStorageLocation', group: VELERO_GROUP, namespace: l.namespace, name: l.name },
    source: 'reading',
    tone: 'degraded',
  }
}

/**
 * The Overview's Needs attention list: a stopped server, a server with backups
 * disabled while schedules are not paused, schedule and location readings,
 * then Velero's Issues. One fault is one row, as on the Issues page: a stopped
 * server's row names the schedules it leaves late, and a backups-disabled
 * row the schedules it leaves holding unstarted runs, which get no row of
 * their own; storage a stopped server leaves unchecked is not listed. An
 * unavailable location's issue names the runs Velero rejected because of it.
 */
export function veleroAttention(data: VeleroWorkspaceResponse, installation: string | null, opts: VeleroAttentionOptions = {}): WorkspaceProblem[] {
  const { down, disabled, schedules, locations, issues, downIn } = partitionVeleroAttention(data, installation)
  return [
    ...down.map((d) => serverProblem(d.namespace, d.deployment, d.late)),
    ...disabled.map((d) => backupsDisabledProblem(d.namespace, d.deployment, d.schedules)),
    ...schedules.map((s) => scheduleProblem(s, downIn.has(s.namespace), opts)),
    ...locations.map(locationProblem),
    ...issues.map((i) => veleroIssueProblem(i)),
  ]
}

/**
 * What Radar has for one Velero object, as banners for its page: its schedule
 * or location reading when that needs attention (with the stopped server named
 * in it), then Velero's Issues about it or naming it among the runs a fault
 * rejected. Each says what to do next.
 */
export function veleroObjectProblems(data: VeleroWorkspaceResponse, kind: string, namespace: string, name: string, opts: VeleroAttentionOptions = {}): WorkspaceProblem[] {
  const out: WorkspaceProblem[] = []
  if (kind === 'Schedule') {
    const s = data.schedules.find((r) => r.namespace === namespace && r.name === name)
    if (s?.attention) out.push({ ...scheduleProblem(s, false, opts), title: `Schedule ${veleroScheduleStateLabel(s.state).toLowerCase()}` })
  }
  if (kind === 'BackupStorageLocation') {
    const l = data.locations.find((r) => r.namespace === namespace && r.name === name)
    if (l?.attention) {
      const p = locationProblem(l)
      out.push({ ...p, title: `Storage location ${p.title[0].toLowerCase()}${p.title.slice(1)}` })
    }
  }
  const issues = data.issues.filter((i) => {
    const ns = i.namespace ?? ''
    if (i.kind === kind && ns === namespace && i.name === name) return true
    return !!i.affected?.some((a) => a.kind === kind && (a.namespace ?? ns) === namespace && a.name === name)
  })
  return [...out, ...issues.map((i) => veleroIssueProblem(i, { withNextStep: true }))]
}

const SCREEN_KINDS = {
  backups: { kind: 'Backup', coverage: 'backups', noun: ['backup', 'backups'] },
  schedules: { kind: 'Schedule', coverage: 'schedules', noun: ['schedule', 'schedules'] },
  restores: { kind: 'Restore', coverage: 'restores', noun: ['restore', 'restores'] },
  backupstoragelocations: { kind: 'BackupStorageLocation', coverage: 'backupStorageLocations', noun: ['storage location', 'storage locations'] },
} as const satisfies Record<string, { kind: string; coverage: VeleroWorkspaceKey; noun: readonly [string, string] }>

export type VeleroScreen = keyof typeof SCREEN_KINDS

/**
 * Each list screen's sidebar badge: the rows Needs attention lists about that
 * screen's kind, so the screens' badges add up to the Overview's total less
 * what belongs to no screen (a stopped server, disabled backups, Issues the
 * server capped).
 * Issues the server capped may be about any kind, so while there are some
 * every screen's count is a lower bound.
 */
export function veleroScreenCounts(data: VeleroWorkspaceResponse): Record<VeleroScreen, VeleroAttentionCount> {
  const problems = veleroAttention(data, null)
  const capped = cappedIssues(data) > 0
  const out = {} as Record<VeleroScreen, VeleroAttentionCount>
  for (const [screen, { kind, coverage, noun }] of Object.entries(SCREEN_KINDS) as [VeleroScreen, (typeof SCREEN_KINDS)[VeleroScreen]][]) {
    const count = problems.filter((p) => p.subject?.kind === kind).length
    const unread = readInPart(data.coverage[coverage])
    const partial = unread || capped
    const why = unread ? `Radar couldn’t read every ${noun[0]}` : 'Radar lists only the newest issues'
    if (partial && count === 0) {
      out[screen] = { count: null, lowerBound: true, title: `Unknown: ${why}.` }
      continue
    }
    out[screen] = {
      count,
      lowerBound: partial,
      title: `${partial ? 'At least ' : ''}${count} ${count === 1 ? `${noun[0]} needs` : `${noun[1]} need`} attention.${unread ? ' Some could not be read.' : capped ? ' Radar lists only the newest issues, so there may be more.' : ''}`,
    }
  }
  return out
}
