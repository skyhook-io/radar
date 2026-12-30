import { useId, useState, type ReactNode } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { ArrowRight, ExternalLink } from 'lucide-react'
import {
  Badge,
  CertaintyGlyph,
  Collapse,
  CollapseChevron,
  StatusDot,
  Tooltip,
  TruncatedText,
  formatAge,
  pluralNoun,
} from '@skyhook-io/k8s-ui'
import type {
  AcceleratorClass,
  GPUAdvisoriesResponse,
  GPUAttentionItem,
  GPUWorkspaceResponse,
} from '../../api/gpus'
import type { SelectedResource } from '../../types'
import { withCrossViewParams } from '../../utils/navigation'
import { issuesPathForSubject } from '../../utils/page-links'
import { coverageLabel } from '../workspace/coverage'
import { useIsFeatureDisabled, useNavCustomization } from '../../context/NavCustomization'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { gpusDevicesPath, gpusWorkloadsPath } from './routes'
import { GPUEfficiencyGroup } from './GPUEfficiencyGroup'

function waitingFragmentationNote(
  row: GPUAttentionItem,
  classes: AcceleratorClass[],
): string | null {
  if (
    row.category !== 'workload' ||
    !row.waitingSince ||
    (row.reason !== 'Unschedulable' && row.reason !== 'PodUnschedulable')
  ) {
    return null
  }

  if (!row.requestedByKey || row.requestedByKey.length !== 1) {
    return null
  }
  const resourceKey = row.requestedByKey[0].resourceKey
  const affected = row.affectedCount ?? 1
  const isMultiPod = affected > 1
  const requestedPerPod = isMultiPod
    ? row.perPodRequestedGpus
    : row.requestedByKey[0].quantity

  if (requestedPerPod === undefined || requestedPerPod <= 1) return null

  const matching = classes.filter((c) => c.resourceKey === resourceKey)
  if (matching.length === 0) return null

  let totalFree = 0
  let maxOnOneNode = 0
  for (const c of matching) {
    if (c.family !== 'gpu' || c.unit !== 'gpu' || c.sharing !== 'exclusive') {
      return null
    }
    if (c.unallocated.certainty !== 'exact' || c.unallocated.value === null) {
      return null
    }
    const free = c.unallocated.value
    totalFree += free
    if (free === 0) continue
    if (c.maxNodeUnallocated !== undefined && c.maxNodeUnallocated > 0) {
      maxOnOneNode = Math.max(maxOnOneNode, c.maxNodeUnallocated)
    } else if (c.nodes.certainty === 'exact' && c.nodes.value === 1) {
      maxOnOneNode = Math.max(maxOnOneNode, free)
    } else {
      return null
    }
  }

  if (totalFree < requestedPerPod || maxOnOneNode <= 0 || maxOnOneNode >= requestedPerPod) {
    return null
  }

  const reqPhrase = isMultiPod
    ? `each Pod requests ${requestedPerPod.toLocaleString()}`
    : `Pod requests ${requestedPerPod.toLocaleString()}`
  return `${totalFree.toLocaleString()} free across nodes, max ${maxOnOneNode.toLocaleString()} on one schedulable node (${reqPhrase})`
}

