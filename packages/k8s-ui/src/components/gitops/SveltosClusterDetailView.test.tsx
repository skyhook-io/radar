// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'
import {
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
} from './sveltos-display'
import type { SveltosClusterDetail, SveltosRegistrationRow } from '../../types/sveltos'
import type { SveltosClusterDetailHost } from './sveltos-host-adapter'
import { SveltosClusterDetailView } from './SveltosClusterDetailView'
import { getSeverityColorClass } from '../ui/Badge'

vi.mock('../ui/CodeViewer', () => ({
  CodeViewer: ({ code }: { code: string }) => <pre data-testid="code-viewer">{code}</pre>,
}))

const targetRef: SveltosRegistrationRow['ref'] = {
  group: SVELTOS_CLUSTER_GROUP,
  kind: 'SveltosCluster',
  namespace: 'fleet',
  name: 'prod-eks',
}

function makeClusterDetail(overrides: Partial<SveltosClusterDetail> = {}): SveltosClusterDetail {
  return {
    context: 'mgmt-us',
    registration: {
      ref: { ...targetRef, uid: 'registration-uid' },
      ready: true,
      kubernetesVersion: 'v1.31.2',
      labels: { env: 'prod', tier: 'critical' },
      profileCount: 2,
      delivery: {
        bucket: 'failed',
        state: 'failed',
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
        targetDelivery: { ref: targetRef, state: 'failed', reason: 'edge/podinfo: Helm upgrade failed', summaryRef: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterSummary', namespace: 'fleet', name: 'podinfo-prod-eks' } },
      },
      {
        profile: { group: 'config.projectsveltos.io', kind: 'Profile', namespace: 'fleet', name: 'team-a' },
        targetDelivery: { ref: targetRef, state: 'delivered' },
      },
    ], total: 2 },
    coverage: {},
    ...overrides,
  }
}

