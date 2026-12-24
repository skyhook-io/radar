import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { CertificateRenderer } from './CertificateRenderer'
import { CertificateRequestRenderer } from './CertificateRequestRenderer'
import { OrderRenderer } from './OrderRenderer'
import { ChallengeRenderer } from './ChallengeRenderer'
import { CertificateCell } from './certmanager-cells'
import { getCertificateRequestStatus } from '../resource-utils-certmanager'
import { getResourceStatus } from '../../shared/ResourceRendererDispatch'
import { OperationalIssuesShownContext } from '../../ui/drawer-components'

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

it.each([['Order', OrderRenderer], ['Challenge', ChallengeRenderer]])('shows a failed %s once, and keeps its reason beside an Issue', (kind, Renderer) => {
  const page = <Renderer data={{ metadata: { name: 'x' }, spec: {}, status: { state: 'invalid', reason: '404 from the domain' } }} />
  const alone = renderToString(page)
  const withIssue = renderToString(<OperationalIssuesShownContext.Provider value={true}>{page}</OperationalIssuesShownContext.Provider>)
  expect(alone).toContain(`${kind} <!-- -->Invalid`)
  expect(withIssue).not.toContain(`${kind} <!-- -->Invalid`)
  for (const html of [alone, withIssue]) expect(html.split('404 from the domain').length).toBe(2)
})

describe('Certificate readiness', () => {
  const certificate = (status: object = {}, issuing = 'True', minutes = 1) => ({
    apiVersion: 'cert-manager.io/v1',
    metadata: { name: 'web', namespace: 'shop' },
    spec: { secretName: 'web-tls', issuerRef: { name: 'le' } },
    status: {
      conditions: ['Ready', 'Issuing'].map((type) => ({ type, status: type === 'Ready' ? 'False' : issuing, reason: 'DoesNotExist', message: 'Issuing certificate as Secret does not exist', lastTransitionTime: new Date(Date.now() - minutes * 60_000).toISOString() })),
      ...status,
    },
  })

  const header = (data: object) => getResourceStatus('certificates', data)
  const cell = (data: object) => renderToString(<CertificateCell resource={data} column="status" />)

  it('is in progress everywhere during a first issuance', () => {
    const html = renderToString(<CertificateRenderer data={certificate()} />)
    expect(html).toContain('Certificate is being issued')
    expect(html).toContain('>Issuing</span>')
    expect(html).not.toContain('Not Ready')
    expect(html).not.toContain('status-red')
    expect(header(certificate())).toMatchObject({ text: 'Issuing', level: 'degraded' })
    expect(cell(certificate())).toContain('Issuing')
  })

  it.each([
    ['failed once', certificate({ failedIssuanceAttempts: 1 })],
    ['has a failure time', certificate({ lastFailureTime: '2026-01-01T00:00:00Z' })],
    ['was issued before', certificate({ revision: 1 })],
    ['is not being issued', certificate({}, 'False')],
    ['has been stuck for longer', certificate({}, 'True', 6)],
  ])('is an error when the certificate %s', (_, data) => {
    const html = renderToString(<CertificateRenderer data={data} />)
    expect(html).toContain('Certificate Not Ready')
    expect(html).toContain('status-red')
    expect(html).not.toContain('Certificate is being issued')
    expect(header(data)).toMatchObject({ text: 'Not Ready', level: 'unhealthy' })
    expect(cell(data)).toContain('Not Ready')
  })

  it('is timed from Ready when Issuing has no time', () => {
    const data = certificate()
    delete (data.status.conditions[1] as { lastTransitionTime?: string }).lastTransitionTime
    expect(header(data)).toMatchObject({ text: 'Issuing' })
  })

  it('gives way to an Issue', () => {
    const html = renderToString(
      <OperationalIssuesShownContext.Provider value={true}><CertificateRenderer data={certificate()} /></OperationalIssuesShownContext.Provider>,
    )
    expect(html).not.toContain('Certificate is being issued')
  })
})

it.each([
  ['a Certificate, whose Issue carries the reason', [{ kind: 'Certificate', name: 'web' }], false],
  ['no Certificate', undefined, true],
])('shows a denial beside Issues of a request with %s', (_, ownerReferences, shown) => {
  const denied = { type: 'Denied', status: 'True', reason: 'Policy', message: 'wildcards are not allowed' }
  const page = <CertificateRequestRenderer data={{ ...request(), metadata: { name: 'web-1', ownerReferences }, status: { conditions: [denied] } }} />
  expect(renderToString(page)).toContain('Certificate request was denied')
  const withIssue = renderToString(<OperationalIssuesShownContext.Provider value={true}>{page}</OperationalIssuesShownContext.Provider>)
  expect(withIssue.includes('Certificate request was denied')).toBe(shown)
  expect(withIssue).toContain(denied.message)
})
