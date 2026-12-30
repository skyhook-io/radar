// @vitest-environment jsdom
import { act } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { DockProvider, ResourceActionsBar, useDock } from '@skyhook-io/k8s-ui'
import { observeConnectionStatus, resetConnectionBindingForTest } from '../../api/connectionBinding'
import { PodDebugAction } from './PodDebugAction'

vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({connection:{context:'test-context'}}) }))
const profiles = vi.hoisted(() => ({ current: { support: 'supported' } as { support: string; upgrade?: { feature: string } } }))
vi.mock('../../api/client', async original => ({ ...await original<typeof import('../../api/client')>(), useRadarFeature: () => profiles.current }))

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
const running = { running: {} }
const pod = {
  apiVersion: 'v1', kind: 'Pod',
  metadata: { namespace: 'demo', name: 'api', uid: 'reviewed', annotations: { 'kubectl.kubernetes.io/default-container': 'worker' } },
  spec: { containers: [{ name: 'api' }, { name: 'worker' }], initContainers: [{ name: 'mesh', restartPolicy: 'Always' }] },
  status: {
    phase: 'Running',
    containerStatuses: [{ name: 'api', state: { waiting: {} } }, { name: 'worker', state: running }],
    initContainerStatuses: [{ name: 'mesh', state: running }],
  },
}
function Tabs() {
  const { tabs } = useDock()
  return <output>{tabs.map(t => t.containerName).join(',')}</output>
}
let root: Root
let client: QueryClient
function render(existing = new QueryClient()) {
  client = existing
  const host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  act(() => root.render(<QueryClientProvider client={client}><DockProvider><PodDebugAction pod={pod} defaultImage="mirror.example/debug" /><Tabs /></DockProvider></QueryClientProvider>))
}
afterEach(() => {
  act(() => root.unmount())
  document.body.replaceChildren()
  resetConnectionBindingForTest()
  vi.unstubAllGlobals()
  profiles.current = { support: 'supported' }
})
function click(label: string) {
  const button = [...document.querySelectorAll('button')].find(b => b.textContent?.trim() === label)
  expect(button).toBeDefined()
  act(() => button!.click())
}

it.each([false, true])('submits the reviewed running target once, keeping the default image on the server (switch=%s)', async switched => {
  let finish!: (r: Response) => void
  const fetch = vi.fn(() => new Promise<Response>(resolve => { finish = resolve }))
  vi.stubGlobal('fetch', fetch)
  observeConnectionStatus({ connectionId: 'reviewed-connection' })
  render()
  click('Debug')
  const select = document.querySelector('select')!
  expect(Array.from(select.options, o => o.value)).toEqual(['worker', 'mesh'])
  expect(select.value).toBe('worker')
  click('Start debug container')
  click('Start debug container')
  await act(async () => { await Promise.resolve() })
  expect(fetch).toHaveBeenCalledTimes(1)
  const [url, init] = fetch.mock.calls[0] as unknown as [string, RequestInit]
  expect(url).toBe('/api/pods/demo/api/debug')
  expect(new Headers(init.headers).get('X-Radar-Connection')).toBe('reviewed-connection')
  expect(JSON.parse(String(init.body))).toEqual({ uid: 'reviewed', targetContainer: 'worker', returnImmediately: true })
  if (switched) observeConnectionStatus({ connectionId: 'next-cluster' })
  await act(async () => { finish(new Response(JSON.stringify({ containerName: 'debug-1', status: 'pending' }))) })
  expect(document.querySelector('output')!.textContent).toBe(switched ? '' : 'debug-1')
})

it.each([
  [503, { error: 'No serving connection', error_code: 'cluster_unavailable' }, false],
  [502, { error: 'Proxy lost the response' }, true],
] as const)('distinguishes a retryable refusal from an uncertain write (%s)', async (status, body, unknown) => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(JSON.stringify(body), { status })))
  render()
  click('Debug')
  await act(async () => { click('Start debug container') })
  const start = [...document.querySelectorAll('button')].find(button => button.textContent === 'Start debug container')!
  expect(start.disabled).toBe(unknown)
  if (unknown) {
    act(() => root.unmount())
    render(client)
    click('Debug')
    const retry = [...document.querySelectorAll('button')].find(button => button.textContent === 'Start debug container')!
    expect(retry.disabled).toBe(true)
    click('I checked the Pod YAML')
    expect(retry.disabled).toBe(false)
  }
})

it('opens an accepted session in the dock if its Pod details closed during the request', async () => {
  let finish!: (response: Response) => void
  vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>(resolve => { finish = resolve })))
  render()
  click('Debug')
  await act(async () => { click('Start debug container') })
  act(() => root.render(<QueryClientProvider client={client}><DockProvider>{null}<Tabs /></DockProvider></QueryClientProvider>))
  await act(async () => { finish(new Response(JSON.stringify({ containerName: 'debug-name', image: 'mirror.example/debug', status: 'pending' }))) })
  expect(document.querySelector('output')!.textContent).toBe('debug-name')
})

