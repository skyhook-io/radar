// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import { renderToString } from "react-dom/server";
import { act } from "react";
import { createRoot } from "react-dom/client";
import type {
  CapacityKueueAdmissionOverview,
  CapacityQuantityObservation,
  CapacityResourceIdentity,
  ResourceReadCoverage,
} from "@skyhook-io/k8s-ui";
import {
  formatKueueGpuResources,
  formatKueueResourceDemand,
  KueueAdmissionCard,
  kueueCoverageCertainty,
} from "./KueueAdmissionSection";

const asOf = "2026-11-04T12:00:00Z";

function qty(
  resources: Record<string, string>,
  certainty: CapacityQuantityObservation["certainty"] = "exact",
): CapacityQuantityObservation {
  return {
    resources,
    certainty,
    sources: ["kueue.workloads.spec.podSets"],
    asOf,
    granularity: "aggregate_not_binpacked",
  };
}

function refId(
  kind: string,
  name: string,
  namespace?: string,
): CapacityResourceIdentity {
  return {
    ref: { group: "kueue.x-k8s.io", kind, namespace, name },
    apiVersion: "kueue.x-k8s.io/v1beta2",
  };
}

const completeCoverage: ResourceReadCoverage = {
  status: "complete",
  scope: { type: "all_namespaces" },
  read: { type: "all_namespaces" },
  gaps: [],
};

function sampleOverview(
  overrides: Partial<CapacityKueueAdmissionOverview> = {},
): CapacityKueueAdmissionOverview {
  return {
    workloadsCoverage: completeCoverage,
    awaiting: {
      certainty: "exact",
      count: 3,
      quotaReservedCount: 1,
      declaredDemand: qty({ "nvidia.com/gpu": "16", cpu: "8" }),
      reservedQuota: qty({ "nvidia.com/gpu": "4", cpu: "2" }),
      byReason: [
        {
          state: "insufficient_quota",
          attention: "waiting",
          count: 2,
          sampleMessage: "insufficient unused quota for nvidia.com/gpu",
          declaredDemand: qty({ "nvidia.com/gpu": "16", cpu: "8" }),
          queues: [refId("ClusterQueue", "demo-gpu-training")],
          queuesMeta: { total: 1, returned: 1, truncated: false },
        },
        {
          state: "admission_checks_pending",
          attention: "waiting",
          count: 1,
          sampleMessage: "waiting for provisioning request",
          reservedQuota: qty({ "nvidia.com/gpu": "4", cpu: "2" }),
          queues: [refId("ClusterQueue", "gpu-night-819-busy")],
          queuesMeta: { total: 1, returned: 1, truncated: false },
        },
      ],
      workloads: [
        {
          workload: refId("Workload", "job-eval-1", "ml-research"),
          phase: "pending",
          admission: {
            state: "insufficient_quota",
            attention: "waiting",
            blocker: {
              code: "insufficient_quota",
              source: "condition",
              name: "QuotaReserved",
              reason: "Pending",
              message: "insufficient unused quota for nvidia.com/gpu",
            },
          },
          localQueue: refId("LocalQueue", "gpu-training", "ml-research"),
          clusterQueue: refId("ClusterQueue", "demo-gpu-training"),
          declaredDemand: qty({ "nvidia.com/gpu": "8" }),
          createdAt: asOf,
        },
      ],
      workloadsMeta: { total: 3, returned: 1, truncated: true },
    },
    rejected: {
      certainty: "exact",
      count: 1,
      byReason: [
        {
          state: "admission_check_rejected",
          attention: "action_needed",
          count: 1,
          queues: [refId("ClusterQueue", "gpu-night-819-busy")],
          queuesMeta: { total: 1, returned: 1, truncated: false },
        },
      ],
      workloads: [
        {
          workload: refId("Workload", "job-rejected-1", "gpu-night-819-busy"),
          phase: "pending",
          admission: {
            state: "admission_check_rejected",
            attention: "action_needed",
            blocker: {
              code: "admission_check_rejected",
              source: "admission_check",
              name: "prov-check",
              reason: "Rejected",
              message: "provisioning request failed",
            },
          },
          localQueue: refId("LocalQueue", "busy", "gpu-night-819-busy"),
          clusterQueue: refId("ClusterQueue", "gpu-night-819-busy"),
          createdAt: asOf,
        },
      ],
      workloadsMeta: { total: 1, returned: 1, truncated: false },
    },
    deactivated: {
      certainty: "exact",
      count: 2,
      byReason: [
        {
          state: "deactivated",
          attention: "paused",
          count: 1,
          queues: [refId("ClusterQueue", "gpu-night-819-lifecycle")],
          queuesMeta: { total: 1, returned: 1, truncated: false },
        },
        {
          state: "deactivated_by_kueue",
          attention: "action_needed",
          count: 1,
          queues: [refId("ClusterQueue", "gpu-night-819-busy")],
          queuesMeta: { total: 1, returned: 1, truncated: false },
        },
      ],
      workloads: [
        {
          workload: refId("Workload", "job-deactivated-1", "gpu-night-819-lifecycle"),
          phase: "pending",
          admission: {
            state: "deactivated",
            attention: "paused",
            inactive: { code: "deactivated", source: "spec", name: "active" },
          },
          clusterQueue: refId("ClusterQueue", "gpu-night-819-lifecycle"),
          createdAt: asOf,
        },
      ],
      workloadsMeta: { total: 2, returned: 1, truncated: true },
    },
    admittedWithPendingPods: {
      certainty: "exact",
      workloadCount: 1,
      pendingPodCount: 2,
      pendingPodRequests: qty({ "nvidia.com/gpu": "8" }),
      reservedQuota: qty({ "nvidia.com/gpu": "16" }),
      workloads: [
        {
          workload: refId("Workload", "jobset-pretrain", "ml-research"),
          clusterQueue: refId("ClusterQueue", "demo-gpu-training"),
          pendingPodCount: 2,
          pendingPodRequests: qty({ "nvidia.com/gpu": "8" }),
          reservedQuota: qty({ "nvidia.com/gpu": "16" }),
          podsReadyStatus: "False",
        },
      ],
      workloadsMeta: { total: 1, returned: 1, truncated: false },
    },
    ...overrides,
  };
}

