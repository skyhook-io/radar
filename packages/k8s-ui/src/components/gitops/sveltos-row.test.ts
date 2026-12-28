import { describe, expect, it } from 'vitest'
import { hasSyncPolicy, normalizeSveltosProfile } from './GitOpsTableView'
import { getSveltosStatus } from './sveltos-display'

const profile = {
  kind: 'Profile', apiVersion: 'config.projectsveltos.io/v1beta1',
  metadata: { name: 'one', namespace: 'team', labels: { tier: 'edge' } },
  spec: { helmCharts: [{ repositoryURL: 'https://user:credential@chart.example?token=secret', chartName: 'app', chartVersion: '1.2' }], policyRefs: [{ kind: 'Secret', name: 'more' }] },
  status: { matchingClusters: [{ name: 'east' }] },
}

describe('Sveltos delivery', () => {
  it.each([
    ['Delivered', 'Synced'], ['Pending', 'Reconciling'], ['In progress', 'Reconciling'],
    ['No access', 'No access'], ['Unavailable', 'Unavailable'], ['Failed', 'Failed'],
    ['In conflict', 'In conflict'], ['Blocked', 'Blocked'], ['Delivered earlier', 'Delivered earlier'],
  ])('agrees with the page for %s', (worst, sync) => {
    const row = normalizeSveltosProfile(profile, { state: 'Active', worst, counts: { [worst]: 1 } })
    const rows = [{ target: { kind: 'Cluster', name: 'east', namespace: 'team' }, state: worst }]
    const status = getSveltosStatus(profile, { state: 'Active', results: { rows } })
    expect(status).not.toBeNull()
    const page = status?.text
    expect(row.delivery?.text).toBe(page === 'Active' ? worst : page)
    expect(row.sync).toBe(sync)
    expect(row.health).toBe('')
    expect(hasSyncPolicy(row)).toBe(false)
    expect(row.destination).toBe('1 cluster')
    expect(row.repository).toBe('https://chart.example')
    expect(row.path).toBe('app · 1.2 · +1 more')
  })

  it('shows the release to uninstall', () => {
    const chart = { helmChartAction: 'Uninstall', chartName: 'app', releaseNamespace: 'shop', releaseName: 'web' }
    expect(normalizeSveltosProfile({ ...profile, spec: { helmCharts: [chart] } }).path).toBe('Uninstall · shop/web')
  })

  it('names the referenced object first when there is no chart', () => {
    const row = normalizeSveltosProfile({ ...profile, spec: { policyRefs: [{ kind: 'ConfigMap', namespace: 'team', name: 'quotas' }] } })
    expect(row.repository).toBe('quotas')
    expect(row.path).toBe('ConfigMap · team')
  })

  it('keeps holds and dry runs visible, including the outcome of a failed preview', () => {
    const dry = normalizeSveltosProfile({ ...profile, spec: { syncMode: 'DryRun' } },
      { state: 'Active', worst: 'Dry run failed', counts: { 'Dry run failed': 1 } })
    expect(dry.delivery?.text).toBe('Dry run')
    expect(dry.sync).toBe('Dry run failed')
    expect(dry.delivery?.detail).toContain('Dry run failed')
    const held = normalizeSveltosProfile(profile, { state: 'Paused', worst: 'Delivered earlier', counts: { 'Delivered earlier': 1 } })
    expect(held.sync).toBe('Suspended')
    expect(held.suspended).toBe(true)
    expect(held.delivery?.text).toBe('Paused')
    expect(held.delivery?.detail).toContain('Delivered earlier')
  })

  it('filters a blocked dry run under Blocked', () => {
    const dry = { ...profile, spec: { syncMode: 'DryRun' } }
    const row = normalizeSveltosProfile(dry, { state: 'Active', worst: 'Blocked', counts: { Blocked: 1 } })
    expect(row.delivery?.text).toBe('Dry run')
    expect(row.sync).toBe('Blocked')
  })

  it('distinguishes absent results, empty matches and an unevaluated pause', () => {
    expect(normalizeSveltosProfile(profile).sync).toBe('Unknown')
    const empty = { state: 'Active', worst: '', counts: {} }
    expect(normalizeSveltosProfile({ ...profile, status: { updatedClusters: { hash: 'x' } } }, empty).sync).toBe('No matches')
    const paused = normalizeSveltosProfile({ ...profile, status: { reconciliationSuspended: true } }, { ...empty, state: 'Suspended' })
    const omitted = normalizeSveltosProfile({ ...profile, status: undefined }, { ...empty, state: 'Not reported' })
    expect(omitted.delivery?.text).toBe('Not reported')
    expect(omitted.destination).toBe('None reported')
    expect(paused.suspended).toBe(true)
    expect(paused.sync).toBe('Suspended')
    expect(paused.destination).toBe('Not evaluated')
  })
})
