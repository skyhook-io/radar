import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { summarizeEnv } from '../../utils/app-code'
import { ApplicationDetail, type ApplicationDetailProps } from './ApplicationDetail'
import type { AppHistory, AppRow, AppSourceRef } from '../../utils/applications'
import { workloadKey } from '../../utils/topology-neighborhood'

const app: AppRow = {
  key: "app:prod:checkout",
  name: "checkout",
  namespace: "prod",
  health: "healthy",
  workload_class: "mixed",
  appVersion: "1.2.3",
  workloads: [
    {
      kind: "Deployment",
      namespace: "prod",
      name: "checkout-api",
      workload_class: "service",
      health: "healthy",
      ready: 3,
      desired: 3,
      restarts: 0,
      version: "1.2.3",
    },
    {
      kind: "Deployment",
      namespace: "prod",
      name: "checkout-worker",
      workload_class: "worker",
      health: "healthy",
      ready: 1,
      desired: 1,
      restarts: 0,
      version: "1.2.3",
    },
  ],
  relationships: {
    services: ["checkout-api"],
    ingresses: ["checkout"],
    configs: 2,
    scalers: 1,
    storage: 1,
    networkPolicies: 1,
    serviceRefs: [{ kind: 'Service', namespace: 'prod', name: 'checkout-api' }],
    ingressRefs: [{ kind: 'Ingress', namespace: 'prod', name: 'checkout' }],
    configRefs: [
      { kind: 'ConfigMap', namespace: 'prod', name: 'checkout-config' },
      { kind: 'Secret', namespace: 'prod', name: 'checkout-secret' },
    ],
    scalerRefs: [{ kind: 'HorizontalPodAutoscaler', namespace: 'prod', name: 'checkout-api' }],
    storageRefs: [{ kind: 'PersistentVolumeClaim', namespace: 'prod', name: 'checkout-data' }],
    networkPolicyRefs: [{ kind: 'NetworkPolicy', namespace: 'prod', name: 'checkout-ingress' }],
  },
  events: [
    {
      type: "Warning",
      reason: "BackOff",
      object: "Deployment/checkout-api",
      message: "Back-off restarting failed container",
      count: 2,
      lastSeen: "1m ago",
    },
  ],
};

function renderDetail(props: Partial<ApplicationDetailProps> = {}) {
  const componentProps = {
    app,
    onBack: () => {},
    renderWorkload: (workload) => <div>Runtime for {workload.name}</div>,
    renderOverviewIssues: () => null,
    ...props,
  } as ApplicationDetailProps;
  return renderToString(<ApplicationDetail {...componentProps} />);
}

