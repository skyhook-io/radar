// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '../../api/client'
import { useVulnerabilities, vulnerabilitiesPath, type VulnerabilitiesResponse } from '../../api/vulnerabilities'
import { daysSince, isoDate } from '../vulnerabilities/columns'
import { VulnerabilitiesView } from './VulnerabilitiesView'

// Whether this Radar has the CSV export, which puts the Download items in the menu.
const feature = vi.hoisted(() => ({ exportSupport: 'unsupported' }))
vi.mock('../../api/client', async (importOriginal) => ({
  ...await importOriginal<typeof import('../../api/client')>(),
  useCapabilities: () => ({ data: { features: {} } }),
  useRadarFeature: () => ({ support: feature.exportSupport, guard: <T,>(fn: () => T) => fn() }),
}))
vi.mock('../../api/apiResources', () => ({ useAPIResources: () => ({ data: [{ group: 'aquasecurity.github.io', name: 'vulnerabilityreports' }] }) }))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { context: 'test', clusterName: 'test', state: 'connected' } }) }))
vi.mock('../../hooks/useDesktopDownload', () => ({ useDesktopDownload: () => undefined }))
vi.mock('./ChecksViewTabs', () => ({ ChecksViewTabs: () => null }))
vi.mock('../../api/vulnerabilities', async (importOriginal) => ({
  ...await importOriginal<typeof import('../../api/vulnerabilities')>(),
  useVulnerabilities: vi.fn(),
}))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const zero = { critical: 0, high: 0, medium: 0, low: 0, unknown: 0 }

// eolCount null is an older Radar, which sends no end-of-life count.
function response(view: VulnerabilitiesResponse['view'], eolCount: number | null): VulnerabilitiesResponse {
  return {
    source: 'trivy-operator',
    view,
    summary: { imagesScanned: 1, imagesClean: 0, imagesUnscanned: 0, imagesWithCritical: 1, fixableCriticalHighCves: 1, workloadsWithCriticalOrHigh: 1, workloads: 1, counts: { ...zero, critical: 1 }, ...(eolCount === null ? {} : { imagesOsEndOfLife: eolCount }) },
    coverage: { complete: true, gaps: [], inactiveReports: 0 },
    images: [{
      id: 'img', image: 'nginx:1.19.0', digest: 'sha256:4f8c3a1b2d', os: 'debian 10.4', osEndOfLife: true, scanner: { name: 'Trivy', version: '0.76.1' }, scannedAt: '2026-11-20T12:00:00Z',
      counts: { ...zero, critical: 1 }, fixable: { ...zero, critical: 1 }, matching: 1, workloads: [], workloadsTotal: 0, findingsTotal: 1,
      findings: [{ id: 'CVE-1', severity: 'critical', package: 'openssl', installedVersion: '1.1', packageUrl: 'pkg:deb/debian/openssl@1.1' }],
      report: { kind: 'VulnerabilityReport', namespace: 'shop', name: 'r' },
    }],
    cves: [{ id: 'CVE-1', severity: 'critical', packages: ['openssl'], fixable: true, fixableImages: 1, images: 1, workloads: 1, publishedAt: '2020-12-10T04:15:11Z', affected: [] }],
  }
}

let container: HTMLDivElement
let root: Root
function Probe() {
  return <output data-testid="location">{useLocation().search}</output>
}
const urlParams = () => new URLSearchParams(container.querySelector('[data-testid="location"]')!.textContent ?? '')

