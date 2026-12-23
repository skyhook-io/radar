// @vitest-environment jsdom
import { act, useEffect } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavCustomizationProvider } from '../../context/NavCustomization'
import { ConnectionProvider, useConnection } from '../../context/ConnectionContext'
import { ContextSwitchProvider, useContextSwitch } from '../../context/ContextSwitchContext'
import { resetConnectionBindingForTest } from '../../api/connectionBinding'
import { parseContextName } from '../../utils/context-name'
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
vi.mock('../../contexts/CapabilitiesContext', () => ({
  useCapabilitiesContext: () => ({ deployment: { mode: 'local' }, mcpEnabled: true, mcpReadOnly: false, substrateLocalConnection: true }),
}))
vi.mock('../diagnose/DiagnoseContext', () => ({
  useDiagnose: () => ({
    available: false, agents: [], hosted: false, setupState: 'off', cliOverride: false, checkingAgents: false, agentsCheckFailed: false,
    selectedAgent: '', profile: '', model: '', effort: '',
  }),
}))
vi.mock('../cloudHints/cloudHints', () => ({ useCloudHintsEnabled: () => false }))
vi.mock('../../api/apiResources', () => ({ useAPIResources: () => ({ data: [] }) }))
vi.mock('../../api/substrateWorkspace', () => ({ useSubstrateConnection: () => ({ data: { view: 'local', saved: substrateSaved }, isFetched: true }) }))
vi.mock('./MyPermissionsDialog', () => ({ MyPermissionsContent: () => null }))
vi.mock('./PrivacySection', () => ({ PrivacySection: () => null }))
vi.mock('./SubstrateSettings', () => ({ SubstrateSettings: () => null }))
vi.mock('./LocalIntegrationStatus', () => ({ LocalIntegrationStatus: () => null }))
vi.mock('./MetricsBackendSwitch', () => ({
  MetricsBackendSwitch: () => {
    useEffect(() => { clusterReads.push(served.context) }, [])
    return null
  },
}))
vi.mock('./LocalConnectionSettings', () => ({
  integrationNames: { metrics: 'Metrics', argocd: 'Argo CD', cost: 'Cost' },
  LocalConnectionSettings: ({ kind, profiles, onDirtyChange, onBusyChange }: { kind: 'argocd' | 'cost'; profiles: ReturnType<typeof profilesFor>; onDirtyChange: (dirty: boolean) => void; onBusyChange: (busy: boolean) => void }) => <>
    <output data-testid={`${kind}-target`}>{`${profiles[kind].target.context} ${profiles[kind].target.operationGeneration}`}</output>
    <button data-testid={`${kind}-edit`} onClick={() => onDirtyChange(true)} />
    <button data-testid={`${kind}-undo`} onClick={() => onDirtyChange(false)} />
    <button data-testid={`${kind}-send`} onClick={() => onBusyChange(true)} />
    <button data-testid={`${kind}-answered`} onClick={() => onBusyChange(false)} />
  </>,
}))
vi.mock('../ui/UpdateNotification', () => ({ UpdateNotification: () => null }))

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

const frozenNotice = 'The cluster changed while you had unsaved edits.'
// What the server answers for: the cluster it points at, and how often it reconnected.
let served = { context: 'cluster-a', operationGeneration: 1 }
// The browser's cached answer for the cluster, which every reconnect clears.
let clusterInfo: { context: string } | undefined
let substrateSaved = false
let openedOn: SettingsSectionId = 'advanced'
let requests: string[] = []
// Each time the Metrics form starts and reads the cluster.
let clusterReads: string[] = []
let held: Array<() => void> | undefined
let tab: ReturnType<typeof useConnection> & ReturnType<typeof useContextSwitch>
let container: HTMLDivElement
let root: ReturnType<typeof createRoot>
let client: QueryClient

function profilesFor(target: typeof served) {
  const profile = { target, revision: '1', state: 'saved', mode: 'auto', url: '', headerKeys: [], envHeaderKeys: [], headersManaged: false, secretSet: false, insecureTls: false, clusterId: '' }
  return { metrics: profile, argocd: profile, cost: profile }
}

