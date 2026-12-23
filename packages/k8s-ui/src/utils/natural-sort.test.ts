import { describe, expect, it } from 'vitest'
import { naturalSort } from './natural-sort'

function shuffled<T>(items: readonly T[], seed: number): T[] {
  const copy = [...items]
  let state = seed + 1
  for (let i = copy.length - 1; i > 0; i--) {
    state = (state * 16807) % 2147483647
    const j = state % (i + 1)
    ;[copy[i], copy[j]] = [copy[j], copy[i]]
  }
  return copy
}

describe('naturalSort', () => {
  it.each<[string, (string | number)[]]>([
    ['StatefulSet pods', ['web-0', 'web-1', 'web-2', 'web-10', 'web-11', 'web-100']],
    ['numbers with letters after them', ['rack-1', 'rack-1a', 'rack-2', 'rack-2a', 'rack-10', 'rack-10a']],
    ['several numbers in one word', ['rack0node2', 'rack0node10', 'rack1node2', 'rack1node10', 'rack10node1']],
    ['a padded number and then a plain one', ['dc01web2', 'dc01web9', 'dc01web10', 'dc02web1', 'rack01node2', 'rack01node10', 'rack10node1']],
    ['zero-padded names', ['job-001', 'job-002', 'job-010', 'job-099', 'job-100', 'job-1000']],
    ['Azure node names, which count in base 36', ['vmss000000', 'vmss000009', 'vmss00000a', 'vmss00000z', 'vmss000010', 'vmss0000a1', 'vmss0000aa', 'vmss000100', 'vmss000a19', 'vmss000a1a', 'vmss000a20']],
    ['Azure Windows node names', ['akswin1000000', 'akswin1000009', 'akswin100000a', 'akswin100000z', 'akswin1000010', 'akswin1000a19', 'akswin1000a1a', 'akswin1000a20']],
    ['names that only look like Azure ones', ['aksdev01web2', 'aksdev01web9', 'aksdev01web10', 'aksdev10web1', 'aksdev10web10', 'vmssprod1', 'vmssprod2', 'vmssprod9', 'vmssprod10', 'vmssprod11']],
    ['versions', ['v1.9.3', 'v1.29.9-eks-a5565ad', 'v1.29.10-eks-3cfe0ce', 'v1.30.1']],
    ['addresses', ['10.0.3.193', '10.0.16.46', '10.0.16.164', '192.168.0.2']],
    ['ready counts', ['0/3', '2/2', '10/10']],
    ['timestamps', ['2026-01-05T09:00:00Z', '2026-01-05T10:00:00Z', '2026-01-11T09:05:00Z', '2026-11-01T00:00:00Z']],
    ['numbers of any length', ['id-9', 'id-99999999', 'id-100000000', 'id-9999999999999999', 'id-10000000000000000', `id-${'1'.repeat(300)}`, `id-${'1'.repeat(301)}`]],
    ['case and accents', ['', 'api', 'Api', 'cafe-2', 'café-2', 'café-10', 'web-2', 'Web-2', 'web-10', 'Web-10']],
    ['case without accents', ['api', 'Api', 'web_2', 'web-2', 'Web-2', 'web-10']],
    ['long values that differ only near the end', ['a', 'b', 'c'].map((end) => 'x1'.repeat(1000) + end)],
    ['one text in two encodings', ['e\u0301-1', '\u00e9-1']],
    ['number values', [-1, 0, 2.5, 9, 10]],
    ['a missing value among numbers', ['', 1, 3, 20]],
    ['numbers and text in one column', ['', -10, -2, 1.25, 1.9, 5, 10, '-2a', '<unknown>', '1.10', '5']],
  ])('orders %s the same way whatever order they arrive in', (_, expected) => {
    for (let seed = 0; seed < 50; seed++) {
      expect(naturalSort(shuffled(expected, seed), (v) => v)).toEqual(expected)
      expect(naturalSort(shuffled(expected, seed), (v) => v, 'desc')).toEqual([...expected].reverse())
    }
  })

  it('orders names the same way when another value in the list has other characters', () => {
    const names = ['', 'a', 'a b', 'a-1', 'a-b', 'a.1', 'a.b', 'a0', 'a1', 'a9', 'a10', 'aa', 'b-10', 'b1', 'z']
    for (let seed = 0; seed < 50; seed++) {
      expect(naturalSort(shuffled(names, seed), (v) => v)).toEqual(names)
      expect(naturalSort(shuffled([...names, 'É_1'], seed), (v) => v).filter((v) => v !== 'É_1')).toEqual(names)
    }
  })

  it('keeps equal items in the order given, in both directions, without changing the input', () => {
    const items = ['b1', 'a1', 'c1']
    expect(naturalSort(items, () => 'same')).toEqual(['b1', 'a1', 'c1'])
    expect(naturalSort(items, () => 'same', 'desc')).toEqual(['b1', 'a1', 'c1'])
    naturalSort(items, (v) => v)
    expect(items).toEqual(['b1', 'a1', 'c1'])
  })
})
