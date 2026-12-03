import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter as Router, type MemoryRouterProps } from 'react-router-dom'
import { KubectlTargetContext } from './shared'
import { describe, expect, it, vi } from 'vitest'
import type { KagentAgentAttribution, SubstrateActorLogs, SubstrateActors, SubstrateActorsQuery } from '../../api/substrateWorkspace'
import { ApiError } from '../../api/client'
import * as mediaQuery from '../../hooks/useMediaQuery'
import { ActorsTable, SubstrateActorsScreen, stateCellReading } from './SubstrateActors'
import { SubstrateActorOverview } from './SubstrateActorOverview'
import { actorDetail, actorRow, actors, connection, counts, apiDisabledTier, minutesAgo, poolShortRow, notConnectedWorkspace, status, workspace } from './substrate.fixtures'

function MemoryRouter({ children, ...props }: MemoryRouterProps) {
  return <Router {...props}><KubectlTargetContext.Provider value={{ context: 'kind-demo', kubeconfig: '/home/user/.kube/demo' }}>{children}</KubectlTargetContext.Provider></Router>
}

const targetFlags = ' --kubeconfig /home/user/.kube/demo --context kind-demo'

const state = vi.hoisted(() => ({
  actors: undefined as SubstrateActors | undefined,
  actorsError: null as unknown,
  lastQuery: undefined as SubstrateActorsQuery | undefined,
  logs: undefined as SubstrateActorLogs | undefined,
  logsError: null as ApiError | null,
  logOptions: undefined as { tailLines?: number; pollMs?: number | false } | undefined,
  kagentSupport: 'supported' as 'supported' | 'unsupported' | 'unknown',
  kagentUpgrade: null as null | { feature: string },
  queryEnabled: true,
}))

vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  usePrometheusStatus: () => ({ data: { connected: false } }),
  useRadarFeature: () => ({ support: state.kagentSupport, upgrade: state.kagentUpgrade, gatedKey: [], guard: <T,>(r: () => Promise<T>) => r() }),
}))
vi.mock('../../api/substrateWorkspace', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/substrateWorkspace')>()),
  useSubstrateActors: (q: SubstrateActorsQuery, enabled = true) => {
    state.lastQuery = q
    state.queryEnabled = enabled
    return { data: state.actors, error: state.actorsError, isLoading: false }
  },
  useSubstrateTemplates: () => ({ data: undefined }),
  useSubstrateActorLogs: (_: unknown, options: typeof state.logOptions) => {
    state.logOptions = options
    return { data: state.logs, isLoading: false, error: state.logsError, isRefetchError: !!state.logsError }
  },
  useSubstrateConnection: () => ({ data: connection(), isError: false }),
  useUpdateSubstrateConnection: () => ({ mutate: vi.fn(), isPending: false }),
}))

