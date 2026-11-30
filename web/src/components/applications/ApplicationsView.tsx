import { useCallback, useEffect, useMemo, useState } from "react";
import { useLocation, useNavigate, useSearchParams } from "react-router-dom";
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
  worstHealth,
  ApplicationEnvironmentsView,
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
  type AppEnvIssues,
  type AppEnvironmentChange,
  type AppEnvironmentTab,
  baselineEnv,
  envRank,
  type SelectedAppWorkload,
  type SelectedResource,
} from "@skyhook-io/k8s-ui";
import { buildIssueAppIndex } from "@skyhook-io/k8s-ui/components/issues";
import { AlertTriangle, Boxes } from "lucide-react";
import { SEVERITY_TEXT } from "@skyhook-io/k8s-ui/utils/badge-colors";
import {
  applicationHistoryQuery,
  useApplicationHistory,
  useApplications,
  useGitOpsTree,
  useHelmRelease,
  useIssues,
  useTopology,
  type IssuesResponse,
} from "../../api/client";
import { useConnection } from "../../context/ConnectionContext";
import { useTimelineSource } from "../../context/TimelineSource";
import { apiVersionToGroup, kindToPluralWithGroup, relatedResourcePath, withCrossViewParams } from "../../utils/navigation";
import { supportsWorkloadSource, useWorkloadSources, workloadSourceTargetKey, type WorkloadSourcesUnavailable } from "../../api/workloadSource";
import { useQueries } from "@tanstack/react-query";
import { WorkloadView } from "../workload/WorkloadView";
import { ApplicationCostTab } from "../cost/ApplicationCostTab";
import { ArgoSyncDetails } from "./ArgoSyncDetails";
import { WorkloadRevisionsButton } from "../workload/WorkloadRevisionsButton";
import { useTimelineRetentionNote } from "../../context/TimelineCustomization";
import { isOpenCostWorkloadKind } from "../cost/kinds";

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
      params.delete("run");
      params.delete("appGroup");
      setSearchParams(params);
    },
    [searchParams, setSearchParams],
  );
  // An app running in several environments: open it across all of them,
  // keyed by its identity so the link survives any one instance going away.
  const selectGroup = useCallback(
    (memberKey: string) => {
      const identity = apps.find((a) => a.key === memberKey)?.identity?.key;
      if (!identity) return selectApp(memberKey);
      const params = new URLSearchParams(searchParams);
      for (const p of ["app", "view", "workload", "tab", "run"]) params.delete(p);
      params.set("appGroup", identity);
      setSearchParams(params);
    },
    [apps, searchParams, selectApp, setSearchParams],
  );
  const groupKey = searchParams.get("appGroup");
  const group = useMemo(() => identityGroup(groupKey, apps), [apps, groupKey]);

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
  // An all-environments link whose app no longer runs in two environments:
  // open the one left, or drop the link.
  useEffect(() => {
    if (!groupKey || group || !query.isSuccess) return;
    const params = new URLSearchParams(searchParams);
    params.delete("appGroup");
    const only = apps.find((a) => a.identity?.key === groupKey);
    if (only) params.set("app", only.key);
    setSearchParams(params, { replace: true });
  }, [apps, group, groupKey, query.isSuccess, searchParams, setSearchParams]);

  if (groupKey && group) {
    return (
      <AppEnvironmentsRoute
        siblings={group}
        apps={apps}
        completeInventory={namespaces.length === 0 && query.data?.access?.restricted === false}
        onBack={() => selectApp(null)}
      />
    );
  }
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
        onSelectGroup={selectGroup}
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
  const location = useLocation();
  const environmentAutoPicked = (location.state as { environmentAutoPicked?: boolean } | null)?.environmentAutoPicked === true;
  useEffect(() => {
    if (app.identity?.key) rememberEnvironment(app.identity.key, app.key);
  }, [app.identity?.key, app.key]);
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
    const sibs = identitySiblings(app, apps);
    if (!sibs) return null;
    const newest = (a: AppRow) =>
      (a.versions ?? []).reduce<string | undefined>(
        (best, v) => (!best || compareVersions(v, best) === 1 ? v : best),
        undefined,
      ) ?? a.appVersion;
    const envs = sibs.map((a) => ({
      appKey: a.key,
      name: a.name,
      env: a.identity!.env,
      health: healthOf(a.health),
      version: newest(a),
      confidence: a.identity!.confidence,
      evidence: a.identity!.evidence,
    }));
    return [
      { appKey: ALL_ENVIRONMENTS_KEY, name: "All environments", env: "All environments", aggregate: true, health: worstHealth(envs.map((e) => e.health)) },
      ...envs,
    ];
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
  const environmentCode = useEnvironmentCode(codeApps);

  // Position-preserving env switch: carry the selected workload + tab into the
  // sibling when a matching workload exists there (exact kind+name, else the
  // env-affix-stripped stem); otherwise land on the instance overview and say
  // the workload wasn't found.
  const switchInstance = useCallback(
    (targetKey: string) => {
      if (targetKey === ALL_ENVIRONMENTS_KEY) {
        if (!app.identity?.key) return;
        const params = new URLSearchParams(searchParams);
        for (const p of INSTANCE_PARAMS) params.delete(p);
        params.set("appGroup", app.identity.key);
        setSearchParams(params);
        return;
      }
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
  const codeChangesNote = historyTimelineQuery.isError
    ? "Recorded code changes could not be loaded."
    : [
        "Code rows are changes to the running code this Radar recorded while it was running; deliveries from before then may have changed code too.",
        historyTimelineQuery.truncated ? "Older events are not loaded, so earlier code changes may be missing." : null,
        timelineSource.capabilities.mode === "retained" && (historyTimelineQuery.coverage?.length ?? 0) > 0
          ? "Recording coverage is incomplete for part of this range."
          : null,
      ].filter(Boolean).join(" ");
  const renderDeploys = deliverySource && (deliveryRecords.length > 0 || requestedDeploys)
    ? () => <ApplicationDeploys source={deliverySource} records={deliveryRecords} loading={historyQuery.isLoading} unavailable={historyQuery.isError} partialSources={partialSources} onOpenSource={openSource} codeChanges={codeChanges} multiWorkload={appWorkloads.length > 1} codeChangesNote={codeChangesNote} />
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
        showEnvironmentsPanel={false}
        environmentPicker="title"
        highlightEnvironmentPicker={environmentAutoPicked}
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

function sourceWorkloadsOf(a: AppRow) {
  return a.workloads.filter((w) => supportsWorkloadSource(kindToPluralWithGroup(w.kind, w.group ?? ""), w.group));
}

const CODE_UNAVAILABLE_NOTE: Record<WorkloadSourcesUnavailable, string> = {
  unsupported: "Needs a newer Radar to read code",
  too_many: "Too many workloads to read code for",
};

// Which code each environment instance runs, from the per-workload source route.
// Always one entry per app, so health and navigation survive when code can't be read.
function useEnvironmentCode(codeApps: AppRow[]): AppCodeEnv[] {
  const codeTargets = useMemo(
    () => codeApps.flatMap((a) => sourceWorkloadsOf(a).map((w) => ({ kind: w.kind, group: w.group, namespace: w.namespace, name: w.name }))),
    [codeApps],
  );
  const { reads, unavailable } = useWorkloadSources(codeTargets);
  return useMemo<AppCodeEnv[]>(() => {
    return codeApps.map((a) => {
      const supported = sourceWorkloadsOf(a);
      const rollout = rolloutSummaryForApps([a]);
      const { ready, desired } = servingReadiness(a.workloads);
      const codeNote = unavailable
        ? CODE_UNAVAILABLE_NOTE[unavailable]
        : supported.length === 0
          ? "Radar doesn't read code for these workload kinds"
          : undefined;
      return summarizeEnv({
        appKey: a.key,
        env: a.identity?.env ?? a.name,
        health: a.health,
        ready,
        desired,
        codeNote,
        version: a.appVersion || [...new Set((a.versions ?? []).filter(Boolean))].sort().join(", "),
        complete: supported.length === a.workloads.length,
        rolloutNote: a.workloads.some((w) => w.rollout?.phase === "stalled") ? rollout?.label : undefined,
        workloads: unavailable
          ? []
          : supported.map((w) => {
              const workload = { kind: w.kind, group: w.group, namespace: w.namespace, name: w.name };
              const read = reads.get(workloadSourceTargetKey(workload)) ?? { status: "loading" as const };
              return { workload, ...read };
            }),
        stale: supported.some((w) => {
          const read = reads.get(workloadSourceTargetKey(w));
          return read?.status === "ready" && read.stale === true;
        }),
      });
    });
  }, [codeApps, reads, unavailable]);
}

// The environment instances of one logical app, ladder-ordered. Null when the
// app runs in fewer than two.
function identityGroup(identityKey: string | null, apps: AppRow[]): AppRow[] | null {
  if (!identityKey) return null;
  const sibs = apps.filter((a) => a.identity?.key === identityKey);
  if (sibs.length < 2) return null;
  const order = orderEnvs(sibs.map((a) => a.identity!.env));
  return [...sibs].sort(
    (a, b) => order.indexOf(a.identity!.env) - order.indexOf(b.identity!.env) || a.name.localeCompare(b.name),
  );
}

function identitySiblings(app: AppRow, apps: AppRow[]): AppRow[] | null {
  return identityGroup(app.identity?.key ?? null, apps);
}

const ALL_ENVIRONMENTS_KEY = "__all-environments__";

// Params that belong to one environment's page and must not carry into another scope.
const INSTANCE_PARAMS = ["app", "view", "workload", "tab", "run"] as const;

// The environment last opened for each app in this browser tab, so a tab chosen
// on the all-environments page opens where the user just was.
const LAST_ENVIRONMENT_PREFIX = "radar.app-environment:";

function rememberEnvironment(identityKey: string, appKey: string) {
  try {
    sessionStorage.setItem(LAST_ENVIRONMENT_PREFIX + identityKey, appKey);
  } catch {
    // Storage unavailable: tabs fall back to the baseline environment.
  }
}

function rememberedEnvironment(identityKey: string): string | null {
  try {
    return sessionStorage.getItem(LAST_ENVIRONMENT_PREFIX + identityKey);
  } catch {
    return null;
  }
}

function appHistoryNamespacesOf(a: AppRow): string[] {
  const ns = new Set(a.workloads.map((w) => w.namespace).filter(Boolean));
  if (a.sourceRef?.namespace) ns.add(a.sourceRef.namespace);
  return [...ns].sort();
}

function issueNamespacesOf(a: AppRow, completeInventory: boolean): string[] {
  const ns = new Set(a.workloads.map((w) => w.namespace).filter(Boolean));
  if (completeInventory) {
    for (const [field] of appRelationshipFields) {
      for (const ref of a.relationships?.[field] ?? []) {
        if (ref.namespace && !ref.state) ns.add(ref.namespace);
      }
    }
  }
  return [...ns];
}

// The "All environments" scope of an app that runs in several: what runs
// where, each environment's state and issues, and recent deliveries and code
// changes in any of them.
function AppEnvironmentsRoute({
  siblings,
  apps,
  completeInventory,
  onBack,
}: {
  siblings: AppRow[];
  apps: AppRow[];
  completeInventory: boolean;
  onBack: () => void;
}) {
  const [searchParams, setSearchParams] = useSearchParams();
  const timelineSource = useTimelineSource();
  const environmentCode = useEnvironmentCode(siblings);

  // Issues: one read over every environment's namespaces, attributed per app.
  const issueNamespaces = useMemo(
    () => [...new Set(siblings.flatMap((a) => issueNamespacesOf(a, completeInventory)))].sort(),
    [completeInventory, siblings],
  );
  const issuesQuery = useIssues(issueNamespaces);
  const issueLists = useMemo(() => {
    const out = new Map<string, Issue[]>();
    const all = issuesQuery.data?.issues ?? [];
    for (const a of siblings) out.set(a.key, appIssuesForApplication(all, a, apps, completeInventory));
    return out;
  }, [apps, completeInventory, issuesQuery.data, siblings]);
  const issues = useMemo(() => {
    const out = new Map<string, AppEnvIssues | null>();
    const data = issuesQuery.data;
    const truncated = !!data && (data.total_matched ?? data.issues.length) > data.issues.length;
    const incomplete = issuesQuery.error
      ? "The last refresh failed; showing the previous result."
      : data?.visibility?.impact
        ? `${data.visibility.impact} Results may be incomplete.`
        : truncated
          ? "Radar reached the issue limit for these namespaces; some issues may be missing."
          : undefined;
    for (const a of siblings) {
      if (!data) {
        out.set(a.key, issuesQuery.error ? { error: issuesQuery.error.message } : null);
        continue;
      }
      const list = issueLists.get(a.key) ?? [];
      out.set(a.key, { count: list.length, critical: list.filter((i) => i.severity === "critical").length, incomplete });
    }
    return out;
  }, [issueLists, issuesQuery.data, issuesQuery.error, siblings]);

  // Deliveries: each environment's GitOps/Helm source history.
  const historyResults = useQueries({
    queries: siblings.map((a) => applicationHistoryQuery(a.key, appHistoryNamespacesOf(a))),
  });
  // Code changes: the timeline's recorded RunningCodeChanged rows, bounded.
  const retained = timelineSource.capabilities.mode === "retained";
  const namespaces = useMemo(
    () => [...new Set(siblings.flatMap((a) => a.workloads.map((w) => w.namespace)).filter(Boolean))].sort(),
    [siblings],
  );
  const events = timelineSource.useEvents({
    namespaces,
    timeRange: retained ? "7d" : "all",
    filter: "all",
    includeManaged: true,
    limit: APPLICATION_HISTORY_EVENT_LIMIT,
    enabled: namespaces.length > 0,
  });
  const changes = useMemo<AppEnvironmentChange[]>(() => {
    const out: AppEnvironmentChange[] = [];
    siblings.forEach((a, i) => {
      const env = a.identity?.env ?? a.name;
      const history = historyResults[i]?.data;
      for (const record of applicationDeliveryRecords(history)) {
        if (history?.sourceRef) out.push({ kind: "delivery", env, appKey: a.key, record, source: history.sourceRef });
      }
      for (const change of appCodeChangesFromEvents(events.data ?? [], a.workloads)) {
        out.push({ kind: "code", env, appKey: a.key, change });
      }
    });
    return out.sort((x, y) => Date.parse(changeTime(y)) - Date.parse(changeTime(x)));
  }, [events.data, historyResults, siblings]);
  const changesNotes = [
    events.isError ? "Recorded code changes could not be loaded." : null,
    historyResults.some((r) => r.isError) ? "Delivery history could not be loaded for some environments." : null,
    events.truncated ? "Older events aren't loaded, so earlier code changes may be missing." : null,
    retained
      ? "Code changes from the last 7 days."
      : "Code changes are recorded while Radar runs; earlier deliveries may have changed code too.",
  ].filter((n): n is string => !!n);

  const instances = useMemo<AppIdentityInstance[]>(() => {
    const envs = siblings.map((a) => ({ appKey: a.key, name: a.name, env: a.identity!.env, health: healthOf(a.health), confidence: a.identity!.confidence, evidence: a.identity!.evidence }));
    return [
      { appKey: ALL_ENVIRONMENTS_KEY, name: "All environments", env: "All environments", aggregate: true, health: worstHealth(envs.map((e) => e.health)) },
      ...envs,
    ];
  }, [siblings]);
  const openEnvironment = useCallback(
    (key: string, tab?: "deploys") => {
      if (key === ALL_ENVIRONMENTS_KEY) return;
      const params = new URLSearchParams(searchParams);
      for (const p of INSTANCE_PARAMS) params.delete(p);
      params.delete("appGroup");
      params.set("app", key);
      if (tab) params.set("tab", tab);
      setSearchParams(params);
    },
    [searchParams, setSearchParams],
  );
  const first = siblings[0];
  const openTab = (tab: AppEnvironmentTab) => {
    const identity = first.identity?.key;
    const remembered = identity ? rememberedEnvironment(identity) : null;
    const target =
      siblings.find((a) => a.key === remembered)?.key ??
      baselineEnv(environmentCode, envRank)?.appKey ??
      siblings[0].key;
    const params = new URLSearchParams(searchParams);
    for (const p of INSTANCE_PARAMS) params.delete(p);
    params.delete("appGroup");
    params.set("app", target);
    const app = siblings.find((a) => a.key === target);
    const singleWorkload = app?.workloads.length === 1;
    if (tab === "deploys" || singleWorkload) params.set("tab", tab);
    else params.set("view", tab);
    setSearchParams(params, { state: { environmentAutoPicked: true } });
  };
  return (
    <ApplicationEnvironmentsView
      name={first.identity!.key}
      identityKey={first.identity?.key}
      instances={instances}
      aggregateKey={ALL_ENVIRONMENTS_KEY}
      envs={environmentCode}
      issues={issues}
      issueLists={issueLists}
      changes={changes}
      changesLoading={events.isLoading || historyResults.some((r) => r.isLoading)}
      changesNotes={changesNotes}
      multiWorkload={siblings.some((a) => a.workloads.length > 1)}
      apps={siblings}
      costAvailable={siblings.some((a) => a.workloads.some((w) => isOpenCostWorkloadKind(w.kind)))}
      onSwitch={openEnvironment}
      onOpenTab={openTab}
      onBack={onBack}
    />
  );
}

function changeTime(c: AppEnvironmentChange): string {
  return c.kind === "code" ? c.change.timestamp : c.record.timestamp ?? "";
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
