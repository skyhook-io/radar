import { useState } from 'react'
import type { KindListProps } from '../../integrations/resourceHost'
import { CNPGClustersKindView } from './CNPGClustersKindView'
import { CNPGCreateClusterDialog } from './CNPGCreateClusterDialog'
import { DialogPresence } from '@skyhook-io/k8s-ui/components/ui/DialogPresence'

export function CNPGKindList(props: KindListProps) {
  const [creating, setCreating] = useState(false)
  return (
    <>
      <CNPGClustersKindView {...props} onCreate={() => setCreating(true)} />
      <DialogPresence>
        {creating && (
          <CNPGCreateClusterDialog
            namespaces={props.namespaces}
            onClose={() => setCreating(false)}
            onCreated={props.onInspect}
          />
        )}
      </DialogPresence>
    </>
  )
}
