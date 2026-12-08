import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import {
  GitOpsTableView,
  buildFluxSourceUrlMap,
  buildRowActionItems,
  computeGitOpsModeCounts,
  normalizeArgoApplication,
  normalizeFluxHelmRelease,
  normalizeFluxKustomization,
  sveltosOverviewToGitOpsRow,
} from './GitOpsTableView'
import { SVELTOS_CLUSTER_GROUP, type SveltosProfileOverview } from './sveltos-display'

describe('GitOpsTableView Argo CD and Flux row normalization fixes', () => {
  it('resolves Flux Kustomization and HelmRelease source URLs using sourceRef.namespace', () => {
    const fluxSourceUrls = buildFluxSourceUrlMap([
      {
        kind: 'GitRepository',
        metadata: { namespace: 'flux-system', name: 'infra' },
        spec: { url: 'https://github.com/org/infra.git' },
      },
      {
        kind: 'HelmRepository',
        metadata: { namespace: 'shared-sources', name: 'charts' },
        spec: { url: 'https://charts.example.com' },
      },
    ])

    const ks = normalizeFluxKustomization(
      {
        metadata: { namespace: 'apps', name: 'web' },
        spec: {
          sourceRef: { kind: 'GitRepository', namespace: 'flux-system', name: 'infra' },
          path: './clusters/prod',
        },
      },
      fluxSourceUrls,
    )
    expect(ks.repository).toBe('https://github.com/org/infra.git')

    const hr = normalizeFluxHelmRelease(
      {
        metadata: { namespace: 'apps', name: 'api' },
        spec: {
          chart: {
            spec: {
              chart: 'api',
              sourceRef: { kind: 'HelmRepository', namespace: 'shared-sources', name: 'charts' },
            },
          },
        },
      },
      fluxSourceUrls,
    )
    expect(hr.repository).toBe('https://charts.example.com')
    expect(hr.chart).toBe('api')
  })

  it('resolves Flux HelmRelease spec.chartRef across namespaces and preserves pre-resolved _sourceUrl', () => {
    const fluxSourceUrls = buildFluxSourceUrlMap([
      {
        kind: 'OCIRepository',
        metadata: { namespace: 'flux-system', name: 'podinfo-oci' },
        spec: { url: 'oci://ghcr.io/stefanprodan/charts/podinfo' },
      },
    ])

    const ociRelease = normalizeFluxHelmRelease(
      {
        metadata: { namespace: 'apps', name: 'podinfo' },
        spec: {
          chartRef: { kind: 'OCIRepository', namespace: 'flux-system', name: 'podinfo-oci' },
        },
      },
      fluxSourceUrls,
    )
    expect(ociRelease.repository).toBe('oci://ghcr.io/stefanprodan/charts/podinfo')
    expect(ociRelease.chart).toBe('')

    const unresolvedChartRef = normalizeFluxHelmRelease({
      metadata: { namespace: 'apps', name: 'local-chart' },
      spec: {
        chartRef: { kind: 'HelmChart', name: 'team-chart' },
      },
    })
    expect(unresolvedChartRef.repository).toBe('team-chart')

    const hubResolved = normalizeFluxHelmRelease({
      metadata: { namespace: 'apps', name: 'hub-chart' },
      spec: {
        chartRef: { kind: 'ExternalArtifact', name: 'rendered' },
      },
      _sourceUrl: 'oci://registry.internal/org/rendered',
    })
    expect(hubResolved.repository).toBe('oci://registry.internal/org/rendered')

    const explicitUnresolvedHr = normalizeFluxHelmRelease({
      metadata: { namespace: 'apps', name: 'team-release' },
      spec: {
        chartRef: { kind: 'HelmChart', namespace: 'shared', name: 'team-chart' },
      },
      _sourceUnresolved: 'HelmChart/shared/team-chart',
    })
    expect(explicitUnresolvedHr.repository).toBe('HelmChart/shared/team-chart')

    const explicitUnresolvedKs = normalizeFluxKustomization({
      metadata: { namespace: 'apps', name: 'team-ks' },
      spec: {
        sourceRef: { kind: 'GitRepository', namespace: 'shared', name: 'team-repo' },
      },
      _sourceUnresolved: 'GitRepository/shared/team-repo',
    })
    expect(explicitUnresolvedKs.repository).toBe('GitRepository/shared/team-repo')
  })

  it('marks Flux Kustomization and HelmRelease with spec.kubeConfig as remote destinations', () => {
    const ksRemote = normalizeFluxKustomization({
      metadata: { namespace: 'flux-system', name: 'spoke-apps' },
      spec: {
        kubeConfig: { secretRef: { name: 'spoke-a-kubeconfig' } },
        sourceRef: { kind: 'GitRepository', name: 'fleet' },
      },
    })
    expect(ksRemote.destination).toBe('remote (spoke-a-kubeconfig)')

    const hrRemote = normalizeFluxHelmRelease({
      metadata: { namespace: 'flux-system', name: 'spoke-ingress' },
      spec: {
        kubeConfig: { secretRef: { name: 'spoke-b-kubeconfig' } },
        chart: { spec: { chart: 'ingress-nginx', sourceRef: { kind: 'HelmRepository', name: 'ingress' } } },
      },
    })
    expect(hrRemote.destination).toBe('remote (spoke-b-kubeconfig)')

    const hrUnnamedRemote = normalizeFluxHelmRelease({
      metadata: { namespace: 'flux-system', name: 'spoke-generic' },
      spec: { kubeConfig: {} },
    })
    expect(hrUnnamedRemote.destination).toBe('remote')

    const ksLocal = normalizeFluxKustomization({
      metadata: { namespace: 'flux-system', name: 'local-apps' },
      spec: { sourceRef: { kind: 'GitRepository', name: 'fleet' } },
    })
    expect(ksLocal.destination).toBe('in-cluster')
  })

  it('falls back to Argo CD spec.destination.name when spec.destination.server is empty string', () => {
    const app = normalizeArgoApplication({
      metadata: { namespace: 'argocd', name: 'payments' },
      spec: {
        project: 'default',
        source: { repoURL: 'https://github.com/org/payments', targetRevision: 'main', path: 'deploy' },
        destination: { server: '', name: 'prod-eu-west', namespace: 'payments' },
      },
    })
    expect(app.destination).toBe('prod-eu-west')
  })

  it('includes Flux Bucket in source mode counts', () => {
    const counts = computeGitOpsModeCounts(
      {
        'source.toolkit.fluxcd.io/GitRepository': 3,
        'source.toolkit.fluxcd.io/OCIRepository': 2,
        'source.toolkit.fluxcd.io/HelmRepository': 1,
        'source.toolkit.fluxcd.io/Bucket': 4,
        'argoproj.io/AppProject': 2,
        'notification.toolkit.fluxcd.io/Alert': 5,
      },
      7,
    )
    expect(counts).toEqual({
      applications: 7,
      clusters: 0,
      sources: 10,
      projects: 2,
      alerts: 5,
    })
  })
})

