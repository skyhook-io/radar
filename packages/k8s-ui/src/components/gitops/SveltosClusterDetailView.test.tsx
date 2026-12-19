// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'
import {
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  type SveltosClusterDetail,
  type SveltosRef,
} from './sveltos-display'
import type { SveltosClusterDetailHost } from './sveltos-host-adapter'
import { SveltosClusterDetailView } from './SveltosClusterDetailView'
import { getSeverityColorClass } from '../ui/Badge'

vi.mock('../ui/CodeViewer', () => ({
  CodeViewer: ({ code }: { code: string }) => <pre data-testid="code-viewer">{code}</pre>,
}))

const targetRef: SveltosRef & { kind: string } = {
  group: SVELTOS_CLUSTER_GROUP,
  kind: 'SveltosCluster',
  namespace: 'fleet',
  name: 'prod-eks',
}

function makeClusterDetail(overrides: Partial<SveltosClusterDetail> = {}): SveltosClusterDetail {
  return {
    context: 'mgmt-us',
    registration: {
      ref: targetRef,
      registered: true,
      ready: true,
      kubernetesVersion: 'v1.31.2',
      labels: { env: 'prod', tier: 'critical' },
      profileCount: 2,
      delivery: {
        scope: 'selectedTargets',
        bucket: 'failed',
        state: 'failed',
        urgency: 'critical',
        badgeLabel: 'Failed',
        badgeSeverity: 'error',
        breakdown: '1/2 delivered · 1 failed',
        certainty: 'exact',
        counts: { total: 2, delivered: 1, failed: 1 },
      },
    },
    profiles: { items: [
      {
        profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'podinfo' },
        delivery: { ref: targetRef, state: 'failed', reason: 'Helm upgrade failed', summaryRef: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterSummary', namespace: 'fleet', name: 'podinfo-prod-eks' } },
      },
      {
        profile: { group: 'config.projectsveltos.io', kind: 'Profile', namespace: 'fleet', name: 'team-a' },
        delivery: { ref: targetRef, state: 'delivered' },
      },
    ], total: 2 },
    coverage: {},
    ...overrides,
  }
}

function makeHost(overrides: Partial<SveltosClusterDetailHost> = {}): SveltosClusterDetailHost {
  return {
    backHref: '/gitops',
    onNavigateBack: vi.fn(),
    clustersBackHref: '/gitops?view=clusters',
    onNavigateClustersBack: vi.fn(),
    resolveResourceLink: vi.fn((resource) => ({
      href: `/c/spoke-1/resources/${resource.ref.kind}/${resource.ref.namespace ?? '_'}/${resource.ref.name}`,
      onClick: vi.fn(),
    })),
    resolveChartLink: vi.fn((chart) => ({
      href: `/c/spoke-1/helm/${chart.storageNamespace}/${chart.releaseName}`,
      onClick: vi.fn(),
    })),
    resolveDetailLink: vi.fn((target) => ({
      href: `/gitops/detail/mgmt-us/${target.kind}/${target.namespace || '_'}/${target.name}${target.target ? `?target=${target.target}` : ''}`,
      onClick: vi.fn((e) => e.preventDefault()),
    })),
    onOpenResource: vi.fn(),
    loadRawYaml: vi.fn((enabled) => ({
      data: enabled ? { kind: 'SveltosCluster', metadata: { namespace: 'fleet', name: 'prod-eks' } } : undefined,
    })),
    useTargetEvidence: vi.fn(() => ({})),
    useClusterApplied: vi.fn((enabled) => ({
      support: 'supported' as const,
      data: enabled
        ? {
            ...makeClusterDetail(),
            applied: { items: [
              {
                profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile' as const, namespace: '', name: 'podinfo' },
                appliedState: 'recorded' as const,
                resources: { items: [{ ref: { group: 'apps', kind: 'Deployment', namespace: 'edge', name: 'podinfo' },     deploymentType: 'Remote' as const }], total: 1 },
                charts: { items: [{ storageNamespace: 'edge',  releaseName: 'podinfo', chartVersion: '6.7.0' }], total: 1 },
              },
              {
                profile: { group: 'config.projectsveltos.io', kind: 'Profile' as const, namespace: 'fleet', name: 'empty-prof' },
                appliedState: 'recorded' as const,
                resources: { items: [], total: 0 },
                charts: { items: [], total: 0 },
              },
            ], total: 2 },
          }
        : undefined,
    })),
    useExplainTarget: vi.fn(() => ({
      support: 'supported' as const,
      explanation: {
        ref: targetRef,
        verdict: 'match' as const,
        recorded: 'match' as const,
        reason: 'Matched env=prod',
        checks: { items: [], total: 0 },
      },
    })),
    ...overrides,
  }
}

