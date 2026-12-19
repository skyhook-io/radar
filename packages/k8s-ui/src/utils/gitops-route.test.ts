import { describe, it, expect } from 'vitest'
import {
  gitOpsDetailTargetForOwner,
  gitOpsRouteForKind,
  gitOpsRouteForOwner,
  gitOpsRouteForResource,
  isSveltosDetailRouteTarget,
  sveltosDrawerTargetForResource,
  sveltosIssueGitOpsTarget,
} from './gitops-route'

describe('gitOpsRouteForOwner', () => {
  it('routes to detail URL for Argo with known namespace', () => {
    expect(gitOpsRouteForOwner({ tool: 'argocd', kind: 'applications', namespace: 'argocd', name: 'guestbook' }))
      .toBe('/gitops/detail/applications/argocd/guestbook')
  })
  it('routes to fleet when Argo namespace is unknown (bare instance label)', () => {
    expect(gitOpsRouteForOwner({ tool: 'argocd', kind: 'applications', namespace: '', name: 'guestbook' }))
      .toBe('/gitops')
  })
  it('routes Flux Kustomization owners with their namespace', () => {
    expect(gitOpsRouteForOwner({ tool: 'fluxcd', kind: 'kustomizations', namespace: 'flux-system', name: 'podinfo' }))
      .toBe('/gitops/detail/kustomizations/flux-system/podinfo')
  })
  it('routes Flux HelmRelease owners', () => {
    expect(gitOpsRouteForOwner({ tool: 'fluxcd', kind: 'helmreleases', namespace: 'flux-system', name: 'podinfo' }))
      .toBe('/gitops/detail/helmreleases/flux-system/podinfo')
  })
  it('encodes path components', () => {
    expect(gitOpsRouteForOwner({ tool: 'fluxcd', kind: 'kustomizations', namespace: 'has space', name: 'a/b' }))
      .toBe('/gitops/detail/kustomizations/has%20space/a%2Fb')
  })
})

describe('gitOpsRouteForResource', () => {
  const mk = (api: string, kind: string, ns = 'x', name = 'y') => ({
    apiVersion: api, kind, metadata: { namespace: ns, name },
  })

  it('routes Argo CRs (Application/ApplicationSet/AppProject)', () => {
    expect(gitOpsRouteForResource(mk('argoproj.io/v1alpha1', 'Application', 'argocd', 'app')))
      .toBe('/gitops/detail/applications/argocd/app')
    expect(gitOpsRouteForResource(mk('argoproj.io/v1alpha1', 'ApplicationSet', 'argocd', 'set')))
      .toBe('/gitops/detail/applicationsets/argocd/set')
    expect(gitOpsRouteForResource(mk('argoproj.io/v1alpha1', 'AppProject', 'argocd', 'proj')))
      .toBe('/gitops/detail/appprojects/argocd/proj')
  })

  it('routes Flux reconcilers (Kustomization/HelmRelease)', () => {
    expect(gitOpsRouteForResource(mk('kustomize.toolkit.fluxcd.io/v1', 'Kustomization', 'flux-system', 'k')))
      .toBe('/gitops/detail/kustomizations/flux-system/k')
    expect(gitOpsRouteForResource(mk('helm.toolkit.fluxcd.io/v2', 'HelmRelease', 'flux-system', 'hr')))
      .toBe('/gitops/detail/helmreleases/flux-system/hr')
  })

  // Source CRs are *not* portals — the resource drawer renders them better.
  // If this ever flips, also update pkg/gitops/tree/graph.go classifyGitOpsKind
  // and web/src/components/gitops/GitOpsView.tsx isGitOpsDetailRef.
  it('returns null for Flux source CRs (drawer-only)', () => {
    expect(gitOpsRouteForResource(mk('source.toolkit.fluxcd.io/v1', 'GitRepository'))).toBeNull()
    expect(gitOpsRouteForResource(mk('source.toolkit.fluxcd.io/v1', 'HelmRepository'))).toBeNull()
    expect(gitOpsRouteForResource(mk('source.toolkit.fluxcd.io/v1beta2', 'OCIRepository'))).toBeNull()
    expect(gitOpsRouteForResource(mk('source.toolkit.fluxcd.io/v1beta2', 'Bucket'))).toBeNull()
    expect(gitOpsRouteForResource(mk('source.toolkit.fluxcd.io/v1', 'HelmChart'))).toBeNull()
  })

  it('returns null for ordinary K8s resources', () => {
    expect(gitOpsRouteForResource(mk('apps/v1', 'Deployment'))).toBeNull()
    expect(gitOpsRouteForResource(mk('v1', 'Service'))).toBeNull()
    expect(gitOpsRouteForResource(mk('v1', 'Pod'))).toBeNull()
  })

  it('returns null on malformed input', () => {
    expect(gitOpsRouteForResource(null)).toBeNull()
    expect(gitOpsRouteForResource(undefined)).toBeNull()
    expect(gitOpsRouteForResource({})).toBeNull()
    expect(gitOpsRouteForResource({ kind: 'Application' })).toBeNull() // no apiVersion → no group
  })

  it('distinguishes name collisions by group', () => {
    // Knative Service vs core Service — not a portal kind, but pins behavior.
    expect(gitOpsRouteForResource(mk('serving.knative.dev/v1', 'Service'))).toBeNull()
    // A hypothetical "Application" CR in another group must not portal.
    expect(gitOpsRouteForResource(mk('example.com/v1', 'Application'))).toBeNull()
  })
})

