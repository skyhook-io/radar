import { useState } from 'react'
import type { GitOpsPermission } from '../../utils/gitops-permissions'
import { Collapse, CollapseChevron, useDisclosure } from '../ui/Collapse'

export function GitOpsPermissionsDisclosure({
  reasons,
  permissions,
  label = 'Read-only',
  bindingKind = 'RoleBinding',
}: {
  reasons: string[]
  permissions: GitOpsPermission[]
  label?: string
  bindingKind?: 'RoleBinding' | 'ClusterRoleBinding'
}) {
  const [permissionsOpen, setPermissionsOpen] = useState(false)
  const permissionsDisclosure = useDisclosure(permissionsOpen)
  return (
  <div className="flex flex-col items-end text-[11px] text-theme-text-tertiary">
    <button type="button" {...permissionsDisclosure.buttonProps} onClick={() => setPermissionsOpen(value => !value)} className="inline-flex items-center gap-1 rounded px-1 hover:text-theme-text-secondary">
      {label} · <span className="underline decoration-dotted underline-offset-2">Why?</span>
      <CollapseChevron open={permissionsOpen} />
    </button>
    <Collapse open={permissionsOpen} id={permissionsDisclosure.panelId}>
      <div className="mt-1 w-[min(36rem,calc(100vw-2rem))] rounded border border-theme-border bg-theme-surface p-3">
        <GitOpsPermissionDetails reasons={reasons} permissions={permissions} bindingKind={bindingKind} />
      </div>
    </Collapse>
  </div>
  )
}

export function GitOpsPermissionDetails({ reasons, permissions, bindingKind }: {
  reasons: string[]
  permissions: GitOpsPermission[]
  bindingKind: 'RoleBinding' | 'ClusterRoleBinding'
}) {
  const deniedGrants = [...new Set(permissions.map(denial => {
    const resource = denial.group ? `${denial.resource}.${denial.group}` : denial.resource
    const name = denial.name ? ` named ${denial.name}` : ''
    const scope = denial.namespace ? ` in ${denial.namespace}` : ''
    return `${denial.verb} ${resource}${name}${scope}`
  }))]
  return (
      <div className="space-y-2 text-left text-xs text-theme-text-secondary">
        {reasons.map(reason => <p key={reason}>{reason}</p>)}
        <p>{`An admin can grant the Kubernetes identity access with a ${bindingKind}${deniedGrants.length > 0 ? ' allowing:' : '.'}`}</p>
        {deniedGrants.length > 0 && <ul className="list-disc space-y-1 pl-4">
          {deniedGrants.slice(0, 4).map(grant => <li key={grant}>{grant.split(' ').map((word, index) => <span key={index}><span className="inline-block max-w-full [overflow-wrap:anywhere]">{word}</span>{' '}</span>)}</li>)}
          {deniedGrants.length > 4 && <li>And {deniedGrants.length - 4} more denied permission{deniedGrants.length === 5 ? '' : 's'}.</li>}
        </ul>}
        {permissions.some(denial => denial.name) && <p>Use <code>resourceNames</code> to limit access to the listed objects.</p>}
        <div className="flex flex-wrap gap-3">
          <a className="text-accent-text hover:underline" href="https://github.com/skyhook-io/radar/blob/main/docs/gitops.md#action-permissions" target="_blank" rel="noopener noreferrer">Action permissions</a>
        </div>
      </div>
  )
}
