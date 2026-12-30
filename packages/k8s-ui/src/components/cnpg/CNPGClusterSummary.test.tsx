// @vitest-environment jsdom
import { act, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { CNPGClusterBackupFacts, CNPGClusterSummary, CNPGDimensionMark, CNPGDimensionVerdict, CNPGServingStatus } from './CNPGClusterSummary'
import type { CNPGFleetRow, CNPGProblem } from './workspace'
import type { CNPGDimension } from './ha'
import { OpenIssueContext } from '../problems'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

function row(over: Partial<CNPGFleetRow> = {}): CNPGFleetRow {
  return {
    key: 'db/pg',
    namespace: 'db',
    name: 'pg',
    cluster: { status: { currentPrimary: 'pg-1' } },
    controllerStatus: { text: 'Healthy', level: 'healthy' },
    instances: { ready: 2, desired: 2 },
    pods: [
      { name: 'pg-1', role: 'primary', ready: true },
      { name: 'pg-2', role: 'replica', ready: true },
    ],
    replicaCluster: null,
    hibernated: false,
    pgVersion: '17',
    catalog: null,
    replication: { text: 'Lag unknown', tone: 'unknown' },
    protection: {
      schedule: { text: 'Active', tone: 'healthy', names: [] },
      destination: { text: 'ObjectStore', tone: 'healthy', method: 'plugin' },
      lastSuccessfulBackup: { text: '1 h ago', tone: 'healthy' },
      walArchiving: { text: 'Archiving', tone: 'healthy' },
      recoveryWindow: { text: 'x', tone: 'healthy' },
      restoreValidation: { text: 'None recorded', tone: 'unknown' },
      summary: { text: 'ok', tone: 'healthy' },
    },
    declarations: { summary: { text: 'None', tone: 'neutral' }, total: 0, failed: 0, pending: 0 },
    poolers: [],
    poolersKnown: true,
    checks: new Set(),
    problems: [],
    attention: false,
    categories: new Set(),
    ...over,
  }
}

const problem = (id: string, severity: CNPGProblem['severity'], title: string): Extract<CNPGProblem, { source: 'issue' }> => ({
  id,
  severity,
  category: 'availability',
  title,
  subject: { kind: 'Backup', group: 'postgresql.cnpg.io', namespace: 'db', name: `b-${id}` },
  source: 'issue',
})

function render(node: ReactNode) {
  const host = document.createElement('div')
  document.body.appendChild(host)
  const root = createRoot(host)
  act(() => root.render(node))
  return root
}

afterEach(() => {
  document.body.innerHTML = ''
})

describe('CNPGClusterSummary', () => {
  it('keeps flat sections by default and frames only At a glance and About when asked', () => {
    for (const framed of [false, true]) {
      const root = render(<CNPGClusterSummary row={row({ problems: [problem('a', 'warning', 'Backup failed')] })} framed={framed} lead={<p>Maintenance notice</p>} operationalFacts={<div>Base backup progress</div>} stateFacts={<div>Existing host facts</div>} />)
      const headings = [...document.querySelectorAll('h3')].filter((h) => ['At a glance', 'About'].includes(h.textContent!))
      expect(headings).toHaveLength(2)
      for (const heading of headings) expect(heading.closest('section') !== null).toBe(framed)
      const glance = headings[0].parentElement!.parentElement!
      const about = headings[1].parentElement!.parentElement!
      if (framed) {
        for (const heading of headings) expect(heading.closest('section')!.className.split(' ').sort()).toEqual('mb-4 last:mb-0 rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm'.split(' ').sort())
        expect(glance.textContent).toContain('Base backup progress')
        expect(about.textContent).not.toContain('Base backup progress')
        expect(about.textContent).toContain('Existing host facts')
        expect(glance.textContent).not.toContain('Existing host facts')
        expect(glance.textContent).not.toContain('Maintenance notice')
        expect(glance.textContent).not.toContain('Backup failed')
      }
      expect(document.body.textContent!.indexOf('Base backup progress')).toBeLessThan(document.body.textContent!.indexOf('About'))
      expect(document.body.textContent!.indexOf('Existing host facts')).toBeGreaterThan(document.body.textContent!.indexOf('About'))
      act(() => root.unmount())
    }
    const root = render(<CNPGClusterSummary row={row()} />)
    expect(document.querySelector('section')).toBeNull()
    act(() => root.unmount())
  })
  it('opens the other problems in place when the host links nowhere else', () => {
    const onNavigate = vi.fn()
    const r = row({ problems: [problem('a', 'critical', 'WAL archiving failing'), problem('b', 'warning', 'Backup failed'), problem('c', 'posture', 'No schedule')], attention: true })
    const root = render(<CNPGClusterSummary row={r} onNavigate={onNavigate} />)
    const more = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('+2 more'))!
    expect(more.getAttribute('aria-expanded')).toBe('false')
    act(() => more.click())
    expect(more.getAttribute('aria-expanded')).toBe('true')
    expect(document.body.textContent).toContain('Backup failed')
    expect(document.body.textContent).toContain('No schedule')
    act(() => [...document.querySelectorAll('button')].find((b) => b.textContent === 'b-b')!.click())
    expect(onNavigate).toHaveBeenCalledWith(expect.objectContaining({ kind: 'Backup', name: 'b-b' }))
    act(() => root.unmount())
  })
  it('can open with every problem listed', () => {
    const r = row({ problems: [problem('a', 'critical', 'WAL archiving failing'), problem('b', 'warning', 'Backup failed')], attention: true })
    const root = render(<CNPGClusterSummary row={r} initialProblemsExpanded />)
    const more = [...document.querySelectorAll('button')].find((b) => b.getAttribute('aria-expanded') !== null)!
    expect(more.getAttribute('aria-expanded')).toBe('true')
    act(() => root.unmount())
  })
  it('keeps a host link as the override', () => {
    const r = row({ problems: [problem('a', 'warning', 'One'), problem('b', 'warning', 'Two')], attention: true })
    const root = render(<CNPGClusterSummary row={r} problemsLink={(n) => <a href="#all">All {n}</a>} />)
    expect(document.body.textContent).toContain('All 2')
    expect([...document.querySelectorAll('button')].some((b) => b.textContent?.includes('+1 more'))).toBe(false)
    act(() => root.unmount())
  })
  it('marks a tab only when its dimension needs a look or could not be assessed', () => {
    const dim = (tone: CNPGDimension['tone']): CNPGDimension => ({ id: 'protection', label: 'Backups', tone, text: 'verdict', source: 's' })
    for (const tone of ['healthy', 'neutral'] as const) {
      const root = render(<CNPGDimensionMark dimension={dim(tone)} />)
      expect(document.querySelector('[aria-label="Backups: verdict"]')).toBeNull()
      act(() => root.unmount())
    }
    for (const tone of ['degraded', 'unhealthy', 'unknown'] as const) {
      const root = render(<CNPGDimensionMark dimension={dim(tone)} />)
      expect(document.querySelector('[aria-label="Backups: verdict"]')).not.toBeNull()
      act(() => root.unmount())
    }
  })
  it("says on the tab why it is marked, and nothing when it is not", () => {
    const backups = (tone: CNPGDimension['tone']): CNPGDimension => ({ id: 'protection', label: 'Backups', tone, text: 'no backup destination', source: 'Cluster spec' })
    let root = render(<CNPGDimensionVerdict dimension={backups('degraded')} />)
    expect(document.body.textContent).toContain('no backup destination')
    expect(document.body.textContent).toContain('Cluster spec')
    act(() => root.unmount())
    root = render(<CNPGDimensionVerdict dimension={backups('healthy')} />)
    expect(document.body.textContent).toBe('')
    act(() => root.unmount())
  })
  it('draws an unassessed dimension as a ring, never a calm dot', () => {
    const root = render(<CNPGDimensionMark dimension={{ id: 'storage', label: 'Storage', tone: 'unknown', text: 'unassessed', source: 's' }} />)
    const mark = document.querySelector('[aria-label="Storage: unassessed"]')!
    expect(mark.querySelector('.rounded-full.border')).not.toBeNull()
    expect(mark.querySelector('.rounded-full:not(.border)')).toBeNull()
    act(() => root.unmount())
  })
  it('makes the Serving status a button only when the host can open its details', () => {
    const serving: CNPGDimension = { id: 'serving', label: 'Serving', tone: 'healthy', text: 'primary ready', source: 's' }
    const onSelect = vi.fn()
    let root = render(<CNPGServingStatus dimension={serving} />)
    expect(document.querySelector('button')).toBeNull()
    expect(document.body.textContent).toContain('primary ready')
    act(() => root.unmount())
    root = render(<CNPGServingStatus dimension={serving} onSelect={onSelect} />)
    act(() => document.querySelector<HTMLButtonElement>('[aria-label="Serving: primary ready. Open its details"]')!.click())
    expect(onSelect).toHaveBeenCalled()
    act(() => root.unmount())
  })
  it('lists each dimension at a glance, opening its tab', () => {
    const dims: CNPGDimension[] = [{ id: 'storage', label: 'Storage', tone: 'degraded', text: 'WAL held by an inactive slot', source: 'slot' }]
    const onSelect = vi.fn()
    const root = render(<CNPGClusterSummary row={row()} dimensions={dims} onSelectDimension={onSelect} />)
    expect(document.body.textContent).toContain('WAL held by an inactive slot')
    const open = [...document.querySelectorAll('button')].find((b) => b.textContent === 'Storage →')!
    expect(open.className).toBe('ml-2 whitespace-nowrap text-xs text-accent-text hover:underline')
    // Value and link share one line in a column beside the dot, so a short value never wraps mid-word.
    const value = open.parentElement!.parentElement!
    expect(value.className).toBe('min-w-0 flex-1')
    expect(value.lastElementChild!.textContent).toBe('slot')
    expect(value.lastElementChild!.className).toBe('text-[11.5px] text-theme-text-tertiary')
    act(() => open.click())
    expect(onSelect).toHaveBeenCalledWith('storage')
    act(() => root.unmount())
  })
})

