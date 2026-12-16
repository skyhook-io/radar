import { useId, useMemo, useState, type RefObject } from "react";
import {
  boundedCountLabel,
  CertaintyGlyph,
  Collapse,
  CollapseChevron,
  disclosurePanelId,
  formatRelativeAgeTime,
  resourceCoverageNotice,
  resourceNarrowedNotice,
  StatusDot,
  TruncatedText,
  WithTooltip,
  type CapacityCertainty,
  type CapacityKueueAdmissionOverview,
  type CapacityKueueAdmissionWorkload,
  type CapacityKueueAdmittedPendingWorkload,
  type CapacityKueueReasonBucket,
  type CapacityQuantityObservation,
  type CapacityResourceIdentity,
  type ResourceReadCoverage,
  type StatusTone,
} from "@skyhook-io/k8s-ui";
import {
  kueueAdmissionStateHint,
  kueueAdmissionStateLabel,
  kueueAdmissionStatePresentation,
} from "@skyhook-io/k8s-ui/components/resources/resource-utils-kueue";
import { Badge } from "@skyhook-io/k8s-ui/components/ui/Badge";
import {
  isWholeOrMigGpuKey,
  isGpuResourceKey,
} from "@skyhook-io/k8s-ui/utils/extended-resources";
import { parseQuantityToNumber } from "@skyhook-io/k8s-ui/utils/format";
import type { SelectedResource } from "../../types";
import { Notice } from "../workspace/layout";
import { ROW_HOVER, TABLE_HEAD, TABLE_WRAP, TBODY, TD, TH } from "../workspace/table";
import {
  formatQuantity,
  identityToSelectedResource,
  InlineEmpty,
  quantityText,
  SectionCard,
  sortedResourceEntries,
} from "./shared";

const DEFAULT_VISIBLE_REASONS = 6;

/**
 * Cluster-wide certainty for Kueue Workload counts on Capacity.
 * Capacity is cluster-wide, so ANY narrowing (user access, namespace pin, or
 * Radar collection scope) or partial status makes cluster totals a lower bound.
 */
export function kueueCoverageCertainty(
  coverage?: ResourceReadCoverage,
): CapacityCertainty {
  if (!coverage) return "unknown";
  if (
    coverage.status === "complete" &&
    coverage.scope.type === "all_namespaces" &&
    (!coverage.narrowedBy || coverage.narrowedBy.length === 0)
  ) {
    return "exact";
  }
  return "lower_bound";
}

export function kueueCoverageSummary(
  coverage?: ResourceReadCoverage,
  error?: { error: string },
): string {
  if (error) return error.error;
  if (!coverage) return "Kueue Workloads were not observed";
  if (kueueCoverageCertainty(coverage) === "exact") {
    return "All cluster namespaces observed for Kueue Workloads";
  }
  const parts = [
    resourceCoverageNotice(coverage, "Workloads"),
    resourceNarrowedNotice(coverage),
    coverage.narrowedBy?.includes("user_access")
      ? "Scoped to namespaces your identity can list Workloads in."
      : undefined,
    coverage.narrowedBy?.includes("namespace_pin")
      ? "Radar is pinned to one namespace (--namespace-scope)."
      : undefined,
  ].filter(Boolean);
  return parts.join(" ") || "Lower-bound count across observed namespaces.";
}

/**
 * Formats GPU resource keys in explicit resource-key units (e.g. "8 GPUs",
 * "32 MIG 3g.40gb", "4 amd.com/gpu") so distinct accelerator types are never
 * silently combined. Returns null when no GPU keys exist in the observation.
 */
export function formatKueueGpuResources(
  observation?: CapacityQuantityObservation,
): string | null {
  if (!observation) return null;
  const entries = sortedResourceEntries(observation.resources).filter(([key]) =>
    isGpuResourceKey(key),
  );
  if (entries.length === 0) return null;
  return entries
    .map(([key, raw]) => {
      const n = parseQuantityToNumber(raw);
      const qty = Number.isFinite(n) && n > 0 ? n.toLocaleString() : raw;
      if (key === "nvidia.com/gpu") {
        return `${qty} ${n === 1 ? "GPU" : "GPUs"}`;
      }
      if (key.startsWith("nvidia.com/mig-")) {
        return `${qty} MIG ${key.slice("nvidia.com/mig-".length)}`;
      }
      if (isWholeOrMigGpuKey(key)) {
        return `${qty} ${key}`;
      }
      return `${formatQuantity(key, raw)} ${key}`;
    })
    .join(" · ");
}

/**
 * Cell text for Declared / Reserved GPU columns: leads with GPU resource-key
 * units when present, otherwise shows compact non-GPU requests (CPU · memory)
 * so non-GPU Kueue queues remain legible rather than blank.
 */
export function formatKueueResourceDemand(
  observation?: CapacityQuantityObservation,
): { text: string; isGpu: boolean } | null {
  if (!observation) return null;
  const gpu = formatKueueGpuResources(observation);
  if (gpu) return { text: gpu, isGpu: true };
  const fallback = quantityText(observation, { max: 2 });
  if (fallback) return { text: fallback, isGpu: false };
  return null;
}

function attentionToStatusTone(attention: string, stale?: boolean): StatusTone {
  if (stale) return "unknown";
  switch (attention) {
    case "action_needed":
      return "alert";
    case "waiting":
      return "degraded";
    case "unknown":
      return "unknown";
    case "paused":
      return "neutral";
    case "none":
      return "healthy";
    default:
      return "neutral";
  }
}

