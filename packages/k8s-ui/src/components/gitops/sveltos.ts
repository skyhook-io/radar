import type { GitOpsRow } from './GitOpsTableView'
import type { ResourceCoverage } from '../../types/resource-coverage'
import { apiVersionToGroup } from '../../utils/navigation'
import { pluralize } from '../../utils/pluralize'

export const SVELTOS_CONFIG_GROUP = 'config.projectsveltos.io'
export const SVELTOS_CLUSTER_GROUP = 'lib.projectsveltos.io'
export const SVELTOS_CAPI_GROUP = 'cluster.x-k8s.io'
export const SVELTOS_DRY_RUN_MESSAGE = 'mode is DryRun. Nothing is reconciled'
const PAUSED = 'profile.projectsveltos.io/paused'
const CLEANUP_STATUSES = new Set(['Removing', 'AgentRemoving', 'Removed'])
// Sveltos writes a dry run's plan to ClusterReport, not to the ClusterSummary,
// so "nothing applied" is the only thing the summary itself proves.
const DRY_RUN_LABEL = 'Dry run · nothing applied'

export type SveltosTargetState =
  | 'failed' | 'conflict' | 'wouldConflict' | 'blocked' | 'provisioning' | 'waiting' | 'previous' | 'not-started'
  | 'unknown' | 'paused' | 'dry-run' | 'delivered'

// Worst first: the order targets are listed in and the state a profile row
// reports for the board.
export const SVELTOS_TARGET_STATE_ORDER: readonly SveltosTargetState[] = [
  'failed', 'conflict', 'wouldConflict', 'blocked', 'provisioning', 'waiting', 'previous', 'not-started', 'unknown', 'paused', 'dry-run', 'delivered',
]
export const sveltosTargetStateRank = (state: SveltosTargetState | 'cleanup') =>
  state === 'cleanup' ? SVELTOS_TARGET_STATE_ORDER.length : SVELTOS_TARGET_STATE_ORDER.indexOf(state)

export const SVELTOS_TARGET_LABEL: Record<SveltosTargetState, string> = {
  failed: 'Failed',
  conflict: 'In conflict',
  wouldConflict: 'Would conflict',
  blocked: 'Blocked',
  provisioning: 'In progress',
  waiting: 'Waiting for rollout',
  previous: 'Previous version',
  'not-started': 'Not started',
  unknown: 'Unknown',
  paused: 'Paused',
  'dry-run': 'Dry run',
  delivered: 'Delivered',
}

// The Sync bucket a profile counts in on the board's tiles and filters, so a
// failing profile is "Out of sync" beside Argo CD and Flux rows.
export function sveltosSyncBucket(state: SveltosTargetState | undefined): string {
  switch (state) {
    case 'failed': case 'conflict': case 'blocked': return 'OutOfSync'
    case 'provisioning': case 'waiting': case 'previous': case 'not-started': return 'Reconciling'
    case 'delivered': return 'Synced'
    case 'wouldConflict': case 'dry-run': return 'DryRun'
    default: return 'Unknown'
  }
}

interface SveltosMetadata {
  name: string
  namespace?: string
  uid?: string
  labels?: Record<string, string>
  annotations?: Record<string, string>
  creationTimestamp?: string
  deletionTimestamp?: string
}

export interface SveltosClusterRef {
  apiVersion: string
  kind: string
  namespace: string
  name: string
  uid?: string
}

interface SveltosProfileSpec {
  clusterSelector?: { matchLabels?: Record<string, string>; matchExpressions?: { key: string; operator: string; values?: string[] }[] }
  clusterRefs?: SveltosClusterRef[]
  setRefs?: string[]
  dependsOn?: string[]
  syncMode?: string
  maxUpdate?: number | string
  tier?: number
  helmCharts?: {
    chartName?: string
    repositoryURL?: string
    chartVersion?: string
    helmChartAction?: string
    releaseName?: string
    releaseNamespace?: string
  }[]
  policyRefs?: { kind?: string }[]
  kustomizationRefs?: { kind?: string }[]
}

