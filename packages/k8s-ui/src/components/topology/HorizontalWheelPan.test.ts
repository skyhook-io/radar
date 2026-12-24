import { describe, expect, it } from 'vitest'
import { resolveHorizontalWheelDelta } from './HorizontalWheelPan'

const base = { deltaX: 0, deltaY: 0, deltaMode: 0, ctrlKey: false, metaKey: false, shiftKey: false }

describe('resolveHorizontalWheelDelta', () => {
  it('pans horizontally on dedicated side-wheel / horizontal swipe', () => {
    expect(resolveHorizontalWheelDelta({ ...base, deltaX: 120 })).toBe(120)
    expect(resolveHorizontalWheelDelta({ ...base, deltaX: -60, deltaY: 15 })).toBe(-60)
  })

  it('normalizes line and page wheel delta modes', () => {
    expect(resolveHorizontalWheelDelta({ ...base, deltaX: 3, deltaMode: 1 })).toBe(60)
    expect(resolveHorizontalWheelDelta({ ...base, deltaX: -1, deltaMode: 2 })).toBe(-240)
  })

  it('supports Shift+vertical wheel for non-macOS mice without a thumb wheel', () => {
    expect(resolveHorizontalWheelDelta({ ...base, deltaY: 80, shiftKey: true })).toBe(80)
  })

  it('passes through vertical scroll, diagonal vertical scroll, and pinch-zoom', () => {
    expect(resolveHorizontalWheelDelta({ ...base, deltaY: 100 })).toBeNull()
    expect(resolveHorizontalWheelDelta({ ...base, deltaX: 30, deltaY: 80 })).toBeNull()
    expect(resolveHorizontalWheelDelta({ ...base, deltaX: 100, ctrlKey: true })).toBeNull()
    expect(resolveHorizontalWheelDelta({ ...base, deltaX: 100, metaKey: true })).toBeNull()
  })
})
