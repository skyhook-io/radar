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
  sveltosOverviewToGitOpsRow,
  type GitOpsRow,
} from './GitOpsTableView'
import type { SveltosProfileOverview, SveltosTargetState } from './sveltos-display'

function makeSveltosRow(name: string, boardState: SveltosTargetState, overrides: Partial<SveltosProfileOverview> = {}): GitOpsRow {
  const attention = boardState === 'failed' || boardState === 'conflict' || boardState === 'wouldConflict' ? 1 : 0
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
    worst: boardState,
    boardState,
    deliveryLabel: boardState === 'delivered' ? '2/2 delivered' : `0/2 delivered · 1 ${boardState}`,
    counts: { total: 2, attention },
    targetCount: 2,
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
      outOfSync: 1,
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
      outOfSync: 3,
      degraded: 2,
      healthy: 1,
      progressing: 0,
      suspended: 0,
      reconciling: 0,
    })
  })

  it('shows a red Failed tile, hides Degraded, and filters by sync=Failed on a Sveltos-only list', async () => {
    const rows = [sveltosFailed, sveltosConflict, sveltosBlocked, sveltosWaiting, sveltosDelivered, sveltosWouldConflict]
    const mounted = mountTable(rows)
    try {
      await mounted.render()
      const tiles = getHeaderTiles(mounted.host)
      expect(tiles.map((t) => [t.label, t.value])).toEqual([
        ['Total Applications', '6'],
        ['Out of sync', '1'],
        ['Failed', '2'],
        ['Suspended', '0'],
        ['Reconciling', '1'],
      ])
      expect(tiles.some((t) => t.label === 'Degraded')).toBe(false)

      const failedTile = tiles.find((t) => t.label === 'Failed')!
      expect(failedTile.toneClass).toContain('text-red-')

      // Focusing Failed displays its tooltip.
      vi.useFakeTimers()
      try {
        await act(async () => {
          failedTile.button.focus()
          vi.advanceTimersByTime(350)
        })
        expect(document.body.textContent).toContain('Sveltos profiles that failed to deliver to at least one cluster')
      } finally {
        vi.useRealTimers()
      }

      // Clicking Failed filters to failed + conflict rows and sets sync=Failed in URL.
      await act(async () => {
        failedTile.button.click()
      })
      expect(mounted.host.querySelector('[data-testid="search"]')?.textContent).toBe('sync=Failed')
      expect(failedTile.button.getAttribute('aria-pressed')).toBe('true')
      expect(getRenderedRowNames(mounted.host).sort()).toEqual(['canary-config', 'podinfo-rival'])

      // Clicking Failed again clears the filter.
      await act(async () => {
        failedTile.button.click()
      })
      expect(mounted.host.querySelector('[data-testid="search"]')?.textContent).toBe('')
      expect(getRenderedRowNames(mounted.host)).toHaveLength(6)

      // Clicking Out of sync filters only to non-failed OutOfSync Sveltos rows (blocked).
      const outOfSyncTile = getHeaderTiles(mounted.host).find((t) => t.label === 'Out of sync')!
      await act(async () => {
        outOfSyncTile.button.click()
      })
      expect(mounted.host.querySelector('[data-testid="search"]')?.textContent).toBe('sync=OutOfSync')
      expect(getRenderedRowNames(mounted.host)).toEqual(['podinfo-monitoring'])
    } finally {
      await mounted.unmount()
    }
  })

  it('places Failed next to Degraded and filters each independently on a mixed Argo CD, Flux, and Sveltos list', async () => {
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
        ['Out of sync', '3'],
        ['Degraded', '2'],
        ['Failed', '2'],
        ['Suspended', '0'],
        ['Reconciling', '0'],
      ])

      const failedTile = tiles.find((t) => t.label === 'Failed')!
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
      expect(getRenderedRowNames(mounted.host).sort()).toEqual(['infra', 'payments', 'podinfo-monitoring'])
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
})
