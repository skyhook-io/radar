import { isApiGroup } from '@skyhook-io/k8s-ui'
import type { ResourceHost } from '../../integrations/resourceHost'
import { kindToPluralWithGroup } from '../../utils/navigation'
import { SyncNowAction } from './SyncNowAction'

const GROUP = 'external-secrets.io'

export const externalSecretsResourceHost: ResourceHost = {
  id: 'external-secrets',
  resources: [{ name: 'externalsecrets', group: GROUP }, { name: 'pushsecrets', group: GROUP }],
  detailSlots: ({ kind }) => {
    const syncKind = kindToPluralWithGroup(kind, GROUP) === 'pushsecrets' ? 'PushSecret' : 'ExternalSecret'
    return {
      renderHeaderActions: ({ resource }) =>
        isApiGroup(resource?.apiVersion, GROUP) ? <SyncNowAction resource={resource} kind={syncKind} /> : null,
    }
  },
}
