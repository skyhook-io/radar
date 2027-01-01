import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { FluxHelmReleaseRenderer } from './FluxHelmReleaseRenderer'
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
    expect(html).toContain('Ignore Rules (2)')
    expect(html).toContain('kind: Deployment · labelSelector: tier=web')
    expect(html).toContain('/spec/replicas')
    expect(html).toContain('All objects')
    expect(html).toContain('/metadata/annotations/example.com~1owner')
    expect(html).toContain('/data')
  })

  it('treats an empty target as every object', () => {
    expect(render([{ paths: ['/data'], target: {} }])).toContain('All objects')
  })

  it("doesn't call the root path the entire object, which kustomize-controller can't ignore", () => {
    const html = render([{ paths: [''] }])
    expect(html).toContain('>&quot;&quot;<')
    expect(html).not.toContain('Entire object')
  })

  it('shows no section without rules', () => {
    expect(render()).not.toContain('Ignore Rules')
    expect(render([])).not.toContain('Ignore Rules')
  })
})

describe('HelmRelease drift ignore rules', () => {
  const drawer = (driftDetection?: unknown) =>
    renderToString(
      <FluxHelmReleaseRenderer
        data={{
          apiVersion: 'helm.toolkit.fluxcd.io/v2',
          kind: 'HelmRelease',
          metadata: { name: 'web', namespace: 'apps' },
          spec: { driftDetection },
          status: {},
        }}
      />,
    ).replace(/<!-- -->/g, '')
  const ignore = [{ paths: ['/spec/replicas'], target: { kind: 'Deployment' } }]

  it.each(['enabled', 'warn'])('lists the rules in mode %s', (mode) => {
    const html = drawer({ mode, ignore })
    expect(html).toContain('Drift Ignore Rules (1)')
    expect(html).toContain('kind: Deployment')
    expect(html).toContain('/spec/replicas')
    expect(html).toContain('Flux leaves these fields out')
  })

  it.each([undefined, 'disabled'])('says the rules do nothing in mode %s', (mode) => {
    const html = drawer({ mode, ignore })
    expect(html).toContain('Drift Ignore Rules (1)')
    expect(html).toContain('Drift detection is off, so these rules have no effect.')
    expect(html).not.toContain('Flux leaves these fields out')
  })

  it('names the root path', () => {
    expect(drawer({ mode: 'enabled', ignore: [{ paths: [''] }] })).toContain('Entire object')
  })

  it('shows no section without rules', () => {
    expect(drawer({ mode: 'enabled' })).not.toContain('Drift Ignore Rules')
    expect(drawer()).not.toContain('Drift Ignore Rules')
  })
})
