import { describe, expect, it } from "vitest";
import type { Issue } from "@skyhook-io/k8s-ui";
import type { SubjectIssuesResponse } from "../../api/client";
import { writeViewParams } from "../../utils/navigation";
import { capacityActionForIssue, kargoPipelineHrefForIssue, issueSubjectFromParams, issueSubjectKindLabel, issueSubjectState } from "./IssuesPane";

function issue(partial: Partial<Issue>): Issue {
  return {
    id: "1",
    severity: "critical",
    source: "problem",
    category: "x",
    category_group: "x",
    grouping_scope: "x",
    kind: "Pod",
    name: "p",
    reason: "r",
    ...partial,
  } as Issue;
}

describe("kargoPipelineHrefForIssue", () => {
  it("opens a Stage finding at its card and a Promotion finding at its project", () => {
    expect(kargoPipelineHrefForIssue(issue({ group: "kargo.akuity.io", kind: "Stage", namespace: "kargo-demo", name: "uat" }))).toBe("/kargo?project=kargo-demo&stage=uat");
    expect(kargoPipelineHrefForIssue(issue({ group: "kargo.akuity.io", kind: "Promotion", namespace: "kargo-demo", name: "test.01m8.b56f6e3" }))).toBe("/kargo?project=kargo-demo");
  });

  it("opens a Warehouse finding at its project", () => {
    expect(kargoPipelineHrefForIssue(issue({ group: "kargo.akuity.io", kind: "Warehouse", namespace: "kargo-demo", name: "web" }))).toBe("/kargo?project=kargo-demo");
  });

  it("gives other issues no pipeline link, including another tool's Stage", () => {
    expect(kargoPipelineHrefForIssue(issue({ kind: "Pod", namespace: "kargo-demo" }))).toBeNull();
    expect(kargoPipelineHrefForIssue(issue({ group: "other.io", kind: "Stage", namespace: "ns", name: "s" }))).toBeNull();
  });
});

describe("capacityActionForIssue", () => {
  it("returns null when Karpenter is not detected", () => {
    expect(capacityActionForIssue(issue({ source: "scheduling" }), false)).toBeNull();
    expect(
      capacityActionForIssue(
        issue({ kind: "NodePool", group: "karpenter.sh", name: "core" }),
        false),
    ).toBeNull();
  });

  it("links a backend-flagged capacity-relevant pod to the Demand queue", () => {
    expect(
      capacityActionForIssue(
        issue({ source: "scheduling", capacity_relevant: true }),
        true)?.href,
    ).toBe("/capacity/demand");
  });

  it("preserves namespace scope on the Demand link", () => {
    expect(
      capacityActionForIssue(
        issue({
          source: "scheduling",
          capacity_relevant: true,
          namespace: "payments",
          owner: { kind: "Deployment", name: "api" },
        }),
        true)?.href,
    ).toBe(`/capacity/demand?owner=${encodeURIComponent("payments/Deployment/api")}`);
  });

  it("does NOT link a scheduling failure the backend did not flag", () => {
    // Generic unschedulable (insufficient cpu, node-pinned, zonal, non-Karpenter
    // node group): the backend leaves capacity_relevant unset → no link, even in
    // a Karpenter cluster. No message parsing is involved.
    expect(
      capacityActionForIssue(
        issue({
          source: "scheduling",
          message: "Unschedulable — Insufficient cpu (0/9 nodes available)",
        }),
        true),
    ).toBeNull();
    expect(
      capacityActionForIssue(
        issue({ source: "scheduling", capacity_relevant: false }),
        true),
    ).toBeNull();
  });

  it("links a NodePool-subject issue to its pool detail", () => {
    expect(
      capacityActionForIssue(
        issue({
          kind: "NodePool",
          group: "karpenter.sh",
          name: "core-on-demand",
          source: "condition",
        }),
        true)?.href,
    ).toBe("/capacity/pools/core-on-demand");
  });

  it("does not link non-Karpenter issues even when Karpenter is present", () => {
    expect(
      capacityActionForIssue(issue({ source: "problem", kind: "Service" }), true),
    ).toBeNull();
    // A NodePool from a different API group must not be treated as Karpenter's.
    expect(
      capacityActionForIssue(
        issue({ kind: "NodePool", group: "example.com", name: "x" }),
        true),
    ).toBeNull();
  });

  it("scopes node-visibility denial to Activity links without hiding Pool detail or Demand links", () => {
    expect(
      capacityActionForIssue(
        issue({ kind: "NodePool", group: "karpenter.sh", name: "core-on-demand", source: "condition" }),
        true,
        false,
      )?.href,
    ).toBe("/capacity/pools/core-on-demand");
    expect(
      capacityActionForIssue(
        issue({ source: "scheduling", capacity_relevant: true }),
        true,
        false,
      )?.href,
    ).toBe("/capacity/demand");
    const activityOnly = issue({
      source: "scheduling",
      diagnostic_context: {
        role: "context",
        facts: [{
          type: "karpenter_pool_provisioning",
          message: "Recent provisioning failures",
          refs: [{ group: "karpenter.sh", kind: "NodePool", name: "gpu-batch-ready" }],
        }],
      },
    });
    expect(capacityActionForIssue(activityOnly, true, false)).toBeNull();
  });
});

