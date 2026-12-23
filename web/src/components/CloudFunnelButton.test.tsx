// @vitest-environment jsdom
import { act, type ReactNode } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { ConnectionStateType } from '../context/ConnectionContext'
import { CloudFunnelButton, openCloudFunnel } from './CloudFunnelButton'
import { OPEN_CLOUD_FUNNEL_EVENT } from './cloudHints/cloudHints'

const connection = vi.hoisted(() => ({ state: 'connecting' as ConnectionStateType }))
vi.mock('../context/ConnectionContext', () => ({ useConnection: () => ({ connection }) }))
vi.mock('./ui/Tooltip', () => ({ Tooltip: ({ children }: { children: ReactNode }) => children }))
const toast = vi.hoisted(() => ({ showApiError: vi.fn() }))
vi.mock('./ui/Toast', () => toast)
vi.mock('./CloudConnectFlow', () => ({
  CloudConnectFlow: ({ status, blocked, onExit, connectedAction }: {
    status: { state: string; prepareStep?: string; connected?: { clusterUrl: string } }
    blocked: unknown
    onExit: () => void
    connectedAction?: (connected: { clusterUrl: string }) => { label: string; href: string } | null
  }) => {
    // The connected card's main link, as the real one picks it.
    const action = status.connected && connectedAction?.(status.connected)
    return (
      <div>
        Install flow [{blocked ? 'blocked' : status.state} {status.prepareStep ?? '-'}]
        {status.connected && <a href={action?.href ?? status.connected.clusterUrl}>{action?.label ?? 'Open in Radar Cloud'}</a>}
        <button onClick={onExit}>Leave flow</button>
      </div>
    )
  },
}))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let root: Root
let client: QueryClient
let lane: 'driver' | 'wizard'
let deploymentMode: 'local' | 'in-cluster'
let selfBody: Record<string, unknown>
// What the Hub answers with; null means it can't be reached.
let hubInfo: { freeTier?: string; assurances?: string[] } | null
let discovery: { connected: { namespace: string; deployment: string; clusterUrl: string }[] }
let discoveryStatus: number
let flowState: 'idle' | 'awaiting_approval'
// When set, /status answers with this body instead of { state: flowState }.
let statusBody: Record<string, unknown> | null
// When set, the prepare POST stays pending until the test settles it.
let prepareReply: { promise: Promise<Response>; resolve: (r: Response) => void; reject: (e: unknown) => void } | null
const requests: string[] = []

beforeEach(() => {
  connection.state = 'connecting'
  lane = 'driver'
  deploymentMode = 'local'
  selfBody = { ownership: 'unknown' }
  hubInfo = {}
  discovery = { connected: [] }
  discoveryStatus = 200
  flowState = 'idle'
  statusBody = null
  prepareReply = null
  toast.showApiError.mockClear()
  requests.length = 0
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const element = document.createElement('div')
  document.body.appendChild(element)
  root = createRoot(element)
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(input, 'http://localhost')
    requests.push(url.pathname + url.search)
    const bodies: Record<string, unknown> = {
      '/api/capabilities': { cloudConnect: { lane, appUrl: 'https://cloud.example', apiUrl: 'https://cloud.example' }, deployment: { mode: deploymentMode } },
      '/api/cluster-info': { context: 'test-cluster' },
      '/api/cloud/install/status': statusBody ?? { state: flowState },
      '/api/cloud/install/discover': discoveryStatus === 200 ? discovery : { error: 'Discovery failed' },
      '/api/cloud/install/prepare': { error: 'Not connected to cluster' },
      '/api/connect/info': hubInfo,
      '/api/cloud/connect/self': selfBody,
    }
    if (!(url.pathname in bodies)) throw new Error(`Unexpected request: ${input}`)
    if (url.pathname.endsWith('/prepare') && prepareReply) return prepareReply.promise
    if (url.pathname === '/api/connect/info' && !hubInfo) throw new TypeError('Failed to fetch')
    const status = url.pathname.endsWith('/prepare') ? 503 : url.pathname.endsWith('/discover') ? discoveryStatus : 200
    return new Response(JSON.stringify(bodies[url.pathname]), { status })
  }))
})

afterEach(async () => {
  await act(async () => root.unmount())
  client.clear()
  document.body.replaceChildren()
  vi.unstubAllGlobals()
})

async function render() {
  await act(async () => {
    root.render(<QueryClientProvider client={client}><CloudFunnelButton /></QueryClientProvider>)
  })
}

async function until(assertion: () => void, timeout = 1000) {
  await vi.waitFor(async () => {
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 0)) })
    assertion()
  }, { timeout })
}

