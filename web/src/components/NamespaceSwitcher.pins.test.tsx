// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

const state = vi.hoisted(() => ({
  scope: {
    actives: ['team-a'],
    accessibleNamespaces: ['team-a', 'team-b'],
    kubeconfigNamespace: 'team-a',
    deniedNamespaces: [],
    mode: 'namespace' as const,
    context: 'prod' as string | undefined,
    cacheScoped: false,
    namespaceRescope: false,
    canClearNamespace: true,
    authoritative: true,
  },
}))

vi.mock('../api/client', () => ({
  useNamespaceScope: () => ({ data: state.scope, isLoading: false }),
  useSetActiveNamespace: () => ({ isPending: false, mutate: vi.fn() }),
  useCapabilities: () => ({ data: { deployment: { mode: 'local' } } }),
  useAuthMe: () => ({ data: { authEnabled: false } }),
}))

import { NamespaceSwitcher } from './NamespaceSwitcher'
import {
  PINNED_SCOPES_STORAGE_KEY,
  resetPinnedScopesForTest,
} from '../hooks/usePinnedScopes'

let root: Root
let host: HTMLDivElement

beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  resetPinnedScopesForTest()
  state.scope = { ...state.scope, context: 'prod' }
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
})

afterEach(() => {
  act(() => root.unmount())
  host.remove()
  resetPinnedScopesForTest()
  vi.unstubAllGlobals()
})

const open = () => {
  const trigger = host.querySelector<HTMLButtonElement>(
    'button[aria-label="Switch active namespaces"]',
  )!
  act(() => trigger.click())
}

test('offers no pin controls when the scope does not report a context', () => {
  state.scope = { ...state.scope, context: undefined }
  act(() => root.render(<NamespaceSwitcher />))
  open()
  expect(document.querySelector('button[aria-pressed]')).toBeNull()
  expect(localStorage.getItem(PINNED_SCOPES_STORAGE_KEY)).toBeNull()
})

test('pins a namespace under the current context and keeps the next context separate', () => {
  act(() => root.render(<NamespaceSwitcher />))
  open()

  const pin = document.querySelector<HTMLButtonElement>(
    'button[aria-label="Pin team-b to top"]',
  )!
  act(() => pin.click())

  const stored = JSON.parse(localStorage.getItem(PINNED_SCOPES_STORAGE_KEY)!)
  expect(stored.namespaces).toEqual({ prod: ['team-b'] })
  expect(
    document.querySelector('button[aria-label="Unpin team-b from top"]'),
  ).not.toBeNull()

  act(() =>
    host
      .querySelector<HTMLButtonElement>(
        'button[aria-label="Switch active namespaces"]',
      )!
      .click(),
  )
  state.scope = { ...state.scope, context: 'staging' }
  act(() => root.render(<NamespaceSwitcher />))
  open()
  expect(
    document.querySelector('button[aria-label="Pin team-b to top"]'),
  ).not.toBeNull()
})