export interface SveltosProfile {
  apiVersion: string
  kind: 'ClusterProfile' | 'Profile'
  metadata: SveltosMetadata
  spec?: SveltosProfileSpec
  status?: {
    matchingClusters?: SveltosClusterRef[]
    failedClusters?: { clusterRef: SveltosClusterRef; failureMessage: string }[]
    reconciliationSuspended?: boolean
    suspensionReason?: string
    updatingClusters?: { clusters?: SveltosClusterRef[]; hash?: string }
    updatedClusters?: { clusters?: SveltosClusterRef[]; hash?: string }
  }
}

interface SveltosDriftedResource {
  kind: string
  group?: string
  namespace?: string
  name: string
  detectedTime: string
}

interface SveltosFeature {
  featureID: string
  status?: string
  failureReason?: string
  failureMessage?: string
  consecutiveFailures?: number
  lastAppliedTime?: string
  driftHistory?: {
    lastDetectedTime: string
    resources?: SveltosDriftedResource[]
    truncated?: boolean
  }
}

type SveltosFeatureID = 'Helm' | 'Resources' | 'Kustomize'

interface SveltosHelmRelease {
  releaseName: string
  releaseNamespace: string
  status: string
  conflictMessage?: string
  failureMessage?: string
  chartVersion?: string
  latestVersion?: string
}

export interface SveltosClusterSummary {
  apiVersion: string
  kind: 'ClusterSummary'
  metadata: SveltosMetadata & { ownerReferences?: { apiVersion: string; kind: string; uid: string }[] }
  spec?: {
    clusterName: string
    clusterNamespace: string
    clusterType: 'Sveltos' | 'Capi'
    clusterProfileSpec?: SveltosProfileSpec
  }
  status?: {
    featureSummaries?: SveltosFeature[]
    helmReleaseSummaries?: SveltosHelmRelease[]
    dependencies?: string
    failureMessage?: string
    deployedGVKs?: { featureID: string; deployedGroupVersionKind?: string[] }[]
    reconciliationSuspended?: boolean
    suspensionReason?: string
  }
}

export interface SveltosCluster {
  apiVersion: string
  kind: 'SveltosCluster'
  metadata: SveltosMetadata
  spec?: { paused?: boolean; pullMode?: boolean; kubeconfigName?: string; workloadIdentity?: object }
  status?: {
    ready?: boolean
    connectionStatus?: string
    failureMessage?: string
    version?: string
    agentLastReportTime?: string
  }
}

export function isSveltosProfileKind(kind: string, group: string | undefined): boolean {
  return group === SVELTOS_CONFIG_GROUP && (kind === 'clusterprofiles' || kind === 'profiles')
}

export function isSveltosPaused(resource: SveltosProfile | SveltosClusterSummary): boolean {
  // Sveltos pauses on the annotation's presence, whatever its value.
  return resource.metadata.annotations?.[PAUSED] != null || resource.status?.reconciliationSuspended === true
}

export function sveltosModeNote(mode: string | undefined): string | undefined {
  if (mode === 'DryRun') return DRY_RUN_LABEL
  if (mode === 'OneTime') return 'OneTime: later spec changes are not applied'
}

export function sveltosConfiguredFeatures(spec: SveltosProfileSpec | undefined): SveltosFeatureID[] {
  const configured: SveltosFeatureID[] = []
  if (spec?.policyRefs?.length) configured.push('Resources')
  if (spec?.helmCharts?.length) configured.push('Helm')
  if (spec?.kustomizationRefs?.length) configured.push('Kustomize')
  return configured
}

export function sveltosFeatures(spec: SveltosProfileSpec | undefined, summary?: SveltosClusterSummary): SveltosFeature[] {
  const dryRun = spec?.syncMode === 'DryRun' || summary?.spec?.clusterProfileSpec?.syncMode === 'DryRun'
  const features = new Map(summary?.status?.featureSummaries?.map(feature => [
    feature.featureID,
    // Sveltos re-runs a dry run on every pass and never finishes it: Helm
    // reports this failure and raw objects stay Provisioning.
    dryRun && (feature.status === 'Provisioning' || (feature.status === 'Failed' && feature.failureMessage === SVELTOS_DRY_RUN_MESSAGE))
      ? { featureID: feature.featureID, status: 'Dry run' }
      : feature,
  ]))
  for (const featureID of sveltosConfiguredFeatures(spec)) {
    if (!features.has(featureID)) features.set(featureID, { featureID })
  }
  return [...features.values()]
}

