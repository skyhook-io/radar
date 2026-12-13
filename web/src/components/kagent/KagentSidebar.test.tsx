import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ResourcesSidebar, type SidebarCategoryWorkspace } from '@skyhook-io/k8s-ui'
import type { AgentSandboxWorkspaceResponse } from '../../api/agentSandbox'
import type { APIResource } from '../../types'
import { AGENTS_SIDEBAR_CATEGORY, useMergedSidebarWorkspaces } from '../workspace/sidebar'
import { useAgentSandboxSidebarWorkspace } from '../agentsandbox/useAgentSandboxSidebarWorkspace'
import { blockedWorkspace } from './workspace.fixtures'
import { liveWorkspace } from '../agentsandbox/workspace.fixtures'
import { useKagentSidebarWorkspace } from './useKagentSidebarWorkspace'

const state = vi.hoisted(() => ({ sandbox: undefined as AgentSandboxWorkspaceResponse | undefined, support: 'supported', checking: false, workspaceEnabled: false }))

vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useRadarFeature: () => ({ support: state.support }),
  useCapabilities: () => ({ isPending: state.checking }),
}))
vi.mock('../../api/agentSandbox', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/agentSandbox')>()),
  useAgentSandboxWorkspace: () => ({ data: state.sandbox }),
}))
vi.mock('../../api/kagent', () => ({ useKagentWorkspace: (_namespaces: string[], enabled: boolean) => {
  state.workspaceEnabled = enabled
  return { data: blockedWorkspace() }
} }))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { context: 'kind-demo' } }) }))

const crd = (group: string, kind: string, name: string): APIResource =>
  ({ group, version: 'v1alpha3', kind, name, namespaced: true, isCrd: true, verbs: ['list'] })
const KAGENT_KINDS = [
  crd('api.kagent.dev', 'Agent', 'agents'),
  crd('api.kagent.dev', 'ModelConfig', 'modelconfigs'),
  crd('api.kagent.dev', 'Harness', 'harnesses'),
]
const SANDBOX_KINDS = [
  crd('agents.x-k8s.io', 'Sandbox', 'sandboxes'),
  crd('extensions.agents.x-k8s.io', 'SandboxClaim', 'sandboxclaims'),
  crd('extensions.agents.x-k8s.io', 'SandboxWarmPool', 'sandboxwarmpools'),
  crd('extensions.agents.x-k8s.io', 'SandboxTemplate', 'sandboxtemplates'),
]
const LEGACY_KINDS = [
  crd('kagent.dev', 'Agent', 'agents'),
  crd('kagent.dev', 'ModelConfig', 'modelconfigs'),
  crd('kagent.dev', 'RemoteMCPServer', 'remotemcpservers'),
]

beforeEach(() => {
  state.sandbox = undefined
  state.support = 'supported'
  state.checking = false
  state.workspaceEnabled = false
})

function render(apiResources: APIResource[], path = '/kagent') {
  let workspaces: Record<string, SidebarCategoryWorkspace> | undefined
  function Host() {
    const sandbox = useAgentSandboxSidebarWorkspace({ apiResources, namespaces: [] })
    const kagent = useKagentSidebarWorkspace({ apiResources })
    workspaces = useMergedSidebarWorkspaces(undefined, undefined, undefined, sandbox, kagent)
    return (
      <ResourcesSidebar selectedKind={null} onSelectedKindChange={() => {}} apiResources={apiResources} categoryWorkspaces={workspaces} />
    )
  }
  const html = renderToStaticMarkup(
    <MemoryRouter initialEntries={[path]}>
      <Host />
    </MemoryRouter>,
  ).replace(/<!-- -->/g, '')
  return { html, agents: workspaces?.[AGENTS_SIDEBAR_CATEGORY] }
}

