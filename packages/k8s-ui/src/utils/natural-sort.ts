// 'en' for everyone: names are identifiers, not words in the reader's language.
const text = new Intl.Collator('en')

// Annotation columns can hold kilobytes of JSON. Values alike this far compare as they are.
const KEY_LENGTH = 512

// Text whose plain order is also number order: each number gets its digit count in front
// (web-2 → web-12, web-10 → web-210; a 9 stands for eight digits with more to come).
// From a zero-padded number on, a word is left alone: it is a fixed-width ID already in
// order as text, and Azure counts nodes in base 36 (vmss00000a follows vmss000009).
function sortKey(value: string): string {
  return value.replace(/0\d+[a-z0-9]*|[1-9]\d*/gi, (run) => {
    if (run[0] === '0') return run
    const eights = Math.floor((run.length - 1) / 8)
    return '9'.repeat(eights) + (run.length - eights * 8) + run
  })
}

/**
 * A copy of `items` sorted by `value`: numbers by size, text with web-2 before web-10 and
 * 1.9 before 1.30, as versions do. Pass decimals as numbers. Items with equal values keep
 * their order in both directions, so sort by name first and by the chosen column second.
 */
export function naturalSort<T>(items: readonly T[], value: (item: T) => string | number, direction: 'asc' | 'desc' = 'asc'): T[] {
  const sign = direction === 'asc' ? 1 : -1
  return items
    .map((item) => {
      const raw = value(item)
      const string = String(raw)
      return { item, raw, string, key: sortKey(string.slice(0, KEY_LENGTH)) }
    })
    .sort((a, b) => {
      if (typeof a.raw === 'number' && typeof b.raw === 'number') return sign * (a.raw - b.raw)
      if (a.string === b.string) return 0
      return sign * (text.compare(a.key, b.key) || (a.string < b.string ? -1 : 1))
    })
    .map(({ item }) => item)
}
