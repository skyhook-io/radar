import { Boxes, History, Layers, Server, Workflow } from 'lucide-react'
import { Section, PropertyList, Property, ConditionsSection, ProblemAlerts, ResourceLink } from '../../ui/drawer-components'
import { GitOpsStatusBadge, ManagedResourcesList } from '../../gitops'
import { fluxConditionsToGitOpsStatus, parseFluxInventory, type FluxCondition } from '../../../types/gitops'
import { formatRelativeAgeTime } from '../../../utils/format'
import { imageTag } from '../../../utils/flux-report'
import { useNow } from '../../../hooks/useNow'
import { pluralize } from '../../../utils/pluralize'
import { CronValue, TimeValue } from '../../ui/ScheduleValue'
import { formatDuration } from '../resource-primitives'
import { isFluxOperatorPaused, redactUrlCredentials } from '../resource-utils-flux-operator'
import { parseGoDuration } from '../resource-utils-rook'

type NavigateRef = { kind: string; namespace: string; name: string; group?: string }
interface Props {
  data: any
  onNavigate?: (ref: NavigateRef) => void
}

function OperatorStatus({ data }: { data: any }) {
  const conditions = (data.status?.conditions || []) as FluxCondition[]
  const status = fluxConditionsToGitOpsStatus(conditions, isFluxOperatorPaused(data), {
    generation: data.metadata?.generation,
    observedGeneration: data.status?.observedGeneration,
  })
  const problems: Array<{ color: 'red' | 'yellow'; message: string }> = []
  if (status.health === 'Degraded' && status.message) problems.push({ color: 'red', message: status.message })
  return (
    <>
      <ProblemAlerts problems={problems} />
      <Section title="Status" defaultExpanded={true}>
        <GitOpsStatusBadge status={status} showHealth={false} />
      </Section>
    </>
  )
}

function Inventory({ entries }: { entries?: Array<{ id: string; v: string }> }) {
  const resources = parseFluxInventory(entries || [])
  if (resources.length === 0) return null
  return <ManagedResourcesList resources={resources} title="Inventory" />
}

function runDuration(value: unknown): string | undefined {
  const ms = parseGoDuration(value)
  return ms === undefined ? undefined : formatDuration(ms, ms >= 60_000)
}

function ReconcileHistory({ history }: { history?: any[] }) {
  if (!history?.length) return null
  return (
    <Section title="History" icon={History} defaultExpanded={true}>
      <div className="space-y-1 text-sm">
        {history.map((h, i) => {
          const took = runDuration(h.lastReconciledDuration)
          const size = [
            h.metadata?.inputs && pluralize(Number(h.metadata.inputs), 'input'),
            h.metadata?.resources && pluralize(Number(h.metadata.resources), 'resource'),
          ].filter(Boolean).join(', ')
          return (
            <div key={i} className="flex flex-wrap items-baseline gap-x-3 text-theme-text-secondary">
              <span className="font-mono text-theme-text-primary">{h.metadata?.flux || String(h.digest || '').slice(0, 19)}</span>
              <span>{h.lastReconciledStatus === 'ReconciliationSucceeded' ? 'Applied' : h.lastReconciledStatus}</span>
              {size && <span>{size}</span>}
              {h.lastReconciled && <span className="text-theme-text-tertiary">{formatRelativeAgeTime(h.lastReconciled)}</span>}
              {took && <span className="text-theme-text-tertiary">took {took}</span>}
              {typeof h.totalReconciliations === 'number' && <span className="text-theme-text-tertiary">{pluralize(h.totalReconciliations, 'run')}</span>}
            </div>
          )
        })}
      </div>
    </Section>
  )
}

const yesNo = (v: unknown) => (v === undefined ? undefined : v ? 'Yes' : 'No')

