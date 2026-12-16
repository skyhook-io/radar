// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useVulnerabilities, vulnerabilitiesPath, type VulnerabilitiesResponse, type VulnerabilityWorkloadRef } from '../../api/vulnerabilities'
import { VulnerabilitiesView } from './VulnerabilitiesView'
import { riskLookup } from '../vulnerabilities/parts'

vi.mock('../../api/client', async (importOriginal) => ({
  ...await importOriginal<typeof import('../../api/client')>(),
  useCapabilities: () => ({ data: { features: {} } }),
  useRadarFeature: () => ({ support: 'unsupported', guard: <T,>(fn: () => T) => fn() }),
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
const ref = (name: string): VulnerabilityWorkloadRef => ({ kind: 'Deployment', group: 'apps', namespace: 'shop', name, container: 'app' })
const PRIVILEGED = 'Container "app" runs in privileged mode'

// web runs privileged and may run as root; worker may run as root and binds
// a host port. Settings come only for factors the page marks.
function response(view: VulnerabilitiesResponse['view'], withRisk: boolean, counts = { privileged: 1, hostAccess: 0, runsAsRoot: 0, mayRunAsRoot: 2, dangerousCapabilities: 0, privilegeEscalation: 0, hostPort: 1 }): VulnerabilitiesResponse {
  const risk = withRisk
    ? {
      podRisk: {
        counts,
        workloads: [
          { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web', factors: ['privileged' as const, 'mayRunAsRoot' as const], settings: [{ factor: 'privileged' as const, check: 'privileged', message: PRIVILEGED }] },
          { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'worker', factors: ['mayRunAsRoot' as const, 'hostPort' as const], settings: [] },
        ],
      },
    }
    : {}
  const riskFactors = withRisk ? { riskFactors: ['privileged' as const, 'mayRunAsRoot' as const, 'hostPort' as const] } : {}
  return {
    source: 'trivy',
    view,
    summary: { imagesScanned: 1, imagesClean: 0, imagesUnscanned: 0, imagesWithCritical: 1, fixableCriticalHighCves: 1, workloadsWithCriticalOrHigh: 2, workloads: 2, counts: { ...zero, critical: 1 } },
    coverage: { complete: true, gaps: [], inactiveReports: 0 },
    ...risk,
    images: [{
      id: 'img', image: 'example.com/shop/app:1', scannedAt: '2026-11-20T12:00:00Z', counts: { ...zero, critical: 1 }, fixable: { ...zero, critical: 1 },
      matching: 1, workloads: [ref('web'), ref('worker')], workloadsTotal: 2, findings: [], findingsTotal: 1,
      report: { kind: 'VulnerabilityReport', namespace: 'shop', name: 'r' }, ...riskFactors,
    }],
    workloads: [
      { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web', counts: { ...zero, critical: 1 }, fixable: zero, containers: [], ...(withRisk ? { riskFactors: ['privileged' as const, 'mayRunAsRoot' as const] } : {}) },
      { kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'worker', counts: { ...zero, critical: 1 }, fixable: zero, containers: [], ...(withRisk ? { riskFactors: ['mayRunAsRoot' as const, 'hostPort' as const] } : {}) },
    ],
  }
}

const navigate = vi.fn()
let container: HTMLDivElement
let root: Root
function Probe() {
  return <output data-testid="location">{useLocation().search}</output>
}
const urlParams = () => new URLSearchParams(container.querySelector('[data-testid="location"]')!.textContent ?? '')

function render(path: string, withRisk = true, counts?: Parameters<typeof response>[2]) {
  vi.mocked(useVulnerabilities).mockImplementation((p) => ({
    data: response(p.view, withRisk, counts), isLoading: false, isFetching: false, isPlaceholderData: false, error: null, dataUpdatedAt: 0, refetch: vi.fn(),
  } as unknown as ReturnType<typeof useVulnerabilities>))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, enabled: false } } })
  act(() => root.render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <VulnerabilitiesView namespaces={[]} onNavigateToResource={navigate} />
        <Probe />
      </MemoryRouter>
    </QueryClientProvider>,
  ))
}

