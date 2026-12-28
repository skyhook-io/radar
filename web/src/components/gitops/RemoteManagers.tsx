import { useMemo } from 'react'
import { GitBranch } from 'lucide-react'
import { skipToken, useQuery } from '@tanstack/react-query'
import {
  Badge, Tooltip, isSveltosProfile, managerChipClass, managerRefLabel, resourceRefKey,
  type RemoteManagerViewProps, type HelmRelease,
} from '@skyhook-io/k8s-ui'
import { getApiBase } from '../../api/config'
import { useNavCustomization, type RemoteManager } from '../../context/NavCustomization'

type IndexedManager = RemoteManager & { refreshNote?: string }

// These say nothing delivered the object, but not that a listed release is unmanaged:
// a profile can be cleaning up its manifests while it keeps a chart.
const notDelivering = new Set<string | undefined>(['Pending', 'No access', 'Unavailable', 'Not reported', 'Cleaning up'])

function indexManagers(managers: RemoteManager[], lastSuccess?: number) {
  const refreshNote = lastSuccess ? `Refresh failed. Last successful check: ${new Date(lastSuccess).toLocaleString()}. ` : undefined
  const profiles = new Map<string, IndexedManager[]>()
  const releases = new Map<string, IndexedManager[]>()
  function add(index: Map<string, IndexedManager[]>, key: string, manager: IndexedManager) {
    const matches = index.get(key) ?? []
    if (!matches.some(m => m.href === manager.href)) matches.push(manager)
    index.set(key, matches)
  }
  for (const row of managers) {
    const manager = refreshNote ? { ...row, refreshNote } : row
    if (!isSveltosProfile(manager.ref) || manager.outsideMatch) continue
    if (!preview(manager) && !notDelivering.has(manager.state)) {
      add(profiles, resourceRefKey(manager.ref), manager)
    }
    for (const release of manager.releases ?? []) {
      add(releases, `${release.namespace}/${release.name}`, manager)
    }
  }
  return { profiles, releases }
}

export function useRemoteManagers(enabled: boolean) {
  const { remoteManagers } = useNavCustomization()
  const query = useQuery({
    queryKey: ['remote-managers', getApiBase()],
    queryFn: remoteManagers ? ({ signal }) => remoteManagers(signal) : skipToken,
    enabled: enabled && !!remoteManagers,
    refetchInterval: 60_000,
    staleTime: 30_000,
    retry: false,
  })
  const data = enabled && remoteManagers ? query.data : undefined
  const lastSuccess = query.isRefetchError ? query.dataUpdatedAt : undefined
  const index = useMemo(() => data && indexManagers(data, lastSuccess), [data, lastSuccess])
  return {
    index,
    refresh: () => enabled && remoteManagers && query.refetch({ cancelRefetch: false }),
  }
}

type Release = Pick<HelmRelease, 'namespace' | 'name' | 'controller' | 'managedByFlux' | 'managedByFluxHelmRelease' | 'managedByK3s'>

export function canHaveRemoteManager(release: Release) {
  return !release.controller && !release.managedByFlux && !release.managedByFluxHelmRelease && !release.managedByK3s
}

export function releaseManagers(index: ReturnType<typeof indexManagers> | undefined, release: Release) {
  if (!canHaveRemoteManager(release)) return
  return index?.releases.get(`${release.namespace}/${release.name}`)
}

export function RemoteManagerSlot({ profile, release, children, warning, via, block }: RemoteManagerViewProps) {
  const { index } = useRemoteManagers(!!release || !!profile)
  const matches = profile
    ? index?.profiles.get(resourceRefKey(profile))
    : release && releaseManagers(index, release)
  if (!matches?.length) return children
  if (warning) {
    if (matches.some(m => !activeProfile(m)) || matches[0].refreshNote) {
      return <>Check delivery before editing. <RemoteManagerLinks managers={matches} variant="status" /></>
    }
    return <>For a lasting change, update the manifest or configuration used by <RemoteManagerLinks managers={matches} variant="warning" />.</>
  }
  return <RemoteManagerLinks managers={matches} variant={release ? 'release' : 'profile'} via={via} block={block} />
}

function remoteManagerLabel(manager: RemoteManager) {
  return `${managerRefLabel(manager.ref)} on ${manager.clusterName}`
}

function activeProfile(manager: RemoteManager) {
  return reconciles(manager) && manager.state === 'Delivered'
}

function preview(manager: RemoteManager) {
  return manager.syncMode === 'DryRun' || manager.state === 'Dry run' || manager.state === 'Dry run failed' || manager.state === 'Would conflict'
}

export function reconciles(manager: RemoteManager) {
  return !preview(manager) && manager.syncMode !== 'OneTime'
}

