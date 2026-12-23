// @vitest-environment jsdom
import { act, useState } from 'react'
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
const pod = (name: string, ownerKind: string, ownerName: string, labels: Record<string, string> = {}) => ({
  apiVersion: 'v1', kind: 'Pod',
  metadata: { name, namespace: 'shop', uid: name, labels, ownerReferences: [{ apiVersion: 'apps/v1', kind: ownerKind, name: ownerName, uid: ownerName, controller: true }] },
  spec: { containers: [{ name: 'c' }] },
  status: { phase: 'Running' },
})
const pods = [
  pod('api-6d5f7c9b84-aaaaa', 'ReplicaSet', 'api-6d5f7c9b84', { 'pod-template-hash': '6d5f7c9b84' }),
  // A second revision mid-rollout belongs to the Deployment too.
  pod('api-77c4d8f9b5-bbbbb', 'ReplicaSet', 'api-77c4d8f9b5', { 'pod-template-hash': '77c4d8f9b5' }),
  pod('api-gateway-5b8c6d7f9d-ccccc', 'ReplicaSet', 'api-gateway-5b8c6d7f9d', { 'pod-template-hash': '5b8c6d7f9d' }),
  pod('api-58f6b7c4d9-ddddd', 'ReplicaSet', 'api-58f6b7c4d9', { 'rollouts-pod-template-hash': '58f6b7c4d9' }),
  pod('api-standalone-eeeee', 'ReplicaSet', 'api-standalone'),
  pod('api-0', 'StatefulSet', 'api', { 'controller-revision-hash': 'api-1' }),
  pod('api-gateway-0', 'StatefulSet', 'api-gateway', { 'controller-revision-hash': 'api-gateway-1' }),
  { apiVersion: 'v1', kind: 'Pod', metadata: { name: 'api-bare', namespace: 'shop', uid: 'api-bare', labels: { 'pod-template-hash': '6d5f7c9b84' } }, spec: { containers: [{ name: 'c' }] }, status: { phase: 'Running' } },
]

let root: ReturnType<typeof createRoot>
let host: HTMLDivElement
afterEach(() => { act(() => root?.unmount()); host?.remove(); localStorage.clear(); window.history.replaceState(null, '', '/') })

async function listed(search: string): Promise<string[]> {
  window.history.replaceState(null, '', `/resources/pods${search}`)
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  await act(async () => root.render(
    <VirtuosoMockContext.Provider value={{ viewportHeight: 900, itemHeight: 48 }}>
      <KeyboardShortcutProvider>
        <ResourcesView
          namespaces={['shop']} apiResources={[kind]} resourceCounts={{ Pod: pods.length }}
          selectedKindQuery={{ isLoading: false, data: pods, resourceName: 'pods', group: '' }}
          locationPathname="/resources/pods" locationSearch={search} onNavigate={() => {}}
        />
      </KeyboardShortcutProvider>
    </VirtuosoMockContext.Provider>,
  ))
  const text = host.querySelector('table')?.textContent ?? ''
  return pods.map((p) => p.metadata.name).filter((name) => text.includes(name))
}

describe('a workload link into the Pods list', () => {
  it.each([
    ['Deployment', 'api', ['api-6d5f7c9b84-aaaaa', 'api-77c4d8f9b5-bbbbb']],
    ['Deployment', 'api-gateway', ['api-gateway-5b8c6d7f9d-ccccc']],
    ['StatefulSet', 'api', ['api-0']],
    ['ReplicaSet', 'api-standalone', ['api-standalone-eeeee']],
  ])('lists only the Pods of %s %s', async (ownerKind, ownerName, expected) => {
    expect(await listed(`?ownerKind=${ownerKind}&ownerName=${ownerName}&namespace=shop`)).toEqual(expected)
  })
})

describe('the owner filter of a workload link', () => {
  const kinds: APIResource[] = [
    kind,
    { group: '', version: 'v1', kind: 'ConfigMap', name: 'configmaps', namespaced: true, isCrd: false, verbs: ['get', 'list'] },
  ]
  const configMap = { apiVersion: 'v1', kind: 'ConfigMap', metadata: { name: 'settings', namespace: 'shop', uid: 'cm' }, data: {} }
  let go: (to: string) => void

  // Commits navigations to the address bar and the location props, as a router does.
  function Host() {
    const [url, setUrl] = useState(() => window.location.pathname + window.location.search)
    go = (to) => { window.history.pushState(null, '', to); setUrl(to) }
    const [pathname, search = ''] = url.split('?')
    const plural = pathname.split('/').pop()!
    return (
      <VirtuosoMockContext.Provider value={{ viewportHeight: 900, itemHeight: 48 }}>
        <KeyboardShortcutProvider>
          <ResourcesView
            namespaces={['shop']} apiResources={kinds} resourceCounts={{ Pod: pods.length, ConfigMap: 1 }}
            selectedKindQuery={{ isLoading: false, data: plural === 'pods' ? pods : [configMap], resourceName: plural, group: '' }}
            locationPathname={pathname} locationSearch={search && `?${search}`} onNavigate={(to) => go(to)}
          />
        </KeyboardShortcutProvider>
      </VirtuosoMockContext.Provider>
    )
  }
  const eventually = (check: () => void) => vi.waitFor(async () => { await act(async () => { await new Promise((r) => setTimeout(r, 20)) }); check() }, { timeout: 10_000 })
  const table = () => host.querySelector('table')?.textContent ?? ''

  it('applies to an open Pods list and never to another kind', async () => {
    window.history.replaceState(null, '', '/resources/configmaps?namespaces=shop')
    host = document.createElement('div'); document.body.append(host); root = createRoot(host)
    await act(async () => root.render(<Host />))
    await eventually(() => expect(table()).toContain('settings'))
    act(() => go('/resources/pods?ownerKind=Deployment&ownerName=api&namespaces=shop'))
    await eventually(() => expect(table()).toContain('api-6d5f7c9b84-aaaaa'))
    expect(table()).not.toContain('api-gateway')

    const chip = () => host.textContent!.includes('Deployment: api')
    expect(chip()).toBe(true)
    // A link that keeps the query string, as the omnibar's do.
    act(() => go('/resources/configmaps?ownerKind=Deployment&ownerName=api&namespaces=shop'))
    await eventually(() => expect(table()).toContain('settings'))
    expect(chip()).toBe(false)

    const pick = (label: string) => act(() => [...host.querySelectorAll('button')].find((b) => b.textContent?.startsWith(label))!.click())
    pick('Pod')
    await eventually(() => expect(table()).toContain('api-6d5f7c9b84-aaaaa'))
    expect(table()).not.toContain('api-gateway')
    pick('ConfigMap')
    await eventually(() => expect(table()).toContain('settings'))
  }, 30_000)
})
