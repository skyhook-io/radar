import { describe, it, expect } from 'vitest'
import {
  resourceHosts,
  resourceExpandedPath as fullExpandedPath,
  resourceKindListNamespaceFilterTooltip as fullTooltip,
  resourceKindListTitle as fullTitle,
} from './resourceHosts'
import {
  resourceExpandedPath,
  resourceKindListNamespaceFilterTooltip,
  resourceKindListTitle,
} from './resourceHostMeta'
import type { HostFeatures } from './resourceHost'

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

  it('matches kindListTitle and namespaceFilterTooltip for every kindList in resourceHosts', () => {
    const allKindLists = resourceHosts.flatMap((host) => host.kindLists ?? [])
    expect(allKindLists.length).toBeGreaterThan(0)
    for (const list of allKindLists) {
      expect(resourceKindListTitle(list.kind)).toBe(fullTitle(list.kind))
      for (const features of allFeatureCases) {
        for (const pending of [false, true]) {
          expect(resourceKindListNamespaceFilterTooltip(list.kind, features, pending)).toBe(
            fullTooltip(list.kind, features, pending),
          )
        }
      }
    }
  })

  it('matches expandedPath for every destination-owning host resource in resourceHosts', () => {
    const destinationHosts = resourceHosts.filter((h) => h.detailOwnership?.includes('destination'))
    expect(destinationHosts.length).toBeGreaterThan(0)
    for (const host of destinationHosts) {
      let matchedNonNull = false
      for (const r of host.resources ?? []) {
        const ref = { kind: r.name, group: r.group, namespace: 'default', name: 'sample' }
        for (const features of [undefined, ...allFeatureCases]) {
          const metaPath = resourceExpandedPath(ref, 'ctx-1', 'yaml', features)
          expect(metaPath).toBe(fullExpandedPath(ref, 'ctx-1', 'yaml', features))
          if (metaPath !== null) matchedNonNull = true
        }
      }
      expect(matchedNonNull, `host ${host.id} never produced a non-null expandedPath`).toBe(true)
    }
  })
})
