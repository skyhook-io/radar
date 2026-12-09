// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import {
  SVELTOS_CLUSTER_GROUP,
  type ResourceCoverage,
  type SveltosCleanupRecord,
  type SveltosOverview,
  type SveltosProfileDetail,
  type SveltosProfileOverview,
  type SveltosTargetDetail,
} from '@skyhook-io/k8s-ui'
import { observeConnectionStatus, resetConnectionBindingForTest } from './connectionBinding'
import {
  getSveltosPendingWrites,
  recordSveltosPendingWrite,
  useSveltosOverview,
  useSveltosProfileDetail,
  type SveltosExpectedProfileWrite,
} from './sveltos'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let root: Root
let host: HTMLDivElement
let client: QueryClient

beforeEach(() => {
  resetConnectionBindingForTest()
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { sveltos: true } })
  client.setQueryData(['version-check', '/api'], { currentVersion: 'dev' })
  host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
})

afterEach(async () => {
  await act(async () => root.unmount())
  host.remove()
  client.clear()
  resetConnectionBindingForTest()
  vi.unstubAllGlobals()
})

function makeProfileDetailPage(overrides: Partial<SveltosProfileDetail> = {}): SveltosProfileDetail {
  return {
    ...makeOverviewProfile('baseline', { uid: 'uid-prof-1', resourceVersion: '10' }),
    context: 'mgmt',
    specSummary: { stopMatchingBehavior: 'WithdrawPolicies' },
    cleanup: [],
    targets: {
      items: [],
      total: 0,
      limit: 50,
      hasMore: false,
      pageReset: false,
    },
    coverage: {},
    ...overrides,
  }
}

function makeTarget(name: string): SveltosTargetDetail {
  return {
    ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name },
    state: 'delivered',
    features: [],
  }
}

function makeOverviewProfile(
  name: string,
  overrides: Partial<SveltosProfileOverview> = {},
): SveltosProfileOverview {
  return {
    kind: 'ClusterProfile',
    namespace: '',
    name,
    uid: `uid-${name}`,
    syncMode: 'Continuous',
    paused: false,
    pauseAnnotationPresent: false,
    pauseState: 'active',
    source: { label: 'Helm' },
    delivery: {
      scope: 'all',
      bucket: 'delivered',
      state: 'delivered',
      urgency: 'ok',
      badgeLabel: 'Delivered',
      badgeSeverity: 'success',
      breakdown: '1/1 delivered',
      certainty: 'exact',
      coverageStatus: 'complete',
      counts: { total: 1, delivered: 1 },
    },
    ...overrides,
  }
}

function makeOverview(overrides: Partial<SveltosOverview> = {}): SveltosOverview {
  return {
    context: 'mgmt',
    installed: true,
    counts: { clusterProfiles: 0, profiles: 0, registrations: 0, attentionProfiles: 0 },
    coverage: {},
    ...overrides,
  }
}

function makeCleanup(name: string, uid: string): SveltosCleanupRecord {
  return {
    ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name },
    summaryRef: { namespace: 'fleet', name: `sum-${name}`, uid },
    state: 'cleanup',
    unmatched: true,
    cleaning: true,
  }
}

function makeCoverage(status: 'complete' | 'partial', gapCode?: string): ResourceCoverage {
  return {
    status,
    scope: { type: 'cluster' },
    read: { type: 'cluster' },
    gaps: gapCode ? [{ code: gapCode }] : [],
  }
}

it('drains both profiles and registrations pages past page 1 and retries once on registration pageReset', async () => {
  const requests: string[] = []
  let regPage2Calls = 0

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)

    if (url.pathname !== '/api/sveltos/overview') {
      return Response.json({ error: 'unexpected' }, { status: 404 })
    }

    const cursor = url.searchParams.get('cursor')
    const regCursor = url.searchParams.get('registrationsCursor')
    const inc = url.searchParams.get('include')

    if (!cursor && !regCursor) {
      return Response.json(makeOverview({
        profiles: [makeOverviewProfile('p-001'), makeOverviewProfile('p-200')],
        profilesPage: { total: 201, limit: 200, hasMore: true, nextCursor: 'p-cur-2', pageReset: false },
        registrations: [
          {
            ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'c-001' },
            registered: true,
          },
        ],
        registrationsPage: { total: 201, limit: 200, hasMore: true, nextCursor: 'r-cur-2', pageReset: false },
        truncated: true,
        registrationsTruncated: true,
      }))
    }

    if (cursor === 'p-cur-2' && inc === 'profiles') {
      return Response.json(makeOverview({
        profiles: [makeOverviewProfile('p-201')],
        profilesPage: { total: 201, limit: 200, hasMore: false, pageReset: false },
      }))
    }

    if (regCursor === 'r-cur-2' && inc === 'registrations') {
      regPage2Calls++
      return Response.json(makeOverview({
        registrations: [
          {
            ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'c-001-fresh' },
            registered: true,
          },
        ],
        registrationsPage: { total: 201, limit: 200, hasMore: true, nextCursor: 'r-cur-2b', pageReset: true },
      }))
    }

    if (regCursor === 'r-cur-2b' && inc === 'registrations') {
      regPage2Calls++
      return Response.json(makeOverview({
        registrations: [
          {
            ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'c-201' },
            registered: true,
          },
        ],
        registrationsPage: { total: 201, limit: 200, hasMore: false, pageReset: false },
      }))
    }

    return Response.json({ error: `unexpected query ${url.search}` }, { status: 400 })
  }))

  let latest: ReturnType<typeof useSveltosOverview> | undefined
  function Harness() {
    latest = useSveltosOverview([], { refetchInterval: false })
    return null
  }

  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <Harness />
      </QueryClientProvider>,
    )
  })

  await vi.waitFor(() => expect(latest?.isSuccess).toBe(true))
  await vi.waitFor(() => expect(latest?.data?.truncated).toBe(false))

  expect(latest?.data?.profiles?.map(p => p.name)).toEqual(['p-001', 'p-200', 'p-201'])
  expect(latest?.data?.registrations?.map(r => r.ref.name)).toEqual(['c-001-fresh', 'c-201'])
  expect(latest?.data?.registrationsTruncated).toBe(false)
  expect(regPage2Calls).toBe(2)
  expect(requests).toEqual([
    '/api/sveltos/overview',
    '/api/sveltos/overview?include=profiles&cursor=p-cur-2',
    '/api/sveltos/overview?include=registrations&registrationsCursor=r-cur-2',
    '/api/sveltos/overview?include=registrations&registrationsCursor=r-cur-2b',
  ])
})

