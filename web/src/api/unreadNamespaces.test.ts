import { describe, expect, it } from 'vitest'
import { unreadNamespacesText } from './resourceLists'

const partial = (gaps: { code: string; namespaces?: { count: number; names?: string[] } }[]) => ({ status: 'partial', scope: { type: 'all_namespaces' }, read: { type: 'namespaces', namespaces: { count: 1 } }, gaps }) as never

describe('unreadNamespacesText', () => {
  it('names the unread namespaces across lists, once each', () => {
    expect(unreadNamespacesText([partial([{ code: 'user_forbidden', namespaces: { count: 2, names: ['b', 'a'] } }]), partial([{ code: 'user_forbidden', namespaces: { count: 1, names: ['a'] } }])])).toBe('Not read: a, b')
  })
  it('counts what it cannot name', () => {
    expect(unreadNamespacesText([partial([{ code: 'user_forbidden', namespaces: { count: 70 } }])])).toBe('70 namespaces not read')
    const many = Array.from({ length: 12 }, (_, i) => `ns${String(i).padStart(2, '0')}`)
    expect(unreadNamespacesText([partial([{ code: 'user_forbidden', namespaces: { count: 15, names: many } }])])).toBe(`Not read: ${many.slice(0, 10).join(', ')} and 5 more`)
  })
  it('says nothing without a namespace gap', () => {
    expect(unreadNamespacesText([undefined, partial([{ code: 'kind_sync_pending' }])])).toBeUndefined()
  })
})
