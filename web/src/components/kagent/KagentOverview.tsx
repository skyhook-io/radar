import { Link, useLocation } from 'react-router-dom'
import { FoldSection, WorkspaceProblemCallout, toneTextClass } from '@skyhook-io/k8s-ui'
import type { KagentRef, KagentWorkspace } from '../../api/kagent'
import { useRadarFeature } from '../../api/client'
import { withCrossViewParams } from '../../utils/navigation'
import { substrateActorsPath } from '../substrate/routes'
import { KagentAgentsTable } from './KagentLists'
import {
  countText,
  changeText,
  findingProblem,
  KagentCountValue,
  KagentName,
  consumersText,
  effectText,
  refKey,
  refName,
  KagentRuntimeRead,
  type KagentRuntime,
} from './shared'

function messagePreview(line: string) {
  const limit = 160
  if (line.length <= limit) return line

  const headLimit = 64
  const separator = ' … '
  const head = line.slice(0, headLimit)
  const tail = line.slice(-(limit - headLimit - separator.length))
  const headBoundary = head.lastIndexOf(': ')
  const tailBoundary = tail.indexOf(': ')
  const start = headBoundary >= 24 ? head.slice(0, headBoundary) : head
  const end = tailBoundary >= 0 && tailBoundary < 20 ? tail.slice(tailBoundary + 2) : tail
  return `${start.trimEnd()}${separator}${end.trimStart()}`
}

