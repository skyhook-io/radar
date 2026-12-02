// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { readSettles, useVulnerabilities, vulnerabilitiesRefetchInterval, type VulnerabilitiesResponse, type VulnerabilityWorkloadRef } from '../../api/vulnerabilities'
import { VulnerabilitiesView } from './VulnerabilitiesView'
import { ApiError } from '../../api/client'

// A Radar with the KEV filter unless a test says otherwise; deployment is
// the Radar's mode ('cloud' when Radar Cloud embeds it).
const features = vi.hoisted(() => ({ current: { vulnerabilityIntel: true } as Record<string, boolean>, mode: 'in-cluster' }))
vi.mock('../../api/client', async (importOriginal) => ({
  ...await importOriginal<typeof import('../../api/client')>(),
  useCapabilities: () => ({ data: { features: features.current, deployment: { mode: features.mode } } }),
  useRadarFeature: (feature: string) => ({
    support: features.current[feature] ? 'supported' : 'unsupported',
    upgrade: features.current[feature] ? null : { feature: 'Known exploited CVEs and EPSS scores' },
    guard: <T,>(fn: () => T) => fn(),
  }),
}))
vi.mock('../../api/apiResources', () => ({ useAPIResources: () => ({ data: [{ group: 'aquasecurity.github.io', name: 'vulnerabilityreports' }] }) }))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { context: 'test', clusterName: 'test', state: 'connected' } }) }))
vi.mock('../../hooks/useDesktopDownload', () => ({ useDesktopDownload: () => undefined }))
vi.mock('../../api/traffic', () => ({ useTrafficAvailable: (enabled = true) => enabled }))
vi.mock('./ChecksViewTabs', () => ({ ChecksViewTabs: () => null }))
vi.mock('../../api/vulnerabilities', async (importOriginal) => ({
  ...await importOriginal<typeof import('../../api/vulnerabilities')>(),
  useVulnerabilities: vi.fn(),
}))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const zero = { critical: 0, high: 0, medium: 0, low: 0, unknown: 0 }
const ref = (name: string, namespace = 'shop'): VulnerabilityWorkloadRef => ({ kind: 'Deployment', group: 'apps', namespace, name, container: 'app' })
const route = { via: 'LoadBalancer', namespace: 'shop', name: 'web' }

const kev = { dateAdded: '2023-10-10', dueDate: '2023-10-31', ransomwareUse: 'unknown' as const }
const readyIntel: NonNullable<VulnerabilitiesResponse['intel']> = { kev: { state: 'ready', count: 1790 }, epss: { state: 'ready', count: 411000 } }

