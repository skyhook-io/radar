import { kindToPluralWithGroup, formatSveltosTargetParam, type SelectedResource, type SveltosDetailHost } from '@skyhook-io/k8s-ui'
import { isForbiddenError, isListTooLargeError, isNotFoundError } from '../../api/client'
import { useSveltosProfileExplain, useSveltosTargetEvidence } from '../../api/sveltos'

export function sveltosDetailHost(
  onOpenResource: ((resource: SelectedResource) => void) | undefined,
  namespaces?: string[],
): Pick<SveltosDetailHost, 'resolveResourceLink' | 'useTargetEvidence' | 'useExplainTarget'> {
  return {
    resolveResourceLink: resource => {
      const { kind } = resource.ref
      if (!kind || !onOpenResource || resource.deploymentType !== 'Local') return undefined
      return {
        onClick: () =>
          onOpenResource({
            kind: kindToPluralWithGroup(kind, resource.ref.group),
            namespace: resource.ref.namespace ?? '',
            name: resource.ref.name,
            group: resource.ref.group,
          }),
      }
    },
    useTargetEvidence: (profile, targetRef, { enabled }) => {
      const evidenceQuery = useSveltosTargetEvidence(profile.kind, profile.namespace, profile.name, formatSveltosTargetParam(targetRef), {
        enabled,
        namespaces,
      })
      return {
        target: evidenceQuery.target,
        loading: evidenceQuery.isLoading,
        error: sveltosReadError(evidenceQuery.error, 'Delivery evidence', [targetRef.namespace, targetRef.name].filter(Boolean).join('/')),
        onRetry: sveltosReadRetry(evidenceQuery.error, evidenceQuery.refetch),
      }
    },
    useExplainTarget: (profile, targetApiKey, enabled) => {
      const explainQuery = useSveltosProfileExplain(profile.kind, profile.namespace, profile.name, targetApiKey, {
        enabled,
      })
      return {
        explanation: explainQuery.data?.explanation,
        loading: explainQuery.isLoading,
        error: sveltosReadError(explainQuery.error, 'Targeting evidence', targetApiKey.split('/').slice(1).join('/')),
        onRetry: sveltosReadRetry(explainQuery.error, explainQuery.refetch),
      }
    },
  }
}


export function sveltosReadError(error: Error | null | undefined, object: string, cluster?: string): string | undefined {
  if (!error) return undefined
  if (isListTooLargeError(error)) return error.message
  const location = cluster ? ` for ${cluster}` : ''
  if (isNotFoundError(error)) return `${object}${location} wasn’t found.`
  if (isForbiddenError(error)) return `Your account can’t read ${object.toLowerCase()}${location}.`
  return `${object}${location} is temporarily unavailable. Try again.`
}

export function sveltosReadRetry(error: Error | null | undefined, refetch: () => unknown): (() => void) | undefined {
  if (!error || isNotFoundError(error) || isForbiddenError(error)) return undefined
  return () => { void refetch() }
}
