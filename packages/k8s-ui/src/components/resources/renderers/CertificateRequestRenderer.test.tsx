import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { CertificateRequestRenderer } from './CertificateRequestRenderer'
import { OrderRenderer } from './OrderRenderer'
import { getCertificateRequestStatus } from '../resource-utils-certmanager'

const request = (reason?: string) => ({
  metadata: { name: 'web-1', namespace: 'shop' },
  spec: { issuerRef: { name: 'le' } },
  status: reason ? { conditions: [{ type: 'Ready', status: 'False', reason, message: 'Waiting on certificate issuance' }] } : {},
})

describe('CertificateRequest readiness', () => {
  it.each(['Pending', undefined])('reads as in progress while pending (%s)', (reason) => {
    const html = renderToString(<CertificateRequestRenderer data={request(reason)} />)
    expect(getCertificateRequestStatus(request(reason))).toMatchObject({ text: 'Pending', level: 'degraded' })
    expect(html).not.toContain('Certificate Request Not Ready')
    expect(html).not.toContain('status-red')
  })

  it('reads as failed when the request failed', () => {
    const html = renderToString(<CertificateRequestRenderer data={request('Failed')} />)
    expect(getCertificateRequestStatus(request('Failed'))).toMatchObject({ text: 'Failed', level: 'unhealthy' })
    expect(html).toContain('Certificate Request Not Ready')
    expect(html).toContain('status-red')
  })
})

it('reads an invalid request as failed even while Ready says Pending', () => {
  const data = request('Pending')
  data.status.conditions!.push({ type: 'InvalidRequest', status: 'True', reason: 'Invalid', message: 'usages differ' })
  expect(getCertificateRequestStatus(data)).toMatchObject({ text: 'Invalid', level: 'unhealthy' })
  const html = renderToString(<CertificateRequestRenderer data={data} />)
  expect(html).toContain('status-red')
  expect(html.split('usages differ').length).toBe(3)
})

it('shows an Order issuer without a kind as an Issuer', () => {
  const html = renderToString(<OrderRenderer data={{ metadata: { name: 'o' }, spec: { issuerRef: { name: 'le' } }, status: { state: 'pending' } }} />)
  expect(html).toContain('>Issuer<')
  expect(html).not.toContain('ClusterIssuer')
})
