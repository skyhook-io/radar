// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useCloudInstallDiscover } from './client'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let root: Root
let host: HTMLDivElement
let client: QueryClient
let calls = 0

function Probe({ maxAgeMs }: { maxAgeMs?: number }) {
  const q = useCloudInstallDiscover(true, 'kind-dev', maxAgeMs === undefined ? undefined : { maxAgeMs })
  return <span>{q.data ? 'ready' : 'pending'}</span>
}

async function mountProbe(maxAgeMs?: number) {
  await act(async () => {
    root.render(<QueryClientProvider client={client}><Probe maxAgeMs={maxAgeMs} /></QueryClientProvider>)
  })
  await vi.waitFor(() => expect(host.textContent).toBe('ready'))
  await act(async () => root.unmount())
  root = createRoot(host)
}

beforeEach(() => {
  calls = 0
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  vi.stubGlobal('fetch', vi.fn(async () => {
    calls++
    return new Response(JSON.stringify({ connected: [], partialScan: false }), { status: 200 })
  }))
})

afterEach(() => {
  client.clear()
  host.remove()
  vi.unstubAllGlobals()
})

describe('useCloudInstallDiscover', () => {
  it('reuses a recent answer when the caller allows one', async () => {
    await mountProbe(5 * 60_000)
    await mountProbe(5 * 60_000)
    expect(calls).toBe(1)
  })

  it('asks again on every mount by default, as the Cloud dialog needs', async () => {
    await mountProbe()
    await mountProbe()
    expect(calls).toBe(2)
  })

  it('still asks again for a default caller after a cached one', async () => {
    await mountProbe(5 * 60_000)
    await mountProbe()
    expect(calls).toBe(2)
  })
})
