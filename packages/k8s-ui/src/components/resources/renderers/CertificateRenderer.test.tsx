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
  const kept = 'The current one stays in use until then. If it takes long, the newest CertificateRequest and the events of this Certificate say why.'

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

  it('leaves the first issuance to its own banner', () => {
    const now = new Date().toISOString()
    const html = renderToStaticMarkup(<CertificateRenderer data={{
      metadata: { namespace: 'shop', name: 'web-tls', creationTimestamp: now },
      spec: { secretName: 'web-tls', issuerRef: { name: 'ca' } },
      status: { conditions: [
        { type: 'Ready', status: 'False', reason: 'DoesNotExist', lastTransitionTime: now },
        { type: 'Issuing', status: 'True', reason: 'ManuallyTriggered', lastTransitionTime: now },
      ] },
    }} />)
    expect(html).toContain('being issued')
    expect(html).not.toContain('Renewal requested')
  })

  it.each([
    ['cert-manager renews on schedule', { status: 'True', reason: 'Renewing' }],
    ['the requested attempt failed', { status: 'False', reason: 'ManuallyTriggered' }],
    ['nothing is being issued', undefined],
  ])('says nothing when %s', (_, issuing) => {
    expect(render('True', issuing)).not.toContain('Renewal requested')
  })
})
