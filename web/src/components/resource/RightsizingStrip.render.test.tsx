import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import type { PrometheusRightsizing } from '../../api/client'
import { RightsizingBody } from './RightsizingStrip'

const withheld: PrometheusRightsizing = {
  kind: 'Deployment',
  namespace: 'payments',
  name: 'api',
  window: '7d',
  source: 'radar',
  ownerCoverage: 'ksm_history',
  replicas: 2,
  scaledToZero: false,
  sampleAvailable: false,
  rows: [],
  reason: 'Radar withheld recommendations.',
  clusterScope: { state: 'several_clusters', note: 'This metrics store holds several clusters.' },
}

function render(data: PrometheusRightsizing, compact = true) {
  return renderToStaticMarkup(
    <RightsizingBody state={{ statusLoading: false, connected: true, isLoading: false, error: null, data }} compact={compact} />,
  )
}

describe('RightsizingBody cluster scope', () => {
  it('shows the cluster scope note instead of recommendations when withheld', () => {
    for (const compact of [true, false]) {
      const html = render(withheld, compact)
      expect(html).toContain('This metrics store holds several clusters.')
      expect(html).toContain('Recommendations withheld')
      expect(html).not.toContain('Radar withheld recommendations.')
    }
  })

  it('keeps the plain reason when the scope is not withheld or absent', () => {
    for (const clusterScope of [undefined, { state: 'unlabeled' as const, note: 'unverified' }]) {
      const html = render({ ...withheld, reason: 'No workload usage samples are available in the last 7d.', clusterScope })
      expect(html).toContain('No workload usage samples')
      expect(html).not.toContain('role="note"')
    }
  })
})

describe('RightsizingBody with a VPA', () => {
  it('links to the VPA and shows its target beside the matching row', () => {
    const data: PrometheusRightsizing = {
      ...withheld,
      sampleAvailable: true,
      reason: undefined,
      clusterScope: undefined,
      rows: [{
        container: 'api', resource: 'cpu', fit: 'balanced', confidence: 'high', sampleCount: 2016, expectedSamples: 2016, coverage: 1,
        hpaManaged: false, hpaEvidenceAvailable: true, oomEvidenceAvailable: true, decision: { status: 'none' },
      }],
    }
    const vpa = {
      vpa: { kind: 'VerticalPodAutoscaler', group: 'autoscaling.k8s.io', namespace: 'payments', name: 'api-vpa' },
      targets: { api: { cpu: '23m' } },
      updateMode: 'Off',
    }
    const html = renderToStaticMarkup(
      <MemoryRouter>
        <RightsizingBody state={{ statusLoading: false, connected: true, isLoading: false, error: null, data, vpa }} compact />
      </MemoryRouter>,
    )
    expect(html).toContain('href="/resources/verticalpodautoscalers?resource=payments%2Fapi-vpa&amp;apiGroup=autoscaling.k8s.io"')
    expect(html).toContain('VPA target 23m')
  })
})
