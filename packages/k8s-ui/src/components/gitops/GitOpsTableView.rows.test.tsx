import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup, renderToString } from 'react-dom/server'
import {
  buildFluxSourceUrlMap,
  buildRowActionItems,
  GitOpsTableView,
  gitOpsSyncState,
  hasSyncPolicy,
  normalizeArgoApplication,
  normalizeFluxHelmRelease,
  normalizeFluxKustomization,
} from './GitOpsTableView'
import { SVELTOS_CLUSTER_GROUP, sveltosOverviewToGitOpsRow } from './sveltos-display'
import type { SveltosProfileSummary } from '../../types/sveltos'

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

})

describe('sveltosOverviewToGitOpsRow', () => {
  const canaryConfig: SveltosProfileSummary = {
    kind: 'ClusterProfile',
    namespace: '',
    name: 'canary-config',
    uid: 'uid-canary',
    generation: 1,
    labels: { 'sveltos-demo': 'true' },
    syncMode: 'Continuous',
    paused: false,
    pauseAnnotationPresent: false,
    pauseState: 'active',
    maxUpdate: '1',
    source: { label: '1 ConfigMap/Secret' },
    delivery: {
      scope: 'all',
      bucket: 'failed',
      state: 'failed',
      badgeLabel: 'Failed',
      badgeSeverity: 'error',
      breakdown: '0/2 delivered · 1 failed · 1 not started',
      certainty: 'exact',
      counts: { total: 2, failed: 1 },
    },
  }

  it('maps Go ProfileOverview rows cleanly including scoped rollups and halted/drift badges', () => {
    const row = sveltosOverviewToGitOpsRow(canaryConfig)
    expect(row.id).toBe('sveltos/clusterprofiles//canary-config')
    expect(row.sync).toBe('0/2 delivered · 1 failed · 1 not started')
    expect(row.delivery?.bucket).toBe('failed')
    expect(row.delivery).toBe(canaryConfig.delivery)
    expect(gitOpsSyncState(row)).toBe('Failed')
    expect(row.destination).toBe('2 clusters')
    expect(row.repository).toBe('1 ConfigMap/Secret')
    expect(row.labels).toEqual({ 'sveltos-demo': 'true' })

    const scopedRow = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      delivery: {
        ...canaryConfig.delivery!,
        scope: 'selected_targets',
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
        ...canaryConfig.delivery!,
        rolloutHaltedBy: [{ group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }],
        driftTargets: 2,
      },
    })
    const html = renderToStaticMarkup(
      <GitOpsTableView rows={[haltedAndDrifted, scopedRow]} counts={{}} onRowClick={() => {}} />,
    )
    expect(html).toContain('Rollout delayed')
    expect(html).toContain('2 drifted')
    expect(html).toContain("health check &#x27;canary-ready&#x27; failed")
    expect(html).toContain('1 ConfigMap/Secret')
    expect(html).not.toContain('1 referenced ConfigMap/Secret')
  })

  it.each([
    { badgeLabel: 'Drifted', rolloutHalted: false, expected: ['1 drifted'] },
    { badgeLabel: 'Rollout delayed', rolloutHalted: true, expected: ['Rollout delayed', '1 drifted'] },
    { badgeLabel: 'Blocked', rolloutHalted: true, expected: ['Blocked', 'Rollout delayed', '1 drifted'] },
  ])('renders distinct delivery badges with primary label $badgeLabel', ({ badgeLabel, rolloutHalted, expected }) => {
    const row = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      delivery: {
        ...canaryConfig.delivery!,
        bucket: 'warning',
        badgeLabel,
        driftTargets: 1,
        rolloutHaltedBy: rolloutHalted
          ? [{ group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }]
          : undefined,
      },
    })
    const html = renderToStaticMarkup(<GitOpsTableView rows={[row]} counts={{}} onRowClick={() => {}} />)
    expect(html.match(/>(Drifted|Rollout delayed|Blocked|1 drifted)<\/span>/g)).toEqual(expected.map(label => `>${label}</span>`))
  })

  it.each([
    { rollout: { waitingTargets: 2, totalTargets: 5 }, badge: 'Profile rollout · 2 of 5 waiting' },
    { rollout: { waitingTargets: 2, totalTargets: 5, partial: true }, badge: 'Profile rollout · 2 of 5 waiting (partial)' },
    { rollout: { haltedBy: [{ group: SVELTOS_CLUSTER_GROUP, namespace: 'fleet', name: 'spoke-a' }] }, badge: 'Profile rollout delayed', title: 'Profile rollout delayed by fleet/spoke-a' },
  ])('shows $badge alongside scoped Waiting without changing the destination count', ({ rollout, badge, title }) => {
    const row = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      profileRollout: rollout,
      delivery: {
        scope: 'selected_targets', state: 'waiting', bucket: 'progressing',
        badgeLabel: 'Waiting for rollout', badgeSeverity: 'info',
        certainty: 'exact', counts: { total: 1, waiting: 1 },
      },
    })
    const render = (item: typeof row) => renderToStaticMarkup(<GitOpsTableView rows={[item]} counts={{}} onRowClick={() => {}} />)
    const html = render(row)
    expect(html).toContain('>Waiting for rollout</span>')
    expect(html).toContain(`>${badge}</span>`)
    if (title) expect(html).toContain(`title="${title}"`)
    expect(row.destination).toBe('1 cluster')
    expect(render({ ...row, delivery: { ...row.delivery!, scope: 'all' } })).not.toContain(badge)
    expect(render({ ...row, delivery: { ...row.delivery!, state: 'failed' } })).not.toContain(badge)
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
        badgeLabel: 'Paused',
        badgeSeverity: 'info',
        breakdown: 'Targets not evaluated',
        certainty: 'exact',
        counts: { total: 0 },
      },
    })
    const noTargetsProfile = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      name: 'prod-only',
      uid: 'uid-notargets',
      delivery: {
        scope: 'all',
        bucket: 'no_targets',
        badgeLabel: 'No targets',
        badgeSeverity: 'neutral',
        breakdown: 'No matching clusters',
        certainty: 'exact',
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
        badgeLabel: 'Delivered',
        badgeSeverity: 'success',
        breakdown: '2/2 delivered',
        certainty: 'exact',
        counts: { total: 2, delivered: 2 },
      },
    })

    expect(pausedProfile.delivery?.bucket).toBe('paused')
    expect(noTargetsProfile.delivery?.bucket).toBe('no_targets')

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

  it('reserves space for Health badges on the Sveltos-only board', () => {
    const row = {
      ...sveltosOverviewToGitOpsRow(canaryConfig),
      workloadHealth: { level: 'progressing' as const, label: 'Progressing' },
    }
    const html = renderToStaticMarkup(<GitOpsTableView rows={[row]} counts={{}} onRowClick={() => {}} />)
    const healthHeader = html.match(/<th\b[^>]*>[\s\S]*?<\/th>/g)?.find(th => th.includes('>Health<'))
    expect(healthHeader).toContain('@max-[1400px]/gitops-table:w-32')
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
    expect(sveltosOnlyHtml).not.toMatch(/<td[^>]*sticky right-0/)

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

  it('shows the short Sveltos failure reason and retains the full controller message', () => {
    const reason = `spoke-b: chart "podinfo" matching 99.0.0 not found in podinfo index. (try 'helm repo update')`
    const row = sveltosOverviewToGitOpsRow({ ...canaryConfig, delivery: { ...canaryConfig.delivery!, reason } })
    const html = renderToStaticMarkup(<GitOpsTableView rows={[row]} counts={{}} onRowClick={() => {}} />)
    expect(html).toMatch(/<p class="line-clamp-2[^>]+>spoke-b: Chart podinfo version 99.0.0 not found<\/p>/)
    expect(html).toContain('helm repo update')
  })

  it('derives Sveltos row left stripe color from Go delivery badgeSeverity (amber for warning, red for error)', () => {
    const mkRow = (name: string, state: 'would_conflict' | 'blocked' | 'failed' | 'conflict') => {
      const isError = state === 'failed' || state === 'conflict'
      return sveltosOverviewToGitOpsRow({
        ...canaryConfig,
        name,
        uid: `uid-${name}`,
        delivery: {
          scope: 'all',
          bucket: isError ? 'failed' : 'warning',
          state,
          badgeLabel: state,
          badgeSeverity: isError ? 'error' : 'warning',
          breakdown: state === 'would_conflict' ? 'Dry run · no new changes · 2 would conflict' : `0/2 delivered · 1 ${state}`,
          certainty: 'exact',
          counts: { total: 2, ...(isError ? { failed: 1 } : {}), ...(state === 'would_conflict' ? { wouldConflict: 2 } : {}) },
        },
      })
    }

    const stripeFor = (row: ReturnType<typeof sveltosOverviewToGitOpsRow>) => {
      const html = renderToStaticMarkup(<GitOpsTableView rows={[row]} counts={{}} onRowClick={() => {}} />)
      return html.match(/<span class="h-8 w-1 shrink-0 rounded-full ([^"]+)"><\/span>/)?.[1]
    }

    expect(stripeFor(mkRow('guardrails-next', 'would_conflict'))).toBe('bg-amber-500')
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
    const noDelivery = { ...activeRow, delivery: undefined }
    expect(hasSyncPolicy(noDelivery)).toBe(false)
    const activeItems = buildRowActionItems(noDelivery, onAction)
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

  it('sorts Argo CD OutOfSync drift ahead of Sveltos delivery warnings', () => {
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

    const sveltosWarning = sveltosOverviewToGitOpsRow({
      ...canaryConfig,
      name: 'aaa-dryrun-would-conflict',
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
    })
    // Default urgency sort places Argo manual OutOfSync (rank 3) ahead of multi-target delivery warning (rank 4),
    // even though the warning row's name sorts alphabetically first.
    const html = renderToStaticMarkup(
      <GitOpsTableView rows={[sveltosWarning, argoManualDrift]} counts={{}} onRowClick={() => {}} />,
    )
    expect(html.indexOf('argo-manual-drift')).toBeLessThan(html.indexOf('aaa-dryrun-would-conflict'))
  })
})