it('keeps overview sections independent with destinations and replaces counts, coverage and partial on reset (never ORing partial)', async () => {
  const requests: string[] = []

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)

    const cursor = url.searchParams.get('cursor')
    const regCursor = url.searchParams.get('registrationsCursor')
    const inc = url.searchParams.get('include')

    if (!cursor && !regCursor) {
      return Response.json(makeOverview({
        partial: true,
        counts: { clusterProfiles: 1, profiles: 1, registrations: 2, attentionProfiles: 1 },
        profiles: [makeOverviewProfile('p-stale')],
        profilesPage: { total: 2, limit: 1, hasMore: true, nextCursor: 'p-cur-2', pageReset: false },
        registrations: [
          { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'c-stale' }, registered: true },
        ],
        registrationsPage: { total: 2, limit: 1, hasMore: true, nextCursor: 'r-cur-2', pageReset: false },
        truncated: true,
        registrationsTruncated: true,
        coverage: {
          clusterprofiles: makeCoverage('partial', 'user_permission_check_failed'),
          sveltosclusters: makeCoverage('partial', 'kind_sync_pending'),
        },
      }))
    }

    if (cursor === 'p-cur-2' && inc === 'profiles') {
      return Response.json(makeOverview({
        partial: false,
        counts: { clusterProfiles: 3, profiles: 0, registrations: 0, attentionProfiles: 0 },
        profiles: [makeOverviewProfile('p-fresh-1'), makeOverviewProfile('p-fresh-2')],
        profilesPage: { total: 2, limit: 2, hasMore: false, pageReset: true },
        coverage: {
          clusterprofiles: makeCoverage('complete'),
          profiles: makeCoverage('complete'),
          clustersummaries: makeCoverage('complete'),
        },
      }))
    }

    if (regCursor === 'r-cur-2' && inc === 'registrations,destinations') {
      return Response.json(makeOverview({
        partial: false,
        counts: { clusterProfiles: 0, profiles: 0, registrations: 5, attentionProfiles: 0 },
        registrations: [
          { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'c-fresh' }, registered: true },
        ],
        registrationsPage: { total: 1, limit: 1, hasMore: false, pageReset: true },
        coverage: {
          sveltosclusters: makeCoverage('complete'),
          sveltosclusters_destinations: makeCoverage('complete'),
        },
      }))
    }

    return Response.json({ error: `unexpected query ${url.search}` }, { status: 400 })
  }))

  let latest: ReturnType<typeof useSveltosOverview> | undefined
  function Harness() {
    latest = useSveltosOverview([], {
      include: 'profiles,registrations,destinations',
      refetchInterval: false,
    })
    return null
  }

  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <Harness />
      </QueryClientProvider>,
    )
  })

  await vi.waitFor(() => expect(latest?.data?.truncated).toBe(false))

  expect(latest?.data?.profiles?.map(p => p.name)).toEqual(['p-fresh-1', 'p-fresh-2'])
  expect(latest?.data?.registrations?.map(r => r.ref.name)).toEqual(['c-fresh'])
  expect(latest?.data?.counts).toEqual({
    clusterProfiles: 3,
    profiles: 0,
    registrations: 5,
    attentionProfiles: 0,
  })
  expect(latest?.data?.partial).toBe(false)
  expect(latest?.data?.coverage.clusterprofiles?.status).toBe('complete')
  expect(latest?.data?.coverage.sveltosclusters?.status).toBe('complete')
  expect(latest?.data?.coverage.sveltosclusters_destinations?.status).toBe('complete')
  expect(requests).toEqual([
    '/api/sveltos/overview?include=profiles%2Cregistrations%2Cdestinations',
    '/api/sveltos/overview?include=profiles&cursor=p-cur-2',
    '/api/sveltos/overview?include=registrations%2Cdestinations&registrationsCursor=r-cur-2',
  ])
})

