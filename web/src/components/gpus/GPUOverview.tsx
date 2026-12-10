import { Fragment, useState, type ReactNode } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { AlertTriangle, ArrowRight, Clock, ExternalLink, Info } from 'lucide-react'
import {
  Badge,
  CertaintyGlyph,
  Collapse,
  CollapseChevron,
  StatusDot,
  Tooltip,
  formatAge,
  formatUpdatedAgo,
  type StatusTone,
} from '@skyhook-io/k8s-ui'
import { prefersReducedMotion } from '@skyhook-io/k8s-ui/utils/animation'
import type {
  AcceleratorClass,
  DiscoverySource,
  GPUAttentionItem,
  GPUHolderRow,
  GPUHolderUnit,
  GPUNamespaceHolderRow,
  GPUOverviewHolders,
  GPUStackComponent,
  GPUWorkspaceResponse,
} from '../../api/gpus'
import type { SelectedResource } from '../../types'
import { withCrossViewParams } from '../../utils/navigation'
import { issuesPathForSubject } from '../../utils/page-links'
import {
  Notice,
  RefreshFailedNotice,
  ScreenBody,
} from '../workspace/layout'
import { coverageLabel, type WorkspaceKindCoverage } from '../workspace/coverage'
import { useIsFeatureDisabled, useNavCustomization } from '../../context/NavCustomization'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { gpusDevicesPath, gpusWorkloadsPath } from './routes'
import {
  PhysicalInventorySummary,
  SharingBadge,
} from './shared'

export interface GPUOverviewProps {
  data: GPUWorkspaceResponse
  dataUpdatedAt: number
  isRefetchError: boolean
  refetchError: Error | null
  namespaces: string[]
  onInspect: (resource: SelectedResource) => void
  inspected: SelectedResource | null
}

type HolderView = 'workload' | 'namespace'

const DISCOVERY_SOURCE_LABELS: Record<DiscoverySource, string> = {
  nodes: 'GPU Nodes',
  pods: 'GPU Pods',
  kueueWorkloads: 'Kueue GPU Workloads',
  resourceSlices: 'DRA ResourceSlices',
  resourceClaims: 'DRA ResourceClaims',
}

function openMetricsSettings() {
  window.dispatchEvent(new CustomEvent('radar:open-settings', { detail: { section: 'prometheus' } }))
}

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
  return units.map((u) => `${u.quantity.toLocaleString()} ${u.unitLabel}`).join(' · ')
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

interface PrimaryGPUSummary {
  allocatable: number | null
  allocLowerBound: boolean
  requested: number | null
  reqLowerBound: boolean
  unallocated: number | null
  unavailableUnallocated: number
  excessRequested: number
  excessLowerBound: boolean
  allExclusive: boolean
}

function summarizePrimaryGPUs(classes: AcceleratorClass[]): PrimaryGPUSummary {
  if (classes.length === 0) {
    return {
      allocatable: null,
      allocLowerBound: false,
      requested: null,
      reqLowerBound: false,
      unallocated: null,
      unavailableUnallocated: 0,
      excessRequested: 0,
      excessLowerBound: false,
      allExclusive: false,
    }
  }
  let allocSum = 0
  let allocKnown = true
  let allocLowerBound = false
  let reqSum = 0
  let reqKnown = true
  let reqLowerBound = false
  let unallocSum = 0
  let unallocExact = true
  let unavailableUnallocSum = 0
  let excessSum = 0
  let excessLowerBound = false
  let allExclusive = true

  for (const c of classes) {
    if (c.sharing !== 'exclusive') {
      allExclusive = false
    }
    if (c.allocatable.certainty === 'unknown' || c.allocatable.value === null) {
      allocKnown = false
    } else {
      allocSum += c.allocatable.value
      if (c.allocatable.certainty !== 'exact') allocLowerBound = true
    }
    if (c.requested.certainty === 'unknown' || c.requested.value === null) {
      reqKnown = false
    } else {
      reqSum += c.requested.value
      if (c.requested.certainty !== 'exact') reqLowerBound = true
    }
    if (c.unallocated.certainty === 'exact' && c.unallocated.value !== null) {
      unallocSum += c.unallocated.value
      if (c.unavailableUnallocated && c.unavailableUnallocated > 0) {
        unavailableUnallocSum += c.unavailableUnallocated
      }
    } else {
      unallocExact = false
    }
    if (
      c.excessRequested &&
      c.excessRequested.certainty !== 'unknown' &&
      c.excessRequested.value !== null &&
      c.excessRequested.value > 0
    ) {
      excessSum += c.excessRequested.value
      if (c.excessRequested.certainty !== 'exact') excessLowerBound = true
    }
  }
  if (!unallocExact && excessSum > 0) {
    excessLowerBound = true
  }

  return {
    allocatable: allocKnown ? allocSum : null,
    allocLowerBound,
    requested: reqKnown ? reqSum : null,
    reqLowerBound,
    // Use server-computed per-node unallocated totals so an over-requested
    // faulted node never erases genuinely unallocated GPUs on healthy nodes
    // and cordoned/NotReady nodes never inflate schedulable headroom.
    unallocated: unallocExact ? unallocSum : null,
    unavailableUnallocated: unallocExact ? unavailableUnallocSum : 0,
    excessRequested: excessSum,
    excessLowerBound,
    allExclusive,
  }
}

function describeClassBar({
  row,
  displayUnitLabel,
  nodesDenied,
  podsPartialOrDenied,
  podsCoverageText,
  knownZeroAllocatable,
  hasBar,
  clampedOccupied,
  clampedUnavailable,
  unalloc,
  fragmentedMaxNode,
  allocDisplay,
  reqDisplay,
  excessAboveAllocatable,
  excessLowerBound,
}: {
  row: AcceleratorClass
  displayUnitLabel: string
  nodesDenied: boolean
  podsPartialOrDenied: boolean
  podsCoverageText: string
  knownZeroAllocatable: boolean
  hasBar: boolean
  clampedOccupied: number | null
  clampedUnavailable: number
  unalloc: number | null
  fragmentedMaxNode: number | null
  allocDisplay: string
  reqDisplay: string
  excessAboveAllocatable: number
  excessLowerBound: boolean
}): string {
  if (row.sharing === 'dra') {
    return 'DRA supply counts advertised devices in published DRA ResourceSlices (claim eligibility depends on device taints and tolerations). DRA allocation is tracked via ResourceClaims rather than Pod extended resource requests.'
  }
  if (nodesDenied) {
    return 'Node supply is unknown because list nodes is denied.'
  }
  if (podsPartialOrDenied) {
    if (excessAboveAllocatable > 0) {
      return `Per-node occupancy unavailable (Pod requests coverage is ${podsCoverageText}); at least ${excessAboveAllocatable.toLocaleString()} bound ${displayUnitLabel} exceed their nodes' current allocatable.`
    }
    return `Occupancy unavailable: Pod requests coverage is ${podsCoverageText}.`
  }
  if (knownZeroAllocatable) {
    if (excessAboveAllocatable > 0) {
      return `0 allocatable ${displayUnitLabel}; ${excessLowerBound ? 'at least ' : ''}${excessAboveAllocatable.toLocaleString()} requested by bound Pods above current node allocatable.`
    }
    return `0 allocatable ${displayUnitLabel}.`
  }
  if (!hasBar) {
    return 'Per-node occupancy unavailable with current cluster coverage.'
  }
  const base =
    clampedUnavailable > 0
      ? `${clampedOccupied?.toLocaleString()} occupied, ${clampedUnavailable.toLocaleString()} on cordoned/NotReady nodes, ${(unalloc ?? 0).toLocaleString()} free of ${allocDisplay} allocatable ${displayUnitLabel}`
      : `${clampedOccupied?.toLocaleString()} occupied of ${allocDisplay} allocatable ${displayUnitLabel}`
  const requestSuffix =
    excessAboveAllocatable > 0
      ? `; ${excessAboveAllocatable.toLocaleString()} more requested beyond what their nodes currently advertise (${reqDisplay} requested total).`
      : ` (${reqDisplay} requested across bound Pods).`
  const maxBlockSuffix =
    fragmentedMaxNode !== null
      ? ` Most free on any single node: ${fragmentedMaxNode.toLocaleString()}.`
      : ''
  return `${base}${requestSuffix}${maxBlockSuffix}`
}

