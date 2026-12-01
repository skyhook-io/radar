// @vitest-environment jsdom
import { act, type ReactNode } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { ConnectionStateType } from '../context/ConnectionContext'
import { CloudFunnelButton, assuranceItems, openCloudFunnel } from './CloudFunnelButton'
import { OPEN_CLOUD_FUNNEL_EVENT } from './cloudHints/cloudHints'

const connection = vi.hoisted(() => ({ state: 'connecting' as ConnectionStateType }))
vi.mock('../context/ConnectionContext', () => ({ useConnection: () => ({ connection }) }))
vi.mock('./ui/Tooltip', () => ({ Tooltip: ({ children }: { children: ReactNode }) => children }))
const toast = vi.hoisted(() => ({ showApiError: vi.fn() }))
vi.mock('./ui/Toast', () => toast)
vi.mock('./CloudConnectFlow', () => ({
  CloudConnectFlow: ({ status, blocked, onExit }: { status: { state: string; prepareStep?: string }; blocked: unknown; onExit: () => void }) => (
    <div>
      Install flow [{blocked ? 'blocked' : status.state} {status.prepareStep ?? '-'}]
      <button onClick={onExit}>Leave flow</button>
    </div>
  ),
}))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let root: Root
let client: QueryClient
let lane: 'driver' | 'wizard'
let deploymentMode: 'local' | 'in-cluster'
let selfBody: Record<string, unknown>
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
      '/api/connect/info': {},
      '/api/cloud/connect/self': selfBody,
    }
    if (!(url.pathname in bodies)) throw new Error(`Unexpected request: ${input}`)
    if (url.pathname.endsWith('/prepare') && prepareReply) return prepareReply.promise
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
    await act(async () => { button('What it costs and how it works')!.click() })
    expect(document.body.textContent).toContain('Radar runs in your cluster and connects out to Radar Cloud')
    expect(document.body.textContent).not.toContain('Nothing installs until you approve it.')
  })

  it('restores cluster discovery and Connect in the open dialog when the connection recovers', async () => {
    await openDialog()
    connection.state = 'connected'
    await render()
    await until(() => expect(button('Connect this cluster…')?.disabled).toBe(false))
    expect(requests).toContain('/api/cloud/install/discover')
    expect(requests).toContain('/api/connect/info?lane=driver&mode=local')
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
    await act(async () => openCloudFunnel('timeline-history'))
    await until(() => expect(signupLink()).not.toBeNull())
    expect(new URL(signupLink()!.href).searchParams.get('utm_term')).toBe('timeline-history')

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

  it('shows the alert the person asked for instead of the general pitch', async () => {
    lane = 'wizard'
    await renderReady()
    await act(async () =>
      openCloudFunnel('alert-issue', { category: 'Crash loop', kind: 'Pod', name: 'api-1', namespace: 'shop', context: 'prod' }),
    )
    await until(() => expect(document.body.textContent).toContain('Alert me when this happens again'))
    const text = document.body.textContent ?? ''
    expect(text).toContain('Crash loop')
    expect(text).toContain('Pod api-1')
    expect(text).toContain('namespace shop')
    expect(text).toContain("Radar only watches the cluster while it's open.")
    expect(text).not.toContain('Meet Radar Cloud')
    expect(new URL(signupLink()!.href).searchParams.get('utm_term')).toBe('alert-issue')
    // A feature dialog stays about the feature: no assurance ticks, so no
    // free-tier line, and nothing tucked behind a disclosure.
    expect(text).not.toContain('clusters free')
    expect(text).not.toContain('SOC 2')
    expect(button('How it works')).toBeUndefined()
    expect(button('Maybe later')).toBeUndefined()
  })
})

