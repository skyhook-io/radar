import { useState, type ReactNode } from "react";
import { clsx } from "clsx";
import { BarChart3, Wifi, WifiOff, Loader2 } from "lucide-react";
import { Collapse, CollapseChevron, useDisclosure } from "../ui/Collapse";
import { AreaChart } from "./AreaChart";
import { PaneLoader } from "../ui/PaneLoader";
import { ClusterScopeNote } from "../ui/ClusterScopeNote";
import {
  isClusterScopeWithheld,
  type ClusterScope,
} from "../../types/cluster-scope";
import { MetricsSummary } from "./MetricsSummary";
import { SeriesLegend } from "./SeriesLegend";
import { SEVERITY_BORDER, SEVERITY_TEXT } from "../../utils/badge-colors";
import type { TimeSeries, ReferenceLine, ChartAnnotation } from "./types";

// Pure presentational Prometheus charts view, shared between radar's WorkloadView
// and Radar Hub's Application metrics tab. It owns NO data fetching — the host
// passes status, the selected category/range, the metrics result, and an
// onConnect callback. radar/web injects its global-apiBase hooks; the hub injects
// per-cluster tunnel fetches. Built on the AreaChart/MetricsSummary/SeriesLegend
// primitives already in this package.

export type PrometheusMetricCategory =
  "cpu" | "memory" | "network_rx" | "network_tx" | "filesystem" | "restarts";
export type PrometheusTimeRange =
  "10m" | "30m" | "1h" | "3h" | "6h" | "12h" | "24h" | "48h" | "7d" | "14d";

export interface MetricCategoryDef {
  key: PrometheusMetricCategory;
  label: string;
  color: string; // tailwind text class for the summary's current value
  chartColor: string; // hex for the SVG line
  fillColor: string; // hex + alpha for the SVG fill
}

export const WORKLOAD_METRIC_CATEGORIES: MetricCategoryDef[] = [
  {
    key: "cpu",
    label: "CPU",
    color: "text-blue-400",
    chartColor: "#60a5fa",
    fillColor: "#60a5fa22",
  },
  {
    key: "memory",
    label: "Memory",
    color: "text-purple-400",
    chartColor: "#c084fc",
    fillColor: "#c084fc22",
  },
  {
    key: "network_rx",
    label: "Net RX",
    color: "text-emerald-400",
    chartColor: "#34d399",
    fillColor: "#34d39922",
  },
  {
    key: "network_tx",
    label: "Net TX",
    color: "text-orange-400",
    chartColor: "#fb923c",
    fillColor: "#fb923c22",
  },
  {
    key: "filesystem",
    label: "Disk I/O",
    color: "text-amber-400",
    chartColor: "#fbbf24",
    fillColor: "#fbbf2422",
  },
];

export const NODE_METRIC_CATEGORIES: MetricCategoryDef[] = [
  {
    key: "cpu",
    label: "CPU",
    color: "text-blue-400",
    chartColor: "#60a5fa",
    fillColor: "#60a5fa22",
  },
  {
    key: "memory",
    label: "Memory",
    color: "text-purple-400",
    chartColor: "#c084fc",
    fillColor: "#c084fc22",
  },
  {
    key: "filesystem",
    label: "Disk",
    color: "text-amber-400",
    chartColor: "#fbbf24",
    fillColor: "#fbbf2422",
  },
];

export const METRIC_TIME_RANGES: {
  value: PrometheusTimeRange;
  label: string;
}[] = [
  { value: "10m", label: "10m" },
  { value: "30m", label: "30m" },
  { value: "1h", label: "1h" },
  { value: "3h", label: "3h" },
  { value: "6h", label: "6h" },
  { value: "12h", label: "12h" },
  { value: "24h", label: "24h" },
  { value: "7d", label: "7d" },
];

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

export interface PrometheusResourceMetricsResult {
  source?: "gke";
  unit: string;
  result?: { series?: TimeSeries[] };
  query?: string;
  hint?: string;
  /**
   * For workload kinds, the pods the chart covers: the ones the workload
   * controls now, established by controller ownership. podsTotal is the
   * workload's full set when the query's cap cut the list.
   */
  pods?: number;
  podsTotal?: number;
  /** How the query was kept to this cluster; older Radar omits it. */
  clusterScope?: ClusterScope | null;
  /** The store answered only partly: drawn, but samples may be missing. */
  partial?: boolean;
}