function unresolvedQueuesNotice(
  overview: CapacityKueueAdmissionOverview,
): string | undefined {
  if (overview.localQueuesError) {
    return `LocalQueues could not be read (${overview.localQueuesError.error}); ClusterQueue links are shown only where a Workload already reports a reservation.`;
  }
  const set = overview.submissionUnresolved;
  if (!set) return undefined;
  const names = set.names ?? [];
  const where =
    set.extent === "all"
      ? "any namespace where Workloads were read"
      : names.length > 0 && names.length <= 3 && names.length === set.count
        ? names.join(", ")
        : "some namespaces";
  return `LocalQueues were not read in ${where}, so unreserved Workloads there cannot be mapped to a ClusterQueue.`;
}

function primaryFact(workload: CapacityKueueAdmissionWorkload) {
  const adm = workload.admission;
  if (adm.inactive && adm.inactive.code === adm.state) return adm.inactive;
  if (adm.blocker && adm.blocker.code === adm.state) return adm.blocker;
  if (adm.disruption && adm.disruption.code === adm.state) return adm.disruption;
  return adm.blocker ?? adm.inactive ?? adm.disruption;
}

function ResourceLinkButton({
  identity,
  label,
  onOpenResource,
}: {
  identity: CapacityResourceIdentity;
  label?: string;
  onOpenResource: (resource: SelectedResource) => void;
}) {
  return (
    <button
      type="button"
      onClick={() => onOpenResource(identityToSelectedResource(identity))}
      className="font-mono text-xs font-medium text-accent-text hover:underline text-left break-all"
    >
      {label ?? identity.ref.name}
    </button>
  );
}

/**
 * Returns true when a LocalQueue reference was disproved to exist — either via
 * Kueue's own `local_queue_missing` classification (when the queue is not
 * observed in Radar's inventory) or because LocalQueues in that namespace were
 * read completely and the queue was absent (so neither `uid` nor `apiVersion`
 * was populated). Observed LocalQueue identity always beats a stale
 * `local_queue_missing` verdict while Kueue finishes reconciling.
 */
function isLocalQueueConfirmedMissing(
  queue: CapacityResourceIdentity,
  overview: CapacityKueueAdmissionOverview,
  state?: string,
): boolean {
  if (queue.ref.kind !== "LocalQueue") return false;
  if (queue.uid || queue.apiVersion) return false;
  if (state === "local_queue_missing") return true;
  if (overview.localQueuesError) return false;
  const unresolved = overview.submissionUnresolved;
  if (unresolved) {
    if (unresolved.extent === "all") return false;
    const ns = queue.ref.namespace;
    if (!ns) return false;
    if (
      unresolved.names?.includes(ns) ||
      unresolved.count === undefined ||
      (unresolved.names?.length ?? 0) < unresolved.count
    ) {
      return false;
    }
  }
  return true;
}

/**
 * Full key-aware resource breakdown for tooltips (preserving explicit GPU
 * resource keys instead of collapsing every GPU key to "gpu N").
 */
function formatKueueAllResources(
  observation?: CapacityQuantityObservation,
  max = 6,
): string | null {
  if (!observation) return null;
  const entries = sortedResourceEntries(observation.resources);
  if (entries.length === 0) return null;
  const shown = entries.slice(0, max).map(([key, raw]) => {
    if (isGpuResourceKey(key)) {
      const n = parseQuantityToNumber(raw);
      const qty = Number.isFinite(n) && n > 0 ? n.toLocaleString() : raw;
      if (key === "nvidia.com/gpu") {
        return `${qty} ${n === 1 ? "GPU" : "GPUs"}`;
      }
      if (key.startsWith("nvidia.com/mig-")) {
        return `${qty} MIG ${key.slice("nvidia.com/mig-".length)}`;
      }
      if (isWholeOrMigGpuKey(key)) {
        return `${qty} ${key}`;
      }
      return `${formatQuantity(key, raw)} ${key}`;
    }
    if (key === "cpu" || key === "memory") return formatQuantity(key, raw);
    return `${formatQuantity(key, raw)} ${key}`;
  });
  if (entries.length > max) shown.push(`+${entries.length - max}`);
  return shown.join(" · ");
}

function DemandCell({
  observation,
  tooltipPrefix = "Total across this reason",
}: {
  observation?: CapacityQuantityObservation;
  tooltipPrefix?: string;
}) {
  const formatted = formatKueueResourceDemand(observation);
  if (!formatted) {
    if (observation && observation.certainty !== "exact") {
      return (
        <span className="inline-flex items-center gap-1 text-xs text-theme-text-tertiary">
          <span>Incomplete</span>
          <CertaintyGlyph
            certainty={observation.certainty}
            title="Resource requests were incomplete or could not be parsed; value is a lower bound."
          />
        </span>
      );
    }
    return <span className="text-xs text-theme-text-tertiary">—</span>;
  }
  const fullText = formatKueueAllResources(observation, 6);
  return (
    <WithTooltip
      tip={
        fullText && formatted.isGpu
          ? `${tooltipPrefix}: ${fullText}`
          : undefined
      }
    >
      <span
        className={
          formatted.isGpu
            ? "inline-flex items-center gap-1 font-mono text-xs font-medium text-theme-text-primary"
            : "inline-flex items-center gap-1 font-mono text-xs text-theme-text-secondary"
        }
      >
        <span>{formatted.text}</span>
        {observation && observation.certainty !== "exact" && (
          <CertaintyGlyph certainty={observation.certainty} />
        )}
      </span>
    </WithTooltip>
  );
}

function ReasonBadge({
  state,
  attention,
  stale,
  title,
}: {
  state: string;
  attention: string;
  stale?: boolean;
  title?: string;
}) {
  const { label, severity } = kueueAdmissionStatePresentation({
    state,
    attention,
    stale,
  });
  const badge = (
    <Badge severity={severity} size="sm">
      {stale ? `${label} (stale)` : label}
    </Badge>
  );
  return title ? <WithTooltip tip={title}>{badge}</WithTooltip> : badge;
}

