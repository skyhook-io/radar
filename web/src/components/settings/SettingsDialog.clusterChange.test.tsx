// @vitest-environment jsdom
import { act, useEffect, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavCustomizationProvider } from '../../context/NavCustomization'
import { ConnectionProvider, useConnection } from '../../context/ConnectionContext'
import { ContextSwitchProvider, useContextSwitch } from '../../context/ContextSwitchContext'
import { resetConnectionBindingForTest } from '../../api/connectionBinding'
import { parseContextName } from '../../utils/context-name'
import { LocalConnectionSettings, type IntegrationProfiles } from './LocalConnectionSettings'
import { SettingsDialog, type SettingsSectionId } from './SettingsDialog'

vi.mock('../../api/client', async (original) => ({
  ...(await original<typeof import('../../api/client')>()),
  useCloudRole: () => ({ canAtLeast: () => true }),
  useVersionCheck: () => ({ data: undefined }),
  useClusterInfo: () => ({ data: clusterInfo }),
  usePrometheusStatus: () => ({ data: { connected: true, address: 'http://prom:9090' } }),
  useArgoStatus: () => ({ data: { connected: false } }),
  useOpenCostSummary: () => ({ data: undefined, error: null }),
  useMetricsRelayCheck: () => {},
  useMetricsRelayChecking: () => false,
  useRadarFeature: () => ({ support: 'supported' }),
}))
vi.mock('../../api/loki', async (original) => ({
  ...(await original<typeof import('../../api/loki')>()),
  useLokiStatus: () => ({ data: undefined }),
}))
vi.mock('../../contexts/CapabilitiesContext', () => ({
  useCapabilitiesContext: () => ({ deployment: { mode: 'local' }, mcpEnabled: true, mcpReadOnly: false, substrateLocalConnection: true }),
}))
vi.mock('../diagnose/DiagnoseContext', () => ({
  useDiagnose: () => ({
    available: aiAvailable, agents: aiAvailable ? [{ id: 'claude' }] : [], hosted: false, setupState: 'off', cliOverride: false, checkingAgents: false, agentsCheckFailed: false,
    selectedAgent: '', profile: '', model: '', effort: '',
  }),
}))
vi.mock('../cloudHints/cloudHints', () => ({ useCloudHintsEnabled: () => false }))
vi.mock('../../api/apiResources', () => ({ useAPIResources: () => ({ data: [] }) }))
vi.mock('../../api/substrateWorkspace', () => ({ useSubstrateConnection: () => ({ data: { view: 'local', saved: substrateOn !== undefined, target: { context: substrateOn } }, isFetched: true }) }))
vi.mock('./MyPermissionsDialog', () => ({ MyPermissionsContent: () => null }))
vi.mock('./PrivacySection', () => ({ PrivacySection: () => null }))
vi.mock('./SubstrateSettings', () => ({
  SubstrateSettings: ({ onDirtyChange }: { onDirtyChange: (dirty: boolean) => void }) => {
    const [edited, setEdited] = useState(false)
    useEffect(() => onDirtyChange(edited), [edited, onDirtyChange])
    return <button data-testid="substrate-edit" onClick={() => setEdited(!edited)}>{edited ? 'edited' : 'saved'}</button>
  },
}))
vi.mock('../diagnose/AISettings', () => ({
  AISettingsSection: ({ draft, onChange }: { draft: { model: string }; onChange: (patch: { model: string }) => void }) =>
    <button data-testid="ai-edit" onClick={() => onChange({ model: draft.model ? '' : 'edited' })}>{draft.model || 'saved'}</button>,
}))
vi.mock('./LocalIntegrationStatus', () => ({ LocalIntegrationStatus: () => null }))
vi.mock('./MetricsBackendSwitch', async (original) => {
  const actual = await original<typeof import('./MetricsBackendSwitch')>()
  const Stub = ({ onDirtyChange }: { onDirtyChange?: (dirty: boolean) => void }) => {
    useEffect(() => { clusterReads.push(served.context) }, [])
    return <button data-testid="metrics-edit" onClick={() => onDirtyChange?.(true)} />
  }
  return {
    MetricsBackendSwitch: (props: Parameters<typeof actual.MetricsBackendSwitch>[0]) =>
      openObserve ? <actual.MetricsBackendSwitch {...props} /> : <Stub onDirtyChange={props.onDirtyChange} />,
  }
})
vi.mock('./LocalConnectionSettings', async (original) => {
  const actual = await original<typeof import('./LocalConnectionSettings')>()
  return {
    ...actual,
    LocalConnectionSettings: (props: Parameters<typeof actual.LocalConnectionSettings>[0]) => {
      const { context, operationGeneration } = props.profiles[props.kind].target
      return <section data-testid={props.kind}>
        <output>{`${context} ${operationGeneration}`}</output>
        <actual.LocalConnectionSettings {...props} />
      </section>
    },
  }
})
vi.mock('../ui/UpdateNotification', () => ({ UpdateNotification: () => null }))

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

