// Narrower than this, card titles and the names in their rows get cut.
export const CARD_MIN = 280
// Allowed only when it saves a card from sitting alone on its row: every
// title still fits, and only the longest names in rows lose a few letters.
export const CARD_MIN_TIGHT = 260

const gcd = (a: number, b: number): number => (b ? gcd(b, a % b) : a)

/**
 * n cards at least CARD_MIN wide, spread evenly over as few rows as fit them:
 * four go two by two rather than three and one, five go three and two. The
 * last row's cards share its width, so no row ends in an empty slot. Returns
 * the grid's track count and each card's span in tracks.
 */
export function cardGridLayout(n: number, width: number, gap: number): { tracks: number; spans: number[] } {
  if (n <= 0) return { tracks: 1, spans: [] }
  const columnsAt = (min: number) => {
    const fit = Math.max(1, Math.floor((width + gap) / (min + gap)))
    const cols = Math.ceil(n / Math.ceil(n / fit))
    return { cols, last: n % cols || cols }
  }
  let { cols, last } = columnsAt(CARD_MIN)
  if (n > 1 && last === 1) {
    const tight = columnsAt(CARD_MIN_TIGHT)
    if (tight.last > 1) ({ cols, last } = tight)
  }
  const tracks = (cols * last) / gcd(cols, last)
  return { tracks, spans: Array.from({ length: n }, (_, i) => tracks / (i >= n - last ? last : cols)) }
}
