import type { ReactNode } from 'react'
import { RowActionMenu, type RowActionItem } from '@skyhook-io/k8s-ui/components/ui/RowActionMenu'
import { SVELTOS_CONFIG_GROUP, type GitOpsRow } from '@skyhook-io/k8s-ui'
import { useGitOpsActionCapabilities } from '../../api/client'

export function GitOpsPermissionRowActions({ row, items }: { row: GitOpsRow; items: RowActionItem[] }) {
  return (
    <RowActionMenu portal items={items} renderOpenItems={(render, open) => (
      <PermissionItems row={row} items={items} render={render} open={open} />
    )} />
  )
}

function PermissionItems({ row, items, render, open }: {
  row: GitOpsRow
  items: RowActionItem[]
  render: (items: RowActionItem[], note?: string) => ReactNode
  open: boolean
}) {
  const { disabledReasons, permissionCheckUnavailable, isLoading } = useGitOpsActionCapabilities(row.kindName, row.group, row.namespace, row.name, open)
  const isSveltosProfile = row.group === SVELTOS_CONFIG_GROUP && (row.kindName === 'clusterprofiles' || row.kindName === 'profiles')
  const actions = items.map(item => {
    const action = item.key === 'hard-refresh' ? 'refresh' : item.key
    const pendingReason = isSveltosProfile && (action === 'pause' || action === 'resume') && isLoading
      ? 'Checking permissions…'
      : undefined
    const reason = item.disabledReason || disabledReasons[action] || pendingReason
    return { ...item, disabled: item.disabled || !!reason, disabledReason: reason }
  })
  return render(actions, permissionCheckUnavailable ? "Couldn't check your permissions. You can still try." : undefined)
}
