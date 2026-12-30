import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { deployment, groupsOf, project, tool } from "../evidenceFixtures";
import { projectInvestigationEvidence } from "../index";
import { storyExcerpt } from "../excerpt";
import { RankingBody } from "../bodies/ranking";
import { PostureBody } from "../bodies/posture";
import { InventoryBody, namedInventoryRows } from "../bodies/inventory";
import { severityBadge } from "../cardParts";

const targetBundle = {
  resource: {
    apiVersion: "apps/v1",
    kind: "Deployment",
    metadata: { namespace: "shop", name: "api" },
    spec: { replicas: 1 },
    status: { readyReplicas: 1 },
  },
  pods: 1,
  podNames: ["api-7f6-abc"],
  events: [],
};

describe("ranking card (top_resources)", () => {
  it("separates replica rankings by workload and labels empty results", () => {
    const ranking = (name: string, visiblePods: number) =>
      tool(
        name,
        "top_resources",
        {
          kind: "pods",
          namespace: "shop",
          workload: `Deployment/${name}`,
          visiblePods,
          metricsAvailable: visiblePods > 0,
          items: visiblePods
            ? [{
                kind: "Pod",
                namespace: "shop",
                name: `${name}-1`,
                owner: { group: "apps", kind: "Deployment", name },
                cpuMilli: 80,
              }]
            : [],
          skippedNoMetrics: visiblePods > 0 ? 1 : 0,
          reason: visiblePods ? undefined : "no nonterminal Pods with confirmed workload ownership",
        },
        { summary: JSON.stringify({ namespace: "shop", workload: `Deployment/${name}` }) },
      );
    const projection = project([ranking("api", 3), ranking("web", 2), ranking("batch", 0)]);
    const ranks = groupsOf(projection.groups, "ranking");
    expect(ranks).toHaveLength(2);
    const [own, other] = ranks;
    expect(own.latest.summary).toContain("1 of 3 visible Pods shown");
    expect(own.latest.summary).toContain("Deployment/api in shop");
    expect(own.latest.summary).toContain("1 pod omitted");
    expect(own.latest.summary).toContain("1 omitted by limit");
    expect(own.latest.relevance).toBe("producer-related");
    expect(other.latest.summary).toContain("Deployment/web in shop");
    expect(other.latest.relevance).toBe("broader");
    expect(projection.limitations).toContainEqual(
      expect.objectContaining({ source: "Pods for Deployment/batch in shop · 0 visible" }),
    );
  });

  it("qualifies partial workloads and distinguishes same-named controllers", () => {
    const api = {
      kind: "Deployment",
      namespace: "shop",
      name: "api",
      pods: 1,
      readyPods: 1,
      cpuMilli: 50,
      memoryMi: 100,
    };
    const projection = project([
      tool(
        "top",
        "top_resources",
        {
          kind: "workloads",
          sort: "cpu",
          metricsAvailable: true,
          skippedNoMetrics: 1,
          workloadCoverage: "Some workloads have partial samples.",
          workloads: [
            { ...api, visiblePods: 3 },
            { ...api, group: "custom.example.io" },
          ],
        },
        { summary: JSON.stringify({ kind: "workloads" }) },
      ),
    ]);
    const [group] = groupsOf(projection.groups, "ranking");
    expect(group.latest.summary).toContain("in visible namespaces");
    expect(group.latest.summary).toContain("1 workload omitted");
    expect(group.latest.summary).toContain("partial samples");
    const data = group.latest.data;
    if (data.type !== "ranking") throw new Error("expected a ranking");
    expect(data.rows.map((row) => row.target)).toEqual([true, false]);
    const html = renderToStaticMarkup(<RankingBody data={data} />);
    expect(html).toContain("1 of 3 Pods sampled");
    expect(html).toContain("custom.example.io");
    expect(html.match(/Pods sampled/g)).toHaveLength(1);
    const excerpt = storyExcerpt(
      group.latest,
      [{ subject: { ...api, group: "apps" } }],
      { compact: false },
    );
    expect(excerpt).toEqual({ kind: "ranking", rows: [data.rows[0]] });
  });

  it("marks a Rollout on a ranking from before groups were reported", () => {
    const projection = projectInvestigationEvidence(
      [
        {
          timeline: [
            tool("top", "top_resources", {
              kind: "workloads",
              workloads: [{ kind: "Rollout", name: "api", namespace: "shop" }],
            }),
          ],
        },
      ],
      { kind: "Rollout", group: "argoproj.io", name: "api", namespace: "shop" },
    );
    const data = groupsOf(projection.groups, "ranking")[0].latest.data;
    if (data.type !== "ranking") throw new Error("expected ranking");
    expect(data.rows[0].target).toBe(true);
  });

  it("marks the target's own pod and renders the rows", () => {
    const projection = project([
      tool("diag", "diagnose", targetBundle),
      tool(
        "top",
        "top_resources",
        {
          kind: "pods",
          sort: "memory",
          metricsAvailable: true,
          items: [
            {
              kind: "Pod",
              namespace: "shop",
              name: "worker-1",
              cpuMilli: 120,
              memoryMi: 900,
              restarts: 0,
            },
            {
              kind: "Pod",
              namespace: "shop",
              name: "api-7f6-abc",
              owner: { group: "apps", kind: "Deployment", name: "api" },
              cpuMilli: 40,
              memoryMi: 512,
              memoryLimitMi: 600,
              restarts: 3,
            },
          ],
        },
        {
          summary: JSON.stringify({
            kind: "pods",
            namespace: "shop",
            sort: "memory",
          }),
        },
      ),
    ]);
    const [group] = groupsOf(projection.groups, "ranking");
    expect(group.latest.title).toBe("Top pods by memory");
    expect(group.latest.relevance).toBe("producer-related");
    const data = group.latest.data;
    if (data.type !== "ranking") throw new Error("expected a ranking");
    expect(data.rows.map((row) => [row.name, row.target])).toEqual([
      ["worker-1", false],
      ["api-7f6-abc", true],
    ]);
    const html = renderToStaticMarkup(<RankingBody data={data} />);
    expect(data.rows[1].owner).toEqual({
      group: "apps",
      kind: "Deployment",
      namespace: "shop",
      name: "api",
    });
    expect(html).toContain('data-ranking-row="target"');
    expect(html).toContain("512Mi");
    expect(html).toContain("/600Mi");
    expect(html).toContain("3 restarts");
    const excerpt = storyExcerpt(
      group.latest,
      [{ subject: { kind: "Pod", name: "worker-1", group: "apps" } }],
      { compact: false },
    );
    expect(excerpt).toEqual({ kind: "ranking", rows: data.rows });
  });

  it("says when a pod ranking of the workload's namespace holds none of its pods, and how many the tool skipped", () => {
    const projection = project([
      tool("diag", "diagnose", targetBundle),
      tool(
        "top",
        "top_resources",
        {
          kind: "pods",
          sort: "cpu",
          metricsAvailable: true,
          skippedNoMetrics: 3,
          items: [
            {
              kind: "Pod",
              namespace: "shop",
              name: "worker-1",
              cpuMilli: 120,
              memoryMi: 900,
            },
          ],
        },
        {
          summary: JSON.stringify({
            kind: "pods",
            namespace: "shop",
            sort: "cpu",
          }),
        },
      ),
      tool(
        "top-other",
        "top_resources",
        {
          kind: "pods",
          sort: "cpu",
          metricsAvailable: true,
          items: [
            {
              kind: "Pod",
              namespace: "other",
              name: "worker-2",
              cpuMilli: 120,
              memoryMi: 900,
            },
          ],
        },
        {
          summary: JSON.stringify({
            kind: "pods",
            namespace: "other",
            sort: "cpu",
          }),
        },
      ),
      tool(
        "top-nodes",
        "top_resources",
        {
          kind: "nodes",
          sort: "cpu",
          metricsAvailable: true,
          skippedNoMetrics: 1,
          items: [
            { kind: "Node", name: "worker-a", cpuMilli: 900, memoryMi: 4000 },
          ],
        },
        { summary: JSON.stringify({ kind: "nodes", sort: "cpu" }) },
      ),
    ]);
    const [own, other, nodes] = groupsOf(projection.groups, "ranking");
    expect(own.latest.summary).toBe(
      "1 ranked · in shop · this workload's pods aren't in these results · 3 pods omitted: no metrics",
    );
    expect(other.latest.summary).toBe("1 ranked · in other");
    expect(nodes.latest.summary).toBe(
      "1 ranked · cluster-wide · 1 node omitted: no metrics",
    );
  });

  it("shows a node ranking's sorted figure, marks lower bounds, and counts nodes without usage", () => {
    const projection = project([
      tool(
        "top-nodes",
        "top_resources",
        {
          kind: "nodes",
          sort: "cpu_requested",
          metricsAvailable: true,
          certainty: "lower_bound",
          noMetrics: 1,
          items: [
            { kind: "Node", name: "busy", cpuMilli: 900, memoryMi: 4000, cpuRequestMilli: 2500, memoryRequestMi: 1024 },
            { kind: "Node", name: "quiet", cpuRequestMilli: 600, memoryRequestMi: 640 },
          ],
        },
        { summary: JSON.stringify({ kind: "nodes", sort: "cpu_requested" }) },
      ),
      tool(
        "top-usage",
        "top_resources",
        {
          kind: "nodes",
          sort: "memory",
          metricsAvailable: true,
          certainty: "exact",
          noMetrics: 1,
          items: [
            { kind: "Node", name: "busy", cpuMilli: 900, memoryMi: 4000, cpuLimitsMilli: 9000, memoryLimitsMi: 20000 },
            { kind: "Node", name: "quiet", cpuLimitsMilli: 100 },
          ],
        },
        { summary: JSON.stringify({ kind: "nodes", sort: "memory", namespace: "shop" }) },
      ),
    ]);
    const [requested, usage] = groupsOf(projection.groups, "ranking");
    if (requested.latest.data.type !== "ranking" || usage.latest.data.type !== "ranking") throw new Error("expected rankings");
    expect(requested.latest.data.rows.map((row) => [row.name, row.cpu, row.memory])).toEqual([
      ["busy", "≥2500m", "≥1024Mi"],
      ["quiet", "≥600m", "≥640Mi"],
    ]);
    expect(requested.latest.summary).toBe("2 ranked · cluster-wide · figures are lower bounds");
    expect(usage.latest.data.rows.map((row) => [row.name, row.cpu, row.memory, row.cpuLimit])).toEqual([
      ["busy", "900m", "4000Mi", undefined],
      ["quiet", "–", "–", undefined],
    ]);
    expect(usage.latest.summary).toBe("2 ranked · cluster-wide · 1 node without usage metrics");
  });

  it("shows the share node rankings are ordered by, so a smaller node ahead of a bigger one reads right", () => {
    const projection = project([
      tool("top-nodes", "top_resources", {
        kind: "nodes",
        sort: "memory",
        metricsAvailable: true,
        certainty: "exact",
        items: [
          { kind: "Node", name: "small", cpuMilli: 200, cpuPercent: "10%", memoryMi: 2961, memoryPercent: "90%" },
          { kind: "Node", name: "large", cpuMilli: 900, cpuPercent: "23%", memoryMi: 5552, memoryPercent: "79%" },
        ],
      }),
    ]);
    const [{ latest }] = groupsOf(projection.groups, "ranking");
    if (latest.data.type !== "ranking") throw new Error("expected a ranking");
    const html = renderToStaticMarkup(<RankingBody data={latest.data} />);
    expect(html).toContain("as a share of the node");
    expect(html.indexOf("90%")).toBeGreaterThan(-1);
    expect(html.indexOf("90%")).toBeLessThan(html.indexOf("79%"));
  });

  it("tells a node full of Pods without limits from an empty one", () => {
    const projection = project([
      tool("top", "top_resources", {
        kind: "nodes",
        sort: "memory_limits",
        metricsAvailable: true,
        certainty: "lower_bound",
        totalNodes: 40,
        items: [
          { kind: "Node", name: "unbounded", cpuLimitsMilli: 500, memoryLimitsMi: 0, cpuUnlimitedPods: 0, memoryUnlimitedPods: 30 },
          { kind: "Node", name: "empty", cpuLimitsMilli: 0, memoryLimitsMi: 0, cpuUnlimitedPods: 0, memoryUnlimitedPods: 0 },
        ],
      }),
    ]);
    const [{ latest }] = groupsOf(projection.groups, "ranking");
    if (latest.data.type !== "ranking") throw new Error("expected a ranking");
    expect(latest.summary).toContain("2 of 40 ranked");
    const html = renderToStaticMarkup(<RankingBody data={latest.data} />);
    expect(html.match(/no limit/g)).toHaveLength(1);
    expect(html).toContain("≥30 no limit");
  });

  it("ranks nodes by requests without live metrics, and gives no card when Pod figures are unknown", () => {
    const answer = (extra: object) => ({
      kind: "nodes",
      sort: "memory_limits",
      items: [{ kind: "Node", name: "a", cpuLimitsMilli: 100, memoryLimitsMi: 640, memoryLimitsPercent: "8%" }],
      ...extra,
    });
    const known = project([tool("top", "top_resources", answer({ metricsAvailable: false, certainty: "exact" }))]);
    const [{ latest }] = groupsOf(known.groups, "ranking");
    expect(latest.title).toBe("Top nodes by memory limits");
    expect(known.limitations).toEqual([]);

    const unknown = project([
      tool("top", "top_resources", answer({ metricsAvailable: true, certainty: "unknown", items: [{ kind: "Node", name: "a" }] })),
    ]);
    expect(groupsOf(unknown.groups, "ranking")).toHaveLength(0);
    expect(unknown.limitations).toContainEqual(expect.objectContaining({ source: "Pods on nodes" }));
  });

  it("records a limit, not a card, when live metrics were unavailable", () => {
    const projection = project([
      tool("top", "top_resources", {
        kind: "pods",
        sort: "cpu",
        metricsAvailable: false,
        reason: "metrics.k8s.io is not registered",
      }),
    ]);
    expect(groupsOf(projection.groups, "ranking")).toHaveLength(0);
    expect(projection.limitations).toContainEqual(
      expect.objectContaining({ source: "Live metrics" }),
    );
  });
});

