import { isApiGroup } from '@skyhook-io/k8s-ui'
import type { ResourceHost } from '../../integrations/resourceHost'
import { RenewNowAction } from './RenewNowAction'

const GROUP = 'cert-manager.io'

export const certManagerResourceHost: ResourceHost = {
  id: 'cert-manager',
  resources: [{ name: 'certificates', group: GROUP }],
  detailSlots: () => ({
    renderHeaderActions: ({ resource }) =>
      isApiGroup(resource?.apiVersion, GROUP) ? <RenewNowAction certificate={resource} /> : null,
  }),
}