export function sveltosClusterRef(kind: 'Cluster' | 'SveltosCluster', namespace: string, name: string): SveltosClusterRef {
  const group = kind === 'Cluster' ? SVELTOS_CAPI_GROUP : SVELTOS_CLUSTER_GROUP
  return { apiVersion: group + '/v1beta1', kind, namespace, name }
}

export function isSveltosClusterTarget(ref: SveltosClusterRef): boolean {
  const group = apiVersionToGroup(ref.apiVersion)
  return Boolean(ref.namespace && ref.name && (
    (ref.kind === 'SveltosCluster' && group === SVELTOS_CLUSTER_GROUP) ||
    (ref.kind === 'Cluster' && group === SVELTOS_CAPI_GROUP)
  ))
}

export function sveltosSummaryTarget(summary: SveltosClusterSummary): SveltosClusterRef | undefined {
  const spec = summary.spec
  if (!spec?.clusterName || !spec.clusterNamespace) return undefined
  if (spec.clusterType === 'Sveltos') {
    return sveltosClusterRef('SveltosCluster', spec.clusterNamespace, spec.clusterName)
  }
  if (spec.clusterType === 'Capi') {
    return sveltosClusterRef('Cluster', spec.clusterNamespace, spec.clusterName)
  }
}

export function sveltosTargetKey(ref: SveltosClusterRef): string {
  return JSON.stringify([apiVersionToGroup(ref.apiVersion), ref.kind, ref.namespace, ref.name])
}

export function indexSveltosSummaries(summaries: readonly SveltosClusterSummary[]): Map<string, SveltosClusterSummary[]> {
  const byOwner = new Map<string, SveltosClusterSummary[]>()
  for (const summary of summaries) {
    if (apiVersionToGroup(summary.apiVersion) !== SVELTOS_CONFIG_GROUP || summary.kind !== 'ClusterSummary') continue
    for (const owner of summary.metadata.ownerReferences ?? []) {
      if (!owner.uid || apiVersionToGroup(owner.apiVersion) !== SVELTOS_CONFIG_GROUP || (owner.kind !== 'ClusterProfile' && owner.kind !== 'Profile')) continue
      const owned = byOwner.get(owner.uid)
      if (owned) owned.push(summary)
      else byOwner.set(owner.uid, [summary])
    }
  }
  return byOwner
}

export function namespaceWasRead(coverage: ResourceCoverage | undefined, namespace: string): boolean {
  if (!coverage || coverage.status === 'unknown' || !namespace) return false
  const read = coverage.read
  if (read?.type === 'namespaces') return read.namespaces?.names?.includes(namespace) === true
  return read?.type === 'all_namespaces' && coverage.status === 'complete' && !coverage.narrowedBy?.length
}

export interface SveltosDrift {
  lastDetected: string
  resources: SveltosDriftedResource[]
  more: boolean
  // Sveltos reapplied the feature after the last detection and it is
  // Provisioned, so the drifted objects were put back.
  reconciled: boolean
}

// Sveltos keeps only the latest detection per object, so this says when drift
// was last seen and on what, never how often.
export function sveltosFeatureDrift(feature: SveltosFeature): SveltosDrift | undefined {
  const history = feature.driftHistory
  if (!history?.lastDetectedTime) return undefined
  return {
    lastDetected: history.lastDetectedTime,
    resources: history.resources ?? [],
    more: !!history.truncated,
    reconciled: feature.status === 'Provisioned' && Date.parse(feature.lastAppliedTime ?? '') >= Date.parse(history.lastDetectedTime),
  }
}

// A retry sets the feature back to Provisioning but keeps the last failure and
// its count, so a failing feature reads Provisioning for part of every retry.
export function sveltosFeatureFailed(feature: SveltosFeature): boolean {
  return feature.status === 'Failed' || feature.status === 'FailedNonRetriable' ||
    (feature.status === 'Provisioning' && !!feature.failureMessage && (feature.consecutiveFailures ?? 0) > 0)
}

