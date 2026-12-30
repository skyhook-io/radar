import { orderById } from "../shared/order-by-id";
import {
  createContext,
  Fragment,
  useContext,
  useMemo,
  useState,
  useCallback,
  useEffect,
  useRef,
  type ReactElement,
  type ReactNode,
} from "react";
import {
  AlertTriangle,
  Activity,
  ArrowLeft,
  Boxes,
  ChevronDown,
  Clock3,
  Coins,
  Cpu,
  ExternalLink,
  GitCommit,
  History,
  Layers,
  Radio,
  RefreshCw,
  Search,
} from "lucide-react";
import { clsx } from "clsx";
import type { ResourceRef, Topology, TopologyNode } from "../../types";
import argoCdLogo from "../../assets/gitops/argocd.png";
import fluxLogo from "../../assets/gitops/flux.svg";
import { StatusDot, mapHealthToTone } from "../ui/status-tone";
import { Tooltip } from "../ui/Tooltip";
import { TruncatedText } from "../ui/TruncatedText";
import { useAnimatedUnmount } from "../../hooks/useAnimatedUnmount";
import {
  TRANSITION_MENU,
  overlayExitMs,
  overlayTransitionStyle,
} from "../../utils/animation";
import { EmptyState } from "../ui/EmptyState";
import { ResourceRefBadge } from "../ui/drawer-components";
import { TopologyGraph } from "../topology/TopologyGraph";
import { pluralize } from "../../utils/pluralize";
import { canonicalResourceGroup } from "../../utils/api-resources";
import { kindToPluralWithGroup, refToSelectedResource } from "../../utils/navigation";
import {
  batchRunParentNodes,
  tagWorkloadOwnership,
  seedNodeIds,
  ownershipOf,
  topologyNodeResourceKind,
  workloadKey,
  type NeighborhoodSeed,
} from "../../utils/topology-neighborhood";
import {
  workloadHue,
  NEUTRAL_OWNER,
  type WorkloadFocus,
} from "../../utils/workload-colors";
import { getTopologyIcon } from "../../utils/resource-icons";
import { getKindLabel } from "../../utils/api-resources";
import {
  type AppRow,
  type AppHistory,
  type HostManagedSource,
  type AppSourceRef,
  type AppWorkload,
  type AppBatchActivity,
  type AppHealth,
  type AppHostStatus,
  CHIP,
  CHIP_TONE,
  HEALTH_META,
  healthOf,
  namespaceOf,
  namespacesOf,
  resolveEnv,
  identityEnvInferred,
  workloadClassOf,
  classCompositionOf,
  batchSignalForApp,
  batchActivityForApp,
  batchRuntimeForApp,
  rolloutSummaryForApps,
  rolloutDisplayHealth,
  applicationDisplayHealth,
  sourceReportedHealth,
  sourceSyncHealth,
  servingReadiness,
  resolveAppWorkloadSelection,
  worstHealth,
  appGroupLagMessage,
  compareVersions,
  appSourceLabel,
  overlayProvenance,
  summarizeAppAccelerators,
  formatAppAcceleratorLabel,
} from "../../utils/applications";
import { PaneLoader } from "../ui/PaneLoader";
import { formatRelativeAgeTime, midTruncate } from "../../utils/format";
import { DeliveryRecord, gitOpsManagerOfSource, historyStatusTone, sourceObjectLabel } from "./ApplicationDeploys";
import type { WorkloadExtraTab } from "../workload/WorkloadView";
import { AppIdentityTooltip, VersionTooltip, RolloutSummaryTooltip } from "./AppTooltips";
import { AppEnvironmentsPanel, AppCodeFact, WorkloadCommits } from "./AppCodeAcrossEnvs";
import { ApproximateTimeMarker, CodeChangeBadge, CodeSetterNote } from "../code/CodeChangeBadge";
import { formatRepoDisplayName } from "../../utils/git-provider-urls";
import { versionListLabel } from "./AppChips";
import { commitRepoLabel, envCommitLabel, tagIsCommit, showTagsAsVersion, type AppCodeEnv, type AppCodeWorkloadRef, type GitOpsManager } from "../../utils/app-code";
import {
  ProvenanceBadge,
  ClassBadge,
  CategoryChip,
  VersionInfo,
  BatchSignalChip,
} from "./AppChips";
import { ReadyBar } from "./ReadyBar";
import {
  collapseStableReplicaSets,
  layerDeploymentInventory,
  topologyGroup,
  type DeploymentInventory,
  type DeploymentTopologyLayer,
} from "../../utils/application-topology";
import {
  buildApplicationHistoryItems,
  type ApplicationHistoryCategory,
  type ApplicationHistoryItem,
  type ApplicationHistoryRange,
} from "../../utils/application-history";

// ApplicationDetail owns the application chrome and scope switcher. The selected
// scope decides the one tab row shown in the detail pane: app scope gets
// Overview/Topology/History; workload scope delegates to the host's WorkloadView.

export type SelectedAppWorkload = NeighborhoodSeed;

/** An entry in the application's environment switcher. */
export interface AppIdentityInstance {
  /** The host's stable key for this instance. */
  appKey: string;
  name: string;
  env: string;
  /** Secondary text beside the environment, such as the cluster. Instances sharing an environment show their names instead. */
  detail?: string;
  health: AppHealth;
  /** Cluster-reported version (image tag or app version label) used to compare promotion across environments. */
  version?: string;
  /** Configured version shown when the cluster-reported version is unknown. */
  configuredVersion?: string;
  confidence?: string;
  evidence?: string;
  count?: number;
  /** Stands for every environment at once (e.g. "All environments"): shown first, never counted as one. */
  aggregate?: boolean;
}

/** Workload selection is either fully controlled (key + callback, the host
 *  wires it to the URL so back/forward works) or fully internal — providing
 *  only half silently freezes the selector, so the types forbid it. A key (see
 *  `workloadKey`) selects a workload scope; `null` asks for application scope,
 *  which a single-workload app does not have — there the component resolves to
 *  the sole workload regardless. See `rawSelected`. */
type SelectionProps =
  | {
      selectedWorkloadKey: string | null;
      onSelectWorkload: (
        key: string | null,
        options?: AppWorkloadSelectionOptions,
      ) => void;
    }
  | { selectedWorkloadKey?: undefined; onSelectWorkload?: undefined };

export interface AppWorkloadSelectionOptions {
  /** A WorkloadView tab ID to open as part of selecting the workload. */
  tab?: string;
  /** Replace the current history entry when clearing a stale workload link. */
  replace?: boolean;
}

/** Built-in application IDs. `history` is displayed as Timeline. Cost has its own selection props. */
export type ApplicationView = "overview" | "deploys" | "topology" | "history";

/** A built-in view, or the id of one of the host's `extraViews`. */
export type ApplicationDetailView = ApplicationView | (string & {});
// Hosts with extraViews pass this callback. Consumers that compile this source
// without strictNullChecks can't narrow the props union to it, hence the casts.
type SelectDetailView = (view: ApplicationDetailView, options?: { replace?: boolean }) => void;

/** A host-supplied app tab. Extra tabs follow the built-ins and Cost by default, before `viewOrder` is applied. */
export interface ApplicationExtraView {
  /** Empty and reserved IDs are ignored. The first registration of each other ID wins.
   *  Reserved even when hidden: `overview`, `deploys`, `topology`, `history`, and `cost`. */
  id: string;
  label: string;
  /** The shell renders this content inside a padded scroll container. */
  render: () => ReactNode;
}

const DEFAULT_APPLICATION_VIEW: ApplicationView = "overview";

const APPLICATION_VIEWS: Array<{
  id: ApplicationView;
  label: string;
}> = [
  { id: "overview", label: "Overview" },
  { id: "deploys", label: "Deploys" },
  { id: "topology", label: "Topology" },
  { id: "history", label: "Timeline" },
];

const ALL_BUILT_IN_VIEWS = APPLICATION_VIEWS.map(({ id }) => id);

function isBuiltInApplicationView(view: ApplicationDetailView): view is ApplicationView {
  return APPLICATION_VIEWS.some((v) => v.id === view);
}

/** Tabs to forward to the host's WorkloadView. This carries the application
 *  Deploys destination for a single-workload app when Deploys is offered. */
export interface AppWorkloadRenderContext {
  /** Forward these tabs before distinct host tabs. Contains `deploys` when a
   *  single-workload app offers Deploys. */
  extraTabs?: WorkloadExtraTab[];
  /** Show at the top of the workload's Overview tab: a single-workload app's
   *  Environments panel, the same one a multi-workload app shows on its Overview. */
  overviewLead?: ReactNode;
}

type BuiltInViewProps = {
  extraViews?: undefined;
  /** Pair with onSelectView to control the app view. Omit both for internal selection.
   *  Select Cost through costViewSelected. A pending selection defers the fallback. */
  selectedView: ApplicationView;
  /** Called on a tab click or to repair a stale view with history replacement.
   * A click selects application scope, so a URL host clears the workload key in the same navigation. */
  onSelectView: (view: ApplicationView, options?: { replace?: boolean }) => void;
};

type HostViewProps = {
  /** Host-supplied app-level views selected by id. Single-workload apps
   *  open directly on the workload; use WorkloadView `extraTabs` there. */
  extraViews?: ApplicationExtraView[];
  /** Pair with onSelectView to control the app view. Omit both for internal selection.
   *  Select Cost through costViewSelected. A pending selection defers the fallback. */
  selectedView: ApplicationDetailView;
  /** Called on a tab click or to repair a stale view with history replacement.
   * A click selects application scope, so a URL host clears the workload key in the same navigation. */
  onSelectView: (view: ApplicationDetailView, options?: { replace?: boolean }) => void;
};

type ViewProps = BuiltInViewProps | HostViewProps |
  { extraViews?: ApplicationExtraView[]; selectedView?: undefined; onSelectView?: undefined };

type ApplicationDetailBaseProps = {
  app: AppRow;
  onBack: () => void;
  /** Render the host's WorkloadView for the chosen workload. Forward
   *  `context.extraTabs` before the host's distinct tabs. A URL host maps an
   *  active app-level Deploys link to the singleton's `deploys` workload tab. */
  renderWorkload: (
    workload: SelectedAppWorkload,
    context: AppWorkloadRenderContext,
  ) => ReactNode;
  /** Optional host-rendered app-scope Cost view. When absent, no Cost tab is shown. */
  renderCostView?: (props: {
    app: AppRow;
    workloads: AppWorkload[];
    onSelectWorkload: (
      workload: AppWorkload,
      options?: AppWorkloadSelectionOptions,
    ) => void;
  }) => ReactNode;
  costViewSelected?: boolean;
  /** Select Cost in application scope. A URL host clears a pending workload key in the same navigation. */
  onSelectCostView?: () => void;
  /** Allowlist of built-in views, defaulting to all available. Deploys requires renderDeploys
   *  and this allowlist also controls its single-workload tab. renderCostView controls Cost.
   *  Once selection settles, an unavailable view falls back to the first visible non-Cost
   *  tab in display order, or to Cost when it is the only tab. */
  builtInViews?: ApplicationView[];
  /** Delay stale URL repairs while views or workload evidence load. While a
   *  workload link is pending, suppress app-level host content and Deploys content. */
  selectionLoading?: boolean;
  /** Show versions on inline pills. Up to four distinct environments use pills, excluding the aggregate entry.
   *  With more environments, the picker always includes available versions. */
  showEnvironmentVersions?: boolean;
  /** Puts the instance in offline mode. Health is unknown unless the host supplies status.
   *  Live facts and workload scope are hidden. Overview, Topology and Timeline show this notice.
   *  Deploys and extra views can still render in app scope. A pending workload link takes
   *  precedence and shows the notice until it can resolve. Omit or pass null or false for live instances. */
  liveUnavailableNotice?: ReactNode;
  /** Render host-scoped operational issues for the app overview. */
  renderOverviewIssues?: () => ReactNode;
  /** Whether the host-scoped issue surface contains current issues. */
  hasOverviewIssues?: boolean;
  /** Resources-view topology spanning the app's namespaces. When present, it
   *  powers the application Topology view and workload hover focus. */
  topology?: Topology;
  /** True while the host's topology fetch is in flight. Without it, a
   *  multi-workload app can briefly show an empty topology while topology loads. */
  topologyLoading?: boolean;
  /** Exact resources reported by the app's Argo CD, Flux, or Helm deployment source. */
  deploymentInventory?: DeploymentInventory;
  /** Open a related (non-workload) resource clicked in the app graph. */
  onNavigateToResource?: (resource: {
    kind: string;
    namespace: string;
    name: string;
    group?: string;
  }) => void;
  /** Open a generated Job or Workflow in the run history of its parent workload. */
  onSelectWorkloadRun?: (
    workload: SelectedAppWorkload,
    run: TopologyNode,
  ) => void;
  /** Switcher entries including the active instance, in the host's display order.
   *  An optional aggregate entry appears first and is excluded from grouping evidence. */
  identityInstances?: AppIdentityInstance[] | null;
  /** Called with the host's stable instance key when the user switches entries. */
  onSwitchInstance?: (appKey: string) => void;
  /** Which code each environment instance runs, keyed by the instances'
   *  `appKey` (summarizeEnv). With several environments, Overview (or a
   *  single-workload app's workload Overview) shows each one's code and state,
   *  and the switcher's tooltips name each commit; with one, the header's Code
   *  fact replaces Version.
   *  Omit when the host can't read workload source. */
  environmentCode?: AppCodeEnv[] | null;
  /** Set to the host's workload-source read limit when the app's environments
   *  have more workloads than it. `environmentCode` then carries each
   *  environment's state without code, and the Environments panel says why
   *  code isn't compared. */
  environmentCodeLimit?: number;
  /** Env tokens the cluster proved (the list derives the same set) — keeps a
   *  ungrouped app's Environment fact consistent between list and detail. */
  discoveredEnvs?: ReadonlySet<string>;
  /** Which instance in `identityInstances` is active, by its `appKey`. Defaults
   *  to `app.key` — correct for the OSS case, where each instance IS a distinct
   *  app row keyed the same way. A host that keys instances on something other
   *  than the app key (e.g. the Cloud fleet keys per cluster, while `app.key`
   *  must stay the logical app key for provenance) passes the active instance's
   *  key here so the switcher marks it. Changing the app or active instance
   *  resets internal selection and remounts the active host view. */
  activeInstanceKey?: string;
  /** Supplies the content for Deploys (`deploys`) in the app shell and the
   *  singleton workload tab. Omit to hide it. In the app shell the renderer
   *  owns its scroll container and can render offline. */
  renderDeploys?: () => ReactNode;
  /** Read-only inspection of a workload's retained revisions. */
  renderWorkloadRevisions?: (workload: AppWorkload) => ReactNode;
  history?: AppHistory;
  historyLoading?: boolean;
  historySourceError?: boolean;
  historyItems?: ApplicationHistoryItem[];
  historyRuntimeLoading?: boolean;
  historyRuntimeError?: boolean;
  historyMode?: "local" | "retained";
  historyRange?: ApplicationHistoryRange;
  historyRangeOptions?: Array<{
    value: ApplicationHistoryRange;
    label: string;
  }>;
  historyCoverageRecordCount?: number;
  historyRuntimeLimited?: boolean;
  // The retained ring itself was row-capped: the OLDEST part of the retention
  // window is not loaded, independent of the per-query event limit.
  historyRingTruncated?: boolean;
  // The host's note about how far back history goes, or the stretch before
  // the limit reads as "no history".
  historyRetentionNote?: ReactNode;
  onHistoryRangeChange?: (range: ApplicationHistoryRange) => void;
  onOpenTimeline?: (timestamp?: string) => void;
  onOpenSource?: (source: AppSourceRef) => void;
  /** Leading element in the header's right-hand cluster, before the health pill. */
  headerActions?: ReactNode;
  /** Host-reported health for the header pill, including offline instances.
   *  For jobs, also hides the duplicate Runtime fact. */
  status?: AppHostStatus;
  /** Overrides the provenance badge’s tier and confidence with the host-managed source label from SOURCE_META. */
  source?: HostManagedSource;
  /** Show the listed tab IDs first, including `cost`. Unlisted tabs follow in their
   *  default order (built-ins, Cost, then extraViews in host order). */
  viewOrder?: string[];
} & SelectionProps;

export type ApplicationDetailProps = ApplicationDetailBaseProps & ViewProps;

function ContextFact({
  label,
  children,
}: {
  label: string;
  children: ReactNode;
}) {
  return (
    <div className="flex min-w-0 items-baseline gap-1.5">
      <span className="text-[10px] uppercase tracking-wide text-theme-text-tertiary">
        {label}
      </span>
      <span className="min-w-0 truncate text-xs text-theme-text-secondary">
        {children}
      </span>
    </div>
  );
}

function collapseIdentityInstances(
  instances: AppIdentityInstance[],
  activeKey: string,
): AppIdentityInstance[] {
  const byEnv = new Map<string, AppIdentityInstance[]>();
  for (const inst of instances) {
    byEnv.set(inst.env, [...(byEnv.get(inst.env) ?? []), inst]);
  }
  return Array.from(byEnv.values()).map((group) => {
    const active = group.find((i) => i.appKey === activeKey);
    const newest = group.reduce<AppIdentityInstance | undefined>(
      (best, inst) => {
        if (!best) return inst;
        return compareDefinedVersions(inst.version, best.version) === 1
          ? inst
          : best;
      },
      undefined,
    );
    const display = active ?? newest ?? group[0];
    return {
      ...display,
      health: worstHealth(group.map((inst) => inst.health)),
      version: newest?.version,
      count: group.length,
    };
  });
}

