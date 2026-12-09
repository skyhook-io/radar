import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { keepPreviousData, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'
import {
  SVELTOS_PAUSE_ANNOTATION,
  parseSveltosTargetParam,
  sveltosClusterApiPath,
  sveltosClusterKey,
  sveltosProfileApiPath,
  type ResourceCoverage,
  type SveltosCleanupRecord,
  type SveltosClusterDetail,
  type SveltosOverview,
  type SveltosOverviewCounts,
  type SveltosOverviewPage,
  type SveltosPauseState,
  type SveltosProfileDetail,
  type SveltosProfileOverview,
  type SveltosRegistrationOverview,
  type SveltosTargetDetail,
  type SveltosTargetState,
} from '@skyhook-io/k8s-ui'
import { ApiError, fetchJSON, isStillLoadingError, isUnretryableReadError, useRadarFeature } from './client'
import { getApiBase } from './config'
import { connectionHeaderValue, useCurrentConnectionId } from './connectionBinding'
import { isRadarFeatureUnsupported, shouldRetryRadarQuery } from './radarFeatures'

export interface SveltosExpectedProfileWrite {
  kind: 'clusterprofiles' | 'profiles'
  namespace: string
  name: string
  uid: string
  resourceVersion: string
  paused: boolean
  pauseAnnotationPresent: boolean
  pauseState: SveltosPauseState
  reconciliationLabel?: string
}

const MAX_PENDING_PROFILE_WRITES = 32
const MAX_OVERVIEW_DRAIN_PAGES = 10

function normalizeApiBase(apiBase: string): string {
  return apiBase.replace(/\/+$/, '')
}

function normalizeProfileKind(kind: string): 'clusterprofiles' | 'profiles' {
  const lower = kind.toLowerCase()
  return lower === 'clusterprofile' || lower === 'clusterprofiles' ? 'clusterprofiles' : 'profiles'
}

export function sveltosPendingWritesKey(apiBase: string, connectionId?: string) {
  return ['sveltos', 'pending-profile-writes', normalizeApiBase(apiBase), connectionId ?? ''] as const
}

function isSameExpectedWrite(
  a: SveltosExpectedProfileWrite | undefined,
  b: SveltosExpectedProfileWrite | undefined,
): boolean {
  if (!a || !b) return false
  return (
    a.kind === b.kind &&
    a.namespace === b.namespace &&
    a.name === b.name &&
    a.uid === b.uid &&
    a.resourceVersion === b.resourceVersion
  )
}

export function getSveltosPendingWrites(
  queryClient: QueryClient,
  apiBase: string,
  connectionId?: string,
): readonly SveltosExpectedProfileWrite[] {
  return queryClient.getQueryData<SveltosExpectedProfileWrite[]>(sveltosPendingWritesKey(apiBase, connectionId)) ?? []
}

export function recordSveltosPendingWrite(
  queryClient: QueryClient,
  apiBase: string,
  connectionId: string | undefined,
  written: SveltosExpectedProfileWrite,
): void {
  if (!written.uid || !written.resourceVersion) return
  const key = sveltosPendingWritesKey(apiBase, connectionId)
  queryClient.setQueryData<SveltosExpectedProfileWrite[]>(key, prev => {
    const existing = prev ?? []
    const filtered = existing.filter(
      entry =>
        entry.uid !== written.uid &&
        !(entry.kind === written.kind && entry.namespace === written.namespace && entry.name === written.name),
    )
    const next = [...filtered, written]
    return next.length > MAX_PENDING_PROFILE_WRITES
      ? next.slice(next.length - MAX_PENDING_PROFILE_WRITES)
      : next
  })
}

export function removeSveltosPendingWrite(
  queryClient: QueryClient,
  apiBase: string,
  connectionId: string | undefined,
  expected: SveltosExpectedProfileWrite,
): boolean {
  const key = sveltosPendingWritesKey(apiBase, connectionId)
  const existing = queryClient.getQueryData<SveltosExpectedProfileWrite[]>(key)
  if (!existing?.length) return false
  const next = existing.filter(entry => !isSameExpectedWrite(entry, expected))
  if (next.length === existing.length) return false
  if (next.length === 0) {
    queryClient.removeQueries({ queryKey: key, exact: true })
  } else {
    queryClient.setQueryData(key, next)
  }
  return true
}

export function findSveltosPendingWriteForProfile(
  queryClient: QueryClient,
  apiBase: string,
  connectionId: string | undefined,
  kind: string,
  namespace: string,
  name: string,
): SveltosExpectedProfileWrite | undefined {
  const normalizedKind = normalizeProfileKind(kind)
  const list = getSveltosPendingWrites(queryClient, apiBase, connectionId)
  for (let i = list.length - 1; i >= 0; i--) {
    const entry = list[i]
    if (entry.kind === normalizedKind && entry.namespace === namespace && entry.name === name) {
      return entry
    }
  }
  return undefined
}

export function applyWrittenPauseToProfileDetail(
  page: SveltosProfileDetail,
  written: Pick<
    SveltosExpectedProfileWrite,
    'uid' | 'resourceVersion' | 'paused' | 'pauseAnnotationPresent' | 'pauseState' | 'reconciliationLabel'
  >,
): SveltosProfileDetail {
  if (written.uid && page.uid && page.uid !== written.uid) return page
  const annotations = { ...page.annotations }
  if (written.pauseAnnotationPresent) annotations[SVELTOS_PAUSE_ANNOTATION] ??= 'true'
  else delete annotations[SVELTOS_PAUSE_ANNOTATION]
  return {
    ...page,
    resourceVersion: written.resourceVersion || page.resourceVersion,
    annotations,
    paused: written.paused,
    pauseAnnotationPresent: written.pauseAnnotationPresent,
    pauseState: written.pauseState,
    reconciliationLabel: written.reconciliationLabel,
  }
}

export function applyWrittenPauseToOverview(
  overview: SveltosOverview,
  written: Pick<
    SveltosExpectedProfileWrite,
    'kind' | 'namespace' | 'name' | 'uid' | 'resourceVersion' | 'paused' | 'pauseAnnotationPresent' | 'pauseState' | 'reconciliationLabel'
  >,
): SveltosOverview {
  if (!overview.profiles) return overview
  const expectedKind = written.kind === 'clusterprofiles' ? 'ClusterProfile' : 'Profile'
  return {
    ...overview,
    profiles: overview.profiles.map(item =>
      item.kind === expectedKind &&
      item.namespace === written.namespace &&
      item.name === written.name &&
      (!written.uid || !item.uid || item.uid === written.uid)
        ? {
          ...item,
          resourceVersion: written.resourceVersion || item.resourceVersion,
          paused: written.paused,
          pauseAnnotationPresent: written.pauseAnnotationPresent,
          pauseState: written.pauseState,
          reconciliationLabel: written.reconciliationLabel,
        }
        : item,
    ),
  }
}

function isCodedObjectDeletion(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404 && error.data?.error_code === 'object_not_found'
}

function retrySveltosQuery(failureCount: number, error: unknown): boolean {
  if (isUnretryableReadError(error) || isRadarFeatureUnsupported(error)) return false
  if (isStillLoadingError(error)) return failureCount < 5
  return shouldRetryRadarQuery(failureCount, error)
}

function extractCursorRevision(cursor: string | undefined): string {
  if (!cursor) return ''
  try {
    const padded = cursor.replace(/-/g, '+').replace(/_/g, '/')
    const pad = padded.length % 4
    const normalized = pad === 0 ? padded : padded + '='.repeat(4 - pad)
    const decoded = typeof atob === 'function' ? atob(normalized) : ''
    if (decoded) {
      const parsed = JSON.parse(decoded) as Record<string, unknown>
      if (parsed && typeof parsed === 'object' && typeof parsed.rev === 'string') {
        return [
          typeof parsed.sg === 'string' ? parsed.sg : '',
          typeof parsed.uid === 'string' ? parsed.uid : '',
          typeof parsed.ad === 'string' ? parsed.ad : '',
          typeof parsed.fh === 'string' ? parsed.fh : '',
          parsed.rev,
        ].join('|')
      }
    }
  } catch {
    // Non-JSON / opaque cursor token: fall back to the raw token string.
  }
  return cursor
}

function mergeOverviewProfiles(
  existing: SveltosProfileOverview[],
  incoming: SveltosProfileOverview[] | undefined,
): SveltosProfileOverview[] {
  if (!incoming?.length) return existing
  const seen = new Set(existing.map(p => `${p.kind}/${p.namespace}/${p.name}`))
  const next = [...existing]
  for (const item of incoming) {
    const key = `${item.kind}/${item.namespace}/${item.name}`
    if (seen.has(key)) continue
    seen.add(key)
    next.push(item)
  }
  return next
}

function mergeOverviewRegistrations(
  existing: SveltosRegistrationOverview[],
  incoming: SveltosRegistrationOverview[] | undefined,
): SveltosRegistrationOverview[] {
  if (!incoming?.length) return existing
  const seen = new Set(existing.map(r => sveltosClusterKey(r.ref)))
  const next = [...existing]
  for (const item of incoming) {
    const key = sveltosClusterKey(item.ref)
    if (seen.has(key)) continue
    seen.add(key)
    next.push(item)
  }
  return next
}

function appendExpectedWriteParams(
  params: URLSearchParams,
  expected: SveltosExpectedProfileWrite | undefined,
): void {
  if (!expected?.resourceVersion) return
  params.set('expectedProfile', `${expected.kind}/${expected.namespace || '_'}/${expected.name}`)
  params.set('expectedResourceVersion', expected.resourceVersion)
  if (expected.uid) params.set('expectedUid', expected.uid)
  params.set('refresh', '1')
}

function isPendingWriteInOverviewScope(
  entry: SveltosExpectedProfileWrite,
  nsSet: ReadonlySet<string> | null,
): boolean {
  if (!nsSet || entry.kind === 'clusterprofiles') return true
  return nsSet.has(entry.namespace)
}

function findMatchingOverviewProfile(
  profiles: SveltosProfileOverview[] | undefined,
  expected: SveltosExpectedProfileWrite,
): SveltosProfileOverview | undefined {
  if (!profiles) return undefined
  const expectedKind = expected.kind === 'clusterprofiles' ? 'ClusterProfile' : 'Profile'
  return profiles.find(
    p => p.kind === expectedKind && p.namespace === expected.namespace && p.name === expected.name,
  )
}

function recordAuthoritativeOverviewProfiles(
  profiles: SveltosProfileOverview[] | undefined,
  pending: readonly SveltosExpectedProfileWrite[],
  authoritativeByUid: Map<string, SveltosProfileOverview>,
): void {
  if (!profiles?.length || !pending.length) return
  for (const expected of pending) {
    const found = findMatchingOverviewProfile(profiles, expected)
    if (found && found.uid === expected.uid && found.resourceVersion === expected.resourceVersion) {
      authoritativeByUid.set(expected.uid, found)
    }
  }
}

function preserveAuthoritativeOverviewProfiles(
  profiles: SveltosProfileOverview[],
  authoritativeByUid: ReadonlyMap<string, SveltosProfileOverview>,
): SveltosProfileOverview[] {
  if (authoritativeByUid.size === 0) return profiles
  return profiles.map(item => {
    if (!item.uid) return item
    const authoritative = authoritativeByUid.get(item.uid)
    if (authoritative && item.resourceVersion !== authoritative.resourceVersion) {
      return authoritative
    }
    return item
  })
}

function reconcilePendingWritesOnOverview(
  overview: SveltosOverview,
  apiBase: string,
  connectionId: string | undefined,
  queryClient: QueryClient,
  allowClear: boolean,
): { overview: SveltosOverview; settledCount: number } {
  const pending = getSveltosPendingWrites(queryClient, apiBase, connectionId)
  if (!pending.length) return { overview, settledCount: 0 }

  let next = overview
  let settledCount = 0
  for (const entry of pending) {
    const item = findMatchingOverviewProfile(next.profiles, entry)
    if (!item) continue
    const uidReplaced = Boolean(item.uid && item.uid !== entry.uid)
    const exactMatch = item.uid === entry.uid && item.resourceVersion === entry.resourceVersion
    if (uidReplaced || exactMatch) {
      if (allowClear) {
        if (removeSveltosPendingWrite(queryClient, apiBase, connectionId, entry)) {
          settledCount++
        }
      }
      continue
    }
    next = applyWrittenPauseToOverview(next, entry)
  }
  return { overview: next, settledCount }
}

const PROFILE_COVERAGE_KEYS = new Set([
  'clusterprofiles',
  'profiles',
  'clustersummaries',
  'clusters',
  'clusterreports',
])

const REGISTRATION_COVERAGE_KEYS = new Set([
  'sveltosclusters',
  'sveltosclusters_destinations',
])

function pickCoverageKeys(
  coverage: Record<string, ResourceCoverage> | undefined,
  keys: ReadonlySet<string>,
): Record<string, ResourceCoverage> {
  const out: Record<string, ResourceCoverage> = {}
  if (!coverage) return out
  for (const [k, v] of Object.entries(coverage)) {
    if (keys.has(k)) out[k] = v
  }
  return out
}

function hasAnyCoverageGap(coverage: Record<string, ResourceCoverage> | undefined): boolean {
  if (!coverage) return false
  return Object.values(coverage).some(
    c =>
      c.status !== 'complete' ||
      ('gaps' in c && c.gaps.length > 0) ||
      ('narrowedBy' in c && (c.narrowedBy?.length ?? 0) > 0),
  )
}

interface OverviewProfilesSection {
  rows: SveltosProfileOverview[]
  page: SveltosOverviewPage | undefined
  revision: string
  counts: Pick<SveltosOverviewCounts, 'clusterProfiles' | 'profiles' | 'attentionProfiles'>
  coverage: Record<string, ResourceCoverage>
  partial: boolean
}

interface OverviewRegistrationsSection {
  rows: SveltosRegistrationOverview[]
  page: SveltosOverviewPage | undefined
  revision: string
  counts: Pick<SveltosOverviewCounts, 'registrations'>
  coverage: Record<string, ResourceCoverage>
  partial: boolean
}

export function useSveltosOverview(
  namespaces: string[],
  options?: { enabled?: boolean; refetchInterval?: number | false; include?: string },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const queryClient = useQueryClient()
  const base = getApiBase()
  const connectionId = useCurrentConnectionId(base)
  const ns = [...namespaces].sort().join(',')
  const include = options?.include?.trim() ?? ''
  const queryKey = useMemo(
    () => ['sveltos', 'overview', base, ns, include, ...(connectionId ? [connectionId] : []), ...gatedKey] as const,
    [base, ns, include, connectionId, gatedKey],
  )
  const drainRef = useRef<{ gen: number; controller: AbortController | null }>({
    gen: 0,
    controller: null,
  })

  useEffect(() => {
    return () => {
      drainRef.current.gen++
      drainRef.current.controller?.abort()
      drainRef.current.controller = null
    }
  }, [queryKey])

  const query = useQuery<SveltosOverview>({
    queryKey,
    queryFn: async ({ signal }) => {
      drainRef.current.gen++
      drainRef.current.controller?.abort()
      drainRef.current.controller = null
      const myGen = drainRef.current.gen
      const reqConnectionId = connectionHeaderValue(base)
      const nsSet = ns ? new Set(ns.split(',').filter(Boolean)) : null

      const includeTokens = include.split(',').map(t => t.trim()).filter(Boolean)
      const wantProfiles = includeTokens.length === 0 || includeTokens.includes('profiles')
      const wantRegistrations = includeTokens.length === 0 || includeTokens.includes('registrations') || includeTokens.includes('destinations')
      const wantDestinations = includeTokens.includes('destinations')

      const params = new URLSearchParams()
      if (ns) params.set('namespaces', ns)
      if (include) params.set('include', include)
      const pendingBefore = getSveltosPendingWrites(queryClient, base, reqConnectionId)
      const sentExpected = wantProfiles
        ? pendingBefore.find(entry => isPendingWriteInOverviewScope(entry, nsSet))
        : undefined
      appendExpectedWriteParams(params, sentExpected)
      const qs = params.toString()
      const firstPage = await guard(() => fetchJSON<SveltosOverview>(`/sveltos/overview${qs ? `?${qs}` : ''}`, signal))

      const needsProfDrain = Boolean(wantProfiles && firstPage.profilesPage?.hasMore && firstPage.profilesPage.nextCursor)
      const needsRegDrain = Boolean(wantRegistrations && firstPage.registrationsPage?.hasMore && firstPage.registrationsPage.nextCursor)

      const authoritativeByUid = new Map<string, SveltosProfileOverview>()
      recordAuthoritativeOverviewProfiles(firstPage.profiles, pendingBefore, authoritativeByUid)

      const firstProfCoverage = wantProfiles ? pickCoverageKeys(firstPage.coverage, PROFILE_COVERAGE_KEYS) : {}
      const firstRegCoverage = wantRegistrations
        ? (wantProfiles ? pickCoverageKeys(firstPage.coverage, REGISTRATION_COVERAGE_KEYS) : { ...(firstPage.coverage ?? {}) })
        : {}
      const firstProfCovGap = hasAnyCoverageGap(firstProfCoverage)
      const firstRegCovGap = hasAnyCoverageGap(firstRegCoverage)

      const profilesSection: OverviewProfilesSection = {
        rows: [...(firstPage.profiles ?? [])],
        page: firstPage.profilesPage,
        revision: extractCursorRevision(firstPage.profilesPage?.nextCursor),
        counts: {
          clusterProfiles: firstPage.counts.clusterProfiles,
          profiles: firstPage.counts.profiles,
          attentionProfiles: firstPage.counts.attentionProfiles,
        },
        coverage: firstProfCoverage,
        partial: Boolean(
          wantProfiles && (
            firstProfCovGap ||
            (Boolean(firstPage.partial) && !firstRegCovGap && (needsProfDrain || !needsRegDrain))
          ),
        ),
      }

      const registrationsSection: OverviewRegistrationsSection = {
        rows: [...(firstPage.registrations ?? [])],
        page: firstPage.registrationsPage,
        revision: extractCursorRevision(firstPage.registrationsPage?.nextCursor),
        counts: {
          registrations: firstPage.counts.registrations,
        },
        coverage: firstRegCoverage,
        partial: Boolean(
          wantRegistrations && (
            firstRegCovGap ||
            (Boolean(firstPage.partial) && !firstProfCovGap && (needsRegDrain || !wantProfiles))
          ),
        ),
      }

      const buildOverviewSnapshot = (): SveltosOverview => {
        const profHasMore = Boolean(profilesSection.page?.hasMore)
        const regHasMore = Boolean(registrationsSection.page?.hasMore)
        const coverage: Record<string, ResourceCoverage> = {
          ...(firstPage.coverage ?? {}),
        }
        if (wantProfiles) {
          for (const key of PROFILE_COVERAGE_KEYS) delete coverage[key]
          Object.assign(coverage, profilesSection.coverage)
        }
        if (wantRegistrations) {
          for (const key of REGISTRATION_COVERAGE_KEYS) delete coverage[key]
          Object.assign(coverage, registrationsSection.coverage)
        }
        return {
          ...firstPage,
          partial: profilesSection.partial || registrationsSection.partial,
          counts: {
            clusterProfiles: profilesSection.counts.clusterProfiles,
            profiles: profilesSection.counts.profiles,
            attentionProfiles: profilesSection.counts.attentionProfiles,
            registrations: registrationsSection.counts.registrations,
          },
          ...(wantProfiles ? { profiles: profilesSection.rows, profilesPage: profilesSection.page } : {}),
          ...(wantRegistrations ? { registrations: registrationsSection.rows, registrationsPage: registrationsSection.page } : {}),
          truncated: profHasMore || regHasMore,
          registrationsTruncated: regHasMore,
          coverage,
        }
      }

      const maybeFollowUpPendingWrites = (settledCount: number) => {
        if (settledCount <= 0 || !wantProfiles) return
        const remaining = getSveltosPendingWrites(queryClient, base, reqConnectionId)
          .some(entry => isPendingWriteInOverviewScope(entry, nsSet))
        if (remaining) {
          setTimeout(() => {
            if (drainRef.current.gen !== myGen) return
            void queryClient.invalidateQueries({ queryKey, exact: true })
          }, 0)
        }
      }

      const firstReconciled = reconcilePendingWritesOnOverview(
        firstPage,
        base,
        reqConnectionId,
        queryClient,
        !needsProfDrain,
      )
      if (!needsProfDrain) {
        maybeFollowUpPendingWrites(firstReconciled.settledCount)
      }

      if ((needsProfDrain || needsRegDrain) && !signal?.aborted) {
        const controller = new AbortController()
        drainRef.current.controller = controller
        const drainSignal = controller.signal

        void (async () => {
          try {
            const commit = (allowClear: boolean): number => {
              if (drainRef.current.gen !== myGen || drainSignal.aborted) return 0
              const snapshot = buildOverviewSnapshot()
              const reconciled = reconcilePendingWritesOnOverview(
                snapshot,
                base,
                reqConnectionId,
                queryClient,
                allowClear,
              )
              queryClient.setQueryData<SveltosOverview>(queryKey, reconciled.overview)
              return reconciled.settledCount
            }

            if (needsProfDrain && profilesSection.page?.nextCursor) {
              let fetched = 1
              let resetRetried = false
              let settledTotal = 0

              while (profilesSection.page?.hasMore && profilesSection.page.nextCursor && fetched < MAX_OVERVIEW_DRAIN_PAGES) {
                if (drainRef.current.gen !== myGen || drainSignal.aborted) return
                const currentPending = getSveltosPendingWrites(queryClient, base, reqConnectionId)
                const activeExpected = sentExpected && currentPending.some(e => isSameExpectedWrite(e, sentExpected))
                  ? sentExpected
                  : currentPending.find(entry => isPendingWriteInOverviewScope(entry, nsSet))
                const nextParams = new URLSearchParams()
                if (ns) nextParams.set('namespaces', ns)
                nextParams.set('include', 'profiles')
                nextParams.set('cursor', profilesSection.page.nextCursor)
                appendExpectedWriteParams(nextParams, activeExpected)
                const nextData = await guard(() => fetchJSON<SveltosOverview>(`/sveltos/overview?${nextParams.toString()}`, drainSignal))
                if (drainRef.current.gen !== myGen || drainSignal.aborted) return
                fetched++
                recordAuthoritativeOverviewProfiles(nextData.profiles, currentPending, authoritativeByUid)

                profilesSection.partial = Boolean(nextData.partial)
                profilesSection.page = nextData.profilesPage
                profilesSection.revision = extractCursorRevision(nextData.profilesPage?.nextCursor)
                profilesSection.counts = {
                  clusterProfiles: nextData.counts.clusterProfiles,
                  profiles: nextData.counts.profiles,
                  attentionProfiles: nextData.counts.attentionProfiles,
                }
                profilesSection.coverage = pickCoverageKeys(nextData.coverage, PROFILE_COVERAGE_KEYS)

                if (nextData.profilesPage?.pageReset) {
                  profilesSection.rows = preserveAuthoritativeOverviewProfiles(
                    [...(nextData.profiles ?? [])],
                    authoritativeByUid,
                  )
                  settledTotal += commit(!profilesSection.page?.hasMore)
                  if (resetRetried) break
                  resetRetried = true
                  continue
                }
                profilesSection.rows = preserveAuthoritativeOverviewProfiles(
                  mergeOverviewProfiles(profilesSection.rows, nextData.profiles),
                  authoritativeByUid,
                )
                settledTotal += commit(!profilesSection.page?.hasMore)
              }
              if (profilesSection.page?.hasMore) {
                settledTotal += commit(true)
              }
              maybeFollowUpPendingWrites(settledTotal)
            }

            if (needsRegDrain && registrationsSection.page?.nextCursor) {
              const regInclude = wantDestinations ? 'registrations,destinations' : 'registrations'
              let fetched = 1
              let resetRetried = false

              while (registrationsSection.page?.hasMore && registrationsSection.page.nextCursor && fetched < MAX_OVERVIEW_DRAIN_PAGES) {
                if (drainRef.current.gen !== myGen || drainSignal.aborted) return
                const nextParams = new URLSearchParams()
                if (ns) nextParams.set('namespaces', ns)
                nextParams.set('include', regInclude)
                nextParams.set('registrationsCursor', registrationsSection.page.nextCursor)
                const nextData = await guard(() => fetchJSON<SveltosOverview>(`/sveltos/overview?${nextParams.toString()}`, drainSignal))
                if (drainRef.current.gen !== myGen || drainSignal.aborted) return
                fetched++

                registrationsSection.partial = Boolean(nextData.partial)
                registrationsSection.page = nextData.registrationsPage
                registrationsSection.revision = extractCursorRevision(nextData.registrationsPage?.nextCursor)
                registrationsSection.counts = {
                  registrations: nextData.counts.registrations,
                }
                registrationsSection.coverage = wantProfiles
                  ? pickCoverageKeys(nextData.coverage, REGISTRATION_COVERAGE_KEYS)
                  : { ...(nextData.coverage ?? {}) }

                if (nextData.registrationsPage?.pageReset) {
                  registrationsSection.rows = [...(nextData.registrations ?? [])]
                  commit(true)
                  if (resetRetried) break
                  resetRetried = true
                  continue
                }
                registrationsSection.rows = mergeOverviewRegistrations(registrationsSection.rows, nextData.registrations)
                commit(true)
              }
            }
          } catch {
            // Keep the usable already-published pages if background continuation aborts or fails.
          }
        })()
      }

      return firstReconciled.overview
    },
    enabled: (options?.enabled ?? true) && support !== 'unsupported',
    staleTime: 30_000,
    refetchInterval: options?.refetchInterval ?? 120_000,
    retry: retrySveltosQuery,
  })

  return { ...query, support, upgrade }
}

export function useSveltosClusterDetail(
  type: 'sveltos' | 'capi',
  namespace: string,
  name: string,
  options?: { enabled?: boolean },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const base = getApiBase()

  const query = useQuery<SveltosClusterDetail>({
    queryKey: ['sveltos', 'cluster', base, type, namespace, name, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() => fetchJSON<SveltosClusterDetail>(sveltosClusterApiPath(type, namespace, name), signal)),
    enabled: (options?.enabled ?? true) && Boolean(namespace && name) && support !== 'unsupported',
    staleTime: 15_000,
    refetchInterval: 120_000,
    retry: retrySveltosQuery,
  })

  return { ...query, support, upgrade }
}

export interface SveltosProfileDetailParams {
  namespaces?: string[]
  target?: string
  limit?: number
  q?: string
  state?: SveltosTargetState
}

function cleanupRecordDedupKey(record: SveltosCleanupRecord): string {
  return record.summaryRef.uid || `${record.summaryRef.namespace ?? ''}/${record.summaryRef.name}`
}

function targetDetailDedupKey(target: SveltosTargetDetail): string {
  return sveltosClusterKey(target.ref)
}

interface SectionPageSlice<TItem> {
  items: TItem[]
  total: number
  truncated: boolean
  cursor?: string
  pageReset: boolean
}

interface SectionPagerState<TItem> {
  baseKey: string
  items: TItem[]
  total: number
  truncated: boolean
  cursor?: string
  pageReset: boolean
  loaded: boolean
  loading: boolean
}

function dedupeItems<TItem>(items: readonly TItem[], keyFn: (item: TItem) => string): TItem[] {
  const seen = new Set<string>()
  const merged: TItem[] = []
  for (const item of items) {
    const k = keyFn(item)
    if (seen.has(k)) continue
    seen.add(k)
    merged.push(item)
  }
  return merged
}

function useSveltosSectionPager<TItem>({
  scopeKey,
  profileUid,
  baseSlice,
  keyFn,
  fetchPage,
}: {
  scopeKey: string
  profileUid: string
  baseSlice: SectionPageSlice<TItem> | undefined
  keyFn: (item: TItem) => string
  fetchPage: (cursor: string, signal: AbortSignal) => Promise<SectionPageSlice<TItem>>
}) {
  const baseRevision = useMemo(() => {
    if (!baseSlice) return ''
    const cursorRev = extractCursorRevision(baseSlice.cursor)
    const itemSig = baseSlice.items.map(keyFn).join(',')
    return `${cursorRev}|${baseSlice.total}|${baseSlice.truncated ? '1' : '0'}|${itemSig}`
  }, [baseSlice, keyFn])

  const baseKey = `${scopeKey}|${profileUid}|${baseRevision}`
  const activeBaseKeyRef = useRef(baseKey)
  activeBaseKeyRef.current = baseKey

  const activeScopeKeyRef = useRef(scopeKey)
  activeScopeKeyRef.current = scopeKey

  const abortRef = useRef<AbortController | null>(null)
  const reqGenRef = useRef(0)

  const [state, setState] = useState<SectionPagerState<TItem>>({
    baseKey,
    items: [],
    total: 0,
    truncated: false,
    pageReset: false,
    loaded: false,
    loading: false,
  })

  // Keyed only by scopeKey so a page-zero poll never clears an active reset pause.
  const resetStreakRef = useRef<{ scopeKey: string; count: number }>({ scopeKey, count: 0 })
  if (resetStreakRef.current.scopeKey !== scopeKey) {
    resetStreakRef.current = { scopeKey, count: 0 }
  }
  const [resetStreak, setResetStreak] = useState<{ scopeKey: string; count: number }>({ scopeKey, count: 0 })

  useEffect(() => {
    return () => {
      reqGenRef.current++
      abortRef.current?.abort()
      abortRef.current = null
    }
  }, [baseKey])

  const activeState = state.baseKey === baseKey ? state : null
  const consecutiveResets = resetStreak.scopeKey === scopeKey ? resetStreak.count : 0
  const pageResetPaused = consecutiveResets >= 2

  const items = useMemo(() => {
    if (activeState?.loaded) return activeState.items
    return baseSlice?.items ?? []
  }, [activeState, baseSlice?.items])

  const total = activeState?.loaded ? activeState.total : (baseSlice?.total ?? items.length)
  const truncated = activeState?.loaded ? activeState.truncated : Boolean(baseSlice?.truncated)
  const cursor = activeState?.loaded ? activeState.cursor : baseSlice?.cursor
  const pageReset = activeState?.loaded ? activeState.pageReset : Boolean(baseSlice?.pageReset)
  const loading = Boolean(activeState?.loading)
  const hasMore = !pageResetPaused && Boolean(cursor)

  const loadMore = useCallback(async () => {
    if (!cursor || loading) return
    if (resetStreakRef.current.scopeKey === activeScopeKeyRef.current && resetStreakRef.current.count >= 2) {
      return
    }
    const requestBaseKey = activeBaseKeyRef.current
    const requestScopeKey = activeScopeKeyRef.current
    const seedItems = activeState?.loaded ? activeState.items : (baseSlice?.items ?? [])
    const seedTotal = activeState?.loaded ? activeState.total : (baseSlice?.total ?? seedItems.length)
    const seedTruncated = activeState?.loaded ? activeState.truncated : Boolean(baseSlice?.truncated)

    abortRef.current?.abort()
    const controller = new AbortController()
    abortRef.current = controller
    const myGen = ++reqGenRef.current

    setState(prev => ({
      ...(prev.baseKey === requestBaseKey
        ? prev
        : {
          baseKey: requestBaseKey,
          items: seedItems,
          total: seedTotal,
          truncated: seedTruncated,
          cursor,
          pageReset: Boolean(baseSlice?.pageReset),
          loaded: false,
        }),
      loading: true,
    }))

    try {
      const next = await fetchPage(cursor, controller.signal)
      if (
        controller.signal.aborted ||
        reqGenRef.current !== myGen ||
        activeBaseKeyRef.current !== requestBaseKey ||
        activeScopeKeyRef.current !== requestScopeKey
      ) {
        return
      }
      if (next.pageReset) {
        const nextCount = resetStreakRef.current.scopeKey === requestScopeKey ? resetStreakRef.current.count + 1 : 1
        resetStreakRef.current = { scopeKey: requestScopeKey, count: nextCount }
        setResetStreak({ scopeKey: requestScopeKey, count: nextCount })
        setState({
          baseKey: requestBaseKey,
          items: dedupeItems(next.items, keyFn),
          total: next.total,
          truncated: next.truncated,
          cursor: next.cursor,
          pageReset: true,
          loaded: true,
          loading: false,
        })
      } else {
        resetStreakRef.current = { scopeKey: requestScopeKey, count: 0 }
        setResetStreak(prev =>
          prev.scopeKey === requestScopeKey && prev.count === 0 ? prev : { scopeKey: requestScopeKey, count: 0 },
        )
        setState(prev => {
          const prior = prev.baseKey === requestBaseKey && prev.loaded ? prev.items : seedItems
          return {
            baseKey: requestBaseKey,
            items: dedupeItems([...prior, ...next.items], keyFn),
            total: next.total,
            truncated: next.truncated,
            cursor: next.cursor,
            pageReset: false,
            loaded: true,
            loading: false,
          }
        })
      }
    } catch {
      if (reqGenRef.current !== myGen || activeBaseKeyRef.current !== requestBaseKey) return
      setState(prev => (prev.baseKey === requestBaseKey ? { ...prev, loading: false } : prev))
    } finally {
      if (abortRef.current === controller) {
        abortRef.current = null
      }
    }
  }, [activeState, baseSlice, cursor, fetchPage, keyFn, loading])

  const reset = useCallback(() => {
    reqGenRef.current++
    abortRef.current?.abort()
    abortRef.current = null
    resetStreakRef.current = { scopeKey: activeScopeKeyRef.current, count: 0 }
    setResetStreak({ scopeKey: activeScopeKeyRef.current, count: 0 })
    setState({
      baseKey: activeBaseKeyRef.current,
      items: [],
      total: 0,
      truncated: false,
      pageReset: false,
      loaded: false,
      loading: false,
    })
  }, [])

  return {
    items,
    total,
    truncated,
    cursor,
    hasMore,
    pageReset,
    pageResetPaused,
    loading,
    loadMore,
    reset,
  }
}

export function useSveltosProfileDetail(
  kind: string,
  namespace: string,
  name: string,
  params: SveltosProfileDetailParams = {},
  options?: { enabled?: boolean; refetchInterval?: number | false; refetchOnMount?: boolean | 'always' },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const queryClient = useQueryClient()
  const base = getApiBase()
  const connectionId = useCurrentConnectionId(base)
  const isClusterScoped = kind.toLowerCase() === 'clusterprofile' || kind.toLowerCase() === 'clusterprofiles'
  const ns = isClusterScoped && params.namespaces?.length ? [...params.namespaces].sort().join(',') : ''
  const targetApiKey = parseSveltosTargetParam(params.target)?.apiKey ?? ''
  const limit = params.limit ?? 50
  const trimmedQ = params.q?.trim() ?? ''
  const state = params.state ?? ''

  const baseScopeKey = `${base}|${connectionId ?? ''}|${kind}|${namespace}|${name}|${ns}|${targetApiKey}`
  const targetsScopeKey = `${baseScopeKey}|${limit}|${trimmedQ}|${state}`

  const queryKey = useMemo(
    () => [
      'sveltos',
      'profile',
      base,
      kind,
      namespace,
      name,
      ns,
      targetApiKey,
      limit,
      trimmedQ,
      state,
      ...(connectionId ? [connectionId] : []),
      ...gatedKey,
    ] as const,
    [base, kind, namespace, name, ns, targetApiKey, limit, trimmedQ, state, connectionId, gatedKey],
  )

  const query = useQuery<SveltosProfileDetail>({
    queryKey,
    queryFn: async ({ signal }) => {
      const reqConnectionId = connectionHeaderValue(base)
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      if (targetApiKey) search.set('target', targetApiKey)
      if (limit !== 50) search.set('limit', String(limit))
      if (trimmedQ) search.set('q', trimmedQ)
      if (state) search.set('state', state)
      const sentExpected = findSveltosPendingWriteForProfile(queryClient, base, reqConnectionId, kind, namespace, name)
      if (sentExpected?.resourceVersion) {
        search.set('expectedResourceVersion', sentExpected.resourceVersion)
        if (sentExpected.uid) search.set('expectedUid', sentExpected.uid)
        search.set('refresh', '1')
      }
      const qs = search.toString()
      const path = sveltosProfileApiPath(kind, namespace, name)
      let data: SveltosProfileDetail
      try {
        data = await guard(() => fetchJSON<SveltosProfileDetail>(`${path}${qs ? `?${qs}` : ''}`, signal))
      } catch (err) {
        if (sentExpected && isCodedObjectDeletion(err)) {
          removeSveltosPendingWrite(queryClient, base, reqConnectionId, sentExpected)
        }
        throw err
      }
      const current = findSveltosPendingWriteForProfile(queryClient, base, reqConnectionId, kind, namespace, name)
      if (current) {
        const uidReplaced = Boolean(data.uid && data.uid !== current.uid)
        const exactMatch = data.uid === current.uid && data.resourceVersion === current.resourceVersion
        if (uidReplaced || exactMatch) {
          removeSveltosPendingWrite(queryClient, base, reqConnectionId, current)
        } else {
          data = applyWrittenPauseToProfileDetail(data, current)
        }
      }
      return data
    },
    enabled: (options?.enabled ?? true) && Boolean(kind && name) && support !== 'unsupported',
    staleTime: 15_000,
    refetchInterval: options?.refetchInterval !== undefined ? options.refetchInterval : 120_000,
    ...(options?.refetchOnMount !== undefined ? { refetchOnMount: options.refetchOnMount } : {}),
    placeholderData: (prev, prevQuery) =>
      prevQuery?.queryKey[2] === base &&
      prevQuery?.queryKey[3] === kind &&
      prevQuery?.queryKey[4] === namespace &&
      prevQuery?.queryKey[5] === name &&
      prevQuery?.queryKey[6] === ns &&
      (!connectionId || prevQuery?.queryKey[11] === connectionId)
        ? prev
        : undefined,
    retry: retrySveltosQuery,
  })

  const basePage = query.data
  const profileUid = basePage?.uid ?? ''

  const targetsBaseSlice = useMemo<SectionPageSlice<SveltosTargetDetail> | undefined>(
    () =>
      basePage
        ? {
          items: basePage.targets.items,
          total: basePage.targets.total,
          truncated: false,
          cursor: basePage.targets.hasMore ? basePage.targets.nextCursor : undefined,
          pageReset: Boolean(basePage.targets.pageReset),
        }
        : undefined,
    [basePage],
  )

  const fetchTargetsPage = useCallback(
    async (cursor: string, signal: AbortSignal): Promise<SectionPageSlice<SveltosTargetDetail>> => {
      const reqConnectionId = connectionHeaderValue(base)
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      if (targetApiKey) search.set('target', targetApiKey)
      search.set('cursor', cursor)
      if (limit !== 50) search.set('limit', String(limit))
      if (trimmedQ) search.set('q', trimmedQ)
      if (state) search.set('state', state)
      const pending = findSveltosPendingWriteForProfile(queryClient, base, reqConnectionId, kind, namespace, name)
      if (pending?.resourceVersion) {
        search.set('expectedResourceVersion', pending.resourceVersion)
        if (pending.uid) search.set('expectedUid', pending.uid)
        search.set('refresh', '1')
      }
      const path = sveltosProfileApiPath(kind, namespace, name)
      const next = await guard(() => fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`, signal))
      return {
        items: next.targets.items,
        total: next.targets.total,
        truncated: false,
        cursor: next.targets.hasMore ? next.targets.nextCursor : undefined,
        pageReset: Boolean(next.targets.pageReset),
      }
    },
    [base, guard, kind, limit, name, namespace, ns, queryClient, state, targetApiKey, trimmedQ],
  )

  const targetsPager = useSveltosSectionPager({
    scopeKey: targetsScopeKey,
    profileUid,
    baseSlice: targetsBaseSlice,
    keyFn: targetDetailDedupKey,
    fetchPage: fetchTargetsPage,
  })

  const cleanupBaseSlice = useMemo<SectionPageSlice<SveltosCleanupRecord> | undefined>(
    () =>
      basePage
        ? {
          items: basePage.cleanup ?? [],
          total: basePage.cleanupTotal ?? basePage.cleanup?.length ?? 0,
          truncated: Boolean(basePage.cleanupTruncated),
          cursor: basePage.cleanupCursor,
          pageReset: Boolean(basePage.cleanupPageReset),
        }
        : undefined,
    [basePage],
  )

  const fetchCleanupPage = useCallback(
    async (cursor: string, signal: AbortSignal): Promise<SectionPageSlice<SveltosCleanupRecord>> => {
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      if (targetApiKey) search.set('target', targetApiKey)
      search.set('cleanupCursor', cursor)
      const path = sveltosProfileApiPath(kind, namespace, name)
      const next = await guard(() => fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`, signal))
      return {
        items: next.cleanup ?? [],
        total: next.cleanupTotal ?? next.cleanup?.length ?? 0,
        truncated: Boolean(next.cleanupTruncated),
        cursor: next.cleanupCursor,
        pageReset: Boolean(next.cleanupPageReset),
      }
    },
    [guard, kind, name, namespace, ns, targetApiKey],
  )

  const cleanupPager = useSveltosSectionPager({
    scopeKey: baseScopeKey,
    profileUid,
    baseSlice: cleanupBaseSlice,
    keyFn: cleanupRecordDedupKey,
    fetchPage: fetchCleanupPage,
  })

  const removalBaseSlice = useMemo<SectionPageSlice<SveltosTargetDetail> | undefined>(
    () =>
      basePage
        ? {
          items: basePage.removalPreviews ?? [],
          total: basePage.removalPreviewsTotal ?? basePage.removalPreviews?.length ?? 0,
          truncated: Boolean(basePage.removalPreviewsTruncated),
          cursor: basePage.removalPreviewsCursor,
          pageReset: Boolean(basePage.removalPreviewsPageReset),
        }
        : undefined,
    [basePage],
  )

  const fetchRemovalPage = useCallback(
    async (cursor: string, signal: AbortSignal): Promise<SectionPageSlice<SveltosTargetDetail>> => {
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      if (targetApiKey) search.set('target', targetApiKey)
      search.set('removalPreviewsCursor', cursor)
      const path = sveltosProfileApiPath(kind, namespace, name)
      const next = await guard(() => fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`, signal))
      return {
        items: next.removalPreviews ?? [],
        total: next.removalPreviewsTotal ?? next.removalPreviews?.length ?? 0,
        truncated: Boolean(next.removalPreviewsTruncated),
        cursor: next.removalPreviewsCursor,
        pageReset: Boolean(next.removalPreviewsPageReset),
      }
    },
    [guard, kind, name, namespace, ns, targetApiKey],
  )

  const removalPager = useSveltosSectionPager({
    scopeKey: baseScopeKey,
    profileUid,
    baseSlice: removalBaseSlice,
    keyFn: targetDetailDedupKey,
    fetchPage: fetchRemovalPage,
  })

  const reloadPages = useCallback(() => {
    targetsPager.reset()
    cleanupPager.reset()
    removalPager.reset()
    void queryClient.resetQueries({ queryKey, exact: true })
  }, [cleanupPager, queryClient, queryKey, removalPager, targetsPager])

  return {
    ...query,
    detail: basePage,
    targets: targetsPager.items,
    targetsTotal: targetsPager.total,
    fetchNextPage: targetsPager.loadMore,
    hasNextPage: targetsPager.hasMore,
    isFetchingNextPage: targetsPager.loading,
    support,
    upgrade,
    pageReset: targetsPager.pageReset,
    pageResetPaused: targetsPager.pageResetPaused,
    reloadPages,
    cleanupItems: cleanupPager.items,
    cleanupTotal: cleanupPager.total,
    cleanupTruncated: cleanupPager.truncated,
    cleanupHasMore: cleanupPager.hasMore,
    cleanupPageReset: cleanupPager.pageReset,
    cleanupPageResetPaused: cleanupPager.pageResetPaused,
    loadingMoreCleanup: cleanupPager.loading,
    loadMoreCleanup: cleanupPager.loadMore,
    removalPreviewItems: removalPager.items,
    removalPreviewsTotal: removalPager.total,
    removalPreviewsTruncated: removalPager.truncated,
    removalPreviewsHasMore: removalPager.hasMore,
    removalPreviewsPageReset: removalPager.pageReset,
    removalPreviewsPageResetPaused: removalPager.pageResetPaused,
    loadingMoreRemovalPreviews: removalPager.loading,
    loadMoreRemovalPreviews: removalPager.loadMore,
  }
}

export function useSveltosTargetEvidence(
  kind: string,
  namespace: string,
  name: string,
  targetParam: string,
  options?: { enabled?: boolean; namespaces?: string[] },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const base = getApiBase()
  const isClusterScoped = kind.toLowerCase() === 'clusterprofile' || kind.toLowerCase() === 'clusterprofiles'
  const ns = isClusterScoped && options?.namespaces?.length ? [...options.namespaces].sort().join(',') : ''
  const parsedTarget = parseSveltosTargetParam(targetParam)
  const targetApiKey = parsedTarget?.apiKey ?? ''

  const query = useQuery<SveltosProfileDetail>({
    queryKey: ['sveltos', 'profile-evidence', base, kind, namespace, name, ns, targetApiKey, ...gatedKey],
    queryFn: ({ signal }) => {
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      if (targetApiKey) search.set('target', targetApiKey)
      search.set('include', 'evidence')
      const path = sveltosProfileApiPath(kind, namespace, name)
      return guard(() => fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`, signal))
    },
    enabled: (options?.enabled ?? true) && Boolean(kind && name && targetApiKey) && support === 'supported',
    staleTime: 15_000,
    refetchInterval: 120_000,
    retry: retrySveltosQuery,
  })

  const target =
    query.data?.selectedTarget?.target ??
    query.data?.selectedTarget?.removalPreview ??
    (parsedTarget
      ? query.data?.targets?.items?.find(
          item =>
            item.ref.kind === parsedTarget.kind &&
            item.ref.namespace === parsedTarget.namespace &&
            item.ref.name === parsedTarget.name,
        )
      : undefined)

  return { ...query, target, support, upgrade }
}

