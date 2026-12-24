import { PVCRenderer as BasePVCRenderer } from '@skyhook-io/k8s-ui/components/resources/renderers/PVCRenderer'
import type { ResourceRef } from '../../../types'
import { PVCUsageBar } from '../../resource/PVCUsageBar'

interface PVCRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

export function PVCRenderer({ data, onNavigate }: PVCRendererProps) {
  const namespace = data?.metadata?.namespace ?? ''
  const name = data?.metadata?.name ?? ''
  return (
    <BasePVCRenderer
      data={data}
      onNavigate={onNavigate}
      extraSections={namespace && name ? <PVCUsageBar namespace={namespace} name={name} /> : undefined}
    />
  )
}