describe("capacityActionForIssue subject carry", () => {
  it("carries the grouped subject (the workload) into a filtered Demand", () => {
    expect(
      capacityActionForIssue(
        issue({
          source: "scheduling",
          capacity_relevant: true,
          kind: "Deployment",
          namespace: "shop",
          name: "web",
        }),
        true,
      )?.href,
    ).toBe("/capacity/demand?owner=shop%2FDeployment%2Fweb");
  });

  it("prefers the flat row's owner over its Pod subject", () => {
    expect(
      capacityActionForIssue(
        issue({
          source: "scheduling",
          capacity_relevant: true,
          kind: "Pod",
          namespace: "shop",
          name: "web-abc12",
          owner: { kind: "Deployment", name: "web" },
        }),
        true,
      )?.href,
    ).toBe("/capacity/demand?owner=shop%2FDeployment%2Fweb");
  });

  it("fails closed to the unfiltered link when no complete subject exists", () => {
    expect(
      capacityActionForIssue(
        issue({
          source: "scheduling",
          capacity_relevant: true,
          kind: "Pod",
          namespace: "shop",
          name: "orphan-abc12",
        }),
        true,
      )?.href,
    ).toBe("/capacity/demand");
  });

  it("links Karpenter pool-provisioning scheduling issues directly to Capacity Activity filtered to that pool", () => {
    const provisioningIssue = issue({
      source: "scheduling",
      capacity_relevant: true,
      kind: "Pod",
      namespace: "ml",
      name: "gpu-job-abc",
      diagnostic_context: {
        role: "context",
        facts: [
          {
            type: "karpenter_pool_provisioning",
            message: 'Recent provisioning failures on NodePool "gpu-batch-ready": VcpuLimitExceeded ×4.',
            refs: [{ group: "karpenter.sh", kind: "NodePool", name: "gpu-batch-ready" }],
          },
        ],
      },
    });
    expect(capacityActionForIssue(provisioningIssue, true)).toEqual({
      href: "/capacity/activity?pool=gpu-batch-ready",
      label: "View pool activity →",
    });
    expect(capacityActionForIssue(provisioningIssue, false)).toBeNull();
  });

  it("links multi-pool provisioning issues to unfiltered Capacity Activity", () => {
    const multiPoolIssue = issue({
      source: "scheduling",
      capacity_relevant: true,
      diagnostic_context: {
        role: "context",
        facts: [
          {
            type: "karpenter_pool_provisioning",
            message: "Recent provisioning failures across matching NodePools",
            refs: [
              { group: "karpenter.sh", kind: "NodePool", name: "gpu-a" },
              { group: "karpenter.sh", kind: "NodePool", name: "gpu-b" },
            ],
          },
        ],
      },
    });
    expect(capacityActionForIssue(multiPoolIssue, true)).toEqual({
      href: "/capacity/activity",
      label: "View pool activity →",
    });
  });

  it("does not link pinned NotReady/untolerated NodePool issues to Capacity Activity — falls through to Demand", () => {
    const pinnedPoolIssue = issue({
      source: "scheduling",
      capacity_relevant: true,
      kind: "Deployment",
      group: "apps",
      namespace: "ml",
      name: "gpu-job",
      diagnostic_context: {
        role: "context",
        facts: [
          {
            type: "karpenter_pinned_pool",
            message: 'Pod targets Ready NodePool "gpu-batch", which requires tolerating taint nvidia.com/gpu=true:NoSchedule.',
            refs: [{ group: "karpenter.sh", kind: "NodePool", name: "gpu-batch" }],
          },
        ],
      },
    });
    expect(capacityActionForIssue(pinnedPoolIssue, true)).toEqual({
      href: "/capacity/demand?owner=ml%2FDeployment%2Fgpu-job",
      label: "View in Capacity →",
    });
  });
});

