// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import {
  SVELTOS_CLUSTER_GROUP,
  type SveltosOverview,
  type SveltosProfileDetail,
  type SveltosProfileOverview,
  type SveltosTargetDetail,
} from '@skyhook-io/k8s-ui'
import { resetConnectionBindingForTest } from './connectionBinding'
import {
  trimInfinitePages,
  useSveltosOverview,
  useSveltosProfileDetail,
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

function makeTarget(name: string): SveltosTargetDetail {
  return {
    ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name },
    state: 'delivered',
    features: [],
  }
}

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

it('paginates overview profiles explicitly without auto-draining and trims to page 0 on refetch', async () => {
  const requests: string[] = []
  let refetchCount = 0

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)
    const cursor = url.searchParams.get('cursor')

    if (!cursor) {
      refetchCount++
      return Response.json(makeOverview({
        profiles: [makeOverviewProfile(refetchCount === 1 ? 'p-001' : 'p-refreshed')],
        profilesPage: { total: 3, limit: 1, hasMore: true, nextCursor: 'p-cur-2' },
        truncated: true,
      }))
    }
    if (cursor === 'p-cur-2') {
      return Response.json(makeOverview({
        profiles: [makeOverviewProfile('p-002')],
        profilesPage: { total: 3, limit: 1, hasMore: true, nextCursor: 'p-cur-3' },
        truncated: true,
      }))
    }
    if (cursor === 'p-cur-3') {
      return Response.json(makeOverview({
        profiles: [makeOverviewProfile('p-003')],
        profilesPage: { total: 3, limit: 1, hasMore: false },
        truncated: false,
      }))
    }
    return Response.json({ error: `unexpected query ${url.search}` }, { status: 400 })
  }))

  let latest: ReturnType<typeof useSveltosOverview> | undefined
  function Harness() {
    latest = useSveltosOverview([], { include: 'profiles', refetchInterval: false })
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
  // Does not auto-drain past page 0.
  expect(requests).toEqual(['/api/sveltos/overview?include=profiles'])
  expect(latest?.data?.profiles?.map(p => p.name)).toEqual(['p-001'])
  expect(latest?.hasNextPage).toBe(true)

  await act(async () => { await latest!.fetchNextPage() })
  await vi.waitFor(() => expect(latest?.data?.profiles?.map(p => p.name)).toEqual(['p-001', 'p-002']))

  await act(async () => { await latest!.fetchNextPage() })
  await vi.waitFor(() => {
    expect(latest?.data?.profiles?.map(p => p.name)).toEqual(['p-001', 'p-002', 'p-003'])
    expect(latest?.hasNextPage).toBe(false)
  })

  const beforeRefetch = requests.length
  await act(async () => { await latest!.refetch() })
  await vi.waitFor(() => expect(latest?.data?.profiles?.map(p => p.name)).toEqual(['p-refreshed']))
  expect(requests.slice(beforeRefetch)).toEqual(['/api/sveltos/overview?include=profiles'])
})

it('paginates overview registrations with retryable loadMoreError while keeping loaded rows', async () => {
  const requests: string[] = []
  let failPage2 = true

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)
    const regCursor = url.searchParams.get('registrationsCursor')

    if (!regCursor) {
      return Response.json(makeOverview({
        registrations: [
          { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'c-1' }, registered: true },
        ],
        registrationsPage: { total: 2, limit: 1, hasMore: true, nextCursor: 'r-cur-2' },
        registrationsTruncated: true,
      }))
    }
    if (regCursor === 'r-cur-2' && failPage2) {
      failPage2 = false
      return Response.json({ error: 'forbidden continuation' }, { status: 403 })
    }
    return Response.json(makeOverview({
      registrations: [
        { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'c-2' }, registered: true },
      ],
      registrationsPage: { total: 2, limit: 1, hasMore: false },
      registrationsTruncated: false,
    }))
  }))

  let latest: ReturnType<typeof useSveltosOverview> | undefined
  function Harness() {
    latest = useSveltosOverview([], { include: 'registrations', refetchInterval: false })
    return null
  }

  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <Harness />
      </QueryClientProvider>,
    )
  })

  await vi.waitFor(() => expect(latest?.data?.registrations?.map(r => r.ref.name)).toEqual(['c-1']))

  await act(async () => { await latest!.fetchNextPage() })
  await vi.waitFor(() => expect(latest?.loadMoreError?.message).toContain('forbidden continuation'))
  expect(latest?.isError).toBe(false)
  expect(latest?.data?.registrations?.map(r => r.ref.name)).toEqual(['c-1'])

  await act(async () => { await latest!.fetchNextPage() })
  await vi.waitFor(() => expect(latest?.data?.registrations?.map(r => r.ref.name)).toEqual(['c-1', 'c-2']))
  expect(latest?.loadMoreError).toBeNull()
  expect(requests).toEqual([
    '/api/sveltos/overview?include=registrations',
    '/api/sveltos/overview?include=registrations&registrationsCursor=r-cur-2',
    '/api/sveltos/overview?include=registrations&registrationsCursor=r-cur-2',
  ])
})