function compareDefinedVersions(
  a: string | undefined,
  b: string | undefined,
): number {
  if (!a && !b) return 0;
  if (a && !b) return 1;
  if (!a || !b) return -1;
  return compareVersions(a, b) ?? 0;
}

const WorkloadRevisionsContext = createContext<ApplicationDetailProps["renderWorkloadRevisions"]>(undefined);

// Give inline callbacks a contextual type for each tab registration shape.
export function ApplicationDetail(props: ApplicationDetailBaseProps & BuiltInViewProps): ReactElement;
export function ApplicationDetail(props: ApplicationDetailBaseProps & HostViewProps & { extraViews: ApplicationExtraView[] | undefined }): ReactElement;
export function ApplicationDetail(props: ApplicationDetailProps): ReactElement;
export function ApplicationDetail({
  app,
  onBack,
  renderWorkload,
  renderCostView,
  costViewSelected,
  onSelectCostView,
  extraViews,
  builtInViews,
  selectionLoading = false,
  showEnvironmentVersions = false,
  liveUnavailableNotice,
  renderOverviewIssues,
  hasOverviewIssues,
  topology,
  topologyLoading,
  deploymentInventory,
  onNavigateToResource,
  onSelectWorkloadRun,
  identityInstances,
  environmentCode,
  environmentCodeLimit,
  onSwitchInstance,
  discoveredEnvs,
  activeInstanceKey,
  renderDeploys,
  renderWorkloadRevisions,
  history,
  historyLoading,
  historySourceError,
  historyItems,
  historyRuntimeLoading,
  historyRuntimeError,
  historyMode,
  historyRange,
  historyRangeOptions,
  historyCoverageRecordCount,
  historyRuntimeLimited,
  historyRingTruncated,
  historyRetentionNote,
  onHistoryRangeChange,
  onOpenTimeline,
  onOpenSource,
  headerActions,
  status,
  source,
  viewOrder,
  selectedWorkloadKey,
  onSelectWorkload,
  selectedView,
  onSelectView,
}: ApplicationDetailProps) {
  const unavailable = typeof liveUnavailableNotice === "boolean" ? null : liveUnavailableNotice || null;
  // Stable order regardless of API ordering: rail rows and the per-workload
  // color assignment both follow this array, so an order flap between
  // refetches must not reshuffle rows or reassign a workload's hue.
  const workloads = useMemo(
    () =>
      [...(app.workloads ?? [])].sort(
        (a, b) =>
          a.name.localeCompare(b.name) ||
          a.kind.localeCompare(b.kind) ||
          a.namespace.localeCompare(b.namespace),
      ),
    [app.workloads],
  );
  const workloadClass = workloadClassOf(app.workload_class);
  const batchRuntime = batchRuntimeForApp(app);
  const rolloutSummary = useMemo(
    () => rolloutSummaryForApps([{ ...app, workloads }]),
    [app, workloads],
  );
  const overall = status?.health ?? (unavailable == null ? applicationDisplayHealth(app) : "unknown");
  const verdictTone = HEALTH_META[overall].pill;
  const verdictLabel =
    status?.label ??
    (!status && unavailable == null && workloadClass === "job" && overall === batchRuntime.health
      ? batchRuntime.label
      : HEALTH_META[overall].label);
  const versions = useMemo(
    () => Array.from(new Set((app.versions || []).filter(Boolean))),
    [app.versions],
  );
  const { ready, desired } = servingReadiness(workloads);
  // The environment on screen: its verified commits fill the Code fact and the
  // Workloads table's Code column. Version (tags) is shown beside it, not replaced.
  const viewedCode = unavailable == null
    ? environmentCode?.find((e) => e.appKey === (activeInstanceKey ?? app.key)) ??
      (environmentCode?.length === 1 ? environmentCode[0] : undefined)
    : undefined;
  const restartSignal = unavailable == null ? restartWarning(workloads) : null;
  const batchSignal = unavailable != null || workloadClass === "job" ? null : batchSignalForApp(app);
  // Resolve namespace the same way the list does (the workloads' shared
  // namespace) so env/namespace match across list and detail. Multi-namespace
  // apps get the count, never an arbitrary pick.
  const namespace = namespaceOf(app);
  const namespaces = namespacesOf(app);
  const resolvedEnv = resolveEnv(undefined, namespace, discoveredEnvs);
  const env = app.identity?.env ?? resolvedEnv.env;
  const inferred = app.identity
    ? identityEnvInferred(app.identity)
    : resolvedEnv.inferred;
  const [internalView, setInternalView] = useState<ApplicationDetailView>(
    DEFAULT_APPLICATION_VIEW,
  );
  const [internalCostSelected, setInternalCostSelected] = useState(false);
  const [internalSelected, setInternalSelected] = useState<string | null>(null);
  const instanceKey = activeInstanceKey ?? app.key;
  const scopeKey = JSON.stringify([app.key, instanceKey]);
  const [selectionScope, setSelectionScope] = useState(scopeKey);
  if (scopeKey !== selectionScope) {
    setSelectionScope(scopeKey);
    setInternalView(DEFAULT_APPLICATION_VIEW);
    setInternalCostSelected(false);
    setInternalSelected(null);
  }
  const hostSelected =
    selectedWorkloadKey !== undefined ? selectedWorkloadKey : internalSelected;
  const { selected: rawSelected, hostKeyIsStale } = useMemo(
    () =>
      resolveAppWorkloadSelection(workloads.map(workloadKey), hostSelected),
    [workloads, hostSelected],
  );
  const requestedView = selectedView ?? internalView;
  const offeredViews = ALL_BUILT_IN_VIEWS.filter(
    (id) => (!builtInViews || builtInViews.includes(id)) && (id !== "deploys" || Boolean(renderDeploys)),
  );
  const deploysOffered = offeredViews.includes("deploys");
  const offeredExtraViews = useMemo(() => {
    const seen = new Set<string>([...ALL_BUILT_IN_VIEWS, "cost", ""]);
    return extraViews?.filter(({ id }) => {
      if (seen.has(id)) return false;
      seen.add(id);
      return true;
    });
  }, [extraViews]);
  const visibleViews = orderById(
    [...offeredViews.map((id) => ({ id })), ...(offeredExtraViews ?? [])],
    viewOrder,
  );
  const requestedViewAvailable = visibleViews.some(({ id }) => id === requestedView);
  const waitingForWorkload = selectedWorkloadKey != null && (selectionLoading || unavailable != null || hostKeyIsStale);
  const unresolvedOfflineView = unavailable != null && selectedView !== undefined && !requestedViewAvailable;
  const renderInstanceDeploys = useCallback(
    () => waitingForWorkload
      ? <PaneLoader label="Loading application views…" className="h-full" />
      : <Fragment key={scopeKey}>{renderDeploys?.()}</Fragment>,
    [renderDeploys, scopeKey, waitingForWorkload],
  );
  const fallbackView = selectionLoading || unresolvedOfflineView ? undefined : visibleViews[0]?.id;
  const resolvedView = waitingForWorkload ? undefined : requestedViewAvailable ? requestedView : fallbackView;
  const activeExtraView = offeredExtraViews?.find(({ id }) => id === resolvedView);
  const activeView = resolvedView && isBuiltInApplicationView(resolvedView)
    ? resolvedView
    : undefined;
  const onlyOfferedCost = visibleViews.length === 0 && !selectionLoading && !unresolvedOfflineView;
  const costSelected = !waitingForWorkload && Boolean(renderCostView) &&
    ((costViewSelected ?? internalCostSelected) || onlyOfferedCost);
  const setView = useCallback(
    (view: ApplicationDetailView) => {
      setInternalCostSelected(false);
      if (extraViews && onSelectView) (onSelectView as SelectDetailView)(view);
      else if (onSelectView && isBuiltInApplicationView(view)) onSelectView(view);
      else if (!onSelectView) {
        if (waitingForWorkload) onSelectWorkload?.(null);
        setInternalView(view);
      }
    },
    [extraViews, onSelectView, onSelectWorkload, waitingForWorkload],
  );
  const selectCostView = useCallback(() => {
    if (!renderCostView) return;
    if (onSelectCostView) onSelectCostView();
    else {
      if (waitingForWorkload) onSelectWorkload?.(null);
      setInternalCostSelected(true);
    }
  }, [onSelectCostView, onSelectWorkload, renderCostView, waitingForWorkload]);
  useEffect(() => {
    if (selectedView === undefined) setInternalView(DEFAULT_APPLICATION_VIEW);
    setInternalCostSelected(false);
  }, [selectedView]);

  const setSelected = useCallback(
    (key: string | null, options?: AppWorkloadSelectionOptions) =>
      onSelectWorkload
        ? onSelectWorkload(key, options)
        : setInternalSelected(key),
    [onSelectWorkload],
  );
  const selectedWorkload = unavailable == null && rawSelected
    ? workloads.find((w) => workloadKey(w) === rawSelected)
    : undefined;
  const singleWorkloadScope = workloads.length === 1 && !!selectedWorkload;
  const appAccelerators = useMemo(
    () => (singleWorkloadScope ? [] : summarizeAppAccelerators(workloads)),
    [singleWorkloadScope, workloads],
  );
  const allAppAcceleratorsGpu = appAccelerators.length > 0 && appAccelerators.every((a) => a.isGpu);
  const envTokens = useMemo(
    () => new Set((identityInstances ?? []).filter((i) => !i.aggregate).map((i) => i.env)),
    [identityInstances],
  );
  // The panel offers this only for the viewed environment; other
  // environments' cells switch with onSwitchInstance.
  const openEnvWorkload = useCallback(
    (env: AppCodeEnv, ref: AppCodeWorkloadRef) => {
      if (env.appKey !== (activeInstanceKey ?? app.key)) return;
      const target = workloads.find((w) =>
        w.kind === ref.kind && w.namespace === ref.namespace && w.name === ref.name &&
        canonicalResourceGroup(w.kind, w.group) === canonicalResourceGroup(ref.kind, ref.group));
      if (target) setSelected(workloadKey(target), { tab: "overview" });
    },
    [activeInstanceKey, app.key, setSelected, workloads],
  );
  const environmentsPanel =
    unavailable == null && identityInstances && identityInstances.length > 1 && environmentCode && environmentCode.length > 1 ? (
      <AppEnvironmentsPanel
        envs={environmentCode}
        viewedKey={activeInstanceKey ?? app.key}
        envTokens={envTokens}
        onSwitch={onSwitchInstance}
        onOpenWorkload={openEnvWorkload}
        notComparedOver={environmentCodeLimit}
      />
    ) : null;
  const workloadContext = useMemo<AppWorkloadRenderContext>(() => {
    if (!singleWorkloadScope) return {};
    return {
      ...(deploysOffered ? { extraTabs: [{
        id: "deploys", label: "Deploys", icon: <History className="h-4 w-4" />,
        after: "overview", availableWhenDeleted: true, render: renderInstanceDeploys,
      }] } : {}),
      ...(environmentsPanel ? { overviewLead: environmentsPanel } : {}),
    };
  }, [singleWorkloadScope, deploysOffered, renderInstanceDeploys, environmentsPanel]);
  useEffect(() => {
    if (selectionLoading || unavailable != null) return;
    // The two controlled selections can live in one URL. Correct one at a time
    // so the host can read the updated URL before making the next correction.
    if (hostKeyIsStale && onSelectWorkload) {
      onSelectWorkload(null, { replace: true });
      return;
    }
    if (selectedWorkload || costSelected || !resolvedView || resolvedView === requestedView) return;
    if (extraViews && onSelectView) (onSelectView as SelectDetailView)(resolvedView, { replace: true });
    else if (onSelectView && isBuiltInApplicationView(resolvedView)) onSelectView(resolvedView, { replace: true });
    else if (!onSelectView) setInternalView(resolvedView);
  }, [costSelected, extraViews, hostKeyIsStale, onSelectView, onSelectWorkload, requestedView, resolvedView, selectedWorkload, selectedWorkloadKey, unavailable, selectionLoading]);
  useEffect(() => {
    if (selectedWorkloadKey === undefined) setInternalSelected(null);
  }, [selectedWorkloadKey]);

  // Hover-focus: the workload (or NEUTRAL_OWNER) whose nodes should stay lit
  // while the rest of the graph dims. Driven by the rail and, reciprocally, by
  // hovering a node.
  const [focusedOwnerId, setFocusedOwnerId] = useState<WorkloadFocus>(null);
  const [expandedReplicaSetOwners, setExpandedReplicaSetOwners] = useState<
    Set<string>
  >(new Set());
  useEffect(() => setExpandedReplicaSetOwners(new Set()), [app.key, instanceKey]);
  const toggleReplicaSets = useCallback((ownerID: string) => {
    setExpandedReplicaSetOwners((current) => {
      const next = new Set(current);
      if (next.has(ownerID)) next.delete(ownerID);
      else next.add(ownerID);
      return next;
    });
  }, []);

  const appSeeds = useMemo(
    () =>
      workloads.map((w) => ({
        kind: w.kind,
        namespace: w.namespace,
        name: w.name,
        group: w.group,
      })),
    [workloads],
  );
  // Neighborhood subgraph + per-workload color/ownership tagging in one pass.
  const composedTopology = useMemo(
    () =>
      topology
        ? collapseStableReplicaSets(topology, expandedReplicaSetOwners)
        : null,
    [topology, expandedReplicaSetOwners],
  );
  const ownership = useMemo(
    () =>
      composedTopology
        ? tagWorkloadOwnership(composedTopology, appSeeds)
        : null,
    [composedTopology, appSeeds],
  );
  const appGraph = ownership?.topology ?? null;
  const deploymentLayer = useMemo(
    () =>
      appGraph && deploymentInventory && app.sourceRef
        ? layerDeploymentInventory(
            appGraph,
            deploymentInventory,
            sourceInventoryLabel(app.sourceRef),
          )
        : null,
    [appGraph, deploymentInventory, app.sourceRef],
  );
  const appGraphFocusId = useMemo(
    () => (topology ? seedNodeIds(topology, appSeeds)[0] : undefined),
    [topology, appSeeds],
  );

  // Hovering a node lights up its owning workload (and the rail row). An
  // unowned node related to exactly ONE workload (a GitOps manager over a
  // single workload here) still focuses that workload, mirroring rail-driven
  // focus. Truly shared nodes clear instead of dimming everything.
  const handleNodeHover = useCallback((node: TopologyNode | null) => {
    if (!node) {
      setFocusedOwnerId(null);
      return;
    }
    const stamp = ownershipOf(node.data);
    setFocusedOwnerId(
      stamp.ownerWorkloadId ??
        (stamp.focusWorkloadIds.length === 1
          ? stamp.focusWorkloadIds[0]
          : NEUTRAL_OWNER),
    );
  }, []);

  // A node click in the app graph either drills into one of the app's workloads
  // (its runtime) or opens a related resource (Service/config/…) via the host.
  const handleAppNodeClick = useCallback(
    (node: TopologyNode) => {
      if (node.data?.sourceInventoryGroup && app.sourceRef) {
        onOpenSource?.(app.sourceRef);
        return;
      }
      const ns = (node.data?.namespace as string) || "";
      const resourceKind = topologyNodeResourceKind(node);
      const group = topologyGroup(node);
      const match = workloads.find(
        (w) =>
          w.kind === resourceKind &&
          canonicalResourceGroup(w.kind, w.group) === canonicalResourceGroup(resourceKind, group) &&
          w.name === node.name &&
          w.namespace === ns,
      );
      if (match) {
        setSelected(workloadKey(match));
        return;
      }
      const parents = appGraph ? batchRunParentNodes(appGraph, node) : [];
      const parentWorkload = parents.flatMap((parent) => {
        const parentNamespace = (parent.data?.namespace as string) || "";
        const parentKind = topologyNodeResourceKind(parent);
        const parentGroup = topologyGroup(parent);
        const workload = workloads.find(
          (candidate) =>
            candidate.kind === parentKind &&
            canonicalResourceGroup(candidate.kind, candidate.group) === canonicalResourceGroup(parentKind, parentGroup) &&
            candidate.name === parent.name &&
            candidate.namespace === parentNamespace,
        );
        return workload ? [workload] : [];
      })[0];
      if (parentWorkload && onSelectWorkloadRun) {
        onSelectWorkloadRun(parentWorkload, node);
        return;
      }
      onNavigateToResource?.({
        kind: kindToPluralWithGroup(resourceKind, group ?? ""),
        namespace: ns,
        name: node.name,
        group,
      });
    },
    [
      app.sourceRef,
      appGraph,
      workloads,
      onNavigateToResource,
      onOpenSource,
      onSelectWorkloadRun,
      setSelected,
    ],
  );

  const appTopology = deploymentLayer?.topology ?? appGraph ?? null;
  const appTopologyAvailable = !!appTopology && appTopology.nodes.length > 0;
  const colorByWorkload = ownership?.colorByWorkload ?? null;

  return (
    <div className="flex min-h-0 w-full flex-1 flex-col bg-theme-base">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2 border-b border-theme-border px-4 py-3 sm:px-6">
        <button
          type="button"
          onClick={onBack}
          className="flex shrink-0 items-center gap-1.5 text-xs text-theme-text-tertiary hover:text-theme-text-primary"
        >
          <ArrowLeft className="h-3.5 w-3.5" aria-hidden /> Applications
        </button>
        <span
          className="hidden h-6 w-px bg-theme-border sm:block"
          aria-hidden
        />
        <span
          className={`flex h-8 w-8 shrink-0 items-center justify-center rounded-md ring-1 ring-inset ${verdictTone}`}
        >
          <Boxes className="h-4 w-4" aria-hidden />
        </span>
        <div className="flex min-w-0 flex-1 items-center gap-2">
          <h1 className="min-w-0 truncate text-xl font-semibold text-theme-text-primary lg:text-2xl">{app.name}</h1>
          {unavailable == null && !singleWorkloadScope && workloads.length > 0 && (
            <>
              <span className="shrink-0 text-theme-text-tertiary">/</span>
              <ApplicationScopeSelector
                workloads={workloads}
                selectedWorkload={selectedWorkload ?? null}
                onSelect={setSelected}
                onFocus={setFocusedOwnerId}
              />
            </>
          )}
        </div>
        <div className="ml-auto flex max-w-full shrink-0 flex-wrap items-center justify-end gap-2">
          {headerActions}
          <span className={`inline-flex items-center gap-2 rounded-md max-w-md min-w-0 px-2.5 py-1 ring-1 ring-inset ${verdictTone}`}>
            <StatusDot tone={mapHealthToTone(overall)} />
            <TruncatedText text={verdictLabel} className="text-sm font-semibold" />
          </span>
          {restartSignal && (
            <Tooltip
              content={`${restartSignal.workload} · ${pluralize(restartSignal.restarts, "restart")}`}
              delay={150}
            >
              <span
                className={`inline-flex items-center rounded-md px-2 py-1 text-xs font-semibold ring-1 ring-inset ${CHIP_TONE.amber}`}
              >
                Pod warning: {restartSignal.reason || "Restarts"} ·{" "}
                {pluralize(restartSignal.restarts, "restart")}
              </span>
            </Tooltip>
          )}
          {/* Amber only on real skew (same image, different tags) — the context
              strip already covers the multi-image "N versions" case neutrally. */}
          {unavailable == null && app.versionSkew && versions.length > 1 && (
            <Tooltip
              content={<VersionTooltip workloads={workloads} />}
              delay={150}
            >
              <span
                className={`inline-flex items-center rounded-md px-2 py-1 font-mono text-xs ring-1 ring-inset ${CHIP_TONE.amber}`}
              >
                {versions.length} versions
              </span>
            </Tooltip>
          )}
        </div>
      </div>

      {/* Context strip */}
      <div className="flex flex-wrap items-center gap-x-5 gap-y-2 border-b border-theme-border px-4 py-2 sm:px-6">
        <ProvenanceBadge
          source={source}
          tier={app.tier}
          appKey={app.key}
          confidence={app.confidence}
        />
        <CategoryChip category={app.category} addonReason={app.addonReason} />
        <ClassBadge
          workloadClass={workloadClass}
          composition={classCompositionOf(app)}
        />
        <BatchSignalChip signal={batchSignal} />
        {singleWorkloadScope && selectedWorkload.name !== app.name && (
          <ContextFact label="Workload">
            <span className="font-mono">
              {selectedWorkload.kind}/{selectedWorkload.name}
            </span>
          </ContextFact>
        )}
        {identityInstances && identityInstances.length > 1 ? (
          // The Environment fact IS the switcher when this app runs in several
          // envs — prominent, in existing header space, no extra row. Inline
          // pills for a handful; a picker beyond that (scales to ~any count).
          <div className="flex min-w-0 items-center gap-1.5">
            <span className="text-[10px] uppercase tracking-wide text-theme-text-tertiary">
              Environment
            </span>
            <EnvSwitcher
              instances={identityInstances}
              identityKey={app.identity?.key}
              activeKey={activeInstanceKey ?? app.key}
              onSwitch={onSwitchInstance}
              showVersions={showEnvironmentVersions}
              code={environmentCode ?? undefined}
            />
          </div>
        ) : env ? (
          <ContextFact label="Environment">
            {inferred ? (
              <Tooltip
                content={`Inferred from namespace "${namespace || env}" — confirm with an environment label.`}
                delay={150}
              >
                <span className="italic">~{env}</span>
              </Tooltip>
            ) : (
              env
            )}
          </ContextFact>
        ) : null}
        {namespace ? (
          <ContextFact label="Namespace">
            <span className="font-mono">{namespace}</span>
          </ContextFact>
        ) : namespaces.length > 1 ? (
          <ContextFact label="Namespaces">
            <Tooltip content={namespaces.join(", ")} delay={150}>
              <span>{namespaces.length} namespaces</span>
            </Tooltip>
          </ContextFact>
        ) : null}
        {unavailable == null && (workloadClass === "job" ? (
          status ? null : <ContextFact label="Runtime">{batchRuntime.label}</ContextFact>
        ) : desired > 0 ? (
          <ContextFact label="Ready"><ReadyBar ready={ready} desired={desired} width="w-16" /></ContextFact>
        ) : null)}
        {unavailable == null && workloadClass !== "job" && rolloutSummary ? (
          <ContextFact label="Runtime">
            <Tooltip content={<RolloutSummaryTooltip summary={rolloutSummary} />} delay={150}>
              <span className="inline-flex items-center gap-1.5">
                <StatusDot tone={mapHealthToTone(rolloutSummary.health)} />
                {rolloutSummary.label}
              </span>
            </Tooltip>
          </ContextFact>
        ) : null}
        {unavailable == null && (app.appVersion || showTagsAsVersion(versions, viewedCode)) && (
          <ContextFact label="Version">
            <VersionInfo app={app} variant="fact" />
          </ContextFact>
        )}
        {viewedCode && viewedCode.status !== "loading" && viewedCode.commits.length > 0 && (
          <ContextFact label="Code">
            <AppCodeFact env={viewedCode} />
          </ContextFact>
        )}
        {unavailable == null && appAccelerators.length > 0 && (
          <ContextFact label={allAppAcceleratorsGpu ? "GPUs" : "Accelerators"}>
            <Tooltip
              content={
                <div className="space-y-1 text-left">
                  <div className="font-medium">Kubernetes accelerator requests (not live utilization)</div>
                  {appAccelerators.map((a) => (
                    <div key={a.resourceKey} className="font-mono text-[11px]">
                      {a.resourceKey}: {formatAppAcceleratorLabel(a)}
                    </div>
                  ))}
                  {appAccelerators.some((a) => a.lowerBound) && (
                    <div className="text-[11px] opacity-80">
                      ≥ indicates lower bound: some workloads&apos; Pods could not be read.
                    </div>
                  )}
                </div>
              }
              delay={150}
            >
              <span className="inline-flex items-center gap-1.5 text-theme-text-primary">
                <Cpu className="h-3.5 w-3.5 shrink-0 text-theme-text-tertiary" aria-hidden />
                <span>{appAccelerators.map((a) => formatAppAcceleratorLabel(a)).join(" · ")}</span>
              </span>
            </Tooltip>
          </ContextFact>
        )}
      </div>

      <div className="min-h-0 flex-1 overflow-hidden bg-theme-base">
        {selectedWorkload ? (
          renderRuntime(scopeKey, selectedWorkload, renderWorkload, workloadContext)
        ) : (
          <WorkloadRevisionsContext.Provider value={renderWorkloadRevisions}>
            <ApplicationWorkspace
              environmentsPanel={environmentsPanel}
              viewedCode={viewedCode}
              app={app}
              activeView={activeView}
              activeExtraView={activeExtraView}
              instanceKey={instanceKey}
              viewOrder={viewOrder}
              extraViews={offeredExtraViews}
              offeredViews={offeredViews}
              notice={unavailable ?? (selectionLoading && !resolvedView ? <PaneLoader label="Loading application views…" className="h-full" /> : null)}
              costSelected={costSelected}
              onViewChange={setView}
              onCostViewChange={selectCostView}
              renderCostView={renderCostView}
              workloads={workloads}
              ready={ready}
              desired={desired}
              versions={versions}
              topology={appTopology}
              topologyLoading={topologyLoading}
              deploymentLayer={deploymentLayer}
              deploymentSource={app.sourceRef}
              topologyAvailable={appTopologyAvailable}
              focusNodeId={appGraphFocusId}
              focusedOwnerId={focusedOwnerId}
              colorByWorkload={colorByWorkload}
              onNodeClick={handleAppNodeClick}
              onNodeHover={handleNodeHover}
              onFocusWorkload={setFocusedOwnerId}
              onSelectWorkload={(workload, options) =>
                setSelected(workloadKey(workload), options)
              }
              onNavigateToResource={onNavigateToResource}
              renderDeploys={resolvedView === "deploys" ? renderInstanceDeploys : undefined}
              history={history}
              historyLoading={historyLoading}
              historySourceError={historySourceError}
              historyItems={historyItems}
              historyRuntimeLoading={historyRuntimeLoading}
              historyRuntimeError={historyRuntimeError}
              historyMode={historyMode}
              historyRange={historyRange}
              historyRangeOptions={historyRangeOptions}
              historyCoverageRecordCount={historyCoverageRecordCount}
              historyRuntimeLimited={historyRuntimeLimited}
              historyRingTruncated={historyRingTruncated}
              historyRetentionNote={historyRetentionNote}
              onHistoryRangeChange={onHistoryRangeChange}
              onOpenTimeline={onOpenTimeline}
              onOpenSource={onOpenSource}
              onToggleReplicaSets={toggleReplicaSets}
              renderOverviewIssues={renderOverviewIssues}
              hasOverviewIssues={hasOverviewIssues}
            />
          </WorkloadRevisionsContext.Provider>
        )}
      </div>
    </div>
  );
}