export function FluxInstanceRenderer({ data }: Props) {
  const spec = data.spec || {}
  const status = data.status || {}
  const components: any[] = status.components || []
  return (
    <>
      <OperatorStatus data={data} />
      <Section title="Distribution" icon={Layers} defaultExpanded={true}>
        <PropertyList>
          <Property label="Version" value={spec.distribution?.version} />
          <Property label="Registry" value={spec.distribution?.registry} />
          <Property label="Applied" value={status.lastAppliedRevision} />
          {status.lastAttemptedRevision && status.lastAttemptedRevision !== status.lastAppliedRevision && (
            <Property label="Attempted" value={status.lastAttemptedRevision} />
          )}
        </PropertyList>
      </Section>
      {components.length > 0 && (
        <Section title={`Components (${components.length})`} icon={Boxes} defaultExpanded={true}>
          <div className="space-y-1 text-sm">
            {components.map((c, i) => (
              <div key={i} className="flex justify-between gap-3">
                <span className="text-theme-text-primary">{c.name}</span>
                <span className="font-mono text-theme-text-secondary">{c.tag || '-'}</span>
              </div>
            ))}
          </div>
        </Section>
      )}
      {spec.cluster && (
        <Section title="Cluster" icon={Server} defaultExpanded={true}>
          <PropertyList>
            <Property label="Type" value={spec.cluster.type} />
            <Property label="Multitenant" value={yesNo(spec.cluster.multitenant)} />
            <Property label="Network policy" value={yesNo(spec.cluster.networkPolicy)} />
            <Property label="Domain" value={spec.cluster.domain} />
          </PropertyList>
        </Section>
      )}
      {spec.storage && (
        <Section title="Storage" defaultExpanded={true}>
          <PropertyList>
            <Property label="Class" value={spec.storage.class} />
            <Property label="Size" value={spec.storage.size} />
          </PropertyList>
        </Section>
      )}
      <ReconcileHistory history={status.history} />
      <Inventory entries={status.inventory?.entries} />
      <ConditionsSection conditions={status.conditions} />
    </>
  )
}

