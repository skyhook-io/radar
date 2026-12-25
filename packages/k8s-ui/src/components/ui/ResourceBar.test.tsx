import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { ResourceBar, UTILIZATION_DANGER_PERCENT } from './ResourceBar'

describe('ResourceBar', () => {
  it('renders a positioned, accessible marker when markerPercent is in (0, 100]', () => {
    const html = renderToStaticMarkup(
      <ResourceBar used="0.50 cores" total="4 cores" percent={12.5} markerPercent={25} />,
    )

    expect(html).toContain('0.50 cores / 4 cores')
    expect(html).toContain('13%')
    expect(html).toContain('data-marker-percent="25"')
    expect(html).toContain('aria-hidden="true"')
    expect(html).toContain('clamp(0px, calc(25% - 1px), calc(100% - 2px))')
    expect(html).toContain('ring-theme-surface/80')
    expect(html).not.toContain(' title="')
  })

  it('pins a 100% marker inside the track and omits invalid/zero/out-of-range markers', () => {
    const atFull = renderToStaticMarkup(
      <ResourceBar used="1 cores" total="4 cores" percent={25} markerPercent={100} />,
    )
    expect(atFull).toContain('data-marker-percent="100"')
    expect(atFull).toContain('clamp(0px, calc(100% - 1px), calc(100% - 2px))')

    for (const markerPercent of [0, -5, 101, Number.NaN, undefined]) {
      const html = renderToStaticMarkup(
        <ResourceBar used="1 cores" total="4 cores" percent={25} markerPercent={markerPercent} />,
      )
      expect(html).not.toContain('data-marker-percent=')
    }
  })

  it('uses amber marker tone at >=95% under the quiet color scheme and compact height for inline layout', () => {
    const html = renderToStaticMarkup(
      <ResourceBar
        used="1 cores"
        total="4 cores"
        percent={25}
        colorScheme="quiet"
        layout="inline"
        label="CPU"
        markerPercent={95}
      />,
    )

    expect(html).toContain('data-marker-percent="95"')
    expect(html).toContain('bg-amber-500')
    expect(html).toContain('h-[calc(100%+2px)]')
  })

  it('clamps bar fill width to [0, 100] while preserving >100% numeric label', () => {
    const html = renderToStaticMarkup(
      <ResourceBar used="4.4 cores" total="4 cores" percent={110} />,
    )

    expect(html).toContain('width:100%')
    expect(html).toContain('110%')
  })

  it('turns utilization bars red strictly above UTILIZATION_DANGER_PERCENT', () => {
    expect(renderToStaticMarkup(<ResourceBar used="85Mi" total="100Mi" percent={UTILIZATION_DANGER_PERCENT} />)).toContain('bg-yellow-500')
    expect(renderToStaticMarkup(<ResourceBar used="86Mi" total="100Mi" percent={UTILIZATION_DANGER_PERCENT + 0.1} />)).toContain('bg-red-500')
  })

  it('splits the track into one bar per part, dashed where a part has no ceiling', () => {
    const html = renderToStaticMarkup(<ResourceBar used="109Mi" note="1 unbounded" segments={[93, 40, undefined]} />)
    expect(html.replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim()).toBe('109Mi 1 unbounded')
    expect([...html.matchAll(/(bg-\w+-500)" style="width:(\d+)%/g)].map(([, color, width]) => `${color} ${width}`)).toEqual(['bg-red-500 93', 'bg-green-500 40', 'bg-green-500 0'])
    expect(html.match(/border-dashed/g)).toHaveLength(1)
  })
})