describe("posture cards (audit, upgrade readiness)", () => {
  it("keeps audit findings about the target, and marks them", () => {
    const projection = project([
      tool("diag", "diagnose", targetBundle),
      tool(
        "audit",
        "get_cluster_audit",
        {
          summary: {
            critical: 0,
            high: 1,
            medium: 2,
            low: 0,
            resources: 3,
            categories: {},
          },
          findings: [
            {
              resource: "Deployment/shop/api",
              check: "runAsRoot",
              severity: "high",
              category: "Security",
              message: "Container runs as root.",
              remediation: "Set runAsNonRoot: true.",
            },
            {
              resource: "Deployment/other/web",
              check: "noLimits",
              severity: "medium",
              category: "Efficiency",
              message: "No limits.",
            },
          ],
          totalCount: 2,
        },
        { summary: JSON.stringify({ namespace: "shop" }) },
      ),
    ]);
    const [group] = groupsOf(projection.groups, "posture");
    expect(group.latest.relevance).toBe("target");
    const data = group.latest.data;
    if (data.type !== "posture") throw new Error("expected posture");
    expect(
      data.findings.map((finding) => [finding.name, finding.target]),
    ).toEqual([["api", true]]);
    const html = renderToStaticMarkup(<PostureBody data={data} />);
    expect(html).toContain('data-posture-finding="target"');
    expect(html).toContain("runAsRoot");
    expect(html).toContain("Set runAsNonRoot: true.");
  });

  it("keeps two expansions of one upgrade scan as two cards", () => {
    const check = (id: string, kind: string) => ({
      currentVersion: "1.36.1",
      targetVersion: "1.37",
      check: {
        id,
        title: id,
        category: "api",
        status: "fail",
        findings: [
          {
            title: `${id} finding`,
            level: "blocker",
            resource: { kind, namespace: "shop", name: "api" },
          },
        ],
      },
    });
    const projection = project([
      tool("diag", "diagnose", targetBundle),
      tool(
        "u1",
        "get_cluster_upgrade_readiness",
        check("removed-apis", "Deployment"),
        {
          summary: JSON.stringify({
            targetVersion: "1.37",
            check: "removed-apis",
          }),
        },
      ),
      tool(
        "u2",
        "get_cluster_upgrade_readiness",
        check("webhooks", "Deployment"),
        {
          summary: JSON.stringify({ targetVersion: "1.37", check: "webhooks" }),
        },
      ),
    ]);
    const cards = groupsOf(projection.groups, "posture");
    expect(cards).toHaveLength(2);
    expect(cards.map((card) => card.observations.length)).toEqual([1, 1]);
    expect(severityBadge("blocker")).toBe("error");
    expect(severityBadge("review")).toBe("info");
  });

  it("files a scan with nothing about the target as a receipt", () => {
    const projection = project([
      tool("diag", "diagnose", targetBundle),
      tool(
        "audit",
        "get_cluster_audit",
        {
          summary: {
            critical: 0,
            high: 0,
            medium: 1,
            low: 0,
            resources: 1,
            categories: {},
          },
          findings: [
            {
              resource: "Deployment/other/web",
              check: "noLimits",
              severity: "medium",
              message: "No limits.",
            },
          ],
          totalCount: 1,
        },
        { summary: JSON.stringify({ namespace: "shop" }) },
      ),
    ]);
    expect(groupsOf(projection.groups, "posture")).toHaveLength(0);
    const receipt = groupsOf(projection.groups, "receipt").find((group) =>
      group.latest.title.startsWith("No posture"),
    );
    expect(receipt?.latest.title).toBe("No posture findings on this resource");
    expect(
      receipt?.latest.data.type === "receipt" && receipt.latest.data.message,
    ).toBe("1 finding elsewhere in the scan.");
  });

  it("reads an upgrade check's findings by the resource they name", () => {
    const projection = project([
      tool("diag", "diagnose", targetBundle),
      tool(
        "upgrade",
        "get_cluster_upgrade_readiness",
        {
          currentVersion: "1.36.1",
          targetVersion: "1.37",
          check: {
            id: "removed-apis",
            title: "Removed APIs",
            category: "api",
            status: "fail",
            findings: [
              {
                title: "Uses autoscaling/v2beta2",
                level: "blocker",
                resource: {
                  kind: "HorizontalPodAutoscaler",
                  namespace: "shop",
                  name: "api",
                },
                managedBy: {
                  kind: "Deployment",
                  namespace: "shop",
                  name: "api",
                },
                evidence: {
                  source: "live",
                  path: "apiVersion",
                  detail: "autoscaling/v2beta2",
                },
                impact: "The object stops being served after the upgrade.",
                remediation: "Migrate to autoscaling/v2.",
              },
            ],
          },
        },
        { summary: JSON.stringify({ target: "1.37", check: "removed-apis" }) },
      ),
    ]);
    const [group] = groupsOf(projection.groups, "posture");
    expect(group.latest.title).toBe("Upgrade findings for 1.37");
    const data = group.latest.data;
    if (data.type !== "posture") throw new Error("expected posture");
    expect(data.findings[0].severity).toBe("blocker");
    expect(data.findings[0].message).toContain("stops being served");
  });
});

