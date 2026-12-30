import { hasPrometheusCharts, metricsSourceChecking, metricsSourceUnavailable } from '../../api/prometheusCharts'
import { clsx } from "clsx";
import { useMemo, type ReactNode } from "react";
import { useSearchParams } from "react-router-dom";
import { Loader2 } from "lucide-react";
import { Disclosure } from "@skyhook-io/k8s-ui/components/ui/Disclosure";
import { ClusterScopeNote } from "@skyhook-io/k8s-ui/components/ui/ClusterScopeNote";
import { isClusterScopeWithheld } from "@skyhook-io/k8s-ui/types/cluster-scope";
import {
  AreaChart,
  SeriesLegend,
  computeSaturation,
  describePodCoverage,
  PARTIAL_DATA_NOTE,
  type ChartAnnotation,
  type ReferenceLine,
} from "@skyhook-io/k8s-ui/components/charts";
import {
  SEVERITY_BADGE,
  SEVERITY_TEXT,
  type Severity,
} from "@skyhook-io/k8s-ui/utils/badge-colors";
import {
  usePrometheusStatus,
  usePrometheusResourceMetrics,
  useAutoPromConnect,
  type PrometheusMetricCategory,
  type PrometheusTimeRange,
} from "../../api/client";
import {
  MetricsSummary,
  TIME_RANGES,
  WORKLOAD_CATEGORIES,
  NODE_CATEGORIES,
  computeRequestLimitLines,
  type CategoryDef,
} from "./PrometheusCharts";
import { RestartEventLane, buildSparseRestartAnnotations } from "./RestartChart";
import { Tooltip } from "../ui/Tooltip";
import { HistoryNotice, WorkloadMetricsSection } from "./WorkloadMetricsSection";
import { GPUHistoryLatest, GPUHistoryPlot, useGPUHistory, type GPUHistoryPanel } from "./GPUHistoryCharts";
import { previousPodsSharingNote } from "./gpuHistorySeries";
import { RightsizingStrip } from "./RightsizingStrip";
import type { Relationships } from "@skyhook-io/k8s-ui";
import type { NavigateToResource } from "../../utils/navigation";
import { leastCertainScope, NAME_MATCHED_CLUSTER_NOTE, NAME_MATCHED_SUMMARY } from "./nameMatchedScope";
import { MetricsNotConnected, OpenObserveUnavailable } from "./MetricsNotConnected";

// Used when MetricsTabContent is in expanded (full-screen) mode. Drawer mode
// uses the single-chart tabbed `PrometheusCharts` instead — drawer width
// can't fit the grid cleanly.
export interface PrometheusChartsGridProps {
  kind: string;
  group?: string;
  namespace: string;
  name: string;
  /** Optional full K8s resource for request/limit overlay derivation. */
  resource?: any;
  relationships?: Relationships | null;
  onNavigateToResource?: NavigateToResource;
  /** Fill and scroll its container (default). False lets the parent scroll it with content below. */
  fill?: boolean;
  workloadTotals?: ReactNode;
  showRightsizing?: boolean;
}

const SUPPORTED_KINDS = new Set([
  "Pod",
  "Deployment",
  "StatefulSet",
  "DaemonSet",
  "ReplicaSet",
  "Job",
  "CronJob",
  "Node",
]);

