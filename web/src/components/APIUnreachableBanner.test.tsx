import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { APIUnreachableBanner } from './APIUnreachableBanner'
import { outageSinceLabel } from './outageSince'

describe('APIUnreachableBanner', () => {
  it('says since when the API server stopped answering and that changes are paused', () => {
    const since = new Date().toISOString()
    const html = renderToStaticMarkup(<APIUnreachableBanner since={since} />)
    expect(html).toContain(`Can&#x27;t reach the cluster&#x27;s API server since ${outageSinceLabel(since)}`)
    expect(html).toContain('last state Radar received')
    expect(html).toContain('Changes are paused')
  })

  it('drops the time when the server sent one it cannot read', () => {
    const html = renderToStaticMarkup(<APIUnreachableBanner since="not-a-time" />)
    expect(html).toContain('Can&#x27;t reach the cluster&#x27;s API server</div>')
  })
})
