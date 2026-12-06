import { describe, expect, it } from 'vitest'
import { VIEW_SHORTCUT_KEYS, viewShortcutViews } from './viewShortcuts'

const ALL_RAIL_VIEWS = [
  'home',
  'resources',
  'issues',
  'topology',
  'applications',
  'timeline',
  'traffic',
  'helm',
  'gitops',
  'checks',
  'cost',
  'capacity',
]

describe('viewShortcutViews', () => {
  it('includes all rail views and excludes non-rail views when nothing is disabled', () => {
    expect(viewShortcutViews(VIEW_SHORTCUT_KEYS)).toEqual(ALL_RAIL_VIEWS)
    expect(viewShortcutViews(VIEW_SHORTCUT_KEYS, [])).toEqual(ALL_RAIL_VIEWS)
  })

  it('omits cost and its g c shortcut when cost is disabled', () => {
    const views = viewShortcutViews(VIEW_SHORTCUT_KEYS, ['cost'])
    const keys = views.map((view) => VIEW_SHORTCUT_KEYS[view])

    expect(views).not.toContain('cost')
    expect(keys).not.toContain('g c')
    expect(views).toEqual(ALL_RAIL_VIEWS.filter((view) => view !== 'cost'))
  })

  it('omits both traffic and checks when both are disabled', () => {
    const views = viewShortcutViews(VIEW_SHORTCUT_KEYS, ['traffic', 'checks'])
    const keys = views.map((view) => VIEW_SHORTCUT_KEYS[view])

    expect(views).not.toContain('traffic')
    expect(views).not.toContain('checks')
    expect(keys).not.toContain('g f')
    expect(keys).not.toContain('g u')
    expect(views).toEqual(ALL_RAIL_VIEWS.filter((view) => view !== 'traffic' && view !== 'checks'))
  })

  it('omits all disabled feature views while keeping the remaining rail views', () => {
    const views = viewShortcutViews(VIEW_SHORTCUT_KEYS, ['cost', 'capacity', 'checks', 'traffic'])

    expect(views).toEqual([
      'home',
      'resources',
      'issues',
      'topology',
      'applications',
      'timeline',
      'helm',
      'gitops',
    ])
  })
})
