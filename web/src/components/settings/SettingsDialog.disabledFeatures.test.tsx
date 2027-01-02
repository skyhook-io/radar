// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { NavCustomizationProvider, type DisabledFeature } from '../../context/NavCustomization'
import { SettingsDialog, type SettingsSectionId } from './SettingsDialog'

const openCostSummarySpy = vi.fn<(enabled?: boolean) => void>()

vi.mock('../../api/client', () => ({
  useCloudRole: () => ({ canAtLeast: () => true }),
  useVersionCheck: () => ({ data: undefined }),
  useClusterInfo: () => ({ data: { context: 'prod-us', kubernetesVersion: 'v1.31.0', nodeCount: 3 } }),
  usePrometheusStatus: () => ({ data: { connected: true, address: 'http://prom:9090' } }),
  useArgoStatus: () => ({ data: { connected: false } }),
  useOpenCostSummary: (enabled = true) => {
    openCostSummarySpy(enabled)
    return {
      data: enabled ? { available: true, source: 'prometheus', window: '24h' } : undefined,
      error: null,
    }
  },
  useMetricsRelayCheck: () => {},
  useMetricsRelayChecking: () => false,
  useRadarFeature: () => ({ support: 'unsupported' }),
}))

vi.mock('../../contexts/CapabilitiesContext', () => ({
  useCapabilitiesContext: () => ({
    deployment: { mode: 'cloud' },
    mcpEnabled: true,
    mcpReadOnly: false,
    substrateLocalConnection: false,
  }),
}))

vi.mock('../diagnose/DiagnoseContext', () => ({
  useDiagnose: () => ({
    available: false,
    agents: [],
    hosted: true,
    agentLabel: 'AI',
    setupState: 'off',
    cliOverride: false,
    checkingAgents: false,
    agentsCheckFailed: false,
    recheckAgents: vi.fn(),
    selectedAgent: '',
    profile: '',
    model: '',
    effort: '',
    turnTimeoutSeconds: null,
    defaultTurnTimeoutSeconds: null,
    setSelectedAgent: vi.fn(),
    setProfile: vi.fn(),
    setModel: vi.fn(),
    setEffort: vi.fn(),
    setTurnTimeoutSeconds: vi.fn(),
    refreshRuns: vi.fn(),
  }),
}))

vi.mock('../../context/ConnectionContext', () => ({
  useConnection: () => ({ connection: { state: 'connected', context: 'prod-us' } }),
}))

vi.mock('../../context/ContextSwitchContext', () => ({
  useContextSwitch: () => ({ isSwitching: false }),
}))

vi.mock('../cloudHints/cloudHints', () => ({
  useCloudHintsEnabled: () => false,
}))

vi.mock('../../api/apiResources', () => ({
  useAPIResources: () => ({ data: [] }),
}))

vi.mock('../../api/substrateWorkspace', () => ({
  useSubstrateConnection: () => ({ data: undefined, isFetched: true }),
}))

vi.mock('./MyPermissionsDialog', () => ({
  MyPermissionsContent: () => <div data-testid="my-permissions" />,
}))

vi.mock('./PrivacySection', () => ({
  PrivacySection: () => <div data-testid="privacy-section" />,
}))

vi.mock('./SubstrateSettings', () => ({
  SubstrateSettings: () => <div data-testid="substrate-settings" />,
}))

vi.mock('../ui/UpdateNotification', () => ({
  UpdateNotification: () => null,
}))

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

let container: HTMLDivElement
let root: ReturnType<typeof createRoot>
let client: QueryClient

function stubConfigFetch(management: 'local' | 'operator' | 'cloud' = 'operator') {
  vi.stubGlobal(
    'fetch',
    vi.fn(async () =>
      Response.json({
        file: {},
        effective: {},
        isDesktop: false,
        management,
        prometheusServerManaged: false,
        prometheusHeadersManaged: false,
        prometheusUrlFromFlag: false,
      }),
    ),
  )
}

beforeEach(() => {
  openCostSummarySpy.mockClear()
  stubConfigFetch('operator')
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

async function renderDialog(opts: {
  disabledFeatures?: DisabledFeature[]
  initialSection?: SettingsSectionId
}) {
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <NavCustomizationProvider value={{ embedded: true, disabledFeatures: opts.disabledFeatures }}>
          <SettingsDialog open onClose={vi.fn()} initialSection={opts.initialSection} />
        </NavCustomizationProvider>
      </QueryClientProvider>,
    )
  })
}

function tabLabels(): string[] {
  return [...document.querySelectorAll('[role="dialog"] [role="tab"]')].map((el) => el.textContent?.trim() ?? '')
}

function selectedTabLabels(): string[] {
  return [...document.querySelectorAll('[role="dialog"] [role="tab"][aria-selected="true"]')].map(
    (el) => el.textContent?.trim() ?? '',
  )
}

function overviewRowLabels(): string[] {
  const overviewPanel = document.querySelector('[role="dialog"] [role="tabpanel"]:not(.hidden)')
  return [...(overviewPanel?.querySelectorAll('[role="button"]') ?? [])].map(
    (row) => row.querySelector('span')?.textContent?.trim() ?? '',
  )
}

describe('SettingsDialog disabledFeatures', () => {
  it('shows the Cost nav item, Overview Cost row, and Cost section when cost is enabled', async () => {
    await renderDialog({ initialSection: 'overview' })
    expect(tabLabels()).toContain('Cost')
    expect(overviewRowLabels()).toContain('Cost')

    await renderDialog({ initialSection: 'cost' })
    expect(selectedTabLabels()).toContain('Cost')
    expect(openCostSummarySpy).toHaveBeenCalledWith(true)
  })

  it('omits the Cost nav item and Overview Cost row without querying cost when cost is disabled', async () => {
    await renderDialog({ disabledFeatures: ['cost'], initialSection: 'overview' })

    expect(tabLabels()).not.toContain('Cost')
    expect(overviewRowLabels()).not.toContain('Cost')
    const activePanelText = document.querySelector('[role="dialog"] [role="tabpanel"]:not(.hidden)')?.textContent ?? ''
    expect(activePanelText).not.toContain('Checking…')
    expect(openCostSummarySpy).not.toHaveBeenCalledWith(true)
  })

  it('falls back to Overview when opened with initialSection="cost" and cost is disabled', async () => {
    await renderDialog({ disabledFeatures: ['cost'], initialSection: 'cost' })

    expect(tabLabels()).not.toContain('Cost')
    expect(selectedTabLabels()).toContain('Overview')
    expect(selectedTabLabels()).not.toContain('Cost')
    expect(overviewRowLabels()).not.toContain('Cost')
    expect(openCostSummarySpy).not.toHaveBeenCalledWith(true)
  })

  it('falls back to Overview if cost becomes disabled while the Cost section is open', async () => {
    await renderDialog({ disabledFeatures: [], initialSection: 'cost' })
    expect(selectedTabLabels()).toContain('Cost')

    await renderDialog({ disabledFeatures: ['cost'], initialSection: 'cost' })
    expect(tabLabels()).not.toContain('Cost')
    expect(selectedTabLabels()).toContain('Overview')
  })
})
