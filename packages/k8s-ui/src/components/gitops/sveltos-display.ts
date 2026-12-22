import type {
  SveltosDeliveryBucket,
  SveltosDetailRouteTarget,
  SveltosHelmChartSummary,
  SveltosPage,
  SveltosPauseOutcome,
  SveltosPendingFeature,
  SveltosPendingItem,
  SveltosProfileDetail,
  SveltosProfileSummary,
  SveltosRef,
  SveltosRegistrationRow,
  SveltosResourceFacts,
  SveltosTargetState,
} from '../../types/sveltos'
import type { GitOpsRow } from './GitOpsTableView'
import type { BadgeSeverity } from '../ui/Badge'
import type { StatusTone } from '../ui/status-tone'
import { pluralize } from '../../utils/pluralize'
import { validateRFC1123Label, validateRFC1123Subdomain } from '../../utils/validators'
import { formatKubernetesLabelSelector } from '../resources/resource-utils-calico'

export const SVELTOS_CONFIG_GROUP = 'config.projectsveltos.io'
export const SVELTOS_CLUSTER_GROUP = 'lib.projectsveltos.io'
export const SVELTOS_CAPI_GROUP = 'cluster.x-k8s.io'
export const SVELTOS_PAUSE_ANNOTATION = 'profile.projectsveltos.io/paused'

export function formatSveltosAppliedSummary(resourcesCount: number, chartsCount: number): string {
  return [
    chartsCount > 0 && pluralize(chartsCount, 'Helm release'),
    resourcesCount > 0 && pluralize(resourcesCount, 'object'),
  ].filter(Boolean).join(' · ')
}

export function sveltosPageTruncated(page: SveltosPage<unknown> | undefined): boolean {
  return page !== undefined && page.items.length < page.total
}

export function sveltosPauseOutcomeMessage(pause: boolean, outcome: SveltosPauseOutcome['outcome']): string {
  if (outcome === 'already_in_desired_state') {
    return pause ? 'The pause annotation was already set.' : 'The pause annotation was already absent.'
  }
  return pause ? 'Pause annotation set.' : 'Pause annotation removed.'
}

export function applySveltosPauseReadback<T extends SveltosProfileSummary>(row: T, fresh: SveltosProfileSummary): T {
  if (row.kind !== fresh.kind || row.namespace !== fresh.namespace || row.name !== fresh.name || row.uid !== fresh.uid || row.generation !== fresh.generation) return row
  return {
    ...row,
    resourceVersion: fresh.resourceVersion,
    paused: fresh.paused,
    pauseAnnotationPresent: fresh.pauseAnnotationPresent,
    pauseState: fresh.pauseState,
    reconciliationLabel: fresh.reconciliationLabel,
    delivery: row.delivery?.scope === 'all' && fresh.delivery?.scope === 'all' ? fresh.delivery : row.delivery,
  }
}

export const SVELTOS_PROBLEM_STATES: ReadonlySet<SveltosTargetState> = new Set([
  'failed',
  'conflict',
  'would_conflict',
  'blocked',
])

export const SVELTOS_STATE_ORDER: readonly SveltosTargetState[] = [
  'failed',
  'conflict',
  'would_conflict',
  'blocked',
  'provisioning',
  'waiting',
  'not_started',
  'unknown',
  'paused',
  'dry_run',
  'delivered',
]

export const SVELTOS_STATE_LABEL: Record<SveltosTargetState, string> = {
  failed: 'Failed',
  conflict: 'In conflict',
  would_conflict: 'Would conflict',
  blocked: 'Blocked',
  provisioning: 'In progress',
  waiting: 'Waiting for rollout',
  'not_started': 'Not started',
  unknown: 'Unknown',
  paused: 'Paused',
  'dry_run': 'Dry run',
  delivered: 'Delivered',
  cleanup: 'Cleaning up',
}

