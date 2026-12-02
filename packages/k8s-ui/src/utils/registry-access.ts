// Which fix for a private registry Radar can't read applies here, decided only
// from what the host already knows about how Radar runs and from the image's
// own registry. Radar uses its own (ambient) registry credentials only in some
// modes: on a loopback listener with authentication off, or for signed-in
// users. Anywhere else, or when the mode isn't certain, there is no specific
// advice to give; and a cloud's advice fits only that cloud's registries.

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
  if (facts.deploymentMode !== 'in-cluster' && facts.deploymentMode !== 'cloud') return null
  if (facts.platform === 'eks') return 'eks'
  if (facts.platform === 'gke' || facts.platform === 'gke-autopilot') return 'gke'
  return null
}

const HOW_TO: Record<RegistryAccessMode, string> = {
  eks: "Give Radar's ServiceAccount ECR read (IRSA) and set RADAR_ECR_REGISTRIES.",
  gke: "Give Radar's ServiceAccount Artifact Registry read (Workload Identity).",
  local: 'Log in to the registry (docker login / cloud CLI) on the machine running Radar.',
}

/** The registry host of an image reference, lowercased; Docker Hub when the
 *  first path segment isn't a host. */
export function registryHostOf(image: string): string {
  const ref = image.trim().split('@')[0]
  const slash = ref.indexOf('/')
  const first = slash < 0 ? '' : ref.slice(0, slash)
  if (first && (first.includes('.') || first.includes(':') || first === 'localhost')) {
    return first.replace(/:\d+$/, '').toLowerCase()
  }
  return 'docker.io'
}

// The private ECR registries Radar's ECR credentials serve (internal/images
// ecrRegistryPattern).
const ECR_HOST = /^([0-9]{12})\.dkr\.ecr\.([a-z][a-z0-9-]+-[0-9]+)\.amazonaws\.com(?:\.cn)?$/

function googleRegistryHost(host: string): boolean {
  return host === 'gcr.io' || host.endsWith('.gcr.io') || host.endsWith('-docker.pkg.dev')
}

function modeServes(mode: RegistryAccessMode, host: string): boolean {
  switch (mode) {
    case 'local':
      return true
    case 'eks':
      return ECR_HOST.test(host)
    case 'gke':
      return googleRegistryHost(host)
  }
}

/** The fix for these images' registry access, or null when none certainly
 *  applies: every image must be served by the mode's credentials. */
export function registryAccessHowTo(mode: RegistryAccessMode, images: string[]): string | null {
  if (images.length === 0) return null
  return images.every((image) => modeServes(mode, registryHostOf(image))) ? HOW_TO[mode] : null
}