function makeHost(overrides: Partial<SveltosClusterDetailHost> = {}): SveltosClusterDetailHost {
  return {
    onNavigateBack: vi.fn(),
    onNavigateClustersBack: vi.fn(),
    resolveResourceLink: vi.fn((resource) => ({
      href: `/c/spoke-1/resources/${resource.ref.kind}/${resource.ref.namespace ?? '_'}/${resource.ref.name}`,
      onClick: vi.fn(),
    })),
    resolveChartLink: vi.fn((chart) => ({
      href: `/c/spoke-1/helm/${chart.releaseNamespace}/${chart.releaseName}`,
      onClick: vi.fn(),
    })),
    resolveDetailLink: vi.fn((target) => ({
      href: `/gitops/detail/mgmt-us/${target.kind}/${target.namespace || '_'}/${target.name}${target.target ? `?target=${target.target}` : ''}`,
      onClick: vi.fn((e) => e.preventDefault()),
    })),
    onOpenResource: vi.fn(),
    useRawYaml: vi.fn((enabled) => ({
      data: enabled ? { kind: 'SveltosCluster', metadata: { namespace: 'fleet', name: 'prod-eks' } } : undefined,
    })),
    useTargetEvidence: vi.fn(() => ({})),
    useClusterApplied: vi.fn((enabled) => ({
      data: enabled
        ? {
            ...makeClusterDetail(),
            applied: { items: [
              {
                profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile' as const, namespace: '', name: 'podinfo' },
                appliedState: 'recorded' as const,
                resources: { items: [{ ref: { group: 'apps', kind: 'Deployment', namespace: 'edge', name: 'podinfo' },     deploymentType: 'Remote' as const }], total: 1 },
                charts: { items: [{ releaseNamespace: 'edge',  releaseName: 'podinfo', chartVersion: '6.7.0' }], total: 1 },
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
    const applied = makeHost().useClusterApplied(true).data!
    const podinfo = { ...detail.profiles.items[0], syncMode: 'DryRun', paused: true }
    detail.profiles.items[0] = podinfo
    applied.profiles.items[0] = podinfo
    const detailHost = makeHost({
      registrationDetails: <span>Likely match by CA fingerprint</span>,
      useClusterApplied: enabled => ({ data: enabled ? applied : undefined }),
      contextChip: <span data-testid="ctx-chip">Management cluster mgmt-us</span>,
      sensitiveClassName: 'ph-no-capture',
      resolveTargetMeta: () => ({
        displayName: 'Production East',
        renderWorkloadHealth: () => <div data-testid="cluster-meta-health">Workload health: Healthy</div>,
      }),
      useTargetEvidence: (_profile, _target, { enabled }) => (
        enabled
          ? {
              target: {
                ref: targetRef,
                state: 'failed',
                summaryRef: detail.profiles.items[0].targetDelivery?.summaryRef,
                features: [{ featureID: 'Helm', status: 'Failed', failing: true, failureMessage: 'cannot upgrade edge/podinfo: Helm upgrade failed' }],
                helmReleases: [{
                  releaseNamespace: 'edge', releaseName: 'podinfo', status: 'Reconciliation failed',
                  failureMessage: 'Helm upgrade failed', repeatsFeatureFailure: true,
                }],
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
      expect(host.querySelector('h1')?.textContent).toBe('Production East')
      expect(host.textContent).toContain('fleet/prod-eks')
      expect(host.querySelector('button[aria-expanded="false"]')?.textContent).toContain('Registration details')
      const filter = host.querySelector<HTMLInputElement>('input[aria-label="Filter targeting profiles"]')
      expect(filter).toBeNull()
      const list = host.querySelector('ul')!
      const columns = 'grid-cols-[2rem_minmax(0,1.2fr)_minmax(0,9rem)_minmax(0,10rem)_minmax(0,2fr)]'
      expect(list.firstElementChild?.textContent).toBe('ProfileDeliveryWorkload healthReason')
      expect(list.firstElementChild?.className).toContain(columns)
      expect(list.children[1].firstElementChild?.className).toContain(columns)
      expect(list.children[1].textContent).toContain('Dry run')
      expect(list.children[1].querySelector('[title="Dry run · preview only"]')?.textContent).toBe('—')
      expect(list.children[1].textContent).not.toContain('Unavailable')
      expect(list.children[2].textContent).toContain('Unavailable')
      expect(list.children[1].textContent).toContain('Paused')
      expect(host.textContent).toContain('v1.31.2')
      expect(host.textContent).toContain('1 of 2 delivered')
      expect(host.querySelector('[role="status"]')?.textContent).toBe('Showing 2 of 2')
      const failed = host.querySelector<HTMLButtonElement>('[aria-label="Filter targeting profiles by delivery state"] button')!
      await act(async () => failed.click())
      expect(host.querySelector('[role="status"]')?.textContent).toBe('Showing 1 of 2')
      const clear = [...host.querySelectorAll('button')].filter(button => button.textContent === 'Clear')
      expect(clear).toHaveLength(1)
      await act(async () => clear[0].click())
      expect(host.querySelector('[role="status"]')?.textContent).toBe('Showing 2 of 2')
      expect(host.querySelector('a[href="/gitops/detail/mgmt-us/ClusterProfile/_/podinfo?target=sveltos/fleet/prod-eks"]')).not.toBeNull()

      // Expanding a profile row wires resolveTargetMeta.renderWorkloadHealth.
      const expandProfileBtn = host.querySelector<HTMLButtonElement>('button[aria-label="Show delivery details for podinfo"]')!
      await act(async () => {
        expandProfileBtn.click()
      })
      expect(host.querySelector('[data-testid="cluster-meta-health"]')?.textContent).toBe('Workload health: Healthy')
      expect(host.textContent?.match(/Helm upgrade failed/g)).toHaveLength(1)
      expect(host.querySelector('li p.whitespace-pre-wrap')?.textContent).toContain('Helm upgrade failed')

      // Switch to Applied tab and verify profile links + resource/chart links route through host.
      const appliedTab = [...host.querySelectorAll<HTMLButtonElement>('button[role="tab"]')].find(b => b.textContent?.includes('Applied'))!
      await act(async () => {
        appliedTab.click()
      })
      expect(host.querySelector('a[href="/c/spoke-1/resources/Deployment/edge/podinfo"]')).not.toBeNull()
      expect(host.querySelector('a[href="/c/spoke-1/helm/edge/podinfo"]')).not.toBeNull()
      expect(host.textContent).toContain('Profile badges show the current mode.')
      const inventorySearch = host.querySelector<HTMLInputElement>('[aria-label="Filter recorded inventory"]')!
      expect(inventorySearch).not.toBeNull()
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(inventorySearch, 'deployment')
        inventorySearch.dispatchEvent(new Event('input', { bubbles: true }))
      })
      expect(host.querySelector('a[href="/c/spoke-1/resources/Deployment/edge/podinfo"]')).not.toBeNull()
      expect(host.querySelector('a[href="/c/spoke-1/helm/edge/podinfo"]')).toBeNull()
      expect(host.textContent).toContain('1 object')
      expect(host.textContent).not.toContain('1 Helm release')
      expect(host.textContent).not.toContain('shortened to fit the response size limit')
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(inventorySearch, '')
        inventorySearch.dispatchEvent(new Event('input', { bubbles: true }))
      })
      expect(host.textContent).toContain('Dry run')
      expect(host.textContent).toContain('Paused')
      expect(host.querySelector('a[href="/gitops/detail/mgmt-us/Profile/fleet/empty-prof?target=sveltos/fleet/prod-eks"]')).not.toBeNull()

      // Switch to YAML tab and verify lazy useRawYaml.
      const yamlTab = [...host.querySelectorAll<HTMLButtonElement>('button[role="tab"]')].find(b => b.textContent?.includes('YAML'))!
      await act(async () => {
        yamlTab.click()
      })
      expect(detailHost.useRawYaml).toHaveBeenLastCalledWith(true)
      expect(host.querySelector('.ph-no-capture [data-testid="code-viewer"]')?.textContent).toContain('SveltosCluster')
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })

  it('waits for the Applied answer and keeps the recorded inventory after a failed refresh', async () => {
    const host = document.createElement('div')
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)
    const detail = makeClusterDetail()
    const applied = makeHost().useClusterApplied(true).data
    const retry = vi.fn()
    const render = (state: ReturnType<SveltosClusterDetailHost['useClusterApplied']>) =>
      act(async () => {
        root.render(<SveltosClusterDetailView target={targetRef} detail={detail}
          host={makeHost({ useClusterApplied: () => state })}
          refreshError={{ message: 'manager offline', lastUpdatedAt: Date.now() - 60_000, onRetry: retry }} />)
      })
    try {
      await render({ loading: true })
      const tab = [...host.querySelectorAll<HTMLButtonElement>('button[role="tab"]')].find(b => b.textContent?.includes('Applied'))!
      await act(async () => tab.click())
      expect(host.textContent).not.toContain('Sveltos recorded nothing for this cluster.')
      expect(host.textContent).toContain('Last updated')
      const detailRetry = [...host.querySelectorAll('button')].find(b => b.textContent === 'Retry')!
      await act(async () => detailRetry.click())
      expect(retry).toHaveBeenCalledOnce()
      await render({ data: applied, error: 'inventory offline', onRetry: retry })
      expect(host.querySelector('a[href="/c/spoke-1/resources/Deployment/edge/podinfo"]')).not.toBeNull()
      expect(host.textContent).toContain('Could not refresh. inventory offline')

      if (!applied?.applied) throw new Error('Missing applied fixture')
      await render({ data: {
        ...applied,
        applied: {
          ...applied.applied,
          items: applied.applied.items.map(group => ({ ...group, historical: true })),
        },
      } })
      expect(host.textContent).toContain('Recorded before the current cluster registration; awaiting reconciliation.')
      expect(host.querySelector('a[href="/c/spoke-1/resources/Deployment/edge/podinfo"]')).toBeNull()
      expect(host.querySelector('a[href="/c/spoke-1/helm/edge/podinfo"]')).toBeNull()
    } finally {
      await act(async () => root.unmount())
      vi.unstubAllGlobals()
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
          targetDelivery: { ref: targetRef, state: 'cleanup', cleaning: true, stopMatchingBehavior },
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

  it('shows the Go drift verdict in the header and the delivered count above the rows', async () => {
    const detail = makeClusterDetail({
      registration: {
        ref: { ...targetRef, uid: 'registration-uid' },
        ready: true,
        kubernetesVersion: 'v1.31.2',
        profileCount: 1,
        delivery: {
          bucket: 'warning',
          state: 'delivered',
          badgeLabel: 'Drifted',
          badgeSeverity: 'warning',
          breakdown: '1/1 delivered',
          certainty: 'exact',
          counts: { total: 1, delivered: 1 },
          driftTargets: 1,
        },
      },
      profiles: { items: [{ profile: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', namespace: '', name: 'podinfo' }, targetDelivery: { ref: targetRef, state: 'delivered', hasDrift: true },     }], total: 1 },
    })

    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)
    try {
      await act(async () => {
        root.render(<SveltosClusterDetailView target={targetRef} detail={detail} host={makeHost()} />)
      })
      const headerVerdict = [...host.querySelector('h1')!.closest('.border-b')!.querySelectorAll('.badge-sm')].find(el => el.textContent?.includes('Drifted'))!
      expect(headerVerdict.textContent).toBe('Drifted')
      expect(headerVerdict.className).toContain(getSeverityColorClass('warning'))
      expect(host.textContent?.match(/Drifted/g)).toHaveLength(1)
      expect(host.textContent).toContain('1 of 1 delivered')
      expect(host.textContent).not.toContain('1/1 delivered')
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
          bucket: 'failed',
          state: 'failed',
          badgeLabel: 'Failed',
          badgeSeverity: 'error',
          breakdown: '≥1 failed · ≥1 delivered',
          certainty: 'lower_bound',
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
      expect(host.textContent).toContain('Showing 2 of ≥5 · response size limit reached')

      // Non-truncated but partial coverage: chips reflect lower-bound certainty without "Shown rows:" truncation label.
      const partialUntruncated = makeClusterDetail({
        registration: {
          ...makeClusterDetail().registration,
          profileCount: 2,
          profilesPartial: true,
          unevaluatedProfiles: 1,
          delivery: {
            ...truncatedDetail.registration.delivery!,
            breakdown: '≥1/2 delivered · ≥1 failed · 3 dry run',
            counts: { total: 2, delivered: 1, failed: 1, dryRun: 3 },
          },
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
      expect(host.textContent).toContain('≥1 of ≥2 delivered')
      expect(host.textContent).not.toContain('3 dry run')
      expect(host.textContent?.match(/1 paused profile's targets not evaluated/g)).toHaveLength(1)
      const filter = host.querySelector<HTMLInputElement>('input[aria-label="Filter targeting profiles"]')
      expect(filter).toBeNull()

      const singleState = {
        ...partialUntruncated,
        profiles: { items: partialUntruncated.profiles.items.slice(1), total: 1 },
      }
      await act(async () => {
        root.render(<SveltosClusterDetailView target={targetRef} detail={singleState} host={makeHost()} />)
      })
      expect(host.querySelector('[aria-label="Filter targeting profiles by delivery state"]')).toBeNull()
      expect(host.textContent).toContain("1 paused profile's targets not evaluated")
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })

  it('renders registration rollup and per-profile WorkloadHealthCell when host supplies them, and labels unavailable health', async () => {
    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)

    try {
      // Radar OSS without workload health keeps the shared column.
      await act(async () => {
        root.render(<SveltosClusterDetailView target={targetRef} detail={makeClusterDetail()} host={makeHost()} />)
      })
      expect(host.textContent).toContain('Connect the target cluster to Radar Hub to view its workload health.')
      expect(host.textContent).not.toContain('Unavailable')
      expect(host.textContent).not.toContain('CrashLoopBackOff')

      // Per-profile health is shown on the rows and drives the filter tone.
      const detailWithHealth = makeClusterDetail({
        registration: {
          ...makeClusterDetail().registration,
          workloadHealth: {
            level: 'degraded',
            label: 'Degraded',
            detail: 'Deployment edge/podinfo',
            href: '/c/spoke-1/resources/deployments/edge/podinfo',
            checked: 2,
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
            host={makeHost()}
          />,
        )
      })

      expect(host.textContent).toContain('Workload health')
      expect(host.textContent).not.toContain('Degraded')
      expect(host.textContent).toContain('Unhealthy')
      expect(host.textContent).toContain('Healthy')

      const regHealthLink = host.querySelector<HTMLAnchorElement>('a[href="/c/spoke-1/resources/deployments/edge/podinfo"]')
      const rowHealthLink = host.querySelector<HTMLAnchorElement>('a[href="/c/spoke-1/resources/pods/edge/podinfo-0"]')
      expect(regHealthLink).toBeNull()
      expect(rowHealthLink?.textContent).toBe('Pod edge/podinfo-0 CrashLoopBackOff')
      const unhealthyFilter = host.querySelector<HTMLButtonElement>('[aria-label="Filter targeting profiles by workload health"] button')!
      expect(unhealthyFilter.querySelector('.bg-rose-500')).not.toBeNull()
      await act(async () => unhealthyFilter.click())
      expect(host.querySelector('button[aria-label="Show delivery details for podinfo"]')).not.toBeNull()
      expect(host.querySelector('button[aria-label="Show delivery details for team-a"]')).toBeNull()
      expect(host.querySelectorAll('ul > li')).toHaveLength(2)

    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })
})