function holdPrepare() {
  let resolve!: (r: Response) => void
  let reject!: (e: unknown) => void
  const promise = new Promise<Response>((res, rej) => { resolve = res; reject = rej })
  prepareReply = { promise, resolve, reject }
  return prepareReply
}

const statusPolls = () => requests.filter(path => path === '/api/cloud/install/status').length

async function startConnect() {
  connection.state = 'connected'
  await openDialog()
  await until(() => expect(button('Connect this cluster…')?.disabled).toBe(false))
  await act(async () => { button('Connect this cluster…')!.click() })
}

function closeButton() {
  return document.querySelector<HTMLButtonElement>('[aria-label="Close"]')!
}


function button(text: string) {
  return Array.from(document.querySelectorAll('button')).find(element => element.textContent === text)
}

async function openDialog() {
  await render()
  await until(() => expect(document.querySelector('[aria-label="Radar Cloud"]')).not.toBeNull())
  await act(async () => { (document.querySelector('[aria-label="Radar Cloud"]') as HTMLButtonElement).click() })
}

describe('Cloud dialog connection availability', () => {
  it.each(['connecting', 'disconnected'] as const)('offers Cloud directly while %s without inspecting a cluster', async state => {
    connection.state = state
    await openDialog()
    await until(() => expect(requests).toContain('/api/connect/info?lane=wizard&mode=local'))
    const link = Array.from(document.querySelectorAll('a')).find(element => element.textContent === 'Continue in Radar Cloud')!
    expect(link.href).toBe('https://cloud.example/signup?utm_source=radar-oss&utm_medium=app&utm_campaign=cloud-modal&utm_content=driver-footer-browser-link')
    expect(button('Connect this cluster…')).toBeUndefined()
    expect(button('Try again')).toBeUndefined()
    expect(requests).not.toContain('/api/cloud/install/discover')
    expect(requests).not.toContain('/api/cloud/install/prepare')
    await act(async () => { button('What it installs, stores and costs')!.click() })
    expect(document.body.textContent).toContain('It connects out to Radar Cloud')
    expect(document.body.textContent).not.toContain('Nothing installs until you approve it.')
  })

  it('restores cluster discovery and Connect in the open dialog when the connection recovers', async () => {
    await openDialog()
    connection.state = 'connected'
    await render()
    await until(() => expect(button('Connect this cluster…')?.disabled).toBe(false))
    expect(requests).toContain('/api/cloud/install/discover')
    expect(requests).toContain('/api/connect/info?lane=driver&mode=local')
    expect(document.body.textContent).toContain('Nothing installs until you approve it. Or set up in the browser →')
    connection.state = 'disconnected'
    await render()
    expect(button('Connect this cluster…')).toBeUndefined()
    expect(document.body.textContent).toContain('Continue in Radar Cloud')
    connection.state = 'connected'
    await render()
    await until(() => expect(button('Connect this cluster…')?.disabled).toBe(false))
    expect(requests.filter(path => path === '/api/cloud/install/discover')).toHaveLength(2)
  })

  it('keeps the existing already-connected destination after discovery', async () => {
    connection.state = 'connected'
    discovery.connected = [{ namespace: 'radar', deployment: 'radar', clusterUrl: 'https://cloud.example/clusters/one' }]
    await openDialog()
    await until(() => expect(document.body.textContent).toContain('This cluster is already connected to Radar Cloud.'))
    expect(document.querySelector('a[href="https://cloud.example/clusters/one"]')?.textContent).toBe('Open in Radar Cloud')
    expect(button('Connect this cluster…')).toBeUndefined()
    connection.state = 'disconnected'
    await render()
    expect(document.body.textContent).not.toContain('This cluster is already connected to Radar Cloud.')
    expect(document.body.textContent).toContain('Continue in Radar Cloud')
  })

  it('still allows inspection after discovery fails and preserves 503 handoff attribution', async () => {
    connection.state = 'connected'
    discoveryStatus = 500
    await openDialog()
    await until(() => expect(button('Connect this cluster…')?.disabled).toBe(false))
    await act(async () => { button('Connect this cluster…')!.click() })
    await until(() => expect(button('Try again')).toBeDefined())
    expect(document.querySelector('a[href*="driver-footer-browser-link"]')?.getAttribute('href')).toContain('radar_outcome=radar_not_connected_to_cluster')
    expect(document.body.textContent).toContain('Not connected to cluster')
  })

  it('keeps wizard-only deployments on their existing signup path', async () => {
    lane = 'wizard'
    await openDialog()
    expect(document.querySelector('a[href*="wizard-signup-button"]')?.textContent).toBe('Try Cloud free')
    expect(document.body.textContent).not.toContain('Continue in Radar Cloud')
    expect(requests).not.toContain('/api/cloud/install/discover')
  })

  it('shows the NKP steps on NKP even when Radar cannot tell how it was installed', async () => {
    lane = 'wizard'
    deploymentMode = 'in-cluster'
    connection.state = 'connected'
    const nkpUrl = 'https://cloud.example/install?clusters=many&platform=nkp&utm_content=wizard-install-link-nkp-install'
    selfBody = { ownership: 'unknown', platform: 'nkp', wizardUrl: nkpUrl }
    await openDialog()
    await until(() => expect(document.body.textContent).toContain('NKP manages this Radar'))
    const link = Array.from(document.querySelectorAll('a')).find(element => element.textContent === 'Connect your NKP workspace')!
    expect(link.href).toBe(nkpUrl)
  })

  it('sends an NKP-managed install to the NKP steps without asking for a repository change', async () => {
    lane = 'wizard'
    deploymentMode = 'in-cluster'
    connection.state = 'connected'
    const nkpUrl = 'https://cloud.example/install?clusters=many&platform=nkp&utm_content=wizard-install-link-nkp-install'
    selfBody = {
      ownership: 'gitops',
      namespace: 'ws',
      release: 'ws-radar',
      controller: 'HelmRelease ws/radar',
      platform: 'nkp',
      wizardUrl: nkpUrl,
    }
    await openDialog()
    await until(() => expect(document.body.textContent).toContain('NKP manages this Radar'))
    expect(document.body.textContent).toContain("paste into the Radar app's configuration in NKP")
    expect(document.body.textContent).not.toContain('values change in your repository')
    const link = Array.from(document.querySelectorAll('a')).find(element => element.textContent === 'Connect your NKP workspace')!
    expect(link.href).toBe(nkpUrl)
  })

  it('keeps an active server-owned install visible even while disconnected', async () => {
    connection.state = 'disconnected'
    flowState = 'awaiting_approval'
    await openDialog()
    await until(() => expect(document.body.textContent).toContain('Install flow'))
    expect(document.body.textContent).not.toContain('Continue in Radar Cloud')
  })
})

