// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot } from "react-dom/client";
import { renderToString } from "react-dom/server";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type {
  CapacityOverviewResponse,
  CapacityResponseMeta,
  CapacitySourceCoverage,
} from "@skyhook-io/k8s-ui";
import { CapacityCard } from "./CapacityCard";

let mockKarpenterState = "available";
vi.mock("../../contexts/CapabilitiesContext", () => ({
  useCapabilitiesContext: () => ({ karpenter: { state: mockKarpenterState } }),
}));
beforeEach(() => {
  mockKarpenterState = "available";
});

const generatedAt = "2026-07-13T08:00:00Z";

function sourceCoverage(
  scope: CapacitySourceCoverage["scope"] = "cluster",
): CapacitySourceCoverage {
  return {
    status: "available",
    scope,
    observedAt: generatedAt,
    impactFields: [],
  };
}

const meta: CapacityResponseMeta = {
  schemaVersion: "v1alpha1",
  generatedAt,
  clusterContext: { contextName: "radar-test-eks" },
  provider: {
    type: "karpenter",
    controllerMode: "self_managed",
    apiVersionsByKind: {},
    nodeClassKinds: [],
    features: {},
  },
  coverage: { nodes: sourceCoverage(), pods: sourceCoverage() },
};

function overview(
  summary: Partial<CapacityOverviewResponse["summary"]> = {},
  coverage: CapacityResponseMeta["coverage"] = meta.coverage,
): CapacityOverviewResponse {
  return {
    ...meta,
    coverage,
    state: "available",
    summary: {
      actions: [],
      poolCount: 2,
      claimCount: 4,
      nodeCount: 6,
      pendingPodCount: 3,
      managers: [],
      ...summary,
    },
    pools: [],
    poolsTruncated: false,
    groups: [],
    orphanAutoscalerGroups: [],
    orphanAutoscalerGroupsMeta: { total: 0, returned: 0, truncated: false },
  };
}

function renderCard(data: CapacityOverviewResponse): string {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, retryOnMount: false } },
  });
  client.setQueryData(["capacity", "overview"], data);
  return renderToString(
    <QueryClientProvider client={client}>
      <CapacityCard onNavigate={() => {}} />
    </QueryClientProvider>,
  );
}