it('replaces accumulated targets on pageReset and refetches only 1 page on invalidation', async () => {
  const requests: string[] = []
  let callIndex = 0

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)
    const cursor = url.searchParams.get('cursor')
    callIndex++

    if (!cursor && callIndex === 1) {
      return Response.json(makeProfileDetailPage({
        targets: { items: [makeTarget('c-1')], total: 3, limit: 1, hasMore: true, nextCursor: 'cur-2', pageReset: false },
      }))
    }
    if (cursor === 'cur-2') {
      return Response.json(makeProfileDetailPage({
        targets: { items: [makeTarget('c-2')], total: 3, limit: 1, hasMore: true, nextCursor: 'cur-3', pageReset: false },
      }))
    }
    if (cursor === 'cur-3') {
      return Response.json(makeProfileDetailPage({
        targets: { items: [makeTarget('c-1-reset')], total: 2, limit: 1, hasMore: true, nextCursor: 'cur-2-fresh', pageReset: true },
      }))
    }
    return Response.json(makeProfileDetailPage({
      targets: { items: [makeTarget('c-1-refetched')], total: 3, limit: 1, hasMore: true, nextCursor: 'cur-2-refetched', pageReset: false },
    }))
  }))

  let latest: ReturnType<typeof useSveltosProfileDetail> | undefined
  function Harness() {
    latest = useSveltosProfileDetail('clusterprofiles', '', 'baseline', { limit: 1 }, { refetchInterval: false })
    return null
  }

  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <Harness />
      </QueryClientProvider>,
    )
  })

  await vi.waitFor(() => expect(latest?.targets.map(t => t.ref.name)).toEqual(['c-1']))
  await act(async () => { await latest!.fetchNextPage() })
  await vi.waitFor(() => expect(latest?.targets.map(t => t.ref.name)).toEqual(['c-1', 'c-2']))
  await act(async () => { await latest!.fetchNextPage() })

  await vi.waitFor(() => {
    expect(latest?.targets.map(t => t.ref.name)).toEqual(['c-1-reset'])
    expect(latest?.targetsTotal).toBe(2)
    expect(latest?.pageReset).toBe(true)
  })

  const beforeInvalidate = requests.length
  expect(beforeInvalidate).toBe(3)

  await act(async () => {
    await client.invalidateQueries({ queryKey: ['sveltos', 'profile'] })
  })

  await vi.waitFor(() => expect(requests.length).toBe(beforeInvalidate + 1))
  expect(requests[requests.length - 1]).toBe('/api/sveltos/profiles/clusterprofiles/_/baseline?limit=1')
  await vi.waitFor(() => expect(latest?.targets.map(t => t.ref.name)).toEqual(['c-1-refetched']))
})

it('keeps active-target reset pause across page-zero polls until reloadPages or a scope change', async () => {
  const requests: string[] = []
  let seq = 0

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)
    seq++
    const cursor = url.searchParams.get('cursor')
    if (!cursor) {
      return Response.json(makeProfileDetailPage({
        targets: { items: [makeTarget(`c-init-${seq}`)], total: 2, limit: 1, hasMore: true, nextCursor: `cur-${seq}`, pageReset: false },
      }))
    }
    return Response.json(makeProfileDetailPage({
      targets: { items: [makeTarget(`c-reset-${seq}`)], total: 2, limit: 1, hasMore: true, nextCursor: `cur-${seq}`, pageReset: true },
    }))
  }))

  let latest: ReturnType<typeof useSveltosProfileDetail> | undefined
  function Harness({ q = '' }: { q?: string }) {
    latest = useSveltosProfileDetail('clusterprofiles', '', 'baseline', { limit: 1, q }, { refetchInterval: false })
    return null
  }

  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <Harness />
      </QueryClientProvider>,
    )
  })

  await vi.waitFor(() => expect(latest?.isSuccess).toBe(true))
  await act(async () => { await latest!.fetchNextPage() })
  await vi.waitFor(() => expect(latest?.pageReset).toBe(true))
  expect(latest?.pageResetPaused).toBe(false)
  expect(latest?.hasNextPage).toBe(true)

  await act(async () => { await latest!.fetchNextPage() })
  await vi.waitFor(() => expect(latest?.pageResetPaused).toBe(true))
  expect(latest?.hasNextPage).toBe(false)

  // A background poll/invalidation of page 0 must NOT clear the reset pause.
  await act(async () => {
    await client.invalidateQueries({ queryKey: ['sveltos', 'profile'] })
  })
  await vi.waitFor(() => expect(requests.length).toBe(4))
  expect(latest?.pageResetPaused).toBe(true)
  expect(latest?.hasNextPage).toBe(false)

  const countAtPause = requests.length
  await act(async () => { await latest!.fetchNextPage() })
  expect(requests.length).toBe(countAtPause)

  // Deliberate reloadPages clears the reset pause.
  await act(async () => { latest!.reloadPages() })
  await vi.waitFor(() => expect(requests.length).toBe(countAtPause + 1))
  await vi.waitFor(() => expect(latest?.pageResetPaused).toBe(false))
  await vi.waitFor(() => expect(latest?.hasNextPage).toBe(true))

  // Pause again, then verify a scope change (query filter) clears the reset pause.
  await act(async () => { await latest!.fetchNextPage() })
  await act(async () => { await latest!.fetchNextPage() })
  await vi.waitFor(() => expect(latest?.pageResetPaused).toBe(true))

  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <Harness q="edge" />
      </QueryClientProvider>,
    )
  })
  await vi.waitFor(() => expect(latest?.pageResetPaused).toBe(false))
  expect(latest?.hasNextPage).toBe(true)
})