describe('Cloud dialog actions for a cluster already in Radar Cloud', () => {
  const issue = {
    intent: 'alert' as const,
    category: 'Crash loop',
    categoryRaw: 'crashloop',
    issueId: 'a1b2c3',
    kind: 'Deployment',
    group: 'apps',
    name: 'checkout-api',
    namespace: 'shop',
    context: 'test-cluster',
  }

  async function openFor(entry: 'alert-issue' | 'team-findings' | 'share', subject: typeof issue | (Omit<typeof issue, 'intent'> & { intent: 'team' | 'share' })) {
    connection.state = 'connected'
    discovery.connected = [{ namespace: 'radar', deployment: 'radar', clusterUrl: 'https://cloud.example/c/cl_123' }]
    await render()
    await until(() => expect(document.querySelector('[aria-label="Radar Cloud"]')).not.toBeNull())
    await act(async () => openCloudFunnel(entry, subject))
    await until(() => expect(document.body.textContent).toContain('This cluster is already connected to Radar Cloud.'))
  }

  it('goes straight to the prefilled alert rule, pinned to this cluster', async () => {
    await openFor('alert-issue', issue)
    const link = Array.from(document.querySelectorAll('a')).find((a) => a.textContent === 'Set up this alert in Radar Cloud')
    expect(link).toBeDefined()
    const url = new URL(link!.href)
    expect(url.pathname).toBe('/settings/organization/notifications')
    expect(url.searchParams.get('utm_term')).toBe('alert-issue')
    expect(url.hash.startsWith('#radar-rule=')).toBe(true)
    expect(document.body.textContent).toContain('Radar Cloud opens the rule filled in for this issue')
  })

  it('opens the resource with the team, and the body says the run starts fresh', async () => {
    await openFor('team-findings', { ...issue, intent: 'team' })
    const link = Array.from(document.querySelectorAll('a')).find((a) => a.textContent === 'Open checkout-api in Radar Cloud')
    expect(link).toBeDefined()
    expect(new URL(link!.href).pathname).toBe('/c/cl_123/resources/deployments')
    expect(document.body.textContent).toContain('Investigate this with your team')
    expect(document.body.textContent).toContain('It starts fresh from the cluster')
  })

  it('shares the resource: the team link, under a share headline', async () => {
    await openFor('share', { ...issue, intent: 'share' })
    const link = Array.from(document.querySelectorAll('a')).find((a) => a.textContent === 'Open checkout-api in Radar Cloud')
    expect(new URL(link!.href).pathname).toBe('/c/cl_123/resources/deployments')
    expect(new URL(link!.href).searchParams.get('utm_term')).toBe('share')
    expect(document.body.textContent).toContain('Share checkout-api with your team')
    expect(document.body.textContent).not.toContain('It starts fresh from the cluster')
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

describe('assurance lines', () => {
  it('shows the Hub list as sent, and two lines when the Hub is out of reach', () => {
    const hub = ['3 clusters free, no card required', 'SOC 2 Type II · SSO & SCIM on Enterprise']
    expect(assuranceItems(hub)).toEqual(hub)
    expect(assuranceItems(undefined)).toEqual(['3 clusters free, no card required', 'SOC 2 Type II · SSO & SCIM on Enterprise'])
  })
})

describe('general pitch', () => {
  it('opens on Alerts and shows each tile\'s sentence on hover, focus and click', async () => {
    lane = 'wizard'
    await openDialog()
    await until(() => expect(document.body.textContent).toContain('Close the laptop. Radar keeps watching.'))
    const tile = (label: string) => button(label)!
    const detail = () => document.getElementById(tile('Alerts').getAttribute('aria-controls')!)!.textContent
    expect(tile('Alerts').getAttribute('aria-pressed')).toBe('true')
    expect(detail()).toBe('Alerts to Slack or any webhook. One per failure, not per crash-looping pod.')

    await act(async () => { tile('History').dispatchEvent(new MouseEvent('mouseover', { bubbles: true })) })
    expect(detail()).toBe('History: events and changes kept long after Kubernetes deletes them.')
    expect(tile('Alerts').getAttribute('aria-pressed')).toBe('false')
    await act(async () => { tile('Your team').focus() })
    expect(detail()).toContain('Your team: share any view')
    await act(async () => { tile('Every cluster').click() })
    expect(detail()).toContain('Every cluster: the whole fleet')
    // Leaving the tiles keeps the last one rather than snapping back.
    await act(async () => { tile('Every cluster').dispatchEvent(new MouseEvent('mouseout', { bubbles: true })) })
    expect(detail()).toContain('Every cluster: the whole fleet')
  })

  it('offers self-hosting as a quiet link, with no "Maybe later", and two assurance lines', async () => {
    lane = 'wizard'
    await openDialog()
    await until(() => expect(button('Self-host Radar Cloud in your network')).toBeDefined())
    expect(button('Run Radar Cloud yourself')).toBeUndefined()
    expect(button('Maybe later')).toBeUndefined()
    const text = document.body.textContent ?? ''
    expect(text).toContain('3 clusters free, no card required')
    expect(text).toContain('SOC 2 Type II · SSO & SCIM on Enterprise')
    expect(text).not.toContain('Disconnect and delete your data anytime')
    await act(async () => { button('Self-host Radar Cloud in your network')!.click() })
    expect(document.querySelector('h3')?.textContent).toBe('Self-host Radar Cloud')
  })

  it('says nothing installs until approved, and keeps the Radar Cloud route out of the first screen', async () => {
    connection.state = 'connected'
    await openDialog()
    await until(() => expect(button('Connect this cluster…')?.disabled).toBe(false))
    expect(document.body.textContent).toContain('Nothing installs until you approve it.')
    expect(document.querySelector('a[href*="driver-footer-browser-link"]')).toBeNull()
  })
})
