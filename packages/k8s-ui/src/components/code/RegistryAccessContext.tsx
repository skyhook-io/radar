import { createContext, useCallback, useContext } from 'react'
import { registryAccessHowTo, type RegistryAccessMode } from '../../utils/registry-access'

/** How this Radar reaches private registries, when the host knows for
 *  certain (see registryAccessMode). Null means only the docs link applies. */
export const RegistryAccessModeContext = createContext<RegistryAccessMode | null>(null)

/** The private-registry fix for the given images on this Radar, or null when
 *  it isn't certain to apply to all of them. */
export function useRegistryAccessHowTo(): (images: string[]) => string | null {
  const mode = useContext(RegistryAccessModeContext)
  return useCallback((images: string[]) => (mode ? registryAccessHowTo(mode, images) : null), [mode])
}