it('replaces accumulated profile targets on pageReset, preserves loaded rows on loadMoreError, and refetches only page 0 after trimInfinitePages', async () => {
  const requests: string[] = []
  let failCur2Once = true
  let page0Calls = 0

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)
    const cursor = url.searchParams.get('cursor')

    if (!cursor) {
      page0Calls++
      return Response.json(makeProfileDetailPage({
        targets: {
          items: [makeTarget(page0Calls === 1 ? 'c-1' : 'c-1-refetched')],
          total: 3,
          limit: 1,
          hasMore: true,
          nextCursor: 'cur-2',
          pageReset: false,
        },
      }))
    }
    if (cursor === 'cur-2' && failCur2Once) {
      failCur2Once = false
      return Response.json({ error: 'forbidden target page' }, { status: 403 })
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
    return Response.json({ error: `unexpected query ${url.search}` }, { status: 400 })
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
  await vi.waitFor(() => expect(latest?.loadMoreError?.message).toContain('forbidden target page'))
  expect(latest?.isError).toBe(false)
  expect(latest?.targets.map(t => t.ref.name)).toEqual(['c-1'])

  await act(async () => { await latest!.fetchNextPage() })
  await vi.waitFor(() => expect(latest?.targets.map(t => t.ref.name)).toEqual(['c-1', 'c-2']))
  expect(latest?.loadMoreError).toBeNull()

  await act(async () => { await latest!.fetchNextPage() })
  await vi.waitFor(() => {
    expect(latest?.targets.map(t => t.ref.name)).toEqual(['c-1-reset'])
    expect(latest?.targetsTotal).toBe(2)
    expect(latest?.pageReset).toBe(true)
  })

  const beforeInvalidate = requests.length
  await act(async () => {
    trimInfinitePages(client, ['sveltos', 'profile'])
    await client.invalidateQueries({ queryKey: ['sveltos', 'profile'] })
  })

  await vi.waitFor(() => expect(requests.length).toBe(beforeInvalidate + 1))
  expect(requests[requests.length - 1]).toBe('/api/sveltos/profiles/clusterprofiles/_/baseline?limit=1')
  await vi.waitFor(() => expect(latest?.targets.map(t => t.ref.name)).toEqual(['c-1-refetched']))
})

