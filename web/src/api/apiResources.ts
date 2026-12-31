import { useEffect } from "react";
import { initNavigationMap } from "@skyhook-io/k8s-ui/utils/navigation";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { APIResource } from "../types";
import { fetchJSON, isStillLoadingError } from "./client";
import { getApiBase } from "./config";

const definitionPollDeadlines = new WeakMap<object, number>();

// Re-export pure functions from package
export {
  categorizeResources,
  CORE_RESOURCES,
  findAPIResourceForRoute,
  formatGroupName,
  shortenGroupName,
  getKindLabel,
  getKindPlural,
} from "@skyhook-io/k8s-ui";
export type { ResourceCategory } from "@skyhook-io/k8s-ui";

// Known GitOps navigation identities, not installation or CRD-existence evidence.
export const GITOPS_KINDS: APIResource[] = [
  { name: 'applications', kind: 'Application', group: 'argoproj.io', version: 'v1alpha1', namespaced: true, verbs: ['list', 'get'], isCrd: true },
  { name: 'applicationsets', kind: 'ApplicationSet', group: 'argoproj.io', version: 'v1alpha1', namespaced: true, verbs: ['list', 'get'], isCrd: true },
  { name: 'appprojects', kind: 'AppProject', group: 'argoproj.io', version: 'v1alpha1', namespaced: true, verbs: ['list', 'get'], isCrd: true },
  { name: 'kustomizations', kind: 'Kustomization', group: 'kustomize.toolkit.fluxcd.io', version: 'v1', namespaced: true, verbs: ['list', 'get'], isCrd: true },
  { name: 'helmreleases', kind: 'HelmRelease', group: 'helm.toolkit.fluxcd.io', version: 'v2', namespaced: true, verbs: ['list', 'get'], isCrd: true },
  { name: 'resourcesets', kind: 'ResourceSet', group: 'fluxcd.controlplane.io', version: 'v1', namespaced: true, verbs: ['list', 'get'], isCrd: true },
  { name: 'gitrepositories', kind: 'GitRepository', group: 'source.toolkit.fluxcd.io', version: 'v1', namespaced: true, verbs: ['list', 'get'], isCrd: true },
  { name: 'ocirepositories', kind: 'OCIRepository', group: 'source.toolkit.fluxcd.io', version: 'v1beta2', namespaced: true, verbs: ['list', 'get'], isCrd: true },
  { name: 'helmrepositories', kind: 'HelmRepository', group: 'source.toolkit.fluxcd.io', version: 'v1', namespaced: true, verbs: ['list', 'get'], isCrd: true },
  { name: 'alerts', kind: 'Alert', group: 'notification.toolkit.fluxcd.io', version: 'v1beta3', namespaced: true, verbs: ['list', 'get'], isCrd: true },
]


// Pending answers in the catalog's current fetch, keyed by API base.
const pendingRetries = new Map<string, number>();

// Fetch all API resources from the cluster
export function useAPIResources() {
  // Keep retrying while Radar says discovery is still running; every other
  // error follows the host's QueryClient retry policy.
  const queryClient = useQueryClient();
  const apiBase = getApiBase();
  const queryKey = apiBase === "/api" ? ["api-resources"] : ["api-resources", apiBase];
  const hostRetry = queryClient.getQueryDefaults(["api-resources"]).retry ?? queryClient.getDefaultOptions().queries?.retry;
  const result = useQuery<APIResource[]>({
    queryKey,
    queryFn: ({ signal }) => fetchJSON("/api-resources", signal, apiBase),
    retry: (count, error) => {
      // TanStack counts every failure in a fetch; pending answers aren't
      // failures, so they must not use up the host's budget for real ones.
      if (count === 0) pendingRetries.set(apiBase, 0);
      if (isStillLoadingError(error)) {
        pendingRetries.set(apiBase, (pendingRetries.get(apiBase) ?? 0) + 1);
        return true;
      }
      const failures = count - (pendingRetries.get(apiBase) ?? 0);
      if (typeof hostRetry === "function") return hostRetry(failures, error);
      if (typeof hostRetry === "number") return failures < hostRetry;
      return hostRetry ?? failures < 3;
    },
    staleTime: 5 * 60 * 1000, // 5 minutes - resources don't change often
    refetchInterval: (query) => {
      const state = query.state.data?.find(resource =>
        resource.group === "apiextensions.k8s.io" && resource.name === "customresourcedefinitions")?.observation?.state;
      if (state !== "unwatched" && state !== "syncing") {
        definitionPollDeadlines.delete(query);
        return false;
      }
      let deadline = definitionPollDeadlines.get(query);
      if (deadline === undefined) {
        deadline = Date.now() + 2 * 60 * 1000;
        definitionPollDeadlines.set(query, deadline);
      }
      return Date.now() < deadline ? 3000 : false;
    },
  });
  useEffect(() => {
    // Route identities survive a failed refresh; permission-dependent links do not.
    const actual = result.isError
      ? (result.data ?? []).map(resource => ({ ...resource, definitionName: undefined }))
      : result.data ?? [];
    const knownOnly = GITOPS_KINDS.filter(known => !actual.some(resource =>
      resource.group === known.group && (resource.kind === known.kind || resource.name === known.name)));
    initNavigationMap([...actual, ...knownOnly]);
  }, [result.data, result.isError]);
  return result;
}

// The report families the server watches (reportGroups in
// internal/k8s/policy_reports.go): the wgpolicyk8s.io working-group API and
// its openreports.io successor, which names the same resources differently.
const POLICY_REPORT_RESOURCES: Record<string, readonly string[]> = {
  "wgpolicyk8s.io": ["policyreports", "clusterpolicyreports"],
  "openreports.io": ["reports", "clusterreports"],
};

export function hasPolicyReports(resources: APIResource[] | undefined): boolean {
  return (
    resources?.some((resource) =>
      POLICY_REPORT_RESOURCES[resource.group]?.includes(resource.name),
    ) ?? false
  );
}

export function hasKarpenterNodePools(
  resources: APIResource[] | undefined,
): boolean {
  return (
    resources?.some(
      (resource) =>
        resource.name === "nodepools" &&
        resource.group === "karpenter.sh" &&
        resource.verbs?.includes("list"),
    ) ?? false
  );
}

// Whether the Capacity screens are reachable for this caller — the gate on
// links and entry points into them. The per-request capability is authoritative
// once it has resolved discovery + RBAC: available opens, denied/not_detected
// closes (an RBAC-denied user would otherwise land on a 403 page). While the
// capability is still syncing pre-discovery (cluster connecting), fall back to
// the discovery signal so entry points don't flicker.
export function karpenterCapacityAvailable(
  capability: { state: string } | undefined,
  apiResources: APIResource[] | undefined,
): boolean {
  if (capability?.state === "available") return true;
  if (capability?.state === "denied" || capability?.state === "not_detected")
    return false;
  return hasKarpenterNodePools(apiResources);
}
