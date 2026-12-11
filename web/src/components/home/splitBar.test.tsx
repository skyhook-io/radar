import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { SplitBar } from './HomeCard'

describe('SplitBar', () => {
  it('keeps one failing item among hundreds visible, and draws nothing for a zero', () => {
    const html = renderToStaticMarkup(<SplitBar parts={[{ value: 500, tone: 'ok' }, { value: 0, tone: 'warn' }, { value: 1, tone: 'crit' }]} />)
    const segments = html.match(/<div class="h-full[^"]*" style="[^"]*"/g) ?? []
    expect(segments).toHaveLength(2)
    expect(segments[0]).not.toContain('min-width')
    expect(segments[1]).toContain('min-width:6px')
  })
})