const text = (html: string) => html.replace(/&#x27;/g, "'").replace(/&quot;/g, '"').replace(/&amp;/g, '&')
// Names wrap only after a hyphen, so each segment is its own span; read them as the reader does.
const plain = (html: string) => html.replace(/<\/?span[^>]*>/g, '')

function screen(path = '/substrate/actors', ws = workspace()) {
  return text(renderToStaticMarkup(
    <MemoryRouter initialEntries={[path]}>
      <SubstrateActorsScreen workspace={ws} status={status({ apiTier: ws.apiTier })} onOpenActor={() => {}} openActor={null} />
    </MemoryRouter>,
  ))
}

describe('Actors list', () => {
  it.each([false, true])('fits the session name and wraps headings in the wide layout (Agent Sessions: %s)', (revisionOnly) => {
    const name = 'session-01a23b38-7a02-7365-be44-f36204342710'
    const row = actorRow({
      name,
      state: 'running',
      workerImpact: { kind: 'unavailable', reading: 'Worker is unavailable', nextStep: 'Check the worker' },
      kagent: { kind: 'agentSession', agent: { namespace: 'agents', name: 'helper' }, sessionId: name.slice(8), revision: 'abcdef012345' },
    })
    const wide = vi.spyOn(mediaQuery, 'useMediaQuery').mockReturnValue(true)
    let html: string
    try {
      html = renderToStaticMarkup(
        <MemoryRouter><ActorsTable data={actors({ rows: [row] })} revisionOnly={revisionOnly} page={0} onPage={() => {}} onOpenActor={() => {}} openActor={null} /></MemoryRouter>,
      )
    } finally {
      wide.mockRestore()
    }
    expect(html).toMatch(/class="[^"]*truncate[^"]*"[^>]*>session …04342710<\/span>/)
    expect(html).toMatch(/class="[^"]*whitespace-normal[^"]*"[^>]*>Running · worker unavailable<\/span>/)
    expect(html).toMatch(/<th class="[^"]*whitespace-normal[^"]*">Worker or last node<\/th>/)
    const widths = [...html.matchAll(/<col style="width:(\d+)%"/g)].map(([, width]) => Number(width))
    const identityShare = 1 - widths.reduce((total, width) => total + width, 0) / 100
    const actionWidth = Number(html.match(/<col style="width:(\d+)px"/)?.[1])
    // Leave room for 17 monospace characters at 12.5px and 12px padding on each side.
    expect(900 * identityShare - actionWidth - 24).toBeGreaterThanOrEqual(128)
  })

  it('counts each segment from Substrate’s counts, not the page', () => {
    state.actors = actors()
    const html = screen()
    expect(html).toMatch(/>All<span[^>]*>1,284</)
    expect(html).toMatch(/>Crashed<span[^>]*>14</)
    expect(html).toMatch(/>In progress<span[^>]*>17</)
    expect(html).toMatch(/>Suspended<span[^>]*>1,041</)
  })

  it('sends the filters from the URL to the server, a page at a time', () => {
    state.actors = actors()
    screen('/substrate/actors?state=crashed&atespace=research&template=research%2Flanggraph-research&page=2')
    expect(state.lastQuery).toMatchObject({ sort: 'attention', state: ['crashed'], atespace: 'research', template: 'research/langgraph-research', limit: 50, offset: 100 })
    screen('/substrate/actors?node=ip-10-0-4-57&nodeHas=localSnapshot')
    expect(state.lastQuery).toMatchObject({ node: 'ip-10-0-4-57', nodeHas: 'localSnapshot' })
    screen('/substrate/actors?state=inProgress')
    expect(state.lastQuery?.state).toEqual(['resuming', 'suspending', 'reverting', 'deleting'])
  })

  it('sends the kagent sessions union and namespace scope only with its capability', () => {
    state.kagentSupport = 'supported'
    state.actors = actors()
    expect(screen('/substrate/actors?kagent=sessions&atespaces=research&namespaces=other')).toContain('Atespaces: research')
    expect(state.lastQuery).toMatchObject({ kagent: 'sessions', namespaces: 'research' })
    screen('/substrate/actors?kagent=agentSession&atespaces=research&namespaces=other')
    expect(state.lastQuery).toMatchObject({ kagent: 'agentSession', namespaces: 'research' })
    screen('/substrate/actors?kagent=sessions&namespaces=other')
    expect(state.lastQuery?.namespaces).toBeUndefined()
    state.kagentSupport = 'unsupported'
    screen('/substrate/actors?kagent=sessions')
    expect(state.queryEnabled).toBe(false)
    state.kagentSupport = 'supported'
  })

  it('shows each actor’s state, reason, worker and what its newest snapshot resumes with', () => {
    state.actors = actors()
    const html = plain(screen())
    expect(html).toContain('lit-review-0193')
    expect(html).toContain('OOMKilled (limit 2Gi)')
    expect(html).toContain('gen 14 · memory')
    expect(html).toContain('upload pending')
    // The warning has its own line, so a narrow cell never cuts it off.
    expect(screen()).toMatch(/<span class="block text-xs leading-4[^"]*">upload pending/)
    // No worker now: the node it last ran on, in the same column, explained on hover.
    expect(html).toContain('ip-10-0-4-57')
    expect(html).toContain('Last known node')
    expect(html).toContain('Assigned worker')
    expect(html).toContain('Open actor lit-review-0193')
    expect(html).toContain('batch-pool-5d2b-r8t')
    expect(html).toContain('none yet')
    expect(html).toContain('boots fresh')
  })

  it('lists a node’s risk two ways, saying what each means', () => {
    state.actors = actors()
    const html = plain(screen('/substrate/actors?node=ip-10-0-4-57&nodeHas=localSnapshot'))
    expect(html).toContain('Snapshots only on this node')
    expect(html).toContain('losing the node loses that state')
    expect(html).toContain('Node: ip-10-0-4-57')
  })

  it('says where rows came from when the shared read did not hold them', () => {
    state.actors = actors({ sources: ['snapshot', 'atespace'] })
    expect(plain(screen('/substrate/actors?atespace=research'))).toContain('Read directly from this atespace')
  })

  it('judges a transition held past Substrate’s stuck threshold, and leaves a fresh one plain', () => {
    state.actors = actors({ rows: [
      actorRow({ name: 'long-one', state: 'suspending', reason: 'Suspending for 2h', updateTime: minutesAgo(120) }),
      actorRow({ name: 'fresh-one', state: 'resuming', reason: 'Resuming for 2m', updateTime: minutesAgo(2) }),
    ] })
    const html = plain(screen())
    // The badge judges it, in words; the line beside it says only how long.
    expect(html).toContain('Suspending · stuck')
    expect(html).toContain('for 2h')
    expect(html).toContain('for 2m')
    expect(html).not.toContain('Resuming · stuck')
    expect(html).not.toContain('stuck for')
  })

  it('says only what the state badge leaves out', () => {
    state.actors = actors({ rows: [actorRow({ state: 'resuming', reason: 'Resuming for 36m' })] })
    const raw = screen()
    const html = plain(raw)
    expect(raw).toContain('>Resuming</span>')
    expect(html).toContain('for 36m')
    expect(html).not.toContain('Resuming for 36m')
  })

  it('pages with Previous and Next, saying the range and the total', () => {
    const html = text(renderToStaticMarkup(
      <MemoryRouter>
        <ActorsTable data={actors({ offset: 50 })} page={1} onPage={() => {}} onOpenActor={() => {}} openActor={null} />
      </MemoryRouter>,
    ))
    expect(html).toContain('51–53 of 1,284 · needs attention first')
    expect(html).toContain('Previous')
    expect(html).toContain('Next')
  })

  it('marks the page before as kept while the next page loads', () => {
    const html = text(renderToStaticMarkup(
      <MemoryRouter>
        <ActorsTable data={actors({ offset: 0 })} placeholder page={1} onPage={() => {}} onOpenActor={() => {}} openActor={null} />
      </MemoryRouter>,
    ))
    expect(html).toContain('Loading page 2… showing the page before until it arrives')
    expect(html).toContain('aria-busy="true"')
    expect(html).not.toContain('of 1,284')
  })

  it('says a partial read’s total is a lower bound, and an empty one proves nothing', () => {
    const partial = actors({ coverage: { state: 'partial', deniedAtespaces: ['restricted'] } })
    const html = text(renderToStaticMarkup(
      <MemoryRouter>
        <ActorsTable data={partial} page={0} onPage={() => {}} onOpenActor={() => {}} openActor={null} />
        <ActorsTable data={actors({ rows: [], total: 0, coverage: { state: 'partial', deniedAtespaces: ['restricted'] } })} page={0} onPage={() => {}} onOpenActor={() => {}} openActor={null} />
      </MemoryRouter>,
    ))
    expect(html).toContain('of at least 1,284')
    expect(html).toContain('No actors match in what Radar could read (Substrate denied atespace restricted).')
  })

  it('opens rows from the keyboard', () => {
    state.actors = actors()
    const html = screen()
    expect(html).toMatch(/<tr tabindex="0"/)
  })

  it('says the operator turned the API off, not an error, when actors are refused for that', () => {
    state.actors = actors()
    state.actorsError = new ApiError('turned off', 403, { error: 'turned off', error_code: 'apiDisabled' })
    try {
      const html = plain(screen())
      expect(html).toContain('Turned off for this Radar')
      expect(html).not.toContain('couldn’t read the actors')
      expect(html).not.toContain('lit-review-0193')
      expect(html).not.toContain('Reported phases')
    } finally {
      state.actorsError = null
    }
  })

  it('reads an actor page refused because the API is off as that, with what to ask for', async () => {
    const { ActorReadFailure } = await import('./SubstrateActorPage')
    const html = text(renderToStaticMarkup(<MemoryRouter><ActorReadFailure actor={{ atespace: 'r', name: 'a' }} error={new ApiError('x', 403, { error: 'x', error_code: 'apiDisabled' })} onBack={() => {}} /></MemoryRouter>))
    expect(html).toContain('Turned off for this Radar')
    expect(html).toContain('substrate.api.enabled')
  })

  it('labels a crash cause Substrate’s message names in a few words, the message on hover', () => {
    const message = 'killed for exceeding its memory limit: signal: killed'
    state.actors = actors({ rows: [actorRow({ reason: message, cause: 'memoryLimit' }), actorRow({ name: 'other', reason: 'container agent: exit code 1' })] })
    const html = plain(screen('/substrate/actors?state=crashed'))
    // One short label per row, the same on every row it covers; never the multi-line message repeated.
    expect(html.match(/Memory-limit kill/g)).toHaveLength(1)
    expect(html).not.toContain(message)
    // A crash without a named cause still reads its message.
    expect(html).toContain('container agent: exit code 1')
    // The full message is on hover.
    expect(stateCellReading(actorRow({ reason: message, cause: 'memoryLimit' }))).toEqual({ text: 'Memory-limit kill', hover: `Substrate’s message: ${message}.` })
    // From a Radar that names no cause, the message is the cell, as before.
    expect(stateCellReading(actorRow({ reason: message })).text).toBe(message)
  })

  it('gives a crashed row one red signal, its badge: the crash message reads neutral', async () => {
    const { toneTextClass } = await import('@skyhook-io/k8s-ui')
    state.actors = actors()
    const html = screen('/substrate/actors?state=crashed')
    const msg = html.indexOf('container agent: OOMKilled (limit 2Gi)')
    expect(msg).toBeGreaterThan(-1)
    const cls = html.slice(html.lastIndexOf('class="', msg), msg)
    expect(cls).toContain('text-theme-text-secondary')
    expect(cls).not.toContain(toneTextClass('unhealthy'))
    expect(html).toContain('>Crashed<')
  })

  it('distinguishes reported phases from the broader needs-attention inventory', () => {
    state.actors = actors({ attentionCount: 24, counts: counts({ crashed: 15, running: 81, suspended: 1185 }) })
    const html = screen()
    expect(html).toContain('Reported phases')
    expect(html).toMatch(/>Needs attention<span[^>]*>24</)
    expect(html).toMatch(/>Crashed<span[^>]*>15</)
    expect(html).toMatch(/role="img" aria-label="1,281 actors: Crashed 15, Running 81, Suspended 1,185"/)
    expect(html).not.toContain('need attention: 14')
  })

  it('takes worker coverage for the attention count from the actor response', () => {
    const ws = workspace()
    ws.coverage.workers = { state: 'partial' }
    state.actors = actors({ attentionCount: 24 })
    expect(screen('/substrate/actors', ws)).toMatch(/>Needs attention<span[^>]*>24</)
    state.actors = actors({ attentionCount: 24, workerCoverage: { state: 'partial' } })
    expect(screen()).toMatch(/>Needs attention<span[^>]*>≥24</)
  })

  it('sends the attention filter with the current scope and gives partial results a lower bound', () => {
    state.actors = actors({ attentionCount: 24, coverage: { state: 'partial', deniedAtespaces: ['restricted'] } })
    const html = screen('/substrate/actors?attention=1&atespace=research')
    expect(state.lastQuery).toMatchObject({ attention: 1, atespace: 'research' })
    expect(html).toMatch(/>Needs attention<span[^>]*>≥24</)
    expect(html).toContain('Includes reported crashes, lost sandboxes, unavailable workers and stuck transitions.')
    state.actors = actors({ attentionCount: 0, coverage: { state: 'partial', deniedAtespaces: ['restricted'] } })
    expect(screen('/substrate/actors?attention=1')).not.toMatch(/>Needs attention<span[^>]*>0</)
  })

  it('leads to Substrate settings instead of the table while not connected', () => {
    state.actors = undefined
    const html = screen('/substrate/actors', notConnectedWorkspace())
    expect(html).toContain('Open Substrate settings')
    expect(html).not.toContain('No actors match')
  })

  it('follows the current workspace tier when the disabled query still holds actors', () => {
    state.actors = actors()
    const html = plain(screen('/substrate/actors', notConnectedWorkspace(apiDisabledTier)))
    expect(html).toContain('Turned off for this Radar')
    expect(html).not.toContain('lit-review-0193')
    expect(html).not.toContain('Reported phases')
  })

  it('qualifies an empty worker-impact filter when the worker read is incomplete', () => {
    state.actors = actors({ rows: [], total: 0, workerCoverage: { state: 'partial' } })
    expect(screen('/substrate/actors?impact=restarted')).toContain('No matching actors observed. Some worker disruptions could not be assessed.')
    state.actors = actors({ rows: [], total: 0, workerCoverage: { state: 'full' } })
    expect(screen('/substrate/actors?impact=restarted')).toContain('No actors match.')
  })
})

describe('Actor overview', () => {
  it('leads a crash with Substrate’s message, what it means, and the exact revert command', () => {
    state.logs = { actor: { atespace: 'research', name: 'lit-review-0193' }, state: 'crashed', origin: 'lastNode', node: 'ip-10-0-4-57', reasonCode: 'noMatch', source: 'all', lines: [], searched: [{ namespace: 'agents', pod: 'agent-pool-worker-2', outcome: 'read', scanned: 900, windowFull: false, matched: 0 }], scanned: 900, windowFull: false }
    const html = text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={actorDetail()} onOpenSubject={() => {}} /></MemoryRouter>))
    expect(html).toContain('Actor crashed 4m ago')
    expect(html).toContain('container agent: OOMKilled (limit 2Gi)')
    expect(html).toContain('A revert returns it to suspended at generation 14, its newest stored snapshot.')
    expect(html).toContain('Resumes where it left off: the snapshot holds its memory.')
    // How many share its template, as a concentration: never a guess that the template is the cause.
    expect(html).not.toContain('the cause may be')
    // The command box keeps each word unbroken in its own span.
    expect(html.replace(/<\/?span[^>]*>/g, '')).toContain('kubectl ate revert actor lit-review-0193 -a research')
    // The crash is the banner; the backend's crashed-actors row is not repeated.
    expect(html).not.toContain('14 actors are crashed')
    // Visible: the cause, the concentration and the step; what a revert keeps folds under Details.
    const p = plain(html)
    expect(p).toContain('11 reported crashed on this template →')
    expect(p.indexOf('A revert returns it to suspended')).toBeGreaterThan(p.indexOf('Recovery steps'))
    expect(p.indexOf('Recovery steps')).toBeGreaterThan(-1)
  })

  it('sends a kagent session to kagent for recovery, with no kubectl ate command', () => {
    const d = actorDetail()
    const step = 'This actor looks like a kagent session. Recover it through kagent (its RevertSession API, or Recover on the chat where offered).'
    const detail = { ...d, actor: { ...d.actor, kagent: { sessionId: '01a1faa2-b3e3-7dd3-ae2d-3114122d4291' } }, attention: [{ ...d.attention[0], nextStep: step, command: undefined }] }
    const html = plain(text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={detail} onOpenSubject={() => {}} /></MemoryRouter>)))
    expect(html).toContain(step)
    expect(html).not.toContain('kubectl ate revert')
  })

  it('sends a standalone kagent sandbox to kagent’s SandboxService, never to a chat it doesn’t have', () => {
    const d = actorDetail()
    const step = 'This actor looks like a kagent sandbox. If so, delete the sandbox through kagent (its SandboxService).'
    const detail = { ...d, actor: { ...d.actor, kagent: { sessionId: '01a1faa2-b3e3-7dd3-ae2d-3114122d4291', sandbox: true } }, attention: [{ ...d.attention[0], nextStep: step, command: undefined }] }
    const html = plain(text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={detail} onOpenSubject={() => {}} /></MemoryRouter>)))
    expect(html).toContain(step)
    expect(html).not.toContain('RevertSession')
    expect(html).not.toContain('kubectl ate revert')
  })

  it('shows the server’s wait step for a possible kagent session on a restarted worker', () => {
    const d = actorDetail()
    const step = 'Once Substrate reconciles the worker and marks it crashed, recover it through kagent.'
    const detail = actorDetail({
      actor: { ...d.actor, state: 'running', crash: undefined, kagent: { sessionId: '01a1faa2-b3e3-7dd3-ae2d-3114122d4291' } },
      row: actorRow({ state: 'running', workerImpact: { kind: 'restarted', reading: 'The worker restarted.', nextStep: step } }),
      attention: [],
    })
    const html = plain(text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={detail} onOpenSubject={() => {}} /></MemoryRouter>)))
    expect(html).toContain(step)
    expect(html).not.toContain('Copy command')
  })

  it('says how the revert target resumes only where At a glance doesn’t already say it', () => {
    const d = actorDetail()
    const html = plain(text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={d} onOpenSubject={() => {}} /></MemoryRouter>)))
    const sentence = 'Resumes where it left off: the snapshot holds its memory.'
    expect(html.split(sentence).length - 1).toBe(1)
  })

  it('names a memory-limit kill from the worker’s log as the crash’s cause, with the timing that ties them', () => {
    const before = state.logs
    // The server ties a kill to the crash by timing: it came at most 10m before it, with no restart between.
    const killedAt = new Date(Date.parse(actorDetail().actor.crash!.time!) - 2 * 60_000).toISOString()
    state.logs = { actor: { atespace: 'research', name: 'lit-review-0193' }, state: 'crashed', origin: 'lastNode', node: 'ip-10-0-4-57', reasonCode: 'candidates', source: 'all', searched: [], scanned: 900, windowFull: false, lines: [{ kind: 'worker', time: killedAt, message: 'Killing a sandbox over its memory limit', text: 'x', namespace: 'agents', pod: 'agent-pool-worker-1', memoryLimitBytes: 2147483648, memoryUsageBytes: 2147483648 }], memoryKill: { time: killedAt, namespace: 'agents', pod: 'agent-pool-worker-1', limitBytes: 2147483648, usageBytes: 2147483648, current: true, nextStep: 'Revert the actor, update its template once suspended, then resume.', command: 'kubectl ate revert actor lit-review-0193 -a research', thenCommand: 'kubectl ate update actor lit-review-0193 -a research --template <new-template>' } }
    try {
    const html = plain(text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={actorDetail()} onOpenSubject={() => {}} /></MemoryRouter>)))
    // The cause carries its evidence, not a bare claim: how long before the crash the worker killed it.
    expect(html).toContain('Cause, from its worker’s log: the worker killed its sandbox over its memory limit of 2Gi (it used 2Gi), 2m before this crash.')
    expect(html).not.toMatch(/\d{4}-\d{2}-\d{2}T/)
    // What ties it to this crash, in full, under Details.
    expect(html).toContain('Radar ties it to this crash by timing: the record names this actor, came 2m before this crash, and the lines read show no restart between them.')
    expect(html.indexOf('Radar ties it to this crash')).toBeGreaterThan(html.indexOf('Details'))
    // The last lines below mark the kill line with the same evidence, not a second statement of the cause.
    expect(html).toContain('memory-limit kill · 2m before this crash')
    // Where the cause was read is provenance: under Details, not in the visible line.
    expect(html).toContain('Read from the worker’s log')
    expect(html).toContain('in agents/agent-pool-worker-1.')
    expect(html.indexOf('in agents/agent-pool-worker-1.')).toBeGreaterThan(html.indexOf('Details'))
    // The cause found picks the step: the remedy, not "find the cause".
    expect(html).toContain('Next step: Revert the actor, update its template once suspended, then resume.')
    expect(html).not.toContain('Find the cause')
    // The banner names the cause; the last lines below don't repeat it.
    expect(html).not.toContain('that is why it crashed')
    // The cause leads; Substrate's own message folds under Details, and the mechanism is gone.
    expect(html.indexOf('Cause, from its worker’s log')).toBeLessThan(html.indexOf('Next step:'))
    expect(html.indexOf('Details')).toBeGreaterThan(html.indexOf('Next step:'))
    expect(html).not.toContain('released its worker')
    } finally {
      state.logs = before
    }
  })

  it('never says both that the snapshot holds memory and, unconditioned, that it resumes from volumes (the s05 actor)', () => {
    const before = state.logs
    // The tour's s05 drawer: crashed over its 2Gi limit, gen 6 a stored memory snapshot stamped with its template.
    // The step is CrashedMemoryActorStep's for that snapshot (pkg/substrate TestMemoryStepFollowsTheRecoverySnapshot).
    const step = "Revert, move to a template with more memory and identical volumes, mounts and snapshot location, then resume. The move drops saved memory and files."
    state.logs = { actor: { atespace: 'research', name: 'lit-review-0193' }, state: 'crashed', origin: 'lastNode', node: 'ip-10-0-17-21', reasonCode: 'candidates', source: 'all', searched: [], scanned: 900, windowFull: false, lines: [], memoryKill: { time: minutesAgo(22), namespace: 'agents', pod: 'agent-pool-worker-1', limitBytes: 2147483648, usageBytes: 2147483648, current: true, nextStep: step, command: 'kubectl ate revert actor lit-review-0193 -a research', thenCommand: 'kubectl ate update actor lit-review-0193 -a research --template <new-template>' } }
    const gen6 = { generation: 6, fidelity: 'memory' as const, owner: 'actor' as const, durable: 'completed' as const, sandboxClass: 'gvisor' }
    const d = actorDetail({
      actor: { ...actorDetail().actor, snapshots: [gen6] },
      row: actorRow({ newestSnapshot: gen6, resumeGeneration: 6, resumesWith: 'memory', resumeCondition: 'compatibleRuntime' }),
      recovery: { generation: 6, fidelity: 'memory', resumesWith: 'memory', resumeCondition: 'compatibleRuntime', discarded: [] },
    })
    try {
      const html = plain(text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={d} onOpenSubject={() => {}} /></MemoryRouter>))).replace(/<[^>]+>/g, ' ')
      expect(html).toContain('Resumes from snapshot generation 6 (with memory, if the runtime is compatible)')
      expect(html).toContain('Snapshot holds memory')
      expect(html).toContain('The move drops saved memory and files.')
      // Every sentence that restores from volumes names the move as the reason; none says what the snapshot lacks.
      const sentences = html.split(/(?<=[.!?])\s+/)
      for (const x of sentences.filter((x) => /(?:keeping|from|to) volumes/.test(x))) expect(x).toMatch(/[Mm]ove/)
      expect(html).not.toMatch(/without memory|resumes from volumes/)
    } finally {
      state.logs = before
    }
  })

  it('gives a memory-limit crash both commands of its step, the revert then the template update, after the sentence that says what the move drops', () => {
    const before = state.logs
    const step = "Revert, move to a template with more memory and identical volumes, mounts and snapshot location, then resume. The move drops saved memory and files."
    const move = 'kubectl ate update actor lit-review-0193 -a research --template <new-template>'
    const revert = 'kubectl ate revert actor lit-review-0193 -a research'
    state.logs = { actor: { atespace: 'research', name: 'lit-review-0193' }, state: 'crashed', origin: 'lastNode', node: 'ip-10-0-17-21', reasonCode: 'candidates', source: 'all', searched: [], scanned: 900, windowFull: false, lines: [], memoryKill: { time: minutesAgo(22), namespace: 'agents', pod: 'agent-pool-worker-1', limitBytes: 2147483648, current: true, nextStep: step, command: revert, thenCommand: move } }
    try {
      const raw = text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={actorDetail()} onOpenSubject={() => {}} /></MemoryRouter>))
      const html = plain(raw).replace(/<[^>]+>/g, ' ').replace(/&lt;/g, '<').replace(/&gt;/g, '>')
      expect(raw.match(/data-command-line/g)?.length).toBeGreaterThanOrEqual(2)
      const drops = html.indexOf("The move drops saved memory and files")
      expect(drops).toBeGreaterThan(-1)
      expect(drops).toBeLessThan(html.indexOf(revert))
      expect(html.indexOf(revert)).toBeLessThan(html.indexOf(move))
    } finally {
      state.logs = before
    }
  })

  it('drops cached log evidence and recovery commands when access is denied', () => {
    const before = state.logs
    state.logs = {
      actor: { atespace: 'research', name: 'lit-review-0193' }, state: 'crashed', origin: 'lastNode',
      source: 'all', searched: [], scanned: 1, windowFull: false,
      lines: [{ kind: 'worker', message: 'cached worker log', text: 'x', namespace: 'agents', pod: 'worker' }],
      memoryKill: { time: minutesAgo(4), namespace: 'agents', pod: 'worker', limitBytes: 2 ** 30, current: true,
        nextStep: 'Cached recovery step.', command: 'kubectl ate revert actor lit-review-0193 -a research',
        thenCommand: 'kubectl ate update actor lit-review-0193 -a research --template <new-template>' },
    }
    state.logsError = new ApiError('logs denied', 403, { error_code: 'denied' })
    try {
      const html = plain(text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={actorDetail()} /></MemoryRouter>)))
      expect(html).toContain('Worker logs couldn’t be read')
      expect(html).toContain('Substrate’s message')
      expect(html).not.toContain('cached worker log')
      expect(html).not.toContain('Cached recovery step')
      expect(html).not.toContain('kubectl ate update')
    } finally {
      state.logs = before
      state.logsError = null
    }
  })

  it('opens a last-node preview without polling and qualifies partial searches', () => {
    const before = state.logs
    try {
      state.logs = { actor: { atespace: 'research', name: 'lit-review-0193' }, state: 'crashed', origin: 'lastNode', node: 'worker-node', reasonCode: 'noMatch', partial: true, source: 'all', lines: [], searched: [], scanned: 1, windowFull: false }
      const html = text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={actorDetail()} /></MemoryRouter>))
      expect(state.logOptions).toEqual({ tailLines: 8, pollMs: false })
      expect(html).toContain('No matches in the worker logs Radar could search')
    } finally {
      state.logs = before
    }
  })

  it('does not call an earlier run’s memory-limit kill the cause of this crash', () => {
    const before = state.logs
    try {
      state.logs = { actor: { atespace: 'research', name: 'lit-review-0193' }, state: 'crashed', origin: 'lastNode', node: 'ip-10-0-4-57', reasonCode: 'candidates', source: 'all', searched: [], scanned: 900, windowFull: false, lines: [{ kind: 'worker', time: '2026-11-17T15:48:03Z', message: 'Killing a sandbox over its memory limit', text: 'x', namespace: 'agents', pod: 'agent-pool-worker-1' }], memoryKill: { time: '2026-11-17T15:48:03Z', namespace: 'agents', pod: 'agent-pool-worker-1', limitBytes: 2147483648, current: false } }
      const html = plain(text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={actorDetail()} onOpenSubject={() => {}} /></MemoryRouter>)))
      expect(html).not.toContain('Cause, from its worker’s log')
      expect(html).toContain('A memory-limit kill attempt was recorded')
      expect(html).toContain('Substrate reported')
      expect(html).not.toContain('Raise the template’s memory limit')
    } finally {
      state.logs = before
    }
  })

  it('names what a revert drops, and asks to wait only for an upload that can still finish', () => {
    const pending = actorDetail({ recovery: { generation: 6, fidelity: 'memory', resumesWith: 'memory', resumeCondition: 'compatibleRuntime', discarded: [{ generation: 7, fidelity: 'memory', why: 'uploadPending' }] } })
    const html = text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={pending} /></MemoryRouter>))
    expect(html).toContain('A revert drops generation 7 (memory): its upload may still finish; waiting for it before reverting keeps it.')
    expect(html).toContain('To keep generation 7, wait for its upload to finish before reverting.')
    expect(html).toContain('resumes where it left off on a compatible runtime, otherwise restarts from its saved files')
    const abandoned = actorDetail({ recovery: { generation: 6, fidelity: 'memory', resumesWith: 'memory', discarded: [{ generation: 7, why: 'uploadAbandoned' }] } })
    const a = text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={abandoned} /></MemoryRouter>))
    expect(a).toContain('Substrate will never record its upload')
    expect(a).not.toContain('wait for its upload')
    const cold = actorDetail({ recovery: { resumesWith: 'cold', discarded: [] } })
    expect(text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={cold} /></MemoryRouter>))).toContain('with nothing stored, so it boots fresh')
  })

  it('says why a crashed actor has no worker and no log, and keeps its last node', () => {
    const html = text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={actorDetail()} /></MemoryRouter>))
    expect(html).toContain('Unassigned while crashed')
    expect(html).toContain('ip-10-0-4-57')
    // The last node was searched and held nothing: said plainly, with the crash time, no promise that history returns.
    expect(html).toContain('No matches in the recent log window')
    expect(plain(html)).toMatch(/Actor crashed \d+m ago/)
    expect(html).not.toContain('return when it next runs')
    expect(html).toContain('2 CPU · 2Gi')
    expect(html).toContain('2 rules · api.openai.com, *.arxiv.org')
  })

  it('shows the crash moment without implying a precisely measured state duration', () => {
    const html = plain(text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={actorDetail()} /></MemoryRouter>)))
    expect(html).toMatch(/Actor crashed \d+m ago/)
    expect(html).not.toContain('since at least')
  })

  it('shows a running actor’s last log lines', () => {
    state.logs = { actor: { atespace: 'research', name: 'a' }, state: 'running', origin: 'worker', source: 'all', scanned: 100, windowFull: false, searched: [], lines: [{ kind: 'container', time: '2026-11-17T15:48:03Z', container: 'agent', message: 'embedding batch 7/9', text: 'x', namespace: 'agents', pod: 'agent-pool-7f9c-xk2' }] }
    const d = actorDetail({ actor: { ...actorDetail().actor, state: 'running', crash: undefined, assignment: { worker: 'w', namespace: 'agent-ns', pool: 'agent-pool', pod: 'agent-pool-7f9c-xk2', node: 'ip-10-0-4-57' } }, attention: [] })
    const html = text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={d} /></MemoryRouter>))
    expect(html).toContain('embedding batch 7/9')
    expect(html).not.toContain('Crashed')
    expect(html).toContain('>agent-pool-7f9c-xk2<')
    expect(html).toMatch(/namespace (<span[^>]*>)?agent-ns/)
    expect(html).toContain('state unknown')
  })

  it('says no egress policy means outbound traffic is denied, and a denied read is unknown', () => {
    // Substrate's egress gateway refuses an actor with no policy, or with one that has no rules.
    const none = text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={actorDetail({ egress: { state: 'none', rules: 0 } })} /></MemoryRouter>))
    expect(none).toContain('No egress policy, so Substrate denies all outbound traffic')
    expect(none).not.toContain('No policy:')
    const empty = text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={actorDetail({ egress: { state: 'set', rules: 0 } })} /></MemoryRouter>))
    expect(empty).toContain('A policy with no rules, so Substrate denies all outbound traffic')
    expect(empty).not.toContain('0 rules')
    const denied = text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={actorDetail({ egress: { state: 'denied', rules: 0, message: 'permission denied' } })} /></MemoryRouter>))
    expect(denied).toContain('Substrate denied permission to read this actor’s egress policy: permission denied')
  })
})