it('keeps the header chooser open on a confirmed denial after a refused write', () => {
  const fetch = vi.fn()
  vi.stubGlobal('fetch', fetch)
  render()
  click('Debug')
  act(() => root.render(<QueryClientProvider client={client}><DockProvider>
    <PodDebugAction pod={pod} debugDenial={{ refusal: 'The image policy refused this request' }} /><Tabs />
  </DockProvider></QueryClientProvider>))
  const dialog = document.querySelector('[role="dialog"]')!
  expect(dialog.textContent).toContain('Ask your cluster admin for access to update pods/ephemeralcontainers for Pod demo/api.')
  expect(dialog.textContent).toContain('The image policy refused this request')
  expect(dialog.textContent).not.toContain('Start debug container')
  expect(fetch).not.toHaveBeenCalled()
  click('Close')
  click('Debug')
  expect(document.querySelector('[role="dialog"]')?.textContent).toContain('Ask your cluster admin for access')
})

it.each([
  ['allowed', 'mirror.example/debug', undefined, '', true],
  ['named denial', undefined, {}, 'Ask your cluster admin for access', false],
  ['completed undecided update with verified exec', 'mirror.example/debug', undefined, '', true],
  ['completed undecided review without verified exec', undefined, undefined, 'Access is unconfirmed', false],
  ['failed update review', undefined, undefined, 'Kubernetes couldn’t complete the check', false],
  ['Radar HTTP failure', undefined, undefined, 'The permission request failed', false],
  ['exec disabled', undefined, undefined, 'Debugging is unavailable', false],
  ['hosted', undefined, undefined, 'This view can’t add a debug container', false],
  ['changed connection', 'mirror.example/debug', undefined, 'The cluster connection changed', false],
] as const)('an open header review stays mounted through %s', (state, image, denial, message, canSubmit) => {
  const div = document.createElement('div')
  document.body.append(div)
  root = createRoot(div)
  client = new QueryClient()
  function draw(initial: boolean) {
    const unverified = !initial && state === 'completed undecided update with verified exec'
    const recheck = vi.fn().mockResolvedValue(undefined)
    act(() => root.render(<QueryClientProvider client={client}><DockProvider>
      <ResourceActionsBar resource={{ kind: 'pods', namespace: 'demo', name: 'api' }} data={pod} canExec={initial || canSubmit}
        podDebugAction={<PodDebugAction pod={pod} defaultImage={initial ? 'mirror.example/debug' : image} debugDenial={initial ? undefined : denial}
          unverifiedReview={unverified ? { refused: undefined, recheckAccess: recheck, rememberRefusal: vi.fn(), clearRefusal: vi.fn() } : undefined}
          reviewStatus={{ message, refusal: undefined, checking: false, recheck: state === 'hosted' ? undefined : recheck }} />} />
    </DockProvider></QueryClientProvider>))
  }
  draw(true)
  click('Debug')
  if (state === 'changed connection') observeConnectionStatus({ connectionId: 'replacement' })
  draw(false)
  const dialog = document.querySelector('[role="dialog"]')!
  expect(dialog.textContent).toContain(message)
  const start = [...dialog.querySelectorAll('button')].find(button => button.textContent === 'Start debug container')
  expect(!!start && !start.disabled).toBe(canSubmit)
  expect(dialog.textContent?.includes('Ask your cluster admin for access')).toBe(state === 'named denial')
  expect(dialog.textContent?.includes('Recheck access')).toBe(!canSubmit && state !== 'hosted' && state !== 'changed connection')
})

const policyRefusal = {
  error: 'failed to create ephemeral container: pods "api" is forbidden: violates PodSecurity "baseline:latest": must not include "SYS_PTRACE"',
  error_code: 'admission_denied',
}
const dialogText = () => document.querySelector('[role="dialog"]')?.textContent ?? ''
const startButton = () => [...document.querySelectorAll('button')].find(button => button.textContent === 'Start debug container')!
const profileSelect = () => [...document.querySelectorAll('select')].at(-1)!
function chooseProfile(value: string) {
  act(() => {
    profileSelect().value = value
    profileSelect().dispatchEvent(new Event('change', { bubbles: true }))
  })
}
function renderAction(props: Partial<Parameters<typeof PodDebugAction>[0]>) {
  client = new QueryClient()
  const host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  act(() => root.render(<QueryClientProvider client={client}><DockProvider><PodDebugAction pod={pod} defaultImage="mirror.example/debug" {...props} /><Tabs /></DockProvider></QueryClientProvider>))
}