describe('kagent in the sidebar', () => {
  it('waits for capability detection, then exposes the same destinations on Overview and Agent pages', () => {
    state.checking = true
    state.support = 'unknown'
    expect(render(KAGENT_KINDS).agents).toBeUndefined()
    state.support = 'supported'
    expect(render(KAGENT_KINDS).agents).toBeDefined()
    state.checking = false
    for (const path of ['/kagent', '/kagent/agents/agents/helper'])
      expect(render(KAGENT_KINDS, path).agents?.destinations.map(d => d.label)).toEqual(['Overview', 'Agents', 'MCP servers', 'Models'])
  })
  it('adds an Agents destination for kagent’s Agent list to the Agents row', () => {
    const { html, agents } = render(KAGENT_KINDS)
    expect(agents?.tools).toBe('kagent')
    expect(agents?.destinations.map((d) => d.label)).toEqual(['Overview', 'Agents', 'MCP servers', 'Models'])
    expect(agents?.destinations[1]).toMatchObject({ id: 'kagent-agents', kind: { name: 'agents', group: 'api.kagent.dev' } })
    expect(agents?.count).toBe(2)
    expect(html).toMatch(/Other kinds \(1\)/)
  })

  it('shares the row with Agent Sandbox under a heading of its own', () => {
    state.sandbox = liveWorkspace()
    const { html, agents } = render([...SANDBOX_KINDS, ...KAGENT_KINDS])
    expect(html).toMatch(/>Agents<\/span><span[^>]*>Agent Sandbox · kagent</)
    expect(agents?.destinations.map((d) => `${d.section}/${d.label}`)).toEqual([
      'Sandbox/Overview',
      'Sandbox/Sandboxes',
      'Sandbox/Claims',
      'Sandbox/Warm pools',
      'kagent/Overview',
      'kagent/Agents',
      'kagent/MCP servers',
      'kagent/Models',
    ])
    expect(agents?.count).toBe(9)
  })

  it('keeps the existing destination when the workspace is unsupported', () => {
    state.support = 'unsupported'
    const { agents } = render(KAGENT_KINDS)
    expect(agents?.destinations.map((d) => d.label)).toEqual(['Agents'])
    expect(agents?.count).toBeUndefined()
    state.support = 'supported'
  })

  it('does not highlight kagent on Substrate’s filtered Actors page', () => {
    const { agents } = render(KAGENT_KINDS, '/substrate/actors?kagent=sessions')
    expect(agents?.destinations.filter(d => d.active)).toEqual([])
  })

  it('only offers an upgrade notice without querying or counting the modern workspace', () => {
    const { agents, html } = render(LEGACY_KINDS)
    expect(agents?.destinations.map(d => d.label)).toEqual(['Upgrade required'])
    expect(agents?.destinations[0].kind).toBeUndefined()
    expect(agents?.countEnabled).toBe(false)
    expect(agents?.count).toBeUndefined()
    expect(state.workspaceEnabled).toBe(false)
    expect(html).toContain('Agents</span><span')
    expect(html).toContain('kagent')
    expect(html).toContain('Other kinds (3)')
  })

  it.each(['unknown', 'unsupported'])('keeps legacy navigation when workspace support is %s', (support) => {
    state.support = support
    state.checking = true
    const { agents } = render(LEGACY_KINDS)
    expect(agents?.destinations.map(d => d.label)).toEqual(['Upgrade required'])
    expect(state.workspaceEnabled).toBe(false)
  })

  it.each(['/kagent', '/kagent/models', '/kagent/agents/default/helper'])('highlights the notice for legacy clusters at %s', (path) => {
    const { agents } = render([LEGACY_KINDS[0]], path)
    expect(agents?.destinations.filter(d => d.active).map(d => d.label)).toEqual(['Upgrade required'])
  })

  it('does not claim generic legacy resource lists as workspace destinations', () => {
    const { agents } = render(LEGACY_KINDS, '/resources/agents?apiGroup=kagent.dev')
    expect(agents?.destinations.some(d => d.active || d.kind)).toBe(false)
  })

  it('prefers the modern workspace when both Agent APIs are served', () => {
    const { agents } = render([...LEGACY_KINDS, ...KAGENT_KINDS])
    expect(agents?.destinations[1].kind?.group).toBe('api.kagent.dev')
    expect(agents?.count).toBe(2)
    expect(state.workspaceEnabled).toBe(true)
  })

  it.each([0, 7])('preserves Agent Sandbox\'s exact total of %s beside legacy navigation', (count) => {
    state.sandbox = liveWorkspace()
    state.sandbox.sidebar.total = { count, lowerBound: false }
    const { agents } = render([...SANDBOX_KINDS, ...LEGACY_KINDS])
    expect(agents).toMatchObject({ count, countLowerBound: false })
    expect(agents?.countTitle).toContain(`Sandbox: ${count}`)
    expect(agents?.countTitle).not.toContain('kagent: unknown')
    expect(agents?.destinations.some(d => d.section === 'kagent')).toBe(true)
  })

  it('is absent when neither Agent API is served', () => {
    expect(render([]).agents).toBeUndefined()
    expect(render([crd('other.example', 'Agent', 'agents')]).agents).toBeUndefined()
  })
})
