import { describe, it, expect } from 'vitest'
import {
  resourceHosts,
  resourceExpandedPath as fullExpandedPath,
} from './resourceHosts'
import {
  renderResourceKindList,
  resourceExpandedPath,
  resourceHostMetaList,
  resourceKindListMode,
  resourceKindListTitle,
} from './resourceHostMeta'
import type { HostFeatures, KindListProps } from './resourceHost'

describe('resourceHostMeta parity with resourceHosts', () => {
  const supportedFeatures: HostFeatures = {
    cnpgWorkspace: 'supported',
    veleroWorkspace: 'supported',
    substrateWorkspace: 'supported',
    kagentWorkspace: 'supported',
  }
  const unsupportedFeatures: HostFeatures = {
    cnpgWorkspace: 'unsupported',
    veleroWorkspace: 'unsupported',
    substrateWorkspace: 'unsupported',
    kagentWorkspace: 'unsupported',
  }
  const unknownFeatures: HostFeatures = {
    cnpgWorkspace: 'unknown',
    veleroWorkspace: 'unknown',
    substrateWorkspace: 'unknown',
    kagentWorkspace: 'unknown',
  }
  const omittedFeatures: HostFeatures = {}
  const allFeatureCases = [supportedFeatures, unsupportedFeatures, unknownFeatures, omittedFeatures]

  it('resolves every registered kindList cleanly and falls back to table for unknown kinds', () => {
    const allKindLists = resourceHostMetaList.flatMap((host) => host.kindLists ?? [])
    const listProps: KindListProps = { namespaces: [], inspected: null, onInspect: () => {}, onClearNamespaces: () => {}, onCreate: () => {} }
    expect(allKindLists.length).toBeGreaterThan(0)
    for (const list of allKindLists) {
      expect(resourceKindListTitle(list.kind)).toBe(list.title)
      expect(resourceKindListMode(list.kind, supportedFeatures, false)).toBe('view')
      expect(renderResourceKindList(list.kind, supportedFeatures, false, listProps)).not.toBeNull()
    }
    expect(resourceKindListMode({ name: 'pods', group: '' }, supportedFeatures, false)).toBe('table')
    expect(resourceKindListMode({ name: 'clusters', group: 'cluster.x-k8s.io' }, supportedFeatures, true)).toBe('table')
    expect(resourceKindListMode(null, supportedFeatures, false)).toBe('table')
    expect(renderResourceKindList({ name: 'pods', group: '' }, supportedFeatures, false, listProps)).toBeNull()
    expect(renderResourceKindList({ name: 'clusters', group: 'cluster.x-k8s.io' }, supportedFeatures, false, listProps)).toBeNull()
  })

  it('matches expandedPath for every destination-owning host resource in resourceHosts', () => {
    const destinationHosts = resourceHosts.filter((h) => h.detailOwnership?.includes('destination'))
    expect(destinationHosts.length).toBeGreaterThan(0)
    for (const host of destinationHosts) {
      let matchedNonNull = false
      for (const r of host.resources ?? []) {
        const ref = { kind: r.name, group: r.group, namespace: 'default', name: 'sample' }
        for (const features of allFeatureCases) {
          const full = fullExpandedPath(ref, undefined, undefined, features)
          const meta = resourceExpandedPath(ref, undefined, undefined, features)
          expect(meta).toBe(full)
          if (full !== null) matchedNonNull = true
        }
      }
      expect(matchedNonNull).toBe(true)
    }
  })
})
