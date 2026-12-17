import { useState } from 'react'
import { Info } from 'lucide-react'
import {
  Badge,
  CertaintyGlyph,
  Collapse,
  CollapseChevron,
  StatusDot,
  Tooltip,
  formatUpdatedAgo,
} from '@skyhook-io/k8s-ui'
import { PodUIDSetupHint, STATE_TITLES } from '@skyhook-io/k8s-ui/components/resources/GPUTelemetryStrip'
import type { GPUAdvisoriesResponse, GPUAdvisoryRow } from '../../api/gpus'
import {
  advisoryLastKnownNote,
  advisoryReasonLabel,
  advisoryRowPath,
  advisoryRuleSentence,
  advisorySetupHints,
  advisoryWindowLabel,
  efficiencyLane,
  formatComputeQuietCount,
} from './advisory'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'

const PREVIEW_ROWS = 5

// Rounded down, so a firing p95 never reads as the cutoff the rule excludes.
function formatPercent(value: number): string {
  return `${value < 10 ? Math.floor(value * 10) / 10 : Math.floor(value)}%`
}

/**
 * The Efficiency group under Needs attention: GPUs the advisory found
 * compute-quiet, folded per workload. Info-styled and below the issues, so it
 * never reads as a failure or pushes a real issue down.
 */
