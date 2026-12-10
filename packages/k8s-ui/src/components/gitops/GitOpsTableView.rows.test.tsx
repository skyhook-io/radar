import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup, renderToString } from 'react-dom/server'
import {
  buildFluxSourceUrlMap,
  buildRowActionItems,
  computeGitOpsModeCounts,
  GitOpsTableView,
  normalizeArgoApplication,
  normalizeFluxHelmRelease,
  normalizeFluxKustomization,
  summarizeGitOpsRows,
} from './GitOpsTableView'
import { SVELTOS_CLUSTER_GROUP, sveltosOverviewToGitOpsRow, type SveltosProfileOverview } from './sveltos-display'

describe('GitOps board rows for Argo CD and Flux', () => {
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

    const sameNamespace = normalizeFluxKustomization(
      {
        metadata: { namespace: 'flux-system', name: 'infra' },
        spec: { sourceRef: { kind: 'GitRepository', name: 'infra' } },
      },
      fluxSourceUrls,
    )
    expect(sameNamespace.repository).toBe('https://github.com/org/infra.git')
  })

  it('resolves a Flux HelmRelease spec.chartRef across namespaces', () => {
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
      spec: { chartRef: { kind: 'HelmChart', name: 'team-chart' } },
    })
    expect(unresolvedChartRef.repository).toBe('team-chart')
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

  it('falls back to Argo CD spec.destination.name when spec.destination.server is an empty string', () => {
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
})

describe('Flux sources on a fleet board', () => {
  it('resolves a reference only against sources from its own cluster', () => {
    const urls = buildFluxSourceUrlMap([
      { kind: 'OCIRepository', metadata: { namespace: 'flux-system', name: 'payments' }, spec: { url: 'oci://staging.example/payments' }, _cluster: { id: 'staging', name: 'staging' } },
    ])
    const release = (clusterId: string) => normalizeFluxHelmRelease({
      apiVersion: 'helm.toolkit.fluxcd.io/v2', kind: 'HelmRelease',
      metadata: { name: 'payments', namespace: 'apps' },
      spec: { chartRef: { kind: 'OCIRepository', name: 'payments', namespace: 'flux-system' } },
      _cluster: { id: clusterId, name: clusterId },
    }, urls)
    expect(release('staging').repository).toBe('oci://staging.example/payments')
    expect(release('prod').repository).toBe('payments')
  })
})

describe('GitOpsTableView Destination column', () => {
  const argo = (name: string, destination: Record<string, string>) => normalizeArgoApplication({
    apiVersion: 'argoproj.io/v1alpha1', kind: 'Application',
    metadata: { name, namespace: 'argocd' },
    spec: { destination: { namespace: 'default', ...destination }, source: { repoURL: 'https://example.com/r.git', path: 'p' } },
  })
  const flux = (kubeConfig?: object) => normalizeFluxKustomization({
    apiVersion: 'kustomize.toolkit.fluxcd.io/v1', kind: 'Kustomization',
    metadata: { name: 'ks', namespace: 'flux-system' },
    spec: { sourceRef: { kind: 'GitRepository', name: 'repo' }, path: './', ...(kubeConfig ? { kubeConfig } : {}) },
  })
  const hasColumn = (rows: ReturnType<typeof flux>[]) =>
    renderToString(<GitOpsTableView rows={rows} counts={{ 'argoproj.io/Application': rows.length }} onRowClick={() => {}} />).includes('>Destination</th>')

  it('stays hidden while every row deploys to the local cluster, however it is spelled', () => {
    expect(hasColumn([argo('by-url', { server: 'https://kubernetes.default.svc' }), argo('by-name', { name: 'in-cluster' }), flux()])).toBe(false)
    expect(hasColumn([argo('fqdn', { server: 'https://kubernetes.default.svc.cluster.local:443' })])).toBe(false)
  })
  it('shows when any row deploys elsewhere', () => {
    expect(hasColumn([argo('local', { server: 'https://kubernetes.default.svc' }), flux({ secretRef: { name: 'kubernetes.default.svc-spoke' } })])).toBe(true)
    expect(hasColumn([argo('remote', { server: 'https://10.0.0.1' })])).toBe(true)
  })
  it('spells the local cluster the same way for Argo CD and Flux rows', () => {
    const html = renderToString(<GitOpsTableView rows={[argo('local', { server: 'https://kubernetes.default.svc' }), argo('remote', { server: 'https://10.0.0.1' })]} counts={{ 'argoproj.io/Application': 2 }} onRowClick={() => {}} />)
    expect(html).toContain('>in-cluster</div>')
    expect(html).toContain('>10.0.0.1</div>')
  })
})

