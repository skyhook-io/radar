import { useState } from 'react'
import { useLocation } from 'react-router-dom'
import { PaneLoader, TimeValue } from '@skyhook-io/k8s-ui'
import type { KagentAgentRevisions } from '@skyhook-io/k8s-ui/components/resources/resource-utils-kagent'
import { useRadarFeature } from '../../api/client'
import {
  useKagentAgentSessions,
  useSubstrateActors,
  useSubstrateStatus,
  useSubstrateTemplate,
  useSubstrateTemplates,
  type KagentAgentRef,
  type SubstrateStatus,
  type SubstrateTemplateRow,
} from '../../api/substrateWorkspace'
import { useConnection } from '../../context/ConnectionContext'
import { ActorsTable } from '../substrate/SubstrateActors'
import { openSubstrateSettings, showsConnectNotice } from '../substrate/SubstrateConnect'
import { GoldenBadge } from '../substrate/SubstrateTemplates'
import { tierReading } from '../substrate/readings'
import { substrateActorPath, substrateActorsPath } from '../substrate/routes'
import { Notice, RefreshFailedNotice, SectionTable, Sub, type TableColumn } from '../workspace/layout'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { KagentAgentSessions, sessionsFailure } from './KagentAgentSessions'
import { changeText, revisionText } from './shared'

export function KagentSessionsTab({ agent }: { agent: KagentAgentRef }) {
  const feature = useRadarFeature('kagentWorkspace')
  const status = useSubstrateStatus(feature.support === 'supported')
  if (feature.support !== 'supported')
    return (
      <div className="p-5">
        <Notice>Sessions need a newer Radar in this cluster.</Notice>
      </div>
    )
  if (status.isLoading) return <PaneLoader label="Checking Substrate connection…" className="flex-1" />
  if (!status.data || showsConnectNotice(status.data.apiTier))
    return (
      <div className="p-4">
        <SubstrateRuntimeNotice status={status.data} />
      </div>
    )
  return <SubstrateSessions agent={agent} />
}

function SubstrateRuntimeNotice({ status }: { status?: SubstrateStatus }) {
  if (!status) return <Notice>Could not read the Substrate connection status.</Notice>
  const reading = tierReading(status.apiTier)
  return (
    <Notice>
      <p>Substrate API · {reading.title}</p>
      {reading.detail && <p>{reading.detail}</p>}
      <button type="button" onClick={openSubstrateSettings} className="mt-1 text-sm font-medium text-accent-text hover:underline">
        {status.canConfigure ? 'Open Substrate settings' : 'Connection settings'}
      </button>
    </Notice>
  )
}