export function PrometheusChartsGrid({
  kind,
  group,
  namespace,
  name,
  resource,
  relationships,
  onNavigateToResource,
  fill = true,
  workloadTotals,
  showRightsizing = true,
}: PrometheusChartsGridProps) {
  useAutoPromConnect();
  const { data: status, isLoading: statusLoading } = usePrometheusStatus();
  const isConnected = hasPrometheusCharts(status);
  const isSupported = SUPPORTED_KINDS.has(kind);
  const isWorkload = ["Deployment", "StatefulSet", "DaemonSet"].includes(kind);
  const showRestartLane = isSupported && kind !== "Node";

  const [searchParams, setSearchParams] = useSearchParams();
  const timeRange = TIME_RANGES.find((range) => range.value === searchParams.get("metricsRange"))?.value ?? "1h";

  const categories = kind === "Node" ? NODE_CATEGORIES : WORKLOAD_CATEGORIES;

  // CPU + memory get reference-line overlays when a resource is provided.
  // Computed once at the parent so each panel can stay otherwise generic.
  const cpuRefLines = useMemo<ReferenceLine[] | undefined>(
    () =>
      resource ? computeRequestLimitLines(resource, kind, "cpu") : undefined,
    [resource, kind],
  );
  const memRefLines = useMemo<ReferenceLine[] | undefined>(
    () =>
      resource ? computeRequestLimitLines(resource, kind, "memory") : undefined,
    [resource, kind],
  );

  // Read from the cache the network and storage charts fill; never fetches itself.
  const rxScope = usePrometheusResourceMetrics(kind, namespace, name, "network_rx", timeRange, false).data?.clusterScope;
  const txScope = usePrometheusResourceMetrics(kind, namespace, name, "network_tx", timeRange, false).data?.clusterScope;
  const diskScope = usePrometheusResourceMetrics(kind, namespace, name, "filesystem", timeRange, false).data?.clusterScope;
  const hasDisk = kind === "Node" || !status?.gkeSystemMetrics || status.connected;
  const nameMatchedScope = leastCertainScope(hasDisk ? [rxScope, txScope, diskScope] : [rxScope, txScope]);
  const nameMatchedNote = NAME_MATCHED_CLUSTER_NOTE[nameMatchedScope];

  // Single restart fetch shared between RestartEventLane and sparse single-Pod
  // CPU/Memory chart overlays.
  const restartsQuery = usePrometheusResourceMetrics(
    kind,
    namespace,
    name,
    "restarts",
    timeRange,
    showRestartLane && isConnected,
  );
  const sparsePodRestartAnnotations = useMemo<ChartAnnotation[] | undefined>(() => {
    if (kind !== "Pod") return undefined;
    const list = buildSparseRestartAnnotations(restartsQuery.data);
    return list.length > 0 ? list : undefined;
  }, [kind, restartsQuery.data]);

  const gpu = useGPUHistory({ kind, namespace, name, resource, range: timeRange, enabled: isConnected, previousPods: isWorkload, explainUnread: kind === "Node" });

  if (!isSupported) return null;

  const rangeControl = <select
          aria-label="Metrics time range"
          value={timeRange}
          onChange={(e) => {
            const next = new URLSearchParams(searchParams);
            next.set("metricsRange", e.target.value);
            setSearchParams(next, { replace: true });
          }}
          className="ml-auto rounded-md border border-theme-border bg-theme-elevated px-2 py-1 text-xs text-theme-text-secondary shadow-theme-sm focus:outline-none focus:ring-1 focus:ring-accent/50"
        >
          {TIME_RANGES.map((tr) => (
            <option key={tr.value} value={tr.value}>
              {tr.label}
            </option>
          ))}
        </select>;

  // OpenObserve down takes only its own charts: workload totals from another
  // source and the restart lane stay, as they do when Prometheus isn't set up.
  if (status && metricsSourceUnavailable(status)) {
    const notice = (
      <OpenObserveUnavailable status={status} compact={!!workloadTotals} />
    );
    if (!workloadTotals && !showRestartLane) return notice;
    return (
      <div className={clsx("space-y-4 p-4", fill && "h-full overflow-auto")}>
        {workloadTotals && <div className="flex">{rangeControl}</div>}
        {notice}
        {workloadTotals}
        {showRestartLane && <RestartEventLane kind={kind} namespace={namespace} name={name} range={timeRange} />}
      </div>
    );
  }

  if (workloadTotals && !isConnected) {
    return (
      <div className={clsx("space-y-4 p-4", fill && "h-full overflow-auto")}>
        <div className="flex">{rangeControl}</div>
        {workloadTotals}
        <RestartEventLane kind={kind} namespace={namespace} name={name} range={timeRange} />
      </div>
    );
  }

  if (statusLoading) {
    return (
      <div className="flex items-center justify-center py-12 text-theme-text-tertiary">
        <Loader2 className="w-5 h-5 animate-spin mr-2" />
        Checking Prometheus availability...
      </div>
    );
  }

  if (!isConnected && (status?.discovering || metricsSourceChecking(status))) {
    return (
      <div className="flex items-center justify-center py-12 text-theme-text-tertiary">
        <Loader2 className="w-5 h-5 animate-spin mr-2" />
        {metricsSourceChecking(status) ? "Checking OpenObserve…" : "Discovering Prometheus…"}
      </div>
    );
  }

  if (!isConnected) return <MetricsNotConnected status={status} isWorkload={isWorkload} />;

  const findCategory = (
    key: PrometheusMetricCategory,
  ): CategoryDef | undefined => categories.find((c) => c.key === key);

  const primaryCats: { def: CategoryDef; refLines?: ReferenceLine[] }[] = [];
  const cpu = findCategory("cpu");
  if (cpu) primaryCats.push({ def: cpu, refLines: cpuRefLines });
  const mem = findCategory("memory");
  if (mem) primaryCats.push({ def: mem, refLines: memRefLines });
  if (kind !== "Node") {
    const rx = findCategory("network_rx");
    if (rx) primaryCats.push({ def: rx });
    const tx = findCategory("network_tx");
    if (tx) primaryCats.push({ def: tx });
  }
  const disk = hasDisk ? findCategory("filesystem") : undefined;
  const gpuPanels = gpu.panels.map((panel) => (
    <GPUHistoryChartPanel key={`gpu-${panel.metric}`} panel={panel} data={gpu.data} scopeWithheld={gpu.scopeWithheld} loading={gpu.loading} error={gpu.error} />
  ));
  const chartPanels = disk ? [...primaryCats, { def: disk }] : primaryCats;
  const renderPanel = ({ def, refLines }: { def: CategoryDef; refLines?: ReferenceLine[] }) => (
    <MetricsPanel
      key={def.key}
      category={def}
      kind={kind}
      namespace={namespace}
      name={name}
      timeRange={timeRange}
      referenceLines={refLines}
      annotations={def.key === "cpu" || def.key === "memory" ? sparsePodRestartAnnotations : undefined}
    />
  );

  return (
    <div className={clsx("flex flex-col min-w-0 w-full", fill && "h-full overflow-auto")}>
      {!isWorkload && <div className="flex shrink-0 items-center justify-between gap-3 px-4 pt-3">{rangeControl}</div>}

      {isWorkload && (
        <WorkloadMetricsSection key={`${kind}/${namespace}/${name}`} kind={kind} namespace={namespace} name={name} range={timeRange}
          controls={rangeControl} workloadTotals={workloadTotals}
          cpuReferenceLines={cpuRefLines} memoryReferenceLines={memRefLines}
          nameMatchedCharts={{ cpu: cpu && renderPanel({ def: cpu }), memory: mem && renderPanel({ def: mem }) }}
          gpuCharts={gpuPanels.length > 0 && <section aria-label="GPU over time">
            <div className="mb-2 flex flex-wrap items-baseline gap-x-3 gap-y-1">
              <h3 className="text-sm font-semibold text-theme-text-primary">GPU</h3>
              {!gpu.loading && !gpu.error && !gpu.scopeWithheld && <HistoryNotice scope={gpu.data?.history} note={previousPodsSharingNote(gpu.data)} />}
            </div>
            <div className="metrics-chart-grid">{gpuPanels}</div>
          </section>}
          restartLane={showRestartLane && <div className="mb-3"><RestartEventLane kind={kind} namespace={namespace} name={name} range={timeRange} metricsQuery={restartsQuery} /></div>} />
      )}

      {/* Restart lane sits above the grid so its markers visually align with
          the time axis of the charts below. */}
      {showRestartLane && !isWorkload && (
        <div className="px-4 pt-3">
          <RestartEventLane
            kind={kind}
            namespace={namespace}
            name={name}
            range={timeRange}
            metricsQuery={restartsQuery}
          />
        </div>
      )}

      <div className="metrics-layout min-w-0 px-4 pt-4">
        {isWorkload && <h3 className="mb-2 text-sm font-semibold text-theme-text-primary">{disk ? "Network and storage" : "Network"}</h3>}
        {isWorkload && <Disclosure className="mb-2 text-xs text-theme-text-secondary" summary={`Pod-name matched · ${NAME_MATCHED_SUMMARY[nameMatchedScope]}`}>
          <p className="mt-2 max-w-2xl text-sm leading-relaxed">These charts match current Pod names, independently of the identity-checked charts above. {nameMatchedNote ?? "Matching names in a shared backend may include another cluster."}</p>
        </Disclosure>}
        <div className="metrics-chart-grid">
          {isWorkload
            ? chartPanels.filter(({ def }) => def.key !== "cpu" && def.key !== "memory").map(renderPanel)
            : [...chartPanels.slice(0, 2).map(renderPanel), ...gpuPanels, ...chartPanels.slice(2).map(renderPanel)]}
        </div>
      </div>

      <PodCoverageNote
        kind={kind}
        namespace={namespace}
        name={name}
        timeRange={timeRange}
        category={isWorkload ? "network_rx" : "cpu"}
      />
      {showRightsizing && status?.connected && isWorkload && (
        <div className="px-4 pb-4 empty:hidden">
          <RightsizingStrip kind={kind} group={group} namespace={namespace} name={name} relationships={relationships} onNavigateToResource={onNavigateToResource} />
        </div>
      )}
    </div>
  );
}

