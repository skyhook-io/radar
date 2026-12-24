import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { RestrictedState } from './RestrictedState'

describe('RestrictedState', () => {
  it("says a blocked namespace is Radar's block, with no RBAC grant to apply", () => {
    const html = renderToStaticMarkup(<RestrictedState kindLabel="Secret" resource="secrets" reason="blocked-in-radar" />)
    expect(html).toContain('Radar protects its own namespace')
    expect(html).toContain('Radar hides Secret resources')
    expect(html).toContain('including owners')
    expect(html).not.toContain('Your Kubernetes RBAC')
    expect(html).not.toContain('How to get access')
  })

  it('keeps the RBAC message for a Kubernetes refusal', () => {
    const html = renderToStaticMarkup(<RestrictedState kindLabel="Secrets" resource="secrets" />)
    expect(html).toContain("Your Kubernetes RBAC doesn&#x27;t allow listing Secrets")
  })
})
