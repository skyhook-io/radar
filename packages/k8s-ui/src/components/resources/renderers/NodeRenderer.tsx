import { Server, HardDrive, Globe, Activity, ExternalLink } from 'lucide-react'
import { clsx } from 'clsx'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner } from '../../ui/drawer-components'
import { MetricsChart } from '../../ui/MetricsChart'
import { ResourceBar } from '../../ui/ResourceBar'
import { formatCPUString, formatMemoryString, parseCPUToNanocores, parseMemoryToBytes } from '../../../utils/format'
import { getExtendedCapacityRows } from '../../../utils/extended-resources'
import { getNodeLifecycle } from '../../../utils/node-lifecycle'
import { formatRelativeAgeTime } from '../../../utils/format'
import type { DrainPlan } from '../../shared/DrainPlanDialog'
import type { MetricsDataPoint } from '../../../types/core'
import { MetricsUnavailableNotice } from './MetricsUnavailableNotice'

interface NodeRendererProps {
  data: any
  relationships?: { pods?: any[] }
  expanded?: boolean
  onViewPods?: () => void
  metrics?: { usage?: { cpu: string; memory: string }; timestamp?: string }
  metricsHistory?: { dataPoints?: MetricsDataPoint[]; collectionError?: string; metricsUnavailableReason?: string; metricsUnavailableDiagnosis?: string }
  metricsUnavailable?: boolean
  hideMetricsServer?: boolean
  removalPlan?: DrainPlan
  removalPlanLoading?: boolean
  removalPlanError?: string
}

// Helper to handle undefined values
function formatMemory(value: string | undefined): string {
  if (!value) return '-'
  return formatMemoryString(value)
}

// Format storage values the same way as memory
function formatStorage(value: string | undefined): string {
  return formatMemory(value)
}

// Extract genuine problems from node status. Cordoned (unschedulable) is
// deliberately NOT included here — it's an intentional operator action
// (cordon/drain), surfaced separately as a calm advisory, not a red error.
function getNodeProblems(data: any, lifecycle: ReturnType<typeof getNodeLifecycle>): string[] {
  const problems: string[] = []
  const conditions = data.status?.conditions || []

  for (const cond of conditions) {
    // NotReady is a problem when status is not True
    if (cond.type === 'Ready' && lifecycle.readinessFailed) {
      problems.push(`Node is NotReady${cond.message ? ': ' + cond.message : ''}`)
    }

    // These conditions are problems when True
    if (cond.status === 'True' && lifecycle.problems.includes(cond.type)) {
      if (cond.type === 'DiskPressure') {
        problems.push(`Disk pressure${cond.message ? ': ' + cond.message : ''}`)
      }
      if (cond.type === 'MemoryPressure') {
        problems.push(`Memory pressure${cond.message ? ': ' + cond.message : ''}`)
      }
      if (cond.type === 'PIDPressure') {
        problems.push(`PID pressure${cond.message ? ': ' + cond.message : ''}`)
      }
      if (cond.type === 'NetworkUnavailable') {
        problems.push(`Network unavailable${cond.message ? ': ' + cond.message : ''}`)
      }
    }
  }

  return problems
}

