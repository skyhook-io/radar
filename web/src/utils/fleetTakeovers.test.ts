import { describe, expect, it } from 'vitest'
import { resolveFleetTakeovers } from './fleetTakeovers'

const href = (view: string) => `https://hub.example/${view}`

describe('resolveFleetTakeovers', () => {
  it('hands Checks to the host when it is enabled', () => {
    expect(resolveFleetTakeovers({ fleetTakeoverHref: href }).checks).toBe('https://hub.example/checks')
  })

  it('keeps a disabled Checks in Radar and leaves other takeovers alone', () => {
    const t = resolveFleetTakeovers({ fleetTakeoverHref: href, disabledFeatures: ['checks'] })
    expect(t.checks).toBeUndefined()
    expect(t.issues).toBe('https://hub.example/issues')
    expect(t.gitops).toBe('https://hub.example/gitops')
  })
})