it('paginates cleanup and removalPreviews independently, drops stale tails after draining, and discards mid-continuation responses on invalidation', async () => {
  let phase: 'initial' | 'drained-deleted' | 'drained-new-work' | 'recreated-uid' = 'initial'
  let releaseMidCleanup: (() => void) | undefined
  let releaseMidRemoval: (() => void) | undefined

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    const cleanupCursor = url.searchParams.get('cleanupCursor')
    const removalCursor = url.searchParams.get('removalPreviewsCursor')

    if (cleanupCursor === 'clean-2') {
      return Response.json(makeProfileDetailPage({
        cleanup: [makeCleanup('old-2', 'u-clean-2')],
        cleanupTotal: 2,
      }))
    }
    if (cleanupCursor === 'clean-new-2') {
      await new Promise<void>(resolve => { releaseMidCleanup = resolve })
      return Response.json(makeProfileDetailPage({
        cleanup: [makeCleanup('stale-mid-flight', 'u-stale-mid')],
        cleanupTotal: 2,
      }))
    }
    if (removalCursor === 'rem-2') {
      return Response.json(makeProfileDetailPage({
        removalPreviews: [makeTarget('rem-fresh')],
        removalPreviewsTotal: 1,
        removalPreviewsPageReset: true,
      }))
    }
    if (removalCursor === 'rem-new-2') {
      await new Promise<void>(resolve => { releaseMidRemoval = resolve })
      return Response.json(makeProfileDetailPage({
        removalPreviews: [makeTarget('rem-stale-mid-flight')],
        removalPreviewsTotal: 2,
      }))
    }

    if (phase === 'drained-deleted') {
      return Response.json(makeProfileDetailPage({
        cleanup: [],
        cleanupTotal: 0,
        removalPreviews: [],
        removalPreviewsTotal: 0,
      }))
    }
    if (phase === 'drained-new-work') {
      return Response.json(makeProfileDetailPage({
        cleanup: [makeCleanup('new-1', 'u-new-1')],
        cleanupTotal: 3,
        cleanupCursor: 'clean-new-2',
        removalPreviews: [makeTarget('rem-new-1')],
        removalPreviewsTotal: 3,
        removalPreviewsCursor: 'rem-new-2',
      }))
    }
    if (phase === 'recreated-uid') {
      return Response.json(makeProfileDetailPage({
        uid: 'uid-prof-recreated',
        cleanup: [makeCleanup('recreated-1', 'u-rec-1')],
        cleanupTotal: 1,
        removalPreviews: [makeTarget('rem-recreated-1')],
        removalPreviewsTotal: 1,
      }))
    }
    return Response.json(makeProfileDetailPage({
      cleanup: [makeCleanup('old-1', 'u-clean-1')],
      cleanupTotal: 2,
      cleanupCursor: 'clean-2',
      removalPreviews: [makeTarget('rem-1')],
      removalPreviewsTotal: 2,
      removalPreviewsCursor: 'rem-2',
    }))
  }))

  let latest: ReturnType<typeof useSveltosProfileDetail> | undefined
  function Harness() {
    latest = useSveltosProfileDetail('clusterprofiles', '', 'baseline', {}, { refetchInterval: false })
    return null
  }

  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <Harness />
      </QueryClientProvider>,
    )
  })

  await vi.waitFor(() => expect(latest?.cleanupHasMore).toBe(true))
  expect(latest?.removalPreviewsHasMore).toBe(true)

  // Drain cleanup and reset removal previews.
  await act(async () => { await latest!.loadMoreCleanup() })
  await vi.waitFor(() => expect(latest?.cleanupItems.map(c => c.ref.name)).toEqual(['old-1', 'old-2']))
  expect(latest?.cleanupHasMore).toBe(false)

  await act(async () => { await latest!.loadMoreRemovalPreviews() })
  await vi.waitFor(() => expect(latest?.removalPreviewItems.map(r => r.ref.name)).toEqual(['rem-fresh']))
  expect(latest?.removalPreviewsTotal).toBe(1)
  expect(latest?.removalPreviewsPageReset).toBe(true)
  expect(latest?.removalPreviewsHasMore).toBe(false)

  // 1. Invalidation AFTER draining: summaries deleted -> old tails vanish and totals match page 0.
  phase = 'drained-deleted'
  await act(async () => {
    await client.invalidateQueries({ queryKey: ['sveltos', 'profile'] })
  })
  await vi.waitFor(() => {
    expect(latest?.cleanupItems).toEqual([])
    expect(latest?.cleanupTotal).toBe(0)
    expect(latest?.removalPreviewItems).toEqual([])
    expect(latest?.removalPreviewsTotal).toBe(0)
  })

  // 2. New work arrives with new cursors -> old terminal drained state does not mask them.
  phase = 'drained-new-work'
  await act(async () => {
    await client.invalidateQueries({ queryKey: ['sveltos', 'profile'] })
  })
  await vi.waitFor(() => {
    expect(latest?.cleanupItems.map(c => c.ref.name)).toEqual(['new-1'])
    expect(latest?.cleanupHasMore).toBe(true)
    expect(latest?.removalPreviewItems.map(r => r.ref.name)).toEqual(['rem-new-1'])
    expect(latest?.removalPreviewsHasMore).toBe(true)
  })

  // 3. Invalidation MID-CONTINUATION (profile recreated with new UID): in-flight continuations are dropped.
  const pendingCleanup = latest!.loadMoreCleanup()
  const pendingRemoval = latest!.loadMoreRemovalPreviews()
  await vi.waitFor(() => expect(releaseMidCleanup && releaseMidRemoval).toBeDefined())

  phase = 'recreated-uid'
  await act(async () => {
    await client.invalidateQueries({ queryKey: ['sveltos', 'profile'] })
  })
  await vi.waitFor(() => {
    expect(latest?.detail?.uid).toBe('uid-prof-recreated')
    expect(latest?.cleanupItems.map(c => c.ref.name)).toEqual(['recreated-1'])
    expect(latest?.removalPreviewItems.map(r => r.ref.name)).toEqual(['rem-recreated-1'])
  })

  // Release the obsolete in-flight continuations even if the transport didn't honor abort: they must be discarded.
  releaseMidCleanup!()
  releaseMidRemoval!()
  await act(async () => {
    await Promise.all([pendingCleanup, pendingRemoval])
  })

  expect(latest?.cleanupItems.map(c => c.ref.name)).toEqual(['recreated-1'])
  expect(latest?.cleanupTotal).toBe(1)
  expect(latest?.removalPreviewItems.map(r => r.ref.name)).toEqual(['rem-recreated-1'])
  expect(latest?.removalPreviewsTotal).toBe(1)
})

