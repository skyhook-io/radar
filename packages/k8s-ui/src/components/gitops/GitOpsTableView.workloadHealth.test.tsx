// @vitest-environment jsdom
import { act, useCallback, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import { FilterLocationProvider } from '../../filter-state'
import {
  GitOpsTableView,
  normalizeArgoApplication,
  normalizeFluxHelmRelease,
  normalizeFluxKustomization,
  type GitOpsRow,
} from './GitOpsTableView'
import { sveltosOverviewToGitOpsRow } from './sveltos-display'
import type { SveltosProfileSummary } from '../../types/sveltos'
import { WorkloadHealthCell, workloadHealthSortRank } from './workload-health'

const NOW = Date.parse('2026-12-08T18:00:00Z')

function makeProfile(name: string, delivery?: Partial<SveltosProfileSummary['delivery']>): GitOpsRow {
  const overview: SveltosProfileSummary = {
    kind: 'ClusterProfile',
    namespace: '',
    name,
    uid: `uid-${name}`,
    generation: 1,
    syncMode: 'Continuous',
    paused: false,
    pauseAnnotationPresent: false,
    pauseState: 'active',
    source: { label: '1 Helm chart' },
    delivery: {
      scope: 'all',
      bucket: 'delivered',
      state: 'delivered',
      badgeLabel: 'Delivered',
      badgeSeverity: 'success',
      breakdown: '2/2 delivered',
      certainty: 'exact',
      counts: { total: 2, delivered: 2 },
      ...delivery,
    },
  }
  return sveltosOverviewToGitOpsRow(overview)
}

it('names the whole workload on hover without repeating a line', () => {
  const titles = (health: Parameters<typeof WorkloadHealthCell>[0]['health']) =>
    [...renderToStaticMarkup(<WorkloadHealthCell health={health} />).matchAll(/title="([^"]*)"/g)].map(match => match[1])
  expect(titles({ level: 'degraded', label: 'Degraded', detail: 'Deployment/health-canary/web', checked: 4, notGraded: 2 }))
    .toEqual(['Degraded — 4 checked · 2 not graded', 'Deployment/health-canary/web — Degraded — 4 checked · 2 not graded'])
  expect(titles({ level: 'healthy', label: 'Healthy', checked: 4, notGraded: 2 }).at(-1))
    .toBe('4 checked · 2 not graded — Healthy')
})

it('shows a repeated workload-health reason once in the tooltip', () => {
  const html = renderToStaticMarkup(
    <WorkloadHealthCell health={{ level: 'unknown', label: 'Unknown', reason: 'not_matched', detail: 'Not matched' }} />,
  )
  expect(html).toContain('title="Not matched"')
})

it('explains an unverified match in the workload health cell', () => {
  const html = renderToStaticMarkup(
    <WorkloadHealthCell health={{ level: 'unknown', label: 'Unknown', reason: 'match_unverified' }} />,
  )
  expect(html).toContain('>Match not verified</div>')
})

describe('GitOpsTableView workloadHealth states and Argo/Flux-only boards', () => {
  it('renders progressing blue, one supporting line per cell with counts/observed time in detail or tooltip, pending states', async () => {
    const progressingRow: GitOpsRow = {
      ...makeProfile('rollout-app'),
      workloadHealth: {
        level: 'progressing',
        label: 'Progressing',
        detail: 'Deployment/edge/rollout-app',
        observedAt: '2026-12-08T17:59:42Z',
      },
    }
    const certManagerRow: GitOpsRow = {
      ...makeProfile('cert-manager'),
      workloadHealth: {
        level: 'healthy',
        label: 'Healthy',
        checked: 4,
        notGraded: 2,
        observedAt: '2026-12-08T17:59:42Z',
      },
    }
    const partialCoverageRow: GitOpsRow = {
      ...makeProfile('partial-app', {
        bucket: 'failed',
        state: 'failed',
        badgeLabel: 'Failed',
        badgeSeverity: 'error',
        breakdown: '1/2 delivered · 1 failed',
        counts: { total: 2, delivered: 1, failed: 1 },
      }),
      workloadHealth: {
        level: 'healthy',
        label: 'Healthy',
        coverageStatus: 'partial',
        observedAt: '2026-12-08T17:57:00Z',
      },
    }
    const observedOnlyRow: GitOpsRow = {
      ...makeProfile('observed-app'),
      workloadHealth: {
        level: 'healthy',
        label: 'Healthy',
        observedAt: '2026-12-08T17:57:00Z',
      },
    }
    const pendingRow: GitOpsRow = {
      ...makeProfile('pending-app'),
      workloadHealth: {
        level: 'unknown',
        label: 'Unknown',
        reason: 'pending',
        detail: '1 cluster not matched',
        coverageStatus: 'partial',
        observedAt: '2026-12-08T17:59:42Z',
      },
    }
    const neutralRow: GitOpsRow = {
      ...makeProfile('neutral-app'),
      workloadHealth: {
        level: 'neutral',
        label: 'No workloads found',
        checked: 0,
        coverageStatus: 'complete',
      },
    }
    const ungradedRow: GitOpsRow = {
      ...makeProfile('ungraded-app'),
      workloadHealth: { level: 'unknown', label: 'Unknown', reason: 'not_graded' },
    }

    const unmatchedRow: GitOpsRow = {
      ...makeProfile('unmatched-app'),
      workloadHealth: { level: 'unknown', label: 'Unknown', reason: 'not_matched', detail: '1 cluster offline' },
    }

    const host = document.createElement('div')
    document.body.append(host)
    const clock = vi.spyOn(Date, 'now').mockReturnValue(NOW)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)

    function Harness() {
      const [params, setParams] = useState(() => new URLSearchParams())
      const update = useCallback(
        (updater: (prev: URLSearchParams) => URLSearchParams) => {
          setParams(prev => updater(new URLSearchParams(prev)))
        },
        [],
      )
      return (
        <FilterLocationProvider value={{ searchParams: params, update }}>
          <GitOpsTableView
            rows={[progressingRow, certManagerRow, partialCoverageRow, observedOnlyRow, pendingRow, neutralRow, ungradedRow, unmatchedRow]}
            counts={{}}
            onRowClick={() => {}}
          />
        </FilterLocationProvider>
      )
    }

    try {
      await act(async () => {
        root.render(<Harness />)
      })

      const rowByName = (name: string) =>
        [...host.querySelectorAll('tbody tr')].find(tr => tr.textContent?.includes(name))!

      // Progressing renders blue and shows one supporting line; observed age stays in tooltip.
      const progTr = rowByName('rollout-app')
      expect(progTr.textContent).toContain('Progressing')
      expect(progTr.innerHTML).toContain('bg-sky-500')
      expect(progTr.innerHTML).toContain('bg-sky-100')
      expect(progTr.textContent).toContain('Deployment/edge/rollout-app')
      expect(progTr.querySelector('[title*="Last observed 18s ago"]')).not.toBeNull()

      const asideButtons = [...host.querySelectorAll('aside button')].map(b => b.textContent?.trim())
      expect(asideButtons).toContain('Progressing1')
      expect(asideButtons).toContain('Healthy3')
      expect(asideButtons).toContain('Unknown1')

      // Checked + not graded summary renders as the single supporting line, with observed age in the tooltip.
      const cmTr = rowByName('cert-manager')
      expect(cmTr.textContent).toContain('4 checked · 2 not graded')
      expect(cmTr.querySelector('[title*="Last observed 18s ago"]')).not.toBeNull()

      const partialTr = rowByName('partial-app')
      expect(partialTr.textContent).toContain('Incomplete workload coverage')
      expect(partialTr.querySelector('[title*="Last observed 3m ago"]')).not.toBeNull()
      expect(partialTr.textContent).toContain('1/2 delivered · 1 failed')
      expect(partialTr.querySelector('[title*="only targets with evidence of deployment"]')?.textContent).toBe('Healthy')

      const observedTr = rowByName('observed-app')
      expect(observedTr.textContent).toContain('Last observed 3m ago')

      const pendingTr = rowByName('pending-app')
      expect(pendingTr.textContent).toContain('Checking…')
      expect(pendingTr.querySelector('[title*="Refreshing workload health…"]')?.getAttribute('title')).toContain('1 cluster not matched')
      expect(pendingTr.querySelector('[title*="Refreshing workload health…"]')?.getAttribute('title')).not.toContain('Incomplete workload coverage')

      // Neutral renders quiet text without a severity badge pill.
      const neutralTr = rowByName('neutral-app')
      expect(neutralTr.querySelector('[title="No workloads found"]')?.textContent).toBe('—')
      expect(neutralTr.querySelector('td:nth-child(3) .badge-sm')).toBeNull()

      const unmatched = rowByName('unmatched-app').querySelector('[title*="Not matched"]')
      expect(unmatched?.textContent).toBe('Not matched')
      expect(unmatched?.getAttribute('title')).toContain('1 cluster offline')

      const ungradedTr = rowByName('ungraded-app')
      expect(ungradedTr.querySelector('[title="Only ungraded resource kinds"]')?.textContent).toBe('—')
      expect(ungradedTr.textContent).not.toMatch(/Unknown|Only ungraded resource kinds/)
      expect(workloadHealthSortRank('unknown', 'not_graded')).toBe(workloadHealthSortRank('neutral'))
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
      clock.mockRestore()
    }
  })

  it('renders an Argo CD and Flux board with no multi-target, workload health or Tool facet chrome, preserving sort, row click, and actions', async () => {
    const argoHealthy = normalizeArgoApplication({
      metadata: {
        namespace: 'argocd',
        name: 'payments',
        creationTimestamp: '2026-12-08T10:00:00Z',
        labels: { team: 'core' },
      },
      spec: {
        project: 'default',
        source: { repoURL: 'https://github.com/org/payments.git', targetRevision: 'main', path: 'k8s' },
        destination: { server: 'https://kubernetes.default.svc', namespace: 'payments' },
        syncPolicy: { automated: {} },
      },
      status: {
        sync: { status: 'Synced', revision: 'abc1234' },
        health: { status: 'Healthy' },
        operationState: { finishedAt: '2026-12-08T17:50:00Z' },
      },
    })
    const fluxDegraded = normalizeFluxKustomization({
      metadata: {
        namespace: 'flux-system',
        name: 'infra',
        creationTimestamp: '2026-12-08T10:00:00Z',
      },
      spec: {
        sourceRef: { kind: 'GitRepository', name: 'fleet' },
        path: './infra',
      },
      status: {
        conditions: [{ type: 'Ready', status: 'False', reason: 'BuildFailed', message: 'kustomize build failed' }],
      },
    })
    const fluxHelm = normalizeFluxHelmRelease({
      metadata: {
        namespace: 'flux-system',
        name: 'ingress',
        creationTimestamp: '2026-12-08T10:00:00Z',
      },
      spec: {
        chart: { spec: { chart: 'ingress-nginx', sourceRef: { kind: 'HelmRepository', name: 'ingress' } } },
      },
      status: {
        conditions: [{ type: 'Ready', status: 'True', reason: 'ReconciliationSucceeded' }],
      },
    })

    const rows = [argoHealthy, fluxDegraded, fluxHelm]
    const counts = {
      'argoproj.io/Application': 1,
      'kustomize.toolkit.fluxcd.io/Kustomization': 1,
      'helm.toolkit.fluxcd.io/HelmRelease': 1,
    }
    const onRowClick = vi.fn()
    const onAction = vi.fn()

    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)

    function Harness() {
      const [params, setParams] = useState(() => new URLSearchParams())
      const update = useCallback(
        (updater: (prev: URLSearchParams) => URLSearchParams) => {
          setParams(prev => updater(new URLSearchParams(prev)))
        },
        [],
      )
      return (
        <FilterLocationProvider value={{ searchParams: params, update }}>
          <GitOpsTableView rows={rows} counts={counts} onRowClick={onRowClick} onRowAction={onAction} />
        </FilterLocationProvider>
      )
    }

    try {
      await act(async () => {
        root.render(<Harness />)
      })

      expect(host.innerHTML).not.toMatch(/>Tool</)
      expect(host.textContent).toContain('ArgoCD Application')
      expect(host.textContent).toContain('FluxCD Kustomization')
      expect(host.textContent).toContain('FluxCD HelmRelease')
      expect(host.textContent).not.toContain('Dry run')
      expect(host.textContent).not.toContain('No targets')
      expect(host.textContent).not.toContain('Sveltos')
      expect(host.textContent).not.toContain('Reports delivery, not workload health')
      expect(host.textContent).not.toContain('Last observed')

      // Default sort puts degraded Flux Kustomization ahead of healthy rows.
      const rowNames = () => [...host.querySelectorAll('tbody tr')].map(tr => {
        if (tr.textContent?.includes('infra')) return 'infra'
        if (tr.textContent?.includes('ingress')) return 'ingress'
        if (tr.textContent?.includes('payments')) return 'payments'
        return ''
      })
      expect(rowNames()[0]).toBe('infra')

      // Clicking Application header sorts rows by name ascending then descending.
      const nameHeaderBtn = [...host.querySelectorAll<HTMLTableCellElement>('thead th')]
        .find(th => th.textContent?.trim().startsWith('Application'))
        ?.querySelector<HTMLButtonElement>('button')
      expect(nameHeaderBtn).toBeDefined()
      await act(async () => {
        nameHeaderBtn!.click()
      })
      expect(rowNames()).toEqual(['infra', 'ingress', 'payments'])
      await act(async () => {
        nameHeaderBtn!.click()
      })
      expect(rowNames()).toEqual(['payments', 'ingress', 'infra'])

      // Row click invokes onRowClick with the clicked Argo Application row.
      const paymentsRow = [...host.querySelectorAll<HTMLTableRowElement>('tbody tr')].find(tr => tr.textContent?.includes('payments'))!
      await act(async () => {
        paymentsRow.click()
      })
      expect(onRowClick).toHaveBeenCalledWith(expect.objectContaining({ tool: 'argo', name: 'payments' }))

      // Row action menu triggers onAction for Argo CD Sync and Flux Reconcile.
      const paymentsActionsBtn = paymentsRow.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]')!
      expect(paymentsActionsBtn).not.toBeNull()
      await act(async () => {
        paymentsActionsBtn.click()
      })
      const syncItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(el => el.textContent?.includes('Sync'))!
      expect(syncItem).toBeDefined()
      await act(async () => {
        syncItem.click()
      })
      expect(onAction).toHaveBeenCalledWith(expect.objectContaining({ tool: 'argo', name: 'payments' }), 'sync')

      const infraRow = [...host.querySelectorAll<HTMLTableRowElement>('tbody tr')].find(tr => tr.textContent?.includes('infra'))!
      const infraActionsBtn = infraRow.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]')!
      await act(async () => {
        infraActionsBtn.click()
      })
      const reconcileItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find(el => el.textContent?.includes('Reconcile'))!
      expect(reconcileItem).toBeDefined()
      await act(async () => {
        reconcileItem.click()
      })
      expect(onAction).toHaveBeenCalledWith(expect.objectContaining({ tool: 'flux', name: 'infra' }), 'reconcile')
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })
})
