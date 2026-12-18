import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { ApiError } from '../api/client'
import { IdentityRefusalView, identityRefusalMessage } from './IdentityRefusalView'

const masters = "Radar can't act for members of system:masters in constrained mode. Sign in with an account outside that group."

describe('identityRefusalMessage', () => {
  it('reads the constrained-mode refusal', () => {
    expect(identityRefusalMessage(new ApiError(masters, 403, { error: masters, error_code: 'impersonation_identity_unsupported' }))).toBe(masters)
  })

  it('explains the older disallowed-principal refusal in plain words', () => {
    expect(identityRefusalMessage(new ApiError('identity asserts a disallowed principal', 403, { error: 'identity asserts a disallowed principal' })))
      .toBe("Radar won't act for Kubernetes system accounts or groups (names starting with system:). Sign in with a regular user account.")
  })

  it('ignores every other failure', () => {
    expect(identityRefusalMessage(new ApiError('forbidden', 403, { error: 'forbidden' }))).toBeUndefined()
    expect(identityRefusalMessage(new ApiError(masters, 500, { error: masters, error_code: 'impersonation_identity_unsupported' }))).toBeUndefined()
    expect(identityRefusalMessage(new Error('network'))).toBeUndefined()
    expect(identityRefusalMessage(undefined)).toBeUndefined()
  })
})

describe('IdentityRefusalView', () => {
  it('shows the server message instead of a spinner', () => {
    const html = renderToString(<IdentityRefusalView message={masters} />)
    expect(html).toContain('Radar can’t act for your account')
    expect(html).toContain('Radar can&#x27;t act for members of system:masters')
  })
})
