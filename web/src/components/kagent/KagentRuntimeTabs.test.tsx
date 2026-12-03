// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import type { KagentAgentSessions, SubstrateTemplateRow } from '../../api/substrateWorkspace'
import { ApiError } from '../../api/client'
import { actorRow, actors, connectedTier, counts, status } from '../substrate/substrate.fixtures'
import { KagentRevisions, KagentSessionsTab } from './KagentRuntimeTabs'
const state = vi.hoisted(() => ({
  support: 'supported',
  loading: false,
  error: null as unknown,
  data: undefined as KagentAgentSessions | undefined,
  enabled: false,
  sessionReads: [] as unknown[],
  templatesEnabled: false,
  templates: [] as SubstrateTemplateRow[],
  status: undefined as ReturnType<typeof status> | undefined,
  crashed: false,
  haveActors: false,
}))
vi.mock('../../api/client', async (original) => ({
  ...(await original<typeof import('../../api/client')>()),
  useRadarFeature: () => ({ support: state.support }),
}))
vi.mock('../../api/substrateWorkspace', async (original) => ({
  ...(await original<typeof import('../../api/substrateWorkspace')>()),
  useSubstrateStatus: () => ({ data: state.status, isLoading: !state.status }),
  useKagentAgentSessions: (ref: unknown) => {
    if (ref) state.sessionReads.push(ref)
    return { data: state.data, isLoading: state.loading, error: state.error }
  },
  useSubstrateActors: (_query: unknown, enabled = true) => {
    state.enabled = enabled
    return { data: state.haveActors ? actors({ rows: [actorRow({ state: state.crashed ? 'crashed' : 'suspended', kagent: { kind: 'agentSession', agent: { namespace: 'agents', name: 'helper' }, sessionId: 'session-123', revision: 'abcdef0123456789', newSessions: true } })] }) : undefined, error: state.error, isLoading: state.loading }
  },
  useSubstrateTemplates: (enabled: boolean) => {
    state.templatesEnabled = enabled
    return { data: { templates: state.templates, coverage: { actors: { state: 'full' } } } }
  },
  useSubstrateTemplate: () => ({ data: undefined }),
}))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { context: 'test' } }) }))
const agent = { namespace: 'agents', name: 'helper' }
const render = (node: React.ReactNode) => renderToStaticMarkup(<MemoryRouter>{node}</MemoryRouter>).replace(/<!-- -->/g, '')
beforeEach(() => {
  state.support = 'supported'
  state.loading = false
  state.error = null
  state.data = undefined
  state.enabled = false
  state.sessionReads = []
  state.templatesEnabled = false
  state.templates = []
  state.status = status({ apiTier: connectedTier })
  state.haveActors = false
  state.crashed = false
})
it('shows unavailable tiers and never asks an old Radar for filtered actors', () => {
  state.support = 'unsupported'
  expect(render(<KagentSessionsTab agent={agent} />)).toContain('Sessions need a newer Radar')
  expect(state.enabled).toBe(false)
  expect(render(<KagentRevisions agent={agent} />)).toContain('Revisions from Substrate need a newer Radar')
})
it('renders revision loading and a session read failure explicitly', () => {
  state.loading = true
  expect(render(<KagentRevisions agent={agent} />)).toContain('Reading revisions')
  state.loading = false
  state.error = new ApiError('not configured', 409, { error_code: 'notConfigured' })
  expect(render(<KagentRevisions agent={agent} />)).toContain('can’t count')
  expect(render(<KagentSessionsTab agent={agent} />)).not.toContain('0 sessions')
})
it('offers one connection notice in Sessions without requesting runtime data', async () => {
  state.status = status({ canConfigure: true, apiTier: { state: 'notConfigured', code: 'notConfigured' } })
  const host = document.createElement('div')
  const root = createRoot(host)
  const openSettings = vi.fn()
  window.addEventListener('radar:open-settings', openSettings)
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  try {
    await act(async () => root.render(<MemoryRouter><KagentSessionsTab agent={agent} /></MemoryRouter>))
    expect(host.textContent?.match(/not connected/gi)).toHaveLength(1)
    expect(state.enabled).toBe(false)
    expect(state.sessionReads).toEqual([])
    const settings = [...host.querySelectorAll('button')].filter((button) => button.textContent === 'Open Substrate settings')
    expect(settings).toHaveLength(1)
    act(() => settings[0].click())
    expect(openSettings).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ detail: { section: 'substrate' } }))
  } finally {
    act(() => root.unmount())
    window.removeEventListener('radar:open-settings', openSettings)
    vi.unstubAllGlobals()
  }
})
it('shows desired and latest successful revisions from Kubernetes with Substrate disconnected', () => {
  state.status = status({ canConfigure: true, apiTier: { state: 'notConfigured', code: 'notConfigured' } })
  const out = render(
    <KagentRevisions agent={agent} agentRevisions={{ desired: '1111111111112222', latestSuccessful: 'abcdef0123456789' }} latestChange="preparing" />,
  )
  expect(out).toContain('111111111111')
  expect(out).toContain('Latest change, processing')
  expect(out).toContain('abcdef012345')
  expect(out).toContain('New sessions start here')
  expect(out).toContain('Open Substrate settings')
  expect(out).not.toContain('Template created')
  expect(state.sessionReads).toEqual([])
  expect(state.templatesEnabled).toBe(false)
})
it('waits for the first runtime read when Substrate is connecting', () => {
  state.status = status({ apiTier: { state: 'connecting' } })
  state.loading = true
  const sessions = render(<KagentSessionsTab agent={agent} />)
  expect(sessions).toContain('Reading this Agent’s sessions')
  expect(sessions).not.toContain('Open Substrate settings')
  expect(state.enabled).toBe(true)
  const revisions = render(<KagentRevisions agent={agent} agentRevisions={{ latestSuccessful: 'abcdef0123456789' }} />)
  expect(revisions).toContain('abcdef012345')
  expect(revisions).not.toContain('Open Substrate settings')
  expect(state.sessionReads).toEqual([agent, agent])
  expect(state.templatesEnabled).toBe(false)
})
it('labels desired and prepared revisions separately and keeps unprovable sessions as hints', () => {
  state.data = {
    apiTier: connectedTier,
    agent: { ...agent, desiredRevision: '1111111111112222', latestSuccessfulRevision: 'abcdef0123456789' },
    revisions: [
      {
        revision: 'abcdef0123456789',
        template: { atespace: 'agents', name: 'helper-abcdef012345' },
        newSessions: true,
        ambiguous: true,
        sessions: 0,
      },
    ],
    sessions: counts({ suspended: 1 }),
    onEarlierRevisions: 1,
    complete: false,
    needAttention: 0,
    attention: [],
    hintedEarlierRevisions: 3,
    sources: ['snapshot'],
    coverage: { actors: { state: 'partial' }, templates: { state: 'partial' } },
  }
  const out = render(<KagentRevisions agent={agent} />)
  expect(state.sessionReads).toEqual([agent])
  expect(state.templatesEnabled).toBe(true)
  for (const heading of ['Revision', 'Role', 'Template created', 'Golden snapshot', 'Sessions']) expect(out).toContain(heading)
  expect(out).toContain('111111111111')
  expect(out).toContain('abcdef012345')
  expect(out).toContain('ambiguous attribution')
  expect(out).toContain('unprovable earlier revisions')
  expect(out).not.toContain('prepared 1h')
  state.data.agent.desiredRevision = undefined
  const blocked = render(<KagentRevisions agent={agent} latestChange="blocked" />)
  expect(blocked).toContain('Not compiled')
  expect(blocked).toContain('Latest change, blocked')
})

