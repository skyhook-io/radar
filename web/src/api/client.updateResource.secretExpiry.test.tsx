// @vitest-environment jsdom
//
// With Secrets read live, nothing watches them, so saving a Secret must
// re-read what was derived from it: the Secrets list's Expires column.
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'

const { makeDefaultQueryClient } = await import('../RadarApp')
const { useUpdateResource } = await import('./client')

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
afterEach(() => {
  vi.unstubAllGlobals()
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})

async function saveSecret(secretCollection: 'enabled' | 'disabled-by-policy') {
  const saved = { apiVersion: 'v1', kind: 'Secret', metadata: { name: 'web-tls', namespace: 'shop', resourceVersion: '2' }, type: 'kubernetes.io/tls' }
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify(saved), { status: 200, headers: { 'Content-Type': 'application/json' } })))
  const client = makeDefaultQueryClient()
  client.setQueryData(['capabilities'], { features: { secretLiveRead: true }, secretCollection })
  client.setQueryData(['secret-cert-expiry', []], { 'shop/web-tls': { daysLeft: 3 } })
  let mutate: ReturnType<typeof useUpdateResource>['mutateAsync'] | undefined
  function Probe() {
    mutate = useUpdateResource().mutateAsync
    return null
  }
  const root = createRoot(document.createElement('div'))
  await act(async () => {
    root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>)
  })
  await act(async () => {
    await mutate!({ kind: 'secrets', namespace: 'shop', name: 'web-tls', yaml: 'kind: Secret' })
  })
  act(() => root.unmount())
  return client.getQueryState(['secret-cert-expiry', []])?.isInvalidated
}

it('re-reads certificate expiry after saving a Secret read live', async () => {
  expect(await saveSecret('disabled-by-policy')).toBe(true)
})

it('leaves certificate expiry to its poll when Radar collects Secrets', async () => {
  expect(await saveSecret('enabled')).toBe(false)
})
