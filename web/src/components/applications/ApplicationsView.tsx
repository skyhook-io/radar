import { useCallback, useEffect, useMemo, useState } from "react";
import { useNavigate, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import {
  AlertBanner,
  ApplicationsList,
  ApplicationDetail,
  ArgoSyncDetailsContext,
  ApplicationDeploys,
  applicationDeliveryRecords,
  CenteredEmpty,
  getRadarUpgradeRequirement,
  PageHeader,
  PaneLoader,
  RadarUpgradeAction,
  radarUpgradeDetail,
  radarUpgradeHeadline,
  FreshnessControl,
  IssuesView,
  appRelationshipFields,
  useToast,
  orderEnvs,
  matchWorkloadAcrossInstances,
  resolveAppWorkloadSelection,
  workloadKey,
  healthOf,
  compareVersions,
  gitOpsRouteForKind,
  deploymentInventoryFromGitOps,
  deploymentInventoryFromHelm,
  buildAppMembershipIndex,
  appCodeChangesFromEvents,
  rolloutSummaryForApps,
  servingReadiness,
  summarizeEnv,
  type AppCodeEnv,
  buildApplicationHistoryItems,
  eventsForApplication,
  memberRef,
  subjectRef,
  canonicalResourceGroup,
  type AppRow,
  type AppWorkload,
  type AppIdentityInstance,
  type ApplicationView,
  type ApplicationHistoryRange,
  type AppSourceRef,
  type Issue,
  type IssueResourceRef,
  type SelectedAppWorkload,
  type SelectedResource,
} from "@skyhook-io/k8s-ui";
import { buildIssueAppIndex } from "@skyhook-io/k8s-ui/components/issues";
import { AlertTriangle, Boxes } from "lucide-react";
import { SEVERITY_TEXT } from "@skyhook-io/k8s-ui/utils/badge-colors";
import {
  useApplicationHistory,
  useApplications,
  useGitOpsTree,
  useHelmRelease,
  useIssues,
  useRadarFeature,
  useTopology,
  useWorkloadHistoryCoverages,
  type IssuesResponse,
} from "../../api/client";
import { formatBoundaryTime, workloadHistoryBoundary } from "@skyhook-io/k8s-ui/utils/workload-history-notes";
import { getApiBase } from "../../api/config";
import { useConnection } from "../../context/ConnectionContext";
import { useTimelineSource } from "../../context/TimelineSource";
import { apiVersionToGroup, kindToPluralWithGroup, relatedResourcePath, withCrossViewParams } from "../../utils/navigation";
import { supportsWorkloadSource, useWorkloadSources, WORKLOAD_SOURCES_MAX, workloadSourceTargetKey, type WorkloadSourcesRead } from "../../api/workloadSource";
import { WorkloadView } from "../workload/WorkloadView";
import { ApplicationCostTab } from "../cost/ApplicationCostTab";
import { ArgoSyncDetails } from "./ArgoSyncDetails";
import { WorkloadRevisionsButton } from "../workload/WorkloadRevisionsButton";
import { useTimelineRetentionNote } from "../../context/TimelineCustomization";
import { isOpenCostWorkloadKind } from "../cost/kinds";
import { allWorkloadsCodeTracked, codeTrackedWorkload, localCodeRecordedFrom, retainedCodeRecordedFrom } from "./deploysCodeCoverage";

type ApplicationRouteView = ApplicationView | "cost";

const APPLICATION_HISTORY_WINDOW: Record<
  ApplicationHistoryRange,
  number | "all"
> = {
  "24h": 24 * 60 * 60 * 1000,
  "7d": 7 * 24 * 60 * 60 * 1000,
  "30d": 30 * 24 * 60 * 60 * 1000,
  all: "all",
};
const APPLICATION_HISTORY_EVENT_LIMIT = 10_000;
const DEFAULT_RETAINED_HISTORY_DAYS = 7;
const APPLICATION_TIMELINE_FOCUS_MS = 60 * 60 * 1000;
const APPLICATION_TIMELINE_AFTER_MS = 45 * 60 * 1000;

const APPLICATION_VIEWS: ReadonlySet<ApplicationRouteView> =
  new Set<ApplicationRouteView>(["overview", "deploys", "topology", "history", "cost"]);

function parseApplicationView(value: string | null): ApplicationRouteView {
  if (value === "timeline") return "history";
  if (!value || !APPLICATION_VIEWS.has(value as ApplicationRouteView))
    return "overview";
  return value as ApplicationRouteView;
}

interface ApplicationsViewProps {
  namespaces: string[];
  onOpenResource: (resource: SelectedResource) => void;
}

export function ApplicationsView({
  namespaces,
  onOpenResource,
}: ApplicationsViewProps) {
  const query = useApplications(namespaces);
  const { connection } = useConnection();
  const apps = useMemo(() => query.data?.applications ?? [], [query.data]);

  const freshness = (
    <FreshnessControl
      mode="auto"
      dataUpdatedAt={query.dataUpdatedAt}
      onRefresh={() => query.refetch()}
      connectionState={connection.state}
    />
  );

  // Which app is open lives in the URL (?app=<key>) so the detail view is
  // deep-linkable and the browser back button returns to the list. Opening or
  // closing an app also clears the per-app params (view, workload, tab).
  const [searchParams, setSearchParams] = useSearchParams();
  const selectedKey = searchParams.get("app");
  const selected = useMemo(
    () => apps.find((a) => a.key === selectedKey) ?? null,
    [apps, selectedKey],
  );

  const selectApp = useCallback(
    (key: string | null) => {
      const params = new URLSearchParams(searchParams);
      if (key) params.set("app", key);
      else params.delete("app");
      params.delete("view");
      params.delete("workload");
      params.delete("tab");
      setSearchParams(params);
    },
    [searchParams, setSearchParams],
  );

  // A stale ?app= (uninstalled/renamed app, or a link from another cluster)
  // would leave the URL lying under the list view — clear it once data is
  // fresh. Never during load, so a slow fetch can't eject a valid deep link.
  useEffect(() => {
    if (selectedKey && !selected && query.isSuccess) {
      const params = new URLSearchParams(searchParams);
      params.delete("app");
      params.delete("view");
      params.delete("workload");
      params.delete("tab");
      setSearchParams(params, { replace: true });
    }
  }, [selectedKey, selected, query.isSuccess, searchParams, setSearchParams]);

  if (selectedKey && selected) {
    return (
      <AppDetailRoute
        app={selected}
        apps={apps}
        completeInventory={namespaces.length === 0 && query.data?.access?.restricted === false}
        onBack={() => selectApp(null)}
        onOpenResource={onOpenResource}
      />
    );
  }

  // The header + status + filters + table chassis lives inside ApplicationsList
  // (mirroring GitOpsTableView), which renders only on the data path. To keep
  // the page header from vanishing while loading / on error, the wrapper shows
  // the same header bar above those states. (Keep title + description in sync
  // with ApplicationsList's PageHeader.)
  if (query.isLoading) {
    return (
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
        <ApplicationsList
          apps={[]}
          onSelect={selectApp}
          headerActions={freshness}
          loading
        />
      </div>
    );
  }
  if (query.error) {
    const upgrade = getRadarUpgradeRequirement(query.error);
    return (
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
        <div className="shrink-0 border-b border-theme-border px-4 py-4">
          <PageHeader
            icon={Boxes}
            title="Applications"
            description="Deployable software in this cluster — your services, workers, and jobs, grouped by app/release evidence."
          />
        </div>
        {upgrade ? (
          <CenteredEmpty
            icon={Boxes}
            headline={radarUpgradeHeadline("Applications")}
            body={radarUpgradeDetail(upgrade)}
            action={<RadarUpgradeAction requirement={upgrade} />}
          />
        ) : (
          <CenteredEmpty
            tone="filtered"
            icon={Boxes}
            headline="Failed to load applications"
            body={(query.error as Error).message}
          />
        )}
      </div>
    );
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      <ApplicationsList
        apps={apps}
        onSelect={selectApp}
        headerActions={freshness}
      />
    </div>
  );
}

// AppDetailRoute wires the OSS data hooks the shared ApplicationDetail can't:
// the resources-view topology over the app's namespaces and the per-workload
// WorkloadView. Split out so useTopology runs unconditionally (Rules of Hooks).
function AppDetailRoute({
  app,
  apps,
  completeInventory,
  onBack,
  onOpenResource,
}: {
  app: AppRow;
  apps: AppRow[];
  completeInventory: boolean;
  onBack: () => void;
  onOpenResource: (resource: SelectedResource) => void;
}) {
  const navigate = useNavigate();
  const timelineSource = useTimelineSource();
  const appNamespaces = useMemo(
    () =>
      Array.from(
        new Set((app.workloads ?? []).map((w) => w.namespace).filter(Boolean)),
      ).sort(),
    [app.workloads],
  );
  const appHistoryNamespaces = useMemo(() => {
    const namespaces = new Set(appNamespaces);
    if (app.sourceRef?.namespace) namespaces.add(app.sourceRef.namespace);
    return Array.from(namespaces).sort();
  }, [app.sourceRef?.namespace, appNamespaces]);
  const { data: topology, isLoading: topologyLoading } = useTopology(
    appNamespaces,
    "resources",
    {
      enabled: appNamespaces.length > 0,
      includeReplicaSets: true,
      refetchInterval: 10_000,
    },
  );
  const issueNamespaces = useMemo(() => {
    if (!completeInventory) return appNamespaces;
    const namespaces = new Set(appNamespaces);
    for (const [field] of appRelationshipFields) {
      for (const ref of app.relationships?.[field] ?? []) {
        if (ref.namespace && !ref.state) namespaces.add(ref.namespace);
      }
    }
    return [...namespaces].sort();
  }, [appNamespaces, app.relationships, completeInventory]);
  const issuesQuery = useIssues(issueNamespaces);
  const issueData = issuesQuery.data;
  const appIssues = useMemo(
    () => appIssuesForApplication(issueData?.issues ?? [], app, apps, completeInventory),
    [issueData?.issues, app, apps, completeInventory],
  );

  // The selected workload (?workload=<key>) is the scope switch and wins over
  // ?view= when both are present. With neither param, use the product default:
  // multi-workload apps open on app overview, single-workload apps open on the
  // workload. A single-workload app does not expose app scope.
  const [searchParams, setSearchParams] = useSearchParams();
  const viewParam = searchParams.get("view");
  const selectedWorkloadParam = searchParams.get("workload");
  const appWorkloads = app.workloads ?? [];
  const singleWorkloadKey =
    appWorkloads.length === 1 ? workloadKey(appWorkloads[0]) : null;
  const selectedWorkloadKey = singleWorkloadKey ?? selectedWorkloadParam;
  const deploysTab = searchParams.get("tab") === "deploys";
  const appDeploysAlias = selectedWorkloadKey === null && !viewParam && deploysTab;
  const selectedRouteView = appDeploysAlias ? "deploys" : parseApplicationView(viewParam);
  const selectedView: ApplicationView =
    selectedRouteView === "cost" ? "overview" : selectedRouteView;
  const applicationCostAvailable =
    !singleWorkloadKey &&
    appWorkloads.some((workload) => isOpenCostWorkloadKind(workload.kind));
  const applicationCostSelected =
    selectedRouteView === "cost" && applicationCostAvailable;
  const requestedDeploys = selectedView === "deploys" || deploysTab;
  const deploysInWorkloadScope = requestedDeploys && !singleWorkloadKey &&
    resolveAppWorkloadSelection(appWorkloads.map(workloadKey), selectedWorkloadParam).selected !== null;
  const historyQuery = useApplicationHistory(app.key, appHistoryNamespaces, {
    enabled: !selectedWorkloadKey || Boolean(app.sourceRef) || (requestedDeploys && !deploysInWorkloadScope),
  });
  const readableHistory = historyQuery.isError ? undefined : historyQuery.data;
  const deliveryRecords = useMemo(() => applicationDeliveryRecords(readableHistory), [readableHistory]);
  const partialSources = readableHistory?.partialSources;
  const sourceUnavailable = !readableHistory?.sourceRef && !!partialSources?.length;
  const deliverySource = sourceUnavailable ? undefined : readableHistory?.sourceRef ?? app.sourceRef;
  const needsDeploySource = requestedDeploys && !deploysInWorkloadScope && !deliverySource;
  const waitingForDeploySource = needsDeploySource && !sourceUnavailable && (historyQuery.isPending || historyQuery.isFetching);
  const clearDeploySelection = deploysInWorkloadScope || (needsDeploySource && !sourceUnavailable && historyQuery.isSuccess && !historyQuery.isFetching);
  const normalizeSingleWorkload = Boolean(singleWorkloadKey && (selectedWorkloadParam !== singleWorkloadKey || viewParam));
  const clearCostSelection = !singleWorkloadKey && selectedRouteView === "cost" && !applicationCostAvailable;
  const [retainedHistoryRange, setRetainedHistoryRange] =
    useState<ApplicationHistoryRange>("7d");
  const historyRangeOptions = useMemo(
    () =>
      applicationHistoryRangeOptions(
        timelineSource.capabilities.mode,
        timelineSource.capabilities.maxRangeDays,
      ),
    [
      timelineSource.capabilities.maxRangeDays,
      timelineSource.capabilities.mode,
    ],
  );
  const historyRange =
    timelineSource.capabilities.mode === "local"
      ? "all"
      : historyRangeOptions.some(
            (option) => option.value === retainedHistoryRange,
          )
        ? retainedHistoryRange
        : historyRangeOptions[0].value;
  // Deploys reads the same events for the running-code changes it interleaves.
  const historyTimelineEnabled =
    (!selectedWorkloadKey && selectedView === "history") || requestedDeploys;
  const retentionNote = useTimelineRetentionNote();
  const historyTimelineQuery = timelineSource.useEvents({
    namespaces: appHistoryNamespaces,
    timeRange: historyRange,
    filter: "all",
    includeK8sEvents: true,
    includeManaged: true,
    includeDeleted: true,
    limit: APPLICATION_HISTORY_EVENT_LIMIT,
    enabled: historyTimelineEnabled,
  });
  const historyRuntimeLimited = useMemo(() => {
    if (timelineSource.capabilities.mode !== "retained") return false;
    const events = historyTimelineQuery.data;
    if (!events || events.length < APPLICATION_HISTORY_EVENT_LIMIT)
      return false;
    const oldestTimestamp = events.reduce((oldest, event) => {
      const timestamp = new Date(event.timestamp).getTime();
      return Number.isFinite(timestamp) ? Math.min(oldest, timestamp) : oldest;
    }, Number.POSITIVE_INFINITY);
    if (!Number.isFinite(oldestTimestamp)) return false;
    const configuredWindow = APPLICATION_HISTORY_WINDOW[historyRange];
    const rangeMs =
      configuredWindow === "all"
        ? (timelineSource.capabilities.maxRangeDays ??
            DEFAULT_RETAINED_HISTORY_DAYS) *
          24 *
          60 *
          60 *
          1000
        : configuredWindow;
    return oldestTimestamp > Date.now() - rangeMs + 60_000;
  }, [
    historyRange,
    historyTimelineQuery.data,
    timelineSource.capabilities.maxRangeDays,
    timelineSource.capabilities.mode,
  ]);
  const historyMembership = useMemo(
    () => buildAppMembershipIndex([app]),
    [app],
  );
  const applicationEvents = useMemo(
    () =>
      eventsForApplication(
        historyTimelineQuery.data ?? [],
        topology,
        historyMembership,
      ),
    [historyMembership, historyTimelineQuery.data, topology],
  );
  const historyItems = useMemo(
    () => buildApplicationHistoryItems(readableHistory, applicationEvents),
    [applicationEvents, readableHistory],
  );
  const sourceInventoryEnabled =
    !selectedWorkloadKey && selectedView === "topology";
  const gitOpsSource =
    app.sourceRef?.type === "gitops" ? app.sourceRef : undefined;
  const deploymentTreeQuery = useGitOpsTree(
    gitOpsSource?.kind ?? "",
    gitOpsSource?.namespace ?? "",
    gitOpsSource?.name ?? "",
    gitOpsSource?.group,
    appHistoryNamespaces,
    { enabled: sourceInventoryEnabled },
  );
  const helmSource = app.sourceRef?.type === "helm" ? app.sourceRef : undefined;
  const helmReleaseQuery = useHelmRelease(
    helmSource?.namespace ?? "",
    helmSource?.name ?? "",
    { enabled: sourceInventoryEnabled },
  );
  const deploymentInventory = useMemo(
    () =>
      deploymentInventoryFromGitOps(deploymentTreeQuery.data) ??
      deploymentInventoryFromHelm(helmReleaseQuery.data?.resources),
    [deploymentTreeQuery.data, helmReleaseQuery.data?.resources],
  );
  useEffect(() => {
    // Deploys belongs to the app scope, including its single-workload shell.
    if (waitingForDeploySource) return;
    if (clearDeploySelection) {
      const params = new URLSearchParams(searchParams);
      if (viewParam === "deploys") params.delete("view");
      if (params.get("tab") === "deploys") params.delete("tab");
      if (singleWorkloadKey) params.set("workload", singleWorkloadKey);
      setSearchParams(params, { replace: true });
      return;
    }
    if (!singleWorkloadKey || !normalizeSingleWorkload) return;
    const params = new URLSearchParams(searchParams);
    params.delete("view");
    params.delete("run");
    params.set("workload", singleWorkloadKey);
    if (selectedRouteView === "cost" || selectedRouteView === "deploys") params.set("tab", selectedRouteView);
    if (selectedRouteView === "history") params.set("tab", "timeline");
    setSearchParams(params, { replace: true });
  }, [
    searchParams,
    waitingForDeploySource,
    clearDeploySelection,
    normalizeSingleWorkload,
    selectedRouteView,
    setSearchParams,
    singleWorkloadKey,
    viewParam,
  ]);
  useEffect(() => {
    if (waitingForDeploySource || clearDeploySelection || !clearCostSelection) return;
    const params = new URLSearchParams(searchParams);
    params.delete("view");
    setSearchParams(params, { replace: true });
  }, [
    clearCostSelection,
    waitingForDeploySource,
    clearDeploySelection,
    searchParams,
    setSearchParams,
  ]);
  const selectView = useCallback(
    (view: ApplicationRouteView, options?: { replace?: boolean }) => {
      const params = new URLSearchParams(searchParams);
      params.delete("tab");
      params.delete("run");
      if (singleWorkloadKey) {
        params.delete("view");
        params.set("workload", singleWorkloadKey);
      } else if (view === "cost") {
        params.set("view", "cost");
        params.delete("workload");
      } else if (view === "overview") {
        params.delete("view");
        params.delete("workload");
      } else {
        params.set("view", view === "history" ? "timeline" : view);
        params.delete("workload");
      }
      setSearchParams(params, { replace: options?.replace });
    },
    [searchParams, setSearchParams, singleWorkloadKey],
  );
  const selectWorkload = useCallback(
    (key: string | null, options?: { tab?: string; replace?: boolean }) => {
      const params = new URLSearchParams(searchParams);
      params.delete("run");
      if (key) {
        const wasInWorkloadScope = !!selectedWorkloadKey;
        params.delete("view");
        params.set("workload", key);
        if (options?.tab) params.set("tab", options.tab);
        else if (!wasInWorkloadScope) params.delete("tab");
      } else if (singleWorkloadKey) {
        params.delete("view");
        params.set("workload", singleWorkloadKey);
      } else {
        params.delete("workload");
        params.delete("tab");
        if (!options?.replace) {
          params.delete("view");
        } else if (!params.get("view") && searchParams.get("tab") === "deploys") {
          params.set("view", "deploys");
        }
      }
      setSearchParams(params, { replace: options?.replace });
    },
    [searchParams, selectedWorkloadKey, setSearchParams, singleWorkloadKey],
  );
  const selectWorkloadRun = useCallback(
    (
      workload: SelectedAppWorkload,
      run: { kind: string; name: string; data: Record<string, unknown> },
    ) => {
      const params = new URLSearchParams(searchParams);
      const runNamespace =
        typeof run.data?.namespace === "string"
          ? run.data.namespace
          : workload.namespace;
      params.delete("view");
      params.delete("tab");
      params.set("workload", workloadKey(workload));
      params.set(
        "run",
        `${kindToPluralWithGroup(run.kind, apiVersionToGroup(run.data?.apiVersion as string | undefined))}/${runNamespace}/${run.name}`,
      );
      setSearchParams(params);
    },
    [searchParams, setSearchParams],
  );
  const openWorkloadResource = useCallback(
    (resource: SelectedResource) => {
      const pluralKind = kindToPluralWithGroup(resource.kind, resource.group ?? "")
      // The peek never covers the inline workload view: opening it drops
      // ?workload so the app overview sits behind it. A single-workload app
      // has no app overview and puts ?workload straight back, which would hide
      // the peek, so its resources open on their own page instead.
      if (pluralKind.toLowerCase() !== "pods" && !singleWorkloadKey) {
        onOpenResource(resource);
        return;
      }

      navigate(withCrossViewParams(relatedResourcePath(resource), searchParams.toString()));
    },
    [navigate, onOpenResource, searchParams, singleWorkloadKey],
  );
  const openSource = useCallback(
    (source: AppSourceRef) => {
      if (source.type === "gitops") {
        const path = gitOpsRouteForKind(
          source.kind,
          source.namespace,
          source.name,
          source.group,
        );
        if (path) navigate(path);
        return;
      }
      if (source.type === "helm") {
        const params = new URLSearchParams();
        const activeNamespaces = searchParams.get("namespaces");
        if (activeNamespaces) params.set("namespaces", activeNamespaces);
        params.set("release", `${source.namespace}/${source.name}`);
        navigate({ pathname: "/helm", search: params.toString() });
      }
    },
    [navigate, searchParams],
  );
  const openApplicationTimeline = useCallback(
    (timestamp?: string) => {
      const params = new URLSearchParams();
      params.set("app", app.key);
      params.set("scopeNamespaces", appHistoryNamespaces.join(","));
      params.set("grouping", "app");
      const latestTimestamp = timestamp
        ? new Date(timestamp).getTime()
        : Number.NaN;
      if (Number.isFinite(latestTimestamp)) {
        const to = Math.min(
          Date.now(),
          latestTimestamp + APPLICATION_TIMELINE_AFTER_MS,
        );
        params.set("from", String(to - APPLICATION_TIMELINE_FOCUS_MS));
        params.set("to", String(to));
      } else {
        params.set("window", String(APPLICATION_HISTORY_WINDOW[historyRange]));
      }
      navigate({ pathname: "/timeline", search: params.toString() });
    },
    [app.key, appHistoryNamespaces, historyRange, navigate],
  );

  // App identity switcher data: this instance's siblings (ladder-ordered
  // digests). It switches between REAL instances — ?app= changes, deep links
  // stay instance-keyed.
  const { showToast } = useToast();
  const identityInstances = useMemo<AppIdentityInstance[] | null>(() => {
    const fam = app.identity;
    if (!fam) return null;
    const sibs = apps.filter((a) => a.identity?.key === fam.key);
    if (sibs.length < 2) return null;
    const newest = (a: AppRow) =>
      (a.versions ?? []).reduce<string | undefined>(
        (best, v) => (!best || compareVersions(v, best) === 1 ? v : best),
        undefined,
      ) ?? a.appVersion;
    const order = orderEnvs(sibs.map((a) => a.identity!.env));
    return [...sibs]
      .sort(
        (a, b) =>
          order.indexOf(a.identity!.env) - order.indexOf(b.identity!.env) ||
          a.name.localeCompare(b.name),
      )
      .map((a) => ({
        appKey: a.key,
        name: a.name,
        env: a.identity!.env,
        health: healthOf(a.health),
        version: newest(a),
        confidence: a.identity!.confidence,
        evidence: a.identity!.evidence,
      }));
  }, [apps, app]);

  // Which code each environment runs: every workload of every environment
  // instance (or of this app alone), read through the per-workload source route.
  const codeApps = useMemo<AppRow[]>(() => {
    if (!identityInstances) return [app];
    return identityInstances
      .filter((inst) => !inst.aggregate)
      .map((inst) => apps.find((a) => a.key === inst.appKey))
      .filter((a): a is AppRow => !!a);
  }, [app, apps, identityInstances]);
  const sourceWorkloads = useCallback(
    (a: AppRow) => a.workloads.filter((w) => supportsWorkloadSource(kindToPluralWithGroup(w.kind, w.group ?? ""), w.group)),
    [],
  );
  const allCodeTargets = useMemo(
    () => codeApps.flatMap((a) => sourceWorkloads(a).map((w) => ({ kind: w.kind, group: w.group, namespace: w.namespace, name: w.name }))),
    [codeApps, sourceWorkloads],
  );
  const viewedCodeTargets = useMemo(
    () => sourceWorkloads(app).map((w) => ({ kind: w.kind, group: w.group, namespace: w.namespace, name: w.name })),
    [app, sourceWorkloads],
  );
  const overCrossEnvLimit = allCodeTargets.length > WORKLOAD_SOURCES_MAX;
  // Past the read limit across environments we skip cross-environment
  // comparison, but still read the viewed environment's own targets when they
  // fit so its header Code fact and Workloads Code column keep working.
  const codeTargets = useMemo(
    () => (overCrossEnvLimit ? (viewedCodeTargets.length <= WORKLOAD_SOURCES_MAX ? viewedCodeTargets : []) : allCodeTargets),
    [overCrossEnvLimit, viewedCodeTargets, allCodeTargets],
  );
  const sourceReads = useWorkloadSources(codeTargets);
  const { support: sourceSupport } = useRadarFeature("workloadSource");
  const tooManyForCode = sourceSupport === "supported" && overCrossEnvLimit;
  const environmentCode = useMemo<AppCodeEnv[] | null>(() => {
    const summarizeWithReads = (a: AppRow, reads: Map<string, WorkloadSourcesRead>) => {
      const supported = sourceWorkloads(a);
      const rollout = rolloutSummaryForApps([a]);
      const { ready, desired } = servingReadiness(a.workloads);
      return summarizeEnv({
        appKey: a.key,
        env: a.identity?.env ?? a.name,
        health: a.health,
        ready,
        desired,
        complete: supported.length === a.workloads.length,
        rolloutNote: a.workloads.some((w) => w.rollout?.phase === "stalled") ? rollout?.label : undefined,
        workloads: supported.map((w) => {
          const workload = { kind: w.kind, group: w.group, namespace: w.namespace, name: w.name };
          const read = reads.get(workloadSourceTargetKey(workload)) ?? { status: "loading" as const };
          return { workload, ...read };
        }),
        stale: supported.some((w) => {
          const read = reads.get(workloadSourceTargetKey(w));
          return read?.status === "ready" && read.stale === true;
        }),
        workloadCount: a.workloads.length,
      });
    };
    if (tooManyForCode) {
      return codeApps.map((a) => {
        if (a.key === app.key && sourceReads) {
          return summarizeWithReads(a, sourceReads);
        }
        const { ready, desired } = servingReadiness(a.workloads);
        return summarizeEnv({
          appKey: a.key,
          env: a.identity?.env ?? a.name,
          health: a.health,
          ready,
          desired,
          complete: false,
          workloads: [],
          workloadCount: a.workloads.length,
        });
      });
    }
    if (!sourceReads) return null;
    return codeApps.map((a) => summarizeWithReads(a, sourceReads));
  }, [app.key, codeApps, sourceReads, sourceWorkloads, tooManyForCode]);

  // Position-preserving env switch: carry the selected workload + tab into the
  // sibling when a matching workload exists there (exact kind+name, else the
  // env-affix-stripped stem); otherwise land on the instance overview and say
  // the workload wasn't found.
  const switchInstance = useCallback(
    (targetKey: string) => {
      const target = apps.find((a) => a.key === targetKey);
      const params = new URLSearchParams(searchParams);
      params.set("app", targetKey);
      params.delete("run");
      const wk = params.get("workload");
      let matched = false;
      if (wk && target) {
        // Stem matching strips this app group's own env tokens too, so
        // discovered envs (loadtest, …) carry position like the trio does.
        const identityEnvs = new Set(
          (identityInstances ?? []).map((i) => i.env),
        );
        const m = matchWorkloadAcrossInstances(
          wk,
          target.workloads,
          identityEnvs,
        );
        if (m) {
          params.set("workload", workloadKey(m));
          matched = true;
        }
      }
      if (!matched && wk) {
        // A workload WAS selected but has no counterpart — land on the target
        // instance's default scope and say so. Single-workload instances default
        // to their workload; composed apps default to app overview.
        params.delete("workload");
        params.delete("tab");
        const soleTargetWorkload =
          target?.workloads?.length === 1 ? target.workloads[0] : null;
        if (soleTargetWorkload) {
          params.delete("view");
          params.set("workload", workloadKey(soleTargetWorkload));
        } else {
          params.delete("view");
        }
        if (target) {
          showToast(
            `No matching workload in ${target.identity?.env ?? target.name}`,
            {
              detail: soleTargetWorkload
                ? "Showing the instance workload instead."
                : "Showing the instance overview instead.",
              type: "info",
            },
          );
        }
      }
      setSearchParams(params);
    },
    [apps, identityInstances, searchParams, setSearchParams, showToast],
  );

  const discoveredEnvs = useMemo(
    () =>
      new Set(apps.map((a) => a.identity?.env).filter((e): e is string => !!e)),
    [apps],
  );

  const codeChanges = useMemo(
    () => appCodeChangesFromEvents(historyTimelineQuery.data ?? [], app.workloads ?? []),
    [app.workloads, historyTimelineQuery.data],
  );
  // Deploys can say a delivery left the running code unchanged only from a
  // dated time after which the listed code rows are complete, and only when
  // every workload of the app is one whose code changes Radar records.
  const retainedTimeline = timelineSource.capabilities.mode === "retained";
  const trackedWorkloads = useMemo(() => appWorkloads.filter(codeTrackedWorkload), [appWorkloads]);
  const allTracked = allWorkloadsCodeTracked(appWorkloads);
  // Local: each tracked workload's history coverage dates where its recorded
  // history starts (recording start, or deleted history); a read per workload,
  // up to the same limit the code comparison uses.
  const coverageTargets = useMemo(
    () => (requestedDeploys && !retainedTimeline && trackedWorkloads.length <= WORKLOAD_SOURCES_MAX ? trackedWorkloads : []),
    [requestedDeploys, retainedTimeline, trackedWorkloads],
  );
  const workloadCoverages = useWorkloadHistoryCoverages(coverageTargets, coverageTargets.length > 0);
  // Retained: the oldest event the store holds, from the overview the
  // Timeline's scrubber reads (same query, same cache).
  const maxRangeDays = timelineSource.capabilities.maxRangeDays ?? DEFAULT_RETAINED_HISTORY_DAYS;
  const fetchOverview = timelineSource.fetchOverview;
  const storeOverview = useQuery({
    queryKey: ["timeline-overview", getApiBase(), maxRangeDays],
    queryFn: () => {
      const to = Date.now();
      return fetchOverview!({ from: to - maxRangeDays * 24 * 60 * 60 * 1000, to });
    },
    enabled: requestedDeploys && retainedTimeline && !!fetchOverview,
    staleTime: 60_000,
  });
  // Name the ReplicaSet rebuild only when rebuilt rows are actually listed.
  const rebuiltListed = codeChanges.some((c) => c.reconstructed);
  // The divider marks the latest dated start among the workloads' histories.
  const deploysBoundary = useMemo(() => {
    const dated = workloadCoverages
      .map((c) => ({ coverage: c.coverage, boundary: workloadHistoryBoundary(c.coverage) }))
      .filter((c) => c.boundary)
      .sort((a, b) => b.boundary!.atMs - a.boundary!.atMs)[0];
    if (!dated) return null;
    const boundary = dated.boundary!;
    if (!dated.coverage?.reasons.includes("observation_started_late")) return boundary;
    const earlier = rebuiltListed ? "earlier ones come only from ReplicaSet history" : "earlier code changes may be missing";
    return { ...boundary, label: `Radar started recording code changes at ${formatBoundaryTime(boundary.atMs)} · ${earlier}` };
  }, [workloadCoverages, rebuiltListed]);
  const { support: runningCodeHistorySupport } = useRadarFeature("runningCodeHistory");
  const hasRunningCodeHistory = runningCodeHistorySupport === "supported";
  const eventsComplete = !historyTimelineQuery.isError && !historyTimelineQuery.isLoading && !historyTimelineQuery.truncated && !historyRuntimeLimited;
  const codeRecordedFrom = useMemo(() => {
    if (!allTracked || !eventsComplete) return null;
    if (!retainedTimeline) {
      if (coverageTargets.length === 0) return null;
      return localCodeRecordedFrom(
        coverageTargets.map((w, i) => ({ ...workloadCoverages[i], creationTimestamp: w.creationTimestamp })),
        hasRunningCodeHistory,
      );
    }
    // Gaps the retained stream reports inside the range aren't dated here.
    if ((historyTimelineQuery.coverage?.length ?? 0) > 0) return null;
    const window = APPLICATION_HISTORY_WINDOW[historyRange];
    const rangeStart = Date.now() - (window === "all" ? maxRangeDays * 24 * 60 * 60 * 1000 : window);
    if (fetchOverview && !storeOverview.isSuccess) return null;
    return retainedCodeRecordedFrom(rangeStart, storeOverview.data?.availableFromMs);
  }, [allTracked, eventsComplete, retainedTimeline, coverageTargets, workloadCoverages, hasRunningCodeHistory, historyTimelineQuery.coverage, historyRange, maxRangeDays, fetchOverview, storeOverview.isSuccess, storeOverview.data?.availableFromMs]);
  const codeChangesNote = historyTimelineQuery.isError
    ? "Recorded code changes could not be loaded."
    : historyTimelineQuery.isLoading
      ? ""
      : [
        historyTimelineQuery.truncated ? "Older events are not loaded, so earlier code changes may be missing." : null,
        timelineSource.capabilities.mode === "retained" && (historyTimelineQuery.coverage?.length ?? 0) > 0
          ? "Recording coverage is incomplete for part of this range."
          : null,
      ].filter(Boolean).join(" ");
  const renderDeploys = deliverySource && (deliveryRecords.length > 0 || requestedDeploys)
    ? () => <ApplicationDeploys source={deliverySource} records={deliveryRecords} loading={historyQuery.isLoading} unavailable={historyQuery.isError} partialSources={partialSources} onOpenSource={openSource} codeChanges={codeChanges} multiWorkload={appWorkloads.length > 1} codeChangesNote={codeChangesNote} historyBoundary={deploysBoundary} codeRecordedFrom={codeRecordedFrom} />
    : needsDeploySource && (historyQuery.isError || sourceUnavailable)
      ? () => <AlertBanner className="m-4" variant="warning" title={sourceUnavailable ? "Delivery records are unavailable" : "Delivery records could not be refreshed"} items={partialSources} />
      : undefined;
  const normalizeDeploysAlias = appDeploysAlias && !!renderDeploys;
  useEffect(() => {
    if (normalizeDeploysAlias) selectView("deploys", { replace: true });
  }, [normalizeDeploysAlias, selectView]);

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      <ArgoSyncDetailsContext.Provider value={ArgoSyncDetails}>
      <ApplicationDetail
        app={app}
        onBack={onBack}
        topology={topology}
        topologyLoading={topologyLoading}
        deploymentInventory={deploymentInventory}
        identityInstances={identityInstances}
        environmentCode={environmentCode}
        environmentCodeLimit={tooManyForCode ? WORKLOAD_SOURCES_MAX : undefined}
        onSwitchInstance={switchInstance}
        discoveredEnvs={discoveredEnvs}
        onNavigateToResource={onOpenResource}
        onSelectWorkloadRun={selectWorkloadRun}
        history={readableHistory}
        historyLoading={historyQuery.isLoading}
        historySourceError={historyQuery.isError}
        historyItems={historyItems}
        historyRuntimeLoading={historyTimelineQuery.isLoading}
        historyRuntimeError={historyTimelineQuery.isError}
        historyMode={timelineSource.capabilities.mode}
        historyRange={historyRange}
        historyRangeOptions={historyRangeOptions}
        historyCoverageRecordCount={historyTimelineQuery.coverage?.length ?? 0}
        historyRuntimeLimited={historyRuntimeLimited}
        historyRingTruncated={historyTimelineQuery.truncated ?? false}
        historyRetentionNote={retentionNote}
        onHistoryRangeChange={setRetainedHistoryRange}
        onOpenTimeline={openApplicationTimeline}
        onOpenSource={openSource}
        selectedWorkloadKey={selectedWorkloadKey}
        onSelectWorkload={selectWorkload}
        selectedView={selectedView}
        onSelectView={selectView}
        selectionLoading={waitingForDeploySource || clearDeploySelection || clearCostSelection}
        renderDeploys={renderDeploys}
        renderWorkloadRevisions={(workload) => <WorkloadRevisionsButton {...workload} />}
        costViewSelected={applicationCostSelected}
        onSelectCostView={() => selectView("cost")}
        renderCostView={
          applicationCostAvailable
            ? ({ app, workloads, onSelectWorkload }) => (
                <ApplicationCostTab
                  app={app}
                  workloads={workloads}
                  onSelectWorkloadCost={(workload) =>
                    onSelectWorkload(workload, { tab: "cost" })
                  }
                />
              )
            : undefined
        }
        renderOverviewIssues={() => (
          <AppOverviewIssues
            key={app.key}
            application={app}
            issues={appIssues}
            error={issuesQuery.error}
            hasData={Boolean(issueData)}
            visibility={issueData?.visibility}
            truncated={!!issueData && (issueData.total_matched ?? issueData.issues.length) > issueData.issues.length}
            onOpenResource={onOpenResource}
          />
        )}
        hasOverviewIssues={appIssues.length > 0}
        renderWorkload={(workload: SelectedAppWorkload, context) => requestedDeploys &&
          (waitingForDeploySource || clearDeploySelection || normalizeSingleWorkload) ? (
          <PaneLoader label="Loading workload view…" className="h-full" />
        ) : (
          <div className="h-full overflow-hidden">
            <WorkloadView
              {...context}
              kind={kindToPluralWithGroup(workload.kind, workload.group ?? "")}
              group={workload.group}
              namespace={workload.namespace}
              name={workload.name}
              onBack={() => selectWorkload(null)}
              hideBackButton
              compactHeader
              pushTabHistory
              onNavigateToResource={openWorkloadResource}
            />
          </div>
        )}
      />
      </ArgoSyncDetailsContext.Provider>
    </div>
  );
}

