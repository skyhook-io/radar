// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import {
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  type SveltosRef,
  type SveltosProfileDetail,
  type SveltosTargetDetail,
} from './sveltos-display'
import type { SveltosProfileDetailHost } from './sveltos-host-adapter'
import { SveltosProfileDetailView } from './SveltosProfileDetailView'

vi.mock('../ui/CodeViewer', () => ({
  CodeViewer: ({ code }: { code: string }) => <pre data-testid="code-viewer">{code}</pre>,
}))

const spokeA: SveltosRef = {
  group: SVELTOS_CLUSTER_GROUP,
  kind: 'SveltosCluster',
  namespace: 'fleet',
  name: 'spoke-a',
}

const spokeB: SveltosRef = {
  group: SVELTOS_CLUSTER_GROUP,
  kind: 'SveltosCluster',
  namespace: 'fleet',
  name: 'spoke-b',
}

function makeProfileDetail(overrides: Partial<SveltosProfileDetail> = {}): SveltosProfileDetail {
  const targets: SveltosTargetDetail[] = [
    {
      ref: spokeA,
      state: 'failed',
      reason: 'Helm upgrade failed',
      summaryRef: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterSummary', namespace: 'fleet', name: 'podinfo-spoke-a' },
      features: [{ featureID: 'Helm', status: 'Failed', failing: true, failureMessage: 'Helm upgrade failed' }],
      hasDrift: true,
    },
    {
      ref: spokeB,
      state: 'delivered',
      summaryRef: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterSummary', namespace: 'fleet', name: 'podinfo-spoke-b' },
      features: [{ featureID: 'Helm', status: 'Provisioned' }],
    },
  ]
  return {
    context: 'mgmt-us',
    kind: 'ClusterProfile',
    namespace: '',
    name: 'podinfo',
    uid: 'cp-pod-1',
    syncMode: 'ContinuousWithDriftDetection',
    paused: false,
    pauseAnnotationPresent: false,
    pauseState: 'active',
    maxUpdate: '1',
    tier: 100,
    dependsOn: ['platform-base'],
    source: {  label: '1 Helm chart · 1 ConfigMap/Secret' },
    delivery: {
      scope: 'all',
      bucket: 'failed',
      state: 'failed',
      urgency: 'critical',
      badgeLabel: 'Failed',
      badgeSeverity: 'error',
      breakdown: '1/2 delivered · 1 failed',
      certainty: 'exact',
      counts: { total: 2, delivered: 1, failed: 1, waiting: 1 },
      driftTargets: 1,
      warnings: ['rollout_halted'],
      rolloutHaltedBy: [spokeA],
    },
    stateCounts: {  delivered: 1, failed: 1, waiting: 1 },
    specSummary: {
      policyRefs: { items: [{ kind: 'ConfigMap', namespace: 'ops', name: 'podinfo-cfg' }], total: 1 },
    },
    targets: { items: targets, total: 2,   },
    cleanup: { items: [], total: 0 },
    removalPreviews: { items: [], total: 0 },
    coverage: {},
    ...overrides,
  }
}

function makeHost(overrides: Partial<SveltosProfileDetailHost> = {}): SveltosProfileDetailHost {
  return {
    backHref: '/gitops',
    onNavigateBack: vi.fn(),
    resolveResourceLink: vi.fn((resource) => ({
      href: `/resources/${resource.ref.kind}/${resource.ref.namespace ?? '_'}/${resource.ref.name}`,
      onClick: vi.fn(),
    })),
    resolveChartLink: vi.fn((chart) => ({
      href: `/helm/${chart.storageNamespace}/${chart.releaseName}`,
      onClick: vi.fn(),
    })),
    resolveDetailLink: vi.fn((target) => ({
      href: `/host/detail/${target.kind}/${target.namespace ?? '_'}/${target.name}${target.target ? `?target=${target.target}` : ''}`,
      onClick: vi.fn((e) => e.preventDefault()),
    })),
    onNavigateDetail: vi.fn(),
    onOpenResource: vi.fn(),
    onOpenOwner: vi.fn(),
    loadRawYaml: vi.fn(() => ({ data: { kind: 'ClusterProfile', metadata: { name: 'podinfo' }, spec: { syncMode: 'Continuous' } } })),
    useTargetEvidence: vi.fn(() => ({})),
    usePlanOverview: vi.fn(() => ({})),
    useProfileCandidates: vi.fn(() => ({ candidates: [spokeB], total: 1, support: 'supported' as const })),
    useExplainTarget: vi.fn(() => ({
      support: 'supported' as const,
      explanation: {
        ref: spokeB,
        verdict: 'noMatch' as const,
        recorded: 'noMatch' as const,
        reason: 'Label env=prod did not match',
        checks: { items: [], total: 0 },
      },
    })),
    ...overrides,
  }
}