describe('Logs for an actor on no worker', () => {
  const crashed = actorDetail().actor
  const base = { actor: { atespace: 'research', name: 'lit-review-0193' }, state: 'crashed' as const, source: 'all' as const, scanned: 0, windowFull: false }
  const render = async (logs: Parameters<typeof import('./SubstrateActorOverview')['ActorLogsBody']>[0]['logs']['data']) => {
    const { ActorLogsBody } = await import('./SubstrateActorOverview')
    return plain(text(renderToStaticMarkup(<MemoryRouter><ActorLogsBody actor={crashed} logs={{ data: logs, isLoading: false, error: null }} /></MemoryRouter>)))
  }

  it('preserves searched Pods, unread logs and external search after a zero-match result', async () => {
    const html = await render({
      ...base, origin: 'lastNode', node: 'worker-node', reasonCode: 'noMatch', windowFull: true, morePods: 2, lines: [],
      searched: [
        { namespace: 'agents', pod: 'read-worker', outcome: 'read', scanned: 20_000, windowFull: true, matched: 0 },
        { namespace: 'other', pod: 'denied-worker', outcome: 'denied', message: 'requires get pods/log in other', scanned: 0, windowFull: false, matched: 0 },
      ],
    })
    expect(html).toContain('No matching log lines')
    expect(html).toContain('Older lines may exist')
    expect(html).toContain('agents/read-worker: read, 0 matching lines')
    expect(html).toContain('other/denied-worker: requires get pods/log in other')
    expect(html).toContain('2 more worker Pods left unsearched')
    expect(html).toContain('ate.actor.name="lit-review-0193"')
  })

  it('distinguishes permission to discover worker Pods from reading their logs', async () => {
    const empty = { ...base, origin: 'lastNode' as const, node: 'worker-node', searched: [], lines: [] }
    const pods = await render({ ...empty, reasonCode: 'podsDenied' })
    expect(pods).toContain('requires list on pods')
    expect(pods).not.toContain('requires get on pods/log')
    expect(await render({ ...empty, reasonCode: 'logsDenied' })).toContain('requires get on pods/log')
  })

  it('explains when the newest lines were cut off in a zero-match search', async () => {
    const html = await render({
      ...base, origin: 'worker', windowFull: true, lines: [],
      searched: [{ namespace: 'agents', pod: 'worker', outcome: 'read', scanned: 100, windowFull: true, truncated: true, matched: 0 }],
    })
    expect(html).toContain('No matching log lines')
    expect(html).toContain('The byte limit cut off the newest lines in the worker Pod log.')
    expect(html).not.toContain('Radar scanned the newest lines')
  })

  it('never calls an earlier run’s memory-limit kill the reason for the crash in the logs', async () => {
    const html = await render({ ...base, origin: 'lastNode', node: 'node', reasonCode: 'candidates', searched: [], lines: [{ kind: 'worker', namespace: 'agents', pod: 'worker', text: 'old kill', message: 'old kill', time: '2026-11-17T12:00:00Z' }], memoryKill: { time: '2026-11-17T12:00:00Z', namespace: 'agents', pod: 'worker', limitBytes: 1024, current: false } })
    expect(html).not.toContain('that is why it crashed')
    expect(html).toContain('A memory-limit kill attempt was recorded')
    expect(html).toContain('Substrate’s crash cause is reported separately.')
  })

  it('labels lines found on the node it last ran on as candidates, naming the Pod and the crash time', async () => {
    const html = await render({ ...base, origin: 'lastNode', node: 'ip-10-0-4-57', reasonCode: 'candidates', searched: [], lines: [{ kind: 'container', time: '2026-11-17T15:48:03Z', container: 'agent', message: 'OOM', text: 'x', namespace: 'agents', pod: 'agent-pool-worker-2' }] })
    // One provenance line names the source and why these are only candidates.
    expect(html).toContain('Candidates from agents/agent-pool-worker-2 on ip-10-0-4-57, the node it last ran on, before it crashed ')
    expect(html).toContain('Substrate doesn’t record which Pod it ran in.')
    expect(html.match(/the node it last ran on/g)).toHaveLength(1)
  })

  it('marks the kill line of this crash in place, with its timing as the evidence and a way to jump to it', async () => {
    const at = (ms: number) => new Date(Date.parse(crashed.crash!.time!) + ms).toISOString()
    const kill = { kind: 'worker' as const, time: at(-1000), message: 'Killing a sandbox over its memory limit', text: 'x', namespace: 'agents', pod: 'agent-pool-worker-1', memoryLimitBytes: 2147483648 }
    const lines = [{ kind: 'container' as const, time: at(-60_000), container: 'agent', message: 'working', text: 'x', namespace: 'agents', pod: 'agent-pool-worker-1' }, kill, { kind: 'worker' as const, time: at(0), message: 'Sandbox died', text: 'x', namespace: 'agents', pod: 'agent-pool-worker-1' }]
    const html = await render({ ...base, origin: 'lastNode', node: 'n', reasonCode: 'candidates', searched: [], lines, memoryKill: { time: kill.time, pod: kill.pod, namespace: kill.namespace, limitBytes: kill.memoryLimitBytes, current: true } })
    expect(html).toMatch(/data-marked="current"[^>]*>(?:(?!<\/div>).)*Killing a sandbox over its memory limit(?:(?!<\/div>).)*memory-limit kill · 1s before this crash/)
    expect(html.match(/data-marked=/g)).toHaveLength(1)
    expect(html).toContain('Jump to line')
    // The tab refers to the kill in one short line; the cause in full is the Overview banner's.
    expect(html).toContain('Marked below: the worker’s memory-limit kill, 1s before this crash.')
    expect(html).not.toContain('that is why it crashed')
    expect(html).not.toContain('memory limit of 2Gi')
    // The line stays where it is in the log, once.
    expect(html.split('Killing a sandbox over its memory limit').length - 1).toBe(1)
  })

  it('labels an earlier run’s kill line as one, without the error rail', async () => {
    const kill = { kind: 'worker' as const, time: '2026-11-17T12:00:00Z', message: 'Killing a sandbox over its memory limit', text: 'x', namespace: 'agents', pod: 'w', memoryLimitBytes: 1024 }
    const html = await render({ ...base, origin: 'lastNode', node: 'n', reasonCode: 'candidates', searched: [], lines: [kill], memoryKill: { time: kill.time, pod: 'w', namespace: kill.namespace, limitBytes: 1024, current: false } })
    expect(html).toContain('data-marked="earlier"')
    expect(html).toContain('memory-limit kill attempt')
    expect(html).not.toContain('memory-limit kill · this crash')
    expect(html).not.toMatch(/absolute -left-2/)
  })

  it('says when a filter hides the kill record, instead of changing the filter', async () => {
    const { HiddenKillNotice, hidesWorkerRecords } = await import('./SubstrateActorPage')
    expect(hidesWorkerRecords('containers', '')).toBe(true)
    expect(hidesWorkerRecords('lifecycle', '')).toBe(true)
    expect(hidesWorkerRecords('all', 'agent')).toBe(true)
    expect(hidesWorkerRecords('all', '')).toBe(false)
    expect(hidesWorkerRecords('worker', '')).toBe(false)
    const html = text(renderToStaticMarkup(<HiddenKillNotice kill={{ current: true, time: '2026-11-17T15:46:03Z' }} crashTime="2026-11-17T15:48:03Z" onShowAll={() => {}} />))
    // What ties the hidden kill to this crash: its timing, not a bare claim of cause.
    expect(html).toContain('This view hides the worker’s record of a memory-limit kill, 2m before this crash.')
    expect(html).not.toContain('the cause of this crash')
    expect(text(renderToStaticMarkup(<HiddenKillNotice kill={{ current: true }} onShowAll={() => {}} />))).toContain('a memory-limit kill, tied to this crash.')
    expect(html).toContain('Show all sources')
    expect(text(renderToStaticMarkup(<HiddenKillNotice kill={{ current: false }} onShowAll={() => {}} />))).toContain('attempt whose tie to the crash is unconfirmed')
  })

  it('says a worker Pod that is gone in product words, never the raw API error', async () => {
    const html = await render({ ...base, state: 'running', origin: 'worker', worker: { worker: 'w', namespace: 'agents', pool: 'agent-pool', pod: 'agent-pool-worker-1' }, reasonCode: 'workerPodGone', reason: 'pods "agent-pool-worker-1" not found', searched: [], lines: [] })
    expect(html).toContain('The worker Pod agent-pool-worker-1 is gone; Substrate still lists the worker')
    expect(html).not.toContain('not found')
  })

  it('hands over the external query when the former worker logs are unavailable', async () => {
    const html = await render({ ...base, origin: 'none', reasonCode: 'nodeGone', node: 'ip-10-0-4-57', searched: [], lines: [] })
    expect(html).toContain('is gone from the cluster')
    expect(html).toContain('ate.actor.name="lit-review-0193" ate.atespace="research"')
    expect(html).not.toContain('kubectl ate logs actor lit-review-0193 -a research')
  })
})

