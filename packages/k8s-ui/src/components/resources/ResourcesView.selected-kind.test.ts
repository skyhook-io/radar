import { describe, expect, it } from 'vitest'
import type { APIResource } from '../../types'
import {
  canonicalizeSelectedKind,
  deriveSidebarResourceCounts,
  deriveSidebarResourceCoverage,
  LOADED_RESOURCE_COUNT_TTL_MS,
  resourceQueryMatchesSelectedKind,
} from './ResourcesView'

const endpoints: APIResource = {
  group: '',
  version: 'v1',
  kind: 'Endpoints',
  name: 'endpoints',
  namespaced: true,
  isCrd: false,
  verbs: ['list', 'get', 'watch'],
}

const httpRoute: APIResource = {
  group: 'gateway.networking.k8s.io',
  version: 'v1',
  kind: 'HTTPRoute',
  name: 'httproutes',
  namespaced: true,
  isCrd: true,
  verbs: ['list', 'get', 'watch'],
}

describe('canonicalizeSelectedKind', () => {
  it('restores the canonical Kind when URL hydration only has the plural resource name', () => {
    expect(
      canonicalizeSelectedKind(
        { name: 'endpoints', kind: 'endpoints', group: '' },
        [endpoints],
        [endpoints]
      )
    ).toEqual({ name: 'endpoints', kind: 'Endpoints', group: '' })
  })

  it('leaves an already canonical selection alone', () => {
    expect(
      canonicalizeSelectedKind(
        { name: 'endpoints', kind: 'Endpoints', group: '' },
        [endpoints],
        [endpoints]
      )
    ).toBeNull()
  })

  it('resolves CRD deep links from Kind to plural resource name', () => {
    expect(
      canonicalizeSelectedKind(
        { name: 'HTTPRoute', kind: 'HTTPRoute', group: 'gateway.networking.k8s.io' },
        [],
        [httpRoute]
      )
    ).toEqual({ name: 'httproutes', kind: 'HTTPRoute', group: 'gateway.networking.k8s.io' })
  })

  it.each(['httproutes', 'HTTPRoute'])('resolves the group for a bare %s route', (slug) => {
    expect(
      canonicalizeSelectedKind({ name: slug, kind: slug, group: '' }, [httpRoute], [httpRoute])
    ).toEqual({ name: 'httproutes', kind: 'HTTPRoute', group: httpRoute.group })
  })

  it('leaves a bare plural unchanged when multiple groups serve it', () => {
    const otherRoute = { ...httpRoute, group: 'example.io', kind: 'ExampleRoute' }
    const resources = [httpRoute, otherRoute]
    expect(
      canonicalizeSelectedKind({ name: 'httproutes', kind: 'httproutes', group: '' }, resources, resources)
    ).toBeNull()
  })

  it('keeps the core group when discovery only reports a shadowing CRD', () => {
    const customEndpoints = { ...endpoints, group: 'example.io', isCrd: true }
    expect(
      canonicalizeSelectedKind({ name: 'endpoints', kind: 'Endpoints', group: '' }, [customEndpoints], [customEndpoints])
    ).toBeNull()
  })
})

describe('deriveSidebarResourceCounts', () => {
  it('keeps recently loaded counts for resources omitted from resource-counts', () => {
    const now = 10_000

    expect(
      deriveSidebarResourceCounts(
        [endpoints],
        {},
        undefined,
        { Endpoints: { count: 132, expiresAt: now + LOADED_RESOURCE_COUNT_TTL_MS } },
        now
      )
    ).toEqual({ Endpoints: 132 })
  })

  it('expires loaded counts after the TTL', () => {
    const now = 10_000

    expect(
      deriveSidebarResourceCounts(
        [endpoints],
        {},
        undefined,
        { Endpoints: { count: 132, expiresAt: now } },
        now
      )
    ).toEqual({ Endpoints: null })
  })

  it('prefers authoritative resource-counts over cached loaded counts', () => {
    const now = 10_000

    expect(
      deriveSidebarResourceCounts(
        [endpoints],
        { Endpoints: 7 },
        undefined,
        { Endpoints: { count: 132, expiresAt: now + LOADED_RESOURCE_COUNT_TTL_MS } },
        now
      )
    ).toEqual({ Endpoints: 7 })
  })

  it('lets a fresh loaded count override an unavailable count marker', () => {
    const now = 10_000

    expect(
      deriveSidebarResourceCounts(
        [endpoints],
        {},
        ['Endpoints'],
        { Endpoints: { count: 132, expiresAt: now + LOADED_RESOURCE_COUNT_TTL_MS } },
        now
      )
    ).toEqual({ Endpoints: 132 })
  })
})

describe('resourceQueryMatchesSelectedKind', () => {
  it('accepts untagged legacy query results', () => {
    expect(resourceQueryMatchesSelectedKind(undefined, { name: 'endpoints', kind: 'Endpoints', group: '' })).toBe(true)
    expect(resourceQueryMatchesSelectedKind({}, { name: 'endpoints', kind: 'Endpoints', group: '' })).toBe(true)
  })

  it('rejects stale selected-kind query results from the previous kind', () => {
    expect(
      resourceQueryMatchesSelectedKind(
        { resourceName: 'pods', group: '' },
        { name: 'endpoints', kind: 'Endpoints', group: '' }
      )
    ).toBe(false)
  })

  it('matches grouped built-in resources by plural name and group', () => {
    expect(
      resourceQueryMatchesSelectedKind(
        { resourceName: 'endpointslices', group: 'discovery.k8s.io' },
        { name: 'endpointslices', kind: 'EndpointSlice', group: 'discovery.k8s.io' }
      )
    ).toBe(true)
  })
})


describe('loaded count coverage', () => {
  const partial = { status: 'partial' as const, scope: { type: 'all_namespaces' as const }, read: { type: 'namespaces' as const, namespaces: { names: ['alpha'], count: 1 } }, gaps: [{ code: 'radar_namespace_not_collected' }] }
  it('retains a cached partial count qualification and expires both together', () => {
    const cache = { Endpoints: { count: 0, expiresAt: 20, coverage: partial } }
    expect(deriveSidebarResourceCoverage({}, {}, cache, 10)).toEqual({ Endpoints: partial })
    expect(deriveSidebarResourceCoverage({}, {}, cache, 20)).toEqual({})
  })
  it('does not pair older unqualified count responses with cached newer metadata', () => {
    expect(deriveSidebarResourceCoverage({ Endpoints: 0 }, undefined, { Endpoints: { count: 0, expiresAt: 20, coverage: partial } }, 10)).toEqual({ Endpoints: { status: 'unknown' } })
  })
})