export function KueueAdmissionCard({
  overview,
  sectionRef,
  onOpenResource,
}: {
  overview: CapacityKueueAdmissionOverview;
  sectionRef?: RefObject<HTMLDivElement | null>;
  onOpenResource: (resource: SelectedResource) => void;
}) {
  const [showAllReasons, setShowAllReasons] = useState(false);
  const [showWorkloads, setShowWorkloads] = useState(false);
  const [showNotWaiting, setShowNotWaiting] = useState(false);
  const [showAdmitted, setShowAdmitted] = useState(false);
  const disclosureBaseId = useId();

  const awaiting = overview.awaiting;
  const rejected = overview.rejected;
  const deactivated = overview.deactivated;
  const admittedPending = overview.admittedWithPendingPods;

  const certainty =
    awaiting?.certainty ?? kueueCoverageCertainty(overview.workloadsCoverage);
  const lowerBound = certainty !== "exact";
  const countLabel = (n: number) => boundedCountLabel(n, lowerBound);

  const notices = useMemo(() => {
    const list: string[] = [];
    const covNotice = resourceCoverageNotice(
      overview.workloadsCoverage,
      "Workloads",
    );
    if (covNotice) list.push(covNotice);
    const narrowedNotice = resourceNarrowedNotice(overview.workloadsCoverage);
    if (narrowedNotice) list.push(narrowedNotice);
    if (
      overview.workloadsCoverage?.status === "complete" &&
      overview.workloadsCoverage.narrowedBy?.includes("user_access")
    ) {
      list.push(
        "Kueue counts cover only the namespaces your identity can list Workloads in; totals are lower bounds.",
      );
    }
    if (
      overview.workloadsCoverage?.status === "complete" &&
      overview.workloadsCoverage.narrowedBy?.includes("namespace_pin")
    ) {
      list.push(
        "Radar is pinned to one namespace (--namespace-scope); Kueue Workloads elsewhere are not read.",
      );
    }
    const unresolved = unresolvedQueuesNotice(overview);
    if (unresolved) list.push(unresolved);
    return list;
  }, [overview]);

  if (overview.workloadsError || !awaiting) {
    return (
      <div ref={sectionRef} className="scroll-mt-4">
        <SectionCard
          title="Kueue admission"
          subtitle="Workloads awaiting admission · separate from Pending pods"
          bodyClassName="px-4 py-3"
        >
          <Notice>
            Kueue Workloads unavailable —{" "}
            {overview.workloadsError?.error ??
              "Workloads could not be observed for this cluster."}{" "}
            Absence of data is not zero.
          </Notice>
        </SectionCard>
      </div>
    );
  }

  const notWaitingCount = (rejected?.count ?? 0) + (deactivated?.count ?? 0);
  const admittedPendingCount = admittedPending?.workloadCount ?? 0;
  const admittedLowerBound = admittedPending
    ? admittedPending.certainty !== "exact"
    : true;
  const admittedCountLabel = (n: number) =>
    boundedCountLabel(n, admittedLowerBound);
  // Only show the clean "all quiet" empty state when Pods AND admitted-Pod
  // joins are exact; when admittedPending is absent or lower_bound, keep the
  // Admitted footer visible so partial/ambiguous/unfollowed joins never read
  // as a definitive zero.
  const allZero =
    awaiting.count === 0 &&
    notWaitingCount === 0 &&
    admittedPending !== undefined &&
    admittedPending.certainty === "exact" &&
    admittedPendingCount === 0;

  const visibleReasons = showAllReasons
    ? awaiting.byReason
    : awaiting.byReason.slice(0, DEFAULT_VISIBLE_REASONS);
  const hiddenReasonCount = awaiting.byReason.length - visibleReasons.length;

  const declaredSummary = formatKueueResourceDemand(awaiting.declaredDemand);
  const reservedSummary = formatKueueResourceDemand(awaiting.reservedQuota);
  const showDeclaredHeader =
    Boolean(declaredSummary) ||
    Boolean(
      awaiting.declaredDemand && awaiting.declaredDemand.certainty !== "exact",
    );
  const showReservedHeader =
    Boolean(reservedSummary) ||
    Boolean(
      awaiting.reservedQuota && awaiting.reservedQuota.certainty !== "exact",
    );

  return (
    <div ref={sectionRef} className="scroll-mt-4">
      <SectionCard
        title="Kueue admission"
        subtitle="Workloads awaiting admission · grouped by Kueue reason · separate from Pending pods"
        actions={
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-theme-text-tertiary">
            <span className="inline-flex items-center gap-1 font-mono text-theme-text-primary">
              <span>
                {awaiting.count === 0 && lowerBound
                  ? "None observed awaiting"
                  : `${countLabel(awaiting.count)} awaiting`}
              </span>
              {lowerBound && (
                <CertaintyGlyph
                  certainty={certainty}
                  title={kueueCoverageSummary(
                    overview.workloadsCoverage,
                    overview.workloadsError,
                  )}
                />
              )}
            </span>
            {showDeclaredHeader && (
              <WithTooltip
                tip={
                  declaredSummary?.isGpu
                    ? `Total declared across awaiting Workloads: ${formatKueueAllResources(awaiting.declaredDemand, 6)}`
                    : undefined
                }
              >
                <span className="inline-flex items-center gap-1">
                  <span>
                    Declared:{" "}
                    {declaredSummary ? (
                      <span className="font-mono text-theme-text-primary">
                        {declaredSummary.text}
                      </span>
                    ) : (
                      <span className="text-theme-text-tertiary">
                        Incomplete
                      </span>
                    )}
                  </span>
                  {awaiting.declaredDemand &&
                    awaiting.declaredDemand.certainty !== "exact" && (
                      <CertaintyGlyph
                        certainty={awaiting.declaredDemand.certainty}
                      />
                    )}
                </span>
              </WithTooltip>
            )}
            {showReservedHeader && (
              <WithTooltip
                tip={
                  reservedSummary?.isGpu
                    ? `Total reserved across awaiting Workloads: ${formatKueueAllResources(awaiting.reservedQuota, 6)}`
                    : undefined
                }
              >
                <span className="inline-flex items-center gap-1">
                  <span>
                    Reserved:{" "}
                    {reservedSummary ? (
                      <span className="font-mono text-theme-text-primary">
                        {reservedSummary.text}
                      </span>
                    ) : (
                      <span className="text-theme-text-tertiary">
                        Incomplete
                      </span>
                    )}
                  </span>
                  {awaiting.reservedQuota &&
                    awaiting.reservedQuota.certainty !== "exact" && (
                      <CertaintyGlyph
                        certainty={awaiting.reservedQuota.certainty}
                      />
                    )}
                </span>
              </WithTooltip>
            )}
          </div>
        }
        bodyClassName="divide-y divide-theme-border-subtle"
      >
        {notices.length > 0 && (
          <div className="space-y-1 px-4 py-2.5">
            {notices.map((msg) => (
              <p key={msg} className="text-xs text-warning-text">
                {msg}
              </p>
            ))}
          </div>
        )}

        {allZero ? (
          <InlineEmpty
            title={
              lowerBound
                ? "No Workloads awaiting admission in observed namespaces"
                : "No Workloads awaiting Kueue admission"
            }
            detail={
              lowerBound
                ? "Additional Workloads may exist in namespaces Radar could not read."
                : "No Workloads are actively awaiting admission, rejected, deactivated, or admitted with Pending Pods."
            }
          />
        ) : (
          <>
            {/* Reason-grouped summary table (≤6 rows by default even at 500 Workloads) */}
            {awaiting.count === 0 ? (
              <div className="px-4 py-3 text-xs text-theme-text-secondary">
                {lowerBound
                  ? "No Workloads are actively awaiting admission in observed namespaces."
                  : "No Workloads are actively awaiting admission."}
              </div>
            ) : (
              <div>
                <div className={TABLE_WRAP}>
                  <table className="w-full border-collapse text-left">
                    <thead className={TABLE_HEAD}>
                      <tr>
                        <th className={TH}>Reason</th>
                        <th className={TH}>Workloads</th>
                        <th className={TH}>Declared demand</th>
                        <th className={TH}>Reserved quota</th>
                        <th className={TH}>Queues</th>
                      </tr>
                    </thead>
                    <tbody className={TBODY}>
                      {visibleReasons.map((bucket) => (
                        <ReasonRow
                          key={`${bucket.state}:${bucket.attention}:${bucket.stale ? "stale" : "fresh"}`}
                          bucket={bucket}
                          overview={overview}
                          lowerBound={lowerBound}
                          onOpenResource={onOpenResource}
                        />
                      ))}
                    </tbody>
                  </table>
                </div>
                {(hiddenReasonCount > 0 ||
                  (showAllReasons &&
                    awaiting.byReason.length > DEFAULT_VISIBLE_REASONS)) && (
                  <div className="border-t border-theme-border-subtle px-4 py-2">
                    <button
                      type="button"
                      aria-expanded={showAllReasons}
                      onClick={() => setShowAllReasons((open) => !open)}
                      className="inline-flex items-center gap-1.5 text-xs font-medium text-accent-text hover:underline"
                    >
                      <CollapseChevron open={showAllReasons} />
                      <span>
                        {showAllReasons
                          ? "Show fewer reasons"
                          : `+${hiddenReasonCount} more ${hiddenReasonCount === 1 ? "reason" : "reasons"}`}
                      </span>
                    </button>
                  </div>
                )}

                {/* Bounded Workload preview disclosure */}
                {awaiting.workloads.length > 0 && (
                  <div className="border-t border-theme-border-subtle px-4 py-2">
                    <button
                      type="button"
                      aria-expanded={showWorkloads}
                      aria-controls={disclosurePanelId(
                        disclosureBaseId,
                        "awaiting-workloads",
                      )}
                      onClick={() => setShowWorkloads((open) => !open)}
                      className="flex w-full flex-wrap items-center justify-between gap-2 text-left"
                    >
                      <span className="flex items-center gap-1.5 text-xs font-medium text-theme-text-secondary hover:text-theme-text-primary">
                        <CollapseChevron open={showWorkloads} />
                        <span>
                          Inspect awaiting Workloads (
                          {awaiting.workloadsMeta.truncated
                            ? `${awaiting.workloadsMeta.returned} of ${countLabel(awaiting.workloadsMeta.total)}`
                            : countLabel(awaiting.workloadsMeta.total)}
                          )
                        </span>
                      </span>
                      <span className="text-[11px] text-theme-text-tertiary">
                        Sorted by namespace and name (not admission order) ·
                        open any ClusterQueue to browse all
                      </span>
                    </button>
                    <Collapse
                      id={disclosurePanelId(
                        disclosureBaseId,
                        "awaiting-workloads",
                      )}
                      open={showWorkloads}
                    >
                      <div className={`mt-2.5 ${TABLE_WRAP}`}>
                        <table className="w-full border-collapse text-left">
                          <thead className={TABLE_HEAD}>
                            <tr>
                              <th className={TH}>Workload</th>
                              <th className={TH}>Queue</th>
                              <th className={TH}>Kueue reason</th>
                              <th className={TH}>Declared / Reserved</th>
                              <th className={TH}>Created</th>
                            </tr>
                          </thead>
                          <tbody className={TBODY}>
                            {awaiting.workloads.map((wl) => (
                              <AwaitingWorkloadRow
                                key={`${wl.workload.ref.namespace}/${wl.workload.ref.name}`}
                                row={wl}
                                overview={overview}
                                onOpenResource={onOpenResource}
                              />
                            ))}
                          </tbody>
                        </table>
                      </div>
                    </Collapse>
                  </div>
                )}
              </div>
            )}

            {/* Collapsible "Not waiting (doesn't add demand)": AdmissionCheck rejected vs Deactivated/on hold */}
            {notWaitingCount > 0 && (
              <div className="px-4 py-2.5">
                <button
                  type="button"
                  aria-expanded={showNotWaiting}
                  aria-controls={disclosurePanelId(
                    disclosureBaseId,
                    "not-waiting",
                  )}
                  onClick={() => setShowNotWaiting((open) => !open)}
                  className="flex w-full flex-wrap items-center justify-between gap-2 text-left"
                >
                  <span className="flex flex-wrap items-center gap-2 text-xs font-medium text-theme-text-primary">
                    <CollapseChevron open={showNotWaiting} />
                    <span>Not waiting (doesn&apos;t add demand)</span>
                    {rejected && rejected.count > 0 && (
                      <Badge severity="alert" size="sm">
                        {countLabel(rejected.count)} AdmissionCheck rejected
                      </Badge>
                    )}
                    {deactivated && deactivated.count > 0 && (
                      <Badge severity="neutral" size="sm">
                        {countLabel(deactivated.count)} deactivated / on hold
                      </Badge>
                    )}
                  </span>
                  <span className="text-[11px] text-theme-text-tertiary">
                    Separated from actively waiting Workloads
                  </span>
                </button>
                <Collapse
                  id={disclosurePanelId(disclosureBaseId, "not-waiting")}
                  open={showNotWaiting}
                >
                  <div className="mt-3 space-y-4">
                    {rejected && rejected.count > 0 && (
                      <div className="space-y-1.5">
                        <div className="flex flex-wrap items-baseline justify-between gap-2">
                          <span className="text-xs font-medium text-theme-text-primary">
                            AdmissionCheck rejected ({countLabel(rejected.count)})
                          </span>
                          <span className="text-[11px] text-theme-text-tertiary">
                            Rejection evidence only — not by itself proof of{" "}
                            <code className="font-mono">spec.active=false</code>{" "}
                            or controller-acknowledged deactivation
                          </span>
                        </div>
                        <SeparatedWorkloadsTable
                          rows={rejected.workloads}
                          meta={rejected.workloadsMeta}
                          overview={overview}
                          lowerBound={rejected.certainty !== "exact"}
                          label="AdmissionCheck-rejected"
                          onOpenResource={onOpenResource}
                        />
                      </div>
                    )}

                    {deactivated && deactivated.count > 0 && (
                      <div className="space-y-1.5">
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <span className="flex flex-wrap items-center gap-1.5 text-xs font-medium text-theme-text-primary">
                            <span>
                              Deactivated &amp; on hold (
                              {countLabel(deactivated.count)})
                            </span>
                            {deactivated.byReason.map((bucket) => (
                              <ReasonBadge
                                key={`${bucket.state}:${bucket.attention}:${bucket.stale ? "stale" : "fresh"}`}
                                state={bucket.state}
                                attention={bucket.attention}
                                stale={bucket.stale}
                              />
                            ))}
                          </span>
                          <span className="text-[11px] text-theme-text-tertiary">
                            Withdrawn from admission (
                            <code className="font-mono">spec.active=false</code>,
                            Kueue deactivation, or OnHold)
                          </span>
                        </div>
                        <SeparatedWorkloadsTable
                          rows={deactivated.workloads}
                          meta={deactivated.workloadsMeta}
                          overview={overview}
                          lowerBound={deactivated.certainty !== "exact"}
                          label="deactivated or on-hold"
                          onOpenResource={onOpenResource}
                        />
                      </div>
                    )}
                  </div>
                </Collapse>
              </div>
            )}

            {/* Separate footer note for Admitted, Pods pending (never double-counted) */}
            {(!admittedPending ||
              admittedPending.workloadCount > 0 ||
              admittedLowerBound) && (
              <div className="px-4 py-2.5 bg-theme-elevated/20">
                {!admittedPending ? (
                  <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-theme-text-tertiary">
                    <span className="font-medium text-theme-text-secondary">
                      Admitted, Pods pending
                    </span>
                    <span>Unavailable (Pod visibility required — not zero)</span>
                  </div>
                ) : admittedPending.workloadCount === 0 ? (
                  <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-theme-text-tertiary">
                    <span className="inline-flex items-center gap-1.5 font-medium text-theme-text-secondary">
                      <span>Admitted, Pods pending: none observed</span>
                      <CertaintyGlyph
                        certainty={admittedPending.certainty}
                        title="Lower bound — Workload, Pod, or Pod-owner visibility is partial, an ownership chain was not fully followed, or identity matching was ambiguous."
                      />
                    </span>
                    <span>
                      Partial Pod or owner-chain visibility — not a definitive
                      zero
                    </span>
                  </div>
                ) : (
                  <div>
                    <button
                      type="button"
                      aria-expanded={showAdmitted}
                      aria-controls={disclosurePanelId(
                        disclosureBaseId,
                        "admitted-pending",
                      )}
                      onClick={() => setShowAdmitted((open) => !open)}
                      className="flex w-full flex-wrap items-center justify-between gap-2 text-left"
                    >
                      <span className="flex flex-wrap items-center gap-1.5 text-xs font-medium text-theme-text-primary">
                        <CollapseChevron open={showAdmitted} />
                        <span>
                          Admitted, Pods pending:{" "}
                          {admittedCountLabel(admittedPending.workloadCount)}{" "}
                          {admittedPending.workloadCount === 1
                            ? "Workload"
                            : "Workloads"}{" "}
                          · {admittedCountLabel(admittedPending.pendingPodCount)}{" "}
                          Pending{" "}
                          {admittedPending.pendingPodCount === 1
                            ? "Pod"
                            : "Pods"}
                        </span>
                        {admittedLowerBound && (
                          <CertaintyGlyph
                            certainty={admittedPending.certainty}
                            title="Lower bound — Workload, Pod, or Pod-owner visibility is partial, an ownership chain was not fully followed, or identity matching was ambiguous."
                          />
                        )}
                      </span>
                      <span className="text-[11px] text-theme-text-tertiary">
                        Already counted in Pending pods above — not added to
                        Kueue awaiting demand
                      </span>
                    </button>
                    <Collapse
                      id={disclosurePanelId(
                        disclosureBaseId,
                        "admitted-pending",
                      )}
                      open={showAdmitted}
                    >
                      <div className="mt-2.5 space-y-2">
                        <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-theme-text-secondary">
                          {admittedPending.pendingPodRequests && (
                            <span className="inline-flex items-center gap-1.5">
                              <span>
                                Pending Pod requests (subset of Pending pods):
                              </span>
                              <DemandCell
                                observation={admittedPending.pendingPodRequests}
                                tooltipPrefix="Total Pending Pod requests"
                              />
                            </span>
                          )}
                          {admittedPending.reservedQuota && (
                            <span className="inline-flex items-center gap-1.5">
                              <span>Reserved Kueue quota:</span>
                              <DemandCell
                                observation={admittedPending.reservedQuota}
                                tooltipPrefix="Total reserved Kueue quota"
                              />
                            </span>
                          )}
                        </div>
                        <div className={TABLE_WRAP}>
                          <table className="w-full border-collapse text-left">
                            <thead className={TABLE_HEAD}>
                              <tr>
                                <th className={TH}>Workload</th>
                                <th className={TH}>Queue</th>
                                <th className={TH}>Pending Pods</th>
                                <th className={TH}>Pending Pod requests</th>
                                <th className={TH}>Reserved quota</th>
                              </tr>
                            </thead>
                            <tbody className={TBODY}>
                              {admittedPending.workloads.map((wl) => (
                                <AdmittedPendingRow
                                  key={`${wl.workload.ref.namespace}/${wl.workload.ref.name}`}
                                  row={wl}
                                  overview={overview}
                                  lowerBound={admittedLowerBound}
                                  onOpenResource={onOpenResource}
                                />
                              ))}
                            </tbody>
                          </table>
                        </div>
                        {admittedPending.workloadsMeta.truncated && (
                          <p className="text-xs text-theme-text-tertiary">
                            Showing {admittedPending.workloadsMeta.returned} of{" "}
                            {admittedCountLabel(
                              admittedPending.workloadsMeta.total,
                            )}{" "}
                            admitted Workloads with Pending Pods.
                          </p>
                        )}
                      </div>
                    </Collapse>
                  </div>
                )}
              </div>
            )}
          </>
        )}
      </SectionCard>
    </div>
  );
}

