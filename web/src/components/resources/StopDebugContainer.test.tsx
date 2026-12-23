// @vitest-environment jsdom
import { act } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { observeConnectionStatus, resetConnectionBindingForTest } from '../../api/connectionBinding'
import { StopDebugContainer } from './StopDebugContainer'

vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { context: 'test-context' } }) }))
;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

let root: Root
let client: QueryClient
beforeEach(() => {
  observeConnectionStatus({ connectionId: 'reviewed-connection' })
  client = new QueryClient()
  const host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  act(() => root.render(<QueryClientProvider client={client}><StopDebugContainer pod={{ namespace: 'demo', name: 'api', uid: 'reviewed' }} container="debug-1" /></QueryClientProvider>))
})
afterEach(() => {
  act(() => root.unmount())
  document.body.replaceChildren()
  resetConnectionBindingForTest()
  vi.unstubAllGlobals()
})
const button = (label: string) => [...document.querySelectorAll('button')].find(b => b.textContent?.trim() === label)!
async function confirmStop(answer: () => Promise<Response>) {
  const fetch = vi.fn(answer)
  vi.stubGlobal('fetch', fetch)
  act(() => button('Stop').click())
  expect(fetch).not.toHaveBeenCalled()
  await act(async () => { button('Stop debug container').click() })
  return fetch
}
const answer = (status: number, body: object) => async () => new Response(JSON.stringify(body), { status })

it('names the container, stops it on the reviewed connection and refreshes the Pod', async () => {
  const refresh = vi.spyOn(client, 'invalidateQueries')
  const fetch = await confirmStop(answer(200, { container: 'debug-1', status: 'terminated' }))
  const [url, init] = fetch.mock.calls[0] as unknown as [string, RequestInit]
  expect(url).toContain('/pods/demo/api/debug/stop')
  expect(JSON.parse(String(init.body))).toEqual({ uid: 'reviewed', container: 'debug-1' })
  expect(new Headers(init.headers).get('X-Radar-Connection')).toBe('reviewed-connection')
  expect(refresh).toHaveBeenCalledWith({ queryKey: ['resource', 'pods', 'demo', 'api'] })
})

it('stays open with the reason when the container was not stopped, and can try again', async () => {
  await confirmStop(answer(409, { error: 'debug-1 is still running: its main program ignored the stop signals.' }))
  expect(document.body.textContent).toContain('The debug container was not stopped')
  expect(document.body.textContent).toContain('its main program ignored the stop signals')
  expect(button('Stop debug container').disabled).toBe(false)
})

it('says so when the outcome is unknown', async () => {
  await confirmStop(answer(500, { error: 'timed out' }))
  expect(document.body.textContent).toContain('Radar could not confirm whether the debug container stopped')
})
