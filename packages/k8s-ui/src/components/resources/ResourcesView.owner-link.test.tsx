// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { VirtuosoMockContext } from 'react-virtuoso'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ResourcesView } from './ResourcesView'
import { KeyboardShortcutProvider } from '../../hooks/useKeyboardShortcuts'
import type { APIResource } from '../../types'

;(globalThis as any).IS_REACT_ACT_ENVIRONMENT = true
window.matchMedia = vi.fn().mockReturnValue({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() })
Element.prototype.scrollIntoView = vi.fn()

const kind: APIResource = { group: '', version: 'v1', kind: 'Pod', name: 'pods', namespaced: true, isCrd: false, verbs: ['get', 'list'] }
const pod = (name: string, ownerKind: string, ownerName: string, labels: Record<string, string> = {}, namespace = 'shop', apiVersion = 'apps/v1') => ({
  apiVersion: 'v1', kind: 'Pod',
  metadata: { name, namespace, uid: name, labels, ownerReferences: [{ apiVersion, kind: ownerKind, name: ownerName, uid: ownerName, controller: true }] },
  spec: { containers: [{ name: 'c' }] },
  status: { phase: 'Running' },
})
const jobPod = pod('migrate-ggggg', 'Job', 'migrate', {}, 'shop', 'batch/v1')
const pods = [
  pod('api-6d5f7c9b84-aaaaa', 'ReplicaSet', 'api-6d5f7c9b84', { 'pod-template-hash': '6d5f7c9b84' }),
  // A second revision mid-rollout belongs to the Deployment too.
  pod('api-77c4d8f9b5-bbbbb', 'ReplicaSet', 'api-77c4d8f9b5', { 'pod-template-hash': '77c4d8f9b5' }),
  pod('api-gateway-5b8c6d7f9d-ccccc', 'ReplicaSet', 'api-gateway-5b8c6d7f9d', { 'pod-template-hash': '5b8c6d7f9d' }),
  // An Argo Rollout's ReplicaSet is in apps too; only the label tells them apart.
  pod('api-58f6b7c4d9-ddddd', 'ReplicaSet', 'api-58f6b7c4d9', { 'rollouts-pod-template-hash': '58f6b7c4d9' }),
  pod('api-4c9d8b7f6d-fffff', 'ReplicaSet', 'api-4c9d8b7f6d', { 'pod-template-hash': '4c9d8b7f6d' }, 'staging'),
  pod('api-standalone-eeeee', 'ReplicaSet', 'api-standalone'),
  pod('api-0', 'StatefulSet', 'api', { 'controller-revision-hash': 'api-1' }),
  pod('api-gateway-0', 'StatefulSet', 'api-gateway', { 'controller-revision-hash': 'api-gateway-1' }),
  // Custom controllers that reuse built-in kind names.
  pod('custom-rs-hhhhh', 'ReplicaSet', 'api-3f7d9c6b58', { 'pod-template-hash': '3f7d9c6b58' }, 'shop', 'example.com/v1'),
  pod('custom-sts-iiiii', 'StatefulSet', 'api', {}, 'shop', 'example.com/v1'),
  // Controlled by a Job, with the Deployment as a second owner.
  { ...jobPod, metadata: { ...jobPod.metadata, ownerReferences: [...jobPod.metadata.ownerReferences, { apiVersion: 'apps/v1', kind: 'Deployment', name: 'api', uid: 'api' }] } },
  { apiVersion: 'v1', kind: 'Pod', metadata: { name: 'api-bare', namespace: 'shop', uid: 'api-bare', labels: { 'pod-template-hash': '6d5f7c9b84' } }, spec: { containers: [{ name: 'c' }] }, status: { phase: 'Running' } },
]

let root: ReturnType<typeof createRoot>
let host: HTMLDivElement
afterEach(() => { act(() => root?.unmount()); host?.remove(); localStorage.clear(); window.history.replaceState(null, '', '/') })

const configMaps: APIResource = { ...kind, kind: 'ConfigMap', name: 'configmaps' }
const settings = { apiVersion: 'v1', kind: 'ConfigMap', metadata: { name: 'settings', namespace: 'shop', uid: 'cm' }, data: {} }

async function show(plural: 'pods' | 'configmaps', search: string, onNavigate: (path: string, options?: { replace?: boolean }) => void = () => {}) {
  window.history.replaceState(null, '', `/resources/${plural}${search}`)
  if (!host?.isConnected) { host = document.createElement('div'); document.body.append(host); root = createRoot(host) }
  await act(async () => root.render(
    <VirtuosoMockContext.Provider value={{ viewportHeight: 900, itemHeight: 48 }}>
      <KeyboardShortcutProvider>
        <ResourcesView
          namespaces={['shop']} apiResources={[kind, configMaps]} resourceCounts={{ Pod: pods.length, ConfigMap: 1 }}
          selectedKindQuery={{ isLoading: false, data: plural === 'pods' ? pods : [settings], resourceName: plural, group: '' }}
          locationPathname={`/resources/${plural}`} locationSearch={search} onNavigate={onNavigate}
        />
      </KeyboardShortcutProvider>
    </VirtuosoMockContext.Provider>,
  ))
}

