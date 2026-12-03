import { useState } from 'react'
import { Input, Tooltip } from '@skyhook-io/k8s-ui'
import { useSearchParams } from 'react-router-dom'
import { GrantText, Segments, SectionTable, Sub, type TableColumn } from '../workspace/layout'
import { coverageEmpty, type WorkspaceKindCoverage } from '../workspace/coverage'
import { useMediaQuery } from '../../hooks/useMediaQuery'
import type { KagentAgent, KagentMCPServer, KagentModel, KagentReading, KagentRef, KagentWorkspace } from '../../api/kagent'
import {
  changeText,
  consumersText,
  countText,
  CredentialText,
  KagentName,
  Reading,
  refKey,
  revisionText,
  roleText,
  SessionValue,
  type KagentRuntime,
} from './shared'

export function KagentAgentsTable({
  data,
  runtime,
  onOpen,
  overview = false,
}: {
  overview?: boolean
  data: KagentWorkspace
  runtime: KagentRuntime
  onOpen: (ref: KagentRef) => void
}) {
  const [params] = useSearchParams()
  const [search, setSearch] = useState('')
  const problemAgents = new Set(data.findings.flatMap((f) => [refKey(f.subject), ...(f.affects?.agents.map((a) => refKey(a.agent)) ?? [])]))
  const subjects = new Set(data.findings.map(f => refKey(f.subject)))
  for (const agent of data.agents) {
    if (agent.references.some(r => subjects.has(refKey(r.target)))) problemAgents.add(refKey(agent.ref))
  }
  const isProblem = (a: KagentAgent) => problemAgents.has(refKey(a.ref))
  const scoped = data.agents.filter((a) => overview || matchesSearch(search, a.ref.name, a.ref.namespace, a.model?.ref.name))
  const problemRows = scoped.filter(isProblem)
  const rows = overview || params.get('status') !== 'problems' ? scoped : problemRows
  const wide = useMediaQuery('(min-width: 1280px)')
  const sessionByAgent = new Map(runtime.rows.map((row) => [`${row.agent.namespace}/${row.agent.name}`, row]))
  const session = (a: KagentAgent) => <SessionValue row={sessionByAgent.get(`${a.ref.namespace}/${a.ref.name}`)} runtime={runtime} />
  const change = (a: KagentAgent) => <Reading reading={a.reading} text={changeText(a.latestChange.state)} />
  const revision = (a: KagentAgent) => (
    <span className={a.newSessionsRevision ? 'font-mono text-xs' : 'text-xs'}>{revisionText(a.newSessionsRevision)}</span>
  )
  const model = (a: KagentAgent) =>
    a.model ? (
      <>
        <KagentName object={a.model.ref} onOpen={onOpen} />
        <Sub>
          {a.model.state === 'notPermitted' ? (
            'Not permitted by allowedNamespaces'
          ) : a.model.state === 'unread' ? (
            a.model.unread === 'denied' ? (
              <>
                Unread · needs{' '}
                <GrantText grant={{ verb: 'list', resource: 'modelconfigs', group: a.model.ref.group, namespace: a.model.ref.namespace }} />
              </>
            ) : (
              `Unread · ${a.model.unread}`
            )
          ) : a.model.reading ? (
            modelStatus(a.model.reading)
          ) : a.model.state === 'absent' ? (
            'Absent'
          ) : (
            'Present'
          )}
        </Sub>
      </>
    ) : (
      <span className="text-theme-text-tertiary">{a.incomplete ? 'Not fully read' : 'No model declared'}</span>
    )
  const servers = (a: KagentAgent) => (
    <>
      <span>
        {a.incomplete ? '≥' : ''}
        {a.mcpServers.declared} declared
        {a.mcpServers.failing > 0 ? ` · ${a.mcpServers.failing} failing` : ''}
      </span>
      {a.mcpServers.unread > 0 && <Sub>{a.mcpServers.unread} unread</Sub>}
      {a.mcpServers.absent > 0 && <Sub>{a.mcpServers.absent} absent</Sub>}
      {a.mcpServers.notPermitted > 0 && <Sub>{a.mcpServers.notPermitted} not permitted</Sub>}
    </>
  )
  const columns: TableColumn<KagentAgent>[] = [
    {
      header: 'Agent',
      width: wide ? '20%' : '38%',
      cell: (a) => (
        <>
          <KagentName object={a.ref} onOpen={onOpen} />
          {a.description && <Sub>{a.description}</Sub>}
          {!wide && (
            <>
              <Sub>{a.ref.namespace}</Sub>
              <div className="mt-2">{change(a)}</div>
              <Sub>New sessions: {revision(a)}</Sub>
              <Sub>{session(a)}</Sub>
            </>
          )}
        </>
      ),
    },
    ...(wide
      ? [
          { header: 'Latest change', width: '14%', cell: change },
          { header: 'New sessions run', width: '14%', cell: revision },
        ]
      : []),
    { header: 'Model', width: wide ? '17%' : '34%', cell: model },
    { header: 'MCP servers', width: wide ? '12%' : '28%', cell: servers },
    ...(wide
      ? [
          { header: 'Sessions', width: '13%', cell: session },
          {
            header: 'Namespace',
            width: '10%',
            cell: (a: KagentAgent) => <span className="break-words text-xs">{a.ref.namespace}</span>,
          },
        ]
      : []),
  ]
  return (
    <div className="space-y-3">
      {!overview && <ListToolbar noun="Agents" search={search} setSearch={setSearch} total={scoped.length} problems={problemRows.length} partial={data.counts.agents.lowerBound} />}
      <SectionTable
        title={overview ? 'Agents' : undefined}
        subtitle="The latest change and the revision new sessions run are separate facts."
        columns={columns}
        rows={rows.sort((a, b) => Number(isProblem(b)) - Number(isProblem(a)))}
        rowKey={(a) => refKey(a.ref)}
        minWidth={0}
        rowResource={(a) => a.ref}
        onInspect={(r) => onOpen({ ...r, group: 'api.kagent.dev' })}
        empty={searchEmpty(search, data.coverage.agents, 'Agents')}
      />
    </div>
  )
}
export function mcpStatus(reading: Pick<KagentReading, 'state' | 'text'> & { previous?: { state: string } }, failing?: boolean) {
  const lastState = (reading.previous ?? reading).state
  const failed = failing ?? (lastState === 'failed' || lastState === 'notReady')
  if (reading.state === 'stale') return failed ? 'Not processed · last discovery failed' : 'Latest change not processed'
  if (reading.state === 'notReady') return 'Not accepted'
  if (failed) return 'Discovery failed'
  if (reading.state === 'ready') return 'Discovery OK'
  if (reading.state === 'discoveryOff') return 'Discovery disabled'
  return reading.state === 'notReported' ? 'Discovery not reported' : reading.text
}
export function modelStatus(reading: Pick<KagentModel['reading'], 'state' | 'reason' | 'condition' | 'text'>) {
  if (reading.state === 'stale') return 'Latest change not processed'
  if (reading.state === 'ready') return 'References resolved'
  if (reading.reason === 'APIKeySecretNotFound') return 'API key Secret missing'
  if (reading.reason === 'APIKeySecretKeyNotFound') return 'API key Secret key missing'
  if (reading.condition === 'Accepted' && reading.state === 'failed') return 'Not accepted'
  return reading.state === 'notReported' ? 'Not reported' : reading.text
}
export function KagentMCPServers({ data, onOpen }: { data: KagentWorkspace; onOpen: (ref: KagentRef) => void }) {
  const [params] = useSearchParams()
  const [search, setSearch] = useState('')
  const problems = params.get('status') === 'problems'
  const wide = useMediaQuery('(min-width: 1280px)')
  const isProblem = (s: KagentMCPServer) => s.failing || !!s.askedNotOffered?.length
  const scoped = data.mcpServers.filter((s) =>
    matchesSearch(search, s.ref.name, s.ref.namespace, ...s.toolsOffered, ...(s.askedNotOffered ?? []).map((t) => t.tool)),
  )
  const problemRows = scoped.filter(isProblem)
  return (
    <div className="space-y-3">
      <ListToolbar noun="MCP servers" search={search} setSearch={setSearch} total={scoped.length} problems={problemRows.length} partial={data.counts.mcpServers.lowerBound} />
      <SectionTable
        subtitle={
          problems ? 'Showing servers with discovery problems.' : 'Controller discovery is separate from what a running session can reach.'
        }
        rows={(problems ? problemRows : scoped).sort((a, b) => Number(isProblem(b)) - Number(isProblem(a)))}
        rowKey={(s) => refKey(s.ref)}
        rowResource={(s) => s.ref}
        onInspect={(r) => onOpen({ ...r, group: 'api.kagent.dev' })}
        minWidth={0}
        empty={searchEmpty(search, data.coverage.mcpServers, 'MCP servers')}
        columns={[
          {
            header: 'MCP server',
            width: wide ? '20%' : '27%',
            cell: (s) => (
              <>
                <KagentName object={s.ref} onOpen={onOpen} />
                {!wide && <Sub>{s.ref.namespace}</Sub>}
              </>
            ),
          },
          {
            header: 'Status',
            width: wide ? '22%' : '27%',
            cell: (s) => (
              <>
                <Reading reading={s.reading} text={mcpStatus(s.reading, s.failing)} />
                {!wide && <Sub>Used by: {<UsedByValue impact={s.usedBy} />}</Sub>}
              </>
            ),
          },
          {
            header: 'Tools offered',
            width: wide ? '10%' : '23%',
            cell: (s) => (s.toolsOfferedKnown ? s.toolsOffered.length : <span className="text-theme-text-tertiary">Unknown</span>),
          },
          ...(wide
            ? [
                {
                  header: 'Used by',
                  width: '15%',
                  cell: (s: KagentMCPServer) => <UsedByValue impact={s.usedBy} />,
                },
              ]
            : []),
          {
            header: 'Missing tools',
            width: wide ? '21%' : '23%',
            cell: (s) => {
              if (!s.toolsOfferedKnown) return 'Unknown'
              return s.askedNotOffered?.map((t) => t.tool).join(', ') || <Tooltip content="No requested tools were found missing"><span>—</span></Tooltip>
            },
          },
          ...(wide
            ? [
                {
                  header: 'Namespace',
                  width: '12%',
                  cell: (s: KagentMCPServer) => <span className="break-words">{s.ref.namespace}</span>,
                },
              ]
            : []),
        ]}
      />
    </div>
  )
}
export function KagentModels({ data, onOpen }: { data: KagentWorkspace; onOpen: (ref: KagentRef) => void }) {
  const [params] = useSearchParams()
  const [search, setSearch] = useState('')
  const problems = params.get('status') === 'problems'
  const credentialProblems = new Set(data.findings.map((f) => refKey(f.subject)))
  const wide = useMediaQuery('(min-width: 1280px)')
  const isProblem = (m: KagentModel) => credentialProblems.has(refKey(m.ref))
  const scoped = data.models.filter((m) => matchesSearch(search, m.ref.name, m.ref.namespace, m.model, m.provider, m.credential.secret?.name))
  const problemRows = scoped.filter(isProblem)
  return (
    <div className="space-y-3">
      <ListToolbar noun="models" search={search} setSearch={setSearch} total={scoped.length} problems={problemRows.length} partial={data.counts.models.lowerBound} />
      <SectionTable
        subtitle={
          problems
            ? 'Showing models with credential problems.'
            : 'Credential references name Secrets and keys; Radar never reads their values.'
        }
        rows={(problems ? problemRows : scoped).sort((a, b) => Number(isProblem(b)) - Number(isProblem(a)))}
        rowKey={(m) => refKey(m.ref)}
        rowResource={(m) => m.ref}
        onInspect={(r) => onOpen({ ...r, group: 'api.kagent.dev' })}
        minWidth={0}
        empty={searchEmpty(search, data.coverage.models, 'models')}
        columns={[
          {
            header: 'ModelConfig',
            width: wide ? '20%' : '38%',
            cell: (m) => (
              <>
                <KagentName object={m.ref} onOpen={onOpen} />
                {!wide && (
                  <>
                    <Sub>{m.ref.namespace}</Sub>
                    <Sub>
                      {m.provider || 'Provider not reported'} · {m.model || 'Model not reported'}
                    </Sub>
                    <Sub>Used by: {<UsedByValue impact={m.usedBy} />}</Sub>
                  </>
                )}
              </>
            ),
          },
          {
            header: 'Status',
            width: wide ? '18%' : '27%',
            cell: (m) => <Reading reading={m.reading} text={modelStatus(m.reading)} />,
          },
          ...(wide
            ? [
                {
                  header: 'Provider / Model',
                  width: '17%',
                  cell: (m: KagentModel) => (
                    <>
                      {m.provider || 'Not reported'}
                      <Sub>{m.model || 'Not reported'}</Sub>
                    </>
                  ),
                },
              ]
            : []),
          {
            header: 'Credential reference',
            width: wide ? '20%' : '35%',
            cell: (m) => <CredentialText credential={m.credential} stacked />,
          },
          ...(wide
            ? [
                {
                  header: 'Used by',
                  width: '15%',
                  cell: (m: KagentModel) => {
                    const roles = Object.entries(m.usedBy.byRole ?? {})
                    const redundant = roles.length === 1 && roles[0][0] === 'model' && roles[0][1] === m.usedBy.count
                    return (
                      <>
                        <UsedByValue impact={m.usedBy} />
                        {roles.length > 0 && !redundant && <Sub>
                          {roles.map(([r, n]) => `${roleText(r)}: ${m.usedBy.lowerBound ? '≥' : ''}${n}`).join(' · ')}
                        </Sub>}
                      </>
                    )
                  },
                },
                {
                  header: 'Namespace',
                  width: '10%',
                  cell: (m: KagentModel) => <span className="break-words">{m.ref.namespace}</span>,
                },
              ]
            : []),
        ]}
      />
      <SectionTable
        title="Model providers"
        subtitle="kagent 1.0.1 does not report ModelProviderConfig status."
        rows={data.modelProviders}
        rowKey={(p) => refKey(p.ref)}
        rowResource={(p) => p.ref}
        onInspect={(r) => onOpen({ ...r, group: 'api.kagent.dev' })}
        minWidth={0}
        empty={coverageEmpty(data.coverage.modelProviders, 'ModelProviderConfigs')}
        columns={[
          { header: 'ModelProviderConfig', cell: (p) => p.ref.name },
          { header: 'Provider', cell: (p) => p.provider || 'Not reported' },
          {
            header: 'Status',
            cell: (p) => (p.reading.state === 'notReported' ? 'Not reported' : p.reading.text),
          },
          { header: 'Namespace', cell: (p) => p.ref.namespace },
        ]}
      />
    </div>
  )
}

