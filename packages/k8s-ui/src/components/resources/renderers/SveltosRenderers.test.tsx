import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it, vi } from 'vitest'
import fixture from '../../gitops/fixtures/sveltos-v1.18.json'
import type { SveltosClusterSummary } from '../../gitops/sveltos'
import { SveltosSummaryFacts } from './SveltosRenderers'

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

it('ties each drifted object to its own detection time', () => {
  vi.useFakeTimers()
  try {
    vi.setSystemTime(new Date('2026-12-06T10:00:00Z'))
    const lastDetectedTime = '2026-12-06T09:50:00Z'
    const earlier = { kind: 'ConfigMap', namespace: 'fleet', name: 'earlier', detectedTime: '2026-12-04T09:50:00Z' }
    const resources = [
      { ...earlier, name: 'latest', detectedTime: lastDetectedTime },
      { ...earlier, name: 'also-latest', detectedTime: lastDetectedTime },
      earlier,
    ]
    const render = (drifted: typeof resources, truncated: boolean) => renderToStaticMarkup(<SveltosSummaryFacts summary={{
      ...failedInstall,
      status: { featureSummaries: [{ featureID: 'Resources', status: 'Provisioned', lastAppliedTime: '2026-12-06T09:55:00Z',
        driftHistory: { lastDetectedTime, resources: drifted, truncated },
      }] },
    }} />)
    const html = render(resources, true)
    expect(html).toMatch(/Drift last detected .*?10m ago.*? on ConfigMap fleet\/latest, ConfigMap fleet\/also-latest and more/)
    expect(html).toMatch(/Earlier: <span>ConfigMap fleet\/earlier, .*?2d ago/)
    expect(html).toContain('Sveltos has reapplied the profile since')

    const unnamed = render([earlier], false)
    expect(unnamed).toContain('Drift last detected')
    expect(unnamed).not.toContain('on ConfigMap fleet/earlier')
    expect(unnamed).toMatch(/Earlier: <span>ConfigMap fleet\/earlier, .*?2d ago/)
  } finally {
    vi.useRealTimers()
  }
})
