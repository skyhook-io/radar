import { useState } from 'react'
import { History } from 'lucide-react'
import { Tooltip, objectActionClass } from '@skyhook-io/k8s-ui'
import { CNPGRestoreDialog, type CNPGRestoreEntry } from './CNPGRestoreDialog'
import { DialogPresence } from '@skyhook-io/k8s-ui/components/ui/DialogPresence'

/** Restore into a new Cluster, from a Backup, an ObjectStore or a Cluster's backups. */
export function CNPGRestoreButton({ namespace, entry, disabledReason }: { namespace: string; entry: CNPGRestoreEntry; disabledReason?: string }) {
  const [open, setOpen] = useState(false)
  const label = entry.kind === 'backup' ? 'Restore from this backup' : entry.kind === 'cluster' ? 'Restore to a new cluster' : 'Restore a cluster from this store'
  return (
    <>
      <Tooltip content={disabledReason ?? 'Creates a new Cluster; nothing existing is changed'} position="bottom">
        <button
          type="button"
          aria-disabled={!!disabledReason}
          onClick={() => { if (!disabledReason) setOpen(true) }}
          className={objectActionClass('write')}
        >
          <History className="h-3.5 w-3.5" />
          {label}
        </button>
      </Tooltip>
      <DialogPresence>{open && <CNPGRestoreDialog namespace={namespace} entry={entry} onClose={() => setOpen(false)} />}</DialogPresence>
    </>
  )
}
