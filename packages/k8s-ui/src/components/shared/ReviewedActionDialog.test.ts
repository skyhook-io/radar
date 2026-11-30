import { describe, expect, it } from 'vitest'
import { isSameLocatorIdentity } from './ReviewedActionDialog'

describe('isSameLocatorIdentity', () => {
  it('matches when only the UID changes for the same resource locator', () => {
    expect(
      isSameLocatorIdentity(
        { identity: 'deployments/prod/web/uid-1', name: 'web', uid: 'uid-1' },
        'deployments/prod/web/uid-2',
      ),
    ).toBe(true)

    expect(
      isSameLocatorIdentity(
        { identity: 'apps|deployments|prod|web/uid-1', name: 'web', uid: 'uid-1' },
        'apps|deployments|prod|web/uid-2',
      ),
    ).toBe(true)

    expect(
      isSameLocatorIdentity(
        { identity: 'pods/prod/api-0/pod-uid-1', name: 'api-0', uid: 'pod-uid-1' },
        'pods/prod/api-0/pod-uid-2',
      ),
    ).toBe(true)

    expect(
      isSameLocatorIdentity(
        { identity: '["pods","prod","api-0","pod-uid-1"]', name: 'api-0', uid: 'pod-uid-1' },
        '["pods","prod","api-0","pod-uid-2"]',
      ),
    ).toBe(true)

    expect(
      isSameLocatorIdentity(
        { identity: 'deployments/prod/web/', name: 'web', uid: undefined },
        'deployments/prod/web/uid-2',
      ),
    ).toBe(true)
  })

  it('rejects null identities, different targets, and prefix collisions', () => {
    const config = { identity: 'deployments/prod/web/uid-1', name: 'web', uid: 'uid-1' }

    expect(isSameLocatorIdentity(config, null)).toBe(false)
    expect(isSameLocatorIdentity(config, 'deployments/prod/api/uid-2')).toBe(false)
    expect(isSameLocatorIdentity(config, 'deployments/prod/web-2/uid-2')).toBe(false)
    expect(isSameLocatorIdentity(config, 'deployments/staging/web/uid-2')).toBe(false)
    expect(isSameLocatorIdentity(config, 'statefulsets/prod/web/uid-2')).toBe(false)
    expect(isSameLocatorIdentity(config, 'deployments/prod/web/extra/uid-2')).toBe(false)

    // Fails closed if the caller did not include UID separately from the resource name.
    expect(
      isSameLocatorIdentity(
        { identity: 'deployments/prod/web', name: 'web', uid: 'web' },
        'deployments/prod/api',
      ),
    ).toBe(false)
  })
})
