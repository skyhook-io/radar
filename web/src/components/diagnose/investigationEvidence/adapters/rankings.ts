import { builtinGroupForKind } from "@skyhook-io/k8s-ui/utils/api-resources";
import { nonEmptyString, parseJSON, record } from "../parse";
import {
  invalidPayload,
  evidenceTierForRelevance,
  sameKind,
  scopeFromArgs,
  type ProjectionBuilder,
} from "../observations";
import type {
  InvestigationEvidenceSource,
  InvestigationRankingRow,
} from "../types";

function quantity(milli: unknown, unit: "m" | "Mi"): string {
  return typeof milli === "number" ? `${milli}${unit}` : "";
}

// A ranking is one card: the rows as the tool ordered them, with the
// investigated resource's own row (or its pods) marked so the reader sees
// where it stands without hunting.
export function adaptTopResources(
  builder: ProjectionBuilder,
  source: InvestigationEvidenceSource,
  payload: unknown,
): void {
  const value = record(payload);
  if (!value || !nonEmptyString(value.kind)) {
    invalidPayload(builder, source);
    return;
  }
  // A node ranking can be sorted by requests or summed limits; its rows then
  // show that figure with its share of the node, which is what they are ranked
  // by. "≥" marks a lower bound, and "–" a node without a usage sample.
  const nodeFigure =
    value.kind === "nodes" ? nodeSortFields(value.sort) : undefined;
  const workload =
    value.kind === "pods" && nonEmptyString(value.workload)
      ? `${value.workload} in ${value.namespace}`
      : undefined;
  const visiblePods =
    workload && typeof value.visiblePods === "number"
      ? value.visiblePods
      : undefined;
  if (nodeFigure?.sum && value.certainty === "unknown") {
    builder.limit(
      source,
      "Pods on nodes",
      "Requests and limits per node were not available for this ranking.",
      "unknown",
    );
    return;
  }
  if (value.metricsAvailable === false && !nodeFigure?.sum) {
    builder.limit(
      source,
      workload
        ? `Pods for ${workload} · ${visiblePods} visible`
        : "Live metrics",
      nonEmptyString(value.reason)
        ? value.reason
        : "Live metrics were not available for this ranking.",
      "unknown",
    );
    return;
  }
  const atLeast =
    value.certainty === "lower_bound" && nodeFigure?.sum ? "≥" : "";
  const unlimited = (n: unknown) =>
    typeof n === "number" && n > 0 ? `${atLeast}${n} no limit` : undefined;
  const shown = (n: unknown, unit: "m" | "Mi") =>
    typeof n === "number" ? `${atLeast}${n}${unit}` : "–";
  const raw = Array.isArray(value.items)
    ? value.items
    : Array.isArray(value.workloads)
      ? value.workloads
      : [];
  const rows: InvestigationRankingRow[] = raw.flatMap((entry) => {
    const item = record(entry);
    if (!item || !nonEmptyString(item.kind) || !nonEmptyString(item.name))
      return [];
    const namespace = nonEmptyString(item.namespace)
      ? item.namespace
      : undefined;
    const group =
      value.kind !== "workloads"
        ? undefined
        : nonEmptyString(item.group)
          ? item.group
          : builtinGroupForKind(item.kind);
    const ownerRaw = record(item.owner);
    const owner =
      ownerRaw && nonEmptyString(ownerRaw.kind) && nonEmptyString(ownerRaw.name)
        ? {
            kind: ownerRaw.kind,
            ...(nonEmptyString(ownerRaw.group)
              ? { group: ownerRaw.group }
              : {}),
            ...(namespace ? { namespace } : {}),
            name: ownerRaw.name,
          }
        : undefined;
    const target =
      (item.kind === "Pod" &&
        builder.establishedTargetPods.has(item.name) &&
        (!workload || namespace === builder.target.namespace)) ||
      (!!workload &&
        !!owner &&
        sameKind(owner.kind, builder.target.kind) &&
        owner.group === builder.target.group &&
        namespace === builder.target.namespace &&
        owner.name === builder.target.name) ||
      (sameKind(item.kind, builder.target.kind) &&
        (group === undefined || group === builder.target.group) &&
        (namespace ?? "") === (builder.target.namespace ?? "") &&
        item.name === builder.target.name);
    return [
      {
        kind: item.kind,
        group,
        namespace,
        name: item.name,
        ...(owner ? { owner } : {}),
        ...(typeof item.visiblePods === "number" &&
        typeof item.pods === "number"
          ? { sampling: `${item.pods} of ${item.visiblePods} Pods sampled` }
          : {}),
        cpu: nodeFigure
          ? shown(item[nodeFigure.cpu], "m")
          : quantity(item.cpuMilli, "m"),
        memory: nodeFigure
          ? shown(item[nodeFigure.memory], "Mi")
          : quantity(item.memoryMi, "Mi"),
        ...(nodeFigure && nonEmptyString(item[nodeFigure.cpuShare])
          ? { cpuShare: item[nodeFigure.cpuShare] as string }
          : {}),
        ...(nodeFigure && nonEmptyString(item[nodeFigure.memoryShare])
          ? { memoryShare: item[nodeFigure.memoryShare] as string }
          : {}),
        ...(nodeFigure?.limits
          ? {
              cpuUnlimited: unlimited(item.cpuUnlimitedPods),
              memoryUnlimited: unlimited(item.memoryUnlimitedPods),
            }
          : {}),
        ...(typeof item.cpuLimitMilli === "number" && item.cpuLimitMilli > 0
          ? { cpuLimit: quantity(item.cpuLimitMilli, "m") }
          : {}),
        ...(typeof item.memoryLimitMi === "number" && item.memoryLimitMi > 0
          ? { memoryLimit: quantity(item.memoryLimitMi, "Mi") }
          : {}),
        ...(typeof item.restarts === "number"
          ? { restarts: item.restarts }
          : {}),
        ...(nonEmptyString(item.ready) ? { ready: item.ready } : {}),
        ...(nonEmptyString(item.status) ? { status: item.status } : {}),
        target,
      },
    ];
  });
  const args = record(parseJSON(source.args ?? ""));
  const scope = workload ?? scopeFromArgs(source);
  const sort = nonEmptyString(value.sort)
    ? value.sort
    : nonEmptyString(args?.sort)
      ? args.sort
      : "cpu";
  const relevance = rows.some((row) => row.target)
    ? "producer-related"
    : "broader";
  const targetRows = rows.filter((row) => row.target).length;
  // A pod ranking of the workload's own namespace that holds none of its
  // established pods says so on the card, so the reader does not scan for a
  // row that is not there. "Not in these results" is all that is known: a
  // capped ranking omits low consumers, and the tool's skipped count does
  // not say which pods it skipped.
  // The tool ignores a namespace for nodes: their figures are whole-node ones.
  const rankedNamespace =
    value.kind !== "nodes" && nonEmptyString(args?.namespace)
      ? args.namespace
      : undefined;
  const targetPodsAbsent =
    value.kind === "pods" &&
    !workload &&
    targetRows === 0 &&
    builder.establishedTargetPods.size > 0 &&
    (rankedNamespace === undefined ||
      rankedNamespace === builder.target.namespace);
  const skipped =
    typeof value.skippedNoMetrics === "number" && value.skippedNoMetrics > 0
      ? value.skippedNoMetrics
      : 0;
  const belowLimit =
    visiblePods === undefined ? 0 : visiblePods - skipped - rows.length;
  const skippedKind =
    value.kind === "nodes"
      ? "node"
      : value.kind === "workloads"
        ? "workload"
        : "pod";
  // Nodes without a metrics sample stay in a node ranking (older Radars
  // skipped them instead). Requests and limits don't need one.
  const noMetrics =
    !nodeFigure?.sum &&
    typeof value.noMetrics === "number" &&
    value.noMetrics > 0
      ? value.noMetrics
      : 0;
  builder.observe(`ranking:${value.kind}:${sort}:${scope}`, "ranking", source, {
    tier: evidenceTierForRelevance("context", relevance),
    relevance,
    tone: "neutral",
    title: `Top ${value.kind} by ${sort.replace(/_/g, " ")}`,
    summary: [
      visiblePods !== undefined
        ? `${rows.length} of ${visiblePods} visible Pods shown`
        : typeof value.totalNodes === "number" && value.totalNodes > rows.length
          ? `${rows.length} of ${value.totalNodes} ranked`
          : `${rows.length} ranked`,
      targetRows > 0
        ? `${targetRows === 1 ? "this workload's row" : `${targetRows} of its pods`} marked`
        : undefined,
      workload ??
        (rankedNamespace
          ? `in ${rankedNamespace}`
          : value.kind === "nodes"
            ? "cluster-wide"
            : "in visible namespaces"),
      targetPodsAbsent
        ? "this workload's pods aren't in these results"
        : undefined,
      skipped > 0
        ? `${skipped} ${skippedKind}${skipped === 1 ? "" : "s"} omitted: no metrics`
        : undefined,
      belowLimit > 0 ? `${belowLimit} omitted by limit` : undefined,
      noMetrics > 0
        ? `${noMetrics} ${noMetrics === 1 ? "node" : "nodes"} without usage metrics`
        : undefined,
      nonEmptyString(value.workloadCoverage)
        ? value.workloadCoverage
        : undefined,
      atLeast ? "figures are lower bounds" : undefined,
    ]
      .filter(Boolean)
      .join(" · "),
    data: { type: "ranking", kind: value.kind, sort, rows, scope },
  });
}

// The row fields that hold a node ranking's sorted figure: usage for cpu and
// memory, the Pods' requests or summed limits for the other sorts.
function nodeSortFields(sort: unknown): {
  cpu: string;
  cpuShare: string;
  memory: string;
  memoryShare: string;
  sum: boolean;
  limits?: boolean;
} {
  if (typeof sort === "string" && sort.endsWith("_requested")) {
    return {
      cpu: "cpuRequestMilli",
      cpuShare: "cpuRequestPercent",
      memory: "memoryRequestMi",
      memoryShare: "memoryRequestPercent",
      sum: true,
    };
  }
  if (typeof sort === "string" && sort.endsWith("_limits")) {
    return {
      cpu: "cpuLimitsMilli",
      cpuShare: "cpuLimitsPercent",
      memory: "memoryLimitsMi",
      memoryShare: "memoryLimitsPercent",
      sum: true,
      limits: true,
    };
  }
  return {
    cpu: "cpuMilli",
    cpuShare: "cpuPercent",
    memory: "memoryMi",
    memoryShare: "memoryPercent",
    sum: false,
  };
}