describe('sveltosOverviewToGitOpsRow', () => {
  const canaryConfig: SveltosProfileOverview = {
    kind: 'ClusterProfile',
    namespace: '',
    name: 'canary-config',
    uid: 'uid-canary',
    labels: { 'sveltos-demo': 'true' },
    syncMode: 'Continuous',
    paused: false,
    pauseAnnotationPresent: false,
    pauseState: 'active',
    maxUpdate: '1',
    source: { referencedCount: 1, label: '1 referenced ConfigMap/Secret' },
    worst: 'failed',
    boardState: 'failed',
    deliveryLabel: '0/2 delivered · 1 failed · 1 not started',
    counts: { total: 2, failed: 1, notStarted: 1, attention: 1 },
    targetCount: 2,
  }

  it('maps Go ProfileOverview rows cleanly including scoped projections and halted/drift badges', () => {
    const row = sveltosOverviewToGitOpsRow(canaryConfig)
    expect(row.id).toBe('sveltos/clusterprofiles//canary-config')
    expect(row.sync).toBe('0/2 delivered · 1 failed · 1 not started')
    expect(row.sveltosState).toBe('failed')
    expect(row.sveltosFailedTargets).toBe(1)
    expect(row.destination).toBe('2 clusters')
    expect(row.repository).toBe('1 ConfigMap/Secret')
    expect(row.labels).toEqual({ 'sveltos-demo': 'true' })

    const scopedRow = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      scoped: {
        deliveryLabel: 'Failed',
        reason: "Resources: health check 'canary-ready' failed\nsecond line",
        worst: 'failed',
        boardState: 'failed',
        attention: 1,
        destination: 'fleet/spoke-a',
      },
    })
    expect(scopedRow.sync).toBe('Failed')
    expect(scopedRow.sveltosState).toBe('failed')
    expect(scopedRow.sveltosFailedTargets).toBe(1)
    expect(scopedRow.sveltosReason).toBe("Resources: health check 'canary-ready' failed")
    expect(scopedRow.destination).toBe('fleet/spoke-a')

    const haltedAndDrifted = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      rolloutHaltedBy: [{ group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }],
      driftTargets: 2,
      hasDrift: true,
    })
    const html = renderToStaticMarkup(
      <GitOpsTableView rows={[haltedAndDrifted, scopedRow]} counts={{}} onRowClick={() => {}} />,
    )
    expect(html).toContain('Rollout halted')
    expect(html).toContain('2 drifted')
    expect(html).toContain("health check &#x27;canary-ready&#x27; failed")
    expect(html).toContain('1 ConfigMap/Secret')
    expect(html).not.toContain('1 referenced ConfigMap/Secret')
  })

  it('renders Sveltos sync badges, muted health dash, no empty source subtitle, and separates paused/no-targets from Unknown', () => {
    const pausedProfile = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      name: 'experimental-flags',
      uid: 'uid-paused',
      paused: true,
      pauseState: 'paused',
      targetsNotEvaluated: true,
      worst: undefined,
      boardState: undefined,
      deliveryLabel: 'Paused · targets not evaluated',
      counts: { total: 0 },
      targetCount: 0,
    })
    const noTargetsProfile = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      name: 'prod-only',
      uid: 'uid-notargets',
      worst: undefined,
      boardState: undefined,
      deliveryLabel: 'No matching clusters',
      counts: { total: 0 },
      targetCount: 0,
    })
    const deliveredProfile = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      name: 'baseline',
      uid: 'uid-delivered',
      source: { repositoryURL: 'https://charts.example.com', chartName: 'podinfo', chartVersion: '6.16.0', label: 'https://charts.example.com' },
      worst: 'delivered',
      boardState: 'delivered',
      deliveryLabel: '2/2 delivered',
      counts: { total: 2, delivered: 2 },
      targetCount: 2,
    })

    expect(pausedProfile.sveltosNoTargets).toBe(false)
    expect(noTargetsProfile.sveltosNoTargets).toBe(true)

    const html = renderToStaticMarkup(
      <GitOpsTableView rows={[pausedProfile, noTargetsProfile, deliveredProfile]} counts={{}} onRowClick={() => {}} />,
    )

    // Paused does not inflate Unknown; No targets gets its own Sync facet button with count 1.
    expect(html).toContain('No targets')
    expect(html).toContain('Targets not evaluated')
    expect(html).toContain('No matching clusters')
    expect(html).toContain('Delivered')
    expect(html).toContain('2/2 delivered')
    expect(html).toContain('6.16.0 · podinfo')
    // Sync Unknown facet count is 0 (FacetButton omits count span when 0).
    expect(html).toMatch(/Unknown<\/span><\/button>/)
    expect(html).toMatch(/No targets<\/span><span[^>]*>1<\/span><\/button>/)
    expect(html).toMatch(/Out of sync<\/span><\/button>/)
    expect(html).not.toContain('>OutOfSync<')
    // Source cell without chart/revision/path omits the "-" second line.
    const sourceTdMatches = html.match(/1 ConfigMap\/Secret<\/div>(<div[^>]*>-<\/div>)?/g) ?? []
    expect(sourceTdMatches.length).toBeGreaterThan(0)
    for (const match of sourceTdMatches) {
      expect(match).not.toContain('>-<')
    }
  })

  it('hides the health distribution bar and empty Health/Project columns for Sveltos-only lists and restores them when Argo CD or Flux rows are present', () => {
    const sveltosRow = sveltosOverviewToGitOpsRow(canaryConfig)
    const argoRow = normalizeArgoApplication({
      metadata: { namespace: 'argocd', name: 'guestbook' },
      spec: {
        project: 'default',
        source: { repoURL: 'https://github.com/org/guestbook.git', path: 'deploy' },
        destination: { server: 'https://prod.example.com', namespace: 'guestbook' },
      },
      status: {
        sync: { status: 'Synced' },
        health: { status: 'Healthy' },
      },
    })
    const headerRow = (html: string) => html.match(/<thead[^>]*><tr>[\s\S]*?<\/tr><\/thead>/)?.[0] ?? ''

    const sveltosOnlyHtml = renderToStaticMarkup(
      <GitOpsTableView rows={[sveltosRow]} counts={{}} onRowClick={() => {}} />,
    )
    expect(sveltosOnlyHtml).not.toContain('Health distribution')
    expect(headerRow(sveltosOnlyHtml)).not.toContain('Health')
    expect(headerRow(sveltosOnlyHtml)).not.toContain('Project')
    expect(headerRow(sveltosOnlyHtml)).toContain('Application')
    expect(headerRow(sveltosOnlyHtml)).toContain('Sync')
    expect(headerRow(sveltosOnlyHtml)).toContain('Source')

    const mixedHtml = renderToStaticMarkup(
      <GitOpsTableView rows={[argoRow, sveltosRow]} counts={{}} onRowClick={() => {}} />,
    )
    expect(mixedHtml).toContain('Health distribution')
    expect(headerRow(mixedHtml)).toContain('Health')
    expect(headerRow(mixedHtml)).toContain('Project')
    // Mixed list still renders muted em-dash in the Health cell for Sveltos rows.
    expect(mixedHtml).toContain('—')
  })

  it('keeps Argo CD and Flux column widths unchanged when Sveltos rows are present in a mixed fleet', () => {
    const argoRow = normalizeArgoApplication({
      metadata: { namespace: 'argocd', name: 'guestbook' },
      spec: {
        project: 'default',
        source: { repoURL: 'https://github.com/org/guestbook.git', path: 'deploy' },
        destination: { server: 'https://prod.example.com', namespace: 'guestbook' },
      },
    })
    const sveltosRow = sveltosOverviewToGitOpsRow(canaryConfig)
    const headerRow = (html: string) => html.match(/<thead[^>]*><tr>[\s\S]*?<\/tr><\/thead>/)?.[0] ?? ''

    const argoOnly = renderToStaticMarkup(
      <GitOpsTableView rows={[argoRow]} counts={{}} onRowClick={() => {}} />,
    )
    const mixed = renderToStaticMarkup(
      <GitOpsTableView rows={[argoRow, sveltosRow]} counts={{}} onRowClick={() => {}} />,
    )
    expect(headerRow(mixed)).toBe(headerRow(argoOnly))
    expect(headerRow(mixed)).toContain('w-[14%]')
  })

  it('derives Sveltos row left stripe color from the row worst state tone (amber for wouldConflict/blocked, red for failed/conflict)', () => {
    const mkRow = (name: string, boardState: 'wouldConflict' | 'blocked' | 'failed' | 'conflict', attention: number) =>
      sveltosOverviewToGitOpsRow({
        ...canaryConfig,
        name,
        uid: `uid-${name}`,
        rolloutHaltedBy: undefined,
        worst: boardState,
        boardState,
        deliveryLabel: boardState === 'wouldConflict' ? 'Dry run · nothing applied · 2 would conflict' : `0/2 delivered · 1 ${boardState}`,
        counts: { total: 2, attention, [boardState]: attention },
      })

    const stripeFor = (row: ReturnType<typeof sveltosOverviewToGitOpsRow>) => {
      const html = renderToStaticMarkup(<GitOpsTableView rows={[row]} counts={{}} onRowClick={() => {}} />)
      return html.match(/<span class="h-8 w-1 shrink-0 rounded-full ([^"]+)"><\/span>/)?.[1]
    }

    expect(stripeFor(mkRow('guardrails-next', 'wouldConflict', 2))).toBe('bg-amber-500')
    expect(stripeFor(mkRow('podinfo-monitoring', 'blocked', 0))).toBe('bg-amber-500')
    expect(stripeFor(mkRow('podinfo', 'failed', 1))).toBe('bg-semantic-error')
    expect(stripeFor(mkRow('podinfo-rival', 'conflict', 1))).toBe('bg-semantic-error')
  })

  it('offers Pause/Resume row actions for Sveltos profiles with terminating-resume support', () => {
    const dispatched: Array<{ id: string; action: string }> = []
    const onAction = (row: ReturnType<typeof sveltosOverviewToGitOpsRow>, action: string) => {
      dispatched.push({ id: row.id, action })
    }

    const activeRow = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      paused: false,
      pauseAnnotationPresent: false,
      pauseState: 'active',
    })
    const activeItems = buildRowActionItems(activeRow, onAction)
    expect(activeItems.map(item => ({ key: item.key, label: item.label, disabled: !!item.disabled }))).toEqual([
      { key: 'pause', label: 'Pause', disabled: false },
    ])
    activeItems[0].onClick()
    expect(dispatched).toEqual([{ id: activeRow.id, action: 'pause' }])

    const pausedTerminatingRow = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      paused: true,
      pauseAnnotationPresent: true,
      pauseState: 'paused',
      deletionTimestamp: '2026-04-06T12:00:00Z',
    })
    const resumeItems = buildRowActionItems(pausedTerminatingRow, onAction)
    expect(resumeItems.map(item => ({ key: item.key, label: item.label, disabled: !!item.disabled }))).toEqual([
      { key: 'resume', label: 'Resume', disabled: false },
    ])

    const activeTerminatingRow = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      paused: false,
      pauseAnnotationPresent: false,
      pauseState: 'active',
      deletionTimestamp: '2026-04-06T12:00:00Z',
    })
    const disabledItems = buildRowActionItems(activeTerminatingRow, onAction)
    expect(disabledItems).toHaveLength(1)
    expect(disabledItems[0].key).toBe('pause')
    expect(disabledItems[0].disabled).toBe(true)
  })
})
