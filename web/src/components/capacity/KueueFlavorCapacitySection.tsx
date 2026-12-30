import { useState } from "react";
import {
  Badge,
  CertaintyGlyph,
  Collapse,
  CollapseChevron,
  WithTooltip,
  disclosurePanelId,
} from "@skyhook-io/k8s-ui";
import type {
  CapacityCertainty,
  CapacityKueueFlavorCapacityOverview,
  CapacityKueueFlavorComparison,
  CapacityKueueFlavorNodeSummary,
  CapacityKueueFlavorResourceComparison,
  CapacityResourceIdentity,
} from "@skyhook-io/k8s-ui/types";
import type { SelectedResource } from "../../types";
import { Notice } from "../workspace/layout";
import { TABLE_HEAD, TABLE_WRAP, TBODY, TD, TH_BASE } from "../workspace/table";
import {
  InlineEmpty,
  SectionCard,
  formatQuantity,
  identityToSelectedResource,
  resourceLabel,
} from "./shared";

function nodeSummaryText(nodes: CapacityKueueFlavorNodeSummary, certainty: CapacityCertainty): string {
  const partial = certainty === "lower_bound";
  if (nodes.total === 0) return partial ? "None observed" : "0 matching nodes";
  const prefix = partial ? "≥" : "";
  const parts: string[] = [`${prefix}${nodes.ready} ready`];
  if (nodes.cordoned) parts.push(`${prefix}${nodes.cordoned} cordoned`);
  if (nodes.notReady) parts.push(`${prefix}${nodes.notReady} NotReady`);
  if (nodes.removing) parts.push(`${prefix}${nodes.removing} removing`);
  const base = `${prefix}${nodes.total} ${nodes.total === 1 ? "node" : "nodes"}`;
  return parts.length === 1 && nodes.ready === nodes.total
    ? `${base} (all ready)`
    : `${base} (${parts.join(" · ")})`;
}

function formatLimit(val: string | undefined, resource: string, kind: "borrow" | "lend"): string {
  if (val === undefined) {
    return kind === "borrow" ? "Uncapped" : "All nominal";
  }
  if (val === "0") return "None (0)";
  return formatQuantity(resource, val);
}

function ResourceLinkBtn({
  identity,
  onOpenResource,
}: {
  identity: CapacityResourceIdentity;
  onOpenResource?: (r: SelectedResource) => void;
}) {
  const target = identityToSelectedResource(identity);
  if (!onOpenResource || !target) {
    return (
      <span className="min-w-0 max-w-full font-mono text-xs text-theme-text-primary [overflow-wrap:anywhere]">
        {identity.ref.name}
      </span>
    );
  }
  return (
    <button
      type="button"
      onClick={() => onOpenResource(target)}
      className="min-w-0 max-w-full font-mono text-xs text-accent-text hover:underline text-left [overflow-wrap:anywhere]"
    >
      {identity.ref.name}
    </button>
  );
}