describe('gitOpsRouteForKind', () => {
  it('uses an available group to reject foreign same-named CRDs', () => {
    expect(gitOpsRouteForKind('Application', 'default', 'demo', 'argoproj.io'))
      .toBe('/gitops/detail/applications/default/demo')
    expect(gitOpsRouteForKind('Application', 'default', 'demo', 'example.com')).toBeNull()
  })

  it('retains the kind-only fallback for callers without group evidence', () => {
    expect(gitOpsRouteForKind('Application', 'default', 'demo'))
      .toBe('/gitops/detail/applications/default/demo')
  })

  it('retains the fallback for an unresolved historical lane with an empty placeholder group', () => {
    expect(gitOpsRouteForKind('HelmRelease', 'flux-system', 'demo', '', false))
      .toBe('/gitops/detail/helmreleases/flux-system/demo')
    expect(gitOpsRouteForKind('HelmRelease', 'flux-system', 'demo', '', true)).toBeNull()
  })

  it('routes SveltosCluster to the Sveltos cluster detail page when namespaced', () => {
    expect(gitOpsRouteForResource({
      apiVersion: 'lib.projectsveltos.io/v1beta1',
      kind: 'SveltosCluster',
      metadata: { namespace: 'fleet', name: 'spoke-1' },
    })).toBe('/gitops/detail/sveltosclusters/fleet/spoke-1?apiGroup=lib.projectsveltos.io')
    expect(gitOpsRouteForResource({
      apiVersion: 'lib.projectsveltos.io/v1beta1',
      kind: 'SveltosCluster',
      metadata: { namespace: '', name: 'spoke-1' },
    })).toBeNull()
  })
})

