import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import type { CapacityKueueFlavorCapacityOverview } from "@skyhook-io/k8s-ui/types";
import { KueueFlavorCapacityCard } from "./KueueFlavorCapacitySection";

describe("KueueFlavorCapacityCard", () => {
  it("renders Ready vs All matched allocatable, overlap badge, taint caveat, scale-to-zero / unadvertised note, stopped queues, and missing flavor with quota intact", () => {
    const overview: CapacityKueueFlavorCapacityOverview = {
      nodesCertainty: "exact",
      flavors: [
        {
          name: "h100-flavor",
          status: "observed",
          flavor: {
            ref: { group: "kueue.x-k8s.io", kind: "ResourceFlavor", name: "h100-flavor" },
            apiVersion: "kueue.x-k8s.io/v1beta2",
            uid: "rf-1",
          },
          nodeLabels: { gpu: "h100" },
          overlapsWith: ["default-flavor"],
          nodes: {
            total: 2,
            ready: 1,
            cordoned: 1,
            nodesWithUndeclaredTaints: 1,
            undeclaredTaintKeys: ["nvidia.com/gpu"],
          },
          resources: [
            {
              resource: "nvidia.com/gpu",
              nominalQuotaTotal: "12",
              allocatableState: "observed",
              readyAllocatable: "8",
              allocatable: "16",
            },
            {
              resource: "logical.kueue/tokens",
              nominalQuotaTotal: "100",
              allocatableState: "not_advertised",
            },
          ],
          clusterQueues: [
            {
              clusterQueue: {
                ref: { group: "kueue.x-k8s.io", kind: "ClusterQueue", name: "ml-train" },
                apiVersion: "kueue.x-k8s.io/v1beta2",
                uid: "cq-1",
              },
              cohort: "ml-cohort",
              stopPolicy: "Hold",
              resources: [
                { resource: "nvidia.com/gpu", nominalQuota: "12", borrowingLimit: "4", lendingLimit: "0" },
              ],
            },
          ],
        },
        {
          name: "scaled-zero-gpu",
          status: "observed",
          flavor: {
            ref: { group: "kueue.x-k8s.io", kind: "ResourceFlavor", name: "scaled-zero-gpu" },
            apiVersion: "kueue.x-k8s.io/v1beta2",
            uid: "rf-2",
          },
          nodeLabels: { gpu: "b200" },
          nodes: { total: 0, ready: 0 },
          resources: [
            {
              resource: "nvidia.com/gpu",
              nominalQuotaTotal: "8",
              allocatableState: "not_advertised",
            },
          ],
          clusterQueues: [],
        },
        {
          name: "missing-flavor",
          status: "missing",
          resources: [
            {
              resource: "nvidia.com/gpu",
              nominalQuotaTotal: "4",
              allocatableState: "unavailable",
            },
          ],
          clusterQueues: [
            {
              clusterQueue: {
                ref: { group: "kueue.x-k8s.io", kind: "ClusterQueue", name: "ml-eval" },
                apiVersion: "kueue.x-k8s.io/v1beta2",
                uid: "cq-2",
              },
              resources: [{ resource: "nvidia.com/gpu", nominalQuota: "4" }],
            },
          ],
        },
      ],
    };

    const html = renderToStaticMarkup(<KueueFlavorCapacityCard overview={overview} />);
    expect(html).toContain("h100-flavor");
    expect(html).toContain("Overlaps default-flavor");
    expect(html).toContain("1 stopped queue");
    expect(html).toContain("Taint note:");
    expect(html).toContain("Not advertised on matching nodes");
    expect(html).toContain("0 matching nodes");
    expect(html).toContain("ResourceFlavor not found");
    expect(html).toContain("ml-eval");
    expect(html).toContain("Ready &amp; schedulable allocatable");
    expect(html).toContain("All matched allocatable");
    // Unconditional autoscaling/non-Kueue footnote is rendered.
    expect(html).toContain("autoscaled pools");
  });

  it("uses None observed under partial node coverage and avoids false empty claim when ResourceFlavors are denied", () => {
    const partialHtml = renderToStaticMarkup(
      <KueueFlavorCapacityCard
        overview={{
          nodesCertainty: "lower_bound",
          flavors: [
            {
              name: "h100",
              status: "observed",
              nodes: { total: 0, ready: 0 },
              resources: [{ resource: "nvidia.com/gpu", nominalQuotaTotal: "8", allocatableState: "not_advertised" }],
            },
          ],
        }}
      />,
    );
    expect(partialHtml).toContain("None observed");
    expect(partialHtml).not.toContain("0 matching nodes");

    const deniedRFHtml = renderToStaticMarkup(
      <KueueFlavorCapacityCard
        overview={{
          nodesCertainty: "exact",
          resourceFlavorsError: { error: "forbidden", error_code: "user_forbidden" },
          flavors: [],
        }}
      />,
    );
    expect(deniedRFHtml).toContain("No ClusterQueue quotas configured");
    expect(deniedRFHtml).not.toContain("No Kueue ResourceFlavors or ClusterQueue quotas configured");
  });

  it("renders unavailable notice when ClusterQueues are denied (never zero)", () => {
    const html = renderToStaticMarkup(
      <KueueFlavorCapacityCard
        overview={{
          nodesCertainty: "exact",
          clusterQueuesError: { error: "insufficient permissions to list clusterqueues", error_code: "user_forbidden" },
        }}
      />,
    );
    expect(html).toContain("Kueue ClusterQueues unavailable");
    expect(html).not.toContain("No Kueue ResourceFlavors");
  });
});
