// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider, type InfiniteData } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import {
  SVELTOS_CLUSTER_GROUP,
  type SveltosCleanupRecord,
  type SveltosOverview,
  type SveltosProfileDetail,
  type SveltosProfileOverview,
  type SveltosTargetDetail,
} from '@skyhook-io/k8s-ui'
import {
  sveltosOverviewExpectedWriteKey,
  sveltosProfileExpectedWriteKey,
  useSveltosOverview,
  useSveltosProfileDetail,
  type SveltosExpectedProfileWrite,
} from './sveltos'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let root: Root
let host: HTMLDivElement
let client: QueryClient

beforeEach(() => {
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

  expect(latest?.data?.profiles?.map(p => p.name)).toEqual(['p-001', 'p-200', 'p-201'])
  expect(latest?.data?.registrations?.map(r => r.ref.name)).toEqual(['c-001-fresh', 'c-201'])
  expect(latest?.data?.truncated).toBe(false)
  expect(latest?.data?.registrationsTruncated).toBe(false)
  expect(regPage2Calls).toBe(2)
  expect(requests).toEqual([
    '/api/sveltos/overview',
    '/api/sveltos/overview?include=profiles&cursor=p-cur-2',
    '/api/sveltos/overview?include=registrations&registrationsCursor=r-cur-2',
    '/api/sveltos/overview?include=registrations&registrationsCursor=r-cur-2b',
  ])
})

it('collapses accumulated pages in TanStack Query cache on pageReset so invalidation refetches only 1 page', async () => {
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
        targets: { items: [makeTarget('c-1-reset')], total: 3, limit: 1, hasMore: true, nextCursor: 'cur-2-fresh', pageReset: true },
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

  await vi.waitFor(() => expect(latest?.data?.pages).toHaveLength(1))
  await act(async () => { await latest!.fetchNextPage() })
  await vi.waitFor(() => expect(latest?.data?.pages).toHaveLength(2))
  await act(async () => { await latest!.fetchNextPage() })

  await vi.waitFor(() => {
    const entries = client.getQueryCache().findAll({ queryKey: ['sveltos', 'profile'] })
    const cached = entries[0]?.state.data as InfiniteData<SveltosProfileDetail, string | undefined> | undefined
    expect(cached?.pages).toHaveLength(1)
    expect(cached?.pageParams).toEqual([undefined])
    expect(cached?.pages[0].targets?.items.map(t => t.ref.name)).toEqual(['c-1-reset'])
  })

  const beforeInvalidate = requests.length
  expect(beforeInvalidate).toBe(3)

  await act(async () => {
    await client.invalidateQueries({ queryKey: ['sveltos', 'profile'] })
  })

  await vi.waitFor(() => expect(requests.length).toBe(beforeInvalidate + 1))
  expect(requests[requests.length - 1]).toBe('/api/sveltos/profiles/clusterprofiles/_/baseline?limit=1')
})

it('stops paging after two consecutive pageReset responses until reloadPages is called', async () => {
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

  await vi.waitFor(() => expect(latest?.isSuccess).toBe(true))
  await act(async () => { await latest!.fetchNextPage() })
  await vi.waitFor(() => expect(latest?.pageReset).toBe(true))
  expect(latest?.pageResetPaused).toBe(false)
  expect(latest?.hasNextPage).toBe(true)

  await act(async () => { await latest!.fetchNextPage() })
  await vi.waitFor(() => expect(latest?.pageResetPaused).toBe(true))
  expect(latest?.hasNextPage).toBe(false)

  const countAtPause = requests.length
  expect(countAtPause).toBe(3)
  await act(async () => { await latest!.fetchNextPage() })
  expect(requests.length).toBe(countAtPause)

  await act(async () => { latest!.reloadPages() })
  await vi.waitFor(() => expect(requests.length).toBe(countAtPause + 1))
  await vi.waitFor(() => expect(latest?.pageResetPaused).toBe(false))
  expect(latest?.hasNextPage).toBe(true)
})

