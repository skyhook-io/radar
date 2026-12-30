import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import type { RightsizingRow, WorkloadRightsizingEvidence } from '../../types/rightsizing'
import type { ContainerRequests } from '../../utils/vpa'
import { RightsizingEvidence } from './RightsizingEvidence'

const row = (container: string, resource: 'cpu' | 'memory'): RightsizingRow => ({
  container,
  resource,
  fit: 'balanced',
  confidence: 'high',
  currentRequest: resource === 'cpu' ? '50m' : '384Mi',
  sampleCount: 2016,
  expectedSamples: 2016,
  coverage: 1,
  hpaManaged: false,
  hpaEvidenceAvailable: true,
  oomEvidenceAvailable: true,
  throttleAvailable: true,
  decision: { status: 'none', reasons: [] },
})

const data: WorkloadRightsizingEvidence & { source: 'radar' } = {
  kind: 'Deployment',
  namespace: 'shop',
  name: 'web',
  window: '7d',
  source: 'radar',
  replicas: 1,
  ownerCoverage: 'ksm_history',
  scaledToZero: false,
  sampleAvailable: true,
  rows: [row('app', 'cpu'), row('app', 'memory'), row('proxy', 'cpu')],
}
const text = (html: string) => html.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ')

describe('RightsizingEvidence with a VPA', () => {
  const vpa = { label: 'web-vpa', targets: { app: { cpu: '23m', memory: '262144k' } }, updateMode: 'Off' }

  it.each([true, false])('shows the VPA target on the rows it recommends for (compact=%s)', (compact) => {
    const shown = text(renderToStaticMarkup(<RightsizingEvidence data={data} compact={compact} vpa={vpa} />))
    expect(shown.match(/VPA target/g)).toHaveLength(2)
    expect(shown).toMatch(/VPA target\s+23m/)
    expect(shown).toMatch(/VPA target\s+250Mi/)
  })

  it('names the VPA and its update mode', () => {
    const shown = text(renderToStaticMarkup(<RightsizingEvidence data={data} vpa={vpa} />))
    expect(shown).toContain('web-vpa')
    expect(shown).toContain('update mode Off')
    expect(shown).not.toContain('can set different requests')
  })

  it.each([true, false])('says Pods may run with other requests when the VPA updates them (compact=%s)', (compact) => {
    const shown = text(renderToStaticMarkup(<RightsizingEvidence data={data} compact={compact} vpa={{ ...vpa, updateMode: 'Recreate' }} />))
    expect(shown).toContain('can set different requests on Pods')
  })

  it.each<ContainerRequests>([{}, { app: {} }])('says the VPA has no recommendation instead of hiding it (%o)', (targets) => {
    const shown = text(renderToStaticMarkup(<RightsizingEvidence data={data} vpa={{ ...vpa, targets }} />))
    expect(shown).toContain('no recommendation')
    expect(shown).not.toContain('VPA target')
  })

  it('does not guess the update mode when the VPA leaves it unset', () => {
    const shown = text(renderToStaticMarkup(<RightsizingEvidence data={data} vpa={{ ...vpa, updateMode: undefined }} />))
    expect(shown).not.toContain('update mode')
    expect(shown).toContain('can set different requests on Pods')
  })

  it('shows nothing without a VPA', () => {
    expect(text(renderToStaticMarkup(<RightsizingEvidence data={data} />))).not.toContain('VPA')
  })
})
