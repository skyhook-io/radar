// @vitest-environment jsdom
import { expect, it } from 'vitest'
import { drawerReturnPath, fromDrawerState } from './page-links'

it('returns to the drawer a page was opened from, only in the same cluster context', () => {
  const state = fromDrawerState('/cnpg?drawer=clusters%3Apostgresql.cnpg.io%3Adb%3Apg', 'ctx-a')
  expect(drawerReturnPath(state, 'ctx-a')).toBe('/cnpg?drawer=clusters%3Apostgresql.cnpg.io%3Adb%3Apg')
  expect(drawerReturnPath(state, 'ctx-b')).toBeUndefined()
  expect(drawerReturnPath({ returnLabel: 'Clusters', returnCtx: 'ctx-a' }, 'ctx-a')).toBeUndefined()
  expect(drawerReturnPath(null, 'ctx-a')).toBeUndefined()
  expect(drawerReturnPath(fromDrawerState('/velero?drawer=x'), 'ctx-a')).toBe('/velero?drawer=x')
})