function applicationHistoryRangeOptions(
  mode: "local" | "retained",
  maxRangeDays?: number,
): Array<{ value: ApplicationHistoryRange; label: string }> {
  if (mode === "local") return [{ value: "all", label: "All observed" }];
  const maxDays = maxRangeDays ?? DEFAULT_RETAINED_HISTORY_DAYS;
  const options: Array<{ value: ApplicationHistoryRange; label: string }> = [];
  if (maxDays >= 1) options.push({ value: "24h", label: "24 hours" });
  if (maxDays >= 7) options.push({ value: "7d", label: "7 days" });
  if (maxDays >= 30) options.push({ value: "30d", label: "30 days" });
  options.push({ value: "all", label: "All available" });
  return options;
}

function AppOverviewIssues({
  application,
  issues,
  error,
  hasData,
  visibility,
  truncated,
  onOpenResource,
}: {
  application: Pick<AppRow, "key" | "name">;
  issues: Issue[];
  error: unknown;
  hasData: boolean;
  visibility?: IssuesResponse["visibility"];
  truncated: boolean;
  onOpenResource: (resource: SelectedResource) => void;
}) {
  if (error && !hasData) {
    return (
      <AppOverviewIssuesState
        headline="Issues unavailable"
        body={
          error instanceof Error
            ? error.message
            : "Radar could not load issues for this application."
        }
      />
    );
  }

  if (!error && !visibility?.impact && !truncated && issues.length === 0) return null;

  const navigate = (ref: IssueResourceRef) => {
    onOpenResource({
      kind: kindToPluralWithGroup(ref.kind, ref.group ?? ""),
      namespace: ref.namespace ?? "",
      name: ref.name,
      group: ref.group ?? "",
    });
  };

  return (
    <section className="space-y-2">
      {error ? (
        <AppOverviewIssuesState
          headline="Issue refresh failed"
          body="Showing the last successful result for this application."
        />
      ) : visibility?.impact && (
        <AppOverviewIssuesState
          headline={issues.length ? "Issue visibility is limited" : "No visible issues"}
          body={`${visibility.impact} Results may be incomplete.`}
        />
      )}
      {truncated && (
        <AppOverviewIssuesState
          headline="Issue results are incomplete"
          body="Radar reached the issue limit for these namespaces. Some issues for this application may be missing."
        />
      )}
      {issues.length > 0 && (
        <IssuesView application={application} anyData issues={issues} onResourceClick={navigate} />
      )}
    </section>
  );
}