describe('Cloud connect preparation progress', () => {
  it('polls the server while the prepare request is pending and shows its step', async () => {
    holdPrepare()
    await startConnect()
    await until(() => expect(document.body.textContent).toContain('Install flow [preparing -]'))
    const before = statusPolls()
    statusBody = { flowId: 'f1', state: 'preparing', prepareStep: 'prepare' }
    await until(() => expect(document.body.textContent).toContain('Install flow [preparing prepare]'), 3000)
    expect(statusPolls()).toBeGreaterThan(before)
  })

  it('keeps the last step seen when the server clears a blocked preparation before answering', async () => {
    const reply = holdPrepare()
    await startConnect()
    statusBody = { flowId: 'f1', state: 'preparing', prepareStep: 'preflight' }
    await until(() => expect(document.body.textContent).toContain('Install flow [preparing preflight]'), 3000)
    statusBody = { state: 'idle' }
    const before = statusPolls()
    await until(() => expect(statusPolls()).toBeGreaterThan(before), 3000)
    expect(document.body.textContent).toContain('Install flow [preparing preflight]')

    await act(async () => {
      reply.resolve(new Response(JSON.stringify({ state: 'blocked', blocked: { reason: 'preflight', message: 'No permission' } }), { status: 200 }))
    })
    await until(() => expect(document.body.textContent).toContain('Install flow [blocked -]'))
    const settled = statusPolls()
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 1300)) })
    expect(statusPolls()).toBe(settled)
  })

  it.each(['ready', 'failed'] as const)('stays on a flow the poll saw %s when the prepare request itself is lost', async state => {
    const reply = holdPrepare()
    await startConnect()
    statusBody = { flowId: 'f1', state: 'preparing', prepareStep: 'preflight' }
    await until(() => expect(document.body.textContent).toContain('Install flow [preparing preflight]'), 3000)
    statusBody = { flowId: 'f1', state }
    await until(() => expect(document.body.textContent).toContain(`Install flow [${state} -]`), 3000)
    await act(async () => { reply.reject(new TypeError('Failed to fetch')) })
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 0)) })
    expect(document.body.textContent).toContain(`Install flow [${state} -]`)
    expect(toast.showApiError).not.toHaveBeenCalled()
    expect(button('Try again')).toBeUndefined()
  })

  it('keeps a reattached flow that moved on when the retry\'s own answer is lost', async () => {
    // The first request fails while the server is still preparing f1, so the
    // dialog returns to the pitch with f1 cached as preparing.
    const first = holdPrepare()
    await startConnect()
    statusBody = { flowId: 'f1', state: 'preparing', prepareStep: 'inspect' }
    await until(() => expect(document.body.textContent).toContain('Install flow [preparing inspect]'), 3000)
    await act(async () => { first.reject(new TypeError('Failed to fetch')) })
    await until(() => expect(button('Try again')).toBeDefined())
    // The retry attaches to the same flow; it reaches ready, and this answer
    // is lost too. Same flow id, but a state seen only after the retry began.
    const retry = holdPrepare()
    await act(async () => { button('Try again')!.click() })
    statusBody = { flowId: 'f1', state: 'ready' }
    await until(() => expect(document.body.textContent).toContain('Install flow [ready -]'), 3000)
    toast.showApiError.mockClear()
    await act(async () => { retry.reject(new TypeError('Failed to fetch')) })
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 0)) })
    expect(document.body.textContent).toContain('Install flow [ready -]')
    expect(toast.showApiError).not.toHaveBeenCalled()
  })

  it('reports a failed attempt even when an older flow arrived in the status cache after the click', async () => {
    const reply = holdPrepare()
    await startConnect()
    // The status fetched as the dialog opened answers late, with a failed
    // flow from an earlier session that this attempt never saw preparing.
    statusBody = { flowId: 'f0', state: 'failed' }
    await until(() => expect(document.body.textContent).toContain('Install flow [failed -]'), 3000)
    await act(async () => { reply.reject(new TypeError('Failed to fetch')) })
    await until(() => expect(toast.showApiError).toHaveBeenCalled())
    expect(button('Try again')).toBeDefined()
  })

  it('ignores a late answer from an earlier attempt once a new one has started', async () => {
    const first = holdPrepare()
    await startConnect()
    statusBody = { flowId: 'f1', state: 'preparing', prepareStep: 'inspect' }
    await until(() => expect(document.body.textContent).toContain('Install flow [preparing inspect]'), 3000)
    statusBody = { flowId: 'f1', state: 'ready' }
    await until(() => expect(document.body.textContent).toContain('Install flow [ready -]'), 3000)
    // The person leaves the first plan and connects again while the first
    // request still has not answered.
    statusBody = { state: 'idle' }
    await act(async () => { button('Leave flow')!.click() })
    await until(() => expect(button('Connect this cluster…')?.disabled).toBe(false), 3000)
    holdPrepare()
    await act(async () => { button('Connect this cluster…')!.click() })
    statusBody = { flowId: 'f2', state: 'preparing', prepareStep: 'prepare' }
    await until(() => expect(document.body.textContent).toContain('Install flow [preparing prepare]'), 3000)

    await act(async () => { first.reject(new TypeError('Failed to fetch')) })
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 0)) })
    expect(document.body.textContent).toContain('Install flow [preparing prepare]')
    expect(toast.showApiError).not.toHaveBeenCalled()
  })
})