it('issues one live refresh=1 read without expected* or workload-health after write, accepts any live returned object, and surfaces writeRefreshFailure until reloadPages', async () => {
  const requests: string[] = []
  let mode: 'initial' | 'newer-rv' | 'recreated' | 'fail' | 'reload' = 'initial'

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)

    if (mode === 'initial') {
      return Response.json(makeProfileDetailPage({
        uid: 'uid-prof-1',
        resourceVersion: '10',
        paused: false,
        pauseState: 'active',
      }))
    }
    if (mode === 'newer-rv') {
      expect(url.searchParams.get('refresh')).toBe('1')
      expect(url.searchParams.get('expectedUid')).toBeNull()
      expect(url.searchParams.get('expectedResourceVersion')).toBeNull()
      expect(url.searchParams.get('include')).toBeNull()
      return Response.json(makeProfileDetailPage({
        uid: 'uid-prof-1',
        resourceVersion: '12',
        paused: true,
        pauseAnnotationPresent: true,
        pauseState: 'paused',
      }))
    }
    if (mode === 'recreated') {
      expect(url.searchParams.get('refresh')).toBe('1')
      expect(url.searchParams.get('include')).toBeNull()
      return Response.json(makeProfileDetailPage({
        uid: 'uid-prof-new',
        resourceVersion: '1',
        paused: false,
        pauseAnnotationPresent: false,
        pauseState: 'active',
      }))
    }
    if (mode === 'fail') {
      return Response.json({ error: 'apiserver unreachable' }, { status: 503 })
    }
    return Response.json(makeProfileDetailPage({
      uid: 'uid-prof-new',
      resourceVersion: '2',
      paused: true,
      pauseAnnotationPresent: true,
      pauseState: 'paused',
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

  await vi.waitFor(() => expect(latest?.detail?.resourceVersion).toBe('10'))

  // Accepts a newer live RV without any client overlay or expected* params.
  mode = 'newer-rv'
  await act(async () => {
    await latest!.refreshAfterWrite({
      outcomeMessage: 'Pause requested on ClusterProfile baseline.',
    })
  })
  await vi.waitFor(() => expect(latest?.detail?.resourceVersion).toBe('12'))
  expect(latest?.detail?.paused).toBe(true)
  expect(latest?.writeRefreshFailure).toBeNull()

  // Accepts a recreated UID directly.
  mode = 'recreated'
  await act(async () => {
    await latest!.refreshAfterWrite({
      outcomeMessage: 'Resumed ClusterProfile baseline.',
    })
  })
  await vi.waitFor(() => expect(latest?.detail?.uid).toBe('uid-prof-new'))
  expect(latest?.detail?.paused).toBe(false)

  // Failed fresh read preserves existing detail and exposes writeRefreshFailure until reloadPages.
  mode = 'fail'
  await act(async () => {
    await latest!.refreshAfterWrite({
      outcomeMessage: 'Pause requested on ClusterProfile baseline.',
    })
  })
  await vi.waitFor(() => expect(latest?.writeRefreshFailure).toEqual({
    outcomeMessage: 'Pause requested on ClusterProfile baseline.',
    errorMessage: 'apiserver unreachable',
  }))
  expect(latest?.detail?.uid).toBe('uid-prof-new')

  mode = 'reload'
  await act(async () => { await latest!.reloadPages() })
  await vi.waitFor(() => expect(latest?.detail?.resourceVersion).toBe('2'))
  expect(latest?.writeRefreshFailure).toBeNull()
})

it('paginates removal previews on demand via removalPreviewsCursor with retryable error and clears extra pages on reloadPages', async () => {
  const requests: string[] = []
  let failRmCur2Once = true

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request) => {
    const url = new URL(String(input), 'http://radar.example')
    requests.push(url.pathname + url.search)
    const rmCursor = url.searchParams.get('removalPreviewsCursor')

    if (!rmCursor) {
      return Response.json(makeProfileDetailPage({
        syncMode: 'DryRun',
        removalPreviews: [{ ...makeTarget('rm-1'), state: 'dry-run', unmatched: true }],
        removalPreviewsTotal: 3,
        removalPreviewsTruncated: true,
        removalPreviewsCursor: 'rm-cur-2',
      }))
    }
    if (rmCursor === 'rm-cur-2' && failRmCur2Once) {
      failRmCur2Once = false
      return Response.json({ error: 'forbidden removal page' }, { status: 403 })
    }
    if (rmCursor === 'rm-cur-2') {
      return Response.json(makeProfileDetailPage({
        syncMode: 'DryRun',
        removalPreviews: [{ ...makeTarget('rm-2'), state: 'dry-run', unmatched: true }],
        removalPreviewsTotal: 3,
        removalPreviewsTruncated: true,
        removalPreviewsCursor: 'rm-cur-3',
      }))
    }
    if (rmCursor === 'rm-cur-3') {
      return Response.json(makeProfileDetailPage({
        syncMode: 'DryRun',
        removalPreviews: [{ ...makeTarget('rm-3'), state: 'dry-run', unmatched: true }],
        removalPreviewsTotal: 3,
        removalPreviewsTruncated: false,
      }))
    }
    return Response.json({ error: `unexpected query ${url.search}` }, { status: 400 })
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

  await vi.waitFor(() => expect(latest?.removalPreviews.map(r => r.ref.name)).toEqual(['rm-1']))
  expect(latest?.hasMoreRemovalPreviews).toBe(true)
  expect(requests).toEqual(['/api/sveltos/profiles/clusterprofiles/_/baseline'])

  // First Load more fails -> preserves page-0 removal previews and surfaces retryable error.
  await act(async () => { await latest!.fetchMoreRemovalPreviews() })
  await vi.waitFor(() => expect(latest?.removalPreviewsLoadMoreError?.message).toContain('forbidden removal page'))
  expect(latest?.removalPreviews.map(r => r.ref.name)).toEqual(['rm-1'])

  // Retry succeeds -> appends page 2.
  await act(async () => { await latest!.fetchMoreRemovalPreviews() })
  await vi.waitFor(() => expect(latest?.removalPreviews.map(r => r.ref.name)).toEqual(['rm-1', 'rm-2']))
  expect(latest?.removalPreviewsLoadMoreError).toBeNull()
  expect(latest?.hasMoreRemovalPreviews).toBe(true)

  // Second Load more appends page 3 and finishes.
  await act(async () => { await latest!.fetchMoreRemovalPreviews() })
  await vi.waitFor(() => expect(latest?.removalPreviews.map(r => r.ref.name)).toEqual(['rm-1', 'rm-2', 'rm-3']))
  expect(latest?.hasMoreRemovalPreviews).toBe(false)
  expect(latest?.removalPreviewsTruncated).toBe(false)

  // Reloading profile pages clears continuation removal pages back to page 0.
  await act(async () => { await latest!.reloadPages() })
  await vi.waitFor(() => expect(latest?.removalPreviews.map(r => r.ref.name)).toEqual(['rm-1']))
  expect(latest?.hasMoreRemovalPreviews).toBe(true)
})

it('cancels an in-flight pre-write detail read before installing refresh=1 readback and settles the board row via shared live readback', async () => {
  let resolveSlowNormalRead!: (res: Response) => void
  let normalReadCount = 0
  let failBoardReadback = false

  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request, init?: RequestInit) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.pathname === '/api/sveltos/overview') {
      return Response.json(makeOverview({ profiles: [makeOverviewProfile('baseline', { uid: 'uid-prof-1', resourceVersion: '10' })] }))
    }
    if (url.pathname === '/api/sveltos/profiles/clusterprofiles/_/baseline') {
      if (url.searchParams.get('refresh') === '1') {
        if (failBoardReadback) {
          return Response.json({ error: 'apiserver unreachable' }, { status: 503 })
        }
        return Response.json(makeProfileDetailPage({
          resourceVersion: '11',
          paused: true,
          pauseAnnotationPresent: true,
          pauseState: 'pause-requested',
        }))
      }
      normalReadCount++
      if (normalReadCount === 1) {
        return Response.json(makeProfileDetailPage({
          resourceVersion: '10',
          paused: false,
          pauseAnnotationPresent: false,
          pauseState: 'active',
        }))
      }
      return new Promise<Response>((resolve, reject) => {
        resolveSlowNormalRead = resolve
        init?.signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')))
      })
    }
    return Response.json({})
  }))

  let latestDetail: ReturnType<typeof useSveltosProfileDetail> | undefined
  let latestOverview: ReturnType<typeof useSveltosOverview> | undefined
  function Harness() {
    latestDetail = useSveltosProfileDetail('clusterprofiles', '', 'baseline', {}, { refetchInterval: false })
    latestOverview = useSveltosOverview([], { refetchInterval: false })
    return null
  }

  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <Harness />
      </QueryClientProvider>,
    )
  })

  await vi.waitFor(() => {
    expect(latestDetail?.detail?.resourceVersion).toBe('10')
    expect(latestOverview?.data?.profiles?.[0]?.resourceVersion).toBe('10')
  })

  // Start a slow normal detail refetch that captured pre-write RV 10.
  const slowRefetch = latestDetail!.refetch()
  await vi.waitFor(() => expect(normalReadCount).toBe(2))

  // Live refresh=1 readback cancels the in-flight read and installs RV 11 on both detail and overview.
  await act(async () => {
    await latestDetail!.refreshAfterWrite({ outcomeMessage: 'Pause requested on ClusterProfile baseline.' })
  })
  // Even if the slow response tries to resolve late, it cannot overwrite RV 11.
  resolveSlowNormalRead(Response.json(makeProfileDetailPage({
    resourceVersion: '10',
    paused: false,
    pauseAnnotationPresent: false,
    pauseState: 'active',
  })))
  await slowRefetch.catch(() => {})

  expect(latestDetail?.detail?.resourceVersion).toBe('11')
  expect(latestDetail?.detail?.pauseAnnotationPresent).toBe(true)
  expect(latestOverview?.data?.profiles?.[0]?.resourceVersion).toBe('11')
  expect(latestOverview?.data?.profiles?.[0]?.pauseAnnotationPresent).toBe(true)

  // Board-initiated live readback failure keeps the accepted outcome visible until reload.
  failBoardReadback = true
  await act(async () => {
    await latestOverview!.refreshProfileAfterWrite({
      kind: 'clusterprofiles',
      namespace: '',
      name: 'baseline',
      outcomeMessage: 'Resume requested on ClusterProfile baseline.',
    })
  })
  await vi.waitFor(() => expect(latestOverview?.writeRefreshFailure).toEqual({
    outcomeMessage: 'Resume requested on ClusterProfile baseline.',
    errorMessage: 'apiserver unreachable',
  }))
})