export function GPUEfficiencyGroup({ advisory }: { advisory: GPUAdvisoriesResponse | undefined }) {
  const [expanded, setExpanded] = useState(false)
  const navigate = useWorkspaceNavigate()
  const lane = efficiencyLane(advisory)
  if (!advisory || lane === 'hidden') return null

  const window = advisoryWindowLabel(advisory)
  const rule = `${advisoryRuleSentence(advisory)}. Only a GPU used by one Pod alone, with readings for the whole window, is judged.`
  const hints = advisorySetupHints(advisory)
  const lastKnown = advisoryLastKnownNote(advisory)
  const lb = advisory.lowerBound ? '≥' : ''
  const preview = advisory.rows.slice(0, PREVIEW_ROWS)
  const extra = advisory.rows.slice(PREVIEW_ROWS)

  const renderRow = (row: GPUAdvisoryRow) => {
    const firing = row.gpus.filter((g) => g.fire)
    const p95s = firing.map((g) => g.p95Percent).filter((v): v is number => v != null)
    const active = row.gpus.filter((g) => g.reason === 'activity_above_threshold').length
    const reasons = [...new Set(row.gpus.filter((g) => !g.fire && g.reason !== 'activity_above_threshold').map((g) => advisoryReasonLabel(g.reason)))]
    return (
      <button
        key={row.workloadId}
        type="button"
        data-advisory-row={row.workloadId}
        onClick={() => navigate(advisoryRowPath(row))}
        className="group flex w-full items-start gap-1.5 px-4 py-2 text-left transition-colors hover:bg-theme-hover"
      >
        <StatusDot tone="neutral" className="mt-1.5 shrink-0" />
        <span className="min-w-0 flex-1">
          <span className="flex flex-wrap items-center gap-1.5">
            <span className="shrink-0 rounded bg-theme-elevated px-1.5 py-0.5 text-[10px] font-medium text-theme-text-tertiary">
              {row.workload.kind}
            </span>
            <span className="truncate text-sm font-medium text-theme-text-primary group-hover:text-accent">
              {row.workload.name}
            </span>
            {row.workload.namespace && (
              <span className="text-xs text-theme-text-tertiary">{row.workload.namespace}</span>
            )}
          </span>
          <span className="mt-1 flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[11px] tabular-nums text-theme-text-tertiary">
            {row.computeQuietGpus > 0 && (
              <Badge severity="info" size="sm">
                {formatComputeQuietCount(row.computeQuietGpus, advisory.lowerBound)} compute-quiet {window}
              </Badge>
            )}
            {[
              p95s.length > 0 && `p95 up to ${formatPercent(Math.max(...p95s))}`,
              active > 0 && `${active} active`,
              reasons.length > 0 && `not judged: ${reasons.join(', ')}`,
            ]
              .filter(Boolean)
              .map((part, i) => (
                <span key={i}>{i > 0 && '· '}{part}</span>
              ))}
          </span>
        </span>
        <span className="mt-0.5 shrink-0 text-xs font-medium text-theme-text-tertiary group-hover:text-accent">Metrics</span>
      </button>
    )
  }

  return (
    <div data-efficiency-group={lane} className="border-t border-theme-border-subtle">
      <div className="flex items-center justify-between gap-2 px-4 pt-2.5 pb-1">
        <div className="flex items-center gap-2">
          <h3 className="text-[11px] font-semibold uppercase tracking-wider text-theme-text-tertiary">Efficiency</h3>
          {advisory.computeQuietGpus > 0 && (
            <Badge severity="info" size="sm">
              {lb}
              {advisory.computeQuietGpus}
            </Badge>
          )}
          {advisory.mode === 'validation' && (
            <Badge severity="neutral" size="sm">Validation</Badge>
          )}
        </div>
        <Tooltip content={rule}>
          <span tabIndex={0} role="note" aria-label={rule} className="inline-flex cursor-help items-center gap-1 text-[11px] text-theme-text-tertiary hover:text-theme-text-secondary">
            <span>Compute-quiet {window}</span>
            <Info className="h-3 w-3" />
          </span>
        </Tooltip>
      </div>

      {lane === 'scoped' ? (
        <p className="px-4 pb-3 text-xs text-theme-text-tertiary">
          Radar watches Pods in some namespaces only, so it cannot prove a GPU is unshared. GPU activity is not judged.
        </p>
      ) : lane === 'unconnected' ? (
        <p className="px-4 pb-3 text-xs text-theme-text-tertiary">
          {STATE_TITLES.prometheus_unavailable}. GPU activity is not judged.
        </p>
      ) : (
        <>
          {lastKnown && (
            <p data-advisory-last-known className="px-4 pb-2 text-xs text-theme-text-tertiary">
              {lastKnown}
            </p>
          )}
          {(hints.podUID || hints.noDCGM) && (
            <div className="space-y-2 px-4 pb-2">
              {hints.noDCGM && (
                <p role="note" className="rounded-lg border border-theme-border bg-theme-surface px-3 py-2 text-xs font-medium text-theme-text-primary">
                  {STATE_TITLES.no_dcgm_series}
                </p>
              )}
              {hints.podUID && <PodUIDSetupHint />}
            </div>
          )}
          {preview.length === 0 && advisory.coverage.judged > 0 && advisory.computeQuietGpus === 0 && !hints.podUID && !hints.noDCGM && (
            <p className="px-4 pb-1 text-xs text-theme-text-secondary">
              No GPUs compute-quiet for {window}.
            </p>
          )}
          {preview.length > 0 && (
            <div className="divide-y divide-theme-border-subtle/60">
              {preview.map(renderRow)}
              {extra.length > 0 && (
                <>
                  <div className="px-4 py-2">
                    <button
                      type="button"
                      aria-expanded={expanded}
                      aria-controls="gpu-efficiency-more"
                      onClick={() => setExpanded((v) => !v)}
                      className="inline-flex items-center gap-1.5 text-xs font-medium text-accent hover:underline"
                    >
                      <CollapseChevron open={expanded} className="h-3.5 w-3.5" />
                      <span>
                        {expanded
                          ? `Show top ${PREVIEW_ROWS}`
                          : advisory.rowsTotal > advisory.rows.length
                            ? `Show top ${advisory.rows.length} of ${advisory.rowsTotal.toLocaleString()} workloads`
                            : `Show all ${advisory.rows.length} workloads`}
                      </span>
                    </button>
                  </div>
                  <Collapse open={expanded} id="gpu-efficiency-more" mountLazily>
                    <div className="divide-y divide-theme-border-subtle/60">{extra.map(renderRow)}</div>
                  </Collapse>
                </>
              )}
            </div>
          )}
          <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 px-4 py-2 text-[11px] tabular-nums text-theme-text-tertiary">
            {advisory.coverage.total != null ? (
              <span>
                Judged {lb}
                {advisory.coverage.judged} of {lb}
                {advisory.coverage.total} GPUs
              </span>
            ) : (
              <span>
                Judged {lb}
                {advisory.coverage.judged} GPUs
              </span>
            )}
            {advisory.lowerBound && (
              <CertaintyGlyph certainty="lower_bound" title="Pod visibility is partial, so every count is at least its value." />
            )}
            {advisory.coverage.oldestEvaluatedAt != null && (
              <span>· oldest reading {formatUpdatedAgo(Date.now() - advisory.coverage.oldestEvaluatedAt * 1000)}</span>
            )}
            {advisory.rowsTotal > advisory.rows.length && (
              <span>· {(advisory.rowsTotal - advisory.rows.length).toLocaleString()} more workloads not listed</span>
            )}
          </div>
        </>
      )}
    </div>
  )
}