it('shows recovery guidance only for a crashed session and gives this Agent a Revision column', () => {
  state.haveActors = true
  const calm = render(<KagentSessionsTab agent={agent} />)
  expect(state.enabled).toBe(true)
  expect(calm).not.toContain('Recover crashed sessions')
  expect(calm).not.toContain('kagent Agent</th>')
  expect(calm).toContain('Revision</th>')
  expect(calm).not.toContain('>kagent</span>')
  state.crashed = true
  const crashed = render(<KagentSessionsTab agent={agent} />)
  expect(crashed).toContain('Recover crashed sessions')
  expect(crashed.indexOf('Recover crashed sessions')).toBeLessThan(crashed.indexOf('<table'))
})

it('shows a proven earlier revision with its sessions and golden snapshot badge', () => {
  const revision = '0123456789ab'
  const sessions = counts({ suspended: 2 })
  state.data = {
    apiTier: connectedTier, agent, revisions: [], sessions, complete: true,
    onEarlierRevisions: 2, needAttention: 0, attention: [], hintedEarlierRevisions: 0, sources: ['snapshot'],
    coverage: { actors: { state: 'full' }, templates: { state: 'full' } },
  }
  state.templates = [{
    atespace: agent.namespace, name: `helper-${revision}`, actors: sessions,
    golden: { state: 'ready' }, matchingPools: null, matchingPoolsComplete: false, preferredFidelity: 'memory',
    kagent: { kind: 'agentSession', agent, revision, earlierRevision: true },
  }]
  const out = render(<KagentRevisions agent={agent} />)
  const doc = new DOMParser().parseFromString(out, 'text/html')
  expect([...doc.querySelectorAll('tbody td')].map((cell) => cell.textContent)).toEqual([
    revision, 'Earlier', 'Not reported or unread', 'Ready', '2',
  ])
  expect(doc.querySelector('tbody .badge-sm')?.textContent).toBe('Ready')
  expect(out).not.toContain('unprovable earlier revision')
  expect(render(<KagentSessionsTab agent={agent} />)).toContain('2 on other revisions')
})

it.each(['notReported', 'notProcessed', 'unknown', 'deleting', 'preparing'])('does not infer compilation failure from an unreported digest (%s)', (latestChange) => {
  state.data = {
    apiTier: connectedTier, agent, revisions: [], sessions: counts({}), complete: true,
    onEarlierRevisions: 0, needAttention: 0, attention: [], hintedEarlierRevisions: 0, sources: ['snapshot'],
    coverage: { actors: { state: 'full' }, templates: { state: 'full' } },
  }
  const out = render(<KagentRevisions agent={agent} latestChange={latestChange} />)
  expect(out).toContain('Not reported')
  expect(out).not.toContain('Not compiled')
})

it('includes the latest-change row in the revision display limit and total', () => {
  state.data = {
    apiTier: connectedTier, agent, sessions: counts({}), complete: true,
    revisions: Array.from({ length: 51 }, (_, i) => ({ revision: `revision-${i}`, template: { atespace: 'agents', name: `template-${i}` }, sessions: 0 })),
    onEarlierRevisions: 0, needAttention: 0, attention: [], hintedEarlierRevisions: 0, sources: ['snapshot'],
    coverage: { actors: { state: 'full' }, templates: { state: 'full' } },
  }
  const out = render(<KagentRevisions agent={agent} latestChange="blocked" />)
  expect(out).toContain('Showing 50 of 52 revisions.')
  expect(out.match(/<tr[ >]/g)).toHaveLength(51)
})
