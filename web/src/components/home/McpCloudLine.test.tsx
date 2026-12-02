// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { McpCloudLine } from './McpCloudLine'
import { clearHintMemory } from '../cloudHints/hintStorage'

type CloudConnect = { lane: 'driver' | 'wizard'; appUrl?: string } | undefined

const state = vi.hoisted(() => ({
  embedded: false,
  cloudConnect: undefined as CloudConnect,
  mode: 'local' as string | undefined,
  connection: 'connected',
  discovered: { data: undefined as unknown, isError: false, isPending: false },
  discoverEnabled: [] as boolean[],
}))
const openCloudFunnel = vi.hoisted(() => vi.fn())

vi.mock('../../context/NavCustomization', () => ({ useNavCustomization: () => ({ embedded: state.embedded }) }))
vi.mock('../../context/ConnectionContext', () => ({
  useConnection: () => ({ connection: { state: state.connection } }),
}))
vi.mock('../../api/client', () => ({
  useCapabilities: () => ({ data: { cloudConnect: state.cloudConnect, deployment: { mode: state.mode } } }),
  useClusterInfo: () => ({ data: { context: 'kind-dev' } }),
  useCloudInstallDiscover: (enabled: boolean) => {
    state.discoverEnabled.push(enabled)
    return enabled ? state.discovered : { data: undefined, isError: false, isPending: false }
  },
}))
vi.mock('../cloudHints/cloudHints', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../cloudHints/cloudHints')>()),
  openCloudFunnel,
}))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let root: Root
let host: HTMLDivElement

function render(onBeforeOpen?: () => void) {
  act(() => root.render(<McpCloudLine onBeforeOpen={onBeforeOpen} />))
}

function remount() {
  act(() => root.unmount())
  root = createRoot(host)
  render()
}

const button = (name: RegExp) => [...host.querySelectorAll('button')].find((b) => name.test(b.textContent ?? '') || name.test(b.getAttribute('aria-label') ?? ''))

beforeEach(() => {
  state.embedded = false
  state.cloudConnect = { lane: 'driver', appUrl: 'https://app.radarhq.io' }
  state.mode = 'local'
  state.connection = 'connected'
  state.discovered = { data: { connected: [], partialScan: false }, isError: false, isPending: false }
  state.discoverEnabled = []
  openCloudFunnel.mockReset()
  window.localStorage.clear()
  clearHintMemory()
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
})

afterEach(() => {
  act(() => root.unmount())
  host.remove()
  vi.restoreAllMocks()
})

describe('McpCloudLine', () => {
  it('names the local limit and opens the Radar Cloud dialog after closing its host', () => {
    const order: string[] = []
    openCloudFunnel.mockImplementation(() => order.push('cloud'))
    render(() => order.push('close'))
    expect(host.textContent).toContain('This endpoint covers this cluster while Radar runs on this machine.')
    expect(host.textContent).toContain('gives one endpoint for every connected cluster, reachable from anywhere.')
    act(() => button(/^Radar Cloud$/)!.click())
    expect(order).toEqual(['close', 'cloud'])
    expect(openCloudFunnel).toHaveBeenCalledWith('mcp')
  })

  it('does not talk about this machine for an in-cluster Radar', () => {
    state.cloudConnect = { lane: 'wizard', appUrl: 'https://app.radarhq.io' }
    state.mode = 'in-cluster'
    render()
    expect(host.textContent).toContain('This endpoint covers this cluster only.')
    expect(host.textContent).not.toContain('this machine')
    expect(state.discoverEnabled.every((e) => !e)).toBe(true)
  })

  it.each([
    ['the server sends no cloudConnect (cloud mode, tunneled, out of cohort)', () => { state.cloudConnect = undefined }],
    ['an embedding host renders Radar', () => { state.embedded = true }],
  ])('renders nothing when %s', (_, arrange) => {
    arrange()
    render()
    expect(host.innerHTML).toBe('')
    expect(state.discoverEnabled.every((e) => !e)).toBe(true)
  })

  it('stays hidden after dismissal across remounts', () => {
    render()
    act(() => button(/Hide this line/)!.click())
    expect(host.innerHTML).toBe('')
    expect(window.localStorage.getItem('radar.cloudHint.mcp.dismissed')).toBe('true')
    remount()
    expect(host.innerHTML).toBe('')
  })

  it('renders and holds a dismissal when storage is denied', () => {
    const denied = () => { throw new DOMException('denied', 'SecurityError') }
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(denied)
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(denied)
    render()
    expect(host.textContent).toContain('Radar Cloud')
    act(() => button(/Hide this line/)!.click())
    expect(host.innerHTML).toBe('')
    remount()
    expect(host.innerHTML).toBe('')
  })

  it('points to Radar Cloud agent setup when this cluster is already connected to this Hub', () => {
    state.discovered = {
      data: { connected: [{ namespace: 'radar', deployment: 'radar', clusterUrl: 'https://app.radarhq.io/clusters/c1' }], partialScan: false },
      isError: false,
      isPending: false,
    }
    render()
    const link = host.querySelector('a')
    expect(link?.textContent).toBe('Radar Cloud')
    expect(host.textContent).toContain('This cluster is already connected to Radar Cloud. Set up an agent there to use one endpoint for every connected cluster.')
    expect(link?.getAttribute('href')).toBe('https://app.radarhq.io/agents?utm_source=radar-oss&utm_medium=app&utm_campaign=cloud-modal&utm_content=mcp-dialog-agents-link')
    expect(button(/^Radar Cloud$/)).toBeUndefined()
  })

  it.each([
    ['the connected Radar names no cluster page on this Hub', { data: { connected: [{ namespace: 'radar', deployment: 'radar', hubHost: 'hub.example.com' }], partialScan: false }, isError: false, isPending: false }],
    ['the lookup failed', { data: undefined, isError: true, isPending: false }],
  ])('keeps the dialog link when %s', (_, discovered) => {
    state.discovered = discovered
    render()
    expect(host.querySelector('a')).toBeNull()
    expect(button(/^Radar Cloud$/)).toBeTruthy()
  })

  it('shows nothing until the lookup answers', () => {
    state.discovered = { data: undefined, isError: false, isPending: true }
    render()
    expect(host.innerHTML).toBe('')
  })

  it('skips the lookup while the cluster is unreachable', () => {
    state.connection = 'disconnected'
    render()
    expect(state.discoverEnabled.every((e) => !e)).toBe(true)
    expect(button(/^Radar Cloud$/)).toBeTruthy()
  })
})
