import { clsx } from 'clsx'
import { GitBranch } from 'lucide-react'
import { Tooltip } from '../ui/Tooltip'
import { useNavCustomization, type CrossClusterManager } from '../../context/NavCustomization'
import { crossClusterHelmRef, useCrossClusterManagers } from '../../hooks/useCrossClusterManagers'

function managerLabel(manager: CrossClusterManager): string | undefined {
  const { profile, managementCluster } = manager
  const ref = `Sveltos ${profile.kind} ${profile.namespace ? `${profile.namespace}/` : ''}${profile.name} on ${managementCluster.name}`
  switch (manager.evidence) {
    case 'provisioned':
      return `Delivered by ${ref}`
    case 'managing':
      return `Managed by ${ref}`
    case 'conflict':
      return `Claimed by ${ref}, in conflict`
    case 'failed':
      return `${ref}: delivery failed`
    case 'dryRun':
      return `${ref}: dry run, nothing applied`
    case 'paused':
      return `${ref}: paused`
    case 'removing':
      return `${ref}: removing`
  }
}

// Hub's message restates routine evidence (which ClusterSummary reports it);
// only a failure or a conflict carries something the label doesn't.
function showsMessage(manager: CrossClusterManager): boolean {
  return manager.evidence === 'failed' || manager.evidence === 'conflict'
}

export function CrossClusterManagerLinks({ managers }: { managers: CrossClusterManager[] }) {
  const { onHostNavigate } = useNavCustomization()
  return managers.map(manager => {
    const text = managerLabel(manager)
    if (!text) return null
    let label = text
    switch (manager.match) {
      case 'exact':
        break
      case 'inferred':
        label += ' (likely match: same name or certificate)'
        break
      case 'annotated':
        label += " (matched by the object's Sveltos annotation)"
        break
      default:
        return null
    }
    return (
      <span key={JSON.stringify([manager.managementCluster.id, manager.clusterSummary.namespace, manager.clusterSummary.name, manager.href])} className="inline-flex min-w-0 flex-col items-start gap-0.5 text-xs">
        <Tooltip content={<>Open Sveltos {manager.profile.kind} {manager.profile.name} on {manager.managementCluster.name}{manager.message && !showsMessage(manager) && <><br />{manager.message}</>}</>} delay={300} wrapperClassName="inline-flex min-w-0">
          <a
            href={manager.href}
            className={clsx(
              'inline-flex min-w-0 items-center gap-1 rounded border bg-theme-elevated px-1.5 py-0.5 text-[11px] hover:border-accent hover:text-accent',
              showsMessage(manager) ? 'border-semantic-error/40 text-semantic-error' : 'border-theme-border text-theme-text-secondary',
            )}
            onClick={event => {
              if (!onHostNavigate || event.defaultPrevented || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
              event.preventDefault()
              onHostNavigate(manager.href)
            }}
          >
            <GitBranch className="h-3 w-3 shrink-0" />
            <span>{label}</span>
          </a>
        </Tooltip>
        {manager.message && showsMessage(manager) && <span className="break-words text-theme-text-secondary">{manager.message}</span>}
      </span>
    )
  })
}

export function HelmCrossClusterManagerLinks({ namespace, name }: { namespace: string; name: string }) {
  const { crossClusterManagers } = useNavCustomization()
  if (!crossClusterManagers) return null
  return <HelmManagerLookup namespace={namespace} name={name} />
}

function HelmManagerLookup({ namespace, name }: { namespace: string; name: string }) {
  const managers = useCrossClusterManagers(crossClusterHelmRef(namespace, name))
  if (!managers?.length) return null
  return <div className="mt-1 flex flex-wrap items-start gap-1.5"><CrossClusterManagerLinks managers={managers} /></div>
}
