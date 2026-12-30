// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ManagedResourceRenderer } from './ManagedResourceRenderer'
import { initNavigationMap, resetNavigationMap } from '../../../utils/navigation'

const served = (group: string, kind: string, name: string, namespaced: boolean) =>
  ({ group, version: 'v1', kind, name, namespaced, isCrd: true, verbs: ['get'] })

async function clickLink(data: any, text: string, afterRender?: () => void) {
  const container = document.createElement('div')
  const root = createRoot(container)
  const onNavigate = vi.fn()
  await act(async () => root.render(<ManagedResourceRenderer data={data} onNavigate={onNavigate} />))
  if (afterRender) await act(async () => afterRender())
  const link = [...container.querySelectorAll('button')].find(button => button.textContent === text)
  await act(async () => link!.click())
  await act(async () => root.unmount())
  return onNavigate.mock.lastCall?.[0]
}

const managed = (apiVersion: string, namespace: string | undefined, providerConfigRef: any, ownerKind = 'Platform') => ({
  apiVersion,
  kind: 'Object',
  metadata: {
    name: 'orders-db',
    namespace,
    ownerReferences: [{ apiVersion: 'demo.example.io/v1', kind: ownerKind, name: 'parent', controller: true }],
  },
  spec: { providerConfigRef },
})

const discovered = [
  served('demo.example.io', 'Platform', 'platforms', false),
  served('demo.example.io', 'AppStack', 'appstacks', true),
  served('kubernetes.crossplane.io', 'ProviderConfig', 'providerconfigs', false),
  served('kubernetes.m.crossplane.io', 'ProviderConfig', 'providerconfigs', true),
  served('kubernetes.m.crossplane.io', 'ClusterProviderConfig', 'clusterproviderconfigs', false),
  served('aws.upbound.io', 'ProviderConfig', 'providerconfigs', false),
]

describe('ManagedResourceRenderer links', () => {
  beforeEach(() => {
    Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
    initNavigationMap(discovered)
  })
  afterEach(() => {
    resetNavigationMap()
    Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: false })
  })

  const namespacedMR = 'kubernetes.m.crossplane.io/v1alpha1'

  it('opens a cluster-scoped composite without a namespace', async () => {
    expect(await clickLink(managed(namespacedMR, 'shop', { name: 'shared' }), 'parent'))
      .toEqual({ kind: 'platforms', group: 'demo.example.io', namespace: '', name: 'parent' })
  })

  it("opens a namespaced composite in the managed resource's namespace", async () => {
    expect(await clickLink(managed(namespacedMR, 'shop', { name: 'shared' }, 'AppStack'), 'parent'))
      .toEqual({ kind: 'appstacks', group: 'demo.example.io', namespace: 'shop', name: 'parent' })
  })

  it('opens a ClusterProviderConfig as its own cluster-scoped kind', async () => {
    expect(await clickLink(managed(namespacedMR, 'shop', { kind: 'ClusterProviderConfig', name: 'shared' }), 'shared'))
      .toEqual({ kind: 'clusterproviderconfigs', group: 'kubernetes.m.crossplane.io', namespace: '', name: 'shared' })
  })

  it("opens a namespaced ProviderConfig in the managed resource's own API group", async () => {
    expect(await clickLink(managed(namespacedMR, 'shop', { kind: 'ProviderConfig', name: 'default' }), 'default'))
      .toEqual({ kind: 'providerconfigs', group: 'kubernetes.m.crossplane.io', namespace: 'shop', name: 'default' })
  })

  it('finds the ProviderConfig a provider family serves from a parent group', async () => {
    expect(await clickLink(managed('s3.aws.upbound.io/v1beta1', undefined, { name: 'default' }), 'default'))
      .toEqual({ kind: 'providerconfigs', group: 'aws.upbound.io', namespace: '', name: 'default' })
  })

  it('leaves the group out when no related group serves the kind', async () => {
    expect(await clickLink(managed('things.unrelated.test/v1', undefined, { name: 'default' }), 'default'))
      .toEqual({ kind: 'providerconfigs', group: undefined, namespace: '', name: 'default' })
  })

  it("does not reach another provider's group when the family's own is missing", async () => {
    initNavigationMap([served('upbound.io', 'ProviderConfig', 'providerconfigs', false)])
    expect(await clickLink(managed('s3.aws.upbound.io/v1beta1', undefined, { name: 'default' }), 'default'))
      .toEqual({ kind: 'providerconfigs', group: undefined, namespace: '', name: 'default' })
  })

  it('updates both links when discovery loads after the first render', async () => {
    const data = managed(namespacedMR, 'shop', { kind: 'ProviderConfig', name: 'default' })
    const discoveryLoads = () => initNavigationMap(discovered)
    resetNavigationMap()
    expect(await clickLink(data, 'parent', discoveryLoads)).toMatchObject({ kind: 'platforms', namespace: '' })
    resetNavigationMap()
    expect(await clickLink(data, 'default', discoveryLoads)).toMatchObject({ group: 'kubernetes.m.crossplane.io', namespace: 'shop' })
  })
})
