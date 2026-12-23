// @vitest-environment jsdom
import { renderToString } from 'react-dom/server'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { beforeEach, expect, it, vi } from 'vitest'
import type { TerminalTabProps } from '@skyhook-io/k8s-ui'
import { TerminalTab } from './TerminalTab'
const debugStopped = vi.hoisted(() => ({ current: false }))
vi.mock('./PodDebugSession', () => ({ PodDebugSession: ({ children }: { children: (stopped: boolean) => React.ReactNode }) => children(debugStopped.current) }))
const captured = vi.hoisted(() => ({ props: null as TerminalTabProps | null, read: vi.fn((): { data?: unknown } => ({})) }))
vi.mock('../../api/client', () => ({ useResource: captured.read }))
vi.mock('@skyhook-io/k8s-ui', async original => ({ ...await original<typeof import('@skyhook-io/k8s-ui')>(), TerminalTab: (props: TerminalTabProps) => { captured.props = props; return null } }))
vi.mock('../../api/config', async (importOriginal) => ({ ...await importOriginal<typeof import('../../api/config')>(), apiUrl: (path: string) => `/api${path}`, getWsUrl: (path: string) => `ws://localhost/api${path}` }))
beforeEach(() => captured.read.mockReturnValue({}))

it.each([undefined, '/bin/custom+command'])('forwards the executable and context through the shared terminal (%s)', async shell => {
  renderToString(<TerminalTab namespace="app" podName="worker" containerName="app" containers={['app', 'sidecar']} shell={shell} note="Primary" />)
  const props = captured.props!
  expect(props.command).toBe(shell); expect(props.note).toBe('Primary')
  expect(props.createDebugContainer).toBeUndefined(); expect(Boolean(props.renderDebugAction)).toBe(!shell)
  const { wsUrl } = await props.createSession('app')
  const url = new URL(wsUrl)
  expect(url.pathname).toBe('/api/pods/app/worker/exec'); expect(url.searchParams.get('container')).toBe('app')
  expect(url.searchParams.get('shell')).toBe(shell ?? null)
  expect(url.searchParams.has('uid')).toBe(false)
  const retry = await props.createSession('app', 'reviewed-pod')
  expect(new URL(retry.wsUrl).searchParams.get('uid')).toBe('reviewed-pod')
})

it('reconnects on the connection the tab was opened on, and says so once that connection has closed', async () => {
  const { observeConnectionStatus, resetConnectionBindingForTest } = await import('../../api/connectionBinding')
  resetConnectionBindingForTest()
  observeConnectionStatus({ connectionId: 'n-1' })
  renderToString(<TerminalTab namespace="app" podName="worker" containerName="app" containers={['app']} />)
  const { wsUrl } = await captured.props!.createSession('app')
  expect(new URL(wsUrl).searchParams.get('connection')).toBe('n-1')
  observeConnectionStatus({ connectionId: 'n-2' }) // switched since the tab opened
  await expect(captured.props!.createSession('app')).rejects.toThrow('the cluster connection it ran on closed')
  resetConnectionBindingForTest()
})

it('shows the ended state with Close once the connection the tab opened on is replaced', async () => {
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
  const { observeConnectionStatus, resetConnectionBindingForTest } = await import('../../api/connectionBinding')
  resetConnectionBindingForTest()
  observeConnectionStatus({ connectionId: 'n-1' })
  const onLeaveTerminal = vi.fn()
  const root = createRoot(document.createElement('div'))
  await act(async () => root.render(<TerminalTab namespace="app" podName="worker" containerName="app" containers={['app']} onLeaveTerminal={onLeaveTerminal} />))
  expect(captured.props!.endedNotice).toBeUndefined()
  await act(async () => observeConnectionStatus({ connectionId: 'n-2' }))
  expect(captured.props!.endedNotice).toContain('the cluster connection it ran on closed')
  captured.props!.onClose!()
  expect(onLeaveTerminal).toHaveBeenCalledTimes(1)
  await act(async () => root.unmount())
  resetConnectionBindingForTest()
})

