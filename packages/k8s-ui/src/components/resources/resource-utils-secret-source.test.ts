import { afterEach, describe, expect, it } from 'vitest'
import { initNavigationMap, resetNavigationMap } from '../../utils/navigation'
import { getSecretSource, getSecretSourceDisplayText } from './resource-utils-secret-source'

afterEach(resetNavigationMap)

const secret = (overrides: {
  name?: string
  namespace?: string
  type?: string
  ownerReferences?: any[]
  annotations?: Record<string, string>
  labels?: Record<string, string>
} = {}) => ({
  metadata: {
    name: overrides.name ?? 'app-secret',
    namespace: overrides.namespace ?? 'shop',
    ...(overrides.ownerReferences !== undefined ? { ownerReferences: overrides.ownerReferences } : {}),
    ...(overrides.annotations !== undefined ? { annotations: overrides.annotations } : {}),
    ...(overrides.labels !== undefined ? { labels: overrides.labels } : {}),
  },
  ...(overrides.type !== undefined ? { type: overrides.type } : {}),
})

describe('getSecretSource', () => {
  it('uses a unique controller ownerReference ahead of producer annotations and respects discovery group/scope', () => {
    initNavigationMap([
      { group: 'external-secrets.io', version: 'v1', kind: 'ExternalSecret', name: 'externalsecrets', namespaced: true, isCrd: true, verbs: ['get', 'list'] },
      { group: 'cert-manager.io', version: 'v1', kind: 'ClusterIssuer', name: 'clusterissuers', namespaced: false, isCrd: true, verbs: ['get', 'list'] },
      { group: 'cert-manager.io', version: 'v1', kind: 'Certificate', name: 'certificates', namespaced: true, isCrd: true, verbs: ['get', 'list'] },
      { group: 'networking.internal.knative.dev', version: 'v1alpha1', kind: 'Certificate', name: 'certificates', namespaced: true, isCrd: true, verbs: ['get', 'list'] },
    ])

    const eso = getSecretSource(secret({
      ownerReferences: [
        { apiVersion: 'apps/v1', kind: 'ReplicaSet', name: 'consumer-rs', uid: 'u2' },
        { apiVersion: 'external-secrets.io/v1', kind: 'ExternalSecret', name: 'db-creds', controller: true, uid: 'u1' },
      ],
      annotations: { 'cert-manager.io/certificate-name': 'ignored-cert' },
    }))
    expect(eso).toEqual({
      kind: 'ExternalSecret',
      label: 'db-creds',
      displayText: 'ExternalSecret/db-creds',
      target: { kind: 'externalsecrets', group: 'external-secrets.io', namespace: 'shop', name: 'db-creds' },
    })

    const clusterOwner = getSecretSource(secret({
      ownerReferences: [{ apiVersion: 'cert-manager.io/v1', kind: 'ClusterIssuer', name: 'root-ca', controller: true }],
    }))
    expect(clusterOwner?.target).toEqual({ kind: 'clusterissuers', group: 'cert-manager.io', namespace: '', name: 'root-ca' })

    const knativeCert = getSecretSource(secret({
      ownerReferences: [{ apiVersion: 'networking.internal.knative.dev/v1alpha1', kind: 'Certificate', name: 'kn-tls', controller: true }],
    }))
    expect(knativeCert?.target).toEqual({ kind: 'certificates', group: 'networking.internal.knative.dev', namespace: 'shop', name: 'kn-tls' })
  })

  it('ignores non-controller ownerReferences such as CSI driver workload GC links', () => {
    expect(getSecretSource(secret({
      ownerReferences: [{ apiVersion: 'apps/v1', kind: 'ReplicaSet', name: 'web-abc', uid: 'u1' }],
    }))).toBeNull()

    const certWithGcOwner = getSecretSource(secret({
      ownerReferences: [{ apiVersion: 'apps/v1', kind: 'ReplicaSet', name: 'web-abc', uid: 'u1' }],
      annotations: { 'cert-manager.io/certificate-name': 'web-tls' },
    }))
    expect(certWithGcOwner?.displayText).toBe('Certificate/web-tls')
  })

  it('returns null for multiple controller ownerReferences and non-navigable target for Event or incomplete apiVersion', () => {
    expect(getSecretSource(secret({
      ownerReferences: [
        { apiVersion: 'external-secrets.io/v1', kind: 'ExternalSecret', name: 'a', controller: true, uid: 'u1' },
        { apiVersion: 'external-secrets.io/v1', kind: 'ExternalSecret', name: 'b', controller: true, uid: 'u2' },
      ],
      annotations: { 'cert-manager.io/certificate-name': 'should-not-fall-through' },
    }))).toBeNull()

    for (const ref of [
      { apiVersion: 'v1', kind: 'Event', name: 'ev-1', controller: true },
      { kind: 'ExternalSecret', name: 'db', controller: true },
    ]) {
      const src = getSecretSource(secret({ ownerReferences: [ref] }))
      expect(src?.displayText).toBe(`${ref.kind}/${ref.name}`)
      expect(src?.target).toBeNull()
    }
  })

  it('prefers Reflector and Replicator mirrors over inherited cert-manager annotations and rejects invalid mirrors', () => {
    const reflected = getSecretSource(secret({
      name: 'tls-copy',
      namespace: 'app',
      type: 'kubernetes.io/tls',
      annotations: {
        'reflector.v1.k8s.emberstack.com/reflects': 'platform/wildcard-tls',
        'cert-manager.io/certificate-name': 'wildcard-tls',
      },
    }))
    expect(reflected).toEqual({
      kind: 'Secret',
      label: 'platform/wildcard-tls',
      displayText: 'Secret/platform/wildcard-tls',
      target: { kind: 'secrets', group: '', namespace: 'platform', name: 'wildcard-tls' },
    })

    const sameNsReflected = getSecretSource(secret({
      name: 'tls-copy',
      namespace: 'platform',
      annotations: { 'reflector.v1.k8s.emberstack.com/reflects': 'platform/wildcard-tls' },
    }))
    expect(sameNsReflected?.displayText).toBe('Secret/wildcard-tls')
    expect(sameNsReflected?.target?.namespace).toBe('platform')

    const pullReplicated = getSecretSource(secret({
      namespace: 'prod-1',
      type: 'kubernetes.io/tls',
      annotations: {
        'cert-manager.io/certificate-name': 'source-tls',
        'replicator.v1.mittwald.de/replicate-from': 'cert-manager/source-tls',
      },
    }))
    expect(pullReplicated?.target).toEqual({ kind: 'secrets', group: '', namespace: 'cert-manager', name: 'source-tls' })

    const pushReplicated = getSecretSource(secret({
      namespace: 'prod-1',
      type: 'kubernetes.io/tls',
      annotations: {
        'cert-manager.io/certificate-name': 'shared-tls',
        'replicator.v1.mittwald.de/replicated-from-source': 'platform/shared-tls',
        'replicator.v1.mittwald.de/replicated-from-version': '12345',
      },
    }))
    expect(pushReplicated?.target).toEqual({ kind: 'secrets', group: '', namespace: 'platform', name: 'shared-tls' })

    for (const bad of ['app/self', ' platform/tls ', 'BAD_NS/name', 'ns/a/b']) {
      expect(getSecretSource(secret({
        name: 'self',
        namespace: 'app',
        annotations: { 'reflector.v1.k8s.emberstack.com/reflects': bad },
      }))).toBeNull()
    }
  })

  it('reads cert-manager Certificate annotation only and suppresses copied Secrets from known copying tools', () => {
    const fromAnno = getSecretSource(secret({
      type: 'kubernetes.io/tls',
      annotations: { 'cert-manager.io/certificate-name': 'api-tls' },
    }))
    expect(fromAnno).toEqual({
      kind: 'Certificate',
      label: 'api-tls',
      displayText: 'Certificate/api-tls',
      target: { kind: 'certificates', group: 'cert-manager.io', namespace: 'shop', name: 'api-tls' },
    })

    expect(getSecretSource(secret({
      type: 'kubernetes.io/tls',
      labels: { 'cert-manager.io/certificate-name': 'label-tls' },
    }))).toBeNull()
    expect(getSecretSource(secret({
      annotations: { 'cert-manager.io/certificate-name': 'not a valid/name' },
    }))).toBeNull()

    // Copied TLS Secrets carrying Kubed, Kyverno generate, Cilium secretsync, or malformed mirror metadata
    // must not fall back to a local Certificate of the inherited annotation name.
    const copyCases: Array<{ annotations?: Record<string, string>; labels?: Record<string, string> }> = [
      { annotations: { 'cert-manager.io/certificate-name': 'ingress-cert-staging', 'kubed.appscode.com/origin.namespace': 'cert-manager' } },
      { annotations: { 'cert-manager.io/certificate-name': 'wildcard' }, labels: { 'generate.kyverno.io/policy-name': 'sync-tls' } },
      { annotations: { 'cert-manager.io/certificate-name': 'web' }, labels: { 'secretsync.cilium.io/owning-secret-name': 'web-tls', 'secretsync.cilium.io/owning-secret-namespace': 'shop' } },
      { annotations: { 'cert-manager.io/certificate-name': 'ingress-cert-staging', 'reflector.v1.k8s.emberstack.com/reflects': 'BAD_NS/ingress-cert-staging' } },
    ]
    for (const copyMeta of copyCases) {
      expect(getSecretSource(secret({ namespace: 'cilium-secrets', type: 'kubernetes.io/tls', ...copyMeta }))).toBeNull()
    }
  })

  it('leaves out GitOps labels, ESO Merge/Orphan, ServiceAccount tokens, Helm storage, and sparse older-server rows', () => {
    for (const s of [
      secret({ type: 'kubernetes.io/service-account-token', annotations: { 'kubernetes.io/service-account.name': 'builder' } }),
      secret({ type: 'helm.sh/release.v1', labels: { owner: 'helm', name: 'traefik', version: '2' } }),
      secret({ type: 'Opaque', labels: { 'app.kubernetes.io/managed-by': 'Helm' }, annotations: { 'meta.helm.sh/release-name': 'app' } }),
      secret({ type: 'Opaque', labels: { 'argocd.argoproj.io/instance': 'shop', 'kustomize.toolkit.fluxcd.io/name': 'apps' } }),
      secret({ type: 'Opaque', labels: { 'reconcile.external-secrets.io/created-by': 'abc123' }, annotations: { 'reconcile.external-secrets.io/data-hash': 'deadbeef' } }),
      null,
      {},
    ]) {
      expect(getSecretSource(s)).toBeNull()
    }
    expect(getSecretSourceDisplayText({ metadata: { name: 'plain' } })).toBe('')
  })
})
