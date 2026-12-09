// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import {
  SVELTOS_CAPI_GROUP,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  type SveltosCleanupRecord,
  type SveltosDeliveryCounts,
  type SveltosTargetDetail,
} from './sveltos-display'
import { SveltosTargetList, type SveltosTargetListProps } from './SveltosTargetList'

const spokeA: SveltosTargetDetail = {
  ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
  state: 'delivered',
  summaryRef: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterSummary', namespace: 'fleet', name: 'podinfo-sveltos-spoke-a' },
  features: [{ featureID: 'Helm', status: 'Provisioned' }],
}

const spokeB: SveltosTargetDetail = {
  ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
  state: 'failed',
  reason: 'podinfo/podinfo: no chart version found for podinfo-99.0.0',
  summaryRef: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterSummary', namespace: 'fleet', name: 'podinfo-sveltos-spoke-b' },
  features: [{ featureID: 'Helm', status: 'Failed', failing: true, failureMessage: 'no chart version found for podinfo-99.0.0' }],
  helmReleases: [{
    releaseNamespace: 'podinfo',
    releaseName: 'podinfo',
    status: 'Install failed',
    rawStatus: 'Managing',
    failureMessage: 'no chart version found for podinfo-99.0.0',
    repeatsFeatureFailure: true,
  }],
}

const render = (props: Partial<SveltosTargetListProps> & { targets: SveltosTargetDetail[] }) =>
  renderToStaticMarkup(<SveltosTargetList paused={false} renderTarget={ref => <span>{ref.name}</span>} {...props} />)