it('settles only the current profile overview after pause while the first Clusters read completes', async () => {
  const row = makeOverviewProfile('baseline', { uid: 'uid-prof-1', resourceVersion: '10' })
  const replaced = makeOverviewProfile('baseline', { uid: 'uid-replacement', resourceVersion: '20' })
  const overview = { pages: [makeOverview({ profiles: [row, replaced] })], pageParams: [undefined] }
  const otherScope = ['sveltos', 'overview', '/api', 'team-b', 'profiles']
  const otherConnection = ['sveltos', 'overview', '/api', 'team-a', 'profiles', 'old-connection']
  client.setQueryData(otherScope, overview)
  client.setQueryData(otherConnection, overview)

  let finishRegistrations!: (response: Response) => void
  let finishReadback!: (response: Response) => void
  vi.stubGlobal('fetch', vi.fn(async (input: string | URL | Request, init?: RequestInit) => {
    const url = new URL(String(input), 'http://radar.example')
    if (url.searchParams.get('include') === 'registrations') {
      return new Promise<Response>((resolve, reject) => {
        finishRegistrations = resolve
        init?.signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')))
      })
    }
    if (url.searchParams.get('refresh') === '1') {
      return new Promise<Response>(resolve => { finishReadback = resolve })
    }
    return Response.json(makeOverview({ profiles: [row, replaced] }))
  }))

  let profiles!: ReturnType<typeof useSveltosOverview>
  let registrations!: ReturnType<typeof useSveltosOverview>
  function Harness({ clusters }: { clusters: boolean }) {
    profiles = useSveltosOverview(['team-a'], { enabled: !clusters, refetchInterval: false })
    registrations = useSveltosOverview(['team-a'], { enabled: clusters, include: 'registrations', refetchInterval: false })
    return null
  }
  const render = (clusters: boolean) => act(async () => {
    root.render(<QueryClientProvider client={client}><Harness clusters={clusters} /></QueryClientProvider>)
  })
  await render(false)
  await vi.waitFor(() => expect(profiles.data?.profiles?.[0]).toEqual(row))
  let readback!: Promise<void>
  await act(async () => {
    readback = profiles.refreshProfileAfterWrite({
      kind: 'clusterprofiles', namespace: '', name: 'baseline', outcomeMessage: 'Pause requested.',
    })
  })
  await vi.waitFor(() => expect(finishReadback).toBeDefined())
  await render(true)
  await vi.waitFor(() => expect(finishRegistrations).toBeDefined())

  await act(async () => {
    finishReadback(Response.json(makeProfileDetailPage({
      resourceVersion: '11', paused: true, pauseAnnotationPresent: true, pauseState: 'pause-requested',
      source: { label: 'A different detail source' },
      delivery: { ...row.delivery, breakdown: 'Different detail delivery' },
    })))
    await readback
  })
  expect(client.getQueryData(['sveltos', 'overview', '/api', 'team-a', 'profiles'])).toEqual({
    ...overview,
    pages: [makeOverview({ profiles: [
      { ...row, resourceVersion: '11', paused: true, pauseAnnotationPresent: true, pauseState: 'pause-requested' },
      replaced,
    ] })],
  })
  for (const key of [otherScope, otherConnection]) {
    expect(client.getQueryData(key)).toEqual(overview)
    expect(client.getQueryState(key)?.isInvalidated).toBe(false)
  }

  const registration = { ref: { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke' } }
  await act(async () => { finishRegistrations(Response.json(makeOverview({ registrations: [registration] }))) })
  await vi.waitFor(() => expect(registrations.data?.registrations).toEqual([registration]))
})