it.each([[true, 'This debug container was stopped'], [false, undefined]])('ends a debug terminal once Radar stopped its container (%s)', (stopped, notice) => {
  debugStopped.current = stopped
  renderToString(<TerminalTab namespace="app" podName="worker" containerName="debug-1" containers={['debug-1']} debugSession={{ apiBase: '/api', podUID: 'reviewed', image: 'busybox' }} />)
  debugStopped.current = false
  if (notice) expect(captured.props!.endedNotice).toContain(notice)
  else expect(captured.props!.endedNotice).toBeUndefined()
})

it('treats a changed API base as a closed connection', async () => {
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
  const config = await import('../../api/config')
  const original = config.getApiBase()
  const root = createRoot(document.createElement('div'))
  await act(async () => root.render(<TerminalTab namespace="app" podName="worker" containerName="app" containers={['app']} />))
  expect(captured.props!.endedNotice).toBeUndefined()
  try {
    config.setApiBase('/clusters/other/api')
    await act(async () => root.render(<TerminalTab namespace="app" podName="worker" containerName="app" containers={['app']} />))
    expect(captured.props!.endedNotice).toContain('closed')
  } finally {
    config.setApiBase(original)
    await act(async () => root.unmount())
  }
})

it('reconnects an existing debug session to its reviewed connection without offering another container', async () => {
  const { observeConnectionStatus, resetConnectionBindingForTest } = await import('../../api/connectionBinding')
  observeConnectionStatus({ connectionId: 'reviewed-cluster' })
  renderToString(<TerminalTab namespace="demo" podName="api" containerName="debug-1" containers={['debug-1']} debugSession={{ connectionId: 'reviewed-cluster', apiBase: '/api', podUID: 'reviewed', image: 'mirror.example/debug' }} />)
  const { wsUrl } = await captured.props!.createSession('debug-1')
  expect(new URL(wsUrl).searchParams.get('connection')).toBe('reviewed-cluster')
  expect(new URL(wsUrl).searchParams.get('uid')).toBe('reviewed')
  observeConnectionStatus({ connectionId: 'next-cluster' })
  await expect(captured.props!.createSession('debug-1')).rejects.toThrow('the cluster connection it ran on closed')
  expect(renderToString(captured.props!.renderDebugAction!('debug-1', 'reviewed'))).toContain('different image')
  resetConnectionBindingForTest()
})

it('opens and retries an ordinary terminal on the UID captured in Pod details', async () => {
  renderToString(<TerminalTab namespace="demo" podName="api" podUID="fresh" containerName="tools" containers={['tools']} />)
  expect(new URL((await captured.props!.createSession('tools')).wsUrl).searchParams.get('uid')).toBe('fresh')
  expect(new URL((await captured.props!.createSession('tools', 'other')).wsUrl).searchParams.get('uid')).toBe('fresh')
})

it('only offers running regular containers and native sidecars of the original Pod', () => {
  captured.read.mockReturnValue({ data: {
    metadata: { uid: 'original' },
    spec: {
      containers: [{ name: 'api' }, { name: 'worker' }],
      initContainers: [{ name: 'mesh', restartPolicy: 'Always' }, { name: 'init' }],
    },
    status: {
      containerStatuses: [{ name: 'api', state: { terminated: {} } }, { name: 'worker', state: { running: {} } }],
      initContainerStatuses: [{ name: 'mesh', state: { running: {} } }, { name: 'init', state: { running: {} } }],
    },
  } })
  const render = (uid: string) => renderToString(<TerminalTab namespace="demo" podName="pod" podUID={uid} containerName="api" containers={['api', 'worker', 'mesh']} />)
  render('original')
  expect(captured.props?.containers).toEqual(['worker', 'mesh'])
  expect(captured.props?.containerName).toBe('api')
  render('replacement')
  expect(captured.props?.containers).toEqual([])
})