function ClassAllocationRow({
  row,
  tone,
  nodesDenied,
  podsPartialOrDenied,
  podsCoverageText,
  attentionLowerBound,
  onClick,
}: {
  row: AcceleratorClass
  tone: 'whole' | 'other'
  nodesDenied: boolean
  podsPartialOrDenied: boolean
  podsCoverageText: string
  attentionLowerBound: boolean
  onClick: () => void
}) {
  const alloc = row.allocatable.certainty !== 'unknown' ? row.allocatable.value : null
  const req = row.requested.certainty !== 'unknown' ? row.requested.value : null
  const unalloc = row.unallocated.certainty !== 'unknown' ? row.unallocated.value : null
  const unavailableUnalloc = row.unavailableUnallocated ?? 0
  // Derive bar occupancy strictly from per-node unallocated counts minus idle
  // units on cordoned/NotReady nodes so an over-requested faulted sibling node
  // never hides healthy headroom and an idle cordoned node renders 0 / N (0% bar).
  const occupied =
    alloc !== null && unalloc !== null
      ? Math.max(0, alloc - unalloc - unavailableUnalloc)
      : null
  const clampedOccupied =
    alloc !== null && occupied !== null ? Math.min(alloc, Math.max(0, occupied)) : null
  const clampedUnavailable =
    alloc !== null && alloc > 0 && clampedOccupied !== null && unavailableUnalloc > 0
      ? Math.min(alloc - clampedOccupied, Math.max(0, unavailableUnalloc))
      : 0
  const pct =
    alloc !== null && alloc > 0 && clampedOccupied !== null
      ? (clampedOccupied / alloc) * 100
      : 0
  const unavailablePct =
    alloc !== null && alloc > 0 && clampedUnavailable > 0
      ? (clampedUnavailable / alloc) * 100
      : 0
  const hasBar = alloc !== null && alloc > 0 && clampedOccupied !== null
  const fragmentedMaxNode =
    row.unallocated.certainty === 'exact' &&
    unalloc !== null &&
    row.nodes.value !== null &&
    row.nodes.value > 1 &&
    row.maxNodeUnallocated !== undefined &&
    row.maxNodeUnallocated > 0 &&
    row.maxNodeUnallocated < unalloc
      ? row.maxNodeUnallocated
      : null
  const knownZeroAllocatable = alloc === 0 && row.allocatable.certainty === 'exact'
  const excessAboveAllocatable =
    row.excessRequested &&
    row.excessRequested.certainty !== 'unknown' &&
    row.excessRequested.value !== null &&
    row.excessRequested.value > 0
      ? row.excessRequested.value
      : 0
  const excessLowerBound =
    excessAboveAllocatable > 0 && row.excessRequested?.certainty !== 'exact'
  const unitLabelFor = (n: number | null | undefined) =>
    row.unit === 'gpu' && row.sharing !== 'exclusive'
      ? n === 1
        ? 'GPU unit'
        : 'GPU units'
      : row.unitLabel
  const displayUnitLabel = unitLabelFor(alloc)
  const notAllocUnitLabel = unitLabelFor(row.notAllocatable)

  const reqDisplay =
    req === null
      ? '—'
      : `${row.requested.certainty !== 'exact' ? '≥' : ''}${req.toLocaleString()}`
  const verifiedOccupancy =
    (hasBar && clampedOccupied !== null) || (knownZeroAllocatable && req !== null)
  const numeratorDisplay =
    excessAboveAllocatable > 0 && clampedOccupied !== null
      ? clampedOccupied.toLocaleString()
      : knownZeroAllocatable && req !== null
        ? '0'
        : reqDisplay
  const allocDisplay =
    alloc === null
      ? '—'
      : `${row.allocatable.certainty !== 'exact' ? '≥' : ''}${alloc.toLocaleString()}`

  const nodesVal = row.nodes.certainty !== 'unknown' ? row.nodes.value : null
  const nodesText =
    nodesVal === null
      ? '—'
      : `${row.nodes.certainty !== 'exact' ? '≥' : ''}${nodesVal.toLocaleString()} ${nodesVal === 1 ? 'node' : 'nodes'}`

  const barTitle = describeClassBar({
    row,
    displayUnitLabel,
    nodesDenied,
    podsPartialOrDenied,
    podsCoverageText,
    knownZeroAllocatable,
    hasBar,
    clampedOccupied,
    clampedUnavailable,
    unalloc,
    fragmentedMaxNode,
    allocDisplay,
    reqDisplay,
    excessAboveAllocatable,
    excessLowerBound,
  })

  const hasStatusBadges =
    excessAboveAllocatable > 0 ||
    fragmentedMaxNode !== null ||
    (row.unavailableUnallocated !== undefined && row.unavailableUnallocated > 0) ||
    (row.notAllocatable !== undefined && row.notAllocatable > 0) ||
    (row.taintedCount !== undefined && row.taintedCount > 0) ||
    Boolean(row.poolIncomplete) ||
    Boolean(row.poolDuplicate) ||
    row.attentionCount > 0

  return (
    <button
      type="button"
      onClick={onClick}
      className="group flex w-full min-w-0 flex-col gap-1.5 rounded-md px-2.5 py-2 text-left transition-colors hover:bg-theme-hover"
    >
      {/* Fixed 3-column grid keeps every class bar track at the exact same pixel
          width so equal occupancy percentages render as equal bar lengths. Uses
          the Overview container width so narrow panes / drawers stack cleanly. */}
      <div className="grid w-full min-w-0 grid-cols-1 gap-2 @[720px]/gpus:grid-cols-[minmax(180px,1fr)_minmax(170px,1.4fr)_240px] @[720px]/gpus:items-center @[720px]/gpus:gap-4">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-1.5">
            <Tooltip content={`Resource key: ${row.resourceKey}`} wrapperClassName="min-w-0">
              <span className="truncate text-sm font-medium text-theme-text-primary group-hover:text-accent">
                {row.product}
              </span>
            </Tooltip>
            {row.sharing !== 'exclusive' && (
              <SharingBadge
                sharing={row.sharing}
                sharingFactor={row.sharingFactor}
                migProfile={row.migProfile}
              />
            )}
          </div>
          <div className="mt-0.5 flex min-w-0 items-center gap-1.5 text-[11px] text-theme-text-tertiary">
            <span className="min-w-0 truncate font-mono">{row.resourceKey}</span>
            {row.sharing !== 'dra' && row.nodes.value === 1 && row.singleNodeName && !nodesDenied && (
              <Tooltip
                content={`Single-node class on ${row.singleNodeName} — click to open Node`}
                wrapperClassName="min-w-0"
              >
                <span className="truncate">· {row.singleNodeName}</span>
              </Tooltip>
            )}
          </div>
        </div>

        {/* Fixed 100%-of-allocatable track — never rescales for overflow demand so
            identical occupancy ratios always have identical bar lengths. Unknown
            occupancy uses a dashed track with no meter role so it never mimics 0%. */}
        <Tooltip content={barTitle} wrapperClassName="w-full min-w-0">
          <div className="w-full min-w-0">
            {hasBar && alloc !== null && clampedOccupied !== null ? (
              <div
                className="flex h-2.5 w-full overflow-hidden rounded-full bg-theme-elevated ring-1 ring-inset ring-theme-border-subtle"
                role="meter"
                aria-label={`${row.product} allocation`}
                aria-valuemin={0}
                aria-valuemax={alloc}
                aria-valuenow={clampedOccupied}
                aria-valuetext={
                  clampedUnavailable > 0 || fragmentedMaxNode !== null
                    ? `${clampedOccupied.toLocaleString()} occupied${
                        clampedUnavailable > 0
                          ? `, ${clampedUnavailable.toLocaleString()} on cordoned/NotReady nodes`
                          : ''
                      }, ${(unalloc ?? 0).toLocaleString()} free of ${alloc.toLocaleString()} allocatable ${displayUnitLabel}${
                        fragmentedMaxNode !== null
                          ? ` (up to ${fragmentedMaxNode.toLocaleString()} per node)`
                          : ''
                      }`
                    : undefined
                }
              >
                {clampedOccupied > 0 && (
                  <div
                    data-segment="occupied"
                    className={
                      tone === 'whole'
                        ? 'h-full shrink-0 bg-accent transition-[width] motion-reduce:transition-none'
                        : 'h-full shrink-0 bg-theme-text-tertiary/65 transition-[width] motion-reduce:transition-none'
                    }
                    style={{ width: `${pct}%` }}
                  />
                )}
                {clampedUnavailable > 0 && (
                  <div
                    data-segment="unavailable"
                    aria-hidden="true"
                    className="h-full shrink-0 bg-amber-500/20 text-amber-500/55 transition-[width] motion-reduce:transition-none"
                    style={{
                      width: `${unavailablePct}%`,
                      backgroundImage:
                        'repeating-linear-gradient(135deg, transparent 0 2px, currentColor 2px 3px)',
                    }}
                  />
                )}
              </div>
            ) : knownZeroAllocatable ? (
              <div
                aria-label={`${row.product}: 0 allocatable`}
                className="h-2.5 w-full rounded-full bg-theme-elevated ring-1 ring-inset ring-theme-border-subtle"
              />
            ) : (
              <div
                aria-label={`${row.product} allocation unavailable`}
                className="h-2.5 w-full rounded-full border border-dashed border-theme-border bg-transparent"
              />
            )}
          </div>
        </Tooltip>

        <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-2 gap-y-1 @[720px]/gpus:flex-nowrap @[720px]/gpus:justify-end">
          <span className="inline-flex min-w-0 flex-wrap items-baseline gap-1 font-mono text-xs tabular-nums text-theme-text-primary">
            {verifiedOccupancy ? (
              <>
                <span className="font-semibold">{numeratorDisplay}</span>
                <span className="text-theme-text-tertiary">/</span>
                <span>{allocDisplay}</span>
                <span className="font-sans text-[11px] text-theme-text-tertiary">
                  {displayUnitLabel}
                </span>
              </>
            ) : req !== null && alloc !== null ? (
              <>
                <span className="font-semibold">{reqDisplay}</span>
                <span className="font-sans text-[11px] text-theme-text-tertiary">req ·</span>
                <span>{allocDisplay}</span>
                <span className="font-sans text-[11px] text-theme-text-tertiary">
                  {`alloc ${displayUnitLabel}`}
                </span>
              </>
            ) : req !== null ? (
              <>
                <span className="font-semibold">{reqDisplay}</span>
                <span className="font-sans text-[11px] text-theme-text-tertiary">
                  {`req ${displayUnitLabel}`}
                </span>
              </>
            ) : alloc !== null ? (
              <>
                <span>{allocDisplay}</span>
                <span className="font-sans text-[11px] text-theme-text-tertiary">
                  {row.sharing === 'dra'
                    ? `adv ${displayUnitLabel}`
                    : `alloc ${displayUnitLabel}`}
                </span>
              </>
            ) : (
              <span>—</span>
            )}
            {(row.allocatable.certainty !== 'exact' || row.requested.certainty !== 'exact') && (
              <CertaintyGlyph
                certainty={
                  row.allocatable.certainty === 'unknown' || row.requested.certainty === 'unknown'
                    ? 'unknown'
                    : 'lower_bound'
                }
                title={barTitle}
              />
            )}
          </span>

          <span className="shrink-0 text-right text-xs tabular-nums text-theme-text-tertiary @[720px]/gpus:min-w-[54px]">
            {nodesText}
          </span>
        </div>
      </div>

      {hasStatusBadges && (
        <div className="flex flex-wrap items-center gap-1.5">
          {excessAboveAllocatable > 0 && (
            <Tooltip content={`${excessLowerBound ? 'At least ' : ''}${excessAboveAllocatable.toLocaleString()} bound ${displayUnitLabel} requested beyond what their nodes currently advertise (${reqDisplay} requested total).`}>
              <span>
                <Badge severity="warning" size="sm">
                  {excessLowerBound ? '≥' : ''}
                  {excessAboveAllocatable.toLocaleString()} above node allocatable
                </Badge>
              </span>
            </Tooltip>
          )}

          {fragmentedMaxNode !== null && (
            <Tooltip
              content={`Free ${displayUnitLabel} are split across nodes; the most free on any single Ready, schedulable node is ${fragmentedMaxNode.toLocaleString()}. Placement still depends on taints and selectors.`}
            >
              <span>
                <Badge tone="note" size="sm">
                  up to {fragmentedMaxNode.toLocaleString()} free/node
                </Badge>
              </span>
            </Tooltip>
          )}

          {row.unavailableUnallocated && row.unavailableUnallocated > 0 ? (
            <Tooltip content="Unrequested units on cordoned, NotReady, or unknown-readiness nodes; excluded from schedulable unallocated headroom.">
              <span>
                <Badge severity="warning" size="sm">
                  {row.unavailableUnallocated.toLocaleString()} cordoned/NotReady
                </Badge>
              </span>
            </Tooltip>
          ) : null}

          {row.taintedCount && row.taintedCount > 0 ? (
            row.unquantified ? (
              <Tooltip
                content={
                  row.unit === 'mig_slice'
                    ? 'Advertised dynamic DRA MIG placements carrying NoSchedule or NoExecute device taints (dynamic placements can overlap on one physical GPU, so total allocatable MIG slices stays unknown). Claims with matching tolerations may still schedule.'
                    : 'Advertised dynamic DRA partition placements carrying NoSchedule or NoExecute device taints (dynamic placements can overlap on one physical GPU, so total allocatable devices stays unknown). Claims with matching tolerations may still schedule.'
                }
              >
                <span>
                  <Badge tone="note" size="sm">
                    {row.taintedCount} tainted advertised {row.taintedCount === 1 ? 'placement' : 'placements'}
                  </Badge>
                </span>
              </Tooltip>
            ) : (
              <Tooltip content="Advertised DRA devices carrying NoSchedule or NoExecute device taints. Claims with matching tolerations may still schedule.">
                <span>
                  <Badge tone="note" size="sm">
                    {row.taintedCount} with blocking slice {row.taintedCount === 1 ? 'taint' : 'taints'}
                  </Badge>
                </span>
              </Tooltip>
            )
          ) : null}

          {row.notAllocatable && row.notAllocatable > 0 ? (
            <Tooltip content="Node capacity minus allocatable for this class. May reflect device-plugin reserve, unready plugin, or reconfiguration — not by itself a hardware fault.">
              <span>
                <Badge tone="note" size="sm">
                  {row.notAllocatable} {notAllocUnitLabel} not allocatable
                </Badge>
              </span>
            </Tooltip>
          ) : null}

          {row.poolDuplicate ? (
            <Tooltip content="DRA pool declares duplicate device names in its winning generation — Kubernetes rejects allocation from that pool until the duplicate names are resolved.">
              <span>
                <Badge severity="warning" size="sm">
                  Duplicate device names
                </Badge>
              </span>
            </Tooltip>
          ) : row.poolIncomplete ? (
            <Tooltip content="DRA pool publication is incomplete — Kubernetes withholds allocation from that pool until all ResourceSlices in the pool publish.">
              <span>
                <Badge tone="note" size="sm">
                  Pool publishing
                </Badge>
              </span>
            </Tooltip>
          ) : null}

          {row.attentionCount > 0 ? (
            attentionLowerBound ? (
              <Tooltip content="At least this many GPU issues observed for this class; cluster visibility is partial.">
                <span>
                  <Badge severity="warning" size="sm">
                    <span className="inline-flex items-center gap-1">
                      <AlertTriangle className="h-3 w-3" />
                      <span>
                        ≥{row.attentionCount} {row.attentionCount === 1 ? 'issue' : 'issues'}
                      </span>
                    </span>
                  </Badge>
                </span>
              </Tooltip>
            ) : (
              <Badge severity="warning" size="sm">
                <span className="inline-flex items-center gap-1">
                  <AlertTriangle className="h-3 w-3" />
                  <span>
                    {row.attentionCount} {row.attentionCount === 1 ? 'issue' : 'issues'}
                  </span>
                </span>
              </Badge>
            )
          ) : null}
        </div>
      )}
    </button>
  )
}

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

  const affected = row.affectedCount ?? 1
  let resourceKey: string | undefined
  let requestedPerPod: number | undefined
  let isMultiPod = false

  if (affected > 1) {
    if (
      row.perPodRequestedGpus === undefined ||
      row.perPodRequestedGpus <= 1 ||
      !row.requestedByKey ||
      row.requestedByKey.length !== 1
    ) {
      return null
    }
    resourceKey = row.requestedByKey[0].resourceKey
    requestedPerPod = row.perPodRequestedGpus
    isMultiPod = true
  } else if (row.requestedByKey && row.requestedByKey.length > 0) {
    if (row.requestedByKey.length !== 1) return null
    resourceKey = row.requestedByKey[0].resourceKey
    requestedPerPod = row.requestedByKey[0].quantity
  } else if (row.requestedGpus !== undefined && row.requestedGpus > 1) {
    requestedPerPod = row.requestedGpus
  } else {
    return null
  }

  if (requestedPerPod <= 1) return null

  const matching = resourceKey
    ? classes.filter((c) => c.resourceKey === resourceKey)
    : classes.filter((c) => c.family === 'gpu' && c.unit === 'gpu')

  if (matching.length === 0) return null
  if (!resourceKey && new Set(matching.map((c) => c.resourceKey)).size !== 1) {
    return null
  }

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