/** The muted line under a chart drawn from a partial answer. */
export const PARTIAL_DATA_NOTE =
  "Partial data: the metrics store answered only in part, so some samples may be missing.";

/**
 * One line under a workload chart saying which pods it covers. Membership is
 * the population at load time, so a pod replaced earlier in the window is not
 * in the chart — worth saying, because the line still spans the whole window.
 */
export function describePodCoverage(
  metrics: PrometheusResourceMetricsResult,
): string | undefined {
  const pods = metrics.pods;
  if (pods === undefined) return undefined;
  // Zero is a fact about the workload, not a failure to establish one: a
  // workload Radar cannot resolve pods for reports an error instead of a
  // count, so this line never stands for "Radar could not tell".
  if (pods === 0)
    return "This workload has no pods running, so there is nothing to chart";
  const total = metrics.podsTotal ?? pods;
  const count = total > pods ? `first ${pods} of ${total}` : `${pods}`;
  return `${count} current pod${total === 1 ? "" : "s"}; pods replaced during the window are not included`;
}

export interface PrometheusChartsViewProps {
  kind: string;
  /** When false (embedded in an Overview), hide entirely when not connected or no data. */
  showEmptyState?: boolean;
  // Connection status (host-provided)
  statusLoading: boolean;
  isConnected: boolean;
  gkeOnly?: boolean;
  statusError?: string;
  onConnect: () => void;
  connecting: boolean;
  /** Discovery is running server-side (not triggered by this view); show progress, not the CTA. */
  discovering?: boolean;
  // Selection (controlled by host)
  category: PrometheusMetricCategory;
  onCategoryChange: (c: PrometheusMetricCategory) => void;
  range: PrometheusTimeRange;
  onRangeChange: (r: PrometheusTimeRange) => void;
  // Metrics (host-fetched)
  metrics?: PrometheusResourceMetricsResult;
  metricsLoading: boolean;
  metricsError?: Error | null;
  referenceLines?: ReferenceLine[];
  annotations?: ChartAnnotation[];
  /** Host-drawn charts offered as tabs after Memory; the active one replaces the category's chart. */
  extraTabs?: { key: string; label: string; content: ReactNode }[];
  activeExtraTab?: string;
  onExtraTabChange?: (key: string) => void;
}