describe('Cloud dialog free-plan line', () => {
  const served = {
    freeTier: 'free up to 7 widgets',
    assurances: ['Secure outbound-only tunnel', 'Free up to 7 widgets, no card required'],
  }
  const text = () => document.body.textContent ?? ''
  const count = (needle: string) => text().toLowerCase().split(needle.toLowerCase()).length - 1
  // Collapsed content stays mounted but inert, so only these are on screen.
  const shownPricingLinks = () =>
    Array.from(document.querySelectorAll<HTMLAnchorElement>('a[href="https://radarhq.io/pricing"]')).filter((a) => !a.closest('[inert]'))
  const line = () => shownPricingLinks()[0]?.closest('p')?.textContent
  const infoSettled = () => until(() => expect(client.getQueryCache().findAll({ queryKey: ['cloud-connect-info'] }).at(-1)?.state.status).toMatch(/success|error/))

  it("states the Hub's terms once, beside a pricing link that needs no expanding", async () => {
    hubInfo = served
    connection.state = 'connected'
    await openDialog()
    await until(() => expect(line()).toBe('Free up to 7 widgets, no card required See pricing →'))
    expect(shownPricingLinks()).toHaveLength(1)
    expect(shownPricingLinks()[0].target).toBe('_blank')
    expect(count('free up to 7 widgets')).toBe(1)
    expect(count('no card required')).toBe(1)
    const tick = Array.from(document.querySelectorAll('li')).find((el) => el.textContent === 'Secure outbound-only tunnel')
    expect(tick?.closest('[inert]')).toBeTruthy()
    await act(async () => { button('What it installs, stores and costs')!.click() })
    expect(tick?.closest('[inert]')).toBeNull()
    expect(count('free up to 7 widgets')).toBe(1)
  })

  it.each([
    ['cannot be reached', null],
    ['predates the field', { assurances: ['Secure outbound-only tunnel', 'Free tier, no card required'] }],
  ])('names no limit when the Hub %s', async (_when, info) => {
    hubInfo = info
    connection.state = 'connected'
    await openDialog()
    await infoSettled()
    expect(line()).toBe('Free to start, no card required See pricing →')
    expect(line()).not.toMatch(/\d/)
    expect(count('no card required')).toBe(1)
    const costs = Array.from(document.querySelectorAll('h4')).find((el) => el.textContent === 'What it costs')?.parentElement
    expect(costs?.textContent).toContain('pay by vCPU')
    expect(costs?.textContent).not.toMatch(/[\d$]/)
  })

  it.each([
    ['free for small teams, no credit card needed', 'Free for small teams, no credit card needed See pricing →'],
    ['Free for small teams.', 'Free for small teams, no card required See pricing →'],
  ])('reads naturally when the Hub words it as "%s"', async (freeTier, expected) => {
    hubInfo = { freeTier }
    await openDialog()
    await until(() => expect(line()).toBe(expected))
  })

  it.each([
    ["the Hub's terms", served, 'Free up to 7 widgets, no card required See pricing →'],
    ['no limit when the Hub cannot be reached', null, 'Free to start, no card required See pricing →'],
  ])('states %s for running it yourself', async (_what, info, expected) => {
    hubInfo = info
    await openDialog()
    await act(async () => { button('Run Radar Cloud yourself')!.click() })
    await until(() => expect(document.querySelector('a[href*="self-managed-signup"]')).not.toBeNull())
    await infoSettled()
    await until(() => expect(line()).toBe(expected))
    expect(count('no card required')).toBe(1)
    expect(count('free to start')).toBe(info ? 0 : 1)
  })

  it('leaves the ticks alone, without the line, for a cluster already in Radar Cloud', async () => {
    hubInfo = served
    connection.state = 'connected'
    discovery.connected = [{ namespace: 'radar', deployment: 'radar', clusterUrl: 'https://cloud.example/clusters/one' }]
    await openDialog()
    await until(() => expect(text()).toContain('This cluster is already connected to Radar Cloud.'))
    await until(() => expect(text()).toContain('Free up to 7 widgets, no card required'))
    expect(shownPricingLinks()).toHaveLength(0)
  })
})

