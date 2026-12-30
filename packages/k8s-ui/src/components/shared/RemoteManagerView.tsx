import { createContext, useContext, type ComponentType, type ReactNode } from 'react'
import type { ManagerAnswer, ResourceRef } from '../../types/core'
import { activeManagerClaims } from '../../utils/gitops-owner'
import type { HelmOwnerRef } from './ManagedByChip'

export interface RemoteManagerViewProps {
  profile?: ResourceRef
  release?: HelmOwnerRef
  via?: string
  block?: boolean
  warning?: boolean
  children?: ReactNode
}

export const RemoteManagerViewContext = createContext<ComponentType<RemoteManagerViewProps> | null>(null)

export function remoteManagerProfile(manager?: ManagerAnswer) {
  if (manager?.state !== 'claimed' || !manager.lead) return
  const claims = activeManagerClaims(manager.via ?? manager.direct)
  if (claims.length !== 1) return
  const [claim] = claims
  if (claim.source !== 'sveltos-profile' || claim.weak || claim.check === 'not-recording') return
  if (claim.manager.kind === 'Profile' && !claim.manager.namespace) return
  return claim
}

export function RemoteManagerView({ children, ...props }: RemoteManagerViewProps) {
  const View = useContext(RemoteManagerViewContext)
  return View ? <View {...props}>{children}</View> : children
}