function AppOverviewIssuesState({
  headline,
  body,
}: {
  headline: string;
  body: string;
}) {
  return (
    <section className="rounded-lg border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
      <div className="flex items-start gap-3">
        <AlertTriangle
          className={`mt-0.5 h-4 w-4 shrink-0 ${SEVERITY_TEXT.warning}`}
          aria-hidden
        />
        <div className="min-w-0">
          <h2 className="text-sm font-semibold text-theme-text-primary">
            {headline}
          </h2>
          <p className="mt-0.5 text-sm text-theme-text-secondary">{body}</p>
        </div>
      </div>
    </section>
  );
}

export function appIssuesForApplication(
  issues: Issue[],
  app: Pick<AppRow, "key" | "workloads">,
  inventory: AppRow[],
  completeInventory: boolean,
): Issue[] {
  if (issues.length === 0) return [];
  const ownerForIssue = buildIssueAppIndex(inventory, { complete: completeInventory });
  const workloads = app.workloads;
  const workloadKeys = new Set(workloads.map(workloadIssueKey));
  const out: Issue[] = [];
  const seen = new Set<string>();
  for (const issue of issues) {
    // Diagnostic evidence can show that an issue affects this app even when
    // the queue cannot attribute ownership to a single application.
    if (
      ownerForIssue(issue)?.key !== app.key &&
      !issueRefs(issue).some((ref) => workloadKeys.has(issueRefKey(ref)))
    ) continue;
    if (seen.has(issue.id)) continue;
    seen.add(issue.id);
    out.push(issue);
  }
  return out;
}

function workloadIssueKey(workload: AppWorkload): string {
  return `${canonicalResourceGroup(workload.kind, workload.group) ?? "?"}|${workload.kind.toLowerCase()}|${workload.namespace}|${workload.name}`;
}

function issueRefKey(ref: IssueResourceRef): string {
  return `${canonicalResourceGroup(ref.kind, ref.group) ?? "?"}|${ref.kind.toLowerCase()}|${ref.namespace ?? ""}|${ref.name}`;
}

function issueRefs(issue: Issue): IssueResourceRef[] {
  const refs: IssueResourceRef[] = [subjectRef(issue)];
  if (issue.owner) refs.push(issue.owner);
  if (issue.incident_parent?.ref) refs.push(issue.incident_parent.ref);
  for (const member of issue.members ?? []) refs.push(memberRef(issue, member));
  for (const fact of issue.diagnostic_context?.facts ?? []) {
    refs.push(...(fact.refs ?? []));
    for (const related of fact.related_issues ?? []) refs.push(related.ref);
  }
  return refs;
}