describe('A running actor on a bad worker', () => {
  it('gives the worker banner the worker row’s next step and command', () => {
    const d = actorDetail({ actor: { ...actorDetail().actor, state: 'running', crash: undefined }, attention: [], row: actorRow({ workerImpact: { kind: 'unavailable', reading: 'Its Pod is not Ready.', nextStep: 'Find why the worker Pod is not Ready.', command: 'kubectl describe pod agent-pool-worker-0 -n radar-substrate-demo' } }) })
    const raw = renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={d} /></MemoryRouter>)
    const html = plain(text(raw))
    expect(html).toContain('Next step: Find why the worker Pod is not Ready.')
    expect(html).toContain('kubectl describe pod agent-pool-worker-0 -n radar-substrate-demo')
    // A command never wraps, inside a token or between them: it sits whole on its own line and scrolls.
    const code = /<code class="([^"]*)">([^<]*)<\/code>/.exec(raw)!
    expect(code[2]).toBe('kubectl describe pod agent-pool-worker-0 -n radar-substrate-demo')
    expect(code[1].split(' ')).toContain('whitespace-pre')
    expect(code[1].split(' ')).toContain('overflow-x-auto')
    // On its own line, after the step's sentence rather than inside it.
    expect(raw).toMatch(/Recovery steps.*?inert=.*?Target actor.*?data-command-line/)
    expect(raw).not.toContain('break-all')
  })

  it('qualifies its state chip and says what the worker means for it first', () => {
    const d = actorDetail({ actor: { ...actorDetail().actor, state: 'running', crash: undefined, assignment: { worker: 'w', namespace: 'agents', pool: 'agent-pool', pod: 'agent-pool-worker-0', node: 'n' } }, attention: [], row: actorRow({ workerImpact: { kind: 'unavailable', reading: 'Substrate still records it running, but its worker Pod is not Ready.', nextStep: 'x', command: 'y' } }) })
    const before = state.logs
    try {
      const line = (secondsAgo: number) => ({ kind: 'container' as const, time: new Date(Date.now() - secondsAgo * 1000).toISOString(), container: 'agent', message: 'Tool call', text: 'x', namespace: 'agents', pod: 'agent-pool-worker-0' })
      const logs = { actor: { atespace: 'research', name: 'a' }, state: 'running' as const, origin: 'worker' as const, source: 'all' as const, scanned: 10, windowFull: false, searched: [] }
      const render = () => plain(text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={d} /></MemoryRouter>)))

      state.logs = { ...logs, lines: [line(12)] }
      const html = render()
      expect(html).toContain('Worker unavailable')
      // The recorded state and the time of its last line: a past line, never a claim that it runs now.
      expect(html).toContain('Recorded as running; its last log line was 12s ago.')
      expect(html).not.toContain('still running')
      expect(html).not.toContain('may not be serving')

      state.logs = { ...logs, lines: [line(20 * 60)] }
      expect(render()).toContain('Recorded as running; its last log line was 20m ago, so it may not be serving.')

      state.logs = { ...logs, lines: [] }
      expect(render()).toContain('Recorded as running; Radar found no output from it in the worker’s log, so it may not be serving.')
    } finally {
      state.logs = before
    }
  })
})

