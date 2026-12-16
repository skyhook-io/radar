import { afterEach, describe, expect, it } from 'vitest'
import { otherNudgeSeenThisLoad, otherNudgeVisible, releaseNudge, resetNudgesForTest, retainNudge } from './activeNudges'

afterEach(resetNudgesForTest)

describe('active nudges', () => {
  it('reports other nudges but not the caller', () => {
    retainNudge('oss-poll')
    expect(otherNudgeVisible('oss-poll')).toBe(false)
    retainNudge('update-notice')
    expect(otherNudgeVisible('oss-poll')).toBe(true)
    releaseNudge('update-notice')
    expect(otherNudgeVisible('oss-poll')).toBe(false)
  })

  it('remembers any other nudge shown this load, after it closes', () => {
    retainNudge('oss-poll')
    expect(otherNudgeSeenThisLoad('oss-poll')).toBe(false)
    retainNudge('whats-new')
    releaseNudge('whats-new')
    expect(otherNudgeVisible('oss-poll')).toBe(false)
    expect(otherNudgeSeenThisLoad('oss-poll')).toBe(true)
  })

  it('keeps a nudge mounted in two places visible until both hide', () => {
    retainNudge('update-notice')
    retainNudge('update-notice')
    releaseNudge('update-notice')
    expect(otherNudgeVisible('oss-poll')).toBe(true)
    releaseNudge('update-notice')
    expect(otherNudgeVisible('oss-poll')).toBe(false)
  })

  it('ignores a release with nothing retained', () => {
    releaseNudge('usage-prompt')
    expect(otherNudgeVisible('oss-poll')).toBe(false)
    expect(otherNudgeSeenThisLoad('oss-poll')).toBe(false)
  })
})
