import { describe, expect, it } from 'vitest'
import type { APIResource } from '../../types'
import {
  buildAPIResourceIndex,
  getSecretSource,
  getSecretSourceDisplayText,
  resolveSecretSourceTarget,
} from './resource-utils-secret-source'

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
  it('uses a unique controller ownerReference ahead of producer annotations', () => {
    const src = getSecretSource(secret({
      ownerReferences: [
        { apiVersion: 'apps/v1', kind: 'ReplicaSet', name: 'consumer-rs', uid: 'u2' },
        { apiVersion: 'external-secrets.io/v1', kind: 'ExternalSecret', name: 'db-creds', controller: true, uid: 'u1' },
      ],
      annotations: { 'cert-manager.io/certificate-name': 'ignored-cert' },
    }))
    expect(src).toEqual({
      kind: 'ExternalSecret',
      name: 'db-creds',
      group: 'external-secrets.io',
      label: 'db-creds',
      displayText: 'ExternalSecret/db-creds',
      navigable: true,
    })
  })

  it('ignores non-controller ownerReferences such as CSI driver workload GC links', () => {
    // Secrets Store CSI driver attaches a non-controller ownerRef to the consuming
    // ReplicaSet/Pod for garbage collection; that workload does not produce the Secret.
    expect(getSecretSource(secret({
      ownerReferences: [{ apiVersion: 'apps/v1', kind: 'ReplicaSet', name: 'web-abc', uid: 'u1' }],
    }))).toBeNull()

    // Non-controller ownerRef still allows a documented producer annotation to answer.
    const certWithGcOwner = getSecretSource(secret({
      ownerReferences: [{ apiVersion: 'apps/v1', kind: 'ReplicaSet', name: 'web-abc', uid: 'u1' }],
      annotations: { 'cert-manager.io/certificate-name': 'web-tls' },
    }))
    expect(certWithGcOwner?.displayText).toBe('Certificate/web-tls')
  })

  it('returns null when multiple controller ownerReferences exist instead of guessing or falling through', () => {
    expect(getSecretSource(secret({
      ownerReferences: [
        { apiVersion: 'external-secrets.io/v1', kind: 'ExternalSecret', name: 'a', controller: true, uid: 'u1' },
        { apiVersion: 'external-secrets.io/v1', kind: 'ExternalSecret', name: 'b', controller: true, uid: 'u2' },
      ],
      annotations: { 'cert-manager.io/certificate-name': 'should-not-fall-through' },
    }))).toBeNull()
  })

  it('keeps Event and missing/malformed apiVersion controller references non-navigable', () => {
    const eventOwner = getSecretSource(secret({
      ownerReferences: [{ apiVersion: 'v1', kind: 'Event', name: 'ev-1', controller: true, uid: 'e1' }],
    }))
    expect(eventOwner?.displayText).toBe('Event/ev-1')
    expect(eventOwner?.navigable).toBe(false)

    const missingApiVersionCrd = getSecretSource(secret({
      ownerReferences: [{ kind: 'ExternalSecret', name: 'db', controller: true, uid: 'e2' }],
    }))
    expect(missingApiVersionCrd?.displayText).toBe('ExternalSecret/db')
    expect(missingApiVersionCrd?.navigable).toBe(false)

    const missingApiVersionCore = getSecretSource(secret({
      ownerReferences: [{ kind: 'Pod', name: 'worker', controller: true, uid: 'e3' }],
    }))
    expect(missingApiVersionCore?.group).toBe('')
    expect(missingApiVersionCore?.navigable).toBe(true)

    const malformed = getSecretSource(secret({
      ownerReferences: [{ apiVersion: 'a/b/c', kind: 'Widget', name: 'w', controller: true, uid: 'e4' }],
    }))
    expect(malformed?.displayText).toBe('Widget/w')
    expect(malformed?.navigable).toBe(false)
  })

  it('prefers Reflector mirror over copied cert-manager annotation and rejects malformed, padded, or self-referencing mirrors', () => {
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
      name: 'wildcard-tls',
      group: '',
      namespace: 'platform',
      label: 'platform/wildcard-tls',
      displayText: 'Secret/platform/wildcard-tls',
      navigable: true,
    })

    const sameNsReflected = getSecretSource(secret({
      name: 'tls-copy',
      namespace: 'platform',
      annotations: { 'reflector.v1.k8s.emberstack.com/reflects': 'platform/wildcard-tls' },
    }))
    expect(sameNsReflected?.displayText).toBe('Secret/wildcard-tls')
    expect(sameNsReflected?.namespace).toBe('platform')

    // Self-reference, whitespace-padded, and invalid DNS names are rejected.
    expect(getSecretSource(secret({
      name: 'self',
      namespace: 'app',
      annotations: { 'reflector.v1.k8s.emberstack.com/reflects': 'app/self' },
    }))).toBeNull()
    expect(getSecretSource(secret({
      annotations: { 'reflector.v1.k8s.emberstack.com/reflects': ' platform/tls ' },
    }))).toBeNull()
    expect(getSecretSource(secret({
      annotations: { 'reflector.v1.k8s.emberstack.com/reflects': 'BAD_NS/name' },
    }))).toBeNull()
    expect(getSecretSource(secret({
      annotations: { 'reflector.v1.k8s.emberstack.com/reflects': 'ns/a/b' },
    }))).toBeNull()
  })

  it('reads cert-manager Certificate annotation only, resolves Replicator mirrors ahead of it, and suppresses copied Secrets', () => {
    const fromAnno = getSecretSource(secret({
      type: 'kubernetes.io/tls',
      annotations: { 'cert-manager.io/certificate-name': 'api-tls' },
    }))
    expect(fromAnno?.displayText).toBe('Certificate/api-tls')
    expect(fromAnno?.group).toBe('cert-manager.io')

    // cert-manager writes certificate-name as an annotation, not a label.
    expect(getSecretSource(secret({
      type: 'kubernetes.io/tls',
      labels: { 'cert-manager.io/certificate-name': 'label-tls' },
    }))).toBeNull()

    expect(getSecretSource(secret({
      annotations: { 'cert-manager.io/certificate-name': 'not a valid/name' },
    }))).toBeNull()

    // Documented kubernetes-replicator pull annotation resolves to the source Secret
    // both with and without an inherited cert-manager annotation.
    const replicated = getSecretSource(secret({
      namespace: 'prod-1',
      type: 'kubernetes.io/tls',
      annotations: {
        'replicator.v1.mittwald.de/replicate-from': 'cert-manager/source-tls',
      },
    }))
    expect(replicated).toEqual({
      kind: 'Secret',
      name: 'source-tls',
      group: '',
      namespace: 'cert-manager',
      label: 'cert-manager/source-tls',
      displayText: 'Secret/cert-manager/source-tls',
      navigable: true,
    })
    const replicatedTls = getSecretSource(secret({
      namespace: 'prod-1',
      type: 'kubernetes.io/tls',
      annotations: {
        'cert-manager.io/certificate-name': 'source-tls',
        'replicator.v1.mittwald.de/replicate-from': 'cert-manager/source-tls',
      },
    }))
    expect(replicatedTls?.displayText).toBe('Secret/cert-manager/source-tls')
    expect(replicatedTls?.namespace).toBe('cert-manager')

    // Push-replicated Secrets carry replicated-from-source alongside replicated-from-version.
    const pushReplicated = getSecretSource(secret({
      namespace: 'prod-1',
      type: 'kubernetes.io/tls',
      annotations: {
        'cert-manager.io/certificate-name': 'shared-tls',
        'replicator.v1.mittwald.de/replicated-from-source': 'platform/shared-tls',
        'replicator.v1.mittwald.de/replicated-from-version': '12345',
      },
    }))
    expect(pushReplicated).toEqual({
      kind: 'Secret',
      name: 'shared-tls',
      group: '',
      namespace: 'platform',
      label: 'platform/shared-tls',
      displayText: 'Secret/platform/shared-tls',
      navigable: true,
    })
    expect(resolveSecretSourceTarget(pushReplicated!, 'prod-1', buildAPIResourceIndex([
      { group: '', version: 'v1', kind: 'Secret', name: 'secrets', namespaced: true, isCrd: false, verbs: ['get', 'list'] },
    ]))).toEqual({ kind: 'secrets', group: '', namespace: 'platform', name: 'shared-tls' })

    // Copied TLS Secrets carrying Kubed or malformed mirror metadata must not
    // fall back to a local Certificate of the inherited annotation name.
    expect(getSecretSource(secret({
      namespace: 'kube-prometheus-stack',
      type: 'kubernetes.io/tls',
      annotations: {
        'cert-manager.io/certificate-name': 'ingress-cert-staging',
        'kubed.appscode.com/origin.namespace': 'cert-manager',
      },
    }))).toBeNull()
    expect(getSecretSource(secret({
      namespace: 'app',
      type: 'kubernetes.io/tls',
      annotations: {
        'cert-manager.io/certificate-name': 'ingress-cert-staging',
        'reflector.v1.k8s.emberstack.com/reflects': 'BAD_NS/ingress-cert-staging',
      },
    }))).toBeNull()
  })

  it('leaves out GitOps labels, ESO Merge/Orphan, ServiceAccount tokens, Helm storage, and sparse older-server rows', () => {
    expect(getSecretSource(secret({
      type: 'kubernetes.io/service-account-token',
      annotations: { 'kubernetes.io/service-account.name': 'builder' },
    }))).toBeNull()
    expect(getSecretSource(secret({
      type: 'helm.sh/release.v1',
      labels: { owner: 'helm', name: 'traefik', version: '2' },
    }))).toBeNull()
    expect(getSecretSource(secret({
      type: 'Opaque',
      labels: { 'app.kubernetes.io/managed-by': 'Helm' },
      annotations: { 'meta.helm.sh/release-name': 'app' },
    }))).toBeNull()
    expect(getSecretSource(secret({
      type: 'Opaque',
      labels: { 'argocd.argoproj.io/instance': 'shop', 'kustomize.toolkit.fluxcd.io/name': 'apps' },
    }))).toBeNull()
    expect(getSecretSource(secret({
      type: 'Opaque',
      labels: { 'reconcile.external-secrets.io/created-by': 'abc123' },
      annotations: { 'reconcile.external-secrets.io/data-hash': 'deadbeef' },
    }))).toBeNull()
    expect(getSecretSource(null)).toBeNull()
    expect(getSecretSource({})).toBeNull()
    expect(getSecretSourceDisplayText({ metadata: { name: 'plain' } })).toBe('')
  })
})