describe('Cloud dialog opened from an in-context hint', () => {
  async function renderReady() {
    await render()
    await until(() => expect(document.querySelector('[aria-label="Radar Cloud"]')).not.toBeNull())
  }

  function signupLink() {
    return document.querySelector<HTMLAnchorElement>('a[href*="wizard-signup-button"]')
  }

  it('tags the links the person opens with the hint, and only for that open', async () => {
    lane = 'wizard'
    await renderReady()
    await act(async () => openCloudFunnel('ai-setup'))
    await until(() => expect(signupLink()).not.toBeNull())
    expect(new URL(signupLink()!.href).searchParams.get('utm_term')).toBe('ai-setup')

    await act(async () => { closeButton().click() })
    await act(async () => { (document.querySelector('[aria-label="Radar Cloud"]') as HTMLButtonElement).click() })
    await until(() => expect(signupLink()).not.toBeNull())
    expect(new URL(signupLink()!.href).searchParams.has('utm_term')).toBe(false)
  })

  it('names the hint on the copy fetch, and nothing when the globe button opens it', async () => {
    lane = 'wizard'
    await renderReady()
    await act(async () => openCloudFunnel('settings-ai'))
    await until(() => expect(requests.some(r => r.startsWith('/api/connect/info') && r.includes('entry=settings-ai'))).toBe(true))
    await act(async () => { closeButton().click() })
    requests.length = 0
    await act(async () => { (document.querySelector('[aria-label="Radar Cloud"]') as HTMLButtonElement).click() })
    await until(() => expect(requests.some(r => r.startsWith('/api/connect/info'))).toBe(true))
    expect(requests.filter(r => r.startsWith('/api/connect/info')).every(r => !r.includes('entry='))).toBe(true)
  })

  it('ignores a forged hint name from another script', async () => {
    lane = 'wizard'
    await renderReady()
    await act(async () => {
      window.dispatchEvent(new CustomEvent(OPEN_CLOUD_FUNNEL_EVENT, { detail: { entry: 'evil"&x=1' } }))
    })
    await until(() => expect(signupLink()).not.toBeNull())
    expect(new URL(signupLink()!.href).searchParams.has('utm_term')).toBe(false)
  })

  it('opens Self-Managed when asked even while a hosted install awaits approval, and Back returns to it', async () => {
    connection.state = 'connected'
    flowState = 'awaiting_approval'
    await render()
    await until(() => expect(document.querySelector('[aria-label="Radar Cloud"]')).not.toBeNull())
    await act(async () => openCloudFunnel('oss-poll', undefined, 'self-managed'))
    await until(() => expect(document.querySelector('a[href*="self-managed-signup"]')).not.toBeNull())
    expect(document.body.textContent).not.toContain('Install flow')
    await act(async () => { button('Back to Radar Cloud')!.click() })
    await until(() => expect(document.body.textContent).toContain('Install flow [awaiting_approval -]'))
  })

  it('opens the poll on Self-Managed, and its links name the poll as the campaign', async () => {
    lane = 'wizard'
    await renderReady()
    await act(async () => openCloudFunnel('oss-poll', undefined, 'self-managed'))
    const selfManagedLink = () => document.querySelector<HTMLAnchorElement>('a[href*="self-managed-signup"]')
    await until(() => expect(selfManagedLink()).not.toBeNull())
    const url = new URL(selfManagedLink()!.href)
    expect(url.searchParams.get('utm_campaign')).toBe('oss-poll')
    expect(url.searchParams.get('utm_content')).toBe('self-managed-signup')
    expect(url.searchParams.get('utm_term')).toBe('oss-poll')
    expect(url.searchParams.get('intent')).toBe('self-hosting')
    expect(signupLink()).toBeNull()

    // The poll's hosted line opens the pitch, still under the poll's campaign.
    await act(async () => { document.querySelector<HTMLButtonElement>('[aria-label="Close"]')!.click() })
    await act(async () => openCloudFunnel('oss-poll'))
    await until(() => expect(signupLink()).not.toBeNull())
    expect(new URL(signupLink()!.href).searchParams.get('utm_campaign')).toBe('oss-poll')

    // Any other entry, and the globe button, keep the dialog's own campaign.
    await act(async () => { closeButton().click() })
    await act(async () => openCloudFunnel('settings-ai'))
    await until(() => expect(signupLink()).not.toBeNull())
    expect(new URL(signupLink()!.href).searchParams.get('utm_campaign')).toBe('cloud-modal')
  })

  it('shows the resource being shared instead of the general pitch', async () => {
    lane = 'wizard'
    await renderReady()
    await act(async () =>
      openCloudFunnel('share', { intent: 'share', kind: 'Pod', name: 'api-1', namespace: 'shop', context: 'test-cluster' }),
    )
    await until(() => expect(document.body.textContent).toContain('Share api-1 with your team'))
    const text = document.body.textContent ?? ''
    expect(text).toContain('Pod api-1')
    expect(text).toContain('namespace shop')
    expect(text).toContain('Connecting the cluster lets Radar Cloud store its event history, changes and investigation results.')
    expect(text).not.toContain('Meet Radar Cloud')
    expect(new URL(signupLink()!.href).searchParams.get('utm_term')).toBe('share')
    // A feature dialog stays about the feature: no assurance ticks, so no
    // free-tier line, and nothing tucked behind a disclosure.
    expect(text).not.toContain('no card required')
    expect(text).not.toContain('See pricing')
    expect(text).not.toContain('SOC 2')
  })
})