describe('A worker banner’s visible part', () => {
  it('shows the cause and the next step, and folds the mechanics under Details', () => {
    const reading = 'Its worker Pod is not Ready. It places no new actors there and still records this actor as running. If the Pod is deleted, Substrate marks it crashed.'
    const d = actorDetail({ actor: { ...actorDetail().actor, state: 'running', crash: undefined }, attention: [], row: actorRow({ workerImpact: { kind: 'unavailable', reading, nextStep: 'Find why the worker Pod is not Ready.', command: 'kubectl describe pod w' } }) })
    const html = plain(text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={d} /></MemoryRouter>)))
    const details = html.indexOf('Details')
    expect(html.indexOf('Its worker Pod is not Ready. Recorded as running')).toBeGreaterThan(-1)
    expect(html.indexOf('Next step: Find why the worker Pod is not Ready.')).toBeLessThan(details)
    expect(html.indexOf('If the Pod is deleted, Substrate marks it crashed.')).toBeGreaterThan(details)
  })
})

describe('Needs attention rows', () => {
  // The words a reader sees, tags apart: links and chips sit inside sentences.
  const words = (html: string) => text(html).replace(/<[^>]+>/g, '')

  it('folds each crash group’s known remedy and leaves the concentration visible', async () => {
    const { SubstrateAttentionList } = await import('./SubstrateAttentionList')
    const row = { ...poolShortRow, rule: 'crashedActors' as const, count: 14, nextStep: 'Fix the cause Substrate’s crash message names, then revert each actor.', command: 'kubectl ate revert actor <name> -a <atespace>', groups: [
      { subject: { kind: 'ActorTemplate' as const, atespace: 'research', name: 'langgraph-research' }, count: 11, cause: 'memoryLimit' as const, nextStep: 'Create a template with a higher memory limit. Revert the actors, update their templates once suspended, then resume.', command: 'kubectl ate revert actor <name> -a <atespace>', thenCommand: 'kubectl ate update actor <name> -a <atespace> --template <new-template>' },
      { subject: { kind: 'ActorTemplate' as const, atespace: 'code-review', name: 'claude-code-gvisor' }, count: 2 },
      { subject: { kind: 'ActorTemplate' as const, atespace: 'sandbox-dev', name: 'mcp-browser' }, count: 1, cause: 'memoryLimit' as const, nextStep: 'Create a template with a higher memory limit. Revert the actors, update their templates once suspended, then resume.', command: 'kubectl ate revert actor <name> -a <atespace>', thenCommand: 'kubectl ate update actor <name> -a <atespace> --template <new-template>' },
    ] }
    const raw = renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={[row]} onOpen={() => {}} /></MemoryRouter>)
    const html = words(raw)
    const details = html.indexOf('Details')
    // The concentration stays visible. The known cause and its command sit inside Details.
    expect(html).toContain('Next step for 12 killed over their memory limit, 11 on research / langgraph-research and 1 on sandbox-dev / mcp-browser: Create a template with a higher memory limit')
    expect(html.indexOf('Next step for 12 killed')).toBeGreaterThan(details)
    expect(html.split('Create a template with a higher memory limit').length - 1).toBe(1)
    // The rest collapse to one line with a route to them; "include": a mixed template's crashes may include memory kills.
    expect(html).toContain('The other 2 include crashes for other reasons: view crashes on this template →')
    expect(html).not.toContain('not all over a memory limit')
    expect(html.indexOf('The other 2 include crashes')).toBeGreaterThan(details)
    // Their general step, and which templates the cause's step covers, wait under Details, never with a command for all 14.
    expect(html).toContain('For the other 2, on code-review / claude-code-gvisor (2): Fix the cause Substrate’s crash message names, then revert each actor.')
    expect(html.indexOf('For the other 2, on')).toBeGreaterThan(details)
    // The step's own line names its templates, so Details doesn't list them again.
    expect(html).not.toContain('Killed over their memory limit:')
    expect(html.indexOf('kubectl ate revert actor')).toBeLessThan(html.indexOf('kubectl ate update actor'))
    expect(raw.match(/aria-label="Copy command"/g)).toHaveLength(2)
    // Concentration, not cause.
    expect(html).toContain('11 of the 14 use template research / langgraph-research')
    expect(html.indexOf('11 of the 14')).toBeLessThan(details)
    expect(html).not.toMatch(/from one template|caused/)
  })

  it('names a remedy’s templates on its line up to two, and counts more, listing them under Details', async () => {
    const { SubstrateAttentionList } = await import('./SubstrateAttentionList')
    const memory = { cause: 'memoryLimit' as const, nextStep: 'Revert them.', command: 'kubectl ate revert actor <name> -a <atespace>' }
    const row = { ...poolShortRow, rule: 'crashedActors' as const, count: 9, nextStep: 'Fix the cause.', groups: [
      { subject: { kind: 'ActorTemplate' as const, atespace: 'a', name: 'one' }, count: 5, ...memory },
      { subject: { kind: 'ActorTemplate' as const, atespace: 'b', name: 'two' }, count: 2, ...memory },
      { subject: { kind: 'ActorTemplate' as const, atespace: 'c', name: 'three' }, count: 1, ...memory },
      { subject: { kind: 'ActorTemplate' as const, atespace: 'd', name: 'mixed' }, count: 1 },
    ] }
    const html = words(renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={[row]} onOpen={() => {}} /></MemoryRouter>))
    const details = html.indexOf('Details')
    expect(html).toContain('Next step for 8 killed over their memory limit, on 3 templates: Revert them.')
    expect(html.indexOf('Killed over their memory limit: a / one (5), b / two (2) and c / three (1)')).toBeGreaterThan(details)
    expect(html).toContain('The other one crashed for another reason')
  })

  it('says how long a row’s condition has held as a lower bound, never "since … ago"', async () => {
    const { SubstrateAttentionList } = await import('./SubstrateAttentionList')
    const html = words(renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={[{ ...poolShortRow, since: minutesAgo(60) }]} onOpen={() => {}} /></MemoryRouter>))
    expect(html).toContain('for at least 1h')
    expect(html).not.toMatch(/since \S+ ago/)
  })

  it('puts a row’s command on its own line under the step, never inside the sentence', async () => {
    const { SubstrateAttentionList } = await import('./SubstrateAttentionList')
    const raw = renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={[{ ...poolShortRow, nextStep: 'Revert each.', command: 'kubectl ate revert actor <name> -a <atespace>' }]} onOpen={() => {}} /></MemoryRouter>)
    expect(raw).toMatch(/Revert each\.<div [^>]*data-command-line[^>]*><span[^>]*><code class="[^"]*">kubectl ate revert actor &lt;name&gt; -a &lt;atespace&gt; --kubeconfig [^<]+<\/code>/)
    // The fill-in hint follows the chip, inside the same line.
    expect(raw).toMatch(/<\/code>.*?<\/span><span[^>]*>fill in &lt;name&gt;, &lt;atespace&gt;<\/span><\/div>/)
  })

  it('folds a crash row’s "Latest" provenance under Details, and sends several other templates there too', async () => {
    const { SubstrateAttentionList } = await import('./SubstrateAttentionList')
    const opened: unknown[] = []
    const row = { ...poolShortRow, rule: 'crashedActors' as const, count: 15, reading: 'Latest: research / lit-review-0193. Substrate’s message: killed for exceeding its memory limit', nextStep: 'Fix the cause.', groups: [
      { subject: { kind: 'ActorTemplate' as const, atespace: 'research', name: 'lg' }, count: 12, cause: 'memoryLimit' as const, nextStep: 'Revert them.', command: 'kubectl ate revert actor <name> -a <atespace>' },
      { subject: { kind: 'ActorTemplate' as const, atespace: 'code', name: 'cc' }, count: 2 },
      { subject: { kind: 'ActorTemplate' as const, atespace: 'support', name: 'adk' }, count: 1 },
    ] }
    const html = words(renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={[row]} onOpen={(x) => opened.push(x)} /></MemoryRouter>))
    const details = html.indexOf('Details')
    expect(html.indexOf('Latest: research / lit-review-0193.')).toBeGreaterThan(details)
    // No one filter covers two templates: the line opens Details, where each links to its actors.
    expect(html).toContain('Next step for 12 killed over their memory limit, on research / lg: Revert them.')
    expect(html).toContain('The other 3 include crashes for other reasons: see Details')
    expect(html).not.toContain('show them →')
    expect(html.indexOf('For the other 3, on code / cc (2) and support / adk (1)')).toBeGreaterThan(details)
    // A template with one crash in the rest is that crash: not a memory-limit kill, said without "all".
    const single = { ...row, count: 13, groups: [row.groups[0], row.groups[2]] }
    expect(words(renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={[single]} onOpen={(x) => opened.push(x)} /></MemoryRouter>))).toContain('The other one crashed for another reason: view crashes on this template →')
  })

  it('links each crash group to its crashed actors', async () => {
    const { SubstrateAttentionList } = await import('./SubstrateAttentionList')
    const opened: unknown[] = []
    const row = { ...poolShortRow, rule: 'crashedActors' as const, count: 3, subject: { kind: 'Actors' as const, filter: { state: 'crashed' } }, groups: [
      { subject: { kind: 'ActorTemplate' as const, atespace: 'research', name: 'lg' }, count: 2, cause: 'memoryLimit' as const, nextStep: 'Revert them.', command: 'kubectl ate revert actor <name> -a <atespace>' },
      { subject: { kind: 'ActorTemplate' as const, atespace: 'code', name: 'cc' }, count: 1 },
    ] }
    const html = renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={[row]} onOpen={(s) => opened.push(s)} /></MemoryRouter>)
    expect(html).toMatch(/<button[^>]*>research \/ lg<\/button>/)
    expect(html).toMatch(/<button[^>]*>code \/ cc<\/button>/)
  })

  it('gives crashes that share one remedy that remedy once, with its command', async () => {
    const { SubstrateAttentionList } = await import('./SubstrateAttentionList')
    const step = 'Revert the actors, move them to a template with more memory and identical volumes, mounts and snapshot location, then resume.'
    const cmd = 'kubectl ate revert actor <name> -a <atespace>'
    const row = { ...poolShortRow, rule: 'crashedActors' as const, count: 3, nextStep: step, command: cmd, groups: [
      { subject: { kind: 'ActorTemplate' as const, atespace: 'a', name: 'one' }, count: 2, cause: 'memoryLimit' as const, nextStep: step, command: cmd },
      { subject: { kind: 'ActorTemplate' as const, atespace: 'a', name: 'two' }, count: 1, cause: 'memoryLimit' as const, nextStep: step, command: cmd },
    ] }
    const html = plain(text(renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={[row]} /></MemoryRouter>)))
    expect(html.split(step).length - 1).toBe(1)
    expect(html).toContain(`Next step: ${step}`)
    expect(html).not.toContain('For the other')
  })

  it('shows a memory-limit remedy’s two commands on their own lines, the revert then the template update', async () => {
    const { SubstrateAttentionList } = await import('./SubstrateAttentionList')
    const step = 'Revert the actors, move them to a template with more memory and identical volumes, mounts and snapshot location, then resume. Snapshots may keep only volumes.'
    const move = 'kubectl ate update actor <name> -a <atespace> --template <new-template>'
    const revert = 'kubectl ate revert actor <name> -a <atespace>'
    const memory = { cause: 'memoryLimit' as const, nextStep: step, command: revert, thenCommand: move }
    const commands = (raw: string) => [...raw.matchAll(/<code class="[^"]*">([^<]*)<\/code>/g)].map((m) => m[1].replace(/&lt;/g, '<').replace(/&gt;/g, '>'))
    // Every crash a memory-limit kill: the row's own step.
    const all = { ...poolShortRow, rule: 'crashedActors' as const, count: 3, nextStep: step, command: revert, thenCommand: move, groups: [{ subject: { kind: 'ActorTemplate' as const, atespace: 'a', name: 'one' }, count: 3, ...memory }] }
    let raw = renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={[all]} /></MemoryRouter>)
    expect(commands(raw)).toEqual([revert + targetFlags, move + targetFlags])
    expect(raw.match(/data-command-line/g)).toHaveLength(2)
    // What the move drops is in the step itself, ahead of both commands.
    expect(words(raw).indexOf('may keep only volumes')).toBeLessThan(words(raw).indexOf('kubectl ate revert'))
    // Split by remedy: the memory groups' step carries both; the rest's general step carries neither.
    const split = { ...poolShortRow, rule: 'crashedActors' as const, count: 4, nextStep: 'Fix the cause.', command: revert, groups: [
      { subject: { kind: 'ActorTemplate' as const, atespace: 'a', name: 'one' }, count: 3, ...memory },
      { subject: { kind: 'ActorTemplate' as const, atespace: 'b', name: 'mixed' }, count: 1 },
    ] }
    raw = renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={[split]} onOpen={() => {}} /></MemoryRouter>)
    expect(commands(raw)).toEqual([revert + targetFlags, move + targetFlags])
  })

  it('reads a link’s worker-impact filter and lets it be cleared', () => {
    state.actors = actors()
    const html = screen('/substrate/actors?worker=agent-pool-worker-2&impact=restarted')
    expect(state.lastQuery?.impact).toBe('restarted')
    expect(html).toContain('Sandbox lost')
    screen('/substrate/actors?impact=bogus')
    expect(state.lastQuery?.impact).toBeUndefined()
  })

  it('shows every critical row before the fold, so lost sandboxes are never folded under warnings', async () => {
    const { SubstrateAttentionList } = await import('./SubstrateAttentionList')
    const row = (i: number, severity: 'critical' | 'warning') => ({ ...poolShortRow, id: `r${i}`, severity, title: `row ${i}` })
    const rows = [row(1, 'critical'), row(2, 'critical'), row(3, 'critical'), row(4, 'critical'), row(5, 'warning'), row(6, 'warning')]
    const html = text(renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={rows} /></MemoryRouter>))
    expect(html).toContain('Show 2 more')
  })

  it('shows a row’s cause in one sentence and its mechanics under Details, a worker row’s too', async () => {
    const { SubstrateAttentionList } = await import('./SubstrateAttentionList')
    const row = {
      id: 'workerRestarting:w', rule: 'workerRestarting' as const, severity: 'critical' as const,
      title: '3 actors lost their sandboxes when agent-pool-worker-2 restarted',
      reading: 'They may still show running until Substrate reconciles the worker and marks them crashed. 3 actors ran under an earlier process of the worker, replaced at epoch 4; Substrate has observed epoch 3.',
      nextStep: 'Revert each to its newest stored generation now.', command: 'kubectl ate revert actor <name> -a <atespace>',
      subject: { kind: 'Actors' as const, filter: { worker: 'agent-pool-worker-2', impact: 'restarted' } }, count: 3,
    }
    const html = words(renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={[row]} /></MemoryRouter>))
    const details = html.indexOf('Details')
    // The qualifier stays in the visible line.
    expect(html.indexOf('They may still show running until Substrate reconciles the worker and marks them crashed.')).toBeLessThan(details)
    expect(html.indexOf('Next step: Revert each')).toBeGreaterThan(details)
    expect(html.indexOf('replaced at epoch 4')).toBeGreaterThan(details)
  })

  it('colours each row by its severity, alert orange between critical and warning', async () => {
    const { SubstrateAttentionList } = await import('./SubstrateAttentionList')
    const { toneTextClass } = await import('@skyhook-io/k8s-ui')
    const rows = (['critical', 'alert', 'warning'] as const).map((severity, i) => ({ ...poolShortRow, id: `r${i}`, severity, title: `row ${severity}` }))
    const html = renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={rows} /></MemoryRouter>)
    for (const [severity, tone] of [['critical', 'unhealthy'], ['alert', 'alert'], ['warning', 'degraded']] as const) {
      expect(html).toMatch(new RegExp(`data-severity="${severity}".*?class="[^"]*${toneTextClass(tone)}"[^>]*>.*?row ${severity}</div>`))
    }
  })

  it('shows the next step once, with its command as a chip, and the reading’s first sentence whole', async () => {
    const { SubstrateAttentionList } = await import('./SubstrateAttentionList')
    const row = { ...poolShortRow, reading: 'Substrate places no new actors on 2 of its workers. Kubernetes reports the pool scaling.', nextStep: 'Read the worker’s log.', command: 'kubectl logs -n agents agent-pool-worker-0' }
    const html = plain(text(renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={[row]} /></MemoryRouter>)))
    expect(html).toContain('Substrate places no new actors on 2 of its workers.')
    expect(html.match(/Next step:/g)).toHaveLength(1)
    expect(html).toContain('kubectl logs -n agents agent-pool-worker-0')
    expect(html).toContain('aria-label="Copy command"')
    expect(html).not.toContain('fill in')
  })

  it('says which parts of a fleet row’s command to fill in', async () => {
    const { SubstrateAttentionList } = await import('./SubstrateAttentionList')
    const row = { ...poolShortRow, command: 'kubectl ate update actor <name> -a <atespace> --template <new-template>' }
    const html = plain(text(renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={[row]} /></MemoryRouter>)))
    expect(html).toContain('fill in &lt;name&gt;, &lt;atespace&gt;, &lt;new-template&gt;')
  })

  it('shows a worker problem’s actors under it, linked, not as rows of their own', async () => {
    const { SubstrateAttentionList } = await import('./SubstrateAttentionList')
    const row = {
      id: 'workerUnavailable:w', rule: 'workerUnavailable' as const, severity: 'critical' as const,
      title: 'Worker agent-pool-worker-0 has been unavailable for at least 1h', reading: 'Substrate places no new actors on it, and 6 actors are still assigned.', nextStep: 'x',
      subject: { kind: 'Worker' as const, namespace: 'ns', name: 'agent-pool-worker-0' }, count: 6,
      sample: [{ atespace: 'a', name: 'one' }, { atespace: 'a', name: 'two' }],
    }
    const raw = text(renderToStaticMarkup(<MemoryRouter><SubstrateAttentionList rows={[row]} onOpen={() => {}} /></MemoryRouter>))
    const html = plain(raw)
    // The consequence leads. The assignment links sit inside Details.
    expect(html).toContain('Substrate places no new actors on it, and 6 actors are still assigned.')
    expect(html).toContain('View all actors assigned to this worker →')
    expect(html).toContain('Actors on it:')
    expect(html).toContain('>one<')
    expect(html).toContain('view all assignments →')
  })
})

