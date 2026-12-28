// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'

const mocks = vi.hoisted(() => ({ apiFetch: vi.fn(), openExternal: vi.fn(), writeText: vi.fn() }))

vi.mock('../../api/client', () => ({
  apiFetch: mocks.apiFetch,
  useCapabilities: () => ({ data: { deployment: { mode: 'local' } } }),
}))
vi.mock('../../utils/navigation', () => ({ openExternal: mocks.openExternal }))
vi.mock('../ui/Toast', () => ({ useToast: () => ({ showSuccess: vi.fn(), showError: vi.fn() }) }))

import { PortForwardPanel, PortForwardProvider } from './PortForwardManager'

let container: HTMLDivElement
let root: Root
const button = (label: string) => container.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)

async function renderPanel(scheme: string | undefined, localPort: number) {
  const session = {
    id: 'pf-1', namespace: 'shop', podName: 'pod-1', podPort: localPort, localPort,
    listenAddress: '127.0.0.1', scheme, startedAt: '2026-01-01T00:00:00Z', status: 'running',
  }
  mocks.apiFetch.mockResolvedValue({ ok: true, json: async () => [session] })
  await act(async () => root.render(
    <QueryClientProvider client={new QueryClient()}>
      <PortForwardProvider><PortForwardPanel /></PortForwardProvider>
    </QueryClientProvider>,
  ))
}

beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  mocks.writeText.mockResolvedValue(undefined)
  Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: mocks.writeText } })
})
afterEach(() => {
  act(() => root.unmount())
  container.remove()
  vi.unstubAllGlobals()
  vi.clearAllMocks()
})

it.each([
  { scheme: 'https', port: 8443, label: 'Copy URL', copied: 'https://localhost:8443', opens: 'https://localhost:8443' },
  { scheme: 'http', port: 8080, label: 'Copy URL', copied: 'http://localhost:8080', opens: 'http://localhost:8080' },
  { scheme: undefined, port: 9999, label: 'Copy URL', copied: 'http://localhost:9999', opens: 'http://localhost:9999' },
  { scheme: 'tcp', port: 5432, label: 'Copy address', copied: 'localhost:5432', opens: null },
])('offers $label and browser link $opens for scheme $scheme', async ({ scheme, port, label, copied, opens }) => {
  await renderPanel(scheme, port)
  await vi.waitFor(() => expect(button(label)).not.toBeNull())
  await act(async () => button(label)!.click())
  expect(mocks.writeText).toHaveBeenCalledWith(copied)

  const open = button('Open in browser')
  if (opens === null) {
    expect(open).toBeNull()
  } else {
    act(() => open!.click())
    expect(mocks.openExternal).toHaveBeenCalledWith(opens)
  }
})
