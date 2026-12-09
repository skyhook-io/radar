// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'
import {
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  type SveltosClusterRef,
  type SveltosProfileDetail,
  type SveltosTargetDetail,
} from './sveltos-display'
import type { SveltosHostAdapter } from './sveltos-host-adapter'
import { SveltosProfileDetailView } from './SveltosProfileDetailView'

vi.mock('../ui/CodeViewer', () => ({
  CodeViewer: ({ code }: { code: string }) => <pre data-testid="code-viewer">{code}</pre>,
}))

const spokeA: SveltosClusterRef = {
  group: SVELTOS_CLUSTER_GROUP,
  kind: 'SveltosCluster',
  namespace: 'fleet',
  name: 'spoke-a',
}

const spokeB: SveltosClusterRef = {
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
    source: { referencedCount: 2, label: '1 Helm chart · 1 ConfigMap/Secret' },
    delivery: {
      scope: 'all',
      bucket: 'failed',
      state: 'failed',
      urgency: 'critical',
      badgeLabel: 'Failed',
      badgeSeverity: 'error',
      breakdown: '1/2 delivered · 1 failed',
      certainty: 'exact',
      coverageStatus: 'complete',
      counts: { total: 2, delivered: 1, failed: 1, waiting: 1 },
      driftTargets: 1,
      rolloutHalted: true,
      rolloutHaltedBy: [spokeA],
    },
    stateCounts: { total: 2, delivered: 1, failed: 1, waiting: 1 },
    specSummary: {
      policyRefs: [{ kind: 'ConfigMap', namespace: 'ops', name: 'podinfo-cfg' }],
    },
    targets: { items: targets, total: 2, limit: 50, hasMore: false, pageReset: false },
    cleanup: [],
    coverage: {},
    ...overrides,
  }
}

function makeAdapter(overrides: Partial<SveltosHostAdapter> = {}): SveltosHostAdapter {
  return {
    backHref: '/gitops',
    onNavigateBack: vi.fn(),
    resolveResourceLink: vi.fn((resource) => ({
      href: `/resources/${resource.kind}/${resource.namespace ?? '_'}/${resource.name}`,
      onClick: vi.fn(),
    })),
    resolveChartLink: vi.fn((chart) => ({
      href: `/helm/${chart.releaseNamespace}/${chart.releaseName}`,
      onClick: vi.fn(),
    })),
    resolveDetailLink: vi.fn((target) => ({
      href: `/host/detail/${target.kind}/${target.namespace ?? '_'}/${target.name}${target.target ? `?target=${target.target}` : ''}`,
      onClick: vi.fn((e) => e.preventDefault()),
    })),
    onOpenResource: vi.fn(),
    onOpenOwner: vi.fn(),
    loadRawYaml: vi.fn(() => ({ data: { kind: 'ClusterProfile', metadata: { name: 'podinfo' }, spec: { syncMode: 'Continuous' } } })),
    targetingAdapter: {
      useProfileCandidates: vi.fn(() => ({ candidates: [spokeB], total: 1, support: 'supported' as const })),
      useExplainTarget: vi.fn(() => ({
        support: 'supported' as const,
        explanation: {
          ref: spokeB,
          verdict: 'no-match' as const,
          recorded: 'no-match' as const,
          reason: 'Label env=prod did not match',
          checks: [],
        },
      })),
    },
    ...overrides,
  }
}

