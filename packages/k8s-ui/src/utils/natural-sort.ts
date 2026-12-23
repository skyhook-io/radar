// 'en' for everyone: names are identifiers, not words in the reader's language.
const text = new Intl.Collator('en')

// Most Kubernetes names use only these characters, which plain comparison puts in the same order, faster.
const PLAIN = /^[ a-z0-9.-]*$/

// Annotation columns can hold kilobytes of JSON. Values alike this far compare as they are.
const KEY_LENGTH = 512

// Text whose plain order is also number order: each number gets its digit count in front
// (web-2 → web-12, web-10 → web-210; a 9 stands for eight digits with more to come).
// Zero-padded numbers of one width are in order already. So are Azure node names, which
// end in six base-36 characters: vmss00000a follows vmss000009, and in a Windows pool
// named win1, akswin100000a follows akswin1000009. The two zeros keep other names out.
function sortKey(value: string): string {
  return value.replace(/(?:vmss|\baks[a-z0-9]{1,6})00[a-z0-9]{4}(?![a-z0-9])|0\d+|[1-9]\d*/gi, (run) => {
    if (!/^[1-9]/.test(run)) return run
    const eights = Math.floor((run.length - 1) / 8)
    return '9'.repeat(eights) + (run.length - eights * 8) + run
  })
}

/**
 * A copy of `items` sorted by `value`: numbers by size, text with web-2 before web-10 and
 * 1.9 before 1.30, as versions do. Pass decimals as numbers. In a mix, blanks come first,
 * then numbers, then text. Items with equal values keep their order in both directions, so
 * sort by name first and by the chosen column second.
 */
export function naturalSort<T>(items: readonly T[], value: (item: T) => string | number, direction: 'asc' | 'desc' = 'asc'): T[] {
  const sign = direction === 'asc' ? 1 : -1
  const keyed = items.map((item) => {
    const raw = value(item)
    const string = String(raw)
    return { item, raw, string, key: typeof raw === 'number' ? '' : sortKey(string.slice(0, KEY_LENGTH)) }
  })
  const compare = keyed.every(({ key }) => PLAIN.test(key)) ? (a: string, b: string) => (a < b ? -1 : 1) : text.compare
  return keyed
    .sort((a, b) => {
      if (typeof a.raw === 'number' && typeof b.raw === 'number') return sign * (a.raw - b.raw)
      const order = a.key === b.key ? 0 : compare(a.key, b.key)
      if (order || a.string === b.string) return sign * order
      return sign * (a.string < b.string ? -1 : 1)
    })
    .map(({ item }) => item)
}