describe("posture scans that did not finish", () => {
  it("records a capped audit and a paged upgrade check as limits, and says on the receipt when inputs were missing", () => {
    const projection = project([
      tool("diagnose", "diagnose", {
        resource: deployment,
        resourceContext: { tier: "basic" },
      }),
      tool(
        "audit",
        "get_cluster_audit",
        {
          findings: [
            {
              resource: "Deployment/other/web",
              check: "noLimits",
              severity: "medium",
              message: "No limits",
            },
          ],
          truncated: true,
          missingInputs: ["networkpolicies"],
        },
        { summary: JSON.stringify({ namespace: "shop" }) },
      ),
      tool(
        "upgrade",
        "get_cluster_upgrade_readiness",
        {
          currentVersion: "1.35.7",
          targetVersion: "1.36",
          check: {
            id: "removed-apis",
            title: "Removed APIs",
            category: "api",
            status: "fail",
            findings: [],
            findingsTruncated: 5,
          },
        },
        {
          summary: JSON.stringify({
            targetVersion: "1.36",
            check: "removed-apis",
          }),
        },
      ),
    ]);
    expect(projection.limitations.map((limit) => limit.message)).toEqual(
      expect.arrayContaining([
        expect.stringContaining("hit its cap"),
        expect.stringContaining(
          "Inputs missing from the scan: networkpolicies",
        ),
        expect.stringContaining("5 more findings past this page"),
      ]),
    );
    const receipt = groupsOf(projection.groups, "receipt").find(
      (group) =>
        group.latest.data.type === "receipt" &&
        group.latest.data.checked === "posture",
    )!;
    const data = receipt.latest.data;
    if (data.type !== "receipt") throw new Error("expected receipt");
    expect(data.message).toContain(
      "Not every check ran: inputs missing for networkpolicies",
    );
  });
});