const table = () => host.querySelector('table')?.textContent ?? ''
const listed = () => pods.map((p) => p.metadata.name).filter((name) => table().includes(name))
const chip = () => /Deployment: [\w/-]*api/.exec(host.textContent!)?.[0]
const shopApi = ['api-6d5f7c9b84-aaaaa', 'api-77c4d8f9b5-bbbbb']

describe('a workload link into the Pods list', () => {
  it.each([
    ['apps', 'Deployment', 'api', shopApi],
    ['apps', 'Deployment', 'api-gateway', ['api-gateway-5b8c6d7f9d-ccccc']],
    ['example.com', 'Deployment', 'api', ['custom-rs-hhhhh']],
    ['apps', 'StatefulSet', 'api', ['api-0']],
    ['example.com', 'StatefulSet', 'api', ['custom-sts-iiiii']],
    ['apps', 'ReplicaSet', 'api-standalone', ['api-standalone-eeeee']],
  ])('lists only the Pods of %s %s %s', async (ownerGroup, ownerKind, ownerName, expected) => {
    await show('pods', `?ownerGroup=${ownerGroup}&ownerKind=${ownerKind}&ownerName=${ownerName}&ownerNamespace=shop&namespace=shop`)
    expect(listed()).toEqual(expected)
  })

  it.each([
    ['all namespaces', '&ownerNamespace=shop', shopApi],
    ['another namespace', '&ownerNamespace=shop&namespaces=staging', shopApi],
    ['one namespace, for a link without ownerNamespace', '&namespaces=shop', shopApi],
    ['all namespaces, for a link without ownerNamespace', '', ['api-6d5f7c9b84-aaaaa', 'api-77c4d8f9b5-bbbbb', 'api-4c9d8b7f6d-fffff']],
  ])('keeps to the workload\'s namespace with the picker on %s', async (_, search, expected) => {
    // The list holds both namespaces here, so only the owner filter can tell them apart.
    await show('pods', `?ownerGroup=apps&ownerKind=Deployment&ownerName=api${search}`)
    expect(listed()).toEqual(expected)
  })

  it('matches a link without a group by kind and name', async () => {
    await show('pods', '?ownerKind=StatefulSet&ownerName=api&ownerNamespace=shop')
    expect(listed()).toEqual(['api-0', 'custom-sts-iiiii'])
    await show('pods', '?ownerKind=Deployment&ownerName=api&ownerNamespace=shop')
    expect(listed()).toEqual([...shopApi, 'custom-rs-hhhhh'])
  })

  it('applies when the view is already open on another kind', async () => {
    await show('configmaps', '')
    await show('pods', '?ownerGroup=apps&ownerKind=Deployment&ownerName=api&ownerNamespace=shop')
    expect(chip()).toBe('Deployment: shop/api')
    expect(listed()).toEqual(shopApi)
  })

  it.each([
    ['its own button', () => [...host.querySelectorAll('span')].find((s) => s.textContent === 'Deployment: shop/api')!.querySelector('button')!],
    ['Clear filters', () => [...host.querySelectorAll('button')].find((b) => b.textContent?.startsWith('Clear filters'))!],
  ])('is removed from the list and the URL by %s', async (_, button) => {
    const onNavigate = vi.fn()
    await show('pods', '?ownerGroup=apps&ownerKind=Deployment&ownerName=api&ownerNamespace=shop&namespaces=shop', onNavigate)
    await act(async () => button().click())
    expect(chip()).toBeUndefined()
    expect(listed()).toEqual(pods.map((p) => p.metadata.name))
    expect(onNavigate).toHaveBeenLastCalledWith('/resources/pods?namespaces=shop', { replace: true })
  })

  it('is left out of the URL when the sidebar opens another kind', async () => {
    const onNavigate = vi.fn()
    await show('pods', '?ownerGroup=apps&ownerKind=Deployment&ownerName=api&ownerNamespace=shop&namespaces=shop', onNavigate)
    await act(async () => [...host.querySelectorAll('button')].find((b) => b.textContent?.startsWith('ConfigMap'))!.click())
    expect(onNavigate.mock.calls.map(([path]) => path)).toEqual(['/resources/configmaps?namespaces=shop'])
  })

  it('is dropped from the URL on another kind, and Pods is unfiltered afterwards', async () => {
    const onNavigate = vi.fn()
    await show('pods', '?ownerGroup=apps&ownerKind=Deployment&ownerName=api&ownerNamespace=shop&namespaces=shop')
    await show('configmaps', '?ownerGroup=apps&ownerKind=Deployment&ownerName=api&ownerNamespace=shop&namespaces=shop', onNavigate)
    expect(chip()).toBeUndefined()
    expect(onNavigate).toHaveBeenLastCalledWith('/resources/configmaps?namespaces=shop', { replace: true })
    await show('configmaps', '?namespaces=shop')
    expect(table()).toContain('settings')
    await show('pods', '?namespaces=shop')
    expect(chip()).toBeUndefined()
    expect(listed()).toEqual(pods.map((p) => p.metadata.name))
  })
})
