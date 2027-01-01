// @vitest-environment jsdom
import { act } from 'react'
import { QueryClientProvider, type QueryClient } from '@tanstack/react-query'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { makeDefaultQueryClient } from '../../RadarApp'
import { HelmReleaseDrawer } from './HelmReleaseDrawer'

const toasts = vi.hoisted(() => ({ errors: [] as string[] }))
vi.mock('@skyhook-io/k8s-ui/components/ui/Toast', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@skyhook-io/k8s-ui/components/ui/Toast')>()),
  showApiError: (_title: string, detail?: string) => toasts.errors.push(detail ?? ''),
}))
vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useCanHelmAct: () => ({ allowed: true }),
}))

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const REASON = "Helm couldn't delete 1 of the 3 resources it tried."
let root: Root
let client: QueryClient
let detailReads = 0
let answer: (response: Response | Error) => void

function show(name: string, isOpen = true) {
  const release = { namespace: 'team-a', name }
  act(() => root.render(
    <MemoryRouter><QueryClientProvider client={client}>
      <HelmReleaseDrawer release={release} isOpen={isOpen} onClose={() => {}} />
    </QueryClientProvider></MemoryRouter>,
  ))
}

const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)) })
const dialog = () => document.querySelector('[role="dialog"]')
const button = (scope: ParentNode, label: string) =>
  [...scope.querySelectorAll('button')].find((b) => b.textContent?.trim() === label || b.getAttribute('aria-label') === label)!

async function startUninstall() {
  show('demo')
  await settle()
  act(() => (document.querySelector('svg.lucide-trash-2, svg.lucide-trash2')!.closest('button') as HTMLButtonElement).click())
  await settle()
  act(() => button(dialog()!, 'Uninstall').click())
  await settle()
}

async function fail(with_: Response | Error) {
  answer(with_)
  await settle()
}

const refusal = () => new Response(JSON.stringify({ error: REASON, error_code: 'uninstall_incomplete' }), { status: 403 })

beforeEach(() => {
  toasts.errors = []
  client = makeDefaultQueryClient()
  vi.stubGlobal('fetch', vi.fn((url: string, init?: RequestInit) => {
    if (init?.method === 'DELETE') {
      return new Promise<Response>((resolve, reject) => { answer = (r) => (r instanceof Error ? reject(r) : resolve(r)) })
    }
    const detail = /\/helm\/releases\/team-a\/(\w+)$/.exec(String(url).split('?')[0])
    if (detail) detailReads++
    return Promise.resolve(detail
      ? new Response(JSON.stringify({ name: detail[1], namespace: 'team-a', chart: 'demo', chartVersion: '1.0.0', status: 'deployed', revision: 1, resources: [], history: [], hooks: [] }))
      : new Response('{}', { status: 404 }))
  }))
  root = createRoot(document.body.appendChild(document.createElement('div')))
})

afterEach(() => {
  act(() => root.unmount())
  document.body.innerHTML = ''
  vi.unstubAllGlobals()
})

it.each([['a refusal', refusal], ['a lost connection', () => new Error(REASON)]])('keeps %s in the open dialog, without a toast', async (_name, failure) => {
  await startUninstall()
  const before = detailReads
  await fail(failure())
  expect(dialog()?.textContent).toContain(REASON)
  expect(toasts.errors).toEqual([])
  expect(detailReads).toBeGreaterThan(before)
})

it('shows a toast when the drawer closed before the answer', async () => {
  await startUninstall()
  show('demo', false)
  await fail(refusal())
  expect(toasts.errors).toEqual([REASON])
})

it("never shows one release's failure on another", async () => {
  await startUninstall()
  show('other')
  await fail(refusal())
  expect(document.body.textContent).not.toContain(REASON)
  expect(toasts.errors).toEqual([REASON])
})
