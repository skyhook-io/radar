import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { VPARenderer } from './VPARenderer'

const vpa = (overrides: Record<string, unknown> = {}) => ({
  metadata: { name: 'api', namespace: 'prod' },
  spec: {
    targetRef: { apiVersion: 'apps/v1', kind: 'Deployment', name: 'api' },
    updatePolicy: { updateMode: 'Off' },
  },
  status: {
    conditions: [{ type: 'RecommendationProvided', status: 'True' }],
    recommendation: {
      containerRecommendations: [{
        containerName: 'api',
        // The recommender writes memory as plain bytes.
        lowerBound: { cpu: '10m', memory: '225086805' },
        target: { cpu: '11m', memory: '225384266' },
        uncappedTarget: { cpu: '11m', memory: '225384266' },
        upperBound: { cpu: '18m', memory: '374261946' },
      }],
    },
  },
  ...overrides,
})

describe('VPARenderer', () => {
  it('shows recommended memory in binary units, not raw bytes', () => {
    const html = renderToString(<VPARenderer data={vpa()} />)
    expect(html).toContain('215 MiB')
    expect(html).toContain('357 MiB')
    expect(html).not.toContain('225384266')
    expect(html).toContain('11m')
  })

  it('formats memory in the resource policy bounds', () => {
    const data = vpa()
    data.spec = {
      ...data.spec,
      resourcePolicy: { containerPolicies: [{ containerName: 'api', minAllowed: { memory: '134217728' }, maxAllowed: { cpu: '2', memory: '4Gi' } }] },
    } as typeof data.spec
    const html = renderToString(<VPARenderer data={data} />)
    expect(html).toContain('Mem: 128 MiB')
    expect(html).toContain('Mem: 4.00 GiB')
    expect(html).toContain('CPU: 2')
  })

  it('keeps a value it cannot parse as written', () => {
    const data = vpa()
    data.status.recommendation.containerRecommendations[0].target.memory = 'lots'
    const html = renderToString(<VPARenderer data={data} />)
    expect(html).toContain('lots')
  })
})
