import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import type { HelmRelease } from '../../types'

const inventory = vi.hoisted(() => ({ releases: [] as unknown[], failed: false }))
vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useHelmInventory: () => (inventory.failed ? { data: undefined, isError: true } : { data: { releases: inventory.releases }, isError: false }),
}))

const { HelmCard } = await import('./homeStatusCards')

const release = (r: Partial<HelmRelease>): HelmRelease => ({
  name: 'r',
  namespace: 'team-a',
  chart: 'platform-app',
  chartVersion: '0.1.0',
  appVersion: '1',
  status: 'deployed',
  revision: 1,
  updated: '2026-12-01T00:00:00Z',
  ...r,
})

describe('the Home Helm card', () => {
  it('names the summary’s failed release when the release list didn’t load', () => {
    inventory.failed = true
    const summary = { name: 'payments', namespace: 'team-a', chart: 'platform-app', chartVersion: '0.1.0', status: 'failed' }
    const html = renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} data={{ total: 1, releases: [summary] }} />)
    inventory.failed = false
    expect(html).toContain('1 failed')
    expect(html).toContain('payments')
    expect(html).toContain('the release list didn’t load')
  })

  it('marks only the release whose health left objects out, and is not calm', () => {
    inventory.releases = [
      release({ name: 'payments', resourceHealth: 'unknown', statusUnreadCount: 1 }),
      release({ name: 'billing', resourceHealth: 'healthy' }),
    ]
    const html = renderToStaticMarkup(
      <HelmCard namespaces={[]} onNavigate={() => {}} data={{ total: 2, releases: [] }} />,
    )
    expect(html.match(/not checked/g)).toHaveLength(1)
    expect(html.indexOf('1 object not checked')).toBeGreaterThan(html.indexOf('payments'))
    expect(html).not.toContain('All deployed, and their workloads are healthy.')
  })

  it('counts what the summary left out when only the summary answers', () => {
    inventory.failed = true
    const failedRel = (name: string) => ({ name, namespace: 'team-a', chart: 'platform-app', chartVersion: '0.1.0', status: 'failed' })
    const six = ['a', 'b', 'c', 'd', 'e', 'f'].map(failedRel)
    const html = renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} data={{ total: 25, releases: six }} />)
    const one = renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} data={{ total: 3, releases: [failedRel('a'), { ...failedRel('b'), status: 'deployed', resourceHealth: 'healthy', statusUnreadCount: 2 }] }} />)
    inventory.failed = false
    // Every release the summary carries is broken, so more may be among the 19 it left out.
    expect(html).toContain('≥6 failed')
    expect(html).toMatch(/\+\d+ more releases/)
    expect(one).toContain('1 failed')
    expect(one).not.toContain('≥')
    expect(one).toContain('2 objects not checked')
  })

  it('says how long ago each release changed, compactly', () => {
    inventory.releases = [release({ name: 'billing', resourceHealth: 'healthy', updated: new Date(Date.now() - 3 * 3_600_000).toISOString() })]
    const html = renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} data={{ total: 1, releases: [] }} />)
    expect(html).toContain('>3h<')
    expect(html).not.toContain('3h ago')
  })

  it('shows only the version when the chart is named like the release', () => {
    inventory.releases = [
      release({ name: 'radar', chart: 'radar', chartVersion: '1.21.2', resourceHealth: 'healthy' }),
      release({ name: 'kserve', chart: 'kserve-resources', chartVersion: 'v0.20.0', resourceHealth: 'healthy' }),
    ]
    const html = renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} data={{ total: 2, releases: [] }} />)
    expect(html).toContain('>1.21.2<')
    expect(html).not.toContain('radar 1.21.2')
    expect(html).toContain('kserve-resources v0.20.0')
  })

  it('shows a failed release the inventory holds even when the summary is empty or failed', () => {
    inventory.releases = [release({ name: 'payments', status: 'failed' })]
    for (const data of [{ total: 0, releases: [] }, { total: 0, releases: [], error: 'boom' }, undefined]) {
      const html = renderToStaticMarkup(<HelmCard namespaces={[]} onNavigate={() => {}} data={data} />)
      expect(html).toContain('payments')
      expect(html).not.toContain("Couldn't check")
    }
  })
})
