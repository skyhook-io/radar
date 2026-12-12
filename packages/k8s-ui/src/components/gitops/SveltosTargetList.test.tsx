// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import {
  SVELTOS_CAPI_GROUP,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  type SveltosTargetSummary,
  type SveltosProfileDetail,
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
  it('renders worst-first server-ordered targets collapsed by default with derived reasons inline', () => {
    const html = render({
      targets: [spokeB, spokeA],
      counts: { failed: 1, delivered: 1 },
    })
    expect(html.indexOf('spoke-b')).toBeLessThan(html.indexOf('spoke-a'))
    expect(html).toContain('Failed')
    expect(html).toContain('no chart version found for podinfo-99.0.0')
    expect(html).toContain('title="fleet/spoke-b"')
    expect(html).toContain('grid-cols-[auto_minmax(0,max-content)_auto_minmax(0,1fr)]')
    expect(html).toContain('grid-cols-subgrid')
    expect(html).not.toContain('aria-expanded="true"')
    expect(html).not.toContain('Filter target clusters')
  })

  it('renders an optional card heading above the target list', () => {
    const html = render({
      heading: 'Per-cluster plans',
      targets: [spokeA],
      counts: { dryRun: 1 },
    })
    expect(html).toContain('<h2 class="text-sm font-medium text-theme-text-primary">Per-cluster plans</h2>')
  })

  it('opens and pins only the deep-linked selectedTarget, deduplicated once, and reports untargeted or unverified selections', () => {
    // Out-of-page server pin (selectedTarget returned separately from targets[])
    const outOfPageHtml = render({
      targets: [spokeB],
      targetsTotal: 2,
      counts: { failed: 1, delivered: 1 },
      selectedTarget: { ref: spokeA.ref, membership: 'active', target: spokeA },
      selected: 'fleet/spoke-a',
      hasMore: true,
      onLoadMore: () => {},
    })
    expect(outOfPageHtml.indexOf('spoke-a')).toBeLessThan(outOfPageHtml.indexOf('spoke-b'))
    expect(outOfPageHtml.match(/aria-expanded="true"/g)).toHaveLength(1)
    expect(outOfPageHtml).toContain('Show 1 more')

    // Deduplicated when already in targets[]
    const inPageHtml = render({
      targets: [spokeB, spokeA],
      selectedTarget: { ref: spokeA.ref, membership: 'active', target: spokeA },
      selected: 'fleet/spoke-a',
    })
    expect(inPageHtml.match(/spoke-a<\/span>/g)).toHaveLength(1)
    expect(inPageHtml.indexOf('spoke-a')).toBeLessThan(inPageHtml.indexOf('spoke-b'))

    expect(render({
      targets: [spokeB, spokeA],
      selected: 'fleet/elsewhere',
      selectedTarget: {
        ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'elsewhere' },
        membership: 'notTargeted',
      },
    })).toContain("This profile doesn&#x27;t target fleet/elsewhere.")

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

  it('tells a Cluster API Cluster from a SveltosCluster of the same name via selectedTarget', () => {
    const sveltosTarget: SveltosTargetDetail = {
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'prod' },
      state: 'notStarted',
      reason: 'No ClusterSummary yet',
      features: [],
    }
    const capiTarget: SveltosTargetDetail = {
      ref: { group: SVELTOS_CAPI_GROUP, kind: 'Cluster', namespace: 'fleet', name: 'prod' },
      state: 'notStarted',
      reason: 'No ClusterSummary yet',
      features: [],
    }
    const targets = [sveltosTarget, capiTarget]
    const pinned = (selectedTarget: SveltosTargetDetail) => {
      const html = render({
        targets,
        selectedTarget: { ref: selectedTarget.ref, membership: 'active', target: selectedTarget },
        renderTarget: ref => <span>{ref.kind}</span>,
      })
      return html.slice(html.indexOf('aria-expanded="true"')).match(/(SveltosCluster|Cluster)<\/span>/)?.[0]
    }
    expect(pinned(capiTarget)).toBe('Cluster</span>')
    expect(pinned(sveltosTarget)).toBe('SveltosCluster</span>')
  })

  it('offers search, fleet-wide state filter chips, active Load more, pageReset notice, and retryable loadMoreError', () => {
    const targets: SveltosTargetDetail[] = Array.from({ length: 50 }, (_, i) => ({
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: `spoke-${i}` },
      state: 'notStarted',
      reason: 'No ClusterSummary yet',
      features: [],
    }))
    const counts: SveltosProfileDetail['stateCounts'] = { notStarted: 60 }
    const html = render({
      targets,
      targetsTotal: 60,
      counts,
      hasMore: true,
      pageReset: true,
      limit: 50,
      onLoadMore: () => {},
      onQueryChange: () => {},
      onStateFilterChange: () => {},
    })
    expect(html).toContain('Filter target clusters')
    expect(html).toContain('60 not started')
    expect(html).toContain('Show 10 more')
    expect(html).toContain('Targets changed')

    const errHtml = render({
      targets,
      targetsTotal: 60,
      hasMore: true,
      loadMoreError: 'timeout',
      onLoadMore: () => {},
    })
    expect(errHtml).toContain('timeout')
    expect(errHtml).toContain('Retry')
  })

  it('includes matched cleanup rows when deciding whether to show filters', () => {
    const html = render({
      targets: [spokeA, { ...spokeB, state: 'cleanup' }],
      targetsTotal: 11,
      counts: { delivered: 10 },
      onQueryChange: () => {},
      onStateFilterChange: () => {},
    })
    expect(html).toContain('Filter 11 clusters')
    expect(html).toContain('10 delivered')
  })

  it('renders bounded cleanup and removal previews with totals, truncation notices, and deep-linked selection open', () => {
    const pinnedCleanup: SveltosTargetSummary = {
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

    const removalHtml = render({
      targets: [spokeA],
      removalPreviews: [{ ...spokeA, ref: { ...spokeA.ref, name: 'rm-0' }, unmatched: true }],
      removalPreviewsTotal: 4,
      removalPreviewsTruncated: true,
      selectedTarget: {
        ref: { ...spokeA.ref, name: 'rm-0' },
        membership: 'removalPreview',
        removalPreview: { ...spokeA, ref: { ...spokeA.ref, name: 'rm-0' }, unmatched: true },
      },
      selected: 'fleet/rm-0',
    })
    expect(removalHtml).toContain('Removal previews · 4 clusters')
    expect(removalHtml).toContain('List shortened (showing 1 of 4 removal previews).')

    const pagedRemovalHtml = render({
      targets: [spokeA],
      removalPreviews: [{ ...spokeA, ref: { ...spokeA.ref, name: 'rm-0' }, unmatched: true }],
      removalPreviewsTotal: 4,
      removalPreviewsTruncated: true,
      removalPreviewsHasMore: true,
      onLoadMoreRemovalPreviews: () => {},
      selectedTarget: {
        ref: { ...spokeA.ref, name: 'rm-0' },
        membership: 'removalPreview',
        removalPreview: { ...spokeA, ref: { ...spokeA.ref, name: 'rm-0' }, unmatched: true },
      },
      selected: 'fleet/rm-0',
    })
    expect(pagedRemovalHtml).toContain('Show 3 more')
    expect(pagedRemovalHtml).not.toContain('List shortened (showing 1 of 4 removal previews).')

    const removalErrHtml = render({
      targets: [spokeA],
      removalPreviews: [{ ...spokeA, ref: { ...spokeA.ref, name: 'rm-0' }, unmatched: true }],
      removalPreviewsTotal: 4,
      removalPreviewsHasMore: true,
      removalPreviewsLoadMoreError: 'removal timeout',
      onLoadMoreRemovalPreviews: () => {},
      selectedTarget: {
        ref: { ...spokeA.ref, name: 'rm-0' },
        membership: 'removalPreview',
        removalPreview: { ...spokeA, ref: { ...spokeA.ref, name: 'rm-0' }, unmatched: true },
      },
      selected: 'fleet/rm-0',
    })
    expect(removalErrHtml).toContain('removal timeout')
    expect(removalErrHtml).toContain('Retry')
  })

  it('loads removal-preview evidence lazily per row rather than eagerly for every row in the section', async () => {
    const rm1: SveltosTargetDetail = { ...spokeA, ref: { ...spokeA.ref, name: 'rm-1' }, state: 'dryRun', unmatched: true }
    const rm2: SveltosTargetDetail = { ...spokeA, ref: { ...spokeA.ref, name: 'rm-2' }, state: 'dryRun', unmatched: true }
    const observedEvidence: Array<{ name: string; isOpen: boolean }> = []
    const onLoadMoreRemoval = vi.fn()

    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)

    try {
      await act(async () => {
        root.render(
          <SveltosTargetList
            paused={false}
            targets={[spokeA]}
            removalPreviews={[rm1, rm2]}
            removalPreviewsTotal={5}
            removalPreviewsHasMore
            onLoadMoreRemovalPreviews={onLoadMoreRemoval}
            renderTarget={ref => <span>{ref.name}</span>}
            renderTargetEvidence={(target, { isOpen }) => {
              observedEvidence.push({ name: target.ref.name, isOpen })
              return <div data-testid={`ev-${target.ref.name}`} />
            }}
          />,
        )
      })

      // Opening the Removal previews section must NOT mount evidence for any row yet.
      const sectionBtn = [...host.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent?.includes('Removal previews'))!
      await act(async () => { sectionBtn.click() })
      expect(observedEvidence).toHaveLength(0)

      // Clicking Load more calls the removal-preview pager callback.
      const loadMoreBtn = [...host.querySelectorAll<HTMLButtonElement>('button')].find(b => b.textContent?.includes('Show 3 more'))!
      await act(async () => { loadMoreBtn.click() })
      expect(onLoadMoreRemoval).toHaveBeenCalledOnce()

      // Expanding a single removal-preview row mounts evidence only for that row.
      const rm1Toggle = host.querySelector<HTMLButtonElement>('button[aria-label="Show details for fleet/rm-1"]')!
      await act(async () => { rm1Toggle.click() })
      expect(observedEvidence.map(e => e.name)).toEqual(['rm-1'])
      expect(observedEvidence[0].isOpen).toBe(true)
    } finally {
      await act(async () => { root.unmount() })
      host.remove()
      vi.unstubAllGlobals()
    }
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

  it('shows the Rollout halted banner, neutral waiting/previous badges, Drift badge, and lazy evidence only when opened', () => {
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
      selectedTarget: { ref: spokeB.ref, membership: 'active', target: spokeB },
      renderTargetEvidence: target => <span data-evidence={target.ref.name}>evidence:{target.ref.name}</span>,
    })
    expect(html).toContain('Rollout halted')
    expect(html).toContain('Updates are failing on fleet/spoke-b. The rollout has no free slots.')
    expect(html).toContain('Waiting for rollout')
    expect(html).toContain('Previous version')
    expect(html).toContain('Drift')
    // Only deep-linked spoke-b starts expanded; waiting/previous rows mount evidence lazily on expand.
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
      selectedTarget: {
        ref: spokeB.ref,
        membership: 'active',
        target: { ...spokeB, profileFailure: conflictMsg, profileFailureIsOptimisticLockConflict: true },
      },
    })
    expect(withFeatureFailure).toContain('no chart version found for podinfo-99.0.0')
    expect(withFeatureFailure).not.toContain('the object has been modified')
    expect(withFeatureFailure).not.toContain('Profile reconciliation failed for this cluster')

    const conflictOnlyTarget: SveltosTargetDetail = {
      ref: spokeB.ref,
      state: 'failed',
      summaryRef: spokeB.summaryRef,
      profileFailure: conflictMsg,
      profileFailureIsOptimisticLockConflict: true,
      features: [{ featureID: 'Helm', status: 'Provisioned' }],
    }
    const conflictOnly = render({
      targets: [conflictOnlyTarget],
      selectedTarget: { ref: conflictOnlyTarget.ref, membership: 'active', target: conflictOnlyTarget },
    })
    expect(conflictOnly).toContain('Profile reconciliation failed for this cluster')
    expect(conflictOnly).toContain('the object has been modified')
  })

  it('focuses a deep-linked target and loads evidence lazily on explicit row toggle', async () => {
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
            counts={{ failed: 1, delivered: 1, waiting: 1 }}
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
      // Routine load opens zero rows implicitly.
      expect(observedOpenStates).toHaveLength(0)

      // Clicking once expands the row and fetches evidence lazily.
      const openBtn = host.querySelector<HTMLButtonElement>('button[aria-label="Show details for fleet/spoke-b"]')!
      await act(async () => {
        openBtn.click()
      })
      expect(observedOpenStates.filter(e => e.name === 'spoke-b').at(-1)?.isOpen).toBe(true)

      // Deep-link arrival opens and focuses spoke-a.
      await act(async () => {
        root.render(
          <SveltosTargetList
            paused={false}
            targets={[spokeB, spokeA]}
            selected="fleet/spoke-a"
            selectedTarget={{ ref: spokeA.ref, membership: 'active', target: spokeA }}
            renderTarget={ref => <span>{ref.name}</span>}
            renderTargetEvidence={(target, { isOpen }) => {
              observedOpenStates.push({ name: target.ref.name, isOpen })
              return <div data-testid={`ev-${target.ref.name}`} data-open={String(isOpen)} />
            }}
          />,
        )
      })
      const toggleA = host.querySelector<HTMLButtonElement>('button[aria-label="Hide details for fleet/spoke-a"]')!
      expect(toggleA).not.toBeNull()
      expect(document.activeElement).toBe(toggleA)
    } finally {
      await act(async () => {
        root.unmount()
      })
      host.remove()
      vi.unstubAllGlobals()
    }
  })

  it('uses per-record observed cleanup policy and gates present-tense copy on real cleanup', () => {
    const withdrawCleanup: SveltosTargetSummary = {
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'old-spoke' },
      summaryRef: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterSummary', namespace: 'fleet', name: 'podinfo-old-spoke', uid: 'u-old' },
      unmatched: true,
      state: 'cleanup',
      cleaning: true,
      stopMatchingBehavior: 'WithdrawPolicies',
    }
    const leaveCleanup: SveltosTargetSummary = {
      ...withdrawCleanup,
      stopMatchingBehavior: 'LeavePolicies',
    }
    const dryRunUnmatched: SveltosTargetSummary = {
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'dryrun-spoke' },
      summaryRef: { group: SVELTOS_CONFIG_GROUP, kind: 'ClusterSummary', namespace: 'fleet', name: 'podinfo-dryrun-spoke', uid: 'u-dry' },
      unmatched: true,
      state: 'dryRun',
      cleaning: false,
      stopMatchingBehavior: 'WithdrawPolicies',
    }

    const withdrawHtml = render({
      targets: [],
      cleanup: [withdrawCleanup],
      selectedTarget: { ref: withdrawCleanup.ref, membership: 'cleanup', cleanup: withdrawCleanup },
    })
    expect(withdrawHtml).toContain('Removing what this profile deployed')

    const leaveHtml = render({
      targets: [],
      cleanup: [leaveCleanup],
      selectedTarget: { ref: leaveCleanup.ref, membership: 'cleanup', cleanup: leaveCleanup },
    })
    expect(leaveHtml).toContain('Leaving deployed objects in place (LeavePolicies)')

    const dryRunHtml = render({
      targets: [],
      cleanup: [dryRunUnmatched],
      selectedTarget: { ref: dryRunUnmatched.ref, membership: 'cleanup', cleanup: dryRunUnmatched },
    })
    expect(dryRunHtml).toContain('Dry run')
    expect(dryRunHtml).not.toContain('Removing what this profile deployed')
  })

  it('renders Former registration badge when staleRegistration is set on a target row', () => {
    const html = render({
      targets: [
        {
          ...spokeA,
          state: 'unknown',
          staleRegistration: true,
          historical: true,
          reason: 'Recorded target predates the current cluster registration; awaiting reconciliation',
        },
      ],
    })
    expect(html).toContain('Former registration')
    expect(html).toContain('Recorded target predates the current cluster registration')
  })
})
