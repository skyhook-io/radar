export const GITOPS_COUNT_GROUP_PREFIXES = [
  'argoproj.io/',
  'source.toolkit.fluxcd.io/',
  'kustomize.toolkit.fluxcd.io/',
  'helm.toolkit.fluxcd.io/',
  'notification.toolkit.fluxcd.io/',
]

export function isGitOpsCountGroup(group: string | undefined): boolean {
  return GITOPS_COUNT_GROUP_PREFIXES.includes(`${group ?? ''}/`)
}
