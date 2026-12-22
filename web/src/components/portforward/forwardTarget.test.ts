import { describe, expect, it } from 'vitest'
import { forwardTarget } from './forwardTarget'

describe('forwardTarget', () => {
  it.each(['http', 'https'] as const)('copies and opens a URL for %s', (scheme) => {
    const url = `${scheme}://localhost:8080`
    expect(forwardTarget({ scheme, localPort: 8080 })).toEqual({ copyText: url, copyNoun: 'URL', openUrl: url })
  })

  it('copies host:port and offers no browser link when the port is not HTTP', () => {
    expect(forwardTarget({ scheme: 'tcp', localPort: 5432 })).toEqual({ copyText: 'localhost:5432', copyNoun: 'address' })
  })

  it('keeps the browser link when the protocol is unknown', () => {
    expect(forwardTarget({ localPort: 9999 })).toEqual({
      copyText: 'localhost:9999',
      copyNoun: 'address',
      openUrl: 'http://localhost:9999',
    })
  })
})