describe('SveltosProfileDetailView', () => {
  it('renders header, contextChip, banners, glance strip, target evidence with isOpen, and host links via SveltosHostAdapter', async () => {
    const detail = makeProfileDetail()
    const onSelectTarget = vi.fn()
    const onStateFilterChange = vi.fn()
    const evidenceCalls: Array<{ name: string; isOpen: boolean; enabled: boolean }> = []
    const loadRawYaml = vi.fn((enabled: boolean) => ({
      data: enabled ? { kind: 'ClusterProfile', metadata: { name: 'podinfo' }, spec: { syncMode: 'Continuous' } } : undefined,
    }))
    const adapter = makeAdapter({
      contextChip: <span data-testid="ctx-chip">Management cluster mgmt-us</span>,
      targetListHeaderExtra: <div data-testid="wh-legend">Workload health legend</div>,
      pauseAction: {
        renderControl: () => <button type="button">Pause</button>,
      },
      resolveTargetMeta: (ref) => ({
        renderDetails: () => <span>Matched to Hub cluster {ref.name}</span>,
        renderWorkloadHealth: () => <div data-testid={`wh-${ref.name}`}>Degraded · ImagePullBackOff</div>,
      }),
      loadRawYaml,
      useTargetEvidence: (_profile, target, opts) => {
        evidenceCalls.push({ name: target.name, isOpen: opts.isOpen, enabled: opts.enabled })
        return {
          target: {
            ...detail.targets.items[0],
            applied: {
              state: 'recorded',
              resources: [{ group: 'apps', kind: 'Deployment', namespace: 'edge', name: 'podinfo', deploymentType: 'Remote' }],
              charts: [{ releaseNamespace: 'edge', releaseName: 'podinfo', chartVersion: '6.7.0' }],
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
            targets={detail.targets.items}
            limit={50}
            query=""
            onQueryChange={() => {}}
            onStateFilterChange={onStateFilterChange}
            onSelectTarget={onSelectTarget}
            adapter={adapter}
          />,
        )
      })

      // Header + contextChip + badges + persistent Rollout halted banner with waiting count.
      expect(host.querySelector('[data-testid="ctx-chip"]')?.textContent).toBe('Management cluster mgmt-us')
      expect(host.textContent).toContain('Rollout halted')
      expect(host.textContent).toContain('1 cluster is waiting for a rollout slot.')
      expect(host.textContent).toContain('1 drifted')
      expect(host.textContent).toContain('1/2 delivered · 1 failed')
      expect(host.querySelector('[data-testid="wh-legend"]')).not.toBeNull()

      // Failed row starts open; useTargetEvidence receives isOpen: true and renders workload health + host links.
      expect(evidenceCalls.find(c => c.name === 'spoke-a')?.isOpen).toBe(true)
      expect(host.querySelector('[data-testid="wh-spoke-a"]')?.textContent).toContain('ImagePullBackOff')
      const appliedBtn = [...host.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent?.includes('Applied (recorded by Sveltos)'))!
      await act(async () => {
        appliedBtn.click()
      })
      expect(host.querySelector('a[href="/resources/Deployment/edge/podinfo"]')).not.toBeNull()
      expect(host.querySelector('a[href="/helm/edge/podinfo"]')).not.toBeNull()

      // Closing the row flips isOpen to false without any MutationObserver.
      const toggle = host.querySelector<HTMLButtonElement>('button[aria-label="Hide details for fleet/spoke-a"]')!
      await act(async () => {
        toggle.click()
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
      expect(host.querySelector('[data-testid="code-viewer"]')?.textContent).toContain('ClusterProfile')
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })

  it('defaults DryRun profiles to the Plan tab and renders grouped plans + Explain targeting via adapter', async () => {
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
        coverageStatus: 'complete',
        counts: { total: 1, wouldConflict: 1 },
      },
      stateCounts: { total: 1, wouldConflict: 1 },
    })
    const adapter = makeAdapter({
      usePlanOverview: enabled => ({
        support: 'supported',
        groups: enabled
          ? [{
              hash: 'h1',
              previewState: 'wouldConflict',
              summary: '1 conflict',
              targets: [spokeA],
              plan: {
                state: 'reported',
                detail: 'full',
                previewState: 'wouldConflict',
                actionCounts: { create: 0, update: 0, delete: 0, conflict: 1, noAction: 0, error: 0, other: 0 },
                entries: [{
                  source: 'resources',
                  category: 'resource',
                  action: 'Conflict',
                  ref: { group: '', kind: 'ServiceAccount', namespace: 'ops', name: 'guardrails' },
                  note: 'Already owned',
                }],
                entriesTotal: 1,
              },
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
            targets={[dryDetail.targets.items[0]]}
            limit={50}
            query=""
            onQueryChange={() => {}}
            onStateFilterChange={() => {}}
            adapter={adapter}
          />,
        )
      })

      expect(host.textContent).toContain('Per-cluster plans')
      expect(host.textContent).toContain('guardrails')

      // Open Explain targeting panel and pick a cluster via targetingAdapter.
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
        coverageStatus: 'partial',
        counts: { total: 1, failed: 1 },
      },
      stateCounts: { total: 1, failed: 1, attention: 1 },
      targets: {
        items: [makeProfileDetail().targets.items[0]],
        total: 1,
        limit: 50,
        hasMore: false,
        pageReset: false,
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
            targets={lowerBoundDetail.targets.items}
            limit={50}
            query=""
            onQueryChange={() => {}}
            onStateFilterChange={() => {}}
            adapter={makeAdapter()}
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