const frozenNotice = 'The cluster changed while you had unsaved edits.'
// What the server answers for: the cluster it points at, and how often it reconnected.
let served: { context: string; operationGeneration: number; fingerprint?: string } = { context: 'cluster-a', operationGeneration: 1 }
// The browser's cached answer for the cluster, which every reconnect clears.
let clusterInfo: { context: string } | undefined
// The cluster whose leftover Agent Substrate connection the browser last read.
let substrateOn: string | undefined
let openedOn: SettingsSectionId = 'advanced'
let requests: string[] = []
let saves: { address: string; status: number }[] = []
// Set to use the real Metrics form: whether the cluster's ID can be read, and which clusters a save reached.
let openObserve: { readable: boolean; writes: string[] } | undefined
let failing = false
let aiAvailable = false
let management = 'local'
// Each time the Metrics form starts and reads the cluster.
let clusterReads: string[] = []
let held: Array<() => void> | undefined
let tab: ReturnType<typeof useConnection> & ReturnType<typeof useContextSwitch>
let container: HTMLDivElement
let root: ReturnType<typeof createRoot>
let client: QueryClient

type Kind = 'metrics' | 'argocd' | 'cost'
let saved: Record<Kind, { revision: string; url: string; state?: string; clusterId?: string }>
let otherClusters: object[] = []
// What Radar adds to a save it accepted but could not check.
let saveWarning: string | undefined
function profilesFor({ context, operationGeneration, fingerprint = context }: typeof served) {
  const target = { binding: context, context, fingerprint, clientGeneration: 1, operationGeneration, identity: { server: `https://${context}` } }
  const profile = { target, revision: '1', state: fingerprint ? 'saved' : 'error', error: fingerprint ? undefined : 'cannot read Kubernetes CA trust file', mode: 'auto', url: '', headerKeys: [], envHeaderKeys: [], headersManaged: false, secretSet: false, insecureTls: false, clusterId: '' }
  return { metrics: { ...profile, ...saved.metrics }, argocd: { ...profile, ...saved.argocd }, cost: { ...profile, ...saved.cost } }
}

beforeEach(() => {
  served = { context: 'cluster-a', operationGeneration: 1 }
  clusterInfo = undefined
  substrateOn = undefined
  openedOn = 'advanced'
  requests = []
  saves = []
  saved = { metrics: { revision: '1', url: '' }, argocd: { revision: '1', url: '' }, cost: { revision: '1', url: '' } }
  otherClusters = []
  saveWarning = undefined
  failing = false
  aiAvailable = false
  openObserve = undefined
  management = 'local'
  clusterReads = []
  held = undefined
  vi.stubGlobal('fetch', vi.fn(async (url: string, init?: RequestInit) => {
    // The tab hears its status from the event stream here, not from the poll.
    if (url.includes('/connection?')) return new Promise(() => {})
    const profiles = profilesFor(served)
    if (openObserve && url.includes('/integrations/openobserve')) {
      const uid = `uid-${served.fingerprint ?? served.context}`
      if (init?.method !== 'POST') return Response.json({ connection: null, cluster: openObserve.readable ? { uid } : { error: 'not connected yet' } })
      const { clusterUid } = JSON.parse(String(init.body))
      if (clusterUid && clusterUid !== uid) return Response.json({ error: 'Radar switched to another cluster' }, { status: 409 })
      openObserve.writes.push(uid)
      return Response.json({ outcome: 'saved', notes: {} })
    }
    if (init?.method === 'PUT') {
      const { kind, target, revision, url: address } = JSON.parse(String(init.body)) as { kind: Kind; target: { fingerprint: string; operationGeneration: number }; revision: string; url: string }
      const current = target.fingerprint === (served.fingerprint ?? served.context) && target.operationGeneration === served.operationGeneration && revision === saved[kind].revision
      saves.push({ address, status: current ? 200 : 409 })
      if (held) await new Promise<void>((resolve) => held!.push(resolve))
      if (!current) return Response.json({ error: 'cluster settings changed; reload Settings and try again' }, { status: 409 })
      saved[kind] = { revision: '2', url: address ?? '' }
      return Response.json({ profiles: profilesFor(served), connections: [], error: saveWarning })
    }
    requests.push(url)
    if (failing) return Response.json({ error: 'not now' }, { status: 500 })
    if (held) await new Promise<void>((resolve) => held!.push(resolve))
    return url.endsWith('/config')
      ? Response.json({ file: {}, effective: {}, isDesktop: false, ...(management === 'local' ? { management, integrationProfiles: profiles } : { management }) })
      : Response.json({ profiles, connections: otherClusters })
  }))
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
})

