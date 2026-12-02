// @vitest-environment jsdom
import { afterEach, describe, expect, it } from 'vitest'
import { OPEN_CLOUD_FUNNEL_EVENT, readOpenRequest } from '../cloudHints/cloudHints'
import { openShareInCloud } from './openShareInCloud'

describe('openShareInCloud', () => {
  const seen: Event[] = []
  const listener = (e: Event) => seen.push(e)
  afterEach(() => {
    window.removeEventListener(OPEN_CLOUD_FUNNEL_EVENT, listener)
    seen.length = 0
  })

  it('opens the Radar Cloud dialog tagged share, with the resource being shared', () => {
    window.addEventListener(OPEN_CLOUD_FUNNEL_EVENT, listener)
    openShareInCloud({ kind: 'services', namespace: 'ledger', name: 'cache-lb' }, 'kind-test')
    expect(seen).toHaveLength(1)
    expect(readOpenRequest(seen[0]!)).toMatchObject({
      entry: 'share',
      subject: { intent: 'share', kind: 'services', namespace: 'ledger', name: 'cache-lb', context: 'kind-test' },
    })
  })

  it('opens the general pitch when the context is unknown', () => {
    window.addEventListener(OPEN_CLOUD_FUNNEL_EVENT, listener)
    openShareInCloud({ kind: 'Service', namespace: 'ledger', name: 'cache-lb' })
    expect(readOpenRequest(seen[0]!)).toMatchObject({ entry: 'share', subject: null })
  })
})
