// @vitest-environment jsdom
import { act, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { KagentMCPServer, KagentWorkspace } from '../../api/kagent'
import { ApiError } from '../../api/client'
import type { SubstrateAPITier, SubstratePoolRow } from '../../api/substrateWorkspace'
import { toneFillClass } from '@skyhook-io/k8s-ui'
import { KagentGate, CoverageNotice, SessionValue, type KagentRuntime } from './shared'
import { KagentAttention, KagentOverview } from './KagentOverview'
import { KagentAgentsTable, KagentMCPServers, KagentModels } from './KagentLists'
import { KagentAgentOverview, KagentDependencyOverview } from './KagentPages'
import { agent, blockedWorkspace, ref, workspace } from './workspace.fixtures'

const state = vi.hoisted(() => ({
  data: undefined as KagentWorkspace | undefined,
  loading: false,
  workspaceError: null as unknown,
  resourceError: null as unknown,
  resourceData: undefined as any,
  resourceEnabled: [] as boolean[],
  wide: true,
  sessionSupport: 'supported',
  substrateSupport: 'supported',
  substrateTier: undefined as SubstrateAPITier | undefined,
  pools: [] as SubstratePoolRow[],
  poolError: null as unknown,
  poolRequests: [] as unknown[],
}))
vi.mock('../../api/kagent', async (original) => ({
  ...(await original<typeof import('../../api/kagent')>()),
  useKagentWorkspace: () => ({
    data: state.data,
    isLoading: state.loading,
    error: state.workspaceError,
    dataUpdatedAt: 1,
  }),
}))
vi.mock('../../api/substrateWorkspace', async (original) => ({
  ...(await original<typeof import('../../api/substrateWorkspace')>()),
  useSubstrateWorkspace: () => ({ data: state.substrateTier && { apiTier: state.substrateTier, pools: state.pools } }),
  useSubstratePool: (pool: unknown) => {
    if (pool) state.poolRequests.push(pool)
    return { isLoading: false, error: pool ? state.poolError : null }
  },
}))
vi.mock('../../api/client', async (original) => ({
  ...(await original<typeof import('../../api/client')>()),
  useResource: (_kind: string, _namespace: string, _name: string, _group: string, options: { enabled: boolean }) => {
    state.resourceEnabled.push(options.enabled)
    return { data: state.resourceData, error: state.resourceError, isLoading: false }
  },
  useRadarFeature: (feature: string) => ({ support: feature === 'kagentWorkspace' ? state.sessionSupport : feature === 'substrateWorkspace' ? state.substrateSupport : 'supported' }),
}))
vi.mock('../../context/ConnectionContext', () => ({
  useConnection: () => ({ connection: { context: 'test' } }),
}))
vi.mock('../../hooks/useMediaQuery', () => ({
  useMediaQuery: () => state.wide,
}))
vi.mock('./KagentAgentRenderer', () => ({
  KagentAgentRenderer: () => <p>Individual dependency reads</p>,
}))
vi.mock('./shared', async (original) => ({
  ...(await original<typeof import('./shared')>()),
  useKagentRuntime: () => runtime(),
}))
function runtime(): KagentRuntime {
  return {
    rows: [],
    unavailable: 'Substrate is not connected',
    tier: { state: 'notConfigured' },
    completePage: false,
    lowerBound: true,
    query: { error: null, isRefetchError: false, dataUpdatedAt: 1 },
  } as unknown as KagentRuntime
}
const html = (node: ReactNode) => renderToStaticMarkup(<MemoryRouter>{node}</MemoryRouter>).replace(/<!-- -->/g, '')
const open = vi.fn()

function enterSearch(input: HTMLInputElement, value: string) {
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set?.call(input, value)
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
}

function server(name: string, toolsOffered: string[] = []): KagentMCPServer {
  return {
    ref: ref('RemoteMCPServer', name),
    reading: { state: 'ready', tone: 'healthy', text: 'Ready', summary: 'Tools discovered' },
    failing: false,
    toolsOffered,
    toolsOfferedKnown: true,
    usedBy: { consumers: 'none', agents: [], count: 0, lowerBound: false },
  }
}

beforeEach(() => {
  state.data = undefined
  state.loading = false
  state.workspaceError = null
  state.resourceError = null
  state.resourceData = undefined
  state.resourceEnabled = []
  state.wide = true
  state.sessionSupport = 'supported'
  state.substrateSupport = 'supported'
  state.substrateTier = undefined
  state.pools = []
  state.poolError = null
  state.poolRequests = []
})

describe('workspace loading, empty and version states', () => {
  it('waits for capabilities and data without flashing the generic list', () => {
    for (const support of ['unknown', 'supported'])
      expect(
        html(
          <KagentGate support={support} loading installed>
            {'table'}
          </KagentGate>,
        ),
      ).toContain('Reading kagent configuration')
  })
  it.each(['kind_sync_pending', 'cluster_connecting'])('keeps the workspace and detail views loading during %s', (code) => {
    const error = new ApiError('Kubernetes API discovery is still running', 503, { error_code: code })
    const out = html(<KagentGate support="supported" loading={false} error={error}>table</KagentGate>)
    expect(out).toContain('Reading kagent configuration')
    expect(out).not.toContain('Could not read kagent')
    state.workspaceError = error
    expect(html(<KagentAgentOverview resource={{ metadata: agent().ref }} onOpen={open} />)).toContain('Reading Agent configuration')
    const model = { kind: 'ModelConfig', metadata: ref('ModelConfig', 'shared') }
    expect(html(<KagentDependencyOverview resource={model} onOpen={open} />)).toContain('Reading dependency configuration')
  })
  it('keeps old Radar on its existing views', () => {
    const out = html(
      <KagentGate support="unsupported" loading={false}>
        {'new table'}
      </KagentGate>,
    )
    expect(out).toContain('existing Agents list and drawer')
    expect(out).not.toContain('new table')
  })
  it('distinguishes not installed, read failure and a complete empty inventory', () => {
    expect(
      html(
        <KagentGate support="supported" loading={false} installed={false}>
          unused
        </KagentGate>,
      ),
    ).toContain('kagent is not installed')
    expect(
      html(
        <KagentGate support="supported" loading={false} error={new Error('unavailable')}>
          unused
        </KagentGate>,
      ),
    ).toContain('Could not read kagent')
    expect(html(<KagentAgentsTable data={workspace()} runtime={runtime()} onOpen={open} />)).toContain('No Agents in this scope')
  })
})
describe('Overview evidence and folding', () => {
  it.each(['unknown', 'unsupported'])('does not link to the Sessions filter when its capability is %s', (support) => {
    state.sessionSupport = support
    const out = html(<KagentOverview data={workspace()} runtime={runtime()} onOpen={open} />)
    expect(out).not.toContain('href="/substrate/')
    expect(out).toContain('Unknown')
    expect(out).toContain('Substrate is not connected')
  })
  it.each([false, true])('links session counts to Substrate with namespace and crash filters (partial=%s)', (partial) => {
    const r = runtime()
    r.completePage = true
    r.lowerBound = partial
    r.rows = [{ agent: { namespace: 'team-a', name: 'helper' }, sessions: { total: 26 }, crashed: 2, complete: !partial }] as KagentRuntime['rows']
    const out = html(<KagentOverview data={workspace()} runtime={r} namespaces={['team-a', 'team-b']} onOpen={open} />)
    expect(out).toContain(`${partial ? '≥' : ''}26</span><span class="text-theme-text-secondary">Attributed sessions →</span></a>`)
    expect(out).toContain(`${partial ? '≥' : ''}2 crashed →</a>`)
    expect(out).toContain('href="/substrate/actors?kagent=agentSession&amp;atespaces=team-a%2Cteam-b&amp;namespaces=team-a%2Cteam-b"')
    expect(out).toContain('href="/substrate/actors?kagent=agentSession&amp;atespaces=team-a%2Cteam-b&amp;state=crashed&amp;namespaces=team-a%2Cteam-b"')
    expect(out).toContain('href="/substrate/actors?kagent=sessions&amp;atespaces=team-a%2Cteam-b&amp;namespaces=team-a%2Cteam-b"')
  })
  it('qualifies failed, processing and per-role consumer counts over a partial read', () => {
    const w = blockedWorkspace()
    w.counts.agents.lowerBound = true
    w.coverage.agents.state = 'partial'
    w.counts.agentsByLatestChange = { failed: 2, preparing: 3 }
    w.models[0].usedBy.lowerBound = true
    w.models[0].usedBy.byRole = { model: 1, summarizer: 1 }
    const overview = html(<KagentOverview data={w} runtime={runtime()} onOpen={open} />)
    expect(overview).toContain('≥2 failed')
    expect(overview).toContain('≥3 processing')
    expect(html(<KagentModels data={w} onOpen={open} />)).toContain('Agent model: ≥1')
  })
  it('accounts for every remaining Agent state in the headline', () => {
    const w = workspace()
    w.counts.agentsByLatestChange = { notProcessed: 1, notReported: 2, notReady: 3, deleting: 4, unknown: 5 }
    const out = html(<KagentOverview data={w} runtime={runtime()} onOpen={open} />)
    for (const text of ['1 not yet processed', '2 not reported', '3 not ready', '4 deleting', '5 unknown']) expect(out).toContain(text)
  })
  it('does not count stale credential conditions as current findings', () => {
    const w = blockedWorkspace()
    w.findings = []
    w.groups = []
    w.models[0].reading.state = 'stale'
    const out = html(<KagentOverview data={w} runtime={runtime()} onOpen={open} />)
    expect(out).toContain('0</span> of 1</span><span class="text-theme-text-secondary">Models with credential problems</span></a>')
  })
  it('shows inventory totals alongside counts and omits partial denominators', () => {
    const w = blockedWorkspace()
    w.counts.agents.n = 4
    w.counts.agentsByLatestChange = { prepared: 3, blocked: 1 }
    w.counts.mcpServers.n = 5
    w.counts.mcpServersFailing.n = 3
    w.counts.models.n = 5
    const card = (label: string) => {
      const d = new DOMParser().parseFromString(html(<KagentOverview data={w} runtime={runtime()} onOpen={open} />), 'text/html')
      return [...d.querySelectorAll('[aria-label="kagent status"] > a')].find((link) => link.textContent?.includes(label))
    }
    expect(card('Agents')?.textContent).toBe('4Agents3 prepared1 blocked')
    expect(card('Failing MCP servers')?.textContent).toBe('3 of 5Failing MCP servers')
    expect(card('Models with credential problems')?.textContent).toBe('1 of 5Models with credential problems')
    w.coverage.mcpServers.state = 'partial'
    w.counts.mcpServers.lowerBound = true
    w.counts.mcpServersFailing.lowerBound = true
    w.coverage.models.state = 'partial'
    w.counts.models.lowerBound = true
    for (const label of ['Failing MCP servers', 'Models with credential problems']) {
      expect(card(label)?.textContent).not.toContain(' of ')
      expect(card(label)?.querySelector('[aria-label="Lower bound"]')).not.toBeNull()
    }
  })
  it('keeps a matched Agent beneath the model and presents impact and next step', () => {
    const out = html(<KagentOverview data={blockedWorkspace()} runtime={runtime()} onOpen={open} />)
    expect(out).toContain('first reported cause')
    expect(out).toContain('blocked-edit')
    expect(out).toContain('Create Secret models/missing')
    expect(out).toContain('2 configuration findings in 1 group')
    expect(out).not.toContain('Detected by Radar')
    expect(out.indexOf('Affects ')).toBeLessThan(out.indexOf('Next step:'))
    expect(out.indexOf('Next step:')).toBeLessThan(out.indexOf('kagent&#x27;s message'))
    expect(out).not.toContain('healthy conversations')
  })
  it('shows the sharing finding only on Agents with a refused reference', () => {
    const w = blockedWorkspace()
    const refused = w.agents[0]
    const permitted = agent('permitted')
    const model = w.models[0].ref
    const r = refused.references[0]
    r.state = 'notPermitted'
    permitted.references = [{ ...r, from: permitted.ref, state: 'present' }]
    w.agents.push(permitted)
    w.findings = [{
      id: 'sharing', subject: model, reason: 'KagentDependencyNotPermitted', severity: 'warning',
      message: 'Sharing policy refuses the reference', action: 'Allow the namespace.',
    }]
    w.groups = [{ id: 'sharing', findings: ['sharing'], severity: 'warning' }]
    expect(html(<KagentAttention data={w} agent={refused.ref} onOpen={open} />)).toContain('Sharing policy refuses the reference')
    expect(html(<KagentAttention data={w} agent={permitted.ref} onOpen={open} />)).toBe('')
  })
  it("shows the first kagent message inline and folds the remaining unique lines", () => {
    const w = blockedWorkspace()
    const other = agent('other')
    const third = agent('third')
    w.agents[0].reading.message = 'Repeated compiler detail'
    w.models[0].reading.message = 'Repeated compiler detail'
    other.reading.message = 'Distinct compiler detail'
    third.reading.message = 'Distinct compiler detail'
    w.agents.push(other, third)
    for (const a of [other, third]) {
      w.findings.push({ ...w.findings[0], id: a.ref.name, subject: a.ref })
      w.groups[0].folded!.push({ finding: a.ref.name, under: 'model' })
    }
    const out = html(<KagentAttention data={w} onOpen={open} />)
    expect(out).toMatch(/<p[^>]*>Repeated compiler detail<\/p>/)
    expect(out).toMatch(/whitespace-pre-line[^>]*>Repeated compiler detail\nDistinct compiler detail<\/div>/)
    expect(out.match(/Distinct compiler detail/g)).toHaveLength(1)
    expect(out.indexOf('Repeated compiler detail')).toBeLessThan(out.indexOf('Affects '))
  })
  it("shows a short, single-line redacted kagent message without a disclosure", () => {
    const w = blockedWorkspace()
    w.groups[0].folded = []
    w.models[0].reading.message = 'lookup tools.invalid: no such host ([REDACTED])'
    const out = html(<KagentAttention data={w} onOpen={open} />)
    expect(out).toMatch(/<p[^>]*>lookup tools\.invalid: no such host \(\[REDACTED\]\)<\/p>/)
    expect(out).not.toContain('aria-expanded')
  })
  it('shows the DNS cause in a long MCP discovery preview and keeps the full chain in the disclosure', () => {
    const w = workspace()
    const mcp = server('spike-unreachable-mcp')
    const message = 'Failed to connect to MCP server: failed to connect MCP client: calling "initialize": sending "initialize": rejected by transport: Post "http://no-such-mcp.radar-kagent-spike.svc.cluster.local:9999/mcp": dial tcp: lookup no-such-mcp.radar-kagent-spike.svc.cluster.local on 172.20.0.10:53: no such host'
    mcp.reading = { ...mcp.reading, state: 'failed', message }
    w.mcpServers = [mcp]
    w.findings = [{ id: 'mcp', subject: mcp.ref, reason: 'KagentToolDiscoveryFailed', severity: 'warning', message, action: 'Check the server URL.' }]
    w.groups = [{ id: 'mcp', severity: 'warning', findings: ['mcp'] }]
    const doc = new DOMParser().parseFromString(html(<KagentAttention data={w} agent={mcp.ref} onOpen={open} />), 'text/html')
    expect(doc.querySelector('p.break-words')?.textContent).toBe('Failed to connect to MCP server: failed to connect MCP client … lookup no-such-mcp.radar-kagent-spike.svc.cluster.local on 172.20.0.10:53: no such host')
    expect(doc.querySelector('.whitespace-pre-line')?.textContent).toBe(message)
  })
  it('qualifies an empty partial answer and names missing list permission', () => {
    const w = workspace()
    w.counts.findings.lowerBound = true
    w.coverage.models = { state: 'denied', deniedNamespaces: ['models'] }
    const out = html(
      <>
        <CoverageNotice coverage={w.coverage} />
        <KagentOverview data={w} runtime={runtime()} onOpen={open} />
      </>,
    )
    expect(out).toContain('Nothing in what Radar can read needs attention')
    expect(out).toContain('list modelconfigs (api.kagent.dev)')
    expect(out).toContain('in namespace models')
  })
  it('shows all-good evidence and unavailable runtime without fabricating session zeroes', () => {
    const w = workspace()
    w.agents = [agent()]
    w.counts.agents.n = 1
    w.counts.agentsByLatestChange = { prepared: 1 }
    const out = html(<KagentOverview data={w} runtime={runtime()} onOpen={open} />)
    expect(out).toContain('Nothing needs attention')
    expect(out).toContain('1</span><span class="text-theme-text-secondary">Agents</span>')
    expect(out).toContain('1 prepared')
    expect(out).toContain('Substrate is not connected')
    expect(out).not.toContain('0 sessions')
  })
})
describe.each([true, false])('inventory tables, wide=%s', (wide) => {
  it('separates blocked edits from the previous new-sessions revision', () => {
    state.wide = wide
    const out = html(<KagentAgentsTable data={blockedWorkspace()} runtime={runtime()} onOpen={open} />)
    expect(out).toContain('Blocked')
    expect(out).toContain('abcdef012345')
    expect(out).toContain('API key Secret missing')
  })
  it('never turns failed discovery into zero offered tools', () => {
    state.wide = wide
    const w = workspace()
    w.mcpServers = [
      {
        ref: ref('RemoteMCPServer', 'mcp'),
        reading: {
          state: 'failed',
          tone: 'alert',
          text: 'Discovery failed',
          summary: 'Cannot discover tools',
        },
        failing: true,
        toolsOffered: [],
        toolsOfferedKnown: false,
        usedBy: {
          count: 0,
          lowerBound: true,
          consumers: 'noneSeen',
          agents: [],
        },
      },
    ]
    const out = html(<KagentMCPServers data={w} onOpen={open} />)
    expect(out).toContain('Discovery failed')
    expect(out).toContain('Unknown')
    expect(out).toContain('No Agent consumers seen')
  })
  it('shows Secret coordinates and missing keys, never credential values', () => {
    state.wide = wide
    const out = html(<KagentModels data={blockedWorkspace()} onOpen={open} />)
    expect(out).toContain('models/missing')
    expect(out).toContain('OPENAI_API_KEY')
    expect(out).not.toContain('Agent model: 1')
    expect(out).toContain('kagent 1.0.1 does not report')
  })
})
describe('object pages', () => {
  it.each(['unknown', 'unsupported'])('does not link a declared pool to an unavailable Substrate workspace (%s)', (support) => {
    state.substrateSupport = support
    state.data = workspace()
    const a = agent()
    a.references = [{ from: a.ref, target: { ...ref('WorkerPool', 'pool'), group: 'ate.dev' }, role: 'workerPool', field: 'workerPool', state: 'declared' }]
    state.data.agents = [a]
    const out = html(<KagentAgentOverview resource={{ metadata: a.ref }} onOpen={open} />)
    expect(out).not.toContain('href="/substrate/')
    expect(out).toContain('WorkerPool agents/pool')
  })
  it.each(['outside_namespace_pin', 'forbidden', 'notFound'])('does not reuse a withheld Harness image in About (%s)', (failure) => {
    state.data = workspace()
    const a = agent()
    a.references = [{ from: a.ref, target: ref('Harness', 'harness'), role: 'harness', field: 'spec.harnessRef', state: 'unread', unread: failure === 'outside_namespace_pin' ? failure : 'denied' }]
    state.data.agents = [a]
    state.resourceData = { apiVersion: 'api.kagent.dev/v1alpha3', kind: 'Harness', spec: { workload: { image: 'WITHHELD_IMAGE' } } }
    state.resourceError = failure === 'outside_namespace_pin' ? null : new ApiError(failure, failure === 'forbidden' ? 403 : 404)
    const out = html(<KagentAgentOverview resource={{ metadata: a.ref }} onOpen={open} />)
    expect(out).not.toContain('WITHHELD_IMAGE')
  })
  it.each(['notReported', 'discoveryOff', 'stale'])('keeps missing-tool counts unknown when discovery is %s', (discovery) => {
    state.data = workspace()
    const a = agent()
    const target = ref('RemoteMCPServer', 'tools')
    a.references = [{ from: a.ref, target, role: 'mcpServer', field: 'tools', state: 'present' }]
    a.mcpServers.declared = 1
    state.data.agents = [a]
    state.data.mcpServers = [{ ref: target, reading: { state: discovery, text: 'Not reported', summary: 'Not reported', tone: 'unknown' }, toolsOfferedKnown: false, toolsOffered: [], failing: false, usedBy: { count: 1, lowerBound: false, consumers: 'seen', agents: [] } }]
    const out = html(<KagentAgentOverview resource={{ metadata: a.ref }} onOpen={open} />)
    expect(out).toContain('Missing tools unknown')
    expect(out).not.toContain('0 missing tools')
  })
  it('qualifies discovery failure totals when the reference chain is incomplete', () => {
    state.data = workspace()
    const a = agent()
    a.incomplete = true
    a.mcpServers = { declared: 1, failing: 1, absent: 0, unread: 0, notPermitted: 0 }
    state.data.agents = [a]
    const out = html(<KagentAgentOverview resource={{ metadata: a.ref }} onOpen={open} />)
    expect(out).toContain('≥1 failing')
  })
  it('keeps cross-namespace reference coordinates visible in the configuration chain', () => {
    state.data = workspace()
    const a = agent()
    a.references = [{ from: ref('AgentTemplate', 'template', 'template-ns'), target: ref('RemoteMCPServer', 'tools', 'tools-ns'), role: 'mcpServer', field: 'tools', state: 'unread', unread: 'denied' }]
    state.data.agents = [a]
    const out = html(<KagentAgentOverview resource={{ metadata: a.ref }} onOpen={open} />)
    expect(out).toContain('tools-ns/tools')
    expect(out).toContain('via template template · template-ns')
  })
  it('waits for the dependency workspace before showing a get-only fallback', () => {
    state.loading = true
    const out = html(<KagentDependencyOverview resource={{ kind: 'ModelConfig', metadata: ref('ModelConfig', 'model') }} onOpen={open} />)
    expect(out).toContain('Reading dependency configuration')
    expect(out).not.toContain('Used by: unknown')
    expect(out).not.toContain('No API key Secret declared')
  })
  it('keeps dependencies outside the namespace pin unread, including after a cached 404', () => {
    state.data = blockedWorkspace()
    const a = state.data.agents[0]
    a.references[0].state = 'unread'
    a.references[0].unread = 'outside_namespace_pin'
    a.references[0].reading = undefined
    state.data.models = []
    state.resourceError = new ApiError('outside namespace scope', 404)
    state.resourceData = { apiVersion: 'api.kagent.dev/v1alpha3', kind: 'ModelConfig', spec: { provider: 'OUTSIDE_PROVIDER', apiKeySecret: 'OUTSIDE_SECRET' } }
    const out = html(<KagentAgentOverview resource={{ metadata: a.ref }} onOpen={open} />)
    expect(out).toContain('Not read: outside_namespace_pin')
    expect(out).not.toContain('Absent')
    expect(out).not.toContain('OUTSIDE_PROVIDER')
    expect(out).not.toContain('OUTSIDE_SECRET')
    expect(state.resourceEnabled.length).toBeGreaterThan(0)
    expect(state.resourceEnabled.every(enabled => !enabled)).toBe(true)
  })
  it('redacts credentials in direct Harness and MCP reads as well as the get-only MCP page', () => {
    state.data = workspace()
    const a = agent()
    a.references = [{ from: a.ref, target: ref('Harness', 'harness'), role: 'harness', field: 'spec.harnessRef', state: 'present' }]
    state.data.agents = [a]
    state.resourceData = { apiVersion: 'api.kagent.dev/v1alpha3', kind: 'Harness', spec: { workload: { image: 'https://user:IMAGE_PASSWORD@registry.invalid/image?token=IMAGE_TOKEN' } } }
    const harness = html(<KagentAgentOverview resource={{ metadata: a.ref }} onOpen={open} />)
    expect(harness).toContain('[REDACTED]')
    expect(harness).not.toContain('IMAGE_PASSWORD')
    expect(harness).not.toContain('IMAGE_TOKEN')
    const server = { apiVersion: 'api.kagent.dev/v1alpha3', kind: 'RemoteMCPServer', metadata: ref('RemoteMCPServer', 'tools'), status: { conditions: [{ type: 'Accepted', status: 'True' }], discoveredTools: [{ name: 'https://user:TOOL_PASSWORD@tools.invalid?token=TOOL_TOKEN' }] } }
    a.references = [{ from: a.ref, target: server.metadata, role: 'mcpServer', field: 'tools', state: 'unread', unread: 'denied' }]
    state.resourceData = server
    const chain = html(<KagentAgentOverview resource={{ metadata: a.ref }} onOpen={open} />)
    state.data = undefined
    const page = html(<KagentDependencyOverview resource={server} onOpen={open} />)
    for (const out of [chain, page]) {
      expect(out).toContain('[REDACTED]')
      expect(out).not.toContain('TOOL_PASSWORD')
      expect(out).not.toContain('TOOL_TOKEN')
    }
    expect(server.status.discoveredTools[0].name).toContain('TOOL_PASSWORD')
  })
  it('shows the Agent loading state before composing a chain', () => {
    state.loading = true
    const out = html(<KagentAgentOverview resource={{ metadata: { namespace: 'agents', name: 'helper' } }} onOpen={open} />)
    expect(out).toContain('Reading Agent configuration')
    expect(out).not.toContain('No revision prepared')
  })
  it.each(['preparing', 'notProcessed'])('qualifies the configuration while the latest change is %s', (latest) => {
    state.data = blockedWorkspace()
    state.data.agents[0].latestChange.state = latest
    state.data.agents[0].reading.state = latest === 'notProcessed' ? 'stale' : 'preparing'
    const out = html(<KagentAgentOverview resource={{ metadata: { namespace: 'agents', name: 'blocked-edit' } }} onOpen={open} />)
    expect(out).toContain(
      latest === 'notProcessed'
        ? 'Configuration of the latest change (not yet processed)'
        : 'Configuration of the latest change (processing)',
    )
    expect(out).toContain('New sessions still run revision abcdef012345')
  })
  it('folds offered tools while keeping asked-for and missing tools visible', () => {
    state.data = workspace()
    const a = agent()
    const target = ref('RemoteMCPServer', 'tools')
    a.references = [
      {
        from: a.ref,
        target,
        role: 'mcpServer',
        field: 'template.inline.tools',
        state: 'present',
        tools: ['missing-tool'],
      },
    ]
    state.data.agents = [a]
    state.data.mcpServers = [
      {
        ref: target,
        reading: {
          state: 'ready',
          tone: 'healthy',
          text: 'Accepted',
          summary: 'Tools discovered',
        },
        failing: false,
        toolsOfferedKnown: true,
        toolsOffered: ['get-pods', 'get-events'],
        usedBy: { count: 1, lowerBound: false, consumers: 'seen', agents: [] },
      },
    ]
    const out = html(
      <KagentAgentOverview
        resource={{
          metadata: { namespace: a.ref.namespace, name: a.ref.name },
        }}
        onOpen={open}
      />,
    )
    expect(out.replace(/<[^>]+>/g, '')).toContain('Tools asked: missing-tool (missing)')
    expect(out).toContain('Not offered: missing-tool')
    expect(out).toContain('Tools offered (2)')
    const doc = new DOMParser().parseFromString(out, 'text/html')
    expect([...doc.querySelectorAll('li .truncate')].map((tool) => tool.textContent)).toEqual(['get-pods', 'get-events'])
    expect(out).not.toContain('Filter offered tools')
    expect(out).toContain('aria-expanded="false"')
  })
  it('explains a blocked latest change without reconstructing the prepared configuration', () => {
    state.data = blockedWorkspace()
    const out = html(<KagentAgentOverview resource={{ metadata: { namespace: 'agents', name: 'blocked-edit' } }} onOpen={open} />)
    expect(out).toContain('Configuration of the latest change (blocked)')
    expect(out).toContain('prepared before this change')
    expect(out).toContain('Conversation outcomes</dt>')
    expect(out).toContain('Not visible to Radar')
    expect(out).not.toContain('prepared 2')
  })
  it('reads a list-denied dependency individually and names its missing get grant', () => {
    state.data = blockedWorkspace()
    const a = state.data.agents[0]
    a.references[0].state = 'unread'
    a.references[0].unread = 'denied'
    state.data.models = []
    state.resourceError = new ApiError('forbidden', 403)
    state.resourceData = { apiVersion: 'api.kagent.dev/v1alpha3', kind: 'ModelConfig', spec: { provider: 'WITHHELD_PROVIDER' } }
    const out = html(<KagentAgentOverview resource={{ metadata: { namespace: 'agents', name: a.ref.name } }} onOpen={open} />)
    expect(out).toContain('get modelconfigs (api.kagent.dev)')
    expect(out).toContain('Unread')
    expect(out).not.toContain('WITHHELD_PROVIDER')
  })
  it('keeps individual reads available when the Agent list is denied', () => {
    state.data = workspace()
    expect(html(<KagentAgentOverview resource={{ metadata: { namespace: 'agents', name: 'helper' } }} onOpen={open} />)).toContain(
      'Individual dependency reads',
    )
  })
  it.each([
    [{ actorJwt: { audiences: ['demo'] } }, 'Actor identity'],
    [{ tokenPassthrough: true }, 'Token passthrough'],
    [{}, 'No credential declared'],
    [{ apiKeySecret: 'demo-key', apiKeySecretKey: 'KEY', actorJwt: {} }, 'models/demo-key'],
  ])('uses inventory credential wording for a get-only model: %j', (spec, text) => {
    expect(html(<KagentDependencyOverview resource={{ kind: 'ModelConfig', metadata: { namespace: 'models', name: 'get-only' }, spec }} onOpen={open} />)).toContain(text)
  })
  it('shows model reading, credential reference and consumers', () => {
    state.data = blockedWorkspace()
    const out = html(
      <KagentDependencyOverview
        resource={{
          kind: 'ModelConfig',
          metadata: { namespace: 'models', name: 'broken-model' },
        }}
        onOpen={open}
      />,
    )
    expect(out).toContain('Used by')
    expect(out).toContain('Agent model')
    expect(out).toContain('models/missing')
  })
  it('uses the shared credential Issue title and omits a single finding’s Secret heading', () => {
    const w = blockedWorkspace()
    state.data = w
    w.findings[1].kagentReason = 'APIKeySecretKeyNotFound'
    w.models[0].reading.reason = 'APIKeySecretKeyNotFound'
    w.groups[0].secret = w.models[0].credential.secret
    const out = html(<KagentDependencyOverview resource={{ kind: 'ModelConfig', metadata: w.models[0].ref }} onOpen={open} />)
    expect(out).toContain('API key Secret or key missing')
    expect(out).not.toContain('API key Secret:</')
  })
  it('leaves absent runtime rows unknown after all summary pages arrive', () => {
    const r = runtime()
    r.completePage = true
    expect(html(<SessionValue runtime={r} />)).toContain('No summary for this Agent')
  })
})

it('shows a model sharing refusal ahead of its own healthy reading and names a denied list grant', () => {
  const w = blockedWorkspace()
  w.agents[0].model!.reading = { state: 'ready', tone: 'healthy', text: 'Accepted', summary: 'Accepted' }
  expect(html(<KagentAgentsTable data={w} runtime={runtime()} onOpen={open} />)).toContain('References resolved')
  w.agents[0].model!.state = 'notPermitted'
  const refused = html(<KagentAgentsTable data={w} runtime={runtime()} onOpen={open} />)
  expect(refused).toContain('Not permitted by allowedNamespaces')
  expect(refused).not.toContain('References resolved')
  w.agents[0].model!.state = 'unread'
  w.agents[0].model!.unread = 'denied'
  expect(html(<KagentAgentsTable data={w} runtime={runtime()} onOpen={open} />)).toContain('list modelconfigs (api.kagent.dev)')
})

it('keeps a declared dependency’s banner on an Agent beyond the capped impact links', () => {
  state.data = blockedWorkspace()
  state.data.findings[1].affects!.agents = [
    {
      agent: ref('Agent', 'another-agent'),
      effect: 'usesIt',
      roles: ['model'],
    },
  ]
  state.data.findings[1].affects!.count = 1000
  state.data.groups[0].folded = []
  const out = html(<KagentAgentOverview resource={{ metadata: { namespace: 'agents', name: 'blocked-edit' } }} onOpen={open} />)
  expect(out).toContain('Create Secret models/missing')
})

it('keeps Agents beyond capped impact links in the Problems filter', () => {
  const w = blockedWorkspace()
  w.findings = [w.findings[1]]
  w.findings[0].affects!.agents = [{ agent: ref('Agent', 'another-agent'), effect: 'usesIt', roles: ['model'] }]
  w.findings[0].affects!.count = 1000
  const out = renderToStaticMarkup(<MemoryRouter initialEntries={['/kagent/agents?status=problems']}><KagentAgentsTable data={w} runtime={runtime()} onOpen={open} /></MemoryRouter>)
  expect(out).toContain('blocked-edit')
})

it('offers the generic views after a failed capability check instead of loading forever', () => {
  const out = html(
    <KagentGate support="unknown" checking={false} loading={false}>
      unused
    </KagentGate>,
  )
  expect(out).toContain('Could not check kagent workspace support')
  expect(out).toContain('Open Agents')
})

it('uses prose for an unprepared revision and omits placement', () => {
  state.data = workspace()
  const a = agent()
  a.newSessionsRevision = undefined
  a.references = [
    {
      from: a.ref,
      target: { ...ref('WorkerPool', 'pool'), group: 'ate.dev' },
      role: 'workerPool',
      field: 'substrate.workerPoolRef',
      state: 'declared',
    },
  ]
  state.data.agents = [a]
  const out = html(<KagentAgentOverview resource={{ metadata: a.ref }} onOpen={open} />)
  expect(out).toContain('No revision prepared</span>')
  expect(out).not.toContain('font-mono">No revision prepared')
  expect(out).not.toContain('Placement')
  expect(out).toContain('/substrate/workerpools/agents/pool?ctx=test')
  expect(out).toContain('Substrate&#x27;s pools aren&#x27;t readable with this connection')
})

it('keeps one copy of a dependency finding and labels URL removal only when it changed', () => {
  state.data = blockedWorkspace()
  const model = state.data.models[0]
  model.reading.message = 'Unique controller message'
  const out = html(<KagentDependencyOverview resource={{ kind: model.ref.kind, metadata: model.ref }} onOpen={open} />)
  expect(out.match(/<p[^>]*>Unique controller message<\/p>/g)).toHaveLength(1)
  expect(out.match(/whitespace-pre-line[^>]*>Unique controller message\n/g)).toHaveLength(1)
  expect(out.match(/kagent&#x27;s message/g)).toHaveLength(1)
  state.data = workspace()
  for (const [url, label] of [
    ['https://mcp.example/path', 'URL'],
    ['https://user:pass@mcp.example/path?token=x', 'URL (credentials removed)'],
  ]) {
    const page = html(
      <KagentDependencyOverview
        resource={{
          kind: 'RemoteMCPServer',
          metadata: { namespace: 'agents', name: 'mcp' },
          spec: { url },
        }}
        onOpen={open}
      />,
    )
    expect(page).toContain(label)
    expect(page).not.toContain('URL (redacted)')
    if (label === 'URL') expect(page).not.toContain('credentials removed')
  }
})

it('uses the singular for exactly one session', () => {
  const r = runtime()
  const row = {
    sessions: { total: 1 },
    crashed: 0,
    complete: true,
  } as KagentRuntime['rows'][number]
  expect(html(<SessionValue row={row} runtime={r} />)).toContain('1</span> session')
  expect(html(<SessionValue row={row} runtime={r} />)).not.toContain('sessions')
})

it('links overview problems to filtered lists and filters to the matching findings', () => {
  const w = blockedWorkspace()
  const out = html(<KagentOverview data={w} runtime={runtime()} onOpen={open} />)
  expect(out).toContain('/kagent/mcpservers?status=problems')
  expect(out).toContain('/kagent/models?status=problems')
  w.models.push({ ...w.models[0], ref: ref('ModelConfig', 'healthy-model') })
  const filtered = renderToStaticMarkup(
    <MemoryRouter initialEntries={['/kagent/models?status=problems']}>
      <KagentModels data={w} onOpen={open} />
    </MemoryRouter>,
  )
  expect(filtered).toContain('broken-model')
  expect(filtered).not.toContain('healthy-model')
})

it.each([
  ['Search Agents', 'BROKEN-MODEL', 'blocked-edit', 'other-agent', 1],
  ['Search MCP servers', 'GET-EVENTS', 'matching-server', 'other-server', 0],
  ['Search models', 'MISSING', 'broken-model', 'other-model', 1],
] as const)('%s matches fields and updates both segment counts', (label, query, match, other, problems) => {
  const w = blockedWorkspace()
  w.agents.push(agent('other-agent'))
  w.mcpServers = [server('matching-server', ['get-events']), server('other-server')]
  w.models.push({ ...w.models[0], ref: ref('ModelConfig', 'other-model'), credential: { mode: 'none' } })
  const view = label === 'Search Agents' ? <KagentAgentsTable data={w} runtime={runtime()} onOpen={open} />
    : label === 'Search MCP servers' ? <KagentMCPServers data={w} onOpen={open} />
    : <KagentModels data={w} onOpen={open} />
  const host = document.createElement('div')
  const root = createRoot(host)
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  try {
    act(() => root.render(<MemoryRouter>{view}</MemoryRouter>))
    const tabs = () => [...host.querySelectorAll('[role="tab"]')].map((t) => t.textContent)
    expect(tabs()).toEqual(['All2', `Problems${problems}`])
    expect(host.textContent).toContain(other)
    enterSearch(host.querySelector<HTMLInputElement>(`[aria-label="${label}"]`)!, ` ${query} `)
    expect(tabs()).toEqual(['All1', `Problems${problems}`])
    expect(host.textContent).toContain(match)
    expect(host.textContent).not.toContain(other)
  } finally {
    act(() => root.unmount())
    vi.unstubAllGlobals()
  }
})

it('filters a long tool list inside its disclosure', () => {
  state.data = workspace()
  const longTool = 'argo_verify_argo_rollouts_controller_install'
  const mcp = server('tools', [...Array.from({ length: 20 }, (_, i) => `get-resource-${i}`), longTool])
  state.data.mcpServers = [mcp]
  const host = document.createElement('div')
  const root = createRoot(host)
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  try {
    act(() => root.render(<MemoryRouter><KagentDependencyOverview resource={{ kind: 'RemoteMCPServer', metadata: mcp.ref }} onOpen={open} /></MemoryRouter>))
    const toggle = [...host.querySelectorAll('button')].find((b) => b.textContent?.includes('Tools offered (21)'))!
    expect(toggle.getAttribute('aria-expanded')).toBe('false')
    act(() => toggle.click())
    const panel = host.querySelector(`[id="${toggle.getAttribute('aria-controls')}"]`)!
    expect(panel.querySelectorAll('li')).toHaveLength(21)
    enterSearch(panel.querySelector<HTMLInputElement>('[aria-label="Filter offered tools"]')!, 'CONTROLLER')
    expect([...panel.querySelectorAll('li .truncate')].map((tool) => tool.textContent)).toEqual([longTool])
  } finally {
    act(() => root.unmount())
    vi.unstubAllGlobals()
  }
})

it('preserves namespace and investigation selection on every overview configuration card', () => {
  const out = renderToStaticMarkup(
    <MemoryRouter initialEntries={['/kagent?namespaces=agents,models&ai-run=investigation-1']}>
      <KagentOverview data={blockedWorkspace()} runtime={runtime()} onOpen={open} />
    </MemoryRouter>,
  )
  const links = [...out.matchAll(/href="([^"]+)"/g)].map((match) => new URL(match[1].replace(/&amp;/g, '&'), 'http://radar.invalid'))
  for (const path of ['/kagent/agents', '/kagent/mcpservers', '/kagent/models']) {
    const link = links.find((url) => url.pathname === path)!
    expect(link).toBeDefined()
    expect(link.searchParams.get('namespaces')).toBe('agents,models')
    expect(link.searchParams.get('ai-run')).toBe('investigation-1')
    if (path !== '/kagent/agents') expect(link.searchParams.get('status')).toBe('problems')
  }
})

it('groups Agent facts into ordered cards and shows provenance only for indirect references', () => {
  state.data = workspace()
  const a = agent()
  a.references = [
    { from: a.ref, target: ref('AgentTemplate', 'base'), role: 'template', field: 'template.ref', state: 'present' },
    { from: ref('AgentTemplate', 'base'), target: ref('ModelConfig', 'llm'), role: 'model', field: 'modelConfig', state: 'present' },
  ]
  state.data.agents = [a]
  const out = html(<KagentAgentOverview resource={{ metadata: a.ref }} onOpen={open} />)
  const headings = ['At a glance', 'Configuration of the latest change', 'About', 'kagent conditions'].map(text => out.indexOf(text))
  expect(headings.every(index => index >= 0)).toBe(true)
  expect(headings).toEqual([...headings].sort((a, b) => a - b))
  expect(out).toContain('via template base')
  expect(out).not.toContain('declared by')
  expect(out).not.toContain('Nothing needs attention')
})

it('distinguishes a known missing model from an unread model in At a glance', () => {
  state.data = blockedWorkspace()
  state.data.agents[0].model!.state = 'absent'
  const out = html(<KagentAgentOverview resource={{ metadata: state.data.agents[0].ref }} onOpen={open} />)
  const model = out.split('>Model</dt>')[1].split('<dt')[0]
  expect(model).toContain('Model missing')
  expect(model).toContain('bg-rose-500')
  state.data.agents[0].model!.state = 'unread'
  const unread = html(<KagentAgentOverview resource={{ metadata: state.data.agents[0].ref }} onOpen={open} />).split('>Model</dt>')[1].split('<dt')[0]
  expect(unread).toContain('Model unread')
  expect(unread).not.toContain('bg-rose-500')
})

it('does not turn failed tool discovery into zero missing tools in At a glance', () => {
  state.data = workspace()
  const a = agent()
  a.mcpServers = { declared: 1, failing: 1, absent: 0, unread: 0, notPermitted: 0 }
  state.data.agents = [a]
  const out = html(<KagentAgentOverview resource={{ metadata: a.ref }} onOpen={open} />)
  const tools = out.split('>Tools</dt>')[1].split('<dt')[0]
  expect(tools).toContain('Missing tools unknown')
  expect(tools).not.toContain('0 missing tools')
})

it('does not repeat an unused dependency in a separate Used by table', () => {
  const w = blockedWorkspace()
  w.models[0].usedBy = { ...w.models[0].usedBy, agents: [], count: 0, consumers: 'none', lowerBound: false }
  state.data = w
  const model = w.models[0]
  const out = html(<KagentDependencyOverview resource={{ kind: model.ref.kind, metadata: model.ref }} onOpen={open} />)
  expect(out).not.toContain('Used by →')
  expect(out).not.toContain('kagent-used-by"><section')
  expect(out).toContain('No Agent uses')
})

describe('WorkerPool references on the Agent page', () => {
  function renderPool() {
    const a = agent()
    const pool = { ...ref('WorkerPool', 'worker-pool'), group: 'ate.dev' }
    a.references = [{ from: ref('Harness', 'harness'), target: pool, role: 'workerPool', field: 'spec.substrate.workerPoolRef', state: 'declared' }]
    state.data = workspace()
    state.data.agents = [a]
    return html(<KagentAgentOverview resource={{ metadata: a.ref }} onOpen={open} />)
  }

  it('reads Kubernetes readiness without requesting the API-tier point read while disconnected', () => {
    state.substrateTier = { state: 'notConfigured', code: 'notConfigured' }
    state.pools = [{ namespace: 'agents', name: 'worker-pool', kubernetes: {
      namespace: 'agents', name: 'worker-pool', desired: 1, reportedReady: 1, health: 'healthy', healthReason: 'Ready',
    } }]
    const out = renderPool()
    expect(out).toContain('1 ready of 1 · from Kubernetes')
    expect(state.poolRequests).toEqual([])
  })

  it('shows a point-read 404 as an unhealthy missing WorkerPool', () => {
    state.substrateTier = { state: 'connected' }
    state.poolError = new ApiError('no WorkerPool in Kubernetes or Substrate', 404, { error_code: 'notFound' })
    const out = renderPool()
    expect(out).toContain('WorkerPool missing')
    expect(out).toContain(toneFillClass('unhealthy'))
  })
})