describe('problem meta', () => {
  it('keeps a space between the Backup and "and N more"', () => {
    const r = row({
      problems: [{ ...problem('a', 'warning', '3 backups failed'), alsoAbout: [{ kind: 'Backup', name: 'b-2' }, { kind: 'Backup', name: 'b-1' }] }],
      attention: true,
    })
    const root = render(<CNPGClusterSummary row={r} onNavigate={() => {}} />)
    expect(document.body.textContent).toContain('b-a and 2 more')
    act(() => root.unmount())
  })
})

describe('problem provenance', () => {
  it('names the origin instead of "Radar issue" and links to Issues when the host can', () => {
    const open = vi.fn()
    const r = row({
      problems: [{ ...problem('a', 'critical', 'WAL archiving is failing'), subject: { kind: 'Cluster', group: 'postgresql.cnpg.io', namespace: 'db', name: 'pg' }, origin: { label: 'Reported by CNPG', detail: 'ContinuousArchiving condition' } }],
      attention: true,
    })
    const root = render(
      <OpenIssueContext.Provider value={open}>
        <CNPGClusterSummary row={r} />
      </OpenIssueContext.Provider>,
    )
    expect(document.body.textContent).toContain('Reported by CNPG')
    expect(document.body.textContent).not.toContain('Radar issue')
    act(() => [...document.querySelectorAll('button')].find((b) => b.textContent === 'See in Issues →')!.click())
    expect(open).toHaveBeenCalledWith(expect.objectContaining({ id: 'a' }))
    act(() => root.unmount())
  })
  it('offers no Issues link without a host handler', () => {
    const r = row({ problems: [problem('a', 'warning', 'Backup failed')], attention: true })
    const root = render(<CNPGClusterSummary row={r} />)
    expect(document.body.textContent).toContain('Detected by Radar')
    expect(document.body.textContent).not.toContain('See in Issues')
    act(() => root.unmount())
  })
})