function stackComponentTone(s: GPUStackComponent): StatusTone {
  if (s.desired === 0) return 'neutral'
  return s.ready >= s.desired ? 'healthy' : 'degraded'
}

function GPUStackStrip({
  stack,
  coverage,
  onInspect,
  standalone = false,
}: {
  stack?: GPUStackComponent[]
  coverage?: WorkspaceKindCoverage
  onInspect: (resource: SelectedResource) => void
  standalone?: boolean
}) {
  if (stack === undefined && !coverage) return null

  const state = coverage?.state
  const label = <span className="shrink-0 font-medium text-theme-text-tertiary">GPU software</span>
  const containerClass = standalone
    ? 'flex flex-wrap items-center gap-x-3 gap-y-1 rounded-xl border border-theme-border bg-theme-surface px-4 py-2 text-xs text-theme-text-tertiary shadow-theme-sm'
    : 'flex flex-wrap items-center gap-x-3 gap-y-1 border-t border-theme-border-subtle px-4 py-2 text-xs text-theme-text-tertiary'

  if (state === 'denied') {
    return (
      <div className={containerClass}>
        {label}
        <span>unavailable (list DaemonSets denied)</span>
      </div>
    )
  }

  if (state && state !== 'full' && state !== 'partial') {
    return (
      <div className={containerClass}>
        {label}
        <span>{coverageLabel(coverage) || state}</span>
      </div>
    )
  }

  if (!Array.isArray(stack)) {
    return null
  }

  if (stack.length === 0) {
    return (
      <div className={containerClass}>
        {label}
        {state === 'partial' ? (
          <span>none recognized in readable namespaces</span>
        ) : (
          <Tooltip content="No recognized NVIDIA, AMD, AWS Neuron, or Intel Gaudi DaemonSets found. The node image or cloud provider may manage them.">
            <span className="cursor-help">none recognized</span>
          </Tooltip>
        )}
      </div>
    )
  }

  return (
    <div className={containerClass}>
      {label}
      {stack.map((s) => {
        const ds = s.daemonSets.find((d) => !d.readOnly) ?? s.daemonSets[0]
        const inspectable = Boolean(ds && !ds.readOnly)
        const degraded = s.ready < s.desired
        const dsList = s.daemonSets.map((d) => `${d.namespace}/${d.name}`).join(', ')
        const tip = `${s.label}: ${s.ready.toLocaleString()} of ${s.desired.toLocaleString()} Pods ready${
          dsList ? ` · ${dsList}` : ''
        }${ds && ds.readOnly ? ' (get DaemonSet permission required to inspect)' : ''}`
        const content = (
          <>
            <StatusDot tone={stackComponentTone(s)} size="sm" />
            <span>{s.label}</span>
            {degraded && (
              <span className="tabular-nums">
                {s.ready}/{s.desired}
              </span>
            )}
          </>
        )
        return (
          <Tooltip key={s.key} content={tip}>
            {inspectable && ds ? (
              <button
                type="button"
                onClick={() =>
                  onInspect({
                    kind: 'DaemonSet',
                    group: 'apps',
                    namespace: ds.namespace,
                    name: ds.name,
                  })
                }
                className={`inline-flex items-center gap-1.5 transition-colors hover:underline ${
                  degraded
                    ? 'font-medium text-amber-700 dark:text-amber-300'
                    : 'text-theme-text-secondary hover:text-theme-text-primary'
                }`}
              >
                {content}
              </button>
            ) : (
              <span
                className={`inline-flex items-center gap-1.5 ${
                  degraded
                    ? 'font-medium text-amber-700 dark:text-amber-300'
                    : 'text-theme-text-secondary'
                }`}
              >
                {content}
              </span>
            )}
          </Tooltip>
        )
      })}
      {state === 'partial' && (
        <CertaintyGlyph
          certainty="lower_bound"
          title={`DaemonSet visibility is limited (${coverageLabel(coverage)}); some GPU software components may be hidden.`}
        />
      )}
    </div>
  )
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
      <div className="truncate text-xs font-medium text-theme-text-primary group-hover:text-accent">
        {title}
      </div>
      <div className="truncate text-[11px] text-theme-text-tertiary">{subtitle}</div>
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
            <span className="inline-flex shrink-0 items-center gap-1 text-[11px] tabular-nums text-theme-text-tertiary">
              <Clock className="h-3 w-3" aria-hidden="true" />
              <span>{holdAge}</span>
            </span>
          </Tooltip>
        )}
      </div>
    </button>
  )
}