// Color marks what needs attention. A dry run is the operator's choice and reads
// as neutral. A pause reads as info, like a suspended Argo CD or Flux object, and
// so do provisioning and waiting for a rollout slot, which are in-flight progress.
export const SVELTOS_STATE_TONE: Record<SveltosTargetState, { badge: BadgeSeverity; dot: StatusTone }> = {
  failed: { badge: 'error', dot: 'unhealthy' },
  conflict: { badge: 'error', dot: 'unhealthy' },
  would_conflict: { badge: 'warning', dot: 'degraded' },
  blocked: { badge: 'warning', dot: 'degraded' },
  provisioning: { badge: 'info', dot: 'neutral' },
  waiting: { badge: 'info', dot: 'neutral' },
  'not_started': { badge: 'neutral', dot: 'unknown' },
  unknown: { badge: 'neutral', dot: 'unknown' },
  paused: { badge: 'info', dot: 'neutral' },
  'dry_run': { badge: 'neutral', dot: 'unknown' },
  delivered: { badge: 'success', dot: 'healthy' },
  cleanup: { badge: 'warning', dot: 'degraded' },
}

export function isSveltosProfileKind(kind: string, group: string | undefined): boolean {
  return group === SVELTOS_CONFIG_GROUP && (kind === 'clusterprofiles' || kind === 'profiles')
}

export function sveltosRollupSyncBucket(
  bucket: SveltosDeliveryBucket,
): 'Failed' | 'Warning' | 'Reconciling' | 'Paused' | 'DryRun' | 'NoTargets' | 'Synced' | 'Unknown' {
  switch (bucket) {
    case 'failed':
      return 'Failed'
    case 'warning':
      return 'Warning'
    case 'progressing':
      return 'Reconciling'
    case 'paused':
      return 'Paused'
    case 'dry_run':
      return 'DryRun'
    case 'delivered':
      return 'Synced'
    case 'no_targets':
      return 'NoTargets'
    default:
      return 'Unknown'
  }
}

export const SVELTOS_DELIVERY_BUCKET_RANK: Record<SveltosDeliveryBucket, number> = {
  failed: 0,
  warning: 1,
  progressing: 2,
  paused: 3, dry_run: 3, unknown: 3,
  delivered: 4, no_targets: 4,
}

export function sveltosRegistrationHasDeliveryProblem(
  row: Pick<SveltosRegistrationRow, 'delivery'>,
): boolean {
  return row.delivery?.bucket === 'failed' || row.delivery?.bucket === 'warning'
}

export function sveltosOverviewToGitOpsRow(profile: SveltosProfileSummary): GitOpsRow {
  const kindName = profile.kind === 'ClusterProfile' ? 'clusterprofiles' : 'profiles'
  const delivery = profile.delivery
  const targetTotal = delivery?.counts.total
  return {
    id: `sveltos/${kindName}/${profile.namespace}/${profile.name}`,
    mode: 'applications',
    tool: 'sveltos',
    kindName,
    kind: profile.kind,
    group: SVELTOS_CONFIG_GROUP,
    name: profile.name,
    namespace: profile.namespace,
    project: '',
    labels: profile.labels ?? {},
    sync: delivery?.breakdown || delivery?.badgeLabel || '',
    delivery,
    profileRollout: profile.profileRollout,
    pauseIntent: profile.pauseAnnotationPresent,
    health: '',
    suspended: profile.paused,
    repository: (profile.source?.label || profile.source?.repositoryURL || '').trim(),
    targetRevision: profile.source?.chartVersion ?? '',
    path: '',
    chart: profile.source?.chartName ?? '',
    destination: profile.targetsNotEvaluated || targetTotal === undefined
      ? '—'
      : pluralize(targetTotal, 'cluster'),
    destinationNamespace: '',
    createdAt: profile.creationTimestamp ?? '',
    lastSync: delivery?.lastAppliedTime ?? '',
    autoSync: false,
    terminating: Boolean(profile.deletionTimestamp),
    terminationStartedAt: profile.deletionTimestamp || undefined,
    raw: profile,
  }
}

export function mergeSveltosTargetPages<
  P extends { targets?: { items: readonly { ref: SveltosRef }[]; total: number; reset?: boolean } },