function response(view: VulnerabilitiesResponse['view'], withExposure: boolean, intel?: VulnerabilitiesResponse['intel']): VulnerabilitiesResponse {
  const base: VulnerabilitiesResponse = {
    source: 'trivy',
    view,
    summary: { imagesScanned: 1, imagesClean: 0, imagesUnscanned: 0, imagesWithCritical: 1, fixableCriticalHighCves: 1, workloadsWithCriticalOrHigh: 2, workloads: 3, counts: { ...zero, critical: 1 } },
    coverage: { complete: true, gaps: [], inactiveReports: 0 },
    ...(intel ? { intel } : {}),
  }
  const exposed = withExposure ? { exposed: [{ kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web', routes: [route] }], exposedTotal: 1 } : {}
  const image = {
    id: 'img', image: 'example.com/shop/app:1', scannedAt: '2026-11-20T12:00:00Z', counts: { ...zero, critical: 1 }, fixable: { ...zero, critical: 1 },
    matching: 1, workloads: [ref('web'), ref('worker')], workloadsTotal: 2, findings: [], findingsTotal: 1,
    report: { kind: 'VulnerabilityReport', namespace: 'shop', name: 'r' }, ...exposed,
  }
  return {
    ...base,
    ...(withExposure ? { exposure: { gaps: [{ code: 'user_forbidden', kinds: { count: 1, names: [{ kind: 'Ingress', group: 'networking.k8s.io' }] }, namespaces: { count: 1, names: ['hidden'] } }] } } : {}),
    images: [image],
    fixes: [{
      package: 'zlib', from: ['1.0'], to: '1.1', severity: 'critical', counts: { ...zero, critical: 1 }, cves: ['CVE-1'], cvesTotal: 1, images: 1, workloads: 2,
      affected: [{ imageId: 'img', image: image.image, installedVersions: ['1.0'], workloads: image.workloads, workloadsTotal: 2 }], ...exposed,
    }],
    cves: [{
      id: 'CVE-2023-44487', severity: 'critical', packages: ['golang.org/x/net'], fixable: true, fixableImages: 1, images: 1, workloads: 2,
      affected: [], ...(intel ? { kev, epss: { score: 0.94, percentile: 0.998 } } : {}),
    }],
    workloads: [
      { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web', counts: { ...zero, critical: 1 }, fixable: zero, containers: [], ...(withExposure ? { routes: [route, { via: 'Ingress', namespace: 'shop', name: 'web' }] } : {}) },
      { kind: 'Deployment', group: 'apps', namespace: 'hidden', name: 'secret', counts: { ...zero, critical: 1 }, fixable: zero, containers: [] },
      { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'worker', counts: { ...zero, critical: 1 }, fixable: zero, containers: [] },
    ],
  }
}

let container: HTMLDivElement
let root: Root
function Probe() {
  return <output data-testid="location">{useLocation().search}</output>
}

const urlParams = () => new URLSearchParams(container.querySelector('[data-testid="location"]')!.textContent ?? '')

function render(path: string, withExposure = true, intel?: VulnerabilitiesResponse['intel']) {
  vi.mocked(useVulnerabilities).mockImplementation((p) => ({
    data: response(p.view, withExposure, intel), isLoading: false, isFetching: false, isPlaceholderData: false, error: null, dataUpdatedAt: 0, refetch: vi.fn(),
  } as unknown as ReturnType<typeof useVulnerabilities>))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } })
  act(() => root.render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <VulnerabilitiesView namespaces={[]} onNavigateToResource={vi.fn()} />
        <Probe />
      </MemoryRouter>
    </QueryClientProvider>,
  ))
}

const button = (label: string) => Array.from(container.querySelectorAll('button')).find((b) => b.textContent?.trim() === label)
const lastParams = () => vi.mocked(useVulnerabilities).mock.calls.at(-1)![0]
const marks = () => container.querySelectorAll('svg[aria-label^="Exposed via"]')
// Table rows, not the filter chips that open a panel.
// A table row's summary: a click anywhere on it, off its controls, toggles the row.
const rowButtons = () => Array.from(container.querySelectorAll<HTMLElement>('[data-row-summary]'))
const panelLabels = () => Array.from(document.body.querySelectorAll('[role="dialog"] label')).map((l) => l.textContent)
const check = (label: string) => Array.from(document.body.querySelectorAll('[role="dialog"] label')).find((l) => l.textContent?.startsWith(label))!.querySelector<HTMLInputElement>('input[type="checkbox"]')!
// What a tooltip says, brought up the way a pointer does.
function tipOf(el: Element): string | undefined {
  vi.useFakeTimers()
  try {
    act(() => { el.dispatchEvent(new MouseEvent('mouseover', { bubbles: true })) })
    act(() => { vi.advanceTimersByTime(1_000) })
    return document.body.querySelector('[role="tooltip"]')?.textContent ?? undefined
  } finally {
    act(() => { el.dispatchEvent(new MouseEvent('mouseout', { bubbles: true })) })
    act(() => { vi.advanceTimersByTime(1_000) })
    vi.useRealTimers()
  }
}
// Elements Tab stops on inside an element: none may sit inside a row's toggle.
const tabStops = (el: Element) => Array.from(el.querySelectorAll<HTMLElement>('*')).filter((e) => e.tabIndex >= 0)
const toggleOf = (row: Element) => row.querySelector<HTMLButtonElement>('button[aria-expanded]:not([aria-haspopup])')!
const VIEW_KEYS = ['image', 'fix', 'cve', 'workload'] as const
// Every view with a KEV pill and a privileged workload on each row.
function renderWithBadges(by: string) {
  const container3 = (name: string) => ({ name, image: `example.com/shop/${name}:1`, scanned: true, counts: { ...zero, critical: 1 } })
  vi.mocked(useVulnerabilities).mockImplementation((p) => {
    const data = response(p.view, true, readyIntel)
    data.images = data.images!.map((i) => ({ ...i, kevCves: 1, riskFactors: ['privileged' as const] }))
    data.cves = data.cves!.map((c) => ({ ...c, exposureUnknown: true, riskFactors: ['privileged' as const], affected: [{ imageId: 'img', image: 'example.com/shop/app:1', packages: [], workloads: [ref('web')], workloadsTotal: 1 }] }))
    data.fixes = data.fixes!.map((f) => ({ ...f, kevCves: 1, riskFactors: ['privileged' as const] }))
    data.workloads = data.workloads!.map((w) => ({ ...w, kevCves: 1, riskFactors: ['privileged' as const], containers: [container3('a'), container3('b'), container3('c')] }))
    data.podRisk = {
      counts: { privileged: 1, hostAccess: 0, runsAsRoot: 0, mayRunAsRoot: 0, dangerousCapabilities: 0, privilegeEscalation: 0, hostPort: 0 },
      workloads: data.workloads.map((w) => ({ kind: w.kind, group: w.group, namespace: w.namespace, name: w.name, factors: ['privileged' as const], settings: [] })),
    }
    return { data, isLoading: false, isFetching: false, isPlaceholderData: false, error: null, dataUpdatedAt: 0, refetch: vi.fn() } as unknown as ReturnType<typeof useVulnerabilities>
  })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } })
  act(() => root.render(
    <QueryClientProvider client={client}>
      <MemoryRouter key={by} initialEntries={[`/checks/vulnerabilities?by=${by}`]}>
        <VulnerabilitiesView namespaces={[]} onNavigateToResource={vi.fn()} />
      </MemoryRouter>
    </QueryClientProvider>,
  ))
}
const chip = (prefix: string) => Array.from(container.querySelectorAll<HTMLButtonElement>('button[aria-haspopup="dialog"]')).find((b) => b.textContent?.startsWith(prefix))

