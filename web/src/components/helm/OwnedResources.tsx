import { useState, useCallback } from 'react'
import { Link2, ExternalLink, AlertCircle, Terminal, FileText, X, Loader2 } from 'lucide-react'
import { getResourceIcon } from '../../utils/resource-icons'
import { clsx } from 'clsx'
import type { HelmOwnedResource } from '../../types'
import type { NavigateToResource } from '../../utils/navigation'
import { kindToPluralWithGroup, apiVersionToGroup } from '../../utils/navigation'
import { getResourceStatusColor, SEVERITY_BADGE } from '../../utils/badge-colors'
import { useQueryClient } from '@tanstack/react-query'
import { useOpenTerminal, useOpenLogs } from '../dock'
import { PortForwardInlineButton } from '../portforward/PortForwardButton'
import { useAvailablePorts } from '../../api/client'
import { apiUrl, getAuthHeaders, getCredentialsMode } from '../../api/config'
import { useNamespacedCapabilities, useIsLocalDeployment } from '../../contexts/CapabilitiesContext'
import { pluralize, getExecContainerNames, getLogContainerNames, getDefaultLogContainerName, getInitContainerNames } from '@skyhook-io/k8s-ui'
import { readActionFor } from '@skyhook-io/k8s-ui/utils/read-actions'
import { Tooltip } from '../ui/Tooltip'
import { notCheckedTooltip, type NotCheckedReason } from './NotCheckedBadge'

interface OwnedResourcesProps {
  resources: HelmOwnedResource[]
  onNavigate?: NavigateToResource
  /** Follows the count, saying what the list claims about these resources. */
  summaryLabel?: string
}

function getIconForKind(kind: string) {
  return getResourceIcon(kind)
}

// Group resources by kind
function groupByKind(resources: HelmOwnedResource[]): Map<string, HelmOwnedResource[]> {
  const groups = new Map<string, HelmOwnedResource[]>()
  for (const resource of resources) {
    const existing = groups.get(resource.kind) || []
    existing.push(resource)
    groups.set(resource.kind, existing)
  }
  return groups
}

// Health status types
type HealthFilter = 'all' | 'healthy' | 'warning' | 'error' | 'unread'

// Determine health status of a resource
function getResourceHealth(resource: HelmOwnedResource): 'healthy' | 'warning' | 'error' | 'unread' | 'unknown' {
  if (resource.statusUnread) return 'unread'
  // An issue field always indicates a problem regardless of status
  if (resource.issue) return 'error'
  const status = resource.status
  if (!status) return 'unknown'
  const s = status.toLowerCase()
  // A workload with nothing to run (scaled to 0, or a DaemonSet whose selector
  // matches no nodes) isn't failing, matching the release's own health.
  if (['running', 'active', 'succeeded', 'bound', 'available', 'scaled to 0', 'no matching nodes'].includes(s)) return 'healthy'
  if (['pending', 'progressing', 'suspended', 'creating'].includes(s)) return 'warning'
  if (['failed', 'error', 'crashloopbackoff', 'imagepullbackoff', 'evicted', 'terminating'].includes(s)) return 'error'
  return 'unknown'
}

// Compute health summary
function computeHealthSummary(resources: HelmOwnedResource[]) {
  let healthy = 0
  let warning = 0
  let error = 0
  let unread = 0
  let unknown = 0
  let denied = 0

  for (const r of resources) {
    const health = getResourceHealth(r)
    if (health === 'healthy') healthy++
    else if (health === 'warning') warning++
    else if (health === 'error') error++
    else if (health === 'unread') {
      unread++
      if (readActionFor(r.statusUnread) !== 'retry') denied++
    }
    else unknown++
  }

  const unreadReason: NotCheckedReason = denied === unread ? 'denied' : denied === 0 ? 'unconfirmed' : 'either'
  return { healthy, warning, error, unread, unreadReason, unknown, total: resources.length }
}