function PodCoverageNote({
  kind,
  namespace,
  name,
  timeRange,
  category,
}: {
  kind: string;
  namespace: string;
  name: string;
  timeRange: PrometheusTimeRange;
  category: PrometheusMetricCategory;
}) {
  const { data } = usePrometheusResourceMetrics(
    kind,
    namespace,
    name,
    category,
    timeRange,
    true,
  );
  const note = data ? describePodCoverage(data) : undefined;
  if (!note) return null;
  return <p className="px-4 pt-2 pb-4 text-xs text-theme-text-tertiary">{note}</p>;
}

interface MetricsPanelProps {
  category: CategoryDef;
  kind: string;
  namespace: string;
  name: string;
  timeRange: PrometheusTimeRange;
  referenceLines?: ReferenceLine[];
  annotations?: ChartAnnotation[];
}

function MetricsPanel({
  category,
  kind,
  namespace,
  name,
  timeRange,
  referenceLines,
  annotations,
}: MetricsPanelProps) {
  const {
    data: metrics,
    isLoading,
    error,
  } = usePrometheusResourceMetrics(
    kind,
    namespace,
    name,
    category.key,
    timeRange,
    true,
  );

  const series = metrics?.result?.series;
  const hasData = (series?.length ?? 0) > 0;

  // "% of limit / request" derived from current peak vs reference lines.
  // Without this, a low-utilization workload with a high limit looks like
  // an empty chart — the user can't tell healthy from starved at a glance.
  const saturation =
    hasData && series && referenceLines
      ? computeSaturation(series, referenceLines)
      : undefined;

  return (
    <section className="metrics-chart rounded-lg border border-theme-border bg-theme-surface/30 p-3 flex flex-col min-w-0">
      <header className="flex flex-wrap items-center justify-between mb-2 gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <h3 className="text-xs font-medium text-theme-text-secondary uppercase tracking-wide">
            {metrics?.source === "gke" && category.key === "memory" ? "Non-evictable memory" : metrics?.source === "gke" && category.key === "filesystem" && kind === "Node" ? "Ephemeral storage used" : category.label}
          </h3>
          {saturation && <SaturationChip {...saturation} />}
        </div>
        {hasData && series && (
          <MetricsSummary
            series={series}
            category={category}
            unit={metrics!.unit}
          />
        )}
      </header>

      {/* flex-1 keeps an empty sibling card aligned beside a populated chart in
          the same CSS Grid row while letting all-empty rows collapse to py-6. */}
      <div className="min-w-0 flex-1 flex flex-col">
        {isLoading ? (
          <PanelLoading />
        ) : error ? (
          <PanelError message={(error as Error).message} />
        ) : isClusterScopeWithheld(metrics?.clusterScope) ? (
          <ClusterScopeNote scope={metrics?.clusterScope} />
        ) : hasData && series ? (
          <>
            <AreaChart
              series={series}
              color={category.chartColor}
              fillColor={category.fillColor}
              unit={metrics!.unit}
              referenceLines={referenceLines}
              annotations={annotations}
              layout="dashboard"
            />
            {series.length > 1 && (
              <div className="mt-1.5">
                <SeriesLegend series={series} color={category.chartColor} />
              </div>
            )}
            {metrics?.partial && (
              <p className="mt-1.5 text-xs text-theme-text-tertiary">{PARTIAL_DATA_NOTE}</p>
            )}
          </>
        ) : (
          <PanelNoData
            hint={metrics?.hint}
            partial={metrics?.partial}
            pods={metrics?.pods}
          />
        )}
      </div>
    </section>
  );
}

