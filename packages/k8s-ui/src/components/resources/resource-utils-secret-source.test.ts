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
  it('prefers the unique controller ownerReference and counts extra non-controller owners', () => {
    const src = getSecretSource(secret({
      ownerReferences: [
        { apiVersion: 'apps/v1', kind: 'Deployment', name: 'extra', uid: 'u2' },
        { apiVersion: 'external-secrets.io/v1', kind: 'ExternalSecret', name: 'db-creds', controller: true, uid: 'u1' },
      ],
      annotations: { 'cert-manager.io/certificate-name': 'ignored-cert' },
    }))
    expect(src).toEqual({
      kind: 'ExternalSecret',
      name: 'db-creds',
      group: 'external-secrets.io',
      prefix: 'ExternalSecret/',
      label: 'db-creds',
      displayText: 'ExternalSecret/db-creds +1',
      extraCount: 1,
      allOwners: ['ExternalSecret/db-creds', 'Deployment/extra'],
      navigable: true,
    })
  })

  it('uses a sole non-controller ownerReference', () => {
    const src = getSecretSource(secret({
      ownerReferences: [{ apiVersion: 'bitnami.com/v1alpha1', kind: 'SealedSecret', name: 'sealed-db', uid: 'u1' }],
    }))
    expect(src?.displayText).toBe('SealedSecret/sealed-db')
    expect(src?.group).toBe('bitnami.com')
    expect(src?.navigable).toBe(true)
  })

  it('reports multiple owners as non-navigable when there is no unique controller', () => {
    const noCtrl = getSecretSource(secret({
      ownerReferences: [
        { apiVersion: 'apps/v1', kind: 'Deployment', name: 'a', uid: 'u1' },
        { apiVersion: 'apps/v1', kind: 'Deployment', name: 'b', uid: 'u2' },
      ],
      annotations: { 'cert-manager.io/certificate-name': 'should-not-fall-through' },
    }))
    expect(noCtrl).toEqual({
      kind: '',
      name: '',
      label: '2 owners',
      displayText: '2 owners',
      allOwners: ['Deployment/a', 'Deployment/b'],
      navigable: false,
    })

    const twoCtrls = getSecretSource(secret({
      ownerReferences: [
        { apiVersion: 'apps/v1', kind: 'Deployment', name: 'a', controller: true, uid: 'u1' },
        { apiVersion: 'apps/v1', kind: 'Deployment', name: 'b', controller: true, uid: 'u2' },
      ],
    }))
    expect(twoCtrls?.displayText).toBe('2 owners')
    expect(twoCtrls?.navigable).toBe(false)
  })

  it('keeps Event and missing/malformed apiVersion ownerReferences non-navigable without falling through', () => {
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
      ownerReferences: [{ kind: 'ServiceAccount', name: 'sa', controller: true, uid: 'e3' }],
    }))
    expect(missingApiVersionCore?.group).toBe('')
    expect(missingApiVersionCore?.navigable).toBe(true)

    const malformed = getSecretSource(secret({
      ownerReferences: [{ apiVersion: 'a/b/c', kind: 'Widget', name: 'w', controller: true, uid: 'e4' }],
    }))
    expect(malformed?.displayText).toBe('Widget/w')
    expect(malformed?.navigable).toBe(false)
  })

  it('prefers Reflector mirror over copied cert-manager annotation and rejects invalid or self-referencing mirrors', () => {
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
      explicitNamespace: 'platform',
      prefix: 'Secret/',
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
    expect(sameNsReflected?.explicitNamespace).toBe('platform')

    // Self-reference and invalid DNS names are ignored.
    expect(getSecretSource(secret({
      name: 'self',
      namespace: 'app',
      annotations: { 'reflector.v1.k8s.emberstack.com/reflects': 'app/self' },
    }))).toBeNull()
    expect(getSecretSource(secret({
      annotations: { 'reflector.v1.k8s.emberstack.com/reflects': 'BAD_NS/name' },
    }))).toBeNull()
    expect(getSecretSource(secret({
      annotations: { 'reflector.v1.k8s.emberstack.com/reflects': 'ns/a/b' },
    }))).toBeNull()
  })

  it('reads cert-manager Certificate annotation (falling back to label) and rejects invalid names', () => {
    const fromAnno = getSecretSource(secret({
      type: 'kubernetes.io/tls',
      annotations: { 'cert-manager.io/certificate-name': 'api-tls' },
      labels: { 'cert-manager.io/certificate-name': 'other-tls' },
    }))
    expect(fromAnno?.displayText).toBe('Certificate/api-tls')
    expect(fromAnno?.group).toBe('cert-manager.io')

    const fromLabel = getSecretSource(secret({
      type: 'kubernetes.io/tls',
      labels: { 'cert-manager.io/certificate-name': 'label-tls' },
    }))
    expect(fromLabel?.displayText).toBe('Certificate/label-tls')

    expect(getSecretSource(secret({
      annotations: { 'cert-manager.io/certificate-name': 'not a valid/name' },
    }))).toBeNull()
  })

  it('reads ServiceAccount token annotation only for service-account-token Secrets', () => {
    const token = getSecretSource(secret({
      type: 'kubernetes.io/service-account-token',
      annotations: { 'kubernetes.io/service-account.name': 'builder' },
    }))
    expect(token?.displayText).toBe('ServiceAccount/builder')
    expect(token?.group).toBe('')
    expect(token?.navigable).toBe(true)

    expect(getSecretSource(secret({
      type: 'Opaque',
      annotations: { 'kubernetes.io/service-account.name': 'builder' },
    }))).toBeNull()
  })

  it('reads Helm release storage Secrets as non-navigable and excludes GitOps-managed app Secrets', () => {
    const helmStorage = getSecretSource(secret({
      type: 'helm.sh/release.v1',
      labels: { owner: 'helm', name: 'traefik', version: '2' },
    }))
    expect(helmStorage?.displayText).toBe('Helm/traefik')
    expect(helmStorage?.navigable).toBe(false)

    const helmNoName = getSecretSource(secret({
      type: 'helm.sh/release.v1',
      labels: { owner: 'helm' },
    }))
    expect(helmNoName?.displayText).toBe('Helm')

    // Regular app Secrets managed by Helm/Argo/Flux or ESO Merge/Orphan stay empty.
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
  })

  it('handles older-server or sparse objects safely', () => {
    expect(getSecretSource(null)).toBeNull()
    expect(getSecretSource({})).toBeNull()
    expect(getSecretSource({ metadata: { name: 'plain', namespace: 'shop' } })).toBeNull()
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

  it('refuses unknown, ambiguous, or non-gettable kinds and defers CRDs until discovery loads', () => {
    const missing = getSecretSource(secret({ ownerReferences: [{ apiVersion: 'gone.io/v1', kind: 'Ghost', name: 'x', controller: true }] }))!
    const dup = getSecretSource(secret({ ownerReferences: [{ apiVersion: 'ambiguous.io/v1', kind: 'Dup', name: 'x', controller: true }] }))!
    const noGet = getSecretSource(secret({ ownerReferences: [{ apiVersion: 'readonly.io/v1', kind: 'NoGet', name: 'x', controller: true }] }))!
    const cm = getSecretSource(secret({ annotations: { 'cert-manager.io/certificate-name': 'a' } }))!
    const sa = getSecretSource(secret({ type: 'kubernetes.io/service-account-token', annotations: { 'kubernetes.io/service-account.name': 'bot' } }))!

    expect(resolveSecretSourceTarget(missing, 'shop', index)).toBeNull()
    expect(resolveSecretSourceTarget(dup, 'shop', index)).toBeNull()
    expect(resolveSecretSourceTarget(noGet, 'shop', index)).toBeNull()
    expect(resolveSecretSourceTarget(cm, 'shop', buildAPIResourceIndex([]))).toBeNull()
    expect(resolveSecretSourceTarget(sa, 'shop', buildAPIResourceIndex([]))).toEqual({ kind: 'serviceaccounts', group: '', namespace: 'shop', name: 'bot' })
  })
})
