import { describe, expect, it } from 'vitest'
import { ownerLookup, type VulnerabilityWorkloadOwner } from '../../api/vulnerabilities'
import { managerLabel, ownerTip, shortRepo, uncheckedReadsText } from './owner'

const helm: VulnerabilityWorkloadOwner = {
  kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web',
  manager: { tool: 'helm', kind: 'HelmRelease', namespace: 'shop', name: 'web', chart: 'web-1.2.0' },
  team: 'payments', teamFrom: 'workload',
}

describe('owner', () => {
  it('finds a workload by its identity, whatever its container', () => {
    const find = ownerLookup([helm])
    expect(find({ kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' })).toBe(helm)
    expect(find({ kind: 'Deployment', group: 'apps', namespace: 'other', name: 'web' })).toBeUndefined()
  })

  it('shortens repository addresses for a cell', () => {
    expect(shortRepo('https://github.com/acme/deploy.git')).toBe('github.com/acme/deploy')
    expect(shortRepo('git@github.com:acme/deploy.git')).toBe('github.com/acme/deploy')
    expect(shortRepo('ssh://git@github.com/acme/fleet')).toBe('git@github.com/acme/fleet')
  })

  it("names a Flux Operator ResourceSet", () => {
    expect(managerLabel({ tool: 'fluxcd', kind: 'ResourceSet', group: 'fluxcd.controlplane.io', namespace: 'flux-system', name: 'tenants' })).toBe('Flux ResourceSet')
    expect(uncheckedReadsText([{ kind: 'ResourceSet', group: 'fluxcd.controlplane.io' }])).toContain('Flux ResourceSets')
  })

  it('says what Radar knows and nothing when it knows nothing', () => {
    expect(ownerTip(helm)).toBe('Deployed by Helm release shop/web, chart web-1.2.0. Team payments.')
    expect(ownerTip({ ...helm, manager: { tool: 'argocd', kind: 'Application', group: 'argoproj.io', namespace: 'argocd', name: 'shop', sources: [{ repo: 'https://github.com/acme/deploy.git', path: 'apps' }] }, team: undefined }))
      .toBe('Deployed by Argo CD Application argocd/shop, from github.com/acme/deploy (apps).')
    expect(ownerTip({ ...helm, team: undefined, manager: { tool: 'argocd', kind: 'Application', group: 'argoproj.io', namespace: 'argocd', name: 'shop', shared: true, sources: [{ repo: 'https://charts.example.com' }, { repo: 'https://github.com/acme/deploy.git', path: 'apps' }] } }))
      .toBe('Deployed by Argo CD Application argocd/shop, from charts.example.com, github.com/acme/deploy (apps). More than one Argo CD or Flux object manages it.')
    expect(ownerTip({ ...helm, manager: undefined, team: undefined, managerUnknown: true })).toBe("Radar couldn't tell what deploys it.")
    expect(ownerTip(undefined)).toBeUndefined()
    expect(ownerTip({ ...helm, team: undefined, manager: { tool: 'sveltos', kind: 'ClusterProfile', namespace: '', name: 'base' } })).toBe('Deployed by Sveltos ClusterProfile base.')
    expect(ownerTip({ ...helm, team: undefined, manager: { tool: 'sveltos', kind: 'Profile', namespace: 'ops', name: 'base' } })).toBe('Deployed by Sveltos Profile ops/base.')
    expect(managerLabel({ tool: 'fluxcd', kind: 'Kustomization', namespace: 'f', name: 'x' })).toBe('Flux Kustomization')
  })

  it('says when the viewer\'s access kept Radar from checking, not that nothing was found', () => {
    const unchecked = { ...helm, manager: undefined, team: undefined, managerUnknown: true, managerUnchecked: true }
    expect(ownerTip(unchecked)).toBe("Radar couldn't check what deploys it with your access.")
    expect(uncheckedReadsText([
      { kind: 'Application', group: 'argoproj.io', partial: true },
      { kind: 'Kustomization', group: 'kustomize.toolkit.fluxcd.io', partial: true },
      { kind: 'HelmRelease', group: 'helm.toolkit.fluxcd.io', partial: true },
      { kind: 'Namespace' },
    ])).toBe("With your access, Radar couldn't read Argo CD Applications, Flux Kustomizations or Flux HelmReleases outside your namespaces. It also couldn't read namespaces, where a team label may be.")
    expect(uncheckedReadsText([{ kind: 'Application', group: 'argoproj.io' }])).toBe("With your access, Radar couldn't read Argo CD Applications.")
    expect(uncheckedReadsText([])).toBeUndefined()
    expect(uncheckedReadsText(undefined)).toBeUndefined()
  })

  it('never uses an em dash in its copy', () => {
    expect(ownerTip(helm)).not.toContain('—')
    expect(ownerTip({ ...helm, manager: undefined, managerUnknown: true, managerUnchecked: true })).not.toContain('—')
    expect(uncheckedReadsText([{ kind: 'Application', group: 'argoproj.io', partial: true }, { kind: 'Namespace' }])).not.toContain('—')
  })
})