function GPUHistoryChartPanel({ panel, data, scopeWithheld, loading, error }: {
  panel: GPUHistoryPanel;
  data: ReturnType<typeof useGPUHistory>["data"];
  scopeWithheld: ReturnType<typeof useGPUHistory>["scopeWithheld"];
  loading: boolean;
  error: Error | null;
}) {
  const { chart } = panel;
  return (
    <section className="metrics-chart rounded-lg border border-theme-border bg-theme-surface/30 p-3 flex flex-col min-w-0">
      <header className="flex flex-wrap items-center justify-between mb-2 gap-3">
        <h3 className="text-xs font-medium text-theme-text-secondary">
          <span className="uppercase tracking-wide">{panel.label}</span>
          {!loading && chart?.measure && <span className="text-theme-text-tertiary"> · {chart.measure}</span>}
        </h3>
        {!loading && !error && <GPUHistoryLatest chart={chart} />}
      </header>
      {loading ? <PanelLoading />
        : scopeWithheld ? <ClusterScopeNote scope={scopeWithheld} />
        : error ? <PanelError title="Could not read GPU history" message={error.message} />
        : chart && data && <GPUHistoryPlot panel={panel} chart={chart} data={data} layout="dashboard" />}
    </section>
  );
}

function SaturationChip({
  ratio,
  against,
}: {
  ratio: number;
  against: "limit" | "request";
}) {
  // Thresholds match the rightsizing tone vocabulary: amber from 75% (start
  // watching), red at 90% (the same OOM-risk boundary the backend uses for
  // memory in classifyRightsizing).
  const tone: Severity =
    ratio >= 0.9
      ? "error"
      : ratio >= 0.75
        ? "warning"
        : ratio < 0.05
          ? "info"
          : "neutral";
  const label = `${(ratio * 100).toFixed(ratio < 0.1 ? 1 : 0)}% of ${against}`;
  return (
    <span className={`badge badge-sm ${SEVERITY_BADGE[tone]}`}>{label}</span>
  );
}

