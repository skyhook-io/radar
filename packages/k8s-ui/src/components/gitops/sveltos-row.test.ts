// @vitest-environment jsdom
import { act, createElement } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'
import { GitOpsTableView, hasSyncPolicy, normalizeSveltosProfile } from './GitOpsTableView'
import { managedCluster } from './SveltosClusterTable'
import { controllerText } from './sveltos-source'
import { getSveltosStatus } from './sveltos-display'

const profile = {
  kind: 'Profile', apiVersion: 'config.projectsveltos.io/v1beta1',
  metadata: { name: 'one', namespace: 'team', labels: { tier: 'edge' } },
  spec: { helmCharts: [{ repositoryURL: 'https://user:credential@chart.example?token=secret', chartName: 'app', chartVersion: '1.2' }], policyRefs: [{ kind: 'Secret', name: 'more' }] },
  status: { matchingClusters: [{ name: 'east' }] },
}

describe('Sveltos delivery', () => {
  it('keeps expressions in the source tooltip and credentials out of both lines', () => {
    const chart = { chartVersion: '{{ .Version }}', chartName: 'app', repositoryURL: 'https://{{ .Host }}/charts' }
    const row = normalizeSveltosProfile({ ...profile, spec: { helmCharts: [chart] } })
    expect(row.path).toBe('app · Set per cluster')
    expect(row.repository).toBe('Set per cluster')
    expect(row.pathTitle).toContain('app · {{ .Version }}')
    expect(row.repositoryTitle).toContain('https://{{ .Host }}/charts')
    const flux = normalizeSveltosProfile({ ...profile, spec: { helmCharts: [{ ...chart, repositoryURL: 'ocirepository://other/base/path' }] } })
    expect(flux.repository).toBe('base')
    expect(flux.path).toBe('OCIRepository · team · path')
    expect(flux.repositoryTitle).toBe('base')
    expect(flux.pathTitle).toBe(flux.path)
    const remote = normalizeSveltosProfile({ ...profile, spec: { policyRefs: [{ remoteURL: { url: 'https://u:private@host/app.yaml' } }] } })
    expect(remote.repository).toBe('https://host/app.yaml')
  })

  it('keeps a Flux label key intact', () => {
    const name = '{{ index .Cluster.metadata.labels "example.org/repository" }}'
    const row = (repositoryURL: string) => normalizeSveltosProfile({ ...profile, spec: { helmCharts: [{ repositoryURL }] } })
    const flux = row(`gitrepository://other/${name}/charts/web`)
    expect(flux.repositoryTitle).toBe(name)
    expect(flux.path).toBe('GitRepository · team · charts/web')
  })

  it.each([
    'https://u:private@{{ .Host }}/charts',
    'https://{{ .Host }}/charts?token=private',
    '{{ if .Paused }}https://a.example{{ else }}https://u:private@b.example{{ end }}',
    'https://{{ if .Paused }}a.example/charts{{ else }}u:private@b.example/charts{{ end }}',
    '{{ printf "x}https://u:private@host/charts" }}',
  ])('keeps the credentials of a templated URL out of the row: %s', repositoryURL => {
    const row = normalizeSveltosProfile({ ...profile, spec: { helmCharts: [{ repositoryURL, chartName: 'web' }] } })
    expect(row.repository).toBe('Set per cluster')
    expect(row.repositoryTitle).toBe('Set per cluster')
  })

  it('hides the input Sveltos quotes in a template or patch error, not the reason', () => {
    expect(controllerText('chart=web: error executing template "password: \\"private\\"\\nregion: {{ .Region }}": template: web:2:3: map has no entry for key "region"'))
      .toBe('chart=web: error executing template (input hidden): template: web:2:3: map has no entry for key "region"')
    expect(controllerText("failed to unmarshal patch 'password: private': yaml: line 2")).toBe('failed to unmarshal patch (input hidden)')
  })

  it('redacts connection and delivery errors before rendering cluster cells and tooltips', () => {
    const message = 'fetch https://u:private@host/app?token=private'
    const cluster = managedCluster({ kind: 'SveltosCluster', metadata: {}, status: { failureMessage: message } },
      { state: 'Down', worst: 'Failed', counts: { Failed: 1 }, reason: message })
    for (const value of [cluster.reason, cluster.failure]) {
      expect(value).toContain('host/app')
      expect(value).not.toMatch(/private|token=/)
    }
  })

  it.each([
    ['Delivered', 'Synced'], ['Pending', 'Reconciling'], ['In progress', 'Reconciling'],
    ['No access', 'No access'], ['Unavailable', 'Unavailable'], ['Failed', 'Failed'],
    ['In conflict', 'In conflict'], ['Blocked', 'Blocked'], ['Delivered earlier', 'Delivered earlier'],
  ])('agrees with the page for %s', (worst, sync) => {
    const row = normalizeSveltosProfile(profile, { state: 'Active', worst, counts: { [worst]: 1 } })
    const rows = [{ target: { kind: 'Cluster', name: 'east', namespace: 'team' }, state: worst }]
    const status = getSveltosStatus(profile, { state: 'Active', results: { rows } })
    expect(status).not.toBeNull()
    const page = status?.text
    expect(row.delivery?.text).toBe(page === 'Active' ? worst : page)
    expect(row.sync).toBe(sync)
    expect(row.health).toBe('')
    expect(hasSyncPolicy(row)).toBe(false)
    expect(row.destination).toBe('1 cluster')
    expect(row.repository).toBe('https://chart.example')
    expect(row.path).toBe('app · 1.2 · +1 more')
  })

  it('excludes template inputs from deployment totals and keeps URL literals out of titles and search', () => {
    const templateResourceRefs = [{ resource: { kind: 'ConfigMap', name: 'input' } }]
    const input = normalizeSveltosProfile({ ...profile, spec: { templateResourceRefs } })
    expect(input.repository).toBe('')
    expect(input.path).toBe('')
    const repositoryURL = '{{ printf "https://demo:private@host/%s?token=private" .Cluster.metadata.name }}'
    const row = normalizeSveltosProfile({ ...profile, spec: { templateResourceRefs, helmCharts: [{ repositoryURL, chartName: 'web' }] } })
    expect(row.repository).toBe('Set per cluster')
    expect(row.path).toBe('web')
    expect(row.repositoryTitle).toBe('Set per cluster')
    expect(row.pathTitle).toBe('web')
  })

  it('shows the release to uninstall in the table and tiles', async () => {
    const chart = { helmChartAction: 'Uninstall', chartName: 'app', releaseNamespace: 'shop', releaseName: 'web' }
    const row = normalizeSveltosProfile({ ...profile, spec: { helmCharts: [chart] } })
    expect(row.repository).toBe('Uninstall')
    expect(row.path).toBe('shop/web')
    const install = normalizeSveltosProfile({ ...profile, metadata: { ...profile.metadata, name: 'install' } })
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const host = document.createElement('div')
    const root = createRoot(host)
    try {
      await act(() => root.render(createElement(GitOpsTableView, {
        rows: [row, install], counts: { profiles: 2 }, onRowClick: () => {}, onRowAction: () => {},
      })))
      expect(host.querySelector('[title="https://chart.example"]')).toBeTruthy()
      expect(host.querySelector('[title="app · 1.2 · +1 more"]')).toBeTruthy()
      expect(host.innerHTML).not.toMatch(/credential|token=secret/)
      const tiles = host.querySelector('.lucide-layout-grid')?.closest('button')
      if (!tiles) throw new Error('Tiles toggle missing')
      await act(() => tiles.click())
      expect(host.textContent).toContain('Uninstall · shop/web')
      expect(host.querySelector('[title="https://chart.example · app · 1.2 · +1 more"]')).toBeTruthy()
      expect(host.innerHTML).not.toMatch(/credential|token=secret/)
    } finally {
      await act(() => root.unmount())
      vi.unstubAllGlobals()
    }
  })

  it('names the referenced object first when there is no chart', () => {
    const row = normalizeSveltosProfile({ ...profile, spec: { policyRefs: [{ kind: 'ConfigMap', namespace: 'team', name: 'quotas' }] } })
    expect(row.repository).toBe('quotas')
    expect(row.path).toBe('ConfigMap · team')
  })

  it('keeps holds and dry runs visible, including the outcome of a failed preview', () => {
    const dry = normalizeSveltosProfile({ ...profile, spec: { syncMode: 'DryRun' } },
      { state: 'Active', worst: 'Dry run failed', counts: { 'Dry run failed': 1 } })
    expect(dry.delivery?.text).toBe('Dry run')
    expect(dry.sync).toBe('Dry run failed')
    expect(dry.delivery?.detail).toContain('Dry run failed')
    const held = normalizeSveltosProfile(profile, { state: 'Paused', worst: 'Delivered earlier', counts: { 'Delivered earlier': 1 } })
    expect(held.sync).toBe('Suspended')
    expect(held.suspended).toBe(true)
    expect(held.delivery?.text).toBe('Paused')
    expect(held.delivery?.detail).toContain('Delivered earlier')
  })

  it('filters a blocked dry run under Blocked', () => {
    const dry = { ...profile, spec: { syncMode: 'DryRun' } }
    const row = normalizeSveltosProfile(dry, { state: 'Active', worst: 'Blocked', counts: { Blocked: 1 } })
    expect(row.delivery?.text).toBe('Dry run')
    expect(row.sync).toBe('Blocked')
  })

  it('distinguishes absent results, empty matches and an unevaluated pause', () => {
    expect(normalizeSveltosProfile(profile).sync).toBe('Unknown')
    const empty = { state: 'Active', worst: '', counts: {} }
    expect(normalizeSveltosProfile({ ...profile, status: { updatedClusters: { hash: 'x' } } }, empty).sync).toBe('No matches')
    const paused = normalizeSveltosProfile({ ...profile, status: { reconciliationSuspended: true } }, { ...empty, state: 'Suspended' })
    const omitted = normalizeSveltosProfile({ ...profile, status: undefined }, { ...empty, state: 'Not reported' })
    expect(omitted.delivery?.text).toBe('Not reported')
    expect(omitted.destination).toBe('None reported')
    expect(paused.suspended).toBe(true)
    expect(paused.sync).toBe('Suspended')
    expect(paused.destination).toBe('Not evaluated')
  })
})