afterEach(async () => {
  await act(async () => root.unmount())
  container.remove()
  client.clear()
  resetConnectionBindingForTest()
  vi.unstubAllGlobals()
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})

function Tab() {
  const connection = useConnection()
  const contextSwitch = useContextSwitch()
  useEffect(() => { tab = { ...connection, ...contextSwitch } })
  return null
}

async function openSettings(section = openedOn, open = true) {
  openedOn = section
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <ConnectionProvider>
          <ContextSwitchProvider>
            <Tab />
            <NavCustomizationProvider value={{}}>
              <SettingsDialog open={open} onClose={vi.fn()} initialSection={section} />
            </NavCustomizationProvider>
          </ContextSwitchProvider>
        </ConnectionProvider>
      </QueryClientProvider>,
    )
  })
}

const closeSettings = () => openSettings(openedOn, false)

type Status = Parameters<typeof tab.updateFromSSE>[0]
async function hear(status: Status) {
  await act(async () => tab.updateFromSSE(status))
}
// Radar serves this cluster on a new connection, and the tab hears of it.
async function connected(context: string, generation = served.operationGeneration) {
  served = { fingerprint: context === served.context ? served.fingerprint : undefined, context, operationGeneration: generation }
  await hear({ state: 'connected', context, connectionId: `id-${generation}` })
  clusterInfo = { context }
  await openSettings()
}
async function reconnect(generation: number) {
  await hear({ state: 'disconnected', context: 'cluster-a', error: 'timeout' })
  await hear({ state: 'connecting', context: '' })
  clusterInfo = undefined
  await openSettings()
  await connected('cluster-a', generation)
}
const startSwitch = (context: string) => act(async () => tab.startSwitch(parseContextName(context)))
const endSwitch = () => act(async () => tab.endSwitch())
const release = () => act(async () => { const waiting = held!; held = undefined; waiting.forEach((answer) => answer()) })

const readOnlySwitch = () => document.querySelector<HTMLButtonElement>('[role="switch"][aria-label="Read-only MCP"]')!
const saveButton = () => [...document.querySelectorAll('button')].find((button) => button.textContent === 'Save startup settings')
const configLoads = () => requests.filter((url) => url.endsWith('/config')).length
const targetReads = () => requests.filter((url) => url.endsWith('/integrations/connections')).length
const form = (kind: Kind) => document.querySelector(`[data-testid="${kind}"]`)!
const argo = () => form('argocd')
const target = () => argo()?.querySelector('output')?.textContent
const address = (kind: Kind) => form(kind).querySelector<HTMLInputElement>('input:not([type="password"]):not([type="checkbox"])')!
const argoAddress = () => address('argocd')
const selectedTab = () => document.querySelector('[role="tab"][aria-selected="true"]')?.textContent
const text = () => document.body.textContent ?? ''

async function wait(seconds: number) {
  for (let i = 0; i < seconds; i++) await act(async () => { await vi.advanceTimersByTimeAsync(1000) })
}
async function type(input: HTMLInputElement, value: string) {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
}
const typeArgoAddress = (value: string) => type(argoAddress(), value)
const openObserveForm = () => document.querySelector('[aria-label="OpenObserve connection settings"]')!
const pressOpenObserve = (label: string) =>
  act(async () => [...openObserveForm().querySelectorAll('button')].find((button) => button.textContent === label)!.click())
