import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup, renderToString } from 'react-dom/server'
import {
  buildFluxSourceUrlMap,
  computeGitOpsModeCounts,
  GitOpsTableView,
  normalizeArgoApplication,
  normalizeFluxHelmRelease,
  normalizeFluxKustomization,
  sveltosOverviewToGitOpsRow,
} from './GitOpsTableView'
import { SVELTOS_CLUSTER_GROUP, type SveltosProfileOverview } from './sveltos-display'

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
    expect(row.repository).toBe('1 referenced ConfigMap/Secret')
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
  })
})
