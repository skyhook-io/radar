// @vitest-environment jsdom
import { afterEach, describe, expect, it } from 'vitest'
import { OPEN_CLOUD_FUNNEL_EVENT, readOpenRequest, type CloudFunnelOpenRequest } from '../cloudHints/cloudHints'
import { openCloudFromPoll } from './pollCloud'

describe('openCloudFromPoll', () => {
  const seen: CloudFunnelOpenRequest[] = []
  const listener = (e: Event) => seen.push(readOpenRequest(e))
  afterEach(() => {
    window.removeEventListener(OPEN_CLOUD_FUNNEL_EVENT, listener)
    seen.length = 0
  })

  it("opens the Cloud dialog as the poll's entry, on the view the answer asked for", () => {
    window.addEventListener(OPEN_CLOUD_FUNNEL_EVENT, listener)
    openCloudFromPoll('self-managed')
    openCloudFromPoll('pitch')
    expect(seen).toEqual([
      { entry: 'oss-poll', subject: null, view: 'self-managed' },
      { entry: 'oss-poll', subject: null, view: 'pitch' },
    ])
  })
})
