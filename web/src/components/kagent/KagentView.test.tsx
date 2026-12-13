// @vitest-environment jsdom
import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { APIResource } from '../../types'
import { KagentView } from './KagentView'
import { workspace } from './workspace.fixtures'

const state = vi.hoisted(() => {
  const resources: APIResource[] = []
  return { resources, support: 'supported', checking: false, workspaceEnabled: false, runtimeEnabled: false }
})
vi.mock('../../api/apiResources', () => ({ useAPIResources: () => ({ data: state.resources }) }))
vi.mock('../../api/client', () => ({
  useRadarFeature: () => ({ support: state.support }),
  useCapabilities: () => ({ isPending: state.checking }),
}))
vi.mock('../../api/kagent', () => ({
  useKagentWorkspace: (_namespaces: string[], enabled: boolean) => {
    state.workspaceEnabled = enabled
    return { data: workspace(), isPending: false, isError: false }
  },
}))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { context: 'test' } }) }))
vi.mock('../../hooks/useMediaQuery', () => ({ useMediaQuery: () => false }))
vi.mock('../../integrations/sidebarWorkspaces', () => ({ useIntegrationSidebars: () => undefined }))
vi.mock('../workspace/WorkspaceFrame', () => ({ WorkspaceFrame: ({ children }: { children: ReactNode }) => <>{children}</> }))
vi.mock('./shared', () => ({
  CoverageNotice: () => null,
  KagentGate: ({ children }: { children: ReactNode }) => <>{children}</>,
  useKagentRuntime: (_namespaces: string[], enabled: boolean) => {
    state.runtimeEnabled = enabled
    return { query: { error: null }, tier: { state: 'notConfigured' } }
  },
}))
vi.mock('./KagentOverview', () => ({ KagentOverview: () => <p>Modern workspace</p> }))
vi.mock('./KagentLists', () => ({ KagentAgentsTable: () => null, KagentMCPServers: () => null, KagentModels: () => null }))
vi.mock('./KagentDetailPage', () => ({ KagentDetailPage: () => null }))

const agentAPI = (group: string): APIResource => ({
  group, version: 'v1alpha2', kind: 'Agent', name: 'agents', namespaced: true, isCrd: true, verbs: ['list', 'get'],
})
const view = <KagentView namespaces={['team-a']} selectedResource={null} onOpenResource={() => {}} onCloseResource={() => {}} onClearNamespaces={() => {}} />

beforeEach(() => {
  state.resources = [agentAPI('kagent.dev')]
  state.support = 'supported'
  state.checking = false
  state.workspaceEnabled = false
  state.runtimeEnabled = false
})

describe('legacy kagent entry', () => {
  it.each(['supported', 'unsupported', 'unknown'])('explains the detected API when workspace support is %s', (support) => {
    state.support = support
    state.checking = true
    const html = renderToStaticMarkup(<MemoryRouter initialEntries={['/kagent']}>{view}</MemoryRouter>)
    expect(html).toContain('Upgrade kagent to 1.x')
    expect(html).toContain('older kagent.dev API')
    expect(html).not.toContain('Open Agents')
    expect(html).not.toContain('/resources/')
    expect(html).not.toContain('Modern workspace')
    expect(state.workspaceEnabled).toBe(false)
    expect(state.runtimeEnabled).toBe(false)
  })

  it.each(['/kagent/agents', '/kagent/models', '/kagent/remotemcpservers/default/server'])('shows the upgrade notice for a legacy cluster at %s', (path) => {
    const html = renderToStaticMarkup(<MemoryRouter initialEntries={[`${path}?namespaces=team-a`]}>{view}</MemoryRouter>)
    expect(html).toContain('Upgrade kagent to 1.x')
    expect(html).not.toContain('Open Agents')
    expect(state.workspaceEnabled).toBe(false)
    expect(state.runtimeEnabled).toBe(false)
  })

  it('keeps the modern workspace when both groups are installed', () => {
    state.resources.push(agentAPI('api.kagent.dev'))
    const html = renderToStaticMarkup(<MemoryRouter initialEntries={['/kagent']}>{view}</MemoryRouter>)
    expect(html).toContain('Modern workspace')
    expect(html).not.toContain('older kagent.dev API')
    expect(state.workspaceEnabled).toBe(true)
    expect(state.runtimeEnabled).toBe(true)
  })
})