describe('issue subject links', () => {
  it('reads the subject a link narrows to, with its API group', () => {
    expect(issueSubjectFromParams(new URLSearchParams('kind=Cluster&apiGroup=postgresql.cnpg.io&resource=pg%2Fpg-main'))).toEqual({ kind: 'Cluster', group: 'postgresql.cnpg.io', namespace: 'pg', name: 'pg-main' })
    expect(issueSubjectFromParams(new URLSearchParams('kind=Pod&resource=pg%2Fpg-main-1'))).toEqual({ kind: 'Pod', group: '', namespace: 'pg', name: 'pg-main-1' })
    expect(issueSubjectFromParams(new URLSearchParams('kind=ClusterImageCatalog&apiGroup=postgresql.cnpg.io&resource=pg'))).toEqual({ kind: 'ClusterImageCatalog', group: 'postgresql.cnpg.io', namespace: '', name: 'pg' })
    expect(issueSubjectFromParams(new URLSearchParams('kind=Cluster'))).toBeNull()
    expect(issueSubjectFromParams(new URLSearchParams('kind=Cluster&resource=pg%2F'))).toBeNull()
  })
  it('keeps the API group through App’s URL sync on the Issues view', () => {
    for (const [search, subject] of [
      ['kind=Cluster&apiGroup=postgresql.cnpg.io&resource=pg%2Fpg-main', { kind: 'Cluster', group: 'postgresql.cnpg.io', namespace: 'pg', name: 'pg-main' }],
      ['kind=Service&apiGroup=serving.knative.dev&resource=web%2Fapi', { kind: 'Service', group: 'serving.knative.dev', namespace: 'web', name: 'api' }],
    ] as const) {
      const params = new URLSearchParams(search)
      writeViewParams(params, ['web'], null)
      expect(issueSubjectFromParams(params)).toEqual(subject)
    }
  })
  it('names the API group when the kind could be another resource', () => {
    expect(issueSubjectKindLabel({ kind: 'Service', group: 'serving.knative.dev', namespace: 'web', name: 'api' })).toBe('Service (serving.knative.dev)')
    expect(issueSubjectKindLabel({ kind: 'Cluster', group: 'postgresql.cnpg.io', namespace: 'pg', name: 'main' })).toBe('Cluster (postgresql.cnpg.io)')
    expect(issueSubjectKindLabel({ kind: 'Service', group: '', namespace: 'web', name: 'api' })).toBe('Service')
    expect(issueSubjectKindLabel({ kind: 'Deployment', group: 'apps', namespace: 'web', name: 'api' })).toBe('Deployment')
  })
  it('never reads the view filter as the subject namespace', () => {
    expect(issueSubjectFromParams(new URLSearchParams('kind=Cluster&namespace=pg&name=pg-main'))).toBeNull()
  })
})

