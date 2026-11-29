// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { TerminalTab, type TerminalTabProps } from './TerminalTab'

const xterms = vi.hoisted(() => ({ created: 0, disposed: 0 }))
vi.mock('@xterm/xterm', () => ({
  Terminal: class {
    constructor() { xterms.created++ }
    rows = 24
    cols = 80
    loadAddon() {}
    open() {}
    resize() {}
    focus() {}
    dispose() { xterms.disposed++ }
    write() {}
    onData() {}
    attachCustomKeyEventHandler() {}
  },
}))
vi.mock('@xterm/addon-fit', () => ({ FitAddon: class { proposeDimensions() { return { rows: 24, cols: 80 } } } }))
vi.mock('@xterm/addon-web-links', () => ({ WebLinksAddon: class {} }))
vi.mock('./terminalClipboard', () => ({ setupTerminalClipboard: () => () => {}, copyTerminalSelection: vi.fn() }))
vi.mock('./TerminalClipboardToolbar', () => ({ TerminalClipboardToolbar: () => null }))
vi.mock('./useMultilinePasteConfirm', () => ({ useMultilinePasteConfirm: () => ({ confirmPaste: vi.fn(), pasteDialog: null }) }))
Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

class Socket {
  static OPEN = 1
  static instances: Socket[] = []
  readyState = 1
  onopen?: () => void
  onclose?: () => void
  onmessage?: (event: { data: string }) => void
  send = vi.fn()
  close() { this.readyState = 3; this.onclose?.() }
  constructor() { Socket.instances.push(this) }
  session(context: string) {
    this.onmessage?.({ data: JSON.stringify({ type: 'session', context, kubeconfigIsolated: true }) })
  }
}
let root: Root
let element: HTMLDivElement
beforeEach(() => {
  Socket.instances = []
  vi.stubGlobal('WebSocket', Socket)
  vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} })
  vi.stubGlobal('requestAnimationFrame', () => 0)
  element = document.createElement('div')
  document.body.appendChild(element)
  root = createRoot(element)
})
afterEach(async () => {
  await act(async () => root.unmount())
  element.remove()
  vi.unstubAllGlobals()
})
async function render(props: Partial<TerminalTabProps> = {}) {
  await act(async () => {
    root.render(<TerminalTab namespace="app" podName="web" containerName="app" containers={['app', 'sidecar']} createSession={async () => ({ wsUrl: 'ws://localhost' })} {...props} />)
  })
}
const buttons = () => [...element.querySelectorAll('button')].map(b => b.textContent?.trim())

it('an ended terminal says why and offers Close instead of Reconnect', async () => {
  const onClose = vi.fn()
  await render({ onClose })
  await act(async () => { Socket.instances[0].onopen?.(); Socket.instances[0].close() })
  expect(buttons()).toContain('Reconnect')

  const before = { ...xterms }
  await render({ onClose, endedNotice: 'The cluster connection closed.' })
  expect(xterms).toEqual(before) // same terminal: the scrollback stays readable
  expect(element.querySelector('[role="status"]')?.textContent).toContain('The cluster connection closed.')
  expect(buttons()).not.toContain('Reconnect')
  expect(element.querySelector('select')).toBeNull()
  expect(element.querySelector('[title="Ended"]')).not.toBeNull()
  await act(async () => [...element.querySelectorAll('button')].find(b => b.textContent?.trim() === 'Close')!.click())
  expect(onClose).toHaveBeenCalledTimes(1)
})

it('an ended terminal replaces a connection error instead of offering Retry', async () => {
  await render({ createSession: async () => { throw new Error('refused') }, endedNotice: 'The cluster connection closed.' })
  expect(element.textContent).not.toContain('Failed to connect')
  expect(buttons()).not.toContain('Retry')
  expect(element.textContent).toContain('The cluster connection closed.')
})
