import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import type { FocusEvent } from 'react'
import { openTooltipOnKeyboardFocusOnly } from './Tooltip'
import { ResourceBar } from './ResourceBar'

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
})

describe('openTooltipOnKeyboardFocusOnly', () => {
  it('keeps a click from reopening the tooltip, and lets the keyboard open it', () => {
    const focus = (byKeyboard: boolean) => {
      const stopPropagation = vi.fn()
      openTooltipOnKeyboardFocusOnly({ currentTarget: { matches: () => byKeyboard }, stopPropagation } as unknown as FocusEvent<HTMLElement>)
      return stopPropagation.mock.calls.length
    }
    expect([focus(false), focus(true)]).toEqual([1, 0])
  })
})
