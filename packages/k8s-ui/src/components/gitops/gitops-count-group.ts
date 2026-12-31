import { FLUX_OPERATOR_GROUP } from '../resources/resource-utils-flux-operator'
import { SVELTOS_CONFIG_GROUP } from '../resources/resource-utils-sveltos'

export const GITOPS_COUNT_GROUP_PREFIXES = [
  'argoproj.io/',
  'source.toolkit.fluxcd.io/',
  'kustomize.toolkit.fluxcd.io/',
  'helm.toolkit.fluxcd.io/',
  'notification.toolkit.fluxcd.io/',
]

export function isGitOpsCountGroup(group: string | undefined, kind?: string): boolean {
  if (group === SVELTOS_CONFIG_GROUP) return kind === 'Profile' || kind === 'ClusterProfile'
  // Of Flux Operator's kinds only a ResourceSet has a row.
  if (group === FLUX_OPERATOR_GROUP) return kind === 'ResourceSet'
  return GITOPS_COUNT_GROUP_PREFIXES.includes(`${group ?? ''}/`)
}

export function isGitOpsCountKey(key: string): boolean {
  const [group, kind] = key.split('/')
  return isGitOpsCountGroup(group, kind)
}
