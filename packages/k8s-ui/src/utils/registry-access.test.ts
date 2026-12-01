import { describe, expect, it } from 'vitest'
import { registryAccessHowTo, registryAccessMode } from './registry-access'

describe('registryAccessMode', () => {
  it('names a fix only when Radar is certain to use its own registry credentials', () => {
    expect(registryAccessMode({ deploymentMode: 'local', localTerminal: true })).toBe('local')
    expect(registryAccessMode({ deploymentMode: 'local', authEnabled: true })).toBe('local')
    expect(registryAccessMode({ deploymentMode: 'in-cluster', authEnabled: true, platform: 'eks' })).toBe('eks')
    expect(registryAccessMode({ deploymentMode: 'in-cluster', authEnabled: true, platform: 'gke-autopilot' })).toBe('gke')
    // A local Radar on a shared listener (no local terminal) has its own credentials off.
    expect(registryAccessMode({ deploymentMode: 'local', localTerminal: false })).toBeNull()
    // In-cluster without authentication serves a shared listener: own credentials off.
    expect(registryAccessMode({ deploymentMode: 'in-cluster', platform: 'eks' })).toBeNull()
    expect(registryAccessMode({ deploymentMode: 'in-cluster', authEnabled: true, platform: 'aks' })).toBeNull()
    expect(registryAccessMode({ deploymentMode: 'cloud', authEnabled: true, platform: 'eks' })).toBeNull()
    expect(registryAccessMode({})).toBeNull()
  })

  it('words each fix', () => {
    expect(registryAccessHowTo('eks')).toBe("Give Radar's ServiceAccount ECR read (IRSA) and set RADAR_ECR_REGISTRIES.")
    expect(registryAccessHowTo('gke')).toBe("Give Radar's ServiceAccount Artifact Registry read (Workload Identity).")
    expect(registryAccessHowTo('local')).toBe('Log in to the registry (docker login / cloud CLI) on the machine running Radar.')
  })
})
