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
  showApiError: (title: string, detail?: string) => toasts.errors.push(`${title} / ${detail}`),
}))
vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useCanHelmAct: () => ({ allowed: true }),
  useRadarFeature: () => ({ support: 'supported' }),
}))
vi.mock('./ObservedHelmReleaseDrawer', () => ({ ObservedHelmReleaseDrawer: () => 'observed view' }))

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const REASON = "Helm couldn't delete 1 of the 3 resources it tried."
let root: Root
let client: QueryClient
let detailReads = 0
let denied = false
let answer: (response: Response | Error) => void

function show(name: string, isOpen = true) {
  const release = { namespace: 'team-a', name }
  act(() => root.render(
    <MemoryRouter><QueryClientProvider client={client}>
      <HelmReleaseDrawer release={release} isOpen={isOpen} isLeaving={!isOpen} onClose={() => {}} />
    </QueryClientProvider></MemoryRouter>,
  ))
}

const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)) })
const dialog = () => document.querySelector('[role="dialog"]')
const button = (scope: ParentNode, label: string) =>
  [...scope.querySelectorAll('button')].find((b) => b.textContent?.trim() === label || b.getAttribute('aria-label') === label)!

async function openDialog() {
  await settle()
  act(() => (document.querySelector('svg.lucide-trash-2, svg.lucide-trash2')!.closest('button') as HTMLButtonElement).click())
  await settle()
}

async function startUninstall() {
  show('demo')
  await openDialog()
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
  denied = false
  client = makeDefaultQueryClient()
  vi.stubGlobal('fetch', vi.fn((url: string, init?: RequestInit) => {
    if (init?.method === 'DELETE') {
      return new Promise<Response>((resolve, reject) => { answer = (r) => (r instanceof Error ? reject(r) : resolve(r)) })
    }
    const detail = /\/helm\/releases\/team-a\/(\w+)$/.exec(String(url).split('?')[0])
    if (detail) detailReads++
    if (detail && denied) return Promise.resolve(new Response(JSON.stringify({ error: 'no', error_code: 'release_read_denied' }), { status: 403 }))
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

it.each([
  ['a refusal', refusal, REASON],
  ['a lost connection', () => new TypeError('Failed to fetch'), 'Uninstall not confirmed'],
  ["a gateway's timeout", () => new Response('<html>Gateway Timeout</html>', { status: 504 }), 'Uninstall not confirmed'],
  ["an ingress's lost upstream", () => new Response('upstream connect error', { status: 503 }), 'Uninstall not confirmed'],
  ["a gateway's 503 in JSON", () => Response.json({ error: { message: 'upstream reset' } }, { status: 503 }), 'Uninstall not confirmed'],
  ['a 503 cut short', () => new Response('{"err', { status: 503, headers: { 'content-type': 'application/json' } }), 'Uninstall not confirmed'],
  ["Radar's own 503", () => Response.json({ error: REASON }, { status: 503 }), 'Uninstall failed'],
  ['an answer cut short', () => new Response('{"sta', { status: 200 }), 'Uninstall not confirmed'],
])('keeps %s in the open dialog, with its warning and without a toast', async (_name, failure, shown) => {
  await startUninstall()
  const before = detailReads
  await fail(failure())
  expect(dialog()?.querySelector('[role="alert"]')?.textContent).toContain(shown)
  expect(dialog()?.textContent).toContain('cannot be undone')
  expect(button(dialog()!, 'Uninstall').disabled).toBe(shown === 'Uninstall not confirmed')
  expect(toasts.errors).toEqual([])
  expect(detailReads).toBeGreaterThan(before)
})

it('shows a toast when the drawer closed before the answer', async () => {
  await startUninstall()
  show('demo', false)
  await fail(refusal())
  expect(toasts.errors).toEqual([`Uninstall failed / team-a/demo: ${REASON}`])
})

it("doesn't call a lost answer a failure", async () => {
  await startUninstall()
  show('demo', false)
  await fail(new TypeError('Failed to fetch'))
  expect(toasts.errors).toHaveLength(1)
  expect(toasts.errors[0]).toMatch(/^Uninstall not confirmed \/ team-a\/demo: .*may still be running/)
})

it("never shows one release's failure on another", async () => {
  await startUninstall()
  const first = answer
  show('other')
  await openDialog()
  first(refusal())
  await settle()
  expect(dialog()?.textContent).toContain('other')
  expect(document.body.textContent).not.toContain(REASON)
  expect(toasts.errors).toEqual([`Uninstall failed / team-a/demo: ${REASON}`])
})

it('reports a failure that arrives after leaving the release and coming back', async () => {
  await startUninstall()
  show('other')
  show('demo')
  await openDialog()
  await fail(refusal())
  expect(toasts.errors).toEqual([`Uninstall failed / team-a/demo: ${REASON}`])
})

it('keeps the failure when the uninstall took away access to the release', async () => {
  await startUninstall()
  denied = true
  await fail(refusal())
  expect(document.body.textContent).toContain('observed view')
  expect(button(dialog()!, 'Uninstall').disabled).toBe(true)
  expect(dialog()?.textContent).toContain(REASON)
})