export function useSveltosPlanOverview(
  kind: string,
  namespace: string,
  name: string,
  options?: { enabled?: boolean; namespaces?: string[] },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const base = getApiBase()
  const isClusterScoped = kind.toLowerCase() === 'clusterprofile' || kind.toLowerCase() === 'clusterprofiles'
  const ns = isClusterScoped && options?.namespaces?.length ? [...options.namespaces].sort().join(',') : ''

  const query = useQuery<SveltosProfileDetail>({
    queryKey: ['sveltos', 'profile-plan-overview', base, kind, namespace, name, ns, ...gatedKey],
    queryFn: ({ signal }) => {
      const search = new URLSearchParams()
      if (ns) search.set('namespaces', ns)
      search.set('include', 'plan-overview')
      search.set('limit', '1')
      const path = sveltosProfileApiPath(kind, namespace, name)
      return guard(() => fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`, signal))
    },
    enabled: (options?.enabled ?? true) && Boolean(kind && name) && support === 'supported',
    staleTime: 15_000,
    refetchInterval: 120_000,
    retry: retrySveltosQuery,
  })

  return { ...query, support, upgrade }
}

export function useSveltosClusterApplied(
  type: 'sveltos' | 'capi',
  namespace: string,
  name: string,
  options?: { enabled?: boolean },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const base = getApiBase()

  const query = useQuery<SveltosClusterDetail>({
    queryKey: ['sveltos', 'cluster-applied', base, type, namespace, name, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() => fetchJSON<SveltosClusterDetail>(`${sveltosClusterApiPath(type, namespace, name)}?include=applied`, signal)),
    enabled: (options?.enabled ?? true) && Boolean(namespace && name) && support === 'supported',
    staleTime: 15_000,
    refetchInterval: 120_000,
    retry: retrySveltosQuery,
  })

  return { ...query, support, upgrade }
}

export function useSveltosProfileExplain(
  kind: string,
  namespace: string,
  name: string,
  explainApiKeys: readonly string[],
  options?: { enabled?: boolean },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const base = getApiBase()
  const keys = explainApiKeys.filter(Boolean)
  const explainParam = keys.join(',')

  const query = useQuery<SveltosProfileDetail>({
    queryKey: ['sveltos', 'profile-explain', base, kind, namespace, name, explainParam, ...gatedKey],
    queryFn: ({ signal }) => {
      const search = new URLSearchParams()
      search.set('explain', explainParam)
      search.set('limit', '1')
      const path = sveltosProfileApiPath(kind, namespace, name)
      return guard(() => fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`, signal))
    },
    enabled: (options?.enabled ?? true) && Boolean(kind && name && explainParam) && support === 'supported',
    staleTime: 15_000,
    refetchInterval: 120_000,
    retry: retrySveltosQuery,
  })

  return { ...query, support, upgrade }
}