it('shows the declaration read limitation inline on Overview', () => {
  const r = row({ declarations: { total: 1, failed: 0, pending: 0, summary: { text: '≥1 reconciled; Databases not read', tone: 'unknown' } } })
  const root = render(<CNPGClusterSummary row={r} />)
  expect(document.body.textContent).toContain('≥1 reconciled; Databases not read')
  act(() => root.unmount())
})

it('shows neutral literal operator phases for every CNPG caller', () => {
  const r = row({ cluster: { status: { phase: 'Cluster in healthy state' } } })
  const root = render(<CNPGClusterSummary row={r} />)
  expect(document.body.textContent).toContain('Cluster in healthy state')
  const badge = [...document.querySelectorAll('span')].find((el) => el.textContent === 'Cluster in healthy state')!
  expect(badge.className).not.toContain('emerald')
  act(() => root.unmount())
  const expanded = render(<CNPGClusterSummary row={r} framed />)
  expect(document.body.textContent).toContain('Cluster in healthy state')
  expect(document.body.textContent).not.toContain('Healthy')
  act(() => expanded.unmount())
})
it('shows healthy Serving only when requested and keeps its tab mark absent', () => {
  const dimension: CNPGDimension = { id: 'serving', label: 'Serving', tone: 'healthy', text: 'primary ready', source: 'Pod pg-1 and Service pg-rw' }
  const root = render(<><CNPGDimensionVerdict dimension={dimension} alwaysShow /><CNPGDimensionMark dimension={dimension} /></>)
  expect(document.body.textContent).toContain('primary ready')
  expect(document.querySelector('[role="img"]')).toBeNull()
  act(() => root.unmount())
  const old = render(<CNPGDimensionVerdict dimension={dimension} />)
  expect(document.body.textContent).not.toContain('primary ready')
  act(() => old.unmount())
})