function matchesSearch(search: string, ...fields: (string | undefined)[]) {
  const query = search.trim().toLowerCase()
  return !query || fields.some((field) => field?.toLowerCase().includes(query))
}

function searchEmpty(search: string, coverage: WorkspaceKindCoverage, noun: string) {
  if (!search.trim()) return coverageEmpty(coverage, noun)
  if (coverage.state === 'full') return `No ${noun} match your search.`
  if (coverage.state === 'partial') return `No ${noun} match in what Radar could read.`
  return coverageEmpty(coverage, noun)
}

function ListToolbar({ noun, search, setSearch, total, problems, partial }: {
  noun: string
  search: string
  setSearch: (search: string) => void
  total: number
  problems: number
  partial: boolean
}) {
  const [params, setParams] = useSearchParams()
  const label = `Search ${noun}`
  const count = (n: number) => partial && n === 0 ? undefined : countText({ n, lowerBound: partial })
  return (
    <div className="flex flex-wrap items-center gap-2">
      <Segments
        label="Show kagent resources"
        value={params.get('status') === 'problems' ? 'problems' : 'all'}
        options={[
          { id: 'all', label: 'All', count: count(total) },
          { id: 'problems', label: 'Problems', count: count(problems) },
        ]}
        onChange={(value) => {
          const next = new URLSearchParams(params)
          if (value === 'all') next.delete('status')
          else next.set('status', value)
          setParams(next, { replace: true })
        }}
      />
      <Input aria-label={label} placeholder={`${label}…`} value={search} onChange={(e) => setSearch(e.target.value)} className="h-8 max-w-52 rounded-md border border-theme-border bg-theme-elevated px-3" />
    </div>
  )
}
function UsedByValue({ impact }: { impact: import('../../api/kagent').KagentImpact }) {
  return impact.consumers === 'none' ? (
    <Tooltip content="No Agent uses it">
      <span className="text-theme-text-tertiary">—</span>
    </Tooltip>
  ) : (
    <>{consumersText(impact)}</>
  )
}
