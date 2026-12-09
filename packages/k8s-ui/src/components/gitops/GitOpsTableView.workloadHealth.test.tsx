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
  sveltosOverviewToGitOpsRow,
  type GitOpsRow,
} from './GitOpsTableView'
import type { SveltosProfileOverview } from './sveltos-display'

const NOW = Date.parse('2026-12-08T18:00:00Z')

function makeProfile(name: string): GitOpsRow {
  const overview: SveltosProfileOverview = {
    kind: 'ClusterProfile',
    namespace: '',
    name,
    uid: `uid-${name}`,
    syncMode: 'Continuous',
    paused: false,
    pauseAnnotationPresent: false,
    pauseState: 'active',
    source: { referencedCount: 1, label: '1 Helm chart' },
    delivery: {
      scope: 'all',
      bucket: 'delivered',
      state: 'delivered',
      urgency: 'ok',
      badgeLabel: 'Delivered',
      badgeSeverity: 'success',
      breakdown: '2/2 delivered',
      certainty: 'exact',
      coverageStatus: 'complete',
      counts: { total: 2, delivered: 2, healthEligible: 2 },
    },
  }
  return sveltosOverviewToGitOpsRow(overview)
}

describe('GitOpsTableView workloadHealth states and Argo/Flux-only boards', () => {
  it('renders progressing blue, checked/not-graded summary, incomplete coverage, unverified attribution, observed age independent of pending, and spoke offline states', async () => {
    const progressingRow: GitOpsRow = {
      ...makeProfile('rollout-app'),
      workloadHealth: {
        level: 'progressing',
        label: 'Progressing',
        detail: 'Deployment/edge/rollout-app',
        observedAt: '2026-12-08T17:59:42Z',
        now: NOW,
      },
    }
    const certManagerRow: GitOpsRow = {
      ...makeProfile('cert-manager'),
      workloadHealth: {
        level: 'healthy',
        label: 'Healthy',
        checked: 4,
        notGraded: 2,
        notGradedKinds: ['ServiceMonitor', 'Certificate'],
        observedAt: '2026-12-08T17:59:42Z',
        now: NOW,
      },
    }
    const partialCoverageRow: GitOpsRow = {
      ...makeProfile('partial-app'),
      workloadHealth: {
        level: 'healthy',
        label: 'Healthy',
        coverageStatus: 'partial',
        coverageHint: '1 spoke not checked',
        observedAt: '2026-12-08T17:57:00Z',
        alignedWithApply: 'predatesApply',
        now: NOW,
      },
    }
    const unverifiedRow: GitOpsRow = {
      ...makeProfile('unverified-app'),
      workloadHealth: {
        level: 'unknown',
        label: 'Unknown',
        unverifiedAttribution: true,
        coverageStatus: 'pending',
        observedAt: '2026-12-08T17:59:42Z',
        now: NOW,
      },
    }
    const offlineRow: GitOpsRow = {
      ...makeProfile('offline-spoke-app'),
      workloadHealth: {
        level: 'unknown',
        label: 'Unknown',
        unknownReason: 'spoke_unreachable',
      },
    }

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
          <GitOpsTableView
            rows={[progressingRow, certManagerRow, partialCoverageRow, unverifiedRow, offlineRow]}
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

      // Progressing renders blue (sky badge + sky stripe + sky dot) and counts in Progressing Health facet.
      const progTr = rowByName('rollout-app')
      expect(progTr.textContent).toContain('Progressing')
      expect(progTr.innerHTML).toContain('bg-sky-500')
      expect(progTr.innerHTML).toContain('bg-sky-100')
      expect(progTr.textContent).toContain('Last observed 18s ago')

      const asideButtons = [...host.querySelectorAll('aside button')].map(b => b.textContent?.trim())
      expect(asideButtons).toContain('Progressing1')
      expect(asideButtons).toContain('Healthy2')
      expect(asideButtons).toContain('Unknown2')

      // Checked + not graded summary renders inline with the Healthy badge.
      const cmTr = rowByName('cert-manager')
      expect(cmTr.textContent).toContain('Healthy · 4 checked · 2 not graded')
      expect(cmTr.textContent).toContain('Last observed 18s ago')

      // Incomplete coverage hint + predatesApply copy.
      const partialTr = rowByName('partial-app')
      expect(partialTr.textContent).toContain('1 spoke not checked')
      expect(partialTr.textContent).toContain('Last observed 3m ago · may predate latest apply')

      // Unverified attribution hint + Last observed rendered independently of pending state.
      const unverifiedTr = rowByName('unverified-app')
      expect(unverifiedTr.textContent).toContain('Current object health · attribution unverified')
      expect(unverifiedTr.textContent).toContain('Refreshing workload health…')
      expect(unverifiedTr.textContent).toContain('Last observed 18s ago')

      // Spoke Radar agent offline copy.
      const offlineTr = rowByName('offline-spoke-app')
      expect(offlineTr.textContent).toContain('Spoke Radar agent offline')
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })

  it('renders an Argo CD and Flux board with no multi-target, workload health or Tool facet chrome', () => {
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

    const html1 = renderToStaticMarkup(<GitOpsTableView rows={rows} counts={counts} onRowClick={() => {}} />)
    const html2 = renderToStaticMarkup(<GitOpsTableView rows={rows} counts={counts} onRowClick={() => {}} />)

    expect(html1).toBe(html2)
    expect(html1).not.toMatch(/>Tool</)
    expect(html1).toContain('payments')
    expect(html1).toContain('infra')
    expect(html1).toContain('ingress')
    expect(html1).toContain('ArgoCD Application')
    expect(html1).toContain('FluxCD Kustomization')
    expect(html1).toContain('FluxCD HelmRelease')
    expect(html1).not.toContain('Delivery failed')
    expect(html1).not.toContain('Dry run')
    expect(html1).not.toContain('No targets')
    expect(html1).not.toContain('Sveltos')
    expect(html1).not.toContain('Reports delivery, not workload health')
    expect(html1).not.toContain('Last observed')
    expect(html1).not.toContain('Spoke Radar agent offline')
  })
})