>(pages: readonly P[] | undefined) {
  const detail = pages?.at(-1)
  const targets: NonNullable<P['targets']>['items'][number][] = []
  if (!pages || !detail) return { detail, targets, targetsTotal: 0, pageReset: false }

  let start = pages.length - 1
  while (start > 0 && !pages[start].targets?.reset) start--
  const seen = new Set<string>()
  for (const page of pages.slice(start)) {
    for (const target of page.targets?.items ?? []) {
      const key = sveltosClusterKey(target.ref)
      if (seen.has(key)) continue
      seen.add(key)
      targets.push(target)
    }
  }
  const latest = detail.targets
  return { detail, targets, targetsTotal: latest?.total, pageReset: Boolean(latest?.reset) }
}

export function sveltosClusterKey(ref: Pick<SveltosRef, 'group' | 'kind' | 'namespace' | 'name'>): string {
  return JSON.stringify([ref.group, ref.kind, ref.namespace, ref.name])
}

export function formatSveltosTargetParam(ref: Pick<SveltosRef, 'kind' | 'namespace' | 'name'>): string {
  return `${sveltosClusterType(ref)}/${ref.namespace}/${ref.name}`
}

export function sveltosTargetLabel(ref: Pick<SveltosRef, 'kind' | 'namespace' | 'name'>, displayName?: string): string {
  const name = [ref.namespace, ref.name].filter(Boolean).join('/')
  const registration = ref.kind === 'Cluster' ? `${name} (Cluster API)` : name
  return displayName && displayName !== name ? `${displayName} · ${registration}` : registration
}

export function parseSveltosTargetParam(raw: string | null | undefined) {
  const parts = raw?.trim().split('/')
  if (parts?.length !== 3) return undefined
  const [prefix, namespace, name] = parts
  const type = prefix.toLowerCase()
  if (type !== 'sveltos' && type !== 'capi') return undefined
  if (!validateRFC1123Label(namespace).valid || !validateRFC1123Subdomain(name).valid) return undefined

  const ref = {
    group: type === 'capi' ? SVELTOS_CAPI_GROUP : SVELTOS_CLUSTER_GROUP,
    kind: type === 'capi' ? 'Cluster' as const : 'SveltosCluster' as const,
    namespace,
    name,
  }
  return { ...ref, key: formatSveltosTargetParam(ref) }
}

export function sveltosProfileApiPath(kind: string, namespace: string, name: string): string {
  const segment = kind.toLowerCase() === 'clusterprofile' || kind.toLowerCase() === 'clusterprofiles'
    ? 'clusterprofiles'
    : 'profiles'
  const ns = segment === 'clusterprofiles' ? '_' : namespace
  return `/sveltos/profiles/${encodeURIComponent(segment)}/${encodeURIComponent(ns)}/${encodeURIComponent(name)}`
}

export function sveltosClusterType(ref: Pick<SveltosRef, 'kind'>): 'sveltos' | 'capi' {
  return ref.kind === 'Cluster' ? 'capi' : 'sveltos'
}

export function sveltosClusterApiPath(type: 'sveltos' | 'capi' | string, namespace: string, name: string): string {
  const segment = type.toLowerCase() === 'capi' ? 'capi' : 'sveltos'
  return `/sveltos/clusters/${encodeURIComponent(segment)}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}`
}

export function isSveltosClusterTarget<T extends { group?: string; kind?: string; namespace?: string; name?: string }>(
  ref: T,
): ref is T & { kind: 'SveltosCluster' | 'Cluster'; namespace: string; name: string } {
  return Boolean(ref.namespace && ref.name && (
    (ref.kind === 'SveltosCluster' && ref.group === SVELTOS_CLUSTER_GROUP) ||
    (ref.kind === 'Cluster' && ref.group === SVELTOS_CAPI_GROUP)
  ))
}

export function sveltosConflictSubject(reason: string | undefined): string | undefined {
  return reason?.match(/^(.+): already managed by another profile$/)?.[1]
}

export function firstSveltosReasonLine(text: string | undefined): string | undefined {
  return text?.split('\n').find(part => part.trim())?.trim()
}

export const SVELTOS_REDUCED_TARGET_LIMIT = 10