const helper = { namespace: 'kagent', name: 'k8s-helper' }
const helperSession = (overrides: Partial<KagentAgentAttribution> = {}) =>
  actorRow({ atespace: 'kagent', name: 'session-01a1faa2-b3e3-7dd3-ae2d-3114122d4291', template: { atespace: 'kagent', name: 'k8s-helper-aa5e9426eb2e' }, state: 'suspended', reason: undefined,
    kagent: { sessionId: '01a1faa2-b3e3-7dd3-ae2d-3114122d4291', kind: 'agentSession', agent: helper, revision: 'aa5e9426eb2ead1c0f65f5c97cf535a9f41038ecd7f8f2b9a7ecc6d925987f40', newSessions: true, desired: true, ...overrides } })

describe('kagent sessions in the Actors list', () => {
  it('shows the Agent column only where kagent is served, naming exact Agents and why the others are none', () => {
    state.kagentSupport = 'supported'
    state.actors = actors()
    expect(plain(screen())).not.toContain('kagent Agent')
    state.actors = actors({ kagentAgents: { state: 'full' }, rows: [
      helperSession(),
      actorRow({ atespace: 'kagent', name: 'session-9b2d6c1e-4f3a-4e8b-9c7d-1a2b3c4d5e6f', kagent: { sessionId: '9b2d6c1e-4f3a-4e8b-9c7d-1a2b3c4d5e6f', kind: 'sandbox' } }),
      actorRow({ atespace: 'kagent', name: 'session-2c4e6a8b-0d1f-4a3b-8c5d-7e9f0a1b2c3d', kagent: { sessionId: '2c4e6a8b-0d1f-4a3b-8c5d-7e9f0a1b2c3d', kind: 'unattributed', reason: 'earlierRevision', candidates: [helper] } }),
      actorRow({ name: 'lit-0201' }),
    ] })
    const raw = screen()
    const html = plain(raw)
    expect(html).toContain('kagent Agent')
    // The Agent's namespace is the atespace under the actor's name, so the cell names the Agent alone.
    expect(raw).toMatch(/>helper<\/span>/)
    expect(html).not.toContain('kagent/k8s-helper')
    expect(html).toContain('kagent sandbox')
    expect(html).toContain('earlier revision')
    // A session's actor reads as its short id, not session-<uuid> over four lines.
    expect(html).toContain('session …122d4291')
    expect(html.replace(/<[^>]+>/g, '')).not.toContain('session-01a1faa2-b3e3')
    expect(raw).toContain('aria-label="Open actor session-01a1faa2-b3e3-7dd3-ae2d-3114122d4291"')
    // A hint names the Agent only in the hover, never in the cell.
    state.actors = actors({ kagentAgents: { state: 'full' }, rows: [
      actorRow({ atespace: 'kagent', name: 'session-2c4e6a8b-0d1f-4a3b-8c5d-7e9f0a1b2c3d', template: { atespace: 'kagent', name: 'k8s-helper-0123456789ab' }, kagent: { sessionId: '2c4e6a8b-0d1f-4a3b-8c5d-7e9f0a1b2c3d', kind: 'unattributed', reason: 'earlierRevision', candidates: [helper] } }),
    ] })
    expect(screen()).not.toMatch(/>helper<\/span>/)

    // Proven earlier revisions name the Agent, with a note.
    state.actors = actors({ kagentAgents: { state: 'full' }, rows: [helperSession({ earlierRevision: true, newSessions: false, desired: false, revision: '0123456789ab' })] })
    const earlier = screen()
    expect(earlier).toMatch(/>helper<\/span>/)
    expect(plain(earlier)).toContain('earlier revision')
  })

  it('sends the agent and kagent filters only to a Radar that serves them', () => {
    state.actors = actors({ kagentAgents: { state: 'full' }, rows: [helperSession()] })
    state.kagentSupport = 'supported'
    expect(plain(screen())).toContain('Any kagent link')
    screen('/substrate/actors?agent=kagent%2Fk8s-helper&kagent=unattributed')
    expect(state.lastQuery).toMatchObject({ agent: 'kagent/k8s-helper', kagent: 'unattributed' })
    expect(state.queryEnabled).toBe(true)

    // An older Radar would ignore them and list every actor under the filter's name: nothing is asked.
    state.kagentSupport = 'unsupported'
    const html = plain(screen('/substrate/actors?agent=kagent%2Fk8s-helper'))
    expect(state.lastQuery?.agent).toBeUndefined()
    expect(state.queryEnabled).toBe(false)
    expect(html).toContain('needs a newer Radar')
    state.kagentSupport = 'supported'
  })

  it('names the Agent in the filter chip', () => {
    state.actors = actors({ kagentAgents: { state: 'full' }, rows: [helperSession()] })
    expect(plain(screen('/substrate/actors?agent=kagent%2Fk8s-helper'))).toContain('kagent Agent: kagent/k8s-helper')
  })
})

