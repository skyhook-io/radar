// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import { renderToString } from "react-dom/server";
import type { DashboardMetrics, DashboardResourceCounts } from "../../api/client";
import { ClusterHealthCard } from "./ClusterHealthCard";

vi.mock("./HomeAgentBlock", () => ({ HomeAgentBlock: () => null }));

const baseCounts: DashboardResourceCounts = {
  pods: { total: 10, running: 10, pending: 0, failed: 0, succeeded: 0 },
  deployments: { total: 2, available: 2, unavailable: 0 },
  statefulSets: { total: 0, ready: 0, unready: 0 },
  daemonSets: { total: 0, ready: 0, unready: 0 },
  services: 2,
  ingresses: 0,
  nodes: { total: 2, ready: 2, notReady: 0, cordoned: 0 },
  namespaces: 5,
  jobs: { total: 0, active: 0, succeeded: 0, failed: 0 },
  cronJobs: { total: 0, active: 0, suspended: 0 },
  configMaps: 0,
  secrets: 0,
  pvcs: { total: 0, bound: 0, pending: 0, unbound: 0 },
};

function baseMetrics(overrides: Partial<DashboardMetrics> = {}): DashboardMetrics {
  return {
    usageAvailable: true,
    cpu: {
      usageMillis: 2500,
      requestsMillis: 500,
      capacityMillis: 8000,
      usagePercent: 31,
      requestPercent: 6,
    },
    memory: {
      usageMillis: 32 * 1024,
      requestsMillis: 2 * 1024,
      capacityMillis: 64 * 1024,
      usagePercent: 50,
      requestPercent: 3,
    },
    ...overrides,
  };
}

function renderCard({
  metrics = baseMetrics(),
  metricsServerAvailable = true,
  selectedNamespaces,
}: {
  metrics?: DashboardMetrics | null;
  metricsServerAvailable?: boolean;
  selectedNamespaces?: string[];
}): string {
  return renderToString(
    <ClusterHealthCard
      health={{ healthy: 10, warning: 0, error: 0, warningEvents: 0 }}
      counts={baseCounts}
      cluster={{ name: "test", platform: "eks", version: "1.32", connected: true }}
      metrics={metrics}
      metricsServerAvailable={metricsServerAvailable}
      selectedNamespaces={selectedNamespaces}
      issueCount={0}
      hasCriticalIssues={false}
      nodeVersionSkew={null}
      onNavigateToKind={() => {}}
      onNavigateToView={() => {}}
    />,
  );
}

function textContent(html: string): string {
  const div = document.createElement("div");
  div.innerHTML = html;
  return div.textContent ?? "";
}

describe("ClusterHealthCard resource utilization scope labels", () => {
  it("keeps plain Used and Requested labels when metrics are cluster-wide", () => {
    const text = textContent(renderCard({ selectedNamespaces: [] }));
    expect(text).toContain("Used: 2.5 cores / 8 cores");
    expect(text).toContain("Requested: 0.50 cores / 8 cores");
    expect(text).toContain("Used: 32 GiB / 64 GiB");
    expect(text).toContain("Requested: 2.0 GiB / 64 GiB");
    expect(text).not.toContain("whole cluster");
  });

  it("labels cluster usage and single-namespace requests when one namespace is picked", () => {
    const text = textContent(
      renderCard({
        metrics: baseMetrics({ requestsNamespaces: { count: 1, names: ["istio-system"] } }),
        selectedNamespaces: ["istio-system"],
      }),
    );
    expect(text).toContain("Used (whole cluster)");
    expect(text).toContain("Requested (in istio-system)");
  });

  it("labels multi-namespace requests by count", () => {
    const text = textContent(
      renderCard({
        metrics: baseMetrics({ requestsNamespaces: { count: 3, names: ["app", "istio-system", "payments"] } }),
        selectedNamespaces: ["app", "istio-system", "payments"],
      }),
    );
    expect(text).toContain("Used (whole cluster)");
    expect(text).toContain("Requested (in 3 namespaces)");
  });

  it("uses server requestsNamespaces for a restricted user with no picker selection", () => {
    const text = textContent(
      renderCard({
        metrics: baseMetrics({ requestsNamespaces: { count: 2, names: ["team-a", "team-b"] } }),
        selectedNamespaces: [],
      }),
    );
    expect(text).toContain("Used (whole cluster)");
    expect(text).toContain("Requested (in 2 namespaces)");

    const largeText = textContent(
      renderCard({
        metrics: baseMetrics({ requestsNamespaces: { count: 70 } }),
        selectedNamespaces: [],
      }),
    );
    expect(largeText).toContain("Requested (in 70 namespaces)");
  });

  it("keeps the requests scope when metrics-server usage is unavailable", () => {
    const text = textContent(
      renderCard({
        metrics: baseMetrics({
          usageAvailable: false,
          requestsNamespaces: { count: 1, names: ["istio-system"] },
        }),
        metricsServerAvailable: false,
        selectedNamespaces: ["istio-system"],
      }),
    );
    expect(text).not.toContain("Used (whole cluster)");
    expect(text).toContain("Requested (in istio-system)");
  });

  it("handles older Radar without requestsNamespaces by falling back to picked namespaces", () => {
    const single = textContent(
      renderCard({
        metrics: baseMetrics({ requestsNamespaces: undefined }),
        selectedNamespaces: ["istio-system"],
      }),
    );
    expect(single).toContain("Used (whole cluster)");
    expect(single).toContain("Requested (in istio-system)");

    const multi = textContent(
      renderCard({
        metrics: baseMetrics({ requestsNamespaces: undefined }),
        selectedNamespaces: ["app-b", "app-a"],
      }),
    );
    expect(multi).toContain("Requested (in 2 namespaces)");

    const unscoped = textContent(
      renderCard({
        metrics: baseMetrics({ requestsNamespaces: undefined }),
        selectedNamespaces: [],
      }),
    );
    expect(unscoped).not.toContain("whole cluster");
    expect(unscoped).toContain("Used: 32 GiB / 64 GiB");
  });

  it("shows requests as unavailable instead of 0% when no pod namespaces were read", () => {
    const text = textContent(
      renderCard({
        metrics: baseMetrics({
          cpu: { usageMillis: 2500, requestsMillis: 0, capacityMillis: 8000, usagePercent: 31, requestPercent: 0 },
          memory: { usageMillis: 32 * 1024, requestsMillis: 0, capacityMillis: 64 * 1024, usagePercent: 50, requestPercent: 0 },
          requestsNamespaces: { count: 0, names: [] },
        }),
        selectedNamespaces: ["uncollected-ns"],
      }),
    );
    expect(text).toContain("Used (whole cluster)");
    expect(text).toContain("Requested: unavailable (no pods read in this scope)");
    expect(text).not.toMatch(/(?<!\d)0%/);
  });
});
