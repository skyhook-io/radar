import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import {
  buildFluxSourceUrlMap,
  GitOpsTableView,
  normalizeArgoApplication,
  normalizeSveltosProfile,
  normalizeFluxHelmRelease,
  normalizeFluxKustomization,
} from './GitOpsTableView'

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

  it('only offers profile actions supplied by the host, including in a profiles-only table', () => {
    const row = normalizeSveltosProfile({ kind: 'Profile', metadata: { name: 'team', namespace: 'lab' } })
    const props = { rows: [row], counts: { profiles: 1 }, onRowClick: () => {}, onRowAction: () => {} }
    const without = renderToString(<GitOpsTableView {...props} />)
    expect(without).not.toContain('Row actions')
    expect(without).not.toContain('>Actions<')
    const withMenu = renderToString(<GitOpsTableView {...props} renderSveltosActions={profile => <button>{`Pause ${profile.name}`}</button>} />)
    expect(withMenu).toContain('Pause team')
    const resumed = normalizeSveltosProfile({
      kind: 'Profile', metadata: { name: 'team', namespace: 'lab' },
      apiVersion: 'config.projectsveltos.io/v1beta1',
      status: { reconciliationSuspended: true, suspensionReason: 'Profile is paused' },
    }, { state: 'Paused', worst: 'In progress', counts: { 'In progress': 1, Paused: 1 } })
    expect(resumed.delivery?.outcome).toBe('Resume requested')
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
    expect(normalizeFluxHelmRelease({
      apiVersion: 'helm.toolkit.fluxcd.io/v2', kind: 'HelmRelease', metadata: { namespace: 'apps', name: 'web' },
      spec: { chartRef: { kind: 'OCIRepository', name: 'podinfo-oci' } },
      status: { history: [{ version: 1, status: 'deployed', chartName: 'podinfo', chartVersion: '6.17.0' }] },
    })).toMatchObject({ chart: 'podinfo', targetRevision: '6.17.0' })
    const installed = { history: [{ version: 2, status: 'failed', chartName: 'valkey', chartVersion: '1.0.0' }, { version: 1, status: 'deployed', chartName: 'redis', chartVersion: '18.6.1' }] }
    expect(normalizeFluxHelmRelease({
      apiVersion: 'helm.toolkit.fluxcd.io/v2', kind: 'HelmRelease', metadata: { namespace: 'apps', name: 'moving' },
      spec: { chart: { spec: { chart: 'valkey', sourceRef: { kind: 'HelmRepository', name: 'charts' } } } },
      status: installed,
    })).toMatchObject({ chart: 'redis', targetRevision: '18.6.1', path: '' })
    expect(normalizeFluxHelmRelease({
      apiVersion: 'helm.toolkit.fluxcd.io/v2', kind: 'HelmRelease', metadata: { namespace: 'apps', name: 'from-git' },
      spec: { chart: { spec: { chart: './charts/redis', sourceRef: { kind: 'GitRepository', name: 'apps' } } } },
      status: installed,
    })).toMatchObject({ chart: 'redis', path: './charts/redis' })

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