describe('SveltosClusterDetailView', () => {
  it('renders header, breadcrumbs, glance strip, profile links, Applied tab links, and lazy YAML', async () => {
    const detail = makeClusterDetail()
    const detailHost = makeHost({
      contextChip: <span data-testid="ctx-chip">Management cluster mgmt-us</span>,
      sensitiveClassName: 'ph-no-capture',
      resolveTargetMeta: () => ({
        renderWorkloadHealth: () => <div data-testid="cluster-meta-health">Workload health: Healthy</div>,
      }),
      useTargetEvidence: (_profile, _target, { enabled }) => (
        enabled
          ? {
              target: {
                ref: targetRef,
                state: 'failed',
                features: [{ featureID: 'Helm', status: 'Failed', failing: true, failureMessage: 'Helm upgrade failed' }],
                applied: { appliedState: 'recorded',  resources: { items: [], total: 0 }, charts: { items: [], total: 0 } },
              },
            }
          : {}
      ),
    })

    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)

    try {
      await act(async () => {
        root.render(
          <SveltosClusterDetailView
            target={targetRef}
            detail={detail}
            host={detailHost}
          />,
        )
      })

      expect(host.querySelector('[data-testid="ctx-chip"]')?.textContent).toBe('Management cluster mgmt-us')
      expect(host.textContent).toContain('fleet/prod-eks')
      expect(host.textContent).toContain('v1.31.2')
      expect(host.textContent).toContain('1/2 delivered · 1 failed')
      expect(host.querySelector('a[href="/gitops/detail/mgmt-us/ClusterProfile/_/podinfo?target=fleet/prod-eks"]')).not.toBeNull()

      // Expanding a profile row wires resolveTargetMeta.renderWorkloadHealth.
      const expandProfileBtn = host.querySelector<HTMLButtonElement>('button[aria-label="Show delivery details for podinfo"]')!
      await act(async () => {
        expandProfileBtn.click()
      })
      expect(host.querySelector('[data-testid="cluster-meta-health"]')?.textContent).toBe('Workload health: Healthy')

      // Switch to Applied tab and verify profile links + resource/chart links route through host.
      const appliedTab = [...host.querySelectorAll<HTMLButtonElement>('button[role="tab"]')].find(b => b.textContent?.includes('Applied'))!
      await act(async () => {
        appliedTab.click()
      })
      expect(host.querySelector('a[href="/c/spoke-1/resources/Deployment/edge/podinfo"]')).not.toBeNull()
      expect(host.querySelector('a[href="/c/spoke-1/helm/edge/podinfo"]')).not.toBeNull()
      expect(host.querySelector('a[href="/gitops/detail/mgmt-us/Profile/fleet/empty-prof?target=fleet/prod-eks"]')).not.toBeNull()

      // Switch to YAML tab and verify lazy loadRawYaml.
      const yamlTab = [...host.querySelectorAll<HTMLButtonElement>('button[role="tab"]')].find(b => b.textContent?.includes('YAML'))!
      await act(async () => {
        yamlTab.click()
      })
      expect(detailHost.loadRawYaml).toHaveBeenLastCalledWith(true)
      expect(host.querySelector('.ph-no-capture [data-testid="code-viewer"]')?.textContent).toContain('SveltosCluster')
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })

  it('shows the observed Withdraw or Leave wording on each profile in cleanup', async () => {
    const policies = [
      { name: 'withdraw-app', stopMatchingBehavior: 'WithdrawPolicies' },
      { name: 'leave-app', stopMatchingBehavior: 'LeavePolicies' },
    ]
    const detail = makeClusterDetail({
      profiles: {
        items: policies.map(({ name, stopMatchingBehavior }) => ({
          profile: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterProfile', namespace: '', name },
          delivery: { ref: targetRef, state: 'cleanup', cleaning: true },
          stopMatchingBehavior,
        })),
        total: policies.length,
      },
    })

    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)
    try {
      await act(async () => {
        root.render(<SveltosClusterDetailView target={targetRef} detail={detail} host={makeHost()} />)
      })

      const withdrawRow = host.querySelector('a[title="withdraw-app"]')?.closest('li')
      const leaveRow = host.querySelector('a[title="leave-app"]')?.closest('li')
      expect(withdrawRow?.textContent).toContain('Removing what this profile deployed')
      expect(leaveRow?.textContent).toContain('Leaving deployed objects in place (LeavePolicies)')
    } finally {
      await act(async () => root.unmount())
      host.remove()
      vi.unstubAllGlobals()
    }
  })

  it('shows Go delivery verdict badge in header and summary card for a drifted cluster rather than re-deriving from counts', async () => {
    const detail = makeClusterDetail({
      registration: {
        ref: targetRef,
        registered: true,
        ready: true,
        kubernetesVersion: 'v1.31.2',
        profileCount: 1,
        delivery: {
          scope: 'selectedTargets',
          bucket: 'warning',
          state: 'delivered',
          urgency: 'warning',
          badgeLabel: 'Drifted',
          badgeSeverity: 'warning',
          breakdown: '1/1 delivered',
          certainty: 'exact',
          counts: { total: 1, delivered: 1 },
          driftTargets: 1,
          warnings: ['drift_active'],
        },
      },
      profiles: { items: [{ profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'podinfo' }, delivery: { ref: targetRef, state: 'delivered', hasDrift: true },     }], total: 1 },
    })

    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)
    try {
      await act(async () => {
        root.render(<SveltosClusterDetailView target={targetRef} detail={detail} host={makeHost()} />)
      })
      const headerVerdict = [...host.querySelectorAll('header .badge-sm')].find(el => el.textContent?.includes('Drifted'))!
      expect(headerVerdict.textContent).toBe('Drifted')
      expect(headerVerdict.className).toContain(getSeverityColorClass('warning'))
      const cardVerdict = [...host.querySelectorAll('.badge-sm')].find(el => el.textContent === 'Drifted')!
      expect(cardVerdict.className).toContain(getSeverityColorClass('warning'))
      expect(host.textContent).toContain('1/1 delivered')
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })

  it('labels cluster profile state chips as counting shown rows when truncated, and uses lower-bound counts when partial and untruncated', async () => {
    const truncatedDetail = makeClusterDetail({
 profiles: { ...makeClusterDetail().profiles, total: 5 },
      registration: {
        ...makeClusterDetail().registration,
        profileCount: 5,
        profilesPartial: true,
        delivery: {
          scope: 'selectedTargets',
          bucket: 'failed',
          state: 'failed',
          urgency: 'critical',
          badgeLabel: 'Failed',
          badgeSeverity: 'error',
          breakdown: '≥1 failed · ≥1 delivered',
          certainty: 'lowerBound',
          counts: { total: 5, failed: 3, delivered: 2 },
        },
      },
    })

    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)

    try {
      await act(async () => {
        root.render(<SveltosClusterDetailView target={targetRef} detail={truncatedDetail} host={makeHost()} />)
      })

      expect(host.textContent).toContain('Shown rows:')
      const shownGroup = host.querySelector('[role="group"][aria-label="Filter shown targeting profiles by delivery state"]')
      expect(shownGroup).not.toBeNull()
      expect(shownGroup?.textContent).toContain('1 failed')
      expect(shownGroup?.textContent).toContain('1 delivered')
      expect(host.textContent).toContain('Showing 2 of ≥5 targeting profiles because the response size limit was reached.')

      // Non-truncated but partial coverage: chips reflect lower-bound certainty without "Shown rows:" truncation label.
      const partialUntruncated = makeClusterDetail({
        registration: {
          ...makeClusterDetail().registration,
          profileCount: 2,
          profilesPartial: true,
        },
      })
      await act(async () => {
        root.render(<SveltosClusterDetailView target={targetRef} detail={partialUntruncated} host={makeHost()} />)
      })
      expect(host.textContent).not.toContain('Shown rows:')
      const fullGroup = host.querySelector('[role="group"][aria-label="Filter targeting profiles by delivery state"]')
      expect(fullGroup).not.toBeNull()
      expect(fullGroup?.textContent).toContain('≥1 failed')
      expect(fullGroup?.textContent).toContain('≥1 delivered')
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })

  it('renders registration rollup and per-profile WorkloadHealthCell when host supplies them, and nothing when omitted', async () => {
    const onOpenWorkloadHealth = vi.fn((_href, event) => event.preventDefault())
    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)

    try {
      // Radar OSS default (no workloadHealth supplied): neither card nor row health renders.
      await act(async () => {
        root.render(<SveltosClusterDetailView target={targetRef} detail={makeClusterDetail()} host={makeHost()} />)
      })
      expect(host.textContent).not.toContain('Workload health')
      expect(host.textContent).not.toContain('CrashLoopBackOff')

      // Host-supplied registration rollup and per-profile health render through shared WorkloadHealthCell.
      const detailWithHealth = makeClusterDetail({
        registration: {
          ...makeClusterDetail().registration,
          workloadHealth: {
            level: 'degraded',
            label: 'Degraded',
            detail: 'Deployment edge/podinfo',
            href: '/c/spoke-1/resources/deployments/edge/podinfo',
            checked: 2,
            alignedWithApply: 'predatesApply',
          },
        },
        profiles: { items: [
          {
            ...makeClusterDetail().profiles.items[0],
            workloadHealth: {
              level: 'unhealthy',
              label: 'Unhealthy',
              detail: 'Pod edge/podinfo-0 CrashLoopBackOff',
              href: '/c/spoke-1/resources/pods/edge/podinfo-0',
              checked: 1,
            },
          },
          {
            ...makeClusterDetail().profiles.items[1],
            workloadHealth: {
              level: 'healthy',
              label: 'Healthy',
              checked: 1,
            },
          },
        ], total: 2 },
      })

      await act(async () => {
        root.render(
          <SveltosClusterDetailView
            target={targetRef}
            detail={detailWithHealth}
            host={makeHost({ onOpenWorkloadHealth })}
          />,
        )
      })

      expect(host.textContent).toContain('Workload health')
      expect(host.textContent).toContain('Degraded')
      expect(host.textContent).toContain('May predate latest apply')
      expect(host.textContent).toContain('Unhealthy')
      expect(host.textContent).toContain('Healthy')

      const regHealthLink = host.querySelector<HTMLAnchorElement>('a[href="/c/spoke-1/resources/deployments/edge/podinfo"]')
      const rowHealthLink = host.querySelector<HTMLAnchorElement>('a[href="/c/spoke-1/resources/pods/edge/podinfo-0"]')
      expect(regHealthLink?.textContent).toBe('Deployment edge/podinfo')
      expect(rowHealthLink?.textContent).toBe('Pod edge/podinfo-0 CrashLoopBackOff')

      await act(async () => {
        rowHealthLink!.click()
      })
      expect(onOpenWorkloadHealth).toHaveBeenCalledWith('/c/spoke-1/resources/pods/edge/podinfo-0', expect.anything())
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })
})