describe('kagent session on the actor page', () => {
  const session = '01a1faa2-b3e3-7dd3-ae2d-3114122d4291'
  const page = (kagent?: NonNullable<ReturnType<typeof actorRow>['kagent']>) => {
    const d = actorDetail()
    const detail = { ...d, actor: { ...d.actor, atespace: 'kagent', name: `session-${session}`, kagent: { sessionId: session } }, row: { ...d.row, kagent }, attention: [] }
    return plain(text(renderToStaticMarkup(<MemoryRouter><SubstrateActorOverview detail={detail} onOpenSubject={() => {}} /></MemoryRouter>)))
  }

  it('names the session and its Agent, says the chat isn’t visible, and names the Agent in the recovery step', () => {
    const html = page({ sessionId: session, kind: 'agentSession', agent: helper, revision: 'aa5e9426eb2e', newSessions: true, desired: true })
    expect(html).toContain('session …122d4291')
    expect(html).toContain('kagent/k8s-helper')
    expect(html).toContain('Conversation outcome: not visible to Radar')
    expect(html).toContain('This actor is a session of kagent Agent kagent/k8s-helper. Recover it through kagent (its RevertSession API')
  })

  it('says a session on a proven earlier revision is the Agent’s, on an older revision', () => {
    const html = page({ sessionId: session, kind: 'agentSession', agent: helper, earlierRevision: true, revision: 'aa5e9426eb2e' })
    expect(html).toContain('kagent/k8s-helper')
    expect(html).toContain('on an earlier revision (aa5e9426eb2e) than the one new sessions start on')
  })

  it('says in words why a session is tied to no Agent', () => {
    expect(page({ sessionId: session, kind: 'unattributed', reason: 'agentNotReadable' })).toContain('Radar didn’t read kagent Agents in namespace kagent (not read).')
    expect(page({ sessionId: session, kind: 'unattributed', reason: 'earlierRevision', candidates: [helper] })).toContain('named for kagent/k8s-helper, but for neither of its current revisions')
    // Without attribution (an older Radar), the session still shows, with kagent's step.
    const older = page(undefined)
    expect(older).toContain('session …122d4291')
    expect(older).toContain('This actor looks like a kagent session.')
  })
})

