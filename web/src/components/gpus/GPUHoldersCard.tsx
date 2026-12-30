import { useState } from 'react'
import { ArrowRight, Clock } from 'lucide-react'
import { CertaintyGlyph, Tooltip, TruncatedText, formatAge } from '@skyhook-io/k8s-ui'
import type {
  GPUHolderRow,
  GPUHolderUnit,
  GPUNamespaceHolderRow,
  GPUOverviewHolders,
  GPUWorkspaceResponse,
} from '../../api/gpus'
import type { SelectedResource } from '../../types'
import { coverageLabel } from '../workspace/coverage'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { gpusDevicesPath, gpusWorkloadsPath } from './routes'
import { formatUnitNoun } from './shared'

type HolderView = 'workload' | 'namespace'

function compactProductName(product: string): string {
  return product
    .replace(/^NVIDIA\s+/i, '')
    .replace(/^AMD\s+/i, '')
    .replace(/^Intel\s+/i, '')
    .replace(/\s+(SXM\d|PCIe|NVL)\b/gi, '')
    .replace(/\s{2,}/g, ' ')
    .trim()
}

function formatHolderUnits(units?: GPUHolderUnit[]): string {
  if (!units || units.length === 0) return ''
  return units.map((u) => `${u.quantity.toLocaleString()} ${formatUnitNoun(u.unitLabel, u.quantity)}`).join(' · ')
}

function formatHolderCount(
  gpus: number,
  product?: string,
  otherUnits?: GPUHolderUnit[],
): string {
  const otherText = formatHolderUnits(otherUnits)
  if (gpus > 0) {
    const shortProd = product ? compactProductName(product) : ''
    const base = shortProd
      ? `${gpus.toLocaleString()} × ${shortProd}`
      : `${gpus.toLocaleString()} ${gpus === 1 ? 'GPU' : 'GPUs'}`
    return otherText ? `${base} + ${otherText}` : base
  }
  return otherText || '0 GPUs'
}

