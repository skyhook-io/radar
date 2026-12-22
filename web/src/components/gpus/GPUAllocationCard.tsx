import { useState, type ReactNode } from 'react'
import { AlertTriangle, Info } from 'lucide-react'
import {
  Badge,
  CertaintyGlyph,
  Collapse,
  CollapseChevron,
  StatusDot,
  Tooltip,
  TruncatedText,
  pluralNoun,
  type StatusTone,
} from '@skyhook-io/k8s-ui'
import { prefersReducedMotion } from '@skyhook-io/k8s-ui/utils/animation'
import type {
  AcceleratorClass,
  GPUAdvisoriesResponse,
  GPUAdvisoryClassSplit,
  GPUStackComponent,
  GPUWorkspaceResponse,
} from '../../api/gpus'
import type { SelectedResource } from '../../types'
import { coverageLabel, type WorkspaceKindCoverage } from '../workspace/coverage'
import { PhysicalInventorySummary, SharingBadge, formatUnitNoun } from './shared'
import {
  advisoryAllMissingDCGM,
  advisoryLastKnownNote,
  advisoryRuleSentence,
  advisoryWindowLabel,
  formatClassSplit,
  formatComputeQuietCount,
  formatNotJudgedReasons,
} from './advisory'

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
  advisorySplit,
  advisoryLastKnown,
  onClick,
}: {
  row: AcceleratorClass
  tone: 'whole' | 'other'
  nodesDenied: boolean
  podsPartialOrDenied: boolean
  podsCoverageText: string
  attentionLowerBound: boolean
  advisorySplit?: GPUAdvisoryClassSplit
  advisoryLastKnown?: string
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
      : formatUnitNoun(row.unitLabel, n)
  const displayUnitLabel = unitLabelFor(alloc)
  const reqUnitLabel = unitLabelFor(req)
  const excessUnitLabel = unitLabelFor(excessAboveAllocatable)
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
            <TruncatedText
              text={row.product}
              className="text-sm font-medium text-theme-text-primary group-hover:text-accent"
            />
            {row.sharing !== 'exclusive' && (
              <SharingBadge
                sharing={row.sharing}
                sharingFactor={row.sharingFactor}
                migProfile={row.migProfile}
              />
            )}
          </div>
          <div className="mt-0.5 flex min-w-0 items-center gap-1.5 text-[11px] text-theme-text-tertiary">
            <TruncatedText text={row.resourceKey} className="min-w-0 font-mono" />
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
          <span className="inline-flex min-w-0 flex-wrap items-baseline gap-1 font-mono text-xs tabular-nums text-theme-text-primary @[720px]/gpus:justify-end">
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
                  {`req ${reqUnitLabel}`}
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

      {advisorySplit && <AdvisorySplitLine split={advisorySplit} lastKnown={advisoryLastKnown} />}

      {hasStatusBadges && (
        <div className="flex flex-wrap items-center gap-1.5">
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

          {excessAboveAllocatable > 0 && (
            <Tooltip content={`${excessLowerBound ? 'At least ' : ''}${excessAboveAllocatable.toLocaleString()} bound ${excessUnitLabel} requested beyond what their nodes currently advertise (${reqDisplay} requested total).`}>
              <span>
                <Badge severity="warning" size="sm">
                  {excessLowerBound ? '≥' : ''}
                  {excessAboveAllocatable.toLocaleString()} above node allocatable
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

          {row.poolDuplicate ? (
            <Tooltip content="DRA pool declares duplicate device names in its winning generation — Kubernetes rejects allocation from that pool until the duplicate names are resolved.">
              <span>
                <Badge severity="warning" size="sm">
                  Duplicate device names
                </Badge>
              </span>
            </Tooltip>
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

          {!row.poolDuplicate && row.poolIncomplete ? (
            <Tooltip content="DRA pool publication is incomplete — Kubernetes withholds allocation from that pool until all ResourceSlices in the pool publish.">
              <span>
                <Badge tone="note" size="sm">
                  Pool publishing
                </Badge>
              </span>
            </Tooltip>
          ) : null}
        </div>
      )}
    </button>
  )
}

function stackComponentTone(s: GPUStackComponent): StatusTone {
  if (s.desired === 0) return 'neutral'
  return s.ready >= s.desired ? 'healthy' : 'degraded'
}

export function GPUStackStrip({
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
        const tip = `${s.label}: ${s.ready.toLocaleString()} of ${s.desired.toLocaleString()} ${pluralNoun(s.desired, 'Pod')} ready${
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

// The advisory and the ledger are polled apart; a split is shown only as a
// breakdown of the Requested on its row, never beside a different total, and
// suppressed when cluster-wide unavailability or zero-DCGM prevents judging
// anything (the Allocation card note or Prometheus footer already explains it).
function matchingSplit(advisory: GPUAdvisoriesResponse | undefined, row: AcceleratorClass): GPUAdvisoryClassSplit | undefined {
  if (!advisory) return undefined
  if ((advisory.status === 'prometheus_unavailable' || advisory.status === 'pod_cache_scoped') && advisory.coverage.judged === 0) {
    return undefined
  }
  if (advisoryAllMissingDCGM(advisory)) return undefined
  const split = advisory.classes.find((c) => c.classId === row.id)
  return split && split.requested === row.requested.value ? split : undefined
}

// Requested stays the class's total; the advisory only says what its GPUs did.
function AdvisorySplitLine({ split, lastKnown }: { split: GPUAdvisoryClassSplit; lastKnown?: string }) {
  const reasons = formatNotJudgedReasons(split.notJudgedByReason)
  return (
    <span data-advisory-split={split.classId} className="inline-flex flex-wrap items-center gap-1 text-[11px] tabular-nums text-theme-text-secondary">
      <span>{formatClassSplit(split)}</span>
      {reasons && <span className="text-theme-text-tertiary">({reasons})</span>}
      {lastKnown && <span data-advisory-last-known className="text-theme-text-tertiary">· {lastKnown}</span>}
    </span>
  )
}

function AdvisoryNote({ advisory, nodesDenied }: { advisory: GPUAdvisoriesResponse; nodesDenied: boolean }) {
  const noNodes = advisory.classSplit === 'needs_node_access'
  const judgedAny = advisory.coverage.judged > 0 || advisory.computeQuietGpus > 0
  if (advisory.status === 'prometheus_unavailable' && !judgedAny) return null
  if (advisory.status === 'pod_cache_scoped') {
    if (!noNodes && advisory.classes.length === 0) return null
    return (
      <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 border-t border-theme-border-subtle px-4 py-2 text-[11px] text-theme-text-tertiary">
        <span>GPU activity is not judged while Radar watches specific namespaces only.</span>
      </div>
    )
  }
  if (advisoryAllMissingDCGM(advisory)) {
    return (
      <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 border-t border-theme-border-subtle px-4 py-2 text-[11px] text-theme-text-tertiary">
        <span>GPU activity split needs DCGM Exporter metrics.</span>
      </div>
    )
  }
  if (!noNodes && advisory.classes.length === 0) return null
  const lastKnown = advisoryLastKnownNote(advisory)
  return (
    <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 border-t border-theme-border-subtle px-4 py-2 text-[11px] text-theme-text-tertiary">
      {noNodes && (
        <span className="text-theme-text-secondary">
          {(advisory.status === 'available' || lastKnown) && judgedAny &&
            `${formatComputeQuietCount(advisory.computeQuietGpus, advisory.lowerBound)} compute-quiet for ${advisoryWindowLabel(advisory)}${lastKnown ? ` (${lastKnown})` : ''}. `}
          {nodesDenied
            ? 'Splitting Requested by GPU activity needs permission to list Nodes.'
            : 'Splitting Requested by GPU activity needs the Node list, and Radar has not read the Node list yet.'}
        </span>
      )}
      <span>{advisoryRuleSentence(advisory)}.</span>
    </div>
  )
}

export interface GPUAllocationCardProps {
  data: GPUWorkspaceResponse
  pendingDemandBadge: ReactNode
  prometheusStatusNode: ReactNode
  onOpenClassRow: (row: AcceleratorClass) => void
  onInspect: (resource: SelectedResource) => void
  /** The fleet efficiency advisory; absent while it is off or this Radar predates it. */
  advisory?: GPUAdvisoriesResponse
}

export function GPUAllocationCard({
  data,
  pendingDemandBadge,
  prometheusStatusNode,
  onOpenClassRow,
  onInspect,
  advisory,
}: GPUAllocationCardProps) {
  const [classesExpanded, setClassesExpanded] = useState(false)

  const nodesState = data.coverage.nodes?.state
  const nodesDenied = nodesState === 'denied'
  const nodesIncomplete = nodesState !== undefined && nodesState !== 'full'
  const podsIncomplete =
    data.coverage.pods?.state !== undefined && data.coverage.pods.state !== 'full'
  const podsCoverageText = coverageLabel(data.coverage.pods)
  const hasCriticalAttention = data.attention.some((a) => a.severity === 'critical')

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
  const primaryExcessAboveAllocatable = primarySummary.excessRequested
  const primaryExcessLowerBound = primarySummary.excessLowerBound

  return (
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
                <span className="inline-flex items-center gap-x-3">
                  <span aria-hidden="true" className="text-theme-text-tertiary">·</span>
                  <Tooltip
                    content={
                      primaryExcessAboveAllocatable > 0
                        ? `Requested counts come from bound Pod requests, not measured GPU utilization. Includes ${primaryExcessLowerBound ? 'at least ' : ''}${primaryExcessAboveAllocatable.toLocaleString()} requested beyond what their nodes currently advertise.`
                        : 'Requested counts come from bound Pod resource requests, not measured GPU utilization.'
                    }
                  >
                    <span className="inline-flex items-center gap-1.5 tabular-nums text-theme-text-primary">
                      <span className="h-2 w-2 shrink-0 rounded-full bg-accent" />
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
                </span>
              ) : (
                <span className="inline-flex items-center gap-x-3">
                  <span aria-hidden="true" className="text-theme-text-tertiary">·</span>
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
                </span>
              )}
              {primarySummary.unallocated !== null ? (
                <>
                  <span className="inline-flex items-center gap-x-3">
                    <span aria-hidden="true" className="text-theme-text-tertiary">·</span>
                    <Tooltip content="Advertised allocatable GPUs minus bound requests on Ready, schedulable nodes. Free GPUs may be spread across nodes (largest single-node block may be smaller), and placement still depends on taints and selectors.">
                      <span className="inline-flex items-center gap-1.5 tabular-nums text-theme-text-secondary">
                        <span className="h-2 w-2 shrink-0 rounded-full bg-theme-border" />
                        <span>{primarySummary.unallocated.toLocaleString()} unallocated</span>
                      </span>
                    </Tooltip>
                  </span>
                  {primarySummary.unavailableUnallocated > 0 && (
                    <span className="inline-flex items-center gap-x-3">
                      <span aria-hidden="true" className="text-theme-text-tertiary">·</span>
                      <Tooltip content="Unrequested GPUs on cordoned or NotReady nodes; excluded from schedulable unallocated headroom.">
                        <span className="inline-flex items-center gap-1.5 text-xs tabular-nums text-theme-text-tertiary">
                          <span
                            aria-hidden="true"
                            className="h-2 w-2 shrink-0 rounded-full bg-amber-500/30 ring-1 ring-inset ring-amber-500/60"
                          />
                          <span>
                            {primarySummary.unavailableUnallocated.toLocaleString()} on
                            cordoned/NotReady nodes
                          </span>
                        </span>
                      </Tooltip>
                    </span>
                  )}
                </>
              ) : primarySummary.requested !== null ? (
                <span className="inline-flex items-center gap-x-3">
                  <span aria-hidden="true" className="text-theme-text-tertiary">·</span>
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
                </span>
              ) : null}
            </>
          ) : (
            <span className="font-semibold text-theme-text-primary">
              Accelerator inventory
            </span>
          )}

          {pendingDemandBadge && (
            <span className="inline-flex items-center gap-x-3">
              <span aria-hidden="true" className="text-theme-text-tertiary">·</span>
              {pendingDemandBadge}
            </span>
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
              advisorySplit={matchingSplit(advisory, row)}
              advisoryLastKnown={advisory && advisoryLastKnownNote(advisory)}
              onClick={() => onOpenClassRow(row)}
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

      {advisory && <AdvisoryNote advisory={advisory} nodesDenied={nodesDenied} />}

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
  )
}