describe('Cloud dialog actions for a cluster already in Radar Cloud', () => {
  it('shares the resource: the team link, under a share headline', async () => {
    connection.state = 'connected'
    discovery.connected = [{ namespace: 'radar', deployment: 'radar', clusterUrl: 'https://cloud.example/c/cl_123' }]
    await render()
    await until(() => expect(document.querySelector('[aria-label="Radar Cloud"]')).not.toBeNull())
    await act(async () =>
      openCloudFunnel('share', { intent: 'share', kind: 'Deployment', group: 'apps', name: 'checkout-api', namespace: 'shop', context: 'test-cluster' }),
    )
    await until(() => expect(document.body.textContent).toContain('This cluster is already connected to Radar Cloud.'))
    const link = Array.from(document.querySelectorAll('a')).find((a) => a.textContent === 'Open checkout-api in Radar Cloud')
    expect(new URL(link!.href).pathname).toBe('/c/cl_123/resources/deployments')
    expect(new URL(link!.href).searchParams.get('utm_term')).toBe('share')
    expect(document.body.textContent).toContain('Share checkout-api with your team')
    expect(document.body.textContent).not.toContain('Connecting the cluster lets Radar Cloud store')
  })

  it('links the cluster, not the resource, when Radar has moved to another context', async () => {
    connection.state = 'connected'
    discovery.connected = [{ namespace: 'radar', deployment: 'radar', clusterUrl: 'https://cloud.example/c/cl_123' }]
    await render()
    await until(() => expect(document.querySelector('[aria-label="Radar Cloud"]')).not.toBeNull())
    await act(async () =>
      openCloudFunnel('share', { intent: 'share', kind: 'Deployment', group: 'apps', name: 'checkout-api', namespace: 'shop', context: 'another-cluster' }),
    )
    await until(() => expect(document.body.textContent).toContain('This cluster is already connected to Radar Cloud.'))
    const links = Array.from(document.querySelectorAll('a'))
    expect(links.find((a) => a.textContent === 'Open checkout-api in Radar Cloud')).toBeUndefined()
    // The share body names the other cluster's resource, so it gives way to the pitch.
    expect(document.body.textContent).not.toContain('Share checkout-api with your team')
    expect(new URL(links.find((a) => a.textContent === 'Open in Radar Cloud')!.href).pathname).toBe('/c/cl_123')
  })
  // An install flow keeps the cluster it started on across a context switch,
  // so its Cloud cluster is the subject's only when the flow ran on the
  // subject's context, whatever context Radar is on now.
  const connectedFlow = (contextName: string) => ({
    state: 'connected',
    flowId: 'f1',
    plan: { mode: 'fresh', contextName, namespace: 'radar', release: 'radar', defaultClusterName: 'a', targetChartVersion: '1.0.0' },
    connected: { clusterId: 'cl_a', clusterUrl: 'https://cloud.example/c/cl_a', trackCommand: 'kubectl get pods -n radar' },
  })
  const share = { intent: 'share' as const, kind: 'Deployment', group: 'apps', name: 'checkout-api', namespace: 'shop', context: 'test-cluster' }
  const cloudLinks = () => Array.from(document.querySelectorAll('a')).filter((a) => a.href.startsWith('https://cloud.example/c/'))

  it('links the resource from an install that ran on its cluster', async () => {
    connection.state = 'connected'
    statusBody = connectedFlow('test-cluster')
    await render()
    await until(() => expect(document.querySelector('[aria-label="Radar Cloud"]')).not.toBeNull())
    await act(async () => openCloudFunnel('share', share))
    await until(() => expect(cloudLinks().length).toBeGreaterThan(0))
    const link = Array.from(document.querySelectorAll('a')).find((a) => a.textContent?.includes('Open checkout-api in Radar Cloud'))
    expect(new URL(link!.href).pathname).toBe('/c/cl_a/resources/deployments')
  })

  it('links only the cluster when the install ran on another cluster', async () => {
    connection.state = 'connected'
    statusBody = connectedFlow('cluster-a')
    await render()
    await until(() => expect(document.querySelector('[aria-label="Radar Cloud"]')).not.toBeNull())
    await act(async () => openCloudFunnel('share', share))
    await until(() => expect(cloudLinks().length).toBeGreaterThan(0))
    expect(cloudLinks().some((a) => new URL(a.href).pathname.includes('/resources/'))).toBe(false)
    expect(document.body.textContent).not.toContain('Open checkout-api in Radar Cloud')
  })
})

