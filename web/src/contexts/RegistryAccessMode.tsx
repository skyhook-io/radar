import { useMemo, type ReactNode } from 'react'
import { RegistryAccessModeContext } from '@skyhook-io/k8s-ui/components/code/RegistryAccessContext'
import { registryAccessMode } from '@skyhook-io/k8s-ui/utils/registry-access'
import { useCapabilities, useClusterInfo } from '../api/client'

/** Tells the code views which private-registry fix applies to this Radar,
 *  from the capabilities and cluster info the app already reads. Nothing is
 *  said until both have loaded (the capabilities' loading defaults would
 *  otherwise look like a local Radar). */
export function RegistryAccessModeProvider({ children }: { children: ReactNode }) {
  const { data: capabilities } = useCapabilities()
  const { data: clusterInfo } = useClusterInfo()
  const mode = useMemo(
    () =>
      capabilities && clusterInfo
        ? registryAccessMode({
            deploymentMode: capabilities.deployment?.mode,
            authEnabled: capabilities.authEnabled,
            localTerminal: capabilities.localTerminal,
            platform: clusterInfo.platform,
          })
        : null,
    [capabilities, clusterInfo],
  )
  return <RegistryAccessModeContext.Provider value={mode}>{children}</RegistryAccessModeContext.Provider>
}
