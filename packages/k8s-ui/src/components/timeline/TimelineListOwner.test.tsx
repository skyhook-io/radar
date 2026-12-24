// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { VirtuosoMockContext } from 'react-virtuoso'
import type { APIResource, OwnerInfo } from '../../types'
import { initNavigationMap, resetNavigationMap } from '../../utils/navigation'
import { TimelineList } from './TimelineList'

const resource = (group: string, kind: string, name: string, namespaced: boolean): APIResource =>
  ({ group, version: 'v1', kind, name, namespaced, isCrd: true, verbs: ['list'] })

let container: HTMLDivElement
let root: Root

beforeEach(() => {
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
  initNavigationMap([
    resource('postgresql.cnpg.io', 'Cluster', 'clusters', true),
    resource('cluster.x-k8s.io', 'Cluster', 'clusters', true),
    resource('kubeflow.org', 'Profile', 'profiles', false),
  ])
  container = document.createElement('div')
  root = createRoot(container)
})
afterEach(() => {
  act(() => root.unmount())
  resetNavigationMap()
})

it.each<[string, OwnerInfo, object]>([
  ['names the API group of a kind several products share',
    { kind: 'Cluster', name: 'db', apiVersion: 'postgresql.cnpg.io/v1' },
    { kind: 'clusters', group: 'postgresql.cnpg.io', namespace: 'shop', name: 'db' }],
  ['drops the namespace of the owned object for a cluster-scoped owner',
    { kind: 'Profile', name: 'team-a', apiVersion: 'kubeflow.org/v1' },
    { kind: 'profiles', group: 'kubeflow.org', namespace: '', name: 'team-a' }],
  ['still opens an owner recorded without an apiVersion',
    { kind: 'StatefulSet', name: 'db' },
    { kind: 'statefulsets', group: undefined, namespace: 'shop', name: 'db' }],
])('owner link %s', async (_, owner, opened) => {
  const onResourceClick = vi.fn()
  await act(async () => root.render(
    <VirtuosoMockContext.Provider value={{ viewportHeight: 800, itemHeight: 100 }}>
      <TimelineList
        compact
        events={[{
          id: 'owned', timestamp: new Date().toISOString(), source: 'informer', eventType: 'update',
          kind: 'Secret', apiVersion: 'v1', namespace: 'shop', name: 'owned', owner,
          diff: { summary: 'changed', fields: [{ path: 'type', oldValue: 'a', newValue: 'b' }] },
        }]}
        isLoading={false}
        onResourceClick={onResourceClick}
      />
    </VirtuosoMockContext.Provider>,
  ))
  const link = [...container.querySelectorAll('button')].find(b => b.getAttribute('aria-label')?.startsWith(`${owner.kind}: `))!
  act(() => link.click())
  expect(onResourceClick).toHaveBeenCalledExactlyOnceWith(opened)
})
