import type { SveltosResourceFacts } from '../../types/sveltos'
import { HEALTH_BADGE_COLORS } from '../../utils/badge-colors'
import { isApiGroup } from '../resources/resource-primitives'
import { dryRun, SVELTOS_CLUSTER_GROUP, SVELTOS_CONFIG_GROUP } from '../resources/resource-utils-sveltos'

export { SVELTOS_CLUSTER_GROUP } from '../resources/resource-utils-sveltos'

export function nextWindowChange({ kind, spec, status }: any) {
  if (kind !== 'SveltosCluster' || !spec?.activeWindow) return
  const next = new Date(spec.paused ? status?.nextUnpause : status?.nextPause)
  if (next.getTime() > Date.now()) return next.toLocaleString([], { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' })
}

export function isSveltosResource(kind: string, data: any, facts?: SveltosResourceFacts): boolean {
  switch (kind) {
    case 'classifiers':
    case 'managementclusterclassifiers':
    case 'sets':
    case 'clustersets':
      return isApiGroup(data?.apiVersion, SVELTOS_CLUSTER_GROUP)
    case 'sveltosclusters':
      return !!facts && isApiGroup(data?.apiVersion, SVELTOS_CLUSTER_GROUP)
    case 'clusterconfigurations':
    case 'clusterreports': return isApiGroup(data?.apiVersion, SVELTOS_CONFIG_GROUP)
    case 'profiles':
    case 'clusterprofiles':
    case 'clustersummaries':
      return !!facts && isApiGroup(data?.apiVersion, SVELTOS_CONFIG_GROUP)
    default:
      return false
  }
}

export function sveltosLevel(text: string) {
  if (['Failed', 'In conflict', 'Down', 'Not ready'].includes(text)) return 'unhealthy'
  if (['Would conflict', 'Dry run failed', 'Blocked', 'Suspended'].includes(text)) return 'degraded'
  if (['Unknown', 'Not reported', 'No access', 'Unavailable'].includes(text)) return 'unknown'
  if (['Connected', 'Delivered'].includes(text)) return 'healthy'
  return 'neutral'
}

export function profileDelivery(data: any, state: string, worst?: string) {
  if (state !== 'Active') return state
  if (data.spec?.syncMode === 'DryRun') return 'Dry run'
  return worst && ['unhealthy', 'degraded'].includes(sveltosLevel(worst)) ? worst : state
}

export function getSveltosStatus(data: any, facts?: SveltosResourceFacts) {
  if (data.kind === 'Classifier' || data.kind === 'ManagementClusterClassifier') {
    return data.kind === 'ManagementClusterClassifier' && data.status?.failureMessage
      ? { text: 'Failed', level: 'unhealthy', color: HEALTH_BADGE_COLORS.unhealthy }
      : null
  }
  const selected = data.status?.selectedClusterRefs
  const max = data.spec?.maxReplicas
  let text = facts?.state ?? 'Not reported'
  if (data.kind === 'ClusterReport') {
    const { state, severity } = dryRun(data)
    const level = severity === 'error' ? 'unhealthy' : severity === 'warning' ? 'degraded' : state === 'Not reported' ? 'unknown' : 'neutral'
    return { text: state, level, color: HEALTH_BADGE_COLORS[level] }
  }
  if (data.kind === 'ClusterSet' || data.kind === 'Set') {
    if (facts?.selection) text = `${selected?.length ?? 0}/${max ?? 0} selected`
    else if (!max) text = selected?.length ? 'Limit now zero' : 'Selects no clusters'
    else if (Array.isArray(selected)) text = `${selected.length}/${max} selected`
  } else if (text === 'Active') {
    const worst = facts?.results?.rows.find(row => !row.outsideMatch)?.state
    text = worst === 'Failed' || worst === 'Dry run failed' ? worst : profileDelivery(data, text, worst)
  }
  const level = sveltosLevel(text)
  return { text, level, color: HEALTH_BADGE_COLORS[level] }
}