describe('Cloud unseen attention cue', () => {
  let visibility: DocumentVisibilityState
  let reducedMotion: boolean
  const motionListeners = new Set<() => void>()

  const setVisibility = (next: DocumentVisibilityState) => {
    visibility = next
    document.dispatchEvent(new Event('visibilitychange'))
  }

  const setReducedMotion = (reduced: boolean) => {
    reducedMotion = reduced
    for (const listener of motionListeners) listener()
  }

  const dispatchAnimationEnd = (el: Element) => {
    el.dispatchEvent(new Event('animationend', { bubbles: true }))
    if (el.isConnected) el.dispatchEvent(new Event('webkitAnimationEnd', { bubbles: true }))
  }

  const ripples = () =>
    document.querySelectorAll('.cloud-cue-ripple-initial, .cloud-cue-ripple-initial-delayed, .cloud-cue-ripple-reminder, .cloud-cue-ripple-reminder-delayed')

  beforeEach(() => {
    localStorage.removeItem('radar.cloudFunnel.seen')
    visibility = 'visible'
    reducedMotion = false
    motionListeners.clear()
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => visibility })
    vi.stubGlobal('matchMedia', vi.fn(() => ({
      get matches() { return reducedMotion },
      addEventListener: (_type: string, cb: () => void) => motionListeners.add(cb),
      removeEventListener: (_type: string, cb: () => void) => motionListeners.delete(cb),
    })))
  })

  afterEach(() => {
    vi.useRealTimers()
    motionListeners.clear()
    localStorage.removeItem('radar.cloudFunnel.seen')
  })

  it('plays a finite initial burst, unmounts ripples on animationend, and reminds every 30s until seen', async () => {
    vi.useFakeTimers()
    await render()
    // Wait for /api/capabilities to resolve under fake timers
    await act(async () => { await vi.advanceTimersByTimeAsync(10) })
    expect(document.querySelector('[aria-label="Radar Cloud"]')).not.toBeNull()
    expect(ripples()).toHaveLength(0)

    // Initial burst triggers after delay
    await act(async () => { await vi.advanceTimersByTimeAsync(400) })
    expect(document.querySelector('.cloud-cue-ripple-initial')).not.toBeNull()
    expect(document.querySelector('.cloud-cue-ripple-initial-delayed')).not.toBeNull()
    expect(document.querySelector('.cloud-cue-icon-initial')).not.toBeNull()

    // Unmounts cleanly on animationend of the delayed ring
    await act(async () => {
      dispatchAnimationEnd(document.querySelector('.cloud-cue-ripple-initial-delayed')!)
    })
    expect(ripples()).toHaveLength(0)
    expect(document.querySelector('.cloud-cue-icon-initial')).toBeNull()

    // 30s periodic reminder fires while unseen and visible
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000) })
    expect(document.querySelector('.cloud-cue-ripple-reminder')).not.toBeNull()
    expect(document.querySelector('.cloud-cue-ripple-reminder-delayed')).not.toBeNull()
    expect(document.querySelector('.cloud-cue-icon-initial')).toBeNull()

    // Fallback timeout clears reminder if animationend never fires
    await act(async () => { await vi.advanceTimersByTimeAsync(3_100) })
    expect(ripples()).toHaveLength(0)

    // Opening marks seen and stops all future reminders
    await act(async () => { (document.querySelector('[aria-label="Radar Cloud"]') as HTMLButtonElement).click() })
    await act(async () => { closeButton().click() })
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000) })
    expect(ripples()).toHaveLength(0)
  })

  it('defers the initial burst while hidden without truncating it when foregrounded late', async () => {
    vi.useFakeTimers()
    visibility = 'hidden'
    await render()
    // Foreground at 29s — previously an already-armed 30s interval would truncate the burst at 30s
    await act(async () => { await vi.advanceTimersByTimeAsync(29_000) })
    expect(ripples()).toHaveLength(0)

    await act(async () => { setVisibility('visible') })
    expect(document.querySelector('.cloud-cue-ripple-initial')).not.toBeNull()
    expect(document.querySelector('.cloud-cue-icon-initial')).not.toBeNull()

    // Still in initial burst 1.5s later (not overwritten by a reminder)
    await act(async () => { await vi.advanceTimersByTimeAsync(1_500) })
    expect(document.querySelector('.cloud-cue-ripple-initial')).not.toBeNull()
    expect(document.querySelector('.cloud-cue-icon-initial')).not.toBeNull()

    // Hiding the tab mid-burst immediately unmounts ripples
    await act(async () => { setVisibility('hidden') })
    expect(ripples()).toHaveLength(0)

    // Periodic reminder does not fire while hidden
    await act(async () => { await vi.advanceTimersByTimeAsync(35_000) })
    expect(ripples()).toHaveLength(0)
  })

  it('suppresses animation when prefers-reduced-motion is enabled and reacts to runtime toggles', async () => {
    vi.useFakeTimers()
    reducedMotion = true
    await render()
    await act(async () => { await vi.advanceTimersByTimeAsync(10) })
    expect(document.querySelector('[aria-label="Radar Cloud"]')).not.toBeNull()

    // Check inside the initial burst window and the 30s reminder window
    await act(async () => { await vi.advanceTimersByTimeAsync(400) })
    expect(ripples()).toHaveLength(0)
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000) })
    expect(ripples()).toHaveLength(0)

    // Turning reduced motion off at runtime activates the initial burst
    await act(async () => { setReducedMotion(false) })
    await act(async () => { await vi.advanceTimersByTimeAsync(400) })
    expect(document.querySelector('.cloud-cue-ripple-initial')).not.toBeNull()

    // Turning reduced motion back on mid-burst immediately clears it
    await act(async () => { setReducedMotion(true) })
    expect(ripples()).toHaveLength(0)
  })

  it('does not re-register the open-event window listener across unrelated re-renders', async () => {
    await render()
    await until(() => expect(document.querySelector('[aria-label="Radar Cloud"]')).not.toBeNull())

    const addSpy = vi.spyOn(window, 'addEventListener')
    const removeSpy = vi.spyOn(window, 'removeEventListener')
    try {
      await render()
      await render()
      expect(addSpy.mock.calls.filter(([type]) => type === OPEN_CLOUD_FUNNEL_EVENT)).toHaveLength(0)
      expect(removeSpy.mock.calls.filter(([type]) => type === OPEN_CLOUD_FUNNEL_EVENT)).toHaveLength(0)

      await act(async () => { openCloudFunnel('share') })
      expect(document.querySelector('[role="dialog"]')).not.toBeNull()
    } finally {
      addSpy.mockRestore()
      removeSpy.mockRestore()
    }
  })
})