export function summarizeSveltosFailure(text: string): string {
  return text
    .replace(/health check '[^']+' for feature \w+ failed: resource (\w+ [\w./-]+) is not healthy.*/i, '$1 failed its health check')
    .replace(/(?:chart=[^,]+,\s*releaseNamespace=[^,]+,\s*releaseName=[^:]+:\s*)?chart (["'])([^"']+)\1 matching ([^\s]+) not found.*/i, 'Chart $2 version $3 not found')
}

export function formatSveltosChartVersion(version: string | undefined): string | undefined {
  if (!version) return undefined
  return version.includes('{{') ? 'version set per cluster' : version
}

export function formatSveltosChartLabel(chart: SveltosHelmChartSummary): string {
  const repoPrefix = chart.repositoryName && chart.chartName && !chart.chartName.includes('/')
    ? `${chart.repositoryName}/${chart.chartName}`
    : chart.chartName || [chart.releaseNamespace, chart.releaseName].filter(Boolean).join('/')
  const version = formatSveltosChartVersion(chart.chartVersion)
  if (!version) return repoPrefix
  if (chart.chartVersion?.includes('{{')) {
    return repoPrefix ? `${repoPrefix} (${version})` : version
  }
  return [repoPrefix, version].filter(Boolean).join(' ')
}

export function formatSveltosCompactTargets(
  { specSummary: spec, envelopeTruncated }: Partial<Pick<SveltosProfileDetail, 'specSummary' | 'envelopeTruncated'>>,
): string | undefined {
  if (!spec) return undefined
  const selector = spec.clusterSelector
  const labels = (selector?.matchLabels?.items ?? []).map(({ key, value }) => [key, value] as const)
  const expressions = (selector?.matchExpressions?.items ?? []).map(({ key, operator, values }) => ({ key, operator, values: values?.items }))
  const total = (selector?.matchLabels?.total ?? labels.length) + (selector?.matchExpressions?.total ?? expressions.length)
  const shownLabels = labels.slice(0, 2)
  const shownExpressions = expressions.slice(0, 2 - shownLabels.length)
  const shown = shownLabels.length + shownExpressions.length
  const extra = total > shown ? ` +${total - shown}` : ''
  const selectorLabel = shown
    ? formatKubernetesLabelSelector({ matchLabels: Object.fromEntries(shownLabels), matchExpressions: shownExpressions }) + extra
    : total > 0 ? pluralize(total, 'selector rule') : undefined
  const refsTotal = spec.clusterRefs?.total ?? spec.clusterRefs?.items?.length ?? 0
  const firstSet = spec.setRefs?.items?.[0]
  const setsTotal = spec.setRefs?.total ?? spec.setRefs?.items?.length ?? 0
  const setLabel = firstSet
    ? `Set: ${firstSet}${setsTotal > 1 ? ` +${setsTotal - 1}` : ''}`
    : setsTotal > 0 ? pluralize(setsTotal, 'set') : undefined
  const summary = [selectorLabel, refsTotal > 0 ? pluralize(refsTotal, 'cluster ref') : undefined, setLabel]
    .filter(Boolean).join(' · ')
  return summary || (envelopeTruncated?.some(section => section.startsWith('specSummary.clusterSelector.'))
    ? 'List shortened'
    : undefined)
}

export function sveltosSyncModeLabel(syncMode: string | undefined): string | undefined {
  switch (syncMode) {
    case 'Continuous':
      return 'Continuous'
    case 'ContinuousWithDriftDetection':
      return 'Continuous, with drift detection'
    case 'OneTime':
      return 'One-time'
    case 'DryRun':
      return 'Dry run'
    case 'LeavePolicies':
      return 'Leave policies'
    default:
      return syncMode || undefined
  }
}

export function sveltosStopMatchingBehaviorLabel(behavior: string | undefined): string {
  if (!behavior || behavior === 'WithdrawPolicies') return 'Remove deployed objects (default)'
  if (behavior === 'LeavePolicies') return 'Leave deployed objects in place'
  return behavior
}

export function sveltosCleanupBehaviorLabel(behavior: string | undefined): string | undefined {
  if (!behavior) return undefined
  if (behavior === 'LeavePolicies') return 'Leaving deployed objects in place (LeavePolicies)'
  if (behavior === 'WithdrawPolicies') return 'Removing what this profile deployed'
  return behavior
}

export function sveltosActiveCleanupBehaviorLabel(record: {
  state?: SveltosTargetState
  recordedState?: SveltosTargetState
  cleaning?: boolean
  stopMatchingBehavior?: string
}): string | undefined {
  const state = record.recordedState ?? record.state
  if (!record.cleaning && state !== 'cleanup') return undefined
  if (state === 'dry_run' || state === 'would_conflict') return undefined
  return sveltosCleanupBehaviorLabel(record.stopMatchingBehavior)
}

interface SveltosClusterConnectionSummary {
  label: string
  severity: BadgeSeverity
  level: StatusTone
  known: boolean
}

export function isSveltosClusterNotConnected(cluster: Pick<SveltosRegistrationRow, 'ready' | 'connectionStatus'>): boolean {
  return cluster.connectionStatus === 'Down' || cluster.ready === false
}

export function sveltosClusterConnectionStatus(
  cluster: Pick<SveltosRegistrationRow, 'ref' | 'ready' | 'connectionStatus'>,
): SveltosClusterConnectionSummary {
  if (!cluster.ref.uid) {
    return { label: 'Unknown', severity: 'neutral', level: 'unknown', known: false }
  }
  if (cluster.connectionStatus === 'Down') {
    return { label: 'Disconnected', severity: 'error', level: 'unhealthy', known: true }
  }
  if (cluster.ready === false) {
    return { label: 'Not ready', severity: 'error', level: 'unhealthy', known: true }
  }
  if (cluster.ready === true) {
    return { label: 'Connected', severity: 'success', level: 'healthy', known: true }
  }
  return { label: 'Unknown', severity: 'neutral', level: 'unknown', known: false }
}

export function sveltosHeaderLink(facts: SveltosResourceFacts | undefined): {
  target: SveltosDetailRouteTarget
  label: string
} | null {
  const profile = facts?.profile
  const evidence = facts?.summary ?? facts?.report
  const owner = profile ?? evidence?.ownerProfile
  if (owner?.name && (owner.kind === 'ClusterProfile' || owner.kind === 'Profile')) {
    const { kind, namespace, name } = owner
    const cluster = evidence?.target
    return {
      target: {
        group: SVELTOS_CONFIG_GROUP, kind, namespace: kind === 'Profile' ? namespace : undefined, name,
        target: cluster ? formatSveltosTargetParam(cluster) : undefined,
      },
      label: profile?.syncMode === 'DryRun' ? 'Open dry-run plan'
        : facts?.summary ? (cluster ? 'Open profile on this cluster' : 'Open profile')
        : cluster ? 'Open plan on this cluster' : 'Open in GitOps',
    }
  }
  const cluster = facts?.cluster?.ref ?? facts?.configuration?.target
  if (!cluster?.name || (cluster.kind !== 'Cluster' && cluster.kind !== 'SveltosCluster')) return null
  const { group, kind, namespace, name } = cluster
  return { target: { group, kind, namespace, name }, label: 'Open managed cluster' }
}

// The sentence after "Updates are failing on <clusters>." in a halted-rollout
// banner. An unknown waiting count says only that no slot is free.
export function sveltosRolloutWaitingSentence(waiting: number | undefined): string {
  if (!waiting) return 'The rollout has no free slots.'
  return `${pluralize(waiting, 'cluster')} ${waiting === 1 ? 'is' : 'are'} waiting for a rollout slot.`
}

export function formatSveltosPendingItem(item: SveltosPendingItem): string {
  const kind = item.kind === 'HelmChart' ? 'Helm release' : item.kind
  const change = item.change ? ` ${item.change.toLowerCase()}` : ''
  const detail = item.detail ? ` (${item.detail})` : ''
  return `${kind} ${[item.namespace, item.name].filter(Boolean).join('/')}${change}${detail}`
}

const PENDING_REASON: Record<string, string> = {
  ConfigurationChanged: 'configuration changed',
  NotDeployed: 'not deployed yet',
  PendingRemoval: 'will be removed',
  EvaluationFailed: 'Sveltos could not work out what changed',
}

export function formatSveltosPendingFeature(feature: SveltosPendingFeature): string {
  const reason = feature.reason ? PENDING_REASON[feature.reason] ?? feature.reason : 'changes waiting'
  return feature.featureID ? `${feature.featureID}: ${reason}` : reason
}
