// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavCustomizationProvider } from '../../context/NavCustomization'
import { useCloudHintsEnabled } from './cloudHints'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let root: Root
let client: QueryClient
let capabilities: Record<string, unknown>

beforeEach(() => {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const element = document.createElement('div')
  document.body.appendChild(element)
  root = createRoot(element)
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify(capabilities), { status: 200 })))
})

afterEach(async () => {
  await act(async () => root.unmount())
  client.clear()
  document.body.replaceChildren()
  vi.unstubAllGlobals()
})

function Probe() {
  return <span data-testid="gate">{useCloudHintsEnabled() ? 'on' : 'off'}</span>
}

async function gate(embedded: boolean) {
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <NavCustomizationProvider value={{ embedded }}>
          <Probe />
        </NavCustomizationProvider>
      </QueryClientProvider>,
    )
  })
  await vi.waitFor(async () => {
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 0)) })
    expect(client.getQueryData(['capabilities'])).toBeDefined()
  })
  return document.querySelector('[data-testid="gate"]')?.textContent
}

describe('Radar Cloud hint gate', () => {
  it('is on for standalone Radar when the server offers Cloud', async () => {
    capabilities = { cloudConnect: { lane: 'wizard', appUrl: 'https://cloud.example' } }
    expect(await gate(false)).toBe('on')
  })

  it('stays off in an embedded host even when the capability is present', async () => {
    capabilities = { cloudConnect: { lane: 'wizard', appUrl: 'https://cloud.example' } }
    expect(await gate(true)).toBe('off')
  })

  it('stays off when the operator hid the hints but kept the button', async () => {
    capabilities = { cloudConnect: { lane: 'wizard', appUrl: 'https://cloud.example', hintsOff: true } }
    expect(await gate(false)).toBe('off')
  })

  it('stays off when the server offers nothing (RADAR_CLOUD_FUNNEL=off, cloud mode, tunneled)', async () => {
    capabilities = {}
    expect(await gate(false)).toBe('off')
  })
})
