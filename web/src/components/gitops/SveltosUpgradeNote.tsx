import { RadarUpgradeNote, type RadarUpgradeRequirement } from '@skyhook-io/k8s-ui'
import { isRadarFeatureUnsupported, RadarFeatureUnsupportedError } from '../../api/radarFeatures'

export function sveltosUpgradeNote(
  support: string,
  error: unknown,
  upgrade: RadarUpgradeRequirement | null | undefined,
  fallback: string,
) {
  if (support !== 'unsupported' && !isRadarFeatureUnsupported(error)) return undefined
  const req = error instanceof RadarFeatureUnsupportedError ? error.radarUpgrade : upgrade
  return req ? <RadarUpgradeNote requirement={req} /> : fallback
}