function HolderBarRow({
  title,
  subtitle,
  gpus,
  maxGpus,
  product,
  otherUnits,
  runningSince,
  runningSincePrefix = 'Holding',
  selected,
  tooltip,
  onClick,
}: {
  title: string
  subtitle: string
  gpus: number
  maxGpus: number
  product?: string
  otherUnits?: GPUHolderUnit[]
  runningSince?: string
  runningSincePrefix?: 'Holding' | 'Oldest hold'
  selected?: boolean
  tooltip?: string
  onClick: () => void
}) {
  const showBar = maxGpus > 0
  const pct = showBar && gpus > 0 ? Math.min(100, (gpus / maxGpus) * 100) : 0
  const countText = formatHolderCount(gpus, product, otherUnits)
  const runningSinceDate = runningSince ? new Date(runningSince) : null
  const validRunningSince =
    runningSinceDate !== null && !Number.isNaN(runningSinceDate.getTime()) ? runningSinceDate : null
  const rawHoldAge = validRunningSince && runningSince ? formatAge(runningSince) : ''
  const holdAge = rawHoldAge && rawHoldAge !== '-' ? rawHoldAge : ''

  const countNode = (
    <span className="min-w-0 text-right font-mono text-xs tabular-nums text-theme-text-primary break-words">
      {countText}
    </span>
  )

  const titleBlock = (
    <div className="min-w-0">
      {tooltip ? (
        <>
          <div className="truncate text-xs font-medium text-theme-text-primary group-hover:text-accent">
            {title}
          </div>
          <div className="truncate text-[11px] text-theme-text-tertiary">{subtitle}</div>
        </>
      ) : (
        <>
          <TruncatedText
            text={title}
            className="text-xs font-medium text-theme-text-primary group-hover:text-accent"
          />
          <TruncatedText
            text={subtitle}
            className="text-[11px] text-theme-text-tertiary"
          />
        </>
      )}
    </div>
  )

  return (
    <button
      type="button"
      onClick={onClick}
      className={`group grid w-full min-w-0 items-center gap-2 rounded-md px-2.5 py-1.5 text-left transition-colors hover:bg-theme-hover ${
        showBar
          ? 'grid-cols-1 @[440px]/holders:grid-cols-[minmax(120px,1fr)_minmax(72px,1fr)_176px] @[440px]/holders:gap-3'
          : 'grid-cols-1 @[440px]/holders:grid-cols-[minmax(120px,1fr)_minmax(0,min(55%,250px))] @[440px]/holders:gap-3'
      } ${selected ? 'bg-accent/10' : ''}`}
    >
      {tooltip ? (
        <Tooltip content={tooltip} wrapperClassName="min-w-0">
          {titleBlock}
        </Tooltip>
      ) : (
        titleBlock
      )}

      {showBar &&
        (gpus > 0 ? (
          <div className="h-2 w-full overflow-hidden rounded-full bg-theme-elevated ring-1 ring-inset ring-theme-border-subtle">
            <div
              className="h-full rounded-full bg-accent/85 motion-reduce:transition-none"
              style={{ width: `${pct}%`, minWidth: '2px' }}
            />
          </div>
        ) : (
          <Tooltip content="Measured in non-GPU units; not plotted on the GPU bar scale.">
            <div className="h-2 w-full rounded-full border border-dashed border-theme-border bg-transparent" />
          </Tooltip>
        ))}

      <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-2 gap-y-0.5 @[440px]/holders:flex-nowrap @[440px]/holders:justify-end">
        {countNode}
        {holdAge && validRunningSince && (
          <Tooltip content={`${runningSincePrefix} since ${validRunningSince.toLocaleString()}`}>
            <span className="inline-flex min-w-[40px] shrink-0 items-center justify-end gap-1 text-[11px] tabular-nums text-theme-text-tertiary">
              <Clock className="h-3 w-3" aria-hidden="true" />
              <span>{holdAge}</span>
            </span>
          </Tooltip>
        )}
      </div>
    </button>
  )
}

export interface GPUHoldersCardProps {
  data: GPUWorkspaceResponse
  namespaces: string[]
  inspected: SelectedResource | null
  onInspect: (resource: SelectedResource) => void
}