function ReasonRow({
  bucket,
  overview,
  lowerBound,
  onOpenResource,
}: {
  bucket: CapacityKueueReasonBucket;
  overview: CapacityKueueAdmissionOverview;
  lowerBound: boolean;
  onOpenResource: (resource: SelectedResource) => void;
}) {
  const label = kueueAdmissionStateLabel(bucket.state);
  const hint = kueueAdmissionStateHint({
    state: bucket.state,
    attention: bucket.attention,
  });
  const rawTip = bucket.sampleMessage || hint;
  const tip = bucket.stale
    ? rawTip
      ? `Last observed before spec changed — ${rawTip}`
      : "Last observed before spec changed — waiting for Kueue to re-evaluate."
    : rawTip;
  const remainder = bucket.queuesMeta.total - bucket.queues.length;

  return (
    <tr className={ROW_HOVER}>
      <td className={TD}>
        <WithTooltip tip={tip}>
          <span className="inline-flex items-center gap-2 text-xs font-medium text-theme-text-primary">
            <StatusDot
              tone={attentionToStatusTone(bucket.attention, bucket.stale)}
            />
            <span>{label}</span>
            {bucket.stale && (
              <span className="text-[11px] font-normal text-theme-text-tertiary">
                (last observed)
              </span>
            )}
          </span>
        </WithTooltip>
      </td>
      <td className={TD}>
        <span className="font-mono text-xs text-theme-text-primary">
          {boundedCountLabel(bucket.count, lowerBound)}
        </span>
      </td>
      <td className={TD}>
        <DemandCell observation={bucket.declaredDemand} />
      </td>
      <td className={TD}>
        <DemandCell observation={bucket.reservedQuota} />
      </td>
      <td className={TD}>
        {bucket.queues.length === 0 ? (
          <span className="text-xs text-theme-text-tertiary">—</span>
        ) : (
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
            {bucket.queues.map((queue, index) => (
              <span
                key={`${queue.ref.kind}/${queue.ref.namespace ?? ""}/${queue.ref.name}`}
                className="inline-flex items-center gap-1.5"
              >
                {index > 0 && (
                  <span
                    aria-hidden="true"
                    className="text-xs text-theme-text-tertiary/60 select-none"
                  >
                    ·
                  </span>
                )}
                {queue.ref.kind === "LocalQueue" && (
                  <Badge tone="structural" size="sm">
                    LQ
                  </Badge>
                )}
                {isLocalQueueConfirmedMissing(queue, overview, bucket.state) ? (
                  <WithTooltip tip="LocalQueue does not exist in this namespace">
                    <span className="font-mono text-xs text-theme-text-secondary break-all">
                      {queue.ref.namespace
                        ? `${queue.ref.namespace}/${queue.ref.name}`
                        : queue.ref.name}
                    </span>
                  </WithTooltip>
                ) : (
                  <ResourceLinkButton
                    identity={queue}
                    label={
                      queue.ref.kind === "LocalQueue" && queue.ref.namespace
                        ? `${queue.ref.namespace}/${queue.ref.name}`
                        : queue.ref.name
                    }
                    onOpenResource={onOpenResource}
                  />
                )}
              </span>
            ))}
            {remainder > 0 && (
              <WithTooltip
                tip={`${remainder} more ${remainder === 1 ? "queue" : "queues"} affected by this reason`}
              >
                <Badge tone="structural" size="sm">
                  +{remainder}
                </Badge>
              </WithTooltip>
            )}
          </div>
        )}
      </td>
    </tr>
  );
}

