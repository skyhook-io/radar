// @vitest-environment jsdom
import { act, useCallback, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { FilterLocationProvider } from '../../filter-state'
import {
  GitOpsTableView,
  normalizeArgoApplication,
  normalizeFluxKustomization,
  summarizeGitOpsRows,
  type GitOpsRow,
} from './GitOpsTableView'
import { sveltosOverviewToGitOpsRow, type SveltosProfileOverview, type SveltosTargetState } from './sveltos-display'

function makeSveltosRow(name: string, boardState: SveltosTargetState, overrides: Partial<SveltosProfileOverview> = {}): GitOpsRow {
  const bucket =
    boardState === 'failed' || boardState === 'conflict' ? 'failed'
      : boardState === 'blocked' || boardState === 'wouldConflict' ? 'warning'
      : boardState === 'waiting' || boardState === 'provisioning' || boardState === 'previous' || boardState === 'not-started' ? 'progressing'
      : boardState === 'paused' ? 'paused'
      : boardState === 'dry-run' ? 'dryRun'
      : boardState === 'delivered' ? 'delivered'
      : 'unknown'
  const urgency =
    bucket === 'failed' ? 'critical'
      : bucket === 'warning' ? 'warning'
      : bucket === 'progressing' ? 'progressing'
      : bucket === 'delivered' ? 'ok'
      : 'info'
  const badgeSeverity =
    bucket === 'failed' ? 'error'
      : bucket === 'warning' ? 'warning'
      : bucket === 'progressing' || bucket === 'paused' ? 'info'
      : bucket === 'delivered' ? 'success'
      : 'neutral'
  return sveltosOverviewToGitOpsRow({
    kind: 'ClusterProfile',
    namespace: '',
    name,
    uid: `uid-${name}`,
    syncMode: boardState === 'dry-run' || boardState === 'wouldConflict' ? 'DryRun' : 'Continuous',
    paused: boardState === 'paused',
    pauseAnnotationPresent: boardState === 'paused',
    pauseState: boardState === 'paused' ? 'paused' : 'active',
    source: { referencedCount: 1, label: '1 ConfigMap/Secret' },
    delivery: {
      scope: 'all',
      bucket,
      state: boardState,
      urgency,
      badgeLabel: boardState,
      badgeSeverity,
      breakdown: boardState === 'delivered' ? '2/2 delivered' : `0/2 delivered · 1 ${boardState}`,
      certainty: 'exact',
      coverageStatus: 'complete',
      counts: {
        total: 2,
        ...(bucket === 'failed' ? { failed: 1 } : {}),
        ...(boardState === 'wouldConflict' ? { wouldConflict: 1 } : {}),
        ...(boardState === 'waiting' ? { waiting: 1 } : {}),
        ...(boardState === 'delivered' ? { delivered: 2 } : {}),
      },
    },
    ...overrides,
  })
}

const sveltosFailed = makeSveltosRow('canary-config', 'failed')
const sveltosConflict = makeSveltosRow('podinfo-rival', 'conflict')
const sveltosBlocked = makeSveltosRow('podinfo-monitoring', 'blocked')
const sveltosWaiting = makeSveltosRow('rollout-next', 'waiting')
const sveltosDelivered = makeSveltosRow('baseline', 'delivered')
const sveltosWouldConflict = makeSveltosRow('guardrails-next', 'wouldConflict')

const argoDegradedOutOfSync = normalizeArgoApplication({
  metadata: { namespace: 'argocd', name: 'payments' },
  spec: {
    project: 'default',
    source: { repoURL: 'https://github.com/org/payments.git', path: 'deploy' },
    destination: { server: 'https://kubernetes.default.svc', namespace: 'payments' },
  },
  status: {
    sync: { status: 'OutOfSync' },
    health: { status: 'Degraded' },
  },
})

const argoHealthySynced = normalizeArgoApplication({
  metadata: { namespace: 'argocd', name: 'guestbook' },
  spec: {
    project: 'default',
    source: { repoURL: 'https://github.com/org/guestbook.git', path: 'deploy' },
    destination: { server: 'https://kubernetes.default.svc', namespace: 'guestbook' },
  },
  status: {
    sync: { status: 'Synced' },
    health: { status: 'Healthy' },
  },
})

const fluxFailed = normalizeFluxKustomization({
  metadata: { namespace: 'flux-system', name: 'infra', generation: 2 },
  spec: { sourceRef: { kind: 'GitRepository', name: 'fleet' } },
  status: {
    conditions: [
      { type: 'Ready', status: 'False', reason: 'ReconciliationFailed', message: 'apply failed', observedGeneration: 2 },
    ],
  },
})

function HeaderTileHarness({ rows, initialSearch = '' }: { rows: GitOpsRow[]; initialSearch?: string }) {
  const [params, setParams] = useState(() => new URLSearchParams(initialSearch))
  const update = useCallback(
    (updater: (prev: URLSearchParams) => URLSearchParams) => {
      setParams((prev) => updater(new URLSearchParams(prev)))
    },
    [],
  )
  return (
    <FilterLocationProvider value={{ searchParams: params, update }}>
      <output data-testid="search">{params.toString()}</output>
      <GitOpsTableView rows={rows} counts={{}} onRowClick={() => {}} />
    </FilterLocationProvider>
  )
}

function mountTable(rows: GitOpsRow[], initialSearch = '') {
  const host = document.createElement('div')
  document.body.append(host)
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const root = createRoot(host)
  return {
    host,
    async render() {
      await act(async () => {
        root.render(<HeaderTileHarness rows={rows} initialSearch={initialSearch} />)
      })
    },
    async unmount() {
      await act(async () => root.unmount())
      host.remove()
    },
  }
}

function getHeaderTiles(host: HTMLElement): Array<{ label: string; value: string; button: HTMLButtonElement; toneClass: string }> {
  const buttons = [...host.querySelectorAll<HTMLButtonElement>('button[aria-pressed]')].filter(
    (btn) => !btn.closest('aside') && btn.children.length === 2,
  )
  return buttons.map((btn) => ({
    value: btn.children[0]?.textContent?.trim() ?? '',
    label: btn.children[1]?.textContent?.trim() ?? '',
    button: btn,
    toneClass: btn.children[0]?.className ?? '',
  }))
}

function getRenderedRowNames(host: HTMLElement): string[] {
  return [...host.querySelectorAll('tbody tr')].map(
    (tr) => tr.querySelector('.font-medium')?.textContent?.trim() ?? '',
  )
}

afterEach(() => {
  document.body.innerHTML = ''
  vi.unstubAllGlobals()
})

describe('GitOpsTableView Failed and Degraded summary tiles', () => {
  it('counts unhealthy-tone Sveltos states in failed rather than outOfSync without changing Argo CD or Flux', () => {
    const sveltosOnly = summarizeGitOpsRows([
      sveltosFailed,
      sveltosConflict,
      sveltosBlocked,
      sveltosWaiting,
      sveltosDelivered,
      sveltosWouldConflict,
    ])
    expect(sveltosOnly).toEqual({
      failed: 2,
      outOfSync: 0,
      degraded: 0,
      healthy: 0,
      progressing: 0,
      suspended: 0,
      reconciling: 1,
    })

    const argoFluxOnly = summarizeGitOpsRows([argoDegradedOutOfSync, argoHealthySynced, fluxFailed])
    expect(argoFluxOnly).toEqual({
      failed: 0,
      outOfSync: 2,
      degraded: 2,
      healthy: 1,
      progressing: 0,
      suspended: 0,
      reconciling: 0,
    })

    const mixed = summarizeGitOpsRows([
      argoDegradedOutOfSync,
      argoHealthySynced,
      fluxFailed,
      sveltosFailed,
      sveltosConflict,
      sveltosBlocked,
      sveltosDelivered,
    ])
    expect(mixed).toEqual({
      failed: 2,
      outOfSync: 2,
      degraded: 2,
      healthy: 1,
      progressing: 0,
      suspended: 0,
      reconciling: 0,
    })
  })

  it('shows a red Delivery failed tile, hides Degraded, and filters by sync=Failed on a Sveltos-only list', async () => {
    const rows = [sveltosFailed, sveltosConflict, sveltosBlocked, sveltosWaiting, sveltosDelivered, sveltosWouldConflict]
    const mounted = mountTable(rows)
    try {
      await mounted.render()
      const tiles = getHeaderTiles(mounted.host)
      expect(tiles.map((t) => [t.label, t.value])).toEqual([
        ['Total Applications', '6'],
        ['Out of sync', '0'],
        ['Delivery failed', '2'],
        ['Suspended', '0'],
        ['Reconciling', '1'],
      ])
      expect(tiles.some((t) => t.label === 'Degraded')).toBe(false)

      const failedTile = tiles.find((t) => t.label === 'Delivery failed')!
      expect(failedTile.toneClass).toContain('text-red-')

      // Focusing Delivery failed displays its tooltip.
      vi.useFakeTimers()
      try {
        await act(async () => {
          failedTile.button.focus()
          vi.advanceTimersByTime(350)
        })
        expect(document.body.textContent).toContain('Multi-target profiles that failed to deliver to at least one cluster')
      } finally {
        vi.useRealTimers()
      }

      // Clicking Delivery failed filters to failed + conflict rows and sets sync=Failed in URL.
      await act(async () => {
        failedTile.button.click()
      })
      expect(mounted.host.querySelector('[data-testid="search"]')?.textContent).toBe('sync=Failed')
      expect(failedTile.button.getAttribute('aria-pressed')).toBe('true')
      expect(getRenderedRowNames(mounted.host).sort()).toEqual(['canary-config', 'podinfo-rival'])

      // Clicking Delivery failed again clears the filter.
      await act(async () => {
        failedTile.button.click()
      })
      expect(mounted.host.querySelector('[data-testid="search"]')?.textContent).toBe('')
      expect(getRenderedRowNames(mounted.host)).toHaveLength(6)

      // Clicking the Warning facet in the sidebar filters to warning-bucket Sveltos rows (blocked + wouldConflict),
      // keeping Out of sync strictly for Argo/Flux drift.
      const warningFacet = [...mounted.host.querySelectorAll('button')].find((b) => b.textContent?.includes('Warning') && b.textContent?.includes('2'))!
      await act(async () => {
        warningFacet.click()
      })
      expect(mounted.host.querySelector('[data-testid="search"]')?.textContent).toBe('sync=Warning')
      expect(getRenderedRowNames(mounted.host).sort()).toEqual(['guardrails-next', 'podinfo-monitoring'])
    } finally {
      await mounted.unmount()
    }
  })

  it('places Delivery failed next to Degraded and filters each independently on a mixed Argo CD, Flux, and Sveltos list', async () => {
    const rows = [
      argoDegradedOutOfSync,
      argoHealthySynced,
      fluxFailed,
      sveltosFailed,
      sveltosConflict,
      sveltosBlocked,
      sveltosDelivered,
    ]
    const mounted = mountTable(rows)
    try {
      await mounted.render()
      const tiles = getHeaderTiles(mounted.host)
      expect(tiles.map((t) => [t.label, t.value])).toEqual([
        ['Total Applications', '7'],
        ['Out of sync', '2'],
        ['Degraded', '2'],
        ['Delivery failed', '2'],
        ['Suspended', '0'],
        ['Reconciling', '0'],
      ])

      const failedTile = tiles.find((t) => t.label === 'Delivery failed')!
      await act(async () => {
        failedTile.button.click()
      })
      expect(mounted.host.querySelector('[data-testid="search"]')?.textContent).toBe('sync=Failed')
      expect(getRenderedRowNames(mounted.host).sort()).toEqual(['canary-config', 'podinfo-rival'])
      // Degraded stays visible in the header while filtered to Sveltos rows.
      expect(getHeaderTiles(mounted.host).some((t) => t.label === 'Degraded')).toBe(true)

      await act(async () => {
        getHeaderTiles(mounted.host).find((t) => t.label === 'Total Applications')!.button.click()
      })
      const degradedTile = getHeaderTiles(mounted.host).find((t) => t.label === 'Degraded')!
      await act(async () => {
        degradedTile.button.click()
      })
      expect(mounted.host.querySelector('[data-testid="search"]')?.textContent).toBe('health=Degraded')
      expect(getRenderedRowNames(mounted.host).sort()).toEqual(['infra', 'payments'])

      await act(async () => {
        getHeaderTiles(mounted.host).find((t) => t.label === 'Total Applications')!.button.click()
      })
      const outOfSyncTile = getHeaderTiles(mounted.host).find((t) => t.label === 'Out of sync')!
      await act(async () => {
        outOfSyncTile.button.click()
      })
      expect(mounted.host.querySelector('[data-testid="search"]')?.textContent).toBe('sync=OutOfSync')
      expect(getRenderedRowNames(mounted.host).sort()).toEqual(['infra', 'payments'])
    } finally {
      await mounted.unmount()
    }
  })

  it('leaves Argo CD and Flux-only lists unchanged with no Failed tile or Failed sync facet', async () => {
    const rows = [argoDegradedOutOfSync, argoHealthySynced, fluxFailed]
    const mounted = mountTable(rows)
    try {
      await mounted.render()
      const tiles = getHeaderTiles(mounted.host)
      expect(tiles.map((t) => [t.label, t.value])).toEqual([
        ['Total Applications', '3'],
        ['Out of sync', '2'],
        ['Degraded', '2'],
        ['Suspended', '0'],
        ['Reconciling', '0'],
      ])
      expect(tiles.some((t) => t.label === 'Failed')).toBe(false)

      const sidebarButtons = [...mounted.host.querySelectorAll('aside button')].map((b) => b.textContent?.trim())
      expect(sidebarButtons.some((label) => label?.startsWith('Failed'))).toBe(false)

      const degradedTile = tiles.find((t) => t.label === 'Degraded')!
      await act(async () => {
        degradedTile.button.click()
      })
      expect(mounted.host.querySelector('[data-testid="search"]')?.textContent).toBe('health=Degraded')
      expect(getRenderedRowNames(mounted.host).sort()).toEqual(['infra', 'payments'])
    } finally {
      await mounted.unmount()
    }
  })

  it('uses typed workloadHealth on Sveltos rows for badges, facets, distribution, sort, and plain-text tiles without changing standalone Sveltos rows', async () => {
    const sveltosUnhealthy: GitOpsRow = {
      ...sveltosDelivered,
      id: 'sveltos/clusterprofiles//podinfo-hub',
      name: 'podinfo-hub',
      health: '',
      workloadHealth: {
        level: 'unhealthy',
        label: 'Unhealthy',
        detail: 'deploy/podinfo on spoke-b',
        title: 'Deployment podinfo/podinfo on spoke-b is CrashLoopBackOff',
        href: '/c/spoke-b/resources/deployments/podinfo/podinfo',
      },
    }
    const sveltosAlert: GitOpsRow = {
      ...sveltosDelivered,
      id: 'sveltos/clusterprofiles//edge-alert',
      name: 'edge-alert',
      health: '',
      workloadHealth: {
        level: 'alert',
        label: 'High',
        detail: '2 pods restarting',
      },
    }
    const sveltosDegraded: GitOpsRow = {
      ...sveltosDelivered,
      id: 'sveltos/clusterprofiles//edge-degraded',
      name: 'edge-degraded',
      health: '',
      workloadHealth: {
        level: 'degraded',
        label: 'Degraded',
        detail: '1 pod pending',
      },
    }
    const sveltosUnknown: GitOpsRow = {
      ...sveltosDelivered,
      id: 'sveltos/clusterprofiles//edge-unknown',
      name: 'edge-unknown',
      health: '',
      workloadHealth: {
        level: 'unknown',
        label: 'Unknown',
        detail: 'spoke-c disconnected',
      },
    }
    const sveltosHealthy: GitOpsRow = {
      ...sveltosDelivered,
      id: 'sveltos/clusterprofiles//baseline-hub',
      name: 'baseline-hub',
      health: '',
      workloadHealth: {
        level: 'healthy',
        label: 'Healthy',
        detail: '3 workloads healthy',
        title: 'All 3 workloads healthy across 2 clusters',
      },
    }
    const sveltosWithoutHealth: GitOpsRow = {
      ...sveltosDelivered,
      id: 'sveltos/clusterprofiles//standalone-only',
      name: 'standalone-only',
      health: '',
    }
    const sveltosNothingApplied: GitOpsRow = {
      ...sveltosDelivered,
      id: 'sveltos/clusterprofiles//nothing-applied',
      name: 'nothing-applied',
      health: '',
      workloadHealth: {
        level: 'neutral',
        label: 'Nothing applied',
      },
    }

    const onRowClick = vi.fn()
    const onWorkloadHealthClick = vi.fn((_row: GitOpsRow, e: React.MouseEvent<HTMLAnchorElement>) => e.preventDefault())
    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)

    function Harness() {
      const [params, setParams] = useState(() => new URLSearchParams())
      const update = useCallback(
        (updater: (prev: URLSearchParams) => URLSearchParams) => {
          setParams((prev) => updater(new URLSearchParams(prev)))
        },
        [],
      )
      return (
        <FilterLocationProvider value={{ searchParams: params, update }}>
          <output data-testid="search">{params.toString()}</output>
          <GitOpsTableView
            rows={[
              sveltosWithoutHealth,
              sveltosNothingApplied,
              sveltosHealthy,
              sveltosUnknown,
              sveltosDegraded,
              sveltosAlert,
              sveltosUnhealthy,
            ]}
            counts={{}}
            onRowClick={onRowClick}
            onWorkloadHealthClick={onWorkloadHealthClick}
          />
        </FilterLocationProvider>
      )
    }

    try {
      await act(async () => {
        root.render(<Harness />)
      })

      // Health column, distribution bar, Degraded tile (unhealthy + alert + degraded = 3), and Health facet are shown.
      expect([...host.querySelectorAll('thead th')].map((th) => th.textContent)).toContain('Health')
      expect(host.querySelector('[aria-label^="Health distribution"]')).not.toBeNull()
      const tiles = getHeaderTiles(host)
      expect(tiles.find((t) => t.label === 'Degraded')?.value).toBe('3')

      // Urgency order preserves unhealthy -> alert -> degraded -> unknown -> healthy/no verdict (then name).
      expect(getRenderedRowNames(host)).toEqual([
        'podinfo-hub',
        'edge-alert',
        'edge-degraded',
        'edge-unknown',
        'baseline-hub',
        'nothing-applied',
        'standalone-only',
      ])

      // Badges preserve distinct shared tones (rose/orange/amber/slate/emerald) instead of collapsing.
      const rowByName = (name: string) => [...host.querySelectorAll('tbody tr')].find((tr) => tr.textContent?.includes(name))!
      expect(rowByName('podinfo-hub').innerHTML).toContain('bg-rose-500')
      expect(rowByName('edge-alert').innerHTML).toContain('bg-orange-500')
      expect(rowByName('edge-degraded').innerHTML).toContain('bg-amber-500')
      expect(rowByName('edge-unknown').innerHTML).toContain('bg-slate-400')
      expect(rowByName('baseline-hub').innerHTML).toContain('bg-emerald-500')

      // Unhealthy row renders workloadHealth link with title and click isolation.
      const detailLink = host.querySelector<HTMLAnchorElement>('a[href="/c/spoke-b/resources/deployments/podinfo/podinfo"]')
      expect(detailLink).not.toBeNull()
      expect(detailLink!.textContent).toBe('deploy/podinfo on spoke-b')
      expect(detailLink!.getAttribute('title')).toBe('Deployment podinfo/podinfo on spoke-b is CrashLoopBackOff')
      await act(async () => {
        detailLink!.click()
      })
      expect(onWorkloadHealthClick).toHaveBeenCalledTimes(1)
      expect(onRowClick).not.toHaveBeenCalled()

      // Non-linked workloadHealth renders muted text with title; no-health row renders em-dash.
      const healthyDetail = [...host.querySelectorAll('td div[title]')].find((el) => el.textContent === '3 workloads healthy')
      expect(healthyDetail?.getAttribute('title')).toBe('All 3 workloads healthy across 2 clusters')
      expect(rowByName('standalone-only').textContent).toContain('—')

      // A neutral value shows its label as quiet text but is not a verdict.
      expect(rowByName('nothing-applied').textContent).toContain('Nothing applied')

      // Health facet counts only rows with a verdict (3 Degraded, 1 Healthy, 1 Unknown — standalone-only and the neutral row excluded).
      const aside = host.querySelector('aside')!
      const healthSection = [...aside.querySelectorAll('button')].map((b) => b.textContent?.trim())
      expect(healthSection).toContain('Degraded3')
      expect(healthSection).toContain('Healthy1')
      expect(healthSection).toContain('Unknown1')

      const healthyFacet = [...aside.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Healthy1')!
      await act(async () => {
        healthyFacet.click()
      })
      expect(getRenderedRowNames(host)).toEqual(['baseline-hub'])
      await act(async () => {
        healthyFacet.click()
      })

      // Filtering by health=Degraded includes unhealthy, alert, and degraded rows and excludes Healthy, Unknown, and no-health rows.
      const degradedFacet = [...aside.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Degraded3')!
      await act(async () => {
        degradedFacet.click()
      })
      expect(host.querySelector('[data-testid="search"]')?.textContent).toBe('health=Degraded')
      expect(getRenderedRowNames(host)).toEqual(['podinfo-hub', 'edge-alert', 'edge-degraded'])

      // Clear filter and switch to tiles view: detail renders as plain text with title, never a nested link inside the clickable tile.
      await act(async () => {
        degradedFacet.click()
      })
      const tilesBtn = host.querySelector<HTMLButtonElement>('button[aria-label="Tiles view"]')!
      await act(async () => {
        tilesBtn.click()
      })
      const podinfoTile = [...host.querySelectorAll('button')].find((b) => b.textContent?.includes('podinfo-hub'))!
      expect(podinfoTile).toBeDefined()
      expect(podinfoTile.querySelector('a')).toBeNull()
      const tileDetail = [...podinfoTile.querySelectorAll('div[title]')].find((el) => el.textContent === 'deploy/podinfo on spoke-b')
      expect(tileDetail?.getAttribute('title')).toBe('Deployment podinfo/podinfo on spoke-b is CrashLoopBackOff')
      const alertTile = [...host.querySelectorAll('button')].find((b) => b.textContent?.includes('edge-alert'))!
      const alertTileDetail = [...alertTile.querySelectorAll('div[title]')].find((el) => el.textContent === '2 pods restarting')
      expect(alertTileDetail?.getAttribute('title')).toBe('2 pods restarting')
    } finally {
      await act(async () => root.unmount())
      host.remove()
    }
  })

  it('keeps standalone Sveltos rows at the shared Unknown rank on explicit Health sort ascending and descending', async () => {
    const argoUnknown = normalizeArgoApplication({
      metadata: { namespace: 'argocd', name: 'middle-unknown' },
      spec: {
        project: 'default',
        source: { repoURL: 'https://github.com/org/u.git', path: 'deploy' },
        destination: { server: 'https://kubernetes.default.svc', namespace: 'u' },
      },
      status: {
        sync: { status: 'Synced' },
        health: { status: 'Unknown' },
      },
    })
    const argoProgressing = normalizeArgoApplication({
      metadata: { namespace: 'argocd', name: 'rollout-app' },
      spec: {
        project: 'default',
        source: { repoURL: 'https://github.com/org/p.git', path: 'deploy' },
        destination: { server: 'https://kubernetes.default.svc', namespace: 'p' },
      },
      status: {
        sync: { status: 'Synced' },
        health: { status: 'Progressing' },
      },
    })
    const sveltosAlpha = makeSveltosRow('alpha-sveltos', 'delivered')
    const sveltosZulu = makeSveltosRow('zulu-sveltos', 'delivered')

    const mounted = mountTable([
      argoHealthySynced,
      sveltosZulu,
      argoProgressing,
      argoUnknown,
      sveltosAlpha,
      argoDegradedOutOfSync,
    ])
    try {
      await mounted.render()
      const healthHeaderBtn = [...mounted.host.querySelectorAll<HTMLButtonElement>('thead th button')].find(
        (b) => b.textContent?.trim() === 'Health',
      )!
      expect(healthHeaderBtn).toBeDefined()

      // First click sorts Health ascending (worst first): Degraded -> Unknown & standalone Sveltos (by name) -> Progressing -> Healthy.
      await act(async () => {
        healthHeaderBtn.click()
      })
      expect(getRenderedRowNames(mounted.host)).toEqual([
        'payments',
        'alpha-sveltos',
        'middle-unknown',
        'zulu-sveltos',
        'rollout-app',
        'guestbook',
      ])

      // Second click sorts Health descending (best first): Healthy -> Progressing -> Unknown & standalone Sveltos (reverse name) -> Degraded.
      await act(async () => {
        healthHeaderBtn.click()
      })
      expect(getRenderedRowNames(mounted.host)).toEqual([
        'guestbook',
        'rollout-app',
        'zulu-sveltos',
        'middle-unknown',
        'alpha-sveltos',
        'payments',
      ])
    } finally {
      await mounted.unmount()
    }
  })
})
