import { describe, expect, it } from 'vitest'
import {
  accessReasonCopy,
  capabilityReason,
  deniedAccessCopy,
  impersonationNotice,
  offeredWorkloadWrites,
  IMPERSONATION_UNAVAILABLE_COPY,
  LEGACY_SUPPORTED_COPY,
  radarCapabilityCopy,
  RADAR_CEILING_COPY,
} from './access-reason'

describe('accessReasonCopy', () => {
  it('maps each reason', () => {
    expect(accessReasonCopy('radar_ceiling')).toBe(RADAR_CEILING_COPY)
    expect(accessReasonCopy('user_denied')).toBe("You don't have permission")
    expect(accessReasonCopy('check_failed')).toBe("Couldn't check permissions")
    expect(accessReasonCopy('impersonation_unavailable')).toBe(IMPERSONATION_UNAVAILABLE_COPY)
    expect(accessReasonCopy('identity_unsupported')).toBe("Your account can't be used through Radar on this cluster")
    expect(accessReasonCopy('radar_disabled')).toBe('Turned off on this Radar by its operator')
    expect(accessReasonCopy(undefined)).toBeUndefined()
  })
  it('names what the ceiling needs when known', () => {
    expect(accessReasonCopy('radar_ceiling', undefined, { capabilities: ['operate'], namespace: 'shop' })).toBe('Not enabled for Radar on this cluster: needs operate in shop.')
    expect(accessReasonCopy('radar_ceiling', undefined, { capabilities: ['edit', 'secrets'] })).toBe('Not enabled for Radar on this cluster: needs edit and secrets.')
  })
})

describe('capability reasons', () => {
  const caps = { reasons: { exec: 'radar_ceiling' as const, logs: 'user_denied' as const } }
  it('reads the reason', () => {
    expect(capabilityReason(caps, 'exec')).toBe('radar_ceiling')
    expect(capabilityReason(undefined, 'exec')).toBeUndefined()
  })
  it('only explains Radar-side reasons', () => {
    expect(radarCapabilityCopy(caps, 'exec')).toBe(RADAR_CEILING_COPY)
    expect(radarCapabilityCopy(caps, 'logs')).toBeUndefined()
    expect(radarCapabilityCopy({}, 'exec')).toBeUndefined()
    expect(radarCapabilityCopy({ ...caps, needs: { exec: { capabilities: ['operate'], namespace: 'shop' } } }, 'exec')).toBe('Not enabled for Radar on this cluster: needs operate in shop.')
  })
})

describe('deniedAccessCopy', () => {
  it('is undefined when allowed or unknown', () => {
    expect(deniedAccessCopy(undefined)).toBeUndefined()
    expect(deniedAccessCopy({ allowed: true })).toBeUndefined()
    expect(deniedAccessCopy({ allowed: null, reasonCode: 'check_failed' })).toBeUndefined()
  })
  it('explains a denial', () => {
    expect(deniedAccessCopy({ allowed: false, reasonCode: 'radar_ceiling' })).toBe(RADAR_CEILING_COPY)
    expect(deniedAccessCopy({ allowed: false })).toBe("You don't have permission")
  })
})

describe('impersonationNotice', () => {
  it('shows nothing without the field (older Radar, no sign-in)', () => {
    expect(impersonationNotice(undefined)).toBeNull()
  })
  it('shows nothing when constrained mode works or is unchecked', () => {
    expect(impersonationNotice({ mode: 'constrained', available: true })).toBeNull()
    expect(impersonationNotice({ mode: 'constrained', available: null })).toBeNull()
  })
  it('warns when the startup check failed', () => {
    expect(impersonationNotice({ mode: 'constrained', available: false })).toEqual({ kind: 'unavailable', message: IMPERSONATION_UNAVAILABLE_COPY })
    expect(impersonationNotice({ mode: 'constrained', available: false, message: 'server msg' })?.message).toBe('server msg')
  })
  it('notes legacy mode on a cluster that supports constrained', () => {
    expect(impersonationNotice({ mode: 'legacy', clusterSupportsConstrained: true })).toEqual({ kind: 'legacy-supported', message: LEGACY_SUPPORTED_COPY })
    expect(impersonationNotice({ mode: 'legacy' })).toBeNull()
  })
})

describe('offeredWorkloadWrites', () => {
  const writes = { deployments: false, daemonSets: false, statefulSets: true, rollouts: false, createJobs: false }
  it('offers writes the Radar ceiling refuses, so they show disabled with the reason', () => {
    expect(offeredWorkloadWrites(writes, { reasons: { 'workloadWrites.deployments': 'radar_ceiling', 'workloadWrites.createJobs': 'identity_unsupported', 'workloadWrites.daemonSets': 'user_denied' } }))
      .toEqual({ ...writes, deployments: true, createJobs: true })
  })
  it('leaves the answer as it is without reasons', () => {
    expect(offeredWorkloadWrites(writes, {})).toBe(writes)
    expect(offeredWorkloadWrites(undefined, { reasons: { 'workloadWrites.deployments': 'radar_ceiling' } })).toBeUndefined()
  })
})