function SubstrateSessions({ agent }: { agent: KagentAgentRef }) {
  const [page, setPage] = useState(0)
  const navigate = useWorkspaceNavigate()
  const location = useLocation()
  const { connection } = useConnection()
  const query = useSubstrateActors({ agent: `${agent.namespace}/${agent.name}`, sort: 'attention', limit: 50, offset: page * 50 })
  return (
    <div className="space-y-4 p-4">
      <KagentAgentSessions framed agent={agent} />
      {query.data?.rows.some((r) => r.state === 'crashed') && (
        <Notice>
          Recover crashed sessions through kagent’s SessionService/RevertSession, or stop active turns and delete the chat in kagent. Moving
          or reverting the actor directly can lose the session.
        </Notice>
      )}
      <RefreshFailedNotice queries={[query]} />
      {query.error && !query.data ? (
        <Notice>{sessionsFailure(query.error, agent)}</Notice>
      ) : (
        <ActorsTable
          data={query.data}
          revisionOnly
          loading={query.isLoading}
          placeholder={query.isPlaceholderData}
          page={page}
          onPage={setPage}
          onOpenActor={(actor) =>
            navigate(substrateActorPath(actor, connection.context), {
              state: {
                returnLabel: `Agent: ${agent.name}`,
                returnPath: location.pathname + location.search,
                returnCtx: connection.context,
              },
            })
          }
          openActor={null}
        />
      )}
      <p className="text-sm text-theme-text-tertiary">Conversation outcomes: not visible to Radar.</p>
    </div>
  )
}
function TemplateCreated({ template }: { template: SubstrateTemplateRow }) {
  const query = useSubstrateTemplate(template)
  return (
    <span className="text-xs">
      {query.data?.spec?.createTime ? (
        <TimeValue timestamp={query.data.spec.createTime} />
      ) : query.isLoading ? (
        'Reading…'
      ) : (
        'Not reported or unread'
      )}
    </span>
  )
}
export function KagentRevisions({
  agent,
  agentRevisions,
  latestChange,
}: {
  agent: KagentAgentRef
  agentRevisions?: KagentAgentRevisions
  latestChange?: string
}) {
  const feature = useRadarFeature('kagentWorkspace')
  const supported = feature.support === 'supported'
  const status = useSubstrateStatus(supported)
  const canReadRuntime = supported && !!status.data && !showsConnectNotice(status.data.apiTier)
  const summary = useKagentAgentSessions(canReadRuntime ? agent : null)
  const data = canReadRuntime ? summary.data : undefined
  const templates = useSubstrateTemplates(!!data)
  const navigate = useWorkspaceNavigate()
  const current = agentRevisions ? agentRevisions.latestSuccessful : data?.agent.latestSuccessfulRevision
  const desired = agentRevisions ? agentRevisions.desired : data?.agent.desiredRevision
  const runtimeRevisions = data?.revisions ?? []
  const attributed = data
    ? (templates.data?.templates.filter(
        (t) => t.kagent?.kind === 'agentSession' && t.kagent.agent.namespace === agent.namespace && t.kagent.agent.name === agent.name,
      ) ?? [])
    : []
  const revisions = new Map(runtimeRevisions.map((r) => [r.revision, r]))
  const digests = [
    ...new Set(
      [
        current,
        desired,
        ...runtimeRevisions.map((r) => r.revision),
        ...attributed.map((t) => (t.kagent?.kind === 'agentSession' ? t.kagent.revision : undefined)),
      ].filter((r): r is string => !!r),
    ),
  ]
  const changeWithoutRevision = !!latestChange && latestChange !== 'prepared' && !desired
  const rows = digests.slice(0, changeWithoutRevision ? 49 : 50).map((revision) => ({
    revision,
    evidence: revisions.get(revision),
    template: attributed.find((t) => t.kagent?.kind === 'agentSession' && t.kagent.revision === revision),
    current: revision === current,
    desired: revision === desired,
  }))
  if (changeWithoutRevision)
    rows.unshift({ revision: '', evidence: undefined, template: undefined, current: false, desired: true })
  const total = digests.length + Number(changeWithoutRevision)
  const readingRuntime = supported && (status.isLoading || (canReadRuntime && summary.isLoading))
  if (!rows.length && readingRuntime) return <PaneLoader label="Reading revisions…" className="flex-1" />
  const columns: TableColumn<(typeof rows)[number]>[] = [
    {
      header: 'Revision',
      width: data ? '19%' : '30%',
      cell: (r) => (
        <span className="font-mono text-xs">
          {r.revision ? revisionText(r.revision) : latestChange === 'blocked' || latestChange === 'failed' ? 'Not compiled' : 'Not reported'}
        </span>
      ),
    },
    {
      header: 'Role',
      width: data ? '28%' : '70%',
      cell: (r) => (
        <span>
          {r.evidence?.ambiguous
            ? 'Ambiguous — not counted for this Agent'
            : r.current
              ? 'New sessions start here'
              : r.desired
                ? `Latest change${latestChange ? `, ${changeText(latestChange).toLowerCase()}` : ''}`
                : 'Earlier'}
          {r.current && r.desired && <Sub>Latest change</Sub>}
        </span>
      ),
    },
  ]
  if (data)
    columns.push(
      {
        header: 'Template created',
        width: '20%',
        cell: (r) =>
          r.template ? (
            <TemplateCreated template={r.template} />
          ) : (
            <span className="text-xs text-theme-text-tertiary">
              {r.desired && !r.current ? 'No prepared template read' : 'Not reported or unread'}
            </span>
          ),
      },
      { header: 'Golden snapshot', width: '19%', cell: (r) => r.template ? <GoldenBadge template={r.template} /> : 'Unknown' },
      {
        header: 'Sessions',
        width: '14%',
        cell: (r) =>
          r.evidence?.ambiguous ? (
            'Not counted'
          ) : r.evidence ? (
            <>
              {!data.complete ? '≥' : ''}
              {r.evidence.sessions}
            </>
          ) : r.template?.actors ? (
            <>
              {templates.data?.coverage.actors.state !== 'full' ? '≥' : ''}
              {r.template.actors.total}
            </>
          ) : (
            'Not read'
          ),
      },
    )
  return (
    <div className="space-y-4 p-5">
      {!supported && <Notice>Revisions from Substrate need a newer Radar in this cluster.</Notice>}
      {supported && !canReadRuntime && !status.isLoading && <SubstrateRuntimeNotice status={status.data} />}
      {canReadRuntime && summary.error && !data && <Notice>{sessionsFailure(summary.error, agent)}</Notice>}
      {data && <RefreshFailedNotice queries={[summary, templates]} />}
      <SectionTable
        rows={rows}
        rowKey={(r) => r.revision || 'latest-change'}
        minWidth={0}
        empty={
          !data
            ? 'No revisions reported in the Agent’s status.'
            : templates.isLoading
              ? 'Reading templates…'
              : templates.error
                ? 'Templates could not be read.'
                : 'No attributed templates in what Radar can read.'
        }
        columns={columns}
        footer={total > rows.length ? `Showing ${rows.length} of ${total} revisions.` : undefined}
      />
      {data && (
        <p className="text-xs text-theme-text-tertiary">
          A template’s creation time is when Substrate created it. kagent reports no time when a revision became prepared.
        </p>
      )}
      {runtimeRevisions
        .filter((r) => r.ambiguous || !attributed.some((t) => t.atespace === r.template.atespace && t.name === r.template.name))
        .map((r) => (
          <Notice key={r.revision}>
            Revision {revisionText(r.revision)}:{' '}
            {r.ambiguous
              ? 'ambiguous attribution; sessions not counted'
              : `template ${r.template.atespace}/${r.template.name} was not read or could not be attributed`}
            .
          </Notice>
        ))}
      {data && data.hintedEarlierRevisions > 0 && (
        <Notice>
          {data.complete ? '' : 'At least '}
          {data.hintedEarlierRevisions}{' '}
          {data.hintedEarlierRevisions === 1 ? 'session has an unprovable earlier revision' : 'sessions have unprovable earlier revisions'}.
          They are hints and do not count as this Agent’s sessions.{' '}
          <button
            type="button"
            onClick={() => navigate(substrateActorsPath({ kagent: 'unattributed', atespace: agent.namespace }))}
            className="text-accent-text hover:underline"
          >
            Inspect unattributed sessions →
          </button>
        </Notice>
      )}
    </div>
  )
}
