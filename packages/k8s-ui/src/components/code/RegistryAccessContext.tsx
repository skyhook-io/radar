import { createContext, useContext } from 'react'
import { registryAccessHowTo, type RegistryAccessMode } from '../../utils/registry-access'

/** How this Radar reaches private registries, when the host knows for
 *  certain (see registryAccessMode). Null means only the docs link applies. */
export const RegistryAccessModeContext = createContext<RegistryAccessMode | null>(null)

/** The private-registry fix for this Radar, or null when it isn't certain. */
export function useRegistryAccessHowTo(): string | null {
  const mode = useContext(RegistryAccessModeContext)
  return mode ? registryAccessHowTo(mode) : null
}
