import { describe, expect, it } from 'vitest'
import {
  buildFluxSourceUrlMap,
  normalizeArgoApplication,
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
