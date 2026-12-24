// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import {
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
} from './sveltos-display'
import type { SveltosRef, SveltosProfileDetail, SveltosTargetDetail } from '../../types/sveltos'
import type { SveltosProfileDetailHost } from './sveltos-host-adapter'
import { SveltosEmptyAppliedProfilesLine, SveltosPlanEntryRow } from './SveltosTargetEvidence'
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
    generation: 1,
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
      badgeLabel: 'Failed',
      badgeSeverity: 'error',
      breakdown: '1/2 delivered · 1 failed',
      certainty: 'exact',
      counts: { total: 2, delivered: 1, failed: 1, waiting: 1 },
      driftTargets: 1,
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
    onNavigateBack: vi.fn(),
    resolveResourceLink: vi.fn((resource) => ({
      href: `/resources/${resource.ref.kind}/${resource.ref.namespace ?? '_'}/${resource.ref.name}`,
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
    useRawYaml: vi.fn(() => ({ data: { kind: 'ClusterProfile', metadata: { name: 'podinfo' }, spec: { syncMode: 'Continuous' } } })),
    useTargetEvidence: vi.fn(() => ({})),
    usePlanOverview: vi.fn(() => ({})),
    useProfileCandidates: vi.fn(() => ({ data: { items: [spokeB], total: 1, coverage: {} } })),
    useExplainTarget: vi.fn(() => ({
      explanation: {
        ref: spokeB,
        verdict: 'no_match' as const,
        recorded: 'no_match' as const,
        reason: 'Label env=prod did not match',
        checks: { items: [], total: 0 },
      },
    })),
    ...overrides,
  }
}

describe('SveltosProfileDetailView', () => {
  it('keeps the resource drawer available when the delivery response is too large', () => {
    const props = {
      kind: 'clusterprofiles', namespace: '', name: 'podinfo', targets: [], limit: 10,
      query: '', onQueryChange: vi.fn(), onStateFilterChange: vi.fn(), host: makeHost(),
    }
    const html = renderToStaticMarkup(<SveltosProfileDetailView {...props} tooLarge />)
    expect(html).toContain('Profile detail too large to show')
    expect(html).toContain('Open resource')

    const missing = renderToStaticMarkup(<SveltosProfileDetailView {...props} readErrorTitle="Profile not found" />)
    expect(missing).toContain('Profile not found')
    expect(missing).not.toContain('Open resource')
  })

  it('uses the same warning tone as cluster detail for a missing profile', () => {
    const page = document.createElement('div')
    page.innerHTML = renderToStaticMarkup(
      <SveltosProfileDetailView
        kind="clusterprofiles"
        namespace=""
        name="podinfo"
        error="Sveltos profile podinfo wasn’t found."
        targets={[]}
        limit={50}
        query=""
        onQueryChange={() => {}}
        onStateFilterChange={() => {}}
        onSelectTarget={() => {}}
        host={makeHost()}
      />,
    )
    expect(page.querySelector('.bg-amber-50')?.textContent).toContain('Sveltos profile podinfo wasn’t found.')
    expect(page.textContent).not.toContain('Open resource')
  })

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
    const header = page.querySelector('h1')?.closest('.border-b')?.textContent
    expect(header).toContain(`Targets:${targets}Deploys:podinfo 6.7.0`)
    expect(header).not.toContain('https://charts.example')
  })

  it('retains a partial profile with a timed refresh notice and qualifies its empty targets', () => {
    const detail = makeProfileDetail()
    detail.delivery = {
      ...detail.delivery!,
      certainty: 'lower_bound',
      bucket: 'unknown',
      state: 'unknown',
      badgeLabel: 'Unknown',
      breakdown: 'Delivery unknown',
      counts: { total: 0 },
    }
    detail.targets = { items: [], total: 0 }
    const html = renderToStaticMarkup(
      <SveltosProfileDetailView
        kind="clusterprofiles" namespace="" name={detail.name}
        detail={detail} targets={[]} limit={50} query=""
        onQueryChange={() => {}} onStateFilterChange={() => {}}
        refreshError={{ message: 'offline', lastUpdatedAt: Date.now() - 60_000, onRetry: () => {} }}
        host={makeHost()}
      />,
    )
    expect(html).toContain('Could not refresh. offline')
    expect(html).toContain('Last updated')
    expect(html).toContain('Retry')
    expect(html).toContain('No targets visible in this scope')
    expect(html).not.toMatch(/No matching clusters|No cluster matches this profile/)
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
    expect(page.querySelector('h1')?.closest('.border-b')?.innerHTML.match(/>Paused</g)).toHaveLength(1)
  })

  it('renders header, contextChip, sensitiveClassName, resolveTargetMeta, resolveChartLink, banners, glance strip, and lazy target evidence on expand', async () => {
    const detail = makeProfileDetail()
    detail.targets!.items[1] = { ...detail.targets!.items[1], state: 'waiting' }
    detail.specSummary.helmCharts = { items: [{ chartName: 'podinfo', chartVersion: '6.7.0' }], total: 1 }
    const onSelectTarget = vi.fn()
    const onStateFilterChange = vi.fn()
    const evidenceCalls: Array<{ name: string; isOpen: boolean; enabled: boolean }> = []
    const useRawYaml = vi.fn((enabled: boolean) => ({
      data: enabled ? { kind: 'ClusterProfile', metadata: { name: 'podinfo' }, spec: { syncMode: 'Continuous' } } : undefined,
      error: enabled ? 'YAML read failed' : undefined,
      onRetry: vi.fn(),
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
      useRawYaml,
      useTargetEvidence: (_profile, target, opts) => {
        evidenceCalls.push({ name: target.name, isOpen: opts.isOpen, enabled: opts.enabled })
        return {
          error: 'applied objects read failed',
          onRetry: vi.fn(),
          target: {
            ...detail.targets!.items[0],
            applied: {
              appliedState: 'recorded',
              resources: { items: [{ ref: { group: 'apps', kind: 'Deployment', namespace: 'edge', name: 'podinfo' },     deploymentType: 'Remote' }], total: 1 },
              charts: { items: [{ releaseNamespace: 'edge',  releaseName: 'podinfo', chartVersion: '6.7.0' }], total: 1 },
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

      // Header + contextChip + badges + persistent Rollout delayed banner with waiting count.
      expect(host.querySelector('[data-testid="ctx-chip"]')?.textContent).toBe('Management cluster mgmt-us')
      expect(host.textContent).toContain('Rollout delayed')
      expect(host.textContent).toContain('1 cluster is waiting for a rollout slot.')
      expect(host.textContent).toContain('Max update: 1.')
      const blocker = [...host.querySelectorAll('button')].find(button => button.textContent === 'Open blocking cluster')!
      expect(blocker.closest('.line-clamp-2')).toBeNull()
      await act(async () => blocker.click())
      expect(onSelectTarget).toHaveBeenCalledWith(spokeA)
      expect(host.textContent).toContain('1 drifted')
      expect(host.textContent).toContain('1 of 2 delivered')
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
      expect(host.textContent).toContain('Could not refresh. applied objects read failed')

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

      await act(async () => openToggle.click())
      const reviewChart = [...host.querySelectorAll('button')].find(button => button.textContent === 'Review Helm chart versions in Config')!
      await act(async () => reviewChart.click())
      expect(host.querySelector('[role=tab][aria-selected=true]')?.textContent).toBe('Config')
      expect(document.activeElement?.textContent).toContain('Helm charts')

      // Raw YAML is lazy: disabled on Config until requested, enabled once YAML tab is opened.
      expect(useRawYaml).toHaveBeenLastCalledWith(false)
      const rawSpec = [...host.querySelectorAll('button')].find(button => button.textContent === 'Raw spec YAML')!
      rawSpec.focus()
      await act(async () => rawSpec.click())
      expect(document.activeElement).toBe(rawSpec)
      await act(async () => rawSpec.click())
      const yamlTab = [...host.querySelectorAll<HTMLButtonElement>('button[role="tab"]')].find(b => b.textContent?.includes('YAML'))!
      await act(async () => {
        yamlTab.click()
      })
      expect(useRawYaml).toHaveBeenLastCalledWith(true)
      expect(host.querySelector('.ph-no-capture [data-testid="code-viewer"]')?.textContent).toContain('ClusterProfile')
      expect(host.textContent).toContain('Could not refresh. YAML read failed')
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })

  it.each([true, false])('shows the registration link only with readable targeting evidence (readable=%s)', async (readable) => {
    const dryDetail = makeProfileDetail({
      syncMode: 'DryRun',
      delivery: {
        scope: 'all',
        bucket: 'warning',
        state: 'would_conflict',
        badgeLabel: 'Would conflict',
        badgeSeverity: 'warning',
        breakdown: 'Dry run · 1 would conflict',
        certainty: 'exact',
        counts: { total: 1, wouldConflict: 1 },
      },
      stateCounts: {  would_conflict: 1 },
      selectedTarget: { ref: spokeA, membership: 'not_targeted' },
    })
    const onSelectTarget = vi.fn()
    const profileHost = makeHost({
      resolveTargetMeta: () => ({ displayName: 'production' }),
      useProfileCandidates: () => ({
        data: { items: [spokeB], total: 1, coverage: {} }, error: 'candidate refresh failed', onRetry: vi.fn(),
      }),
      useExplainTarget: () => ({
        explanation: { ref: { ...spokeA, uid: readable ? 'readable-spoke-a' : undefined }, verdict: 'match', recorded: 'match', reason: 'Matched env=prod', checks: { items: [], total: 0 } },
        error: 'explanation refresh failed', onRetry: vi.fn(),
      }),
      usePlanOverview: enabled => ({
        data: enabled
          ? { coverage: {}, planOverview: { total: 1, items: [{
              previewState: 'would_conflict',
              summary: '1 conflict',
              entries: { items: [{ source: 'resources', action: 'Conflict', ref: { group: '', kind: 'ConfigMap', namespace: 'ops', name: 'guardrails' } }], total: 1 },
              targets: { items: [spokeA], total: 1 },
            }] } }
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
            selectedTarget="sveltos/fleet/spoke-a"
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

      expect([...host.querySelectorAll('h2')].some(heading => heading.textContent === 'Per-cluster plans')).toBe(true)
      expect(host.querySelector('[role=tab][aria-selected=true]')?.textContent).toMatch(/Plan/)
      expect([...host.querySelectorAll('[role=tab]')].some(tab => tab.textContent?.startsWith('Clusters'))).toBe(false)
      expect(host.textContent).toContain('Dry run · preview only')
      expect(host.textContent).not.toContain('Workload health')
      expect(host.textContent).toContain('1 conflict reported on 1 cluster')
      expect(host.textContent).toContain('Clusters with the same planned actions are grouped together.')
      expect(host.textContent).toContain('ops/guardrails')
      expect(host.textContent).toContain('Resolve the overlap before leaving dry run.')
      expect(host.textContent).toContain("This profile doesn't target production · fleet/spoke-a.")
      const registrationLink = [...host.querySelectorAll<HTMLAnchorElement>('a')].find(link => link.textContent === 'Registration details')
      expect(registrationLink?.getAttribute('href')).toBe(readable ? '/host/detail/SveltosCluster/fleet/spoke-a' : undefined)
      const clusterBtn = [...host.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent === 'production · fleet/spoke-a')!
      expect(clusterBtn).not.toBeUndefined()
      await act(async () => {
        clusterBtn.click()
      })
      expect(onSelectTarget).toHaveBeenCalledWith(spokeA)

      // The URL target may be outside the authorized candidates page.
      const explainButtons = [...host.querySelectorAll<HTMLButtonElement>('button')].filter(b => b.textContent === 'Hide targeting explanation')
      expect(explainButtons).toHaveLength(1)
      expect(explainButtons[0].getAttribute('aria-expanded')).toBe('true')
      expect([...host.querySelectorAll('h2')].some(heading => heading.textContent === 'Explain targeting')).toBe(true)
      const select = host.querySelector<HTMLSelectElement>('select[aria-label="Cluster to explain"]')!
      expect(select).not.toBeNull()
      expect(select.textContent).toContain('fleet/spoke-b')
      expect(select.value).toBe('sveltos/fleet/spoke-a')
      expect(host.textContent).toContain('Could not refresh. candidate refresh failed')
      expect(host.textContent).toContain('Could not refresh. explanation refresh failed')
      expect(host.textContent).toContain('Matched env=prod')
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })

  it('keeps targeting available on Config and YAML with zero targets', async () => {
    const detail = makeProfileDetail({ delivery: undefined, targets: { items: [], total: 0 } })
    const host = document.createElement('div')
    const root = createRoot(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    try {
      await act(async () => root.render(
        <SveltosProfileDetailView
          kind="clusterprofiles" namespace="" name="podinfo" detail={detail} targets={[]} limit={50}
          query="" onQueryChange={vi.fn()} onStateFilterChange={vi.fn()} onSelectTarget={vi.fn()} host={makeHost()}
        />,
      ))
      const explainButton = () => [...host.querySelectorAll('button')].find(b => b.textContent === 'Explain targeting' || b.textContent === 'Hide targeting explanation')!
      const emptyCard = explainButton().parentElement!
      await act(async () => explainButton().click())
      expect(host.querySelector('select[aria-label="Cluster to explain"]')).not.toBeNull()
      expect(emptyCard.querySelector('select')).toBeNull()
      for (const tab of ['Config', 'YAML']) {
        await act(async () => {
          const button = [...host.querySelectorAll<HTMLButtonElement>('[role="tab"]')].find(b => b.textContent === tab)!
          button.click()
        })
        expect(explainButton()).toBeDefined()
      }
    } finally {
      await act(async () => root.unmount())
      vi.unstubAllGlobals()
    }
  })

  it('loads and displays the plan overview with only removal previews', () => {
    const detail = makeProfileDetail({
      syncMode: 'DryRun',
      stateCounts: {},
      targets: { items: [], total: 0 },
      removalPreviews: { items: [{ ref: spokeA, state: 'dry_run', features: [], unmatched: true }], total: 1 },
      delivery: {
        scope: 'all', bucket: 'dry_run', state: 'dry_run', badgeLabel: 'Dry run', badgeSeverity: 'neutral',
        breakdown: 'Nothing applied · 1 removal preview', certainty: 'exact', counts: { total: 0 },
      },
    })
    const profileHost = makeHost({ usePlanOverview: vi.fn(() => ({ loading: true })) })
    const html = renderToStaticMarkup(
      <SveltosProfileDetailView kind="clusterprofiles" namespace="" name={detail.name} detail={detail}
        targets={[]} limit={50} query="" onQueryChange={() => {}} onStateFilterChange={() => {}}
        onSelectTarget={() => {}} host={profileHost} />,
    )
    expect(profileHost.usePlanOverview).toHaveBeenCalledWith(true)
    expect(html).toContain('Reading dry-run plans')
  })

  it('keeps profile health and the unhealthy count across server filters', async () => {
    const detail = makeProfileDetail()
    const detailHost = makeHost({
      resolveTargetMeta: () => ({ workloadHealth: { level: 'degraded', label: 'Pods not ready' } }),
    })
    const container = document.createElement('div')
    const root = createRoot(container)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const render = (stateFilter?: 'failed', query = '') =>
      root.render(<SveltosProfileDetailView kind="clusterprofiles" namespace="" name="podinfo"
        detail={detail} targets={query ? [] : stateFilter ? detail.targets.items.slice(0, 1) : detail.targets.items}
        query={query} limit={50} stateFilter={stateFilter} onQueryChange={vi.fn()} onStateFilterChange={vi.fn()} host={detailHost} />)
    try {
      await act(async () => render())
      await act(async () => render('failed'))
      expect(container.querySelector('h1')?.closest('.border-b')?.textContent).toContain('2 with unhealthy workloads')
      expect(container.querySelector('[aria-label="Filter by workload health"]')?.textContent).toContain('2 unhealthy')
      const unhealthy = container.querySelector<HTMLButtonElement>('[aria-label="Filter by workload health"] button')!
      expect(unhealthy.querySelector('.bg-amber-500')).not.toBeNull()
      await act(async () => unhealthy.click())
      expect(container.textContent).toContain('Showing 1 of 2')
      await act(async () => render(undefined, 'no results'))
      expect(container.querySelector('h1')?.closest('.border-b')?.textContent).toContain('2 with unhealthy workloads')
      expect(container.querySelector('[aria-label="Filter by workload health"]')?.textContent).toContain('2 unhealthy')
    } finally {
      await act(async () => root.unmount())
      vi.unstubAllGlobals()
    }
  })

  it('preserves lower-bound certainty on matching total, tab count, and failure chip even when every visible target failed, and reuses rollup header badge', async () => {
    const lowerBoundDetail = makeProfileDetail({
      delivery: {
        scope: 'all',
        bucket: 'failed',
        state: 'failed',
        badgeLabel: 'Delivery failed',
        badgeSeverity: 'error',
        breakdown: '≥1 failed (partial coverage)',
        certainty: 'lower_bound',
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
      const headerBadges = [...host.querySelector('h1')!.closest('.border-b')!.querySelectorAll('.badge-sm')].map(el => el.textContent)
      expect(headerBadges).toContain('Delivery failed')

      // Tab count carries lower-bound prefix.
      const clustersTab = [...host.querySelectorAll('button[role="tab"]')].find(b => b.textContent?.includes('Clusters'))!
      expect(clustersTab.textContent).toContain('≥1')

      // Matching total, attention total, and failure chip ALL preserve ≥ even though count === total === 1.
      expect(host.textContent).toContain('Delivery unknown')
      expect(host.textContent).toContain('Showing 1 of ≥1')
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


it('opens the notes for reported conflicts and keeps other plan notes collapsed', () => {
  const ref = { group: '', kind: 'ConfigMap', namespace: 'ops', name: 'settings' }
  const base = { source: 'resources' as const, ref, note: 'Controller note' }
  const conflict = renderToStaticMarkup(<SveltosPlanEntryRow entry={{ ...base, action: 'Conflict' }} />)
  const update = renderToStaticMarkup(<SveltosPlanEntryRow entry={{ ...base, action: 'Update' }} />)
  expect(conflict).toContain('aria-expanded="true"')
  expect(conflict).toContain(base.note)
  expect(update).toContain('aria-expanded="false"')
})

it('shows the sixth profile in Applied without a single-item expander', () => {
  const profiles = Array.from({ length: 7 }, (_, index) => ({ kind: 'ClusterProfile' as const, name: `profile-${index + 1}` }))
  const render = (count: number) => renderToStaticMarkup(
    <SveltosEmptyAppliedProfilesLine profiles={profiles.slice(0, count)} label="Nothing recorded for:" renderProfile={profile => profile.name} />,
  )
  expect(render(6)).toContain('profile-6')
  expect(render(6)).not.toContain('+1 more')
  expect(render(7)).toContain('+2 more')
})
