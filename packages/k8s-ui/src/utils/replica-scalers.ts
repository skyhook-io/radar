import type { ResourceRef } from '../types'

export function replicaScalers(scalers?: ResourceRef[]): ResourceRef[] | undefined {
  const result = scalers?.filter((ref) => {
    const kind = ref.kind.toLowerCase()
    return kind === 'horizontalpodautoscaler' || kind === 'scaledobject'
  })
  return result && result.length > 0 ? result : undefined
}

function formatScalerLabel(ref: ResourceRef): string {
  const prefix = ref.namespace ? `${ref.namespace}/` : ''
  return `${ref.kind} ${prefix}${ref.name}`
}

export function manualScaleBlockedReason(scalers: ResourceRef[]): string {
  return `Manual scaling is disabled because replicas are controlled by ${scalers.map(formatScalerLabel).join(', ')}. Manage scaling there instead.`
}