async function editOpenObserve() {
  await act(async () => [...document.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((choice) => choice.textContent?.includes('OpenObserve'))!.click())
  await type(openObserveForm().querySelector('input')!, 'https://oo.example.com')
}
const press = (kind: Kind, label: string) => act(async () => [...form(kind).querySelectorAll('button')].find((button) => button.textContent === label)!.click())
const saveArgo = () => press('argocd', 'Save changes')

async function edit() {
  await act(async () => readOnlySwitch().click())
  expect(saveButton()?.disabled).toBe(false)
}

describe('Settings when the cluster name becomes known', () => {
  it('keeps an edit made before the name arrived, and lets it be saved', async () => {
    await openSettings()
    await edit()
    await connected('cluster-a')
    expect(text()).not.toContain(frozenNotice)
    expect(readOnlySwitch().getAttribute('aria-checked')).toBe('true')
    expect(saveButton()?.disabled).toBe(false)
    expect(configLoads()).toBe(1)
  })

  it('keeps what is on screen', async () => {
    await openSettings()
    const shown = readOnlySwitch()
    await connected('cluster-a')
    expect(readOnlySwitch()).toBe(shown)
    expect(configLoads()).toBe(1)
  })

  it('lets the Metrics form read the cluster again once it is connected', async () => {
    await openSettings()
    const early = clusterReads.length
    expect(early).toBeGreaterThan(0)
    await connected('cluster-a')
    expect(clusterReads.length).toBeGreaterThan(early)
    const connectedReads = clusterReads.length
    await openSettings()
    expect(clusterReads.length).toBe(connectedReads)
  })

  it('does not start the Metrics form over while it has an edit', async () => {
    await openSettings()
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="metrics-edit"]')!.click())
    const reads = clusterReads.length
    await connected('cluster-a')
    expect(clusterReads.length).toBe(reads)
  })

  describe.each([
    { kind: 'argocd', section: 'argocd' },
    { kind: 'cost', section: 'cost' },
    { kind: 'metrics', section: 'prometheus' },
  ] as const)('with a $kind edit made before the cluster could be identified', ({ kind, section }) => {
    beforeEach(async () => {
      openObserve = { readable: true, writes: [] }
      served = { context: 'cluster-a', operationGeneration: 1, fingerprint: '' }
      saved[kind] = { revision: '1', url: 'https://old.example.com' }
      await openSettings(section)
      expect(form(kind).textContent).toContain('Settings unavailable')
      await press(kind, 'Use a different connection')
      await type(address(kind), 'https://new.example.com')
      served = { context: 'cluster-a', operationGeneration: 1 }
      await connected('cluster-a')
      expect(address(kind).value).toBe('https://new.example.com')
    })

    it('saves it', async () => {
      await press(kind, 'Save changes')
      await act(async () => [...document.querySelectorAll('button')].find((button) => button.textContent === 'Replace connection')!.click())
      expect(saves).toEqual([{ address: 'https://new.example.com', status: 200 }])
    })

    it('goes back to the saved settings when it is discarded', async () => {
      await press(kind, 'Discard')
      expect(form(kind).textContent).not.toContain('Settings unavailable')
      expect(address(kind).value).toBe('https://old.example.com')
    })
  })

  it('shows the Prometheus settings beside an OpenObserve edit once the cluster is identified', async () => {
    openObserve = { readable: false, writes: [] }
    served = { context: 'cluster-a', operationGeneration: 1, fingerprint: '' }
    await openSettings('prometheus')
    await editOpenObserve()
    expect(form('metrics').textContent).toContain('Settings unavailable')
    served = { context: 'cluster-a', operationGeneration: 2 }
    await connected('cluster-a', 2)
    expect(openObserveForm().querySelector('input')!.value).toBe('https://oo.example.com')
    expect(form('metrics').textContent).not.toContain('Settings unavailable')
  })

  it('takes an address set for this launch once the cluster is identified', async () => {
    served = { context: 'cluster-a', operationGeneration: 1, fingerprint: '' }
    await openSettings('argocd')
    saved.argocd = { revision: '1', url: 'https://flag.example.com' }
    served = { context: 'cluster-a', operationGeneration: 1 }
    await connected('cluster-a')
    expect(argoAddress().value).toBe('https://flag.example.com')
    expect(argo().textContent).not.toContain('Unsaved changes')
  })

  it('does not save an Argo CD edit over settings saved elsewhere', async () => {
    await openSettings('argocd')
    await connected('cluster-a')
    await typeArgoAddress('https://argocd.example.com')
    saved.argocd = { revision: '2', url: 'https://elsewhere.example.com' }
    await reconnect(2)
    await saveArgo()
    expect(saves).toEqual([{ address: 'https://argocd.example.com', status: 409 }])
    expect(argoAddress().value).toBe('https://argocd.example.com')
  })

  it.each([
    { cluster: 'another', fingerprint: 'rebuilt' },
    { cluster: 'an unknown', fingerprint: '' },
  ])('does not save an edit to $cluster cluster whose settings reach the form', async ({ fingerprint }) => {
    const show = () => act(async () => root.render(
      <LocalConnectionSettings kind="argocd" profiles={profilesFor(served) as unknown as IntegrationProfiles} onChange={vi.fn()} onDirtyChange={vi.fn()} />,
    ))
    await show()
    await typeArgoAddress('https://argocd.example.com')
    served = { context: 'cluster-a', operationGeneration: 2, fingerprint }
    await show()
    await saveArgo()
    expect(saves).toEqual([{ address: 'https://argocd.example.com', status: 409 }])
  })

  describe('when a form reloads and is the first to hear of another cluster', () => {
    const reloadArgo = async () => {
      await typeArgoAddress('https://argocd.example.com')
      served = { context: 'cluster-a', operationGeneration: 2, fingerprint: 'rebuilt' }
      await saveArgo()
      await press('argocd', 'Discard draft & reload')
    }

    it('freezes an unsaved OpenObserve edit', async () => {
      openObserve = { readable: false, writes: [] }
      await openSettings('prometheus')
      await connected('cluster-a')
      await editOpenObserve()
      openObserve.readable = true
      await reloadArgo()
      expect(text()).toContain(frozenNotice)
      await hear({ state: 'connected', context: 'cluster-a', connectionId: 'id-2' })
      expect(text()).toContain(frozenNotice)
      expect(openObserveForm().closest('[inert]')).not.toBeNull()
      expect(openObserve.writes).toEqual([])
    })

    it('goes on with the new cluster after the notice', async () => {
      await openSettings('argocd')
      await connected('cluster-a')
      await reloadArgo()
      expect(text()).toContain(frozenNotice)
      await act(async () => [...document.querySelectorAll('button')].find((button) => button.textContent === 'Discard draft and load current cluster')!.click())
      expect(text()).not.toContain(frozenNotice)
      expect(target()).toBe('cluster-a 2')
      expect(argoAddress().value).toBe('')
    })
  })

  describe('with a confirmation open to remove paused Argo CD settings', () => {
    const confirmRemoval = () => act(async () => [...document.querySelectorAll('[role="dialog"]')].pop()!
      .querySelectorAll('button').forEach((button) => { if (['Use auto-discovery', 'Replace connection'].includes(button.textContent!)) button.click() }))
    beforeEach(async () => {
      saved.argocd = { revision: '1', url: 'https://old.example.com', state: 'target_changed' }
      await openSettings('argocd')
      await connected('cluster-a')
      await press('argocd', 'Use auto-discovery instead')
    })

    it('still removes them after a reconnect', async () => {
      await connected('cluster-a', 2)
      await confirmRemoval()
      expect(saves.map((save) => save.status)).toEqual([200])
    })

    it('does not remove settings saved elsewhere meanwhile', async () => {
      saved.argocd = { revision: '2', url: 'https://elsewhere.example.com' }
      await connected('cluster-a', 2)
      await confirmRemoval()
      expect(saves.map((save) => save.status)).toEqual([409])
      expect(saved.argocd.url).toBe('https://elsewhere.example.com')
    })
  })

  it.each([
    { fingerprint: '', id: '', when: 'not carried along while the cluster is unknown' },
    { fingerprint: 'cluster-a', id: 'old-id', when: 'kept for a known cluster whose saved entry is invalid' },
  ])('the Kubecost cluster ID is $when, when copying from another cluster', async ({ fingerprint, id }) => {
    otherClusters = [{ revision: '1', binding: 'cluster-b', integration: 'cost', context: 'cluster-b', source: '', inFileName: '', url: 'https://kubecost.example.com', headerKeys: [], envHeaderKeys: [], secretSet: false, insecureTls: false }]
    saved.cost = { revision: '1', url: 'https://old.example.com', clusterId: 'old-id', state: 'error' }
    served = { context: 'cluster-a', operationGeneration: 1, fingerprint }
    await openSettings('cost')
    await act(async () => form('cost').querySelector<HTMLButtonElement>('[aria-label="Copy settings from…"]')!.click())
    await act(async () => document.querySelector<HTMLElement>('[role="option"]')!.click())
    expect(address('cost').value).toBe('https://kubecost.example.com')
    expect([...form('cost').querySelectorAll('input')].some((input) => input.value === 'old-id')).toBe(id === 'old-id')
  })

  it('drops the warning of an unchecked save once Radar is connected again', async () => {
    saveWarning = 'Saved, but not checked. Connect to the cluster first.'
    await openSettings('argocd')
    await connected('cluster-a')
    await typeArgoAddress('https://argocd.example.com')
    await saveArgo()
    expect(argo().textContent).toContain(saveWarning)
    await connected('cluster-a', 2)
    expect(argo().textContent).not.toContain(saveWarning)
  })

  it('no longer asks to discard an Argo CD edit that can be saved again', async () => {
    await openSettings('argocd')
    await connected('cluster-a')
    await typeArgoAddress('https://argocd.example.com')
    served = { context: 'cluster-a', operationGeneration: 2 }
    await saveArgo()
    expect(argo().textContent).toContain('reload Settings and try again')
    await connected('cluster-a', 2)
    expect(argo().textContent).not.toContain('reload Settings and try again')
    await saveArgo()
    expect(saves.map((save) => save.status)).toEqual([409, 200])
  })

  it('keeps a Metrics edit when the cluster can only be identified later', async () => {
    served = { context: 'cluster-a', operationGeneration: 1, fingerprint: '' }
    await openSettings()
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="metrics-edit"]')!.click())
    const reads = clusterReads.length
    served = { context: 'cluster-a', operationGeneration: 2 }
    await connected('cluster-a', 2)
    expect(target()).toBe('cluster-a 2')
    expect(clusterReads.length).toBe(reads)
  })

  it('loads the settings once Radar can be reached', async () => {
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    failing = true
    await openSettings()
    expect(text()).toContain('Configuration is unavailable')
    await connected('cluster-a')
    expect(configLoads()).toBe(2)
    failing = false
    await reconnect(2)
    expect(text()).not.toContain('Configuration is unavailable')
    await edit()
    vi.restoreAllMocks()
  })

  it.each([
    { form: 'Agent Substrate', testId: 'substrate-edit' },
    { form: 'AI', testId: 'ai-edit' },
  ])('waits for an unsaved $form edit before it loads them again', async ({ testId }) => {
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    aiAvailable = true
    substrateOn = 'cluster-a'
    failing = true
    await openSettings('substrate')
    const form = () => document.querySelector<HTMLButtonElement>(`[data-testid="${testId}"]`)!
    await act(async () => form().click())
    failing = false
    await connected('cluster-a')
    expect(form().textContent).toBe('edited')
    expect(configLoads()).toBe(1)
    await act(async () => form().click())
    expect(form().textContent).toBe('saved')
    expect(configLoads()).toBe(2)
    vi.restoreAllMocks()
  })

  it('still shows an Agent Substrate edit when the cluster changes after a failed load', async () => {
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    substrateOn = 'cluster-a'
    await openSettings()
    await connected('cluster-a')
    failing = true
    await closeSettings()
    await openSettings('substrate')
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="substrate-edit"]')!.click())
    failing = false
    await connected('cluster-b', 2)
    expect(text()).toContain(frozenNotice)
    expect(document.querySelector('[data-testid="substrate-edit"]')?.textContent).toBe('edited')
    vi.restoreAllMocks()
  })

  it('works the same when the name arrives before the configuration', async () => {
    held = []
    await openSettings()
    await connected('cluster-a')
    await release()
    await edit()
    expect(text()).not.toContain(frozenNotice)
    expect(configLoads()).toBe(1)
  })
})