it('paginates cleanup and removalPreviews independently and handles section pageReset', async () => {
  const requests: string[] = []

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)

    if (url.searchParams.get('cleanupCursor') === 'clean-2') {
      return Response.json(makeProfileDetailPage({
        cleanup: [makeCleanup('old-2', 'u-clean-2')],
        cleanupTotal: 2,
      }))
    }
    if (url.searchParams.get('removalPreviewsCursor') === 'rem-2') {
      return Response.json(makeProfileDetailPage({
        removalPreviews: [makeTarget('rem-fresh')],
        removalPreviewsTotal: 1,
        removalPreviewsPageReset: true,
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

  await act(async () => { await latest!.loadMoreCleanup() })
  await vi.waitFor(() => expect(latest?.cleanupItems.map(c => c.ref.name)).toEqual(['old-1', 'old-2']))
  expect(latest?.cleanupHasMore).toBe(false)

  await act(async () => { await latest!.loadMoreRemovalPreviews() })
  await vi.waitFor(() => expect(latest?.removalPreviewItems.map(r => r.ref.name)).toEqual(['rem-fresh']))
  expect(latest?.removalPreviewsPageReset).toBe(true)
  expect(latest?.removalPreviewsHasMore).toBe(false)

  expect(requests).toEqual([
    '/api/sveltos/profiles/clusterprofiles/_/baseline',
    '/api/sveltos/profiles/clusterprofiles/_/baseline?cleanupCursor=clean-2',
    '/api/sveltos/profiles/clusterprofiles/_/baseline?removalPreviewsCursor=rem-2',
  ])
})

it('settles profile and overview expected writes via expectedSatisfied and guards concurrent newer mutations', async () => {
  const profileKey = sveltosProfileExpectedWriteKey('/api', 'clusterprofiles', '', 'baseline')
  const overviewKey = sveltosOverviewExpectedWriteKey('/api')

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

  // Case 1: expectedSatisfied with newer RV clears expectedKey and does not replay stale paused overlay.
  client.setQueryData(profileKey, write1)
  client.setQueryData(overviewKey, write1)

  let releaseConcurrentFetch: (() => void) | undefined
  let profileFetchCount = 0

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname === '/api/sveltos/overview') {
      expect(url.searchParams.get('expectedResourceVersion')).toBe('100')
      expect(url.searchParams.get('expectedUid')).toBe('uid-prof-1')
      return Response.json(makeOverview({
        expectedSatisfied: true,
        profiles: [
          makeOverviewProfile('baseline', {
            uid: 'uid-prof-1',
            resourceVersion: '101',
            paused: false,
            pauseState: 'active',
          }),
        ],
      }))
    }
    profileFetchCount++
    if (profileFetchCount === 1) {
      expect(url.searchParams.get('expectedResourceVersion')).toBe('100')
      return Response.json(makeProfileDetailPage({
        resourceVersion: '101',
        paused: false,
        pauseState: 'active',
        expectedSatisfied: true,
      }))
    }
    // Concurrent fetch: pause until write2 is recorded in the cache.
    await new Promise<void>(resolve => { releaseConcurrentFetch = resolve })
    return Response.json(makeProfileDetailPage({
      resourceVersion: '102',
      paused: true,
      pauseState: 'paused',
      expectedSatisfied: true,
    }))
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

  await vi.waitFor(() => expect(profResult?.isSuccess && ovResult?.isSuccess).toBe(true))
  expect(client.getQueryData(profileKey)).toBeUndefined()
  expect(client.getQueryData(overviewKey)).toBeUndefined()
  expect(profResult?.data?.pages[0].paused).toBe(false)
  expect(ovResult?.data?.profiles?.[0].paused).toBe(false)

  // Case 2: Concurrent newer mutation overwrites expectedKey while refetch for write1 is in flight.
  client.setQueryData(profileKey, write1)
  const refetchPromise = profResult!.refetch()
  await vi.waitFor(() => expect(releaseConcurrentFetch).toBeDefined())
  client.setQueryData(profileKey, write2)
  releaseConcurrentFetch!()
  await act(async () => { await refetchPromise })

  // Newer write2 must remain in cache and its active state must not be clobbered by write1's expectedSatisfied.
  await vi.waitFor(() => expect(profResult?.data?.pages[0].resourceVersion).toBe('105'))
  expect(client.getQueryData(profileKey)).toEqual(write2)
  expect(profResult?.data?.pages[0].paused).toBe(false)
})

it('publishes page 0 immediately, carries write hint across profile continuations, preserves authoritative paused row on reset, and clears truncated without partial', async () => {
  const overviewKey = sveltosOverviewExpectedWriteKey('/api')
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
  client.setQueryData(overviewKey, write1)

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
      return Response.json(makeOverview({
        partial: false,
        truncated: true,
        expectedSatisfied: true,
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
      await new Promise<void>(resolve => { releasePage2 = resolve })
      // Simulate pageReset carrying a stale unpaused copy of p-001 while p-002 is on next page.
      return Response.json(makeOverview({
        partial: false,
        truncated: true,
        expectedSatisfied: false,
        profiles: [
          makeOverviewProfile('p-001', { uid: 'uid-p-001', resourceVersion: '10' }),
        ],
        profilesPage: { total: 2, limit: 1, hasMore: true, nextCursor: 'cur-2b', pageReset: true },
      }))
    }

    if (cursor === 'cur-2b') {
      expect(url.searchParams.get('expectedProfile')).toBe('clusterprofiles/_/p-002')
      expect(url.searchParams.get('expectedResourceVersion')).toBe('20')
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

  // Page 0 must become usable immediately while page 2 is still blocked in background drain.
  await vi.waitFor(() => expect(latest?.isSuccess).toBe(true))
  await vi.waitFor(() => expect(releasePage2).toBeDefined())
  expect(latest?.data?.profiles?.map(p => p.name)).toEqual(['p-001'])
  expect(latest?.data?.truncated).toBe(true)
  expect(latest?.data?.partial).toBe(false)
  // Write hint must stay alive until profile drain settles.
  expect(client.getQueryData(overviewKey)).toEqual(write1)

  releasePage2()
  await vi.waitFor(() => expect(releaseResetPage2).toBeDefined())
  releaseResetPage2()

  // Once drained: both profiles present, paused state authoritative, truncated=false, partial=false, write hint cleared.
  await vi.waitFor(() => expect(latest?.data?.profiles?.length).toBe(2))
  expect(latest?.data?.profiles?.map(p => p.name)).toEqual(['p-001', 'p-002'])
  expect(latest?.data?.profiles?.[1].paused).toBe(true)
  expect(latest?.data?.truncated).toBe(false)
  expect(latest?.data?.partial).toBe(false)
  expect(client.getQueryData(overviewKey)).toBeUndefined()
  expect(requests).toHaveLength(3)
})