export function FluxReportRenderer({ data }: Props) {
  const spec = data.spec || {}
  const components: any[] = spec.components || []
  const reconcilers: any[] = spec.reconcilers || []
  return (
    <>
      <OperatorStatus data={data} />
      <Section title="Distribution" icon={Layers} defaultExpanded={true}>
        <PropertyList>
          <Property label="Flux" value={spec.distribution?.version} />
          <Property label="Status" value={spec.distribution?.status} />
          <Property label="Managed by" value={spec.distribution?.managedBy} />
          <Property label="Operator" value={spec.operator?.version} />
        </PropertyList>
      </Section>
      {spec.cluster && (
        <Section title="Cluster" icon={Server} defaultExpanded={true}>
          <PropertyList>
            <Property label="Server" value={spec.cluster.serverVersion} />
            <Property label="Platform" value={spec.cluster.platform} />
            <Property label="Nodes" value={spec.cluster.nodes !== undefined ? String(spec.cluster.nodes) : undefined} />
          </PropertyList>
        </Section>
      )}
      {components.length > 0 && (
        <Section title={`Components (${components.length})`} icon={Boxes} defaultExpanded={true}>
          <table className="w-full text-sm">
            <tbody>
              {components.map((c, i) => (
                <tr key={i} className="border-b border-theme-border/60 last:border-0">
                  <td className="py-1 pr-3 text-theme-text-primary">{c.name}</td>
                  <td className="py-1 pr-3 font-mono text-theme-text-secondary">{(c.image && imageTag(c.image)) || '-'}</td>
                  <td className="py-1 text-theme-text-secondary">{c.ready ? 'Ready' : c.status || 'Not ready'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </Section>
      )}
      <Section title={`Reconcilers (${reconcilers.length})`} icon={Workflow} defaultExpanded={true}>
        <table className="w-full text-sm">
          <thead>
            <tr className="text-left text-xs text-theme-text-tertiary">
              <th className="py-1 pr-3 font-medium">Kind</th>
              <th className="py-1 pr-3 font-medium">Total</th>
              <th className="py-1 pr-3 font-medium">Failing</th>
              <th className="py-1 pr-3 font-medium">Suspended</th>
              <th className="py-1 font-medium">Size</th>
            </tr>
          </thead>
          <tbody>
            {reconcilers.map((r, i) => (
              <tr key={i} className="border-t border-theme-border/60">
                <td className="py-1 pr-3 text-theme-text-primary">{r.kind}</td>
                <td className="py-1 pr-3 text-theme-text-secondary">{typeof r.stats?.running === 'number' ? r.stats.running + (Number(r.stats.suspended) || 0) : '-'}</td>
                <td className="py-1 pr-3 text-theme-text-secondary">{r.stats?.failing ?? '-'}</td>
                <td className="py-1 pr-3 text-theme-text-secondary">{r.stats?.suspended ?? '-'}</td>
                <td className="py-1 text-theme-text-secondary">{r.stats?.totalSize || '-'}</td>
              </tr>
            ))}
          </tbody>
        </table>
        <p className="mt-1 text-xs text-theme-text-tertiary">Counts as Flux Operator reports them.</p>
      </Section>
      <ConditionsSection conditions={data.status?.conditions} />
    </>
  )
}

export function ResourceSetRenderer({ data, onNavigate }: Props) {
  const spec = data.spec || {}
  const namespace = data.metadata?.namespace || ''
  const inputs: any[] = spec.inputs || []
  const inputsFrom: any[] = spec.inputsFrom || []
  const dependsOn: any[] = spec.dependsOn || []
  const steps: any[] = spec.steps || []
  return (
    <>
      <OperatorStatus data={data} />
      <Section title="Inputs" defaultExpanded={true}>
        <div className="space-y-1 text-sm text-theme-text-secondary">
          <div>{inputs.length} inline</div>
          {inputsFrom.map((p, i) => (
            <div key={i}>
              <span className="text-theme-text-tertiary">{p.kind || 'ResourceSetInputProvider'} </span>
              {p.name ? (
                <ResourceLink name={p.name} kind="resourcesetinputproviders" group="fluxcd.controlplane.io" namespace={p.namespace || namespace} onNavigate={onNavigate} />
              ) : (
                <span>selector</span>
              )}
            </div>
          ))}
        </div>
      </Section>
      {dependsOn.length > 0 && (
        <Section title={`Depends on (${dependsOn.length})`} defaultExpanded={true}>
          <div className="space-y-1 text-sm text-theme-text-secondary">
            {dependsOn.map((d, i) => (
              <div key={i}>
                <span className="text-theme-text-tertiary">{d.kind} </span>
                <span className="text-theme-text-primary">{d.namespace ? `${d.namespace}/` : ''}{d.name}</span>
              </div>
            ))}
          </div>
        </Section>
      )}
      {steps.length > 0 && (
        <Section title={`Steps (${steps.length})`} defaultExpanded={true}>
          <ol className="list-inside list-decimal space-y-1 text-sm text-theme-text-tertiary">
            {steps.map((s) => (
              <li key={s.name}>
                <span className="text-theme-text-primary">{s.name}</span>
                {s.timeout && <span className="ml-3">{s.timeout} timeout</span>}
              </li>
            ))}
          </ol>
          <p className="mt-1 text-xs text-theme-text-tertiary">Each step starts once the resources of the one before it are ready.</p>
        </Section>
      )}
      <ReconcileHistory history={data.status?.history} />
      <Inventory entries={data.status?.inventory?.entries} />
      <ConditionsSection conditions={data.status?.conditions} />
    </>
  )
}

// What Flux Operator uses when spec.filter.limit is unset or 0.
const DEFAULT_INPUT_LIMIT = 100

export function ResourceSetInputProviderRenderer({ data }: Props) {
  const spec = data.spec || {}
  const status = data.status || {}
  const inputs: any[] = status.exportedInputs || []
  const fields = [...new Set(inputs.flatMap((input) => Object.keys(input || {})))].sort()
  const limit = spec.type === 'Static' ? undefined : spec.filter?.limit || DEFAULT_INPUT_LIMIT
  const schedules: any[] = spec.schedule || []
  // A paused or stalled provider keeps the last nextSchedule, which it won't run.
  // A Stalled condition from an older spec says nothing: a run skipped by the schedule doesn't clear it.
  const stopped = isFluxOperatorPaused(data) || (status.conditions || []).some((c: any) =>
    c.type === 'Stalled' && c.status === 'True' && !(c.observedGeneration < data.metadata?.generation))
  const now = useNow(schedules.length > 0, 30_000)
  return (
    <>
      <OperatorStatus data={data} />
      <Section title="Provider" defaultExpanded={true}>
        <PropertyList>
          <Property label="Type" value={spec.type} />
          <Property label="URL" value={spec.url ? redactUrlCredentials(spec.url) : undefined} />
        </PropertyList>
      </Section>
      <Section title="Last export" defaultExpanded={true}>
        <PropertyList>
          <Property label="Exported" value={status.lastExportedRevision ? pluralize(inputs.length, 'input set') : 'Not exported yet'} />
          <Property label="Limit" value={limit} />
          <Property label="Fields" value={fields.join(', ')} />
          <Property label="Revision" value={status.lastExportedRevision} />
        </PropertyList>
        {inputs.length === limit && (
          <p className="mt-1 text-xs text-theme-text-secondary">The export has as many input sets as the limit allows. If more match, Flux Operator leaves them out.</p>
        )}
      </Section>
      {schedules.length > 0 && (
        <Section title="Schedule" defaultExpanded={true}>
          <div className="space-y-1 text-sm text-theme-text-secondary">
            {schedules.map((s, i) => (
              <div key={i} className="flex flex-wrap items-baseline gap-x-3">
                <CronValue cron={s.cron} />
                <span>{s.timeZone || 'UTC'}</span>
                {!!parseGoDuration(s.window) && <span>{s.window} window</span>}
              </div>
            ))}
          </div>
          {!stopped && status.nextSchedule?.when && (
            <div className="mt-2">
              <Property label={Date.parse(status.nextSchedule.when) > now ? 'Next scheduled run' : 'Scheduled run was due'} value={<TimeValue timestamp={status.nextSchedule.when} />} />
            </div>
          )}
        </Section>
      )}
      <ConditionsSection conditions={status.conditions} />
    </>
  )
}