describe('Settings when the same cluster reconnects', () => {
  it('keeps an unsaved edit', async () => {
    await openSettings()
    await connected('cluster-a')
    await edit()
    await reconnect(2)
    expect(text()).not.toContain(frozenNotice)
    expect(readOnlySwitch().getAttribute('aria-checked')).toBe('true')
    expect(saveButton()?.disabled).toBe(false)
  })

  it('takes the new target without closing what is on screen, also with a startup edit', async () => {
    await openSettings()
    await connected('cluster-a')
    const shown = readOnlySwitch()
    await edit()
    expect(target()).toBe('cluster-a 1')
    await reconnect(2)
    expect(target()).toBe('cluster-a 2')
    expect(readOnlySwitch()).toBe(shown)
    expect(readOnlySwitch().getAttribute('aria-checked')).toBe('true')
    expect(configLoads()).toBe(1)
  })

  it('stays on a leftover Agent Substrate connection that was just disconnected', async () => {
    substrateOn = 'cluster-a'
    await openSettings('substrate')
    await connected('cluster-a')
    expect(selectedTab()).toBe('Agent Substrate')
    substrateOn = undefined
    await reconnect(2)
    expect(selectedTab()).toBe('Agent Substrate')
    await connected('cluster-b', 3)
    expect(selectedTab()).toBe('Overview')
  })

  it('takes the new target when it reconnects while the configuration is loading', async () => {
    held = []
    await openSettings()
    await connected('cluster-a')
    await reconnect(2)
    await release()
    expect(target()).toBe('cluster-a 2')
  })

  it('keeps an integration edit, which can then be saved', async () => {
    await openSettings()
    await connected('cluster-a')
    await typeArgoAddress('https://argocd.example.com')
    await reconnect(2)
    expect(argoAddress().value).toBe('https://argocd.example.com')
    await saveArgo()
    expect(saves).toEqual([{ address: 'https://argocd.example.com', status: 200 }])
  })

  it('keeps an integration edit that starts while the new target is being fetched', async () => {
    await openSettings()
    await connected('cluster-a')
    held = []
    await reconnect(2)
    await typeArgoAddress('https://argocd.example.com')
    await release()
    await saveArgo()
    expect(saves).toEqual([{ address: 'https://argocd.example.com', status: 200 }])
  })

  it('takes the new target after a failed attempt, before it is connected again', async () => {
    await openSettings()
    await connected('cluster-a')
    await hear({ state: 'disconnected', context: 'cluster-a', error: 'timeout' })
    await typeArgoAddress('https://argocd.example.com')
    await hear({ state: 'connecting', context: 'cluster-a' })
    served = { context: 'cluster-a', operationGeneration: 2 }
    await hear({ state: 'disconnected', context: 'cluster-a', error: 'timeout' })
    await saveArgo()
    expect(saves).toEqual([{ address: 'https://argocd.example.com', status: 200 }])
  })

  describe('and the new target cannot be fetched', () => {
    beforeEach(async () => {
      vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
      vi.spyOn(console, 'warn').mockImplementation(() => {})
      await openSettings()
      await connected('cluster-a')
      failing = true
      await reconnect(2)
      expect(target()).toBe('cluster-a 1')
    })
    afterEach(() => {
      vi.useRealTimers()
      vi.restoreAllMocks()
    })

    it('asks again', async () => {
      failing = false
      await wait(5)
      expect(target()).toBe('cluster-a 2')
    })

    it('gives up after a few tries, until the next connection', async () => {
      await wait(30)
      const reads = targetReads()
      await wait(60)
      expect(targetReads()).toBe(reads)
      await reconnect(3)
      failing = false
      await wait(5)
      expect(target()).toBe('cluster-a 3')
    })

    it('stops asking when Settings closes', async () => {
      const reads = targetReads()
      await closeSettings()
      await wait(60)
      expect(targetReads()).toBe(reads)
    })
  })

  it('does not interrupt a save', async () => {
    await openSettings()
    await connected('cluster-a')
    await typeArgoAddress('https://argocd.example.com')
    held = []
    await saveArgo()
    const answers = held
    held = undefined
    await reconnect(2)
    expect(target()).toBe('cluster-a 1')
    await act(async () => answers.forEach((answer) => answer()))
    expect(target()).toBe('cluster-a 2')
    expect(argoAddress().value).toBe('https://argocd.example.com')
  })
})

