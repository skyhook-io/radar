import { useQuery } from '@tanstack/react-query'
import { VPARenderer as BaseVPARenderer } from '@skyhook-io/k8s-ui/components/resources/renderers/VPARenderer'
import { vpaTargetRef, vpaTargetRequests } from '@skyhook-io/k8s-ui/utils/vpa'
import { kindToPluralWithGroup } from '../../../utils/navigation'
import { resourceQueryOptions } from '../../../api/client'
import type { ResourceRef } from '../../../types'

interface VPARendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

/** Reads the VPA's target so each recommendation shows the requests it would
 * replace. Shares the target drawer's query. */
export function VPARenderer({ data, onNavigate }: VPARendererProps) {
  const ref = vpaTargetRef(data)
  const target = useQuery(resourceQueryOptions<any>(
    ref ? kindToPluralWithGroup(ref.kind, ref.group ?? '') : '',
    ref?.namespace ?? '',
    ref?.name ?? '',
    ref?.group,
  ))
  return <BaseVPARenderer data={data} onNavigate={onNavigate} targetRequests={vpaTargetRequests(target.data?.resource)} />
}