it('sends refresh=1 on expected-version reads and clears overrides only on matching UID+RV, recreation, or coded deletion', async () => {
  const write1: SveltosExpectedProfileWrite = {
    kind: 'clusterprofiles',
    namespace: '',
    name: 'baseline',
    uid: 'uid-prof-1',
    resourceVersion: '100',
    paused: true,
    pauseAnnotationPresent: true,
    pauseState: 'paused',
  }
  const write2: SveltosExpectedProfileWrite = {
    ...write1,
    resourceVersion: '105',
    paused: false,
    pauseAnnotationPresent: false,
    pauseState: 'active',
  }

  recordSveltosPendingWrite(client, '/api', undefined, write1)

  type ProfileResponseMode = 'mismatch-rv-even-satisfied' | 'exact-match' | 'concurrent' | 'recreated' | 'coded-404' | 'plain-404'
  let profileMode: ProfileResponseMode = 'mismatch-rv-even-satisfied'
  let releaseConcurrentFetch: (() => void) | undefined

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname === '/api/sveltos/overview') {
      expect(url.searchParams.get('expectedResourceVersion')).toBe('100')
      expect(url.searchParams.get('expectedUid')).toBe('uid-prof-1')
      expect(url.searchParams.get('refresh')).toBe('1')
      // Different RV even with expectedSatisfied: true must NOT clear the write override.
      return Response.json(makeOverview({
        expectedSatisfied: true,
        profiles: [
          makeOverviewProfile('baseline', {
            uid: 'uid-prof-1',
            resourceVersion: '101',
            paused: false,
            pauseAnnotationPresent: false,
            pauseState: 'active',
          }),
        ],
      }))
    }

    expect(url.searchParams.get('expectedResourceVersion')).toBe('100')
    expect(url.searchParams.get('expectedUid')).toBe('uid-prof-1')
    expect(url.searchParams.get('refresh')).toBe('1')

    if (profileMode === 'mismatch-rv-even-satisfied') {
      return Response.json(makeProfileDetailPage({
        uid: 'uid-prof-1',
        resourceVersion: '101',
        paused: false,
        pauseAnnotationPresent: false,
        pauseState: 'active',
        expectedSatisfied: true,
      }))
    }
    if (profileMode === 'exact-match') {
      return Response.json(makeProfileDetailPage({
        uid: 'uid-prof-1',
        resourceVersion: '100',
        paused: true,
        pauseAnnotationPresent: true,
        pauseState: 'paused',
        expectedSatisfied: true,
      }))
    }
    if (profileMode === 'concurrent') {
      await new Promise<void>(resolve => { releaseConcurrentFetch = resolve })
      return Response.json(makeProfileDetailPage({
        uid: 'uid-prof-1',
        resourceVersion: '100',
        paused: true,
        pauseAnnotationPresent: true,
        pauseState: 'paused',
        expectedSatisfied: true,
      }))
    }
    if (profileMode === 'recreated') {
      return Response.json(makeProfileDetailPage({
        uid: 'uid-prof-new',
        resourceVersion: '1',
        paused: false,
        pauseAnnotationPresent: false,
        pauseState: 'active',
      }))
    }
    if (profileMode === 'plain-404') {
      return Response.json({ error: 'route not found' }, { status: 404 })
    }
    return Response.json({ error: 'not found', error_code: 'object_not_found' }, { status: 404 })
  }))

  let profResult: ReturnType<typeof useSveltosProfileDetail> | undefined
  let ovResult: ReturnType<typeof useSveltosOverview> | undefined
  function Harness() {
    profResult = useSveltosProfileDetail('clusterprofiles', '', 'baseline', {}, { refetchInterval: false })
    ovResult = useSveltosOverview([], { refetchInterval: false })
    return null
  }

  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <Harness />
      </QueryClientProvider>,
    )
  })

  // Case 1: Different RV (even with expectedSatisfied: true) keeps authoritative write override alive.
  await vi.waitFor(() => expect(profResult?.isSuccess && ovResult?.isSuccess).toBe(true))
  expect(getSveltosPendingWrites(client, '/api', undefined)).toEqual([write1])
  expect(profResult?.detail?.paused).toBe(true)
  expect(profResult?.detail?.resourceVersion).toBe('100')
  expect(ovResult?.data?.profiles?.[0].paused).toBe(true)
  expect(ovResult?.data?.profiles?.[0].resourceVersion).toBe('100')

  // Case 2: Exact UID + RV clears pending write.
  profileMode = 'exact-match'
  await act(async () => { await profResult!.refetch() })
  expect(getSveltosPendingWrites(client, '/api', undefined)).toEqual([])

  // Case 3: Concurrent newer write2 while refetch for write1 is in flight must not be cleared by write1's exact match.
  recordSveltosPendingWrite(client, '/api', undefined, write1)
  profileMode = 'concurrent'
  const refetchPromise = profResult!.refetch()
  await vi.waitFor(() => expect(releaseConcurrentFetch).toBeDefined())
  recordSveltosPendingWrite(client, '/api', undefined, write2)
  releaseConcurrentFetch!()
  await act(async () => { await refetchPromise })

  await vi.waitFor(() => expect(profResult?.detail?.resourceVersion).toBe('105'))
  expect(getSveltosPendingWrites(client, '/api', undefined)).toEqual([write2])
  expect(profResult?.detail?.paused).toBe(false)

  // Case 4: Recreation (different UID) clears pending write and does NOT apply old pause fields.
  recordSveltosPendingWrite(client, '/api', undefined, write1)
  profileMode = 'recreated'
  await act(async () => { await profResult!.refetch() })
  expect(getSveltosPendingWrites(client, '/api', undefined)).toEqual([])
  await vi.waitFor(() => expect(profResult?.detail?.uid).toBe('uid-prof-new'))
  expect(profResult?.detail?.paused).toBe(false)

  // Case 5: Uncoded 404 keeps pending write; coded object_not_found 404 clears it.
  recordSveltosPendingWrite(client, '/api', undefined, write1)
  profileMode = 'plain-404'
  await act(async () => { await profResult!.refetch() })
  expect(getSveltosPendingWrites(client, '/api', undefined)).toEqual([write1])

  profileMode = 'coded-404'
  await act(async () => { await profResult!.refetch() })
  expect(getSveltosPendingWrites(client, '/api', undefined)).toEqual([])
})