function ApplicationWorkspace({
  environmentsPanel,
  viewedCode,
  app,
  activeView,
  activeExtraView,
  instanceKey,
  viewOrder,
  extraViews,
  offeredViews,
  notice,
  costSelected,
  onViewChange,
  onCostViewChange,
  renderCostView,
  workloads,
  ready,
  desired,
  versions,
  topology,
  topologyLoading,
  deploymentLayer,
  deploymentSource,
  topologyAvailable,
  focusNodeId,
  focusedOwnerId,
  colorByWorkload,
  onNodeClick,
  onNodeHover,
  onFocusWorkload,
  onSelectWorkload,
  onNavigateToResource,
  renderDeploys,
  history,
  historyLoading,
  historySourceError,
  historyItems,
  historyRuntimeLoading,
  historyRuntimeError,
  historyMode,
  historyRange,
  historyRangeOptions,
  historyCoverageRecordCount,
  historyRuntimeLimited,
  historyRingTruncated,
  historyRetentionNote,
  onHistoryRangeChange,
  onOpenTimeline,
  onOpenSource,
  onToggleReplicaSets,
  renderOverviewIssues,
  hasOverviewIssues,
}: {
  app: AppRow;
  activeView?: ApplicationView;
  activeExtraView?: ApplicationExtraView;
  /** The instance shown: a host view's state belongs to one instance, never carried to the next. */
  instanceKey: string;
  viewOrder?: string[];
  extraViews?: ApplicationExtraView[];
  offeredViews: ApplicationView[];
  notice?: ReactNode;
  costSelected: boolean;
  onViewChange: (view: ApplicationDetailView) => void;
  onCostViewChange: () => void;
  renderCostView?: ApplicationDetailProps["renderCostView"];
  workloads: AppWorkload[];
  ready: number;
  desired: number;
  versions: string[];
  topology: Topology | null;
  topologyLoading?: boolean;
  deploymentLayer: DeploymentTopologyLayer | null;
  deploymentSource?: AppSourceRef;
  topologyAvailable: boolean;
  focusNodeId?: string;
  focusedOwnerId: WorkloadFocus;
  colorByWorkload: Map<string, number> | null;
  onNodeClick: (node: TopologyNode) => void;
  onNodeHover: (node: TopologyNode | null) => void;
  onFocusWorkload: (owner: WorkloadFocus) => void;
  onSelectWorkload: (
    workload: AppWorkload,
    options?: AppWorkloadSelectionOptions,
  ) => void;
  onNavigateToResource?: (resource: {
    kind: string;
    namespace: string;
    name: string;
    group?: string;
  }) => void;
  renderDeploys?: () => ReactNode;
  history?: AppHistory;
  historyLoading?: boolean;
  historySourceError?: boolean;
  historyItems?: ApplicationHistoryItem[];
  historyRuntimeLoading?: boolean;
  historyRuntimeError?: boolean;
  historyMode?: "local" | "retained";
  historyRange?: ApplicationHistoryRange;
  historyRangeOptions?: Array<{
    value: ApplicationHistoryRange;
    label: string;
  }>;
  historyCoverageRecordCount?: number;
  historyRuntimeLimited?: boolean;
  historyRingTruncated?: boolean;
  // The host's note about how far back history goes, or the stretch before
  // the limit reads as "no history".
  historyRetentionNote?: ReactNode;
  onHistoryRangeChange?: (range: ApplicationHistoryRange) => void;
  onOpenTimeline?: (timestamp?: string) => void;
  onOpenSource?: (source: AppSourceRef) => void;
  onToggleReplicaSets: (ownerID: string) => void;
  renderOverviewIssues?: () => ReactNode;
  hasOverviewIssues?: boolean;
  environmentsPanel?: ReactNode;
  viewedCode?: AppCodeEnv;
}) {
  const showBuiltIn = !costSelected && notice == null;
  const activeDeploys = costSelected ? undefined : renderDeploys;
  return (
    <div className="flex h-full min-h-0 flex-col">
      <ApplicationViewTabs
        activeView={activeView}
        activeExtraViewId={activeExtraView?.id}
        extraViews={extraViews}
        offeredViews={offeredViews}
        costSelected={costSelected}
        costAvailable={Boolean(renderCostView)}
        onChange={onViewChange}
        onCostChange={onCostViewChange}
        viewOrder={viewOrder}
      />
      {costSelected && renderCostView && (
        <div key={JSON.stringify([app.key, instanceKey])} className="min-h-0 flex-1 overflow-y-auto px-4 py-4 sm:px-6">
          {renderCostView({ app, workloads, onSelectWorkload })}
        </div>
      )}
      {!costSelected && activeExtraView && (
        <div
          key={JSON.stringify([app.key, instanceKey, activeExtraView.id])}
          role="tabpanel"
          className="min-h-0 flex-1 overflow-y-auto px-4 py-4 sm:px-6"
        >
          {activeExtraView.render()}
        </div>
      )}
      {!costSelected && !activeExtraView && !activeDeploys && notice != null && (
        <div role="tabpanel" className="min-h-0 flex-1 overflow-y-auto px-4 py-4 sm:px-6">
          {notice}
        </div>
      )}
      {showBuiltIn && activeView === "overview" && (
        <ApplicationOverview
          environmentsPanel={environmentsPanel}
          viewedCode={viewedCode}
          app={app}
          workloads={workloads}
          ready={ready}
          desired={desired}
          versions={versions}
          onSelectWorkload={onSelectWorkload}
          onNavigateToResource={onNavigateToResource}
          history={history}
          onSelectHistory={offeredViews.includes("history") ? () => onViewChange("history") : undefined}
          onOpenSource={onOpenSource}
          renderOverviewIssues={renderOverviewIssues}
          hasOverviewIssues={hasOverviewIssues}
        />
      )}
      {activeDeploys?.()}
      {showBuiltIn && activeView === "topology" && (
        <ApplicationTopology
          topology={topology}
          loading={topologyLoading}
          available={topologyAvailable}
          workloads={workloads}
          colorByWorkload={colorByWorkload}
          focusNodeId={focusNodeId}
          focusedOwnerId={focusedOwnerId}
          onNodeClick={onNodeClick}
          onNodeHover={onNodeHover}
          onFocusWorkload={onFocusWorkload}
          onSelectWorkload={onSelectWorkload}
          deploymentLayer={deploymentLayer}
          deploymentSource={deploymentSource}
          onOpenSource={onOpenSource}
          onToggleReplicaSets={onToggleReplicaSets}
        />
      )}
      {showBuiltIn && activeView === "history" && (
        <ApplicationHistoryView
          history={history}
          sourceLoading={historyLoading}
          sourceError={historySourceError}
          items={historyItems}
          runtimeLoading={historyRuntimeLoading}
          runtimeError={historyRuntimeError}
          mode={historyMode}
          range={historyRange}
          rangeOptions={historyRangeOptions}
          coverageRecordCount={historyCoverageRecordCount}
          runtimeLimited={historyRuntimeLimited}
          ringTruncated={historyRingTruncated}
          retentionNote={historyRetentionNote}
          workloads={workloads}
          gitopsManager={gitOpsManagerOfSource(history?.sourceRef ?? deploymentSource)}
          onSelectWorkload={onSelectWorkload}
          onNavigateToResource={onNavigateToResource}
          onRangeChange={onHistoryRangeChange}
          onOpenTimeline={onOpenTimeline}
          onOpenSource={onOpenSource}
        />
      )}
    </div>
  );
}

