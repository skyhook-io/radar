import { createContext, useContext } from 'react';
import type { ReactNode } from 'react';

/**
 * Per-cluster destinations an embedded host can take over with its own
 * fleet-scoped pages. See `fleetTakeoverHref`. 'issues' | 'gitops' | 'checks'
 * are also Radar view names. 'rightsizing' takes over /cost/rightsizing; 'certs' is
 * card-only (Radar has no certs view).
 */
export type FleetTakeoverTarget = 'issues' | 'gitops' | 'checks' | 'certs' | 'rightsizing';

/** Feature IDs an embedding host can turn off for the current user. */
export type DisabledFeature = 'cost' | 'capacity' | 'checks' | 'traffic' | 'gpus';

export interface CrossClusterManagerRef {
  kind: string;
  group: string;
  namespace: string;
  name: string;
  annotations?: Record<string, string>;
}

export interface CrossClusterManager {
  managementCluster: { id: string; name: string };
  profile: { kind: string; name: string; namespace: string };
  clusterSummary: { namespace: string; name: string };
  registeredAs: { namespace: string; name: string };
  match: 'exact' | 'inferred' | 'annotated';
  evidence: 'provisioned' | 'managing' | 'conflict' | 'failed' | 'dryRun' | 'paused' | 'removing';
  message?: string;
  href: string;
}

export interface GitOpsDetailRouteTarget {
  kind: string;
  group?: string;
  namespace?: string;
  name: string;
  target?: string;
  tab?: string;
  hash?: string;
}

export interface NavCustomization {
  /** Radar Hub owns all chrome; Radar renders only the active view. */
  embedded?: boolean;
  /**
   * Features turned off for the current user (e.g. by Radar Cloud's per-role
   * feature access settings). Matching Home cards/rows/links and Applications'
   * Cost tab are omitted, and in-app routes for disabled features render a
   * "Not available" empty state instead of fetching. Rightsizing stays
   * available when 'cost' is disabled: the workload `cost` tab keeps its id,
   * is labelled "Rightsizing", and renders only the rightsizing panel.
   */
  disabledFeatures?: Array<DisabledFeature>;
  /** Looks up Sveltos delivery evidence on management clusters visible to the host's caller. */
  crossClusterManagers?: (ref: CrossClusterManagerRef) => Promise<CrossClusterManager[]>;
  /** The host's metrics status endpoint explicitly identifies the rightsizing provider. */
  rightsizingProviderStatus?: boolean;
  /**
   * When set, a "Compare across clusters" option is added to the Compare
   * button in resource action bars. The host returns the URL that should
   * be navigated to (via window.location.assign — typically a hub fleet
   * route). Standalone Radar omits this and the compare action stays
   * single-cluster.
   */
  crossClusterCompareHref?: (ref: {
    kind: string;
    namespace: string;
    name: string;
    group?: string;
  }) => string;
  /**
   * Lets an embedded host (e.g. Radar Cloud) take over selected per-cluster
   * destinations with its OWN fleet pages scoped to this cluster, instead of
   * Radar rendering them inline. Given a semantic target the host returns the
   * URL to navigate to, or `undefined`/omits the hook to let Radar render its
   * own view as usual (standalone OSS does the latter for everything).
   *
   * This is how the Home dashboard's "fleet-shaped" cards reach the host's
   * canonical surfaces rather than a second, diverging per-cluster copy:
   *   - 'issues'  → the Active Issues panel + cluster-health issues count
   *   - 'gitops'  → the GitOps controllers card
   *   - 'checks'  → the Cluster Audit card (and any route to /audit)
   *   - 'certs'   → the Certificate Health card
   *   - 'rightsizing' → the workload scan; the host receives its router search to retain scope
   *
   * View-shaped targets (issues / gitops / checks) are honored for every entry:
   * in-app nav (Home cards, ⌘K, "view all") hands straight to the host from
   * `setMainView` via `onHostNavigate` (smooth same-document hand-off, no
   * intermediate /<view> mount); a direct /<view> URL (bookmark/deep link)
   * funnels through a redirect effect that uses `window.location.replace` so
   * the transient URL stays out of history. 'certs' has no Radar view, so only
   * the card consults it. `onHostNavigate` is optional — without it everything
   * falls back to `window.location` (a hard reload).
   */
  fleetTakeoverHref?: (target: FleetTakeoverTarget, search?: string) => string | undefined;
  /**
   * Resolves a structured Sveltos GitOps detail target (`ClusterProfile`,
   * `Profile`, `SveltosCluster`, or Cluster API `Cluster`) to a host-owned URL
   * (such as Hub's controller-scoped `/gitops/detail/<clusterId>/...`).
   * Handed to `onHostNavigate` when provided, or `window.location.assign`.
   * Applies to Sveltos targets only; Argo CD and Flux links keep Radar's
   * built-in routes and navigation context (`namespaces`, `ai-run`).
   */
  resolveGitOpsDetailRoute?: (target: GitOpsDetailRouteTarget) => string;
  /**
   * Optional smooth navigator for host-owned URLs. When the host takes a
   * destination over (`fleetTakeoverHref`, `crossClusterCompareHref`), Radar
   * would otherwise hand off via `window.location` — a full document reload
   * that cold-boots the host (white flash, re-auth, chrome teardown). A host
   * that can navigate SAME-DOCUMENT (e.g. Radar Cloud's cross-tree swap with a
   * View Transition) passes this so the hand-off morphs instead of reloading.
   * Omitted → Radar falls back to `window.location` (hard nav), so standalone
   * OSS / other hosts are unaffected.
   */
  onHostNavigate?: (url: string) => void;
}

const NavCustomizationContext = createContext<NavCustomization>({});

export function NavCustomizationProvider({
  value,
  children,
}: {
  value: NavCustomization | undefined;
  children: ReactNode;
}) {
  return (
    <NavCustomizationContext.Provider value={value ?? {}}>
      {children}
    </NavCustomizationContext.Provider>
  );
}

export function useNavCustomization(): NavCustomization {
  return useContext(NavCustomizationContext);
}

export function useIsFeatureDisabled(feature: DisabledFeature): boolean {
  const { disabledFeatures } = useNavCustomization();
  return disabledFeatures?.includes(feature) ?? false;
}