describe('SveltosProfileDetailView', () => {
  it.each([
    {
      spec: { clusterSelector: { matchLabels: { items: [{ key: "env", value: 'demo' }], total: 1 } }, clusterRefs: { items: [spokeA], total: 1 }, setRefs: { items: ['edge'], total: 1 } },
      truncated: undefined,
      targets: 'env=demo · 1 cluster ref · Set: edge',
    },
    {
      spec: {},
      truncated: ['specSummary.clusterSelector.matchLabels'],
      targets: 'List shortened',
    },
  ])('shows $targets before the chart and version in the header', ({ spec, truncated, targets }) => {
    const detail = makeProfileDetail({
      source: { label: 'https://charts.example', chartName: 'podinfo', chartVersion: '6.7.0' },
      specSummary: spec,
      envelopeTruncated: truncated,
    })
    const page = document.createElement('div')
    page.innerHTML = renderToStaticMarkup(
      <SveltosProfileDetailView
        kind="clusterprofiles"
        namespace=""
        name="podinfo"
        detail={detail}
        targets={detail.targets!.items}
        limit={50}
        query=""
        onQueryChange={() => {}}
        onStateFilterChange={() => {}}
        onSelectTarget={() => {}}
        host={makeHost()}
      />,
    )
    const header = page.querySelector('header')?.textContent
    expect(header).toContain(`Targets:${targets}Deploys:podinfo 6.7.0`)
    expect(header).not.toContain('https://charts.example')
  })

  it('shows a single header badge when delivery and reconciliation both say Paused', () => {
    const base = makeProfileDetail()
    const detail = makeProfileDetail({
      paused: true,
      pauseState: 'paused',
      reconciliationLabel: 'Paused',
      delivery: { ...base.delivery!, bucket: 'paused', state: 'paused', badgeLabel: 'Paused' },
    })
    const page = document.createElement('div')
    page.innerHTML = renderToStaticMarkup(
      <SveltosProfileDetailView
        kind="clusterprofiles"
        namespace=""
        name="podinfo"
        detail={detail}
        targets={detail.targets!.items}
        limit={50}
        query=""
        onQueryChange={() => {}}
        onStateFilterChange={() => {}}
        onSelectTarget={() => {}}
        host={makeHost()}
      />,
    )
    expect(page.querySelector('header')?.innerHTML.match(/>Paused</g)).toHaveLength(1)
  })

  it('renders header, contextChip, sensitiveClassName, resolveTargetMeta, resolveChartLink, banners, glance strip, and lazy target evidence on expand', async () => {
    const detail = makeProfileDetail()
    const onSelectTarget = vi.fn()
    const onStateFilterChange = vi.fn()
    const evidenceCalls: Array<{ name: string; isOpen: boolean; enabled: boolean }> = []
    const loadRawYaml = vi.fn((enabled: boolean) => ({
      data: enabled ? { kind: 'ClusterProfile', metadata: { name: 'podinfo' }, spec: { syncMode: 'Continuous' } } : undefined,
    }))
    const profileHost = makeHost({
      contextChip: <span data-testid="ctx-chip">Management cluster mgmt-us</span>,
      sensitiveClassName: 'ph-no-capture',
      pauseAction: {
        renderControl: () => <button type="button">Pause</button>,
      },
      resolveTargetMeta: (ref) => ({
        renderName: () => <a href={`/c/spoke/${ref.name}`}>{ref.namespace}/{ref.name}</a>,
        renderDetails: () => <span data-testid={`meta-details-${ref.name}`}>Hub match verified</span>,
        renderWorkloadHealth: () => <div data-testid={`meta-health-${ref.name}`}>Workload health: Degraded</div>,
      }),
      loadRawYaml,
      useTargetEvidence: (_profile, target, opts) => {
        evidenceCalls.push({ name: target.name, isOpen: opts.isOpen, enabled: opts.enabled })
        return {
          target: {
            ...detail.targets!.items[0],
            applied: {
              appliedState: 'recorded',
              resources: { items: [{ ref: { group: 'apps', kind: 'Deployment', namespace: 'edge', name: 'podinfo' },     deploymentType: 'Remote' }], total: 1 },
              charts: { items: [{ storageNamespace: 'edge',  releaseName: 'podinfo', chartVersion: '6.7.0' }], total: 1 },
            },
          },
        }
      },
    })

    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)

    try {
      await act(async () => {
        root.render(
          <SveltosProfileDetailView
            kind="clusterprofiles"
            namespace=""
            name="podinfo"
            detail={detail}
            targets={detail.targets!.items}
            limit={50}
            query=""
            onQueryChange={() => {}}
            onStateFilterChange={onStateFilterChange}
            onSelectTarget={onSelectTarget}
            host={profileHost}
          />,
        )
      })

      // Header + contextChip + badges + persistent Rollout halted banner with waiting count.
      expect(host.querySelector('[data-testid="ctx-chip"]')?.textContent).toBe('Management cluster mgmt-us')
      expect(host.textContent).toContain('Rollout halted')
      expect(host.textContent).toContain('1 cluster is waiting for a rollout slot.')
      expect(host.textContent).toContain('1 drifted')
      expect(host.textContent).toContain('1/2 delivered · 1 failed')
      expect(host.querySelector('a[href="/c/spoke/spoke-a"]')).not.toBeNull()

      // Rows start collapsed without implicit evidence reads; expanding fetches lazily.
      expect(evidenceCalls).toHaveLength(0)
      const openToggle = host.querySelector<HTMLButtonElement>('button[aria-label="Show details for fleet/spoke-a"]')!
      await act(async () => {
        openToggle.click()
      })
      expect(evidenceCalls.find(c => c.name === 'spoke-a')?.isOpen).toBe(true)
      expect(host.querySelector('[data-testid="meta-details-spoke-a"]')?.textContent).toBe('Hub match verified')
      expect(host.querySelector('[data-testid="meta-health-spoke-a"]')?.textContent).toBe('Workload health: Degraded')
      const appliedBtn = [...host.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent?.includes('Applied (recorded by Sveltos)'))!
      await act(async () => {
        appliedBtn.click()
      })
      expect(host.querySelector('a[href="/resources/Deployment/edge/podinfo"]')).not.toBeNull()
      expect(host.querySelector('a[href="/helm/edge/podinfo"]')).not.toBeNull()

      // Closing the row flips isOpen to false.
      const closeToggle = host.querySelector<HTMLButtonElement>('button[aria-label="Hide details for fleet/spoke-a"]')!
      await act(async () => {
        closeToggle.click()
      })
      expect(evidenceCalls.filter(c => c.name === 'spoke-a').at(-1)).toEqual({
        name: 'spoke-a',
        isOpen: false,
        enabled: false,
      })

      // Raw YAML is lazy: disabled on Clusters tab, enabled once YAML tab is opened.
      expect(loadRawYaml).toHaveBeenLastCalledWith(false)
      const yamlTab = [...host.querySelectorAll<HTMLButtonElement>('button[role="tab"]')].find(b => b.textContent?.includes('YAML'))!
      await act(async () => {
        yamlTab.click()
      })
      expect(loadRawYaml).toHaveBeenLastCalledWith(true)
      expect(host.querySelector('.ph-no-capture [data-testid="code-viewer"]')?.textContent).toContain('ClusterProfile')
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })

  it('defaults DryRun profiles to the Plan tab and renders compact grouped plan summaries + Explain targeting', async () => {
    const dryDetail = makeProfileDetail({
      syncMode: 'DryRun',
      delivery: {
        scope: 'all',
        bucket: 'warning',
        state: 'wouldConflict',
        urgency: 'warning',
        badgeLabel: 'Would conflict',
        badgeSeverity: 'warning',
        breakdown: 'Dry run · 1 would conflict',
        certainty: 'exact',
        counts: { total: 1, wouldConflict: 1 },
      },
      stateCounts: {  wouldConflict: 1 },
    })
    const onSelectTarget = vi.fn()
    const profileHost = makeHost({
      usePlanOverview: enabled => ({
        support: 'supported',
        groups: enabled
          ? [{
              groupingBasis: 'action_outline',
              state: 'reported',
              previewState: 'wouldConflict',
              summary: '1 conflict',
              entries: { items: [{ source: 'resources', action: 'Conflict', ref: { group: '', kind: 'ConfigMap', namespace: 'ops', name: 'guardrails' } }], total: 1 },
              targets: { items: [spokeA], total: 1 },
            }]
          : undefined,
      }),
    })

    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)

    try {
      await act(async () => {
        root.render(
          <SveltosProfileDetailView
            kind="clusterprofiles"
            namespace=""
            name="guardrails-next"
            detail={dryDetail}
            targets={[dryDetail.targets!.items[0]]}
            limit={50}
            query=""
            onQueryChange={() => {}}
            onStateFilterChange={() => {}}
            onSelectTarget={onSelectTarget}
            host={profileHost}
          />,
        )
      })

      expect(host.textContent).toContain('Per-cluster plans')
      expect(host.textContent).toContain('1 conflict reported on 1 cluster')
      expect(host.textContent).toContain('Grouped by action outline')
      expect(host.textContent).toContain('ops/guardrails')
      const clusterBtn = [...host.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent === 'fleet/spoke-a')!
      expect(clusterBtn).not.toBeUndefined()
      await act(async () => {
        clusterBtn.click()
      })
      expect(onSelectTarget).toHaveBeenCalledWith(spokeA)

      // Open Explain targeting panel and pick a cluster via host.useProfileCandidates.
      const explainBtn = [...host.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent?.includes('Explain targeting'))!
      await act(async () => {
        explainBtn.click()
      })
      const select = host.querySelector<HTMLSelectElement>('select[aria-label="Cluster to explain"]')!
      expect(select).not.toBeNull()
      expect(select.textContent).toContain('fleet/spoke-b')
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })

  it('preserves lower-bound certainty on matching total, tab count, and failure chip even when every visible target failed, and reuses rollup header badge', async () => {
    const lowerBoundDetail = makeProfileDetail({
      delivery: {
        scope: 'all',
        bucket: 'failed',
        state: 'failed',
        urgency: 'critical',
        badgeLabel: 'Delivery failed',
        badgeSeverity: 'error',
        breakdown: '≥1 failed (partial coverage)',
        certainty: 'lowerBound',
        counts: { total: 1, failed: 1 },
      },
      stateCounts: {  failed: 1, },
      targets: {
        items: [makeProfileDetail().targets!.items[0]],
        total: 1,
      },
    })

    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)

    try {
      await act(async () => {
        root.render(
          <SveltosProfileDetailView
            kind="clusterprofiles"
            namespace=""
            name="podinfo"
            detail={lowerBoundDetail}
            targets={lowerBoundDetail.targets!.items}
            limit={50}
            query=""
            onQueryChange={() => {}}
            onStateFilterChange={() => {}}
            host={makeHost()}
          />,
        )
      })

      // Header badge reuses Go rollup badgeLabel directly.
      const headerBadges = [...host.querySelectorAll('header .badge-sm')].map(el => el.textContent)
      expect(headerBadges).toContain('Delivery failed')

      // Tab count carries lower-bound prefix.
      const clustersTab = [...host.querySelectorAll('button[role="tab"]')].find(b => b.textContent?.includes('Clusters'))!
      expect(clustersTab.textContent).toContain('≥1')

      // Matching total, attention total, and failure chip ALL preserve ≥ even though count === total === 1.
      expect(host.textContent).toContain('≥1 matching cluster · partial coverage')
      expect(host.textContent).toContain('≥1 cluster')
      expect(host.textContent).toContain('≥1 failed')
      expect(host.textContent).not.toMatch(/(?:^|[^≥])1 matching cluster/)
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })
})
