import { describe, expect, it } from 'vitest'
import { bestScore } from '../ui/command-items'
import { kargoCommandItem, kargoFailingCount } from './useKargoSidebarWorkspace'

describe('Kargo sidebar badge', () => {
  it('says what its number counts', () => {
    const full = { stages: { state: 'full' as const } }
    const one = (failingStages: number, failingWarehouses = 0) => ({ name: 'a', stages: 2, failingStages, failingWarehouses })
    expect(kargoFailingCount({ installed: true, projects: [one(2)], coverage: full }).title).toBe('2 failing stages')
    expect(kargoFailingCount({ installed: true, projects: [one(1)], coverage: full }).title).toBe('1 failing stage')
    expect(kargoFailingCount({ installed: true, projects: [one(1)], coverage: { stages: { state: 'partial' } } }).title)
      .toBe('At least 1 failing stage: some projects could not be read')
  })

  it('counts failing stages only, and names a Warehouse with a problem beside them', () => {
    const full = { stages: { state: 'full' as const } }
    const projects = [{ name: 'storefront', stages: 17, failingStages: 11, failingWarehouses: 1 }, { name: 'kargo-demo', stages: 3, failingStages: 2, failingWarehouses: 0 }]
    const badge = kargoFailingCount({ installed: true, projects, coverage: full })
    expect(badge.count).toBe(13)
    expect(badge.title).toBe('13 failing stages, 1 warehouse with a problem')
    const warehouseOnly = kargoFailingCount({ installed: true, projects: [{ name: 'a', stages: 2, failingStages: 0, failingWarehouses: 2 }], coverage: full })
    expect(warehouseOnly.count).toBe(0)
    expect(warehouseOnly.title).toBe('0 failing stages, 2 warehouses with problems')
  })
})

describe('Kargo in the command palette', () => {
  it('is found by kargo, pipeline and the page name', () => {
    const item = kargoCommandItem(() => {})
    for (const query of ['kargo', 'pipeline', 'kargo pipeline']) expect(bestScore(item, query)).toBeGreaterThan(0)
    expect(bestScore(item, 'velero')).toBe(0)
  })
})