function viewTabClass(active: boolean): string {
  return clsx(
    "flex items-center gap-1.5 whitespace-nowrap border-b-2 px-3 py-2 text-sm font-medium transition-colors",
    active
      ? "border-skyhook-500 text-theme-text-primary"
      : "border-transparent text-theme-text-secondary hover:border-theme-border-light hover:text-theme-text-primary",
  );
}

function ApplicationViewTabs({
  activeView,
  activeExtraViewId,
  extraViews,
  offeredViews,
  costSelected,
  costAvailable,
  onChange,
  onCostChange,
  viewOrder,
}: {
  activeView?: ApplicationView;
  activeExtraViewId?: string;
  extraViews?: ApplicationExtraView[];
  offeredViews: ApplicationView[];
  costSelected: boolean;
  costAvailable: boolean;
  onChange: (view: ApplicationDetailView) => void;
  onCostChange: () => void;
  viewOrder?: string[];
}) {
  const tabs: { id: string; node: ReactNode }[] = [];
  for (const view of APPLICATION_VIEWS.filter((v) => offeredViews.includes(v.id))) {
    const active = !costSelected && !activeExtraViewId && view.id === activeView;
    tabs.push({
      id: view.id,
      node: (
        <button
          key={view.id}
          type="button"
          role="tab"
          aria-selected={active}
          onClick={() => onChange(view.id)}
          className={viewTabClass(active)}
        >
          {view.label}
        </button>
      ),
    });
  }
  if (costAvailable) {
    tabs.push({
      id: "cost",
      node: (
        <button
          key="cost"
          type="button"
          role="tab"
          aria-selected={costSelected}
          onClick={onCostChange}
          className={viewTabClass(costSelected)}
        >
          <Coins className="h-4 w-4" />
          Cost
        </button>
      ),
    });
  }
  for (const view of extraViews ?? []) {
    const active = !costSelected && view.id === activeExtraViewId;
    tabs.push({
      id: view.id,
      node: (
        <button
          key={view.id}
          type="button"
          role="tab"
          aria-selected={active}
          onClick={() => onChange(view.id)}
          className={viewTabClass(active)}
        >
          {view.label}
        </button>
      ),
    });
  }
  return (
    <div
      className="flex shrink-0 items-center border-b border-theme-border px-4 sm:px-6"
      role="tablist"
      aria-label="Application views"
    >
      <div className="flex min-w-0 gap-1 overflow-x-auto">
        {orderById(tabs, viewOrder).map((t) => t.node)}
      </div>
    </div>
  );
}


type AppIssueSeverity = "error" | "warning" | "info";

type AppIssue = {
  key: string;
  severity: AppIssueSeverity;
  title: string;
  detail?: string;
  workload?: AppWorkload;
};

function ApplicationOverview({
  environmentsPanel,
  viewedCode,
  app,
  workloads,
  ready,
  desired,
  versions,
  onSelectWorkload,
  onNavigateToResource,
  history,
  onSelectHistory,
  onOpenSource,
  renderOverviewIssues,
  hasOverviewIssues,
}: {
  app: AppRow;
  workloads: AppWorkload[];
  ready: number;
  desired: number;
  versions: string[];
  onSelectWorkload: (
    workload: AppWorkload,
    options?: AppWorkloadSelectionOptions,
  ) => void;
  onNavigateToResource?: (resource: {
    kind: string;
    namespace: string;
    name: string;
    group?: string;
  }) => void;
  history?: AppHistory;
  onSelectHistory?: () => void;
  onOpenSource?: (source: AppSourceRef) => void;
  environmentsPanel?: ReactNode;
  viewedCode?: AppCodeEnv;
  renderOverviewIssues?: () => ReactNode;
  hasOverviewIssues?: boolean;
}) {
  const rel = app.relationships;
  const hasEntrypoints = Boolean(
    rel &&
    (relationshipRefs(rel, "service").length > 0 ||
      relationshipRefs(rel, "ingress").length > 0 ||
      relationshipRefs(rel, "route").length > 0),
  );
  const hasDependencies = Boolean(
    rel &&
    (relationshipRefs(rel, "config").length > 0 ||
      relationshipRefs(rel, "scaler").length > 0 ||
      relationshipRefs(rel, "storage").length > 0 ||
      relationshipRefs(rel, "pdb").length > 0 ||
      relationshipRefs(rel, "networkPolicy").length > 0),
  );
  const composition = classCompositionOf(app)
    .map(({ cls, count }) => `${count} ${cls}`)
    .join(" / ");
  const issues = useMemo(
    () => buildAppIssues(workloads, app.events ?? []),
    [workloads, app.events],
  );
  const currentIssuesPresent = renderOverviewIssues
    ? (hasOverviewIssues ?? issues.length > 0)
    : issues.length > 0;
  const batchActivity = useMemo(() => batchActivityForApp(app), [app]);
  const batchStats = batchOverviewStats(batchActivity);
  const pureBatch = workloadClassOf(app.workload_class) === "job";
  const workloadComposition = workloadKindComposition(workloads);
  const latestChange =
    history?.summary?.state === "change" ? history.summary : undefined;
  const runtimeHealth = healthOf(
    app.runtimeHealth ??
      worstHealth(workloads.map((workload) => workload.health)),
  );
  const rolloutSummary = useMemo(
    () => rolloutSummaryForApps([{ ...app, workloads }]),
    [app, workloads],
  );
  const hasDeliveryStatus = Boolean(
    app.sourceStatus?.sync || app.sourceStatus?.health,
  );
  const extraFactCount =
    Number(Boolean(latestChange)) + Number(hasDeliveryStatus);
  const factGrid = pureBatch
    ? extraFactCount === 2
      ? "2xl:grid-cols-6"
      : extraFactCount === 1
        ? "2xl:grid-cols-5"
        : "2xl:grid-cols-4"
    : extraFactCount === 2
      ? "2xl:grid-cols-5"
      : extraFactCount === 1
        ? "2xl:grid-cols-4"
        : "2xl:grid-cols-3";

  return (
    <div className="min-h-0 flex-1 overflow-auto">
      <div className="grid w-full max-w-[2400px] gap-4 p-4 sm:p-6 xl:grid-cols-[minmax(0,1fr)_minmax(320px,380px)]">
        <div className="min-w-0 space-y-4">
          {renderOverviewIssues ? (
            renderOverviewIssues()
          ) : (
            <ApplicationNow
              issues={issues}
              onSelectWorkload={onSelectWorkload}
            />
          )}
          {environmentsPanel}
          <ApplicationLatestHistory
            history={history}
            sourceRef={app.sourceRef}
            showIncidentPreview={!currentIssuesPresent}
            onSelectHistory={onSelectHistory}
            onOpenSource={onOpenSource}
          />
          <div className={clsx("grid gap-3 md:grid-cols-2", factGrid)}>
            <ApplicationFact
              label="Runtime"
              value={
                pureBatch
                  ? batchRuntimeForApp(app).label
                  : rolloutSummary
                    ? runtimeHealth === 'healthy' || runtimeHealth === 'neutral'
                      ? rolloutSummary.label
                      : `${HEALTH_META[runtimeHealth].label} · ${rolloutSummary.label}`
                    : HEALTH_META[runtimeHealth].label
              }
              detail={
                pureBatch
                  ? batchStats.activeDetail
                  : rolloutSummary
                    ? `${rolloutSummary.count} workload${rolloutSummary.count === 1 ? "" : "s"} affected · ${ready}/${desired} ready`
                  : desired > 0
                    ? `${ready}/${desired} ready`
                    : "No desired replicas"
              }
            />
            {hasDeliveryStatus && (
              <ApplicationFact
                label="Delivery"
                value={<SourceDeliveryStatus status={app.sourceStatus!} />}
                detail={
                  app.sourceRef ? sourceObjectLabel(app.sourceRef) : undefined
                }
              />
            )}
            {pureBatch ? (
              <>
                <ApplicationFact
                  label="Batch resources"
                  value={String(workloads.length)}
                  detail={workloadComposition || "No workloads"}
                />
                <ApplicationFact
                  label="Active runs"
                  value={batchStats.activeValue}
                  detail={batchStats.activeDetail}
                />
                <ApplicationFact
                  label="Retained runs"
                  value={batchStats.retainedValue}
                  detail="Kubernetes-retained history"
                />
              </>
            ) : (
              <>
                <ApplicationFact
                  label="Workloads"
                  value={String(workloads.length)}
                  detail={composition || "No workloads"}
                />
                {(app.appVersion || versions.length === 0 || showTagsAsVersion(versions, viewedCode)) && (
                  <ApplicationFact
                    label="Version"
                    value={
                      app.appVersion ||
                      (versions.length === 0 ? "Unknown" : versionListLabel(versions))
                    }
                  />
                )}
              </>
            )}
            {latestChange && (
              <ApplicationLatestChangeFact
                summary={latestChange}
                sourceRef={app.sourceRef ? undefined : history?.sourceRef}
                onSelectHistory={onSelectHistory}
                onOpenSource={onOpenSource}
              />
            )}
          </div>
          {hasEntrypoints && (
            <ApplicationEntrypoints
              relationships={rel}
              onNavigateToResource={onNavigateToResource}
            />
          )}
          <ApplicationPanel title="Workloads">
            <WorkloadsMatrix
              workloads={workloads}
              code={viewedCode}
              onSelectWorkload={onSelectWorkload}
            />
          </ApplicationPanel>
          {!pureBatch && <ApplicationBatchOverview activity={batchActivity} />}
        </div>
        <aside
          className={clsx(
            "min-w-0 gap-4 xl:block xl:space-y-4",
            hasDependencies ? "grid md:grid-cols-2" : "max-w-xl xl:max-w-none",
          )}
        >
          <ApplicationSourceProvenance app={app} onOpenSource={onOpenSource} />
          {hasDependencies && (
            <ApplicationDependencies
              relationships={rel}
              onNavigateToResource={onNavigateToResource}
            />
          )}
        </aside>
      </div>
    </div>
  );
}

function workloadKindComposition(workloads: AppWorkload[]): string {
  const counts = new Map<string, number>();
  for (const workload of workloads) {
    if (!workload.kind) continue;
    counts.set(workload.kind, (counts.get(workload.kind) ?? 0) + 1);
  }
  return [...counts.entries()]
    .sort(
      ([aKind, aCount], [bKind, bCount]) =>
        bCount - aCount || aKind.localeCompare(bKind),
    )
    .map(([kind, count]) => pluralize(count, kind))
    .join(" / ");
}

function ApplicationSourceProvenance({
  app,
  onOpenSource,
}: {
  app: AppRow;
  onOpenSource?: (source: AppSourceRef) => void;
}) {
  if (app.sourceRef) {
    const sourceName = `${app.sourceRef.namespace}/${app.sourceRef.name}`;
    return (
      <ApplicationPanel title="Deployment source">
        <div className="space-y-3">
          <div>
            <div className="text-xs font-semibold uppercase text-theme-text-tertiary">
              {sourceObjectLabel(app.sourceRef)}
            </div>
            <Tooltip content={sourceName} delay={150}>
              <div className="mt-1 truncate font-mono text-sm font-medium text-theme-text-primary">
                {sourceName}
              </div>
            </Tooltip>
          </div>
          {app.sourceStatus && (
            <SourceDeliveryStatus status={app.sourceStatus} />
          )}
          {onOpenSource && (
            <button
              type="button"
              onClick={() => onOpenSource(app.sourceRef!)}
              className="inline-flex w-fit items-center gap-1.5 rounded-md px-2.5 py-1.5 text-sm font-medium text-accent-text hover:bg-theme-hover"
            >
              <ExternalLink className="h-3.5 w-3.5" aria-hidden />
              {sourceLinkLabel(app.sourceRef)}
            </button>
          )}
        </div>
      </ApplicationPanel>
    );
  }

  if (app.sourceConflict) {
    return (
      <ApplicationPanel title="Deployment source">
        <div className="space-y-2">
          <div className="flex items-center gap-2">
            <AlertTriangle
              className="h-4 w-4 shrink-0 text-amber-500"
              aria-hidden
            />
            <span className="text-sm font-semibold text-theme-text-primary">
              Multiple deployment sources detected
            </span>
          </div>
          <p className="text-sm text-theme-text-secondary">
            Workloads in this application do not share one deployment manager.
          </p>
        </div>
      </ApplicationPanel>
    );
  }

  const inferred = app.identity?.confidence === "medium";
  const identityLabel = app.identity?.source
    ? appSourceLabel(app.identity.source)
    : undefined;
  const tierLabel =
    !app.identity && app.tier ? overlayProvenance(app.tier) : undefined;
  return (
    <ApplicationPanel title="Application identity">
      <div className="space-y-2">
        <div className="flex items-center gap-2">
          {inferred && (
            <AlertTriangle
              className="h-4 w-4 shrink-0 text-amber-500"
              aria-hidden
            />
          )}
          <span className="text-sm font-semibold text-theme-text-primary">
            {identityLabel
              ? inferred
                ? "Inferred application boundary"
                : `Identified by ${identityLabel}`
              : tierLabel
                ? `Grouped by ${tierLabel} metadata`
                : "Grouped from Kubernetes ownership"}
          </span>
        </div>
        {inferred && identityLabel && (
          <p className="text-sm text-theme-text-secondary">
            Matched using {identityLabel}.
          </p>
        )}
        {app.identity?.evidence && (
          <Tooltip content={app.identity.evidence} delay={150}>
            <div className="truncate font-mono text-xs text-theme-text-tertiary">
              {app.identity.evidence}
            </div>
          </Tooltip>
        )}
      </div>
    </ApplicationPanel>
  );
}

function ApplicationEntrypoints({
  relationships,
  onNavigateToResource,
}: {
  relationships: AppRow["relationships"];
  onNavigateToResource?: (resource: {
    kind: string;
    namespace: string;
    name: string;
    group?: string;
  }) => void;
}) {
  const serviceRefs = relationshipRefs(relationships, "service");
  const ingressRefs = relationshipRefs(relationships, "ingress");
  const routeRefs = relationshipRefs(relationships, "route");
  const serviceCount = serviceRefs.length;
  const ingressCount = ingressRefs.length;
  const routeCount = routeRefs.length;
  const hasExternal = ingressCount + routeCount > 0;
  if (serviceCount + ingressCount + routeCount === 0) return null;

  return (
    <ApplicationPanel title="Entrypoints">
      <div className="space-y-3">
        <div>
          <div className="flex flex-wrap items-center gap-2">
            <h3 className="text-sm font-semibold text-theme-text-primary">
              {hasExternal
                ? "External entrypoints configured"
                : "Internal services configured"}
            </h3>
            <span
              className={`${CHIP} ${hasExternal ? CHIP_TONE.blue : CHIP_TONE.muted}`}
            >
              {hasExternal ? "External" : "Internal"}
            </span>
          </div>
          <p className="mt-1 text-sm text-theme-text-secondary">
            {hasExternal
              ? "Traffic can enter this application through ingress or route resources."
              : "Services target this application, but no ingress or route was detected."}
          </p>
        </div>
        <div className="grid gap-3 sm:grid-cols-3">
          <ApplicationFact
            variant="bare"
            label="Services"
            value={String(serviceCount)}
          />
          <ApplicationFact
            variant="bare"
            label="Ingresses"
            value={String(ingressCount)}
          />
          <ApplicationFact
            variant="bare"
            label="Routes"
            value={String(routeCount)}
          />
        </div>
        <div className="space-y-3 border-t border-theme-border pt-3">
          <ApplicationRelatedNameGroup
            label="Services"
            refs={serviceRefs}
            onNavigateToResource={onNavigateToResource}
          />
          <ApplicationRelatedNameGroup
            label="Ingresses"
            refs={ingressRefs}
            onNavigateToResource={onNavigateToResource}
          />
          <ApplicationRelatedNameGroup
            label="Routes"
            refs={routeRefs}
            onNavigateToResource={onNavigateToResource}
          />
        </div>
      </div>
    </ApplicationPanel>
  );
}

function ApplicationDependencies({
  relationships,
  onNavigateToResource,
}: {
  relationships: AppRow["relationships"];
  onNavigateToResource?: (resource: {
    kind: string;
    namespace: string;
    name: string;
    group?: string;
  }) => void;
}) {
  const configs = relationshipRefs(relationships, "config");
  const scalers = relationshipRefs(relationships, "scaler");
  const storage = relationshipRefs(relationships, "storage");
  const pdbs = relationshipRefs(relationships, "pdb");
  const networkPolicies = relationshipRefs(relationships, "networkPolicy");
  if (
    configs.length +
      scalers.length +
      storage.length +
      pdbs.length +
      networkPolicies.length ===
    0
  )
    return null;

  return (
    <ApplicationPanel title="Dependencies">
      <div className="space-y-3">
        <ApplicationDependencyRow
          label="Configuration"
          refs={configs}
          totalCount={relationships?.configs}
          detail="ConfigMaps and Secrets referenced by app workloads."
          onNavigateToResource={onNavigateToResource}
        />
        <ApplicationDependencyRow
          label="Autoscaling"
          refs={scalers}
          totalCount={relationships?.scalers}
          detail="Autoscalers controlling app workloads."
          onNavigateToResource={onNavigateToResource}
        />
        <ApplicationDependencyRow
          label="Storage"
          refs={storage}
          totalCount={relationships?.storage}
          detail="PersistentVolumeClaims mounted by app workloads."
          onNavigateToResource={onNavigateToResource}
        />
        <ApplicationDependencyRow
          label="Availability policy"
          refs={pdbs}
          totalCount={relationships?.pdbs}
          detail="PodDisruptionBudgets protecting app workloads."
          onNavigateToResource={onNavigateToResource}
        />
        <ApplicationDependencyRow
          label="Network policy"
          refs={networkPolicies}
          totalCount={relationships?.networkPolicies}
          detail="Network policies selecting app workloads."
          onNavigateToResource={onNavigateToResource}
        />
      </div>
    </ApplicationPanel>
  );
}

