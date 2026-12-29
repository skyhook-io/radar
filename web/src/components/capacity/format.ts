import type { CapacitySourceCoverage } from "@skyhook-io/k8s-ui";

export function coverageHasObservations(
  coverage?: CapacitySourceCoverage,
): boolean {
  return coverage?.status === "available" || coverage?.status === "partial";
}

export function nodeMetricsAreStale(coverage?: CapacitySourceCoverage): boolean {
  return coverage?.reasonCode === "node_metrics_stale";
}

export function coverageIsLowerBound(
  coverage?: CapacitySourceCoverage,
): boolean {
  return Boolean(
    coverageHasObservations(coverage) &&
    ((coverage?.status === "partial" && !nodeMetricsAreStale(coverage)) ||
      coverage?.scope !== "cluster"),
  );
}

export function humanizeCode(code: string): string {
  const words = code
    .replaceAll("_", " ")
    .replace(/([a-z0-9])([A-Z])/g, "$1 $2")
    .trim();
  if (!words) return "Capacity signal";
  return `${words.charAt(0).toUpperCase()}${words.slice(1)}`
    .replace(/\bNodeclass\b/gi, "NodeClass")
    .replace(/\bNode Class\b/gi, "NodeClass")
    .replace(/\bNodepool\b/gi, "NodePool")
    .replace(/\bNode Pool\b/gi, "NodePool")
    .replace(/\bNodeclaim\b/gi, "NodeClaim")
    .replace(/\bNode Claim\b/gi, "NodeClaim")
    .replace(/\bVcpu\b/gi, "vCPU")
    .replace(/\bCpu\b/gi, "CPU")
    .replace(/\bGpu\b/gi, "GPU");
}

const CAPACITY_PREDICATE_LABELS: Record<string, string> = {
  nodePoolReady: "NodePool readiness",
  "nodePool.readiness": "NodePool readiness",
  nodeClassReady: "NodeClass readiness",
  "nodeClass.readiness": "NodeClass readiness",
  "nodePool.taints": "NodePool taints",
  "nodePool.limits": "NodePool limits",
  permanentTaint: "Permanent taint",
  staticCapacity: "Static capacity",
  requiredNodeAffinity: "Required node affinity",
  "requiredNodeAffinity.matchFields": "Required node affinity (matchFields)",
  selectorRequirement: "Node selector requirement",
  configuredLimit: "Configured limit",
  "toleration.operator": "Toleration operator",
  interPodAffinity: "Inter-pod affinity",
  interPodAntiAffinity: "Inter-pod anti-affinity",
  topologySpreadConstraints: "Topology spread constraints",
  persistentVolumeTopology: "Persistent volume topology",
  hostPort: "Host port",
  runtimeClass: "RuntimeClass",
  schedulerName: "Scheduler name",
  dynamicResourceAllocation: "Dynamic resource allocation",
};

const INSTANCE_SHAPE_CORE_RESOURCES = new Set([
  "cpu",
  "memory",
  "ephemeral-storage",
  "pods",
  "storage",
]);

function formatPredicateResource(resource: string): string {
  if (resource === "cpu") return "CPU";
  if (resource === "memory") return "Memory";
  if (resource === "nvidia.com/gpu") return "GPU";
  return resource;
}

function formatInstanceShapeResources(rest: string): string {
  if (!rest.includes("/")) {
    return rest
      .split(".")
      .map((part) => (part === "cpu" ? "CPU" : part))
      .join(", ");
  }
  const parts = rest.split(".");
  const out: string[] = [];
  let index = 0;
  while (
    index < parts.length &&
    (INSTANCE_SHAPE_CORE_RESOURCES.has(parts[index]) ||
      parts[index].startsWith("hugepages-"))
  ) {
    out.push(parts[index] === "cpu" ? "CPU" : parts[index]);
    index += 1;
  }
  if (index < parts.length) out.push(parts.slice(index).join("."));
  return out.join(", ");
}

export function humanizeCapacityPredicate(predicate: string): string {
  const exact = CAPACITY_PREDICATE_LABELS[predicate];
  if (exact) return exact;

  const limitShape = /^nodePool\.limits\.(.+)\.capacityShape$/.exec(predicate);
  if (limitShape) {
    return `NodePool ${formatPredicateResource(limitShape[1])} limit (capacity shape)`;
  }

  const reqMinValues = /^nodePool\.requirements\.(.+)\.minValues$/.exec(
    predicate,
  );
  if (reqMinValues) {
    return `NodePool requirement minValues (${reqMinValues[1]})`;
  }

  if (predicate.startsWith("providerOfferings.")) {
    return `Provider offerings (${predicate.slice("providerOfferings.".length)})`;
  }
  if (predicate.startsWith("providerResource.")) {
    return `Provider resource (${predicate.slice("providerResource.".length)})`;
  }
  if (predicate.startsWith("nodeSelector.operator.")) {
    return `Node selector operator (${predicate.slice("nodeSelector.operator.".length)})`;
  }
  if (predicate.startsWith("instanceShape.")) {
    return `Instance shape (${formatInstanceShapeResources(predicate.slice("instanceShape.".length))})`;
  }

  const dotIndex = predicate.indexOf(".");
  if (dotIndex > 0) {
    const head = humanizeCode(predicate.slice(0, dotIndex));
    const tail = predicate.slice(dotIndex + 1);
    return `${head} (${tail})`;
  }
  return humanizeCode(predicate);
}

export function activityCursorGapMessage(
  cursorStatus: string,
  gapReason?: string,
): string {
  if (
    cursorStatus === "evicted" ||
    gapReason === "timeline_cursor_evicted" ||
    gapReason === "evicted"
  ) {
    return "Earlier activity rolled out of retention — reload to start from the latest events.";
  }
  if (
    cursorStatus === "epoch_changed" ||
    gapReason === "timeline_epoch_changed" ||
    gapReason === "epoch_changed"
  ) {
    return "Cluster activity reset — reload to start from the latest events.";
  }
  return `${humanizeCode(gapReason || cursorStatus)} — reload to start from the latest events.`;
}
