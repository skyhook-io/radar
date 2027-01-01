import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import { CNPGRightsizing } from './CNPGRightsizing'

const read = vi.hoisted(() => ({ connected: true, result: {} as any, enabled: undefined as boolean | undefined }))
vi.mock('../../api/client', async (original) => ({
  ...(await original<typeof import('../../api/client')>()),
  useAutoPromConnect: () => {},
  usePrometheusStatus: () => ({ data: { connected: read.connected } }),
}))
vi.mock('../../api/cnpg-rightsizing', () => ({
  useCNPGClusterRightsizing: (_ns: string, _name: string, enabled: boolean) => { read.enabled = enabled; return read.result },
}))

const memory = {
  container: 'postgres', resource: 'memory', fit: 'oversized', confidence: 'high', sampleCount: 2016, expectedSamples: 2016, coverage: 1,
  currentRequest: '768Mi', currentRequestValue: 805306368, hpaManaged: false, hpaEvidenceAvailable: true, oomEvidenceAvailable: true,
  recommendationReason: 'below_shared_buffers', decision: { status: 'review', reasons: ['recommendation_withheld', 'below_shared_buffers'] },
}
const text = () => renderToStaticMarkup(<MemoryRouter><CNPGRightsizing namespace="shop" name="pg" /></MemoryRouter>).replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ')

beforeEach(() => {
  read.connected = true
  read.result = { data: { kind: 'Cluster', namespace: 'shop', name: 'pg', window: '7d', source: 'radar', ownerCoverage: 'ksm_history', replicas: 1, scaledToZero: false, sampleAvailable: true, rows: [memory] } }
})

it('says why a lower memory request is withheld, without blaming missing evidence', () => {
  const shown = text()
  expect(shown).toContain('768Mi')
  expect(shown.match(/refuses a memory request below shared_buffers/g)).toHaveLength(1)
  expect(shown).not.toContain('Safety evidence is incomplete')
})

it('warns about the restart only beside a suggestion, and offers no scan that leaves Clusters out', () => {
  expect(text()).not.toContain('restart every instance')
  expect(text()).not.toContain('Scan visible workloads')
  read.result.data.rows = [{ ...memory, recommendedRequest: '512Mi', recommendationReason: undefined, decision: { status: 'actionable' } }]
  expect(text()).toContain('can restart every instance, the primary included')
  read.connected = false
  expect(text()).not.toContain('can restart every instance')
})

it('shows why usage was not read, and reads nothing without Prometheus', () => {
  read.result = { error: new Error('usage needs get pods in namespace shop') }
  expect(text()).toContain('usage needs get pods')
  expect(text()).not.toContain('spec.resources')
  read.connected = false
  read.result = {}
  expect(text()).toContain('Connect Prometheus')
  expect(read.enabled).toBe(false)
})