describe('Settings with an OpenObserve edit made before the cluster was known', () => {
  beforeEach(async () => {
    openObserve = { readable: false, writes: [] }
    await openSettings('prometheus')
    await editOpenObserve()
  })

  it('saves it once the same cluster is connected and known', async () => {
    openObserve!.readable = true
    await connected('cluster-a')
    await pressOpenObserve('Save changes')
    expect(openObserve!.writes).toEqual([])
    await pressOpenObserve('Check again')
    await pressOpenObserve('Save changes')
    expect(openObserve!.writes).toEqual(['uid-cluster-a'])
  })

  it('does not save it when another cluster has taken the place of this one', async () => {
    openObserve!.readable = true
    served = { context: 'cluster-a', operationGeneration: 2, fingerprint: 'rebuilt' }
    await pressOpenObserve('Save changes')
    served = { context: 'cluster-a', operationGeneration: 1 }
    await connected('cluster-a')
    await pressOpenObserve('Check again')
    served = { context: 'cluster-a', operationGeneration: 2, fingerprint: 'rebuilt' }
    await pressOpenObserve('Save changes')
    expect(openObserveForm().textContent).toContain('Radar switched to another cluster')
    expect(openObserve!.writes).toEqual([])
    await reconnect(2)
    expect(text()).toContain(frozenNotice)
  })
})

