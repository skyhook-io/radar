import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { ClusterExternalSecretRenderer } from './ClusterExternalSecretRenderer'

const text = (spec: any) =>
  renderToStaticMarkup(<ClusterExternalSecretRenderer data={{ metadata: { name: 'db' }, spec }} />).replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ')

const UNION = 'A namespace is selected if it matches any of these.'

describe('ClusterExternalSecretRenderer namespace selection', () => {
  it('shows namespaceSelectors instead of claiming every namespace', () => {
    const html = text({ namespaceSelectors: [{ matchLabels: { team: 'shop' } }] })
    expect(html).toMatch(/team.*shop/)
    expect(html).not.toContain('All namespaces')
    expect(html).not.toContain(UNION)
  })

  it('shows expressions, and the deprecated single selector', () => {
    const html = text({
      namespaceSelector: { matchExpressions: [{ key: 'env', operator: 'In', values: ['prod', 'staging'] }] },
      namespaceSelectors: [{ matchLabels: { team: 'shop' } }],
    })
    expect(html).toContain('env In prod, staging')
    expect(html).toMatch(/team.*shop/)
    expect(html).toContain(UNION)
  })

  it('shows listed names beside a selector', () => {
    const html = text({ namespaces: ['orders'], namespaceSelectors: [{ matchLabels: { team: 'shop' } }] })
    expect(html).toContain('orders')
    expect(html).toMatch(/team.*shop/)
    expect(html).toContain(UNION)
  })

  it('tells an empty selector from no selector', () => {
    expect(text({ namespaceSelectors: [{}] })).toContain('All namespaces')
    const none = text({})
    expect(none).toContain('No namespace is selected')
    expect(none).not.toContain('All namespaces')
  })
})
