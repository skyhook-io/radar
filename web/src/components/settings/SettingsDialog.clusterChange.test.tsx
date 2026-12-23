// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavCustomizationProvider } from '../../context/NavCustomization'
import { SettingsDialog } from './SettingsDialog'

let cluster: string | undefined
let switching = false

vi.mock('../../api/client', async (original) => ({
  ...(await original<typeof import('../../api/client')>()),
  useCloudRole: () => ({ canAtLeast: () => true }),
  useVersionCheck: () => ({ data: undefined }),
  useClusterInfo: () => ({ data: cluster === undefined ? undefined : { context: cluster, kubernetesVersion: 'v1.31.0', nodeCount: 3 } }),
  usePrometheusStatus: () => ({ data: { connected: true, address: 'http://prom:9090' } }),
  useArgoStatus: () => ({ data: { connected: false } }),
  useOpenCostSummary: () => ({ data: undefined, error: null }),
  useMetricsRelayCheck: () => {},
  useMetricsRelayChecking: () => false,
  useRadarFeature: () => ({ support: 'unsupported' }),
}))
vi.mock('../../contexts/CapabilitiesContext', () => ({
  useCapabilitiesContext: () => ({ deployment: { mode: 'local' }, mcpEnabled: true, mcpReadOnly: false, substrateLocalConnection: false }),
}))
vi.mock('../diagnose/DiagnoseContext', () => ({
  useDiagnose: () => ({
    available: false, agents: [], hosted: false, setupState: 'off', cliOverride: false, checkingAgents: false, agentsCheckFailed: false,
    selectedAgent: '', profile: '', model: '', effort: '',
  }),
}))
vi.mock('../../context/ContextSwitchContext', () => ({ useContextSwitch: () => ({ isSwitching: switching }) }))
vi.mock('../cloudHints/cloudHints', () => ({ useCloudHintsEnabled: () => false }))
vi.mock('../../api/apiResources', () => ({ useAPIResources: () => ({ data: [] }) }))
vi.mock('../../api/substrateWorkspace', () => ({ useSubstrateConnection: () => ({ data: undefined, isFetched: true }) }))
vi.mock('./MyPermissionsDialog', () => ({ MyPermissionsContent: () => null }))
vi.mock('./PrivacySection', () => ({ PrivacySection: () => null }))
vi.mock('./SubstrateSettings', () => ({ SubstrateSettings: () => null }))
vi.mock('./LocalIntegrationStatus', () => ({ LocalIntegrationStatus: () => null }))
vi.mock('./MetricsBackendSwitch', () => ({ MetricsBackendSwitch: () => null }))
vi.mock('./LocalConnectionSettings', () => ({
  integrationNames: { metrics: 'Metrics', argocd: 'Argo CD', cost: 'Cost' },
  LocalConnectionSettings: ({ kind, profiles }: { kind: 'argocd' | 'cost'; profiles: ReturnType<typeof profilesFor> }) =>
    <output data-testid={`${kind}-target`}>{`${profiles[kind].target.context} ${profiles[kind].target.operationGeneration}`}</output>,
}))
vi.mock('../ui/UpdateNotification', () => ({ UpdateNotification: () => null }))

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

const frozenNotice = 'The cluster changed while you had unsaved edits.'
// What the server answers for: the cluster it points at, and how often it reconnected.
let served = { context: 'cluster-a', operationGeneration: 1 }
let requests: string[] = []
let held: Array<() => void> | undefined
let container: HTMLDivElement
let root: ReturnType<typeof createRoot>
let client: QueryClient

function profilesFor(target: typeof served) {
  const profile = { target, revision: '1', state: 'saved', mode: 'auto', url: '', headerKeys: [], envHeaderKeys: [], headersManaged: false, secretSet: false, insecureTls: false, clusterId: '' }
  return { metrics: profile, argocd: profile, cost: profile }
}

beforeEach(async () => {
  cluster = undefined
  switching = false
  served = { context: 'cluster-a', operationGeneration: 1 }
  requests = []
  held = undefined
  vi.stubGlobal('fetch', vi.fn(async (url: string) => {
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
  vi.unstubAllGlobals()
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})

async function render() {
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <NavCustomizationProvider value={{}}>
          <SettingsDialog open onClose={vi.fn()} initialSection="advanced" />
        </NavCustomizationProvider>
      </QueryClientProvider>,
    )
  })
}

async function clusterAnswers(name: string | undefined) {
  cluster = name
  await render()
}

const readOnlySwitch = () => document.querySelector<HTMLButtonElement>('[role="switch"][aria-label="Read-only MCP"]')!
const saveButton = () => [...document.querySelectorAll('button')].find((button) => button.textContent === 'Save startup settings')
const configLoads = () => requests.filter((url) => url.endsWith('/config')).length
const target = () => document.querySelector('[data-testid="argocd-target"]')?.textContent
const text = () => document.body.textContent ?? ''