it('keeps literal blocked phases neutral with their explanation and Operator action', () => {
  const phase = 'Cluster cannot proceed to reconciliation due to an unknown plugin being required'
  const r = row({ cluster: { status: { phase } }, controllerStatus: { text: 'Unknown Plugin', level: 'unhealthy' } })
  const open = vi.fn()
  const root = render(<CNPGClusterSummary row={r} onOpenOperator={open} />)
  expect(document.body.textContent).toContain(phase)
  expect(document.body.textContent).toContain('reported by CNPG')
  expect(document.body.textContent).toContain('Plugins this cluster uses')
  const badge = [...document.querySelectorAll('span')].find((el) => el.textContent === phase)!
  expect(badge.className).not.toMatch(/red|amber|emerald/)
  act(() => [...document.querySelectorAll('button')].find((b) => b.textContent === 'Operator and plugins →')!.click())
  expect(open).toHaveBeenCalled()
  act(() => root.unmount())
})

it('separates absent operator readiness from observed zero ready Pods', () => {
  const root = render(<CNPGClusterSummary row={row({ instances: { ready: null, desired: 1 }, pods: [], podReadiness: { ready: 0, total: 0 } })} />)
  expect(document.body.textContent).toContain('Not reported by the operator')
  expect(document.body.textContent).toContain('0 of 1 instance Pods ready')
  expect(document.body.textContent).not.toContain('—/1')
  act(() => root.unmount())
})

it('compacts only the scheduler disclosure inside the CNPG problem callout', () => {
  const root = render(<CNPGClusterSummary row={row({ problems: [{ ...problem('schedule', 'warning', 'Instance cannot be scheduled'), rawDetail: '0/2 nodes are available: 2 Too many pods.', rawDetailLabel: 'Scheduler message' }] })} />)
  const disclosure = [...document.body.querySelectorAll('button')].find((b) => b.textContent?.includes('Scheduler message'))!
  const callout = [...document.body.querySelectorAll('div')].find((d) => d.classList.contains('[&_.mt-5]:mt-2'))
  expect(callout?.contains(disclosure)).toBe(true)
  expect(disclosure.getAttribute('aria-expanded')).toBe('false')
  act(() => root.unmount())
})

it('shows restore validation detail on hover when restoredInto renders a RefLink', () => {
  vi.useFakeTimers()
  try {
    const r = row({
      protection: {
        ...row().protection,
        restoreValidation: {
          text: 'Archive restored into pg-restore',
          tone: 'neutral',
          source: 'From the same archive currently configured for this Cluster · restored Cluster created 2d ago · No validation linked to this source',
          detail: 'Restored Cluster created 2026-10-02T00:00:00Z · Proves one past recovery, not that current backups restore.',
          restoredInto: { namespace: 'db', name: 'pg-restore' },
        },
      },
    })
    const root = render(<CNPGClusterBackupFacts row={r} />)
    const link = [...document.body.querySelectorAll('span')].find((el) => el.textContent === 'Archive restored into pg-restore')!
    expect(document.body.textContent).toContain('No validation linked to this source')
    expect(document.body.textContent).not.toContain('Proves one past recovery')
    act(() => {
      link.dispatchEvent(new MouseEvent('mouseover', { bubbles: true }))
      vi.advanceTimersByTime(350)
    })
    expect(document.body.textContent).toContain('Restored Cluster created 2026-10-02T00:00:00Z · Proves one past recovery, not that current backups restore.')
    const sourceCue = [...document.body.querySelectorAll('span[tabindex="0"]')].find((el) => el.textContent?.includes('No validation linked to this source'))
    expect(sourceCue?.getAttribute('aria-description')).toBe('Restored Cluster created 2026-10-02T00:00:00Z · Proves one past recovery, not that current backups restore.')
    act(() => root.unmount())
  } finally {
    vi.useRealTimers()
  }
})

it('preserves malformed restore validation timestamps instead of showing Invalid Date in tooltips', () => {
  vi.useFakeTimers()
  try {
    const r = row({
      protection: {
        ...row().protection,
        restoreValidation: {
          text: 'Validation recorded',
          tone: 'neutral',
          at: 'not-a-timestamp',
          source: 'Recorded by alice on pg-restore: checked rows',
          detail: 'Recorded note (not verified by Radar)',
          restoredInto: { namespace: 'db', name: 'pg-restore' },
        },
      },
    })
    const root = render(<CNPGClusterBackupFacts row={r} />)
    const link = [...document.body.querySelectorAll('span')].find((el) => el.textContent === 'Validation recorded')!
    act(() => {
      link.dispatchEvent(new MouseEvent('mouseover', { bubbles: true }))
      vi.advanceTimersByTime(350)
    })
    const tooltip = document.body.querySelector('[role="tooltip"]')?.textContent ?? ''
    expect(tooltip).toContain('not-a-timestamp · Recorded note (not verified by Radar)')
    expect(tooltip).not.toContain('Invalid Date')
    act(() => root.unmount())
  } finally {
    vi.useRealTimers()
  }
})
