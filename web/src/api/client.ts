import { hasPrometheusCharts, metricsSourceChecking, metricsSourceUnavailable } from './prometheusCharts'
import type { MetalLBAnnouncements } from '@skyhook-io/k8s-ui/components/resources/resource-utils-metallb'
import type { ServicePodCounts } from '@skyhook-io/k8s-ui/components/resources/resource-utils'
import type { RightsizingRow, WorkloadRightsizingEvidence } from '@skyhook-io/k8s-ui/types/rightsizing'
import { followSwitch, switchFinished, switchInProgress, type ContextSwitchOperation } from './contextSwitch'
import { createListRefetchInterval, normalizeResourceList, type ResourceListBody, type ResourceListResult } from './resourceLists'
import type { CascadeDetail } from '@skyhook-io/k8s-ui/components/ui/ForceDeleteConfirmDialog'
import type { AccessReason, DeleteAccess } from '@skyhook-io/k8s-ui/types'
import { canonicalResourceGroup } from '@skyhook-io/k8s-ui/utils/api-resources'
import { isBlockedInRadarError } from '@skyhook-io/k8s-ui/types/fetch-error'
import { pluralize } from '@skyhook-io/k8s-ui/utils/pluralize'
import type { ReadGap, ReadNameSet } from '@skyhook-io/k8s-ui/types/read-coverage'
import type { ClusterScope } from '@skyhook-io/k8s-ui/types/cluster-scope'
import type { WorkloadHistoryCoverage } from '@skyhook-io/k8s-ui/utils/workload-history-notes'
import { knownKindForPluralWithGroup, pluralToKind } from '@skyhook-io/k8s-ui/utils/navigation'
import { useEffect, useRef, useCallback, useMemo, useState } from 'react'
import { argoSyncOptionsForRequest, issueOccurrence, issueRowKey, radarCapabilityCopy, type IssueRowChange } from '@skyhook-io/k8s-ui'
import { useClusterConnected } from '../context/clusterConnected'
import { dashboardClusterLoadState } from '../types/clusterLoadState'
import type { KueueAdmissionResponse, KueuePositionResponse } from '@skyhook-io/k8s-ui/types/scheduling'
import type { KueueQueueMembership, KueueQueueWorkloadsResponse } from '@skyhook-io/k8s-ui/types/kueue-queues'
import { kueueQueueRetryable } from '@skyhook-io/k8s-ui/utils/kueue-queue-workloads'
import { canonicalReadCode, readActionFor } from '@skyhook-io/k8s-ui/utils/read-actions'
import type { SearchCoverage } from '@skyhook-io/k8s-ui/types/read-coverage'
import type { GitOpsWriteEvidence } from '@skyhook-io/k8s-ui/utils/gitops-write-guard'
import { isAmbiguousSubmitError, type SubmittedWorkflow, type WorkflowTemplateSubmission } from '@skyhook-io/k8s-ui/utils/workflow-template-submit'
import type {
  AppHistory,
  AppRow,
  ArgoSyncOpts,
  CapacityActivityResponse,
  CapacityDemandResponse,
  CapacityDemandState,
  CapacityMemberListResponse,
  CapacityMemberType,
  CapacityOverviewResponse,
  CapacityPoolDetailResponse,
  CapacityPoolListResponse,
  ClusterChaosContext,
  NamespaceCollection,
  NodeAllocatedResources,
  NodePodSumCoverage,
  TopNodeMetrics,
  SetWorkloadImagesResult,
  WorkloadImageInventory,
  WorkloadImageUpdate,
  YamlDocumentIdentity,
  YamlSchemaLoadResult,
} from '@skyhook-io/k8s-ui'
import { focusManager, onlineManager, useInfiniteQuery, useIsFetching, useQuery, useMutation, useQueryClient, skipToken, type QueryClient } from '@tanstack/react-query'
import { showApiError, showApiSuccess, showApiNotice } from '../components/ui/Toast'
import { useIsAuthEnabled, useNamespacedCapabilities } from '../contexts/CapabilitiesContext'
import { applyTabPick, cleanPick, ownsTabPick, pruneTabPick, withActives, writeTabPick } from '../utils/namespacePick'
import { parseContextName } from '../utils/context-name'
import type {
  Topology,
  ClusterInfo,
  Capabilities,
  ContextInfo,
  Namespace,
  TimelineEvent,
  TimeRange,
  ResourceWithRelationships,
  HelmInventory,
  HelmRelease,
  HelmReleaseDetail,
  ObservedHelmReleaseDetail,
  HelmValues,
  ManifestDiff,
  NotesDiff,
  HooksDiff,
  ResourceDiff,
  UpgradeInfo,
  BatchUpgradeInfo,
  ChartSourceCandidate,
  SourceUpgradeSelection,
  ChartSourceStatus,
  ValuesDiff,
  ValuesPreviewResponse,
  HelmRepository,
  ChartSearchResult,
  ChartDetail,
  InstallChartRequest,
  ArtifactHubSearchResult,
  ArtifactHubChartDetail,
  GitOpsResourceTree,
  GitOpsInsight,
  GitOpsInsightRef,
  GitOpsResourceDiff,
  ArgoRevisionMetadata,
  PodEnvironmentResponse,
  PodEnvironmentRevealResponse,
} from '../types'
import type { GitOpsOperationResponse } from '../types/gitops'
import type { GitOpsOutsideChange, GitOpsOutsideChanges } from '@skyhook-io/k8s-ui/types/gitops-outside'
import { apiUrl, automaticRequestHeaders, getApiBase, getAuthHeaders, getCredentialsMode, getBasename, routePath, stripBasename } from './config'
import { CONNECTION_HEADER, connectionHeaderValue, useCurrentConnectionId } from './connectionBinding'
import { GitOpsActionError, httpStatusMessage, markShownInline, readErrorBody, readErrorResponse, type ErrorBody } from './httpErrors'
import {
  isRadarFeatureUnsupported,
  RadarFeatureUnsupportedError,
  guardRadarFeature,
  radarControlBlocked,
  radarControlBlockedReason,
  radarFeatureSupport,
  radarUpgradeRequirement,
  shouldRetryRadarQuery,
  type RadarFeature,
} from './radarFeatures'
import { useRadarUpgradeHost } from '../context/RadarUpgradeHost'
import { useIsFeatureDisabled } from '../context/NavCustomization'
import { isGitOpsActionTarget, gitOpsActionPermissions, gitOpsDisabledReasons, type GitOpsActionCapabilities } from './gitOpsPermissions'
import { apiVersionToGroup } from '../utils/navigation'
import type { CloudHintEntry } from '../components/cloudHints/cloudHints'
import { isBadgeWorthy } from '../utils/auditBadges'
import type { DeploymentMode } from '../types'

// Auto-refresh cadences (ms) — named constants for each polled hook's
// refetchInterval below, so the poll rate reads clearly at each call site.
const DASHBOARD_REFRESH_INTERVAL_MS = 30_000;
// Home's Helm card reads every release record, and may search every readable object, each
// time; once a minute is enough for a card, even while the inventory is still settling.
const HELM_HOME_REFRESH_INTERVAL_MS = 60_000;
const AUDIT_REFRESH_INTERVAL_MS = 60_000;
const ISSUES_REFRESH_INTERVAL_MS = 30_000;
// While Radar is still loading part of the cluster, the answer changes within
// seconds, so the loading state shouldn't outlive the load by a whole cycle.
const WARMUP_REFRESH_INTERVAL_MS = 5_000;
const COST_REFRESH_INTERVAL_MS = 60_000;
const CAPACITY_REFRESH_INTERVAL_MS = 30_000;
const COST_DISCOVERY_RETRY_INTERVAL_MS = 5_000;
export const COST_DISCOVERY_GRACE_MS = 30_000;
const COST_TREND_REFRESH_INTERVAL_MS = 120_000;
const CHANGES_REFRESH_INTERVAL_MS = 60_000;
const APPLICATIONS_REFRESH_INTERVAL_MS = 60_000;

// Throttle window for the OIDC login redirect. On first paint (and again on
// mid-session session expiry) many protected /api/* requests can 401 in the same
// tick; without a guard each 401 independently navigates to /auth/login, and each
// /auth/login regenerates the single radar_oidc_state cookie — so callbacks from
// earlier redirects fail state validation (or get their token exchange canceled)
// and the login loops until one happens to win. A short time gate collapses the
// burst to one navigation while still self-recovering if that navigation is
// canceled or the page is restored from bfcache (module/JS-realm state survives
// bfcache, so a plain latch would stick). Mirrors the proxy branch's reload
// throttle below.
const OIDC_LOGIN_REDIRECT_THROTTLE_MS = 5000;
const OIDC_LOGIN_REDIRECT_KEY = "radar_oidc_login_redirect";

// In-memory fallback for when sessionStorage is unavailable (private mode,
// sandboxed/blocked storage). A timestamp, not a boolean latch, so it still
// self-heals within the throttle window instead of sticking.
let lastOidcLoginRedirectAt = 0;

// Fail open: if reading storage throws, fall back to the in-memory timestamp so
// the redirect still fires. Otherwise the 401 handler would reject before
// redirecting and strand the user on a "not signed in" screen.
function lastOidcLoginRedirect(): number {
  try {
    const stored = sessionStorage.getItem(OIDC_LOGIN_REDIRECT_KEY);
    if (stored) {
      const parsed = parseInt(stored);
      if (!Number.isNaN(parsed)) return parsed;
    }
  } catch {
    /* storage blocked — use the in-memory fallback */
  }
  return lastOidcLoginRedirectAt;
}

function markOidcLoginRedirect(now: number): void {
  lastOidcLoginRedirectAt = now;
  try {
    sessionStorage.setItem(OIDC_LOGIN_REDIRECT_KEY, String(now));
  } catch {
    /* best-effort — the in-memory fallback still throttles this realm */
  }
}

// Wrapper around fetch that always includes credentials (for session cookies)
// and handles 401 responses globally. Merges caller-provided headers with
// auth headers from the config module so library consumers (Radar Hub) can
// inject Authorization bearer tokens without each call site knowing.
export function apiFetch(
  input: RequestInfo | URL,
  init?: RequestInit,
): Promise<Response> {
  const headers = new Headers(init?.headers);
  for (const [k, v] of Object.entries(getAuthHeaders())) {
    if (!headers.has(k)) headers.set(k, v);
  }
  // Name the connection this tab is on, so the server can refuse a write
  // meant for a cluster it no longer serves (see connectionBinding.ts).
  const connection = connectionHeaderValue();
  if (connection && !headers.has(CONNECTION_HEADER)) headers.set(CONNECTION_HEADER, connection);
  return fetch(input, {
    credentials: getCredentialsMode(),
    ...init,
    headers,
  }).then(async (response) => {
    const authPrefix = `${getBasename()}/auth`;
    if (
      response.status === 401 &&
      !window.location.pathname.startsWith(authPrefix)
    ) {
      let authMode: string | undefined;
      let errorCode: string | undefined;
      let registryType: string | undefined;
      try {
        const body = await response.clone().json();
        authMode = body.authMode;
        registryType = body.registryType;
        if (typeof body.code === "string") errorCode = body.code;
      } catch {
        console.warn("Authentication required (unable to determine auth mode)");
      }

      // Not an expired session: the action needs a user identity, or an image's
      // registry needs credentials. The caller shows the error.
      if (!authMode && (errorCode === "identity_required" || registryType)) {
        return response;
      }

      // Save current location so user returns to where they were after re-auth.
      // Stored basename-relative: the restore path replays it through React
      // Router's navigate(), which re-applies the basename itself.
      // Editor draft is auto-saved by EditableYamlView via sessionStorage.
      try {
        sessionStorage.setItem(
          'radar_return_path',
          stripBasename(window.location.pathname) + window.location.search,
        );
      } catch {
        /* best-effort */
      }

      if (authMode === "oidc") {
        // Only the first 401 in a burst navigates; concurrent 401s within the
        // window are suppressed so they don't rotate radar_oidc_state. The gate
        // is time-based, so a canceled navigation or bfcache Back re-auths on the
        // next 401 instead of stalling until a hard reload.
        const now = Date.now();
        if (now - lastOidcLoginRedirect() > OIDC_LOGIN_REDIRECT_THROTTLE_MS) {
          markOidcLoginRedirect(now);
          window.location.href = routePath("/auth/login");
        }
      } else {
        // Proxy mode or unknown — reload is safe for both (proxy re-injects headers,
        // unknown avoids redirecting to /auth/login which doesn't exist in proxy mode).
        // Guard against infinite reload if proxy is misconfigured and keeps returning 401.
        const lastReload = sessionStorage.getItem("radar_proxy_reload");
        const now = Date.now();
        if (!lastReload || now - parseInt(lastReload) > 5000) {
          try {
            sessionStorage.setItem("radar_proxy_reload", String(now));
          } catch {
            /* best-effort */
          }
          window.location.reload();
        }
      }
    }
    return response;
  });
}

// ApiError preserves HTTP status code for callers to distinguish 403/404/500 etc.
export class ApiError extends Error {
  status: number;
  data?: Record<string, unknown>;
  /** The router has no such route: chi's own 404, not a handler's. See isUnknownRouteResponse. */
  unknownRoute: boolean;
  constructor(
    message: string,
    status: number,
    data?: Record<string, unknown>,
    options?: { unknownRoute?: boolean },
  ) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.data = data;
    this.unknownRoute = options?.unknownRoute ?? false;
  }
}

export function shouldRetryReplacedMember(failureCount: number, error: unknown): boolean {
  return failureCount < 1 && error instanceof ApiError && (error.status === 409 || error.status === 503);
}

export function isForbiddenError(error: unknown): boolean {
  return error instanceof ApiError && error.status === 403;
}

// Answers that won't change on the next poll: a rejected request, a denial, a
// missing or recreated root. A 401 (an expired session) can recover.
export function isStableClientError(error: unknown): boolean {
  return error instanceof ApiError && [400, 403, 404, 409].includes(error.status)
}

// An owner-UID query stops polling on an answer that will repeat; a recreated
// root recovers when its new UID changes the query key.
export function workloadPodsRefetchInterval(error: unknown, options?: { ownerUID?: string; refetchInterval?: number | false }): number | false {
  return options?.ownerUID && isStableClientError(error) ? false : options?.refetchInterval ?? false
}

export function isNotFoundError(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404;
}

/**
 * The server's explanation when it refused a request because the browser
 * reported it came from another site, or undefined for any other error.
 */
export function crossOriginRefusalMessage(error: unknown): string | undefined {
  return error instanceof ApiError && error.data?.error_code === "cross_origin_refused"
    ? error.message
    : undefined;
}

export function isCapacityCursorInvalidError(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.data?.error_code === "capacity_cursor_invalid"
  );
}

export function shouldRetryCapacityQuery(
  failureCount: number,
  error: unknown,
): boolean {
  if (error instanceof RadarFeatureUnsupportedError) return false;
  if (
    error instanceof ApiError &&
    (error.status === 400 || error.status === 403 || error.status === 404)
  )
    return false;
  return failureCount < 3;
}

// isKindSyncPending matches the 503 the resource read handlers return while a
// kind's informer is still completing its initial sync — the caller should
// keep polling, not surface an error.
export function isKindSyncPending(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.status === 503 &&
    error.data?.error_code === "kind_sync_pending"
  );
}

// isClusterConnecting matches the 503 the server returns while the whole
// connection is still being established (no cache handle for this surface
// yet) — like kind_sync_pending, a keep-polling signal, not an error.
export function isClusterConnecting(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.status === 503 &&
    error.data?.error_code === "cluster_connecting"
  );
}

// isStillLoadingError groups the two retryable "the cluster is warming up"
// signals every resource surface should sit out in a loading state.
export function isStillLoadingError(error: unknown): boolean {
  return isKindSyncPending(error) || isClusterConnecting(error);
}

// isKindSyncFailed matches a kind that missed its sync deadline. Radar keeps
// loading it, so a later reload may succeed, but retrying at once won't —
// show the error. Older Radars spelled the code kind_sync_failed.
export function isKindSyncFailed(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.status === 503 &&
    canonicalReadCode(error.data?.error_code) === "kind_sync_timed_out"
  );
}

// timelineDatabaseError returns the driver's error when a timeline read failed
// because Radar can't connect to its PostgreSQL database, and null for any other
// failure. The server redacts the password before it sends the error.
export function timelineDatabaseError(error: unknown): string | null {
  if (
    !(error instanceof ApiError) ||
    error.status !== 503 ||
    error.data?.error_code !== "timeline_database_unreachable"
  )
    return null;
  const detail = error.data.detail;
  return typeof detail === "string" ? detail : "";
}

// SyncKindState / SyncStatusSnapshot mirror k8score's SyncSnapshot — attached
// to the connection-status payload while the initial informer sync is running.
export interface SyncKindState {
  kind: string;
  key: string;
  synced: boolean;
  deferred: boolean;
  // Terminal: the kind's sync deadline fired without completing.
  failed?: boolean;
}

export interface SyncStatusSnapshot {
  phase: string;
  criticalTotal: number;
  criticalSynced: number;
  deferredTotal: number;
  deferredSynced: number;
  kinds: SyncKindState[];
}

const METRICS_API_GROUP_TOKENS = ["metrics", "k8s", "io"] as const;

function mentionsMetricsAPIGroup(message: string): boolean {
  const tokens = message.split(/[^a-z0-9]+/).filter(Boolean);
  return tokens.some(
    (token, index) =>
      token === METRICS_API_GROUP_TOKENS[0] &&
      tokens[index + 1] === METRICS_API_GROUP_TOKENS[1] &&
      tokens[index + 2] === METRICS_API_GROUP_TOKENS[2],
  );
}

function hasMetricsUnavailablePhrase(message: string): boolean {
  return (
    message.includes("may not be installed") ||
    message.includes("not found") ||
    message.includes("could not find the requested resource") ||
    message.includes("no matches for kind") ||
    message.includes("no resource matches") ||
    message.includes("no metrics known") ||
    message.includes("not available") ||
    message.includes("unable to fetch metrics") ||
    message.includes("currently unable to handle the request")
  );
}

export function isMetricsUnavailableError(error: unknown): boolean {
  if (!(error instanceof ApiError)) return false;
  if (error.status !== 404 && error.status !== 500) return false;
  return [error.message, error.data?.error].some((message) => {
    if (typeof message !== "string") return false;
    const normalized = message.toLowerCase();
    const hasMetricsSignal =
      normalized.includes("metrics-server") ||
      mentionsMetricsAPIGroup(normalized) ||
      normalized.includes("pod metrics") ||
      normalized.includes("node metrics");
    return hasMetricsSignal && hasMetricsUnavailablePhrase(normalized);
  });
}

export async function fetchJSON<T>(
  path: string,
  init?: RequestInit | AbortSignal,
  baseOverride?: string,
): Promise<T> {
  const requestInit = init instanceof AbortSignal ? { signal: init } : init;
  const base = baseOverride ?? getApiBase();
  const response = await apiFetch(`${base}${path}`, requestInit);
  if (!response.ok) {
    const { body, unknownRoute } = await readErrorResponse(response);
    throw new ApiError(
      body.error || httpStatusMessage(response.status, response.statusText),
      response.status,
      body,
      { unknownRoute },
    );
  }
  return response.json();
}

// ============================================================================
// Dashboard
// ============================================================================

export interface DashboardCluster {
  // Kubeconfig context, or "in-cluster". The kubeconfig cluster entry is in
  // kubeconfigCluster.
  name: string;
  // Kubeconfig cluster entry the context points at; several contexts can
  // share one. Absent in in-cluster mode and from older Radar.
  kubeconfigCluster?: string;
  platform: string;
  version: string;
  connected: boolean;
  // Newest Kubernetes minor the upgrade-impact catalog covers (e.g. "1.37").
  // Static catalog fact — safe to compare against `version` without a scan.
  upgradeReviewedThrough?: string;
}

export interface DashboardHealth {
  healthy: number;
  warning: number;
  error: number;
  warningEvents: number;
}

export interface DashboardProblem {
  kind: string;
  namespace: string;
  name: string;
  group?: string;
  severity: "critical" | "high" | "medium" | "warning" | "info";
  reason: string;
  message: string;
  age: string;
  ageSeconds: number;
  duration: string;
  durationSeconds: number;
  onsetUnknown?: boolean;
  podCount?: number;
}

export interface WorkloadCount {
  total: number;
  ready: number;
  unready: number;
}

export interface DashboardMetrics {
  cpu?: MetricSummary;
  memory?: MetricSummary;
  // When false, only requests/capacity are meaningful — live usage (from
  // metrics-server) is unavailable and usage fields are zero.
  usageAvailable: boolean;
  // Namespaces whose pods were summed into requestsMillis/requestPercent.
  // Omitted when requests cover the whole cluster or from an older Radar.
  requestsNamespaces?: ReadNameSet;
  // The caller may list Pods nowhere in scope: the request fields are 0 because
  // nothing was summed, so requests are unknown.
  requestsUnavailable?: boolean;
  // Pods are still loading: the request fields are zeros, not a measurement.
  requestsLoading?: boolean;
  // The Pods read failed: the request fields are zeros, not a measurement.
  requestsFailed?: boolean;
  // Ready nodes with no metrics-server sample; their usage is missing, so in use is a floor.
  usageMissingNodes?: number;
  // Nodes left out of usage because they are not Ready or only just joined;
  // capacity still counts them, so the in-use share is a lower bound.
  usageUnreportedNodes?: number;
}

export interface MetricSummary {
  usageMillis: number;
  requestsMillis: number;
  capacityMillis: number;
  usagePercent: number;
  requestPercent: number;
}

export interface DashboardResourceCounts {
  pods: {
    total: number;
    running: number;
    pending: number;
    failed: number;
    succeeded: number;
  };
  deployments: { total: number; available: number; unavailable: number; scaledToZero?: number };
  statefulSets: WorkloadCount;
  daemonSets: WorkloadCount;
  services: number;
  ingresses: number;
  gateways?: number;
  routes?: number;
  nodes: { total: number; ready: number; notReady: number; cordoned: number; removing?: number; removingUnhealthy?: number };
  namespaces: number;
  jobs: { total: number; active: number; succeeded: number; failed: number };
  cronJobs: { total: number; active: number; suspended: number };
  configMaps: number;
  secrets: number;
  pvcs: { total: number; bound: number; pending: number; unbound: number };
  restricted?: string[]; // Resource kinds the user cannot list due to RBAC
  // Pods were counted in only some namespaces of the scope: pod figures are floors.
  podsPartial?: boolean;
  // The Pods read failed: pod figures are zeros, not a count.
  podsFailed?: boolean;
  // Kinds whose permission check errored, so whether they can be listed is unknown.
  accessUnchecked?: string[];
}

export interface DashboardChange {
  kind: string;
  namespace: string;
  name: string;
  changeType: string;
  summary: string;
  timestamp: string;
}

export type NodeFleetBucket = 'ready' | 'notReady' | 'cordoned' | 'removing';

export interface DashboardNodePools {
  // At most 12 pools, those with an unhealthy node first, then the largest.
  pools: DashboardNodePool[];
  poolCount: number;
  podsAllocatable: number;
  // Nodes, in every pool, not ready, being removed while unhealthy, or under pressure; each once.
  unhealthy: number;
}

export interface DashboardNodePool {
  // The Capacity group ID when the Capacity views recognize the pool.
  id: string;
  name: string;
  // What named the pool; role and machineType group nodes that carry no pool label. Absent from older Radar.
  source?: 'label' | 'role' | 'machineType' | 'none';
  instanceTypes: string[];
  instanceTypeCount: number;
  versions: string[];
  karpenter: boolean;
  counts: { total: number; ready: number; notReady: number; cordoned: number; removing: number; removingUnhealthy: number };
  // Overlaps the counts: a Ready node can be under pressure.
  pressure: number;
  // Not ready, being removed while unhealthy, or under pressure; each node once.
  unhealthy: number;
  cpuUsagePercent?: number;
  memoryUsagePercent?: number;
  // Millicores and MiB, like MetricSummary.
  cpuAllocatableMillis: number;
  memoryAllocatableMiB: number;
  cpuUsageMillis?: number;
  memoryUsageMiB?: number;
  // Nodes left out of the pool's usage (not Ready, or only just joined); set
  // even when no node reported, so usage can be absent with this above zero.
  usageUnreportedNodes?: number;
  // Ready nodes in the pool with no metrics-server sample; in use is then a floor.
  usageMissingNodes?: number;
  // Only for pools small enough to draw one by one.
  nodes?: { name: string; bucket: NodeFleetBucket; pressure?: boolean; cpuPercent?: number; memoryPercent?: number }[];
}

export interface DashboardTrafficSummary {
  source: string;
}

// Re-export shared types from k8s-ui — single source of truth
import type {
  AuditCardData,
  AuditFinding,
  ResourceGroup,
  CheckMeta,
  Check,
  Issue,
  IssueRecentChange,
  SchedulingBlockerSummary,
} from "@skyhook-io/k8s-ui";
export type DashboardAudit = AuditCardData;
export type { AuditFinding, ResourceGroup, CheckMeta, Check };

export interface AuditResponse {
  missingInputs?: string[];
  // Absent on a Radar that predates the per-resource opt-out.
  ignoreChecksAnnotation?: string;
  namespaceIgnoreChecks?: boolean;
  // checkID → namespace → resources whose findings the annotation hid.
  annotationIgnoredByNamespace?: Record<string, Record<string, number>>;
  summary: DashboardAudit;
  findings: AuditFinding[];
  groups: ResourceGroup[];
  checks: Record<string, CheckMeta>;
  // Remediation-queue rollup: findings grouped by check, prioritized. Present
  // on the non-raw scan (standalone + embedded per-cluster views); the Checks
  // queue renders this.
  groupedChecks?: Check[];
}

export type UpgradeReadinessVerdict = 'blocked' | 'warning' | 'review' | 'no_known_blockers' | 'unknown'
export type UpgradeReadinessLevel = 'blocker' | 'warning' | 'review'
export type UpgradeReadinessCheckStatus = 'passed' | 'blocked' | 'warning' | 'review' | 'unknown' | 'not_applicable'

export interface UpgradeReadinessResourceRef {
  group?: string
  kind: string
  namespace: string
  name: string
}

export interface UpgradeReadinessFinding {
  ruleID: string
  title: string
  level: UpgradeReadinessLevel
  resource?: UpgradeReadinessResourceRef
  managedBy?: UpgradeReadinessResourceRef
  evidence: { source: string; path: string; detail?: string }
  appliesFrom?: string
  impact: string
  remediation: string
  references: { title: string; url: string }[]
}

export interface UpgradeReadinessCheck {
  id: string
  category: string
  title: string
  status: UpgradeReadinessCheckStatus
  summary: string
  evidenceNote?: string
  caveat?: string
  scope: string
  inspected?: number
  appliesFrom?: string
  findings: UpgradeReadinessFinding[]
  references?: { title: string; url: string }[]
}

export interface UpgradeReadinessResponse {
  currentVersion: string
  targetVersion: string
  reviewedThrough: string
  // When the underlying scan ran. The server memoizes scans (~60s), so a
  // response can be older than the fetch that returned it — surface this,
  // not dataUpdatedAt, as the scan time.
  observedAt: string
  scanId: string
  fromCache?: boolean
  verdict: UpgradeReadinessVerdict
  summary: { blocked: number; warnings: number; reviews: number; passed: number; unknown: number; notApplicable: number; findings: number }
  checks: UpgradeReadinessCheck[]
  coverage: {
    source: 'live'
    state: 'complete' | 'partial' | 'no_access'
    unavailableKinds?: string[]
    scopedNamespaces?: string[]
    scopedKinds?: Record<string, string[]>
  }
}

export interface DashboardCertificateHealth {
  total: number;
  healthy: number;
  warning: number;
  critical: number;
  expired: number;
  // Secrets were readable in only some of the namespaces asked for.
  partial?: boolean;
  // No Secret and no cert-manager Certificate was read, so nothing was checked.
  unread?: boolean;
  // Every Secret left unread is in the namespace Radar protects from everyone.
  // An older Radar doesn't send it.
  onlyProtectedUnread?: boolean;
  // Certificates counted from cert-manager where TLS Secrets weren't read;
  // other TLS Secrets there stay unknown.
  certManager?: number;
  /** The certificates that expire first, expired ones included; up to five. */
  soonest?: { namespace: string; name: string; daysLeft: number }[];
}

export interface DashboardNamespaceRequests {
  namespaces: number;
  pods: number;
  cpuRequestMillis: number;
  memoryRequestBytes: number;
  cpuLimitMillis: number;
  memoryLimitBytes: number;
  /** Request neither CPU nor memory. */
  podsWithoutRequests: number;
  /** Leave CPU or memory unlimited somewhere, so the limit totals are a floor. */
  podsWithoutLimits: number;
  /** Pods in some namespaces weren't read; every figure may be short. */
  partial?: boolean;
  /** Absent when ResourceQuotas couldn't be read in every namespace summed. */
  quota?: { namespaces: number; cpuHardMillis: number; cpuUsedMillis: number; memoryHardBytes: number; memoryUsedBytes: number };
}

export interface DashboardNetworkPolicyCoverage {
  totalPolicies: number;
  stagedPolicies?: number;
  coveredWorkloads: number;
  coveredWorkloadsIfStaged?: number;
  totalWorkloads: number;
  // Workloads left out of totalWorkloads.
  ignoredNamespaceWorkloads?: number;
  hostNetworkWorkloads?: number;
  // Kubernetes kind and API group of the counted policies. Older Radars omit it.
  policyKinds?: { kind: string; group: string }[];
}

export interface DashboardGitOpsControllers {
  // Aggregate roll-up across all detected controllers. "unknown": some
  // controller namespaces' Pods couldn't be listed and nothing read was worse.
  status: "healthy" | "degraded" | "crashing" | "unknown";
  controllers: DashboardGitOpsController[];
  // Controller namespaces whose Pods the caller can't list. Older Radars omit it.
  unreadNamespaces?: string[];
  // Tools ("argocd", "fluxcd", "sveltos") whose controller namespace the caller can't list
  // Pods in, including one they can't see. Older Radars omit it.
  uncheckedTools?: string[];
}

export interface DashboardGitOpsController {
  name: string;
  tool: "argocd" | "fluxcd" | "sveltos";
  namespace: string;
  ready: number;
  total: number;
  // Per-controller status (aggregate is in the parent and excludes
  // 'pending' — it normalizes into 'degraded' there).
  status: "healthy" | "degraded" | "crashing" | "pending";
  // Reason for the crash when status === 'crashing'. Common values:
  // "CrashLoopBackOff", "Error". Empty for non-crashing states.
  crashReason?: string;
}

export interface DashboardResponse {
  cluster: DashboardCluster
  health: DashboardHealth
  problems: DashboardProblem[]
  resourceCounts: DashboardResourceCounts
  recentChanges: DashboardChange[]
  trafficSummary: DashboardTrafficSummary | null
  metrics: DashboardMetrics | null
  metricsServerAvailable: boolean
  certificateHealth: DashboardCertificateHealth | null
  networkPolicyCoverage: DashboardNetworkPolicyCoverage | null
  audit: DashboardAudit | null
  gitopsControllers: DashboardGitOpsControllers | null
  nodeVersionSkew: {
    versions: Record<string, string[]>;
    minVersion: string;
    maxVersion: string;
  } | null;
  // Absent when the caller can't list nodes, or from a Radar that predates it.
  nodePools?: DashboardNodePools;
  /** What the caller's Pods request; sent only when the caller can't list Nodes. */
  namespaceRequests?: DashboardNamespaceRequests;
  deferredLoading?: boolean; // True while deferred informers (secrets, events, etc.) are still syncing
  partialData?: string[]; // Resources still loading after the initial wait
  nodesFailed?: boolean; // The Node read failed (not still loading); node figures are absent
  nodesUncollected?: boolean; // The caller may list Nodes, but Radar holds none to count
  accessRestricted?: boolean; // True when user has no namespace access (RBAC)
}

export function useDashboard(
  namespaces: string[] = [],
  options?: { enabled?: boolean },
) {
  const params =
    namespaces.length > 0 ? `?namespaces=${namespaces.join(",")}` : "";
  return useQuery<DashboardResponse>({
    queryKey: ["dashboard", namespaces],
    queryFn: () => fetchJSON(`/dashboard${params}`),
    enabled: options?.enabled ?? true,
    staleTime: 15000, // 15 seconds
    refetchInterval: (query) =>
      dashboardClusterLoadState(query.state.data).loading ? WARMUP_REFRESH_INTERVAL_MS : DASHBOARD_REFRESH_INTERVAL_MS,
  });
}

// Best practices
export function useAudit(namespaces: string[] = []) {
  const checksDisabled = useIsFeatureDisabled("checks");
  const params =
    namespaces.length > 0 ? `?namespaces=${namespaces.join(",")}` : "";
  // Without the connection check a mounted view keeps polling a cluster that
  // is down.
  const connected = useClusterConnected();
  const queryClient = useQueryClient();
  return useQuery<AuditResponse>({
    queryKey: ["audit", namespaces],
    queryFn: async () => {
      const audit = await fetchJSON<AuditResponse>(`/audit${params}`);
      // Resource badges read the same scan through their own smaller query.
      // A fresher full scan has them refetch rather than show a different
      // answer: invalidating, unlike writing the projection, can't install an
      // older scan or one from before a context switch. An in-flight badges
      // request may predate this scan, and a first request isn't restarted by
      // invalidation, so it is cancelled first. This runs with the fetch, not
      // the view, so leaving the page mid-fetch doesn't skip it.
      const badges = ["audit", namespaces, "badges"];
      await queryClient.cancelQueries({ queryKey: badges, exact: true });
      void queryClient.invalidateQueries({ queryKey: badges, exact: true });
      return audit;
    },
    enabled: !checksDisabled && connected,
    staleTime: 30000,
    refetchInterval: AUDIT_REFRESH_INTERVAL_MS,
    placeholderData: (prev) => prev,
  });
}

export type AuditBadges = Pick<AuditResponse, "findings" | "checks">;

// Keeps only what a badge view shows: findings of badge-worthy checks and
// those checks' catalog entries. A Radar that predates include=badges answers
// with the full response, which this cuts down rather than retaining.
export function projectAuditBadges(response: AuditBadges): AuditBadges {
  const findings = (response.findings ?? []).filter((f) => isBadgeWorthy(f, response.checks));
  const checks: AuditBadges["checks"] = {};
  for (const f of findings) checks[f.checkID] = response.checks[f.checkID];
  return { findings, checks };
}

// The audit as resource badges need it (topology, resource lists): the
// badge-worthy findings only, a small fraction of the full scan, which repeats
// every finding per resource and per check for the Checks page.
export function useAuditBadges(
  namespaces: string[] = [],
  options: { enabled?: boolean } = {},
) {
  const checksDisabled = useIsFeatureDisabled("checks");
  const params = new URLSearchParams({ include: "badges" });
  if (namespaces.length > 0) params.set("namespaces", namespaces.join(","));
  const connected = useClusterConnected();
  return useQuery<AuditBadges>({
    queryKey: ["audit", namespaces, "badges"],
    // The signal lets a superseded request stop downloading, not just lose.
    queryFn: async ({ signal }) => projectAuditBadges(await fetchJSON<AuditBadges>(`/audit?${params}`, signal)),
    enabled: !checksDisabled && connected && (options.enabled ?? true),
    staleTime: 30000,
    refetchInterval: AUDIT_REFRESH_INTERVAL_MS,
    placeholderData: (prev) => prev,
  });
}

export function useUpgradeReadiness(target?: string) {
  const checksDisabled = useIsFeatureDisabled("checks");
  // The server memoizes scans per caller (~60s). Ordinary and background
  // refetches read that memo; only the explicit manual refresh passes
  // refresh=true to force a fresh live scan (e.g. after fixing a finding).
  const forceRefresh = useRef(false)
  const { guard, gatedKey } = useRadarFeature('upgradeReadiness')
  const query = useQuery<UpgradeReadinessResponse>({
    queryKey: ['upgrade-readiness', target ?? 'next', ...gatedKey],
    queryFn: ({ signal }) => {
      const params = new URLSearchParams()
      if (target) params.set('target', target)
      if (forceRefresh.current) params.set('refresh', 'true')
      forceRefresh.current = false
      const qs = params.toString()
      return guard(() => fetchJSON<UpgradeReadinessResponse>(`/upgrade-readiness${qs ? `?${qs}` : ''}`, signal))
    },
    enabled: !checksDisabled,
    retry: shouldRetryRadarQuery,
    staleTime: 30000,
    placeholderData: (previous) => previous,
  })
  const refreshScan = () => {
    forceRefresh.current = true
    return query.refetch()
  }
  return { ...query, refreshScan }
}

// Live cluster Issues — the grouped triage queue (radar's /api/issues =
// internal/issues.Compose+Classify+Group). Single-cluster here; the Hub fleet
// view fans the same shape across clusters. Do not carry old data across query
// keys: issues are scope-sensitive, so namespace changes must not show the
// previous scope's rows while the new scope fetches.
// total = rows returned (after the cap); total_matched = rows that matched
// before the cap. total_matched > total means the queue was truncated — surface
// that honestly rather than presenting a capped list as if it were complete.
export interface IssuesResponse {
  issues: Issue[]
  scheduling_blockers?: SchedulingBlockerSummary[]
  scheduling_node_gap?: string
  next_member_after?: string
  total?: number
  total_matched?: number
  recent_changes?: IssueRecentChange[]
  recent_changes_reason?: string
  recent_changes_guidance?: string
  recent_changes_truncated?: boolean
  // Present when the recent-changes window starts before the history Radar
  // holds; when events were evicted, complete_since is sent only to callers
  // who can read every namespace.
  recent_changes_history_coverage?: {
    incomplete: boolean
    complete_since?: string
    reasons: string[]
  }
  // Present only when RBAC visibility is incomplete (absent = full access).
  // state 'degraded' means core workload reads are denied, so an empty list may
  // mean "can't see" rather than "nothing broken" — the UI must say so.
  visibility?: { state?: string; impact?: string };
  // Issue sources Radar couldn't check, so their issues may be missing: an
  // empty list is not an all-clear. A newer Radar may send sources and
  // reasons this version doesn't know. Absent when every source was checked,
  // and from older Radars.
  unchecked_sources?: UncheckedSource[];
  cluster_context?: {
    active_chaos?: ClusterChaosContext;
  };
}

export interface UncheckedSource {
  source: string;
  reason: string;
  // The kinds within the source that went unchecked; absent means the whole
  // source, or that Radar couldn't tell which kinds.
  kinds?: { group?: string; kind: string }[];
  // The namespaces this entry's gap is limited to: the source was checked in
  // the others, and these weren't (the read failed or was refused there, or
  // Radar didn't read there because the caller can't). Absent means the gap
  // isn't limited to particular namespaces.
  namespaces?: string[];
}

export function useIssues(namespaces: string[] = [], enabled = true, kind?: string, view?: 'blockers') {
  const params = new URLSearchParams();
  if (namespaces.length) params.set('namespaces', namespaces.join(','));
  if (kind) { params.set('kind', kind); params.set('limit', '1000'); }
  if (view) params.set('view', view);
  const query = params.toString();
  const key = kind ? ["issues", namespaces, kind] : ["issues", namespaces];
  return useQuery<IssuesResponse>({
    queryKey: view ? [...key, view] : key,
    queryFn: ({ signal }) => fetchJSON(`/issues${query ? `?${query}` : ''}`, signal),
    staleTime: 30000,
    refetchInterval: (query) =>
      query.state.data?.unchecked_sources?.some((source) => source.reason === 'kind_sync_pending')
        ? WARMUP_REFRESH_INTERVAL_MS
        : ISSUES_REFRESH_INTERVAL_MS,
    enabled,
  });
}

export function useSchedulingBlockerMembers(blocker: SchedulingBlockerSummary, namespaces: string[], enabled: boolean) {
  return useInfiniteQuery({
    queryKey: ["issues", namespaces, "blockers", blocker.id, blocker.affected_workloads],
    queryFn: ({ pageParam, signal }) => {
      const params = new URLSearchParams({ view: "blockers", blocker: blocker.id, limit: "25" });
      if (namespaces.length) params.set("namespaces", namespaces.join(","));
      if (pageParam) params.set("after", pageParam);
      return fetchJSON<IssuesResponse>(`/issues?${params}`, signal);
    },
    initialPageParam: "",
    getNextPageParam: (page) => page.next_member_after,
    staleTime: ISSUES_REFRESH_INTERVAL_MS,
    enabled,
  });
}

export function useResourceAudit(
  kind: string,
  namespace: string,
  name: string,
  group?: string,
  enabled = true,
) {
  const checksDisabled = useIsFeatureDisabled("checks");
  const { segment: emptyNamespaceSegment, pending: capabilitiesPending } = useEmptyNamespaceSegment();
  const params = new URLSearchParams();
  if (group) params.set("group", group);
  const query = params.toString();
  return useQuery<AuditFinding[]>({
    queryKey: ["audit", "resource", kind, group ?? "", namespace, name, namespace ? "" : emptyNamespaceSegment],
    queryFn: () => fetchJSON(`/audit/resource/${resourcePathSegments(kind, namespace, name, emptyNamespaceSegment)}${query ? `?${query}` : ""}`),
    enabled: !checksDisabled && enabled && (namespace !== "" || !capabilitiesPending),
    staleTime: 30000,
  });
}

// Live Issues that touch ONE resource — its own issues plus, for a workload, its
// owned pods' issues (server-side owner rollup via issues.RelatedIssues). Backs
// the "Operational Issues" section in the resource detail. Cluster-scoped
// resources pass "_" for namespace; namespaced ones also scope the scan via
// ?namespaces= for a cheap, bounded Compose.
// rootObservation is an opaque root UID/resourceVersion token: changes schedule
// a refresh at most every 10s, without creating a query key per version. Omit it
// to retain the 60s visible-tab fallback and stale-view/focus refreshes.
// Disabled hooks and cluster-scoped subjects do not poll for namespaced Issues.
export function useResourceIssues(
  kind: string,
  group: string | undefined,
  namespace: string,
  name: string,
  enabled = true,
  rootObservation?: string,
) {
  const clusterScoped = !namespace;
  // Each of these reads scans the whole cluster, so only a kind that rarely
  // changes gets one per change.
  const followsChanges = !clusterScoped || (kind === "persistentvolumes" && !group);
  const pathNs = clusterScoped ? "_" : encodeURIComponent(namespace);
  const params = new URLSearchParams();
  if (group) params.set("group", group);
  const path = `/issues/resource/${encodeURIComponent(kind)}/${pathNs}/${encodeURIComponent(name)}`;
  const qs = params.toString();
  // An older Radar without the endpoint settles as unsupported, so the
  // renderers fall back to their own status-derived problem banners.
  const { guard, gatedKey, support } = useRadarFeature("resourceIssues");
  const queryClient = useQueryClient();
  const queryKey = useMemo(() => ["issues", "resource", kind, group ?? "", namespace, name, ...gatedKey],
    [kind, group, namespace, name, gatedKey]);
  const query = useQuery<Issue[]>({
    queryKey,
    queryFn: () => guard(() => fetchJSON<Issue[]>(`${path}${qs ? `?${qs}` : ""}`)),
    retry: shouldRetryRadarQuery,
    staleTime: 30000,
    // Time-based detections can change without a resource watch update.
    refetchInterval: (q) => clusterScoped || q.state.error instanceof RadarFeatureUnsupportedError ? false : 60000,
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: (q) => !(q.state.error instanceof RadarFeatureUnsupportedError),
    enabled: enabled && !!kind && !!name,
  });
  const { error, refetch } = query;
  useEffect(() => {
    if (enabled && kind && name && support === "supported" && error instanceof RadarFeatureUnsupportedError) void refetch();
  }, [enabled, kind, name, support, error, refetch]);
  const identity = JSON.stringify(queryKey);
  const previous = useRef<{ identity: string; rootObservation: string | undefined; refreshedAt: number } | null>(null);
  useEffect(() => {
    const prior = previous.current;
    if (prior?.identity !== identity) {
      previous.current = { identity, rootObservation, refreshedAt: Date.now() };
      return;
    }
    if (prior.rootObservation === undefined) {
      prior.rootObservation = rootObservation;
      return;
    }
    if (!followsChanges || !enabled || !kind || !name || query.error instanceof RadarFeatureUnsupportedError ||
      rootObservation === undefined || prior.rootObservation === rootObservation) return;

    // Keep the rootObservation out of the query key, and bound Compose requests even
    // when a busy workload's resource version changes continuously.
    const delay = Math.max(0, 10000 - (Date.now() - Math.max(prior.refreshedAt, query.dataUpdatedAt)));
    const timer = window.setTimeout(() => {
      prior.rootObservation = rootObservation;
      prior.refreshedAt = Date.now();
      void queryClient.invalidateQueries({ queryKey, exact: true,
        refetchType: focusManager.isFocused() ? 'active' : 'none' });
    }, delay);
    return () => window.clearTimeout(timer);
  }, [identity, rootObservation, enabled, kind, name, followsChanges, queryClient, query.error, query.dataUpdatedAt, queryKey]);
  return query;
}

// The Node's own issues read refuses a caller who can't get the Node, so a
// denied caller or an older Radar leaves this empty rather than erroring. React
// Query keeps data from before a failed read, which may be a refusal, so any
// failure drops it until a read succeeds again.
export function useNodeFaults(nodeName: string | undefined): Issue[] {
  const { data, error } = useResourceIssues("nodes", undefined, "", nodeName ?? "", !!nodeName);
  return useMemo(() => (error ? undefined : data)?.filter((issue) => issue.category === "node_fault") ?? [], [data, error]);
}

// The Issues page narrowed to one subject: the same per-resource lookup with
// ?coverage=1, which also says whether Radar reads the subject's kind and what
// the caller's RBAC withheld. Polls like the page list.
export interface CronJobSchedulingEvidence {
  uid: string;
  event_id?: string;
  state: 'reported' | 'configuration_changed' | 'history_incomplete';
  reason: string;
  message: string;
  last_reported_at: string;
  configuration_changed_at?: string;
  history_incomplete?: boolean;
}

export interface SubjectIssuesResponse {
	node_certificate_report?: NodeCertificateReport;
  scheduling_report?: CronJobSchedulingEvidence;
  issues: Issue[];
  coverage: "ok" | "syncing" | "notWatched" | "unknownKind";
  withheld?: { issues: number };
  visibility?: { state?: string; impact?: string };
  /** Checks about this resource Radar couldn't make for the caller. */
  unchecked_sources?: UncheckedSource[];
  /** Active or recent Chaos Mesh experiments targeting this resource. */
  active_chaos?: ClusterChaosContext;
}

export interface NodeCertificateReport {
  uid: string;
  event_id?: string;
  state: 'reported' | 'unverified' | 'ok';
  reason: string;
  message: string;
  last_reported_at: string;
  expires_at?: string;
  not_before?: string;
  history_incomplete?: boolean;
  validity_unknown?: boolean;
}

export interface ResourceActiveChaosResponse {
  active_chaos?: ClusterChaosContext;
}

/**
 * Lightweight per-resource Chaos Mesh lookup for ordinary resource drawers so
 * installing Chaos Mesh never alters useResourceIssues's refresh/polling path.
 */
export function useResourceActiveChaos(
  target: { kind: string; group?: string; namespace: string; name: string } | null,
  enabled: boolean,
) {
  const capabilities = useCapabilities();
  const { support, gatedKey, guard } = useRadarFeature('resourceActiveChaos');
  const pathNs = target?.namespace ? encodeURIComponent(target.namespace) : "_";
  const params = new URLSearchParams();
  if (target?.group) params.set("group", target.group);
  const qs = params.toString();
  return useQuery<ResourceActiveChaosResponse>({
    queryKey: ["issues", "resource-chaos", target?.kind ?? "", target?.group ?? "", target?.namespace ?? "", target?.name ?? "", support, ...gatedKey],
    queryFn: () =>
      guard(() =>
        fetchJSON<ResourceActiveChaosResponse>(
          `/issues/resource/${encodeURIComponent(target!.kind)}/${pathNs}/${encodeURIComponent(target!.name)}/chaos${qs ? `?${qs}` : ""}`,
        ),
      ),
    retry: shouldRetryRadarQuery,
    staleTime: 30000,
    refetchInterval: (q) => (q.state.error instanceof RadarFeatureUnsupportedError ? false : 60000),
    refetchIntervalInBackground: false,
    refetchOnWindowFocus: (q) => !(q.state.error instanceof RadarFeatureUnsupportedError),
    enabled:
      enabled &&
      support === "supported" &&
      !capabilities.isPending &&
      Boolean(target?.kind && target?.namespace && target?.name),
  });
}

export function useSubjectIssues(
  subject: { kind: string; group: string; namespace: string; name: string; uid?: string } | null,
  enabled: boolean,
) {
  const capabilities = useCapabilities();
  const { support, gatedKey, guard } = useRadarFeature('resourceIssueCoverage');
  const pathNs = subject?.namespace ? encodeURIComponent(subject.namespace) : "_";
  const params = new URLSearchParams({ coverage: "1" });
  if (subject?.group) params.set("group", subject.group);
  return useQuery<SubjectIssuesResponse>({
    queryKey: ["issues", "subject", subject?.kind ?? "", subject?.group ?? "", subject?.namespace ?? "", subject?.name ?? "", subject?.uid ?? "", support, ...gatedKey],
    queryFn: () => {
      if (!capabilities.data && capabilities.error) throw capabilities.error;
      return guard(() => fetchJSON<SubjectIssuesResponse>(`/issues/resource/${encodeURIComponent(subject!.kind)}/${pathNs}/${encodeURIComponent(subject!.name)}?${params}`));
    },
    staleTime: 30000,
    refetchInterval: ISSUES_REFRESH_INTERVAL_MS,
    // The existing route alone cannot prove support for this opt-in shape.
    enabled: enabled && !!subject && !capabilities.isPending,
  });
}

export interface CorrelatedIssuesResponse extends SubjectIssuesResponse {
  /** Set when the correlated issue isn't in this answer. not_found: resolved,
   *  or outside what the caller may see. user_forbidden / read_error: a native
   *  Helm release whose storage read, which serves both the issue and its
   *  history, was refused or failed. */
  correlation_status?: 'not_found' | 'user_forbidden' | 'read_error';
}

const ISSUE_CORRELATION_REFRESH_INTERVAL_MS = 60_000;

// One issue's recent changes: the per-resource lookup for the issue's subject,
// with ?correlate=<id> so Radar correlates that issue only and returns it with
// its timing corrected. Hosts enable it for the open row only. An older Radar
// ignores the parameter rather than failing, so the request waits for
// capabilities and is sent only when the flag says the server reads it.
export function useIssueCorrelation(issue: Issue | null, enabled: boolean) {
  const capabilities = useCapabilities();
  const { gatedKey, guard } = useRadarFeature('issueCorrelation');
  const pathNs = issue?.namespace ? encodeURIComponent(issue.namespace) : "_";
  const params = new URLSearchParams({ coverage: "1" });
  if (issue?.group) params.set("group", issue.group);
  if (issue) params.set("correlate", issue.id);
  return useQuery<CorrelatedIssuesResponse>({
    // The occurrence is in the key: an issue's id survives recurrence, and a
    // cached answer for the earlier occurrence would describe the wrong window.
    queryKey: ["issues", "correlation", issue?.kind ?? "", issue?.group ?? "", issue?.namespace ?? "", issue?.name ?? "", issue?.id ?? "", issue ? issueOccurrence(issue) : "", ...gatedKey],
    queryFn: () => {
      if (!capabilities.data && capabilities.error) throw capabilities.error;
      return guard(() => fetchJSON<CorrelatedIssuesResponse>(`/issues/resource/${encodeURIComponent(issue!.kind)}/${pathNs}/${encodeURIComponent(issue!.name)}?${params}`));
    },
    retry: shouldRetryRadarQuery,
    staleTime: 30000,
    refetchInterval: (q) => q.state.error instanceof RadarFeatureUnsupportedError ? false : ISSUE_CORRELATION_REFRESH_INTERVAL_MS,
    refetchIntervalInBackground: false,
    enabled: enabled && !!issue && !capabilities.isPending,
  });
}

export interface IssueRecentChangesResponse {
  /** Per issue id, the one change its row names. An issue with nothing to
   *  name is absent, whatever the reason; absence is never "no changes". */
  changes: Record<string, IssueRowChange>;
}

/** The server's cap on issues per batched row lookup. */
export const ISSUE_ROW_CHANGES_MAX = 50;

/** One issue= value: <id>/<kind>/<namespace>/<name>[/<group>], "_" for a
 *  cluster-scoped subject's namespace. */
export function issueRowChangeParam(issue: Issue): string {
  const value = [issue.id, issue.kind, issue.namespace || "_", issue.name].map(encodeURIComponent).join("/");
  return issue.group ? `${value}/${encodeURIComponent(issue.group)}` : value;
}

// The one change each issue row on screen names, from one batched lookup
// (GET /api/issues/recent-changes), polled like an open issue's recent
// changes. Like the per-issue correlation, it waits for capabilities and goes
// out only when the server advertises issueCorrelation. The previous answer
// stays while a new set of rows loads, so rows on screen before and after a
// scroll keep their note. Keyed by issueRowKey.
export function useIssueRowChanges(issues: Issue[]): ReadonlyMap<string, IssueRowChange> | undefined {
  const capabilities = useCapabilities();
  const { gatedKey, guard, support } = useRadarFeature('issueCorrelation');
  const rows = useMemo(() => issues.slice(0, ISSUE_ROW_CHANGES_MAX), [issues]);
  const params = useMemo(() => {
    const p = new URLSearchParams();
    for (const issue of rows) p.append("issue", issueRowChangeParam(issue));
    return p.toString();
  }, [rows]);
  const query = useQuery<IssueRecentChangesResponse>({
    queryKey: ["issues", "row-changes", params, ...gatedKey],
    queryFn: () => {
      if (!capabilities.data && capabilities.error) throw capabilities.error;
      return guard(() => fetchJSON<IssueRecentChangesResponse>(`/issues/recent-changes?${params}`));
    },
    retry: shouldRetryRadarQuery,
    staleTime: 30000,
    placeholderData: (previous) => previous,
    refetchInterval: (q) => q.state.error instanceof RadarFeatureUnsupportedError ? false : ISSUE_CORRELATION_REFRESH_INTERVAL_MS,
    refetchIntervalInBackground: false,
    enabled: rows.length > 0 && !capabilities.isPending && support !== "unsupported",
  });
  const changes = query.data?.changes;
  return useMemo(() => {
    if (!changes || rows.length === 0) return undefined;
    const out = new Map<string, IssueRowChange>();
    for (const issue of rows) {
      const change = changes[issue.id];
      if (change) out.set(issueRowKey(issue), change);
    }
    return out;
  }, [changes, rows]);
}

import type { Trace as NetworkTrace, InClusterCapability, DrainPlan, DrainPlanPod } from '@skyhook-io/k8s-ui'

// useTrace polls the static path-shaped diagnosis for one network entry
// kind. 5s refetch + 15s staleTime keeps the drawer feeling live without
// burning request budget; probes are deliberately excluded - they run via
// fetchTraceWithProbes on operator click.
export function useTrace(kind: string, namespace: string, name: string, enabled = true) {
  return useQuery<NetworkTrace>({
    queryKey: ['trace', kind, namespace, name, 'static'],
    queryFn: () => fetchJSON(`/trace/${kind}/${namespace}/${name}`),
    staleTime: 15000,
    refetchInterval: enabled ? 5000 : false,
    enabled: enabled && Boolean(kind) && Boolean(namespace) && Boolean(name),
  })
}

// fetchTraceWithProbes is one-shot rather than polled: probes generate real
// network traffic that observability systems can see, so they are NOT polled.
// They fire on an explicit, scoped trigger - the operator clicking Run, or
// opening the Reachability tab for a resource (auto-run once per resource, so the
// tab shows results instead of a blank "click Run" page) - never on every render
// or background refresh. The in-cluster probe (which spawns a Job) stays
// click-only.
export function fetchTraceWithProbes(kind: string, namespace: string, name: string, path?: string): Promise<NetworkTrace> {
  const q = path && path !== '/' ? `&path=${encodeURIComponent(path)}` : ''
  return fetchJSON(`/trace/${kind}/${namespace}/${name}?probe=true${q}`)
}

// fetchInClusterCapability tells the UI whether the active "test from inside the
// cluster" probe can run for this caller (and names the cluster + namespace).
export function fetchInClusterCapability(kind: string, namespace: string, name: string): Promise<InClusterCapability> {
  return fetchJSON(`/trace/${kind}/${namespace}/${name}/probe-in-cluster/capability`)
}

// InClusterMergedResult is the WHOLE-subject in-cluster test: the server runs every
// route's live probe, folds them in via the canonical trace.ApplyInClusterResults,
// and returns the FINALIZED trace - so the frontend displays it directly instead of
// reimplementing a weaker merge that could falsely confirm a sibling route.
// InClusterTestOutcome is one route's in-cluster result. A failure (the Job
// couldn't start / timed out / RBAC) comes back as HTTP 200 with a human status
// and a copyable fallbackCommand - it MUST be surfaced, not dropped.
export interface InClusterTestOutcome {
  route: string
  target?: string
  status?: string
  fallbackCommand?: string
  // Raw probe results when the run produced any. A status WITH results is
  // informational context; a status WITHOUT results means the route (or the
  // whole subject) was not tested and the status must be surfaced.
  results?: unknown[]
}

export interface InClusterMergedResult {
  trace: NetworkTrace
  inClusterTests?: InClusterTestOutcome[]
}

// runInClusterMerged triggers the whole-subject in-cluster test and returns the
// server-finalized trace. The endpoint returns a JSON body on denial too, so
// parse the body either way and surface the error field.
export async function runInClusterMerged(kind: string, namespace: string, name: string, path?: string): Promise<InClusterMergedResult> {
  const response = await apiFetch(`${getApiBase()}/trace/${kind}/${namespace}/${name}/in-cluster`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ path: path ?? '/' }),
  })
  // A gateway/proxy failure (chi's 60s timeout, a Hub ingress 502) answers in
  // HTML or plain text, so a failure reads its body tolerantly.
  if (!response.ok) {
    const error = await readErrorBody(response)
    throw new Error(error.error || `In-cluster test failed (${response.status})`)
  }
  const body = await response.json().catch(() => undefined)
  if (body?.error) throw new Error(body.error)
  if (body === undefined) {
    throw new Error('In-cluster test returned an unreadable response')
  }
  return body
}

// Audit settings
export interface AuditSettings {
  ignoredNamespaces: string[];
  disabledChecks: string[];
}

export function useAuditSettings() {
  const checksDisabled = useIsFeatureDisabled("checks");
  return useQuery<AuditSettings>({
    queryKey: ["audit-settings"],
    queryFn: () => fetchJSON("/settings/audit"),
    enabled: !checksDisabled,
    staleTime: 60000,
  });
}

export function useUpdateAuditSettings() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (settings: AuditSettings) => {
      const resp = await apiFetch(`${getApiBase()}/settings/audit`, {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(settings),
      });
      if (!resp.ok) {
        const body = await readErrorBody(resp);
        throw new Error(body.error || `HTTP ${resp.status}`);
      }
      return resp.json();
    },
    meta: {
      errorMessage: "Failed to save audit settings",
      successMessage: "Audit settings saved",
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ["audit-settings"] });
      queryClient.invalidateQueries({ queryKey: ["audit"] });
      queryClient.invalidateQueries({ queryKey: ["dashboard"] });
    },
  });
}

// Certificate expiry for TLS secrets (used in secrets list view)
export interface CertExpiry {
  daysLeft: number;
  expired?: boolean;
}

// With readLive the expiry is read live from the person's Secrets, like the
// Secrets list it sits in, so it refreshes with that list rather than on a timer.
export function useSecretCertExpiry(namespaces: string[] = [], enabled = true, readLive = false) {
  const params =
    namespaces.length > 0 ? `?namespaces=${namespaces.join(",")}` : "";
  return useQuery<Record<string, CertExpiry>>({
    queryKey: ["secret-cert-expiry", namespaces],
    queryFn: () => fetchJSON(`/secrets/certificate-expiry${params}`),
    enabled,
    staleTime: 30000,
    refetchInterval: readLive ? false : 60000,
  });
}

// ============================================================================
// OpenCost
// ============================================================================

export interface OpenCostNamespaceCost {
  name: string;
  hourlyCost: number;
  cpuCost: number;
  memoryCost: number;
  // null: the namespace has volumes whose cost could not be calculated.
  storageCost?: number | null;
  cpuUsageCost?: number;
  memoryUsageCost?: number;
  efficiency?: number;
  idleCost?: number;
}

export type CostUnavailableReason =
  | "no_prometheus"
  | "no_cost_source"
  | "no_metrics"
  | "query_error"
  | "access_denied"
  | "not_found"
  | "source_unavailable"
  | "metrics_port_forward_disabled"
  | "kubecost_port_forward_disabled"
  | "authentication_error"
  | "configuration_mismatch"
  | "deployment_configuration_error"
  | "metrics_settings_error"
  | "cost_settings_error"
  | "history_unsupported"
  | "insufficient_history"
  // The metrics store holds several clusters and these costs couldn't be
  // kept to this one; clusterScope says why.
  | "cluster_scope"
  // The metrics store answered partially, so totals could miss series.
  | "partial_data";

export type CostDataSource = "prometheus" | "kubecost";

export interface OpenCostSummary {
  available: boolean;
  reason?: CostUnavailableReason;
  source?: CostDataSource;
  dataThrough?: string;
  currency?: string;
  window?: string;
  totalHourlyCost?: number;
  // null: at least one namespace's storage cost is unknown.
  totalStorageCost?: number | null;
  totalIdleCost?: number;
  clusterEfficiency?: number;
  namespaceScope?: string[];
  namespaces?: OpenCostNamespaceCost[];
  /** How a metrics-store answer was kept to this cluster; older Radar omits it. */
  clusterScope?: ClusterScope;
  /** Efficiency and idle couldn't be measured (not zero); usageClusterScope says why. */
  efficiencyUnavailable?: boolean;
  usageClusterScope?: ClusterScope;
}

const costDiscoveryFirstSeenAt = new Map<string, number>();

function costRefetchInterval(
  defaultInterval: number | false = COST_REFRESH_INTERVAL_MS,
  contextName?: string,
) {
  return (query: {
    queryHash?: string;
    queryKey?: unknown;
    state: {
      data?: { available?: boolean; reason?: CostUnavailableReason };
      dataUpdatedAt?: number;
    };
  }) => {
    const data = query.state.data;
    const queryID = `${contextName ?? "unknown"}:${query.queryHash ?? JSON.stringify(query.queryKey ?? "opencost")}`;
    if (
      data?.available === false &&
      (data.reason === "no_prometheus" || data.reason === "no_cost_source")
    ) {
      const now = Date.now();
      const firstSeenAt = costDiscoveryFirstSeenAt.get(queryID) ?? now;
      costDiscoveryFirstSeenAt.set(queryID, firstSeenAt);
      return now - firstSeenAt < COST_DISCOVERY_GRACE_MS
        ? COST_DISCOVERY_RETRY_INTERVAL_MS
        : defaultInterval;
    }
    costDiscoveryFirstSeenAt.delete(queryID);
    return defaultInterval;
  };
}

export function useOpenCostSummary(enabled = true, namespaces: string[] = []) {
  const costDisabled = useIsFeatureDisabled("cost");
  const clusterInfo = useClusterInfo();
  const params =
    namespaces.length > 0 ? `?namespaces=${namespaces.join(",")}` : "";
  return useQuery<OpenCostSummary>({
    queryKey: ["opencost-summary", namespaces],
    enabled: !costDisabled && enabled,
    queryFn: () => fetchJSON(`/opencost/summary${params}`),
    refetchInterval: costRefetchInterval(
      COST_REFRESH_INTERVAL_MS,
      clusterInfo.data?.context,
    ),
    staleTime: 30000,
    placeholderData: (prev) => prev, // Keep previous data visible during refetch
  });
}

// Workload-level cost breakdown for a namespace
export interface OpenCostWorkloadCost {
  name: string;
  kind: string;
  hourlyCost: number;
  cpuCost: number;
  memoryCost: number;
  replicas: number;
  cpuUsageCost?: number;
  memoryUsageCost?: number;
  cpuUsageAvailable: boolean;
  memoryUsageAvailable: boolean;
  cpuAllocationUse: number;
  memoryAllocationUse: number;
  efficiency?: number;
  idleCost?: number;
}

export interface OpenCostWorkloadResponse {
  available: boolean;
  reason?: CostUnavailableReason;
  source?: CostDataSource;
  window?: string;
  dataThrough?: string;
  currency?: string;
  namespace: string;
  workloads: OpenCostWorkloadCost[];
  /** How a metrics-store answer was kept to this cluster; older Radar omits it. */
  clusterScope?: ClusterScope;
  /** Efficiency and idle couldn't be measured (not zero); usageClusterScope says why. */
  efficiencyUnavailable?: boolean;
  usageClusterScope?: ClusterScope;
}

export function useOpenCostWorkloads(
  namespace: string,
  options?: { enabled?: boolean },
) {
  const costDisabled = useIsFeatureDisabled("cost");
  const clusterInfo = useClusterInfo();
  return useQuery<OpenCostWorkloadResponse>({
    queryKey: ["opencost-workloads", namespace],
    queryFn: () =>
      fetchJSON(
        `/opencost/workloads?namespace=${encodeURIComponent(namespace)}`,
      ),
    enabled: !costDisabled && (options?.enabled ?? true) && Boolean(namespace),
    refetchInterval: costRefetchInterval(
      COST_REFRESH_INTERVAL_MS,
      clusterInfo.data?.context,
    ),
    staleTime: 30000,
  });
}

export interface OpenCostWorkloadDetailResponse {
  available: boolean;
  reason?: CostUnavailableReason;
  source?: CostDataSource;
  window?: string;
  dataThrough?: string;
  currency?: string;
  namespace: string;
  kind: string;
  name: string;
  current?: OpenCostWorkloadCost;
  /** How a metrics-store answer was kept to this cluster; older Radar omits it. */
  clusterScope?: ClusterScope;
  /** Efficiency and idle couldn't be measured (not zero); usageClusterScope says why. */
  efficiencyUnavailable?: boolean;
  usageClusterScope?: ClusterScope;
}

export function useOpenCostWorkload(
  kind: string,
  namespace: string,
  name: string,
  options?: { enabled?: boolean },
) {
  const costDisabled = useIsFeatureDisabled("cost");
  const clusterInfo = useClusterInfo();
  return useQuery<OpenCostWorkloadDetailResponse>({
    queryKey: ["opencost-workload", kind, namespace, name],
    queryFn: () =>
      fetchJSON(
        `/opencost/workload/${encodeURIComponent(kind)}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}`,
      ),
    enabled: !costDisabled && (options?.enabled ?? true) && Boolean(kind && namespace && name),
    staleTime: 30000,
    refetchInterval: costRefetchInterval(
      COST_REFRESH_INTERVAL_MS,
      clusterInfo.data?.context,
    ),
  });
}

// Cost trend over time
export type CostTimeRange = "6h" | "24h" | "7d";

export interface OpenCostTrendDataPoint {
  timestamp: number;
  value: number;
}

export interface OpenCostTrendSeries {
  namespace: string;
  dataPoints: OpenCostTrendDataPoint[];
}

export interface OpenCostTrendResponse {
  available: boolean;
  reason?: CostUnavailableReason;
  source?: CostDataSource;
  currency?: string;
  range: string;
  windowStart?: number;
  windowEnd?: number;
  dataThrough?: string;
  series?: OpenCostTrendSeries[];
  /** How a metrics-store answer was kept to this cluster; older Radar omits it. */
  clusterScope?: ClusterScope;
}

export function useOpenCostTrend(range_: CostTimeRange = "24h") {
  const costDisabled = useIsFeatureDisabled("cost");
  const clusterInfo = useClusterInfo();
  return useQuery<OpenCostTrendResponse>({
    queryKey: ["opencost-trend", range_],
    queryFn: () => fetchJSON(`/opencost/trend?range=${range_}`),
    enabled: !costDisabled,
    staleTime: 60000,
    refetchInterval: costRefetchInterval(
      COST_TREND_REFRESH_INTERVAL_MS,
      clusterInfo.data?.context,
    ),
    placeholderData: (prev) => prev,
  });
}

export interface OpenCostWorkloadTrendResponse {
  available: boolean;
  reason?: CostUnavailableReason;
  source?: CostDataSource;
  currency?: string;
  namespace: string;
  kind: string;
  name: string;
  range: string;
  windowTotalCost?: number;
  dataPoints?: OpenCostTrendDataPoint[];
  /** How a metrics-store answer was kept to this cluster; older Radar omits it. */
  clusterScope?: ClusterScope;
}

export function useOpenCostWorkloadTrend(
  kind: string,
  namespace: string,
  name: string,
  range_: CostTimeRange = "24h",
  options?: { enabled?: boolean },
) {
  const costDisabled = useIsFeatureDisabled("cost");
  const clusterInfo = useClusterInfo();
  return useQuery<OpenCostWorkloadTrendResponse>({
    queryKey: ["opencost-workload-trend", kind, namespace, name, range_],
    queryFn: () =>
      fetchJSON(
        `/opencost/workload/${encodeURIComponent(kind)}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/trend?range=${range_}`,
      ),
    enabled: !costDisabled && (options?.enabled ?? true) && Boolean(kind && namespace && name),
    staleTime: 60000,
    refetchInterval: costRefetchInterval(
      COST_TREND_REFRESH_INTERVAL_MS,
      clusterInfo.data?.context,
    ),
  });
}

export interface OpenCostApplicationWorkloadRef {
  kind: string;
  namespace: string;
  name: string;
}

export interface OpenCostApplicationWorkloadStatus extends OpenCostApplicationWorkloadRef {
  reason: CostUnavailableReason;
  scaledToZero?: boolean;
}

export interface OpenCostApplicationCostCoverage {
  total: number;
  included: number;
  unavailable?: OpenCostApplicationWorkloadStatus[];
  unsupported?: OpenCostApplicationWorkloadRef[];
}

export interface OpenCostApplicationCostTotals {
  hourlyCost: number;
  cpuCost: number;
  memoryCost: number;
  replicas: number;
  cpuUsageCost?: number;
  memoryUsageCost?: number;
  cpuUsageAvailable: boolean;
  memoryUsageAvailable: boolean;
  cpuAllocationUse: number;
  memoryAllocationUse: number;
}

export interface OpenCostApplicationWorkloadCost extends OpenCostApplicationWorkloadRef {
  available: boolean;
  reason?: CostUnavailableReason;
  scaledToZero?: boolean;
  current?: OpenCostWorkloadCost;
}

export interface OpenCostApplicationCostResponse {
  available: boolean;
  reason?: CostUnavailableReason;
  source?: CostDataSource;
  window?: string;
  dataThrough?: string;
  currency?: string;
  partial?: boolean;
  totals: OpenCostApplicationCostTotals;
  coverage: OpenCostApplicationCostCoverage;
  workloads?: OpenCostApplicationWorkloadCost[];
  /** How a metrics-store answer was kept to this cluster; older Radar omits it. */
  clusterScope?: ClusterScope;
}

export interface OpenCostApplicationCostTrendSeries extends OpenCostApplicationWorkloadRef {
  windowTotalCost?: number;
  dataPoints?: OpenCostTrendDataPoint[];
}

export interface OpenCostApplicationCostTrendResponse {
  available: boolean;
  reason?: CostUnavailableReason;
  source?: CostDataSource;
  currency?: string;
  range: string;
  partial?: boolean;
  windowTotalCost?: number;
  dataPoints?: OpenCostTrendDataPoint[];
  series?: OpenCostApplicationCostTrendSeries[];
  coverage: OpenCostApplicationCostCoverage;
  /** How a metrics-store answer was kept to this cluster; older Radar omits it. */
  clusterScope?: ClusterScope;
}

function stableOpenCostWorkloadRefs(
  workloads: OpenCostApplicationWorkloadRef[],
): OpenCostApplicationWorkloadRef[] {
  const byKey = new Map<string, OpenCostApplicationWorkloadRef>();
  for (const workload of workloads) {
    if (!workload.kind || !workload.namespace || !workload.name) continue;
    const ref = {
      kind: workload.kind,
      namespace: workload.namespace,
      name: workload.name,
    };
    byKey.set(`${ref.namespace}/${ref.kind}/${ref.name}`, ref);
  }
  return [...byKey.values()].sort((a, b) =>
    `${a.namespace}/${a.kind}/${a.name}`.localeCompare(
      `${b.namespace}/${b.kind}/${b.name}`,
    ),
  );
}

export function useOpenCostApplicationCost(
  workloads: OpenCostApplicationWorkloadRef[],
  options?: { enabled?: boolean },
) {
  const costDisabled = useIsFeatureDisabled("cost");
  const clusterInfo = useClusterInfo();
  const refs = stableOpenCostWorkloadRefs(workloads);
  return useQuery<OpenCostApplicationCostResponse>({
    queryKey: ["opencost-application", refs],
    queryFn: ({ signal }) =>
      fetchJSON("/opencost/application", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ workloads: refs }),
        signal,
      }),
    enabled: !costDisabled && (options?.enabled ?? true) && refs.length > 0,
    staleTime: 30000,
    refetchInterval: costRefetchInterval(
      COST_REFRESH_INTERVAL_MS,
      clusterInfo.data?.context,
    ),
  });
}

export function useOpenCostApplicationCostTrend(
  workloads: OpenCostApplicationWorkloadRef[],
  range_: CostTimeRange = "24h",
  options?: { enabled?: boolean },
) {
  const costDisabled = useIsFeatureDisabled("cost");
  const clusterInfo = useClusterInfo();
  const refs = stableOpenCostWorkloadRefs(workloads);
  return useQuery<OpenCostApplicationCostTrendResponse>({
    queryKey: ["opencost-application-trend", refs, range_],
    queryFn: ({ signal }) =>
      fetchJSON("/opencost/application/trend", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ workloads: refs, range: range_ }),
        signal,
      }),
    enabled: !costDisabled && (options?.enabled ?? true) && refs.length > 0,
    staleTime: 60000,
    refetchInterval: costRefetchInterval(
      COST_TREND_REFRESH_INTERVAL_MS,
      clusterInfo.data?.context,
    ),
  });
}

// Node cost breakdown
export interface OpenCostNodeCost {
  name: string;
  providerID?: string;
  instanceType?: string;
  region?: string;
  hourlyCost: number;
  cpuCost: number;
  memoryCost: number;
}

export interface OpenCostNodeResponse {
  available: boolean;
  reason?: CostUnavailableReason;
  source?: CostDataSource;
  dataThrough?: string;
  currency?: string;
  nodes?: OpenCostNodeCost[];
  /** How a metrics-store answer was kept to this cluster; older Radar omits it. */
  clusterScope?: ClusterScope;
}

export function useOpenCostNodes() {
  const costDisabled = useIsFeatureDisabled("cost");
  const clusterInfo = useClusterInfo();
  return useQuery<OpenCostNodeResponse>({
    queryKey: ["opencost-nodes"],
    queryFn: () => fetchJSON("/opencost/nodes"),
    enabled: !costDisabled,
    staleTime: 60000,
    refetchInterval: costRefetchInterval(
      COST_TREND_REFRESH_INTERVAL_MS,
      clusterInfo.data?.context,
    ),
    placeholderData: (prev) => prev,
  });
}

// ============================================================================
// Capacity
// ============================================================================

export interface CapacityQueryOptions {
  enabled?: boolean;
  refetchInterval?: number | false;
}

export interface CapacityPageQueryOptions extends CapacityQueryOptions {
  limit?: number;
  cursor?: string;
}

function capacityPageQuery(options?: CapacityPageQueryOptions): string {
  const params = new URLSearchParams();
  if (options?.limit !== undefined) params.set("limit", String(options.limit));
  if (options?.cursor) params.set("cursor", options.cursor);
  const query = params.toString();
  return query ? `?${query}` : "";
}

const CAPACITY_SYNCING_POLL_MS = 2_500;

export function capacityRefetchInterval(
  options: CapacityQueryOptions | undefined,
  enabled: boolean,
  cursor?: string,
) {
  return (query: { state: { data?: unknown; error?: unknown } }): number | false => {
    // A held cursor means the user deliberately paged forward — background
    // polling there races membership changes and yanks them back to page 1.
    if (cursor) return false;
    if (!enabled) return false;
    if (query.state.error instanceof RadarFeatureUnsupportedError) return false;
    // Syncing is a transient bootstrap state (context switch, informer
    // startup). At the normal cadence the syncing screen can sit for a full
    // interval looking stuck — poll fast until the server settles.
    const data = query.state.data as { state?: string } | undefined;
    if (data?.state === "syncing") return CAPACITY_SYNCING_POLL_MS;
    return options?.refetchInterval ?? CAPACITY_REFRESH_INTERVAL_MS;
  };
}

export function useCapacityOverview(options?: CapacityQueryOptions) {
  const capacityDisabled = useIsFeatureDisabled("capacity");
  const enabled = !capacityDisabled && (options?.enabled ?? true);
  const { guard, gatedKey } = useRadarFeature("capacity");
  return useQuery<CapacityOverviewResponse>({
    queryKey: ["capacity", "overview", ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() =>
        fetchJSON<CapacityOverviewResponse>(
          `/capacity${capacityPageQuery(options)}`,
          signal,
        ),
      ),
    enabled,
    staleTime: 15_000,
    refetchInterval: capacityRefetchInterval(options, enabled),
    retry: shouldRetryCapacityQuery,
  });
}

export function useCapacityPools(options?: CapacityPageQueryOptions) {
  const capacityDisabled = useIsFeatureDisabled("capacity");
  const enabled = !capacityDisabled && (options?.enabled ?? true);
  const limit = options?.limit;
  const cursor = options?.cursor;
  const queryKey = ["capacity", "pools", limit, cursor];
  const { guard, gatedKey } = useRadarFeature("capacity");
  return useQuery<CapacityPoolListResponse>({
    queryKey: [...queryKey, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() =>
        fetchJSON<CapacityPoolListResponse>(
          `/capacity/pools${capacityPageQuery(options)}`,
          signal,
        ),
      ),
    enabled,
    staleTime: 15_000,
    refetchInterval: capacityRefetchInterval(options, enabled, options?.cursor),
    retry: shouldRetryCapacityQuery,
    placeholderData: (previous, previousQuery) => {
      const previousKey = previousQuery?.queryKey;
      return previousKey?.[2] === limit ? previous : undefined;
    },
  });
}

export function useCapacityPoolDetail(
  name: string | undefined,
  options?: CapacityQueryOptions,
) {
  const capacityDisabled = useIsFeatureDisabled("capacity");
  const enabled = !capacityDisabled && Boolean(name) && (options?.enabled ?? true);
  const { guard, gatedKey } = useRadarFeature("capacity");
  return useQuery<CapacityPoolDetailResponse>({
    queryKey: ["capacity", "pool", name, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() =>
        fetchJSON<CapacityPoolDetailResponse>(
          `/capacity/pools/${encodeURIComponent(name ?? "")}${capacityPageQuery(options)}`,
          signal,
        ),
      ),
    enabled,
    staleTime: 15_000,
    refetchInterval: (query) =>
      isNotFoundError(query.state.error)
        ? false
        : capacityRefetchInterval(options, enabled)(query),
    retry: (failureCount, error) =>
      !isNotFoundError(error) && shouldRetryCapacityQuery(failureCount, error),
  });
}

export function useCapacityPoolMembers(
  name: string | undefined,
  type: CapacityMemberType,
  options?: CapacityPageQueryOptions,
) {
  const capacityDisabled = useIsFeatureDisabled("capacity");
  const enabled = !capacityDisabled && Boolean(name) && (options?.enabled ?? true);
  const limit = options?.limit;
  const cursor = options?.cursor;
  const pageQuery = capacityPageQuery(options);
  const separator = pageQuery ? "&" : "?";
  const queryKey = ["capacity", "pool", name, "members", type, limit, cursor];
  const { guard, gatedKey } = useRadarFeature("capacity");
  return useQuery<CapacityMemberListResponse>({
    queryKey: [...queryKey, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() =>
        fetchJSON<CapacityMemberListResponse>(
          `/capacity/pools/${encodeURIComponent(name ?? "")}/members${pageQuery}${separator}type=${encodeURIComponent(type)}`,
          signal,
        ),
      ),
    enabled,
    staleTime: 15_000,
    refetchInterval: capacityRefetchInterval(options, enabled, options?.cursor),
    retry: shouldRetryCapacityQuery,
    placeholderData: (previous, previousQuery) => {
      const previousKey = previousQuery?.queryKey;
      return previousKey?.[2] === name &&
        previousKey?.[4] === type &&
        previousKey?.[5] === limit
        ? previous
        : undefined;
    },
  });
}

export interface CapacityDemandQueryOptions extends CapacityPageQueryOptions {
  state?: CapacityDemandState;
  pool?: string;
  /** Subject filter (namespace/kind/name) — the Issues deep link. Filtered
   *  server-side across ALL groups, so an empty result is a true "no pending
   *  demand for this workload", never a paging artifact. */
  owner?: string;
  /** Pod filter (namespace/name) — the Pod-drawer bridge. The server resolves
   *  the pod to the same top owner the grouping uses, so this lands on the
   *  pod's workload group; mutually exclusive with owner. */
  pod?: string;
}

export function useCapacityDemand(options?: CapacityDemandQueryOptions) {
  const capacityDisabled = useIsFeatureDisabled("capacity");
  const enabled = !capacityDisabled && (options?.enabled ?? true);
  const params = new URLSearchParams();
  if (options?.limit !== undefined) params.set("limit", String(options.limit));
  if (options?.cursor) params.set("cursor", options.cursor);
  if (options?.state) params.set("state", options.state);
  if (options?.pool) params.set("pool", options.pool);
  if (options?.owner) params.set("owner", options.owner);
  if (options?.pod) params.set("pod", options.pod);
  const query = params.toString();
  const queryKey = [
    "capacity",
    "demand",
    options?.limit,
    options?.cursor,
    options?.state,
    options?.pool,
    options?.owner,
    options?.pod,
  ];
  const { guard, gatedKey } = useRadarFeature("capacity");
  return useQuery<CapacityDemandResponse>({
    queryKey: [...queryKey, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() =>
        fetchJSON<CapacityDemandResponse>(
          `/capacity/demand${query ? `?${query}` : ""}`,
          signal,
        ),
      ),
    enabled,
    staleTime: 15_000,
    refetchInterval: capacityRefetchInterval(options, enabled, options?.cursor),
    retry: shouldRetryCapacityQuery,
    placeholderData: (previous) => previous, // Keep previous data visible during refetch
  });
}

export interface CapacityActivityQueryOptions extends CapacityPageQueryOptions {
  since?: string;
  pool?: string;
  claim?: string;
  node?: string;
  type?: string;
}

export function useCapacityActivity(options?: CapacityActivityQueryOptions) {
  const capacityDisabled = useIsFeatureDisabled("capacity");
  const enabled = !capacityDisabled && (options?.enabled ?? true);
  const params = new URLSearchParams();
  if (options?.limit !== undefined) params.set("limit", String(options.limit));
  if (options?.cursor) params.set("cursor", options.cursor);
  if (options?.since) params.set("since", options.since);
  if (options?.pool) params.set("pool", options.pool);
  if (options?.claim) params.set("claim", options.claim);
  if (options?.node) params.set("node", options.node);
  if (options?.type) params.set("type", options.type);
  const query = params.toString();
  const queryKey = [
    "capacity",
    "activity",
    options?.limit,
    options?.cursor,
    options?.since,
    options?.pool,
    options?.claim,
    options?.node,
    options?.type,
  ];
  const { guard, gatedKey } = useRadarFeature("capacity");
  return useQuery<CapacityActivityResponse>({
    queryKey: [...queryKey, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() =>
        fetchJSON<CapacityActivityResponse>(
          `/capacity/activity${query ? `?${query}` : ""}`,
          signal,
        ),
      ),
    enabled,
    staleTime: 15_000,
    refetchInterval: capacityRefetchInterval(options, enabled, options?.cursor),
    retry: shouldRetryCapacityQuery,
    placeholderData: (previous) => previous, // Keep previous data visible during refetch
  });
}

// Cluster info
export function useClusterInfo() {
  const query = useQuery<ClusterInfo>({
    queryKey: ["cluster-info"],
    queryFn: () => fetchJSON("/cluster-info"),
    staleTime: 60000, // 1 minute
    // Poll faster when CRD discovery is in progress
    refetchInterval: (query) => {
      const status = query.state.data?.crdDiscoveryStatus;
      return status === "discovering" ? 2000 : false;
    },
  });
  return query;
}

function cachedContextName(queryClient: QueryClient): string | undefined {
  return queryClient.getQueryData<ClusterInfo>(["cluster-info"])?.context
    ?? queryClient.getQueryData<{ context: string }>(["connection-status"])?.context;
}

function onCurrentCluster(queryClient: QueryClient, resource: string): string {
  const clusterId = /\/c\/([^/]+)$/.exec(getBasename())?.[1];
  const context = cachedContextName(queryClient);
  const cluster = clusterId ?? (context && context !== "in-cluster" ? parseContextName(context).clusterName : undefined);
  return cluster ? `${resource} on ${cluster}` : resource;
}

// Version check
export type InstallMethod =
  "homebrew" | "krew" | "scoop" | "direct" | "desktop";

export interface WhatsNewState {
  currentVersion: string;
  // "server": seenVersion / priorInstall are authoritative (local installs).
  // "browser": the client keeps its own record (in-cluster).
  storage: "server" | "browser";
  seenVersion?: string;
  priorInstall?: boolean;
}

export function useWhatsNewState(enabled: boolean) {
  return useQuery<WhatsNewState>({
    queryKey: ["whats-new", getApiBase()],
    queryFn: () => fetchJSON("/whats-new"),
    enabled,
    // Refetched on focus (the app default is off), so another tab's
    // acknowledgment clears this tab's dot.
    staleTime: 0,
    refetchOnWindowFocus: true,
    retry: false,
  });
}

export async function markWhatsNewSeen(version: string): Promise<void> {
  const response = await apiFetch(`${getApiBase()}/whats-new/seen`, {
    method: "POST",
    // Bookkeeping that follows the dialog, not a separate action.
    headers: { "Content-Type": "application/json", ...automaticRequestHeaders() },
    body: JSON.stringify({ version }),
  });
  if (!response.ok) throw new ApiError(`HTTP ${response.status}`, response.status);
}

export interface VersionInfo {
  currentVersion: string;
  buildChannel?: 'stable' | 'prerelease' | 'custom' | 'development';
  latestVersion?: string;
  updateAvailable: boolean;
  releaseUrl?: string;
  releaseNotes?: string;
  installMethod: InstallMethod;
  updateCommand?: string;
  /**
   * Desktop install that cannot update itself, and how the user updates instead:
   * a new AppImage, a new .deb/.rpm through the package manager, or a download
   * because Radar can't write to its folder. Absent: Desktop can update in place.
   */
  manualUpdate?: 'appimage' | 'package' | 'download';
  /** A newer release with no file for this desktop install yet. */
  pendingVersion?: string;
  error?: string;
  /** Set here, not by the server, on a failed check: whether the last successful one offered an update. */
  lastOffered?: boolean;
  productHuntLaunch?: { enabled: boolean; url: string; start: string; end: string };
}

const UPDATE_CHECK_STORAGE_KEY_PREFIX = 'radar-update-check';

export function utcDay(now: Date): string {
  return now.toISOString().slice(0, 10)
}

export function markDailyUpdateCheckAttempt(
  storage: Pick<Storage, 'getItem' | 'setItem'>,
  apiBase: string,
  now: Date,
): boolean {
  const storageKey = `${UPDATE_CHECK_STORAGE_KEY_PREFIX}:${apiBase}`
  const day = utcDay(now)
  try {
    if (storage.getItem(storageKey) === day) return false

    storage.setItem(storageKey, day)
    return true
  } catch {
    return false
  }
}

function markUpdateCheckAttempt(): boolean {
  try {
    return markDailyUpdateCheckAttempt(localStorage, getApiBase(), new Date())
  } catch {
    return false
  }
}

export async function triggerDailyUpdateCheck(
  deploymentMode: DeploymentMode | undefined,
): Promise<void> {
  if (deploymentMode !== 'in-cluster' || !markUpdateCheckAttempt()) return
  await fetch(apiUrl('/version-check/browser'), {
    method: 'POST',
    headers: getAuthHeaders(),
    credentials: getCredentialsMode(),
    keepalive: true,
  })
}

function keepLastOffer(previous: unknown, next: unknown): VersionInfo {
  const [before, info] = [previous as VersionInfo | undefined, next as VersionInfo]
  if (!before || !info.error) return info
  return { ...info, lastOffered: before.error ? before.lastOffered : before.updateAvailable }
}

export function versionCheckQueryOptions(apiBase: string) {
  return {
    queryKey: ["version-check", apiBase],
    queryFn: () => fetchJSON<VersionInfo>('/version-check'),
    structuralSharing: keepLastOffer,
    staleTime: 60 * 60 * 1000, // 1 hour
    // A visible desktop window finds a pending release's files without a
    // restart. A failed check can't say whether one is still pending.
    refetchInterval: (query: { state: { data?: VersionInfo } }) => {
      const info = query.state.data
      return info?.installMethod === 'desktop' && (info.pendingVersion || info.error) ? 60 * 60 * 1000 : false as const
    },
    retry: false, // Don't retry on failure
  };
}

/** The connected Radar's version, from the version check the app already runs; undefined until known. */
export function useRadarVersion(): string | undefined {
  const { data } = useQuery<VersionInfo>(versionCheckQueryOptions(getApiBase()))
  const { radarVersion } = useRadarUpgradeHost()
  return data?.currentVersion || radarVersion || undefined
}

export function useVersionCheck() {
  const capabilities = useCapabilities()
  const apiBase = getApiBase()
  const deploymentMode = capabilities.data
    ? (capabilities.data.deployment?.mode ?? 'local')
    : undefined

  const query = useQuery<VersionInfo>(versionCheckQueryOptions(apiBase));

  useEffect(() => {
    if (query.isSuccess) void triggerDailyUpdateCheck(deploymentMode).catch(() => {})
  }, [apiBase, deploymentMode, query.isSuccess])

  return query;
}

/**
 * Guards a fetch for an endpoint the connected Radar may predate (see
 * radarFeatures.ts). Features requiring affirmative support wait for the
 * flag. Others can probe while support is unknown. A known-old version or
 * an unknown-route 404 from a probe raises RadarFeatureUnsupportedError,
 * which sections render as an upgrade note.
 *
 * Spread `gatedKey` into the query key. A gate decided from early information
 * (a host-supplied version before /capabilities answers) can lift later, and
 * the key change is what makes the query fetch for real; ungated keys are
 * unchanged.
 *
 * `upgrade` is set when a control the feature backs must render disabled with
 * RadarUpgradeNote's copy: the Radar is known to be too old, or failed to
 * answer /api/capabilities (see radarControlBlocked). Controls requiring
 * affirmative support instead get `blockedReason` while checking or unavailable.
 */
export function useRadarFeature(feature: RadarFeature) {
  const { data: capabilities, isError: capabilitiesFailed, refetch: refetchCapabilities } = useCapabilities()
  const { data: versionInfo } = useQuery<VersionInfo>(versionCheckQueryOptions(getApiBase()))
  const { radarVersion } = useRadarUpgradeHost()
  const currentVersion = versionInfo?.currentVersion || radarVersion
  const latestVersion = versionInfo?.latestVersion
  const support = radarFeatureSupport(feature, capabilities, currentVersion)
  // Stable across renders, so a callback built on guard keeps its identity.
  const guard = useCallback(
    <T,>(request: () => Promise<T>): Promise<T> => guardRadarFeature(feature, support, { currentVersion, latestVersion }, request),
    [feature, support, currentVersion, latestVersion],
  )
  const gatedKey = useMemo(() => (support === 'unsupported' ? ['radar-feature-unsupported'] : []), [support])
  const blockedReason = radarControlBlockedReason(feature, support, capabilitiesFailed)

  return {
    support,
    capabilitiesFailed,
    refetchCapabilities,
    blockedReason,
    upgrade: !blockedReason && radarControlBlocked(support, capabilitiesFailed)
      ? radarUpgradeRequirement(feature, { currentVersion, latestVersion })
      : null,
    gatedKey,
    guard,
  }
}

// ============================================================================
// Desktop Update API hooks
// ============================================================================

export type DesktopUpdateState =
  "idle" | "downloading" | "ready" | "applying" | "error";

export interface DesktopUpdateStatus {
  state: DesktopUpdateState;
  progress?: number; // 0.0 - 1.0 during download
  version?: string;
  error?: string;
}

const desktopStatusKey = ["desktop-update-status"] as const;

export function useStartDesktopUpdate() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async () => {
      const response = await apiFetch(`${getApiBase()}/desktop/update`, {
        method: "POST",
      });
      if (!response.ok) {
        const error = await readErrorBody(response);
        throw new Error(error.error || `HTTP ${response.status}`);
      }
      return response.json();
    },
    onSettled: () => queryClient.invalidateQueries({ queryKey: desktopStatusKey }),
    meta: {
      errorMessage: "Failed to start update",
    },
  });
}

export function useDesktopUpdateStatus(enabled: boolean) {
  return useQuery<DesktopUpdateStatus>({
    queryKey: desktopStatusKey,
    queryFn: () => fetchJSON("/desktop/update/status"),
    networkMode: "always",
    enabled,
    retry: false,
    refetchInterval: query => {
      const state = query.state.data?.state;
      return state === "downloading" || state === "applying" ? 500 : false;
    },
    staleTime: 0,
  });
}

export function useApplyDesktopUpdate() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async () => {
      const response = await apiFetch(`${getApiBase()}/desktop/update/apply`, {
        method: "POST",
      });
      if (!response.ok) {
        const error = await readErrorBody(response);
        throw new Error(error.error || `HTTP ${response.status}`);
      }
      return response.json();
    },
    onError: () => queryClient.invalidateQueries({ queryKey: desktopStatusKey }),
    // No success toast: the update card shows the restart, in the corner a
    // toast would cover.
    meta: {
      errorMessage: "Failed to apply update",
    },
  });
}

// Runtime stats for debug overlay
export interface RuntimeStats {
  heapMB: number;
  heapObjectsK: number;
  goroutines: number;
  uptimeSeconds: number;
  typedInformers?: number;
  dynamicInformers?: number;
}

// ============================================================================
// Resource search (GET /api/search) — the existing search engine, RBAC-filtered
// and ranked server-side. Mirrors internal/search.Hit / .Result.
// ============================================================================

export interface SearchMatchedField {
  token: string;
  /** "name" | "namespace" | "label:k" | "annotation:k" | "image" | "kind" | "content:path" */
  site: string;
  score: number;
}

export interface SearchSummaryContext {
  health?: string;
  issueCount?: number;
  managedBy?: { kind?: string; name?: string } | null;
}

export interface SearchHit {
  score: number;
  kind: string;
  group?: string;
  namespace?: string;
  name: string;
  matched?: SearchMatchedField[];
  summaryContext?: SearchSummaryContext;
  /** Embedder (Radar Hub) only: the cluster this hit belongs to, for
   *  cross-cluster fleet search. Standalone Radar (single-cluster) leaves these
   *  unset — the omnibar keys + displays the cluster only when present. */
  cluster?: string;
  clusterName?: string;
}

export interface SearchResult {
  hits: SearchHit[];
  total: number;
  searched: number;
  total_matched: number;
  /** From Radars that predate search coverage: "time_limit" when scan report findings were only partly searched. */
  incomplete_findings?: string;
  /** From Radars that predate search coverage: some namespaces' scan reports were left out, access not confirmed yet. */
  access_incomplete?: boolean;
  /** Absent from Radars that predate search coverage, which say nothing about it. */
  coverage?: SearchCoverage;
}

const SEARCH_MIN_QUERY = 2;

// useSearch hits the resource-search engine. The caller supplies the (already
// debounced) query; the hook is enabled only past the min length. include=none
// keeps the per-hit payload identity-only; context=status attaches health/issueCount,
// while context=summary also requests navigation. React Query's AbortSignal cancels
// overlapping scans on a new query. keepPreviousData avoids flicker while the
// next query resolves.
export function useSearch(
  query: string,
  opts?: {
    limit?: number;
    context?: "summary" | "status" | "none";
    enabled?: boolean;
    globalNs?: boolean;
    /** Re-query on an interval decided from the latest response. */
    refetchInterval?: (data: SearchResult | undefined) => number | false;
  },
) {
  const trimmed = query.trim();
  const enabled = (opts?.enabled ?? true) && trimmed.length >= SEARCH_MIN_QUERY;
  const limit = opts?.limit ?? 20;
  const context = opts?.context ?? "summary";
  // Searches always ignore the saved namespace pick. Keep globalNs as the
  // explicit global-search marker used by the omnibar and embedded hosts.
  const globalNs = opts?.globalNs ?? false;
  return useQuery<SearchResult>({
    queryKey: ["search", trimmed, limit, context, globalNs],
    queryFn: ({ signal }) =>
      fetchJSON<SearchResult>(
        `/search?q=${encodeURIComponent(trimmed)}&limit=${limit}&include=none&context=${context}${globalNs ? "&globalNs=1" : ""}`,
        signal,
      ),
    enabled,
    staleTime: 2000,
    refetchInterval: (q) => opts?.refetchInterval?.(q.state.data) ?? false,
    placeholderData: (prev) => prev, // keepPreviousData
  });
}

export interface HealthResponse {
  status: string;
  resourceCount: number;
  runtime: RuntimeStats;
}

export function useRuntimeStats(enabled: boolean = true) {
  return useQuery<HealthResponse>({
    queryKey: ["health"],
    queryFn: () => fetchJSON("/health"),
    staleTime: 2000, // 2 seconds
    refetchInterval: enabled ? 3000 : false, // Refresh every 3 seconds when enabled
    enabled,
  });
}

// Capabilities (RBAC-based feature flags)
export function useCapabilities() {
  const connected = useClusterConnected();
  return useQuery<Capabilities>({
    queryKey: ["capabilities"],
    queryFn: () => fetchJSON("/capabilities"),
    staleTime: 60000, // 1 minute - cached on backend too
    // Re-check periodically so transient failures self-correct, but not while
    // the cluster is down: reconnecting refreshes every query anyway.
    refetchInterval: (query) => connected ? capabilitiesRefetchInterval(query, 60000) : false,
  });
}

// A result built on a failed access check is kept by the server for only 5s;
// ask again soon, backing off while the checks keep failing.
export function capabilitiesRefetchInterval(
  query: { state: { dataUpdatedAt: number; data?: Pick<Capabilities, "checksIncomplete"> } },
  settled: number | false,
): number | false {
  return backoffRefetchInterval(query, query.state.dataUpdatedAt, !!query.state.data?.checksIncomplete, settled);
}

const failedAnswerStreaks = new WeakMap<object, { answeredAt: number; count: number }>();

// backoffRefetchInterval polls 5s, 10s, 20s… up to 60s after consecutive
// failed answers, so a struggling apiserver isn't asked more often the longer
// it struggles; answeredAt identifies an answer, since React Query asks for
// the interval more than once per fetch.
export function backoffRefetchInterval(query: object, answeredAt: number, failing: boolean, settled: number | false): number | false {
  const previous = failedAnswerStreaks.get(query) ?? { answeredAt: 0, count: 0 };
  const streak = answeredAt === previous.answeredAt ? previous : { answeredAt, count: failing ? previous.count + 1 : 0 };
  failedAnswerStreaks.set(query, streak);
  if (!failing || streak.count === 0) return settled;
  return Math.min(5000 * 2 ** (streak.count - 1), 60_000);
}

// ============================================================================
// In-product Cloud Connect (driver lane)
// ============================================================================

export interface CloudInstallRecoveryGuidance {
  summary: string
  lines?: string[]
  inspect?: string[]
  clusterUrl?: string
}

export interface CloudInstallPlanSummary {
  mode: 'fresh' | 'adopt'
  contextName: string
  namespace: string
  release: string
  defaultClusterName: string
  targetChartVersion: string
  targetAppVersion: string
  currentChartVersion?: string
  currentRevision?: number
  currentImageTag?: string
  preservedImageRepository?: string
  uncertainty?: string
  advisories?: string[]
  sharedListener?: boolean
  retainedPodExec?: boolean
}

export interface CloudInstallConnected {
  clusterId: string
  clusterUrl: string
  trackCommand: string
  rollback?: CloudInstallRecoveryGuidance
}

export interface CloudInstallFailure {
  kind: string
  message: string
  guidance?: CloudInstallRecoveryGuidance
  retrySafe: boolean
}

// What Radar did before it stopped: the operation it planned, how far it got,
// and what it could establish about the cluster. Evidence for the card, and
// the input to the exit it offers — the two are decided separately.
export interface CloudInstallAttempted {
  mode: 'fresh' | 'adopt' | 'gitops'
  namespace: string
  release: string
  stage: CloudInstallStage
  // Discovery saw only the default namespace; a fresh plan is not proof that
  // no Radar exists elsewhere.
  partialScan?: boolean
  // A complete scan found no Radar running, but Helm's release records could
  // not be read, so a leftover release cannot be ruled out.
  releaseUnread?: boolean
  // GitOps only: the Hub install-page tab of the verified owning controller.
  method?: 'argocd' | 'flux' | ''
}

export type CloudInstallStage = 'inspect' | 'prepare' | 'preflight'

export interface CloudInstallBlocked {
  reason: 'gitops' | 'preflight' | 'unsupported'
  // The Kubernetes user the attempt acted as; absent when the API server
  // would not say.
  identity?: string
  // Preflight only: what would unblock it, and the Helm operation that was
  // dry-run — the plan card never renders when preflight blocks, so the
  // blocked card states what Radar tried itself.
  cause?: 'permissions' | 'cluster' | 'verification'
  attempted?: CloudInstallAttempted
  message: string
  blocking?: string[]
}

export type CloudInstallState =
  | 'idle'
  | 'preparing'
  | 'ready'
  | 'starting'
  | 'awaiting_approval'
  | 'provisioning'
  | 'waiting_tunnel'
  | 'connected'
  | 'failed'
  | 'blocked'

export interface CloudInstallStatus {
  flowId?: string
  state: CloudInstallState
  // Preparing only: the check the server is running now.
  prepareStep?: CloudInstallStage
  plan?: CloudInstallPlanSummary
  clusterName?: string
  connectUrl?: string
  connected?: CloudInstallConnected
  failure?: CloudInstallFailure
  blocked?: CloudInstallBlocked
}

export const cloudInstallActive = (state: CloudInstallState | undefined): boolean =>
  state === 'preparing' ||
  state === 'ready' ||
  state === 'starting' ||
  state === 'awaiting_approval' ||
  state === 'provisioning' ||
  state === 'waiting_tunnel';

// Poll while a flow is live so progress renders in near-real-time; the flow
// itself is server-owned, so this hook merely observes (and re-attaches after
// a page reload). gcTime 0: never cache connect-flow payloads.
// What the Hub says about connecting to it. Fetched from the Hub itself, not
// from Radar's API, so the dialog states current terms instead of whatever was
// compiled into this binary months ago — a stale free-tier claim is a promise
// Radar can't keep. Every field is optional and falls back per-field, so a Hub
// that doesn't serve this (self-hosted, older, offline) renders exactly what
// Radar renders today.
export interface CloudConnectInfo {
  assurances?: string[]
  notice?: string
  // Free-tier terms as a prose fragment completing "Radar Cloud is ___."
  // (e.g. "free to start"); the dialog's free-plan line capitalizes it.
  // Separate from assurances: chip copy and sentence copy have different
  // grammar, and reusing one as the other breaks whenever either is reworded.
  freeTier?: string
}

// Deliberately a bare cross-origin GET: no credentials, no identifiers. The
// Hub learns what any HTTP request reveals plus `about`, below: the lane the
// footer renders, this deployment's mode, and which in-app hint opened the
// dialog, all closed enums, so nothing about the cluster or the person rides
// along. Part of the query key so a lane change (a driver install that just
// became tunneled, say) or a different hint refetches instead of reusing the
// other's copy.
export function useCloudConnectInfo(
  apiUrl: string | undefined,
  enabled: boolean,
  about: { lane: "driver" | "wizard"; mode?: DeploymentMode; entry?: CloudHintEntry | null },
) {
  const params = new URLSearchParams({ lane: about.lane });
  if (about.mode) params.set("mode", about.mode);
  if (about.entry) params.set("entry", about.entry);
  return useQuery<CloudConnectInfo>({
    queryKey: ["cloud-connect-info", apiUrl, about.lane, about.mode, about.entry ?? null],
    queryFn: async () => {
      const res = await fetch(`${apiUrl}/api/connect/info?${params}`, {
        credentials: "omit",
        signal: AbortSignal.timeout(4000),
      });
      if (!res.ok) throw new Error(`connect info: ${res.status}`);
      return res.json();
    },
    // No apiUrl means the server decided this deployment must not fetch.
    enabled: enabled && !!apiUrl,
    staleTime: 5 * 60 * 1000,
    retry: false,
  });
}

// preparing: the prepare request is in flight. It answers only once every
// check has run, and the cached status from before it says idle, so without
// this nothing would poll and the steps could not advance.
export function useCloudInstallStatus(enabled: boolean, preparing = false) {
  const queryClient = useQueryClient()
  const query = useQuery<CloudInstallStatus>({
    queryKey: ['cloud-install-status'],
    queryFn: () => fetchJSON('/cloud/install/status'),
    enabled,
    gcTime: 0,
    staleTime: 0,
    refetchInterval: (q) => {
      if (preparing || q.state.data?.state === 'preparing') return 1000
      return cloudInstallActive(q.state.data?.state) ? 1500 : false
    },
  })
  return {
    ...query,
    invalidate: () => queryClient.invalidateQueries({ queryKey: ['cloud-install-status'] }),
  }
}

// In-cluster Radar describing its own installation, so the modal can route to
// the right handoff instead of a generic signup link.
export interface CloudConnectSelf {
  ownership: 'helm' | 'gitops' | 'ambiguous' | 'unknown'
  namespace?: string
  release?: string
  deploymentName?: string
  chart?: string
  controller?: string
  controllerRef?: {
    group?: string
    kind: string
    namespace?: string
    name: string
  }
  // 'nkp' when Nutanix NKP manages this install: wizardUrl then opens Radar
  // Cloud's NKP steps. Older Radar omits it.
  platform?: 'nkp'
  wizardUrl?: string
}

export function useCloudConnectSelf(enabled: boolean) {
  return useQuery<CloudConnectSelf>({
    queryKey: ['cloud-connect-self'],
    queryFn: () => fetchJSON('/cloud/connect/self'),
    enabled,
    staleTime: 60000,
  })
}

// What the driver-lane dialog learns about the cluster when it opens: the
// chart's Deployments already carrying Cloud connection settings, so a
// cluster that is already connected is pointed at rather than re-offered.
export interface CloudInstallConnectedRadar {
  namespace: string
  deployment: string
  release?: string
  // The Hub the Deployment names, when it is not the one this Radar uses.
  hubHost?: string
  // The cluster's page in Radar Cloud, when its Hub is ours and its id is known.
  clusterUrl?: string
}

export interface CloudInstallDiscovered {
  connected: CloudInstallConnectedRadar[]
  partialScan: boolean
}

// Keyed by context: a switch must not describe the previous cluster. The
// lookup lists Deployments across the cluster, so a caller that only words a
// hint can reuse an answer up to maxAgeMs old. Those answers are cached under
// their own key: the Cloud dialog passes none and must never show an old
// answer while it asks again.
export function useCloudInstallDiscover(
  enabled: boolean,
  contextName: string | undefined,
  { maxAgeMs = 0 }: { maxAgeMs?: number } = {},
) {
  return useQuery<CloudInstallDiscovered>({
    queryKey: maxAgeMs > 0 ? ['cloud-install-discover', contextName, 'reusable'] : ['cloud-install-discover', contextName],
    queryFn: () => fetchJSON('/cloud/install/discover'),
    enabled,
    staleTime: maxAgeMs,
    gcTime: maxAgeMs,
    retry: false,
  })
}

export function prepareCloudInstall(): Promise<CloudInstallStatus> {
  return fetchJSON('/cloud/install/prepare', { method: 'POST' })
}

export function startCloudInstall(body: {
  flowId: string
  clusterName: string
  acceptAdoption?: boolean
  acknowledgeIncompleteDiscovery?: boolean
  acknowledgeSharedListener?: boolean
}): Promise<CloudInstallStatus> {
  return fetchJSON('/cloud/install/start', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
}

export function cancelCloudInstall(flowId: string): Promise<CloudInstallStatus> {
  return fetchJSON('/cloud/install/cancel', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ flowId }),
  })
}

export function dismissCloudInstall(flowId: string): Promise<CloudInstallStatus> {
  return fetchJSON('/cloud/install/dismiss', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ flowId }),
  })
}

// Namespace-scoped capabilities. Users with namespace-scoped RoleBindings may
// have these permissions in specific namespaces.
export function useNamespaceCapabilities(
  namespace: string | undefined,
  globalCaps: Capabilities | undefined,
) {
  const needsCheck = namespace && globalCaps;
  const connected = useClusterConnected();
  return useQuery<Capabilities & { namespaceProtected?: boolean }>({
    queryKey: ["capabilities", namespace],
    queryFn: () =>
      fetchJSON(`/capabilities?namespace=${encodeURIComponent(namespace!)}`),
    enabled: !!needsCheck,
    staleTime: 60000,
    refetchInterval: (query) => connected ? capabilitiesRefetchInterval(query, false) : false,
  });
}

// Auth
export type CloudRole = "owner" | "member" | "viewer";

export interface AuthMe {
  authEnabled: boolean;
  authMode?: string;
  username?: string;
  groups?: string[];
  /** Pre-computed Cloud tier from `cloud:<tier>` group prefix.
   *  Absent when not running under Cloud (OSS, OIDC, no role group). */
  cloudRole?: CloudRole;
  /** Proxy mode only: whether an upstream sign-out URL is configured.
   *  When false, logout clears Radar's cookie but the proxy may re-auth
   *  the same user on the next request. */
  proxyLogoutConfigured?: boolean;
  /** Connected and the user's access is known: true when their RBAC allows
   *  reading no namespace at all. Absent when access couldn't be determined. */
  noNamespaceAccess?: boolean;
}

export function useAuthMe() {
  return useQuery<AuthMe>({
    queryKey: ["auth-me"],
    queryFn: () => fetchJSON("/auth/me"),
    staleTime: 300000, // 5 minutes
  });
}

/**
 * useNamespaceAccess asks the server to run namespace discovery for the caller,
 * so the answer never depends on whether the permission cache happens to hold
 * an entry. A user with no access is waiting on an admin; re-check every
 * minute so the banner clears once a binding lands.
 */
export function useNamespaceAccess(enabled: boolean) {
  return useQuery<AuthMe>({
    queryKey: ["namespace-access"],
    queryFn: () => fetchJSON("/auth/me?check=namespaces"),
    enabled,
    staleTime: 60000,
    // Stop only on an explicit false: an absent field means discovery couldn't
    // answer this time, which says nothing about the user's access.
    refetchInterval: (query) => (query.state.data?.noNamespaceAccess === false ? false : 60000),
  });
}

// Tier ordering for Cloud-role gates. Mirrors radar OSS pkg/auth
// CloudRole.AtLeast — the frontend must agree with the backend on what
// "member-or-higher" means; otherwise we'd hide a button the
// backend would happily honor (or vice versa).
const CLOUD_ROLE_RANK: Record<string, number> = {
  viewer: 1,
  member: 2,
  owner: 3,
};

/**
 * useCloudRole returns the caller's Cloud tier (`owner` / `member` /
 * `viewer`) and a `canAtLeast(min)` gate. When no Cloud role is
 * present (OSS, OIDC, no role group, OR auth/me is still loading),
 * `canAtLeast` returns true — the gate is strictly additive for
 * Cloud-attributed users, mirroring the backend's `requireCloudRole`
 * semantics. It gates Radar's own features (settings, integrations), never
 * operations that run as the user, which Kubernetes RBAC decides.
 *
 * Why optimistic during load: a gated empty state rendered briefly to
 * OSS / kubectl-plugin users before auth/me resolves is a worse regression
 * than a Cloud viewer seeing content for a tick before being gated out.
 */
export function useCloudRole() {
  const { data, isLoading } = useAuthMe();
  const role = data?.cloudRole;
  return {
    role,
    isLoading,
    isCloudUser: !!role,
    canAtLeast: (min: CloudRole) => {
      if (!role) return true; // not Cloud-attributed (incl. still-loading) → no gate
      return (CLOUD_ROLE_RANK[role] ?? 0) >= (CLOUD_ROLE_RANK[min] ?? 0);
    },
  };
}

/**
 * useCanHelmAct answers whether Helm write buttons are usable for a release in
 * `namespace`. With auth on, Helm runs as the signed-in user, so the check is
 * the user's own Kubernetes RBAC in that namespace (Helm writes each release as
 * a Secret there); the Cloud role says nothing about cluster access when IdP
 * groups grant it. Without auth, Helm runs as Radar's ServiceAccount, which
 * needs the chart's rbac.helm=true.
 */
export function useCanHelmAct(namespace?: string): { allowed: boolean; reason?: string } {
  const { canHelmWrite, helmWriteUnknown, namespaceProtected, reasons, needs, impersonation } = useNamespacedCapabilities(namespace);
  const authEnabled = useIsAuthEnabled();
  if (namespaceProtected) {
    return { allowed: false, reason: "Radar protects its own namespace. Use Helm outside Radar to manage this release." };
  }
  // An operator switch or Radar's ceiling decides before the person's own RBAC.
  const radarReason = radarCapabilityCopy({ reasons, needs, impersonation }, 'helmWrite');
  if (!canHelmWrite && radarReason) {
    return { allowed: false, reason: radarReason };
  }
  // Without a namespace answer (still loading, or the check failed) the global
  // value only says the user can create Secrets somewhere, which would enable
  // actions the server then refuses.
  if (authEnabled && helmWriteUnknown) {
    return { allowed: false, reason: `Couldn't confirm your permissions in ${namespace} yet.` };
  }
  if (canHelmWrite) return { allowed: true };
  if (authEnabled) {
    return {
      allowed: false,
      reason: namespace
        ? `Your Kubernetes permissions don't allow managing Helm releases in ${namespace} (creating Secrets there).`
        : "Your Kubernetes permissions don't allow managing Helm releases.",
    };
  }
  return {
    allowed: false,
    reason: "Helm write permissions required. Set rbac.helm=true in the Radar Helm chart values.",
  };
}

// Namespaces
export function useNamespaces() {
  const connected = useClusterConnected();
  return useQuery<Namespace[]>({
    queryKey: ["namespaces"],
    queryFn: () => fetchJSON("/namespaces"),
    staleTime: 30000, // 30 seconds
    refetchInterval: (query) => namespacesRefetchInterval(query, connected),
  });
}

// A 5xx is a list Radar couldn't read (a timed-out LIST or access check), not
// an empty one; ask again (backing off) until it answers. A denial won't
// change by polling, and while the cluster is disconnected reconnecting
// refreshes every query anyway.
export function namespacesRefetchInterval(query: { state: { status: string; error: unknown; dataUpdatedAt: number; errorUpdatedAt: number } }, connected = true): number | false {
  if (!connected) return false;
  const { status, error, dataUpdatedAt, errorUpdatedAt } = query.state;
  const failing = status === "error" && error instanceof ApiError && error.status >= 500;
  return backoffRefetchInterval(query, Math.max(dataUpdatedAt, errorUpdatedAt), failing, false);
}

// Topology (for manual refresh)
export function useTopology(
  namespaces: string[],
  viewMode: string = "resources",
  options?: {
    enabled?: boolean;
    includeReplicaSets?: boolean;
    refetchInterval?: number | false;
  },
) {
  const params = new URLSearchParams();
  if (namespaces.length > 0) params.set("namespaces", namespaces.join(","));
  if (viewMode) params.set("view", viewMode);
  if (options?.includeReplicaSets) params.set("includeReplicaSets", "true");
  const queryString = params.toString();

  return useQuery<Topology>({
    queryKey: [
      "topology",
      getApiBase(),
      namespaces,
      viewMode,
      options?.includeReplicaSets ?? false,
    ],
    queryFn: () =>
      fetchJSON(`/topology${queryString ? `?${queryString}` : ""}`),
    staleTime: 5000, // 5 seconds
    enabled: options?.enabled !== false,
    refetchInterval: options?.refetchInterval,
  });
}

interface ApplicationsResponse {
  applications: AppRow[];
  /** Absent when Radar could not establish inventory coverage. */
  access?: { restricted: boolean };
}

export function useApplications(
  namespaces: string[],
  options?: { enabled?: boolean },
) {
  const params = new URLSearchParams();
  if (namespaces.length > 0) params.set("namespaces", namespaces.join(","));
  const queryString = params.toString();

  const enabled = options?.enabled !== false;
  const { guard, gatedKey } = useRadarFeature("applications");
  return useQuery<ApplicationsResponse>({
    queryKey: ["applications", namespaces, ...gatedKey],
    queryFn: () =>
      guard(() =>
        fetchJSON<ApplicationsResponse>(
          `/applications${queryString ? `?${queryString}` : ""}`,
        ),
      ),
    staleTime: 30_000,
    retry: shouldRetryRadarQuery,
    // Only poll while a consumer needs the index; gated off it must not keep the
    // background refetch alive. A Radar that predates the endpoint never will.
    enabled,
    refetchInterval: (query) =>
      enabled && !(query.state.error instanceof RadarFeatureUnsupportedError)
        ? APPLICATIONS_REFRESH_INTERVAL_MS
        : false,
  });
}

export function useApplicationHistory(
  appKey: string | undefined,
  namespaces: string[],
  options?: { enabled?: boolean },
) {
  const params = new URLSearchParams();
  if (appKey) params.set("app", appKey);
  if (namespaces.length > 0) params.set("namespaces", namespaces.join(","));
  const queryString = params.toString();

  return useQuery<AppHistory>({
    queryKey: ["application-history", appKey, namespaces],
    queryFn: appKey
      ? () => fetchJSON(`/applications/history?${queryString}`)
      : skipToken,
    enabled: Boolean(appKey) && (options?.enabled ?? true),
    staleTime: 15_000,
    refetchInterval: APPLICATIONS_REFRESH_INTERVAL_MS,
  });
}

// How often a page asks again while Radar is still connecting to argocd-server,
// and while it retries after a failure. Radar re-checks a failed connection at
// most every 30s, so asking more often while retrying adds requests without
// making the server reconnect sooner.
// A page whose last fetch failed and was waiting on something keeps asking at
// the slow rate, so a Radar or proxy outage doesn't strand it. It stops when
// Radar answered that the object is gone or the caller can't read it, since
// asking again won't change that answer.
const ARGO_CONNECTING_POLL_MS = 2000;
const ARGO_RETRYING_POLL_MS = 30_000;

type PollState<T> = {
  state: { status: string; data?: T; error?: unknown; dataUpdateCount?: number };
};

function afterFailedFetch(error: unknown, wanted: number | false): number | false {
  if (wanted === false) return false;
  if (error instanceof ApiError && [401, 403, 404].includes(error.status)) return false;
  return ARGO_RETRYING_POLL_MS;
}

export function gitopsTreeRefetchInterval(
  query: PollState<Pick<GitOpsResourceTree, "healthApiPending" | "healthApiRetrying">>,
): number | false {
  const data = query.state.data;
  const wanted = data?.healthApiPending
    ? ARGO_CONNECTING_POLL_MS
    : data?.healthApiRetrying
      ? ARGO_RETRYING_POLL_MS
      : false;
  return query.state.status === "error" ? afterFailedFetch(query.state.error, wanted) : wanted;
}

export function useGitOpsTree(
  kind: string,
  namespace: string,
  name: string,
  group?: string,
  namespaces: string[] = [],
  options?: { enabled?: boolean },
) {
  const ns = namespace || "_";
  const params = new URLSearchParams();
  if (group) params.set("group", group);
  if (namespaces.length > 0) params.set("namespaces", namespaces.join(","));
  const queryString = params.toString();

  return useQuery<GitOpsResourceTree>({
    queryKey: ["gitops-tree", kind, namespace, name, group, namespaces],
    queryFn: () =>
      fetchJSON(
        `/gitops/tree/${kind}/${ns}/${name}${queryString ? `?${queryString}` : ""}`,
      ),
    enabled: Boolean(kind && name) && (options?.enabled ?? true),
    staleTime: 5000,
    // Radar answers at once while it connects to argocd-server; ask again
    // until Argo's per-resource health is in.
    refetchInterval: gitopsTreeRefetchInterval,
  });
}

// Poll fast (2s) while a sync/rollback is in flight so the user sees the
// outcome quickly; otherwise rely on staleTime + manual refetch. Argo flips
// operationState.phase from Running/Terminating to a terminal phase, so this
// auto-quiesces on completion.
const INSIGHTS_RUNNING_POLL_MS = 2000;
const EVENTS_PENDING_POLL_MS = 5000;
const EVENTS_PENDING_FAST_POLLS = 12;

export function gitopsInsightsRefetchInterval(
  query: PollState<{
    summary?: Partial<
      Pick<
        GitOpsInsight["summary"],
        "operationPhase" | "resourceHealthApiPending" | "resourceHealthApiRetrying" | "rootEventsStatus"
      >
    >;
    capabilities?: Pick<NonNullable<GitOpsInsight["capabilities"]>, "argoConnecting" | "argoRetrying">;
  }>,
): number | false {
  const data = query.state.data;
  const phase = data?.summary?.operationPhase;
  let wanted: number | false = false;
  if (phase === "Running" || phase === "Terminating") {
    wanted = INSIGHTS_RUNNING_POLL_MS;
  } else if (data?.summary?.resourceHealthApiPending || data?.capabilities?.argoConnecting) {
    wanted = ARGO_CONNECTING_POLL_MS;
  } else if (data?.summary?.rootEventsStatus === "pending") {
    wanted =
      (query.state.dataUpdateCount ?? 0) >= EVENTS_PENDING_FAST_POLLS
        ? ARGO_RETRYING_POLL_MS
        : EVENTS_PENDING_POLL_MS;
  } else if (data?.summary?.resourceHealthApiRetrying || data?.capabilities?.argoRetrying) {
    wanted = ARGO_RETRYING_POLL_MS;
  }
  return query.state.status === "error" ? afterFailedFetch(query.state.error, wanted) : wanted;
}

export function useGitOpsInsights(
  kind: string,
  namespace: string,
  name: string,
  group?: string,
  namespaces: string[] = [],
) {
  const ns = namespace || "_";
  const params = new URLSearchParams();
  if (group) params.set("group", group);
  if (namespaces.length > 0) params.set("namespaces", namespaces.join(","));
  const queryString = params.toString();

  return useQuery<GitOpsInsight>({
    queryKey: ["gitops-insights", kind, namespace, name, group, namespaces],
    queryFn: ({ signal }) =>
      fetchJSON(
        `/gitops/insights/${kind}/${ns}/${name}${queryString ? `?${queryString}` : ""}`,
        signal,
      ),
    enabled: Boolean(kind && name),
    staleTime: 5000,
    refetchInterval: gitopsInsightsRefetchInterval,
  });
}

// Hand edits on one object Radar names a Flux manager for (the resource
// header's "Edited outside Flux" chip). The caller enables it only then.
export function useGitOpsFieldWriters(kind: string, namespace: string, name: string, group: string | undefined, enabled: boolean) {
  const { guard, gatedKey, support } = useRadarFeature("gitopsFieldWriters");
  const params = group ? `?group=${encodeURIComponent(group)}` : "";
  return useQuery<{ changes: GitOpsOutsideChange[] }>({
    queryKey: ["gitops-field-writers", kind, namespace, name, group ?? "", ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() => fetchJSON<{ changes: GitOpsOutsideChange[] }>(`/gitops/field-writers/${kind}/${namespace || "_"}/${name}${params}`, signal)),
    staleTime: 30000,
    retry: shouldRetryRadarQuery,
    enabled: enabled && Boolean(kind && name) && support !== "unsupported",
  });
}

// Fields of a Flux root's managed objects last written by a person's tool.
// The server lists the members live (bounded) on every request and keeps no
// cache, so no polling: while the tab is open (`live`), live updates refresh it
// at most every 15 s (App.tsx), and the header count and the tab share this one
// query.
export function useGitOpsOutsideChanges(kind: string, namespace: string, name: string, group: string | undefined, enabled: boolean, live: boolean) {
  const { guard, gatedKey, support } = useRadarFeature("gitopsOutsideChanges");
  const params = group ? `?group=${encodeURIComponent(group)}` : "";
  const query = useQuery<GitOpsOutsideChanges>({
    queryKey: ["gitops-outside-changes", kind, namespace, name, group ?? "", ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() => fetchJSON<GitOpsOutsideChanges>(`/gitops/outside-changes/${kind}/${namespace || "_"}/${name}${params}`, signal)),
    staleTime: 30000,
    retry: shouldRetryRadarQuery,
    enabled: enabled && Boolean(kind && name) && support !== "unsupported",
    meta: { live },
  });
  return { ...query, support };
}

// Field-level evidence behind the GitOps write guard: whether each path is in
// the object's last client-side apply or owned by its GitOps controller, plus
// the owner's sync policy. Read server-side because Radar's caches strip both.
export function fetchGitOpsWriteEvidence(body: {
  kind: string;
  group: string;
  namespace: string;
  name: string;
  paths: string[];
  owner?: { kind: string; group: string; namespace: string; name: string };
}): Promise<GitOpsWriteEvidence> {
  return fetchJSON<GitOpsWriteEvidence>("/gitops/write-evidence", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

// Full Git-rendered desired-vs-live diff for one Argo CD managed resource.
// ns/name identify the Application; the ref identifies the managed resource.
// Fetched on demand — the caller mounts this only when the user opens "Full
// diff", so it's enabled whenever the ref is resolvable. Errors surface via
// fetchJSON's ApiError (server {"error"} string as .message).
export function useArgoResourceDiff(
  appNamespace: string,
  appName: string,
  ref: GitOpsInsightRef,
) {
  const ns = appNamespace || "_";
  const params = new URLSearchParams();
  if (ref.group) params.set("group", ref.group);
  params.set("kind", ref.kind);
  if (ref.namespace) params.set("resourceNamespace", ref.namespace);
  params.set("resourceName", ref.name);

  return useQuery<GitOpsResourceDiff>({
    queryKey: [
      "argo-resource-diff",
      appNamespace,
      appName,
      ref.group,
      ref.kind,
      ref.namespace,
      ref.name,
    ],
    queryFn: () =>
      fetchJSON(
        `/argo/applications/${ns}/${appName}/resource-diff?${params.toString()}`,
      ),
    enabled: Boolean(appName && ref.kind && ref.name),
    staleTime: 15_000,
  });
}

export interface RenderedFieldChange {
  path: string[];
  before?: unknown;
  after?: unknown;
}

export interface RenderedResourceChange {
  group?: string;
  kind: string;
  namespace?: string;
  name: string;
  operation: "added" | "removed" | "modified";
  fields: RenderedFieldChange[];
}

export interface RenderedSyncDiff {
  changes: RenderedResourceChange[];
  partial?: boolean;
  secretsMasked?: boolean;
}

// Compares rendered Argo CD manifests between two retained sync revisions.
// When `previousSyncID` is omitted (undefined or ""), uses legacy adjacent mode
// (`syncID >= 1` compared against `syncID - 1`). When `previousSyncID` is set
// (including `"0"`), compares arbitrary distinct retained syncs (`previousSyncID`
// → `syncID`) with their recorded 40-hex Git SHAs (`previous` → `revision`).
// Optional `renderKey` (UID + render-relevant spec fingerprint, excluding
// `metadata.generation` which Argo CD bumps on routine status writes) scopes
// the query key so an open comparison re-fetches only when render settings or
// Application identity actually change.
export function useArgoSyncDiff(
  namespace: string,
  name: string,
  syncID: string,
  previous: string,
  revision: string,
  previousSyncID?: string,
  renderKey?: string,
) {
  const params = new URLSearchParams({ syncID, previous, revision });
  if (previousSyncID !== undefined && previousSyncID !== "") {
    params.set("previousSyncID", previousSyncID);
  }
  return useQuery<RenderedSyncDiff>({
    queryKey: ["argo-sync-diff", getApiBase(), namespace, name, syncID, previous, revision, previousSyncID ?? "", renderKey ?? ""],
    queryFn: ({ signal }) => fetchJSON(`/argo/applications/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/sync-diff?${params}`, signal),
    enabled: Boolean(namespace && name && syncID !== "" && previous && revision),
    // Results depend on today's render settings and the viewer's access.
    gcTime: 0,
    staleTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  });
}

// Git commit metadata for one deployed revision of an Argo CD Application.
// Enabled only when a revision is known and the caller passes `enabled` (gated
// on capabilities.revisionMetadataAvailable). Cached long — a resolved SHA's
// metadata is effectively immutable.
export function useArgoRevisionMetadata(
  appNamespace: string,
  appName: string,
  revision: string | undefined,
  opts?: { sourceIndex?: number; project?: string; enabled?: boolean },
) {
  const ns = appNamespace || "_";
  const params = new URLSearchParams();
  if (revision) params.set("revision", revision);
  if (opts?.sourceIndex != null)
    params.set("sourceIndex", String(opts.sourceIndex));
  if (opts?.project) params.set("project", opts.project);

  return useQuery<ArgoRevisionMetadata>({
    queryKey: [
      "argo-revision-metadata",
      appNamespace,
      appName,
      revision,
      opts?.sourceIndex,
      opts?.project,
    ],
    queryFn: () =>
      fetchJSON(
        `/argo/applications/${ns}/${appName}/revision-metadata?${params.toString()}`,
      ),
    enabled: Boolean(appName && revision) && (opts?.enabled ?? true),
    staleTime: 5 * 60_000,
  });
}

// A cluster-scoped resource sends "_" as its namespace segment: proxies in
// front of Radar (Radar Cloud's among them) merge "//", which drops the
// segment and leaves a path no route matches.
function resourcePathSegments(
  kind: string,
  namespace: string,
  name: string,
  emptyNamespaceSegment = "_",
): string {
  return `${kind}/${namespace || emptyNamespaceSegment}/${name}`;
}

// A Radar without the clusterScopedPlaceholder flag reads "_" on the update and
// audit routes as a real namespace, so until the flag is confirmed these
// routes keep the empty segment every Radar accepts when reached directly.
function useEmptyNamespaceSegment() {
  const { data: capabilities, isPending } = useCapabilities();
  return {
    segment: capabilities?.features?.clusterScopedPlaceholder ? "_" : "",
    pending: isPending,
  };
}

// Generic resource fetching - returns resource with relationships
export function fetchResourceWithRelationships<T>(
  kind: string,
  namespace: string,
  name: string,
  group?: string,
  options?: { signal?: AbortSignal; baseOverride?: string },
): Promise<ResourceWithRelationships<T>> {
  const params = new URLSearchParams();
  if (group) params.set("group", group);
  const queryString = params.toString();

  return fetchJSON(
    `/resources/${resourcePathSegments(kind, namespace, name)}${queryString ? `?${queryString}` : ""}`,
    options?.signal,
    options?.baseOverride,
  );
}

/**
 * How often an open detail view re-checks a resource the server said is gone.
 * Watch events stop refetching it (see refetchOnResourceEvents), so this is
 * what finds one recreated under the same name when no event names it, such
 * as a ConfigMap: the server streams adds only for pods.
 */
const GONE_RECHECK_MS = 60_000;

export function goneRecheckInterval(
  query: { state: { error: unknown } },
  otherwise: number | false | undefined,
): number | false | undefined {
  return isNotFoundError(query.state.error) ? GONE_RECHECK_MS : otherwise;
}

export function resourceEventKey(kind: string, namespace: string, name: string): string {
  return `${kind}/${namespace}/${name}`;
}

/**
 * Whether a batch of watch events for `kind` refetches this ['resource', kind,
 * namespace, name, group] query. One the server answered 404 for is refetched
 * only when an event in the batch names its object; otherwise every change to
 * the kind would ask again for something that is gone.
 */
export function refetchOnResourceEvents(
  query: { queryKey: readonly unknown[]; state: { error: unknown } },
  kind: string,
  namedObjects: ReadonlySet<string>,
  apiBase?: string,
): boolean {
  const [, , namespace, name, , scope] = query.queryKey;
  if (apiBase && scope !== undefined && scope !== "availability" && scope !== apiBase) return false;
  if (!isNotFoundError(query.state.error)) return true;
  return namedObjects.has(resourceEventKey(kind, String(namespace ?? ""), String(name ?? "")));
}

// The query behind useResource, for callers that read several resources at
// once (useQueries) and must keep its key, polling and retry rules.
// When `cacheScope` is a cluster API base (path or URL), the request URL is
// pinned to that base so every observer sharing the key fetches from the same
// cluster even after `setApiBase` moves elsewhere.
export function resourceQueryOptions<T>(
  kind: string,
  namespace: string,
  name: string,
  group?: string,
  options?: { enabled?: boolean; refetchInterval?: number | false; cacheScope?: string },
) {
  const scope = options?.cacheScope;
  const baseOverride = scope && (scope.startsWith("/") || /^https?:\/\//.test(scope)) ? scope : undefined;
  return {
    queryKey: ["resource", kind, namespace, name, group, ...(scope ? [scope] : [])],
    queryFn: ({ signal }: { signal: AbortSignal }) =>
      fetchResourceWithRelationships<T>(kind, namespace, name, group, { signal, baseOverride }),
    enabled: (options?.enabled ?? true) && Boolean(kind && name), // namespace can be empty for cluster-scoped resources
    refetchInterval: (query: { state: { error: unknown } }) => goneRecheckInterval(query, options?.refetchInterval),
    // Kind still completing its initial sync: stay in loading and poll until
    // it becomes readable instead of erroring out (deep links during startup).
    retry: (failureCount: number, error: unknown) => {
      if (isStillLoadingError(error)) return true;
      if (isKindSyncFailed(error)) return false;
      return failureCount < 1; // one retry, 4xx included, unlike the QueryClient default
    },
    retryDelay: (failureCount: number, error: unknown) =>
      isStillLoadingError(error) ? 2000 : Math.min(1000 * 2 ** failureCount, 30000),
  };
}

// `cacheScope` keeps a caller's copy apart from the shared one, for hosts
// that point one QueryClient at several clusters (see useGitOpsWriteGuard).
export function useResource<T>(
  kind: string,
  namespace: string,
  name: string,
  group?: string,
  options?: { enabled?: boolean; refetchInterval?: number | false; cacheScope?: string },
) {
  const query = useQuery<ResourceWithRelationships<T>>(resourceQueryOptions<T>(kind, namespace, name, group, options));

  // Extract resource and relationships from the response
  return {
    ...query,
    data: query.data?.resource,
    relationships: query.data?.relationships,
    certificateInfo: query.data?.certificateInfo,
    hpaDiagnosis: query.data?.hpaDiagnosis,
  };
}

// Availability checks return headers only, without downloading Secret values.
export async function fetchResourceAvailability(
  kind: string,
  namespace: string,
  name: string,
): Promise<"present" | "missing" | "unchecked"> {
  const response = await apiFetch(`${getApiBase()}/resources/${encodeURIComponent(kind)}/${encodeURIComponent(namespace || "_")}/${encodeURIComponent(name)}`, { method: "HEAD" });
  const resourceLookup = response.headers.get("X-Radar-Resource-Read") === "true";
  if (resourceLookup && response.ok) return "present";
  if (resourceLookup && response.status === 404) return "missing";
  // Older Radar versions do not serve HEAD lookups. Keep their existing
  // navigation without claiming that availability was verified.
  if (response.status === 405 || response.ok) return "unchecked";
  throw new ApiError(httpStatusMessage(response.status, response.statusText), response.status);
}

export function useResourceAvailability(kind: string, namespace: string, name: string) {
  return useQuery({
    queryKey: ["resource", kind, namespace, name, undefined, "availability"],
    queryFn: () => fetchResourceAvailability(kind, namespace, name),
    enabled: Boolean(kind && name),
    refetchInterval: GONE_RECHECK_MS,
    retry: (failureCount, error) => !isForbiddenError(error) && failureCount < 1,
  });
}

function hasPendingOwnership(data?: ResourceWithRelationships): boolean {
  const coverage = data?.relationships?.ownership;
  if (!coverage) return false;
  const pending = "kind_sync_pending";
  return coverage.unavailableReason === pending ||
    coverage.ownerReason === pending ||
    coverage.manager?.stop?.reason === pending ||
    coverage.manages?.unavailableReason === pending ||
    !!coverage.managers?.notChecked?.some(gap => gap.reason === pending) ||
    !!coverage.children?.notChecked?.some(gap => gap.reason === pending);
}

// Hook that returns full response with relationships explicitly
export function useResourceWithRelationships<T>(
  kind: string,
  namespace: string,
  name: string,
  group?: string,
  options?: { cacheScope?: string; pollPendingOwnership?: boolean; refetchInterval?: number | ((resource: T) => number | undefined) },
) {
  const client = useQueryClient();
  const cacheScope = options?.cacheScope;
  const resourceOptions = useMemo(
    () => resourceQueryOptions<T>(kind, namespace, name, group, { cacheScope }),
    [kind, namespace, name, group, cacheScope],
  );
  const query = useQuery<ResourceWithRelationships<T>>({
    ...resourceOptions,
    refetchInterval: (query) => {
      const { data, error } = query.state;
      const interval = options?.refetchInterval;
      return goneRecheckInterval(query, isForbiddenError(error) || !data ? undefined : typeof interval === "function" ? interval(data.resource) : interval);
    },
    refetchIntervalInBackground: false,
  });
  const { refetch } = query;
  const poll = options?.pollPendingOwnership;
  const apiBase = getApiBase();

  useEffect(() => {
    if (!poll || !resourceOptions.enabled) return;
    const cache = client.getQueryCache();
    const { queryHash } = client.defaultQueryOptions(resourceOptions);
    let attempts = 0;
    let timer: ReturnType<typeof setTimeout> | undefined;

    function schedule() {
      clearTimeout(timer);
      timer = undefined;
      const state = cache.get<ResourceWithRelationships<T>>(queryHash)?.state;
      if (!state || state.error || !hasPendingOwnership(state.data)) {
        attempts = 0;
        return;
      }
      // A hidden or offline view waits without timers; focus and reconnect
      // resume it below.
      if (!focusManager.isFocused() || !onlineManager.isOnline()) return;
      if (state.fetchStatus !== "idle" || attempts >= 8) return;
      timer = setTimeout(() => {
        timer = undefined;
        if (apiBase !== getApiBase()) return;
        attempts++;
        void refetch({ cancelRefetch: false });
      }, Math.min(5000 * 2 ** attempts, 30_000));
    }

    // Other observers and SSE can change this answer, including after the last
    // poll. Only this view's timer spends attempts; a settled answer resets them.
    const unsubscribe = cache.subscribe(event => {
      if ((event.type === "updated" || event.type === "removed") && event.query.queryHash === queryHash) schedule();
    });
    // Redundant focus or online events must not restart a running countdown.
    const resume = () => {
      if (!focusManager.isFocused() || !onlineManager.isOnline()) {
        clearTimeout(timer);
        timer = undefined;
      } else if (timer === undefined) {
        schedule();
      }
    };
    const unsubscribeFocus = focusManager.subscribe(resume);
    const unsubscribeOnline = onlineManager.subscribe(resume);
    schedule();
    return () => {
      unsubscribe();
      unsubscribeFocus();
      unsubscribeOnline();
      clearTimeout(timer);
    };
  }, [poll, apiBase, client, resourceOptions, refetch]);

  return query;
}

export interface ResourceListOptions {
  namespaces?: string[]
  group?: string
  table?: boolean
  summary?: boolean
  signal?: AbortSignal
}

export async function fetchResourceList<T>(kind: string, options: ResourceListOptions = {}): Promise<ResourceListResult<T>> {
  const params = new URLSearchParams()
  if (options.namespaces?.length) params.set('namespaces', options.namespaces.join(','))
  if (options.group) params.set('group', options.group)
  if (options.table) params.set('table', '1')
  if (options.summary) params.set('include', 'summary')
  // A Radar that predates the list budget ignores the parameter.
  params.set('maxItems', options.summary ? '50000' : '25000')
  const body = await fetchJSON<ResourceListBody<T>>(`/resources/${encodeURIComponent(kind)}?${params}`, options.signal)
  return normalizeResourceList<T>(body)
}

// A read failure no retry can answer: the request, the caller's access or
// Radar's collection has to change first (too large, outside the collector, a
// denial), so it is shown at once.
export function isUnretryableReadError(error: unknown): boolean {
  return error instanceof ApiError && !['retry', undefined].includes(readActionFor(error.data?.error_code))
}

// The list is over the request's size budget; the body carries `count` and `limit`.
export function isListTooLargeError(error: unknown): error is ApiError {
  return error instanceof ApiError && error.data?.error_code === 'list_too_large'
}

// List resources - queryKey includes group for cache sharing with ResourcesView
export function useResources<T>(
  kind: string,
  // One namespace, or several (the picker's selection); none reads every namespace the caller can.
  namespace?: string | string[],
  group?: string,
  // summary: the server's summary projection, which drops bulky status such as
  // GitOps managed-resource lists; it is cached apart from the full list.
  options?: { enabled?: boolean; refetchInterval?: number | false; cacheScope?: string; refetchOnMount?: boolean | 'always'; staleTime?: number; summary?: boolean },
) {
  const loadingInterval = useMemo(() => createListRefetchInterval(options?.refetchInterval), [options?.refetchInterval])
  const nsKey = Array.isArray(namespace) ? [...namespace].sort().join(',') : (namespace ?? '')
  const query = useQuery<ResourceListResult<T>>({
    queryKey: ["resources", kind, group, nsKey || undefined, ...(options?.cacheScope ? [options.cacheScope] : []), ...(options?.summary ? ['summary'] : [])],
    queryFn: ({ signal }) => fetchResourceList<T>(kind, { namespaces: nsKey ? nsKey.split(',') : [], group, signal, summary: options?.summary }),
    enabled: (options?.enabled ?? true) && Boolean(kind),
    staleTime: options?.staleTime ?? 30000, // 30 seconds - matches refetchInterval in ResourcesView
    ...(options?.refetchOnMount !== undefined ? { refetchOnMount: options.refetchOnMount } : {}),
    refetchInterval: loadingInterval,
    // Kind still completing its initial sync (progressive shell, or a
    // deferred kind shortly after connect): keep polling instead of
    // surfacing an error.
    retry: (failureCount, error) => {
      if (isStillLoadingError(error)) return true;
      if (isKindSyncFailed(error)) return false;
      if (isUnretryableReadError(error)) return false;
      return failureCount < 1; // one retry, 4xx included, unlike the QueryClient default
    },
    retryDelay: (failureCount, error) =>
      isStillLoadingError(error) ? 2000 : Math.min(1000 * 2 ** failureCount, 30000),
  });
  return { ...query, data: query.data?.items, coverage: query.data?.coverage, sveltos: query.data?.sveltos };
}

// Timeline changes (unified view of changes + K8s events)
export interface UseChangesOptions {
  namespaces?: string[];
  // Kind filter. The server narrows to a single kind (tighter result caps), so
  // exactly one selected kind is pushed server-side; a multi-kind selection
  // fetches unfiltered and is narrowed client-side by the caller.
  kinds?: string[];
  timeRange?: TimeRange;
  filter?: string; // Filter preset name ('default', 'all', 'warnings-only', 'workloads')
  includeK8sEvents?: boolean;
  includeManaged?: boolean;
  includeDeleted?: boolean;
  limit?: number;
  enabled?: boolean;
  // Cursor-aware refetches: after the first full load, refetches ask the
  // server only for events that arrived after the highest seq already cached
  // and merge them in, instead of re-pulling the whole ring. Intended for the
  // timeline's full-ring (10k) query, where every SSE nudge would otherwise
  // re-transfer megabytes for a handful of new events.
  deltaSync?: boolean;
}

// The store epoch guards delta cursors: a restarted store restarts seq
// numbering, so an epoch change forces a full resync. A periodic full resync
// also runs as anti-entropy for anything a dropped SSE connection or a
// server-side eviction could leave behind in the cached copy.
const FULL_RESYNC_MS = 5 * 60_000;

export interface ChangesDeltaMeta {
  epoch: string;
  lastFullMs: number;
  // Highest seq observed in ANY response for this query — not just what
  // survived the cap. A delta event older than everything cached gets capped
  // out of the merge; deriving the cursor from cached rows alone would then
  // re-request that same event on every refetch until the next full resync.
  highWaterSeq: number;
}
const changesDeltaMeta = new Map<string, ChangesDeltaMeta>();

// The since_seq cursor for the next refetch, or 0 for a full fetch. Delta
// requires an epoch-stamped prior full load, a cached page to merge into, and
// the anti-entropy full resync not being due.
export function deltaFetchCursor(
  meta: ChangesDeltaMeta | undefined,
  cached: TimelineEvent[] | undefined,
  nowMs: number,
): number {
  if (!meta?.epoch || !cached) return 0;
  if (nowMs - meta.lastFullMs > FULL_RESYNC_MS) return 0;
  return Math.max(meta.highWaterSeq, maxEventSeq(cached));
}

async function fetchChangesPage(
  path: string,
  signal?: AbortSignal,
): Promise<{ events: TimelineEvent[]; epoch: string; maxSeq: number }> {
  const response = await apiFetch(
    `${getApiBase()}${path}`,
    signal ? { signal } : undefined,
  );
  if (!response.ok) {
    const errorData = await readErrorBody(response);
    throw new ApiError(
      errorData.error || `HTTP ${response.status}`,
      response.status,
      errorData,
    );
  }
  const events = (await response.json()) as TimelineEvent[];
  // maxSeq is the page's frontier computed before the server's
  // cluster-scoped-RBAC filter — rows dropped THERE still advance the cursor.
  // (Rows dropped by content filters inside the store query do not; see the
  // known limitation on the server's handleChanges.)
  const maxSeq =
    Number(response.headers.get("X-Radar-Timeline-Max-Seq") ?? "0") || 0;
  return {
    events,
    epoch: response.headers.get("X-Radar-Timeline-Epoch") ?? "",
    maxSeq,
  };
}

// Highest store-assigned arrival number in the cached page — the delta cursor.
export function maxEventSeq(events: TimelineEvent[]): number {
  let max = 0;
  for (const event of events) {
    if (event.seq && event.seq > max) max = event.seq;
  }
  return max;
}

// Merge a delta page into the cached page: a delta row replaces its cached id
// (a K8s Event count bump re-arrives under the same id), new ids are added,
// order stays newest-first (arrival number breaks timestamp ties), and the
// result is capped to the query's limit by dropping the oldest.
export function mergeDeltaEvents(
  prev: TimelineEvent[],
  delta: TimelineEvent[],
  cap: number,
): TimelineEvent[] {
  if (delta.length === 0) return prev;
  const replaced = new Set(delta.map((event) => event.id));
  const merged = [...delta, ...prev.filter((event) => !replaced.has(event.id))];
  merged.sort((a, b) => {
    const byTime =
      new Date(b.timestamp).getTime() - new Date(a.timestamp).getTime();
    if (byTime !== 0) return byTime;
    return (b.seq ?? 0) - (a.seq ?? 0);
  });
  return merged.length > cap ? merged.slice(0, cap) : merged;
}

// Delta-sync orchestration for useChanges, extracted so the
// full-fetch → delta-poll → epoch-mismatch-resync contract is exercisable
// without a React render. State is passed in explicitly — the cached page and
// the shared meta store — rather than closed over from module scope, so a
// caller (and a test) drives it with fresh state each invocation.
export async function runDeltaSyncFetch(deps: {
  path: string;
  queryString: string;
  limit: number;
  metaKey: string;
  cached: TimelineEvent[] | undefined;
  metaStore: Map<string, ChangesDeltaMeta>;
  now: number;
  signal?: AbortSignal;
}): Promise<TimelineEvent[]> {
  const { path, queryString, limit, metaKey, cached, metaStore, now, signal } =
    deps;
  const meta = metaStore.get(metaKey);
  const cursor = deltaFetchCursor(meta, cached, now);
  if (cursor > 0) {
    const delta = await fetchChangesPage(
      `${path}${queryString ? "&" : "?"}since_seq=${cursor}`,
      signal,
    );
    if (delta.epoch && delta.epoch === meta!.epoch) {
      meta!.highWaterSeq = Math.max(
        meta!.highWaterSeq,
        delta.maxSeq,
        maxEventSeq(delta.events),
      );
      // Returning the cached reference on an empty delta skips re-renders.
      return delta.events.length
        ? mergeDeltaEvents(cached!, delta.events, limit)
        : cached!;
    }
    // Epoch changed — the store restarted and seq numbering reset, so the
    // cursor is meaningless. Fall through to a full resync.
  }
  const full = await fetchChangesPage(path, signal);
  metaStore.set(metaKey, {
    epoch: full.epoch,
    lastFullMs: now,
    highWaterSeq: Math.max(full.maxSeq, maxEventSeq(full.events)),
  });
  return full.events;
}

function getTimeRangeDate(range: TimeRange): Date | null {
  if (range === "all") return null;
  const now = new Date();
  switch (range) {
    case "5m":
      return new Date(now.getTime() - 5 * 60 * 1000);
    case "30m":
      return new Date(now.getTime() - 30 * 60 * 1000);
    case "1h":
      return new Date(now.getTime() - 60 * 60 * 1000);
    case "6h":
      return new Date(now.getTime() - 6 * 60 * 60 * 1000);
    case "24h":
      return new Date(now.getTime() - 24 * 60 * 60 * 1000);
    case "7d":
      return new Date(now.getTime() - 7 * 24 * 60 * 60 * 1000);
    case "30d":
      return new Date(now.getTime() - 30 * 24 * 60 * 60 * 1000);
    default:
      return null;
  }
}

export function useChanges(options: UseChangesOptions = {}) {
  const {
    namespaces = [],
    kinds,
    timeRange = "1h",
    filter = "all",
    includeK8sEvents = true,
    includeManaged = false,
    includeDeleted = true,
    limit = 200,
    enabled = true,
    deltaSync = false,
  } = options;
  const queryClient = useQueryClient();

  // Only a single-kind selection narrows the server query; a multi-kind
  // selection is filtered client-side so the server cap isn't spent on one kind.
  const serverKind = kinds && kinds.length === 1 ? kinds[0] : undefined;

  const params = new URLSearchParams();
  if (namespaces.length > 0) params.set("namespaces", namespaces.join(","));
  if (serverKind) params.set("kind", serverKind);
  if (filter) params.set("filter", filter);
  if (!includeK8sEvents) params.set("include_k8s_events", "false");
  if (includeManaged) params.set("include_managed", "true");
  if (!includeDeleted) params.set("include_deleted", "false");
  params.set("limit", String(limit));

  const sinceDate = getTimeRangeDate(timeRange);
  if (sinceDate) {
    params.set("since", sinceDate.toISOString());
  }

  const queryString = params.toString();
  const path = `/changes${queryString ? `?${queryString}` : ""}`;
  const queryKey = [
    "changes",
    namespaces,
    serverKind,
    timeRange,
    filter,
    includeK8sEvents,
    includeManaged,
    includeDeleted,
    limit,
  ];

  return useQuery<TimelineEvent[]>({
    queryKey,
    queryFn: async ({ signal }) => {
      if (!deltaSync) return fetchJSON(path, signal);

      const metaKey = JSON.stringify(queryKey);
      const cached = queryClient.getQueryData<TimelineEvent[]>(queryKey);
      return runDeltaSyncFetch({
        path,
        queryString,
        limit,
        metaKey,
        cached,
        metaStore: changesDeltaMeta,
        now: Date.now(),
        signal,
      });
    },
    staleTime: 5000, // Consider data stale after 5 seconds to ensure fresh data on navigation
    refetchInterval: CHANGES_REFRESH_INTERVAL_MS, // SSE-driven invalidation handles real-time updates; this is the no-SSE fallback
    enabled,
  });
}

export interface WorkloadHistoryPage {
  events: TimelineEvent[];
  truncated: boolean;
  nextBeforeSeq?: number;
  /** Related history may be missing because scope bounds or expired ownership records limit traversal. */
  incomplete?: boolean;
  /** Radar may not hold every change since the workload existed; absent when it does, and from older Radars. */
  historyCoverage?: WorkloadHistoryCoverage;
  /** Related kinds this history can't include for the caller (a queued job's Kueue Workload); the same on every page. */
  gaps?: ReadGap[];
}

function workloadHistoryPath(kind: string, namespace: string, name: string, group?: string, beforeSeq?: number): string {
  const params = new URLSearchParams();
  if (group) params.set("group", group);
  if (beforeSeq) params.set("before_seq", String(beforeSeq));
  const query = params.toString();
  return `/workloads/${encodeURIComponent(kind)}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/history${query ? `?${query}` : ""}`;
}

// The newest page of one workload's history: the workload, what it owns, K8s
// Events about those, and the resources attached to it. Keyed under
// "changes" so the live-update invalidation refreshes it.
// A Radar that predates the scoped history endpoint settles as unsupported;
// WorkloadView then falls back to the namespace's changes.
export function useWorkloadHistory(kind: string, namespace: string, name: string, group?: string, enabled = true) {
  const { guard, gatedKey, support } = useRadarFeature("workloadHistory");
  const query = useQuery<WorkloadHistoryPage>({
    queryKey: ["changes", "workload-history", kind, namespace, name, group ?? "", ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() => fetchJSON<WorkloadHistoryPage>(workloadHistoryPath(kind, namespace, name, group), signal)),
    staleTime: 5000,
    retry: shouldRetryRadarQuery,
    refetchInterval: (query) =>
      query.state.error instanceof RadarFeatureUnsupportedError ? false : CHANGES_REFRESH_INTERVAL_MS,
    enabled,
  });
  // A probe answered by an older Radar settles as unsupported and stops
  // polling; once /capabilities confirms the feature (the agent was upgraded),
  // ask again rather than staying on the fallback.
  const { error, refetch } = query;
  useEffect(() => {
    if (support === "supported" && error instanceof RadarFeatureUnsupportedError) void refetch();
  }, [support, error, refetch]);
  return query;
}

export interface ServiceEndpointSlicesResult {
  items: any[];
  /** More slices are labeled for the Service than the server returns in one page. */
  truncated: boolean;
}

// The EndpointSlices published for one Service, selected server-side by the
// kubernetes.io/service-name label. A Radar that predates the endpoint settles
// as unsupported; ServiceRenderer then falls back to the namespace list.
export function useServiceEndpointSlices(namespace: string, name: string, enabled = true) {
  const { guard, gatedKey, support } = useRadarFeature("serviceEndpointSlices");
  const query = useQuery<ServiceEndpointSlicesResult>({
    queryKey: ["service-endpointslices", namespace, name, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() =>
        fetchJSON<ServiceEndpointSlicesResult>(
          `/services/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/endpointslices`,
          signal,
        ),
      ),
    retry: shouldRetryRadarQuery,
    refetchInterval: (query) =>
      query.state.error instanceof RadarFeatureUnsupportedError ? false : 30000,
    enabled,
  });
  const { error, refetch } = query;
  useEffect(() => {
    if (support === "supported" && error instanceof RadarFeatureUnsupportedError) void refetch();
  }, [support, error, refetch]);
  return query;
}

// Ready and total pods behind every Service, for the Services list. Polled, since
// pods change far more often than the list and events would refetch it constantly.
export function useServicePodCounts(namespaces: string[] = [], enabled = true) {
  const { guard, gatedKey, support, capabilitiesFailed } = useRadarFeature("servicePodCounts");
  const apiBase = getApiBase();
  const scope = [...namespaces].sort().join(",");
  const params = scope ? `?namespaces=${scope}` : "";
  return useQuery<ServicePodCounts>({
    queryKey: ["service-pod-counts", apiBase, scope, ...gatedKey],
    queryFn: ({ signal }) => guard(() => fetchJSON<ServicePodCounts>(`/services/pod-counts${params}`, signal, apiBase)),
    retry: shouldRetryRadarQuery,
    refetchInterval: ({ state }) => {
      if (state.error instanceof RadarFeatureUnsupportedError) return false;
      const loading = isStillLoadingError(state.error) ||
        Object.values(state.data?.uncounted ?? {}).includes("kind_sync_pending");
      return loading ? 3000 : 15000;
    },
    enabled: enabled && (support !== "unknown" || capabilitiesFailed),
  });
}

// The nodes MetalLB reports as announcing one Service.
export function useServiceMetalLBAnnouncements(namespace: string, name: string, enabled = true) {
  const { guard, gatedKey, support } = useRadarFeature("metalLBAnnouncements");
  const query = useQuery<MetalLBAnnouncements>({
    queryKey: ["service-metallb-announcements", namespace, name, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() =>
        fetchJSON<MetalLBAnnouncements>(
          `/services/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/metallb-announcements`,
          signal,
        ),
      ),
    retry: shouldRetryRadarQuery,
    refetchInterval: (query) =>
      query.state.error instanceof RadarFeatureUnsupportedError ? false : 30000,
    enabled,
  });
  const { error, refetch } = query;
  useEffect(() => {
    if (support === "supported" && error instanceof RadarFeatureUnsupportedError) void refetch();
  }, [support, error, refetch]);
  return query;
}

export function fetchWorkloadHistoryPage(kind: string, namespace: string, name: string, group: string | undefined, beforeSeq: number): Promise<WorkloadHistoryPage> {
  return fetchJSON(workloadHistoryPath(kind, namespace, name, group, beforeSeq));
}

export interface ResourceEventsResult {
  k8sEvents: TimelineEvent[];
  updates: TimelineEvent[];
  isLoading: boolean;
  // Per-stream errors are surfaced separately so the UI can distinguish
  // "this stream failed" from "no data" — silent fallback to [] would
  // reproduce the exact failure mode #547 is about.
  k8sError: Error | null;
  updatesError: Error | null;
}

// K8s events and resource updates are fetched separately so a high-frequency
// informer update stream (e.g. a CrashLoop status field flapping every few
// seconds) can never starve out user-meaningful K8s events under a shared limit.
export function useResourceEvents(
  kind: string,
  namespace: string,
  name: string,
  group?: string,
): ResourceEventsResult {
  // The timeline store keys events by their K8s Kind (singular PascalCase, e.g. "Pod"),
  // but callers pass the URL-form kind ("pods").
  const singularKind = knownKindForPluralWithGroup(kind, group ?? "") ?? pluralToKind(kind);
  const resolvedGroup = canonicalResourceGroup(singularKind, group);
  const since = new Date(Date.now() - 24 * 60 * 60 * 1000).toISOString();

  // Include managed resources — when viewing a specific resource (e.g. a Pod owned
  // by a ReplicaSet, or a K8s Event whose involvedObject is the Pod itself), the
  // default preset's IsManaged() filter would otherwise drop everything.
  const baseParams = () => {
    const p = new URLSearchParams();
    p.set("namespace", namespace);
    p.set("kind", singularKind);
    p.set("name", name);
    if (resolvedGroup !== undefined) p.set("group", resolvedGroup);
    p.set("include_managed", "true");
    p.set("since", since);
    return p;
  };

  const enabled = Boolean(kind && namespace && name && resolvedGroup !== undefined);

  // K8s events: high limit so the full set is always returned. The number of
  // distinct K8s events per resource is naturally bounded — kubelet/controllers
  // dedupe via Reason+InvolvedObject and bump count.
  const k8sQuery = useQuery<TimelineEvent[]>({
    queryKey: ["resource-events", "k8s", singularKind, resolvedGroup, namespace, name],
    queryFn: async () => {
      const params = baseParams();
      params.set("sources", "k8s_event");
      params.set("limit", "500");
      return fetchJSON<TimelineEvent[]>(`/changes?${params.toString()}`);
    },
    enabled,
    refetchInterval: 15000,
  });

  // Resource updates (informer diffs + historical): bounded so a flapping
  // resource doesn't return an unbounded payload.
  const updatesQuery = useQuery<TimelineEvent[]>({
    queryKey: ["resource-events", "updates", singularKind, resolvedGroup, namespace, name],
    queryFn: async () => {
      const params = baseParams();
      params.set("sources", "informer,historical");
      params.set("limit", "50");
      return fetchJSON<TimelineEvent[]>(`/changes?${params.toString()}`);
    },
    enabled,
    refetchInterval: 15000,
  });

  return {
    k8sEvents: k8sQuery.data ?? [],
    updates: updatesQuery.data ?? [],
    isLoading: k8sQuery.isLoading || updatesQuery.isLoading,
    k8sError: (k8sQuery.error as Error | null) ?? null,
    updatesError: (updatesQuery.error as Error | null) ?? null,
  };
}

// ============================================================================
// Metrics (from metrics.k8s.io)
// ============================================================================

export interface ContainerMetrics {
  name: string;
  usage: {
    cpu: string; // e.g., "10m" (millicores)
    memory: string; // e.g., "128Mi"
  };
}

export interface PodMetrics {
  metadata: {
    name: string;
    namespace: string;
    creationTimestamp: string;
  };
  timestamp: string;
  window: string;
  containers: ContainerMetrics[];
}

export interface NodeMetrics {
  metadata: {
    name: string;
    creationTimestamp: string;
  };
  timestamp: string;
  window: string;
  usage: {
    cpu: string;
    memory: string;
  };
}

async function fetchMetricsOrNull<T>(path: string): Promise<T | null> {
  try {
    return await fetchJSON<T>(path);
  } catch (error) {
    if (isMetricsUnavailableError(error)) return null;
    throw error;
  }
}

function retryMetricsQuery(failureCount: number, error: unknown): boolean {
  return !isMetricsUnavailableError(error) && failureCount < 1;
}

// The query behind usePodMetrics, for callers reading several Pods at once
// (useQueries) that must share its cache and its null-when-unavailable rule.
// null means no metrics for this Pod: the metrics API is missing, or the Pod
// has not been scraped yet; one Pod's null cannot tell those apart.
export function podMetricsQuery(namespace: string, podName: string, enabled = true) {
  return {
    queryKey: ["pod-metrics", namespace, podName] as const,
    queryFn: () =>
      fetchMetricsOrNull<PodMetrics>(`/metrics/pods/${namespace}/${podName}`),
    enabled: Boolean(namespace && podName) && enabled,
    staleTime: 15000,
    refetchInterval: 30000,
    refetchOnMount: "always" as const,
    refetchOnReconnect: "always" as const,
    retry: retryMetricsQuery,
  };
}

// Fetch metrics for a specific pod
export function usePodMetrics(
  namespace: string,
  podName: string,
  options?: { enabled?: boolean },
) {
  return useQuery<PodMetrics | null>(podMetricsQuery(namespace, podName, options?.enabled ?? true));
}

export function usePodEnvironment(namespace: string, podName: string, enabled = true) {
  const { guard, gatedKey } = useRadarFeature('podEnvironment')
  return useQuery<PodEnvironmentResponse>({
    queryKey: ['pod-environment', namespace, podName, ...gatedKey],
    queryFn: () => guard(() => fetchJSON<PodEnvironmentResponse>(
      `/pods/${encodeURIComponent(namespace)}/${encodeURIComponent(podName)}/environment`,
    )),
    retry: shouldRetryRadarQuery,
    enabled: enabled && Boolean(namespace && podName),
    staleTime: 10000,
  })
}

export function useRevealPodEnvironment() {
  return useMutation<
    PodEnvironmentRevealResponse,
    Error,
    { namespace: string; podName: string; container: string; variable: string }
  >({
    mutationFn: ({ namespace, podName, container, variable }) => fetchJSON(
      `/pods/${encodeURIComponent(namespace)}/${encodeURIComponent(podName)}/environment/reveal`,
      {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ container, variable }),
      },
    ),
  })
}

// Fetch metrics for a specific node
export function useNodeMetrics(
  nodeName: string,
  options?: { enabled?: boolean },
) {
  return useQuery<NodeMetrics | null>({
    queryKey: ["node-metrics", nodeName],
    queryFn: () =>
      fetchMetricsOrNull<NodeMetrics>(`/metrics/nodes/${nodeName}`),
    enabled: Boolean(nodeName) && (options?.enabled ?? true),
    staleTime: 15000,
    refetchInterval: 30000,
    refetchOnMount: "always",
    refetchOnReconnect: "always",
    retry: retryMetricsQuery,
  });
}

// ============================================================================
// Metrics History (local collection)
// ============================================================================

export interface MetricsDataPoint {
  timestamp: string;
  cpu: number; // CPU in nanocores
  memory: number; // Memory in bytes
}

export interface ContainerMetricsHistory {
  name: string;
  dataPoints: MetricsDataPoint[];
}

export interface PodMetricsHistory {
  metricsAPIReachable?: boolean;
  namespace: string;
  name: string;
  containers: ContainerMetricsHistory[];
  collectionError?: string;
  rawCollectionError?: string;
  metricsUnavailableDiagnosis?: string;
  metricsUnavailable?: boolean;
  metricsUnavailableReason?: string;
}

export interface NodeMetricsHistory {
  name: string;
  dataPoints: MetricsDataPoint[];
  collectionError?: string;
  rawCollectionError?: string;
  metricsUnavailableDiagnosis?: string;
  metricsUnavailable?: boolean;
  metricsUnavailableReason?: string;
}

function withoutCollectionError<
  T extends { collectionError?: string; rawCollectionError?: string },
>(history: T): T {
  const next = { ...history };
  delete next.collectionError;
  delete next.rawCollectionError;
  return next;
}

export function normalizePodMetricsHistory(
  history: PodMetricsHistory,
): PodMetricsHistory {
  if (history.metricsUnavailable !== true) return history;
  return {
    ...withoutCollectionError(history),
    metricsUnavailable: true,
    metricsUnavailableReason:
      history.rawCollectionError || history.collectionError,
  };
}

export function normalizeNodeMetricsHistory(
  history: NodeMetricsHistory,
): NodeMetricsHistory {
  if (history.metricsUnavailable !== true) return history;
  return {
    ...withoutCollectionError(history),
    metricsUnavailable: true,
    metricsUnavailableReason:
      history.rawCollectionError || history.collectionError,
  };
}

export function shouldFetchLiveMetrics(
  historySettled: boolean,
  metricsUnavailable: boolean,
): boolean {
  return historySettled && !metricsUnavailable;
}

export function isLiveMetricsUnavailable(
  liveMetricsEnabled: boolean,
  metrics: unknown,
): boolean {
  return liveMetricsEnabled && metrics === null;
}

export function getVisibleLiveMetrics<T>(
  liveMetricsEnabled: boolean,
  metricsUnavailable: boolean,
  metrics: T | null | undefined,
): T | undefined {
  if (!liveMetricsEnabled || metricsUnavailable) return undefined;
  return metrics ?? undefined;
}

// Fetch historical metrics for a pod (last ~1 hour)
export function usePodMetricsHistory(namespace: string, podName: string) {
  return useQuery<PodMetricsHistory>({
    queryKey: ["pod-metrics-history", namespace, podName],
    queryFn: async () =>
      normalizePodMetricsHistory(
        await fetchJSON<PodMetricsHistory>(
          `/metrics/pods/${namespace}/${podName}/history`,
        ),
      ),
    enabled: Boolean(namespace && podName),
    staleTime: 25000, // Slightly less than poll interval
    refetchInterval: 30000, // Match the backend poll interval
  });
}

// Fetch historical metrics for a node (last ~1 hour)
export function useNodeMetricsHistory(nodeName: string) {
  return useQuery<NodeMetricsHistory>({
    queryKey: ["node-metrics-history", nodeName],
    queryFn: async () =>
      normalizeNodeMetricsHistory(
        await fetchJSON<NodeMetricsHistory>(
          `/metrics/nodes/${nodeName}/history`,
        ),
      ),
    enabled: Boolean(nodeName),
    staleTime: 25000,
    refetchInterval: 30000,
  });
}

// Top metrics types (bulk, for resource table view)
export interface ContainerResourceMetrics {
  name: string
  cpu: number // nanocores (usage)
  cpuRequest: number // nanocores
  cpuLimit: number // nanocores
  memory: number // bytes (usage)
  memoryRequest: number // bytes
  memoryLimit: number // bytes
}

export interface TopPodMetrics {
  namespace: string
  name: string
  cpu: number // nanocores (usage)
  memory: number // bytes (usage)
  cpuRequest: number // nanocores (sum across running containers)
  cpuLimit: number // nanocores (sum across running containers)
  memoryRequest: number // bytes (sum across running containers)
  memoryLimit: number // bytes (sum across running containers)
  // Per-container breakdown; present only for pods with more than one running
  // container (regular + native sidecars). Absent for single-container pods.
  containers?: ContainerResourceMetrics[]
}

/** Usage per node, and how complete its Pod counts and requests are (absent unless asked for with podSums, and from an older Radar). */
export interface TopNodes {
  nodes: TopNodeMetrics[];
  sumCoverage?: NodePodSumCoverage;
  /** Why the user may not read nodes. */
  refused?: string;
}

// Fetch bulk metrics for pods (for CPU/Memory columns in resource table)
export function useTopPodMetrics(options?: {
  enabled?: boolean;
  namespaces?: string[];
}) {
  const namespacesParam = options?.namespaces?.join(",") ?? "";
  const params = new URLSearchParams();
  if (namespacesParam) params.set("namespaces", namespacesParam);
  const queryString = params.toString();

  return useQuery<TopPodMetrics[]>({
    queryKey: ["top-pod-metrics", namespacesParam],
    queryFn: () =>
      fetchJSON(`/metrics/top/pods${queryString ? `?${queryString}` : ""}`),
    enabled: options?.enabled ?? true,
    staleTime: 25000,
    refetchInterval: 30000,
  });
}

type TopNodesBody = TopNodeMetrics[] | ({ nodes: TopNodeMetrics[] } & NodePodSumCoverage);

/** A Radar that predates coverage=1 ignores it and answers with a bare array. */
function topNodesFrom(body: TopNodesBody): TopNodes {
  if (Array.isArray(body)) return { nodes: body };
  return {
    nodes: body.nodes,
    sumCoverage: { certainty: body.certainty, podCoverage: body.podCoverage },
  };
}

// Fetch bulk metrics for all nodes (for CPU/Memory columns in resource table).
// podSums adds what each node's Pods request, which costs the server a pass over
// every Pod's requests: ask only where it is shown.
export function useTopNodeMetrics(options?: { enabled?: boolean; podSums?: boolean }) {
  const podSums = options?.podSums ?? false;
  return useQuery<TopNodes>({
    queryKey: ["top-node-metrics", podSums],
    queryFn: async () => {
      try {
        return topNodesFrom(
          await fetchJSON<TopNodesBody>(`/metrics/top/nodes${podSums ? "?coverage=1" : ""}`),
        );
      } catch (error) {
        // An answer, not an error: an error would keep figures this user may no longer read.
        if (isForbiddenError(error)) return { nodes: [], refused: (error as Error).message };
        throw error;
      }
    },
    enabled: options?.enabled ?? true,
    staleTime: 25000,
    refetchInterval: 30000,
  });
}

// ============================================================================
// Prometheus Metrics
// ============================================================================

// Prometheus types
export interface PrometheusStatus {
  gkeSystemMetrics?: boolean;
  available: boolean;
  connected: boolean;
  /** A discovery run is in flight for the current configuration. Never true alongside connected. */
  discovering?: boolean;
  address?: string;
  service?: {
    namespace: string;
    name: string;
    port: number;
    basePath?: string;
  };
  contextName?: string;
  error?: string;
  /** Set when metrics come from a backend other than plain Prometheus. */
  source?: MetricsSource;
  /** How this install can get OpenObserve metrics: Radar Hub selects the source, or local Settings → Metrics. */
  openobserve?: "hub" | "local";
}

/**
 * Where metrics come from when not a plain Prometheus. With `matchedBy`
 * unset and `unavailable` false, the source is not serving this context and
 * `error`/`warning` explain why (the cluster's own Prometheus, if any, serves).
 */
export interface MetricsSource {
  kind: "openobserve";
  via?: "local" | "hub";
  matchedBy?: "id" | "name";
  clusterLabel?: { name: string; value: string };
  dialect?: "standard" | "collector";
  warning?: string;
  versionWarning?: string;
  missingFamilies?: string[];
  unavailable?: boolean;
  /** The match is still running; poll until it settles. */
  pending?: boolean;
  error?: string;
}

// Time-series sample types live in @skyhook-io/k8s-ui (shared with library
// consumers). Re-export here so radar-app callers keep their existing import
// paths; the Prom-prefixed names are deprecated aliases.
export type {
  TimeSeriesPoint,
  TimeSeries,
  PrometheusDataPoint,
  PrometheusSeries,
} from "@skyhook-io/k8s-ui/components/charts";

import type { TimeSeries as ChartTimeSeries } from "@skyhook-io/k8s-ui/components/charts";

export interface PrometheusQueryResult {
  resultType: string;
  series: ChartTimeSeries[];
}

export interface PrometheusResourceMetrics {
  source?: "gke";
  kind: string;
  namespace?: string;
  name: string;
  category: string;
  unit: string;
  range: string;
  result: PrometheusQueryResult;
  query?: string; // PromQL query (included when result is empty, for diagnostics)
  hint?: string; // Contextual hint when results are empty (e.g. cri-docker label issues)
  // Workload kinds only: the pods the chart covers, established by
  // controller ownership. podsTotal is the full set when the cap cut the list.
  pods?: number;
  podsTotal?: number;
  // How the query was kept to this cluster in a shared metrics store; when it
  // withholds, result has no series. Older Radar omits it.
  clusterScope?: ClusterScope;
  // The store answered only partly: drawn, but samples may be missing.
  partial?: boolean;
  // Server query window bounds and evaluation step (unix seconds). Older Radar omits them.
  start?: number;
  end?: number;
  stepSeconds?: number;
}

export type PrometheusMetricCategory =
  "cpu" | "memory" | "network_rx" | "network_tx" | "filesystem" | "restarts";
export type PrometheusTimeRange =
  "10m" | "30m" | "1h" | "3h" | "6h" | "12h" | "24h" | "48h" | "7d" | "14d";

// PVC usage at a moment in time, derived from kubelet_volume_stats_*.
export interface PrometheusPVCUsage {
  // Hub packages the frontend independently from per-cluster agent upgrades.
  status?: "available" | "no_series" | "invalid_data" | "query_failed" | "ambiguous_scope" | "scope_mismatch";
  namespace: string;
  name: string;
  used: number;
  capacity: number;
  ratio: number;
  hasData: boolean;
}

export type { RightsizingRow, RightsizingFit, RightsizingConfidence, RightsizingOwnerCoverage } from '@skyhook-io/k8s-ui/types/rightsizing'
export interface PrometheusRightsizing extends WorkloadRightsizingEvidence {
  source: "radar"
  warnings?: { code: string; message: string }[];
  clusterScope?: ClusterScope;
}

export type RightsizingScanState = "complete" | "partial" | "unavailable";

export interface RightsizingScanWorkload {
  kind: string;
  namespace: string;
  name: string;
  replicas: number;
  scaledToZero: boolean;
  managedBy?: WorkloadRightsizingEvidence["managedBy"];
  rows: RightsizingRow[];
}

export interface RightsizingScanCoverage {
  workloadsDiscovered: number;
  workloadsEvaluated: number;
  workloadsWithData: number;
  batches: number;
  completedBatches: number;
  attemptedBatches: number;
  restrictedKinds?: string[];
  unavailableKinds?: string[];
  partiallyCachedKinds?: string[];
  daemonSetsWithoutNodes?: number;
}

export interface RightsizingScanResponse {
  scanId: string;
  scanStatus: 'running' | 'finished' | 'cancelled' | 'timed_out';
  deadlineAt: string;
  expiresAt?: string;
  pollAfterSeconds?: number;
  state: RightsizingScanState;
  scannedAt: string;
  window: string;
  source: "radar";
  coverage: RightsizingScanCoverage;
  /** Older spokes return null when a scan loses its Prometheus connection. */
  workloads: RightsizingScanWorkload[] | null;
  warnings?: { code: string; message: string }[];
  reason?: string;
  /** Absent from older Radar. A withheld scope means no workload was measured. */
  clusterScope?: ClusterScope;
}

// Poll quickly while a discovery run is in flight so the flip to connected
// (or to a failure message) lands promptly; otherwise the slow cadence. A
// status that is neither connected nor carrying an outcome was read before
// the server's run started (boot, context switch) — every run ends in one or
// the other, so that state is transient and gets the fast cadence too.
export const PROM_STATUS_POLL_DISCOVERING_MS = 2000;
export const PROM_STATUS_POLL_IDLE_MS = 60000;

export function prometheusStatusRefetchInterval(
  status: PrometheusStatus | undefined,
): number {
  if (!status) return PROM_STATUS_POLL_IDLE_MS;
  const settled = hasPrometheusCharts(status) || !!status.error;
  return status.discovering || !settled || status.source?.pending
    ? PROM_STATUS_POLL_DISCOVERING_MS
    : PROM_STATUS_POLL_IDLE_MS;
}

// Check Prometheus availability
export function usePrometheusStatus(enabled = true) {
  return useQuery<PrometheusStatus>({
    queryKey: ["prometheus-status"],
    enabled,
    queryFn: () => fetchJSON("/prometheus/status"),
    staleTime: 30000,
    refetchInterval: (query) =>
      prometheusStatusRefetchInterval(query.state.data),
  });
}

const PROM_STATUS_CHECK_KEY = ["prometheus-status-check"];

/**
 * Settings opening on a metrics relay (OpenObserve) asks Radar to send it one
 * query and wait, so a backend that went down while nothing queried it reads
 * as unavailable rather than connected. Radar never queries it on its own.
 */
export function useMetricsRelayCheck(open: boolean) {
  const queryClient = useQueryClient();
  const { data: status } = usePrometheusStatus(open);
  const relay = status?.source?.kind === "openobserve" && !!(status.source.matchedBy || status.source.unavailable);
  const checked = useRef(false);
  useEffect(() => {
    if (!open) {
      checked.current = false;
      void queryClient.cancelQueries({ queryKey: PROM_STATUS_CHECK_KEY });
      return;
    }
    if (checked.current || !relay) return;
    checked.current = true;
    queryClient
      .fetchQuery({
        queryKey: PROM_STATUS_CHECK_KEY,
        // The check only updates what Radar knows. The status is read after
        // it rather than taken from its reply, so a newer status this tab
        // received meanwhile is never replaced by an older one.
        queryFn: async ({ signal }) => {
          await fetchJSON("/prometheus/status?check=true", signal);
          await queryClient.refetchQueries({ queryKey: ["prometheus-status"], exact: true });
          return true;
        },
        staleTime: 0,
      })
      .catch(() => {});
  }, [open, relay, queryClient]);
}

/** A metrics relay check Settings asked for is waiting on its answer. */
export function useMetricsRelayChecking(): boolean {
  return useIsFetching({ queryKey: PROM_STATUS_CHECK_KEY }) > 0;
}

export interface ArgoStatus {
  // configured = a URL or token is set; connected = a probe has landed and the
  // client is live. The two differ right after a restart (configured, reconnecting).
  configured: boolean;
  connected: boolean;
  // Not connected yet, and a connection is being made.
  connecting?: boolean;
  // Connected without a token: the install serves reads to everyone, so
  // there is nothing to add in Settings.
  anonymous?: boolean;
  address?: string;
  reason?: string;
}

export function useArgoStatus(enabled = true) {
  return useQuery<ArgoStatus>({
    queryKey: ["argocd-status"],
    queryFn: () => fetchJSON("/integrations/argocd/status"),
    enabled,
    // Cheap to ask (it never waits on Argo CD): reopening Settings asks
    // afresh, so "Connecting…" shows only while it's true.
    staleTime: 0,
    // While Radar connects, ask again soon so "Connecting…" doesn't linger.
    refetchInterval: (query) =>
      query.state.data?.connecting ? ARGO_CONNECTING_POLL_MS : 60000,
  });
}

// Connect to Prometheus (trigger discovery)
export function usePrometheusConnect() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async () => {
      const resp = await apiFetch(`${getApiBase()}/prometheus/connect`, {
        method: "POST",
      });
      if (!resp.ok) {
        const body = await readErrorBody(resp);
        throw new Error(body.error || `HTTP ${resp.status}`);
      }
      return resp.json() as Promise<PrometheusStatus>;
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ["prometheus-status"] });
    },
    meta: {
      errorMessage: "Failed to connect to Prometheus",
      successMessage: "Connected to Prometheus",
    },
  });
}

export type MetricsDiscoveryOutcome = "connected" | "collector" | "none";

// Discover metrics on an install that can also read OpenObserve. The connect
// call asks Radar Hub for the source first (when connected to it), then looks
// for Prometheus; with nothing found, it reports whether an OpenObserve
// collector runs. The outcome and any failure are shown in place, so there
// are no toasts. A 502 means discovery found no usable Prometheus, whose
// reason the status error then shows; any other failure ends discovery.
export function useDiscoverMetrics() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (): Promise<MetricsDiscoveryOutcome> => {
      const resp = await apiFetch(`${getApiBase()}/prometheus/connect`, {
        method: "POST",
      });
      if (!resp.ok && resp.status !== 502) {
        const body = await readErrorBody(resp);
        throw new Error(body.error || `HTTP ${resp.status}`);
      }
      if (resp.ok && hasPrometheusCharts((await resp.json()) as PrometheusStatus)) return "connected";
      try {
        const presence = await fetchJSON<{ detected: boolean }>("/metrics/openobserve/collector");
        return presence.detected ? "collector" : "none";
      } catch {
        return "none";
      }
    },
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ["prometheus-status"] });
    },
  });
}

// Auto-discover Prometheus on first mount of any Prom-backed view, and
// auto-reconnect across radar restarts on subsequent mounts.
//
// Two paths through this hook, both running once per cluster context per
// component-instance:
//   1. Cached path — localStorage flag means "Prom was discovered before on
//      this context". Probe fires immediately on mount; the user sees
//      charts populate without manual interaction.
//   2. First-time path — no flag yet. Probe fires after a small delay so the
//      initial workload-view render lands before we hit the cluster network.
//      Behavior matches Lens / Headlamp defaults; the trade-off is one
//      cluster probe per session per fresh kubeconfig context.
//
// On success either way we set the flag, so subsequent mounts take path 1.
// On failure we clear the flag (path 1) or leave it cleared (path 2) and
// reset attemptedRef, so the existing "Discover Prometheus" CTA renders
// once status refreshes. Manual interaction stays available as the fallback.
//
// localStorage is the right surface: connection intent is browser-local,
// not a server-side preference, and we want it to persist across radar
// restarts on the same port.
const PROM_AUTOCONNECT_PREFIX = "radar.prometheus.autoConnect:";
// First-mount delay before probing the cluster. Chosen short enough that the
// CTA → charts transition feels prompt, long enough that the probe doesn't
// race the initial workload-view render.
const PROM_FIRSTLAUNCH_PROBE_DELAY_MS = 500;

function promAutoConnectKey(contextName: string): string {
  return `${PROM_AUTOCONNECT_PREFIX}${contextName}`;
}

export function useAutoPromConnect(): void {
  const queryClient = useQueryClient();
  const { data: clusterInfo } = useClusterInfo();
  const { data: status, isLoading: statusLoading } = usePrometheusStatus();
  const chartsAvailable = hasPrometheusCharts(status);
  const sourceUnavailable = metricsSourceUnavailable(status);
  const sourceChecking = metricsSourceChecking(status);
  const attemptedRef = useRef<string | null>(null);

  useEffect(() => {
    if (typeof window === "undefined") return;
    const context = clusterInfo?.context;
    if (!context || statusLoading) return;

    // Persist the "we've connected here before" signal once a connection lands.
    if (chartsAvailable) {
      try {
        window.localStorage.setItem(promAutoConnectKey(context), "1");
      } catch {
        // localStorage can throw in some restricted browser modes — fail open.
      }
      return;
    }

    // An OpenObserve connection that can't answer is the source in use;
    // discovering Prometheus would not stand in for it.
    if (sourceUnavailable) return;
    // Until Radar knows whether OpenObserve serves this cluster, discovering
    // Prometheus would race the answer.
    if (sourceChecking) return;
    if (attemptedRef.current === context) return;
    let cached: string | null = null;
    try {
      cached = window.localStorage.getItem(promAutoConnectKey(context));
    } catch {
      // keep the null fallback
    }

    attemptedRef.current = context;

    // Cached path probes immediately; first-time path defers briefly so the
    // initial UI render isn't competing with the cluster network call.
    const delay = cached === "1" ? 0 : PROM_FIRSTLAUNCH_PROBE_DELAY_MS;
    // The server only reports discovering once the run has started; mark it
    // now so the view shows progress from the start instead of the manual CTA
    // until the request lands.
    queryClient.setQueryData<PrometheusStatus>(["prometheus-status"], (prev) =>
      prev ? { ...prev, discovering: true } : prev,
    );
    let sent = false;
    const timeout = window.setTimeout(() => {
      sent = true;
      // Direct apiFetch (not via the usePrometheusConnect mutation) so the
      // meta-driven toast handler stays silent — the user didn't click anything.
      apiFetch(`${getApiBase()}/prometheus/connect?optional=true`, {
        method: "POST",
        headers: automaticRequestHeaders(),
      })
        .then(async (resp) => {
          if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
          const nextStatus = (await resp.json()) as PrometheusStatus;
          queryClient.setQueryData(["prometheus-status"], nextStatus);
          if (!hasPrometheusCharts(nextStatus))
            throw new Error(nextStatus.error || "Prometheus unavailable");
          queryClient.invalidateQueries({ queryKey: ["prometheus-status"] });
        })
        .catch(() => {
          // Undo the optimistic flag, then ask the server: if it's reachable
          // the authoritative status (possibly a still-running discovery)
          // replaces this within one fetch; if it isn't, the CTA is right.
          queryClient.setQueryData<PrometheusStatus>(
            ["prometheus-status"],
            (prev) => (prev?.discovering ? { ...prev, discovering: false } : prev),
          );
          queryClient.invalidateQueries({ queryKey: ["prometheus-status"] });
          try {
            window.localStorage.removeItem(promAutoConnectKey(context));
          } catch {
            // ignore — manual CTA will render once status refreshes
          }
          attemptedRef.current = null;
        });
    }, delay);
    return () => {
      window.clearTimeout(timeout);
      if (sent) return;
      // Canceled before it was sent (an OpenObserve check began, say): forget
      // the attempt so the probe runs once this context is eligible again.
      attemptedRef.current = null;
      queryClient.setQueryData<PrometheusStatus>(
        ["prometheus-status"],
        (prev) => (prev?.discovering ? { ...prev, discovering: false } : prev),
      );
    };
  }, [clusterInfo?.context, chartsAvailable, sourceUnavailable, sourceChecking, statusLoading, queryClient]);
}

// Fetch Prometheus metrics for a resource
export function usePrometheusResourceMetrics(
  kind: string,
  namespace: string,
  name: string,
  category: PrometheusMetricCategory = "cpu",
  range: PrometheusTimeRange = "1h",
  enabled = true,
) {
  return useQuery<PrometheusResourceMetrics>({
    queryKey: [
      "prometheus-resource-metrics",
      kind,
      namespace,
      name,
      category,
      range,
    ],
    queryFn: () =>
      fetchJSON(
        namespace
          ? `/prometheus/resources/${kind}/${namespace}/${name}?category=${category}&range=${range}`
          : `/prometheus/resources/${kind}/${name}?category=${category}&range=${range}`,
      ),
    enabled,
    staleTime: 30000,
    refetchInterval: 60000,
  });
}

// Fetch Prometheus metrics for a namespace
export function usePrometheusNamespaceMetrics(
  namespace: string,
  category: PrometheusMetricCategory = "cpu",
  range: PrometheusTimeRange = "1h",
  enabled = true,
) {
  return useQuery<PrometheusResourceMetrics>({
    queryKey: ["prometheus-namespace-metrics", namespace, category, range],
    queryFn: () =>
      fetchJSON(
        `/prometheus/namespace/${namespace}?category=${category}&range=${range}`,
      ),
    enabled,
    staleTime: 30000,
    refetchInterval: 60000,
  });
}

// Fetch Prometheus metrics for the entire cluster
export function usePrometheusClusterMetrics(
  category: PrometheusMetricCategory = "cpu",
  range: PrometheusTimeRange = "1h",
  enabled = true,
) {
  return useQuery<PrometheusResourceMetrics>({
    queryKey: ["prometheus-cluster-metrics", category, range],
    queryFn: () =>
      fetchJSON(`/prometheus/cluster?category=${category}&range=${range}`),
    enabled,
    staleTime: 30000,
    refetchInterval: 60000,
  });
}

export function usePrometheusPVCUsage(
  namespace: string,
  name: string,
  enabled = true,
) {
  return useQuery<PrometheusPVCUsage>({
    queryKey: ["prometheus-pvc-usage", namespace, name],
    queryFn: () => fetchJSON(`/prometheus/pvc/${namespace}/${name}`),
    enabled: enabled && Boolean(namespace && name),
    staleTime: 60000,
    refetchInterval: (query) =>
      isForbiddenError(query.state.error) ? false : 120000,
    retry: (failureCount, error) =>
      !isForbiddenError(error) && failureCount < 1,
  });
}

// Fetch rightsizing recommendations for a workload (Deployment / StatefulSet / DaemonSet).
export function usePrometheusRightsizing(
  kind: string,
  namespace: string,
  name: string,
  enabled = true,
) {
  return useQuery<PrometheusRightsizing>({
    queryKey: ["prometheus-rightsizing", getApiBase(), kind, namespace, name],
    queryFn: ({ signal }) =>
      fetchJSON(`/prometheus/rightsizing/${kind}/${namespace}/${name}`, signal),
    retry: (count, error) => !isForbiddenError(error) && count < 1,
    enabled: enabled && Boolean(kind && namespace && name),
    staleTime: 5 * 60 * 1000,
    refetchInterval: 10 * 60 * 1000,
  });
}

const RIGHTSIZING_SCAN_CACHE_TIME = 5 * 60 * 1000;

export function getRightsizingScanCacheConfig(namespaces: string[], context = "", identity = "") {
  const namespaceKey = [...new Set(namespaces)].sort().join(",");
  return {
    namespaceKey,
    queryKey: ["prometheus-rightsizing-scan", getApiBase(), identity, context, namespaceKey] as const,
    gcTime: RIGHTSIZING_SCAN_CACHE_TIME,
  };
}

// Navigation retrieves a retained scan; only an explicit POST starts work.
export function useRightsizingScan(namespaces: string[], context = "") {
  const queryClient = useQueryClient();
  const { data: auth } = useAuthMe();
  const identity = JSON.stringify([auth?.username, [...(auth?.groups ?? [])].sort()]);
  const { namespaceKey, ...cache } = getRightsizingScanCacheConfig(namespaces, context, identity);
  const scope = JSON.stringify(cache.queryKey);
  const currentScope = useRef(scope);
  currentScope.current = scope;
  const previous = useRef<{ scope: string; result: RightsizingScanResponse } | null>(null);
  const params = new URLSearchParams();
  if (namespaceKey) params.set('namespaces', namespaceKey);
  const path = `/prometheus/rightsizing/scan?${params}`;
  const snapshot = useQuery<RightsizingScanResponse | null>({
    ...cache,
    enabled: Boolean(context && auth),
    queryFn: ({ signal }) => fetchJSON(path, { signal }),
    refetchOnMount: 'always',
    retry: (count, error) => !(error instanceof ApiError && [403, 404, 409].includes(error.status)) && count < 1,
    refetchInterval: (query) => !query.state.error && query.state.data?.scanStatus === 'running' ? 5000 : false,
  });
  const mutation = useMutation({
    mutationFn: async (started: { scope: string; path: string; queryKey: typeof cache.queryKey; previousScanId?: string }) => {
      await queryClient.cancelQueries({ queryKey: started.queryKey });
      if (currentScope.current !== started.scope) throw new Error('Scan scope changed; run the scan again.');
      return fetchJSON<RightsizingScanResponse>(started.path, { method: 'POST' });
    },
    onSuccess: (result, started) => queryClient.setQueryData(started.queryKey, result),
    onError: (_error, started) => {
      // A lost POST response may still have started a scan. Read before retrying.
      void queryClient.invalidateQueries({ queryKey: started.queryKey });
    },
  });
  const stop = useMutation({
    mutationFn: async (started: { id: string; scope: string; queryKey: typeof cache.queryKey }) => {
      await queryClient.cancelQueries({ queryKey: started.queryKey });
      if (currentScope.current !== started.scope) throw new Error('Scan scope changed.');
      return fetchJSON<RightsizingScanResponse>(`/prometheus/rightsizing/scan/${encodeURIComponent(started.id)}`, { method: 'DELETE' });
    },
    onSuccess: (result, started) => queryClient.setQueryData(started.queryKey, result),
  });
  const inaccessible = snapshot.error instanceof ApiError && [403, 404, 409].includes(snapshot.error.status);
  const current = inaccessible ? null : snapshot.data;
  useEffect(() => {
    if (inaccessible) {
      previous.current = null;
      queryClient.setQueryData(cache.queryKey, null);
    } else if (current === null) {
      previous.current = null;
    } else if (current && current.coverage.workloadsEvaluated > 0) {
      previous.current = { scope, result: current };
    }
  }, [current, inaccessible, scope, queryClient, cache.queryKey]);
  const showingPrevious = current?.scanStatus === 'running' && current.coverage.workloadsEvaluated === 0 && previous.current?.scope === scope;
  const startRecovered = current && current.scanId !== mutation.variables?.previousScanId;
  const stopRecovered = current && (current.scanId !== stop.variables?.id || current.scanStatus !== 'running');
  return {
    data: showingPrevious ? previous.current!.result : current,
    progress: current,
    showingPrevious,
    isStarting: mutation.isPending,
    isPending: mutation.isPending || current?.scanStatus === 'running',
    isLoading: snapshot.isLoading,
    statusError: snapshot.error,
    error: snapshot.error || (stop.variables?.scope === scope && !stopRecovered ? stop.error : null) || (mutation.variables?.scope === scope && !startRecovered ? mutation.error : null),
    reset: () => { mutation.reset(); stop.reset(); },
    mutateAsync: () => mutation.mutateAsync({ scope, path, queryKey: cache.queryKey, previousScanId: current?.scanId }),
    retryStatus: () => snapshot.refetch(),
    stop: () => { if (!mutation.isPending && current?.scanStatus === 'running') stop.mutate({ id: current.scanId, scope, queryKey: cache.queryKey }); },
    isStopping: stop.isPending,
  };
}

// An HPA's replica history: the count it currently observes and the count it
// has decided on. Curated server-side so reading the HPA is the only grant
// the chart needs; raw PromQL requires cluster-wide access.
export interface PrometheusHPAMetrics {
  namespace: string;
  name: string;
  range: string;
  current: PrometheusQueryResult;
  desired: PrometheusQueryResult;
  clusterScope?: ClusterScope;
  partial?: boolean;
}

export function usePrometheusHPAMetrics(
  namespace: string,
  name: string,
  range: PrometheusTimeRange = "1h",
  enabled = true,
) {
  return useQuery<PrometheusHPAMetrics>({
    queryKey: ["prometheus-hpa-metrics", namespace, name, range],
    queryFn: () =>
      fetchJSON(`/prometheus/hpa/${namespace}/${name}?range=${range}`),
    enabled: enabled && Boolean(namespace && name),
    staleTime: 30000,
    // A denial is a standing RBAC fact, not a blip: show the access state at
    // once and stop polling for it.
    refetchInterval: (query) =>
      isForbiddenError(query.state.error) ? false : 60000,
    retry: (failureCount, error) =>
      !isForbiddenError(error) && failureCount < 1,
  });
}

// ============================================================================
// Pod Logs
// ============================================================================

// Pod logs types
export interface LogsResponse {
  podName: string;
  namespace: string;
  containers: string[];
  logs: Record<string, string>; // container -> logs
}

export interface LogStreamEvent {
  event: "connected" | "log" | "end" | "error";
  data: {
    timestamp?: string;
    content?: string;
    container?: string;
    pod?: string;
    namespace?: string;
    reason?: string;
    error?: string;
  };
}

// Fetch pod logs (non-streaming)
export function usePodLogs(
  namespace: string,
  podName: string,
  options?: {
    container?: string;
    tailLines?: number;
    previous?: boolean;
    sinceSeconds?: number;
  },
) {
  const params = new URLSearchParams();
  if (options?.container) params.set("container", options.container);
  if (options?.tailLines) params.set("tailLines", String(options.tailLines));
  if (options?.previous) params.set("previous", "true");
  if (options?.sinceSeconds)
    params.set("sinceSeconds", String(options.sinceSeconds));
  const queryString = params.toString();

  return useQuery<LogsResponse>({
    queryKey: [
      "pod-logs",
      namespace,
      podName,
      options?.container,
      options?.tailLines,
      options?.previous,
      options?.sinceSeconds,
    ],
    queryFn: () =>
      fetchJSON(
        `/pods/${namespace}/${podName}/logs${queryString ? `?${queryString}` : ""}`,
      ),
    enabled: Boolean(namespace && podName),
    staleTime: 5000, // Allow refetch after 5 seconds
  });
}

// Create SSE connection for streaming logs
export function createLogStream(
  namespace: string,
  podName: string,
  options?: {
    container?: string;
    tailLines?: number;
    previous?: boolean;
    sinceSeconds?: number;
  },
): EventSource {
  const params = new URLSearchParams();
  if (options?.container) params.set("container", options.container);
  if (options?.tailLines) params.set("tailLines", String(options.tailLines));
  if (options?.previous) params.set("previous", "true");
  if (options?.sinceSeconds)
    params.set("sinceSeconds", String(options.sinceSeconds));
  const queryString = params.toString();

  return new EventSource(
    `${getApiBase()}/pods/${namespace}/${podName}/logs/stream${queryString ? `?${queryString}` : ""}`,
    {
      withCredentials: getCredentialsMode() === "include",
    },
  );
}

// ============================================================================
// Port Forwarding
// ============================================================================

export interface AvailablePort {
  port: number;
  protocol: string;
  containerName?: string;
  name?: string;
  scheme?: "http" | "https" | "tcp";
}

export function useAvailablePorts(
  type: "pod" | "service",
  namespace: string,
  name: string,
) {
  return useQuery<{ ports: AvailablePort[] }>({
    queryKey: ["available-ports", type, namespace, name],
    queryFn: () =>
      fetchJSON(`/portforwards/available/${type}/${namespace}/${name}`),
    enabled: Boolean(namespace && name),
    staleTime: 30000,
  });
}

// ============================================================================
// Resource Update/Delete mutations
// ============================================================================

// Update a resource with new YAML
export function useUpdateResource() {
  const queryClient = useQueryClient();
  const { segment: emptyNamespaceSegment } = useEmptyNamespaceSegment();
  const { data: capabilities } = useCapabilities();
  const secretsReadLive =
    radarFeatureSupport("secretLiveRead", capabilities, undefined) === "supported" &&
    capabilities?.secretCollection === "disabled-by-policy";

  return useMutation({
    mutationFn: async ({
      kind,
      namespace,
      name,
      yaml,
      force = true,
      reviewedResourceVersion,
      reviewedContext,
    }: {
      kind: string
      namespace: string
      name: string
      yaml: string
      force?: boolean
      reviewedResourceVersion?: string
      reviewedContext?: string
    }) => {
      const url = new URL(
        `${getApiBase()}/resources/${resourcePathSegments(kind, namespace, name, emptyNamespaceSegment)}`,
        window.location.origin,
      );
      if (!force) {
        url.searchParams.set("force", "false");
      }
      if (reviewedResourceVersion) {
        url.searchParams.set('resourceVersion', reviewedResourceVersion)
      }
      if (reviewedContext) {
        url.searchParams.set('reviewedContext', reviewedContext)
      }
      const response = await apiFetch(url.toString(), {
        method: "PUT",
        headers: { "Content-Type": "text/plain" },
        body: yaml,
      });
      if (!response.ok) {
        const error = await readErrorBody(response);
        const failure = new ApiError(error.error || `HTTP ${response.status}`, response.status, error);
        // A reviewed apply's failure is shown in the review itself (the
        // changed-after-review notice, or the error), so it gets no toast.
        if (reviewedResourceVersion !== undefined || reviewedContext !== undefined) {
          markShownInline(failure);
        }
        throw failure;
      }
      return response.json();
    },
    meta: {
      errorMessage: "Failed to update resource",
      successMessage: "Resource updated",
    },
    onSuccess: (updated: any, variables) => {
      // The PUT goes straight to the apiserver and returns the authoritative
      // object, but the GET behind this query reads Radar's informer cache,
      // which lags a write by one watch round-trip. Seed the detail cache with
      // the PUT response so the edit shows immediately. Invalidating here
      // instead would trigger a refetch that races the seed and re-reads the
      // lagging cache — the change appears not to have taken effect.
      if (updated && typeof updated === "object" && updated.metadata) {
        queryClient.setQueriesData(
          {
            queryKey: [
              "resource",
              variables.kind,
              variables.namespace,
              variables.name,
            ],
          },
          (old: any) =>
            old && typeof old === "object" && "resource" in old
              ? { ...old, resource: updated }
              : { resource: updated },
        );
      } else {
        queryClient.invalidateQueries({
          queryKey: [
            "resource",
            variables.kind,
            variables.namespace,
            variables.name,
          ],
        });
      }
      if (secretsReadLive && ["secret", "secrets"].includes(variables.kind.toLowerCase())) {
        // Radar doesn't collect Secrets here, so no watch lags behind the
        // write: the page reads the API server as this person. Read the
        // saved Secret back rather than trusting the seed alone, and the
        // certificate expiry, which no longer polls.
        queryClient.invalidateQueries({
          queryKey: ["resource", variables.kind, variables.namespace, variables.name],
        });
        queryClient.invalidateQueries({ queryKey: ["secret-cert-expiry"] });
      }
      queryClient.invalidateQueries({
        queryKey: ["resources", variables.kind],
      });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
      queryClient.invalidateQueries({ queryKey: ["applications"] });
    },
  });
}

// Cached owner-reference projection and root controller cleanup.
export interface CascadeDeletePreview extends CascadeDetail {
  root: { kind: string; namespace: string; name: string; group?: string };
  rootResolved: boolean;
  dependents: {
    kind: string;
    namespace: string;
    name: string;
    group?: string;
  }[];
}

export function useCascadeDeletePreview(
  kind: string,
  namespace: string,
  name: string,
  group: string | undefined,
  enabled: boolean,
) {
  return useQuery<CascadeDeletePreview>({
    queryKey: ["cascade-preview", kind, group, namespace, name],
    queryFn: () =>
      fetchJSON<CascadeDeletePreview>(
        `/resources/${resourcePathSegments(kind, namespace, name)}/cascade-preview${group ? `?group=${encodeURIComponent(group)}` : ""}`,
      ),
    enabled,
    staleTime: 0,
  });
}

// The caller's delete (and force delete) permission for one object, so the
// Delete control can be disabled with a reason instead of failing on click.
// An older Radar lacks the route: nothing is fetched and Delete stays shown.
export function useDeleteAccess(
  kind: string,
  namespace: string,
  name: string,
  group: string | undefined,
  enabled = true,
) {
  const { support } = useRadarFeature("resourceDeleteAccess");
  return useQuery<DeleteAccess>({
    queryKey: ["delete-access", kind, group, namespace, name],
    queryFn: () =>
      fetchJSON<DeleteAccess>(
        `/resources/${resourcePathSegments(kind, namespace, name)}/delete-access${group ? `?group=${encodeURIComponent(group)}` : ""}`,
      ),
    enabled: enabled && support === "supported" && Boolean(kind && name),
    staleTime: 60000,
  });
}

// Delete a resource
interface DeleteResourceResult {
  deletionTimestamp?: string;
  pendingFinalizers?: string[];
  observationError?: string;
  outcomeUnknown?: boolean;
}

// Radar answers cluster_unavailable before it sends anything to the cluster.
function mayHaveBeenApplied(response: Response, body: ErrorBody): boolean {
  return (response.status >= 500 || response.status === 408) && body.error_code !== "cluster_unavailable";
}

async function readDeleteResult(request: Promise<Response>): Promise<DeleteResourceResult> {
  let response: Response;
  try {
    response = await request;
  } catch (error) {
    return { outcomeUnknown: true, observationError: String(error) };
  }
  if (!response.ok) {
    const error = await readErrorBody(response);
    if (mayHaveBeenApplied(response, error)) {
      return { outcomeUnknown: true, observationError: error.error || `HTTP ${response.status}` };
    }
    throw new Error(error.error || `HTTP ${response.status}`);
  }
  const unconfirmed = { observationError: "Deletion accepted; the response did not confirm cleanup." };
  try {
    const result = JSON.parse(await response.text()) as DeleteResourceResult;
    if (result === null || typeof result !== "object" || Array.isArray(result)
      || (result.deletionTimestamp !== undefined && typeof result.deletionTimestamp !== "string")
      || (result.observationError !== undefined && typeof result.observationError !== "string")
      || (result.pendingFinalizers !== undefined && (!Array.isArray(result.pendingFinalizers) || result.pendingFinalizers.some(value => typeof value !== "string")))) {
      return unconfirmed;
    }
    return result;
  } catch {
    return unconfirmed;
  }
}

function deleteResourceNotification(result: DeleteResourceResult): { message: string; type: "info" | "success"; detail?: string } {
  if (result.outcomeUnknown) return { message: "Deletion outcome unknown; inspect before retrying", type: "info", detail: result.observationError };
  if (result.observationError) {
    return { message: "Deletion accepted; completion unconfirmed", type: "info", detail: result.observationError };
  }
  if (result.pendingFinalizers?.length) {
    return { message: `Deleting — waiting on finalizers: ${result.pendingFinalizers.join(", ")}`, type: "info" };
  }
  if (result.deletionTimestamp) return { message: "Deleting…", type: "info" };
  return { message: "Resource deleted", type: "success" };
}

export function useDeleteResource(options?: {
  /** Runs after any outcome, even when the caller unmounted meanwhile. */
  onSettled?: () => void;
}) {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      kind,
      group,
      namespace,
      name,
      force,
      uid,
      resourceVersion,
    }: {
      kind: string;
      group?: string;
      namespace: string;
      name: string;
      force?: boolean;
      /** Delete only the object reviewed: a Radar with resourceDeletePreconditions answers 409 when it changed. */
      uid?: string;
      resourceVersion?: string;
    }) => {
      const url = new URL(
        apiUrl(`/resources/${resourcePathSegments(kind, namespace, name)}`),
        window.location.origin,
      );
      if (group) {
        url.searchParams.set("group", group);
      }
      if (force) {
        url.searchParams.set("force", "true");
      }
      if (uid) url.searchParams.set("uid", uid);
      if (resourceVersion) url.searchParams.set("resourceVersion", resourceVersion);
      return readDeleteResult(apiFetch(url.toString(), { method: "DELETE" }));
    },
    meta: {
      errorMessage: "Failed to delete resource",
    },
    onSuccess: (result, variables) => {
      const { message, detail, type } = deleteResourceNotification(result);
      if (type === "success") {
        showApiSuccess(message, detail);
      } else {
        showApiNotice(message, detail, type);
      }
      queryClient.invalidateQueries({
        queryKey: ["resources", variables.kind],
      });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
    },
    onSettled: () => options?.onSettled?.(),
  });
}

export function useBulkDeleteResources() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      items,
      force,
    }: {
      items: Array<{
        kind: string;
        group?: string;
        namespace: string;
        name: string;
        /** Delete only this object: a Radar with resourceDeletePreconditions answers 409 for a same-named replacement. */
        uid?: string;
      }>;
      force?: boolean;
    }) => {
      const results = await Promise.allSettled(
        items.map(async ({ kind, group, namespace, name, uid }) => {
          const url = new URL(
            apiUrl(`/resources/${resourcePathSegments(kind, namespace, name)}`),
            window.location.origin,
          );
          if (group) url.searchParams.set("group", group);
          // Radar refuses force together with a uid.
          if (force) url.searchParams.set("force", "true");
          else if (uid) url.searchParams.set("uid", uid);
          return { kind, namespace, name, result: await readDeleteResult(apiFetch(url.toString(), { method: "DELETE" })) };
        }),
      );
      const failed = results.filter((r) => r.status === "rejected");
      if (failed.length > 0) {
        const unknown = results.filter(result => result.status === "fulfilled" && result.value.result.outcomeUnknown).length;
        throw new Error(
          `Failed to delete ${failed.length} of ${items.length} ${items.length === 1 ? "resource" : "resources"}${unknown ? `; deletion outcome unknown for ${unknown}; inspect before retrying` : ""}`,
        );
      }
      return results.flatMap((r) => r.status === "fulfilled" ? [r.value] : []);
    },
    meta: {
      errorMessage: "Failed to delete some resources",
    },
    onSuccess: (deleted) => {
      const pending = deleted.filter(({ result }) => result.pendingFinalizers?.length);
      const unknown = deleted.filter(({ result }) => result.outcomeUnknown);
      const unobserved = deleted.filter(({ result }) => result.observationError);
      const deleting = deleted.filter(({ result }) => result.deletionTimestamp);
      const resources = `${deleted.length} ${deleted.length === 1 ? "resource" : "resources"}`;
      let message = `${resources} deleted`;
      let type: "info" | "success" = "success";
      const unread = `completion unconfirmed for ${unobserved.length}`;
      if (unknown.length) {
        message = `Deletion outcome unknown for ${unknown.length} ${unknown.length === 1 ? "resource" : "resources"}; inspect before retrying${pending.length ? `; ${pending.length} waiting on finalizers` : ""}`;
        type = "info";
      } else if (pending.length) {
        message = `Deleting — ${pending.length} ${pending.length === 1 ? "resource" : "resources"} waiting on finalizers${unobserved.length ? `; ${unread}` : ""}`;
        type = "info";
      } else if (unobserved.length) {
        message = `Deletion accepted for ${resources}; ${unread}`;
        type = "info";
      } else if (deleting.length) {
        message = `Deleting ${deleting.length} ${deleting.length === 1 ? "resource" : "resources"}…`;
        type = "info";
      }
      const details = deleted.flatMap(({ namespace, name, result }) => {
        const notification = deleteResourceNotification(result);
        return result.observationError || result.pendingFinalizers?.length || result.deletionTimestamp
          ? [`${namespace}/${name}: ${notification.message}${notification.detail ? `: ${notification.detail}` : ""}`]
          : [];
      });
      const detail = details.length ? listWithOverflow(details) : undefined;
      if (type === "success") {
        showApiSuccess(message, detail);
      } else {
        showApiNotice(message, detail, type);
      }
    },
    // onSettled, not onSuccess — a partial failure still deleted some
    // resources, and the table must refetch to drop them.
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ["resources"] });
      queryClient.invalidateQueries({ queryKey: ["resource-counts"] });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
    },
  });
}

interface BulkWorkloadItem {
  kind: string;
  namespace: string;
  name: string;
}

interface BulkWorkloadMutationResult {
  requested: number;
  succeeded: number;
  failedMessages: string[];
}

function failedBulkWorkloadMessages(
  results: PromiseSettledResult<unknown>[],
): string[] {
  return results.flatMap((r) =>
    r.status === "rejected"
      ? [r.reason instanceof Error ? r.reason.message : String(r.reason)]
      : [],
  );
}

function bulkWorkloadFailureMessage(
  action: string,
  failed: number,
  total: number,
  messages: string[],
): string {
  return `Failed to ${action} ${failed} of ${total} workloads:\n${messages.join("\n")}`;
}

export function useBulkRestartWorkloads() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      items,
    }: {
      items: BulkWorkloadItem[];
    }): Promise<BulkWorkloadMutationResult> => {
      if (items.length === 0) {
        return { requested: 0, succeeded: 0, failedMessages: [] };
      }
      const results = await Promise.allSettled(
        items.map(async ({ kind, namespace, name }) => {
          const response = await apiFetch(
            `${getApiBase()}/workloads/${kind}/${namespace}/${name}/restart`,
            {
              method: "POST",
            },
          );
          if (!response.ok) {
            const error = await readErrorBody(response);
            throw new Error(
              `${namespace}/${name}: ${error.error || `HTTP ${response.status}`}`,
            );
          }
          return { kind, namespace, name };
        }),
      );
      const failedMessages = failedBulkWorkloadMessages(results);
      if (failedMessages.length === items.length) {
        throw new Error(
          bulkWorkloadFailureMessage(
            "restart",
            failedMessages.length,
            items.length,
            failedMessages,
          ),
        );
      }
      return {
        requested: items.length,
        succeeded: items.length - failedMessages.length,
        failedMessages,
      };
    },
    meta: {
      errorMessage: "Failed to restart some workloads",
    },
    onSuccess: (result) => {
      if (result.failedMessages.length > 0) {
        showApiError(
          `Restarted ${result.succeeded} of ${result.requested} workloads`,
          result.failedMessages.join("\n"),
        );
      } else {
        showApiSuccess("Workloads restarting");
      }
    },
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ["resources"] });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
    },
  });
}

interface BulkRestartTarget {
  namespace: string;
  name: string;
  uid?: string;
}

interface BulkRestartOutcome {
  requested: number;
  failed: string[];
  failedItems: BulkRestartTarget[];
  // The request may have reached the cluster: say so instead of inviting a retry.
  unconfirmed: string[];
}

async function runBulkRestart(
  items: BulkRestartTarget[],
  verb: string,
  noun: string,
  // Returns why the outcome is unknown, or nothing once the change is accepted.
  run: (item: BulkRestartTarget) => Promise<string | undefined>,
): Promise<BulkRestartOutcome> {
  const failed: string[] = [];
  const failedItems: BulkRestartTarget[] = [];
  const unconfirmed: string[] = [];
  await Promise.all(items.map(async (item) => {
    const label = `${item.namespace}/${item.name}`;
    try {
      const unknown = await run(item);
      if (unknown) unconfirmed.push(`${label} (${unknown})`);
    } catch (error) {
      failed.push(`${label}: ${error instanceof Error ? error.message : String(error)}`);
      failedItems.push(item);
    }
  }));
  if (items.length > 0 && failed.length === items.length) {
    throw new Error(`Could not ${verb} ${failed.length} ${noun}${failed.length === 1 ? "" : "s"}:\n${failed.join("\n")}`);
  }
  return { requested: items.length, failed, failedItems, unconfirmed };
}

function reportBulkRestart({ requested, failed, unconfirmed }: BulkRestartOutcome, noun: string, past: string, ongoing: string) {
  const things = (n: number) => `${n} ${noun}${n === 1 ? "" : "s"}`;
  const partial = `${past} ${requested - failed.length - unconfirmed.length} of ${things(requested)}`;
  if (unconfirmed.length > 0) {
    // Nothing else on screen says which ones to check, so it stays until dismissed.
    showApiNotice(
      failed.length > 0 ? `${partial}, ${unconfirmed.length} not confirmed` : `Could not confirm ${unconfirmed.length} of ${things(requested)}`,
      [
        "Not confirmed, check the list before trying again:",
        ...unconfirmed,
        ...(failed.length > 0 ? ["Refused:", ...failed] : []),
      ].join("\n"),
      "warning",
      { duration: 0 },
    );
  } else if (failed.length > 0) {
    showApiError(partial, failed.join("\n"));
  } else {
    showApiSuccess(`${ongoing} ${things(requested)}`);
  }
}

/** Restarts Pods by deleting them. The caller passes only Pods a controller replaces. */
export function useBulkRestartPods() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: ({ items }: { items: BulkRestartTarget[] }) =>
      runBulkRestart(items, "restart", "Pod", async ({ namespace, name, uid }) => {
        const url = new URL(
          apiUrl(`/resources/${resourcePathSegments("pods", namespace, name)}`),
          window.location.origin,
        );
        if (uid) url.searchParams.set("uid", uid);
        const result = await readDeleteResult(apiFetch(url.toString(), { method: "DELETE" }));
        return result.outcomeUnknown ? result.observationError || "no answer" : undefined;
      }),
    meta: { errorMessage: "Failed to restart Pods" },
    onSuccess: (outcome) => reportBulkRestart(outcome, "Pod", "Restarted", "Restarting"),
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ["resources"] });
      queryClient.invalidateQueries({ queryKey: ["resource-counts"] });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
    },
  });
}

/** Runs finished Jobs again, each as a new Job. */
export function useBulkRerunJobs() {
  const queryClient = useQueryClient();
  const { guard } = useRadarFeature("jobRerun");

  return useMutation({
    mutationFn: ({ items }: { items: BulkRestartTarget[] }) =>
      guard(() => runBulkRestart(items, "re-run", "Job", async ({ namespace, name, uid }) => {
        let response: Response;
        try {
          response = await apiFetch(
            apiUrl(`/jobs/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/rerun`),
            {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({ uid }),
            },
          );
        } catch (error) {
          return String(error);
        }
        if (response.ok) return undefined;
        const body = await readErrorBody(response);
        const message = body.error || `HTTP ${response.status}`;
        if (mayHaveBeenApplied(response, body)) return message;
        throw new Error(message);
      })),
    meta: { errorMessage: "Failed to re-run Jobs" },
    onSuccess: (outcome) => reportBulkRestart(outcome, "Job", "Re-ran", "Re-running"),
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ["workload-runs"] });
      queryClient.invalidateQueries({ queryKey: ["resources"] });
      queryClient.invalidateQueries({ queryKey: ["resource-counts"] });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
    },
  });
}

export function useBulkScaleWorkloads() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      items,
      replicas,
    }: {
      items: BulkWorkloadItem[];
      replicas: number;
    }): Promise<BulkWorkloadMutationResult> => {
      if (items.length === 0) {
        return { requested: 0, succeeded: 0, failedMessages: [] };
      }
      const results = await Promise.allSettled(
        items.map(async ({ kind, namespace, name }) => {
          const response = await apiFetch(
            `${getApiBase()}/workloads/${kind}/${namespace}/${name}/scale`,
            {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({ replicas }),
            },
          );
          if (!response.ok) {
            const error = await readErrorBody(response);
            throw new Error(
              `${namespace}/${name}: ${error.error || `HTTP ${response.status}`}`,
            );
          }
          return { kind, namespace, name };
        }),
      );
      const failedMessages = failedBulkWorkloadMessages(results);
      if (failedMessages.length === items.length) {
        throw new Error(
          bulkWorkloadFailureMessage(
            "scale",
            failedMessages.length,
            items.length,
            failedMessages,
          ),
        );
      }
      return {
        requested: items.length,
        succeeded: items.length - failedMessages.length,
        failedMessages,
      };
    },
    meta: {
      errorMessage: "Failed to scale some workloads",
    },
    onSuccess: (result) => {
      if (result.failedMessages.length > 0) {
        showApiError(
          `Scaled ${result.succeeded} of ${result.requested} workloads`,
          result.failedMessages.join("\n"),
        );
      } else {
        showApiSuccess("Workloads scaled");
      }
    },
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ["resources"] });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
    },
  });
}

// Apply (create or update) a resource from YAML
export interface ApplyResourceResult {
  name: string;
  namespace: string;
  kind: string;
  apiVersion: string;
  uid?: string;
  created: boolean;
}

interface ApplyResourceErrorResponse {
  error?: string
  results?: ApplyResourceResult[]
  failedIndex?: number
  total?: number
}

export class ApplyResourceError extends Error {
  readonly appliedResults: ApplyResourceResult[]
  readonly failedIndex?: number
  readonly total?: number

  constructor(payload: ApplyResourceErrorResponse, status: number) {
    super(formatApplyResourceError(payload, status))
    this.name = 'ApplyResourceError'
    this.appliedResults = payload.results ?? []
    this.failedIndex = payload.failedIndex
    this.total = payload.total
  }
}

export function formatApplyResourceError(
  payload: ApplyResourceErrorResponse,
  status: number,
): string {
  const message = payload.error || `HTTP ${status}`
  const applied = payload.results ?? []
  if (applied.length === 0 || payload.failedIndex === undefined) return message

  const total = payload.total ?? applied.length + 1
  const appliedLabel = applied.length === 1 ? 'resource was' : 'resources were'
  const names = applied
    .slice(0, 3)
    .map(({ kind, namespace, name }) => `${kind} ${namespace ? `${namespace}/` : ''}${name}`)
    .join(', ')
  const more = applied.length > 3 ? ` and ${applied.length - 3} more` : ''
  const cause = message.replace(/^document \d+:\s*/i, '')
  return `${applied.length} of ${total} ${appliedLabel} applied before document ${payload.failedIndex + 1} failed. Applied: ${names}${more}. ${cause}`
}

interface YamlSchemaResponse {
  documents: Array<{
    index: number
    status: 'available' | 'unavailable'
    bundleKey?: string
    schemaRef?: string
    error?: string
  }>
  bundles: Record<string, { definitions: Record<string, unknown> }>
}

export async function fetchYamlSchemas(
  documents: YamlDocumentIdentity[],
): Promise<YamlSchemaLoadResult> {
  const response = await apiFetch(`${getApiBase()}/resources/schemas`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      documents: documents.map(({ index, apiVersion, kind }) => ({
        index,
        apiVersion,
        kind,
      })),
    }),
  })
  if (!response.ok) {
    const error = await response.json().catch(() => ({ error: 'Cluster schemas are unavailable' }))
    throw new Error(error.error || `HTTP ${response.status}`)
  }
  const result = (await response.json()) as YamlSchemaResponse
  const schemas: Array<Record<string, unknown> | null> = documents.map(() => null)
  const unavailable: Array<{ index: number; reason: string }> = []
  for (const document of result.documents) {
    const position = documents.findIndex(({ index }) => index === document.index)
    if (position < 0) continue
    const bundle = document.bundleKey ? result.bundles[document.bundleKey] : undefined
    if (document.status === 'available' && document.schemaRef && bundle) {
      schemas[position] = {
        $ref: document.schemaRef,
        definitions: bundle.definitions,
      }
    } else {
      unavailable.push({
        index: document.index,
        reason: document.error || 'Schema unavailable',
      })
    }
  }
  return { schemas, unavailable }
}

export interface YamlPreviewDocument {
  index: number
  status: 'accepted' | 'rejected' | 'unavailable'
  apiVersion?: string
  kind?: string
  namespace?: string
  name?: string
  action?: 'create' | 'update' | 'unknown'
  submittedYaml?: string
  baselineYaml?: string
  predictedYaml?: string
  warnings?: string[]
  error?: string
  reviewedResourceVersion?: string
  redacted?: boolean
}

export interface YamlPreviewResponse {
  documents: YamlPreviewDocument[]
  nonAtomic: boolean
  context: string
}

export interface YamlPreviewRequest {
  yaml: string
  mode: 'apply' | 'create' | 'update'
  force: boolean
  target?: { kind: string; namespace: string; name: string }
}

export function usePreviewResources() {
  return useMutation({
    mutationFn: async (request: YamlPreviewRequest) => {
      const response = await apiFetch(`${getApiBase()}/resources/preview`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(request),
      })
      if (!response.ok) {
        const error = await readErrorBody(response)
        throw new Error(error.error || `HTTP ${response.status}`)
      }
      return response.json() as Promise<YamlPreviewResponse>
    },
  })
}

export function useApplyResource() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      yaml,
      mode = "apply",
      dryRun = false,
      force = false,
      reviewedResourceVersions,
      reviewedContext,
    }: {
      yaml: string
      mode?: 'apply' | 'create'
      dryRun?: boolean
      force?: boolean
      reviewedResourceVersions?: Record<number, string>
      reviewedContext?: string
    }) => {
      const url = new URL(
        `${getApiBase()}/resources/apply`,
        window.location.origin,
      );
      url.searchParams.set("mode", mode);
      if (dryRun) {
        url.searchParams.set("dryRun", "true");
      }
      if (force) {
        url.searchParams.set("force", "true");
      }
      if (reviewedResourceVersions && Object.keys(reviewedResourceVersions).length > 0) {
        url.searchParams.set('reviewedVersions', JSON.stringify(reviewedResourceVersions))
      }
      if (reviewedContext) {
        url.searchParams.set('reviewedContext', reviewedContext)
      }
      const response = await apiFetch(url.toString(), {
        method: "POST",
        headers: { "Content-Type": "text/plain" },
        body: yaml,
      });
      if (!response.ok) {
        const error = (await readErrorBody(response)) as ApplyResourceErrorResponse
        throw new ApplyResourceError(error, response.status)
      }
      return response.json() as Promise<ApplyResourceResult[]>;
    },
    // No meta errorMessage/successMessage — the CreateResourceDialog
    // handles all feedback inline to avoid duplicate toasts.
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ['resources'] })
      queryClient.invalidateQueries({ queryKey: ['topology'] })
    },
  });
}

// ============================================================================
// CronJob operations
// ============================================================================

function invalidateCronJobOperationQueries(
  queryClient: ReturnType<typeof useQueryClient>,
  namespace: string,
  name: string,
) {
  queryClient.invalidateQueries({ queryKey: ["resources", "cronjobs"] });
  queryClient.invalidateQueries({ queryKey: ["resources", "jobs"] });
  queryClient.invalidateQueries({
    queryKey: ["resource", "cronjobs", namespace, name],
  });
  queryClient.invalidateQueries({
    queryKey: ["workload-runs", "cronjobs", namespace, name],
  });
  queryClient.invalidateQueries({ queryKey: ["applications"] });
  queryClient.invalidateQueries({ queryKey: ["dashboard"] });
  queryClient.invalidateQueries({ queryKey: ["resource-counts"] });
  queryClient.invalidateQueries({ queryKey: ["topology"] });
}

// Trigger a CronJob (create a Job from it)
export function useTriggerCronJob() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      namespace,
      name,
      jobName,
    }: {
      namespace: string;
      name: string;
      // Only for a Radar advertising cronJobTriggerJobName; an older one
      // ignores the body and names the Job itself.
      jobName?: string;
    }) => {
      const response = await apiFetch(
        `${getApiBase()}/cronjobs/${namespace}/${name}/trigger`,
        jobName
          ? {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({ jobName }),
            }
          : { method: "POST" },
      );
      if (!response.ok) {
        const error = await readErrorBody(response);
        throw new Error(error.error || `HTTP ${response.status}`);
      }
      return response.json();
    },
    meta: {
      errorMessage: "Failed to trigger CronJob",
      successMessage: "CronJob triggered",
    },
    onSuccess: (_, variables) => {
      invalidateCronJobOperationQueries(
        queryClient,
        variables.namespace,
        variables.name,
      );
    },
  });
}

// Suspend a CronJob
export function useSuspendCronJob() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      namespace,
      name,
    }: {
      namespace: string;
      name: string;
    }) => {
      const response = await apiFetch(
        `${getApiBase()}/cronjobs/${namespace}/${name}/suspend`,
        {
          method: "POST",
        },
      );
      if (!response.ok) {
        const error = await readErrorBody(response);
        throw new Error(error.error || `HTTP ${response.status}`);
      }
      return response.json();
    },
    meta: {
      errorMessage: "Failed to suspend CronJob",
      successMessage: "CronJob suspended",
    },
    onSuccess: (_, variables) => {
      invalidateCronJobOperationQueries(
        queryClient,
        variables.namespace,
        variables.name,
      );
    },
  });
}

// Resume a suspended CronJob
export function useResumeCronJob() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      namespace,
      name,
    }: {
      namespace: string;
      name: string;
    }) => {
      const response = await apiFetch(
        `${getApiBase()}/cronjobs/${namespace}/${name}/resume`,
        {
          method: "POST",
        },
      );
      if (!response.ok) {
        const error = await readErrorBody(response);
        throw new Error(error.error || `HTTP ${response.status}`);
      }
      return response.json();
    },
    meta: {
      errorMessage: "Failed to resume CronJob",
      successMessage: "CronJob resumed",
    },
    onSuccess: (_, variables) => {
      invalidateCronJobOperationQueries(
        queryClient,
        variables.namespace,
        variables.name,
      );
    },
  });
}

// ============================================================================
// Argo Workflow stop
// ============================================================================

export type WorkflowStopStrategy = "Stop" | "Terminate";

/** What POST /workflows/{ns}/{name}/stop settled to, as the UI reports it. */
export type WorkflowStopOutcome =
  | { state: "requested"; shutdown: string }
  | { state: "already"; shutdown: string }
  | { state: "notStored"; shutdown: string }
  | { state: "finished" };

// A stored Terminate satisfies either strategy. Anything else that doesn't
// match the request means admission rewrote or dropped it, whatever `changed`
// says: `changed` compares with the value before the patch, not the request.
export function workflowStopOutcome(requested: WorkflowStopStrategy, response: { shutdown: string; changed: boolean }): WorkflowStopOutcome {
  const { shutdown, changed } = response;
  if (shutdown !== requested && shutdown !== "Terminate") return { state: "notStored", shutdown };
  // A Stop that admission stored as Terminate interrupts exit handlers the user meant to run.
  if (changed && shutdown !== requested) return { state: "notStored", shutdown };
  return changed ? { state: "requested", shutdown } : { state: "already", shutdown };
}

export function workflowStopErrorMessage(body: { error?: string; error_code?: string }, status: number): string {
  if (body.error_code === "workflow_replaced") {
    return "A different Workflow now has this name, so nothing was stopped. Open it again to review the current run.";
  }
  return body.error || `HTTP ${status}`;
}

/** The request named a run that no longer exists under this name. */
export function isWorkflowStopTargetGone(error: unknown): boolean {
  return error instanceof ApiError && (error.status === 404 || error.data?.error_code === "workflow_replaced");
}

export function reportWorkflowStopOutcome(outcome: WorkflowStopOutcome): void {
  if (outcome.state === "finished") {
    showApiNotice("Workflow already finished", "Nothing was stopped.", "info");
  } else if (outcome.state === "already") {
    showApiNotice(outcome.shutdown === "Terminate" ? "Workflow is already terminating" : "Workflow is already stopping", undefined, "info");
  } else if (outcome.state === "notStored") {
    showApiNotice(
      "Stop not stored",
      outcome.shutdown
        ? `Kubernetes accepted the change but stored shutdown "${outcome.shutdown}". An admission policy may have changed it.`
        : "Kubernetes accepted the change but stored no shutdown, so the Workflow keeps running. An admission policy may have removed it.",
      "warning",
    );
  } else if (outcome.shutdown === "Stop") {
    showApiSuccess("Stop requested", "Argo ends the running steps, then runs the exit handlers.");
  } else {
    showApiSuccess("Terminate requested", "Argo ends the running steps, including any exit handler, and starts no more.");
  }
}

// The request names the reviewed run by UID only. A running Workflow's
// resourceVersion moves with every controller status update, so pinning it
// would refuse nearly every stop; the server still refuses a replaced run.
export function useStopWorkflow() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      namespace,
      name,
      uid,
      strategy,
    }: {
      namespace: string;
      name: string;
      uid: string;
      strategy: WorkflowStopStrategy;
    }): Promise<WorkflowStopOutcome> => {
      const response = await apiFetch(
        `${getApiBase()}/workflows/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/stop`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ uid, strategy }),
        },
      );
      if (!response.ok) {
        const body = await readErrorBody(response);
        // The run ended before the request reached it: what the user wanted holds.
        if (response.status === 409 && body.error_code === "workflow_finished") return { state: "finished" };
        throw new ApiError(workflowStopErrorMessage(body, response.status), response.status, body);
      }
      return workflowStopOutcome(strategy, await response.json());
    },
    meta: { errorMessage: "Failed to stop Workflow" },
    onSuccess: reportWorkflowStopOutcome,
    onSettled: (_data, _error, variables) => {
      queryClient.invalidateQueries({ queryKey: ["resource", "workflows", variables.namespace, variables.name] });
      queryClient.invalidateQueries({ queryKey: ["resources", "workflows"] });
      queryClient.invalidateQueries({ queryKey: ["workload-runs"] });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
    },
  });
}

// ============================================================================
// Workload operations
// ============================================================================

// Restart a workload (Deployment, StatefulSet, DaemonSet, Rollout)
export function useRestartWorkload() {
  const queryClient = useQueryClient();
  const { support, guard } = useRadarFeature("workloadRestartPreconditions");
  const apiBase = getApiBase();

  return useMutation({
    mutationFn: async ({
      kind,
      namespace,
      name,
      uid,
    }: {
      kind: string;
      namespace: string;
      name: string;
      uid?: string;
    }) => {
      const url = apiUrl(`/workloads/${kind}/${namespace}/${name}/restart`, apiBase);
      const response = support === "unsupported"
        ? await apiFetch(url, { method: "POST" })
        : await guard(() => {
            if (!uid) throw new Error("The workload UID is unavailable. Refresh and try again.");
            return apiFetch(url, {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({ uid }),
            });
          });
      if (!response.ok) {
        throw new Error(restartErrorMessage(await readErrorBody(response), response.status));
      }
      return response.json() as Promise<RestartResult>;
    },
    meta: {
      errorMessage: "Failed to restart workload",
    },
    onSuccess: (result, variables) => {
      reportRestart(result);
      queryClient.invalidateQueries({
        queryKey: ["resources", variables.kind],
      });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
    },
  });
}

function useSetDeploymentPaused(
  action: "pause" | "resume",
  meta: { errorMessage: string; successMessage: string },
) {
  const queryClient = useQueryClient();
  const { guard } = useRadarFeature("deploymentPause");

  return useMutation({
    mutationFn: ({
      kind,
      namespace,
      name,
    }: {
      kind: string;
      namespace: string;
      name: string;
    }) =>
      guard(async () => {
        const response = await apiFetch(
          `${getApiBase()}/workloads/${kind}/${namespace}/${name}/${action}`,
          {
            method: "POST",
          },
        );
        if (!response.ok) {
          const error = await readErrorBody(response);
          throw new Error(error.error || `HTTP ${response.status}`);
        }
        return response.json();
      }),
    meta,
    onSuccess: (_, variables) => {
      queryClient.invalidateQueries({
        queryKey: ["resources", variables.kind],
      });
      queryClient.invalidateQueries({
        queryKey: ["resource", variables.kind, variables.namespace, variables.name],
      });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
    },
  });
}

export function usePauseDeployment() {
  return useSetDeploymentPaused("pause", {
    errorMessage: "Failed to pause rollout",
    successMessage: "Rollout paused",
  });
}

export function useResumeDeployment() {
  return useSetDeploymentPaused("resume", {
    errorMessage: "Failed to resume rollout",
    successMessage: "Rollout resumed",
  });
}

export function fetchWorkloadImages(
  kind: string,
  namespace: string,
  name: string,
): Promise<WorkloadImageInventory> {
  return fetchJSON(`/workloads/${kind}/${namespace}/${name}/images`);
}

export function setWorkloadImages(params: {
  kind: string;
  namespace: string;
  name: string;
  updates: WorkloadImageUpdate[];
}): Promise<SetWorkloadImagesResult> {
  return fetchJSON<SetWorkloadImagesResult>(
    `/workloads/${params.kind}/${params.namespace}/${params.name}/images`,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ updates: params.updates }),
    },
  );
}

export function useSetWorkloadImages() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: (params: {
      kind: string;
      namespace: string;
      name: string;
      updates: WorkloadImageUpdate[];
    }) => setWorkloadImages(params),
    meta: {
      successMessage: "Container images updated",
    },
    onSuccess: async (result, variables) => {
      await queryClient.cancelQueries({
        queryKey: ["resource", result.target.resource, result.target.namespace, result.target.name],
      });
      queryClient.setQueriesData<ResourceWithRelationships<Record<string, unknown>>>(
        {
          predicate: (query) => {
            const [scope, resource, namespace, name, group] = query.queryKey;
            return scope === "resource" &&
              resource === result.target.resource &&
              namespace === result.target.namespace &&
              name === result.target.name &&
              (group === result.target.group || group === undefined || group === "");
          },
        },
        (current) => {
          if (!current) return current;
          const apiVersion = current.resource.apiVersion;
          if (typeof apiVersion !== "string" || apiVersionToGroup(apiVersion) !== result.target.group) {
            return current;
          }
          return { ...current, resource: result.object };
        },
      );
      if (result.target.resource !== variables.kind || result.target.name !== variables.name) {
        queryClient.invalidateQueries({
          queryKey: ["resource", variables.kind, variables.namespace, variables.name],
        });
      }
      queryClient.invalidateQueries({ queryKey: ["resources", variables.kind] });
      if (result.target.resource !== variables.kind) {
        queryClient.invalidateQueries({ queryKey: ["resources", result.target.resource] });
      }
      queryClient.invalidateQueries({ queryKey: ["applications"] });
      queryClient.invalidateQueries({
        queryKey: [
          "workload-revisions",
          variables.kind,
          variables.namespace,
          variables.name,
        ],
      });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
    },
  });
}

// Scale a workload (Deployment, StatefulSet)
export function useScaleWorkload() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      kind,
      namespace,
      name,
      replicas,
    }: {
      kind: string;
      namespace: string;
      name: string;
      replicas: number;
    }) => {
      const response = await apiFetch(
        `${getApiBase()}/workloads/${kind}/${namespace}/${name}/scale`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ replicas }),
        },
      );
      if (!response.ok) {
        const error = await readErrorBody(response);
        throw new Error(error.error || `HTTP ${response.status}`);
      }
      return response.json();
    },
    meta: {
      errorMessage: "Failed to scale workload",
      successMessage: "Workload scaled",
    },
    onSuccess: (_, variables) => {
      queryClient.invalidateQueries({
        queryKey: ["resources", variables.kind],
      });
      queryClient.invalidateQueries({
        queryKey: [
          "resource",
          variables.kind,
          variables.namespace,
          variables.name,
        ],
      });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
    },
  });
}

// ============================================================================
// Workload rollback
// ============================================================================

// Workload revision history
export interface WorkloadRevision {
  number: number;
  createdAt: string;
  image: string;
  isCurrent: boolean;
  replicas: number;
  template?: string; // Pod template spec as YAML (for revision diff)
  // Argo Rollouts only: mid-canary isCurrent (rolling out) and isStable
  // (serving traffic, what an abort reverts to) are different revisions.
  isStable?: boolean;
  podHash?: string;
  readyReplicas?: number;
  serving?: boolean;
  changeCause?: string;
  matchesDesired?: boolean;
}

export function useWorkloadRevisions(
  kind: string,
  namespace: string,
  name: string,
  enabled = true,
) {
  return useQuery<WorkloadRevision[]>({
    queryKey: ["workload-revisions", kind, namespace, name],
    queryFn: async () => (await fetchJSON<WorkloadRevision[] | null>(
      `/workloads/${kind}/${namespace}/${name}/revisions`,
    )) ?? [],
    enabled: Boolean(kind && namespace && name && enabled),
  });
}

// A rollout can start long after its request returned, as when a resume releases
// a held template, so nothing in the request says when its revision exists. The
// controller records the Deployment's revision only after creating that ReplicaSet.
// deploymentRevision is undefined until the resource loads, and empty on a loaded
// Deployment with no revision yet, which is how one created paused starts out.
export function useRefreshRevisionsOnNewRollout(
  kind: string,
  namespace: string,
  name: string,
  deploymentRevision: string | undefined,
) {
  const queryClient = useQueryClient();
  const seen = useRef(deploymentRevision);

  useEffect(() => {
    const previous = seen.current;
    seen.current = deploymentRevision;
    if (previous === undefined || deploymentRevision === undefined || previous === deploymentRevision) return;
    queryClient.invalidateQueries({
      queryKey: ["workload-revisions", kind, namespace, name],
    });
  }, [queryClient, kind, namespace, name, deploymentRevision]);
}

// The server's paused-refusal text is written for API and agent callers; in the
// UI the way out is the Resume rollout button on the same page.
export function rollbackErrorMessage(body: { error?: string; error_code?: string }, status: number): string {
  if (body.error_code === "workload_paused") {
    return "This Deployment is paused. Click Resume rollout, then roll back.";
  }
  return body.error || `HTTP ${status}`;
}

export interface RestartResult {
  message?: string;
  restartedAt?: string;
  changed?: boolean;
}

// changed:false means the workload already carried a restart request at or after
// now (a repeated click, or a Rollout's future restartAt), so nothing new was written.
export function restartOutcome(result: RestartResult | undefined): { title: string; detail?: string; repeated: boolean } {
  if (result?.changed !== false) return { title: "Workload restarting", repeated: false };
  const at = result.restartedAt ? new Date(result.restartedAt) : undefined;
  return {
    title: "Restart already requested",
    detail: at && !Number.isNaN(at.getTime()) ? `Requested for ${at.toLocaleString()}.` : undefined,
    repeated: true,
  };
}

function reportRestart(result: RestartResult | undefined): void {
  const { title, detail, repeated } = restartOutcome(result);
  if (repeated) showApiNotice(title, detail, "info");
  else showApiSuccess(title, detail);
}

export function restartErrorMessage(body: { error?: string; error_code?: string }, status: number): string {
  switch (body.error_code) {
    case "workload_paused":
      return "This Deployment is paused. Click Resume rollout, then restart.";
    case "workload_changed":
      return "This workload changed or was replaced since you opened it. Refresh and try again.";
    case "restart_not_applicable":
      return body.error || "This workload’s update strategy won’t restart all pods.";
    case "workload_terminating":
      return "This workload is being deleted and cannot be restarted.";
    case "restart_not_stored":
      return "Kubernetes admission changed or removed the restart marker.";
  }
  return body.error || `HTTP ${status}`;
}

export function useRollbackWorkload() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async ({
      kind,
      namespace,
      name,
      revision,
    }: {
      kind: string;
      namespace: string;
      name: string;
      revision: number;
    }) => {
      const response = await apiFetch(
        `${getApiBase()}/workloads/${kind}/${namespace}/${name}/rollback`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ revision }),
        },
      );
      if (!response.ok) {
        throw new Error(rollbackErrorMessage(await readErrorBody(response), response.status));
      }
      return response.json();
    },
    meta: {
      errorMessage: "Failed to rollback workload",
      successMessage: "Rollback initiated",
    },
    onSuccess: (_, variables) => {
      queryClient.invalidateQueries({
        queryKey: ["resources", variables.kind],
      });
      queryClient.invalidateQueries({
        queryKey: [
          "resource",
          variables.kind,
          variables.namespace,
          variables.name,
        ],
      });
      queryClient.invalidateQueries({
        queryKey: [
          "workload-revisions",
          variables.kind,
          variables.namespace,
          variables.name,
        ],
      });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
    },
  });
}

// ============================================================================
// Argo Rollouts progressive-delivery control plane
// ============================================================================

export type RolloutAction =
  | "abort"
  | "retry"
  | "promote"
  | "promote-full"
  | "skip-step";

export interface RolloutCapabilities {
  abort: boolean;
  retry: boolean;
  promote: boolean;
  promoteFull: boolean;
  skipStep: boolean;
  rollback: boolean;
  restart: boolean;
  setImage?: boolean;
  strategy: string;
  terminating: boolean;
  /** Why a false verb is false, when the reason is Radar's (constrained impersonation). */
  reasons?: Partial<Record<"abort" | "retry" | "promote" | "promoteFull" | "skipStep" | "rollback" | "restart" | "setImage", AccessReason>>;
}

export function useRolloutCapabilities(
  namespace: string,
  name: string,
  enabled = true,
) {
  return useQuery<RolloutCapabilities>({
    queryKey: ["rollout-capabilities", namespace, name],
    queryFn: () => fetchJSON(`/rollouts/${namespace}/${name}/capabilities`),
    enabled: Boolean(namespace && name && enabled),
  });
}

export interface AnalysisRunSummary {
  name: string;
  phase: string;
  message?: string;
  trigger?: string;
  stepIndex?: number;
  createdAt: string;
  metricsTotal: number;
  metricsPassing: number;
  metricsNotPassing: number;
}

export function useRolloutAnalysisRuns(
  namespace: string,
  name: string,
  enabled = true,
) {
  return useQuery<{ items: AnalysisRunSummary[] }>({
    queryKey: ["rollout-analysisruns", namespace, name],
    queryFn: () => fetchJSON(`/rollouts/${namespace}/${name}/analysisruns`),
    enabled: Boolean(namespace && name && enabled),
    staleTime: 10000,
  });
}

// Fallbacks only. The server reports what it actually did — including when it found
// nothing to do — so its message is preferred over anything asserted here.
const ROLLOUT_ACTION_MESSAGES: Record<
  RolloutAction,
  { errorMessage: string; successMessage: string }
> = {
  abort: {
    errorMessage: "Failed to abort rollout",
    successMessage: "Abort sent",
  },
  retry: {
    errorMessage: "Failed to retry rollout",
    successMessage: "Retry sent",
  },
  promote: {
    errorMessage: "Failed to promote rollout",
    successMessage: "Promote sent",
  },
  "promote-full": {
    errorMessage: "Failed to promote rollout",
    successMessage: "Promote full sent",
  },
  "skip-step": {
    errorMessage: "Failed to skip step",
    successMessage: "Skip step sent",
  },
};

export function useRolloutAction(options?: { reportErrors?: boolean }) {
  const queryClient = useQueryClient();
  const { guard: guardPromoteGate } = useRadarFeature("rolloutPromoteGate");
  return useMutation({
    mutationFn: async ({
      action,
      namespace,
      name,
      gate,
    }: {
      action: RolloutAction;
      namespace: string;
      name: string;
      // The pause a promote was confirmed for, from a graph card's snapshot.
      // An older Radar would ignore it and promote whatever pause is live.
      gate?: string;
    }) => {
      const url = `${getApiBase()}/rollouts/${namespace}/${name}/${action}`;
      const response = gate
        ? await guardPromoteGate(() =>
            apiFetch(url, {
              method: "POST",
              headers: { "Content-Type": "application/json" },
              body: JSON.stringify({ gate }),
            }),
          )
        : await apiFetch(url, { method: "POST" });
      if (!response.ok) {
        const error = await readErrorBody(response);
        if (error.error_code === "pause_changed") {
          throw new ApiError(
            "The rollout has moved on since this was shown. Nothing was changed.",
            response.status,
            error,
          );
        }
        // The code, not the status, says whether retrying can help: a lost cluster
        // connection answers 503 on this route too.
        throw new ApiError(
          error.error || `HTTP ${response.status}`,
          response.status,
          error,
        );
      }
      return response.json();
    },
    // meta is static, so per-action success wording goes through onSuccess. Callers that
    // render the failure themselves opt out, so the toast handler stays silent.
    meta:
      options?.reportErrors === false
        ? undefined
        : { errorMessage: "Rollout action failed" },
    onSuccess: (data, variables) => {
      showApiSuccess(
        data?.message || ROLLOUT_ACTION_MESSAGES[variables.action].successMessage,
      );
      queryClient.invalidateQueries({ queryKey: ["resources", "rollouts"] });
      queryClient.invalidateQueries({
        queryKey: ["resource", "rollouts", variables.namespace, variables.name],
      });
      queryClient.invalidateQueries({
        queryKey: [
          "rollout-capabilities",
          variables.namespace,
          variables.name,
        ],
      });
      queryClient.invalidateQueries({
        queryKey: [
          "workload-revisions",
          "rollouts",
          variables.namespace,
          variables.name,
        ],
      });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
    },
  });
}

// ============================================================================
// Node operations (cordon, uncordon, drain)
// ============================================================================

export function useCordonNode() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({ name }: { name: string }) => {
      const response = await apiFetch(`${getApiBase()}/nodes/${name}/cordon`, {
        method: "POST",
      });
      if (!response.ok) {
        const error = await readErrorBody(response);
        throw new Error(error.error || `HTTP ${response.status}`);
      }
      return response.json();
    },
    meta: {
      errorMessage: "Failed to cordon node",
      successMessage: "Node cordoned",
    },
    onSuccess: (_, variables) => {
      queryClient.invalidateQueries({ queryKey: ["resources", "nodes"] });
      queryClient.invalidateQueries({
        queryKey: ["resource", "nodes", "", variables.name],
      });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
    },
  });
}

export function useUncordonNode() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({ name }: { name: string }) => {
      const response = await apiFetch(
        `${getApiBase()}/nodes/${name}/uncordon`,
        {
          method: "POST",
        },
      );
      if (!response.ok) {
        const error = await readErrorBody(response);
        throw new Error(error.error || `HTTP ${response.status}`);
      }
      return response.json();
    },
    meta: {
      errorMessage: "Failed to uncordon node",
      successMessage: "Node uncordoned",
    },
    onSuccess: (_, variables) => {
      queryClient.invalidateQueries({ queryKey: ["resources", "nodes"] });
      queryClient.invalidateQueries({
        queryKey: ["resource", "nodes", "", variables.name],
      });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
    },
  });
}

export interface DrainNodeOptions {
  deleteEmptyDirData?: boolean;
  force?: boolean;
}

export interface DrainPlanRequestOptions {
  deleteEmptyDirData: boolean;
  force: boolean;
}

/** Path of the read-only plan endpoint; distinct from the drain so a preview can never drain. */
export function drainPlanPath(name: string): string {
  return `/nodes/${encodeURIComponent(name)}/drain-plan`;
}

/** Body for the plan request: both options are always explicit, the server echoes them back. */
export function drainPlanBody(options: DrainPlanRequestOptions): string {
  return JSON.stringify({
    deleteEmptyDirData: options.deleteEmptyDirData,
    force: options.force,
  });
}

// Read-only drain plan: what a drain with these options would do to each pod on the node.
// Modelled as a mutation because it is a POST with a body and is fetched on demand
// while the drain dialog is open; it performs no cluster mutation.
// An older Radar without the endpoint fails with RadarFeatureUnsupportedError,
// which hosts (Radar Hub) use to fall back to the plan-less drain dialog
// instead of leaving Drain permanently disabled.
export function useDrainPlan() {
  const { guard } = useRadarFeature("drainPlan");
  return useMutation<
    DrainPlan,
    Error,
    { name: string; options: DrainPlanRequestOptions }
  >({
    mutationFn: ({ name, options }) =>
      guard(() =>
        fetchJSON<DrainPlan>(drainPlanPath(name), {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: drainPlanBody(options),
        }),
      ),
    // Deliberately no meta toast keys: the plan is fetched only from the drain dialog, which
    // renders a failure inline and keeps Drain disabled while it shows; a global toast would
    // report the same failure twice.
  });
}

export function useNodeRemovalPlan(name: string | undefined, enabled: boolean) {
  const { guard, gatedKey } = useRadarFeature('drainPlan')
  return useQuery<DrainPlan>({
    queryKey: ['resources', 'node-removal-plan', name, ...gatedKey],
    queryFn: ({ signal }) => guard(() => fetchJSON<DrainPlan>(drainPlanPath(name!), {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: drainPlanBody({ force: true, deleteEmptyDirData: true }),
      signal,
    })),
    enabled: enabled && Boolean(name),
    staleTime: ISSUES_REFRESH_INTERVAL_MS,
    refetchInterval: (query) => query.state.error instanceof RadarFeatureUnsupportedError ? false : ISSUES_REFRESH_INTERVAL_MS,
    retry: shouldRetryRadarQuery,
  })
}

export function useNodeAllocated(
  nodeName: string | undefined,
  nodeUid?: string,
) {
  const apiBase = getApiBase()
  const capabilities = useCapabilities()
  const { support, guard, gatedKey, upgrade } = useRadarFeature('nodeAllocatedResources')
  const query = useQuery<NodeAllocatedResources>({
    queryKey: ['node-allocated', apiBase, nodeName, nodeUid ?? '', ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() =>
        fetchJSON<NodeAllocatedResources>(
          `/nodes/${encodeURIComponent(nodeName!)}/allocated`,
          signal,
          apiBase,
        ),
      ),
    enabled: Boolean(nodeName) && support === 'supported',
    staleTime: 15_000,
    refetchInterval: (q) =>
      q.state.error instanceof RadarFeatureUnsupportedError ? false : 30_000,
    retry: shouldRetryRadarQuery,
  })
  const unsupported = support === 'unsupported' || isRadarFeatureUnsupported(query.error, 'nodeAllocatedResources')
  const capabilitiesUnavailable = !unsupported && support === 'unknown' && capabilities.isError
  const checking = !unsupported && Boolean(nodeName) && (
    (support === 'unknown' && capabilities.isPending) ||
    (support === 'supported' && query.isPending)
  )
  const unavailable = !unsupported && (query.isError || capabilitiesUnavailable)
  const errorMessage = !unsupported
    ? (query.isError
      ? query.error?.message
      : capabilitiesUnavailable
        ? (capabilities.error instanceof Error ? capabilities.error.message : 'Failed to check server capabilities')
        : undefined)
    : undefined
  return {
    ...query,
    unsupported,
    upgrade: unsupported ? upgrade : null,
    checking,
    unavailable,
    errorMessage,
  }
}

export type NodeDrainActivity = {
  requestId: number;
  startedAt: number;
  timeoutSeconds: number;
  contextName?: string;
} & ({ status: "pending" } | {
  status: "finished";
  finishedAt: number;
  summary: ReturnType<typeof describeDrainResult>;
});

export function nodeDrainActivityKey(apiBase: string, name: string, nodeUID: string) {
  return ["node-drain-activity", apiBase, name, nodeUID] as const;
}

export function useNodeDrainActivity(name: string, nodeUID: string) {
  const queryClient = useQueryClient();
  const queryKey = nodeDrainActivityKey(getApiBase(), nodeUID ? name : "", nodeUID);
  const { data } = useQuery<NodeDrainActivity | null>({
    queryKey,
    queryFn: () => null,
    initialData: null,
    enabled: false,
    staleTime: Infinity,
    gcTime: Infinity,
  });
  return {
    activity: nodeUID ? data : null,
    dismiss: () => queryClient.setQueryData(queryKey, null),
  };
}

let nextNodeDrainRequestId = 0;

export function useDrainNode(nodeUID = "") {
  const queryClient = useQueryClient();
  const apiBase = getApiBase();

  return useMutation({
    retry: false,
    mutationFn: async ({
      name,
      options,
    }: {
      name: string;
      options?: DrainNodeOptions;
    }) => {
      const response = await apiFetch(apiUrl(`/nodes/${encodeURIComponent(name)}/drain`, apiBase), {
        method: "POST",
        headers: options ? { "Content-Type": "application/json" } : {},
        body: options ? JSON.stringify(options) : undefined,
      });
      if (!response.ok) {
        const error = await readErrorBody(response);
        throw new Error(error.error || `HTTP ${response.status}`);
      }
      return response.json();
    },
    onMutate: ({ name }) => {
      const contextName = cachedContextName(queryClient);
      const activity: NodeDrainActivity = {
        status: "pending",
        requestId: ++nextNodeDrainRequestId,
        startedAt: Date.now(),
        timeoutSeconds: 120,
        contextName,
      };
      const queryKey = nodeDrainActivityKey(apiBase, name, nodeUID);
      if (nodeUID) queryClient.setQueryData(queryKey, activity);
      return { queryKey, activity, tracked: Boolean(nodeUID), contextName };
    },
    onError: (error, _variables, context) => {
      if (!context?.tracked) return;
      queryClient.setQueryData<NodeDrainActivity | null>(context.queryKey, (previous) =>
        previous?.requestId === context.activity.requestId ? {
          ...context.activity,
          status: "finished",
          finishedAt: Date.now(),
          summary: {
            title: "Could not confirm drain completion",
            detail: `${error.message}\nCheck the node's pods before retrying or taking it down. A failed request does not confirm whether evictions ran.`,
            type: "warning",
            failed: true,
            outcome: "unconfirmed",
          },
        } : previous,
      );
    },
    meta: {
      errorMessage: "Failed to drain node",
      // No static successMessage — handled in onSuccess to distinguish partial failures
    },
    onSuccess: (
      data: {
        evictedPods?: string[];
        skippedPods?: DrainPlanPod[];
        errors?: string[];
        pendingPods?: string[];
        waitedForDeletion?: boolean;
        outcome?: DrainCompletionOutcome;
        unconfirmedPods?: string[];
        verificationError?: string;
      },
      variables,
      context,
    ) => {
      const currentContext = queryClient.getQueryData<ClusterInfo>(["cluster-info"])?.context;
      if (context?.tracked && queryClient.getQueryData<NodeDrainActivity | null>(context.queryKey)?.requestId !== context.activity.requestId) return;
      const { title, detail, type } = describeDrainResult(data);
      if (context?.tracked) {
        queryClient.setQueryData<NodeDrainActivity | null>(context.queryKey, (previous) =>
          previous?.requestId === context.activity.requestId ? {
            ...context.activity,
            status: "finished",
            finishedAt: Date.now(),
            summary: describeDrainResult(data, { recorded: true }),
          } : previous,
        );
      }
      if (context && (context.queryKey[1] !== getApiBase() ||
        (context.contextName && currentContext && context.contextName !== currentContext))) return;
      queryClient.invalidateQueries({ queryKey: ["resources", "nodes"] });
      queryClient.invalidateQueries({
        queryKey: ["resource", "nodes", "", variables.name],
      });
      queryClient.invalidateQueries({ queryKey: ["topology"] });
      if (type === "error") {
        showApiError(title, detail);
      } else if (type === "success") {
        showApiSuccess(title, detail);
      } else {
        showApiNotice(title, detail, type);
      }
    },
  });
}

const DRAIN_RESULT_MAX_LISTED = 5;

function listWithOverflow(items: string[]): string {
  const shown = items.slice(0, DRAIN_RESULT_MAX_LISTED);
  const rest = items.length - shown.length;
  return rest > 0 ? `${shown.join("; ")}; +${rest} more` : shown.join("; ");
}

export type DrainCompletionOutcome = "complete" | "incomplete" | "unconfirmed" | "started";

interface DrainResultData {
  evictedPods?: string[];
  terminatingPods?: string[];
  skippedPods?: DrainPlanPod[];
  errors?: string[];
  pendingPods?: string[];
  unconfirmedPods?: string[];
  verificationError?: string;
  waitedForDeletion?: boolean;
  outcome?: DrainCompletionOutcome;
}

export function describeDrainResult(data: DrainResultData, { recorded = false }: { recorded?: boolean } = {}): {
  title: string;
  detail: string;
  failed: boolean;
  type: "success" | "error" | "warning" | "info";
  outcome: DrainCompletionOutcome;
} {
  const evicted = data.evictedPods?.length ?? 0;
  const terminating = data.terminatingPods?.length ?? 0;
  const removedTotal = evicted + terminating;
  const skipped = data.skippedPods ?? [];
  const errors = data.errors ?? [];
  const pending = data.pendingPods ?? [];
  const unconfirmed = data.unconfirmedPods ?? [];
  const blocking = skipped.filter((pod) => pod.expectedSkip === false);
  const unknownSkips = skipped.filter((pod) => pod.expectedSkip === undefined);
  const expected = skipped.filter((pod) => pod.expectedSkip);
  // Older backends have no completion outcome or expected-skip metadata.
  const outcome = data.outcome ?? (
    errors.length > 0 || pending.length > 0 || blocking.length > 0 ? "incomplete" :
    unconfirmed.length > 0 || data.verificationError ? "unconfirmed" :
    removedTotal > 0 && !data.waitedForDeletion ? "started" :
    unknownSkips.length > 0 ? "unconfirmed" : "complete"
  );
  const parts: string[] = [];
  if (errors.length > 0) {
    parts.push(`Failed evictions ${errors.length}: ${listWithOverflow(errors)}`);
  }
  if (pending.length > 0) {
    parts.push(`Still on the node ${pending.length}: ${listWithOverflow(pending)}`);
  }
  const describePod = (pod: DrainPlanPod) => `${pod.namespace}/${pod.name} (${pod.reason})`;
  if (blocking.length > 0) {
    parts.push(`Skipped pods requiring attention ${blocking.length}: ${listWithOverflow(blocking.map(describePod))}`);
  }
  if (unknownSkips.length > 0) {
    parts.push(`Skipped pods requiring review ${unknownSkips.length}: ${listWithOverflow(unknownSkips.map(describePod))}`);
  }
  if (unconfirmed.length > 0) {
    parts.push(`Deletion unconfirmed ${unconfirmed.length}: ${listWithOverflow(unconfirmed)}`);
  }
  if (data.verificationError) {
    parts.push(`Could not verify pod deletion: ${data.verificationError}`);
  }
  if (outcome === "started") {
    if (evicted === 0 && terminating > 0) {
      parts.push("Already-terminating pods are still leaving; pod deletion has not been confirmed.");
    } else if (evicted > 0 && terminating > 0) {
      parts.push("Eviction requests were accepted and already-terminating pods are leaving; pod deletion has not been confirmed.");
    } else {
      parts.push("Eviction requests were accepted; pod deletion has not been confirmed.");
    }
  } else if (data.waitedForDeletion && removedTotal > 0 && pending.length === 0 && unconfirmed.length === 0 && !data.verificationError) {
    if (evicted === 0) {
      parts.push("All already-terminating pods have left the node.");
    } else if (terminating === 0) {
      parts.push("All evicted pods have left the node.");
    } else {
      parts.push("All evicted and already-terminating pods have left the node.");
    }
  }
  if (expected.length > 0) {
    parts.push(`Left in place by design: ${pluralize(expected.length, "pod")}.`);
  }
  parts.push(recorded ? "The node was left cordoned." : "The node remains cordoned.");
  if (outcome === "incomplete" || outcome === "unconfirmed") {
    if (blocking.length > 0) parts.push("Review the skipped workloads and drain options before retrying.");
    if (pending.length > 0) parts.push("Check the remaining pods before retrying.");
    if (errors.length > 0) parts.push("Resolve the failed evictions before retrying.");
    if (unconfirmed.length > 0 || data.verificationError || unknownSkips.length > 0) parts.push("Check the node's pods to confirm what remains.");
    parts.push("Do not take the node down until required workloads are removed.");
  }
  const titles: Record<DrainCompletionOutcome, string> = {
    complete: removedTotal > 0 ? `Drain complete: ${pluralize(removedTotal, "pod")} removed` : "Nothing to evict",
    incomplete: errors.length > 0 ? `Drain incomplete: ${pluralize(errors.length, "failed eviction")}` :
      `Drain incomplete: ${pluralize(pending.length + blocking.length, "pod")} left on the node`,
    unconfirmed: "Could not confirm drain completion",
    started: evicted > 0
      ? `Evictions started: ${evicted} accepted${terminating > 0 ? `, ${terminating} terminating` : ""}`
      : `Drain started: ${pluralize(terminating, "terminating pod")}`,
  };
  const type = outcome === "complete" ? "success" : outcome === "started" ? "info" : errors.length > 0 ? "error" : "warning";
  return { title: titles[outcome], detail: parts.join("\n"), failed: outcome === "incomplete" || outcome === "unconfirmed", type, outcome };
}

// ============================================================================
// Helm API hooks
// ============================================================================

function helmNamespaceParams(namespaces: string[] = []) {
  return namespaces.length > 0 ? `?namespaces=${namespaces.join(",")}` : "";
}

// Objects still loading clear on their own, so the list shouldn't wait for a
// manual refresh to fill in. Some gaps outlast any quick retry, such as
// permission checks spread over many namespaces, so polling slows rather than
// repeating a full object read every few seconds.
const HELM_INVENTORY_FAST_POLLS = 24;

export function helmInventoryRefetchInterval(inventory: Pick<HelmInventory, "objectCoverage"> | undefined, updates: number): number | false {
  const settling = inventory?.objectCoverage?.gaps.some((gap) => gap.action === "retry" || gap.action === "wait");
  if (!settling) return false;
  return updates < HELM_INVENTORY_FAST_POLLS ? 5000 : 60000;
}

// The Helm list as far as the caller's access reaches. An older Radar has no
// inventory route: its list is the whole answer, and a denial stays a 403.
// `poll` keeps a summary (Home) refreshing once a minute: a settled inventory
// otherwise stops polling, and a release can fail or its workloads break or
// recover while it's on screen.
// HelmInventory as the k8s-ui peer floor declares it, plus what newer Radars send.
// storageReadNowhere: no namespace's Helm storage was read, though storageDenied
// can still name the namespaces.
export type HelmInventoryResponse = HelmInventory & { storageReadNowhere?: boolean; storageProtectedNamespace?: string }

export function useHelmInventory(namespaces: string[] = [], options?: { poll?: boolean }) {
  const params = helmNamespaceParams(namespaces);
  const { isPending: capabilitiesPending } = useCapabilities();
  const { support } = useRadarFeature("helmInventory");
  const hasInventory = support === "supported";
  return useQuery<HelmInventoryResponse>({
    queryKey: ["helm-releases", namespaces, hasInventory],
    queryFn: async () =>
      hasInventory
        ? fetchJSON<HelmInventoryResponse>(`/helm/inventory${params}`)
        : { releases: await fetchJSON<HelmRelease[]>(`/helm/releases${params}`), observed: [] },
    enabled: !capabilitiesPending,
    staleTime: 30000, // 30 seconds
    refetchInterval: (query) =>
      options?.poll
        ? HELM_HOME_REFRESH_INTERVAL_MS
        : helmInventoryRefetchInterval(query.state.data, query.state.dataUpdateCount),
  });
}

// Kubernetes refused the caller's own read of Helm's storage, or Radar refused
// it in the namespace it protects. Other 403s on the same route mean something
// else, and a Radar without inventory sends no code.
export function isHelmReleaseReadDenied(error: unknown): boolean {
  return isForbiddenError(error) && ((error as ApiError).data?.error_code === "release_read_denied" || isBlockedInRadarError(error));
}

// Radar didn't read Helm's storage because its Secret collection is turned off
// (rbac.secretAccess: none). Granting the caller more access won't change this,
// and an older Radar never sends it.
export function isHelmReleaseNotCollected(error: unknown): boolean {
  return error instanceof ApiError && error.status === 503 && error.data?.error_code === "radar_kind_not_collected";
}

// Each observed read walks every object the caller can see, so an open drawer
// follows the list's schedule while objects settle and otherwise refreshes
// once a minute. A retryable error retries sooner.
export function observedHelmReleaseRefetchInterval(detail: ObservedHelmReleaseDetail | undefined, updates: number, error: unknown): number | false {
  if (error) return isStableClientError(error) ? false : 15000
  return helmInventoryRefetchInterval(detail, updates) || 60000
}

// One release built from the stamps on its objects, for a caller who can't read
// Helm's storage.
export function useObservedHelmRelease(namespace: string, name: string) {
  return useQuery<ObservedHelmReleaseDetail>({
    queryKey: ["helm-observed-release", namespace, name],
    queryFn: () => fetchJSON(`/helm/inventory/${namespace}/${name}`),
    staleTime: 5000,
    refetchInterval: (query) => observedHelmReleaseRefetchInterval(query.state.data, query.state.dataUpdateCount, query.state.error),
  });
}

// Get details for a specific Helm release
export function useHelmRelease(
  namespace: string,
  name: string,
  options?: { enabled?: boolean },
) {
  return useQuery<HelmReleaseDetail>({
    queryKey: ["helm-release", namespace, name],
    queryFn: () => fetchJSON(`/helm/releases/${namespace}/${name}`),
    enabled: Boolean(namespace && name) && (options?.enabled ?? true),
    staleTime: 5000,
    // A release Radar doesn't collect stays uncollected until an admin changes
    // the chart, so neither a retry nor a poll would change the answer.
    retry: (failureCount, error) => !isHelmReleaseNotCollected(error) && shouldRetryRadarQuery(failureCount, error),
    // Poll for live resource status updates (post-upgrade/rollback); a refusal
    // would only repeat.
    refetchInterval: (query) => (isForbiddenError(query.state.error) || isHelmReleaseNotCollected(query.state.error) ? false : 10000),
  });
}

// Get manifest for a Helm release (optionally at a specific revision).
export function useHelmManifest(
  namespace: string,
  name: string,
  revision?: number,
) {
  const params = revision ? `?revision=${revision}` : "";
  return useQuery<string>({
    queryKey: ["helm-manifest", namespace, name, revision],
    queryFn: async () => {
      const response = await apiFetch(
        `${getApiBase()}/helm/releases/${namespace}/${name}/manifest${params}`,
      );
      if (!response.ok) {
        const error = await readErrorBody(response);
        throw new Error(error.error || `HTTP ${response.status}`);
      }
      return response.text();
    },
    enabled: Boolean(namespace && name),
    staleTime: 60000, // 1 minute
  });
}

// Get values for a Helm release.
export function useHelmValues(
  namespace: string,
  name: string,
  allValues?: boolean,
  enabled = true,
  revision?: number,
) {
  const params = new URLSearchParams();
  if (allValues) params.set("all", "true");
  if (revision && revision > 0) params.set("revision", String(revision));
  const query = params.toString() ? `?${params.toString()}` : "";
  return useQuery<HelmValues>({
    queryKey: ["helm-values", namespace, name, allValues, revision],
    queryFn: () =>
      fetchJSON(`/helm/releases/${namespace}/${name}/values${query}`),
    enabled: Boolean(namespace && name && enabled),
    staleTime: 60000,
  });
}

// Get diff between two revisions.
export function useHelmManifestDiff(
  namespace: string,
  name: string,
  revision1: number,
  revision2: number,
  enabled = true,
) {
  return useQuery<ManifestDiff>({
    queryKey: ["helm-diff", namespace, name, revision1, revision2],
    queryFn: () =>
      fetchJSON(
        `/helm/releases/${namespace}/${name}/diff?revision1=${revision1}&revision2=${revision2}`,
      ),
    enabled: Boolean(
      namespace &&
      name &&
      revision1 > 0 &&
      revision2 > 0 &&
      revision1 !== revision2 &&
      enabled,
    ),
    staleTime: 60000,
  });
}

export function useHelmValuesDiff(
  namespace: string,
  name: string,
  revision1: number,
  revision2: number,
  allValues = false,
  enabled = true,
) {
  return useQuery<ValuesDiff>({
    queryKey: [
      "helm-values-diff",
      namespace,
      name,
      revision1,
      revision2,
      allValues,
    ],
    queryFn: () => {
      const params = new URLSearchParams({
        revision1: String(revision1),
        revision2: String(revision2),
      });
      if (allValues) params.set("all", "true");
      return fetchJSON(
        `/helm/releases/${namespace}/${name}/values/diff?${params.toString()}`,
      );
    },
    enabled: Boolean(
      namespace &&
      name &&
      revision1 > 0 &&
      revision2 > 0 &&
      revision1 !== revision2 &&
      enabled,
    ),
    staleTime: 60000,
  });
}

export function useHelmNotesDiff(
  namespace: string,
  name: string,
  revision1: number,
  revision2: number,
  enabled = true,
) {
  return useQuery<NotesDiff>({
    queryKey: ["helm-notes-diff", namespace, name, revision1, revision2],
    queryFn: () =>
      fetchJSON(
        `/helm/releases/${namespace}/${name}/notes/diff?revision1=${revision1}&revision2=${revision2}`,
      ),
    enabled: Boolean(
      namespace &&
      name &&
      revision1 > 0 &&
      revision2 > 0 &&
      revision1 !== revision2 &&
      enabled,
    ),
    staleTime: 60000,
  });
}

export function useHelmHooksDiff(
  namespace: string,
  name: string,
  revision1: number,
  revision2: number,
  enabled = true,
) {
  return useQuery<HooksDiff>({
    queryKey: ["helm-hooks-diff", namespace, name, revision1, revision2],
    queryFn: () =>
      fetchJSON(
        `/helm/releases/${namespace}/${name}/hooks/diff?revision1=${revision1}&revision2=${revision2}`,
      ),
    enabled: Boolean(
      namespace &&
      name &&
      revision1 > 0 &&
      revision2 > 0 &&
      revision1 !== revision2 &&
      enabled,
    ),
    staleTime: 60000,
  });
}

export function useHelmResourceDiff(
  namespace: string,
  name: string,
  revision1: number,
  revision2: number,
  enabled = true,
) {
  return useQuery<ResourceDiff>({
    queryKey: ["helm-resource-diff", namespace, name, revision1, revision2],
    queryFn: () =>
      fetchJSON(
        `/helm/releases/${namespace}/${name}/resources/diff?revision1=${revision1}&revision2=${revision2}`,
      ),
    enabled: Boolean(
      namespace &&
      name &&
      revision1 > 0 &&
      revision2 > 0 &&
      revision1 !== revision2 &&
      enabled,
    ),
    staleTime: 60000,
  });
}

// Check for upgrade availability (lazy - called when drawer opens)
export function useHelmUpgradeInfo(
  namespace: string,
  name: string,
  enabled = true,
) {
  return useQuery<UpgradeInfo>({
    queryKey: ["helm-upgrade-info", namespace, name],
    queryFn: () =>
      fetchJSON(`/helm/releases/${namespace}/${name}/upgrade-info`),
    enabled: Boolean(namespace && name && enabled),
    staleTime: 30000, // 30 seconds - keep in sync with release list
    retry: false, // Don't retry on failure - repo might not be configured
  });
}

// Available chart versions for a release (newest-first), for the upgrade dialog's
// version picker. Empty when the source can't be resolved — the dialog then falls
// back to the latest version from upgrade-info.
export function useHelmReleaseVersions(
  namespace: string,
  name: string,
  enabled = true,
) {
  return useQuery<string[]>({
    queryKey: ["helm-release-versions", namespace, name],
    queryFn: () => fetchJSON(`/helm/releases/${namespace}/${name}/versions`),
    enabled: Boolean(namespace && name && enabled),
    staleTime: 30000,
    retry: false,
  });
}

// Batch check for upgrade availability (for list view)
export function useHelmBatchUpgradeInfo(
  namespaces: string[] = [],
  enabled = true,
) {
  const params = helmNamespaceParams(namespaces);
  return useQuery<BatchUpgradeInfo>({
    queryKey: ["helm-batch-upgrade-info", namespaces],
    queryFn: () => fetchJSON(`/helm/upgrade-check${params}`),
    enabled,
    staleTime: 30000, // 30 seconds - keep in sync with release list
    retry: false,
  });
}

// ============================================================================
// Helm Actions (mutations)
// ============================================================================

// Rollback a release to a previous revision
export function useHelmRollback() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      namespace,
      name,
      revision,
    }: {
      namespace: string;
      name: string;
      revision: number;
    }) => {
      const response = await apiFetch(
        `${getApiBase()}/helm/releases/${namespace}/${name}/rollback?revision=${revision}`,
        {
          method: "POST",
        },
      );
      if (!response.ok) {
        const error = await readErrorBody(response);
        throw new Error(error.error || `HTTP ${response.status}`);
      }
      return response.json();
    },
    meta: {
      errorMessage: "Rollback failed",
      successMessage: "Release rolled back",
    },
    onSuccess: (_, variables) => {
      queryClient.invalidateQueries({ queryKey: ["helm-releases"] });
      queryClient.invalidateQueries({
        queryKey: ["helm-release", variables.namespace, variables.name],
      });
    },
  });
}

// Radar's answer to an uninstall was lost, so it may still be running.
export class UninstallUnconfirmedError extends Error {
  constructor(reason: string) {
    super(`Radar's answer didn't arrive (${reason}). The uninstall may still be running, so check the release before trying again.`);
  }
}

export function uninstallErrorTitle(error: Error): string {
  return error instanceof UninstallUnconfirmedError ? "Uninstall not confirmed" : "Uninstall failed";
}

// Uninstall a release
export function useHelmUninstall() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      namespace,
      name,
    }: {
      namespace: string;
      name: string;
      isErrorShownInline: () => boolean;
    }) => {
      const unconfirmed = (error: Error) => {
        throw new UninstallUnconfirmedError(error.message);
      };
      const response = await apiFetch(
        `${getApiBase()}/helm/releases/${namespace}/${name}`,
        {
          method: "DELETE",
        },
      ).catch(unconfirmed);
      if (!response.ok) {
        // Radar's own errors are JSON with the reason as text.
        const fromRadar = await response.clone().json().then((body) => typeof body?.error === "string", () => false);
        const error = await readErrorBody(response);
        const reason = typeof error.error === "string" && error.error ? error.error : `HTTP ${response.status}`;
        // From a gateway that lost Radar, maybe after it passed the request on.
        if (!error.error_code && ([408, 502, 504].includes(response.status) || (response.status === 503 && !fromRadar))) {
          throw new UninstallUnconfirmedError(reason);
        }
        throw new Error(reason);
      }
      return response.json().catch(unconfirmed);
    },
    meta: {
      successMessage: "Release uninstalled",
    },
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ["helm-releases"] });
      queryClient.invalidateQueries({ queryKey: ["helm-batch-upgrade-info"] });
    },
    onError: (error, { namespace, name, isErrorShownInline }) => {
      // A failed uninstall can still have deleted resources and changed the
      // release's status.
      queryClient.invalidateQueries({
        queryKey: ["helm-release", namespace, name],
      });
      // The toast can appear over another release, so it names this one.
      if (!isErrorShownInline()) {
        showApiError(uninstallErrorTitle(error), `${namespace}/${name}: ${error.message}`);
      }
    },
  });
}

export class HelmSourceSelectionError extends Error {}

interface HelmFailedDeletion {
  kind: string;
  namespace?: string;
  name: string;
  error: string;
}

// An upgrade or rollback can succeed without deleting everything it dropped.
// Nothing later removes or lists those resources, so the notice stays until
// dismissed.
function showFailedDeletions(release: string, failed: HelmFailedDeletion[]) {
  const one = failed.length === 1;
  showApiNotice(
    `Helm couldn't delete ${one ? "1 resource" : `${failed.length} resources`}`,
    [
      `${release} is updated and no longer includes:`,
      "",
      ...failed.map((f) => `${f.kind} ${f.namespace ? `${f.namespace}/` : ""}${f.name}: ${f.error}`),
      "",
      one
        ? "Helm won't try again, even on uninstall. If it's still there and nothing needs it, delete it or ask someone who can."
        : "Helm won't try again, even on uninstall. If they're still there and nothing needs them, delete them or ask someone who can.",
    ].join("\n"),
    "warning",
    { duration: 0 },
  );
}

// Stream SSE progress events from a Helm operation endpoint.
// Resolves on 'complete', rejects on 'error'. Returns the complete event data for install (which includes release).
function streamHelmProgress(
  url: string,
  options: RequestInit,
  release: string,
  onProgress: (event: InstallProgressEvent) => void,
  failureLabel: string,
): Promise<InstallProgressEvent> {
  return new Promise((resolve, reject) => {
    // apiFetch adds the auth headers and the tab's connection.
    apiFetch(url, options)
      .then(async (response) => {
        if (!response.ok) {
          const error = await readErrorBody(response);
          reject(new Error(error.error || `HTTP ${response.status}`));
          return;
        }

        const reader = response.body?.getReader();
        if (!reader) {
          reject(new Error("No response body"));
          return;
        }

        const decoder = new TextDecoder();
        let buffer = "";

        while (true) {
          const { done, value } = await reader.read();
          if (done) break;

          buffer += decoder.decode(value, { stream: true });

          const lines = buffer.split("\n");
          buffer = lines.pop() || "";

          for (const line of lines) {
            if (line.startsWith("data: ")) {
              try {
                const data = JSON.parse(line.slice(6)) as InstallProgressEvent;
                onProgress(data);

                if (data.type === "complete") {
                  if (data.failedDeletions) showFailedDeletions(release, data.failedDeletions);
                  resolve(data);
                  return;
                } else if (data.type === "error") {
                  reject(data.errorCode === 'chart_source_changed' || data.errorCode === 'chart_source_required' ? new HelmSourceSelectionError(data.message || failureLabel) : new Error(data.message || failureLabel));
                  return;
                }
              } catch (err) {
                reject(
                  err instanceof Error
                    ? err
                    : new Error(`${failureLabel}: invalid progress event`),
                );
                return;
              }
            }
          }
        }

        reject(new Error(`${failureLabel}: stream ended before completion`));
      })
      .catch(reject);
  });
}

// When `values` is provided, the upgrade applies exactly those edited values
// instead of carrying the release's prior values over blindly.
export function upgradeWithProgress(
  queryClient: QueryClient,
  namespace: string,
  name: string,
  version: string,
  repositoryName: string | undefined,
  onProgress: (event: InstallProgressEvent) => void,
  values?: Record<string, unknown>,
  sourceUpgrade?: SourceUpgradeSelection,
): Promise<void> {
  const params = new URLSearchParams({ version });
  if (repositoryName) params.set("repository", repositoryName);
  const options: RequestInit = values || sourceUpgrade
    ? {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ values, sourceUpgrade }),
      }
    : { method: "POST" };
  return streamHelmProgress(
    `${getApiBase()}/helm/releases/${namespace}/${name}/${sourceUpgrade ? "source/upgrade-stream" : "upgrade-stream"}?${params.toString()}`,
    options,
    onCurrentCluster(queryClient, `${namespace}/${name}`),
    onProgress,
    "Upgrade failed",
  ).then(() => {});
}

// Rollback a release with progress streaming via SSE
export function rollbackWithProgress(
  queryClient: QueryClient,
  namespace: string,
  name: string,
  revision: number,
  onProgress: (event: InstallProgressEvent) => void,
): Promise<void> {
  return streamHelmProgress(
    `${getApiBase()}/helm/releases/${namespace}/${name}/rollback-stream?revision=${revision}`,
    { method: "POST" },
    onCurrentCluster(queryClient, `${namespace}/${name}`),
    onProgress,
    "Rollback failed",
  ).then(() => {});
}

// When `version` is supplied, preview renders against that target chart version
// instead of the release's current chart.
export function useHelmPreviewValues() {
  return useMutation<
    ValuesPreviewResponse,
    Error,
    {
      namespace: string;
      name: string;
      values: Record<string, unknown>;
      version?: string;
      repository?: string;
 sourceUpgrade?: SourceUpgradeSelection;
    }
  >({
    mutationFn: async ({ namespace, name, values, version, repository, sourceUpgrade }) => {
      const response = await apiFetch(
        `${getApiBase()}/helm/releases/${namespace}/${name}/${sourceUpgrade ? "source/preview" : "values/preview"}`,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ values, version, repository, sourceUpgrade }),
        },
      );
      if (!response.ok) {
        const error = await readErrorBody(response);
        throw error.errorCode === 'chart_source_changed' || error.errorCode === 'chart_source_required' ? new HelmSourceSelectionError(error.error || 'Source changed; select it again') : new Error(error.error || `HTTP ${response.status}`);
      }
      return response.json();
    },
  });
}

// Apply new values to a release
export function useHelmApplyValues() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      namespace,
      name,
      values,
    }: {
      namespace: string;
      name: string;
      values: Record<string, unknown>;
    }) => {
      const release = onCurrentCluster(queryClient, `${namespace}/${name}`);
      const response = await apiFetch(
        `${getApiBase()}/helm/releases/${namespace}/${name}/values`,
        {
          method: "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ values }),
        },
      );
      if (!response.ok) {
        const error = await readErrorBody(response);
        throw new Error(error.error || `HTTP ${response.status}`);
      }
      return { ...(await response.json()), release };
    },
    meta: {
      errorMessage: "Failed to apply values",
    },
    onSuccess: (data: { release: string; failedDeletions?: HelmFailedDeletion[] }, variables) => {
      if (data.failedDeletions) {
        showFailedDeletions(data.release, data.failedDeletions);
      } else {
        showApiSuccess("Values applied");
      }
      queryClient.invalidateQueries({ queryKey: ["helm-releases"] });
      queryClient.invalidateQueries({
        queryKey: ["helm-release", variables.namespace, variables.name],
      });
      queryClient.invalidateQueries({
        queryKey: ["helm-values", variables.namespace, variables.name],
      });
    },
  });
}

// ============================================================================
// Chart Browser API hooks
// ============================================================================

// List configured Helm repositories
export function useHelmRepositories() {
  return useQuery<HelmRepository[]>({
    queryKey: ["helm-repositories"],
    queryFn: () => fetchJSON("/helm/repositories"),
  });
}

// Shared mutation fn + cache invalidation for the helm-repo
// update endpoint. Hoisted so useUpdateRepository and
// useUpdateRepositorySilent can't drift on URL, error parsing, or
// invalidation keys — only the toast meta differs.
async function updateRepositoryFn(repoName: string): Promise<unknown> {
  const response = await apiFetch(
    `${getApiBase()}/helm/repositories/${repoName}/update`,
    {
      method: "POST",
    },
  );
  if (!response.ok) {
    const error = await readErrorBody(response);
    throw new Error(error.error || `HTTP ${response.status}`);
  }
  return response.json();
}

function invalidateHelmAfterRepoUpdate(
  queryClient: ReturnType<typeof useQueryClient>,
) {
  queryClient.invalidateQueries({ queryKey: ["helm-repositories"] });
  queryClient.invalidateQueries({ queryKey: ["helm-charts"] });
}

// Update a repository index
export function useUpdateRepository() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: updateRepositoryFn,
    meta: {
      errorMessage: "Failed to update repository",
      successMessage: "Repository updated",
    },
    onSuccess: () => invalidateHelmAfterRepoUpdate(queryClient),
  });
}

// Same endpoint as useUpdateRepository but without meta — the
// caller surfaces ONE aggregate toast for the whole batch, so the
// global MutationCache must NOT fire a per-call toast (otherwise
// N failures = N identical "Failed to update repository" toasts
// with no repo name).
export function useUpdateRepositorySilent() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: updateRepositoryFn,
    onSuccess: () => invalidateHelmAfterRepoUpdate(queryClient),
  });
}

// Registered OCI chart sources (the OCI analog of `helm repo add`). Used to
// track upgrades for the user's own OCI-published charts.
export function useHelmOCISources() {
  return useQuery<string[]>({
    queryKey: ["helm-oci-sources"],
    queryFn: () => fetchJSON("/helm/oci-sources"),
  });
}

export function useHelmSourceStatus(namespace: string, releaseName: string, enabled = true) {
  return useQuery<ChartSourceStatus>({
    queryKey: ["helm-source-status", namespace, releaseName],
    queryFn: () => fetchJSON(`/helm/releases/${encodeURIComponent(namespace)}/${encodeURIComponent(releaseName)}/source`),
    enabled: enabled && Boolean(namespace && releaseName),
  });
}

export function useHelmSourceVersions(namespace: string, releaseName: string, selection: SourceUpgradeSelection | null, enabled: boolean) {
 const { support, gatedKey, guard } = useRadarFeature('helmSourceIdentity')
 return useQuery<string[]>({
  queryKey: ['helm-source-versions', namespace, releaseName, selection, gatedKey],
  enabled: enabled && selection !== null && support === 'supported',
  queryFn: () => guard(() => {
   if (!selection) throw new Error('Select a chart source')
   const params = new URLSearchParams({type: selection.source.type, reference: selection.source.reference})
   if (selection.source.url) params.set('url', selection.source.url)
   return fetchJSON(`/helm/releases/${encodeURIComponent(namespace)}/${encodeURIComponent(releaseName)}/source/versions?${params}`)
  }),
 })
}

async function mutateHelmSource(namespace: string, releaseName: string, source: ChartSourceCandidate): Promise<void> {
  const response = await apiFetch(apiUrl(`/helm/releases/${encodeURIComponent(namespace)}/${encodeURIComponent(releaseName)}/source`), {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(source),
  });
  if (!response.ok) {
    const error = await response.json().catch(() => ({ error: "Unknown error" }));
    throw new Error(error.error || `HTTP ${response.status}`);
  }
}

export function useSetHelmSource(namespace: string, releaseName: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (source: ChartSourceCandidate) => mutateHelmSource(namespace, releaseName, source),
    meta: { errorMessage: "Failed to associate chart source", successMessage: "Chart source associated" },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ["helm-source-status", namespace, releaseName] });
 queryClient.invalidateQueries({ queryKey: ["helm-source-versions", namespace, releaseName] });
      queryClient.invalidateQueries({ queryKey: ["helm-upgrade-info"] });
      queryClient.invalidateQueries({ queryKey: ["helm-release-versions"] });
      queryClient.invalidateQueries({ queryKey: ["helm-batch-upgrade-info"] });
    },
  });
}

interface AddHelmRepositoryRequest {
  name: string
  url: string
  namespace?: string
  releaseName?: string
}

export function useAddHelmRepository() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (request: AddHelmRepositoryRequest): Promise<{ status: string; name: string }> => {
      const response = await apiFetch(apiUrl('/helm/repositories'), {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(request),
      });
      if (!response.ok) {
        const error = await response.json().catch(() => ({ error: "Unknown error" }));
        throw new Error(error.error || `HTTP ${response.status}`);
      }
      return response.json();
    },
    meta: { errorMessage: "Failed to add Helm repository", successMessage: "Helm repository added" },
    // Also on error: the repository can be saved before associating it fails.
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: ["helm-repositories"] });
      queryClient.invalidateQueries({ queryKey: ["helm-source-status"] });
      queryClient.invalidateQueries({ queryKey: ["helm-upgrade-info"] });
      queryClient.invalidateQueries({ queryKey: ["helm-release-versions"] });
      queryClient.invalidateQueries({ queryKey: ["helm-batch-upgrade-info"] });
    },
  });
}

async function mutateOCISource(
  method: "POST" | "DELETE",
  source: string,
): Promise<string[]> {
  const response = await apiFetch(apiUrl('/helm/oci-sources'), {
    method,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ source }),
  });
  if (!response.ok) {
    const error = await readErrorBody(response);
    throw new Error(error.error || `HTTP ${response.status}`);
  }
  return response.json();
}

// Invalidate source inventory/status and upgrade info so an open source dialog
// and upgrade checks immediately reflect source additions or removals.
export function invalidateHelmAfterSourceChange(
  queryClient: ReturnType<typeof useQueryClient>,
) {
  return Promise.all([
    queryClient.invalidateQueries({ queryKey: ["helm-oci-sources"] }),
    queryClient.invalidateQueries({ queryKey: ["helm-source-status"] }),
    queryClient.invalidateQueries({ queryKey: ["helm-upgrade-info"] }),
    queryClient.invalidateQueries({ queryKey: ["helm-release-versions"] }),
    queryClient.invalidateQueries({ queryKey: ["helm-batch-upgrade-info"] }),
  ])
}

export function useAddOCISource() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (source: string) => mutateOCISource("POST", source),
    meta: {
      errorMessage: "Failed to add chart source",
      successMessage: "Chart source added",
    },
    onSuccess: () => invalidateHelmAfterSourceChange(queryClient),
  });
}

export function useRemoveOCISource() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (source: string) => mutateOCISource("DELETE", source),
    meta: {
      errorMessage: "Failed to remove chart source",
      successMessage: "Chart source removed",
    },
    onSuccess: () => invalidateHelmAfterSourceChange(queryClient),
  });
}

// Search charts across all repositories
export function useSearchCharts(
  query: string,
  allVersions = false,
  enabled = true,
) {
  return useQuery<ChartSearchResult>({
    queryKey: ["helm-charts", query, allVersions],
    queryFn: () => {
      const params = new URLSearchParams();
      if (query) params.set("query", query);
      if (allVersions) params.set("allVersions", "true");
      return fetchJSON(`/helm/charts?${params.toString()}`);
    },
    enabled,
  });
}

// Get chart detail
export function useChartDetail(
  repo: string,
  chart: string,
  version?: string,
  enabled = true,
) {
  return useQuery<ChartDetail>({
    queryKey: ["helm-chart-detail", repo, chart, version],
    queryFn: () => {
      const path = version
        ? `/helm/charts/${repo}/${chart}/${version}`
        : `/helm/charts/${repo}/${chart}`;
      return fetchJSON(path);
    },
    enabled: enabled && Boolean(repo && chart),
  });
}

// Install a new chart (non-streaming)
export function useInstallChart() {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (req: InstallChartRequest) => {
      const response = await apiFetch(`${getApiBase()}/helm/releases`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(req),
      });
      if (!response.ok) {
        const error = await readErrorBody(response);
        throw new Error(error.error || `HTTP ${response.status}`);
      }
      return response.json() as Promise<HelmRelease>;
    },
    meta: {
      errorMessage: "Installation failed",
      successMessage: "Chart installed",
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ["helm-releases"] });
    },
  });
}

// Install progress event types
export interface InstallProgressEvent {
  errorCode?: string;
  type: "progress" | "complete" | "error";
  phase?: string;
  message?: string;
  detail?: string;
  release?: HelmRelease;
  failedDeletions?: HelmFailedDeletion[];
}

// Install a chart with progress streaming via SSE
export function installChartWithProgress(
  queryClient: QueryClient,
  req: InstallChartRequest,
  onProgress: (event: InstallProgressEvent) => void,
): Promise<HelmRelease> {
  return streamHelmProgress(
    `${getApiBase()}/helm/releases/install-stream`,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(req),
    },
    onCurrentCluster(queryClient, `${req.namespace}/${req.releaseName}`),
    onProgress,
    "Install failed",
  ).then((event) => event.release as HelmRelease);
}

// ============================================================================
// ArtifactHub API hooks
// ============================================================================

// Sort options for ArtifactHub search
export type ArtifactHubSortOption = "relevance" | "stars" | "last_updated";

// Search charts on ArtifactHub
export function useArtifactHubSearch(
  query: string,
  options?: {
    offset?: number;
    limit?: number;
    official?: boolean;
    verified?: boolean;
    sort?: ArtifactHubSortOption;
  },
  enabled = true,
) {
  const params = new URLSearchParams();
  if (query) params.set("query", query);
  if (options?.offset) params.set("offset", String(options.offset));
  if (options?.limit) params.set("limit", String(options.limit));
  if (options?.official) params.set("official", "true");
  if (options?.verified) params.set("verified", "true");
  if (options?.sort && options.sort !== "relevance")
    params.set("sort", options.sort);

  return useQuery<ArtifactHubSearchResult>({
    queryKey: [
      "artifacthub-search",
      query,
      options?.offset,
      options?.limit,
      options?.official,
      options?.verified,
      options?.sort,
    ],
    queryFn: () => fetchJSON(`/helm/artifacthub/search?${params.toString()}`),
    enabled: enabled && query.length > 0,
    staleTime: 60000, // 1 minute
  });
}

// Get chart detail from ArtifactHub
export function useArtifactHubChart(
  repoName: string,
  chartName: string,
  version?: string,
  enabled = true,
) {
  const path = version
    ? `/helm/artifacthub/charts/${repoName}/${chartName}/${version}`
    : `/helm/artifacthub/charts/${repoName}/${chartName}`;

  return useQuery<ArtifactHubChartDetail>({
    queryKey: ["artifacthub-chart", repoName, chartName, version],
    queryFn: () => fetchJSON(path),
    enabled: enabled && Boolean(repoName && chartName),
    staleTime: 60000,
  });
}

// ============================================================================
// GitOps Mutation Factory
// ============================================================================

type GitOpsConnection = { apiBase: string; connectionId?: string };
type GitOpsTargetVars = ArgoAppVars & { kind?: string; expectedConnection?: GitOpsConnection };

function gitOpsRequestTarget(queryClient: QueryClient, { namespace, name, kind }: GitOpsTargetVars): string {
  return onCurrentCluster(queryClient, `${kind ? pluralToKind(kind) : "Application"} ${namespace}/${name}`);
}

const GITOPS_PERMISSION_MAX_AGE = 120_000;

type CachedGitOpsActionCapabilities = GitOpsActionCapabilities & {
  confirmedAt: Record<string, number>;
};

export function useGitOpsActionCapabilities(kind: string, group: string | undefined, namespace: string, name: string, enabled = true) {
  const active = isGitOpsActionTarget(kind, group);
  const queryClient = useQueryClient();
  const { support, guard, gatedKey } = useRadarFeature("gitopsActionCapabilities");
  const apiBase = getApiBase();
  const connection = useCurrentConnectionId(apiBase);
  const queryKey = ["gitops-action-capabilities", apiBase, connection, kind, group, namespace, name, ...gatedKey];
  const [, setExpiryTime] = useState(0);
  const query = useQuery<CachedGitOpsActionCapabilities>({
    queryKey,
    queryFn: ({ signal }) => guard(async () => {
      const next = await fetchJSON<GitOpsActionCapabilities>(`/gitops/capabilities/${encodeURIComponent(kind)}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}`, signal);
      const previous = queryClient.getQueryData<CachedGitOpsActionCapabilities>(queryKey);
      const now = Date.now();
      const confirmedAt: Record<string, number> = {};
      for (const [action, capability] of Object.entries(next.actions)) {
        if (capability.allowed !== undefined || capability.unsupported) {
          confirmedAt[action] = now;
        } else if (!capability.unsupported && previous?.confirmedAt[action] !== undefined && now - previous.confirmedAt[action] < GITOPS_PERMISSION_MAX_AGE) {
          next.actions[action] = previous.actions[action];
          confirmedAt[action] = previous.confirmedAt[action];
        }
      }
      return { ...next, confirmedAt };
    }),
    enabled: enabled && active && Boolean(namespace && name) && support !== 'unsupported',
    staleTime: 15_000,
    refetchInterval: query => enabled && active && !isRadarFeatureUnsupported(query.state.error, 'gitopsActionCapabilities') ? 30_000 : false,
  });
  const now = Date.now();
  const expiries = Object.values(query.data?.confirmedAt ?? {}).map(time => time + GITOPS_PERMISSION_MAX_AGE).filter(time => time > now);
  const nextExpiry = expiries.length ? Math.min(...expiries) : undefined;
  useEffect(() => {
    if (nextExpiry === undefined) return;
    const timer = setTimeout(() => setExpiryTime(Date.now()), Math.max(0, nextExpiry - Date.now()));
    return () => clearTimeout(timer);
  }, [nextExpiry]);
  const data: GitOpsActionCapabilities | undefined = query.data && {
    actions: Object.fromEntries(Object.entries(query.data.actions).map(([action, capability]) => [action,
      (capability.allowed !== undefined || capability.unsupported) && now - query.data!.confirmedAt[action] >= GITOPS_PERMISSION_MAX_AGE
        ? { reason: "Couldn't check your permissions — retrying" }
        : capability,
    ])),
  };
  const featureUnsupported = isRadarFeatureUnsupported(query.error, 'gitopsActionCapabilities');
  const permissions = active ? gitOpsActionPermissions(support, data, featureUnsupported) : undefined;
  const permissionCheckUnavailable = active && support !== 'unsupported' && !featureUnsupported && (
    (!data && query.isError) || Object.values(permissions ?? {}).some(capability => capability.allowed === undefined && !capability.unsupported && !!capability.reason)
  );
  return {
    ...query,
    data,
    permissions,
    permissionCheckUnavailable,
    disabledReasons: active ? gitOpsDisabledReasons(support, data, featureUnsupported, queryClient.getQueryData<Capabilities>(["capabilities"])?.impersonation) : {},
  };
}

interface GitOpsMutationConfig<TVariables, TContext = undefined> {
  getPath: (variables: TVariables) => string;
  // Called by the hook on every render (so it may call hooks); its value is
  // passed to getBody.
  useRequestContext?: () => TContext;
  getBody?: (variables: TVariables, context: TContext) => unknown;
  errorMessage: string;
  isErrorShownInline?: (variables: TVariables) => boolean;
  successMessage?: string;
  getSuccessMessage?: (data: GitOpsOperationResponse, variables: TVariables) => string;
  getInvalidateKeys: (variables: TVariables) => (string | undefined)[][];
}

/**
 * Factory function for creating GitOps mutation hooks with consistent patterns.
 * Handles fetch, error handling, meta messages, and query invalidation.
 */
function createGitOpsMutation<TVariables extends GitOpsTargetVars, TContext = undefined>(
  config: GitOpsMutationConfig<TVariables, TContext>,
) {
  return function useGitOpsMutation(options?: { reportErrors?: boolean }) {
    const queryClient = useQueryClient();
    const requestContext = config.useRequestContext?.() as TContext;
    return useMutation<GitOpsOperationResponse, GitOpsActionError, TVariables>({
      mutationFn: async (
        variables: TVariables,
      ): Promise<GitOpsOperationResponse> => {
        const target = gitOpsRequestTarget(queryClient, variables);
        try {
          const expected = variables.expectedConnection;
          if (expected && (getApiBase() !== expected.apiBase || connectionHeaderValue(expected.apiBase) !== expected.connectionId)) {
            throw new Error("The cluster connection changed before syncing. Return to the original cluster to retry.");
          }
          const response = await apiFetch(
            apiUrl(config.getPath(variables)),
            {
              method: "POST",
              headers: config.getBody
                ? { "Content-Type": "application/json" }
                : undefined,
              body: config.getBody
                ? JSON.stringify(config.getBody(variables, requestContext))
                : undefined,
            },
          );
          if (!response.ok) {
            const error = await readErrorBody(response);
            throw new GitOpsActionError(error, response.status, target);
          }
          return await response.json() as GitOpsOperationResponse;
        } catch (error) {
          if (error instanceof Error && config.isErrorShownInline?.(variables)) markShownInline(error);
          throw error;
        }
      },
      meta: {
        errorMessage: options?.reportErrors === false ? undefined : config.errorMessage,
        successMessage: config.successMessage,
      },
      onSuccess: (data, variables) => {
        if (config.getSuccessMessage)
          showApiSuccess(config.getSuccessMessage(data, variables));
        config
          .getInvalidateKeys(variables)
          .forEach((key) => queryClient.invalidateQueries({ queryKey: key }));
      },
    });
  };
}

// Common variable types
type FluxResourceVars = { kind: string; namespace: string; name: string };
// ArgoAppVars identifies the target Application. Used by mutations that don't
// take a body (terminate, suspend, resume, refresh).
type ArgoAppVars = { namespace: string; name: string };
// ArgoSyncVars extends ArgoAppVars with the sync request body fields. Only
// useArgoSync sends these — splitting the type prevents callers from passing
// resources/revision/prune to mutations that would silently drop them.
export type ArgoSyncVars = ArgoAppVars & {
  expectedConnection?: GitOpsConnection;
  isErrorShownInline?: () => boolean;
  resources?: Array<{
    group?: string;
    kind: string;
    namespace?: string;
    name: string;
  }>;
  revision?: string;
  prune?: boolean;
  dryRun?: boolean;
  force?: boolean;
  applyOnly?: boolean;
  // Free-form Argo SyncOption strings, e.g. "Replace=true",
  // "ServerSideApply=true", "PruneLast=true". Caller is responsible for
  // spelling. Omitted: the Application's own spec.syncPolicy.syncOptions.
  syncOptions?: string[];
  // The Application's spec.syncPolicy.syncOptions as the caller last read
  // them. Not a request field: sent as syncOptions only to a Radar that would
  // otherwise drop them (see argoSyncRequestBody).
  applicationSyncOptions?: string[];
};

export interface ArgoResourceValidationResult {
  outcome: "succeeded" | "failed" | "inconclusive";
  message: string;
  resource?: {
    group?: string;
    kind: string;
    namespace?: string;
    name: string;
    status?: string;
    message?: string;
  };
}

export function buildArgoResourceSyncVars(
  namespace: string,
  name: string,
  resource: GitOpsInsightRef,
  opts: ArgoSyncOpts,
  applicationSyncOptions?: string[],
): ArgoSyncVars {
  return {
    namespace,
    name,
    ...opts,
    applicationSyncOptions,
    resources: [
      {
        group: resource.group,
        kind: resource.kind,
        namespace: resource.namespace,
        name: resource.name,
      },
    ],
    revision: undefined,
    prune: false,
    applyOnly: false,
  };
}

// ArgoRollbackVars targets a specific Argo history entry by ID. Prune and
// DryRun mirror the sync flags so the rollback dialog can offer the same
// safety net.
type ArgoRollbackVars = ArgoAppVars & {
  id: number;
  prune?: boolean;
  dryRun?: boolean;
};

// Standard invalidation patterns
const fluxInvalidateKeys = (v: FluxResourceVars) => [
  ["resources", v.kind],
  ["resource", v.kind, v.namespace, v.name],
  ["gitops-tree", v.kind, v.namespace, v.name],
  ["gitops-insights", v.kind, v.namespace, v.name],
  // Suspend and resume change what the tab says Flux does about each edit.
  ["gitops-outside-changes", v.kind, v.namespace, v.name],
];
const argoInvalidateKeys = (v: ArgoAppVars) => [
  ["resources", "applications"],
  ["resource", "applications", v.namespace, v.name],
  ["gitops-tree", "applications", v.namespace, v.name],
  ["gitops-insights", "applications", v.namespace, v.name],
];

// ============================================================================
// FluxCD API hooks
// ============================================================================

export const useFluxReconcile = createGitOpsMutation<FluxResourceVars>({
  getPath: (v) => `/flux/${v.kind}/${v.namespace}/${v.name}/reconcile`,
  errorMessage: "Failed to trigger reconciliation",
  successMessage: "Reconciliation triggered",
  getInvalidateKeys: fluxInvalidateKeys,
});

export const useFluxSuspend = createGitOpsMutation<FluxResourceVars>({
  getPath: (v) => `/flux/${v.kind}/${v.namespace}/${v.name}/suspend`,
  errorMessage: "Failed to suspend resource",
  successMessage: "Resource suspended",
  getInvalidateKeys: fluxInvalidateKeys,
});

export const useFluxResume = createGitOpsMutation<FluxResourceVars>({
  getPath: (v) => `/flux/${v.kind}/${v.namespace}/${v.name}/resume`,
  errorMessage: "Failed to resume resource",
  successMessage: "Resource resumed",
  getInvalidateKeys: fluxInvalidateKeys,
});

export const useFluxSyncWithSource = createGitOpsMutation<FluxResourceVars>({
  getPath: (v) => `/flux/${v.kind}/${v.namespace}/${v.name}/sync-with-source`,
  errorMessage: "Failed to sync with source",
  // The server names what it reconciled, and says when a source was skipped.
  getSuccessMessage: (data) => data.message,
  getInvalidateKeys: (v) => [
    ...fluxInvalidateKeys(v),
    // Also invalidate source resources as they were reconciled too
    ["resources", "gitrepositories"],
    ["resources", "ocirepositories"],
    ["resources", "helmrepositories"],
    ["resources", "helmcharts"],
    ["resources", "buckets"],
  ],
});

// ============================================================================
// ArgoCD API hooks
// ============================================================================

// argoSyncRequestBody is the body POSTed to .../sync. A Radar that predates
// argoSyncInheritance prunes when prune is omitted and syncs with no options
// when syncOptions is omitted, so prune is always sent and, for such a Radar,
// the Application's options are sent in place of an omission.
export function argoSyncRequestBody(
  v: ArgoSyncVars,
  serverInheritsOptions: boolean,
) {
  return {
    resources: v.resources,
    revision: v.revision,
    prune: v.prune ?? false,
    dryRun: v.dryRun,
    force: v.force,
    applyOnly: v.applyOnly,
    syncOptions: argoSyncOptionsForRequest(
      v.syncOptions,
      v.applicationSyncOptions,
      serverInheritsOptions,
    ),
  };
}

function useArgoSyncInheritance(): boolean {
  return useRadarFeature("argoSyncInheritance").support === "supported";
}

export const useArgoSync = createGitOpsMutation<ArgoSyncVars, boolean>({
  getPath: (v) => `/argo/applications/${v.namespace}/${v.name}/sync`,
  useRequestContext: useArgoSyncInheritance,
  getBody: argoSyncRequestBody,
  errorMessage: "Failed to trigger sync",
  isErrorShownInline: (variables) => variables.isErrorShownInline?.() ?? false,
  getSuccessMessage: (_data, v) => (v.dryRun ? "Dry run started" : "Sync initiated"),
  getInvalidateKeys: argoInvalidateKeys,
});

export function useArgoResourceValidation() {
  const queryClient = useQueryClient();
  const serverInheritsOptions = useArgoSyncInheritance();
  return useMutation<ArgoResourceValidationResult, GitOpsActionError, ArgoSyncVars>({
    mutationFn: async (variables) => {
      const response = await apiFetch(
        apiUrl(`/argo/applications/${variables.namespace}/${variables.name}/validate-resource`),
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            resources: variables.resources,
            force: variables.force,
            syncOptions: argoSyncOptionsForRequest(
              variables.syncOptions,
              variables.applicationSyncOptions,
              serverInheritsOptions,
            ),
          }),
        },
      );
      if (!response.ok) {
        const error = await readErrorBody(response);
        throw new GitOpsActionError(error, response.status);
      }
      return response.json() as Promise<ArgoResourceValidationResult>;
    },
    onSettled: (_, __, variables) => {
      argoInvalidateKeys(variables).forEach((key) =>
        queryClient.invalidateQueries({ queryKey: key }),
      );
    },
  });
}

export const useArgoRollback = createGitOpsMutation<ArgoRollbackVars>({
  getPath: (v) => `/argo/applications/${v.namespace}/${v.name}/rollback`,
  getBody: (v) => ({ id: v.id, prune: v.prune, dryRun: v.dryRun }),
  errorMessage: "Failed to roll back application",
  getSuccessMessage: (_data, v) => (v.dryRun ? "Rollback preview started" : "Rollback initiated"),
  getInvalidateKeys: argoInvalidateKeys,
});

export const useArgoTerminate = createGitOpsMutation<ArgoAppVars>({
  getPath: (v) => `/argo/applications/${v.namespace}/${v.name}/terminate`,
  errorMessage: "Failed to terminate sync",
  getSuccessMessage: (data) => data.message,
  getInvalidateKeys: argoInvalidateKeys,
});

export const useArgoSuspend = createGitOpsMutation<ArgoAppVars>({
  getPath: (v) => `/argo/applications/${v.namespace}/${v.name}/suspend`,
  errorMessage: "Failed to suspend application",
  successMessage: "Application suspended",
  getInvalidateKeys: argoInvalidateKeys,
});

export const useArgoResume = createGitOpsMutation<ArgoAppVars>({
  getPath: (v) => `/argo/applications/${v.namespace}/${v.name}/resume`,
  errorMessage: "Failed to resume application",
  successMessage: "Application resumed",
  getInvalidateKeys: argoInvalidateKeys,
});

export const useArgoRefresh = createGitOpsMutation<ArgoAppVars & { hard?: boolean }>({
  getPath: ({ namespace, name, hard }) => `/argo/applications/${namespace}/${name}/refresh${hard ? "?type=hard" : ""}`,
  errorMessage: "Failed to refresh application",
  successMessage: "Application refreshed",
  getInvalidateKeys: argoInvalidateKeys,
});

// ============================================================================
// Context Switching API hooks
// ============================================================================

// List all available kubeconfig contexts
export function useContexts() {
  return useQuery<ContextInfo[]>({
    queryKey: ["contexts"],
    queryFn: () => fetchJSON("/contexts"),
    staleTime: 30000, // 30 seconds
  });
}

// Where a remote Argo Application or Flux object (spec.kubeConfig) deploys:
// the destination's host for display, and the kubeconfig contexts that reach it.
export function useGitOpsDestination(kind: string, namespace: string, name: string, enabled: boolean, group?: string) {
  const queryString = group ? `?group=${encodeURIComponent(group)}` : "";
  return useQuery<{ server: string; contexts: string[] }>({
    queryKey: ["gitops-destination", kind, namespace, name, group ?? ""],
    queryFn: () => fetchJSON(`/gitops/destination/${encodeURIComponent(kind)}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}${queryString}`),
    enabled,
    staleTime: 60000,
    retry: false,
  });
}

// Session counts for context switch confirmation
export interface SessionCounts {
  portForwards: number;
  execSessions: number;
  total: number;
}

// Fetch current session counts (port forwards + exec sessions)
export async function fetchSessionCounts(): Promise<SessionCounts> {
  return fetchJSON("/sessions");
}

// Switch to a different context
// A refused context switch. errorType is set when the server checked the new
// cluster before leaving the current one and it didn't answer; older Radar
// servers never send it.
export class SwitchContextError extends Error {
  constructor(
    message: string,
    readonly errorType?: string,
  ) {
    super(message);
    this.name = "SwitchContextError";
  }
}

export interface ContextProxyResult {
  context: string;
  proxyUrl?: string;
  /** The context is the active one; retry the connection to use the proxy. */
  current: boolean;
}

// Saves (or, with an empty proxyUrl, removes) the proxy Radar uses for a
// context. The server saves a proxy only after the cluster answered through it.
export function useSetContextProxy() {
  const queryClient = useQueryClient();
  return useMutation<ContextProxyResult, Error, { name: string; proxyUrl: string; acknowledgeInsecureTls?: boolean }>({
    mutationFn: async ({ name, proxyUrl, acknowledgeInsecureTls }) => {
      const resp = await apiFetch(`${getApiBase()}/contexts/${encodeURIComponent(name)}/proxy`, {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ proxyUrl, acknowledgeInsecureTls }),
      });
      if (!resp.ok) {
        const body = await readErrorBody(resp);
        // The body carries error_code: the form asks before an unverified cluster.
        throw new ApiError(body.error || `HTTP ${resp.status}`, resp.status, body as Record<string, unknown>);
      }
      return resp.json();
    },
    // No toasts: the form's save row reports the result, like the other Settings forms.
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ["contexts"] });
      queryClient.invalidateQueries({ queryKey: ["cluster-proxies-unused"] });
    },
  });
}

export interface UnusedClusterProxy {
  id: string;
  proxyUrl: string;
}

// Saved proxies that no kubeconfig context Radar sees now would use.
export function useUnusedClusterProxies() {
  return useQuery<UnusedClusterProxy[]>({
    queryKey: ["cluster-proxies-unused"],
    queryFn: () => fetchJSON("/cluster-proxies/unused"),
    staleTime: 30000,
  });
}

export function useRemoveUnusedClusterProxy() {
  const queryClient = useQueryClient();
  return useMutation<void, Error, string>({
    mutationFn: async (id) => {
      const resp = await apiFetch(`${getApiBase()}/cluster-proxies/unused/${encodeURIComponent(id)}`, { method: "DELETE" });
      if (!resp.ok) {
        const body = await readErrorBody(resp);
        throw new Error(body.error || `HTTP ${resp.status}`);
      }
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ["cluster-proxies-unused"] });
    },
  });
}

export function useSwitchContext() {
  const queryClient = useQueryClient();

  return useMutation<ContextSwitchOperation | null, Error, { name: string }>({
    mutationFn: async ({ name }) => {
      const base = getApiBase();
      const path = apiUrl(`/contexts/${encodeURIComponent(name)}?track=1`, base);
      const previous = queryClient.getQueryData<{ contextSwitch?: ContextSwitchOperation }>(["connection-status"]);
      try {
        // This deadline bounds the acknowledgement, not the accepted operation.
        const response = await apiFetch(path, { method: "POST", signal: AbortSignal.timeout(45_000) });
        if (!response.ok) {
          const error = await readErrorBody(response);
          throw new SwitchContextError(error.error || `HTTP ${response.status}`, typeof error.errorType === "string" ? error.errorType : undefined);
        }
        // Cloud-managed and older servers finish the switch before returning 200.
        return response.status === 202 ? await response.json() as ContextSwitchOperation : null;
      } catch (error) {
        if (error instanceof SwitchContextError) throw error;
        // Either the headers or the body can be lost after the server starts.
        const status = await apiFetch(apiUrl("/connection?contexts=0", base), { signal: AbortSignal.timeout(10_000) }).catch(() => undefined);
        if (status?.ok) {
          const { contextSwitch } = await status.json() as { contextSwitch?: ContextSwitchOperation };
          if (contextSwitch?.target === name && (switchInProgress(contextSwitch) || (previous && contextSwitch.id !== previous.contextSwitch?.id))) {
            return contextSwitch;
          }
        }
        if (error instanceof Error && error.name === "TimeoutError") {
          throw new Error("Radar did not acknowledge the switch. Check the connection status before trying again.", { cause: error });
        }
        throw error;
      }
    },
    onSuccess: async (operation) => {
      if (operation) {
        // A late acknowledgement of a switch this tab already showed the outcome
        // of carries an older snapshot; seeding it would reopen the overlay.
        if (switchFinished(operation.id)) return;
        followSwitch(operation.id);
        await queryClient.cancelQueries({ queryKey: ["connection-status"] });
        if (switchInProgress(operation)) {
          queryClient.setQueryData(["connection-status"], (existing: { contextSwitch?: ContextSwitchOperation } | undefined) =>
            existing ? { ...existing, contextSwitch: operation } : existing);
        }
        void queryClient.invalidateQueries({ queryKey: ["connection-status"] });
      } else {
        queryClient.removeQueries();
        void queryClient.invalidateQueries();
      }
    },
    onError: () => {
      // Invalidate contexts so the dropdown checkmark reflects the backend's
      // current context after a failed switch (backend has already switched
      // the in-memory context even though connectivity failed).
      queryClient.invalidateQueries({ queryKey: ["contexts"] });
    },
  });
}

// ============================================================================
// Active namespace switcher
// ============================================================================

export interface NamespaceScope {
  /**
   * This tab's pick. Outside --namespace-scope it is the tab's own (see
   * utils/namespacePick); the server's remembered pick only seeds it.
   */
  actives: string[];
  kubeconfigNamespace: string;
  /** Context the scope was read under. Absent from servers older than per-tab picks. */
  context?: string;
  /**
   * True when the server drops its own pick to `accessibleNamespaces` on this
   * read; a tab drops its pick under the same rule. Absent from servers older
   * than per-tab picks.
   */
  accessChecked?: boolean;
  /**
   * 'cluster-wide' — no per-user pick; user can list across namespaces.
   * 'namespace'    — per-user view filter pinned to one or more namespaces.
   * 'restricted'   — user can't list namespaces and isn't pinned to any.
   */
  mode: "cluster-wide" | "namespace" | "restricted";
  accessibleNamespaces: string[];
  /** Namespaces where Radar cannot list pods or deployments. */
  deniedNamespaces: string[];
  /** false when accessibleNamespaces is a best-effort short list (no list perm). */
  authoritative: boolean;
  /** false when clearing would leave no usable namespace fallback. */
  canClearNamespace: boolean;
  /** true when the backend informer cache is pinned to a namespace. */
  cacheScoped: boolean;
  cacheScopeNamespace?: string;
  /** true when this client may rebuild the local cache for another namespace. */
  namespaceRescope: boolean;
  /**
   * The server's namespace LIST failed for a reason other than RBAC (e.g. a
   * timeout right after a context switch), so accessibleNamespaces is only
   * its short fallback list. Absent from older servers.
   */
  listFailed?: boolean;
  /** Where Radar collects the kinds it keeps in only some namespaces; absent when none, or from an older Radar. */
  collection?: NamespaceCollection;
}

/**
 * A failed namespace list is retried rather than kept as the answer: 3s after
 * the first failure, doubling to 30s so a list that keeps failing doesn't add
 * load to an apiserver that is already struggling.
 */
export function namespaceScopeRefetchInterval(
  scope: Pick<NamespaceScope, "listFailed"> | undefined,
  consecutiveFailures: number,
): number | false {
  if (!scope?.listFailed) return false;
  return Math.min(3000 * 2 ** Math.max(0, consecutiveFailures - 1), 30000);
}

// Consecutive listFailed answers per apiBase, for the back-off above.
const namespaceListFailures = new Map<string, number>();

export function useNamespaceScope() {
  return useQuery<NamespaceScope>({
    queryKey: ["namespace-scope"],
    queryFn: async ({ signal }) => {
      const apiBase = getApiBase();
      const scope = await fetchJSON<NamespaceScope>("/cluster/namespace-scope", signal);
      namespaceListFailures.set(apiBase, scope.listFailed ? (namespaceListFailures.get(apiBase) ?? 0) + 1 : 0);
      return applyTabPick(scope, apiBase);
    },
    staleTime: 30000,
    refetchInterval: (query) =>
      namespaceScopeRefetchInterval(query.state.data, namespaceListFailures.get(getApiBase()) ?? 0),
  });
}

const NAMESPACE_SWITCH_TIMEOUT = 15000;
const NAMESPACE_RESCOPE_TIMEOUT = 120000;
const NAMESPACE_RECONCILE_TIMEOUT = 5000;

// After a switch times out on the client the server may still have applied
// it. Returns the server's scope when it holds exactly the requested pick, so
// a slow success is not reported as a failure.
export async function reconcileNamespaceSwitch(
  namespaces: string[],
): Promise<NamespaceScope | null> {
  const controller = new AbortController();
  const timeoutId = setTimeout(
    () => controller.abort(),
    NAMESPACE_RECONCILE_TIMEOUT,
  );
  try {
    const scope = await fetchJSON<NamespaceScope>(
      "/cluster/namespace-scope",
      controller.signal,
    );
    const want = [...new Set(namespaces)].sort().join(",");
    const got = [...new Set(scope.actives)].sort().join(",");
    return want === got ? scope : null;
  } catch {
    return null;
  } finally {
    clearTimeout(timeoutId);
  }
}

export function debugNamespaceLog(
  label: string,
  payload?: Record<string, unknown>,
) {
  if (typeof window === "undefined") return;
  const enabled = window.localStorage.getItem("radar:debug:namespaces");
  if (enabled !== "1" && enabled !== "true") return;
  console.log(`[namespace-debug] ${label}`, {
    t: Math.round(performance.now()),
    href: window.location.href,
    ...payload,
  });
}

/**
 * A cache-scoped switch rebuilds the watched inventory. View-filter switches
 * use namespace-specific query keys and do not invalidate the whole client.
 */
export async function refreshAfterNamespaceSwitch(
  queryClient: QueryClient,
  scope: Pick<NamespaceScope, "cacheScoped" | "actives">,
): Promise<void> {
  if (!scope.cacheScoped) return;
  const notScope = (query: { queryKey: readonly unknown[] }) =>
    query.queryKey[0] !== "namespace-scope";
  await queryClient.invalidateQueries({ predicate: notScope }, { cancelRefetch: false });
}

// Per apiBase, the last namespace switch this tab started, and the newest one
// whose answer it applied. Answers can arrive out of order: an older switch
// must not overwrite a newer one that already landed, but it still applies
// while the newer one is in flight, in case that one is refused.
const startedNamespaceSwitch = new Map<string, number>();
const appliedNamespaceSwitch = new Map<string, number>();

export interface NamespaceSwitchStart {
  seq: number;
  apiBase: string;
  context: string | undefined;
}

/** True while `start` is the newest namespace switch this tab has applied. */
export function isAppliedNamespaceSwitch(start: NamespaceSwitchStart | undefined): boolean {
  return !start || appliedNamespaceSwitch.get(start.apiBase) === start.seq;
}

/** Records `start` as applied unless a newer switch already landed. */
function claimNamespaceSwitch(start: NamespaceSwitchStart): boolean {
  if (start.seq < (appliedNamespaceSwitch.get(start.apiBase) ?? 0)) return false;
  appliedNamespaceSwitch.set(start.apiBase, start.seq);
  return true;
}

export function useSetActiveNamespace() {
  const queryClient = useQueryClient();
  return useMutation<NamespaceScope, Error, { namespaces: string[] }, NamespaceSwitchStart>({
    meta: {
      // Surface 403s (RBAC drift, denied bookmark) and network errors via the
      // global toast. Without this, App.tsx call sites that mutate without
      // their own onError (bookmark reconciliation, back-nav, topology
      // maximize/clear, command palette) silently revert when the scope
      // refetches and the mirror effect overwrites local state.
      errorMessage: "Failed to update namespace selection",
    },
    mutationFn: async ({ namespaces }) => {
      debugNamespaceLog("mutation:start", { namespaces });
      const controller = new AbortController();
      const currentScope = queryClient.getQueryData<NamespaceScope>([
        "namespace-scope",
      ]);
      // cacheScoped is a stable per-process property (the server's --namespace-scope
      // flag). If the scope query is missing/stale we can't yet tell a cheap
      // view-filter change from a cache-rebuilding rescope, so bias to the long
      // timeout — only a confirmed non-scoped session gets the fast switch timeout.
      // Aborting a real rebuild at the switch timeout surfaces a spurious failure while the server
      // keeps going.
      const isRescope = currentScope?.cacheScoped !== false;
      const timeoutMs = isRescope
        ? NAMESPACE_RESCOPE_TIMEOUT
        : NAMESPACE_SWITCH_TIMEOUT;
      const timeoutId = setTimeout(() => controller.abort(), timeoutMs);
      const startedAt = performance.now();
      try {
        const response = await apiFetch(`${getApiBase()}/cluster/namespace`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ namespaces }),
          signal: controller.signal,
        });
        clearTimeout(timeoutId);
        debugNamespaceLog("mutation:response", {
          namespaces,
          status: response.status,
          durationMs: Math.round(performance.now() - startedAt),
        });
        if (!response.ok) {
          const error = await readErrorBody(response);
          throw new Error(error.error || `HTTP ${response.status}`);
        }
        // Awaited so a body lost in transfer reaches the catch below.
        const scope: NamespaceScope = await response.json();
        return scope;
      } catch (error) {
        clearTimeout(timeoutId);
        debugNamespaceLog("mutation:error", {
          namespaces,
          durationMs: Math.round(performance.now() - startedAt),
          error: error instanceof Error ? error.message : String(error),
        });
        if (error instanceof Error && error.name === "AbortError") {
          // A rescope publishes its target before the rebuild finishes and can
          // still roll back, so only a view-filter pick is proven by the scope.
          const applied = isRescope ? null : await reconcileNamespaceSwitch(namespaces);
          if (applied) {
            debugNamespaceLog("mutation:timeout-but-applied", { namespaces });
            return applied;
          }
          throw new Error(
            isRescope
              ? "Namespace rescope timed out. The cluster may still be loading."
              : "Namespace switch timed out. The cluster may be unreachable.",
            { cause: error },
          );
        }
        // A network failure can hide a write the server already made; its
        // scope says whether the pick landed. A refused pick (HTTP error) did
        // not land.
        if (!isRescope && error instanceof TypeError) {
          const applied = await reconcileNamespaceSwitch(namespaces);
          if (applied) {
            debugNamespaceLog("mutation:network-error-but-applied", { namespaces });
            return applied;
          }
        }
        throw error;
      }
    },
    onMutate: () => {
      const apiBase = getApiBase();
      const seq = (startedNamespaceSwitch.get(apiBase) ?? 0) + 1;
      startedNamespaceSwitch.set(apiBase, seq);
      const context = queryClient.getQueryData<NamespaceScope>(["namespace-scope"])?.context;
      return { seq, apiBase, context };
    },
    onSuccess: (response, { namespaces }, start) => {
      let scope = response;
      if (ownsTabPick(response)) {
        // The response renders the server's stored pick after the write, which
        // another tab can change in between, and its context is read after the
        // write too. Record what this tab asked for, under the context it
        // asked in.
        const context = start.context ?? response.context;
        const cached = queryClient.getQueryData<NamespaceScope>(["namespace-scope"]);
        // A context switch landed meanwhile: the tab starts again from the
        // server's pick for the new context.
        if (getApiBase() !== start.apiBase || (cached && cached.context !== context) || response.context !== context) return;
        if (!claimNamespaceSwitch(start)) return;
        const picked = pruneTabPick(response, cleanPick(namespaces));
        writeTabPick(start.apiBase, context, picked);
        scope = withActives(response, picked);
      } else {
        claimNamespaceSwitch(start);
      }
      debugNamespaceLog("mutation:success-before-scope-cache-write", {
        actives: scope.actives,
        mode: scope.mode,
        accessibleCount: scope.accessibleNamespaces.length,
      });
      if (scope.cacheScoped) {
        queryClient.removeQueries({
          predicate: (query) => query.queryKey[0] !== "namespace-scope" && query.queryKey[0] !== "node-drain-activity",
        });
      }
      queryClient.setQueryData<NamespaceScope>(["namespace-scope"], scope);
      void refreshAfterNamespaceSwitch(queryClient, scope);
      debugNamespaceLog("mutation:success-after-scope-cache-write");
    },
    onError: () => {
      // A failed switch can leave the server's stored pick out of sync
      // with the cached scope (network timeout after the server wrote;
      // partial mutation). Refetch so the displayed picker matches what
      // the server actually persisted instead of what we assumed.
      debugNamespaceLog("mutation:on-error-invalidate-scope");
      queryClient.invalidateQueries({ queryKey: ["namespace-scope"] });
    },
  });
}

// ============================================================================
// Image Filesystem Inspection
// ============================================================================

import type { ImageFilesystem, ImageMetadata, WorkloadPodInfo } from "../types";

// Fetch image metadata (lightweight, checks if cached)
export function useImageMetadata(
  image: string,
  namespace: string,
  podName: string,
  pullSecrets: string[],
  enabled = true,
) {
  const params = new URLSearchParams();
  params.set("image", image);
  if (namespace) params.set("namespace", namespace);
  if (podName) params.set("pod", podName);
  if (pullSecrets.length > 0) params.set("pullSecrets", pullSecrets.join(","));

  return useQuery<ImageMetadata>({
    queryKey: [
      "image-metadata",
      image,
      namespace,
      podName,
      pullSecrets.join(","),
    ],
    queryFn: () => fetchJSON(`/images/metadata?${params.toString()}`),
    enabled: enabled && Boolean(image),
    staleTime: 60000, // 1 minute - metadata is lightweight
    retry: false,
  });
}

// Fetch full image filesystem (downloads layers if not cached)
export function useImageFilesystem(
  image: string,
  namespace: string,
  podName: string,
  pullSecrets: string[],
  enabled = true,
) {
  const params = new URLSearchParams();
  params.set("image", image);
  if (namespace) params.set("namespace", namespace);
  if (podName) params.set("pod", podName);
  if (pullSecrets.length > 0) params.set("pullSecrets", pullSecrets.join(","));

  const shouldFetch = enabled && Boolean(image);

  return useQuery<ImageFilesystem>({
    queryKey: [
      "image-filesystem",
      image,
      namespace,
      podName,
      pullSecrets.join(","),
    ],
    // Use skipToken to completely prevent the query from running when disabled
    queryFn: shouldFetch
      ? () => fetchJSON(`/images/inspect?${params.toString()}`)
      : skipToken,
    staleTime: 300000, // 5 minutes - image content doesn't change
    retry: false, // Don't retry on auth errors
  });
}

// ============================================================================
// Workload Logs (aggregated from all pods)
// ============================================================================

// Response from workload pods endpoint
export interface WorkloadPodsResponse {
  pods: WorkloadPodInfo[];
  total: number;
  truncated: boolean;
}

// Response from workload logs endpoint (non-streaming)
export interface WorkloadLogsResponse {
  pods: WorkloadPodInfo[];
  logs: {
    pod: string;
    container: string;
    timestamp: string;
    content: string;
  }[];
  emptyReason?: string;
  emptyMessage?: string;
  command?: string;
}

export interface WorkloadRun {
  group: string;
  kind: string;
  namespace: string;
  name: string;
  phase: string;
  deleting?: boolean;
  active: boolean;
  startedAt?: string;
  finishedAt?: string;
  scheduledAt?: string;
  trigger?: "manual" | "schedule" | string;
  message?: string;
  succeeded?: number;
  failed?: number;
  running?: number;
  desired?: number;
  parallelism?: number;
  progress?: string;
  template?: string;
  jobset?: JobSetMember;
  launcher?: {
    kind: string;
    namespace?: string;
    name: string;
    group?: string;
  };
  podTotal?: number;
  podSucceeded?: number;
  podFailed?: number;
  podRunning?: number;
  podPending?: number;
}

export interface JobSetMember {
  replicatedJob?: string;
  replicatedJobReplicas?: string;
  jobIndex?: string;
  globalReplicas?: string;
  globalIndex?: string;
  groupName?: string;
  groupReplicas?: string;
  groupIndex?: string;
  restartAttempt?: string;
  jobRestartAttempt?: string;
}

export interface WorkloadRunsResponse {
  collection: "runs" | "members";
  filteredTotal?: number;
  selected?: WorkloadRun;
  runs: WorkloadRun[];
  total: number;
  truncated: boolean;
}

// Fetch pods for a workload
export function useWorkloadPods(
  kind: string,
  namespace: string,
  name: string,
  options?: { limit?: number; refetchInterval?: number | false; ownerUID?: string; nodeType?: string; workerGroup?: string },
) {
  const limit = options?.limit;
  const params = new URLSearchParams();
  if (limit) params.set('limit', String(limit));
  for (const key of ['ownerUID', 'nodeType', 'workerGroup'] as const) {
    if (options?.[key]) params.set(key, options[key]);
  }
  const queryString = params.size ? `?${params}` : '';
  const ownerKey = options?.ownerUID ? [options.ownerUID, options.nodeType ?? '', options.workerGroup ?? ''] : [];
  return useQuery<WorkloadPodsResponse>({
    queryKey: ["workload-pods", kind, namespace, name, limit ?? 0, ...ownerKey],
    queryFn: () =>
      fetchJSON(`/workloads/${kind}/${namespace}/${name}/pods${queryString}`),
    enabled: Boolean(kind && namespace && name),
    staleTime: 10000, // 10 seconds - pods can change
    refetchInterval: (query) => workloadPodsRefetchInterval(query.state.error, options),
    retry: options?.ownerUID ? (count, error) => !isStableClientError(error) && count < 2 : undefined,
  });
}

// POST /api/workflowtemplates/{namespace}/{name}/submit
//
// Creates a Workflow that runs the template, as the caller. When the request
// fails without a definite answer (network error, timeout or 5xx), refreshes
// the template's run list so the user can check whether the run started.
export function useSubmitWorkflowTemplate() {
  const queryClient = useQueryClient();
  const { guard } = useRadarFeature("workflowTemplateSubmit");
  return useMutation({
    mutationFn: ({ namespace, name, runName, parameters }: WorkflowTemplateSubmission) =>
      guard(() =>
        fetchJSON<SubmittedWorkflow>(
          `/workflowtemplates/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/submit`,
          {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({
              ...(runName ? { name: runName } : {}),
              ...(Object.keys(parameters).length > 0 ? { parameters } : {}),
            }),
          },
        ),
      ),
    meta: { errorMessage: "Could not submit the workflow template" },
    onError: (error, variables) => {
      if (isAmbiguousSubmitError(error)) {
        void queryClient.invalidateQueries({
          queryKey: ["workload-runs", "workflowtemplates", variables.namespace, variables.name],
        });
      }
    },
    onSuccess: (run, variables) => {
      showApiSuccess("Workflow submitted", `${run.namespace}/${run.name}`);
      void queryClient.invalidateQueries({
        queryKey: ["workload-runs", "workflowtemplates", variables.namespace, variables.name],
      });
    },
  });
}

export function useWorkloadRuns(
  kind: string,
  namespace: string,
  name: string,
  enabled = true,
  options?: { refetchActive?: boolean; clusterScoped?: boolean; namespaces?: string[]; role?: string; search?: string; state?: string; selected?: string; ownerUID?: string },
) {
  const clusterScoped = options?.clusterScoped ?? false;
  const ns = clusterScoped ? "_" : namespace;
  // A cluster-scoped template's runs live in many namespaces; the view's
  // namespace selection narrows them, as it does every other list.
  const viewNamespaces = clusterScoped ? (options?.namespaces ?? []).join(",") : "";
  const params = new URLSearchParams();
  if (clusterScoped) params.set("clusterScoped", "true");
  if (viewNamespaces) params.set("namespaces", viewNamespaces);
  for (const key of ["role", "search", "state", "selected"] as const) { if (options?.[key]) params.set(key, options[key]); }
  const queryString = params.toString();

  return useQuery<WorkloadRunsResponse>({
    queryKey: ["workload-runs", kind, namespace, name, clusterScoped, viewNamespaces, options?.role ?? '', options?.search ?? '', options?.state ?? '', options?.selected ?? '', options?.ownerUID ?? ''],
    placeholderData: (previous, query) => {
      if (previous?.collection !== 'members') return undefined
      const identity = ["workload-runs", kind, namespace, name, clusterScoped, viewNamespaces, options?.role ?? '', options?.search ?? '', options?.state ?? '']
      return identity.every((value, index) => query?.queryKey[index] === value) && query?.queryKey[10] === (options?.ownerUID ?? '') ? previous : undefined
    },
    queryFn: () =>
      fetchJSON(
        `/workloads/${kind}/${ns}/${name}/runs${queryString ? `?${queryString}` : ""}`,
      ),
    enabled: enabled && Boolean(kind && name && (namespace || clusterScoped)),
    staleTime: 10000,
    refetchInterval: options?.refetchActive
      ? (query) =>
          query.state.data?.selected?.active ||
          query.state.data?.selected?.phase === 'Scheduling blocked' ||
          query.state.data?.runs?.some((run) => run.active || run.phase === 'Scheduling blocked')
            ? 5000
            : 30000
      : false,
  });
}

export function useKueueAdmission(namespace: string, name: string, uid: string | undefined, options?: { isJob?: boolean; isRayJob?: boolean; hinted?: boolean; terminal?: boolean }) {
  const group = options?.isRayJob ? 'ray.io' : options?.isJob ? 'batch' : 'jobset.x-k8s.io'
  const kind = options?.isRayJob ? 'rayjobs' : options?.isJob ? 'jobs' : 'jobsets'
  return useQuery<KueueAdmissionResponse>({
    queryKey: ['kueue-admission', group, kind, namespace, name, uid],
    queryFn: () => fetchJSON(`/kueue/admission/${kind}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}?group=${group}`),
    enabled: Boolean(namespace && name && uid),
    staleTime: 5000,
    refetchInterval: (query) => {
      if (query.state.error instanceof ApiError && query.state.error.status < 500) return false
      if (query.state.data?.uid === uid && query.state.data?.installed === false) return false
      if ((options?.isJob || options?.isRayJob) && (options.terminal || (!options.hinted && !query.state.data?.workloads.length))) return 30000
      return 5000
    },
    retry: (count, error) => !(error instanceof ApiError && error.status < 500) && count < 2,
  })
}

// Kueue's reported position for one pending Workload. Polls only while the
// answer can change by itself: a refusal, an absent API or an unsupported
// version gives the same answer until someone changes access or the cluster.
const kueuePositionPolledStatuses = new Set(['listed', 'not_listed', 'limit_reached', 'queue_unknown'])

export function kueuePositionRefetchInterval({ data, error }: { data?: KueuePositionResponse; error?: unknown }): number | false {
  if (error && !shouldRetryRadarQuery(0, error)) return false
  if (!data?.eligible || !data.position) return 30000
  const { status, code } = data.position
  return kueuePositionPolledStatuses.has(status) || (status === 'unavailable' && readActionFor(code) === 'retry') ? 30000 : false
}

/** UID and queueName invalidate the cache; the endpoint reads by namespace/name.
 * Callers must check the returned UID and eligibility before displaying a position. */
export function useKueuePendingPosition(namespace: string, name: string, uid: string | undefined, queueName: string | undefined, enabled: boolean) {
  const { guard, gatedKey } = useRadarFeature('kueuePendingPosition')
  return useQuery<KueuePositionResponse>({
    queryKey: ['kueue-position', namespace, name, uid, queueName ?? '', ...gatedKey],
    queryFn: () => guard(() => fetchJSON<KueuePositionResponse>(`/kueue/position/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}`)),
    enabled: enabled && Boolean(namespace && name && uid),
    staleTime: 15000,
    refetchInterval: (query) => kueuePositionRefetchInterval(query.state),
    retry: shouldRetryRadarQuery,
  })
}

// Fetch logs for a workload (non-streaming)
export function useWorkloadLogs(
  kind: string,
  namespace: string,
  name: string,
  options?: {
    container?: string;
    tailLines?: number;
    sinceSeconds?: number;
  },
) {
  const params = new URLSearchParams();
  if (options?.container) params.set("container", options.container);
  if (options?.tailLines) params.set("tailLines", String(options.tailLines));
  if (options?.sinceSeconds)
    params.set("sinceSeconds", String(options.sinceSeconds));
  const queryString = params.toString();

  return useQuery<WorkloadLogsResponse>({
    queryKey: [
      "workload-logs",
      kind,
      namespace,
      name,
      options?.container,
      options?.tailLines,
      options?.sinceSeconds,
    ],
    queryFn: () =>
      fetchJSON(
        `/workloads/${kind}/${namespace}/${name}/logs${queryString ? `?${queryString}` : ""}`,
      ),
    enabled: Boolean(kind && namespace && name),
    staleTime: 5000,
  });
}

// Create SSE connection for streaming workload logs
export function createWorkloadLogStream(
  kind: string,
  namespace: string,
  name: string,
  options?: {
    container?: string;
    tailLines?: number;
    sinceSeconds?: number;
  },
): EventSource {
  const params = new URLSearchParams();
  if (options?.container) params.set("container", options.container);
  if (options?.tailLines) params.set("tailLines", String(options.tailLines));
  if (options?.sinceSeconds)
    params.set("sinceSeconds", String(options.sinceSeconds));
  const queryString = params.toString();

  return new EventSource(
    `${getApiBase()}/workloads/${kind}/${namespace}/${name}/logs/stream${queryString ? `?${queryString}` : ""}`,
    {
      withCredentials: getCredentialsMode() === "include",
    },
  );
}

// ============================================================================
// Diagnostics
// ============================================================================

export interface DiagMetricsSourceHealth {
  collecting: boolean;
  lastSuccess?: string;
  consecutiveErrors: number;
  lastError?: string;
  trackedCount: number;
  totalDataPoints: number;
}

export interface DiagDropRecord {
  kind: string;
  namespace: string;
  name: string;
  reason: string;
  operation: string;
  time: string;
}

export interface DiagErrorEntry {
  time: string;
  source: string;
  message: string;
  level: string;
}

export interface DiagEnvVar {
  key: string;
  value: string;
  /** Whether the variable exists at all. An empty value with set=true is a
   *  distinct state — it suppresses the desktop app's own WebKit defaults. */
  set: boolean;
}

export type DiagSyncPhase =
  "not_started" | "syncing_critical" | "syncing_deferred" | "complete";

export interface DiagInformerSyncStatus {
  kind: string;
  key: string;
  deferred: boolean;
  synced: boolean;
  syncedAt?: string;
  items: number;
  lastError?: string;
  lastErrorAt?: string;
  forbiddenSeen?: boolean;
}

export interface DiagCacheSyncStatus {
  phase: DiagSyncPhase;
  syncStarted?: string;
  elapsedSec: number;
  criticalTotal: number;
  criticalSynced: number;
  deferredTotal: number;
  deferredSynced: number;
  informers: DiagInformerSyncStatus[];
  pendingCritical?: string[];
  pendingDeferred?: string[];
  promotedKinds?: string[];
}

export interface DiagSampleWindow {
  count: number;
  last: number;
  min: number;
  p50: number;
  p95: number;
  p99: number;
  max: number;
}

export interface DiagPerfSnapshot {
  topology: {
    totalBuilds: number;
    durationUs: DiagSampleWindow;
    nodeCount: DiagSampleWindow;
    edgeCount: DiagSampleWindow;
    payloadBytes: DiagSampleWindow;
    estimatedNodes: DiagSampleWindow;
  };
  sse: {
    totalBroadcasts: number;
    totalDrops: number;
  };
}

export interface DiagnosticsSnapshot {
  timestamp: string;
  radarVersion: string;
  goVersion: string;
  goos: string;
  goarch: string;
  uptime: string;
  uptimeSec: number;

  connection?: {
    state: string;
    context: string;
    clusterName?: string;
    error?: string;
    errorType?: string;
    progressMessage?: string;
  };
  kubeconfig?: {
    mode: "" | "in-cluster" | "single" | "multi-env" | "multi-dir" | "multi-source";
    fileCount: number;
    directoryFileCount: number;
    contextCount: number;
    enrichedFromShell: boolean;
    kubeconfigEnvIgnored: boolean;
    kubeconfigEnvIgnoredReason: string;
    currentContextUsesExec?: boolean;
    execPluginsPresent?: string[];
    execPluginsMissing?: string[];
  };
  cluster?: {
    observedAt?: string;
    platform: string;
    kubernetesVersion: string;
    nodeCount: number;
    namespaceCount: number;
    inCluster: boolean;
  };
  cache?: {
    watchedKinds: string[];
    totalResources: number;
    firstLoad?: string;
  };
  metrics?: {
    podMetrics: DiagMetricsSourceHealth;
    nodeMetrics: DiagMetricsSourceHealth;
    lastAttempt?: string;
    totalCollections: number;
    bufferSize: number;
    pollIntervalSec: number;
  };
  timeline?: {
    storageType: string;
    degraded?: boolean;
    degradedReason?: string;
    totalEvents: number;
    oldestEvent?: string;
    newestEvent?: string;
    storeErrors: number;
    totalDrops: number;
  };
  eventPipeline?: {
    received: Record<string, number>;
    dropped: Record<string, number>;
    recorded: Record<string, number>;
    recentDrops: DiagDropRecord[];
    uptime: string;
  };
  informers?: {
    typedCount: number;
    dynamicCount?: number;
    watchedCRDs: string[];
    syncStatus?: DiagCacheSyncStatus;
  };
  prometheus?: {
    connected: boolean;
    address?: string;
    serviceName?: string;
    serviceNamespace?: string;
  };
  traffic?: {
    activeSource: string;
    detected: string[];
    notDetected: string[];
  };
  permissions?: {
    exec: boolean;
    logs: boolean;
    portForward: boolean;
    secrets: boolean;
    helmWrite: boolean;
    namespaceScoped: boolean;
    namespace?: string;
    restricted?: string[];
  };
  apiDiscovery?: {
    totalResources: number;
    crdCount: number;
    lastRefresh?: string;
  };
  sse?: {
    connectedClients: number;
  };
  perf?: DiagPerfSnapshot;
  /** Desktop app on Linux only — the host rendering environment. */
  desktop?: {
    sessionType?: string;
    desktopEnvironment?: string;
    displayServer?: string;
    /** Every override key, including ones the host never set. */
    renderOverrides?: DiagEnvVar[];
    sandbox?: DiagEnvVar[];
    webkitLibrary?: string;
    gpuPolicy?: string;
  };
  runtime?: {
    heapMB: number;
    heapObjectsK: number;
    goroutines: number;
    numCPU: number;
  };
  config?: {
    port: number;
    devMode: boolean;
    namespace?: string;
    timelineStorage: string;
    historyLimit: number;
    debugEvents: boolean;
    mcpEnabled: boolean;
    mcpReadOnly: boolean;
    pprof?: boolean;
    hasPrometheusURL: boolean;
    hasPrometheusHeaders: boolean;
  };
  recentErrors?: DiagErrorEntry[];
  totalErrorsRecorded?: number;
  errors?: string[];
}

export function useDiagnostics(enabled: boolean) {
  return useQuery<DiagnosticsSnapshot>({
    queryKey: ["diagnostics"],
    queryFn: enabled
      ? async ({ signal }) => {
          const request = new AbortController();
          const cancel = () => request.abort();
          signal.addEventListener("abort", cancel, { once: true });
          if (signal.aborted) cancel();
          const timeout = setTimeout(cancel, 15000);
          try {
            return await fetchJSON<DiagnosticsSnapshot>("/diagnostics", request.signal);
          } catch (error) {
            if (request.signal.aborted && !signal.aborted) {
              throw new Error("Radar did not return diagnostics within 15 seconds.", { cause: error });
            }
            if (signal.aborted) throw error;
            const message = error instanceof Error ? error.message : String(error);
            throw new Error(`Could not load diagnostics. ${message}`, { cause: error });
          } finally {
            clearTimeout(timeout);
            signal.removeEventListener("abort", cancel);
          }
        }
      : skipToken,
    retry: false,
    networkMode: "always",
    staleTime: 0,
    gcTime: 0,
  });
}

export interface JobSetUsage {
  runningPods: number
  reportingPods: number
  stalePods: number
  cpu: number | null
  memory: number | null
  cpuRequest: number
  memoryRequest: number
  observedAt?: string
  extendedRequests?: Record<string, string>
}
export interface JobSetResources {
  uid: string
  total: JobSetUsage
  members: Record<string, JobSetUsage>
  source: string
  unavailable?: string
}
export function useJobSetResources(namespace: string, name: string, uid: string | undefined, options: { role: string; search: string; state: string }) {
  const params = new URLSearchParams()
  for (const key of ["role", "search", "state"] as const) if (options[key]) params.set(key, options[key])
  return useQuery<JobSetResources>({
    queryKey: ['jobset-resources', namespace, name, uid, params.toString()],
    queryFn: ({ signal }) => fetchJSON(`/jobsets/${namespace}/${name}/resources?${params}`, { signal }),
    enabled: Boolean(namespace && name && uid),
    staleTime: 25000,
    refetchInterval: 30000,
    retry: false,
  })
}


export interface KueueProvisioningResponse {
  uid: string
  installed: boolean
  total: number
  truncated: boolean
  requests: Array<{
    apiVersion: string
    kind: string
    metadata: { name: string; namespace: string; uid: string; generation?: number; creationTimestamp?: string; deletionTimestamp?: string }
    spec: { provisioningClassName: string }
    status?: { conditions: Array<{ type: string; status: string; reason?: string; message?: string; observedGeneration?: number }> }
  }>
}

// The Workloads that belong to a Kueue queue, page by page. Pages chain by
// cursor; a refetch re-reads them from the first, so a list that changed is
// traversed again rather than patched. Nothing is read until the queue's UID
// is known, nor for a LocalQueue without its namespace.
export function useKueueQueueWorkloads(queue: { kind: 'ClusterQueue' | 'LocalQueue'; namespace?: string; name: string; uid?: string }, filters: { membership?: KueueQueueMembership; state?: string }) {
  const { membership, state } = filters
  const { guard, gatedKey, support, upgrade } = useRadarFeature('kueueQueueWorkloads')
  const path = queue.kind === 'ClusterQueue'
    ? `/kueue/clusterqueues/${encodeURIComponent(queue.name)}/workloads`
    : `/kueue/localqueues/${encodeURIComponent(queue.namespace ?? '')}/${encodeURIComponent(queue.name)}/workloads`
  const query = useInfiniteQuery<KueueQueueWorkloadsResponse>({
    queryKey: ['kueue-queue-workloads', queue.kind, queue.namespace ?? '', queue.name, queue.uid ?? '', membership ?? '', state ?? '', ...gatedKey],
    queryFn: ({ pageParam, signal }) => {
      const params = new URLSearchParams()
      if (membership) params.set('membership', membership)
      if (state) params.set('state', state)
      if (typeof pageParam === 'string') params.set('cursor', pageParam)
      const qs = params.toString()
      return guard(() => fetchJSON<KueueQueueWorkloadsResponse>(`${path}${qs ? `?${qs}` : ''}`, signal))
    },
    initialPageParam: undefined as string | undefined,
    getNextPageParam: last => last.workloads?.next,
    // A changed filter keeps the previous list on screen until the new one
    // arrives; the renderer drops pages of another queue (by UID).
    placeholderData: previous => previous,
    enabled: Boolean(queue.name && queue.uid && (queue.kind === 'ClusterQueue' || queue.namespace)) && support !== 'unsupported',
    staleTime: 5000,
    // A paged list isn't replayed on mount (that would reread the queue once
    // per page); the renderer restarts it from the first page instead.
    refetchOnMount: query => (query.state.data?.pages.length ?? 0) <= 1,
    refetchOnWindowFocus: query => (query.state.data?.pages.length ?? 0) <= 1,
    refetchOnReconnect: query => (query.state.data?.pages.length ?? 0) <= 1,
    // Poll the first page only: refetching an infinite query rereads every
    // loaded page, so a list paged further waits for an explicit refresh.
    // A part a retry can complete (still loading, a check that failed) is
    // polled sooner.
    refetchInterval: query => {
      if (query.state.error instanceof ApiError && query.state.error.status < 500) return false
      const pages = query.state.data?.pages ?? []
      if (pages.length > 1) return false
      return kueueQueueRetryable(pages[0]) ? 3000 : 15000
    },
    retry: shouldRetryRadarQuery,
  })
  return { ...query, upgrade, support }
}

export function useKueueProvisioning(namespace: string, name: string, uid: string | undefined, enabled: boolean) {
  return useQuery<KueueProvisioningResponse>({
    queryKey: ['kueue-provisioning', namespace, name, uid],
    queryFn: () => fetchJSON(`/kueue/provisioning/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}`),
    enabled: enabled && Boolean(namespace && name && uid),
    staleTime: 5000,
    refetchInterval: query => {
      if (query.state.error instanceof ApiError && query.state.error.status < 500) return false
      if (query.state.data?.uid === uid && query.state.data?.installed === false) return false
      return 10000
    },
    retry: (count, error) => !(error instanceof ApiError && error.status < 500) && count < 2,
  })
}