describe('sveltosIssueGitOpsTarget', () => {
  const profileIssue = {
    group: 'config.projectsveltos.io',
    kind: 'ClusterProfile',
    namespace: '',
    name: 'baseline',
    count: 3,
    diagnostic_context: {
      facts: [{
        type: 'sveltos_affected_clusters',
        refs: [
          { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-1' },
          { group: 'cluster.x-k8s.io', kind: 'Cluster', namespace: 'fleet', name: 'capi-1' },
        ],
      }],
    },
  }

  it('opens the profile detail page pinned to ?target= when clicking an affected cluster', () => {
    expect(sveltosIssueGitOpsTarget(
      { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-1' },
      profileIssue,
    )).toEqual({ kind: 'ClusterProfile', group: 'config.projectsveltos.io', namespace: undefined, name: 'baseline', target: 'fleet/spoke-1' })

    expect(sveltosIssueGitOpsTarget(
      { group: 'cluster.x-k8s.io', kind: 'Cluster', namespace: 'fleet', name: 'capi-1' },
      { ...profileIssue, kind: 'Profile', namespace: 'fleet', name: 'team-a' },
    )).toEqual({ kind: 'Profile', group: 'config.projectsveltos.io', namespace: 'fleet', name: 'team-a', target: 'capi:fleet/capi-1' })
  })

  it('pins ?target= on subject click when a single target is affected, and opens unpinned for multi-target issues', () => {
    expect(sveltosIssueGitOpsTarget(
      { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'baseline' },
      profileIssue,
    )).toEqual({ kind: 'ClusterProfile', group: 'config.projectsveltos.io', namespace: undefined, name: 'baseline' })

    expect(sveltosIssueGitOpsTarget(
      { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'baseline' },
      {
        ...profileIssue,
        count: 1,
        diagnostic_context: {
          facts: [{
            type: 'sveltos_affected_clusters',
            refs: [{ group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-1' }],
          }],
        },
      },
    )).toEqual({ kind: 'ClusterProfile', group: 'config.projectsveltos.io', namespace: undefined, name: 'baseline', target: 'fleet/spoke-1' })
  })

  it('produces structured targets via sveltosIssueGitOpsTarget, sveltosDrawerTargetForResource, and gitOpsDetailTargetForOwner', () => {
    expect(sveltosIssueGitOpsTarget(
      { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-1' },
      profileIssue,
    )).toEqual({
      group: 'config.projectsveltos.io',
      kind: 'ClusterProfile',
      namespace: undefined,
      name: 'baseline',
      target: 'fleet/spoke-1',
    })

    expect(sveltosDrawerTargetForResource({
      apiVersion: 'config.projectsveltos.io/v1beta1',
      kind: 'ClusterProfile',
      metadata: { name: 'baseline' },
    })).toEqual({
      group: 'config.projectsveltos.io',
      kind: 'ClusterProfile',
      namespace: undefined,
      name: 'baseline',
    })

    expect(sveltosDrawerTargetForResource({
      apiVersion: 'lib.projectsveltos.io/v1beta1',
      kind: 'SveltosCluster',
      metadata: { namespace: 'fleet', name: 'spoke-1' },
    })).toEqual({
      group: 'lib.projectsveltos.io',
      kind: 'SveltosCluster',
      namespace: 'fleet',
      name: 'spoke-1',
    })

    expect(gitOpsDetailTargetForOwner({
      tool: 'argocd',
      kind: 'applications',
      namespace: 'argocd',
      name: 'guestbook',
    })).toEqual({
      group: 'argoproj.io',
      kind: 'applications',
      namespace: 'argocd',
      name: 'guestbook',
    })
    expect(gitOpsDetailTargetForOwner({
      tool: 'argocd',
      kind: 'applications',
      namespace: '',
      name: 'guestbook',
    })).toBeNull()
  })

  it('scopes isSveltosDetailRouteTarget to Sveltos targets only and excludes Argo CD, Flux, and group-less Cluster', () => {
    expect(isSveltosDetailRouteTarget({ kind: 'ClusterProfile', group: 'config.projectsveltos.io' })).toBe(true)
    expect(isSveltosDetailRouteTarget({ kind: 'profiles', group: 'config.projectsveltos.io' })).toBe(true)
    expect(isSveltosDetailRouteTarget({ kind: 'SveltosCluster', group: 'lib.projectsveltos.io' })).toBe(true)
    expect(isSveltosDetailRouteTarget({ kind: 'Cluster', group: 'cluster.x-k8s.io' })).toBe(true)
    expect(isSveltosDetailRouteTarget({ kind: 'ClusterProfile' })).toBe(true)

    expect(isSveltosDetailRouteTarget({ kind: 'Application', group: 'argoproj.io' })).toBe(false)
    expect(isSveltosDetailRouteTarget({ kind: 'applications', group: 'argoproj.io' })).toBe(false)
    expect(isSveltosDetailRouteTarget({ kind: 'Kustomization', group: 'kustomize.toolkit.fluxcd.io' })).toBe(false)
    expect(isSveltosDetailRouteTarget({ kind: 'HelmRelease', group: 'helm.toolkit.fluxcd.io' })).toBe(false)
    expect(isSveltosDetailRouteTarget({ kind: 'Cluster', group: 'postgresql.cnpg.io' })).toBe(false)
    expect(isSveltosDetailRouteTarget({ kind: 'Cluster' })).toBe(false)
  })

  it('pins ?target= when clicking an affected profile inside a SveltosCluster issue, and opens cluster detail for the cluster itself', () => {
    const clusterIssue = {
      group: 'lib.projectsveltos.io',
      kind: 'SveltosCluster',
      namespace: 'fleet',
      name: 'spoke-down',
    }
    expect(sveltosIssueGitOpsTarget(
      { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'baseline' },
      clusterIssue,
    )).toEqual({ kind: 'ClusterProfile', group: 'config.projectsveltos.io', namespace: undefined, name: 'baseline', target: 'fleet/spoke-down' })

    expect(sveltosIssueGitOpsTarget(clusterIssue, clusterIssue))
      .toEqual({ kind: 'SveltosCluster', group: 'lib.projectsveltos.io', namespace: 'fleet', name: 'spoke-down' })
  })
})