function ApplicationDependencyRow({
  label,
  refs,
  totalCount,
  detail,
  onNavigateToResource,
}: {
  label: string;
  refs: ResourceRef[];
  totalCount?: number;
  detail: string;
  onNavigateToResource?: (resource: {
    kind: string;
    namespace: string;
    name: string;
    group?: string;
  }) => void;
}) {
  if (refs.length === 0) return null;
  const count = Math.max(totalCount ?? refs.length, refs.length);
  return (
    <div className="min-w-0 border-b border-theme-border pb-3 last:border-b-0">
      <div className="flex items-baseline justify-between gap-3">
        <div className="text-sm font-semibold text-theme-text-primary">
          {label}
        </div>
        <span className={`${CHIP} ${CHIP_TONE.muted}`}>
          {pluralize(count, "resource")}
        </span>
      </div>
      <div className="mt-1 text-xs text-theme-text-tertiary">{detail}</div>
      <ApplicationRelatedNameGroup
        label={label}
        refs={refs}
        totalCount={count}
        onNavigateToResource={onNavigateToResource}
        hideLabel
      />
    </div>
  );
}

function ApplicationRelatedNameGroup({
  label,
  refs,
  totalCount,
  onNavigateToResource,
  hideLabel,
}: {
  label: string;
  refs?: ResourceRef[];
  totalCount?: number;
  onNavigateToResource?: (resource: {
    kind: string;
    namespace: string;
    name: string;
    group?: string;
  }) => void;
  hideLabel?: boolean;
}) {
  if (!refs || refs.length === 0) return null;

  const visible = refs.slice(0, 12);
  const count = Math.max(totalCount ?? refs.length, refs.length);
  const overflow = Math.max(0, count - visible.length);
  return (
    <div className={hideLabel ? "mt-2" : undefined}>
      {!hideLabel && (
        <div className="mb-1 text-xs font-medium text-theme-text-tertiary">
          {label}
          {count > 1 ? ` (${count})` : ""}
        </div>
      )}
      <div className="flex flex-wrap gap-1.5">
        {visible.map((ref) => (
          <ResourceRefBadge
            key={`${ref.group || ""}/${ref.kind}/${ref.namespace}/${ref.name}`}
            resourceRef={ref}
            onClick={
              onNavigateToResource
                ? (clicked) =>
                    onNavigateToResource(refToSelectedResource(clicked))
                : undefined
            }
          />
        ))}
        {overflow > 0 && (
          <span className={`${CHIP} ${CHIP_TONE.muted}`}>+{overflow} more</span>
        )}
      </div>
    </div>
  );
}

type RelationshipGroup =
  | "service"
  | "ingress"
  | "route"
  | "config"
  | "scaler"
  | "storage"
  | "pdb"
  | "networkPolicy";

function relationshipRefs(
  relationships: AppRow["relationships"] | undefined,
  group: RelationshipGroup,
): ResourceRef[] {
  if (!relationships) return [];
  switch (group) {
    case "service":
      return relationships.serviceRefs ?? [];
    case "ingress":
      return relationships.ingressRefs ?? [];
    case "route":
      return relationships.routeRefs ?? [];
    case "config":
      return relationships.configRefs ?? [];
    case "scaler":
      return relationships.scalerRefs ?? [];
    case "storage":
      return relationships.storageRefs ?? [];
    case "pdb":
      return relationships.pdbRefs ?? [];
    case "networkPolicy":
      return relationships.networkPolicyRefs ?? [];
  }
}

function ApplicationNow({
  issues,
  onSelectWorkload,
}: {
  issues: AppIssue[];
  onSelectWorkload: (workload: AppWorkload) => void;
}) {
  if (issues.length === 0) return null;

  const top = issues[0];
  return (
    <section className="rounded-lg border border-theme-border bg-theme-surface shadow-theme-sm">
      <div className="flex flex-wrap items-start gap-3 border-b border-theme-border px-4 py-3">
        <span
          className={`flex h-8 w-8 shrink-0 items-center justify-center rounded-md ring-1 ring-inset ${issueTone(top.severity)}`}
        >
          <AlertTriangle className="h-4 w-4" aria-hidden />
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <h2 className="text-sm font-semibold text-theme-text-primary">
              {top.title}
            </h2>
            <span className={`${CHIP} ${issueTone(top.severity)}`}>
              {top.severity === "error" ? "Needs attention" : "Warning"}
            </span>
          </div>
          {top.detail && (
            <p className="mt-0.5 text-sm text-theme-text-secondary">
              {top.detail}
            </p>
          )}
        </div>
        {top.workload && (
          <button
            type="button"
            onClick={() => onSelectWorkload(top.workload!)}
            className="rounded-md px-2.5 py-1.5 text-sm font-medium text-accent-text hover:bg-theme-hover"
          >
            Open workload
          </button>
        )}
      </div>
      {issues.length > 1 && (
        <div className="divide-y divide-theme-border px-4">
          {issues.slice(1, 5).map((issue) => (
            <div key={issue.key} className="flex items-start gap-3 py-3">
              <StatusDot
                tone={
                  issue.severity === "error"
                    ? "unhealthy"
                    : issue.severity === "warning"
                      ? "degraded"
                      : "neutral"
                }
                className="mt-1"
              />
              <div className="min-w-0 flex-1">
                <div className="truncate text-sm font-medium text-theme-text-primary">
                  {issue.title}
                </div>
                {issue.detail && (
                  <div className="truncate text-sm text-theme-text-tertiary">
                    {issue.detail}
                  </div>
                )}
              </div>
              {issue.workload && (
                <button
                  type="button"
                  onClick={() => onSelectWorkload(issue.workload!)}
                  className="shrink-0 text-sm font-medium text-accent-text hover:underline"
                >
                  Open
                </button>
              )}
            </div>
          ))}
        </div>
      )}
    </section>
  );
}

function ApplicationBatchOverview({
  activity,
}: {
  activity: AppBatchActivity[];
}) {
  if (activity.length === 0) return null;

  const stats = batchOverviewStats(activity);

  return (
    <ApplicationPanel title="Batch activity">
      <div className="grid gap-4">
        <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
          <ApplicationFact
            variant="bare"
            label="Latest run"
            value={stats.latestValue}
            detail={stats.latestDetail}
          />
          <ApplicationFact
            variant="bare"
            label="Retained runs"
            value={stats.retainedValue}
            detail="Kubernetes-retained history"
          />
          <ApplicationFact
            variant="bare"
            label="Active work"
            value={stats.activeValue}
            detail={stats.activeDetail}
          />
          <ApplicationFact
            variant="bare"
            label="Schedules"
            value={stats.scheduleValue}
            detail={stats.scheduleDetail}
            monoValue={stats.scheduleMono}
          />
        </div>
      </div>
    </ApplicationPanel>
  );
}

function latestBatchRuns(activity: AppBatchActivity[]): AppBatchActivity[] {
  return [...activity].sort(
    (a, b) =>
      latestRunTime(b) - latestRunTime(a) ||
      a.workload.name.localeCompare(b.workload.name),
  );
}

function latestRunTimestamp(item: AppBatchActivity): string | undefined {
  return (
    item.latestStartedAt ||
    item.latestFinishedAt ||
    item.lastScheduledAt ||
    item.lastSuccessfulAt
  );
}

function latestRunTime(item: AppBatchActivity): number {
  const value = latestRunTimestamp(item);
  if (!value) return 0;
  const t = Date.parse(value);
  return Number.isNaN(t) ? 0 : t;
}

function batchOverviewStats(activity: AppBatchActivity[]) {
  const latest = latestBatchRuns(activity)[0];
  const schedules = Array.from(
    new Set(
      activity
        .map((item) => item.schedule)
        .filter((s): s is string => Boolean(s)),
    ),
  );
  const retained = activity.reduce((n, item) => n + item.retainedRuns, 0);
  const succeeded = activity.reduce(
    (n, item) => n + (item.workload.batch?.succeededRuns ?? 0),
    0,
  );
  const failed = activity.reduce((n, item) => n + item.failedRuns, 0);
  const active = activity.reduce((n, item) => n + item.activeRuns, 0);
  const rootActivity = activity.filter(item => item.workload.kind === 'JobSet' && item.workload.group === 'jobset.x-k8s.io')
  const rootStates = [...new Set(rootActivity.map(item => item.latestRunPhase || 'Unknown'))].join(', ')

  return {
    latestValue: latest?.latestRunPhase || latest?.label || "None",
    latestDetail: latest
      ? `${latest.latestRunName || latest.workload.name}${latestRunTimestamp(latest) ? ` · ${formatRelativeAgeTime(latestRunTimestamp(latest)!)} ` : ""}`.trim()
      : "No retained runs",
    retainedValue:
      retained > 0 ? `${succeeded} succeeded / ${failed} failed` : "0 retained",
    activeValue: active > 0 ? `${active} running` : rootStates || "None",
    activeDetail:
      active > 0 ? activeWorkloadNames(activity) : rootStates ? "JobSet root lifecycle; running Pods are not inferred." : "No active batch work",
    scheduleValue:
      schedules.length === 0
        ? "None"
        : schedules.length === 1
          ? schedules[0]
          : `${schedules.length} schedules`,
    scheduleDetail:
      schedules.length === 1 && latest?.lastSuccessfulAt
        ? `last success ${formatRelativeAgeTime(latest.lastSuccessfulAt)}`
        : undefined,
    scheduleMono: schedules.length === 1,
  };
}

function activeWorkloadNames(activity: AppBatchActivity[]): string {
  const active = activity
    .filter((item) => item.activeRuns > 0)
    .map((item) => item.workload.name);
  if (active.length <= 2) return active.join(", ");
  return `${active.slice(0, 2).join(", ")} +${active.length - 2} more`;
}


function ApplicationLatestHistory({
  history,
  sourceRef,
  showIncidentPreview,
  onSelectHistory,
  onOpenSource,
}: {
  history?: AppHistory;
  sourceRef?: AppSourceRef;
  showIncidentPreview?: boolean;
  onSelectHistory?: () => void;
  onOpenSource?: (source: AppSourceRef) => void;
}) {
  const summary = history?.summary;
  const showIncident = summary?.state === "incident" && showIncidentPreview;
  if (!summary || !showIncident) return null;
  const resolvedSource = sourceRef ?? history?.sourceRef;
  const tone = CHIP_TONE.amber;

  return (
    <section className="rounded-lg border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
      <div className="flex flex-wrap items-start gap-3">
        <span
          className={`flex h-8 w-8 shrink-0 items-center justify-center rounded-md ring-1 ring-inset ${tone}`}
        >
          <AlertTriangle className="h-4 w-4" aria-hidden />
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <h2 className="text-sm font-semibold text-theme-text-primary">
              {summary.title}
            </h2>
            <span className={`${CHIP} ${tone}`}>Latest incident</span>
          </div>
          {summary.detail && (
            <p className="mt-0.5 line-clamp-2 text-sm text-theme-text-secondary">
              {summary.detail}
            </p>
          )}
          {summary.timestamp && (
            <p className="mt-1 text-xs text-theme-text-tertiary">
              {formatAppEventTime(summary.timestamp)}
            </p>
          )}
        </div>
        <div className="flex shrink-0 items-center gap-2">
          {resolvedSource && !sourceRef && onOpenSource && (
            <button
              type="button"
              onClick={() => onOpenSource(resolvedSource)}
              className="rounded-md px-2.5 py-1.5 text-sm font-medium text-accent-text hover:bg-theme-hover"
            >
              {sourceLinkLabel(resolvedSource)}
            </button>
          )}
          {onSelectHistory && <button
            type="button"
            onClick={onSelectHistory}
            className="rounded-md px-2.5 py-1.5 text-sm font-medium text-accent-text hover:bg-theme-hover"
          >
            View timeline
          </button>}
        </div>
      </div>
    </section>
  );
}

function ApplicationLatestChangeFact({
  summary,
  sourceRef,
  onSelectHistory,
  onOpenSource,
}: {
  summary: NonNullable<AppHistory["summary"]>;
  sourceRef?: AppSourceRef;
  onSelectHistory?: () => void;
  onOpenSource?: (source: AppSourceRef) => void;
}) {
  return (
    <div className="min-w-0 rounded-lg border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm md:col-span-2 2xl:col-span-1">
      <div className="flex items-center justify-between gap-2">
        <div className="text-[10px] font-semibold uppercase tracking-wide text-theme-text-tertiary">
          Latest change
        </div>
        {onSelectHistory && <button
          type="button"
          onClick={onSelectHistory}
          className="shrink-0 text-xs font-medium text-accent-text hover:underline"
        >
          History
        </button>}
      </div>
      <div className="mt-1 truncate text-sm font-semibold text-theme-text-primary">
        {summary.title}
      </div>
      {summary.detail && (
        <div className="mt-0.5 truncate font-mono text-xs text-theme-text-tertiary">
          {summary.detail}
        </div>
      )}
      {sourceRef && onOpenSource && (
        <button
          type="button"
          onClick={() => onOpenSource(sourceRef)}
          className="mt-1 text-xs font-medium text-accent-text hover:underline"
        >
          {sourceLinkLabel(sourceRef)}
        </button>
      )}
    </div>
  );
}

const WORKLOAD_METRICS_KINDS = new Set([
  "Deployment",
  "StatefulSet",
  "DaemonSet",
  "ReplicaSet",
  "Job",
  "CronJob",
  "Pod",
]);