describe("listing cards (helm releases, packages, search)", () => {
  it.each([null, []])("accepts an empty Helm result: %j", (payload) => {
    const projection = project([
      tool("helm", "list_helm_releases", payload, {
        summary: JSON.stringify({ namespace: "shop" }),
      }),
    ]);
    expect(projection.groups).toHaveLength(0);
    expect(projection.limitations).toEqual([
      expect.objectContaining({
        source: "Resource inventory",
        kind: "unknown",
      }),
    ]);
  });

  it.each([{}, "", 0])("rejects malformed Helm results: %j", (payload) => {
    const projection = project([tool("helm", "list_helm_releases", payload)]);
    expect(projection.limitations).toEqual([
      expect.objectContaining({ source: "Helm releases", kind: "unknown" }),
    ]);
  });

  it.each([[[]], [[{ name: "shop", namespace: "shop", chart: "shop" }]]])(
    "keeps a partial Helm read's limits with its rows: %j",
    (observed) => {
      const summary = "Partial: 0 releases read from Helm and 1 observed.";
      const projection = project([
        tool("helm", "list_helm_releases", { summary, releases: [], observed }),
      ]);
      expect(projection.limitations).toEqual(
        expect.arrayContaining([
          expect.objectContaining({ source: "Helm releases", kind: "unknown" }),
        ]),
      );
      expect(JSON.stringify(projection.limitations)).toContain(summary);
    },
  );

  it("lists Helm releases with their status and chart", () => {
    const projection = project([
      tool(
        "helm",
        "list_helm_releases",
        [
          {
            name: "podinfo",
            namespace: "shop",
            chart: "podinfo",
            chartVersion: "6.15.0",
            status: "deployed",
            revision: 3,
            updated: "2026-09-07T07:00:00Z",
          },
          {
            name: "redis",
            namespace: "shop",
            chart: "redis",
            chartVersion: "19.0.1",
            status: "failed",
            revision: 2,
            updated: "2026-09-07T07:00:00Z",
            healthIssue: "0/1 pods ready",
          },
        ],
        { summary: JSON.stringify({ namespace: "shop" }) },
      ),
    ]);
    const [group] = groupsOf(projection.groups, "inventory");
    expect(group.latest.title).toBe("Helm releases in shop");
    const data = group.latest.data;
    if (data.type !== "inventory") throw new Error("expected inventory");
    expect(data.resources.map((row) => row.status)).toEqual([
      "deployed · podinfo 6.15.0",
      "failed · redis 19.0.1",
    ]);
    expect(data.resources[1].issue).toBe("0/1 pods ready");
  });

  it("lists observed Helm releases without a status of their own", () => {
    const projection = project([
      tool("helm", "list_helm_releases", {
        summary: "Partial: 1 releases read from Helm and 1 observed.",
        releases: [{ name: "podinfo", namespace: "shop", chart: "podinfo", chartVersion: "6.15.0", status: "failed", revision: 3 }],
        observed: [{ name: "redis", namespace: "team-b", chart: "redis", chartVersion: "19.0.1", resourceCount: 2, healthIssue: "ImagePullBackOff" }],
        storageDenied: { count: 1, names: ["team-b"] },
      }),
    ]);
    const [group] = groupsOf(projection.groups, "inventory");
    const data = group.latest.data;
    if (data.type !== "inventory") throw new Error("expected inventory");
    expect(data.resources.map((row) => row.status)).toEqual([
      "failed · podinfo 6.15.0",
      "status unknown · redis 19.0.1",
    ]);
    expect(data.resources[1].issue).toBe("ImagePullBackOff");
  });

  it("shows an observed get_helm_release as an observed row with its limits", () => {
    const summary = "Observed: Helm's release Secrets can't be read here.";
    const projection = project([
      tool("helm", "get_helm_release", {
        summary,
        observed: { name: "redis", namespace: "team-b", chart: "redis", chartVersion: "19.0.1", resourceCount: 2, resources: [] },
      }),
    ]);
    const [group] = groupsOf(projection.groups, "inventory");
    const data = group.latest.data;
    if (data.type !== "inventory") throw new Error("expected inventory");
    expect(data.resources.map((row) => row.status)).toEqual(["status unknown · redis 19.0.1"]);
    expect(JSON.stringify(projection.limitations)).toContain(summary);
    expect(JSON.stringify(projection.limitations)).not.toContain("couldn't summarize");
  });

  it.each([
    ["owns the target", "api", "producer-related"],
    ["doesn't own it", "worker", "broader"],
  ])("ranks an observed Helm release by whether it %s", (_, name, relevance) => {
    const projection = project([
      tool("diag", "diagnose", targetBundle),
      tool("helm", "get_helm_release", {
        summary: "Observed: Helm's release Secrets can't be read here.",
        observed: {
          name: "shop",
          namespace: "shop",
          chart: "shop",
          resourceCount: 1,
          resources: [{ kind: "Deployment", apiVersion: "apps/v1", namespace: "shop", name }],
        },
      }),
    ]);
    const [group] = groupsOf(projection.groups, "inventory");
    expect(group.latest.relevance).toBe(relevance);
  });

  it("lists packages with their version and sources", () => {
    const projection = project([
      tool(
        "pkgs",
        "list_packages",
        {
          packages: [
            {
              chart: "podinfo",
              namespace: "shop",
              releaseName: "podinfo",
              version: "6.15.0",
              health: "healthy",
              sources: ["H", "F"],
            },
            {
              chart: "redis",
              namespace: "shop",
              releaseName: "redis",
              version: "1.0.0",
              health: "unhealthy",
              sources: ["H"],
            },
          ],
          sourceLegend: { H: "Helm", F: "Flux" },
        },
        { summary: JSON.stringify({ namespace: "shop" }) },
      ),
    ]);
    const [group] = groupsOf(projection.groups, "inventory");
    expect(group.latest.title).toBe("Packages in shop");
    expect(group.latest.tone).toBe("warning");
    const data = group.latest.data;
    if (data.type !== "inventory") throw new Error("expected inventory");
    expect(data.resources[0]).toMatchObject({
      kind: "Package",
      name: "podinfo",
      status: "6.15.0 · Helm, Flux",
    });
    expect(data.resources[1].issue).toBe("unhealthy");
  });

  it("keeps a cluster-wide Helm listing and a package listing as separate cards", () => {
    const projection = project([
      tool(
        "helm",
        "list_helm_releases",
        [
          {
            name: "podinfo",
            namespace: "shop",
            chart: "podinfo",
            chartVersion: "6.15.0",
            status: "deployed",
            revision: 1,
            updated: "2026-09-07T07:00:00Z",
          },
        ],
        { summary: JSON.stringify({}) },
      ),
      tool(
        "pkgs",
        "list_packages",
        {
          packages: [
            {
              chart: "podinfo",
              namespace: "shop",
              releaseName: "podinfo",
              version: "6.15.0",
              health: "healthy",
              sources: ["H"],
            },
          ],
          sourceLegend: { H: "Helm" },
        },
        { summary: JSON.stringify({}) },
      ),
    ]);
    expect(
      groupsOf(projection.groups, "inventory").map(
        (group) => group.latest.title,
      ),
    ).toEqual(["Helm releases", "Installed packages"]);
  });

  it("leads a listing with the rows its citations name, named by the kind the agent knows them as", () => {
    const rows = [
      { kind: "Package", name: "argo-cd", status: "v3" },
      { kind: "Package", name: "flux", status: "v2" },
      { kind: "Package", namespace: "shop", name: "podinfo", status: "6.15.0" },
    ];
    const named = namedInventoryRows(rows, [
      {
        subject: {
          group: "helm.toolkit.fluxcd.io",
          kind: "HelmRelease",
          namespace: "flux-system",
          name: "podinfo",
        },
      },
    ]);
    expect(named).toEqual([
      expect.objectContaining({ matches: 1, row: rows[2] }),
    ]);
    const html = renderToStaticMarkup(
      <InventoryBody
        data={{ type: "inventory", resources: rows, scope: "cluster" }}
        cited={[rows[2]]}
      />,
    );
    const first = html.indexOf("podinfo");
    const marker = html.indexOf('data-inventory-row="cited"');
    expect(marker).toBeGreaterThan(-1);
    expect(marker).toBeLessThan(first);
    expect(first).toBeLessThan(html.indexOf("argo-cd"));
    expect(html.match(/shop\/podinfo/g)).toHaveLength(1);
  });

  it("lists search hits with the field that matched, and renders it", () => {
    const projection = project([
      tool(
        "search",
        "search",
        {
          hits: [
            {
              kind: "ConfigMap",
              namespace: "shop",
              name: "nginx-config",
              matched: [
                {
                  token: "missing.conf",
                  site: "content:data.nginx.conf",
                  score: 3,
                },
              ],
              snippets: [
                {
                  token: "missing.conf",
                  path: "data.nginx.conf",
                  snippet: "include /etc/nginx/missing.conf;",
                },
              ],
            },
          ],
          total: 1,
          searched: 120,
        },
        { summary: JSON.stringify({ query: "missing.conf" }) },
      ),
    ]);
    const [group] = groupsOf(projection.groups, "inventory");
    expect(group.latest.title).toBe("Search results for “missing.conf”");
    const data = group.latest.data;
    if (data.type !== "inventory") throw new Error("expected inventory");
    expect(data.resources[0].match).toBe(
      "data.nginx.conf: include /etc/nginx/missing.conf;",
    );
    const html = renderToStaticMarkup(<InventoryBody data={data} />);
    expect(html).toContain("include /etc/nginx/missing.conf;");
  });
});