const chartHint = 'Change the chart or values in the profile. A direct Helm change can be overwritten.'

export function remoteUpgradeHint(managers: IndexedManager[], version?: string) {
  const available = version ? `${version} available.` : 'Chart update available.'
  return `${managers[0].refreshNote ?? ''}${available} Managed by ${managers.filter(reconciles).map(remoteManagerLabel).join(' or ')}. ${chartHint}`
}

function deliveryStatus(manager: RemoteManager) {
  const parts = [manager.state ? `Delivery to this cluster: ${manager.state}.` : 'Delivery status unknown.']
  if (preview(manager)) parts.push('A dry run changes nothing here. The release comes from an earlier delivery.')
  if (manager.syncMode === 'OneTime') parts.push('The profile delivers here only once.')
  const reason = manager.reason?.trim()
  // Sveltos's own messages often end without a full stop, and more text follows.
  if (reason) parts.push(/[.!?]$/.test(reason) ? reason : `${reason}.`)
  return parts.join(' ')
}

// Radar's list shortcut also listens for Enter and would open the highlighted row instead.
function keepEnter(event: React.KeyboardEvent) {
  if (event.key === 'Enter') event.stopPropagation()
}

const releaseBadge = (
  <Badge tone="structural" size="sm">
    <GitBranch className="h-3 w-3" />
    Sveltos
  </Badge>
)

export function RemoteManagerLinks({ managers, variant, via, block, openRelease }: {
  managers: IndexedManager[]
  variant: 'badge' | 'release' | 'profile' | 'warning' | 'status' | 'note'
  via?: string
  block?: boolean
  openRelease?: () => void
}) {
  const { onHostNavigate } = useNavCustomization()
  const refreshNote = managers[0].refreshNote ?? ''
  const hint = variant === 'profile'
    ? 'For a lasting change, edit the manifest or configuration used by the profile.'
    : chartHint
  if (variant === 'badge' && managers.length > 1) {
    const details = managers.map(m => `${remoteManagerLabel(m)}. ${deliveryStatus(m)}`).join(' ')
    return (
      <Tooltip content={`${refreshNote}${details} Open the release to see all matching profiles.`} wrapperClassName="shrink-0">
        <button type="button" aria-label="Show Sveltos profiles for this release" onKeyDown={keepEnter} onClick={event => {
          event.stopPropagation()
          openRelease?.()
        }}>
          {releaseBadge}
        </button>
      </Tooltip>
    )
  }
  return <>{managers.map((manager, i) => {
    const { href } = manager
    const label = remoteManagerLabel(manager)
    const delivery = deliveryStatus(manager)
    const active = variant === 'profile' ? activeProfile(manager) : reconciles(manager)
    const tip = `${refreshNote}${label}${via ? ` via ${via}` : ''}. ${delivery}${active ? ' ' + hint : ''}`
    const anchor = {
      href,
      onKeyDown: keepEnter,
      onClick(event: React.MouseEvent<HTMLAnchorElement>) {
        event.stopPropagation()
        if (!onHostNavigate || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
        event.preventDefault()
        onHostNavigate(href)
      },
    }
    const link = <a {...anchor} className="text-accent hover:underline break-all">{label}</a>
    if (variant === 'note') return (
      <p key={href} className="mt-1 text-xs text-theme-text-secondary">
        {i === 0 && refreshNote}{active ? 'Managed by' : 'Tracked by'} {link}. {delivery}
        {i === managers.length - 1 && managers.some(reconciles) && <span className="block">{chartHint}</span>}
      </p>
    )
    if (variant === 'warning') return <span key={href}>{i > 0 && ' or '}{link}</span>
    if (variant === 'status') return <span key={href} className="block">{i === 0 && refreshNote}{link}. {delivery}</span>
    if (variant === 'badge') return (
      <Tooltip key={href} content={tip} wrapperClassName="shrink-0">
        <a {...anchor} aria-label={label} className="inline-flex hover:underline">
          {releaseBadge}
        </a>
      </Tooltip>
    )
    const prefix = variant === 'profile' ? (active ? 'Managed by' : 'Tracked by') : (active ? 'Release managed by' : 'Release tracked by')
    return (
      <Tooltip key={href} content={tip} delay={500} position="bottom" wrapperClassName={block ? 'mt-1' : undefined}>
        <a {...anchor} className={`${managerChipClass} hover:border-accent hover:text-accent transition-colors`}>
          <GitBranch className="h-3 w-3 shrink-0" />
          <span className="shrink-0 text-theme-text-tertiary">{prefix}</span>
          <span className="truncate max-w-[300px]">{label}</span>
          {via && <span className="shrink-0 text-theme-text-tertiary">via {via}</span>}
        </a>
      </Tooltip>
    )
  })}</>
}
