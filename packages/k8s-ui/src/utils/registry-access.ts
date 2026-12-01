// Which fix for a private registry Radar can't read applies here, decided only
// from what the host already knows about how Radar runs. Radar uses its own
// (ambient) registry credentials only in some modes: on a loopback listener
// with authentication off, or for signed-in users. Anywhere else, or when the
// mode isn't certain, there is no specific advice to give.

export type RegistryAccessMode = 'local' | 'eks' | 'gke'

export interface RegistryAccessFacts {
  /** Capabilities `deployment.mode`. */
  deploymentMode?: string
  authEnabled?: boolean
  /** Capabilities `localTerminal`: true only for a local Radar with
   *  authentication off, served and reached over loopback. */
  localTerminal?: boolean
  /** Cluster info `platform` (eks, gke, gke-autopilot, ...). */
  platform?: string
}

export function registryAccessMode(facts: RegistryAccessFacts): RegistryAccessMode | null {
  if (facts.localTerminal === true) return 'local'
  if (facts.authEnabled !== true) return null
  if (facts.deploymentMode === 'local') return 'local'
  if (facts.deploymentMode !== 'in-cluster') return null
  if (facts.platform === 'eks') return 'eks'
  if (facts.platform === 'gke' || facts.platform === 'gke-autopilot') return 'gke'
  return null
}

const HOW_TO: Record<RegistryAccessMode, string> = {
  eks: "Give Radar's ServiceAccount ECR read (IRSA) and set RADAR_ECR_REGISTRIES.",
  gke: "Give Radar's ServiceAccount Artifact Registry read (Workload Identity).",
  local: 'Log in to the registry (docker login / cloud CLI) on the machine running Radar.',
}

export function registryAccessHowTo(mode: RegistryAccessMode): string {
  return HOW_TO[mode]
}