export function GPUOverview({
  data,
  dataUpdatedAt,
  isRefetchError,
  refetchError,
  namespaces,
  onInspect,
  inspected,
}: GPUOverviewProps) {
  const [holderView, setHolderView] = useState<HolderView>('workload')
  const [classesExpanded, setClassesExpanded] = useState(false)
  const [attentionExpanded, setAttentionExpanded] = useState(false)
  const location = useLocation()
  const navigate = useWorkspaceNavigate()
  const routerNavigate = useNavigate()
  const navCustomization = useNavCustomization()
  const capacityDisabled = useIsFeatureDisabled('capacity')
  const settingsAvailable = !navCustomization.embedded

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

  const openNamespaceWorkloads = (ns: string) => {
    navigate(gpusWorkloadsPath(undefined, ns))
  }

  const nodesState = data.coverage.nodes?.state
  const nodesDenied = nodesState === 'denied'
  const nodesUnreadable =
    nodesState !== undefined && nodesState !== 'full' && nodesState !== 'partial'
  const nodesIncomplete =
    nodesState !== undefined && nodesState !== 'full'
  const canOpenCapacity = !nodesDenied && !capacityDisabled
  const capacityDemandPath = data.capacityDemandAccessible ? '/capacity/demand' : '/capacity'
  const podsIncomplete =
    data.coverage.pods?.state !== undefined && data.coverage.pods.state !== 'full'
  const claimsIncomplete =
    data.coverage.resourceClaims?.state !== undefined &&
    data.coverage.resourceClaims.state !== 'full' &&
    data.coverage.resourceClaims.state !== 'notInstalled'
  const slicesIncomplete =
    data.coverage.resourceSlices?.state !== undefined &&
    data.coverage.resourceSlices.state !== 'full' &&
    data.coverage.resourceSlices.state !== 'notInstalled'
  const podsCoverageText = coverageLabel(data.coverage.pods)
  const kueueCoverageText = coverageLabel(data.coverage.kueueWorkloads)

  const gpuClasses = data.classes.filter((c) => c.family === 'gpu')
  const otherAcceleratorClasses = data.classes.filter((c) => c.family === 'other_accelerator')
  const exclusiveGpuClasses = gpuClasses.filter(
    (c) => c.unit === 'gpu' && c.sharing === 'exclusive',
  )
  const unconfirmedGpuClasses = gpuClasses.filter(
    (c) => c.unit === 'gpu' && c.sharing === 'unknown',
  )
  // Never mix confirmed exclusive whole GPUs with unconfirmed-sharing */gpu
  // units in one total, and never sum unconfirmed-sharing classes across
  // distinct scheduler resource keys (e.g. nvidia.com/gpu + amd.com/gpu).
  // When a cluster has only unconfirmed */gpu classes sharing one resource key,
  // promote them as the primary summary labeled honestly as "GPU units".
  const unconfirmedDistinctKeys = new Set(unconfirmedGpuClasses.map((c) => c.resourceKey)).size
  const primaryGpuClasses =
    exclusiveGpuClasses.length > 0
      ? exclusiveGpuClasses
      : unconfirmedDistinctKeys === 1
        ? unconfirmedGpuClasses
        : []
  const primaryIds = new Set(primaryGpuClasses.map((c) => c.id))
  const ownUnitClasses = [
    ...gpuClasses.filter((c) => !primaryIds.has(c.id)),
    ...otherAcceleratorClasses,
  ]

  const primarySummary = summarizePrimaryGPUs(primaryGpuClasses)
  const workloadScopeLabel =
    namespaces.length > 0 ? namespaces.join(', ') : 'all namespaces'

  const openClassRow = (row: AcceleratorClass) => {
    // Route DRA classes directly to Devices — even on a single Node or when
    // list Nodes is unreadable — so operators see readable ResourceSlice rows and
    // blocking-taint status directly instead of an empty Workloads fallback.
    if (row.sharing === 'dra') {
      navigate(gpusDevicesPath(row.id))
      return
    }
    if (row.nodes.value === 1 && row.singleNodeName && !nodesUnreadable) {
      onInspect({ kind: 'Node', group: '', namespace: '', name: row.singleNodeName })
      return
    }
    // When Nodes are unreadable (denied, uncached, syncing, or error) and a
    // fallback class comes solely from pending Pods (zero observed bound Nodes),
    // route to all-readable-namespaces Workloads for that class via local
    // ?scope=all without mutating the user's global Namespace Picker.
    if (nodesUnreadable && (row.nodes.value === null || row.nodes.value === 0)) {
      navigate(gpusWorkloadsPath(row.id, undefined, namespaces.length > 0))
      return
    }
    navigate(gpusDevicesPath(row.id))
  }

  const pendingPods = data.waiting.unscheduledGpuPods
  const pendingReqs = data.waiting.unscheduledGpuRequests
  const kueueAwaiting = data.waiting.kueueAwaitingWorkloads
  const kueueInstalled =
    data.coverage.kueueWorkloads?.state !== undefined &&
    data.coverage.kueueWorkloads.state !== 'notInstalled' &&
    data.coverage.kueueWorkloads.state !== 'syncing'
  const hasPendingPods = pendingPods.value !== null && pendingPods.value > 0
  const hasPendingReqs = pendingReqs.value !== null && pendingReqs.value > 0
  const pendingUnknown = pendingPods.certainty === 'unknown'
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
    if (row.affectedCount !== undefined && row.affectedCount > 1) {
      metaItems.push({
        key: 'pods',
        node: <span>{row.affectedCount} pods</span>,
      })
    }
    if (row.requestedByKey && row.requestedByKey.length > 0) {
      metaItems.push({
        key: 'req-by-key',
        node: (
          <span className="font-medium text-theme-text-secondary">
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
    } else if (row.requestedGpus !== undefined && row.requestedGpus > 0) {
      metaItems.push({
        key: 'req-gpus',
        node: (
          <span className="font-medium text-theme-text-secondary">
            {row.requestedGpus.toLocaleString()}{' '}
            {row.requestedGpus === 1 ? 'GPU request' : 'GPU requests'}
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
      <div
        key={`${row.id}/${row.group ?? ''}/${row.kind}/${row.namespace ?? ''}/${row.name}`}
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
            <span className="truncate text-sm font-medium text-theme-text-primary group-hover:text-accent">
              {row.name}
            </span>
            {row.namespace && (
              <span className="text-xs text-theme-text-tertiary">{row.namespace}</span>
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

          {metaItems.length > 0 && (
            <div className="mt-1 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[11px] tabular-nums text-theme-text-tertiary">
              {metaItems.map((item, idx) => (
                <Fragment key={item.key}>
                  {idx > 0 && <span aria-hidden="true">·</span>}
                  {item.node}
                </Fragment>
              ))}
            </div>
          )}

          {fragmentationNote && (
            <p className="mt-1 text-[11px] font-medium text-amber-700 dark:text-amber-300">
              {fragmentationNote}
            </p>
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
    )
  }

  const holders: GPUOverviewHolders | undefined = data.holders
  const activeWorkloadHolders: GPUHolderRow[] = holders?.byWorkload ?? []
  const activeNamespaceHolders: GPUNamespaceHolderRow[] = holders?.byNamespace ?? []
  const maxWorkloadGPUs = activeWorkloadHolders.reduce((m, r) => Math.max(m, r.gpus), 0)
  const maxNamespaceGPUs = activeNamespaceHolders.reduce((m, r) => Math.max(m, r.gpus), 0)

  const holdersCoverageReason = [
    podsIncomplete ? `Pod visibility is limited (${podsCoverageText})` : '',
    claimsIncomplete ? 'DRA ResourceClaims coverage is incomplete' : '',
  ]
    .filter(Boolean)
    .join('; ')

  const prometheusStatusNode = data.prometheus ? (
    <div className="flex items-center gap-2">
      <Tooltip
        content={
          data.prometheus.detail ||
          'Radar shows Kubernetes allocation here; live DCGM Exporter GPU utilization is not queried in this view yet.'
        }
      >
        <span className="inline-flex cursor-help items-center gap-1 text-theme-text-tertiary">
          <span>
            Prometheus:{' '}
            <span className="text-theme-text-secondary">
              {data.prometheus.state === 'connected'
                ? 'connected'
                : data.prometheus.state === 'configured_failed'
                  ? 'unreachable'
                  : data.prometheus.state === 'unknown'
                    ? 'unverified'
                    : 'not connected'}
            </span>
          </span>
          <Info className="h-3 w-3" />
        </span>
      </Tooltip>
      {settingsAvailable && data.prometheus.state === 'configured_failed' && (
        <button
          type="button"
          onClick={openMetricsSettings}
          className="font-medium text-accent hover:underline"
        >
          Settings
        </button>
      )}
    </div>
  ) : null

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

  const pendingPartialZero =
    pendingPods.certainty === 'lower_bound' && pendingPods.value === 0

  const pendingReqsByKey = data.waiting.unscheduledRequestsByKey ?? []
  const pendingReqsSummary =
    pendingReqsByKey.length > 0
      ? (() => {
          const prefix = pendingPods.certainty !== 'exact' ? '≥' : ''
          const shown = pendingReqsByKey
            .slice(0, 2)
            .map((r) => `${prefix}${r.quantity.toLocaleString()} ${r.resourceKey}`)
            .join(', ')
          return pendingReqsByKey.length > 2
            ? `${shown} +${pendingReqsByKey.length - 2} more`
            : shown
        })()
      : hasPendingReqs && pendingReqs
        ? `${pendingReqs.certainty !== 'exact' ? '≥' : ''}${pendingReqs.value?.toLocaleString()} ${pendingReqs.value === 1 ? 'GPU request' : 'GPU requests'}`
        : ''

  const pendingDemandBadge = hasPendingPods ? (
    <Tooltip content="Unscheduled, ungated, non-DaemonSet GPU Pods. Requested quantities are grouped by Kubernetes resource key so distinct scheduler units (e.g. nvidia.com/gpu, MIG, amd.com/gpu, Intel) are never combined; Kueue pre-Pod queues live in Capacity.">
      <span className="inline-flex items-center gap-1.5 font-medium tabular-nums text-accent">
        <span className="h-2 w-2 rounded-full bg-accent" />
        <span>
          {pendingPods.certainty !== 'exact' ? '≥' : ''}
          {pendingPods.value?.toLocaleString()}{' '}
          {pendingPods.value === 1 ? 'GPU pod' : 'GPU pods'} pending
        </span>
        {pendingReqsSummary && (
          <span className="text-xs font-normal text-theme-text-tertiary">
            ({pendingReqsSummary})
          </span>
        )}
      </span>
    </Tooltip>
  ) : pendingPartialZero ? (
    <span className="inline-flex items-center gap-1 text-xs text-theme-text-tertiary">
      <span>No pending GPU pods seen</span>
      <CertaintyGlyph
        certainty="lower_bound"
        title="No pending GPU Pods confirmed; Pod, DRA ResourceClaim, or unallocated DRA claim visibility is incomplete."
      />
    </span>
  ) : pendingUnknown ? (
    <span className="inline-flex items-center gap-1 text-xs text-theme-text-tertiary">
      <span>Pending demand unavailable</span>
      <CertaintyGlyph
        certainty="unknown"
        title={`Unscheduled GPU Pod count unavailable (${podsCoverageText || 'limited Pod access'}).`}
      />
    </span>
  ) : null

  const primaryExcessAboveAllocatable = primarySummary.excessRequested
  const primaryExcessLowerBound = primarySummary.excessLowerBound

  return (
    <ScreenBody>
      <div className="@container/gpus min-w-0 space-y-5">
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <div>
          <h1 className="text-lg font-semibold text-theme-text-primary">GPUs</h1>
          <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-theme-text-tertiary">
            <span>
              Supply &amp; Attention:{' '}
              {nodesIncomplete || podsIncomplete || slicesIncomplete || data.attentionLowerBound
                ? 'readable cluster scope'
                : 'whole cluster'}{' '}
              · Holders &amp; Workloads:{' '}
              <span className="text-theme-text-secondary">{workloadScopeLabel}</span>
            </span>
            {data.forcedNamespace && <span>· Pinned to namespace {data.forcedNamespace}</span>}
          </div>
        </div>
        {dataUpdatedAt > 0 && (
          <span className="text-xs text-theme-text-tertiary">
            Updated {formatUpdatedAgo(Date.now() - dataUpdatedAt)}
          </span>
        )}
      </div>

      <RefreshFailedNotice
        queries={[{ isRefetchError, error: refetchError, dataUpdatedAt }]}
      />

      {nodesDenied && (
        <Notice>
          You don&apos;t have access to list Nodes, so cluster GPU supply is unknown. Shown below are
          accelerator requests from Pods you can read.
        </Notice>
      )}

      {!nodesDenied && podsIncomplete && (
        <Notice>
          Pod visibility is limited ({podsCoverageText}), so Requested counts are lower bounds or
          unavailable.
        </Notice>
      )}

      {!nodesDenied && slicesIncomplete && gpuClasses.length > 0 && (
        <Notice>
          DRA ResourceSlices visibility is limited ({coverageLabel(data.coverage.resourceSlices)}),
          so DRA GPU supply may be incomplete.
        </Notice>
      )}

      {gpuClasses.length === 0 && (
        <Notice>
          <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <span>
                GPU demand was detected (
                {data.discoverySources
                  .map((src) => DISCOVERY_SOURCE_LABELS[src] ?? src)
                  .join(', ')}
                ),{' '}
                {data.coverage.nodes?.state && data.coverage.nodes.state !== 'full'
                  ? `but node inventory is ${coverageLabel(data.coverage.nodes) || data.coverage.nodes.state} so allocatable GPU supply cannot be verified.`
                  : slicesIncomplete
                    ? `but no nodes advertise extended GPU resources and DRA ResourceSlices visibility is ${coverageLabel(data.coverage.resourceSlices) || data.coverage.resourceSlices?.state}, so DRA supply cannot be verified.`
                    : data.physicalInventory.total.certainty !== 'exact'
                      ? 'but allocatable GPU supply cannot be verified with current cluster coverage.'
                      : 'but no nodes currently advertise allocatable GPU inventory.'}
              </span>
              {data.classes.length === 0 && pendingDemandBadge}
            </div>
            {data.classes.length === 0 && prometheusStatusNode}
          </div>
        </Notice>
      )}

      {data.classes.length === 0 && (
        <GPUStackStrip
          stack={data.stack}
          coverage={data.coverage.daemonSets}
          onInspect={onInspect}
          standalone
        />
      )}

      {data.classes.length > 0 && (
        <section className="min-w-0 rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm">
          <div className="flex flex-wrap items-center justify-between gap-3 border-b border-theme-border-subtle px-4 py-3">
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5 text-sm">
              {primarySummary.allocatable !== null ? (
                <>
                  <Tooltip
                    content={
                      primarySummary.allExclusive
                        ? 'Confirmed exclusive whole GPUs advertised across readable GPU nodes.'
                        : 'Scheduler-visible GPU units (*/gpu); sharing mode is unconfirmed on one or more nodes.'
                    }
                  >
                    <span className="font-semibold tabular-nums text-theme-text-primary">
                      {primarySummary.allocLowerBound ? '≥' : ''}
                      {primarySummary.allocatable.toLocaleString()}{' '}
                      {primarySummary.allExclusive
                        ? primarySummary.allocatable === 1
                          ? 'whole GPU'
                          : 'whole GPUs'
                        : primarySummary.allocatable === 1
                          ? 'GPU unit'
                          : 'GPU units'}
                    </span>
                  </Tooltip>
                  {primarySummary.requested !== null ? (
                    <>
                      <span className="text-theme-text-tertiary">·</span>
                      <Tooltip
                        content={
                          primaryExcessAboveAllocatable > 0
                            ? `Requested counts come from bound Pod requests, not measured GPU utilization. Includes ${primaryExcessLowerBound ? 'at least ' : ''}${primaryExcessAboveAllocatable.toLocaleString()} requested beyond what their nodes currently advertise.`
                            : 'Requested counts come from bound Pod resource requests, not measured GPU utilization.'
                        }
                      >
                        <span className="inline-flex items-center gap-1.5 tabular-nums text-theme-text-primary">
                          <span className="h-2 w-2 rounded-full bg-accent" />
                          <span>
                            {primarySummary.reqLowerBound ? '≥' : ''}
                            {primarySummary.requested.toLocaleString()} requested
                            {primaryExcessAboveAllocatable > 0 && (
                              <span className="ml-1 text-xs font-normal text-theme-text-tertiary">
                                ({primaryExcessLowerBound ? '≥' : ''}
                                {primaryExcessAboveAllocatable.toLocaleString()} above node allocatable)
                              </span>
                            )}
                          </span>
                        </span>
                      </Tooltip>
                    </>
                  ) : (
                    <>
                      <span className="text-theme-text-tertiary">·</span>
                      <span className="inline-flex items-center gap-1 text-xs text-theme-text-tertiary">
                        <span>requests unavailable</span>
                        <CertaintyGlyph
                          certainty="unknown"
                          title={
                            podsIncomplete
                              ? `Bound Pod request totals unavailable (Pod visibility is ${podsCoverageText}).`
                              : 'Bound Pod request totals unavailable with current cluster coverage.'
                          }
                        />
                      </span>
                    </>
                  )}
                  {primarySummary.unallocated !== null ? (
                    <>
                      <span className="text-theme-text-tertiary">·</span>
                      <Tooltip content="Advertised allocatable GPUs minus bound requests on Ready, schedulable nodes. Free GPUs may be spread across nodes (largest single-node block may be smaller), and placement still depends on taints and selectors.">
                        <span className="inline-flex items-center gap-1.5 tabular-nums text-theme-text-secondary">
                          <span className="h-2 w-2 rounded-full bg-theme-border" />
                          <span>{primarySummary.unallocated.toLocaleString()} unallocated</span>
                        </span>
                      </Tooltip>
                      {primarySummary.unavailableUnallocated > 0 && (
                        <>
                          <span className="text-theme-text-tertiary">·</span>
                          <Tooltip content="Unrequested GPUs on cordoned or NotReady nodes; excluded from schedulable unallocated headroom.">
                            <span className="inline-flex items-center gap-1.5 text-xs tabular-nums text-theme-text-tertiary">
                              <span
                                aria-hidden="true"
                                className="h-2 w-2 rounded-full bg-amber-500/30 ring-1 ring-inset ring-amber-500/60"
                              />
                              <span>
                                {primarySummary.unavailableUnallocated.toLocaleString()} on
                                cordoned/NotReady nodes
                              </span>
                            </span>
                          </Tooltip>
                        </>
                      )}
                    </>
                  ) : primarySummary.requested !== null ? (
                    <>
                      <span className="text-theme-text-tertiary">·</span>
                      <span className="inline-flex items-center gap-1 text-xs text-theme-text-tertiary">
                        <span>unallocated unavailable</span>
                        <CertaintyGlyph
                          certainty="unknown"
                          title={
                            podsIncomplete
                              ? `Unallocated count unavailable because Pod visibility is limited (${podsCoverageText}).`
                              : 'Unallocated count unavailable with current cluster coverage.'
                          }
                        />
                      </span>
                    </>
                  ) : null}
                </>
              ) : (
                <span className="font-semibold text-theme-text-primary">
                  Accelerator inventory
                </span>
              )}

              {pendingDemandBadge && (
                <>
                  <span className="text-theme-text-tertiary">·</span>
                  {pendingDemandBadge}
                </>
              )}
            </div>

            <div className="flex items-center gap-2">
              {data.attentionTotal > 0 && (
                <button
                  type="button"
                  onClick={() => {
                    const el = document.getElementById('gpu-needs-attention')
                    el?.scrollIntoView({
                      behavior: prefersReducedMotion() ? 'auto' : 'smooth',
                      block: 'nearest',
                    })
                    el?.focus({ preventScroll: true })
                  }}
                  className="inline-flex items-center"
                >
                  <Badge severity={hasCriticalAttention ? 'error' : 'warning'} size="sm">
                    <span className="inline-flex items-center gap-1">
                      <AlertTriangle className="h-3 w-3" />
                      <span>
                        {data.attentionLowerBound ? '≥' : ''}
                        {data.attentionTotal} {data.attentionTotal === 1 ? 'issue' : 'issues'}
                      </span>
                    </span>
                  </Badge>
                </button>
              )}
              <Tooltip
                content={
                  nodesIncomplete
                    ? 'Supply covers readable cluster nodes. Requested counts are from bound Pod requests, not measured GPU utilization. Click any class to inspect its devices.'
                    : 'Supply is cluster-wide. Requested counts are from bound Pod requests, not measured GPU utilization. Click any class to inspect its devices.'
                }
              >
                <span className="inline-flex cursor-help items-center gap-1 text-xs text-theme-text-tertiary hover:text-theme-text-secondary">
                  <span>Kubernetes allocation</span>
                  <Info className="h-3.5 w-3.5" />
                </span>
              </Tooltip>
            </div>
          </div>

          <div className="divide-y divide-theme-border-subtle/50 px-2 py-1.5">
            {(() => {
              const CLASS_PREVIEW_LIMIT = 6
              const totalClassCount = primaryGpuClasses.length + ownUnitClasses.length
              const canExpandClasses = totalClassCount > CLASS_PREVIEW_LIMIT
              const previewPrimary = primaryGpuClasses.slice(0, CLASS_PREVIEW_LIMIT)
              const extraPrimary = primaryGpuClasses.slice(CLASS_PREVIEW_LIMIT)
              const remainingSlots = Math.max(0, CLASS_PREVIEW_LIMIT - previewPrimary.length)
              const previewOwn = ownUnitClasses.slice(0, remainingSlots)
              const extraOwn = ownUnitClasses.slice(remainingSlots)
              const showSeparateHeader =
                primaryGpuClasses.length > 0 && primarySummary.allocatable !== null
              const separateHeader = (
                <div className="flex items-center gap-1.5 px-2.5 pb-1 text-[11px] font-medium uppercase tracking-wide text-theme-text-tertiary">
                  <span>Separate units · excluded from headline</span>
                  <Tooltip content="MIG slices, shared virtual GPUs, DRA devices, unconfirmed-sharing classes alongside exclusive GPUs, and non-GPU accelerators (Neuron, TPU, Gaudi) stay in their own units and never feed whole-GPU totals.">
                    <span className="inline-flex cursor-help items-center">
                      <Info className="h-3 w-3" />
                    </span>
                  </Tooltip>
                </div>
              )
              const renderClassRow = (row: AcceleratorClass, tone: 'whole' | 'other') => (
                <ClassAllocationRow
                  key={row.id}
                  row={row}
                  tone={tone}
                  nodesDenied={nodesDenied}
                  podsPartialOrDenied={podsIncomplete}
                  podsCoverageText={podsCoverageText}
                  attentionLowerBound={data.attentionLowerBound}
                  onClick={() => openClassRow(row)}
                />
              )
              return (
                <>
                  {previewPrimary.map((row) => renderClassRow(row, 'whole'))}
                  {previewOwn.length > 0 && (
                    <div className={previewPrimary.length > 0 ? 'pt-2 pb-1' : 'py-1'}>
                      {showSeparateHeader && separateHeader}
                      {previewOwn.map((row) => renderClassRow(row, 'other'))}
                    </div>
                  )}
                  {canExpandClasses && (
                    <div className="pt-1">
                      <div className="px-2.5 py-1.5">
                        <button
                          type="button"
                          aria-expanded={classesExpanded}
                          aria-controls="gpu-classes-more"
                          onClick={() => setClassesExpanded((v) => !v)}
                          className="inline-flex items-center gap-1.5 text-xs font-medium text-accent hover:underline"
                        >
                          <CollapseChevron open={classesExpanded} className="h-3.5 w-3.5" />
                          <span>
                            {classesExpanded
                              ? `Show top ${CLASS_PREVIEW_LIMIT}`
                              : `Show all ${totalClassCount} accelerator classes (${totalClassCount - CLASS_PREVIEW_LIMIT} more)`}
                          </span>
                        </button>
                      </div>
                      <Collapse open={classesExpanded} id="gpu-classes-more" mountLazily>
                        <div className="divide-y divide-theme-border-subtle/50">
                          {extraPrimary.map((row) => renderClassRow(row, 'whole'))}
                          {extraOwn.length > 0 && (
                            <div className={previewOwn.length === 0 && primaryGpuClasses.length > 0 ? 'pt-2 pb-1' : ''}>
                              {previewOwn.length === 0 && showSeparateHeader && separateHeader}
                              {extraOwn.map((row) => renderClassRow(row, 'other'))}
                            </div>
                          )}
                        </div>
                      </Collapse>
                    </div>
                  )}
                </>
              )
            })()}
          </div>

          <GPUStackStrip
            stack={data.stack}
            coverage={data.coverage.daemonSets}
            onInspect={onInspect}
          />

          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-theme-border-subtle px-4 py-2 text-xs text-theme-text-tertiary">
            <PhysicalInventorySummary inventory={data.physicalInventory} />
            {prometheusStatusNode}
          </div>
        </section>
      )}

      <div className="grid grid-cols-1 items-start gap-4 @[900px]/gpus:grid-cols-2">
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
              {canOpenCapacity && (kueueInstalled || hasKueueAwaiting || hasPendingPods || hasPendingReqs) ? (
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
        </section>

        <section className="@container/holders flex min-w-0 flex-col rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b border-theme-border-subtle px-4 py-2.5">
            <div>
              <div className="flex items-center gap-2">
                <h2 className="text-sm font-semibold text-theme-text-primary">Who holds GPUs</h2>
                {holders?.lowerBound && (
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
            {!holders ? (
              <div className="px-2.5 py-5 text-xs text-theme-text-tertiary">
                Bound Pod holder summary unavailable.
              </div>
            ) : holderView === 'workload' ? (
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
                if (!holders) return 'Bound Pod requests'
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
      </div>
      </div>
    </ScreenBody>
  )
}