// The API server stores an empty object or list where the profile had none,
// so the summary's copy of the spec is compared with those treated as absent.
function normalizeSpec(value: unknown): unknown {
  if (Array.isArray(value)) {
    const items = value.map(normalizeSpec)
    return items.length ? items : undefined
  }
  if (value && typeof value === 'object') {
    const entries = Object.entries(value).map(([key, item]) => [key, normalizeSpec(item)] as const).filter(([, item]) => item !== undefined)
    return entries.length ? Object.fromEntries(entries.sort(([a], [b]) => a.localeCompare(b))) : undefined
  }
  return value === null ? undefined : value
}

export type SveltosRolloutPosition = 'current' | 'previous' | 'waiting'

function sveltosMaxUpdate(profile: SveltosProfile): number {
  const maxUpdate = profile.spec?.maxUpdate
  if (typeof maxUpdate === 'number') return maxUpdate
  const percentage = maxUpdate?.match(/^(\d+)%?$/)?.[1]
  return percentage ? Math.ceil(Number(percentage) * (profile.status?.matchingClusters?.length ?? 0) / 100) : 0
}

// Where a target stands against the profile's current spec. A ClusterSummary
// holds a copy of the spec it was last updated to, so a copy that differs from
// the profile means the summary still reflects the previous spec. Throttling
// requires a full wave and a target outside both rollout lists.
export function sveltosRolloutPosition(profile: SveltosProfile, ref: SveltosClusterRef, summary: SveltosClusterSummary | undefined): SveltosRolloutPosition | undefined {
  if (profile.spec?.syncMode === 'OneTime') return undefined
  const status = profile.status
  const key = sveltosTargetKey(ref)
  const listed = (clusters: SveltosClusterRef[] | undefined) => (clusters ?? []).some(cluster => sveltosTargetKey(cluster) === key)
  const updating = status?.updatingClusters?.clusters ?? []
  const limit = sveltosMaxUpdate(profile)
  const throttled = limit > 0 && updating.length >= limit && !listed(updating) && !listed(status?.updatedClusters?.clusters) &&
    !isSveltosPaused(profile) && (!summary || !isSveltosPaused(summary))
  if (throttled) return 'waiting'
  const copy = summary?.spec?.clusterProfileSpec
  if (!copy) return undefined
  return JSON.stringify(normalizeSpec(copy)) === JSON.stringify(normalizeSpec(profile.spec)) ? 'current' : 'previous'
}

export interface SveltosTargetDelivery {
  ref: SveltosClusterRef
  state: SveltosTargetState | 'cleanup'
  summary?: SveltosClusterSummary
  features: SveltosFeature[]
  absence?: 'not-started' | 'unknown' | 'paused'
  profileFailure?: string
  needsAttention: boolean
  delivered: boolean
  /** For a target waiting for rollout: the clusters Sveltos is updating now. */
  rolloutWave?: SveltosClusterRef[]
}

// Why the row has its state, taken from the evidence that decided it. Full
// controller output stays in the expanded facts.
export function sveltosTargetReason(row: SveltosTargetDelivery, loading = false): string | undefined {
  const status = row.summary?.status
  const releases = status?.helmReleaseSummaries ?? []
  if (row.state === 'failed') {
    if (row.profileFailure) return row.profileFailure
    if (status?.failureMessage) return status.failureMessage
    const release = releases.find(release => release.failureMessage)
    if (release) return `${release.releaseNamespace}/${release.releaseName}: ${release.failureMessage}`
    const feature = row.features.find(sveltosFeatureFailed)
    if (feature) return `${feature.featureID}: ${feature.failureMessage || feature.failureReason || feature.status}`
  }
  if (row.state === 'conflict' || row.state === 'wouldConflict') {
    const conflict = releases.find(release => release.status === 'Conflict')
    if (conflict) return `${conflict.releaseNamespace}/${conflict.releaseName}: ${conflict.conflictMessage || 'claimed by another profile'}`
  }
  if (row.state === 'blocked') return status?.dependencies
  if (row.state === 'waiting' && row.rolloutWave?.length) {
    return `Waiting for a rollout slot: Sveltos is updating ${row.rolloutWave.map(ref => ref.name).join(', ')}`
  }
  if (!row.summary) {
    if (loading) return 'Checking for a ClusterSummary…'
    if (row.absence === 'not-started') return 'No ClusterSummary yet'
    if (row.absence === 'paused') return 'Paused before Sveltos evaluated this cluster'
    return 'Radar could not verify whether this namespace has a ClusterSummary'
  }
  if (row.state === 'unknown') return 'Delivery status not reported'
}

