import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { KustomizationRenderer } from './KustomizationRenderer'

const render = (ignore?: unknown) =>
  renderToString(
    <KustomizationRenderer
      data={{
        apiVersion: 'kustomize.toolkit.fluxcd.io/v1',
        kind: 'Kustomization',
        metadata: { name: 'app', namespace: 'flux-system' },
        spec: { path: './', prune: true, sourceRef: { kind: 'GitRepository', name: 'app' }, ignore },
        status: {},
      }}
    />,
  ).replace(/<!-- -->/g, '')

describe('Kustomization ignore rules', () => {
  it('lists each rule with its target and paths', () => {
    const html = render([
      { paths: ['/spec/replicas'], target: { kind: 'Deployment', labelSelector: 'tier=web' } },
      { paths: ['/metadata/annotations/example.com~1owner', '/data'] },
    ])
    expect(html).toContain('Ignored Fields (2)')
    expect(html).toContain('kind: Deployment · labelSelector: tier=web')
    expect(html).toContain('/spec/replicas')
    expect(html).toContain('All objects')
    expect(html).toContain('/metadata/annotations/example.com~1owner')
    expect(html).toContain('/data')
  })

  it('treats an empty target as every object', () => {
    expect(render([{ paths: ['/data'], target: {} }])).toContain('All objects')
  })

  it('shows no section without rules', () => {
    expect(render()).not.toContain('Ignored Fields')
    expect(render([])).not.toContain('Ignored Fields')
  })
})
