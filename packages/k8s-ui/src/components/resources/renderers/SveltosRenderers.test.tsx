import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import fixture from '../../gitops/fixtures/sveltos-v1.18.json'
import type { SveltosClusterSummary } from '../../gitops/sveltos'
import { SveltosProfileFacts, SveltosSummaryFacts } from './SveltosRenderers'

const summaries = fixture.summaries as unknown as SveltosClusterSummary[]
const failedInstall = summaries.find(summary => summary.metadata.name === 'podinfo-sveltos-spoke-b')!

it('keeps a duplicated Helm failure under the feature and names the failed install on the release', () => {
  const html = renderToStaticMarkup(<SveltosSummaryFacts summary={failedInstall} />)

  expect(html).toContain('Install failed')
  expect(html).not.toContain('Managing')
  expect(html.match(/no chart version found for podinfo-99\.0\.0/g)).toHaveLength(1)
  expect(html).toContain('chart=podinfo/podinfo, releaseNamespace=podinfo, releaseName=podinfo:')
})

it('keeps distinct release failures and does not call an existing release a failed install', () => {
  const release = failedInstall.status!.helmReleaseSummaries![0]
  const summary = {
    ...failedInstall,
    status: {
      ...failedInstall.status,
      helmReleaseSummaries: [
        { ...release, chartVersion: '6.17.0' },
        { ...release, releaseName: 'another-release', failureMessage: 'A separate Helm error' },
      ],
    },
  }
  const html = renderToStaticMarkup(<SveltosSummaryFacts summary={summary} />)

  expect(html).toContain('Reconciliation failed')
  expect(html).toContain('A separate Helm error')
  expect(html).not.toContain('Install failed')
})

it.each([
  ['podinfo-sveltos-spoke-b', 'no dependencies'],
  ['podinfo-monitoring-sveltos-spoke-a', 'All dependencies deployed'],
])('hides routine dependency status on %s', (name, message) => {
  const summary = summaries.find(summary => summary.metadata.name === name)!
  expect(summary.status?.dependencies).toBe(message)
  expect(renderToStaticMarkup(<SveltosSummaryFacts summary={summary} />)).not.toContain('Dependencies')
})

it('shows the dependency message on a blocked target', () => {
  const summary = summaries.find(summary => summary.metadata.name === 'podinfo-monitoring-sveltos-spoke-b')!
  const html = renderToStaticMarkup(<SveltosSummaryFacts summary={summary} />)

  expect(html).toContain('Dependencies')
  expect(html).toContain('ClusterProfile podinfo is a dependency and it is not fully deployed yet')
})

it('links only the dependency Sveltos says it waits on', () => {
  const summary = { ...failedInstall, status: { ...failedInstall.status, dependencies: 'ClusterProfile podinfo is a dependency and it is not fully deployed yet.' } }
  const html = renderToStaticMarkup(<SveltosSummaryFacts summary={summary} dependsOn={['podinfo', 'podinfo-monitoring']} onOpenDependency={() => {}} />)

  expect(html).toContain('Open podinfo on this cluster')
  expect(html).not.toContain('podinfo-monitoring')
  expect(renderToStaticMarkup(<SveltosSummaryFacts summary={{ ...summary, status: { ...summary.status, dependencies: `${'.'.repeat(50000)}x` } }}
    dependsOn={['a', 'b']} onOpenDependency={() => {}} />)).toContain('Open on this cluster:')
})

describe('pause state in profile facts', () => {
  it.each([
    ['ClusterProfile', 'ClusterProfile is paused'],
    ['Profile', 'Profile is paused'],
  ])('reads Sveltos pause suspension on a %s as Paused', (kind, suspensionReason) => {
    const html = renderToStaticMarkup(<SveltosProfileFacts profile={{
      apiVersion: 'config.projectsveltos.io/v1beta1', kind, metadata: { name: 'p', namespace: kind === 'Profile' ? 'fleet' : undefined, annotations: { 'profile.projectsveltos.io/paused': 'true' } },
      status: { reconciliationSuspended: true, suspensionReason },
    } as never} />)
    expect(html).toContain('Paused')
    expect(html).not.toContain('Suspended')
  })
})

it('reads a paused Profile as Paused although Sveltos records no suspension for it', () => {
  const facts = (kind: string) => renderToStaticMarkup(<SveltosProfileFacts profile={{
    apiVersion: 'config.projectsveltos.io/v1beta1', kind, metadata: { name: 'p', namespace: 'fleet', annotations: { 'profile.projectsveltos.io/paused': 'true' } },
    status: { matchingClusters: [] },
  } as never} />)
  expect(facts('Profile')).toContain('Paused')
  expect(facts('Profile')).not.toContain('Pause requested')
  expect(facts('ClusterProfile')).toContain('Pause requested')
})