describe("ApplicationDetail shell", () => {
  it("uses the host's provenance badge in place of the cluster grouping tier", () => {
    const groupedApp = { ...app, tier: 3 }
    expect(renderDetail({ app: groupedApp })).toContain('>Argo CD</span>')
    const managed = renderDetail({ app: groupedApp, source: 'skyhook' })
    expect(managed).toContain('>Skyhook</span>')
    expect(managed).not.toContain('>Argo CD</span>')
  })

  it("shows rollout activity in the application summary and workload matrix", () => {
    const rolling: AppRow = {
      ...app,
      workloads: app.workloads.map((workload, index) => index === 0 ? {
        ...workload,
        rollout: {
          phase: 'progressing',
          active: true,
          manual: false,
          label: 'Rolling out',
          detail: '2/3 updated · 3 available',
          desired: 3,
          updated: 2,
          ready: 3,
          available: 3,
        },
      } : workload),
    }
    const html = renderDetail({ app: rolling })

    expect(html).toContain('Rolling out')
    expect(html).toContain('1 workload affected · 4/4 ready')
    expect(html).toContain('2/3 updated · 3 available')
  })

  // The pill is the cluster's first child unless a host adds something before it.
  const firstInHeaderCluster = (html: string) =>
    html.match(/<div class="ml-auto flex max-w-full shrink-0 flex-wrap items-center justify-end gap-2">(.{0,80})/)?.[1];

  it("renders the host's header actions before the health pill on a multi-workload app", () => {
    const html = renderDetail({ headerActions: <button type="button">host action</button> });
    expect(firstInHeaderCluster(html)).toContain("host action");
    expect(html.indexOf("host action")).toBeGreaterThan(html.indexOf("</h1>"));
    expect(html.indexOf("host action")).toBeLessThan(html.indexOf("Healthy"));
  });

  it("renders them on a single-workload app, which opens straight on the workload", () => {
    const single = { ...app, workloads: [app.workloads[0]] };
    const html = renderDetail({ app: single, headerActions: <button type="button">host action</button> });
    expect(html).toContain("Runtime for");
    expect(firstInHeaderCluster(html)).toContain("host action");
  });

  it("shows the host's status in the header pill in place of the workloads'", () => {
    const html = renderDetail({ status: { health: "unhealthy", label: "Last run failed 38m ago: secret not found" } });
    expect(html).toMatch(/text-sm font-semibold">Last run failed 38m ago: secret not found</);
    expect(html).not.toMatch(/text-sm font-semibold">Healthy</);
  });

  it("adds nothing for a host that doesn't pass them, on either kind of app", () => {
    for (const shape of [app, { ...app, workloads: [app.workloads[0]] }]) {
      const first = firstInHeaderCluster(renderDetail({ app: shape }));
      expect(first).toMatch(/^<span class="inline-flex items-center gap-2 rounded-md/);
    }
  });

  it("preserves the built-in issue surface when the host slot is omitted", () => {
    const html = renderDetail({ renderOverviewIssues: undefined });

    expect(html).toContain('Application views')
    expect(html).toContain('Overview')
    expect(html).toContain('Topology')
    expect(html).toContain('Timeline')
    expect(html).toContain('BackOff on checkout-api')
    expect(html).toContain('Application identity')
    expect(html).toContain('Grouped from Kubernetes ownership')
    expect(html).toContain('Entrypoints')
    expect(html).toContain('Dependencies')
    expect(html).toMatch(/svc<!-- -->\/<\/span>.*checkout-api/)
    expect(html).toMatch(/ing<!-- -->\/<\/span>.*checkout/)
    expect(html).toContain('Configuration')
    expect(html).toContain('Autoscaling')
    expect(html).toContain('Storage')
    expect(html).toContain('Network policy')
    expect(html).not.toContain('Related resources')
    expect(html).toContain('Workloads')
    expect(html).not.toContain('Runtime for')
    expect(html).not.toContain('Components')
    expect(html).not.toContain('Changes')
    expect(html).not.toContain('YAML')
    expect(html).not.toContain('Cost')
    expect(html).not.toContain('>Deploy<')
  })

  it("defaults to the application overview scope", () => {
    const html = renderDetail();

    expect(html).toContain("Application views");
    expect(html).toContain("Overview");
    expect(html).toContain("Topology");
    expect(html).toContain("Timeline");
    expect(html).not.toContain("BackOff on checkout-api");
    expect(html).toContain("Application identity");
    expect(html).toContain("Entrypoints");
    expect(html).toContain("Dependencies");
    expect(html).toMatch(/svc<!-- -->\/<\/span>.*checkout-api/);
    expect(html).toMatch(/ing<!-- -->\/<\/span>.*checkout/);
    expect(html).toContain("Configuration");
    expect(html).toContain("Autoscaling");
    expect(html).toContain("Storage");
    expect(html).not.toContain("Related resources");
    expect(html).toContain("Workloads");
    expect(html).not.toContain("Runtime for");
    expect(html).not.toContain("Components");
    expect(html).not.toContain("Changes");
    expect(html).not.toContain("YAML");
    expect(html).not.toContain("Cost");
    expect(html).not.toContain(">Deploy<");
  });

  it("shows workload scope without application view tabs when the URL names a workload", () => {
    const selected = app.workloads[1];
    const html = renderDetail({
      selectedView: "overview",
      onSelectView: () => {},
      selectedWorkloadKey: workloadKey(selected),
      onSelectWorkload: () => {},
    });

    expect(html).toContain('Runtime for')
    expect(html).toContain('checkout-worker')
    expect(html).not.toContain('Application views')
    expect(html).not.toContain('Overview')
    expect(html).not.toContain('Topology')
    expect(html).not.toContain('Timeline')
    expect(html).not.toContain('Application identity')
  })

  it("renders the optional application cost view only when the host selects it", () => {
    const withCostTab = renderDetail({
      selectedView: "overview",
      onSelectView: () => {},
      selectedWorkloadKey: null,
      onSelectWorkload: () => {},
      renderCostView: () => <div>Application cost body</div>,
    });

    expect(withCostTab).toContain("Cost");
    expect(withCostTab).not.toContain("Application cost body");

    const selectedCost = renderDetail({
      selectedView: "overview",
      onSelectView: () => {},
      selectedWorkloadKey: null,
      onSelectWorkload: () => {},
      renderCostView: () => <div>Application cost body</div>,
      costViewSelected: true,
      onSelectCostView: () => {},
    });

    expect(selectedCost).toContain("Cost");
    expect(selectedCost).toContain("Application cost body");
    expect(selectedCost).not.toContain("Source &amp; provenance");
  });

  it("does not render a workload selector for a single-workload app", () => {
    const singleApp: AppRow = {
      ...app,
      workloads: [app.workloads[0]],
    };
    const selected = singleApp.workloads[0];
    const html = renderDetail({
      app: singleApp,
      selectedWorkloadKey: workloadKey(selected),
      onSelectWorkload: () => {},
    });

    expect(html).toContain("Runtime for");
    expect(html).toContain("checkout-api");
    expect(html).toContain("Workload");
    expect(html).toContain("Deployment<!-- -->/<!-- -->checkout-api");
    expect(html).not.toContain('aria-haspopup="listbox"');
    expect(html).not.toContain("Application views");
  });

  it("opens the workload directly for uncontrolled single-workload apps", () => {
    const singleApp: AppRow = {
      ...app,
      workloads: [app.workloads[0]],
    };
    const html = renderDetail({ app: singleApp });

    expect(html).toContain("Runtime for");
    expect(html).toContain("checkout-api");
    expect(html).not.toContain("Application views");
  });

  // A controlled host's only way to say "no workload in the URL" is null, so
  // without this the application scope a single-workload app must not have
  // becomes the default for every URL-driven host.
  it("opens the workload directly for controlled single-workload apps with no workload in the URL", () => {
    const singleApp: AppRow = {
      ...app,
      workloads: [app.workloads[0]],
    };
    const html = renderDetail({
      app: singleApp,
      selectedWorkloadKey: null,
      onSelectWorkload: () => {},
    });

    expect(html).toContain("Runtime for");
    expect(html).toContain("checkout-api");
    expect(html).not.toContain("Application views");
    expect(html).not.toContain('aria-haspopup="listbox"');
  });

  it("keeps workload scope for a controlled single-workload app whose URL names a workload it no longer has", () => {
    const singleApp: AppRow = {
      ...app,
      workloads: [app.workloads[0]],
    };
    const html = renderDetail({
      app: singleApp,
      selectedWorkloadKey: workloadKey(app.workloads[1]),
      onSelectWorkload: () => {},
    });

    expect(html).toContain("Runtime for");
    expect(html).toContain("checkout-api");
    expect(html).not.toContain("Application views");
  });

  it("keeps application scope for a controlled multi-workload app with no workload in the URL", () => {
    const html = renderDetail({
      selectedWorkloadKey: null,
      onSelectWorkload: () => {},
    });

    expect(html).toContain("Application views");
    expect(html).not.toContain("Runtime for");
  });

  it("renders one filtered application chronology with workload and source actions", () => {
    const html = renderDetail({
      selectedView: "history",
      onSelectView: () => {},
      selectedWorkloadKey: null,
      onSelectWorkload: () => {},
      historyMode: 'local',
      historyRange: 'all',
      historyRangeOptions: [{ value: 'all', label: 'All observed' }],
      onOpenTimeline: () => {},
      historyItems: [
        {
          id: 'source-sync',
          category: 'deployment',
          title: 'Argo CD sync',
          timestamp: '2026-07-13T10:00:00.000Z',
          sourceRef: { type: 'gitops', tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'checkout' },
        },
        {
          id: 'runtime-change',
          category: 'change',
          title: 'Deployment updated',
          timestamp: '2026-07-13T09:00:00.000Z',
          resource: { kind: 'Deployment', namespace: 'prod', name: 'checkout-api' },
        },
        {
          id: 'problem',
          category: 'problem',
          title: 'BackOff',
          timestamp: '2026-07-13T08:00:00.000Z',
          resource: { kind: 'Pod', namespace: 'prod', name: 'checkout-api-abc12' },
        },
      ],
      onOpenSource: () => {},
    });

    expect(html).toContain("Application timeline");
    expect(html).toContain("Deployments");
    expect(html).toContain("Changes");
    expect(html).toContain("Problems");
    expect(html).toContain("Open full Timeline");
    expect(html).toContain("Deployment");
    expect(html).toContain("prod");
    expect(html).toContain("checkout-api");
    expect(html).toContain("View Argo CD application");
    expect(html).toContain("events retained by this Radar instance");
    expect(html).not.toContain("Current incidents");
  });

  it('flags an outside-manager image edit in the application timeline of a GitOps app', () => {
    const codeItem = {
      id: 'event:code',
      category: 'change' as const,
      title: 'Running code changed',
      timestamp: '2026-07-13T09:00:00.000Z',
      resource: { kind: 'Deployment', namespace: 'prod', name: 'checkout-api' },
      codeChanges: [{
        id: 'code/running.app',
        timestamp: '2026-07-13T09:00:00.000Z',
        workload: { kind: 'Deployment', group: 'apps', namespace: 'prod', name: 'checkout-api' },
        container: 'app',
        from: [{ revision: 'a'.repeat(40) }],
        omittedFrom: 0,
        to: { revision: 'b'.repeat(40) },
        rolledBack: false,
        setBy: { manager: 'kubectl-set', by: 'kubectl' as const },
      }],
    }
    const props = {
      selectedView: 'history' as const,
      onSelectView: () => {},
      selectedWorkloadKey: null,
      onSelectWorkload: () => {},
      historyMode: 'local' as const,
      historyRange: 'all' as const,
      historyRangeOptions: [{ value: 'all' as const, label: 'All observed' }],
      historyItems: [codeItem],
    }
    const gitops = renderDetail({ ...props, app: { ...app, sourceRef: { type: 'gitops', tool: 'argocd', kind: 'Application', namespace: 'argocd', name: 'checkout' } } })
    expect(gitops).toContain('image set outside Argo CD (kubectl)')
    const plain = renderDetail({ ...props, app: { ...app, sourceRef: undefined } })
    expect(plain).toContain('image set by kubectl')
    expect(plain).not.toContain('outside')
  })

  it('shows the From ReplicaSet history marker for rebuilt rows in the application timeline', () => {
    const rebuiltItem = {
      id: 'event:rebuilt',
      category: 'change' as const,
      title: 'Running code changed',
      timestamp: '2026-07-13T09:00:00.000Z',
      resource: { kind: 'Deployment', namespace: 'prod', name: 'checkout-api' },
      codeChanges: [{
        id: 'rebuilt/running.app',
        timestamp: '2026-07-13T09:00:00.000Z',
        workload: { kind: 'Deployment', group: 'apps', namespace: 'prod', name: 'checkout-api' },
        container: 'app',
        from: [{ image: 'ghcr.io/acme/api:v41' }],
        omittedFrom: 0,
        to: { image: 'ghcr.io/acme/api:v42' },
        rolledBack: false,
        reconstructed: true,
      }],
    }
    const html = renderDetail({
      selectedView: 'history',
      onSelectView: () => {},
      selectedWorkloadKey: null,
      onSelectWorkload: () => {},
      historyMode: 'local',
      historyRange: 'all',
      historyRangeOptions: [{ value: 'all', label: 'All observed' }],
      historyItems: [rebuiltItem],
    })
    expect(html).toContain('From ReplicaSet history')
  })

  it('holds back a SHA-like Version while the viewed environment\'s code is loading', () => {
    const loading = summarizeEnv({ appKey: app.key, env: 'prod', workloads: [{ workload: { kind: 'Deployment', group: 'apps', namespace: 'prod', name: 'checkout-api' }, status: 'loading' }] })
    const versionFact = (html: string) => html.includes('3bddd44') || html.includes('v2.4.0')
    const shaTags = renderDetail({ app: { ...app, appVersion: undefined, versions: ['3bddd44'] }, environmentCode: [loading] })
    expect(versionFact(shaTags)).toBe(false)
    const named = renderDetail({ app: { ...app, appVersion: undefined, versions: ['v2.4.0'] }, environmentCode: [loading] })
    expect(versionFact(named)).toBe(true)
    // Resolved and not one of the commits: shown.
    const resolved = summarizeEnv({ appKey: app.key, env: 'prod', workloads: [{ workload: { kind: 'Deployment', group: 'apps', namespace: 'prod', name: 'checkout-api' }, status: 'unreadable' }] })
    expect(versionFact(renderDetail({ app: { ...app, appVersion: undefined, versions: ['3bddd44'] }, environmentCode: [resolved] }))).toBe(true)
  })

  it('reports retained event limits separately from recording gaps', () => {
    const html = renderDetail({
      selectedView: 'history',
      onSelectView: () => {},
      selectedWorkloadKey: null,
      onSelectWorkload: () => {},
      historyMode: 'retained',
      historyRange: '7d',
      historyRangeOptions: [{ value: '7d', label: '7 days' }],
      historyRuntimeLimited: true,
      historyItems: [{
        id: 'runtime-change',
        category: 'change',
        title: 'Deployment updated',
        timestamp: '2026-07-13T09:00:00.000Z',
      }],
    })

    expect(html).toContain('Showing the 10,000 most recent events in these namespaces')
    expect(html).not.toContain('Recording coverage is incomplete')
  })

  it('reports ring truncation with its own copy, only in retained mode', () => {
    const base = {
      selectedView: 'history' as const,
      onSelectView: () => {},
      selectedWorkloadKey: null,
      onSelectWorkload: () => {},
      historyRange: '7d' as const,
      historyRangeOptions: [{ value: '7d' as const, label: '7 days' }],
      historyRingTruncated: true,
      historyItems: [{
        id: 'ring-change',
        category: 'change' as const,
        title: 'Deployment updated',
        timestamp: '2026-07-13T09:00:00.000Z',
      }],
    }
    const retained = renderDetail({ ...base, historyMode: 'retained' })
    expect(retained).toContain('the retained window exceeded')
    // Distinct cause, distinct copy — not the per-query 10k note.
    expect(retained).not.toContain('Showing the 10,000 most recent events')

    const local = renderDetail({ ...base, historyMode: 'local' })
    expect(local).not.toContain('the retained window exceeded')
    // Local can be ring-truncated too (the binary's 10k ring) - same warning,
    // source-appropriate copy.
    expect(local).toContain('recent-event buffer reached its limit, so the oldest activity is not shown')
  })

  it('shows the host history-limit note beside the history, and nothing without one', () => {
    const base = {
      selectedView: 'history' as const,
      onSelectView: () => {},
      selectedWorkloadKey: null,
      onSelectWorkload: () => {},
      historyMode: 'local' as const,
      historyRange: 'all' as const,
      historyRangeOptions: [{ value: 'all' as const, label: 'All observed' }],
      historyItems: [],
    }
    expect(renderDetail({ ...base, historyRetentionNote: <span>Host limit note</span> })).toContain('<span>Host limit note</span>')
    expect(renderDetail(base)).not.toContain('Host limit note')
  })

  it('shows a single honest error state when runtime history fails without source history', () => {
    const html = renderDetail({
      selectedView: 'history',
      onSelectView: () => {},
      selectedWorkloadKey: null,
      onSelectWorkload: () => {},
      historyRuntimeError: true,
      historyItems: [],
    })

    expect(html).toContain('Application changes could not be loaded.')
    expect(html).not.toContain('Deployment-source history is still shown.')
    expect(html).not.toContain('No application activity in this range.')
  })

  it('marks retained runtime rows as stale when a refresh fails', () => {
    const html = renderDetail({
      selectedView: 'history',
      onSelectView: () => {},
      selectedWorkloadKey: null,
      onSelectWorkload: () => {},
      historyRuntimeError: true,
      historyItems: [{
        id: 'runtime-change',
        category: 'change',
        title: 'Deployment updated',
        timestamp: '2026-07-13T09:00:00.000Z',
      }],
    })

    expect(html).toContain('Application changes could not be refreshed.')
    expect(html).toContain('Previously loaded changes may be stale.')
    expect(html).toContain('Deployment updated')
  })

  it("previews the latest retained deployment change in Overview", () => {
    const healthyApp: AppRow = { ...app, events: [] };
    const history: AppHistory = {
      appKey: healthyApp.key,
      sourceRef: {
        type: "gitops",
        tool: "argocd",
        group: "argoproj.io",
        kind: "Application",
        namespace: "argocd",
        name: "checkout",
      },
      summary: {
        state: "change",
        title: "Argo CD sync",
        detail: "Succeeded · abc123",
        timestamp: "2026-07-08T12:00:00Z",
      },
      anchors: [
        {
          type: "gitops",
          title: "Argo CD sync",
          status: "Succeeded",
          revision: "abc123",
          timestamp: "2026-07-08T12:00:00Z",
        },
      ],
    };
    const html = renderDetail({
      app: healthyApp,
      history,
      onOpenSource: () => {},
    });

    expect(html).toContain('Latest change')
    expect(html).toContain('Argo CD sync')
    expect(html).toContain('Timeline')
    expect(html).toContain('View Argo CD application')
    expect(html).not.toContain('No application issues detected')
  })

  it('shows an authoritative deployment source without duplicating its action in history', () => {
    const sourceRef: AppSourceRef = { type: 'gitops', tool: 'flux', group: 'kustomize.toolkit.fluxcd.io', kind: 'Kustomization', namespace: 'flux-system', name: 'checkout' }
    const sourceApp: AppRow = { ...app, events: [], sourceRef }
    const history: AppHistory = {
      appKey: sourceApp.key,
      sourceRef,
      summary: { state: 'change', title: 'Flux reconciliation', timestamp: '2026-07-08T12:00:00Z' },
    }
    const html = renderDetail({ app: sourceApp, history, onOpenSource: () => {} })

    expect(html).toContain('Deployment source')
    expect(html).toContain('Flux Kustomization')
    expect(html).toContain('flux-system/checkout')
    expect(html.match(/View Flux Kustomization/g)).toHaveLength(1)
    expect(html).not.toContain('App key')
    expect(html).not.toContain('Confidence')
    expect(html).not.toContain('Source &amp; provenance')
  })

  it('separates healthy runtime from degraded delivery and rolls up the application status', () => {
    const sourceRef: AppSourceRef = { type: 'gitops', tool: 'argocd', group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'checkout' }
    const html = renderDetail({
      app: {
        ...app,
        health: 'degraded',
        runtimeHealth: 'healthy',
        sourceRef,
        sourceStatus: { sync: 'Synced', health: 'Degraded' },
      },
      onOpenSource: () => {},
    })

    expect(html).toContain('Degraded')
    expect(html).toContain('Runtime')
    expect(html).toContain('Healthy')
    expect(html).toContain('4/4 ready')
    expect(html).toContain('Delivery')
    expect(html.match(/Synced/g)).toHaveLength(2)
    expect((html.match(/Degraded/g) ?? []).length).toBeGreaterThanOrEqual(3)
  })

  it('warns when application workloads resolve to different deployment sources', () => {
    const html = renderDetail({ app: { ...app, sourceConflict: true } })

    expect(html).toContain('Deployment source')
    expect(html).toContain('Multiple deployment sources detected')
    expect(html).toContain('do not share one deployment manager')
  })

  it('distinguishes inferred application identity from declared identity', () => {
    const inferred = renderDetail({
      app: {
        ...app,
        identity: { key: 'checkout', env: 'prod', confidence: 'medium', evidence: 'name stem checkout + shared image repo', source: 'name-stem' },
      },
    })
    expect(inferred).toContain('Application identity')
    expect(inferred).toContain('Inferred application boundary')
    expect(inferred).toContain('a shared name + image')

    const declared = renderDetail({
      app: {
        ...app,
        identity: { key: 'checkout', env: 'prod', confidence: 'high', evidence: 'app.skyhook.io/app=checkout', source: 'explicit' },
      },
    })
    expect(declared).toContain('Identified by the app.skyhook.io/app annotation')
    expect(declared).not.toContain('Inferred application boundary')
  })

  it('uses tier provenance when a grouped app has no cross-app identity', () => {
    const html = renderDetail({ app: { ...app, tier: 5 } })

    expect(html).toContain('Application identity')
    expect(html).toContain('Grouped by Helm metadata')
    expect(html).not.toContain('Grouped from Kubernetes ownership')
  })

  it('does not present completed init containers as a long-running workload state', () => {
    const statefulApp: AppRow = {
      ...app,
      workloads: [
        { ...app.workloads[0], kind: 'StatefulSet', name: 'redis-master', reason: 'Completed' },
        { ...app.workloads[1], kind: 'StatefulSet', name: 'redis-replicas', reason: 'Completed' },
      ],
    }
    const jobApp: AppRow = {
      ...app,
      workloads: [
        { ...app.workloads[0], kind: 'Job', name: 'database-migration', workload_class: 'job', reason: 'Completed' },
        { ...app.workloads[1], kind: 'CronJob', name: 'database-migration-schedule', workload_class: 'job' },
      ],
    }

    expect(renderDetail({ app: statefulApp })).not.toMatch(/redis-master<\/button><div[^>]*>Completed/)
    expect(renderDetail({ app: jobApp })).toMatch(/database-migration<\/button><div[^>]*>Completed/)
  })

  it("does not duplicate current incidents in the Overview history preview", () => {
    const history: AppHistory = {
      appKey: app.key,
      summary: {
        state: "incident",
        title: "Current incident: BackOff on Deployment/checkout-api",
        detail: "Back-off restarting failed container",
      },
      incidents: [
        {
          severity: "warning",
          title: "BackOff on Deployment/checkout-api",
          object: "Deployment/checkout-api",
        },
      ],
    };
    const html = renderDetail({ history });

    expect(html).not.toContain("BackOff on checkout-api");
    expect(html).not.toContain(
      "Current incident: BackOff on Deployment/checkout-api",
    );
    expect(html).not.toContain("Latest change");
  });

  it('previews retained incidents in Overview when no current issue card exists', () => {
    const healthyApp: AppRow = { ...app, events: [] }
    const history: AppHistory = {
      appKey: healthyApp.key,
      summary: { state: 'incident', title: 'Current incident: FailedScheduling on Pod/checkout-api-abc', detail: '0/9 nodes are available' },
      incidents: [{ severity: 'warning', title: 'FailedScheduling on Pod/checkout-api-abc', object: 'Pod/checkout-api-abc' }],
    }
    const html = renderDetail({
      app: healthyApp,
      history,
    })

    expect(html).toContain('Latest incident')
    expect(html).toContain('Current incident: FailedScheduling on Pod/checkout-api-abc')
    expect(html).toContain('View timeline')
  })

  it('does not duplicate retained incidents when the host renders current issues', () => {
    const healthyApp: AppRow = { ...app, events: [] }
    const history: AppHistory = {
      appKey: healthyApp.key,
      summary: { state: 'incident', title: 'Current incident: FailedScheduling on Pod/checkout-api-abc' },
    }
    const html = renderDetail({
      app: healthyApp,
      history,
      renderOverviewIssues: () => <div>Operational Issues (1)</div>,
      hasOverviewIssues: true,
    })

    expect(html).toContain('Operational Issues (1)')
    expect(html).not.toContain('Latest incident')
    expect(html).not.toContain('Current incident: FailedScheduling on Pod/checkout-api-abc')
  })

  it('does not report idle zero-replica workloads as application issues', () => {
    const idleApp: AppRow = {
      ...app,
      health: "healthy",
      events: [],
      workloads: [
        {
          kind: "CronJob",
          namespace: "prod",
          name: "checkout-cleanup",
          workload_class: "job",
          health: "neutral",
          ready: 0,
          desired: 0,
          restarts: 0,
          version: "1.2.3",
        },
        {
          kind: "Job",
          namespace: "prod",
          name: "checkout-cleanup-123",
          workload_class: "job",
          health: "unknown",
          ready: 0,
          desired: 0,
          restarts: 0,
          version: "1.2.3",
        },
      ],
    };
    const html = renderDetail({ app: idleApp });

    expect(html).not.toContain('No application issues detected')
    expect(html).not.toContain('needs attention')
  })

  it("uses the resource namespace when linking a history item to a workload", () => {
    const ambiguousApp: AppRow = {
      ...app,
      workloads: [
        ...app.workloads,
        {
          kind: "Deployment",
          namespace: "canary",
          name: "checkout-api",
          workload_class: "service",
          health: "healthy",
          ready: 1,
          desired: 1,
          restarts: 0,
          version: "1.2.3",
        },
      ],
    };
    const html = renderDetail({
      app: ambiguousApp,
      selectedView: "history",
      onSelectView: () => {},
      selectedWorkloadKey: null,
      onSelectWorkload: () => {},
      historyItems: [{
        id: 'prod-change',
        category: 'change',
        title: 'Deployment updated',
        timestamp: '2026-07-13T09:00:00.000Z',
        resource: { kind: 'Deployment', namespace: 'prod', name: 'checkout-api' },
      }],
    });

    expect(html).toContain("Deployment");
    expect(html).toContain("prod");
    expect(html).toContain("checkout-api");
    expect(html).not.toContain("canary/checkout-api");
  });

  it("ranks a paused batch workload above its last success but below a blocked or failed run", () => {
    const row = (kind: string, name: string, latestRunPhase: string) => ({
      kind, name, namespace: "prod", workload_class: "job" as const, health: "neutral", ready: 0, desired: 0, restarts: 0,
      batch: { suspended: true, retainedRuns: 1, latestRunPhase },
    });
    const html = renderDetail({ app: { key: "batch", name: "batch", health: "neutral", workload_class: "job", workloads: [
      row("ScaledJob", "paused-worker", "Succeeded"),
      row("CronJob", "suspended-cron", "Succeeded"),
      row("ScaledJob", "blocked-worker", "Scheduling blocked"),
      row("CronJob", "failed-cron", "Failed"),
    ] } });
    const matrix = html.split("<tbody>")[1].split("<tr").slice(1);
    const status = (name: string) => matrix.find((tr) => tr.includes(name))?.match(/Paused|Suspended|Scheduling blocked|Failed|Succeeded/)?.[0];
    expect(status("paused-worker")).toBe("Paused");
    expect(status("suspended-cron")).toBe("Suspended");
    expect(status("blocked-worker")).toBe("Scheduling blocked");
    expect(status("failed-cron")).toBe("Failed");
  });

  it("shows batch activity and injected operational issues on the application overview", () => {
    const batchApp: AppRow = {
      key: "app:prod:batch",
      name: "batch",
      namespace: "prod",
      health: "unhealthy",
      workload_class: "job",
      workloads: [
        {
          kind: "CronJob",
          namespace: "prod",
          name: "nightly",
          workload_class: "job",
          health: "healthy",
          ready: 0,
          desired: 0,
          restarts: 0,
          batch: {
            schedule: "0 3 * * *",
            retainedRuns: 3,
            succeededRuns: 3,
            failedRuns: 0,
            activeRuns: 0,
            latestRunName: "nightly-29720340",
            latestRunPhase: "Succeeded",
            latestStartedAt: "2026-07-05T10:25:00Z",
            lastSuccessfulAt: "2026-07-05T10:29:00Z",
          },
        },
        {
          kind: "Job",
          namespace: "prod",
          name: "ad-hoc-import",
          workload_class: "job",
          health: "unhealthy",
          ready: 0,
          desired: 1,
          restarts: 0,
          batch: {
            retainedRuns: 1,
            succeededRuns: 0,
            failedRuns: 1,
            activeRuns: 0,
            latestRunName: "ad-hoc-import",
            latestRunPhase: "Failed",
            latestStartedAt: "2026-07-05T09:25:00Z",
            message: "Job has reached the specified backoff limit",
          },
        },
      ],
    };
    const html = renderDetail({
      app: batchApp,
      renderOverviewIssues: () => <div>Operational Issues (1)</div>,
    });

    expect(html).toMatch(/text-sm font-semibold">Failed</);
    const hostStatus = renderDetail({ app: batchApp, status: { health: "unhealthy" } });
    expect(hostStatus).toMatch(/text-sm font-semibold">Unhealthy</);
    expect(html).toContain("Application views");
    expect(html).toContain("Operational Issues (1)");
    expect(html).not.toContain("Batch activity");
    const workloadsPanel = html.indexOf(">Workloads</h2>");
    expect(workloadsPanel).toBeGreaterThanOrEqual(0);
    expect(html).toContain("Batch resources");
    expect(html).toContain("Active runs");
    expect(html).toContain("Retained runs");
    expect(html).toContain("1 CronJob / 1 Job");
    expect(html).toContain("3 succeeded / 1 failed");
    expect(html).toContain("nightly-29720340");
    expect(html).toContain("ad-hoc-import");
    expect(html).not.toContain("ad-hoc-import is down");
    expect(html).not.toContain("Runtime for");
    expect(html).toContain('2xl:grid-cols-4');
  });

  it("uses the delivery verdict in a successful batch application header", () => {
    const batchApp: AppRow = {
      key: "app:prod:batch",
      name: "batch",
      namespace: "prod",
      health: "unhealthy",
      runtimeHealth: "unhealthy",
      workload_class: "job",
      sourceStatus: { sync: "Synced", health: "Degraded" },
      workloads: [
        {
          kind: "CronJob",
          namespace: "prod",
          name: "nightly",
          workload_class: "job",
          health: "unhealthy",
          ready: 0,
          desired: 0,
          restarts: 0,
          batch: {
            retainedRuns: 2,
            succeededRuns: 1,
            failedRuns: 1,
            activeRuns: 0,
            latestRunPhase: "Succeeded",
          },
        },
      ],
    };
    const html = renderDetail({ app: batchApp });

    expect(html).toMatch(/text-sm font-semibold">Degraded<\/span>/);
    expect(html).toContain("Succeeded");
  });

  describe("application navigation", () => {
    const renderDeploys = () => <p>Environment deliveries</p>;

    it("keeps a plain app on Overview with a Timeline and workload-level revision access", () => {
      const html = renderDetail({ renderWorkloadRevisions: (workload) => <button>Revisions for {workload.name}</button> });
      expect(html).toContain(">Timeline<");
      expect(html).toContain("Revisions for ");
      expect(html).not.toContain(">Deploys<");
      expect(renderDetail({ selectedView: "deploys", onSelectView: () => {} })).toContain("Workloads");
    });

    it("lets the host supply exactly one inspectable delivery destination", () => {
      const html = renderDetail({ selectedView: "deploys", onSelectView: () => {}, renderDeploys });
      expect(html.match(/>Deploys</g)).toHaveLength(1);
      expect(html).toContain("Environment deliveries");
    });

    it("keeps whole-app deliveries out of individual child workloads", () => {
      const ids: string[] = [];
      renderDetail({ selectedWorkloadKey: workloadKey(app.workloads[0]), renderDeploys,
        renderWorkload: (_, context) => { ids.push(...(context.extraTabs ?? []).map(tab => tab.id)); return null; },
      });
      expect(ids).toEqual([]);
    });

    it("uses the same delivery slot for a single workload without adding an app tab bar", () => {
      const ids: string[] = [];
      renderDetail({
        app: { ...app, workloads: [app.workloads[0]] }, renderDeploys,
        renderWorkload: (_, context) => { ids.push(...(context.extraTabs ?? []).map(t => t.id)); return null; },
      });
      expect(ids).toEqual(["deploys"]);
    });
  });
});