function FlavorComparisonBlock({
  flavor,
  nodesCertainty,
  onOpenResource,
}: {
  flavor: CapacityKueueFlavorComparison;
  nodesCertainty: CapacityCertainty;
  onOpenResource?: (r: SelectedResource) => void;
}) {
  const [queuesOpen, setQueuesOpen] = useState(false);
  const panelId = disclosurePanelId("kueue-flavor-queues", flavor.name);
  const labelEntries = Object.entries(flavor.nodeLabels ?? {}).sort(([a], [b]) =>
    a.localeCompare(b),
  );
  const matchesAllNodes = flavor.status === "observed" && labelEntries.length === 0;
  const resources = flavor.resources ?? [];
  const queues = flavor.clusterQueues ?? [];
  const stoppedCount = queues.filter((q) => Boolean(q.stopPolicy)).length;

  return (
    <div className="rounded-md border border-theme-border-subtle bg-theme-elevated/40 p-3 space-y-2.5">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0 space-y-1">
          <div className="flex flex-wrap items-center gap-2">
            {flavor.flavor ? (
              <ResourceLinkBtn identity={flavor.flavor} onOpenResource={onOpenResource} />
            ) : (
              <span className="min-w-0 max-w-full font-mono text-xs font-medium text-theme-text-primary [overflow-wrap:anywhere]">
                {flavor.name}
              </span>
            )}
            {flavor.status === "missing" && (
              <Badge severity="warning" size="sm">
                ResourceFlavor not found
              </Badge>
            )}
            {flavor.status === "unreadable" && (
              <Badge tone="note" size="sm">
                ResourceFlavor unreadable
              </Badge>
            )}
            {matchesAllNodes && (
              <Badge tone="note" size="sm">
                No node label constraints
              </Badge>
            )}
            {flavor.topologyName && (
              <Badge tone="note" size="sm" className="max-w-full [overflow-wrap:anywhere]">
                Topology: {flavor.topologyName}
              </Badge>
            )}
            {flavor.overlapsWith && flavor.overlapsWith.length > 0 && (
              <WithTooltip
                tip={`Shares at least one label-matched node with: ${flavor.overlapsWith.join(", ")}. Never add allocatable capacities across overlapping flavors.`}
              >
                <Badge tone="note" size="sm" className="max-w-full [overflow-wrap:anywhere]">
                  {flavor.overlapsWith.length <= 2
                    ? `Overlaps ${flavor.overlapsWith.join(", ")}`
                    : `Overlaps ${flavor.overlapsWith.length} flavors`}
                </Badge>
              </WithTooltip>
            )}
            {stoppedCount > 0 && (
              <WithTooltip tip="One or more referencing ClusterQueues carry a Hold or HoldAndDrain stopPolicy; their configured nominal quota is still included in the total.">
                <Badge severity="warning" size="sm">
                  {stoppedCount} stopped {stoppedCount === 1 ? "queue" : "queues"}
                </Badge>
              </WithTooltip>
            )}
          </div>

          {labelEntries.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5 text-[11px] text-theme-text-tertiary">
              <span>nodeLabels:</span>
              {labelEntries.map(([k, v]) => (
                <code
                  key={k}
                  className="max-w-full rounded border border-theme-border-subtle bg-theme-base px-1.5 py-0.5 font-mono text-[11px] text-theme-text-secondary [overflow-wrap:anywhere]"
                >
                  {v === "" ? k : `${k}=${v}`}
                </code>
              ))}
            </div>
          )}
        </div>

        <div className="text-right text-xs text-theme-text-secondary">
          {flavor.nodes ? (
            <div className="space-y-0.5">
              <div className="font-medium text-theme-text-primary">
                {nodeSummaryText(flavor.nodes, nodesCertainty)}
              </div>
              {(flavor.nodes.controlPlaneExcluded ?? 0) > 0 && (
                <div className="text-[11px] text-theme-text-tertiary">
                  Excludes {flavor.nodes.controlPlaneExcluded} tainted control-plane{" "}
                  {flavor.nodes.controlPlaneExcluded === 1 ? "node" : "nodes"}
                </div>
              )}
            </div>
          ) : (
            <span className="text-theme-text-tertiary">
              {flavor.status === "missing"
                ? "Flavor not found (node matching skipped)"
                : flavor.status === "unreadable"
                  ? "ResourceFlavors unreadable"
                  : "Node matching unavailable"}
            </span>
          )}
        </div>
      </div>

      {flavor.nodes && (flavor.nodes.nodesWithUndeclaredTaints ?? 0) > 0 && (
        <div className="rounded border border-theme-border bg-theme-surface/70 px-2.5 py-1.5 text-[11px] text-theme-text-secondary">
          <span className="font-medium text-theme-text-primary">
            Taint note:
          </span>{" "}
          {flavor.nodes.nodesWithUndeclaredTaints} matched{" "}
          {flavor.nodes.nodesWithUndeclaredTaints === 1 ? "node carries" : "nodes carry"}{" "}
          taints not declared on this flavor
          {flavor.nodes.undeclaredTaintKeys && flavor.nodes.undeclaredTaintKeys.length > 0 && (
            <>
              {" "}
              (
              <code className="font-mono [overflow-wrap:anywhere]">
                {flavor.nodes.undeclaredTaintKeys.join(", ")}
                {flavor.nodes.undeclaredTaintKeysTruncated ? ", …" : ""}
              </code>
              )
            </>
          )}
          . Kept in allocatable capacity because workloads or cloud admission webhooks (such as GKE GPU tolerations) may tolerate them.
        </div>
      )}

      {resources.length > 0 ? (
        <div className={TABLE_WRAP}>
          <table className="w-full text-left text-xs">
            <thead className={TABLE_HEAD}>
              <tr>
                <th className={`${TH_BASE} whitespace-normal`}>Resource</th>
                <th className={`${TH_BASE} whitespace-normal text-right`}>Configured nominal quota</th>
                <th className={`${TH_BASE} whitespace-normal text-right`}>Ready &amp; schedulable allocatable</th>
                <th className={`${TH_BASE} whitespace-normal text-right`}>All matched allocatable</th>
              </tr>
            </thead>
            <tbody className={TBODY}>
              {resources.map((r: CapacityKueueFlavorResourceComparison) => {
                const isObserved = r.allocatableState === "observed" && r.allocatable !== undefined;
                const isNotAdvertised = r.allocatableState === "not_advertised";
                const zeroNodes = flavor.nodes && flavor.nodes.total === 0;
                const readyDiffers =
                  isObserved && r.readyAllocatable !== undefined && r.readyAllocatable !== r.allocatable;
                return (
                  <tr key={r.resource}>
                    <td className={`${TD} font-medium text-theme-text-primary`}>
                      {resourceLabel(r.resource)}
                    </td>
                    <td className={`${TD} text-right font-mono text-theme-text-primary`}>
                      {formatQuantity(r.resource, r.nominalQuotaTotal)}
                    </td>
                    <td className={`${TD} text-right font-mono text-theme-text-primary`}>
                      {isObserved && r.readyAllocatable !== undefined ? (
                        <span className="inline-flex items-center justify-end gap-1">
                          <CertaintyGlyph
                            certainty={nodesCertainty}
                            title={`Allocatable capacity across ready, schedulable matching nodes.${nodesCertainty === "lower_bound" ? " At least this much: some nodes could not be read." : nodesCertainty === "unknown" ? " Node coverage is unknown." : ""}`}
                          />
                          <span className={readyDiffers ? "font-semibold" : undefined}>
                            {formatQuantity(r.resource, r.readyAllocatable)}
                          </span>
                        </span>
                      ) : isNotAdvertised ? (
                        <WithTooltip
                          tip={
                            zeroNodes
                              ? nodesCertainty === "lower_bound"
                                ? "No matching nodes were observed under partial node coverage."
                                : "No matching nodes are currently present (for example, a scaled-to-zero node pool)."
                              : "No label-matched node for this flavor advertises this resource key in status.allocatable. This can reflect a missing device plugin or a logical/DRA Kueue resource."
                          }
                        >
                          <span className="font-sans text-[11px] text-theme-text-tertiary">
                            {zeroNodes
                              ? nodesCertainty === "lower_bound"
                                ? "None observed"
                                : "0 matching nodes"
                              : "Not advertised on matching nodes"}
                          </span>
                        </WithTooltip>
                      ) : (
                        <span className="font-sans text-[11px] text-theme-text-tertiary">
                          Unavailable
                        </span>
                      )}
                    </td>
                    <td className={`${TD} text-right font-mono text-theme-text-secondary`}>
                      {isObserved && r.allocatable !== undefined ? (
                        <span className="inline-flex items-center justify-end gap-1">
                          <CertaintyGlyph
                            certainty={nodesCertainty}
                            title={`Allocatable capacity across all matching non-control-plane nodes, including cordoned, NotReady, and removing nodes.${nodesCertainty === "lower_bound" ? " At least this much: some nodes could not be read." : nodesCertainty === "unknown" ? " Node coverage is unknown." : ""}`}
                          />
                          <span>{formatQuantity(r.resource, r.allocatable)}</span>
                        </span>
                      ) : (
                        <span className="font-sans text-[11px] text-theme-text-tertiary">—</span>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      ) : (
        <div className="text-xs text-theme-text-tertiary">
          No ClusterQueues currently configure nominal quota for this flavor.
        </div>
      )}

      {queues.length > 0 && (
        <div>
          <button
            type="button"
            aria-expanded={queuesOpen}
            aria-controls={panelId}
            onClick={() => setQueuesOpen((v) => !v)}
            className="inline-flex items-center gap-1 text-xs font-medium text-theme-text-secondary hover:text-theme-text-primary"
          >
            <CollapseChevron open={queuesOpen} />
            <span>
              {queues.length} {queues.length === 1 ? "ClusterQueue" : "ClusterQueues"}
            </span>
          </button>
          <Collapse open={queuesOpen} id={panelId}>
            <div className="mt-2">
              <div className={TABLE_WRAP}>
                <table className="w-full text-left text-xs">
                  <thead className={TABLE_HEAD}>
                    <tr>
                      <th className={`${TH_BASE} whitespace-normal`}>ClusterQueue</th>
                      <th className={`${TH_BASE} whitespace-normal`}>Cohort</th>
                      <th className={`${TH_BASE} whitespace-normal`}>Resource</th>
                      <th className={`${TH_BASE} whitespace-normal text-right`}>Nominal</th>
                      <th className={`${TH_BASE} whitespace-normal text-right`}>Borrowing limit</th>
                      <th className={`${TH_BASE} whitespace-normal text-right`}>Lending limit</th>
                    </tr>
                  </thead>
                  <tbody className={TBODY}>
                    {queues.flatMap((q) =>
                      q.resources.map((r, idx) => (
                        <tr key={`${q.clusterQueue.ref.name}:${r.resource}`}>
                          <td className={`${TD} [overflow-wrap:anywhere]`}>
                            {idx === 0 ? (
                              <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                                <ResourceLinkBtn
                                  identity={q.clusterQueue}
                                  onOpenResource={onOpenResource}
                                />
                                {q.stopPolicy && (
                                  <Badge severity="warning" size="sm">
                                    {q.stopPolicy}
                                  </Badge>
                                )}
                              </div>
                            ) : null}
                          </td>
                          <td className={`${TD} font-mono text-theme-text-secondary [overflow-wrap:anywhere]`}>
                            {idx === 0 ? q.cohort || "—" : null}
                          </td>
                          <td className={`${TD} text-theme-text-secondary`}>
                            {resourceLabel(r.resource)}
                          </td>
                          <td className={`${TD} text-right font-mono text-theme-text-primary`}>
                            {formatQuantity(r.resource, r.nominalQuota)}
                          </td>
                          <td className={`${TD} text-right font-mono text-theme-text-secondary`}>
                            {q.cohort
                              ? formatLimit(r.borrowingLimit, r.resource, "borrow")
                              : "—"}
                          </td>
                          <td className={`${TD} text-right font-mono text-theme-text-secondary`}>
                            {q.cohort
                              ? formatLimit(r.lendingLimit, r.resource, "lend")
                              : "—"}
                          </td>
                        </tr>
                      )),
                    )}
                  </tbody>
                </table>
              </div>
            </div>
          </Collapse>
        </div>
      )}
    </div>
  );
}

export function KueueFlavorCapacityCard({
  overview,
  onOpenResource,
}: {
  overview: CapacityKueueFlavorCapacityOverview;
  onOpenResource?: (r: SelectedResource) => void;
}) {
  const flavors = overview.flavors ?? [];
  const hasAnyCohort = flavors.some((f) =>
    (f.clusterQueues ?? []).some((q) => Boolean(q.cohort)),
  );

  return (
    <SectionCard
      title="Kueue ResourceFlavor vs node capacity"
      subtitle="Configured ClusterQueue nominal quota alongside observed allocatable capacity on matching nodes"
      bodyClassName="px-4 py-3"
    >
      {overview.clusterQueuesError ? (
        <Notice>
          <p className="font-medium text-theme-text-primary">Kueue ClusterQueues unavailable</p>
          <p className="mt-0.5 text-xs">{overview.clusterQueuesError.error}</p>
        </Notice>
      ) : (
        <div className="space-y-3">
          {overview.resourceFlavorsError && (
            <Notice>
              <p className="font-medium text-theme-text-primary">ResourceFlavors could not be read</p>
              <p className="mt-0.5 text-xs">
                {overview.resourceFlavorsError.error}. Showing configured ClusterQueue nominal quotas only; node-selector matching is unavailable.
              </p>
            </Notice>
          )}

          {overview.nodesCertainty === "unknown" && !overview.resourceFlavorsError && (
            <Notice>
              <p className="font-medium text-theme-text-primary">Node capacity not observed</p>
              <p className="mt-0.5 text-xs">
                Matching node counts and allocatable capacity are omitted because cluster Nodes could not be read.
              </p>
            </Notice>
          )}

          {flavors.length === 0 ? (
            <InlineEmpty
              title={
                overview.resourceFlavorsError
                  ? "No ClusterQueue quotas configured"
                  : "No Kueue ResourceFlavors or ClusterQueue quotas configured"
              }
              detail={
                overview.resourceFlavorsError
                  ? "No ClusterQueues currently configure nominal quotas, and ResourceFlavors could not be read."
                  : "Add a ClusterQueue or ResourceFlavor to compare configured nominal quotas with matching nodes."
              }
            />
          ) : (
            <div className="space-y-3">
              {flavors.map((flavor) => (
                <FlavorComparisonBlock
                  key={flavor.name}
                  flavor={flavor}
                  nodesCertainty={overview.nodesCertainty}
                  onOpenResource={onOpenResource}
                />
              ))}
            </div>
          )}

          {flavors.length > 0 && (
            <p className="text-[11px] text-theme-text-tertiary">
              Nominal quota reflects ClusterQueue configuration only and compares against currently registered local nodes. Quota above current allocatable can be expected on autoscaled pools{hasAnyCohort ? " or when borrowing within a cohort" : ""}; quota below allocatable can reflect non-Kueue consumers or intentional headroom.
            </p>
          )}
        </div>
      )}
    </SectionCard>
  );
}