export function useSveltosProfileExplainCandidates(
  kind: string,
  namespace: string,
  name: string,
  params: { q?: string; limit?: number; namespaces?: string[] } = {},
  options?: { enabled?: boolean },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const base = getApiBase()
  const isClusterScoped = kind.toLowerCase() === 'clusterprofile' || kind.toLowerCase() === 'clusterprofiles'
  const ns = isClusterScoped && params.namespaces?.length ? [...params.namespaces].sort().join(',') : ''
  const trimmedQ = params.q?.trim() ?? ''
  const limit = params.limit ?? 50

  const query = useQuery<SveltosProfileDetail>({
    queryKey: ['sveltos', 'profile-explain-candidates', base, kind, namespace, name, ns, trimmedQ, limit, ...gatedKey],
    queryFn: ({ signal }) => {
      const search = new URLSearchParams()
      search.set('include', 'explain-candidates')
      if (ns) search.set('namespaces', ns)
      if (trimmedQ) search.set('q', trimmedQ)
      if (limit !== 50) search.set('limit', String(limit))
      const path = sveltosProfileApiPath(kind, namespace, name)
      return guard(() => fetchJSON<SveltosProfileDetail>(`${path}?${search.toString()}`, signal))
    },
    placeholderData: keepPreviousData,
    enabled: (options?.enabled ?? true) && Boolean(kind && name) && support === 'supported',
    staleTime: 15_000,
    refetchInterval: false,
    retry: retrySveltosQuery,
  })

  return { ...query, support, upgrade }
}