describe("CapacityCard", () => {
  it("shows exact counts under cluster-wide coverage", () => {
    const html = renderCard(overview());
    expect(html).toContain(">3<");
    expect(html).not.toContain("≥");
  });

  it("hedges the pending-pod count when pod coverage is a lower bound", () => {
    const html = renderCard(
      overview(
        {},
        {
          ...meta.coverage,
          pods: sourceCoverage("all_authorized_namespaces"),
        },
      ),
    );
    expect(html).toContain("≥3");
  });

  it("renders the softened truth for a denied Karpenter instead of vanishing", () => {
    mockKarpenterState = "denied";
    const html = renderCard({
      ...overview({ poolCount: undefined, claimCount: undefined }),
      state: "denied",
    });
    expect(html).toContain("Karpenter view unavailable");
    expect(html).not.toContain("No active signals");
    expect(html).toContain("NodePools");
    expect(html).toContain("—");
    expect(html).toContain(">6<");
  });

  it("renders a cluster card on a Karpenter-less cluster with managers", () => {
    mockKarpenterState = "not_detected";
    const html = renderCard({
      ...overview({
        poolCount: undefined,
        claimCount: undefined,
        managers: [
          { manager: "gke_autoscaler", groupCount: 2, status: "healthy" },
        ],
      }),
      state: "not_detected",
    });
    expect(html).toContain("Node groups");
    expect(html).toContain("Managers");
    expect(html).not.toContain("NodePools");
    expect(html).not.toContain("NodeClaims");
  });

  it("keeps a quiet Home on a bare CPU-only cluster with no capacity story", () => {
    mockKarpenterState = "not_detected";
    const html = renderCard({
      ...overview({
        poolCount: undefined,
        claimCount: undefined,
        managers: [],
        clusterScheduling: {
          allocatable: {
            resources: { cpu: "32", memory: "128Gi" },
            certainty: "exact",
            granularity: "aggregate_not_binpacked",
            asOf: generatedAt,
            sources: ["nodes.status.allocatable"],
          },
        },
      }),
      state: "not_detected",
    });
    expect(html).toBe("");
  });

  it("renders on a bare-metal GPU cluster when clusterScheduling.allocatable has positive GPU units", () => {
    mockKarpenterState = "not_detected";
    const html = renderCard({
      ...overview({
        poolCount: undefined,
        claimCount: undefined,
        managers: [],
        nodeCount: 2,
        pendingPodCount: 0,
        clusterScheduling: {
          allocatable: {
            resources: { cpu: "64", memory: "256Gi", "nvidia.com/gpu": "8" },
            certainty: "exact",
            granularity: "aggregate_not_binpacked",
            asOf: generatedAt,
            sources: ["nodes.status.allocatable"],
          },
        },
      }),
      state: "not_detected",
    });
    expect(html).toContain("Capacity");
    expect(html).toContain("GPUs");
    expect(html).toContain(">NVIDIA<");
    expect(html).not.toContain("NodePools");
  });

  it("labels mixed GPU and non-GPU accelerator keys as Accelerators instead of GPUs", () => {
    mockKarpenterState = "not_detected";
    const html = renderCard({
      ...overview({
        poolCount: undefined,
        claimCount: undefined,
        managers: [],
        nodeCount: 2,
        pendingPodCount: 0,
        clusterScheduling: {
          allocatable: {
            resources: {
              cpu: "64",
              memory: "256Gi",
              "nvidia.com/gpu": "4",
              "google.com/tpu": "4",
            },
            certainty: "exact",
            granularity: "aggregate_not_binpacked",
            asOf: generatedAt,
            sources: ["nodes.status.allocatable"],
          },
        },
      }),
      state: "not_detected",
    });
    expect(html).toContain("Accelerators");
    expect(html).toContain(">2 types<");
    expect(html).not.toContain("keys");
    expect(html).not.toContain(">GPUs<");
  });

  it("never prepends >= to a type name when allocatable certainty is lower_bound", () => {
    mockKarpenterState = "not_detected";
    const html = renderCard({
      ...overview({
        poolCount: undefined,
        claimCount: undefined,
        managers: [],
        nodeCount: 2,
        pendingPodCount: 0,
        clusterScheduling: {
          allocatable: {
            resources: { cpu: "64", memory: "256Gi", "nvidia.com/gpu": "4" },
            certainty: "lower_bound",
            granularity: "aggregate_not_binpacked",
            asOf: generatedAt,
            sources: ["nodes.status.allocatable"],
          },
        },
      }),
      state: "not_detected",
    });
    expect(html).toContain(">NVIDIA<");
    expect(html).not.toContain("≥");
  });

  describe("GPU wording", () => {
    function gpuCard(
      resources: Record<string, string>,
      certainty: "exact" | "lower_bound" = "exact",
    ): string {
      return renderCard(gpuOverview(resources, certainty));
    }

    function gpuOverview(
      resources: Record<string, string>,
      certainty: "exact" | "lower_bound" = "exact",
    ): CapacityOverviewResponse {
      mockKarpenterState = "not_detected";
      return {
        ...overview({
          poolCount: undefined,
          claimCount: undefined,
          managers: [],
          nodeCount: 7,
          pendingPodCount: 0,
          clusterScheduling: {
            allocatable: {
              resources: { cpu: "64", memory: "256Gi", ...resources },
              certainty,
              granularity: "aggregate_not_binpacked",
              asOf: generatedAt,
              sources: ["nodes.status.allocatable"],
            },
          },
        }),
        state: "not_detected",
      };
    }

    it("names how many GPU types exist for whole GPUs mixed with MIG slices, with the resource names on hover", () => {
      const html = gpuCard({ "nvidia.com/gpu": "6", "nvidia.com/mig-1g.5gb": "7" });
      expect(html).toContain(">2 GPU types<");
      expect(html).not.toContain("keys");
      expect(html).not.toContain("13");
    });

    function hoverText(resources: Record<string, string>, valueText: string, certainty: "exact" | "lower_bound" = "exact") {
      vi.useFakeTimers();
      const host = document.createElement("div");
      document.body.appendChild(host);
      const root = createRoot(host);
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      client.setQueryData(["capacity", "overview"], gpuOverview(resources, certainty));
      try {
        act(() => {
          root.render(
            <QueryClientProvider client={client}>
              <CapacityCard onNavigate={() => {}} />
            </QueryClientProvider>,
          );
        });
        const value = [...host.querySelectorAll("span")].find((el) => el.textContent === valueText && el.children.length === 0)!;
        act(() => {
          value.dispatchEvent(new MouseEvent("mouseover", { bubbles: true, relatedTarget: document.body }));
        });
        act(() => {
          vi.advanceTimersByTime(400);
        });
        return document.querySelector('[role="tooltip"]')?.textContent;
      } finally {
        act(() => root.unmount());
        host.remove();
        vi.useRealTimers();
      }
    }

    it("shows the resource names on hover", () => {
      expect(hoverText({ "nvidia.com/gpu": "6", "nvidia.com/mig-1g.5gb": "7" }, "2 GPU types")).toBe(
        "nvidia.com/mig-1g.5gb, nvidia.com/gpu",
      );
    });

    it("says on hover that other types may exist when allocatable is a lower bound", () => {
      expect(hoverText({ "nvidia.com/gpu": "6" }, "NVIDIA", "lower_bound")).toBe(
        "nvidia.com/gpu. Some Nodes could not be read, so there may be other types.",
      );
    });

    it("names the vendor for a single whole-GPU key without printing its unit sum", () => {
      const html = gpuCard({ "nvidia.com/gpu": "8" });
      expect(html).toContain(">NVIDIA<");
      expect(html).toContain(">GPUs<");
      expect(html).not.toContain("Present");
      expect(html).not.toContain(">8<");
    });

    it("reads several MIG profiles as one type", () => {
      const html = gpuCard({ "nvidia.com/mig-1g.5gb": "7", "nvidia.com/mig-2g.10gb": "3" });
      expect(html).toContain(">MIG<");
      expect(html).not.toContain("types");
    });

    it("says time-sliced GPUs are shared instead of counting shares as GPUs", () => {
      const html = gpuCard({ "nvidia.com/gpu.shared": "16" });
      expect(html).toContain(">Shared<");
      expect(html).not.toContain("16");
    });

    it("hedges the type count when allocatable is a lower bound", () => {
      const html = gpuCard({ "nvidia.com/gpu": "6", "nvidia.com/mig-1g.5gb": "7" }, "lower_bound");
      expect(html).toContain(">≥ 2 GPU types<");
    });
  });

  it("renders an omitted NodePool count as unavailable, never zero", () => {
    // The server omits poolCount when NodePools were not observed.
    const html = renderCard(overview({ poolCount: undefined }));
    expect(html).toContain("NodePools");
    expect(html).toContain("—");
    expect(html).not.toContain(">0<");
  });
});
