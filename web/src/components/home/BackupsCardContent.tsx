import { clsx } from 'clsx'
import { formatCompactAge } from '@skyhook-io/k8s-ui/utils/format'
import { isRadarFeatureUnsupported } from '../../api/radarFeatures'
import { useVeleroWorkspace } from '../../api/velero'
import { veleroAttentionCount } from '../velero/attentionCount'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { HomeCard, TONE_FILL, UncheckedCard, needAttention, type CardTone } from './HomeCard'

const ago = (iso?: string) => (iso ? formatCompactAge(iso) : '')
const LATE_STATES = new Set(['late', 'probablyLate', 'lateOrHeld', 'held', 'rejected', 'cannotRun'])
// The states in which Velero's model says a schedule is running when it should.
const ON_TIME_STATES = new Set(['onSchedule', 'due', 'alwaysDue'])

export function BackupsCardContent() {
  const navigate = useWorkspaceNavigate()
  const { data, isError, error } = useVeleroWorkspace({ enabled: true })
  if (!data) return isError && !isRadarFeatureUnsupported(error) ? <UncheckedCard failed title="Backups" art="velero" what="Velero’s schedules and backups" onNavigate={() => navigate('/velero')} /> : null
  if (!data.installed) return null
  const attention = veleroAttentionCount(data)
  if (data.schedules.length === 0) {
    if (attention.lowerBound && !attention.count) return <UncheckedCard title="Backups" art="velero" what="Velero schedules" onNavigate={() => navigate('/velero')} />
    // No schedules, but Velero itself or a one-off run can still need a look.
    return attention.count ? <HomeCard title="Backups" art="velero" tone="warn" status={needAttention(attention.count, attention.lowerBound)} partial={attention.lowerBound ? 'some Velero data couldn’t be read' : undefined} onNavigate={() => navigate('/velero')} /> : null
  }
  const newestGood = data.schedules
    .map((s) => s.runs.newestCompleted?.completed)
    .filter((t): t is string => !!t)
    .sort()
    .at(-1)
  const failedNewest = data.schedules.filter((s) => s.runs.newest && /Failed/.test(s.runs.newest.phase ?? ''))
  // Broken schedules come first, so the rows show what the status counts.
  const scheduleRank = (s: (typeof data.schedules)[number]) => (failedNewest.includes(s) ? 0 : s.attention || LATE_STATES.has(s.state) ? 1 : s.state === 'paused' ? 2 : 3)
  const n = attention.count ?? 0
  const paused = data.schedules.filter((s) => s.state === 'paused').length
  // "On time" needs a positive verdict for each schedule, not only the absence of a problem.
  const unassessed = data.schedules.filter((s) => s.state !== 'paused' && !s.attention && !LATE_STATES.has(s.state) && !ON_TIME_STATES.has(s.state)).length
  // A schedule whose Backups weren't read has unknown runs, not missing ones.
  const runsUnread = data.schedules.filter((s) => s.runs.read === 'unknown').length
  // Read, active and never completed: the row says "no good run", so the card can't be calm.
  const neverGood = data.schedules.filter((s) => s.state !== 'paused' && s.runs.read !== 'unknown' && !s.runs.newestCompleted?.completed).length
  return (
    <HomeCard
      title="Backups"
      art="velero"
      tone={failedNewest.length ? 'crit' : n ? 'warn' : 'ok'}
      status={n ? needAttention(n, attention.lowerBound) : unassessed ? `${unassessed} with timing unknown` : newestGood ? `Last good ${ago(newestGood)} ago` : undefined}
      calm={n === 0 && failedNewest.length === 0 && paused === 0 && unassessed === 0 && runsUnread === 0 && neverGood === 0}
      // Cached schedules whose latest refresh failed can't certify the present.
      partial={isError ? 'Velero didn’t refresh' : attention.lowerBound ? "some Velero data couldn’t be read" : runsUnread ? `backups weren’t read for ${runsUnread} ${runsUnread === 1 ? 'schedule' : 'schedules'}` : undefined}
      calmText={<><span className="font-medium text-theme-text-primary">{data.schedules.length} schedules</span> on time{newestGood ? `; the last good backup finished ${ago(newestGood)} ago.` : '.'}</>}
      onNavigate={() => navigate('/velero')}
    >
      <div className="space-y-1.5">
        {[...data.schedules].sort((a, b) => scheduleRank(a) - scheduleRank(b)).slice(0, 4).map((s) => {
          const last = s.runs.newestCompleted?.completed
          const failed = failedNewest.includes(s)
          const tone: CardTone = failed ? 'crit' : s.attention || LATE_STATES.has(s.state) ? 'warn' : s.state === 'paused' ? 'quiet' : 'ok'
          return (
            <div key={`${s.namespace}/${s.name}`} className="grid grid-cols-[minmax(0,1fr)_auto] gap-3 text-xs">
              <span className="flex min-w-0 items-center gap-2">
                <span className={clsx('h-1.5 w-1.5 shrink-0 rounded-full', TONE_FILL[tone])} />
                <span className="truncate text-theme-text-primary">{s.name}</span>
                <span className="truncate text-theme-text-tertiary">{s.cron}</span>
              </span>
              <span className={clsx('tabular-nums', tone === 'crit' ? 'text-red-600 dark:text-red-400' : tone === 'warn' ? 'text-amber-600 dark:text-amber-400' : 'text-theme-text-secondary')}>
                {failed ? `${s.runs.newest?.phase}` : s.state === 'paused' ? 'paused' : s.runs.read === 'unknown' ? 'runs not read' : last ? `${ago(last)} ago` : 'no good run'}
              </span>
            </div>
          )
        })}
      </div>
      {data.schedules.length > 4 && <div className="mt-auto pt-2 text-xs text-theme-text-tertiary">+{data.schedules.length - 4} more schedules</div>}
    </HomeCard>
  )
}
