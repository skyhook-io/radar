import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { AlertRenderer } from './AlertRenderer'

const alert = (spec: Record<string, unknown>) => ({
  apiVersion: 'notification.toolkit.fluxcd.io/v1',
  kind: 'Alert',
  metadata: { name: 'deploys', namespace: 'flux-system' },
  spec: { providerRef: { name: 'chat' }, eventSeverity: 'info', eventSources: [{ kind: 'Kustomization', name: '*' }], ...spec },
})

describe('AlertRenderer', () => {
  it('shows the summary from eventMetadata, where notification v1 keeps it', () => {
    const html = renderToString(<AlertRenderer data={alert({ eventMetadata: { summary: 'production cluster' } })} />)
    expect(html).toContain('Summary')
    expect(html).toContain('production cluster')
  })

  it('still shows the deprecated spec.summary of an older Alert', () => {
    const html = renderToString(<AlertRenderer data={alert({ summary: 'staging cluster' })} />)
    expect(html).toContain('staging cluster')
  })
})