describe('Flux sources from the Hub and mode counts', () => {
  it('uses a source the Hub resolved or named as unresolved', () => {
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
    source: { referencedCount: 1, label: '1 ConfigMap/Secret' },
    delivery: {
      scope: 'all',
      bucket: 'failed',
      state: 'failed',
      urgency: 'critical',
      badgeLabel: 'Failed',
      badgeSeverity: 'error',
      breakdown: '0/2 delivered · 1 failed · 1 not started',
      certainty: 'exact',
      coverageStatus: 'complete',
      counts: { total: 2, failed: 1 },
    },
  }

  it('maps Go ProfileOverview rows cleanly including scoped rollups and halted/drift badges', () => {
    const row = sveltosOverviewToGitOpsRow(canaryConfig)
    expect(row.id).toBe('sveltos/clusterprofiles//canary-config')
    expect(row.sync).toBe('0/2 delivered · 1 failed · 1 not started')
    expect(row.delivery?.bucket).toBe('failed')
    expect(row.delivery?.syncFacet).toBe('Failed')
    expect(row.capabilities?.supportsPause).toBe(true)
    expect(row.capabilities?.hasTargets).toBe(true)
    expect(row.destination).toBe('2 clusters')
    expect(row.repository).toBe('1 ConfigMap/Secret')
    expect(row.labels).toEqual({ 'sveltos-demo': 'true' })

    const scopedRow = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      delivery: {
        ...canaryConfig.delivery,
        scope: 'selectedTargets',
        breakdown: undefined,
        reason: "Resources: health check 'canary-ready' failed",
        counts: { total: 1, failed: 1 },
      },
    })
    expect(scopedRow.sync).toBe('Failed')
    expect(scopedRow.delivery?.bucket).toBe('failed')
    expect(scopedRow.delivery?.reason).toBe("Resources: health check 'canary-ready' failed")
    expect(scopedRow.destination).toBe('1 cluster')

    const haltedAndDrifted = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      delivery: {
        ...canaryConfig.delivery,
        rolloutHalted: true,
        rolloutHaltedBy: [{ group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }],
        driftTargets: 2,
      },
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
      delivery: {
        scope: 'all',
        bucket: 'paused',
        state: 'paused',
        urgency: 'info',
        badgeLabel: 'Paused',
        badgeSeverity: 'info',
        breakdown: 'Targets not evaluated',
        certainty: 'exact',
        coverageStatus: 'complete',
        counts: { total: 0 },
      },
    })
    const noTargetsProfile = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      name: 'prod-only',
      uid: 'uid-notargets',
      delivery: {
        scope: 'all',
        bucket: 'noTargets',
        urgency: 'info',
        badgeLabel: 'No targets',
        badgeSeverity: 'neutral',
        breakdown: 'No matching clusters',
        certainty: 'exact',
        coverageStatus: 'complete',
        counts: { total: 0 },
      },
    })
    const deliveredProfile = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      name: 'baseline',
      uid: 'uid-delivered',
      source: { repositoryURL: 'https://charts.example.com', chartName: 'podinfo', chartVersion: '6.16.0', label: 'https://charts.example.com' },
      delivery: {
        scope: 'all',
        bucket: 'delivered',
        state: 'delivered',
        urgency: 'ok',
        badgeLabel: 'Delivered',
        badgeSeverity: 'success',
        breakdown: '2/2 delivered',
        certainty: 'exact',
        coverageStatus: 'complete',
        counts: { total: 2, delivered: 2 },
      },
    })

    expect(pausedProfile.delivery?.bucket).toBe('paused')
    expect(noTargetsProfile.delivery?.bucket).toBe('noTargets')

    const html = renderToStaticMarkup(
      <GitOpsTableView rows={[pausedProfile, noTargetsProfile, deliveredProfile]} counts={{}} onRowClick={() => {}} />,
    )

    // Paused gets its own Sync facet button (count 1) and does not inflate Unknown; No targets gets count 1.
    expect(html).toContain('No targets')
    expect(html).toContain('Targets not evaluated')
    expect(html).not.toContain('Paused · Paused')
    expect(html).toContain('No matching clusters')
    expect(html).toContain('Delivered')
    expect(html).toContain('2/2 delivered')
    expect(html).toContain('6.16.0 · podinfo')
    // Sync Unknown facet count is 0 (FacetButton omits count span when 0).
    expect(html).toMatch(/Unknown<\/span><\/button>/)
    expect(html).toMatch(/Paused<\/span><span[^>]*>1<\/span><\/button>/)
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

  it('derives Sveltos row left stripe color from Go delivery badgeSeverity (amber for warning, red for error)', () => {
    const mkRow = (name: string, state: 'wouldConflict' | 'blocked' | 'failed' | 'conflict') => {
      const isError = state === 'failed' || state === 'conflict'
      return sveltosOverviewToGitOpsRow({
        ...canaryConfig,
        name,
        uid: `uid-${name}`,
        delivery: {
          scope: 'all',
          bucket: isError ? 'failed' : 'warning',
          state,
          urgency: isError ? 'critical' : 'warning',
          badgeLabel: state,
          badgeSeverity: isError ? 'error' : 'warning',
          breakdown: state === 'wouldConflict' ? 'Dry run · nothing applied · 2 would conflict' : `0/2 delivered · 1 ${state}`,
          certainty: 'exact',
          coverageStatus: 'complete',
          counts: { total: 2, ...(isError ? { failed: 1 } : {}), ...(state === 'wouldConflict' ? { wouldConflict: 2 } : {}) },
        },
      })
    }

    const stripeFor = (row: ReturnType<typeof sveltosOverviewToGitOpsRow>) => {
      const html = renderToStaticMarkup(<GitOpsTableView rows={[row]} counts={{}} onRowClick={() => {}} />)
      return html.match(/<span class="h-8 w-1 shrink-0 rounded-full ([^"]+)"><\/span>/)?.[1]
    }

    expect(stripeFor(mkRow('guardrails-next', 'wouldConflict'))).toBe('bg-amber-500')
    expect(stripeFor(mkRow('podinfo-monitoring', 'blocked'))).toBe('bg-amber-500')
    expect(stripeFor(mkRow('podinfo', 'failed'))).toBe('bg-semantic-error')
    expect(stripeFor(mkRow('podinfo-rival', 'conflict'))).toBe('bg-semantic-error')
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

    // Controller-suspended profile without the pause annotation sets pauseIntent=false
    // and buildRowActionItems reads generic row.pauseIntent rather than raw.pauseAnnotationPresent.
    const suspendedWithoutAnnotation = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      paused: true,
      pauseAnnotationPresent: false,
      pauseState: 'suspended',
    })
    expect(suspendedWithoutAnnotation.pauseIntent).toBe(false)
    expect(buildRowActionItems(
      { ...suspendedWithoutAnnotation, raw: { pauseAnnotationPresent: true } },
      onAction,
    ).map(item => item.key)).toEqual(['pause'])

    expect(buildRowActionItems(
      { ...activeRow, pauseIntent: true, suspended: false, raw: undefined },
      onAction,
    ).map(item => item.key)).toEqual(['resume'])
  })

  it('keeps multi-target delivery warnings distinct from Argo/Flux OutOfSync drift and counts Delivery failed only on multi-target rows', () => {
    const argoManualDrift = normalizeArgoApplication({
      metadata: { name: 'argo-manual-drift', namespace: 'argocd', creationTimestamp: '2026-04-06T00:00:00Z' },
      spec: {
        project: 'default',
        source: { repoURL: 'https://github.com/org/repo', path: 'apps/a' },
        destination: { server: 'https://kubernetes.default.svc', namespace: 'prod' },
      },
      status: {
        sync: { status: 'OutOfSync' },
        health: { status: 'Healthy' },
      },
    })
    const argoUnknown = normalizeArgoApplication({
      metadata: { name: 'argo-failed-sync', namespace: 'argocd', creationTimestamp: '2026-04-06T00:00:00Z' },
      spec: {
        project: 'default',
        source: { repoURL: 'https://github.com/org/repo', path: 'apps/b' },
        destination: { server: 'https://kubernetes.default.svc', namespace: 'prod' },
      },
      status: {
        sync: { status: 'Synced' },
        health: { status: 'Healthy' },
      },
    })
    argoUnknown.sync = 'Failed'

    const sveltosWarning = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      name: 'aaa-dryrun-would-conflict',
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
        warnings: ['would_conflict'],
      },
    })
    const sveltosFailed = sveltosOverviewToGitOpsRow(canaryConfig)

    // Summary counts: only Argo OutOfSync counts toward outOfSync; only multi-target failed counts toward failed.
    const summary = summarizeGitOpsRows([argoManualDrift, argoUnknown, sveltosWarning, sveltosFailed])
    expect(summary.outOfSync).toBe(1)
    expect(summary.failed).toBe(1)

    // Default urgency sort places Argo manual OutOfSync (rank 3) ahead of multi-target delivery warning (rank 4),
    // even though the warning row's name sorts alphabetically first.
    const html = renderToStaticMarkup(
      <GitOpsTableView rows={[sveltosWarning, argoManualDrift]} counts={{}} onRowClick={() => {}} />,
    )
    expect(html.indexOf('argo-manual-drift')).toBeLessThan(html.indexOf('aaa-dryrun-would-conflict'))
  })
})