/** What a faulted Node's row folds in: its other faults and the Pods on it with an unhealthy device. */
function NodeFaultDetails({
  row,
  podsPartial,
  isInspected,
  onInspect,
}: {
  row: GPUAttentionItem
  podsPartial: boolean
  isInspected: (kind: string, group: string | undefined, ns: string | undefined, name: string) => boolean
  onInspect: (resource: SelectedResource) => void
}) {
  const [open, setOpen] = useState(false)
  const panelId = useId()
  const faults = row.moreFaults ?? []
  const pods = row.affectedPods ?? []
  if (faults.length === 0 && pods.length === 0) return null

  const summary = [
    pods.length > 0 &&
      `${podsPartial ? '≥' : ''}${pods.length} affected ${pluralNoun(pods.length, 'Pod')} on this node`,
    faults.length > 0 && `${faults.length} more ${pluralNoun(faults.length, 'fault')}`,
  ]
    .filter(Boolean)
    .join(' · ')

  return (
    <div className="px-4 pb-2.5">
      <button
        type="button"
        aria-expanded={open}
        aria-controls={panelId}
        onClick={() => setOpen((v) => !v)}
        className="inline-flex items-center gap-1 text-[11px] font-medium tabular-nums text-theme-text-secondary hover:text-accent"
      >
        <CollapseChevron open={open} className="h-3 w-3" />
        <span>{summary}</span>
      </button>
      <Collapse open={open} id={panelId}>
        <div className="mt-1.5 space-y-2 border-l border-theme-border pl-3">
          {faults.length > 0 && (
            <ul className="space-y-1">
              {faults.map((fault) => (
                <li key={fault.id} className="flex items-start gap-1.5 text-xs text-theme-text-secondary">
                  <StatusDot
                    tone={fault.severity === 'critical' ? 'unhealthy' : 'degraded'}
                    className="mt-1 shrink-0"
                  />
                  <span className="sr-only">{fault.severity === 'critical' ? 'Critical' : 'Warning'}</span>
                  <span className="min-w-0 break-words">{fault.title}</span>
                </li>
              ))}
            </ul>
          )}
          {pods.length > 0 && (
            <div>
              <p className="text-[11px] text-theme-text-tertiary">
                The kubelet reports an unhealthy device on each of these Pods. It may not be the same device in every Pod.
              </p>
              <ul className="mt-1">
                {pods.map((pod) => (
                  <li key={`${pod.namespace}/${pod.name}`}>
                    <button
                      type="button"
                      onClick={() => onInspect({ kind: 'Pod', group: '', namespace: pod.namespace, name: pod.name })}
                      className={`group/pod -mx-1.5 block w-[calc(100%+0.75rem)] rounded px-1.5 py-1 text-left hover:bg-theme-hover ${
                        isInspected('Pod', '', pod.namespace, pod.name) ? 'bg-accent/10' : ''
                      }`}
                    >
                      <span className="flex flex-wrap items-center gap-x-1.5">
                        <TruncatedText
                          text={pod.name}
                          className="min-w-0 text-xs font-medium text-theme-text-primary group-hover/pod:text-accent"
                        />
                        <span className="text-[11px] text-theme-text-tertiary [overflow-wrap:anywhere]">
                          {pod.namespace}
                          {pod.workload && ` · ${pod.workload.kind} ${pod.workload.name}`}
                        </span>
                      </span>
                      {pod.message && (
                        <span className="block text-[11px] text-theme-text-tertiary break-words">{pod.message}</span>
                      )}
                    </button>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
      </Collapse>
    </div>
  )
}

export interface GPUNeedsAttentionCardProps {
  data: GPUWorkspaceResponse
  namespaces: string[]
  inspected: SelectedResource | null
  onInspect: (resource: SelectedResource) => void
  /** The fleet efficiency advisory; absent while it is off or this Radar predates it. */
  advisory?: GPUAdvisoriesResponse
}

export function GPUNeedsAttentionCard({
  data,
  namespaces,
  inspected,
  onInspect,
  advisory,
}: GPUNeedsAttentionCardProps) {
  const [attentionExpanded, setAttentionExpanded] = useState(false)
  const location = useLocation()
  const navigate = useWorkspaceNavigate()
  const routerNavigate = useNavigate()
  const navCustomization = useNavCustomization()
  const capacityDisabled = useIsFeatureDisabled('capacity')

  const openIssues = (row?: GPUAttentionItem) => {
    const currentNsParam = namespaces.length > 0 ? namespaces.join(',') : undefined
    // Needs attention is cluster-wide across all readable namespaces, so the
    // overflow link clears any narrower namespace filter to avoid hiding
    // issues outside the active picker, while individual row links keep the
    // active picker (and append the row's namespace if excluded).
    const searchWithoutNamespaces = new URLSearchParams(location.search)
    searchWithoutNamespaces.delete('namespaces')
    let path = withCrossViewParams('/issues', searchWithoutNamespaces.toString())
    if (row) {
      const target = row.issueTarget ?? {
        kind: row.kind,
        group: row.group,
        namespace: row.namespace ?? '',
        name: row.name,
      }
      const nextNamespaces =
        target.namespace && namespaces.length > 0 && !namespaces.includes(target.namespace)
          ? [...namespaces, target.namespace]
          : namespaces
      const viewNamespaces = nextNamespaces.length > 0 ? nextNamespaces.join(',') : currentNsParam
      const base = issuesPathForSubject(
        {
          kind: target.kind,
          group: target.group,
          namespace: target.namespace ?? '',
          name: target.name,
        },
        viewNamespaces,
      )
      path = row.id && !row.id.startsWith('redacted:') ? `${base}&issue=${encodeURIComponent(row.id)}` : base
      const aiRun = new URLSearchParams(location.search).get('ai-run')
      if (aiRun) {
        const sep = path.includes('?') ? '&' : '?'
        path = `${path}${sep}ai-run=${encodeURIComponent(aiRun)}`
      }
    }
    const qIdx = path.indexOf('?')
    const search = qIdx >= 0 ? path.slice(qIdx) : ''
    const takeoverHref = navCustomization.fleetTakeoverHref?.('issues', search)
    if (takeoverHref) {
      if (navCustomization.onHostNavigate) navCustomization.onHostNavigate(takeoverHref)
      else window.location.assign(takeoverHref)
      return
    }
    routerNavigate(path)
  }

  const openAllWorkloads = () => {
    navigate(gpusWorkloadsPath(undefined, undefined, namespaces.length > 0))
  }

  const isInspected = (
    kind: string,
    group: string | undefined,
    ns: string | undefined,
    name: string,
  ) =>
    inspected !== null &&
    inspected.kind === kind &&
    (inspected.group ?? '') === (group ?? '') &&
    (inspected.namespace ?? '') === (ns ?? '') &&
    inspected.name === name

  const nodesDenied = data.coverage.nodes?.state === 'denied'
  const canOpenCapacity = !nodesDenied && !capacityDisabled
  const capacityDemandPath = data.capacityDemandAccessible ? '/capacity/demand' : '/capacity'
  const kueueCoverageText = coverageLabel(data.coverage.kueueWorkloads)

  const pendingPods = data.waiting.unscheduledGpuPods
  const kueueAwaiting = data.waiting.kueueAwaitingWorkloads
  const kueueInstalled =
    data.coverage.kueueWorkloads?.state !== undefined &&
    data.coverage.kueueWorkloads.state !== 'notInstalled' &&
    data.coverage.kueueWorkloads.state !== 'syncing'
  const hasPendingPods = pendingPods.value !== null && pendingPods.value > 0
  const hasKueueAwaiting =
    kueueAwaiting !== undefined && kueueAwaiting.value !== null && kueueAwaiting.value > 0
  const kueueUnknown = kueueAwaiting !== undefined && kueueAwaiting.certainty === 'unknown'
  const kueuePartialZero =
    kueueAwaiting !== undefined &&
    kueueAwaiting.certainty === 'lower_bound' &&
    kueueAwaiting.value === 0

  const hasCriticalAttention = data.attention.some((a) => a.severity === 'critical')
  const previewAttention = data.attention.slice(0, 5)
  const extraAttention = data.attention.slice(5)
  const canExpandAttention = extraAttention.length > 0
  const shownAttentionCount = attentionExpanded ? data.attention.length : previewAttention.length

  const renderAttentionRow = (row: GPUAttentionItem) => {
    const selected = isInspected(row.kind, row.group, row.namespace, row.name)
    const severityLabel = row.severity === 'critical' ? 'Critical' : 'Warning'
    const primaryText = row.title || row.message || row.reason
    const secondaryMessage = row.message && row.message !== primaryText ? row.message : ''
    const tooltipText = secondaryMessage ? `${primaryText} — ${secondaryMessage}` : primaryText
    const waitingLabel = row.waitingSince ? formatAge(row.waitingSince) : ''
    const fragmentationNote = waitingFragmentationNote(row, data.classes)
    const metaItems: { key: string; node: ReactNode }[] = []
    if (row.affectedCount !== undefined && row.affectedCount > 1 && !row.affectedPods) {
      metaItems.push({
        key: 'pods',
        node: <span>{row.affectedCount} pods</span>,
      })
    }
    if (row.requestedByKey && row.requestedByKey.length > 0) {
      metaItems.push({
        key: 'req-by-key',
        node: (
          <span className="min-w-0 max-w-full font-medium text-theme-text-secondary [overflow-wrap:anywhere]">
            {row.requestedByKey
              .slice(0, 2)
              .map((req) => `${req.quantity.toLocaleString()} ${req.resourceKey}`)
              .join(', ')}
            {row.requestedByKey.length > 2 && (
              <span className="font-normal text-theme-text-tertiary">
                {' '}
                +{row.requestedByKey.length - 2} more
              </span>
            )}
          </span>
        ),
      })
    }
    if (waitingLabel) {
      metaItems.push({
        key: 'waiting',
        node: (
          <Tooltip content="Time since Kubernetes marked this Pod unschedulable.">
            <span>waiting {waitingLabel}</span>
          </Tooltip>
        ),
      })
    }
    const isRedacted = row.id.startsWith('redacted:')
    const nodeReadOnlyRow =
      Boolean(data.nodeReadOnly) && row.kind === 'Node' && !row.group && !row.namespace
    return (
      <div key={`${row.id}/${row.group ?? ''}/${row.kind}/${row.namespace ?? ''}/${row.name}`}>
        <div
          className={`group flex items-start justify-between gap-3 px-4 py-2.5 transition-colors hover:bg-theme-hover ${
            selected ? 'bg-accent/10' : ''
          }`}
        >
          <button
            type="button"
            onClick={() => {
              if (nodeReadOnlyRow) {
                openIssues(row)
                return
              }
              onInspect({
                kind: row.kind,
                group: row.group ?? '',
                namespace: row.namespace ?? '',
                name: row.name,
              })
            }}
            className="min-w-0 flex-1 text-left"
          >
            <div className="flex flex-wrap items-center gap-1.5">
              <Tooltip content={severityLabel}>
                <span className="inline-flex shrink-0 items-center">
                  <StatusDot
                    tone={row.severity === 'critical' ? 'unhealthy' : 'degraded'}
                    className="shrink-0"
                  />
                  <span className="sr-only">{severityLabel}</span>
                </span>
              </Tooltip>
              <span className="shrink-0 rounded bg-theme-elevated px-1.5 py-0.5 text-[10px] font-medium text-theme-text-tertiary">
                {row.kind}
              </span>
              <TruncatedText
                text={row.name}
                className="min-w-0 text-sm font-medium text-theme-text-primary group-hover:text-accent"
              />
              {row.namespace && (
                <span className="min-w-0 max-w-full text-xs text-theme-text-tertiary [overflow-wrap:anywhere]">
                  {row.namespace}
                </span>
              )}
            </div>

            <Tooltip content={tooltipText}>
              <div className="mt-1 space-y-0.5">
                <p className="line-clamp-2 text-xs text-theme-text-secondary break-words">
                  {primaryText}
                </p>
                {secondaryMessage && (
                  <p className="line-clamp-1 text-[11px] text-theme-text-tertiary break-words">
                    {secondaryMessage}
                  </p>
                )}
              </div>
            </Tooltip>

            {fragmentationNote && (
              <p className="mt-1 text-[11px] font-normal text-amber-700 dark:text-amber-400/90">
                {fragmentationNote}
              </p>
            )}

            {metaItems.length > 0 && (
              <div className="mt-1 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[11px] tabular-nums text-theme-text-tertiary">
                {metaItems.map((item, idx) => (
                  <span key={item.key} className="inline-flex min-w-0 max-w-full items-center gap-x-1.5">
                    {idx > 0 && <span aria-hidden="true">·</span>}
                    {item.node}
                  </span>
                ))}
              </div>
            )}
          </button>

          {nodeReadOnlyRow ? (
            <Tooltip content="Open this Node issue in Issues (Node details require get Nodes permission).">
              <button
                type="button"
                onClick={() => openIssues(row)}
                className="mt-0.5 shrink-0 inline-flex items-center gap-1 text-xs font-medium text-theme-text-tertiary transition-colors hover:text-accent"
              >
                <span>See in Issues</span>
                <ExternalLink className="h-3 w-3" />
              </button>
            </Tooltip>
          ) : (
            <Tooltip
              content={(() => {
                const targetNs = row.issueTarget?.namespace ?? row.namespace ?? ''
                const widensPicker =
                  Boolean(targetNs) && namespaces.length > 0 && !namespaces.includes(targetNs)
                const baseLabel = isRedacted
                  ? 'See issues for representative Pod'
                  : 'See in Issues'
                return widensPicker
                  ? `${baseLabel} (adds namespace ${targetNs} to your active filter).`
                  : baseLabel
              })()}
            >
              <button
                type="button"
                onClick={() => openIssues(row)}
                className="mt-0.5 shrink-0 inline-flex items-center gap-1 text-xs font-medium text-theme-text-tertiary transition-colors hover:text-accent"
              >
                <span>{isRedacted ? 'Pod issues' : 'Issues'}</span>
                <ExternalLink className="h-3 w-3" />
              </button>
            </Tooltip>
          )}
        </div>
        <NodeFaultDetails
          row={row}
          podsPartial={data.coverage.pods?.state !== 'full'}
          isInspected={isInspected}
          onInspect={onInspect}
        />
      </div>
    )
  }

  return (
    <section
      id="gpu-needs-attention"
      tabIndex={-1}
      className="flex min-w-0 flex-col rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm focus:outline-none"
    >
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-theme-border-subtle px-4 py-2.5">
        <div className="flex items-center gap-2">
          <h2 className="text-sm font-semibold text-theme-text-primary">Needs attention</h2>
          {data.attentionTotal > 0 && (
            <Badge severity={hasCriticalAttention ? 'error' : 'warning'} size="sm">
              {data.attentionLowerBound ? '≥' : ''}
              {data.attentionTotal}
            </Badge>
          )}
        </div>

        <div className="flex items-center gap-2 text-xs">
          {kueueUnknown && (
            <CertaintyGlyph
              certainty="unknown"
              title={`Kueue GPU workload count unavailable (${kueueCoverageText || 'limited access'}).`}
            />
          )}
          {canOpenCapacity && (kueueInstalled || hasKueueAwaiting || hasPendingPods) ? (
            (() => {
              // Kueue admission queues live on Capacity Overview (/capacity) even
              // when Karpenter is installed; only non-Kueue pending Pod links use
              // /capacity/demand (and only when Karpenter NodePools are detected
              // and readable, avoiding a "Karpenter not detected" dead-end).
              const isKueueCta = hasKueueAwaiting || kueuePartialZero || kueueInstalled
              const targetPath = isKueueCta ? '/capacity' : capacityDemandPath
              return (
                <Tooltip
                  content={
                    isKueueCta
                      ? 'Kueue pre-Pod admission queues and cluster scheduling live in Capacity.'
                      : data.capacityDemandAccessible
                        ? 'Cluster scheduling and Karpenter node provisioning live in Capacity Demand.'
                        : 'Cluster scheduling lives in Capacity.'
                  }
                >
                  <button
                    type="button"
                    onClick={() => navigate(targetPath)}
                    className="inline-flex items-center gap-1 font-medium text-accent hover:underline"
                  >
                    <span>
                      {hasKueueAwaiting
                        ? `${kueueAwaiting.certainty !== 'exact' ? '≥' : ''}${kueueAwaiting.value} GPU ${kueueAwaiting.value === 1 ? 'workload' : 'workloads'} awaiting Kueue`
                        : kueuePartialZero
                          ? 'No Kueue GPU workloads seen'
                          : kueueInstalled
                            ? 'Queues in Capacity'
                            : 'Capacity'}
                    </span>
                    <ArrowRight className="h-3 w-3" />
                  </button>
                </Tooltip>
              )
            })()
          ) : hasKueueAwaiting ? (
            <span className="text-theme-text-tertiary">
              {kueueAwaiting.certainty !== 'exact' ? '≥' : ''}
              {kueueAwaiting.value} GPU {kueueAwaiting.value === 1 ? 'workload' : 'workloads'}{' '}
              awaiting Kueue
            </span>
          ) : kueuePartialZero ? (
            <span className="inline-flex items-center gap-1 text-theme-text-tertiary">
              <span>No Kueue GPU workloads seen</span>
              <CertaintyGlyph
                certainty="lower_bound"
                title={`No awaiting GPU Kueue Workloads seen (${kueueCoverageText || 'limited access'}).`}
              />
            </span>
          ) : null}
        </div>
      </div>

      <div id="gpu-needs-attention-list" className="flex-1 divide-y divide-theme-border-subtle/60">
        {previewAttention.length === 0 ? (
          <div className="space-y-1.5 px-4 py-6 text-xs text-theme-text-tertiary">
            <p>
              {data.attentionLowerBound
                ? 'No active GPU Pod or Node issues observed in readable scope.'
                : 'No active GPU Pod or Node issues.'}
            </p>
            {(kueueInstalled || data.discoverySources.includes('kueueWorkloads')) && (
              <p>
                Pre-Pod Kueue queue or AdmissionCheck issues appear in{' '}
                {canOpenCapacity ? (
                  <button
                    type="button"
                    onClick={() => navigate('/capacity')}
                    className="font-medium text-accent hover:underline"
                  >
                    Capacity
                  </button>
                ) : (
                  'Capacity'
                )}{' '}
                and{' '}
                <button
                  type="button"
                  onClick={() => openIssues()}
                  className="font-medium text-accent hover:underline"
                >
                  Issues
                </button>
                .
              </p>
            )}
          </div>
        ) : (
          <>
            {previewAttention.map(renderAttentionRow)}
            {canExpandAttention && (
              <div className="divide-y divide-theme-border-subtle/60">
                <div className="px-4 py-2">
                  <button
                    type="button"
                    aria-expanded={attentionExpanded}
                    aria-controls="gpu-needs-attention-more"
                    onClick={() => setAttentionExpanded((v) => !v)}
                    className="inline-flex items-center gap-1.5 text-xs font-medium text-accent hover:underline"
                  >
                    <CollapseChevron open={attentionExpanded} className="h-3.5 w-3.5" />
                    <span>
                      {attentionExpanded
                        ? 'Show top 5'
                        : data.attentionTotal <= data.attention.length
                          ? `Show all ${data.attentionLowerBound ? '≥' : ''}${data.attentionTotal} GPU issues`
                          : `Show ${data.attention.length} GPU issues`}
                    </span>
                  </button>
                </div>
                <Collapse open={attentionExpanded} id="gpu-needs-attention-more" mountLazily>
                  <div className="divide-y divide-theme-border-subtle/60">
                    {extraAttention.map(renderAttentionRow)}
                  </div>
                </Collapse>
              </div>
            )}
          </>
        )}
      </div>

      {(data.attentionTotal > shownAttentionCount || (attentionExpanded && canExpandAttention)) && (
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-theme-border-subtle px-4 py-2 text-xs">
          <span className="text-theme-text-tertiary">
            Showing {shownAttentionCount} of {data.attentionLowerBound ? '≥' : ''}
            {data.attentionTotal} GPU issues
          </span>
          <div className="flex flex-wrap items-center gap-3">
            {data.deviceAttentionCount > 0 && !nodesDenied && (
              <button
                type="button"
                onClick={() => navigate(gpusDevicesPath())}
                className="inline-flex items-center gap-1 text-theme-text-secondary hover:text-accent hover:underline"
              >
                <span>Devices</span>
                <ArrowRight className="h-3 w-3" />
              </button>
            )}
            {data.workloadAttentionCount > 0 && (
              <Tooltip
                content={
                  namespaces.length > 0
                    ? 'Opens GPU Workloads across all readable namespaces (leaves your global namespace picker unchanged).'
                    : 'Opens GPU Workloads.'
                }
              >
                <button
                  type="button"
                  onClick={() => openAllWorkloads()}
                  className="inline-flex items-center gap-1 text-theme-text-secondary hover:text-accent hover:underline"
                >
                  <span>{namespaces.length > 0 ? 'All workloads' : 'Workloads'}</span>
                  <ArrowRight className="h-3 w-3" />
                </button>
              </Tooltip>
            )}
            <Tooltip
              content={
                namespaces.length > 0
                  ? 'Opens the Issues queue across all readable namespaces (clears your active namespace filter; not GPU-filtered).'
                  : 'Opens the Issues queue across all readable namespaces (not GPU-filtered).'
              }
            >
              <button
                type="button"
                onClick={() => openIssues()}
                className="inline-flex items-center gap-1 font-medium text-accent hover:underline"
              >
                <span>
                  {namespaces.length > 0 ? 'Open all Issues (clears filter)' : 'Open all Issues'}
                </span>
                <ArrowRight className="h-3 w-3" />
              </button>
            </Tooltip>
          </div>
        </div>
      )}

      <GPUEfficiencyGroup advisory={advisory} />
    </section>
  )
}