export function PrometheusChartsView({
  kind,
  showEmptyState = false,
  statusLoading,
  isConnected,
  gkeOnly = false,
  statusError,
  onConnect,
  connecting,
  discovering = false,
  category,
  onCategoryChange,
  range,
  onRangeChange,
  metrics,
  metricsLoading,
  metricsError,
  referenceLines,
  annotations,
  extraTabs = [],
  activeExtraTab,
  onExtraTabChange,
}: PrometheusChartsViewProps) {
  const extraTab = extraTabs.find((tab) => tab.key === activeExtraTab);
  const categories =
    kind === "Node" ? NODE_METRIC_CATEGORIES : gkeOnly ? WORKLOAD_METRIC_CATEGORIES.filter((item) => item.key !== "filesystem") : WORKLOAD_METRIC_CATEGORIES;
  const isSupported = SUPPORTED_KINDS.has(kind);
  const activeCategoryDef =
    categories.find((c) => c.key === category) || categories[0];
  const series = metrics?.result?.series ?? [];
  const coverageNote = metrics ? describePodCoverage(metrics) : undefined;
  const withheld = isClusterScopeWithheld(metrics?.clusterScope);

  if (!isSupported) return null;

  if (statusLoading) {
    if (!showEmptyState) return null;
    return (
      <PaneLoader label="Checking Prometheus availability…" className="py-12" />
    );
  }

  if (!showEmptyState) {
    if (!isConnected) return null;
    if (
      !metricsLoading &&
      !metricsError &&
      !series.length &&
      !withheld &&
      !metrics?.partial
    )
      return null;
  }

  if (!isConnected && discovering) {
    return (
      <div className="flex items-center justify-center py-12 text-theme-text-tertiary">
        <Loader2 className="mr-2 h-5 w-5 animate-spin" />
        Discovering Prometheus…
      </div>
    );
  }

  if (!isConnected) {
    return (
      <div className="flex flex-col items-center justify-center gap-4 py-12">
        <WifiOff className="h-10 w-10 text-theme-text-tertiary" />
        <div className="text-center">
          <p className="mb-1 text-sm text-theme-text-secondary">
            Prometheus not connected
          </p>
          <p className="mb-4 text-xs text-theme-text-tertiary">
            {statusError ||
              "Connect to view historical CPU, memory, and network metrics"}
          </p>
          <button
            type="button"
            onClick={onConnect}
            disabled={connecting}
            className="btn-brand inline-flex items-center gap-2 rounded-lg px-4 py-2 text-sm font-medium"
          >
            {connecting ? (
              <Loader2 className="h-4 w-4 animate-spin" />
            ) : (
              <Wifi className="h-4 w-4" />
            )}
            Discover Prometheus
          </button>
        </div>
      </div>
    );
  }

  const hasChart = !metricsError && !withheld && series.length > 0;
  const needsChartSpace = !!extraTab || metricsLoading || hasChart;
  const tabs = categories.map((cat) => ({ key: cat.key as string, label: cat.label, active: !extraTab && category === cat.key, select: () => onCategoryChange(cat.key) }));
  tabs.splice(2, 0, ...extraTabs.map((tab) => ({ key: tab.key, label: tab.label, active: tab === extraTab, select: () => onExtraTabChange?.(tab.key) })));

  return (
    <div className={clsx("flex flex-col", needsChartSpace && "h-full")}>
      {/* Toolbar */}
      <div className="flex shrink-0 items-center justify-between border-b border-theme-border bg-theme-surface/50 px-4 py-2.5">
        <div className={clsx("flex items-center gap-1", extraTabs.length > 0 && "flex-wrap")}>
          <BarChart3 className="mr-2 h-4 w-4 text-theme-text-tertiary" />
          {tabs.map((tab) => (
            <button
              key={tab.key}
              type="button"
              aria-pressed={tab.active}
              onClick={tab.select}
              className={clsx(
                "rounded-md px-2.5 py-1 text-xs font-medium transition-colors",
                tab.active
                  ? "bg-theme-elevated text-theme-text-primary shadow-sm"
                  : "text-theme-text-tertiary hover:bg-theme-elevated/50 hover:text-theme-text-secondary",
              )}
            >
              {tab.label}
            </button>
          ))}
        </div>
        <select
          aria-label="Metrics time range"
          value={range}
          onChange={(e) => onRangeChange(e.target.value as PrometheusTimeRange)}
          className="rounded-md border border-theme-border bg-theme-elevated px-2 py-1 text-xs text-theme-text-secondary focus:outline-none focus:ring-1 focus:ring-blue-500/50"
        >
          {METRIC_TIME_RANGES.map((tr) => (
            <option key={tr.value} value={tr.value}>
              {tr.label}
            </option>
          ))}
        </select>
      </div>

      {/* Chart area */}
      <div className={clsx("p-4", needsChartSpace && "min-h-[280px] flex-1")}>
        {extraTab ? (
          extraTab.content
        ) : metricsLoading ? (
          <PaneLoader label="Loading metrics…" className="min-h-[240px]" />
        ) : metricsError ? (
          <div
            role="alert"
            className={clsx(
              "rounded-lg border bg-theme-surface/40 px-3.5 py-3 text-xs",
              SEVERITY_BORDER.error,
              SEVERITY_TEXT.error,
            )}
          >
            Failed to load metrics: {(metricsError as Error).message}
          </div>
        ) : withheld ? (
          <ClusterScopeNote scope={metrics?.clusterScope} />
        ) : series.length ? (
          <div className="flex h-full flex-col gap-4">
            <MetricsSummary
              series={series}
              unit={metrics!.unit}
              currentColorClass={activeCategoryDef.color}
            />
            <div className="min-h-0 flex-1">
              <AreaChart
                series={series}
                color={activeCategoryDef.chartColor}
                fillColor={activeCategoryDef.fillColor}
                unit={metrics!.unit}
                referenceLines={referenceLines}
                annotations={annotations}
              />
            </div>
            {series.length > 1 && (
              <SeriesLegend
                series={series}
                color={activeCategoryDef.chartColor}
              />
            )}
            {metrics?.source === "gke" && (category === "memory" || category === "filesystem") &&
              <p className="text-xs text-theme-text-tertiary">{category === "memory" ? "Non-evictable memory" : "Ephemeral storage used"} · GKE system metrics</p>}
            {coverageNote && (
              <p className="text-xs text-theme-text-tertiary">{coverageNote}</p>
            )}
            {metrics?.partial && (
              <p className="text-xs text-theme-text-tertiary">
                {PARTIAL_DATA_NOTE}
              </p>
            )}
          </div>
        ) : (
          <EmptyMetricsState
            kind={kind}
            range={range}
            metrics={metrics}
            coverageNote={coverageNote}
          />
        )}
      </div>
    </div>
  );
}

