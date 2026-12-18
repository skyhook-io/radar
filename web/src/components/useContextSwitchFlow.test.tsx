// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { ContextInfo } from '../types'

const mocks = vi.hoisted(() => ({
  connection: { errorType: undefined as string | undefined },
  mutateAsync: vi.fn(),
  setFailedSwitch: vi.fn(),
  startSwitch: vi.fn(),
  counts: { portForwards: 0, execSessions: 0, localTerminals: 0, total: 0 },
}))
vi.mock('../api/client', () => ({
  useSwitchContext: () => ({ mutateAsync: mocks.mutateAsync, isPending: false, isError: false, error: null }),
  fetchSessionCounts: async () => mocks.counts,
  SwitchContextError: class extends Error {},
}))
vi.mock('../context/ConnectionContext', () => ({ useConnection: () => ({ connection: mocks.connection }) }))
vi.mock('../context/ContextSwitchContext', () => ({
  useContextSwitch: () => ({
    startSwitch: mocks.startSwitch,
    endSwitch: vi.fn(),
    setOpenAfterSwitch: vi.fn(),
    setFailedSwitch: mocks.setFailedSwitch,
  }),
}))
vi.mock('./ui/Toast', () => ({ useToast: () => ({ showError: vi.fn() }) }))

const { useContextSwitchFlow } = await import('./useContextSwitchFlow')

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let root: Root
const seen = vi.fn<(flow: ReturnType<typeof useContextSwitchFlow>) => void>()
const flow = () => seen.mock.lastCall![0]

function Probe() {
  seen(useContextSwitchFlow())
  return null
}

beforeEach(() => {
  vi.clearAllMocks()
  mocks.connection.errorType = undefined
  mocks.counts = { portForwards: 0, execSessions: 0, localTerminals: 0, total: 0 }
  root = createRoot(document.createElement('div'))
  act(() => root.render(<Probe />))
})
afterEach(() => act(() => root.unmount()))

const ctx = (name: string, isCurrent: boolean) => ({ name, cluster: name, user: 'u', namespace: '', isCurrent }) as ContextInfo

describe('useContextSwitchFlow', () => {
  it('picking the cluster you are still on dismisses a refused switch without switching', async () => {
    await act(() => flow().requestSwitch(ctx('current', true)))
    expect(mocks.setFailedSwitch).toHaveBeenCalledWith(null)
    expect(mocks.startSwitch).not.toHaveBeenCalled()
    expect(mocks.mutateAsync).not.toHaveBeenCalled()
  })

  it('selecting the stopped target starts a fresh tracked switch', async () => {
    mocks.connection.errorType = 'switch-stopped'
    await act(() => flow().requestSwitch(ctx('current', true)))
    expect(mocks.mutateAsync).toHaveBeenCalledWith({ name: 'current' })
  })

  it('picking another cluster still switches', async () => {
    await act(() => flow().requestSwitch(ctx('staging', false)))
    expect(mocks.mutateAsync).toHaveBeenCalledWith({ name: 'staging' })
  })

  it('asks first only for the live sessions a switch ends, as the server counts them', async () => {
    mocks.counts = { portForwards: 0, execSessions: 0, localTerminals: 2, total: 2 }
    await act(() => flow().requestSwitch(ctx('staging', false)))
    expect(mocks.mutateAsync).toHaveBeenCalledTimes(1)

    for (const counts of [
      { portForwards: 1, execSessions: 1, localTerminals: 0, total: 2 },
      { portForwards: 0, execSessions: 1, localTerminals: 0, total: 1 },
      { portForwards: 1, execSessions: 0, localTerminals: 0, total: 1 },
    ]) {
      mocks.mutateAsync.mockClear()
      mocks.counts = counts
      await act(() => flow().requestSwitch(ctx('staging', false)))
      expect(mocks.mutateAsync).not.toHaveBeenCalled()
      const host = document.body.appendChild(document.createElement('div'))
      const dialog = createRoot(host)
      act(() => dialog.render(<>{flow().confirmDialog}</>))
      expect(document.body.textContent?.includes('1 terminal session')).toBe(counts.execSessions === 1)
      expect(document.body.textContent?.includes('1 port forward')).toBe(counts.portForwards === 1)
      act(() => dialog.unmount())
      host.remove()
    }
  })
})