describe('kagent filters where the Agents weren’t read', () => {
  it('says the count is a lower bound and why, rather than that nothing matches', () => {
    state.kagentSupport = 'supported'
    for (const [agents, why] of [[{ state: 'denied' as const }, 'you can’t list them'], [{ state: 'syncing' as const }, 'still syncing']] as const) {
      state.actors = actors({ coverage: { state: 'full', count: 4 }, total: 0, counts: undefined, rows: [], kagentAgents: agents, kagentUnread: ['kagent'] })
      const html = plain(screen('/substrate/actors?agent=kagent%2Fk8s-helper'))
      expect(html).toContain(`Radar couldn’t read kagent Agents in kagent (${why}), so a session there could be any Agent’s`)
      expect(html).toContain('No actors match where Radar could read kagent’s Agents; it couldn’t read them in kagent.')
      expect(html).not.toContain('No actors match.')
    }
  })

  it('reads a non-empty total as at least', () => {
    state.actors = actors({ coverage: { state: 'full', count: 4 }, total: 1, rows: [helperSession()], kagentAgents: { state: 'partial', allowedNamespaces: ['research'] }, kagentUnread: ['kagent'] })
    expect(plain(screen('/substrate/actors?kagent=agentSession'))).toContain('of at least 1')
  })

  it('keeps a way to clear a link’s kagent filter on a Radar that can’t apply it', () => {
    state.kagentSupport = 'unsupported'
    const html = plain(screen('/substrate/actors?kagent=unattributed'))
    expect(html).toContain('kagent: Not tied to an Agent')
    expect(html).toContain('Clear kagent filters')
    state.kagentSupport = 'supported'
  })

  it('wraps a long Agent name after its hyphens, never mid-word', () => {
    state.actors = actors({ kagentAgents: { state: 'full' }, rows: [helperSession({ agent: { namespace: 'kagent', name: 'spike-edit-agent' } })] })
    const raw = screen()
    expect(raw).toMatch(/>spike-<\/span>/)
    expect(raw).toMatch(/>edit-<\/span>/)
  })
})

describe('kagent filters while support is unknown', () => {
  it('says it is checking while capabilities load, and offers to clear once the check fails', () => {
    state.kagentSupport = 'unknown'
    state.kagentUpgrade = null
    let html = plain(screen('/substrate/actors?agent=kagent%2Fk8s-helper'))
    expect(state.queryEnabled).toBe(false)
    expect(html).toContain('Checking whether this Radar supports kagent filters…')
    expect(html).not.toContain('Clear kagent filters')

    state.kagentUpgrade = { feature: 'kagent Agent sessions in Agent Substrate' }
    html = plain(screen('/substrate/actors?agent=kagent%2Fk8s-helper'))
    expect(html).toContain('Radar couldn’t check whether this Radar supports kagent filters')
    expect(html).toContain('Clear kagent filters')
    state.kagentSupport = 'supported'
    state.kagentUpgrade = null
  })
})