describe("metric discovery receipt", () => {
  it("files what was searched and how much came back", () => {
    const projection = project([
      tool(
        "disc",
        "discover_metrics",
        {
          match: '{namespace="shop"}',
          count: 42,
          metrics: [],
          truncated: false,
        },
        { summary: JSON.stringify({ match: '{namespace="shop"}' }) },
      ),
    ]);
    const [group] = groupsOf(projection.groups, "receipt");
    expect(group.latest.title).toBe('Metric names matching {namespace="shop"}');
    expect(group.latest.summary).toBe("42 metrics · last hour");
  });
});

describe("posture cards in a run with no resource", () => {
  const audit = tool("audit", "get_cluster_audit", {
    findings: [
      {
        resource: "Deployment/other/web",
        check: "noLimits",
        severity: "medium",
        message: "No limits.",
      },
    ],
    totalCount: 1,
  });
  const none = { kind: "", group: "", namespace: "", name: "" };

  it("keeps every finding as a citable card and says nothing about a resource", () => {
    const projection = projectInvestigationEvidence(
      [{ timeline: [audit] }],
      none,
    );
    const [card] = groupsOf(projection.groups, "posture");
    expect(card.latest.relevance).toBe("broader");
    expect(
      card.latest.data.type === "posture" &&
        card.latest.data.findings.map((finding) => finding.name),
    ).toEqual(["web"]);
    expect(
      groupsOf(projection.groups, "receipt").map((group) => group.latest.title),
    ).not.toContain("No posture findings on this resource");
  });

  it("files an empty scan without naming a resource", () => {
    const empty = tool("audit", "get_cluster_audit", {
      findings: [],
      totalCount: 0,
    });
    const projection = projectInvestigationEvidence(
      [{ timeline: [empty] }],
      none,
    );
    expect(
      groupsOf(projection.groups, "receipt").map((group) => group.latest.title),
    ).toContain("No posture findings");
  });
});
