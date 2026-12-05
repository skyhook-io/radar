import type { ResourceCoverage } from '../../types/resource-coverage'
import { apiVersionToGroup } from '../../utils/navigation'
import {
  namespaceWasRead, readSveltosDelivery, sveltosTargetKey, sveltosTargetStateRank,
  SVELTOS_CAPI_GROUP, SVELTOS_TARGET_LABEL, SVELTOS_TARGET_STATE_ORDER,
  type SveltosCluster, type SveltosClusterRef, type SveltosClusterSummary, type SveltosProfile, type SveltosTargetDelivery,
} from './sveltos'

export interface SveltosProfileCoverage {
  clusterProfiles?: ResourceCoverage
  profiles?: ResourceCoverage
  summaries?: ResourceCoverage
}

type SveltosSummaryIndex = ReadonlyMap<string, readonly SveltosClusterSummary[]>

export interface SveltosClusterProfileRow {
  profile: SveltosProfile
  delivery: SveltosTargetDelivery
}

export interface SveltosClusterRow {
  ref: SveltosClusterRef
  registration?: SveltosCluster
  profileCount: number
  profilesIncomplete: boolean
  deliveryLabel: string
  hasDeliveryProblem: boolean
}

export function sveltosClusterConnection(registration: SveltosCluster | undefined) {
  const status = registration?.status
  // Sveltos omits a false Ready value when it serializes the status.
  const readiness = status?.ready ?? (status?.failureMessage ? false : undefined)
  const disconnected = status?.connectionStatus === 'Down' || readiness === false
  const ready = readiness === true && !disconnected
  return { disconnected, ready, readiness, reason: disconnected ? status?.failureMessage : undefined }
}

export function sveltosClusterReadGaps(coverage: SveltosProfileCoverage, namespace: string) {
  const clusterProfiles = coverage.clusterProfiles !== undefined && coverage.clusterProfiles.status !== 'complete'
  const profiles = coverage.profiles !== undefined && !namespaceWasRead(coverage.profiles, namespace)
  const summaries = coverage.summaries !== undefined && !namespaceWasRead(coverage.summaries, namespace)
  return { clusterProfiles, profiles, summaries }
}

function indexProfiles(
  profiles: readonly SveltosProfile[], summaries: SveltosSummaryIndex, coverage?: ResourceCoverage,
) {
  const byTarget = new Map<string, SveltosClusterProfileRow[]>()
  for (const profile of profiles) {
    for (const delivery of readSveltosDelivery(profile, summaries, coverage).rows) {
      const key = sveltosTargetKey(delivery.ref)
      const rows = byTarget.get(key)
      const row = { profile, delivery }
      if (rows) rows.push(row)
      else byTarget.set(key, [row])
    }
  }
  return byTarget
}

export function sveltosProfilesForCluster(
  ref: SveltosClusterRef, profiles: readonly SveltosProfile[], summaries: SveltosSummaryIndex, coverage?: ResourceCoverage,
): SveltosClusterProfileRow[] {
  const key = sveltosTargetKey(ref)
  const rows = profiles.flatMap(profile => {
    const delivery = readSveltosDelivery(profile, summaries, coverage).rows.find(row => sveltosTargetKey(row.ref) === key)
    return delivery ? [{ profile, delivery }] : []
  })
  return rows.sort((a, b) => sveltosTargetStateRank(a.delivery.state) - sveltosTargetStateRank(b.delivery.state)
    || a.profile.metadata.name.localeCompare(b.profile.metadata.name) || a.profile.kind.localeCompare(b.profile.kind))
}

function deliveryRollup(rows: SveltosClusterProfileRow[], incomplete: boolean): string {
  const counts = new Map<SveltosTargetDelivery['state'], number>()
  for (const { delivery } of rows) counts.set(delivery.state, (counts.get(delivery.state) ?? 0) + 1)
  if (!counts.size) return incomplete ? 'Unknown' : '—'
  return ([...SVELTOS_TARGET_STATE_ORDER, 'cleanup'] as const).flatMap(state => {
    const count = counts.get(state)
    if (!count) return []
    const label = state === 'cleanup' ? 'cleaning up' : SVELTOS_TARGET_LABEL[state].toLowerCase()
    return [`${incomplete && state !== 'unknown' ? '≥' : ''}${count} ${label}`]
  }).join(' · ')
}

