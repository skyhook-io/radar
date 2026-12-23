import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { CertificateRenderer } from './CertificateRenderer'

function render(ready: string, issuing?: { status: string; reason: string }) {
  return renderToStaticMarkup(<CertificateRenderer data={{
    apiVersion: 'cert-manager.io/v1', kind: 'Certificate',
    metadata: { namespace: 'shop', name: 'web-tls' },
    spec: { secretName: 'web-tls', issuerRef: { name: 'ca' } },
    status: { revision: 1, conditions: [{ type: 'Ready', status: ready, reason: 'Expired' }, ...(issuing ? [{ type: 'Issuing', ...issuing }] : [])] },
  }} />)
}

describe('CertificateRenderer renewal request', () => {
  const requested = 'Waiting for cert-manager to issue a new certificate.'
  const kept = 'The current one stays in use until then.'

  it('says a requested renewal is running', () => {
    const html = render('True', { status: 'True', reason: 'ManuallyTriggered' })
    expect(html).toContain('Renewal requested')
    expect(html).toContain(`${requested} ${kept}`)
  })

  it('claims no working certificate when there is none', () => {
    const html = render('False', { status: 'True', reason: 'ManuallyTriggered' })
    expect(html).toContain(requested)
    expect(html).not.toContain(kept)
  })

  it.each([
    ['cert-manager renews on schedule', { status: 'True', reason: 'Renewing' }],
    ['the requested attempt failed', { status: 'False', reason: 'ManuallyTriggered' }],
    ['nothing is being issued', undefined],
  ])('says nothing when %s', (_, issuing) => {
    expect(render('True', issuing)).not.toContain('Renewal requested')
  })
})
