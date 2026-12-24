import type { SveltosResourceFacts } from '../../types/sveltos'
import { HEALTH_BADGE_COLORS } from '../../utils/badge-colors'
import { isApiGroup } from '../resources/resource-primitives'
import { SVELTOS_CONFIG_GROUP } from '../resources/resource-utils-sveltos'

export const SVELTOS_CLUSTER_GROUP = 'lib.projectsveltos.io'

export function isSveltosResource(kind: string, data: any, facts?: SveltosResourceFacts): boolean {
  switch (kind) {
    case 'sets':
    case 'clustersets':
      return isApiGroup(data?.apiVersion, SVELTOS_CLUSTER_GROUP)
    case 'sveltosclusters':
      return !!facts && isApiGroup(data?.apiVersion, SVELTOS_CLUSTER_GROUP)
    case 'profiles':
    case 'clusterprofiles':
    case 'clustersummaries':
      return !!facts && isApiGroup(data?.apiVersion, SVELTOS_CONFIG_GROUP)
    default:
      return false
  }
}

export function getSveltosStatus(data: any, facts?: SveltosResourceFacts) {
  const selected = data.status?.selectedClusterRefs
  const max = data.spec?.maxReplicas
  let text = facts?.state ?? 'Not reported'
  if (data.kind === 'ClusterSet' || data.kind === 'Set') {
    if (Array.isArray(selected)) text = `${selected.length}${max == null ? '' : '/' + max} selected`
  } else if (text === 'Active' && data.spec?.syncMode === 'DryRun') {
    text = 'Dry run'
  }
  let level = 'neutral'
  if (['Failed', 'In conflict', 'Disconnected', 'Not ready'].includes(text)) level = 'unhealthy'
  if (['Would conflict', 'Blocked', 'Suspended'].includes(text)) level = 'degraded'
  if (text === 'Not reported') level = 'unknown'
  if (['Connected', 'Delivered'].includes(text)) level = 'healthy'
  return { text, level, color: HEALTH_BADGE_COLORS[level] }
}
