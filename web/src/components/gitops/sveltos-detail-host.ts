import { kindToPluralWithGroup, sveltosTargetUrlParam, type SelectedResource, type SveltosDetailHost } from '@skyhook-io/k8s-ui'
import { useSveltosProfileExplain, useSveltosTargetEvidence } from '../../api/sveltos'
import { sveltosUpgradeNote } from './SveltosUpgradeNote'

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
    useTargetEvidence: (profile, targetRef, { enabled, dryRun }) => {
      const evidenceQuery = useSveltosTargetEvidence(profile.kind, profile.namespace, profile.name, sveltosTargetUrlParam(targetRef), {
        enabled,
        namespaces,
      })
      return {
        target: evidenceQuery.target,
        loading: evidenceQuery.isLoading,
        error: evidenceQuery.error?.message,
        unsupportedNote: sveltosUpgradeNote(
          evidenceQuery.support,
          evidenceQuery.error,
          evidenceQuery.upgrade,
          dryRun
            ? 'this cluster runs a Radar that predates dry-run plans.'
            : 'this cluster runs a Radar that predates applied-object details.',
        ),
      }
    },
    useExplainTarget: (profile, targetApiKey, enabled) => {
      const explainQuery = useSveltosProfileExplain(profile.kind, profile.namespace, profile.name, targetApiKey, {
        enabled,
      })
      return {
        explanation: explainQuery.data?.targeting?.items[0],
        loading: explainQuery.isLoading,
        error: explainQuery.error?.message,
        support: explainQuery.support,
        unsupportedNote: sveltosUpgradeNote(
          explainQuery.support,
          explainQuery.error,
          explainQuery.upgrade,
          'Targeting explanations need a newer Radar.',
        ),
      }
    },
  }
}
