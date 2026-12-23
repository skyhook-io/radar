// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

const requestSwitch = vi.hoisted(() => vi.fn())

vi.mock('../api/client', () => ({
  useContexts: () => ({
    data: [
      {
        name: 'prod',
        cluster: 'prod',
        user: 'u',
        namespace: 'default',
        isCurrent: true,
      },
      {
        name: 'staging',
        cluster: 'staging',
        user: 'u',
        namespace: 'default',
        isCurrent: false,
      },
    ],
    isLoading: false,
  }),
  useClusterInfo: () => ({ data: { context: 'prod' } }),
  useCapabilities: () => ({ data: { configManagement: 'config' } }),
}))
vi.mock('../context/ConnectionContext', () => ({
  useConnection: () => ({
    connection: { context: 'prod' },
    contextSwitch: undefined,
  }),
}))
vi.mock('../context/ContextSwitchContext', () => ({
  useContextSwitch: () => ({
    failedSwitch: false,
    dismissed: false,
    setDismissed: vi.fn(),
    targetContext: null,
  }),
}))
vi.mock('./useContextSwitchFlow', () => ({
  useContextSwitchFlow: () => ({
    requestSwitch,
    isPending: false,
    errorText: undefined,
    confirmDialog: null,
  }),
}))

import { ContextSwitcher } from './ContextSwitcher'
import {
  PINNED_SCOPES_STORAGE_KEY,
  resetPinnedScopesForTest,
} from '../hooks/usePinnedScopes'

let root: Root
let host: HTMLDivElement

beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  resetPinnedScopesForTest()
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
})

afterEach(() => {
  act(() => root.unmount())
  host.remove()
  resetPinnedScopesForTest()
  vi.unstubAllGlobals()
  vi.clearAllMocks()
})

test('pins a context from its row and moves it first without switching clusters', () => {
  act(() => root.render(<ContextSwitcher />))
  act(() => host.querySelector<HTMLButtonElement>('button')!.click())

  const pin = host.querySelector<HTMLButtonElement>(
    'button[aria-label="Pin staging to top"]',
  )!
  expect(pin).not.toBeNull()
  act(() => pin.click())

  const rows = [
    ...host.querySelectorAll<HTMLButtonElement>('button[data-highlighted]'),
  ]
  expect(rows).toHaveLength(2)
  expect(rows[0].textContent).toContain('staging')
  expect(rows[1].textContent).toContain('prod')
  expect(
    host.querySelector('button[aria-label="Unpin staging from top"]'),
  ).not.toBeNull()
  expect(requestSwitch).not.toHaveBeenCalled()

  const stored = JSON.parse(localStorage.getItem(PINNED_SCOPES_STORAGE_KEY)!)
  expect(stored.contexts).toEqual(['staging'])
})