describe('Settings when the cluster changes', () => {
  it('freezes an unsaved edit until it is discarded', async () => {
    await openSettings()
    await connected('cluster-a')
    await edit()
    await connected('cluster-b', 2)
    expect(text()).toContain(frozenNotice)
    expect(saveButton()?.disabled).toBe(true)
    expect(target()).toBe('cluster-a 1')

    await act(async () => [...document.querySelectorAll('button')].find((button) => button.textContent === 'Discard draft and load current cluster')!.click())
    expect(text()).not.toContain(frozenNotice)
    expect(readOnlySwitch().getAttribute('aria-checked')).toBe('false')
    expect(target()).toBe('cluster-b 2')
  })

  it('freezes an unsaved edit when the same name now means another cluster', async () => {
    await openSettings()
    await connected('cluster-a')
    await typeArgoAddress('https://argocd.example.com')
    served = { context: 'cluster-a', operationGeneration: 2, fingerprint: 'rebuilt' }
    await reconnect(2)
    expect(text()).toContain(frozenNotice)
    expect(target()).toBe('cluster-a 1')
    expect(saves).toEqual([])
    const loads = requests.length
    await reconnect(3)
    expect(requests.length).toBe(loads)
    expect(text()).toContain(frozenNotice)
    expect(argoAddress().value).toBe('https://argocd.example.com')
  })

  it('loads the settings again when the same name now means another cluster', async () => {
    await openSettings()
    await connected('cluster-a')
    served = { context: 'cluster-a', operationGeneration: 2, fingerprint: 'rebuilt' }
    await reconnect(2)
    expect(configLoads()).toBe(2)
    expect(text()).not.toContain(frozenNotice)
    expect(target()).toBe('cluster-a 2')
  })

  it('freezes an unsaved edit when the first name to arrive is already another cluster', async () => {
    await openSettings()
    await edit()
    await connected('cluster-b', 2)
    expect(text()).toContain(frozenNotice)
    expect(saveButton()?.disabled).toBe(true)
  })

  it('freezes an unsaved edit when another cluster follows one that could not be identified', async () => {
    served = { context: 'cluster-a', operationGeneration: 1, fingerprint: '' }
    await openSettings()
    await edit()
    await connected('cluster-b', 2)
    expect(text()).toContain(frozenNotice)
  })

  it('keeps an unsaved edit when the cluster can only be identified later', async () => {
    served = { context: 'cluster-a', operationGeneration: 1, fingerprint: '' }
    await openSettings()
    await edit()
    served = { context: 'cluster-a', operationGeneration: 2 }
    await connected('cluster-a', 2)
    expect(text()).not.toContain(frozenNotice)
    expect(saveButton()?.disabled).toBe(false)
    expect(target()).toBe('cluster-a 2')
  })

  it("loads the new cluster's settings", async () => {
    await openSettings()
    await connected('cluster-a')
    await connected('cluster-b', 2)
    expect(configLoads()).toBe(2)
    expect(target()).toBe('cluster-b 2')
    expect(text()).not.toContain(frozenNotice)
  })

  it("leaves the old cluster's Agent Substrate connection behind", async () => {
    substrateOn = 'cluster-a'
    await openSettings('substrate')
    await connected('cluster-a')
    expect(selectedTab()).toBe('Agent Substrate')
    await connected('cluster-b', 2)
    substrateOn = undefined
    await openSettings()
    expect(selectedTab()).toBe('Overview')
  })

  it('notices it when the name goes missing in between', async () => {
    await openSettings()
    await connected('cluster-a')
    await edit()
    await hear({ state: 'disconnected', context: 'cluster-a', error: 'timeout' })
    await hear({ state: 'connecting', context: '' })
    expect(text()).not.toContain(frozenNotice)
    await connected('cluster-b', 2)
    expect(text()).toContain(frozenNotice)
  })

  it('loads the new cluster when the change arrives before the first configuration', async () => {
    held = []
    await openSettings()
    await connected('cluster-a')
    await connected('cluster-b', 2)
    await release()
    expect(target()).toBe('cluster-b 2')
  })

  it('freezes an edit made before any name was known once a switch starts', async () => {
    await openSettings()
    await edit()
    await startSwitch('cluster-b')
    expect(text()).toContain(frozenNotice)
    await connected('cluster-b', 2)
    await endSwitch()
    expect(text()).toContain(frozenNotice)
    expect(saveButton()?.disabled).toBe(true)
  })

  it('keeps an edit made on the new cluster after a switch', async () => {
    await openSettings()
    await connected('cluster-a')
    await startSwitch('cluster-b')
    await connected('cluster-b', 2)
    await endSwitch()
    expect(target()).toBe('cluster-b 2')
    await edit()
    await hear({ state: 'connected', context: 'cluster-b', connectionId: 'id-2' })
    expect(text()).not.toContain(frozenNotice)
    expect(saveButton()?.disabled).toBe(false)
  })

  it('keeps an edit made on a new cluster that only connects later', async () => {
    await openSettings()
    await connected('cluster-a')
    await startSwitch('cluster-b')
    served = { context: 'cluster-b', operationGeneration: 2 }
    await hear({ state: 'disconnected', context: 'cluster-b', error: 'timeout' })
    await endSwitch()
    expect(target()).toBe('cluster-b 2')
    await edit()
    await connected('cluster-b', 3)
    expect(text()).not.toContain(frozenNotice)
    expect(saveButton()?.disabled).toBe(false)
    expect(target()).toBe('cluster-b 3')
  })

  // Connected to Radar Cloud, a Radar on a kubeconfig can switch but has no per-cluster targets.
  it('freezes an unsaved edit on a Radar without per-cluster targets, but not when the name arrives late', async () => {
    management = 'cloud'
    await openSettings()
    await edit()
    await connected('cluster-a')
    await reconnect(2)
    expect(text()).not.toContain(frozenNotice)
    expect(saveButton()?.disabled).toBe(false)
    await connected('cluster-b', 3)
    expect(text()).toContain(frozenNotice)
    expect(requests.some((url) => url.endsWith('/integrations/connections'))).toBe(false)
  })
})