const moreChip = () => Array.from(container.querySelectorAll<HTMLButtonElement>('button[aria-haspopup="dialog"]')).find((b) => b.textContent?.startsWith('More filters'))
const seriousChip = () => Array.from(container.querySelectorAll<HTMLButtonElement>('button[aria-pressed]')).find((b) => b.textContent?.trim() === 'Serious risk')
const menuButton = () => container.querySelector<HTMLButtonElement>('button[aria-label="More actions"]')
const openMore = () => act(() => moreChip()!.click())
const riskLabels = () => {
  const section = Array.from(document.body.querySelectorAll('[role="dialog"] p')).find((p) => p.textContent === 'Risk factors')?.parentElement
  return section ? Array.from(section.querySelectorAll('label')).map((l) => l.textContent) : undefined
}
const pick = (label: string) => Array.from(document.body.querySelectorAll('[role="dialog"] label')).find((l) => l.textContent?.startsWith(label))!.querySelector<HTMLInputElement>('input[type="checkbox"]')!
// A table row's summary: a click anywhere on it, off its controls, toggles the row.
const rows = () => Array.from(container.querySelectorAll<HTMLElement>('[data-row-summary]'))
const toggleOf = (row: Element) => row.querySelector<HTMLButtonElement>('button[aria-expanded]:not([aria-haspopup])')!
// The open risk popover, and its entries: the factor's line and its why line.
const popover = () => Array.from(document.body.querySelectorAll<HTMLElement>('[role="dialog"][aria-label="Risky settings"]')).find((p) => !p.hasAttribute('inert'))
const entries = () => Array.from(popover()!.querySelectorAll('li')).map((li) => Array.from(li.children).map((c) => c.textContent))
const lastParams = () => vi.mocked(useVulnerabilities).mock.calls.at(-1)![0]
// The one risk badge in an element: its words, or none.
const badgesIn = (el: Element) => Array.from(el.querySelectorAll('[data-risk-badge]')).map((m) => m.textContent)
beforeEach(() => {
  localStorage.clear()
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  vi.mocked(useVulnerabilities).mockReset()
  navigate.mockReset()
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
})