describe("KueueAdmissionCard", () => {
  it("formats GPU and MIG resource keys without conflating distinct devices", () => {
    expect(formatKueueGpuResources(qty({ "nvidia.com/gpu": "64" }))).toBe("64 GPUs");
    expect(formatKueueGpuResources(qty({ "nvidia.com/gpu": "1" }))).toBe("1 GPU");
    expect(
      formatKueueGpuResources(qty({ "nvidia.com/mig-3g.40gb": "32" })),
    ).toBe("32 MIG 3g.40gb");
    expect(
      formatKueueResourceDemand(qty({ cpu: "4", memory: "16Gi" })),
    ).toEqual({ text: "4 cores · 16.0 GiB", isGpu: false });
  });

  it("renders reason-grouped table, separated Not waiting section, and Admitted Pods pending footer", () => {
    const html = renderToString(
      <KueueAdmissionCard overview={sampleOverview()} onOpenResource={vi.fn()} />,
    ).replaceAll("<!-- -->", "");
    expect(html).toContain("Kueue admission");
    expect(html).toContain("Waiting for quota");
    expect(html).toContain("Waiting for admission checks");
    expect(html).toContain("16 GPUs");
    expect(html).toContain("4 GPUs");
    expect(html).toContain("demo-gpu-training");
    expect(html).toContain("Not waiting (doesn&#x27;t add demand)");
    expect(html).toContain("1 AdmissionCheck rejected");
    expect(html).toContain("2 deactivated / on hold");
    expect(html).toContain("Admitted, Pods pending:");
    expect(html).toContain("Already counted in Pending pods above");
  });

  it("caps reason rows at 6 by default and expands on click", () => {
    const manyReasons = Array.from({ length: 8 }, (_, idx) => ({
      state: idx === 0 ? "insufficient_quota" : `reason_${idx}`,
      attention: "waiting",
      count: 50 - idx,
      declaredDemand: qty({ "nvidia.com/gpu": String(8 * (50 - idx)) }),
      queues: [
        refId("ClusterQueue", `cq-${idx}-a`),
        refId("ClusterQueue", `cq-${idx}-b`),
        refId("ClusterQueue", `cq-${idx}-c`),
      ],
      queuesMeta: { total: 5, returned: 3, truncated: true },
    }));
    const overview = sampleOverview({
      awaiting: {
        certainty: "exact",
        count: 372,
        quotaReservedCount: 0,
        declaredDemand: qty({ "nvidia.com/gpu": "2976" }),
        byReason: manyReasons,
        workloads: [],
        workloadsMeta: { total: 372, returned: 0, truncated: true },
      },
    });

    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    act(() => {
      root.render(
        <KueueAdmissionCard overview={overview} onOpenResource={vi.fn()} />,
      );
    });

    expect(container.textContent).toContain("+2 more reasons");
    expect(container.textContent).toContain("+2");
    expect(container.textContent).not.toContain("reason_7");

    const toggle = Array.from(container.querySelectorAll("button")).find((b) =>
      b.textContent?.includes("+2 more reasons"),
    );
    expect(toggle).toBeTruthy();
    act(() => {
      toggle!.click();
    });
    expect(container.textContent).toContain("reason_7");

    act(() => {
      root.unmount();
    });
    container.remove();
  });

  it("renders honest unavailable state under workloadsError and lower-bound under partial coverage", () => {
    const errHtml = renderToString(
      <KueueAdmissionCard
        overview={{
          workloadsError: {
            error: "insufficient permissions to list workloads",
            error_code: "user_forbidden",
          },
        }}
        onOpenResource={vi.fn()}
      />,
    );
    expect(errHtml).toContain("Kueue Workloads unavailable");
    expect(errHtml).toContain("Absence of data is not zero");

    const partialCov: ResourceReadCoverage = {
      status: "partial",
      scope: { type: "all_namespaces" },
      read: { type: "namespaces", namespaces: { count: 1, names: ["team-a"] } },
      gaps: [
        {
          code: "user_forbidden",
          namespaces: { count: 1, names: ["team-b"] },
        },
      ],
    };
    expect(kueueCoverageCertainty(partialCov)).toBe("lower_bound");
    const partialHtml = renderToString(
      <KueueAdmissionCard
        overview={sampleOverview({
          workloadsCoverage: partialCov,
          awaiting: {
            ...sampleOverview().awaiting!,
            certainty: "lower_bound",
          },
          rejected: {
            ...sampleOverview().rejected!,
            certainty: "lower_bound",
          },
          deactivated: {
            ...sampleOverview().deactivated!,
            certainty: "lower_bound",
          },
          admittedWithPendingPods: undefined,
        })}
        onOpenResource={vi.fn()}
      />,
    ).replaceAll("<!-- -->", "");
    expect(partialHtml).toContain("≥3 awaiting");
    expect(partialHtml).toContain("Unavailable (Pod visibility required — not zero)");
  });

  it("opens ClusterQueue resource drawer when clicking a queue link", () => {
    const onOpenResource = vi.fn();
    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    act(() => {
      root.render(
        <KueueAdmissionCard
          overview={sampleOverview()}
          onOpenResource={onOpenResource}
        />,
      );
    });

    const cqButton = Array.from(container.querySelectorAll("button")).find(
      (b) => b.textContent === "demo-gpu-training",
    );
    expect(cqButton).toBeTruthy();
    act(() => {
      cqButton!.click();
    });
    expect(onOpenResource).toHaveBeenCalledWith(
      expect.objectContaining({
        kind: "clusterqueues",
        name: "demo-gpu-training",
        group: "kueue.x-k8s.io",
      }),
    );

    act(() => {
      root.unmount();
    });
    container.remove();
  });

  it("renders non-existent LocalQueues as plain text while keeping observed LocalQueues clickable even under stale local_queue_missing", () => {
    const overview = sampleOverview({
      awaiting: {
        certainty: "exact",
        count: 2,
        quotaReservedCount: 0,
        byReason: [
          {
            state: "local_queue_missing",
            attention: "action_needed",
            count: 2,
            queues: [
              // Absent LocalQueue: neither uid nor apiVersion populated.
              { ref: { group: "kueue.x-k8s.io", kind: "LocalQueue", namespace: "team-a", name: "typo-lq" } },
              // Newly created LocalQueue already observed in Radar's inventory
              // while Kueue's local_queue_missing verdict is still reconciling.
              refId("LocalQueue", "reconciling-lq", "team-a"),
            ],
            queuesMeta: { total: 2, returned: 2, truncated: false },
          },
        ],
        workloads: [],
        workloadsMeta: { total: 2, returned: 0, truncated: true },
      },
    });
    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    act(() => {
      root.render(
        <KueueAdmissionCard overview={overview} onOpenResource={vi.fn()} />,
      );
    });

    expect(container.textContent).toContain("team-a/typo-lq");
    const typoButton = Array.from(container.querySelectorAll("button")).find(
      (b) => b.textContent?.includes("typo-lq"),
    );
    expect(typoButton).toBeUndefined();

    const observedButton = Array.from(container.querySelectorAll("button")).find(
      (b) => b.textContent?.includes("reconciling-lq"),
    );
    expect(observedButton).toBeTruthy();

    act(() => {
      root.unmount();
    });
    container.remove();
  });

  it("keeps Admitted Pods pending Unavailable footer visible when awaiting is 0 and Pods are unobserved", () => {
    const html = renderToString(
      <KueueAdmissionCard
        overview={sampleOverview({
          awaiting: {
            certainty: "exact",
            count: 0,
            quotaReservedCount: 0,
            byReason: [],
            workloads: [],
            workloadsMeta: { total: 0, returned: 0, truncated: false },
          },
          rejected: {
            certainty: "exact",
            count: 0,
            byReason: [],
            workloads: [],
            workloadsMeta: { total: 0, returned: 0, truncated: false },
          },
          deactivated: {
            certainty: "exact",
            count: 0,
            byReason: [],
            workloads: [],
            workloadsMeta: { total: 0, returned: 0, truncated: false },
          },
          admittedWithPendingPods: undefined,
        })}
        onOpenResource={vi.fn()}
      />,
    ).replaceAll("<!-- -->", "");
    expect(html).toContain("Unavailable (Pod visibility required — not zero)");
    expect(html).not.toContain("admitted with no Pending Pods");
  });

  it("uses admitted certainty for lower-bound counts and preserves distinct GPU resource keys", () => {
    const html = renderToString(
      <KueueAdmissionCard
        overview={sampleOverview({
          admittedWithPendingPods: {
            certainty: "lower_bound",
            workloadCount: 2,
            pendingPodCount: 3,
            pendingPodRequests: qty(
              {
                "nvidia.com/gpu": "4",
                "amd.com/gpu": "2",
                "nvidia.com/mig-3g.40gb": "8",
              },
              "lower_bound",
            ),
            workloads: [
              {
                workload: refId("Workload", "mixed-gpu-wl", "ml-research"),
                pendingPodCount: 3,
                pendingPodRequests: qty(
                  {
                    "nvidia.com/gpu": "4",
                    "amd.com/gpu": "2",
                    "nvidia.com/mig-3g.40gb": "8",
                  },
                  "lower_bound",
                ),
              },
            ],
            workloadsMeta: { total: 2, returned: 1, truncated: true },
          },
        })}
        onOpenResource={vi.fn()}
      />,
    ).replaceAll("<!-- -->", "");
    expect(html).toContain("≥2 Workloads");
    expect(html).toContain("≥3 Pending Pods");
    expect(html).toContain("4 GPUs");
    expect(html).toContain("2 amd.com/gpu");
    expect(html).toContain("8 MIG 3g.40gb");
    expect(html).not.toContain("gpu 4");
  });

  it("never claims definitive empty state when awaiting is 0 but admitted certainty is lower_bound", () => {
    const html = renderToString(
      <KueueAdmissionCard
        overview={sampleOverview({
          awaiting: {
            certainty: "exact",
            count: 0,
            quotaReservedCount: 0,
            byReason: [],
            workloads: [],
            workloadsMeta: { total: 0, returned: 0, truncated: false },
          },
          rejected: {
            certainty: "exact",
            count: 0,
            byReason: [],
            workloads: [],
            workloadsMeta: { total: 0, returned: 0, truncated: false },
          },
          deactivated: {
            certainty: "exact",
            count: 0,
            byReason: [],
            workloads: [],
            workloadsMeta: { total: 0, returned: 0, truncated: false },
          },
          admittedWithPendingPods: {
            certainty: "lower_bound",
            workloadCount: 0,
            pendingPodCount: 0,
            workloads: [],
            workloadsMeta: { total: 0, returned: 0, truncated: false },
          },
        })}
        onOpenResource={vi.fn()}
      />,
    ).replaceAll("<!-- -->", "");
    expect(html).toContain("Admitted, Pods pending: none observed");
    expect(html).toContain("≥");
    expect(html).toContain("not a definitive zero");
    expect(html).not.toContain("admitted with no Pending Pods");
  });

  it("labels stale reason buckets as last observed and shows none observed awaiting on partial zero", () => {
    const partialCov: ResourceReadCoverage = {
      status: "partial",
      scope: { type: "all_namespaces" },
      read: { type: "namespaces", namespaces: { count: 1, names: ["team-a"] } },
      gaps: [
        {
          code: "user_forbidden",
          namespaces: { count: 1, names: ["team-b"] },
        },
      ],
    };
    const staleHtml = renderToString(
      <KueueAdmissionCard
        overview={sampleOverview({
          awaiting: {
            certainty: "exact",
            count: 2,
            quotaReservedCount: 0,
            byReason: [
              {
                state: "insufficient_quota",
                attention: "waiting",
                count: 1,
                queues: [refId("ClusterQueue", "cq-gpu")],
                queuesMeta: { total: 1, returned: 1, truncated: false },
              },
              {
                state: "insufficient_quota",
                attention: "waiting",
                stale: true,
                count: 1,
                sampleMessage: "insufficient unused quota in old queue",
                queues: [],
                queuesMeta: { total: 0, returned: 0, truncated: false },
              },
            ],
            workloads: [],
            workloadsMeta: { total: 2, returned: 0, truncated: true },
          },
        })}
        onOpenResource={vi.fn()}
      />,
    ).replaceAll("<!-- -->", "");
    expect(staleHtml).toContain("(last observed)");
    expect(staleHtml).toContain("cq-gpu");

    const partialZeroHtml = renderToString(
      <KueueAdmissionCard
        overview={sampleOverview({
          workloadsCoverage: partialCov,
          awaiting: {
            certainty: "lower_bound",
            count: 0,
            quotaReservedCount: 0,
            byReason: [],
            workloads: [],
            workloadsMeta: { total: 0, returned: 0, truncated: false },
          },
          rejected: {
            certainty: "lower_bound",
            count: 0,
            byReason: [],
            workloads: [],
            workloadsMeta: { total: 0, returned: 0, truncated: false },
          },
          deactivated: {
            certainty: "lower_bound",
            count: 0,
            byReason: [],
            workloads: [],
            workloadsMeta: { total: 0, returned: 0, truncated: false },
          },
        })}
        onOpenResource={vi.fn()}
      />,
    ).replaceAll("<!-- -->", "");
    expect(partialZeroHtml).toContain("None observed awaiting");
  });

  it("renders certainty and Incomplete for partial/empty observations and avoids linking confirmed-missing LocalQueues", () => {
    const overview = sampleOverview({
      awaiting: {
        certainty: "exact",
        count: 1,
        quotaReservedCount: 0,
        declaredDemand: qty({}, "lower_bound"),
        byReason: [
          {
            state: "unknown",
            attention: "unknown",
            count: 1,
            declaredDemand: qty({}, "lower_bound"),
            queues: [
              // Namespace read succeeded, LocalQueue absent -> no uid or apiVersion.
              { ref: { group: "kueue.x-k8s.io", kind: "LocalQueue", namespace: "team-a", name: "missing-lq" } },
            ],
            queuesMeta: { total: 1, returned: 1, truncated: false },
          },
        ],
        workloads: [
          {
            workload: refId("Workload", "wl-partial", "team-a"),
            phase: "pending",
            admission: { state: "unknown", attention: "unknown" },
            localQueue: {
              ref: { group: "kueue.x-k8s.io", kind: "LocalQueue", namespace: "team-a", name: "missing-lq" },
            },
            declaredDemand: qty({ "nvidia.com/gpu": "4" }, "lower_bound"),
            createdAt: asOf,
          },
        ],
        workloadsMeta: { total: 1, returned: 1, truncated: false },
      },
    });
    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    act(() => {
      root.render(
        <KueueAdmissionCard overview={overview} onOpenResource={vi.fn()} />,
      );
    });

    expect(container.textContent).toContain("Incomplete");
    expect(container.textContent).toContain("≥");
    expect(container.textContent).toContain("team-a/missing-lq");
    expect(
      Array.from(container.querySelectorAll("th")).some(
        (th) => th.textContent === "Queues",
      ),
    ).toBe(true);
    const missingButton = Array.from(container.querySelectorAll("button")).find(
      (b) => b.textContent?.includes("missing-lq"),
    );
    expect(missingButton).toBeUndefined();

    // Expand workloads preview to verify row certainty glyph on partial declaredDemand.
    const inspectBtn = Array.from(container.querySelectorAll("button")).find(
      (b) => b.textContent?.includes("Inspect awaiting Workloads"),
    );
    expect(inspectBtn).toBeTruthy();
    act(() => {
      inspectBtn!.click();
    });
    expect(container.textContent).toContain("4 GPUs");
    expect(
      Array.from(container.querySelectorAll("button")).find((b) =>
        b.textContent?.includes("missing-lq"),
      ),
    ).toBeUndefined();

    act(() => {
      root.unmount();
    });
    container.remove();
  });
});
