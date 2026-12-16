import { describe, expect, it } from 'vitest'
import { registryAccessHowTo, registryAccessMode, registryHostOf } from './registry-access'

describe('registryAccessMode', () => {
  it('names a fix only when Radar is certain to use its own registry credentials', () => {
    expect(registryAccessMode({ deploymentMode: 'local', localTerminal: true })).toBe('local')
    expect(registryAccessMode({ deploymentMode: 'local', authEnabled: true })).toBe('local')
    expect(registryAccessMode({ deploymentMode: 'in-cluster', authEnabled: true, platform: 'eks' })).toBe('eks')
    expect(registryAccessMode({ deploymentMode: 'in-cluster', authEnabled: true, platform: 'gke-autopilot' })).toBe('gke')
    expect(registryAccessMode({ deploymentMode: 'cloud', authEnabled: true, platform: 'eks' })).toBe('eks')
    expect(registryAccessMode({ deploymentMode: 'cloud', authEnabled: true, platform: 'gke' })).toBe('gke')
    expect(registryAccessMode({ deploymentMode: 'cloud', authEnabled: true, platform: 'gke-autopilot' })).toBe('gke')
    // A local Radar on a shared listener (no local terminal) has its own credentials off.
    expect(registryAccessMode({ deploymentMode: 'local', localTerminal: false })).toBeNull()
    // In-cluster and cloud without authentication serve a shared listener: own credentials off.
    expect(registryAccessMode({ deploymentMode: 'in-cluster', platform: 'eks' })).toBeNull()
    expect(registryAccessMode({ deploymentMode: 'cloud', platform: 'eks' })).toBeNull()
    expect(registryAccessMode({ deploymentMode: 'in-cluster', authEnabled: true, platform: 'aks' })).toBeNull()
    expect(registryAccessMode({ deploymentMode: 'cloud', authEnabled: true, platform: 'aks' })).toBeNull()
    expect(registryAccessMode({})).toBeNull()
  })

  it('words each fix, and gives a cloud\'s fix only for that cloud\'s registries', () => {
    const ecr = '123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/api:v1'
    expect(registryAccessHowTo('eks', [ecr])).toBe("Give Radar's ServiceAccount ECR read (IRSA) and set RADAR_ECR_REGISTRIES.")
    expect(registryAccessHowTo('gke', ['us-docker.pkg.dev/acme/repo/api:v1'])).toBe("Give Radar's ServiceAccount Artifact Registry read (Workload Identity).")
    expect(registryAccessHowTo('gke', ['eu.gcr.io/acme/api@sha256:' + 'a'.repeat(64)])).not.toBeNull()
    expect(registryAccessHowTo('gke', ['gcr.io/acme/api'])).not.toBeNull()
    expect(registryAccessHowTo('local', ['ghcr.io/acme/api:v1'])).toBe('Log in to the registry (docker login / cloud CLI) on the machine running Radar.')
    // Another registry on that cloud's cluster: no cloud advice.
    expect(registryAccessHowTo('eks', ['ghcr.io/acme/api:v1'])).toBeNull()
    expect(registryAccessHowTo('eks', ['public.ecr.aws/acme/api:v1'])).toBeNull()
    expect(registryAccessHowTo('eks', ['123456789012.dkr.ecr.us-east-1.amazonaws.com.evil.io/api'])).toBeNull()
    expect(registryAccessHowTo('gke', ['docker.pkg.dev.evil.io/api'])).toBeNull()
    expect(registryAccessHowTo('gke', ['acme/api:v1'])).toBeNull()
    // Every image must match.
    expect(registryAccessHowTo('eks', [ecr, 'ghcr.io/acme/web:v1'])).toBeNull()
    expect(registryAccessHowTo('eks', [])).toBeNull()
  })

  it('reads the registry host of an image reference', () => {
    expect(registryHostOf('123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/api:v1')).toBe('123456789012.dkr.ecr.us-east-1.amazonaws.com')
    expect(registryHostOf('localhost:5000/api:v1')).toBe('localhost')
    expect(registryHostOf('acme/api:v1')).toBe('docker.io')
    expect(registryHostOf('nginx')).toBe('docker.io')
  })
})
