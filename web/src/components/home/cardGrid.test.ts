import { describe, expect, it } from 'vitest'
import { CARD_MIN, cardGridLayout } from './cardGrid'

const GAP = 12
// The width that fits exactly k cards of the given minimum.
const widthFor = (k: number, min = CARD_MIN) => k * min + (k - 1) * GAP

// Cards per row, read back from the spans.
function rows(n: number, width: number) {
  const { tracks, spans } = cardGridLayout(n, width, GAP)
  const out: number[] = []
  let used = tracks
  for (const span of spans) {
    if (used + span > tracks) { out.push(0); used = 0 }
    out[out.length - 1]++
    used += span
  }
  return out
}

describe('cardGridLayout', () => {
  it('puts every card in one row when they fit', () => {
    expect(rows(4, widthFor(4))).toEqual([4])
  })

  it('spreads cards evenly instead of leaving a short last row', () => {
    expect(rows(4, widthFor(3))).toEqual([2, 2])
    expect(rows(5, widthFor(4))).toEqual([3, 2])
  })

  it('fills the last row, so no row ends in an empty slot', () => {
    const { tracks, spans } = cardGridLayout(5, widthFor(4), GAP)
    expect(spans.slice(0, 3).reduce((a, b) => a + b)).toBe(tracks)
    expect(spans.slice(3).reduce((a, b) => a + b)).toBe(tracks)
  })

  it('narrows cards to the tight minimum rather than leave one alone on a row', () => {
    // Three cards at 280 need 864px; at 840px only two fit, which strands the third.
    expect(rows(3, 840)).toEqual([3])
  })

  it('accepts a lone card when even the tight minimum cannot avoid it', () => {
    expect(rows(3, widthFor(1))).toEqual([1, 1, 1])
  })

  it('handles no cards', () => {
    expect(cardGridLayout(0, 1000, GAP)).toEqual({ tracks: 1, spans: [] })
  })
})