describe('SveltosTargetList', () => {
  it('renders worst-first server-ordered targets with derived reasons and folds delivered ones', () => {
    const html = render({
      targets: [spokeB, spokeA],
      counts: { total: 2, failed: 1, delivered: 1, attention: 1 },
    })
    expect(html.indexOf('spoke-b')).toBeLessThan(html.indexOf('spoke-a'))
    expect(html).toContain('Failed')
    expect(html).toContain('no chart version found for podinfo-99.0.0')
    expect(html).toContain('title="fleet/spoke-b"')
    expect(html).toContain('grid-cols-[auto_minmax(0,max-content)_auto_minmax(0,1fr)]')
    expect(html).toContain('grid-cols-subgrid')
    expect(html).toContain('max-w-[18rem]')
    expect(html).not.toContain('w-44')
    expect(html).not.toContain('w-56')
    expect(html.match(/aria-expanded="true"/g)).toHaveLength(1)
    expect(html).not.toContain('Filter target clusters')
  })

  it('renders an optional card heading above the target list', () => {
    const html = render({
      heading: 'Per-cluster plans',
      targets: [spokeA],
      counts: { total: 1, dryRun: 1 },
    })
    expect(html).toContain('<h2 class="text-sm font-medium text-theme-text-primary">Per-cluster plans</h2>')
  })

  it('opens only a deep-linked target, pinned first, even when delivered or out-of-page via pinnedTarget', () => {
    const html = render({
      targets: [spokeB, spokeA],
      counts: { total: 2, failed: 1, delivered: 1, attention: 1 },
      selected: 'fleet/spoke-a',
    })
    expect(html.match(/aria-expanded="true"/g)).toHaveLength(1)
    expect(html.indexOf('spoke-a')).toBeLessThan(html.indexOf('spoke-b'))

    // Out-of-page server pin (selectedTarget returned separately from targets[])
    const outOfPageHtml = render({
      targets: [spokeB],
      targetsTotal: 2,
      counts: { total: 2, failed: 1, delivered: 1, attention: 1 },
      selectedTarget: { ref: spokeA.ref, membership: 'active', target: spokeA },
      selected: 'fleet/spoke-a',
      hasMore: true,
      onLoadMore: () => {},
    })
    expect(outOfPageHtml.indexOf('spoke-a')).toBeLessThan(outOfPageHtml.indexOf('spoke-b'))
    expect(outOfPageHtml.match(/aria-expanded="true"/g)).toHaveLength(1)
    expect(outOfPageHtml).toContain('Show 1 more')

    expect(render({
      targets: [spokeB, spokeA],
      selected: 'fleet/elsewhere',
      selectedTarget: {
        ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'elsewhere' },
        membership: 'not_targeted',
      },
    })).toContain("This profile doesn&#x27;t target fleet/elsewhere.")

    // Unverified selectedTarget does not claim the profile doesn't target the cluster.
    expect(render({
      targets: [spokeB],
      selected: 'fleet/elsewhere',
      selectedTarget: {
        ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'elsewhere' },
        membership: 'unverified',
      },
    })).toContain("Radar couldn&#x27;t verify whether this profile targets fleet/elsewhere")

    // Omitted selectedTarget (e.g. placeholderData) must not claim it is untargeted.
    expect(render({
      targets: [spokeB],
      selected: 'fleet/elsewhere',
    })).not.toContain("doesn&#x27;t target")
  })

  it('tells a Cluster API Cluster from a SveltosCluster of the same name', () => {
    const targets: SveltosTargetDetail[] = [
      {
        ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'prod' },
        state: 'not-started',
        reason: 'No ClusterSummary yet',
        features: [],
      },
      {
        ref: { group: SVELTOS_CAPI_GROUP, kind: 'Cluster', namespace: 'fleet', name: 'prod' },
        state: 'not-started',
        reason: 'No ClusterSummary yet',
        features: [],
      },
    ]
    const pinned = (selected: string) => {
      const html = render({ targets, selected, renderTarget: ref => <span>{ref.kind}</span> })
      return html.slice(html.indexOf('aria-expanded="true"')).match(/(SveltosCluster|Cluster)<\/span>/)?.[0]
    }
    expect(pinned('capi:fleet/prod')).toBe('Cluster</span>')
    expect(pinned('fleet/prod')).toBe('SveltosCluster</span>')
  })

  it('shows an open problem row message once below and keeps the header reason when rows start collapsed', () => {
    const target: SveltosTargetDetail = {
      ...spokeB,
      reason: 'Resources: apply failed',
      features: [{ featureID: 'Resources', status: 'Failed', failing: true, failureMessage: 'apply failed' }],
      helmReleases: [{ releaseNamespace: 'cache', releaseName: 'redis', status: 'Conflict', rawStatus: 'Conflict', conflictMessage: 'claimed elsewhere' }],
    }
    const openHtml = render({ targets: [target] })
    // The row opens because it failed; the message shows once, in full, below.
    expect(openHtml.match(/apply failed/g)).toHaveLength(1)
    expect(openHtml).not.toContain('Resources: apply failed')

    // With >3 problem rows, rows start collapsed so the header surfaces the server-derived reason unclamped.
    const collapsedHtml = render({
      targets: Array.from({ length: 4 }, (_, i) => ({
        ...target,
        ref: { ...target.ref, name: `spoke-${i}` },
      })),
    })
    expect(collapsedHtml).toContain('<span class="min-w-0 flex-1 basis-44 break-words text-xs text-theme-text-secondary">Resources: apply failed</span>')
  })

  it('offers search, fleet-wide state filter chips, and pagination for a large fleet', () => {
    const targets: SveltosTargetDetail[] = Array.from({ length: 50 }, (_, i) => ({
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: `spoke-${i}` },
      state: 'not-started',
      reason: 'No ClusterSummary yet',
      features: [],
    }))
    const counts: SveltosDeliveryCounts = { total: 60, notStarted: 60 }
    const html = render({
      targets,
      targetsTotal: 60,
      counts,
      hasMore: true,
      limit: 50,
      onLoadMore: () => {},
      onQueryChange: () => {},
      onStateFilterChange: () => {},
    })
    expect(html).toContain('Filter target clusters')
    expect(html).toContain('60 not started')
    expect(html).toContain('Show 10 more<')
  })

  it('renders cleanup truncation notice and pinnedCleanup without duplicating entries', () => {
    const pinnedCleanup: SveltosCleanupRecord = {
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'old-spoke' },
      summaryRef: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterSummary', namespace: 'fleet', name: 'podinfo-old-spoke', uid: 'u-old' },
      unmatched: true,
      state: 'cleanup',
      cleaning: true,
      reason: 'Removing features',
    }
    const html = render({
      targets: [spokeA],
      cleanup: [pinnedCleanup],
      cleanupTotal: 12,
      cleanupTruncated: true,
      selectedTarget: { ref: pinnedCleanup.ref, membership: 'cleanup', cleanup: pinnedCleanup },
      selected: 'fleet/old-spoke',
    })
    expect(html).toContain('Cleanup · 12 records')
    expect(html).toContain('No longer matched')
    expect(html).toContain('Cleaning up')
    expect(html).toContain('List shortened (showing 1 of 12 cleanup records).')
    expect(html.match(/old-spoke/g)).toHaveLength(1)
  })

  it('shows a quiet note when a target row was truncated to fit the response budget', () => {
    const html = render({
      targets: [{ ...spokeB, truncated: true }],
    })
    expect(html).toContain('Some target details were shortened to fit the response size limit.')
  })

  it('promotes and reveals a cleanup record matched by selected inside cleanup even past the 50-row slice', () => {
    const cleanup: SveltosCleanupRecord[] = Array.from({ length: 55 }, (_, i) => ({
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: `old-${i}` },
      summaryRef: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterSummary', namespace: 'fleet', name: `sum-${i}`, uid: `uid-${i}` },
      unmatched: true,
      state: 'cleanup',
      cleaning: true,
    }))
    const html = render({
      targets: [spokeA],
      cleanup,
      cleanupTotal: 55,
      selected: 'fleet/old-52',
    })
    expect(html).toContain('aria-expanded="true"')
    expect(html).toContain('old-52')
    expect(html.indexOf('old-52')).toBeLessThan(html.indexOf('old-0'))
    expect(html).toContain('Show 5 more')
  })

  it('offers server-backed continuation and reset notices for cleanup and removal previews', () => {
    const html = render({
      targets: [spokeA],
      cleanup: [{
        ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'old-0' },
        summaryRef: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterSummary', namespace: 'fleet', name: 'sum-0', uid: 'uid-0' },
        unmatched: true,
        state: 'cleanup',
        cleaning: true,
      }],
      cleanupTotal: 3,
      cleanupHasMore: true,
      cleanupPageReset: true,
      onLoadMoreCleanup: () => {},
      removalPreviews: [{
        ...spokeA,
        ref: { ...spokeA.ref, name: 'rm-0' },
        unmatched: true,
      }],
      removalPreviewsTotal: 4,
      removalPreviewsHasMore: true,
      removalPreviewsPageReset: true,
      onLoadMoreRemovalPreviews: () => {},
    })
    expect(html).toContain('Cleanup records refreshed from the start because cluster state changed.')
    expect(html).toContain('Show 2 more')
    expect(html).toContain('Removal previews refreshed from the start because cluster state changed.')
    expect(html).toContain('Show 3 more')
  })

  it('shows cleanup truncation even when the cleanup list itself is empty', () => {
    const html = render({
      targets: [spokeA],
      cleanup: [],
      cleanupTotal: 1,
      cleanupTruncated: true,
    })
    expect(html).toContain('Cleanup · 1 record')
    expect(html).toContain('List shortened (showing 0 of 1 cleanup records).')
  })

  it('shows the Rollout halted banner, neutral waiting/previous badges, Drift badge, and expanded target evidence', () => {
    const waitingTarget: SveltosTargetDetail = {
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-c' },
      state: 'waiting',
      rolloutPosition: 'waiting',
      reason: 'Waiting for a rollout slot: the update on spoke-b is failing',
      features: [],
    }
    const driftedTarget: SveltosTargetDetail = {
      ...spokeA,
      state: 'previous',
      rolloutPosition: 'previous',
      hasDrift: true,
      driftReconciled: false,
    }
    const html = render({
      targets: [spokeB, waitingTarget, driftedTarget],
      rolloutHaltedBy: [spokeB.ref],
      renderTargetEvidence: target => <span data-evidence={target.ref.name}>evidence:{target.ref.name}</span>,
    })
    expect(html).toContain('Rollout halted')
    expect(html).toContain('Updates are failing on fleet/spoke-b. The rollout has no free slots.')
    expect(html).toContain('Waiting for rollout')
    expect(html).toContain('bg-sky-100')
    expect(html).toContain('line-clamp-2 break-words text-xs text-theme-text-secondary')
    expect(html).toContain('title="Waiting for a rollout slot: the update on spoke-b is failing"')
    expect(html).toContain('Previous version')
    expect(html).toContain('Drift')
    // Only failed spoke-b starts expanded; waiting/previous rows mount evidence lazily on expand.
    expect(html).toContain('evidence:spoke-b')
    expect(html).not.toContain('evidence:spoke-c')
  })

  it('drops an optimistic-concurrency ClusterSummary conflict when a feature or Helm failure exists, and keeps it as an error when it is the only failure', () => {
    const conflictMsg = 'Operation cannot be fulfilled on clustersummaries.config.projectsveltos.io "podinfo-sveltos-spoke-b": the object has been modified; please apply your changes to the latest version and try again'

    const withFeatureFailure = render({
      targets: [{
        ...spokeB,
        profileFailure: conflictMsg,
        profileFailureIsOptimisticLockConflict: true,
      }],
    })
    expect(withFeatureFailure).toContain('no chart version found for podinfo-99.0.0')
    expect(withFeatureFailure).not.toContain('Sveltos hit an update conflict on its ClusterSummary and will retry')
    expect(withFeatureFailure).not.toContain('the object has been modified')
    expect(withFeatureFailure).not.toContain('Profile reconciliation failed for this cluster')

    const conflictOnly = render({
      targets: [{
        ref: spokeB.ref,
        state: 'failed',
        summaryRef: spokeB.summaryRef,
        profileFailure: conflictMsg,
        profileFailureIsOptimisticLockConflict: true,
        features: [{ featureID: 'Helm', status: 'Provisioned' }],
      }],
    })
    expect(conflictOnly).toContain('Profile reconciliation failed for this cluster')
    expect(conflictOnly).toContain('the object has been modified')
    expect(conflictOnly).not.toContain('Sveltos hit an update conflict on its ClusterSummary and will retry')
  })

  it('renders an Open ClusterSummary link per active target when renderTargetSummary is provided', () => {
    const html = render({
      targets: [spokeB],
      renderTargetSummary: target => target.summaryRef ? <button type="button">Open ClusterSummary ({target.summaryRef.name})</button> : null,
    })
    expect(html).toContain('Open ClusterSummary (podinfo-sveltos-spoke-b)')
  })

  it('shows problem target reasons unclamped while keeping line-clamp-2 + title on non-problem states', () => {
    const wouldConflictTarget: SveltosTargetDetail = {
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
      state: 'wouldConflict',
      reason: 'ConfigMap platform-guardrails/guardrails would conflict with another profile',
      features: [],
    }
    const waitingTarget: SveltosTargetDetail = {
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-b' },
      state: 'waiting',
      reason: 'Waiting for a rollout slot: Sveltos is updating spoke-a',
      features: [],
    }
    const html = render({ targets: [wouldConflictTarget, waitingTarget] })
    expect(html).toContain('<span class="min-w-0 flex-1 basis-44 break-words text-xs text-theme-text-secondary">ConfigMap platform-guardrails/guardrails would conflict with another profile</span>')
    expect(html).toContain('<span class="min-w-0 flex-1 basis-44 line-clamp-2 break-words text-xs text-theme-text-secondary" title="Waiting for a rollout slot: Sveltos is updating spoke-a">Waiting for a rollout slot: Sveltos is updating spoke-a</span>')
  })

  it('does not auto-expand problem rows when autoExpandProblems is false and drops redundant dry-run modeNote inside expanded rows', () => {
    const dryConflictA: SveltosTargetDetail = {
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' },
      state: 'wouldConflict',
      reason: 'ConfigMap platform-guardrails/guardrails would conflict with another profile',
      modeNote: 'Dry run · nothing applied',
      summaryRef: { namespace: 'fleet', name: 'guardrails-next-sveltos-spoke-a', uid: 'sum-a' },
      features: [{ featureID: 'Resources', status: 'Dry run', failing: false, lastAppliedTime: '2026-12-05T21:03:28Z' }],
    }
    const collapsedHtml = render({ targets: [dryConflictA], autoExpandProblems: false })
    expect(collapsedHtml).toContain('aria-expanded="false"')
    expect(collapsedHtml).not.toContain('aria-expanded="true"')

    const expandedHtml = render({ targets: [dryConflictA], autoExpandProblems: true })
    expect(expandedHtml).toContain('aria-expanded="true"')
    expect(expandedHtml).toContain('Dry run')
    expect(expandedHtml).not.toContain('Dry run · nothing applied')
  })

  it('expands a pinned target when it arrives asynchronously after placeholder rows', async () => {
    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)
    try {
      // Initial render filtered to spoke-a (delivered, starts collapsed).
      await act(async () => root.render(
        <SveltosTargetList
          paused={false}
          targets={[spokeA]}
          renderTarget={ref => <span>{ref.name}</span>}
        />,
      ))
      expect(host.querySelector('button[aria-expanded="true"]')).toBeNull()

      // User clicks spoke-b in Plan overview; placeholderData still holds spoke-a while loading is false.
      await act(async () => root.render(
        <SveltosTargetList
          paused={false}
          targets={[spokeA]}
          selected="fleet/spoke-b"
          renderTarget={ref => <span>{ref.name}</span>}
        />,
      ))

      // Server returns pinnedTarget=spoke-b; spoke-b must arrive at the top and expanded.
      await act(async () => root.render(
        <SveltosTargetList
          paused={false}
          targets={[spokeA]}
          selected="fleet/spoke-b"
          selectedTarget={{ ref: spokeB.ref, membership: 'active', target: spokeB }}
          renderTarget={ref => <span>{ref.name}</span>}
        />,
      ))
      const toggle = host.querySelector<HTMLButtonElement>('button[aria-label*="fleet/spoke-b"]')!
      expect(toggle).not.toBeNull()
      expect(toggle.getAttribute('aria-expanded')).toBe('true')
    } finally {
      await act(async () => root.unmount())
      host.remove()
      vi.unstubAllGlobals()
    }
  })

  it('uses per-record observed cleanup policy and gates present-tense copy on real cleanup (never on DryRun or absent summary policy)', () => {
    const withdrawCleanup: SveltosCleanupRecord = {
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'old-spoke' },
      summaryRef: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterSummary', namespace: 'fleet', name: 'podinfo-old-spoke', uid: 'u-old' },
      unmatched: true,
      state: 'cleanup',
      cleaning: true,
      stopMatchingBehavior: 'WithdrawPolicies',
    }
    const leaveCleanup: SveltosCleanupRecord = {
      ...withdrawCleanup,
      stopMatchingBehavior: 'LeavePolicies',
    }
    const absentCleanup: SveltosCleanupRecord = {
      ...withdrawCleanup,
      stopMatchingBehavior: undefined,
    }
    const dryRunUnmatched: SveltosCleanupRecord = {
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'dryrun-spoke' },
      summaryRef: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterSummary', namespace: 'fleet', name: 'podinfo-dryrun-spoke', uid: 'u-dry' },
      unmatched: true,
      state: 'dry-run',
      cleaning: false,
      stopMatchingBehavior: 'WithdrawPolicies',
    }
    const cleanupTargetWithdraw: SveltosTargetDetail = {
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-cleaning' },
      state: 'cleanup',
      cleaning: true,
      stopMatchingBehavior: 'WithdrawPolicies',
      features: [],
    }
    const cleanupTargetLeave: SveltosTargetDetail = {
      ...cleanupTargetWithdraw,
      stopMatchingBehavior: 'LeavePolicies',
    }
    const cleanupTargetAbsent: SveltosTargetDetail = {
      ...cleanupTargetWithdraw,
      stopMatchingBehavior: undefined,
    }

    const withdrawHtml = render({
      targets: [cleanupTargetWithdraw],
      cleanup: [withdrawCleanup],
    })
    expect(withdrawHtml).toContain('Removing what this profile deployed')
    expect(withdrawHtml).not.toContain('Leaving deployed objects in place (LeavePolicies)')

    const leaveHtml = render({
      targets: [cleanupTargetLeave],
      cleanup: [leaveCleanup],
    })
    expect(leaveHtml).toContain('Leaving deployed objects in place (LeavePolicies)')
    expect(leaveHtml).not.toContain('Removing what this profile deployed')

    const absentHtml = render({
      targets: [cleanupTargetAbsent],
      cleanup: [absentCleanup],
    })
    expect(absentHtml).not.toContain('Removing what this profile deployed')
    expect(absentHtml).not.toContain('Leaving deployed objects in place')

    const dryRunHtml = render({
      targets: [],
      cleanup: [dryRunUnmatched],
    })
    expect(dryRunHtml).toContain('Dry run')
    expect(dryRunHtml).toContain('No longer matched')
    expect(dryRunHtml).not.toContain('Removing what this profile deployed')
    expect(dryRunHtml).not.toContain('Leaving deployed objects in place')
  })

  it('passes explicit isOpen state to renderTargetEvidence on toggle without a MutationObserver and reports waiting count on halted rollout', async () => {
    const observedOpenStates: Array<{ name: string; isOpen: boolean }> = []
    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)

    try {
      await act(async () => {
        root.render(
          <SveltosTargetList
            paused={false}
            targets={[spokeB, spokeA]}
            counts={{ total: 3, failed: 1, delivered: 1, waiting: 1, attention: 2 }}
            rolloutHaltedBy={[spokeB.ref]}
            renderTarget={ref => <span>{ref.name}</span>}
            renderTargetEvidence={(target, { isOpen }) => {
              observedOpenStates.push({ name: target.ref.name, isOpen })
              return <div data-testid={`ev-${target.ref.name}`} data-open={String(isOpen)} />
            }}
          />,
        )
      })

      expect(host.textContent).toContain('1 cluster is waiting for a rollout slot.')
      expect(observedOpenStates.filter(e => e.name === 'spoke-b').at(-1)?.isOpen).toBe(true)

      const toggleBtn = host.querySelector<HTMLButtonElement>('button[aria-label="Hide details for fleet/spoke-b"]')
      expect(toggleBtn).not.toBeNull()
      await act(async () => {
        toggleBtn!.click()
      })
      expect(observedOpenStates.filter(e => e.name === 'spoke-b').at(-1)?.isOpen).toBe(false)
      expect(host.querySelector('[data-testid="ev-spoke-b"]')?.getAttribute('data-open')).toBe('false')
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
    }
  })
})