export function GPUHoldersCard({
  data,
  namespaces,
  inspected,
  onInspect,
}: GPUHoldersCardProps) {
  const [holderView, setHolderView] = useState<HolderView>('workload')
  const navigate = useWorkspaceNavigate()

  const openNamespaceWorkloads = (ns: string) => {
    navigate(gpusWorkloadsPath(undefined, ns))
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
  const podsIncomplete =
    data.coverage.pods?.state !== undefined && data.coverage.pods.state !== 'full'
  const claimsIncomplete =
    data.coverage.resourceClaims?.state !== undefined &&
    data.coverage.resourceClaims.state !== 'full' &&
    data.coverage.resourceClaims.state !== 'notInstalled'
  const podsCoverageText = coverageLabel(data.coverage.pods)
  const workloadScopeLabel =
    namespaces.length > 0 ? namespaces.join(', ') : 'all namespaces'

  const holders: GPUOverviewHolders = data.holders ?? {
    byWorkload: [],
    totalWorkloads: 0,
    byNamespace: [],
    totalNamespaces: 0,
    lowerBound: false,
  }
  const activeWorkloadHolders: GPUHolderRow[] = holders.byWorkload
  const activeNamespaceHolders: GPUNamespaceHolderRow[] = holders.byNamespace
  const maxWorkloadGPUs = activeWorkloadHolders.reduce((m, r) => Math.max(m, r.gpus), 0)
  const maxNamespaceGPUs = activeNamespaceHolders.reduce((m, r) => Math.max(m, r.gpus), 0)

  const holdersCoverageReason = [
    podsIncomplete ? `Pod visibility is limited (${podsCoverageText})` : '',
    claimsIncomplete ? 'DRA ResourceClaims coverage is incomplete' : '',
  ]
    .filter(Boolean)
    .join('; ')

  return (
    <section className="@container/holders flex min-w-0 flex-col rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-theme-border-subtle px-4 py-2.5">
        <div>
          <div className="flex items-center gap-2">
            <h2 className="text-sm font-semibold text-theme-text-primary">Who holds GPUs</h2>
            {holders.lowerBound && (
              <CertaintyGlyph
                certainty="lower_bound"
                title={
                  holdersCoverageReason
                    ? `${holdersCoverageReason}; rankings reflect only readable bound Pods.`
                    : 'Visibility is partial; rankings reflect only readable bound Pods.'
                }
              />
            )}
          </div>
          {(holderView === 'workload' ? maxWorkloadGPUs : maxNamespaceGPUs) > 0 && (
            <p className="text-[11px] text-theme-text-tertiary">
              Ranked by confirmed whole GPUs · bars scaled to largest
            </p>
          )}
        </div>

        <div
          className="inline-flex rounded-md border border-theme-border bg-theme-elevated p-0.5 text-xs"
          role="group"
          aria-label="Group GPU holders"
        >
          <button
            type="button"
            aria-pressed={holderView === 'workload'}
            onClick={() => setHolderView('workload')}
            className={`rounded px-2 py-0.5 font-medium transition-colors ${
              holderView === 'workload'
                ? 'bg-theme-surface text-theme-text-primary shadow-theme-sm'
                : 'text-theme-text-tertiary hover:text-theme-text-secondary'
            }`}
          >
            Workload
          </button>
          <button
            type="button"
            aria-pressed={holderView === 'namespace'}
            onClick={() => setHolderView('namespace')}
            className={`rounded px-2 py-0.5 font-medium transition-colors ${
              holderView === 'namespace'
                ? 'bg-theme-surface text-theme-text-primary shadow-theme-sm'
                : 'text-theme-text-tertiary hover:text-theme-text-secondary'
            }`}
          >
            Namespace
          </button>
        </div>
      </div>

      <div className="flex-1 divide-y divide-theme-border-subtle/50 px-2 py-1.5">
        {holderView === 'workload' ? (
          activeWorkloadHolders.length === 0 ? (
            <div className="px-2.5 py-5 text-xs text-theme-text-tertiary">
              {holders.lowerBound
                ? `No bound GPU workloads observed in readable scope (${workloadScopeLabel}).`
                : `No bound GPU workloads in ${workloadScopeLabel}.`}
            </div>
          ) : (
            activeWorkloadHolders.map((row) => (
              <HolderBarRow
                key={`${row.ref.group ?? ''}/${row.ref.kind}/${row.ref.namespace ?? ''}/${row.ref.name}`}
                title={row.ref.name}
                subtitle={`${row.ref.kind} · ${row.ref.namespace ? `${row.ref.namespace} · ` : ''}${row.pods} ${row.pods === 1 ? 'pod' : 'pods'}`}
                gpus={row.gpus}
                maxGpus={maxWorkloadGPUs}
                product={row.product}
                otherUnits={row.otherUnits}
                runningSince={row.runningSince}
                runningSincePrefix={row.pods > 1 ? 'Oldest hold' : 'Holding'}
                selected={isInspected(row.ref.kind, row.ref.group, row.ref.namespace, row.ref.name)}
                onClick={() =>
                  onInspect({
                    kind: row.ref.kind,
                    group: row.ref.group ?? '',
                    namespace: row.ref.namespace ?? '',
                    name: row.ref.name,
                  })
                }
              />
            ))
          )
        ) : activeNamespaceHolders.length === 0 ? (
          <div className="px-2.5 py-5 text-xs text-theme-text-tertiary">
            {holders.lowerBound
              ? `No bound GPU namespaces observed in readable scope (${workloadScopeLabel}).`
              : `No bound GPU namespaces in ${workloadScopeLabel}.`}
          </div>
        ) : (
          activeNamespaceHolders.map((row) => (
            <HolderBarRow
              key={row.namespace}
              title={row.namespace}
              subtitle={`${row.workloads} ${row.workloads === 1 ? 'workload' : 'workloads'} · ${row.pods} ${row.pods === 1 ? 'pod' : 'pods'}`}
              gpus={row.gpus}
              maxGpus={maxNamespaceGPUs}
              product={row.product}
              otherUnits={row.otherUnits}
              runningSince={row.runningSince}
              runningSincePrefix="Oldest hold"
              tooltip={`View GPU workloads in namespace ${row.namespace}`}
              onClick={() => openNamespaceWorkloads(row.namespace)}
            />
          ))
        )}
      </div>

      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-theme-border-subtle px-4 py-2 text-xs">
        <span className="text-theme-text-tertiary">
          {(() => {
            const totalPrefix = holders.lowerBound ? '≥' : ''
            if (holderView === 'workload') {
              if (holders.totalWorkloads === 0) {
                return holders.lowerBound ? 'None seen in readable scope' : 'No bound workloads'
              }
              const noun = holders.totalWorkloads === 1 ? 'workload' : 'workloads'
              const mixedNote = holders.workloadMixedUnitFallback
                ? ' · non-exclusive rows ranked by pod count'
                : ''
              if (activeWorkloadHolders.length === holders.totalWorkloads) {
                return `${totalPrefix}${holders.totalWorkloads} bound ${noun}${mixedNote}`
              }
              const omitted = holders.totalWorkloads - activeWorkloadHolders.length
              const omittedNonExcl = holders.omittedNonExclusiveWorkloads ?? 0
              const omittedNote =
                omittedNonExcl > 0
                  ? ` · ${omitted} more (incl. ${omittedNonExcl} with other units)`
                  : ''
              return `Top ${activeWorkloadHolders.length} of ${totalPrefix}${holders.totalWorkloads} bound ${noun}${omittedNote}${mixedNote}`
            }
            if (holders.totalNamespaces === 0) {
              return holders.lowerBound ? 'None seen in readable scope' : 'No bound namespaces'
            }
            const noun = holders.totalNamespaces === 1 ? 'namespace' : 'namespaces'
            const mixedNote = holders.namespaceMixedUnitFallback
              ? ' · non-exclusive rows ranked by pod count'
              : ''
            if (activeNamespaceHolders.length === holders.totalNamespaces) {
              return `${totalPrefix}${holders.totalNamespaces} ${noun}${mixedNote}`
            }
            const omitted = holders.totalNamespaces - activeNamespaceHolders.length
            const omittedNonExcl = holders.omittedNonExclusiveNamespaces ?? 0
            const omittedNote =
              omittedNonExcl > 0
                ? ` · ${omitted} more (incl. ${omittedNonExcl} with other units)`
                : ''
            return `Top ${activeNamespaceHolders.length} of ${totalPrefix}${holders.totalNamespaces} ${noun}${omittedNote}${mixedNote}`
          })()}
        </span>
        <div className="flex items-center gap-3">
          {!nodesDenied && (
            <button
              type="button"
              onClick={() => navigate(gpusDevicesPath())}
              className="inline-flex items-center gap-1 text-theme-text-secondary hover:text-accent hover:underline"
            >
              <span>Devices</span>
              <ArrowRight className="h-3 w-3" />
            </button>
          )}
          <button
            type="button"
            onClick={() => navigate(gpusWorkloadsPath())}
            className="inline-flex items-center gap-1 font-medium text-accent hover:underline"
          >
            <span>
              {data.workloadsInScope
                ? `Workloads (${data.workloadsInScope.lowerBound ? '≥' : ''}${data.workloadsInScope.total})`
                : 'All workloads'}
            </span>
            <ArrowRight className="h-3 w-3" />
          </button>
        </div>
      </div>
    </section>
  )
}
