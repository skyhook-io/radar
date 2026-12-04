// @vitest-environment jsdom
import { act, useRef } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useCloudInstallDiscover } from './client'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let root: Root
let host: HTMLDivElement
let client: QueryClient
let calls = 0

const firstRenders: string[] = []

function Probe({ maxAgeMs }: { maxAgeMs?: number }) {
  const q = useCloudInstallDiscover(true, 'kind-dev', maxAgeMs === undefined ? undefined : { maxAgeMs })
  const shown = q.data ? 'ready' : 'pending'
  // Recorded during the first render itself: read after act() instead, the
  // fetch may already have resolved, depending on how busy the machine is.
  const recorded = useRef(false)
  if (!recorded.current) {
    recorded.current = true
    firstRenders.push(shown)
  }
  return <span>{shown}</span>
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

  it('never shows a default caller the cached answer while it asks again', async () => {
    firstRenders.length = 0
    await mountProbe(5 * 60_000)
    await mountProbe()
    expect(calls).toBe(2)
    expect(firstRenders[1]).toBe('pending')
  })
})
