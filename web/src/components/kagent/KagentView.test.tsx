// @vitest-environment jsdom
import { act, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter, useLocation } from 'react-router-dom'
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
    expect(html).toContain('kagent workspace requires kagent 1.x')
    expect(html).toContain('older kagent.dev API')
    expect(html).toContain('Open Agents')
    expect(html).not.toContain('Modern workspace')
    expect(state.workspaceEnabled).toBe(false)
    expect(state.runtimeEnabled).toBe(false)
  })

  it('opens the legacy Agent list and preserves the selected namespaces', () => {
    function Location() {
      const location = useLocation()
      return <output>{location.pathname}{location.search}</output>
    }
    const host = document.createElement('div')
    const root = createRoot(host)
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
    try {
      act(() => root.render(<MemoryRouter initialEntries={['/kagent?namespaces=team-a&ai-run=investigation-1']}>{view}<Location /></MemoryRouter>))
      const button = host.querySelector('button')
      expect(button?.textContent).toBe('Open Agents')
      act(() => button?.click())
      const destination = new URL(host.querySelector('output')?.textContent ?? '', 'http://radar.invalid')
      expect(destination.pathname).toBe('/resources/agents')
      expect(destination.searchParams.get('apiGroup')).toBe('kagent.dev')
      expect(destination.searchParams.get('namespaces')).toBe('team-a')
      expect(destination.searchParams.get('ai-run')).toBe('investigation-1')
    } finally {
      act(() => root.unmount())
      vi.unstubAllGlobals()
    }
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
