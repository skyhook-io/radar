// @vitest-environment jsdom
import { act, useImperativeHandle } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import {
  PINNED_SCOPES_STORAGE_KEY,
  resetPinnedScopesForTest,
  usePinnedScopes,
} from './usePinnedScopes'

type PinnedScopesHook = ReturnType<typeof usePinnedScopes>

function Probe({ api }: { api: { current: PinnedScopesHook | null } }) {
  const value = usePinnedScopes()
  useImperativeHandle(api, () => value, [value])
  return null
}

let root: Root
let container: HTMLDivElement
let api: { current: PinnedScopesHook | null }

beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  resetPinnedScopesForTest()
  api = { current: null }
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => root.render(<Probe api={api} />))
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
  resetPinnedScopesForTest()
  vi.unstubAllGlobals()
})

test('toggles context pins and writes them to local storage', () => {
  expect(api.current!.pinnedContexts).toEqual([])

  act(() => api.current!.toggleContext('prod'))
  act(() => api.current!.toggleContext('staging'))
  expect(api.current!.pinnedContexts).toEqual(['prod', 'staging'])
  expect(
    JSON.parse(localStorage.getItem(PINNED_SCOPES_STORAGE_KEY)!).contexts,
  ).toEqual(['prod', 'staging'])

  act(() => api.current!.toggleContext('prod'))
  expect(api.current!.pinnedContexts).toEqual(['staging'])
})

test('keeps namespace pins separate per context and removes empty contexts', () => {
  act(() => api.current!.toggleNamespace('prod', 'payments'))
  act(() => api.current!.toggleNamespace('prod', 'default'))
  act(() => api.current!.toggleNamespace('staging', 'payments'))

  expect(api.current!.pinnedNamespacesFor('prod')).toEqual([
    'payments',
    'default',
  ])
  expect(api.current!.pinnedNamespacesFor('staging')).toEqual(['payments'])

  act(() => api.current!.toggleNamespace('prod', 'payments'))
  expect(api.current!.pinnedNamespacesFor('prod')).toEqual(['default'])
  act(() => api.current!.toggleNamespace('prod', 'default'))
  expect(api.current!.pinnedNamespacesFor('prod')).toEqual([])

  const stored = JSON.parse(localStorage.getItem(PINNED_SCOPES_STORAGE_KEY)!)
  expect(stored.namespaces).toEqual({ staging: ['payments'] })
})

test('ignores empty context and namespace names', () => {
  act(() => api.current!.toggleContext(''))
  act(() => api.current!.toggleNamespace('', 'payments'))
  act(() => api.current!.toggleNamespace('prod', ''))
  expect(api.current!.pinnedContexts).toEqual([])
  expect(api.current!.pinnedNamespacesFor('prod')).toEqual([])
  expect(localStorage.getItem(PINNED_SCOPES_STORAGE_KEY)).toBeNull()
})

test('preserves leading and trailing spaces in context identities', () => {
  act(() => api.current!.toggleContext(' prod '))
  act(() => api.current!.toggleNamespace(' prod ', 'payments'))

  expect(api.current!.pinnedContexts).toEqual([' prod '])
  expect(api.current!.pinnedNamespacesFor(' prod ')).toEqual(['payments'])
  expect(api.current!.pinnedNamespacesFor('prod')).toEqual([])
})

test('updates every mounted consumer of the store', () => {
  const secondApi: { current: PinnedScopesHook | null } = { current: null }
  const secondContainer = document.createElement('div')
  document.body.appendChild(secondContainer)
  const secondRoot = createRoot(secondContainer)
  act(() => secondRoot.render(<Probe api={secondApi} />))

  act(() => api.current!.toggleContext('prod'))
  expect(secondApi.current!.pinnedContexts).toEqual(['prod'])
  act(() => secondApi.current!.toggleNamespace('prod', 'payments'))
  expect(api.current!.pinnedNamespacesFor('prod')).toEqual(['payments'])

  act(() => secondRoot.unmount())
  secondContainer.remove()
})

test('reloads valid pins from another tab and drops duplicate or malformed entries', () => {
  localStorage.setItem(
    PINNED_SCOPES_STORAGE_KEY,
    JSON.stringify({
      contexts: ['prod', 'prod', '', 42, ' prod '],
      namespaces: {
        prod: ['payments', 'payments', ''],
        staging: 'not-a-list',
        empty: [],
      },
    }),
  )
  act(() => {
    window.dispatchEvent(
      new StorageEvent('storage', { key: PINNED_SCOPES_STORAGE_KEY }),
    )
  })

  expect(api.current!.pinnedContexts).toEqual(['prod', ' prod '])
  expect(api.current!.pinnedNamespacesFor('prod')).toEqual(['payments'])
  expect(api.current!.pinnedNamespacesFor('staging')).toEqual([])
  expect(api.current!.pinnedNamespacesFor('empty')).toEqual([])
})

test('merges unsynced pins from storage before applying a toggle', () => {
  localStorage.setItem(
    PINNED_SCOPES_STORAGE_KEY,
    JSON.stringify({ contexts: ['prod'], namespaces: { prod: ['payments'] } }),
  )

  act(() => api.current!.toggleContext('staging'))

  const stored = JSON.parse(localStorage.getItem(PINNED_SCOPES_STORAGE_KEY)!)
  expect(stored.contexts).toEqual(['prod', 'staging'])
  expect(stored.namespaces).toEqual({ prod: ['payments'] })
})