function PanelLoading() {
  return (
    <div className="flex items-center justify-center h-[240px] text-theme-text-tertiary text-xs">
      <Loader2 className="w-4 h-4 animate-spin mr-2" />
      Loading…
    </div>
  );
}

function PanelError({ title = "Query failed", message }: { title?: string; message: string }) {
  return (
    <div
      role="alert"
      className={`flex flex-1 flex-col items-center justify-center py-6 ${SEVERITY_TEXT.warning} text-xs px-3 text-center`}
    >
      {title}
      <Tooltip content={message} wrapperClassName="!block w-full">
        <span
          tabIndex={0}
          className="text-theme-text-tertiary mt-0.5 line-clamp-2 focus:outline-none focus-visible:underline"
        >
          {message}
        </span>
      </Tooltip>
    </div>
  );
}

function PanelNoData({
  hint,
  partial,
  pods,
}: {
  hint?: string;
  partial?: boolean;
  pods?: number;
}) {
  const noPods = !partial && pods === 0;
  const headline = partial
    ? "No samples in a partial answer"
    : noPods
      ? "No current pods"
      : "No data";
  const visibleHint = noPods ? undefined : hint;
  return (
    <div className="flex flex-1 flex-col items-center justify-center py-6 text-theme-text-secondary text-xs px-3 text-center">
      {headline}
      {partial && (
        <span className="text-theme-text-tertiary mt-1 max-w-xs">{PARTIAL_DATA_NOTE}</span>
      )}
      {visibleHint && (
        <span className="text-theme-text-tertiary mt-1 max-w-xs">{visibleHint}</span>
      )}
    </div>
  );
}

export { isPrometheusSupported } from "./PrometheusCharts";