export function readSveltosDelivery(
  profile: SveltosProfile,
  summariesByOwner?: ReadonlyMap<string, readonly SveltosClusterSummary[]>,
  coverage?: ResourceCoverage,
) {
  const owned = profile.metadata.uid ? summariesByOwner?.get(profile.metadata.uid) ?? [] : []
  const paused = isSveltosPaused(profile)
  const targetsNotEvaluated = paused && profile.status?.matchingClusters == null
  const targets = new Map((profile.status?.matchingClusters ?? []).map(ref => [sveltosTargetKey(ref), ref]))
  const profileFailures = new Map((profile.status?.failedClusters ?? []).flatMap(({ clusterRef, failureMessage }) => {
    const key = sveltosTargetKey(clusterRef)
    const target = targets.get(key)
    return target && (!clusterRef.uid || !target.uid || clusterRef.uid === target.uid) ? [[key, failureMessage] as const] : []
  }))
  const byTarget = new Map<string, SveltosClusterSummary>()
  const cleanup: { ref: SveltosClusterRef; summary: SveltosClusterSummary; unmatched: boolean }[] = []
  for (const summary of owned) {
    if (profile.kind === 'Profile' && summary.metadata.namespace !== profile.metadata.namespace) continue
    const ref = sveltosSummaryTarget(summary)
    if (!ref) continue
    const key = sveltosTargetKey(ref)
    const unmatched = !targetsNotEvaluated && !targets.has(key)
    const cleaning = !!summary.metadata.deletionTimestamp || summary.status?.featureSummaries?.some(feature => CLEANUP_STATUSES.has(feature.status ?? ''))
    if (unmatched || cleaning) cleanup.push({ ref, summary, unmatched })
    if (!targets.has(key)) continue
    const current = byTarget.get(key)
    if (!current || (current.metadata.deletionTimestamp && !summary.metadata.deletionTimestamp)) byTarget.set(key, summary)
  }

  const dryRun = profile.spec?.syncMode === 'DryRun'
  const counts = { delivered: 0, failed: 0, conflict: 0, wouldConflict: 0, blocked: 0, provisioning: 0, waiting: 0, previous: 0, 'not-started': 0, unknown: 0, paused: 0, 'dry-run': 0 }
  const unordered = Array.from(targets, ([key, ref]): SveltosTargetDelivery => {
    const summary = byTarget.get(key)
    const features = summary ? sveltosFeatures(profile.spec, summary) : []
    const profileFailure = profileFailures.get(key)
    const absence = summary ? undefined : !namespaceWasRead(coverage, ref.namespace) ? 'unknown' : paused ? 'paused' : 'not-started'
    const releases = summary?.status?.helmReleaseSummaries ?? []
    const conflicts = releases.filter(release => release.status === 'Conflict')
    const failed = !!profileFailure || !!summary?.status?.failureMessage || releases.some(release => !!release.failureMessage) ||
      features.some(feature => sveltosFeatureFailed(feature) && !(
        feature.featureID === 'Helm' && conflicts.some(release => release.conflictMessage && feature.failureMessage?.trim() ===
          `cannot manage chart ${release.releaseNamespace}/${release.releaseName}. ${release.conflictMessage}.`)
      ))
    const targetDryRun = dryRun || summary?.spec?.clusterProfileSpec?.syncMode === 'DryRun'
    const position = paused ? undefined : sveltosRolloutPosition(profile, ref, summary)
    const state: SveltosTargetState | 'cleanup' = failed ? 'failed'
      : conflicts.length ? (targetDryRun ? 'wouldConflict' : 'conflict')
      : position === 'waiting' ? 'waiting'
      : absence ? absence
      : summary?.metadata.deletionTimestamp || features.some(feature => CLEANUP_STATUSES.has(feature.status ?? '')) ? 'cleanup'
      : features.some(feature => feature.status === 'Blocked') ? 'blocked'
      : features.some(feature => feature.status === 'Provisioning') ? 'provisioning'
      : position === 'previous' ? 'previous'
      : targetDryRun ? 'dry-run'
      : features.length > 0 && features.every(feature => feature.status === 'Provisioned') ? 'delivered'
      : 'unknown'
    if (state !== 'cleanup') counts[state]++
    return {
      ref, state, summary, features, absence, profileFailure, needsAttention: failed || conflicts.length > 0, delivered: state === 'delivered',
      rolloutWave: state === 'waiting' ? profile.status?.updatingClusters?.clusters : undefined,
    }
  })
  const rows = unordered.sort((a, b) => sveltosTargetStateRank(a.state) - sveltosTargetStateRank(b.state) || a.ref.name.localeCompare(b.ref.name))
  const worst = rows.find(row => row.state !== 'cleanup')?.state as SveltosTargetState | undefined
  const partial = rows.some(row => !namespaceWasRead(coverage, row.ref.namespace))
  const { delivered, failed, conflict, wouldConflict, blocked, provisioning, unknown } = counts
  const total = rows.length
  const bound = (count: number) => `${partial && count < total ? '≥' : ''}${count}`
  const failureLabel = dryRun ? (failed === 1 ? 'needs attention' : 'need attention') : 'failed'
  const label = [
    targetsNotEvaluated ? 'Paused · targets not evaluated'
      : dryRun ? DRY_RUN_LABEL
      : total === 0 ? 'No matching clusters'
      : partial && delivered === 0 ? 'Delivery count unknown'
      : `${bound(delivered)}/${total} delivered`,
    failed > 0 && `${bound(failed)} ${failureLabel}`,
    conflict > 0 && `${bound(conflict)} in conflict`,
    wouldConflict > 0 && `${bound(wouldConflict)} would conflict`,
    blocked > 0 && `${bound(blocked)} blocked`,
    provisioning > 0 && `${bound(provisioning)} in progress`,
    counts.waiting > 0 && `${counts.waiting} waiting for rollout`,
    counts.previous > 0 && `${counts.previous} on previous version`,
    counts['not-started'] > 0 && `${counts['not-started']} not started`,
    unknown > 0 && `${unknown} unknown`,
    counts.paused > 0 && `${counts.paused} paused`,
    !dryRun && counts['dry-run'] > 0 && `${counts['dry-run']} in dry run`,
    cleanup.length > 0 && pluralize(cleanup.length, 'cleanup record'),
    paused && !targetsNotEvaluated && counts.paused === 0 && 'Paused',
  ].filter(Boolean).join(' · ')
  const waveKeys = new Set((profile.status?.updatingClusters?.clusters ?? []).map(sveltosTargetKey))
  const failingWave = counts.waiting > 0 ? rows.filter(row => row.state === 'failed' && waveKeys.has(sveltosTargetKey(row.ref))) : []
  const haltedBy = failingWave.length === waveKeys.size ? failingWave.map(row => row.ref) : []
  return {
    rows, cleanup, label, targetsNotEvaluated, rolloutHaltedBy: haltedBy, failedTargets: failed, attentionTargets: failed + conflict + wouldConflict,
    worst: targetsNotEvaluated ? undefined : worst,
    lastApplied: rows.flatMap(row => row.features.map(feature => feature.lastAppliedTime ?? ''))
      .reduce((latest, time) => (Date.parse(time) || 0) > (Date.parse(latest) || 0) ? time : latest, ''),
  }
}

