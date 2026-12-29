import { createContext, useContext, type ComponentType } from 'react'
import type { ResourceRef } from '../../types/core'
import { Property } from '../ui/drawer-components'

export const RegisteredClusterContext = createContext<ComponentType<{ registration: ResourceRef }> | null>(null)

export function RegisteredCluster({ registration, label }: { registration: ResourceRef; label?: string }) {
  const View = useContext(RegisteredClusterContext)
  if (!View) return null
  const chip = <View registration={registration} />
  if (!label) return chip
  return <div className="has-[.registered-cluster:empty]:hidden">
    <Property label={label} value={<span className="registered-cluster">{chip}</span>} />
  </div>
}