describe('issueSubjectState', () => {
  const subject = { kind: 'Cluster', group: 'postgresql.cnpg.io', namespace: 'pg', name: 'main' }
  const loaded = (data: Partial<SubjectIssuesResponse>) => ({ isLoading: false, error: null, data: { issues: [], coverage: 'ok' as const, ...data } })
  it('says the view filter hides the subject rather than none', () => {
    expect(issueSubjectState(subject, ['app'], loaded({}))).toEqual({ state: 'hidden' })
    expect(issueSubjectState(subject, ['app', 'pg'], loaded({}))).toEqual({ state: 'none' })
    expect(issueSubjectState(subject, [], loaded({}))).toEqual({ state: 'none' })
    expect(issueSubjectState({ ...subject, kind: 'ClusterImageCatalog', namespace: '' }, ['app'], loaded({}))).toEqual({ state: 'none' })
  })
  it('reads an empty answer as unconfirmed when Radar does not read the kind', () => {
    expect(issueSubjectState(subject, [], loaded({ coverage: 'notWatched' }))).toEqual({ state: 'unconfirmed', why: "Radar isn't watching Cluster" })
    expect(issueSubjectState(subject, [], loaded({ coverage: 'syncing' }))).toEqual({ state: 'unconfirmed', why: 'Radar is still loading Cluster' })
  })
  it('says when the cluster has no such kind, as for a link made on another cluster', () => {
    expect(issueSubjectState(subject, [], loaded({ coverage: 'unknownKind' }))).toEqual({ state: 'unconfirmed', why: 'this cluster has no such kind' })
  })
  it('reads an empty answer as unconfirmed when RBAC withheld issues about it', () => {
    expect(issueSubjectState(subject, [], loaded({ withheld: { issues: 2 } }))).toEqual({ state: 'unconfirmed', why: 'your permissions withhold 2 issues about it' })
  })
  it('reads an empty answer as unconfirmed when a check about it could not be made for the caller', () => {
    const unchecked = [{ source: 'kueue', reason: 'caller_access_denied', kinds: [{ group: 'kueue.x-k8s.io', kind: 'ClusterQueue' }] }]
    expect(issueSubjectState(subject, [], loaded({ unchecked_sources: unchecked }))).toEqual({ state: 'unconfirmed', why: "you can't read ClusterQueues, which this check needs" })
  })
  it('keeps unchecked evidence alongside findings and withheld issue counts', () => {
    const found = issue({ kind: 'Job', namespace: 'pg', name: 'main' })
    const unchecked = [{ source: 'kueue', reason: 'caller_access_denied', kinds: [{ group: 'kueue.x-k8s.io', kind: 'ClusterQueue' }] }]
    expect(issueSubjectState(subject, [], loaded({ issues: [found], withheld: { issues: 1 }, unchecked_sources: unchecked }))).toEqual({
      state: 'found', issues: [found], withheld: 1, uncheckedWhy: "you can't read ClusterQueues, which this check needs",
    })
  })
  it('reads an empty answer under limited visibility as unconfirmed, never none', () => {
    expect(issueSubjectState(subject, [], loaded({ visibility: { state: 'degraded', impact: 'Pods are not readable.' } }))).toEqual({ state: 'unconfirmed', why: "some evidence isn't readable (Pods are not readable)" })
    expect(issueSubjectState(subject, [], loaded({ visibility: { state: 'limited' } }))).toEqual({ state: 'unconfirmed', why: "some evidence isn't readable" })
  })
  it('reports a failed lookup as unconfirmed and a pending one as checking', () => {
    expect(issueSubjectState(subject, [], { isLoading: false, error: new Error('no access to Cluster main'), data: undefined })).toEqual({ state: 'unconfirmed', why: 'no access to Cluster main' })
    expect(issueSubjectState(subject, [], { isLoading: true, error: null, data: undefined })).toEqual({ state: 'checking' })
  })
  it('takes the per-resource answer, which covers members past the inline cap', () => {
    const grouped = issue({ kind: 'Cluster', group: 'postgresql.cnpg.io', namespace: 'pg', name: 'main', members: [], members_truncated: true })
    expect(issueSubjectState(subject, [], loaded({ issues: [grouped], withheld: { issues: 1 } }))).toEqual({ state: 'found', issues: [grouped], withheld: 1 })
  })
})