function normalizeSveltos(
  resource: SveltosProfile,
  kindName: 'clusterprofiles' | 'profiles',
  delivery: ReturnType<typeof readSveltosDelivery>,
): GitOpsRow {
  const { metadata, spec } = resource
  const chart = spec?.helmCharts?.[0]
  const references = [...(spec?.policyRefs ?? []), ...(spec?.kustomizationRefs ?? [])]
  const configRefs = references.filter(ref => ref.kind === 'ConfigMap' || ref.kind === 'Secret').length
  const source = chart?.repositoryURL || (!chart && configRefs > 0 ? `${pluralize(configRefs, 'referenced ConfigMap/Secret', 'referenced ConfigMaps/Secrets')}` : '')
  return {
    id: `sveltos/${kindName}/${metadata.namespace ?? ''}/${metadata.name}`,
    mode: 'applications',
    tool: 'sveltos',
    kindName,
    kind: resource.kind,
    group: SVELTOS_CONFIG_GROUP,
    name: metadata.name,
    namespace: metadata.namespace ?? '',
    project: '',
    labels: metadata.labels ?? {},
    sync: delivery.label,
    sveltosFailedTargets: delivery.attentionTargets,
    // A dry run applies nothing, so only a problem it found outranks its mode.
    sveltosState: spec?.syncMode === 'DryRun' && delivery.worst !== 'failed' && delivery.worst !== 'wouldConflict' ? 'dry-run' : delivery.worst,
    health: '',
    suspended: isSveltosPaused(resource),
    repository: source.includes('{{') ? 'repository set per cluster' : source,
    targetRevision: chart?.chartVersion?.includes('{{') ? 'version set per cluster' : chart?.chartVersion ?? '',
    path: '',
    chart: chart?.chartName?.includes('{{') ? 'chart set per cluster' : chart?.chartName ?? '',
    destination: delivery.targetsNotEvaluated ? '—' : pluralize(delivery.rows.length, 'cluster'),
    destinationNamespace: '',
    createdAt: metadata.creationTimestamp ?? '',
    lastSync: delivery.lastApplied,
    autoSync: false,
    terminating: !!metadata.deletionTimestamp,
    terminationStartedAt: metadata.deletionTimestamp,
    raw: resource,
  }
}