function AwaitingWorkloadRow({
  row,
  overview,
  onOpenResource,
}: {
  row: CapacityKueueAdmissionWorkload;
  overview: CapacityKueueAdmissionOverview;
  onOpenResource: (resource: SelectedResource) => void;
}) {
  const fact = primaryFact(row);
  const detail = fact?.message || fact?.reason;
  const reserved = formatKueueResourceDemand(row.reservedQuota);
  const declared = formatKueueResourceDemand(row.declaredDemand);
  const showReserved =
    Boolean(reserved) ||
    Boolean(row.reservedQuota && row.reservedQuota.certainty !== "exact");
  const showDeclared =
    Boolean(declared) ||
    Boolean(row.declaredDemand && row.declaredDemand.certainty !== "exact");

  return (
    <tr className={ROW_HOVER}>
      <td className={TD}>
        <div className="space-y-0.5">
          <ResourceLinkButton
            identity={row.workload}
            onOpenResource={onOpenResource}
          />
          <div className="flex flex-wrap items-center gap-x-2 text-[11px] text-theme-text-tertiary">
            <span>{row.workload.ref.namespace}</span>
            {row.owner && (
              <span>
                owner:{" "}
                <ResourceLinkButton
                  identity={row.owner}
                  label={`${row.owner.ref.kind}/${row.owner.ref.name}`}
                  onOpenResource={onOpenResource}
                />
              </span>
            )}
          </div>
        </div>
      </td>
      <td className={TD}>
        <div className="space-y-0.5 text-xs">
          {row.clusterQueue ? (
            <ResourceLinkButton
              identity={row.clusterQueue}
              onOpenResource={onOpenResource}
            />
          ) : row.clusterQueueUnresolved ? (
            <span className="text-theme-text-tertiary">ClusterQueue unread</span>
          ) : null}
          {row.localQueue && (
            <div className="text-[11px] text-theme-text-tertiary">
              LQ:{" "}
              {isLocalQueueConfirmedMissing(
                row.localQueue,
                overview,
                row.admission.state,
              ) ? (
                <WithTooltip tip="LocalQueue does not exist in this namespace">
                  <span className="font-mono text-theme-text-secondary">
                    {row.localQueue.ref.name}
                  </span>
                </WithTooltip>
              ) : (
                <ResourceLinkButton
                  identity={row.localQueue}
                  onOpenResource={onOpenResource}
                />
              )}
            </div>
          )}
        </div>
      </td>
      <td className={TD}>
        <div className="max-w-xl space-y-0.5">
          <ReasonBadge
            state={row.admission.state}
            attention={row.admission.attention}
            stale={row.admission.stale}
            title={detail}
          />
          {detail && (
            <div className="text-[11px] text-theme-text-secondary">
              <TruncatedText text={detail} />
            </div>
          )}
        </div>
      </td>
      <td className={TD}>
        {showReserved ? (
          <div className="inline-flex items-center gap-1 text-xs">
            <span className="text-theme-text-tertiary">Reserved:</span>
            {reserved ? (
              <span className="font-mono text-theme-text-primary">
                {reserved.text}
              </span>
            ) : (
              <span className="text-theme-text-tertiary">Incomplete</span>
            )}
            {row.reservedQuota && row.reservedQuota.certainty !== "exact" && (
              <CertaintyGlyph
                certainty={row.reservedQuota.certainty}
                title="Reserved quota was partially parsed or approximated; value is a lower bound."
              />
            )}
          </div>
        ) : showDeclared ? (
          <div className="inline-flex items-center gap-1 text-xs">
            <span className="text-theme-text-tertiary">Declared:</span>
            {declared ? (
              <span className="font-mono text-theme-text-primary">
                {declared.text}
              </span>
            ) : (
              <span className="text-theme-text-tertiary">Incomplete</span>
            )}
            {row.declaredDemand && row.declaredDemand.certainty !== "exact" && (
              <CertaintyGlyph
                certainty={row.declaredDemand.certainty}
                title="Declared requests were partially parsed or missing podSets; value is a lower bound."
              />
            )}
          </div>
        ) : (
          <span className="text-xs text-theme-text-tertiary">—</span>
        )}
      </td>
      <td className={TD}>
        <span className="text-xs text-theme-text-tertiary">
          {row.createdAt ? formatRelativeAgeTime(row.createdAt) : "—"}
        </span>
      </td>
    </tr>
  );
}