export function OwnedResources({ resources, onNavigate, summaryLabel = 'created by this release' }: OwnedResourcesProps) {
  const [healthFilter, setHealthFilter] = useState<HealthFilter>('all')

  if (!resources || resources.length === 0) {
    return (
      <div className="flex flex-col items-center justify-center h-32 text-theme-text-tertiary gap-2">
        <Link2 className="w-8 h-8 text-theme-text-disabled" />
        <span>No owned resources</span>
      </div>
    )
  }

  const health = computeHealthSummary(resources)

  // Filter resources by health status
  const filteredResources = healthFilter === 'all'
    ? resources
    : resources.filter(r => getResourceHealth(r) === healthFilter)

  const grouped = groupByKind(filteredResources)

  const handleFilterClick = (filter: HealthFilter) => {
    setHealthFilter(prev => prev === filter ? 'all' : filter)
  }

  return (
    <div className="p-4 space-y-4">
      {/* Health summary - clickable badges */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="text-sm text-theme-text-secondary">
          {healthFilter === 'all' ? (
            <>{pluralize(resources.length, 'resource')} {summaryLabel}</>
          ) : (
            <span className="flex items-center gap-2">
              Showing {filteredResources.length} of {resources.length} resources
              <Tooltip content="Clear filter">
              <button
                onClick={() => setHealthFilter('all')}
                className="p-0.5 text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-elevated rounded"
              >
                <X className="w-3.5 h-3.5" />
              </button>
              </Tooltip>
            </span>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {health.healthy > 0 && (
            <button
              onClick={() => handleFilterClick('healthy')}
              className={clsx(
                'flex items-center gap-1 px-2 py-0.5 text-xs rounded transition-all',
                SEVERITY_BADGE.success,
                healthFilter === 'healthy' && 'ring-2 ring-green-400/50 ring-offset-1 ring-offset-theme-surface'
              )}
            >
              {health.healthy} healthy
            </button>
          )}
          {health.warning > 0 && (
            <button
              onClick={() => handleFilterClick('warning')}
              className={clsx(
                'flex items-center gap-1 px-2 py-0.5 text-xs rounded transition-all',
                SEVERITY_BADGE.warning,
                healthFilter === 'warning' && 'ring-2 ring-amber-400/50 ring-offset-1 ring-offset-theme-surface'
              )}
            >
              {health.warning} pending
            </button>
          )}
          {health.error > 0 && (
            <button
              onClick={() => handleFilterClick('error')}
              className={clsx(
                'flex items-center gap-1 px-2 py-0.5 text-xs rounded transition-all',
                SEVERITY_BADGE.error,
                healthFilter === 'error' && 'ring-2 ring-red-400/50 ring-offset-1 ring-offset-theme-surface'
              )}
            >
              {health.error} failed
            </button>
          )}
          {health.unread > 0 && (
            <Tooltip content={<div className="max-w-xs">{notCheckedTooltip(health.unread, health.unreadReason)}</div>}>
            <button
              onClick={() => handleFilterClick('unread')}
              className={clsx(
                'flex items-center gap-1 px-2 py-0.5 text-xs rounded transition-all',
                SEVERITY_BADGE.neutral,
                healthFilter === 'unread' && 'ring-2 ring-theme-border ring-offset-1 ring-offset-theme-surface'
              )}
            >
              {health.unread} not checked
            </button>
            </Tooltip>
          )}
        </div>
      </div>

      {filteredResources.length === 0 ? (
        <div className="flex flex-col items-center justify-center h-32 text-theme-text-tertiary gap-2">
          <AlertCircle className="w-8 h-8 text-theme-text-disabled" />
          <span>No resources match the selected filter</span>
          <button
            onClick={() => setHealthFilter('all')}
            className="text-xs text-blue-400 hover:text-blue-300"
          >
            Clear filter
          </button>
        </div>
      ) : (
        Array.from(grouped.entries()).map(([kind, items]) => {
          const Icon = getIconForKind(kind)

          return (
            <div key={kind} className="bg-theme-elevated/30 rounded-lg p-3">
              <div className="flex items-center gap-2 mb-2">
                <Icon className="w-4 h-4 text-theme-text-secondary" />
                <span className="text-sm font-medium text-theme-text-secondary">{kind}</span>
                <span className="text-xs text-theme-text-tertiary">({items.length})</span>
              </div>
              <div className="space-y-1">
                {items.map((resource, idx) => (
                  <ResourceItem
                    key={`${resource.namespace}-${resource.name}-${idx}`}
                    resource={resource}
                    onNavigate={onNavigate}
                  />
                ))}
              </div>
            </div>
          )
        })
      )}
    </div>
  )
}

interface ResourceItemProps {
  resource: HelmOwnedResource
  onNavigate?: NavigateToResource
}

// The badge and tooltip for an object whose status the caller isn't shown.
// A check that went unanswered isn't a denial, so it doesn't say "No access".
function unreadStatusText(resource: HelmOwnedResource): { badge: string; tooltip: string } | null {
  if (!resource.statusUnread) return null
  if (readActionFor(resource.statusUnread) === 'retry') {
    return {
      badge: 'Not checked',
      tooltip: `Radar couldn't check your access to this ${resource.kind}, so its status isn't shown. Refresh to try again.`,
    }
  }
  return {
    badge: 'No access',
    tooltip: `You can't read this ${resource.kind}, so its status isn't shown and release health doesn't count it.`,
  }
}

function ResourceItem({ resource, onNavigate }: ResourceItemProps) {
  const unread = unreadStatusText(resource)
  // Opening it, or its logs and ports, would only be refused.
  const canNavigate = !!onNavigate && !unread
  const isPod = resource.kind.toLowerCase() === 'pod'
  const isService = resource.kind.toLowerCase() === 'service'
  const isRunning = resource.status?.toLowerCase() === 'running'

  const handleClick = () => {
    if (onNavigate) {
      onNavigate({
        kind: kindToPluralWithGroup(
          resource.kind,
          apiVersionToGroup(resource.apiVersion),
        ),
        namespace: resource.namespace,
        name: resource.name,
        group: apiVersionToGroup(resource.apiVersion),
      })
    }
  }

  const isError = resource.status && ['failed', 'error', 'crashloopbackoff', 'imagepullbackoff', 'evicted'].includes(resource.status.toLowerCase())

  return (
    <div
      className={clsx(
        'flex items-center justify-between p-2 rounded text-sm group',
        canNavigate
          ? 'cursor-pointer hover:bg-theme-elevated/50'
          : 'bg-theme-surface/50'
      )}
    >
      <div
        onClick={canNavigate ? handleClick : undefined}
        className="flex items-center gap-2 min-w-0 flex-1"
      >
        <span className="text-theme-text-primary truncate">{resource.name}</span>
        {resource.namespace && (
          <span className="text-xs text-theme-text-tertiary shrink-0">{resource.namespace}</span>
        )}
      </div>

      <div className="flex items-center gap-2 shrink-0">
        {unread && (
          <Tooltip content={unread.tooltip}>
          <span className={clsx('badge-sm', SEVERITY_BADGE.neutral)}>
            {unread.badge}
          </span>
          </Tooltip>
        )}

        {/* Quick actions for pods */}
        {isPod && !unread && (
          <PodQuickActions
            namespace={resource.namespace}
            podName={resource.name}
            isRunning={isRunning}
          />
        )}

        {/* Quick actions for services */}
        {isService && !unread && (
          <ServiceQuickActions
            namespace={resource.namespace}
            serviceName={resource.name}
          />
        )}

        {/* Ready count (e.g., 3/3) */}
        {resource.ready && (
          <span className="text-xs text-theme-text-secondary font-mono">{resource.ready}</span>
        )}

        {/* Status badge */}
        {resource.status && (
          <Tooltip content={resource.message || resource.status}>
          <span
            className={clsx('badge-sm', getResourceStatusColor(resource.status || ''))}
          >
            {resource.status}
          </span>
          </Tooltip>
        )}

        {/* Issue summary (e.g., "OOMKilled", "CrashLoopBackOff") */}
        {resource.issue && (
          <Tooltip content={resource.summary || resource.issue}>
          <span
            className="text-xs text-red-400"
          >
            {resource.issue}
          </span>
          </Tooltip>
        )}

        {/* Error icon with message tooltip */}
        {isError && resource.message && !resource.issue && (
          <Tooltip content={resource.message}>
          <span>
            <AlertCircle className="w-3.5 h-3.5 text-red-400" />
          </span>
          </Tooltip>
        )}

        {/* Holds the details button's place so this row's badge lines up with the rest. */}
        {onNavigate && !canNavigate && (
          <span aria-hidden className="invisible p-1">
            <ExternalLink className="w-3.5 h-3.5" />
          </span>
        )}

        {canNavigate && (
          <Tooltip content="View details">
          <button
            onClick={handleClick}
            className="p-1 text-theme-text-tertiary opacity-0 group-hover:opacity-100 hover:text-theme-text-primary hover:bg-theme-elevated rounded transition-all"
          >
            <ExternalLink className="w-3.5 h-3.5" />
          </button>
          </Tooltip>
        )}
      </div>
    </div>
  )
}

// Quick actions for pods
interface PodQuickActionsProps {
  namespace: string
  podName: string
  isRunning: boolean
}

function PodQuickActions({ namespace, podName, isRunning }: PodQuickActionsProps) {
  const queryClient = useQueryClient()
  const openTerminal = useOpenTerminal()
  const openLogs = useOpenLogs()
  const { data: portsData, isLoading: portsLoading } = useAvailablePorts('pod', namespace, podName)

  // Capabilities (namespace-scoped: re-checks RBAC if globally denied)
  const { canExec, canViewLogs, canPortForward } = useNamespacedCapabilities(namespace)
  // Live forward (local + RBAC) or the kubectl copy-command (in-cluster/Cloud);
  // PortForwardInlineButton picks which by deployment mode.
  const isLocal = useIsLocalDeployment()
  const showPortForward = canPortForward || !isLocal

  const [isLoadingAction, setIsLoadingAction] = useState(false)

  // Fetch pod data using React Query cache - shared with resource views
  const fetchPodData = useCallback(async () => {
    return queryClient.fetchQuery({
      queryKey: ['resource', 'pods', namespace, podName],
      queryFn: async () => {
        const response = await fetch(apiUrl(`/resources/pods/${namespace}/${podName}`), {
          credentials: getCredentialsMode(),
          headers: getAuthHeaders(),
        })
        if (!response.ok) throw new Error('Failed to fetch pod')
        return response.json()
      },
      staleTime: 30000,
    })
  }, [queryClient, namespace, podName])

  const handleOpenTerminal = useCallback(async () => {
    if (!isRunning) return
    setIsLoadingAction(true)
    try {
      const data = await fetchPodData()
      const containers = data.resource?.spec?.containers || []
      if (containers.length > 0) {
        openTerminal({
          podUID: data.resource?.metadata?.uid,
          namespace,
          podName,
          containerName: containers[0].name,
          containers: getExecContainerNames(data.resource),
        })
      }
    } catch (error) {
      console.error('Failed to open terminal:', error)
    } finally {
      setIsLoadingAction(false)
    }
  }, [namespace, podName, isRunning, openTerminal, fetchPodData])

  const handleOpenLogs = useCallback(async () => {
    setIsLoadingAction(true)
    try {
      const data = await fetchPodData()
      openLogs({
        namespace,
        podName,
        containers: getLogContainerNames(data.resource),
        containerName: getDefaultLogContainerName(data.resource),
        initContainers: getInitContainerNames(data.resource),
      })
    } catch (error) {
      console.error('Failed to open logs:', error)
    } finally {
      setIsLoadingAction(false)
    }
  }, [namespace, podName, openLogs, fetchPodData])

  const ports = portsData?.ports || []

  return (
    <div className="flex items-center gap-1 opacity-0 group-hover:opacity-100 transition-opacity">
      {isLoadingAction && <Loader2 className="w-3.5 h-3.5 animate-spin text-theme-text-tertiary" />}

      {/* Terminal */}
      {isRunning && canExec && (
        <Tooltip content="Open terminal">
        <button
          onClick={(e) => { e.stopPropagation(); handleOpenTerminal() }}
          disabled={isLoadingAction}
          className="p-1 text-theme-text-tertiary hover:text-blue-400 hover:bg-blue-500/10 rounded transition-colors disabled:opacity-50 disabled:pointer-events-none"
        >
          <Terminal className="w-3.5 h-3.5" />
        </button>
        </Tooltip>
      )}

      {/* Logs */}
      {canViewLogs && (
        <Tooltip content="View logs">
        <button
          onClick={(e) => { e.stopPropagation(); handleOpenLogs() }}
          disabled={isLoadingAction}
          className="p-1 text-theme-text-tertiary hover:text-blue-400 hover:bg-blue-500/10 rounded transition-colors disabled:opacity-50 disabled:pointer-events-none"
        >
          <FileText className="w-3.5 h-3.5" />
        </button>
        </Tooltip>
      )}

      {/* Port Forward (live locally; kubectl copy-command in-cluster/Cloud) */}
      {showPortForward && !portsLoading && ports.length > 0 && (
        <PortForwardInlineButton namespace={namespace} podName={podName} port={ports[0].port} />
      )}
    </div>
  )
}

// Quick actions for services
interface ServiceQuickActionsProps {
  namespace: string
  serviceName: string
}

function ServiceQuickActions({ namespace, serviceName }: ServiceQuickActionsProps) {
  const { data: portsData, isLoading: portsLoading } = useAvailablePorts('service', namespace, serviceName)
  const { canPortForward } = useNamespacedCapabilities(namespace)
  const isLocal = useIsLocalDeployment()
  const showPortForward = canPortForward || !isLocal

  const ports = portsData?.ports || []

  if (!showPortForward || portsLoading || ports.length === 0) return null

  return (
    <div className="flex items-center gap-1 opacity-0 group-hover:opacity-100 transition-opacity">
      <PortForwardInlineButton namespace={namespace} serviceName={serviceName} port={ports[0].port} />
    </div>
  )
}