describe('risky Pod settings', () => {
  it('filters through the risk factors checklist in More filters, a count per factor, kept in the URL', () => {
    render('/checks/vulnerabilities?by=image&severity=critical')
    expect(moreChip()!.textContent).toBe('More filters')
    openMore()
    expect(riskLabels()).toEqual(['Privileged(1)', 'Host access(0)', 'Runs as root(0)', 'May run as root(2)', 'Dangerous capabilities(0)', 'Allows privilege escalation(0)', 'Host port(1)'])
    act(() => pick('Host port').click())
    expect(urlParams().get('risk')).toBe('hostPort')
    expect(urlParams().get('severity')).toBe('critical')
    expect(lastParams()).toMatchObject({ risk: ['hostPort'], severities: ['critical'] })
    expect(moreChip()!.textContent).toBe('More filters · 1')
    act(() => pick('Privileged').click())
    expect(urlParams().get('risk')).toBe('privileged,hostPort')
    // The risk factors count as one filter.
    expect(moreChip()!.textContent).toBe('More filters · 1')
    act(() => pick('Fix available').click())
    expect(moreChip()!.textContent).toBe('More filters · 2')
    expect(container.textContent).toMatch(/1 image match/)
    act(() => Array.from(container.querySelectorAll('button')).find((b) => b.textContent === 'Clear filters')!.click())
    expect(urlParams().has('risk')).toBe(false)
    expect(urlParams().get('by')).toBe('image')
    expect(vulnerabilitiesPath({ view: 'cve', risk: ['privileged', 'hostPort'] })).toBe('/vulnerabilities?view=cve&risk=privileged%2ChostPort')
  })

  it('folds a row\'s factors into one gray badge: the most serious, and how many more', () => {
    render('/checks/vulnerabilities?by=image')
    const row = rows()[0]
    expect(badgesIn(row)).toEqual(['Privileged +2'])
    // Gray with a mark: never a status colour.
    const badge = row.querySelector<HTMLButtonElement>('[data-risk-badge]')!
    expect(badge.querySelector('.badge-sm')!.className).toContain('text-theme-text-secondary')
    expect(badge.querySelector('svg')).not.toBeNull()
    // Named for what it holds, which the "+2" only counts.
    expect(badge.getAttribute('aria-label')).toBe('Privileged and 2 more risky settings')
    act(() => toggleOf(row).click())
    const items = Array.from(container.querySelectorAll('li'))
    const web = items.find((li) => li.textContent?.startsWith('web'))!
    const worker = items.find((li) => li.textContent?.startsWith('worker'))!
    expect(badgesIn(web)).toEqual(['Privileged +1'])
    expect(web.querySelector('[data-risk-badge]')!.getAttribute('aria-label')).toBe('Privileged and 1 more risky setting')
    // Only common factors: no badge.
    expect(badgesIn(worker)).toEqual([])
  })

  it('opens a popover from the badge, not the row, with each factor, what was found and why', () => {
    render('/checks/vulnerabilities?by=image')
    const row = rows()[0]
    const badge = row.querySelector<HTMLButtonElement>('[data-risk-badge]')!
    expect(badge.tagName).toBe('BUTTON')
    expect(badge.getAttribute('aria-haspopup')).toBe('dialog')
    act(() => badge.click())
    expect(badge.getAttribute('aria-expanded')).toBe('true')
    expect(toggleOf(row).getAttribute('aria-expanded')).toBe('false')
    const panel = popover()!
    expect(document.activeElement).toBe(panel)
    // Serious first, then the others, muted.
    expect(entries()).toEqual([
      ['Privileged: web', 'Full access to the node if compromised'],
      ['May run as root: runAsNonRoot not set in web +1 more', 'No user set, so the image decides'],
      // No settings come for an unselected common factor: the workload is named.
      ['Host port: worker', 'Listens directly on a node port'],
    ])
    const lines = Array.from(panel.querySelectorAll('li')).map((li) => li.firstElementChild!.className)
    expect(lines[0]).toContain('text-theme-text-primary')
    expect(lines.slice(1).every((c) => c.includes('text-theme-text-secondary'))).toBe(true)
    // Escape closes it and gives focus back to the badge.
    act(() => { window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' })) })
    expect(badge.getAttribute('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(badge)
    // So does a click outside it, while focus is in it.
    act(() => badge.click())
    expect(document.activeElement).toBe(popover())
    act(() => { document.body.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true })) })
    expect(badge.getAttribute('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(badge)
    // A click inside it keeps it open; the badge again closes it.
    act(() => badge.click())
    act(() => { popover()!.querySelector('li span')!.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true })) })
    expect(badge.getAttribute('aria-expanded')).toBe('true')
    act(() => badge.click())
    expect(badge.getAttribute('aria-expanded')).toBe('false')
    expect(toggleOf(row).getAttribute('aria-expanded')).toBe('false')
  })

  it('opens a workload the popover names, and a click in the popover never toggles the row', () => {
    render('/checks/vulnerabilities?by=image')
    const row = rows()[0]
    const badge = row.querySelector<HTMLButtonElement>('[data-risk-badge]')!
    act(() => badge.click())
    act(() => { popover()!.querySelector('li')!.dispatchEvent(new MouseEvent('click', { bubbles: true })) })
    expect(toggleOf(row).getAttribute('aria-expanded')).toBe('false')
    const link = Array.from(popover()!.querySelectorAll('button')).find((b) => b.textContent === 'web')!
    act(() => link.click())
    expect(navigate).toHaveBeenCalledWith({ kind: 'Deployment', group: 'apps', namespace: 'shop', name: 'web' })
    expect(badge.getAttribute('aria-expanded')).toBe('false')
    expect(toggleOf(row).getAttribute('aria-expanded')).toBe('false')
  })

  it('names a workload\'s own settings in its popover, and the workload only where they say nothing', () => {
    render('/checks/vulnerabilities?by=workload&risk=hostPort')
    const [web, worker] = rows()
    act(() => web.querySelector<HTMLButtonElement>('[data-risk-badge]')!.click())
    expect(entries()).toEqual([
      ['Privileged: web', 'Full access to the node if compromised'],
      ['May run as root: runAsNonRoot not set', 'No user set, so the image decides'],
    ])
    act(() => { window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' })) })
    act(() => worker.querySelector<HTMLButtonElement>('[data-risk-badge]')!.click())
    expect(entries()).toContainEqual(['Host port: worker', 'Listens directly on a node port'])
  })

  it('puts the risk badge after the name, not in the workloads cell', () => {
    render('/checks/vulnerabilities?by=image')
    const cells = rows()[0].querySelector('div.grid')!.children
    expect(badgesIn(cells[0].firstElementChild!)).toEqual(['Privileged +2'])
    const count = Array.from(rows()[0].querySelectorAll('span.font-mono')).find((e) => e.textContent === '2')!.closest('span.flex')!
    expect(badgesIn(count)).toEqual([])
  })

  it('brings up the badge for a common factor once the filter selects it', () => {
    render('/checks/vulnerabilities?by=workload&risk=hostPort')
    expect(rows().map(badgesIn)).toEqual([['Privileged +1'], ['Host port +1']])
  })

  const none = { privileged: 0, hostAccess: 0, runsAsRoot: 0, mayRunAsRoot: 0, dangerousCapabilities: 0, privilegeEscalation: 0, hostPort: 0 }

  it('offers no risk filter when no workload in scope has a risk factor', () => {
    render('/checks/vulnerabilities?by=image', true, none)
    openMore()
    expect(riskLabels()).toBeUndefined()
    expect(seriousChip()).toBeUndefined()
  })

  it('still shows the checklist a link sets with other factors, whatever the counts', () => {
    render('/checks/vulnerabilities?by=image&risk=privileged', true, none)
    expect(moreChip()!.textContent).toBe('More filters · 1')
    openMore()
    expect(pick('Privileged').checked).toBe(true)
    expect(seriousChip()).toBeUndefined()
  })

  it('turns the serious factors on and off with one chip, leaving the common ones out', () => {
    render('/checks/vulnerabilities?by=image&severity=critical&exposed=1')
    expect(seriousChip()!.getAttribute('aria-pressed')).toBe('false')
    act(() => seriousChip()!.click())
    expect(urlParams().get('risk')).toBe('privileged,hostAccess,runsAsRoot')
    expect(urlParams().get('severity')).toBe('critical')
    expect(urlParams().get('exposed')).toBe('1')
    expect(lastParams()).toMatchObject({ risk: ['privileged', 'hostAccess', 'runsAsRoot'] })
    expect(seriousChip()!.getAttribute('aria-pressed')).toBe('true')
    // Its own selection doesn't count in More filters: the chip shows it.
    expect(moreChip()!.textContent).toBe('More filters')
    act(() => seriousChip()!.click())
    expect(urlParams().has('risk')).toBe(false)
  })

  it('is on exactly when the URL selects the serious factors and nothing else', () => {
    render('/checks/vulnerabilities?by=image&risk=runsAsRoot,privileged,hostAccess')
    expect(seriousChip()!.getAttribute('aria-pressed')).toBe('true')
    openMore()
    expect(['Privileged', 'Host access', 'Runs as root'].every((f) => pick(f).checked)).toBe(true)
    act(() => pick('Host port').click())
    expect(urlParams().get('risk')).toBe('privileged,hostAccess,runsAsRoot,hostPort')
    expect(seriousChip()!.getAttribute('aria-pressed')).toBe('false')
    // Turning it on replaces the selection with the serious factors.
    act(() => seriousChip()!.click())
    expect(urlParams().get('risk')).toBe('privileged,hostAccess,runsAsRoot')
  })

  it('shows the serious chip only when a workload has a serious factor, or the URL sets it', () => {
    const common = { ...none, mayRunAsRoot: 2, privilegeEscalation: 2 }
    render('/checks/vulnerabilities?by=image', true, common)
    expect(seriousChip()).toBeUndefined()
    act(() => root.unmount())
    root = createRoot(container)
    render('/checks/vulnerabilities?by=image&risk=privileged,hostAccess,runsAsRoot', true, common)
    expect(seriousChip()!.getAttribute('aria-pressed')).toBe('true')
  })

  it('keeps same-named workloads of different API groups apart', () => {
    const lookup = riskLookup({
      counts: { privileged: 1, hostAccess: 0, runsAsRoot: 0, mayRunAsRoot: 1, dangerousCapabilities: 0, privilegeEscalation: 0, hostPort: 0 },
      workloads: [
        { kind: 'Rollout', group: 'argoproj.io', namespace: 'shop', name: 'web', factors: ['privileged'], settings: [] },
        { kind: 'Rollout', group: 'example.com', namespace: 'shop', name: 'web', factors: ['mayRunAsRoot'], settings: [] },
      ],
    })
    expect(lookup.size).toBe(2)
    expect(lookup.get('argoproj.io/Rollout/shop/web')?.factors).toEqual(['privileged'])
  })

  it('shows no filter or badge when Radar sends no podRisk', () => {
    render('/checks/vulnerabilities?by=image&risk=privileged', false)
    expect(seriousChip()).toBeUndefined()
    openMore()
    expect(riskLabels()).toBeUndefined()
    expect(menuButton()).toBeNull()
    expect(badgesIn(container)).toEqual([])
  })
})
