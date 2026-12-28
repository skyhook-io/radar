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
    .replace(/([a-z0-9])([A-Z])/g, "$1 $2");
  if (!words) return "Capacity signal";
  return `${words.charAt(0).toUpperCase()}${words.slice(1)}`
    .replaceAll("Nodeclass", "NodeClass")
    .replaceAll("Node Class", "NodeClass")
    .replaceAll("Node Pool", "NodePool");
}