export function NodeRenderer({ data, relationships, expanded, onViewPods, metrics, metricsHistory, metricsUnavailable, hideMetricsServer, removalPlan, removalPlanLoading, removalPlanError }: NodeRendererProps) {
  const status = data.status || {}
  const spec = data.spec || {}
  const metadata = data.metadata || {}
  const labels = metadata.labels || {}
  const nodeInfo = status.nodeInfo || {}
  const capacity = status.capacity || {}
  const allocatable = status.allocatable || {}
  const addresses = status.addresses || []
  const taints = spec.taints || []

  // Check for problems
  const lifecycle = getNodeLifecycle(data)
  const problems = getNodeProblems(data, lifecycle)
  const hasProblems = problems.length > 0
  const isCordoned = !!spec.unschedulable
  const currentPlan = !removalPlanError && removalPlan?.node === metadata.name ? removalPlan : undefined
  const possibleBlockers = currentPlan?.pods.filter(pod => pod.outcome === 'may-block') ?? []
  const terminatingPods = currentPlan?.pods.filter(pod => pod.terminating).length
  const terminationKnown = currentPlan?.pods.every(pod => pod.terminating !== undefined)
  const showMetricsUnavailable = !!metricsUnavailable && !metricsHistory?.collectionError
  const hasMetricsHistory = !!metricsHistory?.dataPoints?.length
  const currentMetrics = metricsUnavailable ? undefined : metrics

  // Extract platform info from labels
  const instanceType = labels['node.kubernetes.io/instance-type']
  const zone = labels['topology.kubernetes.io/zone']
  const region = labels['topology.kubernetes.io/region']
  const nodePool = labels['cloud.google.com/gke-nodepool'] || labels['eks.amazonaws.com/nodegroup']
  const machineFamily = labels['cloud.google.com/machine-family']

  const cpuUsedRaw = currentMetrics?.usage?.cpu
  const cpuUsedFmt = cpuUsedRaw ? formatCPUString(cpuUsedRaw) : undefined
  const cpuAllocFmt = allocatable.cpu ? formatCPUString(allocatable.cpu) : (capacity.cpu ? formatCPUString(capacity.cpu) : '-')
  const cpuCapFmt = capacity.cpu ? formatCPUString(capacity.cpu) : '-'
  const cpuAllocNano = allocatable.cpu ? parseCPUToNanocores(allocatable.cpu) : 0
  const cpuPct = cpuUsedRaw && cpuAllocNano > 0 ? (parseCPUToNanocores(cpuUsedRaw) / cpuAllocNano) * 100 : null

  const memUsedRaw = currentMetrics?.usage?.memory
  const memUsedFmt = memUsedRaw ? formatMemory(memUsedRaw) : undefined
  const memAllocFmt = formatMemory(allocatable.memory)
  const memCapFmt = formatMemory(capacity.memory)
  const memAllocBytes = allocatable.memory ? parseMemoryToBytes(allocatable.memory) : 0
  const memPct = memUsedRaw && memAllocBytes > 0 ? (parseMemoryToBytes(memUsedRaw) / memAllocBytes) * 100 : null

  const observedPods = relationships?.pods?.length
  const extendedRows = getExtendedCapacityRows(capacity, allocatable)
  const infoItems = [
    instanceType ? { label: 'Instance', value: instanceType } : null,
    zone ? { label: 'Zone', value: zone } : null,
    region ? { label: 'Region', value: region } : null,
    nodePool ? { label: 'Node Pool', value: nodePool } : null,
    machineFamily ? { label: 'Family', value: machineFamily } : null,
    nodeInfo.osImage ? { label: 'OS', value: nodeInfo.osImage } : null,
    nodeInfo.architecture ? { label: 'Arch', value: nodeInfo.architecture } : null,
    nodeInfo.kubeletVersion ? { label: 'Kubelet', value: nodeInfo.kubeletVersion } : null,
    nodeInfo.containerRuntimeVersion ? { label: 'Runtime', value: nodeInfo.containerRuntimeVersion } : null,
    nodeInfo.kernelVersion ? { label: 'Kernel', value: nodeInfo.kernelVersion } : null,
    nodeInfo.kubeProxyVersion ? { label: 'Kube-Proxy', value: nodeInfo.kubeProxyVersion } : null,
  ].filter((item): item is { label: string; value: string } => item !== null)

  return (
    <>
      {/* Problems alert - shown at top when there are genuine issues */}
      {hasProblems && (
        <AlertBanner variant={lifecycle.level === 'unhealthy' ? 'error' : 'warning'} title="Issues Detected" items={problems} />
      )}

      {lifecycle.removing ? (
        <AlertBanner
          variant={lifecycle.level === 'unhealthy' ? 'error' : lifecycle.level === 'degraded' ? 'warning' : 'info'}
          title={lifecycle.delayed ? `${lifecycle.label} — taking longer than expected` : lifecycle.label}
          message={lifecycle.delayed
            ? 'Check remaining pods, disruption budgets and controller events. Do not uncordon during removal.'
            : 'This node is marked for removal. New pods are kept off it while the controller prepares or completes removal.'}
        >
          <div className="mt-2 space-y-2 text-xs">
            <p>{lifecycle.startedAt !== undefined ? `Marked for removal ${formatRelativeAgeTime(new Date(lifecycle.startedAt).toISOString())}.` : 'Removal start time is not reported.'}</p>
            {removalPlanLoading && <p>Checking remaining pods and disruption budgets…</p>}
            {removalPlanError && <p>Drain details unavailable: {removalPlanError}</p>}
            {!removalPlanLoading && !removalPlanError && !currentPlan && <p>Pod and disruption-budget checks are not available from this host.</p>}
            {currentPlan && (
              <>
                <p>{currentPlan.pods.length} pods in the current snapshot · {terminationKnown ? `${terminatingPods} terminating` : 'termination state unavailable from this Radar'} · {currentPlan.summary.skip} skipped by drain estimate (DaemonSet, static or completed).</p>
                <p className="text-theme-text-secondary">Checked {formatRelativeAgeTime(currentPlan.generatedAt)}. This is a snapshot, not an eviction history. Disruption-budget checks estimate what the Eviction API would allow now.</p>
                <p className="text-theme-text-secondary">Removal controllers can also hold pods marked karpenter.sh/do-not-disrupt or cluster-autoscaler.kubernetes.io/safe-to-evict=false. Those policies are not evaluated by this drain estimate.</p>
                <ul className="max-h-48 overflow-y-auto space-y-1">
                  {currentPlan.pods.map(pod => (
                    <li key={`${pod.namespace}/${pod.name}`} className="flex justify-between gap-2">
                      <span className="break-all font-mono">{pod.namespace}/{pod.name}</span>
                      <span className="shrink-0 text-theme-text-secondary">{pod.terminating ? 'Terminating' : pod.outcome === 'may-block' ? 'Budget may block' : pod.outcome === 'skip' ? 'Skipped by drain estimate' : 'Remaining'}</span>
                    </li>
                  ))}
                </ul>
                {!currentPlan.pdbsEvaluated && <p>Disruption-budget checks are incomplete: {currentPlan.pdbError}</p>}
                {possibleBlockers.length > 0 && (
                  <AlertBanner variant="warning" title="Disruption budgets may block removal" items={possibleBlockers.map(pod => `${pod.namespace}/${pod.name}: ${pod.reason}`)} />
                )}
              </>
            )}
          </div>
        </AlertBanner>
      ) : isCordoned ? (
        <AlertBanner
          variant="warning"
          title="Cordoned"
          message="New pods won't be scheduled here. The node may be under maintenance; who cordoned it is not recorded. Resume scheduling only after confirming maintenance has finished."
        />
      ) : null}

      <Section title="Capacity" icon={HardDrive} defaultExpanded contentClassName="">
        <div className={clsx('grid gap-2.5', expanded ? 'grid-cols-2 xl:grid-cols-4' : 'grid-cols-2')}>
          {/* CPU */}
          <div className="card-inner flex flex-col justify-between gap-2 min-w-0">
            <div className="flex items-center justify-between gap-1">
              <span className="text-[11px] font-semibold uppercase tracking-wide text-theme-text-tertiary">CPU</span>
              <span className="text-[11px] text-theme-text-tertiary tabular-nums">cap {cpuCapFmt}</span>
            </div>
            {cpuPct !== null && cpuUsedFmt ? (
              <ResourceBar used={cpuUsedFmt} total={cpuAllocFmt} percent={cpuPct} />
            ) : (
              <div>
                <div className="text-sm font-semibold text-theme-text-primary tabular-nums">{cpuAllocFmt} <span className="text-xs font-normal text-theme-text-tertiary">alloc</span></div>
                <div className="text-[11px] text-theme-text-tertiary">{showMetricsUnavailable ? 'Usage unavailable' : 'No live usage'}</div>
              </div>
            )}
          </div>

          {/* Memory */}
          <div className="card-inner flex flex-col justify-between gap-2 min-w-0">
            <div className="flex items-center justify-between gap-1">
              <span className="text-[11px] font-semibold uppercase tracking-wide text-theme-text-tertiary">Memory</span>
              <span className="text-[11px] text-theme-text-tertiary tabular-nums">cap {memCapFmt}</span>
            </div>
            {memPct !== null && memUsedFmt ? (
              <ResourceBar used={memUsedFmt} total={memAllocFmt} percent={memPct} />
            ) : (
              <div>
                <div className="text-sm font-semibold text-theme-text-primary tabular-nums">{memAllocFmt} <span className="text-xs font-normal text-theme-text-tertiary">alloc</span></div>
                <div className="text-[11px] text-theme-text-tertiary">{showMetricsUnavailable ? 'Usage unavailable' : 'No live usage'}</div>
              </div>
            )}
          </div>

          {/* Pods — honest observed count, never overstated as exact cluster-wide occupancy */}
          <div className="card-inner flex flex-col justify-between gap-1 min-w-0">
            <div className="flex items-center justify-between gap-1">
              <span className="text-[11px] font-semibold uppercase tracking-wide text-theme-text-tertiary">Pods</span>
              <span className="text-[11px] text-theme-text-tertiary tabular-nums">cap {capacity.pods ?? '-'}</span>
            </div>
            <div>
              <div className="text-sm font-semibold text-theme-text-primary tabular-nums">
                {observedPods !== undefined ? observedPods : '-'}
                <span className="text-xs font-normal text-theme-text-tertiary"> / {allocatable.pods ?? '-'} alloc</span>
              </div>
              <div className="text-[11px] text-theme-text-tertiary">observed in scope</div>
            </div>
          </div>

          {/* Ephemeral Storage — no live usage input here */}
          <div className="card-inner flex flex-col justify-between gap-1 min-w-0">
            <div className="flex items-center justify-between gap-1">
              <span className="text-[11px] font-semibold uppercase tracking-wide text-theme-text-tertiary">Storage</span>
              <span className="text-[11px] text-theme-text-tertiary tabular-nums">cap {formatStorage(capacity['ephemeral-storage'])}</span>
            </div>
            <div>
              <div className="text-sm font-semibold text-theme-text-primary tabular-nums">{formatStorage(allocatable['ephemeral-storage'])}</div>
              <div className="text-[11px] text-theme-text-tertiary">ephemeral allocatable</div>
            </div>
          </div>
        </div>

        {extendedRows.length > 0 && (
          <div className="mt-2.5 flex flex-wrap gap-2">
            {extendedRows.map((row) => (
              <div key={row.key} className="card-inner inline-flex items-center gap-2 py-1.5 px-2.5">
                <span className="font-mono text-xs text-theme-text-secondary">{row.key}</span>
                <span className="text-xs font-semibold text-theme-text-primary tabular-nums">
                  {row.allocatable ?? '-'}{row.capacity && row.capacity !== row.allocatable ? ` / ${row.capacity}` : ''}
                </span>
              </div>
            ))}
          </div>
        )}

        {onViewPods && (
          <div className="mt-3 flex items-center">
            <button
              onClick={onViewPods}
              className="inline-flex items-center gap-1.5 px-2.5 py-1 text-xs font-medium text-accent-text bg-accent-muted hover:bg-theme-hover border border-theme-border rounded-md transition-colors"
            >
              <ExternalLink className="w-3 h-3" />
              View Pods
            </button>
          </div>
        )}
      </Section>

      {/* Compact combined Node & Platform Info */}
      <Section title="Node & Platform" icon={Server} defaultExpanded>
        <div className={clsx('grid gap-x-6 gap-y-2 text-sm', expanded ? 'grid-cols-1 md:grid-cols-2' : 'grid-cols-1')}>
          {infoItems.map((item) => (
            <div key={item.label} className="flex items-baseline gap-2 min-w-0">
              <span className="w-24 shrink-0 text-xs text-theme-text-tertiary">{item.label}</span>
              <span className="min-w-0 flex-1 break-words text-xs font-medium text-theme-text-primary">{item.value}</span>
            </div>
          ))}
        </div>
      </Section>

      {/* Resource Usage (from metrics-server) — hidden when Prometheus has CPU/memory data */}
      {!hideMetricsServer && (currentMetrics?.usage || hasMetricsHistory || metricsHistory?.collectionError || showMetricsUnavailable) && (
        <Section title="Resource Usage" icon={Activity} defaultExpanded contentClassName="">
          {showMetricsUnavailable && (
            <MetricsUnavailableNotice rawError={metricsHistory?.metricsUnavailableReason} diagnosis={metricsHistory?.metricsUnavailableDiagnosis} />
          )}
          {metricsHistory?.collectionError && (
            <div className="mb-3 rounded-lg border border-yellow-500/30 bg-yellow-500/5 px-3 py-2 text-xs text-amber-600 dark:text-yellow-400">
              <span className="font-medium">Metrics collection error:</span>{' '}
              <span className="break-all">{metricsHistory.collectionError}</span>
            </div>
          )}
          {hasMetricsHistory && metricsHistory?.dataPoints ? (
            <div className="space-y-4">
              {/* CPU Usage with Chart */}
              <div className="card-inner-lg">
                <div className="text-xs text-theme-text-tertiary mb-1 flex items-center justify-between">
                  <span>CPU</span>
                  <span className="text-theme-text-quaternary">
                    {allocatable.cpu || capacity.cpu || '?'} allocatable
                  </span>
                </div>
                <MetricsChart
                  dataPoints={metricsHistory.dataPoints}
                  type="cpu"
                  height={60}
                  showAxis={true}
                />
              </div>

              {/* Memory Usage with Chart */}
              <div className="card-inner-lg">
                <div className="text-xs text-theme-text-tertiary mb-1 flex items-center justify-between">
                  <span>Memory</span>
                  <span className="text-theme-text-quaternary">
                    {formatMemory(allocatable.memory) || formatMemory(capacity.memory) || '?'} allocatable
                  </span>
                </div>
                <MetricsChart
                  dataPoints={metricsHistory.dataPoints}
                  type="memory"
                  height={60}
                  showAxis={true}
                />
              </div>
            </div>
          ) : showMetricsUnavailable ? null : currentMetrics?.usage ? (
            /* Fallback to simple display if no history yet */
            <div className="space-y-3">
              <div className="card-inner-lg">
                <div className="flex items-center justify-between mb-2">
                  <span className="text-sm font-medium text-theme-text-primary">CPU</span>
                </div>
                <div className="flex items-baseline gap-2">
                  <span className="text-lg font-medium text-blue-400">{formatCPUString(currentMetrics.usage.cpu)}</span>
                  <span className="text-sm text-theme-text-tertiary">
                    / {allocatable.cpu || capacity.cpu || '?'} allocatable
                  </span>
                </div>
              </div>
              <div className="card-inner-lg">
                <div className="flex items-center justify-between mb-2">
                  <span className="text-sm font-medium text-theme-text-primary">Memory</span>
                </div>
                <div className="flex items-baseline gap-2">
                  <span className="text-lg font-medium text-purple-400">{formatMemory(currentMetrics.usage.memory)}</span>
                  <span className="text-sm text-theme-text-tertiary">
                    / {formatMemory(allocatable.memory) || formatMemory(capacity.memory) || '?'} allocatable
                  </span>
                </div>
              </div>
            </div>
          ) : (
            <div className="text-xs text-theme-text-tertiary">Collecting metrics data...</div>
          )}
          {!showMetricsUnavailable && currentMetrics?.timestamp && (
            <div className="mt-2 text-xs text-theme-text-tertiary">
              Last updated: {new Date(currentMetrics.timestamp).toLocaleTimeString()}
            </div>
          )}
        </Section>
      )}

      {/* Addresses */}
      {addresses.length > 0 && (
        <Section title="Addresses" icon={Globe}>
          <PropertyList>
            {addresses.map((addr: any) => (
              <Property key={`${addr.type}-${addr.address}`} label={addr.type} value={addr.address} />
            ))}
          </PropertyList>
        </Section>
      )}

      {/* Taints */}
      {taints.length > 0 && (
        <Section title={`Taints (${taints.length})`} defaultExpanded={taints.length <= 5}>
          <div className="space-y-1">
            {taints.map((taint: any, i: number) => (
              <div key={`${taint.key}-${taint.effect}-${i}`} className="text-sm">
                <span className={clsx(
                  'badge',
                  taint.effect === 'NoSchedule' ? 'status-amber' :
                  taint.effect === 'NoExecute' ? 'status-red' :
                  'status-blue'
                )}>
                  {taint.key}{taint.value ? `=${taint.value}` : ''}:{taint.effect}
                </span>
              </div>
            ))}
          </div>
        </Section>
      )}

      {/* Conditions */}
      <ConditionsSection conditions={status.conditions} getConditionTone={condition => condition.type === 'Ready' && lifecycle.removing && !lifecycle.readinessFailed && condition.status !== 'True' ? 'unknown' : undefined} />
    </>
  )
}