async function edit() {
  await act(async () => readOnlySwitch().click())
  expect(saveButton()?.disabled).toBe(false)
}

describe('Settings when the cluster name becomes known', () => {
  it('keeps an edit made before the name arrived, and lets it be saved', async () => {
    await render()
    await edit()
    await clusterAnswers('cluster-a')
    expect(text()).not.toContain(frozenNotice)
    expect(readOnlySwitch().getAttribute('aria-checked')).toBe('true')
    expect(saveButton()?.disabled).toBe(false)
    expect(configLoads()).toBe(1)
  })

  it('keeps what is on screen', async () => {
    await render()
    const shown = readOnlySwitch()
    await clusterAnswers('cluster-a')
    expect(readOnlySwitch()).toBe(shown)
    expect(configLoads()).toBe(1)
  })

  it('works the same when the name arrives before the configuration', async () => {
    held = []
    await render()
    await clusterAnswers('cluster-a')
    await act(async () => held!.splice(0).forEach((release) => release()))
    await edit()
    expect(text()).not.toContain(frozenNotice)
    expect(configLoads()).toBe(1)
  })
})

describe('Settings when the same cluster reconnects', () => {
  it('keeps an unsaved edit', async () => {
    await clusterAnswers('cluster-a')
    await edit()
    await clusterAnswers(undefined)
    await clusterAnswers('cluster-a')
    expect(text()).not.toContain(frozenNotice)
    expect(saveButton()?.disabled).toBe(false)
  })

  it('takes the new target without closing what is on screen', async () => {
    await clusterAnswers('cluster-a')
    const shown = readOnlySwitch()
    expect(target()).toBe('cluster-a 1')
    served = { context: 'cluster-a', operationGeneration: 2 }
    await clusterAnswers(undefined)
    await clusterAnswers('cluster-a')
    expect(target()).toBe('cluster-a 2')
    expect(readOnlySwitch()).toBe(shown)
  })
})

describe('Settings when the cluster changes', () => {
  // The name is replaced at once, or goes missing first as it does when the switch clears what the tab fetched.
  for (const [how, names] of [['replaced', ['cluster-b']], ['missing first', [undefined, 'cluster-b']]] as const) {
    it(`freezes an unsaved edit (name ${how})`, async () => {
      await clusterAnswers('cluster-a')
      await edit()
      served = { context: 'cluster-b', operationGeneration: 2 }
      for (const name of names) await clusterAnswers(name)
      expect(text()).toContain(frozenNotice)
      expect(saveButton()?.disabled).toBe(true)
      expect(target()).toBe('cluster-a 1')

      await act(async () => [...document.querySelectorAll('button')].find((button) => button.textContent === 'Discard draft and load current cluster')!.click())
      expect(text()).not.toContain(frozenNotice)
      expect(readOnlySwitch().getAttribute('aria-checked')).toBe('false')
      expect(target()).toBe('cluster-b 2')
    })

    it(`loads the new cluster's settings (name ${how})`, async () => {
      await clusterAnswers('cluster-a')
      served = { context: 'cluster-b', operationGeneration: 2 }
      for (const name of names) await clusterAnswers(name)
      expect(target()).toBe('cluster-b 2')
      expect(text()).not.toContain(frozenNotice)
    })
  }

  it('loads the new cluster when its name arrives before the first configuration', async () => {
    held = []
    await clusterAnswers('cluster-a')
    served = { context: 'cluster-b', operationGeneration: 2 }
    await clusterAnswers('cluster-b')
    await act(async () => held!.splice(0).forEach((release) => release()))
    expect(target()).toBe('cluster-b 2')
  })

  // The new cluster's name can arrive before the switch ends or after it.
  for (const late of [false, true]) {
    it(`keeps an edit made on the new cluster (its name arrives ${late ? 'after' : 'before'} the switch ends)`, async () => {
      await clusterAnswers('cluster-a')
      switching = true
      await render()
      served = { context: 'cluster-b', operationGeneration: 2 }
      await clusterAnswers(undefined)
      if (!late) await clusterAnswers('cluster-b')
      switching = false
      await render()
      expect(target()).toBe('cluster-b 2')
      await edit()
      if (late) await clusterAnswers('cluster-b')
      expect(text()).not.toContain(frozenNotice)
      expect(saveButton()?.disabled).toBe(false)
    })
  }

  it('freezes an edit made before any name was known once a switch starts', async () => {
    await render()
    await edit()
    switching = true
    await render()
    expect(text()).toContain(frozenNotice)
    switching = false
    await clusterAnswers('cluster-b')
    expect(text()).toContain(frozenNotice)
    expect(saveButton()?.disabled).toBe(true)
  })
})