export function buildSveltosClusterRows(
  clusters: readonly SveltosCluster[], profiles: readonly SveltosProfile[], summaries: SveltosSummaryIndex,
  coverage: SveltosProfileCoverage,
): SveltosClusterRow[] {
  const byTarget = indexProfiles(profiles, summaries, coverage.summaries)
  const targets = new Map<string, { ref: SveltosClusterRef; registration?: SveltosCluster }>()
  for (const registration of clusters) {
    const { namespace, name } = registration.metadata
    if (!namespace) continue
    const ref = { apiVersion: registration.apiVersion, kind: registration.kind, namespace, name }
    targets.set(sveltosTargetKey(ref), { ref, registration })
  }
  for (const [key, rows] of byTarget) {
    const { ref } = rows[0].delivery
    if (ref.kind === 'Cluster' && apiVersionToGroup(ref.apiVersion) === SVELTOS_CAPI_GROUP && ref.namespace && ref.name) {
      targets.set(key, { ref })
    }
  }

  const result = Array.from(targets, ([key, target]): SveltosClusterRow => {
    const rows = byTarget.get(key) ?? []
    const gaps = sveltosClusterReadGaps(coverage, target.ref.namespace)
    const profilesIncomplete = gaps.clusterProfiles || gaps.profiles
    return {
      ...target,
      profileCount: rows.length,
      profilesIncomplete,
      deliveryLabel: deliveryRollup(rows, profilesIncomplete || gaps.summaries),
      hasDeliveryProblem: rows.some(({ delivery }) => ['failed', 'conflict', 'blocked'].includes(delivery.state)),
    }
  })
  const rank = (row: SveltosClusterRow) => sveltosClusterConnection(row.registration).disconnected ? 0 : row.hasDeliveryProblem ? 1 : 2
  return result.sort((a, b) => rank(a) - rank(b) || a.ref.name.localeCompare(b.ref.name)
    || a.ref.namespace.localeCompare(b.ref.namespace) || a.ref.kind.localeCompare(b.ref.kind))
}

export function sveltosClusterConfigurationName(ref: Pick<SveltosClusterRef, 'kind' | 'name'>): string {
  return `${ref.kind === 'Cluster' ? 'capi' : 'sveltos'}--${ref.name}`
}

interface SveltosAppliedResource {
  kind: string
  group: string
  name: string
  namespace?: string
  lastAppliedTime?: string
  deploymentType?: string
}

interface SveltosAppliedChart {
  releaseName: string
  namespace?: string
  chartVersion: string
  repoURL: string
  lastAppliedTime: string | null
}

interface SveltosAppliedFeature {
  resources?: SveltosAppliedResource[]
  charts?: SveltosAppliedChart[]
}

export interface SveltosClusterConfiguration {
  apiVersion: string
  kind: 'ClusterConfiguration'
  metadata: { name: string; namespace: string }
  status?: {
    clusterProfileResources?: { clusterProfileName: string; Features?: SveltosAppliedFeature[] }[]
    profileResources?: { profileName: string; Features?: SveltosAppliedFeature[] }[]
  }
}

export interface SveltosAppliedGroup {
  kind: SveltosProfile['kind']
  name: string
  namespace: string
  resources: SveltosAppliedResource[]
  charts: SveltosAppliedChart[]
}

export function readSveltosAppliedGroups(configuration: SveltosClusterConfiguration): SveltosAppliedGroup[] {
  const groups = [
    ...(configuration.status?.clusterProfileResources ?? []).map(entry => ({
      kind: 'ClusterProfile' as const, name: entry.clusterProfileName, namespace: '', features: entry.Features,
    })),
    ...(configuration.status?.profileResources ?? []).map(entry => ({
      kind: 'Profile' as const, name: entry.profileName, namespace: configuration.metadata.namespace, features: entry.Features,
    })),
  ]
  return groups.map(({ features, ...profile }) => ({
    ...profile,
    resources: features?.flatMap(feature => feature.resources ?? []) ?? [],
    charts: features?.flatMap(feature => feature.charts ?? []) ?? [],
  }))
    .sort((a, b) => a.name.localeCompare(b.name) || a.kind.localeCompare(b.kind))
}