it('retains two concurrent profile pauses and settles them in either order (A-then-B and B-then-A), scoped by connection and UID', async () => {
  observeConnectionStatus({ connectionId: 'conn-1' }, '/api')

  const writeA: SveltosExpectedProfileWrite = {
    kind: 'clusterprofiles',
    namespace: '',
    name: 'prof-a',
    uid: 'uid-a',
    resourceVersion: '11',
    paused: true,
    pauseAnnotationPresent: true,
    pauseState: 'paused',
  }
  const writeB: SveltosExpectedProfileWrite = {
    kind: 'clusterprofiles',
    namespace: '',
    name: 'prof-b',
    uid: 'uid-b',
    resourceVersion: '21',
    paused: true,
    pauseAnnotationPresent: true,
    pauseState: 'paused',
  }

  // Order 1: Pause A then B; B settles first, then A settles.
  recordSveltosPendingWrite(client, '/api', 'conn-1', writeA)
  recordSveltosPendingWrite(client, '/api', 'conn-1', writeB)
  expect(getSveltosPendingWrites(client, '/api', 'conn-1')).toEqual([writeA, writeB])

  let step = 0
  const requestedExpectedProfiles: (string | null)[] = []

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    requestedExpectedProfiles.push(url.searchParams.get('expectedProfile'))
    step++
    if (step === 1) {
      // Neither settled yet; both must remain paused via overlay.
      return Response.json(makeOverview({
        profiles: [
          makeOverviewProfile('prof-a', { uid: 'uid-a', resourceVersion: '10', paused: false, pauseAnnotationPresent: false, pauseState: 'active' }),
          makeOverviewProfile('prof-b', { uid: 'uid-b', resourceVersion: '20', paused: false, pauseAnnotationPresent: false, pauseState: 'active' }),
        ],
      }))
    }
    if (step === 2) {
      // B settles first while A is still lagging at RV 10.
      return Response.json(makeOverview({
        profiles: [
          makeOverviewProfile('prof-a', { uid: 'uid-a', resourceVersion: '10', paused: false, pauseAnnotationPresent: false, pauseState: 'active' }),
          makeOverviewProfile('prof-b', { uid: 'uid-b', resourceVersion: '21', paused: true, pauseAnnotationPresent: true, pauseState: 'paused' }),
        ],
      }))
    }
    // Step 3 (auto follow-up or next read): A settles at RV 11.
    return Response.json(makeOverview({
      profiles: [
        makeOverviewProfile('prof-a', { uid: 'uid-a', resourceVersion: '11', paused: true, pauseAnnotationPresent: true, pauseState: 'paused' }),
        makeOverviewProfile('prof-b', { uid: 'uid-b', resourceVersion: '21', paused: true, pauseAnnotationPresent: true, pauseState: 'paused' }),
      ],
    }))
  }))

  let latest: ReturnType<typeof useSveltosOverview> | undefined
  function Harness() {
    latest = useSveltosOverview([], { refetchInterval: false })
    return null
  }

  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <Harness />
      </QueryClientProvider>,
    )
  })

  await vi.waitFor(() => expect(latest?.isSuccess).toBe(true))
  // Both A and B stay paused and pending after step 1.
  expect(latest?.data?.profiles?.map(p => [p.name, p.paused, p.resourceVersion])).toEqual([
    ['prof-a', true, '11'],
    ['prof-b', true, '21'],
  ])
  expect(getSveltosPendingWrites(client, '/api', 'conn-1')).toEqual([writeA, writeB])

  // Step 2 settles B first, triggers follow-up Step 3 which settles A.
  await act(async () => { await latest!.refetch() })
  await vi.waitFor(() => expect(getSveltosPendingWrites(client, '/api', 'conn-1')).toEqual([]))
  expect(latest?.data?.profiles?.map(p => [p.name, p.paused, p.resourceVersion])).toEqual([
    ['prof-a', true, '11'],
    ['prof-b', true, '21'],
  ])

  // Order 2: Pause A then B; A settles first, B stays overlaid until its own authoritative read settles it.
  recordSveltosPendingWrite(client, '/api', 'conn-1', writeA)
  recordSveltosPendingWrite(client, '/api', 'conn-1', writeB)
  let order2Step = 0
  let releaseOrder2FollowUp: (() => void) | undefined

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    order2Step++
    if (order2Step === 1) {
      expect(url.searchParams.get('expectedProfile')).toBe('clusterprofiles/_/prof-a')
      expect(url.searchParams.get('refresh')).toBe('1')
      return Response.json(makeOverview({
        profiles: [
          makeOverviewProfile('prof-a', { uid: 'uid-a', resourceVersion: '11', paused: true, pauseAnnotationPresent: true, pauseState: 'paused' }),
          makeOverviewProfile('prof-b', { uid: 'uid-b', resourceVersion: '20', paused: false, pauseAnnotationPresent: false, pauseState: 'active' }),
        ],
      }))
    }
    expect(url.searchParams.get('expectedProfile')).toBe('clusterprofiles/_/prof-b')
    expect(url.searchParams.get('refresh')).toBe('1')
    await new Promise<void>(resolve => { releaseOrder2FollowUp = resolve })
    return Response.json(makeOverview({
      profiles: [
        makeOverviewProfile('prof-a', { uid: 'uid-a', resourceVersion: '11', paused: true, pauseAnnotationPresent: true, pauseState: 'paused' }),
        makeOverviewProfile('prof-b', { uid: 'uid-b', resourceVersion: '21', paused: true, pauseAnnotationPresent: true, pauseState: 'paused' }),
      ],
    }))
  }))

  await act(async () => { await latest!.refetch() })
  // After A settles, B is still pending and kept paused while its own read is in flight.
  await vi.waitFor(() => expect(releaseOrder2FollowUp).toBeDefined())
  expect(getSveltosPendingWrites(client, '/api', 'conn-1')).toEqual([writeB])
  expect(latest?.data?.profiles?.map(p => [p.name, p.paused, p.resourceVersion])).toEqual([
    ['prof-a', true, '11'],
    ['prof-b', true, '21'],
  ])

  releaseOrder2FollowUp!()
  await vi.waitFor(() => expect(getSveltosPendingWrites(client, '/api', 'conn-1')).toEqual([]))

  // Connection isolation: a pending write recorded on conn-1 is NOT applied on conn-2.
  recordSveltosPendingWrite(client, '/api', 'conn-1', writeA)
  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    expect(url.searchParams.get('expectedProfile')).toBeNull()
    return Response.json(makeOverview({
      profiles: [
        makeOverviewProfile('prof-a', { uid: 'uid-a', resourceVersion: '10', paused: false, pauseAnnotationPresent: false, pauseState: 'active' }),
      ],
    }))
  }))
  await act(async () => {
    observeConnectionStatus({ connectionId: 'conn-2' }, '/api')
  })
  await vi.waitFor(() => expect(latest?.data?.profiles?.[0].paused).toBe(false))
  expect(requestedExpectedProfiles[0]).toBe('clusterprofiles/_/prof-a')
})