it('keeps a policy refusal retryable with another profile, and names the profile that was refused', async () => {
  const fetch = vi.fn()
    .mockResolvedValueOnce(new Response(JSON.stringify(policyRefusal), { status: 403 }))
    .mockResolvedValueOnce(new Response(JSON.stringify({ containerName: 'debug-2', status: 'pending' })))
  vi.stubGlobal('fetch', fetch)
  render()
  click('Debug')
  expect(Array.from(profileSelect().options, o => o.textContent)).toEqual(['Automatic', 'General', 'Restricted'])
  chooseProfile('general')
  expect(dialogText()).toContain('Runs as root')
  await act(async () => { click('Start debug container') })
  const refused = 'The cluster’s policy refused a debug container with the General profile. Nothing was added to the Pod.'
  expect(dialogText()).toContain(refused)
  expect(dialogText()).toContain('SYS_PTRACE')
  chooseProfile('restricted')
  expect(dialogText()).toContain(refused)
  await act(async () => { click('Start debug container') })
  expect(fetch.mock.calls.map(([, init]) => JSON.parse(init.body).profile)).toEqual(['general', 'restricted'])
  expect(document.querySelector('output')!.textContent).toBe('debug-2')
  click('Debug')
  expect(profileSelect().value).toBe('')
})

it.each([
  ['a policy refusal', policyRefusal, false],
  ['a missing permission', { error: 'User "u" cannot update resource "pods/ephemeralcontainers"' }, true],
] as const)('with access unconfirmed, %s locks the dialog only when access is what was refused', async (_, body, locks) => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(JSON.stringify(body), { status: 403 })))
  const rememberRefusal = vi.fn()
  const clearRefusal = vi.fn()
  renderAction({ unverifiedReview: { refused: { message: 'Refused before', rechecked: true }, recheckAccess: vi.fn(), rememberRefusal, clearRefusal } })
  click('Review another debug attempt')
  await act(async () => { click('Start debug container') })
  expect(startButton().disabled).toBe(locks)
  click('Cancel')
  expect(rememberRefusal).toHaveBeenCalledTimes(locks ? 1 : 0)
  expect(clearRefusal).toHaveBeenCalledTimes(locks ? 0 : 1)
})

it('stays usable when this Radar refuses General without sign-in', async () => {
  const error = 'General needs sign-in: this Radar can be reached by anyone on its network. Choose another profile.'
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(JSON.stringify({ error, error_code: 'sign_in_required' }), { status: 403 })))
  const review = { refused: { message: 'Refused before', rechecked: true }, recheckAccess: vi.fn(), rememberRefusal: vi.fn(), clearRefusal: vi.fn() }
  renderAction({ unverifiedReview: review })
  click('Review another debug attempt')
  chooseProfile('general')
  await act(async () => { click('Start debug container') })
  expect(dialogText()).toContain(error)
  expect(startButton().disabled).toBe(false)
  click('Cancel')
  expect(review.rememberRefusal).not.toHaveBeenCalled()
  expect(review.clearRefusal).not.toHaveBeenCalled()
})

it('never sends a profile to a Radar that would ignore it, even from an open draft', async () => {
  const fetch = vi.fn().mockResolvedValue(new Response(JSON.stringify({ containerName: 'debug-1', status: 'pending' })))
  vi.stubGlobal('fetch', fetch)
  render()
  click('Debug')
  chooseProfile('general')
  profiles.current = { support: 'unsupported', upgrade: { feature: 'Permission profiles for Pod debugging' } }
  act(() => root.render(<QueryClientProvider client={client}><DockProvider><PodDebugAction pod={pod} defaultImage="mirror.example/debug" /><Tabs /></DockProvider></QueryClientProvider>))
  expect(profileSelect().value).toBe('general')
  expect(Array.from(profileSelect().options, o => o.disabled)).toEqual([false, true, true])
  expect(dialogText()).toContain('Permission profiles for Pod debugging')
  expect(startButton().disabled).toBe(true)
  chooseProfile('')
  await act(async () => { click('Start debug container') })
  expect(fetch).toHaveBeenCalledTimes(1)
  expect(JSON.parse(fetch.mock.calls[0][1].body)).not.toHaveProperty('profile')
})

it('says that the container outlives the terminal, and that General is open to others', () => {
  render()
  click('Debug')
  expect(dialogText()).toContain('It keeps running after you close the terminal, until you stop it.')
  chooseProfile('general')
  expect(dialogText()).toContain('It keeps running after you close the terminal, until you stop it, and anyone who can exec into this Pod can use it.')
})

it('does not promise a stop that this Radar lacks', () => {
  profiles.current = { support: 'unsupported' }
  render()
  click('Debug')
  expect(dialogText()).toContain('It keeps running after you close the terminal.')
})

it('warns that General reaches the node only for a Pod that shares its processes', () => {
  renderAction({ pod: { ...pod, spec: { ...pod.spec, hostPID: true } } })
  click('Debug')
  expect(dialogText()).not.toContain('every process on the node')
  chooseProfile('general')
  expect(dialogText()).toContain('every process on the node')
  chooseProfile('restricted')
  expect(dialogText()).not.toContain('every process on the node')
})