export function useSveltosClusterNonTargeting(
  type: 'sveltos' | 'capi',
  namespace: string,
  name: string,
  params: { q?: string; limit?: number } = {},
  options?: { enabled?: boolean },
) {
  const { support, guard, gatedKey, upgrade } = useRadarFeature('sveltos')
  const base = getApiBase()
  const trimmedQ = params.q?.trim() ?? ''
  const limit = params.limit ?? 50
  const isEnabled = (options?.enabled ?? true) && Boolean(namespace && name) && support === 'supported'

  const [firstPageSeq, setFirstPageSeq] = useState(0)

  // Page 0 uses useQuery so background polling and event invalidation refetch
  // only the first page (and nothing at all while the section is closed).
  const firstPageQuery = useQuery<SveltosClusterDetail>({
    queryKey: ['sveltos', 'cluster-non-targeting', base, type, namespace, name, trimmedQ, limit, ...gatedKey],
    queryFn: async ({ signal }) => {
      const search = new URLSearchParams()
      search.set('include', 'non-targeting')
      if (limit !== 50) search.set('limit', String(limit))
      if (trimmedQ) search.set('q', trimmedQ)
      const path = sveltosClusterApiPath(type, namespace, name)
      const data = await guard(() => fetchJSON<SveltosClusterDetail>(`${path}?${search.toString()}`, signal))
      setFirstPageSeq(seq => seq + 1)
      return data
    },
    enabled: isEnabled,
    staleTime: 15_000,
    refetchInterval: isEnabled ? 120_000 : false,
    retry: retrySveltosQuery,
  })

  const scopeKey = `${base}|${type}|${namespace}|${name}|${trimmedQ}|${limit}|${isEnabled}|${firstPageQuery.dataUpdatedAt}|${firstPageSeq}`
  const [extraState, setExtraState] = useState<{
    scopeKey: string
    pages: SveltosClusterDetail[]
    fetching: boolean
    error: Error | null
  }>({
    scopeKey,
    pages: [],
    fetching: false,
    error: null,
  })
  const abortRef = useRef<AbortController | null>(null)
  const activeScopeRef = useRef(scopeKey)
  activeScopeRef.current = scopeKey

  useEffect(() => {
    return () => {
      abortRef.current?.abort()
      abortRef.current = null
    }
  }, [scopeKey])

  const extraPages = extraState.scopeKey === scopeKey ? extraState.pages : []
  const isFetchingNextPage = extraState.scopeKey === scopeKey && extraState.fetching
  const nextPageError = extraState.scopeKey === scopeKey ? extraState.error : null
  const pages = firstPageQuery.data ? [firstPageQuery.data, ...extraPages] : undefined
  const lastPage = pages?.[pages.length - 1]
  const hasNextPage = Boolean(lastPage?.hasMore && lastPage?.nextOffset !== undefined)

  const fetchNextPage = useCallback(async () => {
    if (!isEnabled || isFetchingNextPage || !lastPage?.hasMore || lastPage.nextOffset === undefined) {
      return
    }
    const requestScope = activeScopeRef.current
    abortRef.current?.abort()
    const controller = new AbortController()
    abortRef.current = controller
    setExtraState(prev => ({
      scopeKey: requestScope,
      pages: prev.scopeKey === requestScope ? prev.pages : [],
      fetching: true,
      error: null,
    }))
    try {
      const search = new URLSearchParams()
      search.set('include', 'non-targeting')
      search.set('offset', String(lastPage.nextOffset))
      if (limit !== 50) search.set('limit', String(limit))
      if (trimmedQ) search.set('q', trimmedQ)
      const path = sveltosClusterApiPath(type, namespace, name)
      const nextPage = await guard(() => fetchJSON<SveltosClusterDetail>(`${path}?${search.toString()}`, controller.signal))
      if (activeScopeRef.current !== requestScope || controller.signal.aborted) return
      setExtraState(prev => ({
        scopeKey: requestScope,
        pages: prev.scopeKey === requestScope ? [...prev.pages, nextPage] : [nextPage],
        fetching: false,
        error: null,
      }))
    } catch (err) {
      if (activeScopeRef.current !== requestScope || controller.signal.aborted) return
      const nextErr = err instanceof Error ? err : new Error(String(err))
      setExtraState(prev => ({
        scopeKey: requestScope,
        pages: prev.scopeKey === requestScope ? prev.pages : [],
        fetching: false,
        error: nextErr,
      }))
    } finally {
      if (abortRef.current === controller) {
        abortRef.current = null
      }
      setExtraState(prev =>
        prev.scopeKey === requestScope && prev.fetching ? { ...prev, fetching: false } : prev,
      )
    }
  }, [guard, isEnabled, isFetchingNextPage, lastPage, limit, name, namespace, trimmedQ, type])

  const error = firstPageQuery.error ?? nextPageError

  return {
    ...firstPageQuery,
    error,
    isError: firstPageQuery.isError || Boolean(nextPageError),
    data: pages ? { pages } : undefined,
    hasNextPage,
    fetchNextPage,
    isFetchingNextPage,
    support,
    upgrade,
  }
}