beforeEach(() => {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  vi.mocked(useVulnerabilities).mockReset()
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
})

describe('VulnerabilitiesView', () => {
  it('opens By fix by default and sets by only for the other views', () => {
    render('/checks/vulnerabilities')
    expect(lastParams().view).toBe('fix')
    expect(button('By fix')?.getAttribute('aria-pressed')).toBe('true')

    act(() => button('By image')!.click())
    expect(urlParams().get('by')).toBe('image')
    expect(lastParams().view).toBe('image')

    act(() => button('By fix')!.click())
    expect(urlParams().has('by')).toBe(false)
    expect(lastParams().view).toBe('fix')
  })

  it('filters to exposed rows through the URL and the request', () => {
    render('/checks/vulnerabilities?by=cve')
    expect(lastParams().exposed).toBe(false)
    act(() => button('Exposed')!.click())
    expect(urlParams().get('exposed')).toBe('1')
    expect(lastParams().exposed).toBe(true)
    act(() => button('Exposed')!.click())
    expect(urlParams().has('exposed')).toBe(false)
  })

  it('puts a row\'s workloads on one line, the names on hover, and marks only the exposed one when expanded', () => {
    render('/checks/vulnerabilities?by=image')
    // Collapsed: how many, how many exposed, and no names or per-name marks.
    const count = Array.from(rowButtons()[0].querySelectorAll('span.font-mono')).find((e) => e.textContent === '2')!
    expect(tipOf(count)).toBe('web and worker, in 1 namespace')
    const cell = count.closest('span.flex')!
    expect(cell.textContent).toBe('2·1 exposed')
    expect(marks()).toHaveLength(0)
    expect(rowButtons()[0].textContent).not.toContain('worker')
    act(() => rowButtons()[0].click())
    // Expanded: the mark sits beside web's link only.
    const marked = Array.from(marks()).map((m) => m.closest('li')?.textContent ?? '').filter(Boolean)
    expect(marked).toHaveLength(1)
    expect(marked[0]).toContain('web')
    expect(marked[0]).not.toContain('worker')
  })

  it('says exposure unknown after the count when no workload is known exposed but some may be', () => {
    vi.mocked(useVulnerabilities).mockImplementation((p) => {
      const data = response(p.view, true)
      data.cves = data.cves!.map((c) => ({ ...c, exposureUnknown: true }))
      return { data, isLoading: false, isFetching: false, isPlaceholderData: false, error: null, dataUpdatedAt: 0, refetch: vi.fn() } as unknown as ReturnType<typeof useVulnerabilities>
    })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } })
    act(() => root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/checks/vulnerabilities?by=cve']}>
          <VulnerabilitiesView namespaces={[]} onNavigateToResource={vi.fn()} />
        </MemoryRouter>
      </QueryClientProvider>,
    ))
    expect(rowButtons()[0].textContent).toContain('2·exposure unknown')
  })

  it('filters by severity from one dropdown, kept in the URL, and names what is selected', () => {
    render('/checks/vulnerabilities?by=cve')
    expect(chip('Severity')!.textContent).toBe('Severity')
    act(() => chip('Severity')!.click())
    // Counts inside, unrated last, and the first checkbox takes focus.
    expect(panelLabels()).toEqual(['Critical(1)', 'High(0)', 'Medium(0)', 'Low(0)', 'Unrated(0)'])
    expect(document.activeElement).toBe(check('Critical'))
    act(() => check('Critical').click())
    expect(urlParams().get('severity')).toBe('critical')
    expect(lastParams().severities).toEqual(['critical'])
    expect(chip('Critical')).toBeDefined()
    act(() => check('Unrated').click())
    expect(urlParams().get('severity')).toBe('critical,unknown')
    expect(chip('Severity: 2')).toBeDefined()
    // Escape closes it and gives focus back to the chip.
    act(() => { window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' })) })
    expect(document.activeElement).toBe(chip('Severity: 2'))
  })

  it('moves focus into the severity panel on every open, and back to its first checkbox after Clear all', () => {
    render('/checks/vulnerabilities?by=cve&severity=critical')
    vi.useFakeTimers()
    try {
      act(() => chip('Critical')!.click())
      expect(document.activeElement).toBe(check('Critical'))
      act(() => { window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' })) })
      // Let the exit finish, so the panel unmounts before the next open.
      act(() => { vi.advanceTimersByTime(1_000) })
      expect(document.body.querySelector('[role="dialog"]')).toBeNull()
      act(() => chip('Critical')!.click())
      act(() => { vi.advanceTimersByTime(1_000) })
      expect(document.activeElement).toBe(check('Critical'))

      const clear = document.body.querySelector<HTMLButtonElement>('button[aria-label="Clear severities"]')!
      act(() => clear.focus())
      act(() => clear.click())
      expect(urlParams().has('severity')).toBe(false)
      expect(clear.disabled).toBe(true)
      expect(document.activeElement).toBe(check('Critical'))
    } finally {
      vi.useRealTimers()
    }
  })

  it('gives each row one toggle, a real button that holds no control, with the risk badge beside it, in every view', () => {
    localStorage.setItem('radar-vulnerability-columns', JSON.stringify(['cve.epss']))
    try {
      for (const by of VIEW_KEYS) {
        renderWithBadges(by)
        const rows = rowButtons()
        expect(rows.length).toBeGreaterThan(0)
        for (const row of rows) {
          const toggle = toggleOf(row)
          expect(toggle.tagName, by).toBe('BUTTON')
          expect(toggle.getAttribute('aria-expanded'), by).toBe('false')
          // No control inside a button.
          expect(row.querySelectorAll('button button, button a, button input, button [tabindex]'), by).toHaveLength(0)
          // Tab stops on the toggle, then only on the row's controls: its risk badge.
          const stops = tabStops(row)
          expect(stops[0], by).toBe(toggle)
          expect(stops.slice(1).every((e) => e.hasAttribute('data-risk-badge')), by).toBe(true)
          expect(stops.slice(1), by).toHaveLength(1)
          // Tooltips in the summary carry no label, so the toggle's name is the row's text.
          expect(row.querySelector('[aria-label]:not(svg):not([data-risk-badge])'), by).toBeNull()
        }
        const name = document.getElementById(toggleOf(rows[0]).getAttribute('aria-labelledby')!)!.textContent
        expect(name).toContain(by === 'workload' ? 'and 2 more containers' : by === 'cve' ? 'KEV' : 'Privileged')
        if (by === 'image') {
          // Expanded, a workload's badge takes focus too.
          act(() => toggleOf(rows[0]).click())
          const expanded = document.getElementById(toggleOf(rows[0]).getAttribute('aria-controls')!)!
          expect(tabStops(expanded).some((e) => e.hasAttribute('data-risk-badge'))).toBe(true)
        }
      }
    } finally {
      localStorage.removeItem('radar-vulnerability-columns')
    }
  })

  it('puts the KEV pill and the risk badge right after the name on its first line, in every view', () => {
    const names: Record<string, string> = { image: 'app:1', fix: 'zlib', cve: 'CVE-2023-44487', workload: 'web' }
    for (const by of VIEW_KEYS) {
      renderWithBadges(by)
      const row = rowButtons()[0]
      const cells = row.querySelector('div.grid')!.children
      const nameLine = cells[0].firstElementChild!
      const parts = Array.from(nameLine.children)
      expect(parts[0].textContent, by).toContain(names[by])
      // The name gives way first; the badges keep their width.
      expect(parts[0].className, by).toMatch(/min-w-0|truncate/)
      expect(parts.at(-2)!.textContent, by).toMatch(/KEV/)
      expect(parts.at(-2)!.className, by).toContain('shrink-0')
      expect(parts.at(-1)!.hasAttribute('data-risk-badge'), by).toBe(true)
      expect(parts.at(-1)!.textContent, by).toBe('Privileged')
      expect(parts.at(-1)!.className, by).toContain('shrink-0')
      // No taller than the line, so rows with badges line up with rows without.
      for (const badge of parts.slice(-2)) expect(badge.className, by).toContain('h-4')
      // Nowhere else in the row: not in the Workloads cell, not on the line below.
      expect(row.querySelectorAll('[data-risk-badge]'), by).toHaveLength(1)
      expect(Array.from(row.querySelectorAll('.badge-sm')).filter((b) => b.textContent?.includes('KEV')), by).toHaveLength(1)
      expect(cells[0].children[1]?.textContent ?? '', by).not.toMatch(/KEV|Privileged/)
    }
  })

  it('toggles a row from a click anywhere on its summary, but not after a drag that selected text, nor from its expanded part', () => {
    render('/checks/vulnerabilities?by=workload')
    const row = rowButtons()[0]
    const toggle = toggleOf(row)
    const expanded = () => toggle.getAttribute('aria-expanded')
    const findings = row.querySelector('div.grid')!.children[1]
    const click = (el: Element) => act(() => { el.dispatchEvent(new MouseEvent('click', { bubbles: true })) })
    click(findings)
    expect(expanded()).toBe('true')
    click(findings)
    expect(expanded()).toBe('false')
    // The chevron toggles once per click, not once for it and once for the row.
    act(() => toggle.click())
    expect(expanded()).toBe('true')
    act(() => toggle.click())
    expect(expanded()).toBe('false')
    // A drag that selected text in the row leaves it as it was.
    const selection = vi.spyOn(window, 'getSelection').mockReturnValue({ isCollapsed: false, toString: () => 'web', anchorNode: findings, focusNode: findings } as unknown as Selection)
    try {
      click(findings)
      expect(expanded()).toBe('false')
    } finally {
      selection.mockRestore()
    }
    // Links and text in the expanded part keep their own action.
    click(findings)
    expect(expanded()).toBe('true')
    act(() => button('Open web')!.click())
    expect(expanded()).toBe('true')
    click(document.getElementById(toggle.getAttribute('aria-controls')!)!.querySelector('span')!)
    expect(expanded()).toBe('true')
  })

  it('reads a shared link\'s severities into the dropdown', () => {
    render('/checks/vulnerabilities?severity=high')
    expect(chip('High')).toBeDefined()
    expect(lastParams().severities).toEqual(['high'])
  })

  it('counts the exposed workloads beside the mark on rows that span workloads', () => {
    render('/checks/vulnerabilities')
    expect(container.textContent).toContain('1 exposed')
    expect(container.textContent).not.toMatch(/\d+ of \d+ exposed/)
    render('/checks/vulnerabilities', false)
    expect(container.textContent).not.toContain('exposed')
  })

  it('shows the route, nothing, or Exposure unknown per workload', () => {
    render('/checks/vulnerabilities?by=workload')
    const rows = rowButtons()
    const cell = (i: number) => rows[i].querySelector('div.grid')!.children[2].textContent
    expect(cell(0)).toBe('LoadBalancer shop/web and 1 more')
    expect(cell(1)).toBe('Exposure unknown')
    expect(cell(2)).toBe('')
  })

  it('offers See traffic in an exposed workload\'s expanded row, never inside the row\'s toggle', () => {
    render('/checks/vulnerabilities?by=workload')
    expect(button('See traffic')).toBeUndefined()
    act(() => rowButtons()[0].click())
    const link = button('See traffic')
    expect(link).toBeDefined()
    expect(link!.parentElement!.closest('button')).toBeNull()
  })

  it('leaves out the chip, sort hint, mark and route column when Radar reports no exposure', () => {
    render('/checks/vulnerabilities', false)
    expect(button('Exposed')).toBeUndefined()
    expect(container.textContent).not.toContain('Severity, then exposure')
    expect(marks()).toHaveLength(0)

    render('/checks/vulnerabilities?by=workload', false)
    expect(container.textContent).not.toContain('Exposed via')
    expect(container.textContent).not.toContain('Exposure unknown')
  })

  it('says how many rows match the filters and clears them, keeping the view', () => {
    render('/checks/vulnerabilities?by=cve&severity=critical&exposed=1&resource=Deployment%2Fshop%2Fweb')
    expect(container.textContent).toMatch(/\d+ CVEs? match/)
    expect(container.textContent).not.toContain('Totals ignore the filters')
    act(() => button('Clear filters')!.click())
    expect(urlParams().get('by')).toBe('cve')
    expect(urlParams().get('resource')).toBe('Deployment/shop/web')
    expect(urlParams().has('severity')).toBe(false)
    expect(urlParams().has('exposed')).toBe(false)
    expect(button('Clear filters')).toBeUndefined()
  })

  it('keeps the sort rule in a hint, not a line above the table', () => {
    render('/checks/vulnerabilities')
    expect(container.textContent).toContain('Severity, then exposure')
    expect(container.textContent).not.toContain('Sorted:')
    expect(container.querySelector('[aria-label^="Sort: Most severe first"]')).not.toBeNull()
  })

  it('names the rebuild caveat on the Upgrade header instead of a line', () => {
    render('/checks/vulnerabilities')
    expect(container.textContent).not.toContain('Upgrading a package')
  })

  it('filters to known exploited CVEs and marks them with the catalog dates', () => {
    render('/checks/vulnerabilities?by=cve', true, readyIntel)
    expect(lastParams().kev).toBe(false)
    act(() => button('Known exploited')!.click())
    expect(urlParams().get('kev')).toBe('1')
    expect(lastParams().kev).toBe(true)
    const badge = Array.from(rowButtons()[0].querySelectorAll('.badge-sm')).find((b) => b.textContent === 'KEV')!
    const tip = tipOf(badge)
    expect(tip).toContain('Federal due date')
    expect(tip).toContain('Ransomware use: not known')
    // EPSS is an optional column, off until turned on in Columns.
    expect(container.textContent).not.toContain('94%')
  })

  it('shows EPSS on By CVE once its column is turned on', () => {
    localStorage.setItem('radar-vulnerability-columns', JSON.stringify(['cve.epss']))
    try {
      render('/checks/vulnerabilities?by=cve', true, readyIntel)
      expect(container.textContent).toContain('EPSS')
      expect(container.textContent).toContain('94%')
    } finally {
      localStorage.removeItem('radar-vulnerability-columns')
    }
  })

  it("shows a calm no-data chip, not a filter that would read as none, when Radar Cloud's catalog isn't available", () => {
    render('/checks/vulnerabilities?by=cve', true, { kev: { state: 'unavailable', error: 'couldn\'t reach Radar Cloud' }, epss: { state: 'unavailable' } })
    expect(button('Known exploited')).toBeUndefined()
    const chip = container.querySelector('[aria-label^="Known exploited:"]')
    expect(chip?.textContent).toContain('no data')
    expect(chip?.getAttribute('aria-label')).toContain("isn't available from Radar Cloud")
    expect(chip?.getAttribute('aria-label')).not.toContain('kevFeed')
    expect(chip?.getAttribute('href')).toBeNull()
    // Nothing on the page reads as a failure, and there is no EPSS to show.
    expect(container.textContent).not.toContain('unavailable')
    expect(container.textContent).not.toContain('EPSS')
  })

  it('keeps a shared Known exploited filter while Radar Cloud\'s catalog loads', () => {
    vi.mocked(useVulnerabilities).mockImplementation((p) => (p.kev
      ? { data: undefined, isLoading: false, isFetching: true, isPlaceholderData: false, error: new ApiError('still loading', 503, { error_code: 'kev_loading' }), dataUpdatedAt: 0, refetch: vi.fn() }
      : { data: response(p.view, true), isLoading: false, isFetching: false, isPlaceholderData: false, error: null, dataUpdatedAt: 0, refetch: vi.fn() }
    ) as unknown as ReturnType<typeof useVulnerabilities>)
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } })
    act(() => root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/checks/vulnerabilities?by=cve&kev=1']}>
          <VulnerabilitiesView namespaces={[]} onNavigateToResource={vi.fn()} />
          <Probe />
        </MemoryRouter>
      </QueryClientProvider>,
    ))
    expect(urlParams().get('kev')).toBe('1')
    expect(lastParams().kev).toBe(true)
    expect(readSettles(new ApiError('still loading', 503, { error_code: 'kev_loading' }))).toBe(true)
    expect(readSettles(new ApiError('none', 503, { error_code: 'kev_unavailable' }))).toBe(false)
  })

  it('keeps a refused Known exploited link, says why, and refuses the CSV', () => {
    const unavailable = { kev: { state: 'unavailable' as const, error: "couldn't reach Radar Cloud: this Radar hasn't connected to it yet" }, epss: { state: 'unavailable' as const } }
    vi.mocked(useVulnerabilities).mockImplementation((p) => (p.kev
      ? { data: undefined, isLoading: false, isFetching: false, isPlaceholderData: false, error: new ApiError('KEV data unavailable', 503, { error_code: 'kev_unavailable' }), dataUpdatedAt: 0, refetch: vi.fn() }
      : { data: response(p.view, true, unavailable), isLoading: false, isFetching: false, isPlaceholderData: false, error: null, dataUpdatedAt: 0, refetch: vi.fn() }
    ) as unknown as ReturnType<typeof useVulnerabilities>)
    features.current = { vulnerabilityIntel: true, vulnerabilitiesExport: true }
    try {
      const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } })
      act(() => root.render(
        <QueryClientProvider client={client}>
          <MemoryRouter initialEntries={['/checks/vulnerabilities?by=cve&kev=1']}>
            <VulnerabilitiesView namespaces={[]} onNavigateToResource={vi.fn()} />
            <Probe />
          </MemoryRouter>
        </QueryClientProvider>,
      ))
      // The link's filter stays; the rows are read without it, and the page says so.
      expect(urlParams().get('kev')).toBe('1')
      expect(lastParams().kev).toBe(false)
      expect(container.textContent).toContain("The Known exploited filter can't be applied, so every row is listed.")
      expect(container.textContent).toContain("couldn't reach Radar Cloud")
      // Neither download would honour the filter.
      act(() => container.querySelector<HTMLButtonElement>('button[aria-label="More actions"]')!.click())
      const downloads = Array.from(document.querySelectorAll('[role="menuitem"]')).filter((el) => el.textContent?.includes('as CSV'))
      expect(downloads).toHaveLength(2)
      for (const d of downloads) {
        expect(d.getAttribute('aria-disabled')).toBe('true')
        expect(document.getElementById(d.getAttribute('aria-describedby') ?? '')?.textContent).toContain('the file would list every row')
      }
      act(() => button('Remove the filter')!.click())
      expect(urlParams().get('kev')).toBeNull()
      expect(container.textContent).not.toContain("can't be applied")
    } finally {
      features.current = { vulnerabilityIntel: true }
    }
  })

  it('applies a refused Known exploited link again once a newer answer has the catalog, without looping', () => {
    vi.mocked(useVulnerabilities).mockImplementation((p) => (p.kev
      ? { data: undefined, isLoading: false, isFetching: true, isPlaceholderData: false, error: new ApiError('KEV data unavailable', 503, { error_code: 'kev_unavailable' }), errorUpdatedAt: 100, dataUpdatedAt: 0, refetch: vi.fn() }
      : { data: response(p.view, true, readyIntel), isLoading: false, isFetching: false, isPlaceholderData: false, error: null, dataUpdatedAt: 200, refetch: vi.fn() }
    ) as unknown as ReturnType<typeof useVulnerabilities>)
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } })
    act(() => root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/checks/vulnerabilities?by=cve&kev=1']}>
          <VulnerabilitiesView namespaces={[]} onNavigateToResource={vi.fn()} />
          <Probe />
        </MemoryRouter>
      </QueryClientProvider>,
    ))
    // Refused at 100, read without it, ready at 200: asked again, and the
    // cached refusal from 100 doesn't count a second time.
    expect(lastParams().kev).toBe(true)
    expect(urlParams().get('kev')).toBe('1')
    expect(container.textContent).not.toContain("can't be applied")
  })

  it('waits for a scan before showing the Known exploited chip and its count', () => {
    vi.mocked(useVulnerabilities).mockImplementation((p) => {
      const data = response(p.view, true, readyIntel)
      data.summary = { ...data.summary, imagesScanned: 0, imagesUnscanned: 2, kevCves: 0 }
      return { data, isLoading: false, isFetching: false, isPlaceholderData: false, error: null, dataUpdatedAt: 0, refetch: vi.fn() } as unknown as ReturnType<typeof useVulnerabilities>
    })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } })
    act(() => root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/checks/vulnerabilities?by=cve']}>
          <VulnerabilitiesView namespaces={[]} onNavigateToResource={vi.fn()} />
          <Probe />
        </MemoryRouter>
      </QueryClientProvider>,
    ))
    expect(container.textContent).not.toContain('Known exploited')
  })

  it("says the Known exploited count comes from Trivy's findings", () => {
    vi.useFakeTimers()
    try {
      render('/checks/vulnerabilities?by=cve', true, readyIntel)
      act(() => button('Known exploited')!.focus())
      act(() => { vi.advanceTimersByTime(1_000) })
      expect(document.body.textContent).toContain("The count comes from Trivy's findings, so it can miss some.")
    } finally {
      vi.useRealTimers()
    }
  })

  it('leaves out the KEV chip and EPSS column for a Radar that predates them', () => {
    localStorage.setItem('radar-vulnerability-columns', JSON.stringify(['cve.epss']))
    features.current = { vulnerabilities: true }
    try {
      render('/checks/vulnerabilities?by=cve&kev=1')
    } finally {
      features.current = { vulnerabilityIntel: true }
      localStorage.removeItem('radar-vulnerability-columns')
    }
    // A shared link's kev=1 isn't sent to a Radar that would ignore it, and
    // the page says the filter isn't applied, naming no product.
    expect(lastParams().kev).toBe(false)
    expect(button('Known exploited')).toBeUndefined()
    expect(container.textContent).not.toContain('EPSS')
    expect(container.textContent).not.toContain('KEV')
    expect(container.textContent).toContain("The Known exploited filter can't be applied, so every row is listed. This Radar has no data on known exploited CVEs.")
    // Outside Radar Cloud there is nothing to upgrade to for KEV.
    expect(container.textContent).not.toContain('Radar Cloud')
  })

  it('shows nothing about KEV on a Radar without Radar Cloud', () => {
    render('/checks/vulnerabilities?by=cve')
    expect(button('Known exploited')).toBeUndefined()
    expect(container.querySelector('[aria-label^="Known exploited:"]')).toBeNull()
    for (const word of ['KEV', 'EPSS', 'Known exploited', 'Radar Cloud']) expect(container.textContent).not.toContain(word)
  })

  it('asks for a newer Radar in Radar Cloud when the cluster\'s Radar predates KEV', () => {
    features.current = { vulnerabilities: true }
    features.mode = 'cloud'
    try {
      render('/checks/vulnerabilities?by=cve')
    } finally {
      features.current = { vulnerabilityIntel: true }
      features.mode = 'in-cluster'
    }
    expect(container.textContent).toContain('Known exploited CVEs and EPSS scores need')
    expect(container.textContent).toContain('on this cluster')
  })

  it('never polls for KEV: a loading answer gets one look, then the usual interval', () => {
    const loading = response('cve', false, { kev: { state: 'loading' }, epss: { state: 'loading' } })
    const ready = response('cve', false, readyIntel)
    expect(vulnerabilitiesRefetchInterval({ view: 'cve' }, ready, 1)).toBe(300_000)
    expect(vulnerabilitiesRefetchInterval({ view: 'cve' }, loading, 1)).toBe(45_000)
    expect(vulnerabilitiesRefetchInterval({ view: 'cve' }, loading, 2)).toBe(300_000)
    expect(vulnerabilitiesRefetchInterval({ view: 'summary' }, loading, 1)).toBe(45_000)
    expect(vulnerabilitiesRefetchInterval({ view: 'summary' }, loading, 2)).toBe(60_000)
    expect(vulnerabilitiesRefetchInterval({ view: 'cve' }, response('cve', false), 1)).toBe(300_000)
  })
})