export function normalizeSveltosClusterProfile(
  profile: SveltosProfile,
  summariesByOwner?: ReadonlyMap<string, readonly SveltosClusterSummary[]>,
  coverage?: ResourceCoverage,
): GitOpsRow {
  return normalizeSveltos(profile, 'clusterprofiles', readSveltosDelivery(profile, summariesByOwner, coverage))
}

export function normalizeSveltosProfile(
  profile: SveltosProfile,
  summariesByOwner?: ReadonlyMap<string, readonly SveltosClusterSummary[]>,
  coverage?: ResourceCoverage,
): GitOpsRow {
  return normalizeSveltos(profile, 'profiles', readSveltosDelivery(profile, summariesByOwner, coverage))
}

export function firstSveltosReasonLine(text: string | undefined): string | undefined {
  return text?.split('\n').find(line => line.trim())?.trim()
}

/**
 * A profile's table row as some of its targets see it, for a page about one
 * cluster. Delivery is still read across the whole profile, because a staged
 * rollout decides one target's state from the others; the row then reports
 * only these targets (keys from `sveltosTargetKey`). Undefined when the
 * profile neither targets nor is cleaning up any of them, including a paused
 * profile whose targets Sveltos never evaluated.
 */
export function normalizeSveltosForTargets(
  profile: SveltosProfile,
  targets: ReadonlySet<string>,
  summariesByOwner?: ReadonlyMap<string, readonly SveltosClusterSummary[]>,
  coverage?: ResourceCoverage,
): GitOpsRow | undefined {
  const delivery = readSveltosDelivery(profile, summariesByOwner, coverage)
  const rows = delivery.rows.filter(row => targets.has(sveltosTargetKey(row.ref)))
  if (rows.length === 0) return undefined
  const row = normalizeSveltos(profile, profile.kind === 'ClusterProfile' ? 'clusterprofiles' : 'profiles', delivery)
  const current = rows.filter(row => row.state !== 'cleanup')
  const worst = current[0]?.state as SveltosTargetState | undefined
  const label = (target: SveltosTargetDelivery) => target.state === 'cleanup' ? 'Cleaning up' : SVELTOS_TARGET_LABEL[target.state]
  const reason = rows.length === 1 ? firstSveltosReasonLine(sveltosTargetReason(rows[0])) : undefined
  return {
    ...row,
    sync: [...new Set(rows.map(label))].join(' · ') + (reason ? ` · ${reason}` : ''),
    sveltosFailedTargets: current.filter(target => ['failed', 'conflict', 'wouldConflict'].includes(target.state)).length,
    sveltosState: profile.spec?.syncMode === 'DryRun' && worst !== 'failed' && worst !== 'wouldConflict' ? 'dry-run' : worst,
    destination: rows.map(target => `${target.ref.namespace}/${target.ref.name}`).join(', '),
    lastSync: rows.flatMap(target => target.features.map(feature => feature.lastAppliedTime ?? ''))
      .reduce((latest, time) => (Date.parse(time) || 0) > (Date.parse(latest) || 0) ? time : latest, ''),
  }
}