beforeEach(() => {
  served = { context: 'cluster-a', operationGeneration: 1 }
  clusterInfo = undefined
  substrateSaved = false
  openedOn = 'advanced'
  requests = []
  clusterReads = []
  held = undefined
  vi.stubGlobal('fetch', vi.fn(async (url: string) => {
    // The tab hears its status from the event stream here, not from the poll.
    if (url.includes('/connection?')) return new Promise(() => {})
    requests.push(url)
    const profiles = profilesFor(served)
    if (held) await new Promise<void>((resolve) => held!.push(resolve))
    return url.endsWith('/config')
      ? Response.json({ file: {}, effective: {}, isDesktop: false, management: 'local', integrationProfiles: profiles })
      : Response.json({ profiles, connections: [] })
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

async function openSettings(section = openedOn) {
  openedOn = section
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <ConnectionProvider>
          <ContextSwitchProvider>
            <Tab />
            <NavCustomizationProvider value={{}}>
              <SettingsDialog open onClose={vi.fn()} initialSection={section} />
            </NavCustomizationProvider>
          </ContextSwitchProvider>
        </ConnectionProvider>
      </QueryClientProvider>,
    )
  })
}

type Status = Parameters<typeof tab.updateFromSSE>[0]
async function hear(status: Status) {
  await act(async () => tab.updateFromSSE(status))
}
// Radar serves this cluster on a new connection, and the tab hears of it.
async function connected(context: string, generation = served.operationGeneration) {
  served = { context, operationGeneration: generation }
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
const press = (id: string) => act(async () => document.querySelector<HTMLButtonElement>(`[data-testid="${id}"]`)!.click())

const readOnlySwitch = () => document.querySelector<HTMLButtonElement>('[role="switch"][aria-label="Read-only MCP"]')!
const saveButton = () => [...document.querySelectorAll('button')].find((button) => button.textContent === 'Save startup settings')
const configLoads = () => requests.filter((url) => url.endsWith('/config')).length
const target = () => document.querySelector('[data-testid="argocd-target"]')?.textContent
const selectedTab = () => document.querySelector('[role="tab"][aria-selected="true"]')?.textContent
const text = () => document.body.textContent ?? ''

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
    substrateSaved = true
    await openSettings('substrate')
    await connected('cluster-a')
    expect(selectedTab()).toBe('Agent Substrate')
    substrateSaved = false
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

  it('leaves an integration edit on its target until the edit is gone', async () => {
    await openSettings()
    await connected('cluster-a')
    await press('argocd-edit')
    await reconnect(2)
    expect(target()).toBe('cluster-a 1')
    await press('argocd-undo')
    expect(target()).toBe('cluster-a 2')
  })

  it('does not interrupt an integration request', async () => {
    await openSettings()
    await connected('cluster-a')
    await press('argocd-send')
    await reconnect(2)
    expect(target()).toBe('cluster-a 1')
    await press('argocd-answered')
    expect(target()).toBe('cluster-a 2')
  })

  it('leaves an integration edit alone when it starts while the new target is being fetched', async () => {
    await openSettings()
    await connected('cluster-a')
    held = []
    await reconnect(2)
    await press('argocd-edit')
    await release()
    expect(target()).toBe('cluster-a 1')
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

  it("loads the new cluster's settings", async () => {
    await openSettings()
    await connected('cluster-a')
    await connected('cluster-b', 2)
    expect(configLoads()).toBe(2)
    expect(target()).toBe('cluster-b 2')
    expect(text()).not.toContain(frozenNotice)
  })

  it("leaves the old cluster's Agent Substrate connection behind", async () => {
    substrateSaved = true
    await openSettings('substrate')
    await connected('cluster-a')
    expect(selectedTab()).toBe('Agent Substrate')
    await connected('cluster-b', 2)
    substrateSaved = false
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
})