describe('resolveSecretSourceTarget', () => {
  const resources: APIResource[] = [
    { group: '', version: 'v1', kind: 'Secret', name: 'secrets', namespaced: true, isCrd: false, verbs: ['get', 'list'] },
    { group: 'cert-manager.io', version: 'v1', kind: 'Certificate', name: 'certificates', namespaced: true, isCrd: true, verbs: ['get', 'list'] },
    { group: 'networking.internal.knative.dev', version: 'v1alpha1', kind: 'Certificate', name: 'certificates', namespaced: true, isCrd: true, verbs: ['get', 'list'] },
    { group: 'cert-manager.io', version: 'v1', kind: 'ClusterIssuer', name: 'clusterissuers', namespaced: false, isCrd: true, verbs: ['get', 'list'] },
    { group: 'ambiguous.io', version: 'v1', kind: 'Dup', name: 'dups-a', namespaced: true, isCrd: true, verbs: ['get'] },
    { group: 'ambiguous.io', version: 'v1', kind: 'Dup', name: 'dups-b', namespaced: true, isCrd: true, verbs: ['get'] },
    { group: 'readonly.io', version: 'v1', kind: 'NoGet', name: 'nogets', namespaced: true, isCrd: true, verbs: ['list'] },
    { group: 'readonly.io', version: 'v1', kind: 'EmptyVerbs', name: 'emptyverbs', namespaced: true, isCrd: true, verbs: [] },
  ]
  const index = buildAPIResourceIndex(resources)

  it('disambiguates colliding kinds by exact API group and clears namespace for cluster-scoped kinds', () => {
    expect(index.collidingKinds.has('Certificate')).toBe(true)
    const cm = getSecretSource(secret({ annotations: { 'cert-manager.io/certificate-name': 'a' } }))!
    const kn = getSecretSource(secret({ ownerReferences: [{ apiVersion: 'networking.internal.knative.dev/v1alpha1', kind: 'Certificate', name: 'b', controller: true }] }))!
    const ci = getSecretSource(secret({ ownerReferences: [{ apiVersion: 'cert-manager.io/v1', kind: 'ClusterIssuer', name: 'ca', controller: true }] }))!

    expect(resolveSecretSourceTarget(cm, 'shop', index)).toEqual({ kind: 'certificates', group: 'cert-manager.io', namespace: 'shop', name: 'a' })
    expect(resolveSecretSourceTarget(kn, 'shop', index)).toEqual({ kind: 'certificates', group: 'networking.internal.knative.dev', namespace: 'shop', name: 'b' })
    expect(resolveSecretSourceTarget(ci, 'shop', index)).toEqual({ kind: 'clusterissuers', group: 'cert-manager.io', namespace: '', name: 'ca' })
  })

  it('refuses unknown, ambiguous, or non-gettable kinds (including empty verbs) and defers CRDs until discovery loads', () => {
    const missing = getSecretSource(secret({ ownerReferences: [{ apiVersion: 'gone.io/v1', kind: 'Ghost', name: 'x', controller: true }] }))!
    const dup = getSecretSource(secret({ ownerReferences: [{ apiVersion: 'ambiguous.io/v1', kind: 'Dup', name: 'x', controller: true }] }))!
    const noGet = getSecretSource(secret({ ownerReferences: [{ apiVersion: 'readonly.io/v1', kind: 'NoGet', name: 'x', controller: true }] }))!
    const emptyVerbs = getSecretSource(secret({ ownerReferences: [{ apiVersion: 'readonly.io/v1', kind: 'EmptyVerbs', name: 'x', controller: true }] }))!
    const cm = getSecretSource(secret({ annotations: { 'cert-manager.io/certificate-name': 'a' } }))!
    const reflected = getSecretSource(secret({ annotations: { 'reflector.v1.k8s.emberstack.com/reflects': 'platform/tls' } }))!

    expect(resolveSecretSourceTarget(missing, 'shop', index)).toBeNull()
    expect(resolveSecretSourceTarget(dup, 'shop', index)).toBeNull()
    expect(resolveSecretSourceTarget(noGet, 'shop', index)).toBeNull()
    expect(resolveSecretSourceTarget(emptyVerbs, 'shop', index)).toBeNull()
    expect(resolveSecretSourceTarget(cm, 'shop', buildAPIResourceIndex([]))).toBeNull()
    expect(resolveSecretSourceTarget(reflected, 'shop', buildAPIResourceIndex([]))).toEqual({ kind: 'secrets', group: '', namespace: 'platform', name: 'tls' })
  })
})
