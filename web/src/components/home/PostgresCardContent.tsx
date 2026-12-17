import { clsx } from 'clsx'
import { cnpgReadyInstances, type CNPGFleetRow } from '@skyhook-io/k8s-ui/components/cnpg/workspace'
import { isRadarFeatureUnsupported } from '../../api/radarFeatures'
import { useCNPGFleet } from '../cnpg/useCNPGSidebarWorkspace'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { HomeCard, UncheckedCard, needAttention } from './HomeCard'

export function PostgresCardContent({ namespaces }: { namespaces: string[] }) {
  const navigate = useWorkspaceNavigate()
  const { fleet, query } = useCNPGFleet(namespaces, true, false)
  // An older Radar without the workspace has nothing to say here; a failed read does.
  if (!fleet) return query.isError && !isRadarFeatureUnsupported(query.error) ? <UncheckedCard failed title="Postgres" art="cnpg" what="Postgres clusters" onNavigate={() => navigate('/cnpg')} /> : null
  if (fleet.rows.length === 0) {
    // Only the Cluster read decides; other kinds still loading say nothing about clusters.
    const clusters = query.data?.coverage.clusters?.state ?? 'uncached'
    if (clusters === 'error') return <UncheckedCard failed title="Postgres" art="cnpg" what="Postgres clusters" onNavigate={() => navigate('/cnpg')} />
    return clusters === 'partial' || clusters === 'denied' || clusters === 'uncached' ? <UncheckedCard title="Postgres" art="cnpg" what="Postgres clusters" onNavigate={() => navigate('/cnpg')} /> : null
  }
  const attention = fleet.rows.filter((r) => r.attention)
  const protection = fleet.categoryCounts.protection
  const incomplete = fleet.incompleteKinds.length ? `${fleet.incompleteKinds.join(', ')} not fully read` : undefined
  // Unreported readiness isn't ready: it keeps the card from its all-clear.
  const short = (r: CNPGFleetRow) => r.readinessContradicted || r.instances.ready === null || r.instances.ready < (r.instances.desired ?? 0)
  const notReady = fleet.rows.filter((r) => !r.hibernated && short(r))
  return (
    <HomeCard
      title="Postgres"
      art="cnpg"
      tone={attention.some((r) => r.problems.some((p) => p.severity === 'critical')) ? 'crit' : attention.length ? 'warn' : 'ok'}
      status={attention.length ? needAttention(fleet.attentionCount) : `${fleet.rows.length} ${fleet.rows.length === 1 ? 'cluster' : 'clusters'}`}
      calm={attention.length === 0 && notReady.length === 0}
      // Cached clusters whose latest refresh failed can't certify the present.
      partial={query.isError ? 'Postgres didn’t refresh' : incomplete}
      calmText={fleet.rows.every((r) => r.hibernated) ? 'All clusters hibernated; no backup or archiving failures reported.' : 'All running instances ready; no backup or archiving failures reported.'}
      onNavigate={() => navigate('/cnpg')}
    >
      <div className="space-y-1.5">
        {[...attention, ...fleet.rows.filter((r) => !r.attention)].slice(0, 4).map((r) => {
          // The Pods' own count when the operator's status claims more.
          const shown = cnpgReadyInstances(r)
          return (
            <div key={r.key} className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 text-xs">
              <span className="truncate font-medium text-theme-text-primary">{r.name}</span>
              <span className={clsx('text-[11px] tabular-nums', !r.hibernated && r.instances.ready !== null && short(r) ? 'text-red-600 dark:text-red-400' : 'text-theme-text-tertiary')}>
                {r.hibernated ? 'hibernated' : r.instances.ready === null ? 'readiness not reported' : `${shown.text} instances ready`}
              </span>
              <span className={clsx('col-span-2 truncate text-[11px]', r.problems.some((p) => p.severity === 'critical') ? 'text-red-600 dark:text-red-400' : r.attention ? 'text-amber-600 dark:text-amber-400' : 'text-theme-text-tertiary')}>
                {r.attention ? r.problems[0]?.title ?? r.protection.summary.text : r.protection.summary.text}
              </span>
            </div>
          )
        })}
      </div>
      {protection > 0 && <div className="mt-auto pt-2 text-xs text-theme-text-tertiary">{protection} with backup or archiving problems</div>}
    </HomeCard>
  )
}
