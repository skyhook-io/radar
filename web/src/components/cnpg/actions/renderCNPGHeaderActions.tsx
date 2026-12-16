import { useRadarFeature } from '../../../api/client'
import type { ReactNode } from 'react'
import { ScrollText } from 'lucide-react'
import { useConnection } from '../../../context/ConnectionContext'
import { useFromDrawerState } from '../../workspace/useCollapseToDrawer'
import { cnpgClusterFullPath } from '../paths'
import { useCNPGNavigate } from '../useCNPGNavigate'
import { CNPG_BARMAN_OBJECTSTORE_GROUP, isApiGroup, objectActionClass, type NavigateToResource } from '@skyhook-io/k8s-ui'
import { CNPGClusterActions } from './CNPGClusterActions'
import { CNPGConnectButton } from './CNPGConnectButton'
import { CNPGScheduleActions } from './CNPGScheduleActions'
import { CNPGPoolerActions } from './CNPGPoolerActions'
import { CNPGOperationTracker } from '../operations/CNPGOperationTracker'
import { CNPGRestoreButton } from '../recovery/CNPGRestoreButton'

function backupRestoreBlocker(b: any): string | undefined {
  if (b?.status?.phase !== 'completed') return 'Only a completed Backup can be restored'
  const plugin = b?.spec?.method === 'plugin' || b?.status?.method === 'plugin'
  if (plugin && !b?.status?.backupId) return 'The Backup records no backup ID, which a plugin restore needs'
  return undefined
}

function headerActions({
  resource,
  namespace,
  name,
  compact,
  onNavigate,
}: {
  resource: any
  namespace: string
  name: string
  compact: boolean
  onNavigate?: NavigateToResource
}): ReactNode {
  if (isApiGroup(resource?.apiVersion, CNPG_BARMAN_OBJECTSTORE_GROUP) && resource.kind === 'ObjectStore') {
    return <CNPGRestoreButton namespace={namespace} entry={{ kind: 'objectStore', name }} />
  }
  if (!isApiGroup(resource?.apiVersion, 'postgresql.cnpg.io')) return null
  if (resource.kind === 'Cluster') {
    return (
      <CNPGClusterActions
        namespace={namespace}
        name={name}
        compact={compact}
        leading={
          <>
            <CNPGOperationTracker namespace={namespace} name={name} uid={resource.metadata.uid} />
            <CNPGConnectButton namespace={namespace} name={name} compact={compact} onNavigate={onNavigate} />
            {compact && <CNPGClusterLogsButton namespace={namespace} name={name} />}
          </>
        }
      />
    )
  }
  if (resource.kind === 'Backup') {
    return <CNPGRestoreButton namespace={namespace} entry={{ kind: 'backup', name }} disabledReason={backupRestoreBlocker(resource)} />
  }
  if (resource.kind === 'ScheduledBackup') return <CNPGScheduleActions namespace={namespace} name={name} compact={compact} />
  if (resource.kind === 'Pooler') return <CNPGPoolerActions namespace={namespace} name={name} />
  return null
}


/** The drawer's way to the Cluster's logs; on the page they are a tab. */
function CNPGClusterLogsButton({ namespace, name }: { namespace: string; name: string }) {
  const navigate = useCNPGNavigate()
  const { connection } = useConnection()
  const drawerState = useFromDrawerState()
  return (
    <button
      type="button"
      onClick={() => navigate(cnpgClusterFullPath(namespace, name, connection.context || undefined, 'logs'), { state: drawerState(connection.context || undefined) })}
      className={objectActionClass('open')}
    >
      <ScrollText className="h-3.5 w-3.5" />
      Logs
    </button>
  )
}

function CNPGHeaderActionsForServer(props: Parameters<typeof headerActions>[0]) {
  const { support } = useRadarFeature('cnpgWorkspace')
  return support === 'supported' ? headerActions(props) : null
}

export function renderCNPGHeaderActions(props: Parameters<typeof headerActions>[0]): ReactNode {
  return <CNPGHeaderActionsForServer {...props} />
}
