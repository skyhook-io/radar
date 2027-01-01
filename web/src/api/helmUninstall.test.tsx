// @vitest-environment jsdom
import { act } from 'react'
import { QueryClientProvider } from '@tanstack/react-query'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { makeDefaultQueryClient } from '../RadarApp'
import { useHelmUninstall } from './client'
import { isShownInline } from './httpErrors'

afterEach(() => vi.unstubAllGlobals())

it.each([
  { where: 'in the open dialog', dialogOpen: true },
  { where: 'as a toast once the dialog is gone', dialogOpen: false },
])('shows why an uninstall stopped partway $where and refreshes the release', async ({ dialogOpen }) => {
  const reason = "1 of 3 resources couldn't be deleted."
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ error: reason, error_code: 'uninstall_incomplete' }), { status: 403 })))
  const client = makeDefaultQueryClient()
  client.setQueryData(['helm-releases'], [])
  client.setQueryData(['helm-release', 'team-a', 'demo'], {})
  let uninstall: ReturnType<typeof useHelmUninstall>
  function Probe() {
    uninstall = useHelmUninstall()
    return null
  }
  const root = createRoot(document.createElement('div'))
  act(() => root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>))
  let failure: unknown
  await act(async () => {
    failure = await uninstall!.mutateAsync({ namespace: 'team-a', name: 'demo', isErrorShownInline: () => dialogOpen }).catch((error: unknown) => error)
  })
  expect((failure as Error).message).toBe(reason)
  expect(isShownInline(failure)).toBe(dialogOpen)
  expect(client.getQueryState(['helm-releases'])?.isInvalidated).toBe(true)
  expect(client.getQueryState(['helm-release', 'team-a', 'demo'])?.isInvalidated).toBe(true)
  act(() => root.unmount())
})