function render(path: string, eolCount: number | null = 3, shape: (r: VulnerabilitiesResponse) => VulnerabilitiesResponse | undefined = (r) => r, error: unknown = null) {
  vi.mocked(useVulnerabilities).mockImplementation((p) => ({
    data: shape(response(p.view, eolCount)), isLoading: false, isFetching: false, isPlaceholderData: false, error, dataUpdatedAt: 0, refetch: vi.fn(),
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
const menuButton = () => container.querySelector<HTMLButtonElement>('button[aria-label="More actions"]')
const menuItems = () => Array.from(container.querySelectorAll<HTMLButtonElement>('[role="menu"] [role^="menuitem"]'))
const menuItem = (label: string) => menuItems().find((b) => b.textContent === label)
const heads = () => Array.from(container.querySelectorAll('.uppercase')).map((h) => h.textContent ?? '')
const lastParams = () => vi.mocked(useVulnerabilities).mock.calls.at(-1)![0]
// A table row's summary: a click anywhere on it, off its controls, toggles the row.
const rowButtons = () => Array.from(container.querySelectorAll<HTMLElement>('[data-row-summary]'))
const moreChip = () => Array.from(container.querySelectorAll<HTMLButtonElement>('button[aria-haspopup="dialog"]')).find((b) => b.textContent?.startsWith('More filters'))
const panelCheck = (label: string) => Array.from(document.body.querySelectorAll('[role="dialog"] label')).find((l) => l.textContent?.startsWith(label))?.querySelector<HTMLInputElement>('input[type="checkbox"]')
const openMore = () => act(() => moreChip()!.click())

beforeEach(() => {
  feature.exportSupport = 'unsupported'
  localStorage.clear()
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  vi.mocked(useVulnerabilities).mockReset()
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
})

describe('Vulnerabilities optional columns', () => {
  it('keeps them off until turned on from the page menu, and remembers the choice in this browser', () => {
    render('/checks/vulnerabilities?by=cve')
    expect(heads().some((h) => h.includes('Published'))).toBe(false)
    expect(container.textContent).not.toContain('2020-12-10')

    act(() => menuButton()!.click())
    const show = menuItem('Show Published')!
    expect(show.getAttribute('role')).toBe('menuitemcheckbox')
    expect(show.getAttribute('aria-checked')).toBe('false')
    act(() => show.click())
    // A setting, not an action: the menu stays open and shows it checked.
    expect(menuItem('Show Published')!.getAttribute('aria-checked')).toBe('true')
    expect(heads().some((h) => h.includes('Published'))).toBe(true)
    expect(container.textContent).toContain('2020-12-10')
    expect(JSON.parse(localStorage.getItem('radar-vulnerability-columns')!)).toEqual(['cve.published'])

    act(() => root.unmount())
    root = createRoot(container)
    render('/checks/vulnerabilities?by=cve')
    expect(container.textContent).toContain('2020-12-10')
  })

  it('groups the menu: downloads, then the view\'s columns after a divider, with no filter items', () => {
    feature.exportSupport = 'supported'
    render('/checks/vulnerabilities?by=cve')
    act(() => menuButton()!.click())
    expect(menuItems().map((b) => b.textContent)).toEqual([
      'Download By CVE as CSV', 'Download all findings as CSV', 'Show Published', 'Show Age',
    ])
    expect(container.querySelectorAll('[role="menu"] .h-px')).toHaveLength(1)

    act(() => { document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' })) })
    act(() => button('By fix')!.click())
    act(() => menuButton()!.click())
    expect(menuItems().map((b) => b.textContent)).toEqual(['Download By fix as CSV', 'Download all findings as CSV'])
    expect(container.querySelectorAll('[role="menu"] .h-px')).toHaveLength(0)
  })

  it('leaves out a group with nothing in it, and the menu when every group is empty', () => {
    render('/checks/vulnerabilities?by=cve')
    act(() => menuButton()!.click())
    expect(menuItems().map((b) => b.textContent)).toEqual(['Show Published', 'Show Age'])
    expect(container.querySelectorAll('[role="menu"] .h-px')).toHaveLength(0)

    // By fix has no columns, and without the CSV export no downloads.
    act(() => root.unmount())
    root = createRoot(container)
    render('/checks/vulnerabilities?by=fix')
    expect(menuButton()).toBeNull()
  })

  it('shows OS and Scanner on By image, the OS moving into its column in the same quiet text', () => {
    render('/checks/vulnerabilities?by=image')
    act(() => menuButton()!.click())
    expect(menuItems().map((b) => b.textContent)).toEqual(['Show OS', 'Show Scanner', 'Show Package URL'])
    act(() => menuItem('Show OS')!.click())
    act(() => menuItem('Show Scanner')!.click())
    expect(heads().some((h) => h.includes('OS') && h.includes('Scanner'))).toBe(true)
    expect(container.textContent).toContain('Trivy 0.76.1')
    const grid = rowButtons()[0].querySelector('div.grid')!
    expect(grid.children[0].textContent).toBe('nginx:1.19.0')
    expect(grid.children[1].textContent).toBe('debian 10.4·end of life')
    expect(container.querySelector('.badge-sm')).toBeNull()
  })

  it('shows each finding\'s package URL in an expanded image', () => {
    localStorage.setItem('radar-vulnerability-columns', JSON.stringify(['image.packageUrl']))
    render('/checks/vulnerabilities?by=image')
    act(() => rowButtons()[0].click())
    expect(container.textContent).toContain('pkg:deb/debian/openssl@1.1')
    // The finding's severity is coloured text, not a pill.
    expect(container.querySelector('.badge-sm')).toBeNull()
    expect(Array.from(container.querySelectorAll('span')).some((e) => e.textContent === 'Critical' && e.className.includes('text-red'))).toBe(true)
  })

  it('shows Age in days next to Published', () => {
    localStorage.setItem('radar-vulnerability-columns', JSON.stringify(['cve.published', 'cve.age']))
    render('/checks/vulnerabilities?by=cve')
    const days = daysSince('2020-12-10T04:15:11Z')!
    expect(container.textContent).toContain(`2020-12-10${days.toLocaleString('en-US')} d`)
  })

  it('shows a dash for Age, not 0 d, when the date does not parse', () => {
    localStorage.setItem('radar-vulnerability-columns', JSON.stringify(['cve.published', 'cve.age']))
    render('/checks/vulnerabilities?by=cve', 3, (r) => ({ ...r, cves: r.cves!.map((c) => ({ ...c, publishedAt: 'not a date' })) }))
    expect(container.textContent).not.toContain('0 d')
    expect(container.textContent).toContain('—')
  })

  it('explains Published on its column head', () => {
    localStorage.setItem('radar-vulnerability-columns', JSON.stringify(['cve.published']))
    render('/checks/vulnerabilities?by=cve')
    const head = Array.from(container.querySelectorAll('span.underline')).find((h) => h.textContent === 'Published')
    expect(head).toBeTruthy()
  })

  it('puts the OS and end of life on the image name\'s line as quiet text, and the digest only on hover', () => {
    vi.useFakeTimers()
    try {
      render('/checks/vulnerabilities?by=image')
      const cell = rowButtons()[0].querySelector('div.grid')!.children[0]
      expect(cell.children[0].textContent).toBe('nginx:1.19.0· debian 10.4·end of life')
      expect(container.querySelector('.badge-sm')).toBeNull()
      expect(rowButtons()[0].textContent).not.toContain('sha256')
      const name = Array.from(cell.querySelectorAll('span')).filter((e) => e.textContent === 'nginx:1.19.0').at(-1)!
      act(() => { name.dispatchEvent(new MouseEvent('mouseover', { bubbles: true })) })
      act(() => { vi.advanceTimersByTime(1_000) })
      expect(document.body.textContent).toContain('sha256:4f8c3a1b2d')
    } finally {
      vi.useRealTimers()
    }
  })

  it('keeps the CVE severity as coloured text in its cell', () => {
    render('/checks/vulnerabilities?by=cve')
    const grid = rowButtons()[0].querySelector('div.grid')!
    expect(grid.children[1].textContent).toBe('Critical')
    expect(grid.children[1].classList.contains('badge-sm')).toBe(false)
  })

  it('counts the days since publication, not since detection', () => {
    expect(daysSince('2020-01-10T00:00:00Z', Date.parse('2026-01-10T12:00:00Z'))).toBe(2192)
    expect(daysSince('2030-01-01T00:00:00Z', Date.parse('2026-01-10T12:00:00Z'))).toBe(0)
    expect(daysSince('not a date')).toBeUndefined()
    expect(isoDate('2020-12-10T04:15:11Z')).toBe('2020-12-10')
  })
})

describe('More filters', () => {
  it('holds the OS end of life filter, through the URL and the request, and counts it', () => {
    render('/checks/vulnerabilities?by=image')
    expect(moreChip()!.textContent).toBe('More filters')
    expect(lastParams().osEndOfLife).toBe(false)
    openMore()
    expect(Array.from(document.body.querySelectorAll('[role="dialog"] label')).map((l) => l.textContent)).toEqual([
      'Fix availableOnly findings the scanner lists a fixed release for.',
      "OS end of life(3)Only images whose OS release Trivy reports as end of life. Images not scanned yet stay listed: their OS is unknown.",
    ])
    act(() => panelCheck('OS end of life')!.click())
    expect(urlParams().get('eol')).toBe('1')
    expect(lastParams().osEndOfLife).toBe(true)
    expect(vulnerabilitiesPath(lastParams())).toContain('eol=1')
    expect(moreChip()!.textContent).toBe('More filters · 1')
    act(() => panelCheck('Fix available')!.click())
    expect(urlParams().get('fixable')).toBe('1')
    expect(moreChip()!.textContent).toBe('More filters · 2')

    // They count as filters: the match line offers to clear them.
    act(() => button('Clear filters')!.click())
    expect(urlParams().has('eol')).toBe(false)
    expect(urlParams().has('fixable')).toBe(false)
    expect(urlParams().get('by')).toBe('image')
    expect(lastParams().osEndOfLife).toBe(false)
    expect(moreChip()!.textContent).toBe('More filters')
  })

  it('clears only its own filters with Clear all', () => {
    render('/checks/vulnerabilities?by=image&eol=1&fixable=1&severity=critical&q=nginx')
    openMore()
    const clear = Array.from(document.body.querySelectorAll<HTMLButtonElement>('button')).find((b) => b.getAttribute('aria-label') === 'Clear more filters')!
    act(() => clear.focus())
    act(() => clear.click())
    expect(urlParams().has('eol')).toBe(false)
    expect(urlParams().has('fixable')).toBe(false)
    expect(urlParams().get('severity')).toBe('critical')
    expect(urlParams().get('q')).toBe('nginx')
    // The button disables itself, so focus goes to the panel's first checkbox.
    expect(document.activeElement).toBe(panelCheck('Fix available'))
  })

  it('hands focus to the chip before it when Clear all takes away the last filter More filters offers', () => {
    // By fix offers only the end-of-life filter, and only while a link sets it.
    render('/checks/vulnerabilities?by=fix&eol=1', 0)
    openMore()
    const clear = Array.from(document.body.querySelectorAll<HTMLButtonElement>('button')).find((b) => b.getAttribute('aria-label') === 'Clear more filters')!
    act(() => clear.focus())
    act(() => clear.click())
    expect(urlParams().has('eol')).toBe(false)
    expect(moreChip()).toBeUndefined()
    const severity = Array.from(container.querySelectorAll('button[aria-haspopup="dialog"]')).find((b) => b.textContent === 'Severity')
    expect(severity).toBeDefined()
    expect(document.activeElement).toBe(severity)
  })

  it('shows a link\'s end-of-life filter as on, with no menu item to hide it', () => {
    render('/checks/vulnerabilities?by=image&eol=1')
    expect(moreChip()!.textContent).toBe('More filters · 1')
    openMore()
    expect(panelCheck('OS end of life')!.checked).toBe(true)
    act(() => menuButton()!.click())
    expect(menuItems().some((b) => b.textContent?.includes('filter'))).toBe(false)
  })

  it('offers no OS end of life filter for a Radar that sends no end-of-life count, or when there is none', () => {
    for (const count of [null, 0]) {
      render('/checks/vulnerabilities?by=image', count)
      openMore()
      expect(panelCheck('OS end of life')).toBeUndefined()
      expect(panelCheck('Fix available')).toBeDefined()
      act(() => { window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' })) })
    }
  })

  it('is left out of By fix when it has nothing else to offer', () => {
    render('/checks/vulnerabilities?by=fix', null)
    expect(moreChip()).toBeUndefined()
    render('/checks/vulnerabilities?by=fix')
    openMore()
    expect(panelCheck('Fix available')).toBeUndefined()
    expect(panelCheck('OS end of life')).toBeDefined()
  })
})

describe('No data', () => {
  it('explains the page and offers one install step when the cluster has no Trivy Operator', () => {
    render('/checks/vulnerabilities', 3, () => undefined, new ApiError('kind unknown', 404, { error_code: 'kind_unknown' }))
    const panel = container.querySelector('section[aria-label="Trivy Operator not installed"]')!
    expect(panel.textContent).toContain("Trivy Operator isn't installed in this cluster")
    expect(panel.querySelectorAll('li')).toHaveLength(4)
    expect(Array.from(panel.querySelectorAll('a')).map((a) => a.textContent?.trim())).toEqual(['Install Trivy Operator'])
    expect(container.textContent).toContain("Known CVEs in the images that run now, from Trivy Operator's reports.")
    expect(menuButton()).toBeNull()
  })

  it('offers a Clear filters action when nothing matches', () => {
    render('/checks/vulnerabilities?by=cve&q=nothing', 3, (r) => ({ ...r, cves: [] }))
    expect(container.textContent).toContain('Nothing matches these filters')
    const clear = Array.from(container.querySelectorAll('button')).filter((b) => b.textContent === 'Clear filters')
    expect(clear.length).toBeGreaterThan(0)
    act(() => clear.at(-1)!.click())
    expect(urlParams().has('q')).toBe(false)
    expect(urlParams().get('by')).toBe('cve')
  })

  it('says nothing matches, with Clear filters, for a workload whose images the end-of-life filter leaves out', () => {
    render('/checks/vulnerabilities?by=image&eol=1&workload=Deployment/shop/web', 3, (r) => ({
      ...r, images: [], unscanned: [{ image: 'acme/pending:1', workloads: [{ kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' }], workloadsTotal: 1 }],
    }))
    expect(container.textContent).toContain('Nothing matches these filters')
    expect(container.textContent).not.toContain('No report yet for the images web runs')
    expect(button('Clear filters')).toBeDefined()
  })

  it('counts the clean images the end-of-life filter keeps, rather than saying nothing matches', () => {
    render('/checks/vulnerabilities?by=image&eol=1', 3, (r) => ({
      ...r, images: [], clean: [{ id: 'sha256:eol', image: 'acme/old:1', scannedAt: '2026-11-01T00:00:00Z', workloads: [{ kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' }], workloadsTotal: 1, osEndOfLife: true, report: { kind: 'VulnerabilityReport', group: 'aquasecurity.github.io', namespace: 'shop', name: 'r' } }],
    }))
    expect(container.textContent).not.toContain('Nothing matches these filters')
    expect(container.textContent).toContain('None of the 1 matching image has a reported CVE')
    expect(container.textContent).toContain('1 image match')
    expect(container.textContent).toContain('1 scanned image has no reported CVEs')
  })

  it('leaves clean images out of the count under a filter on findings', () => {
    render('/checks/vulnerabilities?by=image&severity=critical', 3, (r) => ({
      ...r, images: [], clean: [{ id: 'sha256:clean', image: 'acme/new:1', scannedAt: '2026-11-01T00:00:00Z', workloads: [{ kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' }], workloadsTotal: 1, report: { kind: 'VulnerabilityReport', group: 'aquasecurity.github.io', namespace: 'shop', name: 'r' } }],
    }))
    expect(container.textContent).toContain('Nothing matches these filters')
    expect(container.textContent).toContain('0 images match')
  })

  it('offers no column the answer has no data for, and draws none a browser had on', () => {
    localStorage.setItem('radar-vulnerability-columns', JSON.stringify(['image.scanner', 'image.os']))
    // An older Radar: no scanner, no purls, no end-of-life count.
    render('/checks/vulnerabilities?by=image', null, (r) => ({ ...r, images: r.images!.map((i) => ({ ...i, scanner: undefined, findings: i.findings.map((f) => ({ ...f, packageUrl: undefined })) })) }))
    expect(heads().some((h) => h.includes('Scanner'))).toBe(false)
    expect(heads().some((h) => h.includes('OS'))).toBe(true)
    act(() => menuButton()!.click())
    expect(menuItems().map((b) => b.textContent)).toEqual(['Show OS'])

    act(() => root.unmount())
    root = createRoot(container)
    render('/checks/vulnerabilities?by=cve', null, (r) => ({ ...r, cves: r.cves!.map((c) => ({ ...c, publishedAt: undefined })) }))
    expect(menuButton()).toBeNull()
  })
})

describe('Owner column', () => {
  const workload = (name: string) => ({ kind: 'Deployment', group: 'apps', namespace: 'shop', name, counts: { ...zero, high: 1 }, fixable: zero, containers: [] })
  function renderWorkloads(ownership: boolean, owners: boolean | 'fold' = true) {
    vi.mocked(useVulnerabilities).mockImplementation((p) => ({
      data: {
        ...response(p.view, 0),
        workloads: [workload('web'), workload('plain')],
        ...(ownership ? {
          ownership: { teamLabel: 'team' },
          owners: !owners ? [] : [{ kind: 'Deployment', group: 'apps', namespace: 'shop', name: owners === 'fold' ? 'folded' : 'web', manager: { tool: 'helm', kind: 'HelmRelease', namespace: 'shop', name: 'web-release', chart: 'web-1.2.0' }, team: 'payments', teamFrom: 'workload' }],
        } : {}),
      },
      isLoading: false, isFetching: false, isPlaceholderData: false, error: null, dataUpdatedAt: 0, refetch: vi.fn(),
    } as unknown as ReturnType<typeof useVulnerabilities>))
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } })
    act(() => root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/checks/vulnerabilities?by=workload']}>
          <VulnerabilitiesView namespaces={[]} onNavigateToResource={vi.fn()} />
        </MemoryRouter>
      </QueryClientProvider>,
    ))
  }

  it('is off by default and shows only what Radar knows when on', () => {
    renderWorkloads(true)
    expect(heads().some((h) => h.includes('Owner'))).toBe(false)
    expect(container.textContent).not.toContain('web-release')
    act(() => menuButton()!.click())
    act(() => menuItem('Show Owner')!.click())
    expect(heads().some((h) => h.includes('Owner'))).toBe(true)
    expect(container.textContent).toContain('web-release')
    expect(container.textContent).toContain('Helm · web-1.2.0')
    expect(container.textContent).toContain('team: payments')
    // The unmanaged workload's owner cell is empty, not a guess.
    expect(container.textContent).not.toContain('Unknown')
  })

  it('adds no column or line when none was found, and says so in the menu', () => {
    renderWorkloads(true, false)
    act(() => menuButton()!.click())
    const item = menuItems().find((b) => b.textContent?.startsWith('Show Owner'))!
    expect(item.textContent).toBe('Show Ownernone found')
    const description = document.getElementById(item.getAttribute('aria-describedby')!)
    expect(description?.textContent).toContain('Helm release, an Argo CD or Flux app, or a team label')
    act(() => item.click())
    expect(item.getAttribute('aria-checked')).toBe('true')
    expect(heads().some((h) => h.includes('Owner'))).toBe(false)
    expect(container.querySelector('[role="table"], table')?.textContent ?? '').not.toContain('none found')
    expect(container.textContent).not.toContain('No owner found')
  })

  it('says none found when only a workload outside the table has an owner', () => {
    renderWorkloads(true, 'fold')
    act(() => menuButton()!.click())
    expect(menuItems().find((b) => b.textContent?.startsWith('Show Owner'))!.textContent).toBe('Show Ownernone found')
  })

  it('has no menu note when some workload has an owner', () => {
    renderWorkloads(true)
    act(() => menuButton()!.click())
    expect(menuItem('Show Owner')!.getAttribute('aria-describedby')).toBeNull()
  })

  function renderUnchecked() {
    vi.mocked(useVulnerabilities).mockImplementation((p) => ({
      data: {
        ...response(p.view, 0),
        workloads: [workload('web'), workload('plain')],
        ownership: { teamLabel: 'team', unchecked: [{ kind: 'Application', group: 'argoproj.io', partial: true }, { kind: 'Namespace' }] },
        owners: ['web', 'plain'].map((name) => ({ kind: 'Deployment', group: 'apps', namespace: 'shop', name, managerUnknown: true, managerUnchecked: true })),
      },
      isLoading: false, isFetching: false, isPlaceholderData: false, error: null, dataUpdatedAt: 0, refetch: vi.fn(),
    } as unknown as ReturnType<typeof useVulnerabilities>))
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } })
    act(() => root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/checks/vulnerabilities?by=workload']}>
          <VulnerabilitiesView namespaces={[]} onNavigateToResource={vi.fn()} />
        </MemoryRouter>
      </QueryClientProvider>,
    ))
  }

  it('says the owner was not checked when the viewer\'s access stopped the lookup, never none found', () => {
    renderUnchecked()
    act(() => menuButton()!.click())
    const item = menuItems().find((b) => b.textContent?.startsWith('Show Owner'))!
    expect(item.textContent).toBe('Show Ownernot checked with your access')
    const description = document.getElementById(item.getAttribute('aria-describedby')!)?.textContent ?? ''
    expect(description).toContain("With your access, Radar couldn't read Argo CD Applications outside your namespaces.")
    expect(description).toContain("It also couldn't read namespaces")
    expect(description).not.toContain('found no owner')
    // The column stays available, and each cell says it wasn't checked.
    act(() => item.click())
    expect(heads().some((h) => h.includes('Owner'))).toBe(true)
    expect(container.textContent).toContain('Not checked')
    expect(container.textContent).not.toContain('Unknown')
    // The namespaces weren't readable either, so a team isn't claimed absent.
    expect(container.textContent).toContain('team not checked')
  })

  it('is not offered by a Radar that reads no owners', () => {
    renderWorkloads(true)
    act(() => menuButton()!.click())
    expect(menuItem('Show Owner')).toBeTruthy()
    act(() => root.unmount())
    root = createRoot(container)
    renderWorkloads(false)
    act(() => menuButton()?.click())
    expect(menuItem('Show Owner')).toBeUndefined()
  })
})