it('publishes page 0 immediately, carries write hint across profile continuations, preserves authoritative paused row on reset, and clears truncated without partial', async () => {
  const write1: SveltosExpectedProfileWrite = {
    kind: 'clusterprofiles',
    namespace: '',
    name: 'p-002',
    uid: 'uid-p-002',
    resourceVersion: '20',
    paused: true,
    pauseAnnotationPresent: true,
    pauseState: 'paused',
  }
  recordSveltosPendingWrite(client, '/api', undefined, write1)

  let releasePage2!: () => void
  let releaseResetPage2!: () => void
  const requests: string[] = []
  let resetFired = false

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)
    const cursor = url.searchParams.get('cursor')

    if (!cursor) {
      expect(url.searchParams.get('expectedProfile')).toBe('clusterprofiles/_/p-002')
      expect(url.searchParams.get('expectedResourceVersion')).toBe('20')
      expect(url.searchParams.get('expectedUid')).toBe('uid-p-002')
      expect(url.searchParams.get('refresh')).toBe('1')
      return Response.json(makeOverview({
        partial: false,
        truncated: true,
        profiles: [
          makeOverviewProfile('p-001', { uid: 'uid-p-001', resourceVersion: '10' }),
        ],
        profilesPage: { total: 2, limit: 1, hasMore: true, nextCursor: 'cur-2', pageReset: false },
      }))
    }

    if (cursor === 'cur-2' && !resetFired) {
      resetFired = true
      expect(url.searchParams.get('expectedProfile')).toBe('clusterprofiles/_/p-002')
      expect(url.searchParams.get('expectedResourceVersion')).toBe('20')
      expect(url.searchParams.get('expectedUid')).toBe('uid-p-002')
      expect(url.searchParams.get('refresh')).toBe('1')
      await new Promise<void>(resolve => { releasePage2 = resolve })
      return Response.json(makeOverview({
        partial: false,
        truncated: true,
        profiles: [
          makeOverviewProfile('p-001', { uid: 'uid-p-001', resourceVersion: '10' }),
        ],
        profilesPage: { total: 2, limit: 1, hasMore: true, nextCursor: 'cur-2b', pageReset: true },
      }))
    }

    if (cursor === 'cur-2b') {
      expect(url.searchParams.get('expectedProfile')).toBe('clusterprofiles/_/p-002')
      expect(url.searchParams.get('expectedResourceVersion')).toBe('20')
      expect(url.searchParams.get('refresh')).toBe('1')
      await new Promise<void>(resolve => { releaseResetPage2 = resolve })
      return Response.json(makeOverview({
        partial: false,
        truncated: false,
        expectedSatisfied: true,
        profiles: [
          makeOverviewProfile('p-002', {
            uid: 'uid-p-002',
            resourceVersion: '20',
            paused: true,
            pauseAnnotationPresent: true,
            pauseState: 'paused',
          }),
        ],
        profilesPage: { total: 2, limit: 1, hasMore: false, pageReset: false },
      }))
    }

    return Response.json({ error: `unexpected query ${url.search}` }, { status: 400 })
  }))

  let latest: ReturnType<typeof useSveltosOverview> | undefined
  function Harness() {
    latest = useSveltosOverview([], { refetchInterval: false })
    return null
  }

  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <Harness />
      </QueryClientProvider>,
    )
  })

  await vi.waitFor(() => expect(latest?.isSuccess).toBe(true))
  await vi.waitFor(() => expect(releasePage2).toBeDefined())
  expect(latest?.data?.profiles?.map(p => p.name)).toEqual(['p-001'])
  expect(latest?.data?.truncated).toBe(true)
  expect(latest?.data?.partial).toBe(false)
  expect(getSveltosPendingWrites(client, '/api', undefined)).toEqual([write1])

  releasePage2()
  await vi.waitFor(() => expect(releaseResetPage2).toBeDefined())
  releaseResetPage2()

  await vi.waitFor(() => expect(latest?.data?.profiles?.length).toBe(2))
  expect(latest?.data?.profiles?.map(p => p.name)).toEqual(['p-001', 'p-002'])
  expect(latest?.data?.profiles?.[1].paused).toBe(true)
  expect(latest?.data?.truncated).toBe(false)
  expect(latest?.data?.partial).toBe(false)
  expect(getSveltosPendingWrites(client, '/api', undefined)).toEqual([])
  expect(requests).toHaveLength(3)
})
