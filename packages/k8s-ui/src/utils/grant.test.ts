import { describe, expect, it } from 'vitest'
import { formatGrant } from './grant'

describe('formatGrant', () => {
  it('words a namespaced grant like the server', () => {
    expect(formatGrant({ verb: 'patch', group: 'postgresql.cnpg.io', resource: 'clusters', subresource: 'status', namespace: 'pg' })).toBe(
      'patch clusters/status (postgresql.cnpg.io) in namespace pg',
    )
    expect(formatGrant({ verb: 'get', resource: 'pods', subresource: 'proxy', namespace: 'pg' })).toBe('get pods/proxy in namespace pg')
  })
  it('words a cluster-wide grant with the group as resource.group', () => {
    expect(formatGrant({ verb: 'patch', resource: 'clusters', group: 'example.io', subresource: 'status' })).toBe('patch clusters.example.io/status cluster-wide')
    expect(formatGrant({ verb: 'get', resource: 'nodes' })).toBe('get nodes cluster-wide')
    expect(formatGrant({ verb: 'list', group: 'postgresql.cnpg.io', resource: 'clusters' })).toBe('list clusters.postgresql.cnpg.io cluster-wide')
  })
  it('words a grant narrowed to one object as its path, like the server', () => {
    expect(formatGrant({ verb: 'promote', group: 'kargo.akuity.io', resource: 'stages', namespace: 'kargo-demo', name: 'prod' })).toBe('promote stages/prod (kargo.akuity.io) in namespace kargo-demo')
    expect(formatGrant({ verb: 'get', group: 'example.io', resource: 'widgets', name: 'w1' })).toBe('get widgets.example.io/w1 cluster-wide')
  })
  it('is undefined without a grant', () => {
    expect(formatGrant(undefined)).toBeUndefined()
  })
})