export function KagentAttention({ data, onOpen, agent }: { data: KagentWorkspace; onOpen: (ref: KagentRef) => void; agent?: KagentRef }) {
  const byId = new Map(data.findings.map((f) => [f.id, f]))
  const readings = new Map([...data.agents, ...data.models, ...data.mcpServers].map((o) => [refKey(o.ref), o.reading]))
  const foldedByLead = new Map<string, typeof data.findings>()
  for (const group of data.groups)
    for (const folded of group.folded ?? []) {
      const finding = byId.get(folded.finding)
      if (!finding) continue
      const rows = foldedByLead.get(folded.under) ?? []
      rows.push(finding)
      foldedByLead.set(folded.under, rows)
    }
  const references = data.agents.find((a) => agent && refKey(a.ref) === refKey(agent))?.references
  const groups = data.groups.filter(
    (g) =>
      !agent ||
      [...g.findings, ...(g.folded?.map((f) => f.finding) ?? [])].some((id) => {
        const f = byId.get(id)
        return (
          f &&
          (refKey(f.subject) === refKey(agent) ||
            references?.some((r) => refKey(r.target) === refKey(f.subject) && (f.reason !== 'KagentDependencyNotPermitted' || r.state === 'notPermitted')) ||
            f.affects?.agents.some((a) => refKey(a.agent) === refKey(agent)))
        )
      }),
  )
  const ordered = [...groups].sort((a, b) => {
    const priority = (g: typeof a) => (g.severity === 'critical' ? 0 : g.findings.some((id) => byId.get(id)?.affects?.count) ? 1 : 2)
    return priority(a) - priority(b)
  })
  if (!ordered.length) return agent ? null : <p className="text-sm text-theme-text-secondary">{data.counts.findings.lowerBound ? 'Nothing in what Radar can read needs attention.' : 'Nothing needs attention.'}</p>
  const renderGroup = (g: (typeof ordered)[number]) => (
    <div key={g.id} className="space-y-2">
      {g.secret && (agent?.kind !== 'ModelConfig' || g.findings.length > 1) && (
        <p className="mb-2 text-sm font-medium text-theme-text-primary">
          {g.findings.length > 1 ? 'Shared API key Secret' : 'API key Secret'}:{' '}
          <span className="font-mono text-xs">{refName(g.secret)}</span>
        </p>
      )}
      {g.findings.map((id) => {
        const finding = byId.get(id)
        if (!finding) return null
        const problem = {
          ...findingProblem(finding, readings),
          ...(g.severity === 'critical' ? { tone: 'unhealthy' as const } : {}),
        }
        const folded = foldedByLead.get(id) ?? []
        const messages = [...new Set([problem.rawDetail, ...folded.map((f) => readings.get(refKey(f.subject))?.message)].map((message) => message?.trim()).filter(Boolean))]
        const message = messages.join('\n')
        const [firstLine, ...remainingLines] = message.split(/\r?\n/)
        const preview = messagePreview(firstLine)
        const rawDetail = preview !== firstLine || remainingLines.some((line) => line.trim()) ? message : undefined
        const impact = finding.affects
        return <WorkspaceProblemCallout
          key={id}
          rootKind="kagent"
          subjectFirst
          preserveRawDetailLineBreaks
          hideOrigin
          subjectIsSelf={!!agent && refKey(agent) === refKey(finding.subject)}
          onNavigate={r => onOpen({ ...r, group: r.group ?? '' })}
          problem={{ ...problem, rawDetail }}
          action={<>
            {preview && <p className="mt-1 break-words text-xs text-theme-text-secondary">{preview}</p>}
            {impact && impact.count > 0 && (
              <div className="w-full text-xs text-theme-text-secondary">
                <p>Affects {consumersText(impact)}:</p>
                <ul className="mt-1 flex flex-wrap gap-x-4 gap-y-1">{impact.agents.slice(0, 8).map(a => <li key={refKey(a.agent)} className="flex flex-wrap items-baseline gap-x-2"><KagentName object={a.agent} onOpen={onOpen} /><span>{a.agent.namespace} · {effectText(a.effect)}{folded.some(f => refKey(f.subject) === refKey(a.agent) && f.reason === 'KagentNoPreparedRevision') ? ' · no session can start' : ''}</span></li>)}</ul>
                {impact.count > 8 && <p>and {impact.count - 8} more Agents.</p>}
              </div>
            )}
          </>}
        />
      })}
    </div>
  )
  const unused = ordered.filter((g) => !agent && g.severity !== 'critical' && g.findings.every((id) => byId.get(id)?.affects?.count === 0))
  const unusedIds = new Set(unused.map((g) => g.id))
  const active = ordered.filter((g) => !unusedIds.has(g.id))
  const incomplete = unused.some((g) => g.findings.some((id) => byId.get(id)?.affects?.lowerBound))
  const unusedSubjects = new Map(
    unused
      .flatMap((g) => g.findings)
      .flatMap((id) => {
        const f = byId.get(id)
        return f ? [[refKey(f.subject), f.subject] as const] : []
      }),
  )
  const unusedKinds = [...unusedSubjects.values()]
  const unusedCounts = [
    ['RemoteMCPServer', 'MCP server'],
    ['ModelConfig', 'model'],
    ['Agent', 'Agent'],
  ]
    .flatMap(([kind, label]) => {
      const n = unusedKinds.filter((ref) => ref.kind === kind).length
      return n ? [`${n} ${label}${n === 1 ? '' : 's'}`] : []
    })
    .join(', ')
  return (
    <div className="space-y-3">
      {active.map(renderGroup)}
      {unused.length > 0 && (
        <FoldSection
          title={unusedCounts}
          summary={incomplete ? 'no Agent consumers seen — may be staged' : 'no Agent uses — may be staged'}
          attention={false}
        >
          <div className="space-y-3">{unused.map(renderGroup)}</div>
        </FoldSection>
      )}
    </div>
  )
}
export function KagentOverview({
  data,
  runtime,
  onOpen,
  namespaces = [],
}: {
  namespaces?: string[]
  data: KagentWorkspace
  runtime: KagentRuntime
  onOpen: (ref: KagentRef) => void
}) {
  const { search } = useLocation()
  const sessionFeature = useRadarFeature('kagentWorkspace')
  const states = data.counts.agentsByLatestChange
  const bound = data.counts.agents.lowerBound
  const unread = (key: 'agents' | 'models' | 'mcpServers') => ['denied', 'uncached', 'syncing', 'error'].includes(data.coverage[key].state)
  const credentialProblems = {
    n: new Set(data.findings.filter((f) => f.reason === 'KagentAPIKeySecretMissing').map((f) => refKey(f.subject))).size,
    lowerBound: data.counts.models.lowerBound,
  }
  const rows = runtime.rows
  const runtimePartial = runtime.lowerBound || !runtime.completePage || rows.some((r) => !r.complete)
  const totalSessions = rows.reduce((n, r) => n + r.sessions.total, 0)
  const scope = namespaces.join(',')
  const actorsPath = (kagent: 'agentSession' | 'sessions', state?: 'crashed') =>
    withCrossViewParams(substrateActorsPath({ kagent, atespaces: scope, state, namespaces: scope }), search)
  const cardClass = 'block rounded-xl border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm hover:bg-theme-hover'
  const numberClass = 'block text-2xl font-semibold tabular-nums'
  const sessionCount = <>
    <span className={numberClass}>{rows.length || runtime.completePage ? `${runtimePartial ? '≥' : ''}${totalSessions}` : 'Unknown'}</span>
    <span className="text-theme-text-secondary">Attributed sessions{sessionFeature.support === 'supported' ? ' →' : ''}</span>
  </>
  return (
    <>
      <div className="grid grid-cols-2 gap-3 text-sm text-theme-text-primary lg:grid-cols-4" aria-label="kagent status">
        <Link to={withCrossViewParams('/kagent/agents', search)} className={cardClass}>
          <span className={numberClass}>{unread('agents') ? 'Unknown' : countText(data.counts.agents)}</span>
          <span className="text-theme-text-secondary">Agents</span>
          {!unread('agents') && <span className="mt-1 block text-xs text-theme-text-secondary">{bound ? '≥' : ''}{states.prepared ?? 0} prepared</span>}
          {!unread('agents') && <span className={`mt-1 block text-xs ${toneTextClass(states.blocked || states.failed ? 'unhealthy' : 'neutral')}`}>{bound ? '≥' : ''}{states.blocked ?? 0} blocked{states.failed ? ` · ${bound ? '≥' : ''}${states.failed} failed` : ''}</span>}
          {!!states.preparing && <span className="block text-xs text-theme-text-tertiary">{bound ? '≥' : ''}{states.preparing} processing</span>}
          {Object.entries(states).filter(([state, count]) => !['prepared', 'blocked', 'failed', 'preparing'].includes(state) && count > 0).map(([state, count]) => <span key={state} className="block text-xs text-theme-text-tertiary">{bound ? '≥' : ''}{count} {changeText(state).toLowerCase()}</span>)}
        </Link>
        <Link to={withCrossViewParams('/kagent/mcpservers?status=problems', search)} className={cardClass}>
          <span className={`${numberClass} ${data.counts.mcpServersFailing.n ? toneTextClass('alert') : ''}`}>
            {unread('mcpServers') ? 'Unknown' : <>
              <KagentCountValue count={data.counts.mcpServersFailing} />
              {!data.counts.mcpServers.lowerBound && <> of {countText(data.counts.mcpServers)}</>}
            </>}
          </span>
          <span className="text-theme-text-secondary">Failing MCP servers</span>
        </Link>
        <Link to={withCrossViewParams('/kagent/models?status=problems', search)} className={cardClass}>
          <span className={`${numberClass} ${credentialProblems.n ? toneTextClass('alert') : ''}`}>
            {unread('models') ? 'Unknown' : <>
              <KagentCountValue count={credentialProblems} />
              {!data.counts.models.lowerBound && <> of {countText(data.counts.models)}</>}
            </>}
          </span>
          <span className="text-theme-text-secondary">Models with credential problems</span>
        </Link>
        <div className={cardClass}>
          {sessionFeature.support === 'supported' ? <Link to={actorsPath('agentSession')} className="block hover:underline" aria-label="Attributed sessions in Agent Substrate">{sessionCount}</Link> : <div>{sessionCount}</div>}
          {sessionFeature.support === 'supported' && (rows.length || runtime.completePage) ? <Link to={actorsPath('agentSession', 'crashed')} className={`mt-1 block text-xs hover:underline ${rows.some(r => r.crashed) ? toneTextClass('unhealthy') : 'text-theme-text-secondary'}`} aria-label="Crashed attributed sessions in Agent Substrate">{runtimePartial ? '≥' : ''}{rows.reduce((n, r) => n + r.crashed, 0)} crashed →</Link> : <span className="text-xs text-theme-text-tertiary">{runtime.unavailable}</span>}
          {sessionFeature.support === 'supported' && <Link to={actorsPath('sessions')} className="mt-1 block text-xs text-accent-text hover:underline">All kagent sessions →</Link>}
          <KagentRuntimeRead runtime={runtime} />
        </div>
      </div>
      <section className="space-y-2">
        <h2 className="text-sm font-semibold text-theme-text-primary">
          Needs attention{' '}
          <span className="font-normal text-theme-text-tertiary">
            · {countText(data.counts.findings)} configuration{' '}
            {data.counts.findings.n === 1 && !data.counts.findings.lowerBound ? 'finding' : 'findings'} in {data.counts.groups.n}{' '}
            {data.counts.groups.n === 1 ? 'group' : 'groups'}
            {data.counts.groups.incomplete ? ' (grouping incomplete)' : ''}
          </span>
        </h2>
        <KagentAttention data={data} onOpen={onOpen} />
      </section>
      <KagentAgentsTable overview data={data} runtime={runtime} onOpen={onOpen} />
    </>
  )
}
