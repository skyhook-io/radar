import type { ReactNode } from 'react'
import { clsx } from 'clsx'
import { GitBranch } from 'lucide-react'
import { Tooltip } from '../ui/Tooltip'
import { useNavCustomization, type CrossClusterManager } from '../../context/NavCustomization'
import { crossClusterHelmRef, useCrossClusterManagers } from '../../hooks/useCrossClusterManagers'

type Evidence = CrossClusterManager['evidence']

const ORDER: Evidence[] = ['provisioned', 'managing', 'conflict', 'failed', 'removing', 'paused', 'dryRun']

const MATCH_NOTE: Record<CrossClusterManager['match'], string> = {
  exact: '',
  inferred: ' (likely match: same name or certificate)',
  annotated: " (matched by the object's Sveltos annotation)",
}

function profileName(manager: CrossClusterManager): string {
  return `${manager.profile.namespace ? `${manager.profile.namespace}/` : ''}${manager.profile.name}`
}

function phrase(manager: CrossClusterManager, link: ReactNode, hasOwner: boolean): ReactNode {
  switch (manager.evidence) {
    case 'provisioned': return <>delivered by {link}</>
    case 'managing': return <>managed by {link}</>
    case 'conflict': return hasOwner ? <>{link} also claims it (conflict)</> : <>claimed by {link}, in conflict</>
    case 'failed': return <>{link} failed to deliver it</>
    case 'dryRun': return <>{link} would deliver it (dry run)</>
    case 'paused': return <>{link} is paused</>
    case 'removing': return <>{link} is removing it</>
  }
}

// A conflict message names the ClusterSummary that owns the object. When that
// owner is already on the line it says nothing new, so only failures and
// conflicts whose owner isn't shown keep their message.
function messageToShow(manager: CrossClusterManager, group: CrossClusterManager[]): string | undefined {
  if (!manager.message) return undefined
  if (manager.evidence === 'failed') return manager.message
  if (manager.evidence !== 'conflict') return undefined
  const ownerShown = group.some(other => other !== manager && other.evidence !== 'conflict' && manager.message!.includes(other.clusterSummary.name))
  return ownerShown ? undefined : manager.message
}

function groupByManagementCluster(managers: CrossClusterManager[]): CrossClusterManager[][] {
  const groups = new Map<string, CrossClusterManager[]>()
  for (const manager of managers) {
    if (!(manager.match in MATCH_NOTE) || !ORDER.includes(manager.evidence)) continue
    const group = groups.get(manager.managementCluster.id)
    if (group) group.push(manager)
    else groups.set(manager.managementCluster.id, [manager])
  }
  return [...groups.values()].map(group => group.sort((a, b) => ORDER.indexOf(a.evidence) - ORDER.indexOf(b.evidence)))
}

export function CrossClusterManagerLinks({ managers }: { managers: CrossClusterManager[] }) {
  const { onHostNavigate } = useNavCustomization()
  return groupByManagementCluster(managers).map(group => {
    const { managementCluster } = group[0]
    const hasOwner = group.some(manager => manager.evidence === 'provisioned' || manager.evidence === 'managing')
    const sameMatch = group.every(manager => manager.match === group[0].match)
    const problem = group.some(manager => manager.evidence === 'failed' || manager.evidence === 'conflict')
    const messages = group.flatMap(manager => {
      const message = messageToShow(manager, group)
      return message ? [{ manager, message }] : []
    })
    return (
      <span key={managementCluster.id} className="inline-flex min-w-0 flex-col items-start gap-0.5 text-xs">
        <span className={clsx(
          'inline-flex min-w-0 flex-wrap items-center gap-x-1 rounded border bg-theme-elevated px-1.5 py-0.5 text-[11px]',
          problem ? 'border-semantic-error/40 text-semantic-error' : 'border-theme-border text-theme-text-secondary',
        )}>
          <GitBranch className="h-3 w-3 shrink-0" />
          <span>
            Sveltos on {managementCluster.name}:{' '}
            {group.map((manager, index) => {
              const link = (
                <Tooltip content={<>Open Sveltos {manager.profile.kind} {profileName(manager)} on {managementCluster.name}{manager.message && !messageToShow(manager, group) && manager.evidence !== 'conflict' && <><br />{manager.message}</>}</>} delay={300}>
                  <a
                    href={manager.href}
                    className="font-medium hover:text-accent hover:underline"
                    onClick={event => {
                      if (!onHostNavigate || event.defaultPrevented || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
                      event.preventDefault()
                      onHostNavigate(manager.href)
                    }}
                  >{profileName(manager)}</a>
                </Tooltip>
              )
              return (
                <span key={JSON.stringify([manager.clusterSummary.namespace, manager.clusterSummary.name, manager.href])}>
                  {index > 0 && ' · '}{phrase(manager, link, hasOwner)}{!sameMatch && MATCH_NOTE[manager.match]}
                </span>
              )
            })}
            {sameMatch && MATCH_NOTE[group[0].match]}
          </span>
        </span>
        {messages.map(({ manager, message }) => (
          <span key={manager.href} className="break-words text-theme-text-secondary">
            {messages.length > 1 && `${profileName(manager)}: `}{message}
          </span>
        ))}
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