function EmptyMetricsState({
  kind,
  range,
  metrics,
  coverageNote,
}: {
  kind: string;
  range: PrometheusTimeRange;
  metrics?: PrometheusResourceMetricsResult;
  coverageNote?: string;
}) {
  const isPartial = metrics?.partial === true;
  const noPods = !isPartial && metrics?.pods === 0;
  const isMaxRange = range === "7d" || range === "14d";
  const hint = noPods ? undefined : metrics?.hint;

  // A partial answer with no samples is not "no data": the missing part of the
  // store may hold all of it. Zero current pods is a known workload fact, not
  // a scrape failure or time-range issue.
  const headline = isPartial
    ? "No samples in a partial answer"
    : noPods
      ? "No current pods to chart"
      : "No data for this time range";

  let detail: string | undefined;
  if (isPartial) {
    detail = PARTIAL_DATA_NOTE;
  } else if (noPods) {
    detail =
      "Charts here match currently running pods; replaced or scaled-down pods are not included.";
  } else if (!hint) {
    if (kind === "Node") {
      detail = isMaxRange
        ? "Check that node metrics are being collected for this cluster."
        : "Try a wider time range or check that node metrics are being collected.";
    } else if (metrics?.source === "gke") {
      detail = isMaxRange
        ? "GKE system metrics returned no samples — newly started or restarting pods need a few minutes to report."
        : "Try a wider time range — newly started or restarting pods also need a few minutes to report in GKE system metrics.";
    } else {
      detail = isMaxRange
        ? "Pods may be newly started or restarting between scrapes, or metrics may not be collected for this workload."
        : "Try a wider time range — pods may also be newly started or restarting between scrapes, or metrics may not be collected.";
    }
  }

  return (
    <div className="rounded-lg border border-theme-border bg-theme-surface/40 px-3.5 py-3">
      <div className="flex items-start gap-2.5">
        <BarChart3
          className="mt-0.5 h-4 w-4 shrink-0 text-theme-text-tertiary"
          aria-hidden
        />
        <div className="min-w-0 flex-1 space-y-1">
          <p className="text-sm font-medium text-theme-text-primary">
            {headline}
          </p>
          {detail && (
            <p className="text-xs text-theme-text-secondary">{detail}</p>
          )}
          {/* An empty chart is where the pod set matters most: it separates
              "these pods reported nothing" from "we charted the wrong pods". */}
          {!noPods && coverageNote && (
            <p className="text-xs text-theme-text-tertiary">{coverageNote}</p>
          )}
          {hint && (
            <p
              className={clsx(
                "mt-2 rounded border bg-amber-500/10 px-2.5 py-1.5 text-xs",
                SEVERITY_BORDER.warning,
                SEVERITY_TEXT.warning,
              )}
            >
              {hint}
            </p>
          )}
          {metrics?.query && <QueryDiagnostics query={metrics.query} />}
        </div>
      </div>
    </div>
  );
}

// The PromQL behind an empty chart, for the reader who wants to run it
// themselves. Lives on the shared disclosure so it opens like every other
// fold in the app instead of the browser's default <details> jump.
function QueryDiagnostics({ query }: { query: string }) {
  const [open, setOpen] = useState(false);
  const { panelId, buttonProps } = useDisclosure(open);
  return (
    <div className="pt-1">
      <button
        {...buttonProps}
        type="button"
        onClick={() => setOpen((v) => !v)}
        className="flex items-center gap-1 text-xs text-theme-text-tertiary hover:text-theme-text-secondary"
      >
        <CollapseChevron open={open} className="h-3 w-3" />
        Show PromQL query
      </button>
      <Collapse open={open} id={panelId}>
        <div className="mt-2 break-all rounded border border-theme-border bg-theme-well p-2 font-mono text-xs text-theme-text-secondary">
          {query}
        </div>
      </Collapse>
    </div>
  );
}
