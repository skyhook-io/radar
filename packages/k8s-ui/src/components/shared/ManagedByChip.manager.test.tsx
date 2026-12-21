import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import type { ManagerAnswer, ManagerClaim } from '../../types/core'
import { ManagedByChip } from './ManagedByChip'

vi.mock('../ui/Tooltip', () => ({ Tooltip: ({ children, content }: any) => <span>{children}<span>{content}</span></span> }))
const a = { kind: 'Application', group: 'argoproj.io', namespace: 'argocd', name: 'a' }
const b = { ...a, name: 'b' }
const object = { kind: 'Pod', namespace: 'demo', name: 'web-1' }
const claim: ManagerClaim = { manager: a, source: 'argo-instance-label', check: 'omitted' }
const render = (manager: ManagerAnswer) => renderToStaticMarkup(<ManagedByChip manager={manager} />).replaceAll('&#x27;', "'")

describe('manager answer chip', () => {
  // Only a list and the metadata agreeing say a manager manages it; a list
  // alone can name an object its manager doesn't sync.
  it.each([['agree', 'Managed by'], ['listed', 'Listed by']] as const)('%s says %s even before the status fetch', (state, prefix) => {
    const html = render({ state, lead: a, direct: { object, recorders: [a] } })
    expect(html).toContain(prefix)
    expect(html).toContain('Application argocd/a lists this resource in its status.')
  })
  it('agree says the tracking metadata names the listing manager, once', () => {
    const html = render({ state: 'agree', lead: a, direct: { object, recorders: [a], claims: [{ ...claim, manager: { ...a, namespace: '' }, check: 'recorded' }] } })
    expect(html).toContain("Application argocd/a lists this resource in its status, and this resource's tracking metadata names it.")
    expect(html.match(/Application/g)?.length).toBe(1)
  })
  it.each([
    ['omitted', "This resource's label names Application argocd/a, but its status doesn't list it."],
    ['unreadable', "This resource's label names Application argocd/a, but Radar can't read its status."],
    ['remote', "This resource's label names Application argocd/a, but Radar can't confirm it deploys to this cluster."],
    ['missing', "This resource's label names Application argocd/a, but there's no such Application here."],
    ['withheld', "This resource's label names Application argocd/a, but you can't view it."],
    ['unresolved', "This resource's label names Application argocd/a, but Radar found no Application of that name listing it; it may be managed from another cluster."],
    ['unchecked', "This resource's label names Application argocd/a, but Radar couldn't check its status."],
  ] as const)('claimed explains %s', (check, reason) => {
    const html = render({ state: 'claimed', lead: a, direct: { object, claims: [{ ...claim, check }] } })
    expect(html).toContain('Tracked by')
    expect(html).toContain(reason)
  })
  it.each([
    [{ kind: 'Kustomization', group: 'kustomize.toolkit.fluxcd.io', namespace: 'flux-system', name: 'apps' }, 'omitted',
      "This resource's label names Kustomization flux-system/apps, but its inventory doesn't list it; it may have been removed from the source while pruning is off, or the latest apply hasn't finished."],
    [{ kind: 'Kustomization', group: 'kustomize.toolkit.fluxcd.io', namespace: 'flux-system', name: 'apps' }, 'unreadable',
      "This resource's label names Kustomization flux-system/apps, but Radar can't read an inventory in its status; Flux records one once an apply succeeds."],
    [{ kind: 'HelmRelease', group: 'helm.toolkit.fluxcd.io', namespace: 'demo', name: 'web' }, 'unreadable',
      "This resource's label names HelmRelease demo/web, but Radar can't read an inventory in its status; Flux records one from version 2.8, at each install or upgrade, so a release installed earlier and not upgraded since has none."],
    [{ kind: 'HelmRelease', group: 'helm.toolkit.fluxcd.io', namespace: 'demo', name: 'web' }, 'omitted',
      "This resource's label names HelmRelease demo/web, but its inventory doesn't list it; it may be a Helm hook, kept by helm.sh/resource-policy: keep, or the latest release hasn't finished."],
    [{ kind: 'HelmRelease', group: 'helm.toolkit.fluxcd.io', namespace: 'demo', name: 'web' }, 'withheld',
      "This resource's label names HelmRelease demo/web, but you can't view it."],
  ] as const)('claimed explains a Flux %o %s in Flux terms', (manager, check, reason) => {
    const html = render({ state: 'claimed', lead: manager, direct: { object, claims: [{ manager, source: manager.kind === 'HelmRelease' ? 'flux-helm-labels' : 'flux-kustomize-labels', check }] } })
    expect(html).toContain(reason)
  })
  it('disagree names the claim and recorder with a warning', () => {
    const html = render({ state: 'disagree', direct: { object, claims: [claim], recorders: [b] } })
    expect(html).toContain('Tracked by')
    expect(html).toContain("Application argocd/a: its status doesn't list this resource")
    expect(html).toContain('Application argocd/b lists this resource in its status')
    expect(html.indexOf('argocd/a: its status')).toBeLessThan(html.indexOf('argocd/b lists'))
    expect(html).toMatch(/rounded-full[^\"]*bg-amber/)
  })
  it('shared lists multiple names with the lead first', () => {
    const html = render({ state: 'shared', lead: b, direct: { object, recorders: [a, b] } })
    expect(html).toContain('Listed by')
    expect(html).toContain('argocd/b and argocd/a')
  })
  it('does not present the lead’s sync status as the status of several managers', () => {
    const html = renderToStaticMarkup(<ManagedByChip manager={{ state: 'shared', lead: b, direct: { object, recorders: [a, b] } }} status={{ sync: 'Synced', health: 'Healthy', suspended: false }} />)
    expect(html).toContain('Listed by')
    expect(html).not.toContain('Synced')
  })
  it('several claims without a lead stay plural', () => {
    const html = render({ state: 'claimed', direct: { object, claims: [claim, { ...claim, manager: b }] } })
    expect(html).toContain('Tracked by')
    expect(html).toContain('argocd/a and argocd/b')
  })
  it.each(['none', 'unknown'] as const)('%s has no chip', state => {
    expect(render({ state, direct: { object } })).toBe('')
  })
  it('via composes the wording with the parent and keeps direct and between claims', () => {
    const html = render({ state: 'listed', lead: b, direct: { object, claims: [claim] },
      between: [{ object: { ...object, kind: 'ReplicaSet', name: 'web' }, claims: [{ ...claim, manager: { ...a, name: 'middle' }, copied: true }] }],
      via: { object: { kind: 'Deployment', group: 'apps', namespace: 'demo', name: 'web' }, recorders: [b] } })
    expect(html).toContain('Listed by')
    expect(html).toContain('Through Deployment demo/web')
    expect(html).toContain('its own label names Application argocd/a')
    expect(html).not.toContain('argocd/middle')
  })
})


it('Listed by names only recorders and explains an outside claim in the tooltip', () => {
  const c = { ...a, name: 'outside' }
  const manager: ManagerAnswer = { state: 'shared', lead: b, direct: { object, recorders: [a, b], claims: [{ ...claim, manager: c }] } }
  const html = render(manager)
  expect(html).toContain('argocd/b and argocd/a')
  expect(html).not.toContain('argocd/b and argocd/a and argocd/outside')
  expect(html).toContain("Application argocd/outside: its status doesn't list this resource")
})

it('says on the chip itself that the answer comes through an ancestor', () => {
  const object = { kind: 'Pod', namespace: 'demo', name: 'web-1' }
  const lead = { kind: 'Application', group: 'argoproj.io', namespace: 'argocd', name: 'a' }
  const html = renderToStaticMarkup(<ManagedByChip manager={{ state: 'listed', lead, direct: { object }, via: { object: { kind: 'Deployment', group: 'apps', namespace: 'demo', name: 'web' }, recorders: [lead] } }} />)
  expect(html).toMatch(/<span class="shrink-0 text-theme-text-tertiary">via Deployment<\/span>/)
})

describe('manager answer chip wording', () => {
  it("says up front, in one sentence, why one claim isn't confirmed", () => {
    const html = render({ state: 'claimed', lead: a, direct: { object, claims: [claim] } })
    expect(html).toContain("This resource's label names Application argocd/a, but its status doesn't list it.")
    expect(html.match(/argocd\/a/g)).toHaveLength(2)
  })
  it("says up front that several claims aren't confirmed, then why each", () => {
    const html = render({ state: 'claimed', direct: { object, claims: [claim, { ...claim, manager: b, source: 'argo-tracking-id' }] } })
    expect(html).toContain("labels or annotations name Application argocd/a and Application argocd/b; Radar hasn't confirmed they manage it")
    expect(html).toContain("Application argocd/b: its status doesn't list this resource.")
  })
  // A claim the walk passed shows even when no ancestor answered.
  it('names claims on the way without via', () => {
    const html = render({ state: 'claimed', lead: a, direct: { object, claims: [claim] },
      between: [{ object: { ...object, kind: 'ReplicaSet', name: 'web' }, claims: [{ ...claim, manager: { ...a, name: 'rs-app' } }] }] })
    expect(html).toContain('ReplicaSet demo/web: its own label names Application argocd/rs-app')
  })
  // The manager's Synced reads as this resource's state beside a list alone.
  it.each([['agree', true], ['listed', false]] as const)('%s shows the manager status: %s', (state, shown) => {
    const html = renderToStaticMarkup(<ManagedByChip manager={{ state, lead: a, direct: { object, recorders: [a] } }} status={{ sync: 'Synced', health: 'Healthy' } as never} />)
    expect(html.includes('Synced')).toBe(shown)
  })
})

it('Sveltos ClusterProfile claims qualify remote management and link only when found locally', () => {
  const lead = { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'baseline' }
  const answer = (check: 'local' | 'off-cluster'): ManagerAnswer => ({
    state: 'claimed', lead, direct: { object, claims: [{ manager: lead, source: 'sveltos-profile', check }] },
  })
  const local = renderToStaticMarkup(<ManagedByChip manager={answer('local')} onOpenSveltosDetail={() => {}} />)
  expect(local).toContain('<button')
  expect(local).toContain('Sveltos ClusterProfile baseline')
  const remote = renderToStaticMarkup(<ManagedByChip manager={answer('off-cluster')} onOpenSveltosDetail={() => {}} />)
  expect(remote).toContain('Tracked by')
  expect(remote).toContain('Sveltos ClusterProfile baseline (not on this cluster)')
  expect(remote).not.toContain('<button')
})

it('Sveltos Profile claims explain the missing namespace', () => {
  const lead = { group: 'config.projectsveltos.io', kind: 'Profile', namespace: '', name: 'baseline' }
  const html = render({ state: 'claimed', lead, direct: { object, claims: [{ manager: lead, source: 'sveltos-profile', check: 'unresolved' }] } })
  expect(html).toContain('Sveltos Profile baseline (namespace unknown)')
})
