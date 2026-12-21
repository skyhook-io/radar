// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import {
  SVELTOS_CAPI_GROUP,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
} from './sveltos-display'
import type { GitOpsWorkloadHealth } from './workload-health'
import type { SveltosTargetSummary, SveltosProfileDetail, SveltosTargetDetail } from '../../types/sveltos'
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
    expect(html).toContain('grid-cols-[2rem_minmax(0,1.2fr)_minmax(0,9rem)_minmax(0,10rem)_minmax(0,2fr)]')
    expect(html).toContain('Workload health')
    expect(html).not.toContain('aria-expanded="true"')
    expect(html).not.toContain('Filter target clusters')
  })

  it('uses the Reason column for the full link to a degraded workload', () => {
    const detail = 'Deployment/observability-dashboard (ImagePullBackOff)'
    const html = render({
      targets: [spokeA],
      getWorkloadHealth: () => ({ level: 'degraded', label: 'Degraded', detail, href: '/workloads/observability-dashboard' }),
    })
    expect(html).toContain('href="/workloads/observability-dashboard"')
    expect(html).toContain(`>${detail}</a>`)
    expect(html).not.toMatch(/truncate[^>]*>Deployment\/observability-dashboard/)
  })

  it('sorts and filters unhealthy delivered targets, keeping the active filter when workloads recover', async () => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const host = document.createElement('div')
    document.body.append(host)
    const root = createRoot(host)
    const unhealthy = { ...spokeA, ref: { ...spokeA.ref, name: 'spoke-c' } }
    const renderTargets = (health: GitOpsWorkloadHealth) =>
      act(async () => root.render(
        <SveltosTargetList
          targets={[spokeA, spokeB, unhealthy]}
          paused={false}
          onQueryChange={vi.fn()}
          onStateFilterChange={vi.fn()}
          renderTarget={ref => <span>{ref.name}</span>}
          getWorkloadHealth={target => target === unhealthy ? health : undefined}
          deliverySummary="2 of 3 delivered"
        />,
      ))
    try {
      await renderTargets({ level: 'unhealthy', label: 'Pods not ready' })
      const targetButtons = () => [...host.querySelectorAll('button[aria-expanded]')].map(button => button.getAttribute('aria-label'))
      expect(targetButtons()).toEqual(['Show details for fleet/spoke-b', 'Show details for fleet/spoke-c', 'Show details for fleet/spoke-a'])
      const filter = host.querySelector<HTMLButtonElement>('[aria-label="Filter by workload health"] button')!
      await act(async () => filter.click())
      expect(targetButtons()).toEqual(['Show details for fleet/spoke-c'])
      expect(host.textContent).toContain('Showing 1 of 3')
      expect(host.querySelector('input[type="search"]')).toBeNull()
      expect([...host.querySelectorAll('button')].filter(button => button.textContent === 'Clear')).toHaveLength(1)

      await renderTargets({ level: 'healthy', label: 'Healthy' })
      expect(filter.textContent).toContain('0 unhealthy')
      expect(filter.querySelector('.bg-slate-400')).not.toBeNull()
      expect(targetButtons()).toEqual([])
    } finally {
      await act(async () => root.unmount())
      host.remove()
      vi.unstubAllGlobals()
    }
  })

  it('keeps the authorized conflict link in one place when expanded', () => {
    const conflict: SveltosTargetDetail = {
      ...spokeB,
      state: 'conflict',
      reason: 'Namespace:/baseline: already managed by another profile',
      conflictOwner: { group: SVELTOS_CONFIG_GROUP, kind: 'Profile', namespace: 'platform', name: 'baseline' },
      features: [{
        featureID: 'Resources', status: 'Failed', failing: true,
        failureMessage: 'A conflict was detected while deploying resource Namespace:/baseline. The Sveltos profile currently deploying this resource is another profile.',
      }],
      helmReleases: [
        { releaseNamespace: 'apps', releaseName: 'podinfo', status: 'Conflict' },
        { releaseNamespace: 'apps', releaseName: 'monitoring', status: 'Conflict' },
      ],
    }
    const html = render({
      targets: [conflict],
      selectedTarget: { ref: conflict.ref, membership: 'active', target: conflict },
      resolveConflictLink: owner => ({ href: `/gitops/${owner.name}` }),
    })
    expect(html).toContain('href="/gitops/baseline"')
    expect(html).toContain('title="Namespace baseline · platform/baseline already manages this"')
    expect(html.match(/<\/a> already manages this/g)).toHaveLength(1)
    expect(html).not.toContain('A conflict was detected')
    expect(html).toContain('apps/podinfo')
    expect(html).toContain('apps/monitoring')
  })

  it('links the readable owner with dry-run wording in a per-cluster plan', () => {
    const target: SveltosTargetDetail = {
      ...spokeA,
      state: 'would_conflict',
      reason: 'ConfigMap platform/guardrails would conflict with another profile',
    }
    const conflict: SveltosTargetDetail = {
      ...target,
      conflictOwner: { group: SVELTOS_CONFIG_GROUP, kind: 'Profile', namespace: 'platform', name: 'guardrails' },
    }
    const html = render({
      targets: [conflict],
      showHealth: false,
      selectedTarget: { ref: conflict.ref, membership: 'active', target: conflict },
      resolveConflictLink: owner => ({ href: `/gitops/${owner.name}` }),
    })
    expect(html).toContain('title="ConfigMap platform/guardrails would conflict with platform/guardrails"')
    expect(html).toMatch(/would conflict with (?:<!-- -->)?<a [^>]*href="\/gitops\/guardrails"[^>]*>platform\/guardrails<\/a>/)
    expect(render({ targets: [target], showHealth: false })).toContain(target.reason)
  })

  it('opens and pins only the deep-linked selectedTarget, deduplicated once, and reports untargeted or unverified selections', () => {
    // Out-of-page server pin (selectedTarget returned separately from targets[])
    const outOfPageHtml = render({
      targets: [spokeB],
      targetsTotal: 2,
      counts: { failed: 1, delivered: 1 },
      selectedTarget: { ref: spokeA.ref, membership: 'active', target: spokeA },
      selected: 'sveltos/fleet/spoke-a',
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
      selected: 'sveltos/fleet/spoke-a',
    })
    expect(inPageHtml.match(/spoke-a<\/span>/g)).toHaveLength(1)
    expect(inPageHtml.indexOf('spoke-a')).toBeLessThan(inPageHtml.indexOf('spoke-b'))

    expect(render({
      targets: [spokeB, spokeA],
      selected: 'sveltos/fleet/elsewhere',
      selectedTarget: {
        ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'elsewhere' },
        membership: 'not_targeted',
      },
    })).toContain("This profile doesn&#x27;t target fleet/elsewhere.")

    expect(render({
      targets: [spokeB],
      selected: 'sveltos/fleet/elsewhere',
      selectedTarget: {
        ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'elsewhere' },
        membership: 'unverified',
      },
    })).toContain("Radar couldn&#x27;t verify whether this profile targets fleet/elsewhere")

    // Omitted selectedTarget (e.g. placeholderData) must not claim it is untargeted.
    expect(render({
      targets: [spokeB],
      selected: 'sveltos/fleet/elsewhere',
    })).not.toContain("doesn&#x27;t target")
  })

  it('tells a Cluster API Cluster from a SveltosCluster of the same name via selectedTarget', () => {
    const sveltosTarget: SveltosTargetDetail = {
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'prod' },
      state: 'not_started',
      reason: 'No ClusterSummary yet',
      features: [],
    }
    const capiTarget: SveltosTargetDetail = {
      ref: { group: SVELTOS_CAPI_GROUP, kind: 'Cluster', namespace: 'fleet', name: 'prod' },
      state: 'not_started',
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
      state: 'not_started',
      reason: 'No ClusterSummary yet',
      features: [],
    }))
    const counts: SveltosProfileDetail['stateCounts'] = { not_started: 60 }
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
    expect(html.indexOf('Show 10 more')).toBeLessThan(html.indexOf('Show details for'))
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
    expect(errHtml.indexOf('Retry')).toBeLessThan(errHtml.indexOf('Show details for'))
  })

  it('shows the standalone health explanation once above the target rows', () => {
    const note = 'Managed workload health requires Radar Hub.'
    const html = render({ targets: [spokeA, spokeB], workloadHealthUnavailableReason: note })
    expect(html.split(`>${note}<`)).toHaveLength(2)
    expect(html.indexOf(note)).toBeLessThan(html.indexOf('Show details for'))
    expect(html).not.toContain('>Unavailable<')
  })

  it('keeps the dependency link without repeating its recorded reason', () => {
    const blocked: SveltosTargetDetail = {
      ...spokeA,
      state: 'blocked',
      reason: 'Dependency base failed on this cluster',
      dependencies: 'Waiting for dependency base',
      dependencyBlockers: ['base'],
    }
    const html = render({
      targets: [blocked],
      selectedTarget: { ref: blocked.ref, membership: 'active', target: blocked },
      resolveDependencyLink: () => ({ href: '/gitops/base?target=sveltos/fleet/spoke-a' }),
    })
    expect(html).toContain('href="/gitops/base?target=sveltos/fleet/spoke-a"')
    expect(html).toMatch(/Dependency <a[^>]+>base<\/a> failed on this cluster/)
    expect(html).not.toContain('Waiting for dependency base')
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
      recordedState: 'blocked',
      reason: 'Waiting on profile prerequisite',
    }
    const html = render({
      targets: [spokeA],
      cleanup: [pinnedCleanup],
      cleanupTotal: 12,
      cleanupTruncated: true,
      selectedTarget: { ref: pinnedCleanup.ref, membership: 'cleanup', cleanup: pinnedCleanup },
      selected: 'sveltos/fleet/old-spoke',
    })
    expect(html).toContain('Cleanup · 12 records')
    expect(html).toContain('No longer matched')
    expect(html).toContain('Cleaning up')
    expect(html).toContain('Waiting on profile prerequisite')
    expect(html).toContain('List shortened (showing 1 of 12 cleanup records).')
    expect(html.match(/old-spoke/g)).toHaveLength(1)

    const removalProps = {
      targets: [spokeA],
      removalPreviews: [{ ...spokeA, ref: { ...spokeA.ref, name: 'rm-0' }, unmatched: true }],
      removalPreviewsTotal: 4,
      selectedTarget: {
        ref: { ...spokeA.ref, name: 'rm-0' },
        membership: 'removal_preview',
        removalPreview: { ...spokeA, ref: { ...spokeA.ref, name: 'rm-0' }, unmatched: true },
      },
      selected: 'sveltos/fleet/rm-0',
      renderTargetEvidence: target => <span data-evidence={target.ref.name} />,
    } satisfies Parameters<typeof render>[0]
    expect(render(removalProps)).toContain('List shortened (showing 1 of 4 removal previews).')
    const removalHtml = render({
      ...removalProps,
      removalPreviews: [...removalProps.removalPreviews, { ...spokeA, ref: { ...spokeA.ref, name: 'rm-1' }, unmatched: true }],
    })
    const removal = new DOMParser().parseFromString(removalHtml, 'text/html')
    const toggle = removal.querySelector('button[aria-label="Hide details for fleet/rm-0"]')
    expect(toggle?.getAttribute('aria-expanded')).toBe('true')
    expect(toggle?.closest('li')?.querySelector('[data-evidence="rm-0"]')).toBeTruthy()
    expect(removal.querySelector('button[aria-label="Show details for fleet/rm-1"]')?.getAttribute('aria-expanded')).toBe('false')
    expect([...removal.querySelectorAll('[data-evidence]')].map(el => el.getAttribute('data-evidence'))).toEqual(['rm-0'])
    expect(removalHtml).toContain('Removal previews · 4 clusters')
  })

  it('loads removal-preview evidence lazily per row rather than eagerly for every row in the section', async () => {
    const rm1: SveltosTargetDetail = { ...spokeA, ref: { ...spokeA.ref, name: 'rm-1' }, state: 'dry_run', unmatched: true }
    const rm2: SveltosTargetDetail = { ...spokeA, ref: { ...spokeA.ref, name: 'rm-2' }, state: 'dry_run', unmatched: true }
    const observedEvidence: Array<{ name: string; isOpen: boolean }> = []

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

  it('shows the Rollout delayed banner, waiting and updating badges, Drift badge, and lazy evidence only when opened', () => {
    const waitingTarget: SveltosTargetDetail = {
      ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-c' },
      state: 'waiting',
      rolloutPosition: 'waiting',
      reason: 'Waiting for a rollout slot: the update on spoke-b is failing',
      features: [],
    }
    const driftedTarget: SveltosTargetDetail = {
      ...spokeA,
      state: 'delivered',
      rolloutPosition: 'updating',
      hasDrift: true,
      driftReconciled: false,
    }
    const html = render({
      targets: [spokeB, waitingTarget, driftedTarget],
      selectedTarget: { ref: spokeB.ref, membership: 'active', target: spokeB },
      renderTargetEvidence: target => <span data-evidence={target.ref.name}>evidence:{target.ref.name}</span>,
    })
    expect(html).toContain('Waiting for rollout')
    expect(html).toContain('Rollout updating')
    expect(html).toContain('Drift')
    // Only deep-linked spoke-b starts expanded; the other rows mount evidence lazily on expand.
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

  it('focuses a deep-linked target when its pinned row arrives', async () => {
    const host = document.createElement('div')
    document.body.append(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    const root = createRoot(host)

    try {
      // The deep link points to a target outside the loaded page.
      await act(async () => {
        root.render(
          <SveltosTargetList
            paused={false}
            targets={[spokeB]}
            selected="sveltos/fleet/spoke-a"
            renderTarget={ref => <span>{ref.name}</span>}
          />,
        )
      })
      // The pinned answer arrives with the same selection.
      await act(async () => {
        root.render(
          <SveltosTargetList
            paused={false}
            targets={[spokeB, spokeA]}
            selected="sveltos/fleet/spoke-a"
            selectedTarget={{ ref: spokeA.ref, membership: 'active', target: spokeA }}
            renderTarget={ref => <span>{ref.name}</span>}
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
      state: 'dry_run',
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


    const unknownPolicy = { ...withdrawCleanup, stopMatchingBehavior: undefined }
    const unknownHtml = render({
      targets: [],
      cleanup: [unknownPolicy],
      selectedTarget: { ref: unknownPolicy.ref, membership: 'cleanup', cleanup: unknownPolicy },
    })
    expect(unknownHtml).not.toContain('Removing what this profile deployed')
    expect(unknownHtml).not.toContain('Leaving deployed objects in place')

    const dryRunHtml = render({
      targets: [],
      cleanup: [dryRunUnmatched],
      selectedTarget: { ref: dryRunUnmatched.ref, membership: 'cleanup', cleanup: dryRunUnmatched },
    })
    expect(dryRunHtml).toContain('Dry run')
    expect(dryRunHtml).not.toContain('Removing what this profile deployed')
    expect(dryRunHtml).not.toContain('Leaving deployed objects in place')
  })
})
