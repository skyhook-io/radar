import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import type { ResourceCoverage } from '../../types/resource-coverage'
import fixture from './fixtures/sveltos-v1.18.json'
import eksFixture from './fixtures/sveltos-v1.18-eks.json'
import { indexSveltosSummaries, readSveltosDelivery, sveltosTargetReason, type SveltosClusterSummary, type SveltosProfile } from './sveltos'
import { SveltosTargetList } from './SveltosTargetList'

const { profiles, summaries } = fixture as unknown as { profiles: SveltosProfile[]; summaries: SveltosClusterSummary[] }
const coverage: ResourceCoverage = { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] }
const delivery = (name: string, index = indexSveltosSummaries(summaries)) =>
  readSveltosDelivery(profiles.find(p => p.metadata.name === name)!, index, coverage)
const render = (props: Partial<Parameters<typeof SveltosTargetList>[0]> & { delivery: ReturnType<typeof readSveltosDelivery> }) =>
  renderToStaticMarkup(<SveltosTargetList paused={false} renderTarget={ref => <span>{ref.name}</span>} {...props} />)

describe('SveltosTargetList', () => {
  it('leads with the failing target and its reason, and folds the delivered one', () => {
    const html = render({ delivery: delivery('podinfo') })
    expect(html.indexOf('spoke-b')).toBeLessThan(html.indexOf('spoke-a'))
    expect(html).toContain('Failed')
    expect(html).toContain('no chart version found for podinfo-99.0.0')
    expect(html.match(/aria-expanded="true"/g)).toHaveLength(1)
    expect(html).not.toContain('Filter target clusters')
  })

  it('opens only a deep-linked target, pinned first, even when it is delivered', () => {
    const html = render({ delivery: delivery('podinfo'), selected: 'fleet/spoke-a' })
    expect(html.match(/aria-expanded="true"/g)).toHaveLength(1)
    expect(html.indexOf('spoke-a')).toBeLessThan(html.indexOf('spoke-b'))
    expect(render({ delivery: delivery('podinfo'), selected: 'fleet/elsewhere' })).toContain("This profile doesn&#x27;t target fleet/elsewhere.")
  })

  it('tells a Cluster API Cluster from a SveltosCluster of the same name', () => {
    const base = profiles.find(p => p.metadata.name === 'podinfo')!
    const twins = { ...base, status: { ...base.status, matchingClusters: [
      { apiVersion: 'lib.projectsveltos.io/v1beta1', kind: 'SveltosCluster', namespace: 'fleet', name: 'prod' },
      { apiVersion: 'cluster.x-k8s.io/v1beta1', kind: 'Cluster', namespace: 'fleet', name: 'prod' },
    ] } }
    const pinned = (selected: string) => {
      const html = render({ delivery: readSveltosDelivery(twins, new Map(), coverage), selected, renderTarget: ref => <span>{ref.kind}</span> })
      return html.slice(html.indexOf('aria-expanded="true"')).match(/(SveltosCluster|Cluster)<\/span>/)?.[0]
    }
    expect(pinned('capi:fleet/prod')).toBe('Cluster</span>')
    expect(pinned('fleet/prod')).toBe('SveltosCluster</span>')
  })

  it('names the cluster a waiting target waits for, and a failing wave as a halted rollout', () => {
    const live = eksFixture as unknown as { profiles: SveltosProfile[]; summaries: SveltosClusterSummary[] }
    const canary = live.profiles.find(p => p.metadata.name === 'canary-config')!
    const html = render({ delivery: readSveltosDelivery(canary, indexSveltosSummaries(live.summaries), coverage) })
    expect(html).toContain('Waiting for rollout')
    expect(html).toContain('Waiting for a rollout slot: Sveltos is updating spoke-a')
    expect(html).toContain('Rollout halted')
    expect(html).toContain('Updates are failing on spoke-a. The rollout has no free slots.')
  })

  it('shows a halt only when all slots are occupied by failing updates', () => {
    const live = eksFixture as unknown as { profiles: SveltosProfile[]; summaries: SveltosClusterSummary[] }
    const canary = live.profiles.find(p => p.metadata.name === 'canary-config')!
    const [first, second] = canary.status!.matchingClusters!
    const third = { ...second, name: 'spoke-c', uid: 'spoke-c' }
    const index = indexSveltosSummaries(live.summaries)
    const fleet = { ...canary, spec: { ...canary.spec, maxUpdate: '50%' }, status: {
      ...canary.status, matchingClusters: [first, second, third],
    } }

    const openSlot = render({ delivery: readSveltosDelivery(fleet, index, coverage) })
    expect(openSlot).not.toContain('Waiting for rollout')
    expect(openSlot).not.toContain('Rollout halted')

    const full = { ...fleet, status: { ...fleet.status, updatingClusters: { clusters: [first, second] } } }
    const mixed = render({ delivery: readSveltosDelivery(full, index, coverage) })
    expect(mixed).toContain('Waiting for a rollout slot: Sveltos is updating spoke-a, spoke-b')
    expect(mixed).not.toContain('Rollout halted')

    const failed = { ...full, status: { ...full.status, failedClusters: [{ clusterRef: second, failureMessage: 'update failed' }] } }
    const stopped = render({ delivery: readSveltosDelivery(failed, index, coverage) })
    expect(stopped).toContain('Rollout halted')
    expect(stopped).toContain('Updates are failing on spoke-a, spoke-b. The rollout has no free slots.')
  })

  it('names the failure that decided the state, not a conflict beside it', () => {
    const base = delivery('podinfo')
    const failed = base.rows.find(row => row.state === 'failed')!
    const summary = { ...failed.summary!, status: { ...failed.summary!.status, failureMessage: undefined,
      helmReleaseSummaries: [{ releaseNamespace: 'cache', releaseName: 'redis', status: 'Conflict', conflictMessage: 'claimed elsewhere' }],
      featureSummaries: [{ featureID: 'Resources', status: 'Failed', failureMessage: 'apply failed' }] } }
    const html = render({ delivery: { ...base, rows: [{ ...failed, summary, features: summary.status.featureSummaries }] } })
    expect(sveltosTargetReason({ ...failed, summary, features: summary.status.featureSummaries }, false)).toBe('Resources: apply failed')
    // The row opens because it failed; the message shows once, in full, below.
    expect(html.match(/apply failed/g)).toHaveLength(1)
    expect(html).not.toContain('title="Resources: apply failed"')
  })

  it('offers search and state filters for a large fleet', () => {
    const base = profiles.find(p => p.metadata.name === 'podinfo')!
    const many = { ...base, status: { ...base.status, matchingClusters: Array.from({ length: 60 }, (_, i) => ({
      apiVersion: 'lib.projectsveltos.io/v1beta1', kind: 'SveltosCluster', namespace: 'fleet', name: `spoke-${i}`,
    })) } }
    const html = render({ delivery: readSveltosDelivery(many, new Map(), coverage) })
    expect(html).toContain('Filter target clusters')
    expect(html).toContain('60 not started')
    expect(html).toContain('Show 10 more<')
  })
})