function SeparatedWorkloadsTable({
  rows,
  meta,
  overview,
  lowerBound,
  label,
  onOpenResource,
}: {
  rows: CapacityKueueAdmissionWorkload[];
  meta: { total: number; returned: number; truncated: boolean };
  overview: CapacityKueueAdmissionOverview;
  lowerBound: boolean;
  label: string;
  onOpenResource: (resource: SelectedResource) => void;
}) {
  return (
    <div className="space-y-1.5">
      <div className={TABLE_WRAP}>
        <table className="w-full border-collapse text-left">
          <thead className={TABLE_HEAD}>
            <tr>
              <th className={TH}>Workload</th>
              <th className={TH}>Queue</th>
              <th className={TH}>Status &amp; evidence</th>
              <th className={TH}>Created</th>
            </tr>
          </thead>
          <tbody className={TBODY}>
            {rows.map((wl) => {
              const fact = primaryFact(wl);
              const detail = fact?.message || fact?.reason;
              const checkPrefix =
                fact?.source === "admission_check" && fact.name
                  ? `${fact.name}: `
                  : "";
              return (
                <tr
                  key={`${wl.workload.ref.namespace}/${wl.workload.ref.name}`}
                  className={ROW_HOVER}
                >
                  <td className={TD}>
                    <div className="space-y-0.5">
                      <ResourceLinkButton
                        identity={wl.workload}
                        onOpenResource={onOpenResource}
                      />
                      <div className="text-[11px] text-theme-text-tertiary">
                        {wl.workload.ref.namespace}
                      </div>
                    </div>
                  </td>
                  <td className={TD}>
                    <div className="space-y-0.5 text-xs">
                      {wl.clusterQueue && (
                        <ResourceLinkButton
                          identity={wl.clusterQueue}
                          onOpenResource={onOpenResource}
                        />
                      )}
                      {wl.localQueue && (
                        <div className="text-[11px] text-theme-text-tertiary">
                          LQ:{" "}
                          {isLocalQueueConfirmedMissing(
                            wl.localQueue,
                            overview,
                            wl.admission.state,
                          ) ? (
                            <WithTooltip tip="LocalQueue does not exist in this namespace">
                              <span className="font-mono text-theme-text-secondary">
                                {wl.localQueue.ref.name}
                              </span>
                            </WithTooltip>
                          ) : (
                            <ResourceLinkButton
                              identity={wl.localQueue}
                              onOpenResource={onOpenResource}
                            />
                          )}
                        </div>
                      )}
                    </div>
                  </td>
                  <td className={TD}>
                    <div className="max-w-xl space-y-0.5">
                      <ReasonBadge
                        state={wl.admission.state}
                        attention={wl.admission.attention}
                        stale={wl.admission.stale}
                        title={detail}
                      />
                      {detail && (
                        <div className="text-[11px] text-theme-text-secondary">
                          <TruncatedText text={`${checkPrefix}${detail}`} />
                        </div>
                      )}
                    </div>
                  </td>
                  <td className={TD}>
                    <span className="text-xs text-theme-text-tertiary">
                      {wl.createdAt ? formatRelativeAgeTime(wl.createdAt) : "—"}
                    </span>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      {meta.truncated && (
        <p className="text-xs text-theme-text-tertiary">
          Showing {meta.returned} of {boundedCountLabel(meta.total, lowerBound)}{" "}
          {label} Workloads.
        </p>
      )}
    </div>
  );
}

function AdmittedPendingRow({
  row,
  overview,
  lowerBound,
  onOpenResource,
}: {
  row: CapacityKueueAdmittedPendingWorkload;
  overview: CapacityKueueAdmissionOverview;
  lowerBound: boolean;
  onOpenResource: (resource: SelectedResource) => void;
}) {
  return (
    <tr className={ROW_HOVER}>
      <td className={TD}>
        <div className="space-y-0.5">
          <ResourceLinkButton
            identity={row.workload}
            onOpenResource={onOpenResource}
          />
          <div className="flex flex-wrap items-center gap-x-2 text-[11px] text-theme-text-tertiary">
            <span>{row.workload.ref.namespace}</span>
            {row.owner && (
              <span>
                owner:{" "}
                <ResourceLinkButton
                  identity={row.owner}
                  label={`${row.owner.ref.kind}/${row.owner.ref.name}`}
                  onOpenResource={onOpenResource}
                />
              </span>
            )}
          </div>
        </div>
      </td>
      <td className={TD}>
        <div className="space-y-0.5 text-xs">
          {row.clusterQueue && (
            <ResourceLinkButton
              identity={row.clusterQueue}
              onOpenResource={onOpenResource}
            />
          )}
          {row.localQueue && (
            <div className="text-[11px] text-theme-text-tertiary">
              LQ:{" "}
              {isLocalQueueConfirmedMissing(row.localQueue, overview) ? (
                <WithTooltip tip="LocalQueue does not exist in this namespace">
                  <span className="font-mono text-theme-text-secondary">
                    {row.localQueue.ref.name}
                  </span>
                </WithTooltip>
              ) : (
                <ResourceLinkButton
                  identity={row.localQueue}
                  onOpenResource={onOpenResource}
                />
              )}
            </div>
          )}
        </div>
      </td>
      <td className={TD}>
        <div className="font-mono text-xs text-theme-text-primary">
          {boundedCountLabel(row.pendingPodCount, lowerBound)}
        </div>
        {row.podsReadyStatus === "False" && (
          <div className="text-[11px] text-theme-text-tertiary">
            PodsReady=False
          </div>
        )}
      </td>
      <td className={TD}>
        <DemandCell
          observation={row.pendingPodRequests}
          tooltipPrefix="Pending Pod requests"
        />
      </td>
      <td className={TD}>
        <DemandCell
          observation={row.reservedQuota}
          tooltipPrefix="Reserved Kueue quota"
        />
      </td>
    </tr>
  );
}