function WorkloadsMatrix({
  workloads,
  code,
  onSelectWorkload,
}: {
  workloads: AppWorkload[];
  code?: AppCodeEnv;
  onSelectWorkload: (
    workload: AppWorkload,
    options?: AppWorkloadSelectionOptions,
  ) => void;
}) {
  const showCode = !!code && code.commits.length > 0;
  const rowCode = (w: AppWorkload) =>
    code?.workloads.find((c) => c.workload.kind === w.kind && (c.workload.group ?? "") === (w.group ?? "") && c.workload.namespace === w.namespace && c.workload.name === w.name);
  // When every tag is its workload's commit, the Version column would repeat Code.
  const showVersion = !showCode || workloads.some((w) => {
    const tag = w.version || w.appVersion;
    const commits = rowCode(w)?.containers.flatMap((c) => c.commits) ?? [];
    return !!tag && !tagIsCommit(tag, commits);
  });
  const revisions = useContext(WorkloadRevisionsContext);
  if (workloads.length === 0) {
    return <EmptyState variant="inline" headline="No inspectable workloads." />;
  }

  return (
    <div className="overflow-x-auto">
      <table className="w-full min-w-[760px] table-fixed text-sm">
        <thead>
          <tr className="border-b border-theme-border text-left text-[10px] uppercase tracking-wide text-theme-text-tertiary">
            <th className="w-[34%] px-2 py-2 font-semibold">Workload</th>
            <th className="w-[13%] px-2 py-2 font-semibold">Kind</th>
            <th className="w-[12%] px-2 py-2 font-semibold">Class</th>
            <th className="w-[14%] px-2 py-2 font-semibold">Status</th>
            <th className="w-[18%] px-2 py-2 font-semibold">Runtime</th>
            {showVersion && <th className="w-[16%] px-2 py-2 font-semibold">Version</th>}
            {showCode && <th className="w-[14%] px-2 py-2 font-semibold">Code</th>}
          </tr>
        </thead>
        <tbody>
          {workloads.map((w) => {
            const status = workloadRuntimeStatus(w);
            const reason =
              w.reason === "Completed" && w.kind !== "Job"
                ? undefined
                : w.reason;
            return (
              <tr
                key={workloadKey(w)}
                className="border-b border-theme-border last:border-b-0 hover:bg-theme-hover"
              >
                <td className="truncate px-2 py-2">
                  <button
                    type="button"
                    onClick={() => onSelectWorkload(w)}
                    className="truncate font-medium text-theme-text-primary hover:text-accent-text hover:underline"
                  >
                    {w.name}
                  </button>
                  {w.accelerators && w.accelerators.length > 0 && (
                    <div className="mt-1 flex flex-wrap items-center gap-1">
                      {w.accelerators.map((acc) => {
                        const label = formatAppAcceleratorLabel(acc);
                        const hasMetricsTab = WORKLOAD_METRICS_KINDS.has(w.kind);
                        return (
                          <Tooltip
                            key={acc.resourceKey}
                            content={
                              <div className="space-y-0.5 text-left">
                                <div className="font-mono text-[11px]">{acc.resourceKey}</div>
                                <div className="text-[11px] opacity-80">
                                  {acc.requested !== undefined
                                    ? "Sum across current non-terminal Pods (Kubernetes requests, not live utilization)"
                                    : "Declared in current workload template (live Pod requests not observed)"}
                                </div>
                                {acc.requested !== undefined && acc.templatePerPod !== undefined && (
                                  <div className="text-[11px] opacity-80">
                                    Current template: {acc.templatePerPod.toLocaleString()}/pod
                                  </div>
                                )}
                                <div className="text-[11px] opacity-70">
                                  {hasMetricsTab ? "Click to open workload metrics" : "Click to open workload"}
                                </div>
                              </div>
                            }
                            delay={150}
                          >
                            <button
                              type="button"
                              onClick={() =>
                                onSelectWorkload(w, hasMetricsTab ? { tab: "metrics" } : undefined)
                              }
                              className="inline-flex items-center gap-1 rounded border border-theme-border bg-theme-base px-1.5 py-0.5 text-[11px] font-medium text-theme-text-secondary transition-colors hover:border-theme-border-light hover:text-theme-text-primary"
                            >
                              <Cpu className="h-3 w-3 shrink-0 text-theme-text-tertiary" aria-hidden />
                              <span>{label}</span>
                            </button>
                          </Tooltip>
                        );
                      })}
                    </div>
                  )}
                  {revisions && <div>{revisions(w)}</div>}
                  {reason && (
                    <div className="truncate text-xs text-theme-text-tertiary">
                      {reason}
                    </div>
                  )}
                </td>
                <td className="px-2 py-2 text-theme-text-secondary">
                  {w.kind}
                </td>
                <td className="px-2 py-2 text-theme-text-secondary">
                  {workloadClassOf(w.workload_class)}
                </td>
                <td className="px-2 py-2">
                  <span className="inline-flex items-center gap-1.5 text-theme-text-secondary">
                    <StatusDot tone={mapHealthToTone(status.health)} />
                    {status.label}
                  </span>
                </td>
                <td className="px-2 py-2 text-xs text-theme-text-secondary">
                  {workloadRuntimeDetail(w)}
                </td>
                {showVersion && (
                  <td className="truncate px-2 py-2 font-mono text-xs text-theme-text-secondary">
                    {w.version || w.appVersion || "-"}
                  </td>
                )}
                {showCode && (
                  <td className="truncate px-2 py-2 text-xs">
                    <WorkloadCommits workload={rowCode(w)} />
                  </td>
                )}
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

function workloadRuntimeStatus(workload: AppWorkload): {
  label: string;
  health: AppHealth;
} {
  if (workload.rollout && (workload.rollout.active || workload.rollout.phase === 'stalled')) {
    return {
      label: workload.rollout.label,
      health: rolloutDisplayHealth(workload.rollout, workload.health),
    }
  }
  if (workload.kind === 'JobSet' && workload.group === 'jobset.x-k8s.io') {
    return { label: workload.batch?.latestRunPhase || 'Unknown', health: healthOf(workload.health) }
  }
  const batch = workload.batch;
  if (!batch) {
    const health = healthOf(workload.health);
    return { label: HEALTH_META[health].label, health };
  }
  if ((batch.activeRuns ?? 0) > 0 || batch.latestRunPhase === "Running")
    return { label: "Running", health: "neutral" };
  if (batch.latestRunPhase === "Failed" || batch.latestRunPhase === "Error")
    return { label: "Failed", health: "unhealthy" };
  if (batch.latestRunPhase === "Scheduling blocked")
    return { label: "Scheduling blocked", health: "degraded" };
  if (batch.suspended)
    return { label: workload.kind === "ScaledJob" ? "Paused" : "Suspended", health: "neutral" };
  if (batch.latestRunPhase === "Succeeded")
    return { label: "Succeeded", health: "healthy" };
  return { label: "Idle", health: "neutral" };
}

function workloadRuntimeDetail(workload: AppWorkload): string {
  if (workload.rollout && (workload.rollout.active || workload.rollout.phase === 'stalled')) return workload.rollout.detail || `${workload.ready}/${workload.desired} ready`
  if (workload.kind === 'JobSet' && workload.group === 'jobset.x-k8s.io') return workload.batch?.message || `Root lifecycle: ${workload.batch?.latestRunPhase || 'Unknown'}`
  const batch = workload.batch;
  if (!batch) return `${workload.ready}/${workload.desired} ready`;
  if ((batch.activeRuns ?? 0) > 0)
    return pluralize(batch.activeRuns ?? 0, "active run");
  const at =
    batch.latestStartedAt || batch.latestFinishedAt || batch.lastScheduledAt;
  if (batch.latestRunName)
    return `${midTruncate(batch.latestRunName, 28)}${at ? ` · ${formatRelativeAgeTime(at)}` : ""}`;
  if (batch.schedule) return `Schedule ${batch.schedule}`;
  return "No retained runs";
}

function ApplicationTopology({
  topology,
  loading,
  available,
  workloads,
  colorByWorkload,
  focusNodeId,
  focusedOwnerId,
  onNodeClick,
  onNodeHover,
  onFocusWorkload,
  onSelectWorkload,
  deploymentLayer,
  deploymentSource,
  onOpenSource,
  onToggleReplicaSets,
}: {
  topology: Topology | null;
  loading?: boolean;
  available: boolean;
  workloads: AppWorkload[];
  colorByWorkload: Map<string, number> | null;
  focusNodeId?: string;
  focusedOwnerId: WorkloadFocus;
  onNodeClick: (node: TopologyNode) => void;
  onNodeHover: (node: TopologyNode | null) => void;
  onFocusWorkload: (owner: WorkloadFocus) => void;
  onSelectWorkload: (workload: AppWorkload) => void;
  deploymentLayer: DeploymentTopologyLayer | null;
  deploymentSource?: AppSourceRef;
  onOpenSource?: (source: AppSourceRef) => void;
  onToggleReplicaSets: (ownerID: string) => void;
}) {
  const hasSharedOrUnscopedNodes = useMemo(
    () =>
      topology?.nodes.some((node) => {
        if (node.data?.deploymentMembership === "source-only") return false;
        const stamp = ownershipOf(node.data);
        return !stamp.ownerWorkloadId && stamp.focusWorkloadIds.length !== 1;
      }) ?? false,
    [topology],
  );

  return (
    <div className="relative min-h-0 flex-1 bg-theme-surface">
      {available && topology ? (
        <>
          <TopologyGraph
            topology={topology}
            viewMode="resources"
            groupingMode="namespace"
            hideGroupHeader
            onNodeClick={onNodeClick}
            showExportButton={false}
            focusNodeId={focusNodeId}
            focusedOwnerId={focusedOwnerId}
            onNodeHover={onNodeHover}
            onToggleReplicaSets={onToggleReplicaSets}
            fitViewPadding={{
              top: 0.08,
              right: 0.05,
              bottom: 0.08,
              left: "360px",
            }}
          />
          <TopologyWorkloadLegend
            workloads={workloads}
            colorByWorkload={colorByWorkload}
            focusedOwnerId={focusedOwnerId}
            showSharedOrUnscoped={hasSharedOrUnscopedNodes}
            onFocus={onFocusWorkload}
            onSelectWorkload={onSelectWorkload}
            deploymentLayer={deploymentLayer}
            deploymentSource={deploymentSource}
            onOpenSource={onOpenSource}
          />
        </>
      ) : loading ? (
        <PaneLoader label="Loading topology..." className="absolute inset-0" />
      ) : (
        <div className="flex h-full items-center justify-center p-6">
          <EmptyState
            headline="No topology available"
            body="Radar could not build an application topology for this app."
          />
        </div>
      )}
    </div>
  );
}

function ApplicationHistoryView({
  history,
  sourceLoading,
  sourceError,
  items: suppliedItems,
  runtimeLoading,
  runtimeError,
  mode,
  range,
  rangeOptions,
  coverageRecordCount,
  runtimeLimited,
  ringTruncated,
  retentionNote,
  workloads,
  gitopsManager,
  onSelectWorkload,
  onNavigateToResource,
  onRangeChange,
  onOpenTimeline,
  onOpenSource,
}: {
  /** The app's GitOps manager (Argo CD or Flux): image edits by any other client are flagged. */
  gitopsManager?: GitOpsManager;
  history?: AppHistory;
  sourceLoading?: boolean;
  sourceError?: boolean;
  items?: ApplicationHistoryItem[];
  runtimeLoading?: boolean;
  runtimeError?: boolean;
  mode?: "local" | "retained";
  range?: ApplicationHistoryRange;
  rangeOptions?: Array<{ value: ApplicationHistoryRange; label: string }>;
  coverageRecordCount?: number;
  runtimeLimited?: boolean;
  ringTruncated?: boolean;
  retentionNote?: ReactNode;
  workloads: AppWorkload[];
  onSelectWorkload: (workload: AppWorkload) => void;
  onNavigateToResource?: (resource: ResourceRef) => void;
  onRangeChange?: (range: ApplicationHistoryRange) => void;
  onOpenTimeline?: (timestamp?: string) => void;
  onOpenSource?: (source: AppSourceRef) => void;
}) {
  const [category, setCategory] = useState<ApplicationHistoryCategory | "all">(
    "all",
  );
  const items = useMemo(
    () => suppliedItems ?? buildApplicationHistoryItems(history, []),
    [history, suppliedItems],
  );
  const availableCategories = useMemo(
    () => Array.from(new Set(items.map((item) => item.category))),
    [items],
  );
  useEffect(() => {
    if (category !== "all" && !availableCategories.includes(category))
      setCategory("all");
  }, [availableCategories, category]);
  const visibleItems = useMemo(
    () =>
      category === "all"
        ? items
        : items.filter((item) => item.category === category),
    [category, items],
  );
  const groups = useMemo(() => {
    const byDate = new Map<string, ApplicationHistoryItem[]>();
    for (const item of visibleItems) {
      const label = applicationHistoryDateLabel(item.timestamp);
      byDate.set(label, [...(byDate.get(label) ?? []), item]);
    }
    return [...byDate.entries()];
  }, [visibleItems]);
  const loading = sourceLoading || runtimeLoading;
  const empty = !loading && !sourceError && !runtimeError && items.length === 0;
  const hasRuntimeItems = items.some((item) => item.category !== "deployment");

  return (
    <div className="min-h-0 flex-1 overflow-auto">
      <div className="w-full max-w-[2400px] p-4 sm:p-6">
        <section className="overflow-hidden rounded-lg border border-theme-border bg-theme-surface shadow-theme-sm">
          <div className="flex flex-wrap items-start justify-between gap-3 border-b border-theme-border px-4 py-3">
            <div className="min-w-0">
              <div className="flex items-center gap-2">
                <Clock3 className="h-4 w-4 text-theme-text-secondary" />
                <h2 className="text-sm font-semibold text-theme-text-primary">
                  Application timeline
                </h2>
                {loading && items.length > 0 && (
                  <RefreshCw
                    className="h-3.5 w-3.5 animate-spin text-theme-text-tertiary"
                    aria-label="Refreshing history"
                  />
                )}
              </div>
              <p className="mt-1 text-xs text-theme-text-tertiary">
                Deployments, configuration changes, and problems attributed to
                this application.
              </p>
            </div>
            <div className="flex flex-wrap items-center justify-end gap-2">
              {range &&
                rangeOptions &&
                rangeOptions.length > 1 &&
                onRangeChange && (
                  <select
                    aria-label="Application timeline range"
                    value={range}
                    onChange={(event) =>
                      onRangeChange(
                        event.target.value as ApplicationHistoryRange,
                      )
                    }
                    className="h-8 rounded-md border border-theme-border bg-theme-well px-2 text-xs text-theme-text-primary"
                  >
                    {rangeOptions.map((option) => (
                      <option key={option.value} value={option.value}>
                        {option.label}
                      </option>
                    ))}
                  </select>
                )}
              {onOpenTimeline && (
                <button
                  type="button"
                  onClick={() => onOpenTimeline(visibleItems[0]?.timestamp)}
                  className="inline-flex h-8 items-center gap-1.5 px-2 text-xs font-medium text-accent-text hover:underline"
                >
                  Open full Timeline
                  <ExternalLink className="h-3.5 w-3.5" />
                </button>
              )}
            </div>
          </div>

          {availableCategories.length > 1 && (
            <div
              className="flex flex-wrap gap-1 border-b border-theme-border px-4 py-2"
              role="group"
              aria-label="Application timeline categories"
            >
              {(["all", "deployment", "change", "problem"] as const).map(
                (value) => {
                  if (value !== "all" && !availableCategories.includes(value))
                    return null;
                  return (
                    <button
                      key={value}
                      type="button"
                      aria-pressed={category === value}
                      onClick={() => setCategory(value)}
                      className={clsx(
                        "rounded-md px-2.5 py-1 text-xs font-medium transition-colors",
                        category === value
                          ? "bg-accent-subtle text-accent-text"
                          : "text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary",
                      )}
                    >
                      {applicationHistoryCategoryLabel(value)}
                    </button>
                  );
                },
              )}
            </div>
          )}

          {(sourceError || runtimeError || (history?.partialSources?.length ?? 0) > 0) && (
            <div
              className={clsx(
                "border-b border-theme-border bg-theme-elevated px-4 py-2 text-xs",
                HEALTH_META.degraded.text,
              )}
            >
              {sourceError && <div>Deployment-source history could not be loaded.</div>}
              {runtimeError && (
                <div>
                  {hasRuntimeItems
                    ? "Application changes could not be refreshed. Previously loaded changes may be stale."
                    : "Application changes could not be loaded."}
                  {!hasRuntimeItems &&
                    items.some((item) => item.category === "deployment") &&
                    " Deployment-source history is still shown."}
                </div>
              )}
              {history?.partialSources?.map((message, index) => (
                <div key={`${message}-${index}`}>{message}</div>
              ))}
            </div>
          )}

          {loading && items.length === 0 && (
            <div className="flex items-center gap-2 px-4 py-8 text-sm text-theme-text-tertiary">
              <RefreshCw className="h-4 w-4 animate-spin" />
              Loading application timeline...
            </div>
          )}

          {groups.map(([label, dateItems]) => (
            <div key={label}>
              <div className="border-b border-theme-border bg-theme-base px-4 py-2 text-[10px] font-semibold uppercase tracking-wide text-theme-text-tertiary">
                {label}
              </div>
              <div className="divide-y divide-theme-border">
                {dateItems.map((item) => (
                  <ApplicationHistoryLine
                    key={item.id}
                    item={item}
                    gitopsManager={gitopsManager}
                    workloads={workloads}
                    onSelectWorkload={onSelectWorkload}
                    onNavigateToResource={onNavigateToResource}
                    onOpenSource={onOpenSource}
                  />
                ))}
              </div>
            </div>
          ))}

          {empty && (
            <div className="px-4 py-8">
              <EmptyState
                variant="inline"
                headline="No application activity in this range."
                body="Overview still shows the current application state."
              />
            </div>
          )}

          <div className="space-y-1 border-t border-theme-border px-4 py-2 text-xs text-theme-text-tertiary">
            {mode === "local" && (
              <div>
                Changes and problems reflect events retained by this Radar
                instance. Deployment-source history may cover a different
                period.
              </div>
            )}
            {mode === "retained" && (coverageRecordCount ?? 0) > 0 && (
              <div>
                Recording coverage is incomplete for part of this range.
              </div>
            )}
            {mode === "retained" && runtimeLimited && (
              <div>
                Showing the 10,000 most recent events in these namespaces. Older
                application activity in this range may not be included.
              </div>
            )}
            {retentionNote && <div>{retentionNote}</div>}
            {ringTruncated && (
              <div>
                {mode === "retained"
                  ? "Event history may be incomplete: the retained window exceeded its size limit, so the oldest activity is not loaded."
                  : "Event history may be incomplete: the recent-event buffer reached its limit, so the oldest activity is not shown."}
              </div>
            )}
          </div>
        </section>
      </div>
    </div>
  );
}

function ApplicationHistoryLine({
  item,
  gitopsManager,
  workloads,
  onSelectWorkload,
  onNavigateToResource,
  onOpenSource,
}: {
  item: ApplicationHistoryItem;
  gitopsManager?: GitOpsManager;
  workloads: AppWorkload[];
  onSelectWorkload: (workload: AppWorkload) => void;
  onNavigateToResource?: (resource: ResourceRef) => void;
  onOpenSource?: (source: AppSourceRef) => void;
}) {
  const revisions = useContext(WorkloadRevisionsContext);
  if (item.delivery && item.sourceRef) {
    return <DeliveryRecord record={item.delivery} source={item.sourceRef} onOpenSource={onOpenSource} />;
  }
  const candidates = item.resource
    ? workloads.filter(candidate =>
        candidate.kind.toLowerCase() === item.resource!.kind.toLowerCase() &&
        candidate.namespace === item.resource!.namespace &&
        candidate.name === item.resource!.name)
    : [];
  const resourceGroup = item.resource
    ? canonicalResourceGroup(item.resource.kind, item.resource.group)
    : undefined;
  const workload = resourceGroup !== undefined
    ? candidates.find(candidate => canonicalResourceGroup(candidate.kind, candidate.group) === resourceGroup)
    : candidates.length === 1 ? candidates[0] : undefined;
  const Icon =
    item.category === "deployment"
      ? GitCommit
      : item.category === "problem"
        ? AlertTriangle
        : item.resource
          ? getTopologyIcon(item.resource.kind)
          : Activity;
  const action =
    item.sourceRef && onOpenSource
      ? {
          label: sourceLinkLabel(item.sourceRef),
          run: () => onOpenSource(item.sourceRef!),
        }
      : workload
        ? { label: "Open workload", run: () => onSelectWorkload(workload) }
        : item.resource && onNavigateToResource
          ? {
              label: "Open resource",
              run: () => onNavigateToResource(item.resource!),
            }
          : null;
  const revisionAlreadyInTitle = Boolean(
    item.revision &&
    item.title.toLowerCase().startsWith("helm revision ") &&
    item.title.endsWith(item.revision),
  );

  return (
    <div className="grid grid-cols-[auto_minmax(0,1fr)_auto] gap-3 px-4 py-3">
      <div
        className={clsx(
          "flex h-8 w-8 shrink-0 items-center justify-center rounded-md border",
          item.category === "problem"
            ? clsx(
                "border-theme-border bg-theme-elevated",
                HEALTH_META.degraded.text,
              )
            : "border-theme-border bg-theme-elevated text-theme-text-secondary",
        )}
      >
        <Icon className="h-4 w-4" />
      </div>
      <div className="min-w-0">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-medium text-theme-text-primary">
            {item.title}
          </span>
          {item.status && (
            <span className={`${CHIP} ${historyStatusTone(item.status)}`}>
              {item.status}
            </span>
          )}
          {item.count && item.count > 1 && (
            <span className={`${CHIP} ${CHIP_TONE.muted}`}>{item.count}x</span>
          )}
        </div>
        {item.revision && !revisionAlreadyInTitle && (
          <div className="truncate font-mono text-sm text-theme-text-secondary">
            {item.revision}
          </div>
        )}
        {item.codeChanges?.map((change) => (
          <div key={change.id} className="mt-1 flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
            {item.codeChanges!.length > 1 && <span className="font-mono text-xs text-theme-text-tertiary">{change.container}</span>}
            <CodeChangeBadge from={change.from} omittedFrom={change.omittedFrom} to={change.to} rolledBack={change.rolledBack} />
            {change.to.repository && <span className="text-xs text-theme-text-tertiary">{formatRepoDisplayName(change.to.repository)}</span>}
            {change.reconstructed && <span className={`${CHIP} ${CHIP_TONE.neutral}`}>From ReplicaSet history</span>}
            {change.setBy && <CodeSetterNote setBy={change.setBy} gitopsManager={gitopsManager} />}
            {change.approximateTime && <ApproximateTimeMarker />}
          </div>
        ))}
        {item.detail && (
          <div className="mt-1 line-clamp-2 text-sm text-theme-text-tertiary">
            {item.detail}
          </div>
        )}
        {workload && revisions && <div>{revisions(workload)}</div>}
        {item.resource && (
          <button
            type="button"
            onClick={action?.run}
            disabled={!action}
            className={clsx(
              "mt-1 truncate text-xs",
              action
                ? "text-accent-text hover:underline"
                : "text-theme-text-tertiary",
            )}
          >
            {getKindLabel(item.resource.kind)} · {item.resource.namespace}/
            {item.resource.name}
          </button>
        )}
      </div>
      <div className="text-right text-xs text-theme-text-tertiary">
        <div>{item.codeChanges?.some((c) => c.approximateTime) ? "after " : ""}{applicationHistoryTimeLabel(item.timestamp)}</div>
        {item.initiatedBy && (
          <div className="mt-1 max-w-40 truncate">{item.initiatedBy}</div>
        )}
        {action && item.sourceRef && (
          <button
            type="button"
            onClick={action.run}
            className="mt-1 font-medium text-accent-text hover:underline"
          >
            {action.label}
          </button>
        )}
      </div>
    </div>
  );
}

function applicationHistoryCategoryLabel(
  category: ApplicationHistoryCategory | "all",
): string {
  if (category === "all") return "All";
  if (category === "deployment") return "Deployments";
  if (category === "problem") return "Problems";
  return "Changes";
}

function applicationHistoryDateLabel(timestamp: string): string {
  const date = new Date(timestamp);
  const today = new Date();
  const yesterday = new Date(today);
  yesterday.setDate(today.getDate() - 1);
  if (date.toDateString() === today.toDateString()) return "Today";
  if (date.toDateString() === yesterday.toDateString()) return "Yesterday";
  return new Intl.DateTimeFormat(undefined, {
    month: "short",
    day: "numeric",
    year: date.getFullYear() === today.getFullYear() ? undefined : "numeric",
  }).format(date);
}

function applicationHistoryTimeLabel(timestamp: string): string {
  return new Intl.DateTimeFormat(undefined, {
    hour: "2-digit",
    minute: "2-digit",
  }).format(new Date(timestamp));
}

function buildAppIssues(
  workloads: AppWorkload[],
  events: NonNullable<AppRow["events"]>,
): AppIssue[] {
  const issues: AppIssue[] = [];
  const issueByWorkload = new Map<string, AppIssue>();

  for (const workload of workloads) {
    const health = healthOf(workload.health);
    const notReady = workload.desired > 0 && workload.ready < workload.desired;
    const hasRestarts = (workload.restarts ?? 0) > 0;
    const hasReason = Boolean(workload.reason);
    const hasHealthProblem = health === "degraded" || health === "unhealthy";
    if (!hasHealthProblem && !notReady && !hasRestarts && !hasReason) continue;

    const severity: AppIssueSeverity =
      health === "unhealthy" || (workload.desired > 0 && workload.ready === 0)
        ? "error"
        : "warning";
    const detail = [
      notReady ? `${workload.ready}/${workload.desired} ready` : undefined,
      hasRestarts ? pluralize(workload.restarts, "restart") : undefined,
      workload.reason,
    ]
      .filter(Boolean)
      .join(" · ");
    const issue: AppIssue = {
      key: `workload:${workloadKey(workload)}`,
      severity,
      title: `${workload.name} ${health === "unhealthy" ? "is down" : health === "degraded" || notReady ? "is degraded" : "needs attention"}`,
      detail,
      workload,
    };
    issueByWorkload.set(workloadKey(workload), issue);
    issues.push(issue);
  }

  for (const event of events) {
    const workload = directWorkloadForEvent(event, workloads);
    if (workload) {
      const existing = issueByWorkload.get(workloadKey(workload));
      if (existing) {
        existing.detail = [existing.detail, event.reason]
          .filter(Boolean)
          .join(" · ");
        continue;
      }
      issues.push({
        key: `event:${event.object}:${event.reason}`,
        severity: "warning",
        title: `${event.reason} on ${workload.name}`,
        detail: event.message,
        workload,
      });
      continue;
    }
    issues.push({
      key: `event:${event.object}:${event.reason}`,
      severity: "warning",
      title: `${event.reason} on ${event.object}`,
      detail: event.message,
    });
  }

  const rank: Record<AppIssueSeverity, number> = {
    error: 0,
    warning: 1,
    info: 2,
  };
  return issues.sort(
    (a, b) =>
      rank[a.severity] - rank[b.severity] || a.title.localeCompare(b.title),
  );
}

function directWorkloadForEvent(
  event: NonNullable<AppRow["events"]>[number],
  workloads: AppWorkload[],
): AppWorkload | undefined {
  const parsed = parseEventObject(event.object);
  if (!parsed) return undefined;
  const matches = workloads.filter(
    (w) =>
      w.kind.toLowerCase() === parsed.kind.toLowerCase() &&
      w.name === parsed.name,
  );
  return matches.length === 1 ? matches[0] : undefined;
}

function parseEventObject(
  object: string,
): { kind: string; name: string } | null {
  const slash = object.indexOf("/");
  if (slash <= 0 || slash === object.length - 1) return null;
  return { kind: object.slice(0, slash), name: object.slice(slash + 1) };
}

function issueTone(severity: AppIssueSeverity): string {
  if (severity === "error") return CHIP_TONE.rose;
  if (severity === "warning") return CHIP_TONE.amber;
  return CHIP_TONE.blue;
}

function sourceLinkLabel(source: AppSourceRef): string {
  return `View ${sourceObjectLabel(source)}`;
}

function sourceInventoryLabel(source: AppSourceRef): string {
  if (source.type === "helm") return "Helm";
  if (source.tool === "argocd" || source.kind.toLowerCase() === "application")
    return "Argo CD";
  if (source.tool === "fluxcd") return "Flux";
  return "GitOps";
}

function SourceDeliveryStatus({
  status,
}: {
  status: NonNullable<AppRow["sourceStatus"]>;
}) {
  const values = [
    status.sync
      ? { label: status.sync, tone: sourceSyncHealth(status.sync) }
      : null,
    status.health
      ? { label: status.health, tone: sourceReportedHealth(status.health) }
      : null,
  ].filter(
    (value): value is { label: string; tone: AppHealth } => value !== null,
  );

  return (
    <span className="inline-flex min-w-0 items-center gap-2">
      {values.map((value, index) => (
        <span
          key={`${value.label}-${index}`}
          className="inline-flex min-w-0 items-center gap-1.5"
        >
          {index > 0 && (
            <span className="text-theme-text-tertiary" aria-hidden>
              ·
            </span>
          )}
          <StatusDot tone={mapHealthToTone(value.tone)} />
          <span className="truncate">{value.label}</span>
        </span>
      ))}
    </span>
  );
}

function formatAppEventTime(value?: string): string {
  if (!value || value.startsWith("0001-01-01T00:00:00")) return "";
  return value;
}

function ApplicationPanel({
  title,
  children,
}: {
  title: ReactNode;
  children: ReactNode;
}) {
  return (
    <section className="rounded-lg border border-theme-border bg-theme-surface p-4 shadow-theme-sm">
      <h2 className="mb-3 text-sm font-semibold text-theme-text-primary">
        {title}
      </h2>
      {children}
    </section>
  );
}

function ApplicationFact({
  label,
  value,
  detail,
  monoValue,
  monoDetail,
  variant = "card",
}: {
  label: string;
  value: ReactNode;
  detail?: string;
  monoValue?: boolean;
  monoDetail?: boolean;
  variant?: "card" | "row" | "bare";
}) {
  if (variant === "row") {
    return (
      <div className="min-w-0 border-b border-theme-border pb-3 last:border-b-0">
        <div className="text-[10px] font-semibold uppercase tracking-wide text-theme-text-tertiary">
          {label}
        </div>
        <div
          className={clsx(
            "mt-1 truncate text-sm font-semibold text-theme-text-primary",
            monoValue && "font-mono",
          )}
        >
          {value}
        </div>
        {detail && (
          <div
            className={clsx(
              "mt-0.5 truncate text-xs text-theme-text-tertiary",
              monoDetail && "font-mono",
            )}
          >
            {detail}
          </div>
        )}
      </div>
    );
  }

  if (variant === "bare") {
    return (
      <div className="min-w-0">
        <div className="text-[10px] font-semibold uppercase tracking-wide text-theme-text-tertiary">
          {label}
        </div>
        <div
          className={clsx(
            "mt-1 truncate text-sm font-semibold text-theme-text-primary",
            monoValue && "font-mono",
          )}
        >
          {value}
        </div>
        {detail && (
          <div
            className={clsx(
              "mt-0.5 truncate text-xs text-theme-text-tertiary",
              monoDetail && "font-mono",
            )}
          >
            {detail}
          </div>
        )}
      </div>
    );
  }

  return (
    <div className="min-w-0 rounded-lg border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
      <div className="text-[10px] font-semibold uppercase tracking-wide text-theme-text-tertiary">
        {label}
      </div>
      <div
        className={clsx(
          "mt-1 truncate text-sm font-semibold text-theme-text-primary",
          monoValue && "font-mono",
        )}
      >
        {value}
      </div>
      {detail && (
        <div
          className={clsx(
            "mt-0.5 truncate text-xs text-theme-text-tertiary",
            monoDetail && "font-mono",
          )}
        >
          {detail}
        </div>
      )}
    </div>
  );
}

function ApplicationScopeSelector({
  workloads,
  selectedWorkload,
  onSelect,
  onFocus,
}: {
  workloads: AppWorkload[];
  selectedWorkload: AppWorkload | null;
  onSelect: (key: string | null) => void;
  onFocus: (owner: WorkloadFocus) => void;
}) {
  const [open, setOpen] = useState(false);
  const { shouldRender, isOpen } = useAnimatedUnmount(
    open,
    overlayExitMs("menu"),
  );
  const [query, setQuery] = useState("");
  const rootRef = useDismissablePopover<HTMLDivElement>(open, setOpen);
  const selectedKey = selectedWorkload ? workloadKey(selectedWorkload) : null;
  const filteredWorkloads = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return workloads;
    return workloads.filter((w) =>
      `${w.kind} ${w.namespace} ${w.name}`.toLowerCase().includes(q),
    );
  }, [query, workloads]);

  if (workloads.length <= 1) {
    return selectedWorkload ? (
      <StaticWorkloadScope workload={selectedWorkload} />
    ) : (
      <span className="inline-flex max-w-[min(48vw,34rem)] items-center gap-2 rounded-md bg-theme-well px-2.5 py-1.5 text-sm ring-1 ring-inset ring-theme-border">
        <Boxes
          className="h-4 w-4 shrink-0 text-theme-text-secondary"
          aria-hidden
        />
        <span className="min-w-0 truncate font-medium text-theme-text-primary">
          Application
        </span>
      </span>
    );
  }

  return (
    <div ref={rootRef} className="relative min-w-0">
      <button
        type="button"
        onClick={() => setOpen((o) => !o)}
        aria-haspopup="listbox"
        aria-expanded={open}
        className="inline-flex max-w-[min(48vw,34rem)] items-center gap-2 rounded-md bg-theme-base px-2.5 py-1.5 text-sm ring-1 ring-inset ring-theme-border hover:bg-theme-hover"
      >
        {selectedWorkload ? (
          <WorkloadKindIcon workload={selectedWorkload} />
        ) : (
          <Boxes
            className="h-4 w-4 shrink-0 text-theme-text-secondary"
            aria-hidden
          />
        )}
        <span className="min-w-0 truncate font-medium text-theme-text-primary">
          {selectedWorkload ? selectedWorkload.name : "Application"}
        </span>
        {selectedWorkload && (
          <span className="hidden shrink-0 text-xs uppercase tracking-wide text-theme-text-tertiary md:inline">
            {selectedWorkload.kind}
          </span>
        )}
        <ChevronDown
          className={clsx(
            "h-3.5 w-3.5 shrink-0 text-theme-text-tertiary transition-transform",
            open && "rotate-180",
          )}
          aria-hidden
        />
      </button>
      {shouldRender && (
        <div
          role="listbox"
          inert={!open}
          className={clsx(
            "absolute left-0 top-full z-50 mt-1 w-[min(32rem,calc(100vw-2rem))] origin-top-left overflow-hidden rounded-md border border-theme-border bg-theme-raised shadow-theme-md",
            TRANSITION_MENU,
            isOpen
              ? "opacity-100 translate-y-0 scale-100"
              : "opacity-0 -translate-y-1 scale-[0.97]",
            !open && "pointer-events-none",
          )}
          style={overlayTransitionStyle(isOpen, "menu")}
          onMouseLeave={() => onFocus(null)}
        >
          <div className="border-b border-theme-border p-1">
            <ScopeOption
              active={selectedKey === null}
              icon={
                <Boxes
                  className="h-4 w-4 text-theme-text-secondary"
                  aria-hidden
                />
              }
              title="Application"
              subtitle="App scope"
              onClick={() => {
                setOpen(false);
                onSelect(null);
              }}
              onMouseEnter={() => onFocus(null)}
            />
          </div>
          <div className="border-b border-theme-border px-2 py-1.5">
            <div className="flex items-center justify-between gap-3">
              <span className="text-[10px] font-semibold uppercase tracking-wide text-theme-text-tertiary">
                Workloads
              </span>
              <span className="rounded-full bg-theme-hover px-1.5 text-[10px] font-medium text-theme-text-tertiary">
                {workloads.length}
              </span>
            </div>
            {workloads.length > 8 && (
              <label className="mt-2 flex items-center gap-2 rounded-md bg-theme-well px-2 py-1 ring-1 ring-inset ring-theme-border">
                <Search
                  className="h-3.5 w-3.5 shrink-0 text-theme-text-tertiary"
                  aria-hidden
                />
                <input
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                  placeholder="Filter workloads..."
                  className="min-w-0 flex-1 bg-transparent text-sm text-theme-text-primary outline-none placeholder:text-theme-text-tertiary"
                />
              </label>
            )}
          </div>
          <div className="max-h-80 overflow-y-auto p-1">
            {filteredWorkloads.length === 0 ? (
              <div className="px-2 py-4 text-center text-sm text-theme-text-tertiary">
                No workloads match.
              </div>
            ) : (
              filteredWorkloads.map((w) => {
                const key = workloadKey(w);
                return (
                  <ScopeOption
                    key={key}
                    active={selectedKey === key}
                    icon={<WorkloadKindIcon workload={w} />}
                    title={w.name}
                    subtitle={`${w.kind} · ${w.ready}/${w.desired} ready${w.reason ? ` · ${w.reason}` : ""}`}
                    onClick={() => {
                      setOpen(false);
                      onSelect(key);
                    }}
                    onMouseEnter={() => onFocus(key)}
                  />
                );
              })
            )}
          </div>
        </div>
      )}
    </div>
  );
}

function TopologyWorkloadLegend({
  workloads,
  colorByWorkload,
  focusedOwnerId,
  showSharedOrUnscoped,
  onFocus,
  onSelectWorkload,
  deploymentLayer,
  deploymentSource,
  onOpenSource,
}: {
  workloads: AppWorkload[];
  colorByWorkload: Map<string, number> | null;
  focusedOwnerId: WorkloadFocus;
  showSharedOrUnscoped: boolean;
  onFocus: (owner: WorkloadFocus) => void;
  onSelectWorkload: (workload: AppWorkload) => void;
  deploymentLayer: DeploymentTopologyLayer | null;
  deploymentSource?: AppSourceRef;
  onOpenSource?: (source: AppSourceRef) => void;
}) {
  const managedOnlyCount = deploymentLayer?.managedOnly.length ?? 0;
  const runtimeOnlyCount = deploymentLayer?.runtimeOnlyCount ?? 0;
  const showSourceDifferences =
    !!deploymentSource && managedOnlyCount + runtimeOnlyCount > 0;
  const sourceLabel = deploymentSource
    ? sourceInventoryLabel(deploymentSource)
    : "";

  return (
    <div className="absolute left-4 top-4 z-10 w-[min(18.5rem,calc(100%-2rem))] 2xl:w-[min(22rem,calc(100%-2rem))] overflow-hidden rounded-lg border border-theme-border bg-theme-raised/95 shadow-theme-md backdrop-blur">
      <div className="flex items-center justify-between gap-3 border-b border-theme-border bg-theme-base px-3 py-2">
        <span className="text-xs font-semibold text-theme-text-primary">
          Workloads
        </span>
        <span className="rounded-full bg-theme-hover px-1.5 text-[10px] font-medium text-theme-text-tertiary">
          {workloads.length}
        </span>
      </div>
      <div
        className="max-h-72 overflow-y-auto p-1"
        onMouseLeave={() => onFocus(null)}
      >
        {workloads.map((w) => {
          const key = workloadKey(w);
          const idx = colorByWorkload?.get(key);
          const hue = idx != null ? workloadHue(idx) : null;
          return (
            <ScopeOption
              key={key}
              compact
              active={focusedOwnerId === key}
              accentColor={hue?.swatch}
              icon={<WorkloadKindIcon workload={w} compact />}
              title={w.name}
              subtitle={`${w.kind} · ${w.ready}/${w.desired}`}
              onClick={() => onSelectWorkload(w)}
              onMouseEnter={() => onFocus(key)}
            />
          );
        })}
        {showSharedOrUnscoped && (
          <ScopeOption
            compact
            muted
            active={focusedOwnerId === NEUTRAL_OWNER}
            icon={<SharedScopeMarker />}
            title="Shared / unscoped"
            onMouseEnter={() => onFocus(NEUTRAL_OWNER)}
          />
        )}
      </div>
      {showSourceDifferences && deploymentSource && (
        <div className="border-t border-theme-border px-3 py-2.5">
          <div className="mb-1.5 text-[10px] font-semibold uppercase tracking-wide text-theme-text-tertiary">
            Source differences
          </div>
          <div className="space-y-1">
            {managedOnlyCount > 0 && (
              <div className="flex items-center gap-2 px-1.5 py-1 text-xs text-theme-text-secondary">
                <DeploymentSourceLogo source={deploymentSource} />
                <span className="min-w-0 flex-1">
                  <span className="block">
                    {managedOnlyCount} only in {sourceLabel}
                  </span>
                  {deploymentLayer?.managedOnlySummary && (
                    <span className="mt-0.5 block text-[10px] text-theme-text-tertiary">
                      {deploymentLayer.managedOnlySummary}
                    </span>
                  )}
                </span>
                {onOpenSource && (
                  <Tooltip content={`Open ${sourceLabel} view`} delay={150}>
                    <button
                      type="button"
                      onClick={() => onOpenSource(deploymentSource)}
                      className="rounded p-0.5 text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-primary"
                    >
                      <ExternalLink className="h-3 w-3" aria-hidden />
                    </button>
                  </Tooltip>
                )}
              </div>
            )}
            {runtimeOnlyCount > 0 && (
              <div className="flex items-center gap-2 px-1.5 py-1 text-xs text-theme-text-secondary">
                <Radio
                  className="h-3.5 w-3.5 shrink-0 text-theme-text-tertiary"
                  aria-hidden
                />
                <span>
                  {pluralize(runtimeOnlyCount, "runtime-only resource")}
                </span>
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  );
}

function DeploymentSourceLogo({ source }: { source: AppSourceRef }) {
  const sourceLabel = sourceInventoryLabel(source);
  const logo =
    sourceLabel === "Argo CD"
      ? argoCdLogo
      : sourceLabel === "Flux"
        ? fluxLogo
        : null;
  if (!logo)
    return (
      <Layers
        className="h-3.5 w-3.5 shrink-0 text-theme-text-tertiary"
        aria-hidden
      />
    );
  return <img src={logo} alt="" className="h-4 w-4 shrink-0 object-contain" />;
}

function StaticWorkloadScope({ workload }: { workload: AppWorkload }) {
  return (
    <span className="inline-flex max-w-[min(48vw,34rem)] items-center gap-2 rounded-md bg-theme-well px-2.5 py-1.5 text-sm ring-1 ring-inset ring-theme-border">
      <WorkloadKindIcon workload={workload} />
      <span className="min-w-0 truncate font-medium text-theme-text-primary">
        {workload.name}
      </span>
      <span className="hidden shrink-0 text-xs uppercase tracking-wide text-theme-text-tertiary md:inline">
        {workload.kind}
      </span>
    </span>
  );
}

function WorkloadKindIcon({
  workload,
  compact,
}: {
  workload: AppWorkload;
  compact?: boolean;
}) {
  const KindIcon = getTopologyIcon(workload.kind);
  return (
    <span
      className={clsx(
        "relative flex shrink-0 items-center justify-center",
        compact ? "h-4 w-4" : "h-5 w-5",
      )}
      aria-hidden
    >
      <KindIcon
        className={clsx(
          "text-theme-text-secondary",
          compact ? "h-3.5 w-3.5" : "h-4 w-4",
        )}
      />
      <StatusDot
        tone={mapHealthToTone(healthOf(workload.health))}
        size="xs"
        className="absolute -bottom-0.5 -right-0.5 ring-2 ring-theme-base"
      />
    </span>
  );
}

function SharedScopeMarker() {
  return (
    <span className="flex w-5 shrink-0 items-center gap-1" aria-hidden>
      <span className="block h-4 w-1 rounded-full bg-theme-border" />
      <span className="h-1.5 w-1.5 rounded-full bg-theme-border" />
    </span>
  );
}

function ScopeOption({
  active,
  muted,
  compact,
  onClick,
  onMouseEnter,
  icon,
  title,
  subtitle,
  accentColor,
}: {
  active?: boolean;
  muted?: boolean;
  compact?: boolean;
  onClick?: () => void;
  onMouseEnter?: () => void;
  icon: ReactNode;
  title: string;
  subtitle?: string;
  accentColor?: string;
}) {
  const className = clsx(
    "relative flex w-full items-center gap-2 rounded-md text-left transition-colors",
    compact ? "px-2 py-1.5" : "px-2 py-2",
    active ? "selection selection-ring" : onClick && "hover:bg-theme-hover",
    !onClick && "cursor-default",
  );
  const inner = (
    <>
      {accentColor && (
        <span
          className="absolute inset-y-2 left-0 w-1 rounded-full"
          style={{ background: accentColor }}
          aria-hidden
        />
      )}
      {icon}
      <span className="min-w-0 flex-1">
        <span
          className={clsx(
            "block truncate text-sm",
            muted
              ? "text-theme-text-tertiary"
              : "font-medium text-theme-text-primary",
          )}
        >
          {title}
        </span>
        {subtitle && (
          <span className="block truncate text-[10px] uppercase tracking-wide text-theme-text-tertiary">
            {subtitle}
          </span>
        )}
      </span>
    </>
  );
  return onClick ? (
    <button
      type="button"
      onClick={onClick}
      onMouseEnter={onMouseEnter}
      className={className}
    >
      {inner}
    </button>
  ) : (
    <div onMouseEnter={onMouseEnter} className={className}>
      {inner}
    </div>
  );
}

function useDismissablePopover<T extends HTMLElement>(
  open: boolean,
  setOpen: (open: boolean) => void,
) {
  const rootRef = useRef<T>(null);
  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => {
      if (rootRef.current && !rootRef.current.contains(e.target as Node))
        setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
    };
  }, [open, setOpen]);
  return rootRef;
}

function renderRuntime(
  scopeKey: string,
  workload: SelectedAppWorkload | undefined,
  renderWorkload: ApplicationDetailProps["renderWorkload"],
  context: AppWorkloadRenderContext,
): ReactNode {
  if (!workload) {
    return (
      <div className="rounded-md border border-dashed border-theme-border p-8 text-center text-sm text-theme-text-tertiary">
        This application has no inspectable workloads.
      </div>
    );
  }
  return (
    <div className="flex h-full min-h-0 flex-col">
      <div key={JSON.stringify([scopeKey, workloadKey(workload)])} className="min-h-0 flex-1">
        {renderWorkload(workload, context)}
      </div>
    </div>
  );
}

function restartWarning(
  workloads: AppWorkload[],
): { restarts: number; reason?: string; workload: string } | null {
  let worst: { restarts: number; reason?: string; workload: string } | null =
    null;
  for (const w of workloads) {
    const r = w.restarts ?? 0;
    if (r > 0 && (!worst || r > worst.restarts)) {
      worst = {
        restarts: r,
        reason: w.reason,
        workload: `${w.kind}/${w.name}`,
      };
    }
  }
  return worst;
}

// A switcher pill's tooltip: the instance, its version, and why it belongs to
// this app when the host says.
function InstanceTooltip({ instance, code }: { instance: AppIdentityInstance; code?: AppCodeEnv }) {
  const commit = envCommitLabel(code);
  const repo = code?.commits.length === 1 ? commitRepoLabel(code.commits[0]) : "";
  return (
    <span className="block max-w-xs">
      <span className="block">
        {instance.name}
        {instance.version ? ` · ${instance.version}` : instance.configuredVersion ? ` · ${instance.configuredVersion} (configured)` : ""}
      </span>
      {commit && commit !== "—" && (
        <span className="block">
          Code <span className="font-mono">{commit}</span>
          {repo && ` · ${repo}`}
        </span>
      )}
      {instance.evidence && (
        <span className="mt-0.5 block text-theme-text-tertiary">{instance.evidence}</span>
      )}
    </span>
  );
}

function InstanceVersion({ instance }: { instance: AppIdentityInstance }) {
  const version = instance.version || instance.configuredVersion;
  if (!version) return null;
  return (
    <span className="text-[10px] text-theme-text-tertiary">
      <span className="font-mono">{midTruncate(version, 18)}</span>
      {!instance.version && " (configured)"}
    </span>
  );
}

function EnvSwitcher({
  instances,
  identityKey,
  activeKey,
  onSwitch,
  showVersions,
  code,
}: {
  instances: AppIdentityInstance[];
  identityKey?: string;
  activeKey: string;
  onSwitch?: (appKey: string) => void;
  showVersions: boolean;
  code?: AppCodeEnv[];
}) {
  const [open, setOpen] = useState(false);
  const { shouldRender, isOpen } = useAnimatedUnmount(
    open,
    overlayExitMs("menu"),
  );
  const rootRef = useDismissablePopover<HTMLDivElement>(open, setOpen);
  const actualEnvironments = useMemo(() => instances.filter((inst) => !inst.aggregate), [instances]);

  const envInstances = useMemo(
    () => collapseIdentityInstances(actualEnvironments, activeKey),
    [actualEnvironments, activeKey],
  );
  const lag = appGroupLagMessage(envInstances);
  const active =
    envInstances.find((i) => i.appKey === activeKey) ??
    instances.find((i) => i.appKey === activeKey);
  const envCounts = useMemo(() => {
    const counts = new Map<string, number>();
    for (const inst of instances)
      counts.set(inst.env, (counts.get(inst.env) ?? 0) + 1);
    return counts;
  }, [instances]);
  const instanceLabel = (inst: AppIdentityInstance) =>
    (envCounts.get(inst.env) ?? 0) > 1 ? inst.name : inst.detail || inst.name;
  const lagChip = lag && (
    <span className={`${CHIP} ${CHIP_TONE.amber}`}>{lag}</span>
  );
  const codeByKey = useMemo(() => new Map((code ?? []).map((c) => [c.appKey, c])), [code]);
  const evidenceChip = actualEnvironments.some((inst) => inst.evidence) && (
    <Tooltip content={<AppIdentityTooltip identityKey={identityKey} members={actualEnvironments.map(
      ({ name, env, confidence, evidence = "" }) => ({ name, env, confidence, evidence }),
    )} />} delay={150}>
      <span role="img" aria-label="Application grouping evidence" className="inline-flex cursor-default items-center rounded-sm bg-theme-hover px-1 py-px ring-1 ring-inset ring-theme-border">
        <Layers className="h-3 w-3 text-theme-text-tertiary" aria-hidden />
      </span>
    </Tooltip>
  );

  const orderedInstances = [...instances.filter((inst) => inst.aggregate), ...instances.filter((inst) => !inst.aggregate)];
  const envCount = envInstances.length;
  if (envCount <= 4) {
    return (
      <span className="flex flex-wrap items-center gap-1">
        {orderedInstances.map((inst) => {
          const isActive = inst.appKey === activeKey;
          const duplicateEnv = (envCounts.get(inst.env) ?? 0) > 1;
          return (
            <Tooltip
              key={inst.appKey}
              content={<InstanceTooltip instance={inst} code={codeByKey.get(inst.appKey)} />}
              delay={150}
            >
              <button
                type="button"
                disabled={isActive}
                aria-current={isActive ? "true" : undefined}
                onClick={() => !isActive && onSwitch?.(inst.appKey)}
                className={clsx(
                  "inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-xs ring-1 ring-inset transition-colors",
                  isActive
                    ? "selection selection-ring font-medium"
                    : "bg-theme-surface ring-theme-border hover:bg-theme-hover",
                )}
              >
                <StatusDot tone={mapHealthToTone(inst.health)} />
                {inst.env}
                {showVersions && <InstanceVersion instance={inst} />}
                {inst.detail || duplicateEnv ? (
                  <span className="max-w-32 truncate text-theme-text-tertiary">
                    {instanceLabel(inst)}
                  </span>
                ) : null}
              </button>
            </Tooltip>
          );
        })}
        {evidenceChip}
        {lagChip}
      </span>
    );
  }

  return (
    <div ref={rootRef} className="relative flex items-center gap-1">
      <button
        type="button"
        onClick={() => setOpen((o) => !o)}
        aria-expanded={open}
        className="inline-flex items-center gap-1.5 rounded-md bg-theme-surface px-2 py-0.5 text-xs ring-1 ring-inset ring-theme-border hover:bg-theme-hover"
      >
        {active && <StatusDot tone={mapHealthToTone(active.health)} />}
        <span className="font-medium">{active?.env ?? "—"}</span>
        <span className="text-theme-text-tertiary">
          · {envCount} environments
        </span>
        <ChevronDown
          className={clsx(
            "h-3 w-3 text-theme-text-tertiary transition-transform",
            open && "rotate-180",
          )}
          aria-hidden
        />
      </button>
      {evidenceChip}
      {lagChip}
      {shouldRender && (
        <div
          role="group"
          aria-label="Environments"
          inert={!open}
          className={clsx(
            "absolute left-0 top-full z-50 mt-1 max-h-80 w-80 origin-top-left overflow-y-auto rounded-md border border-theme-border bg-theme-raised p-1 shadow-theme-md",
            TRANSITION_MENU,
            isOpen
              ? "opacity-100 translate-y-0 scale-100"
              : "opacity-0 -translate-y-1 scale-[0.97]",
            !open && "pointer-events-none",
          )}
          style={overlayTransitionStyle(isOpen, "menu")}
        >
          {orderedInstances.map((inst) => {
            const isActive = inst.appKey === activeKey;
            return (
              <Tooltip
                key={inst.appKey}
                content={<InstanceTooltip instance={inst} code={codeByKey.get(inst.appKey)} />}
                delay={150}
                position="right"
                wrapperClassName="w-full"
              >
                <button
                  type="button"
                  aria-current={isActive ? "true" : undefined}
                  onClick={() => {
                    setOpen(false);
                    if (!isActive) onSwitch?.(inst.appKey);
                  }}
                  className={clsx(
                    "flex w-full items-center gap-2 rounded px-2 py-1.5 text-left text-xs",
                    isActive
                      ? "selection selection-ring"
                      : "hover:bg-theme-hover",
                  )}
                >
                  <StatusDot tone={mapHealthToTone(inst.health)} />
                  <span className={clsx("truncate font-medium text-theme-text-primary", inst.aggregate ? "min-w-0 flex-1" : "w-24 shrink-0")}>
                    {inst.env}
                  </span>
                  {!inst.aggregate && <span className="min-w-0 flex-1 truncate text-theme-text-secondary">{instanceLabel(inst)}</span>}
                  <InstanceVersion instance={inst} />
                </button>
              </Tooltip>
            );
          })}
        </div>
      )}
    </div>
  );
}
