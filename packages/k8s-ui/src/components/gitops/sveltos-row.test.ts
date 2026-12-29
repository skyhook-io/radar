// @vitest-environment jsdom
import { act, createElement } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import { FilterLocationProvider } from '../../filter-state'
import { GitOpsTableView, hasSyncPolicy, normalizeSveltosProfile, normalizeArgoApplication, normalizeFluxKustomization } from './GitOpsTableView'
import { managedCluster, SveltosClusterTable } from './SveltosClusterTable'
import { controllerText } from './sveltos-source'
import { getSveltosStatus } from './sveltos-display'

const profile = {
  kind: 'Profile', apiVersion: 'config.projectsveltos.io/v1beta1',
  metadata: { name: 'one', namespace: 'team', labels: { tier: 'edge' } },
  spec: { helmCharts: [{ repositoryURL: 'https://user:credential@chart.example?token=secret', chartName: 'app', chartVersion: '1.2' }], policyRefs: [{ kind: 'Secret', name: 'more' }] },
  status: { matchingClusters: [{ name: 'east' }] },
}

describe('Sveltos delivery', () => {
  it('labels profile activity by the available timestamp', () => {
    const created = { ...profile, metadata: { ...profile.metadata, creationTimestamp: '2026-01-01T00:00:00Z' } }
    const table = (lastApplied?: string) => renderToStaticMarkup(createElement(GitOpsTableView, {
      rows: [normalizeSveltosProfile(created, { state: 'Active', worst: 'Delivered', counts: { Delivered: 1 }, lastApplied })],
      counts: { profiles: 1 }, onRowClick: () => {},
    }))
    expect(table()).toContain('>Created<')
    expect(table('2026-02-01T00:00:00Z')).toContain('>Applied<')
  })

  it('shows fleet health in the table and tiles and opens the workload separately', async () => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const host = document.createElement('div')
    const root = createRoot(host)
    const open = vi.fn()
    const render = async (health?: Parameters<typeof normalizeSveltosProfile>[2]) => {
      const row = normalizeSveltosProfile(profile, undefined, health)
      await act(() => root.render(createElement(GitOpsTableView, {
        rows: [row], counts: { profiles: 1 }, onRowClick: open, rowHrefFor: () => '/profile',
      })))
      return host.querySelector('table')!
    }
    try {
      expect((await render()).querySelector('thead')?.textContent).not.toContain('Health')
      const complete = { clusters: 5, checked: 5, impaired: 0 }
      expect((await render({ ...complete, status: 'Healthy' })).textContent).toContain('Healthy')
      expect((await render({ ...complete, status: 'Progressing' })).textContent).toContain('Progressing')
      const partial = await render({ ...complete, checked: 3, status: 'Unknown' })
      expect(partial.textContent).toContain('Healthy on 3 of 5 clusters')
      expect(partial.querySelector('.badge')?.textContent).not.toBe('Healthy')
      await render({
        ...complete, status: 'Degraded', impaired: 3,
        worst: { clusterName: 'gke_project_us-central1_east', name: 'web', reason: 'ImagePullBackOff', href: '/workload' },
      })
      const link = host.querySelector<HTMLAnchorElement>('a[href="/workload"]')!
      expect(link.textContent).toBe('east · web · ImagePullBackOff +2 more')
      expect(link.closest('td')?.textContent).toContain('Degraded')
      link.addEventListener('click', event => event.preventDefault())
      link.click()
      expect(open).not.toHaveBeenCalled()
      await act(() => host.querySelector('.lucide-layout-grid')!.closest('button')!.click())
      expect(host.querySelector('a[href="/profile"]')?.textContent).toContain('Degradedeast · web · ImagePullBackOff +2 more')
    } finally {
      await act(() => root.unmount())
      vi.unstubAllGlobals()
    }
  })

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

  it('keeps the cluster a fleet host stamped on the profile', () => {
    const cluster = { id: 'central', name: 'central' }
    expect(normalizeSveltosProfile({ ...profile, _cluster: cluster })._cluster).toEqual(cluster)
  })

  it('names and finds the management cluster of a registration in a fleet list', () => {
    const render = (_cluster?: object, registration = {}) => {
      const row = managedCluster({ kind: 'SveltosCluster', metadata: { name: 'shop', namespace: 'fleet', uid: 'a' }, _cluster, ...registration })
      return { row, html: renderToStaticMarkup(createElement(FilterLocationProvider, {
        value: { searchParams: new URLSearchParams(), update: () => {} },
        children: createElement(SveltosClusterTable, { rows: [row], viewSlot: null, scoped: false, open: () => {}, link: r => r.name }),
      })) }
    }
    const fleet = render({ id: 'c1', name: 'central' })
    expect(fleet.html).toContain('fleet<span title="central"> · on central</span>')
    expect(fleet.row.search).toContain('central')
    expect(render().html).not.toContain(' · on ')
    const status = { nextUnpause: new Date(Date.now() + 3600000).toISOString() }
    expect(render(undefined, { spec: { paused: true, activeWindow: {} }, status }).html).toMatch(/Updates resume [^<]*\d/)
    expect(render(undefined, { spec: { paused: true }, status }).html).not.toContain('Updates resume')
  })

  it('filters and searches mixed tools, including fleet rows without delivery', async () => {
    const argo = normalizeArgoApplication({ metadata: { name: 'cart' }, spec: {}, status: {} })
    const flux = normalizeFluxKustomization({ metadata: { name: 'shop' }, spec: {}, status: {} })
    const fleet = { ...normalizeSveltosProfile(profile), delivery: undefined, _cluster: { id: 'central', name: 'central' } }
    const rows = [argo, flux, fleet]
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const host = document.createElement('div')
    const root = createRoot(host)
    let searchParams = new URLSearchParams()
    const show = async (items = rows) => {
      const update = (fn: (previous: URLSearchParams) => URLSearchParams) => { searchParams = fn(searchParams) }
      await act(() => root.render(createElement(FilterLocationProvider, {
        value: { searchParams, update },
        children: createElement(GitOpsTableView, { rows: items, counts: {}, onRowClick: () => {} }),
      })))
    }
    const button = (label: string) => {
      const item = Array.from(host.querySelectorAll('button')).find(b => b.textContent?.trim() === label)
      if (!item) throw new Error('Missing ' + label)
      return item
    }
    try {
      await show([argo])
      expect(host.textContent).not.toContain('Tool')
      const failed = normalizeSveltosProfile(profile, { state: 'Active', worst: 'Failed', counts: { Failed: 1 } })
      const blocked = normalizeSveltosProfile({ ...profile, metadata: { name: 'waiting' } }, { state: 'Active', worst: 'Blocked', counts: { Blocked: 1 } })
      await show([argo, blocked, failed])
      const ordered = Array.from(host.querySelectorAll('tbody tr'), tr => tr.textContent)
      expect(ordered[0]).toContain('Failed')
      expect(ordered[1]).toContain('Blocked')
      expect(ordered[2]).toContain('cart')
      await show([argo, flux])
      await act(() => button('Flux1').click())
      expect(searchParams.get('tool')).toBe('flux')
      await show([argo, flux])
      expect(host.querySelector('tbody')?.textContent).toContain('shop')
      expect(host.querySelector('tbody')?.textContent).not.toContain('cart')
      await show([argo])
      expect(button('Flux0').getAttribute('aria-pressed')).toBe('true')
      await act(() => button('Flux0').click())
      expect(searchParams.has('tool')).toBe(false)
      for (const label of ['Clear', 'Total resources']) {
        searchParams = new URLSearchParams('tool=argo')
        await show()
        const reset = Array.from(host.querySelectorAll('button')).find(b => b.textContent?.includes(label))
        if (!reset) throw new Error('Missing ' + label)
        await act(() => reset.click())
        expect(searchParams.has('tool')).toBe(false)
      }
      for (const [q, name] of [['argo', 'cart'], ['Argo CD', 'cart'], ['argocd', 'cart'], ['fluxcd', 'shop'], ['Flux', 'shop'], ['Sveltos', 'one']]) {
        searchParams = new URLSearchParams({ q })
        await show()
        expect(host.querySelectorAll('tbody tr')).toHaveLength(1)
        expect(host.querySelector('tbody')?.textContent).toContain(name)
      }
    } finally {
      await act(() => root.unmount())
      vi.unstubAllGlobals()
    }
  })

  it('shows the release to uninstall in the table and tiles', async () => {
    const chart = { helmChartAction: 'Uninstall', chartName: 'app', releaseNamespace: 'shop', releaseName: 'web' }
    const reason = 'fetch https://u:private@host/app?token=private'
    const row = normalizeSveltosProfile({ ...profile, spec: { helmCharts: [chart] } }, {
      state: 'Active', counts: { Failed: 1 }, worst: 'Failed', reason, target: { kind: 'SveltosCluster', namespace: 'team', name: 'east' },
    })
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
      expect(host.querySelector('tbody tr')?.textContent).toContain('team/east')
      expect(host.querySelector('[title="https://chart.example"]')).toBeTruthy()
      expect(host.querySelector('[title="app · 1.2 · +1 more"]')).toBeTruthy()
      expect(host.textContent).toContain(controllerText(reason))
      expect(host.innerHTML).not.toMatch(/credential|token=secret|private/)
      const tiles = host.querySelector('.lucide-layout-grid')?.closest('button')
      if (!tiles) throw new Error('Tiles toggle missing')
      await act(() => tiles.click())
      expect(host.textContent).toContain('Uninstall · shop/web')
      expect(host.querySelector('[title="https://chart.example · app · 1.2 · +1 more"]')).toBeTruthy()
      expect(host.textContent).toContain(controllerText(reason))
      expect(host.innerHTML).not.toMatch(/credential|token=secret|private/)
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

  it('keeps recorded failures distinct from the current pause or dry run', () => {
    const failure = { worst: 'Failed', counts: { Failed: 1 }, reason: 'chart missing', previousResult: true, target: { kind: 'Cluster', namespace: 'ns', name: 'east' } }
    const paused = normalizeSveltosProfile(profile, { ...failure, state: 'Paused' })
    const dry = normalizeSveltosProfile({ ...profile, spec: { syncMode: 'DryRun' } }, { ...failure, state: 'Active' })
    expect(paused.delivery?.text).toBe('Paused')
    expect(dry.delivery?.text).toBe('Dry run')
    for (const row of [paused, dry]) {
      expect(row.delivery?.reason).toBe('Last failure: chart missing · ns/east (Cluster API)')
      expect(row.delivery?.detail).toContain('Failed')
    }
  })

  it('shows a failed switch as current and qualifies earlier blocks', () => {
    const dry = { ...profile, spec: { syncMode: 'DryRun' } }
    const failure = { state: 'Active', worst: 'Failed', counts: { Failed: 1 }, reason: 'Changes can still go live.' }
    expect(normalizeSveltosProfile(dry, failure).delivery?.reason).toBe(failure.reason)
    const block = { ...failure, worst: 'Blocked', counts: { Blocked: 1 }, previousResult: true, reason: 'Waiting for base' }
    expect(normalizeSveltosProfile(dry, block).delivery?.reason).toBe('Last result: Waiting for base')
  })

  it('distinguishes a blocked rollout slot from the failure counted in the badge', () => {
    const row = normalizeSveltosProfile(profile, {
      state: 'Active', worst: 'Failed', counts: { Failed: 1, Blocked: 1 }, rolloutStuck: true,
      targetState: 'Blocked', reason: 'waiting', target: { kind: 'SveltosCluster', namespace: 'ns', name: 'east' },
    })
    expect(row.delivery?.detail).toBe('1 of 2')
    expect(row.delivery?.reason).toBe('Rollout stuck · Blocked: waiting · ns/east')
  })

  it('keeps a silent failure separate from the profile suspension', () => {
    const row = normalizeSveltosProfile(profile, {
      state: 'Suspended', suspensionReason: 'maintenance', worst: 'Failed', counts: { Failed: 1 },
      previousResult: true, targetState: 'Failed', target: { kind: 'SveltosCluster', namespace: 'ns', name: 'east' },
    })
    expect(row.delivery?.reason).toBe('maintenance · Last failure: No failure message reported · ns/east')
  })

  it('reveals the reason on keyboard focus and dismisses it with Escape in both layouts', async () => {
    const row = normalizeSveltosProfile(profile, {
      state: 'Active', worst: 'Failed', counts: { Failed: 2 }, rolloutStuck: true, multiple: true,
      reason: 'Missing ConfigMap default/settings', target: { kind: 'SveltosCluster', namespace: 'team', name: 'east' },
    })
    const message = 'Rollout stuck · Missing ConfigMap default/settings · e.g. team/east'
    const host = document.body.appendChild(document.createElement('div'))
    const root = createRoot(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    vi.useFakeTimers()
    try {
      const render = async (terminating: boolean) => {
        await act(() => root.render(createElement(GitOpsTableView, {
          rows: [{ ...row, terminating }], counts: { profiles: 1 }, onRowClick: () => {},
        })))
      }
      for (const tiles of [false, true]) {
        await render(true)
        if (tiles) await act(() => host.querySelector('.lucide-layout-grid')!.closest('button')!.click())
        expect(host.textContent).not.toContain(message)
        await render(false)
        const line = host.querySelector<HTMLElement>('.text-warning-text .line-clamp-2, .line-clamp-2.text-warning-text')!
        expect(line.textContent).toBe(message)
        const trigger = tiles ? line.closest('button')! : line
        expect(trigger.tabIndex).toBe(0)
        await act(() => trigger.focus())
        await act(() => { vi.advanceTimersByTime(400) })
        expect(document.querySelector('[role="tooltip"]')).toBeNull()
        await act(() => trigger.blur())
        Object.defineProperty(line, 'scrollHeight', { value: 48 })
        Object.defineProperty(line, 'clientHeight', { value: 32 })
        await act(() => trigger.focus())
        await act(() => { vi.advanceTimersByTime(400) })
        expect(document.querySelector('[role="tooltip"]')?.textContent).toBe(message)
        await act(() => { window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' })) })
        expect(document.querySelector('[role="tooltip"]')).toBeNull()
      }
    } finally {
      await act(() => root.unmount())
      host.remove()
      vi.useRealTimers()
      vi.unstubAllGlobals()
    }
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

  it('groups a deleting profile with reconciling ones unless its cleanup failed', () => {
    const deleting = { ...profile, metadata: { ...profile.metadata, deletionTimestamp: '2026-01-01T00:00:00Z' } }
    expect(normalizeSveltosProfile(deleting, { state: 'Deleting', worst: '', counts: {} }).sync).toBe('Reconciling')
    expect(normalizeSveltosProfile(deleting, { state: 'Deleting', worst: 'Failed', counts: { Failed: 1 } }).sync).toBe('Failed')
    expect(getSveltosStatus(deleting, { state: 'Deleting' })?.text).toBe('Deleting')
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
