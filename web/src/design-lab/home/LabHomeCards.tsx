import { clsx } from 'clsx'
import type { AuditCardVulnerabilities } from '@skyhook-io/k8s-ui'
import { useApplications, type DashboardCRDsResponse, type DashboardHelmSummary, type DashboardResponse } from '../../api/client'
import type { APIResource } from '../../types'
import type { ExtendedMainView } from '../../types'
import { trafficSourceName } from '../../components/home/TrafficSummary'
import { getNetworkPolicyResourceTarget } from '../../utils/navigation'
import { LabCard, TONE_FILL, type CardTone } from './LabCard'
import { withZeros } from './LabHomeTop'
import {
  AgentsCard,
  BackupsCard,
  CapacityLabCard,
  CertificatesCard,
  ChangesCard,
  ChecksCard,
  CostLabCard,
  GitOpsCard,
  HelmCard,
  NetworkPolicyCard,
  PostgresCard,
  RolloutsCard,
  StorageCard,
  VulnerabilitiesCard,
} from './statusCards'

interface Props {
  className?: string
  data: DashboardResponse
  namespaces: string[]
  helmData?: DashboardHelmSummary
  crdsData?: DashboardCRDsResponse
  apiResources?: APIResource[]
  vulnerabilities?: AuditCardVulnerabilities
  capacityCardPossible: boolean
  onNavigateToView: (view: ExtendedMainView, params?: Record<string, string>) => void
  onNavigateToResourceKind: (kind: string, group?: string, filters?: Record<string, string[]>) => void
  onNavigateToCerts?: () => void
  /** Sections by the question each answers; Capacity and Storage move into the top section. */
  grouped?: boolean
  order?: string
}

// The lab's Home: a status grid where each card is either calm (a drawing and
// one sentence) or shows what needs attention, then the four ways into the
// cluster as full cards.
export function LabHomeCards(props: Props) {
  const { className, data, namespaces, helmData, crdsData, apiResources, vulnerabilities, capacityCardPossible, onNavigateToView, onNavigateToResourceKind, onNavigateToCerts, grouped, order } = props
  const networkPolicy = (
    <NetworkPolicyCard
      data={data}
      onNavigate={() => {
        const target = getNetworkPolicyResourceTarget(data.networkPolicyCoverage)
        if (target) onNavigateToResourceKind(target.kind, target.group)
        else onNavigateToView('resources')
      }}
    />
  )
  const certificates = <CertificatesCard data={data} onNavigate={onNavigateToCerts ?? (() => onNavigateToResourceKind('secrets', undefined, { type: ['TLS'] }))} />
  if (grouped) {
    const delivery = (
      <Section key="delivery" label="Delivery">
        <ChangesCard namespaces={namespaces} onNavigate={() => onNavigateToView('timeline')} />
        <HelmCard data={helmData} onNavigate={() => onNavigateToView('helm')} />
        <GitOpsCard data={data} apiResources={apiResources} onNavigate={() => onNavigateToView('gitops')} />
        <RolloutsCard apiResources={apiResources} onNavigateToKind={onNavigateToResourceKind} />
      </Section>
    )
    const posture = (
      <Section key="posture" label="Posture">
        <ChecksCard data={data} onNavigate={() => onNavigateToView('checks')} />
        <VulnerabilitiesCard row={vulnerabilities} />
        {certificates}
        {networkPolicy}
        <CostLabCard namespaces={namespaces} onNavigate={() => onNavigateToView('cost')} />
      </Section>
    )
    const platform = (
      <Section key="platform" label="Platform services">
        <PostgresCard namespaces={namespaces} apiResources={apiResources} />
        <BackupsCard apiResources={apiResources} />
        <AgentsCard namespaces={namespaces} apiResources={apiResources} />
      </Section>
    )
    return (
      <div className={clsx('flex min-w-0 flex-wrap content-start gap-x-4 gap-y-6', className)}>
        {order === 'platform-first' ? [delivery, platform, posture] : [delivery, posture, platform]}
      </div>
    )
  }
  return (
    <div className={clsx('min-w-0 space-y-6', className)}>
      <div className="grid grid-cols-[repeat(auto-fill,minmax(300px,1fr))] gap-4 [&>*:empty]:hidden">
        <ChangesCard namespaces={namespaces} onNavigate={() => onNavigateToView('timeline')} />
        <HelmCard data={helmData} onNavigate={() => onNavigateToView('helm')} />
        <GitOpsCard data={data} apiResources={apiResources} onNavigate={() => onNavigateToView('gitops')} />
        <RolloutsCard apiResources={apiResources} onNavigateToKind={onNavigateToResourceKind} />
        <PostgresCard namespaces={namespaces} apiResources={apiResources} />
        <BackupsCard apiResources={apiResources} />
        <AgentsCard namespaces={namespaces} apiResources={apiResources} />
        <StorageCard data={data} onNavigateToKind={onNavigateToResourceKind} />
        <CapacityLabCard enabled={capacityCardPossible} onNavigate={() => onNavigateToView('capacity')} />
        <CostLabCard namespaces={namespaces} onNavigate={() => onNavigateToView('cost')} />
        <ChecksCard data={data} onNavigate={() => onNavigateToView('checks')} />
        <VulnerabilitiesCard row={vulnerabilities} />
        {certificates}
        {networkPolicy}
        <TopologyCard data={data} onNavigate={() => onNavigateToView('topology')} />
        <TrafficCard data={data} onNavigate={() => onNavigateToView('traffic')} />
        <ApplicationsCard namespaces={namespaces} onNavigate={() => onNavigateToView('applications')} />
        <AllResourcesCard data={data} crds={crdsData} onNavigate={() => onNavigateToView('resources')} onNavigateToKind={onNavigateToResourceKind} />
      </div>
    </div>
  )
}

// A titled group of cards. It hides when none of its cards render, and takes
// the width its cards need, so two small sections share a row.
function Section({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <section className="hidden min-w-0 grow basis-[300px] has-[.lab-card]:block [&:has(.lab-card~.lab-card)]:basis-[616px] [&:has(.lab-card~.lab-card~.lab-card)]:basis-full">
      <h2 className="mb-2.5 text-xs font-semibold uppercase tracking-wider text-theme-text-tertiary">{label}</h2>
      <div className="grid grid-cols-[repeat(auto-fill,minmax(300px,1fr))] gap-4">{children}</div>
    </section>
  )
}

/** The four ways into the cluster, as a full-width row under the top section. */
export function ExploreRow({ data, namespaces, crdsData, onNavigateToView, onNavigateToResourceKind }: {
  data: DashboardResponse
  namespaces: string[]
  crdsData?: DashboardCRDsResponse
  onNavigateToView: (view: ExtendedMainView, params?: Record<string, string>) => void
  onNavigateToResourceKind: (kind: string, group?: string, filters?: Record<string, string[]>) => void
}) {
  return (
    <section>
      <h2 className="mb-2.5 text-xs font-semibold uppercase tracking-wider text-theme-text-tertiary">Explore</h2>
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-4">
        <TopologyCard data={data} onNavigate={() => onNavigateToView('topology')} />
        <TrafficCard data={data} onNavigate={() => onNavigateToView('traffic')} />
        <ApplicationsCard namespaces={namespaces} onNavigate={() => onNavigateToView('applications')} />
        <AllResourcesCard data={data} crds={crdsData} onNavigate={() => onNavigateToView('resources')} onNavigateToKind={onNavigateToResourceKind} />
      </div>
    </section>
  )
}

// Topology and Live Traffic used to show a fixed sketch that read as live data;
// at card size they show the drawing and the facts Radar has instead.
function TopologyCard({ data, onNavigate }: { data: DashboardResponse; onNavigate: () => void }) {
  const c = withZeros(data.resourceCounts)
  return (
    <LabCard
      title="Topology"
      art="topology"
      tone="info"
      calm
      calmText={<><span className="font-medium text-theme-text-primary">{c.services ?? 0} services, {c.deployments.total + c.statefulSets.total + c.daemonSets.total} workloads</span> in {c.namespaces ?? 0} namespaces. See how ingresses, services and workloads connect.</>}
      onNavigate={onNavigate}
    />
  )
}

function TrafficCard({ data, onNavigate }: { data: DashboardResponse; onNavigate: () => void }) {
  const source = data.trafficSummary ? trafficSourceName(data.trafficSummary.source) : undefined
  return (
    <LabCard
      title="Live Traffic"
      art="traffic"
      tone="info"
      status={source ? `From ${source}` : undefined}
      calm
      calmText={source ? 'See which services talk to each other, on which ports, and how much.' : 'No traffic source detected yet. Connect Hubble, Istio or Beyla to see which services talk to each other.'}
      onNavigate={onNavigate}
    />
  )
}

const APP_TONE = (health: string): CardTone =>
  /unhealthy|failed|missing|error/i.test(health) ? 'crit' : /degraded|warning|progress/i.test(health) ? 'warn' : /healthy|ok/i.test(health) ? 'ok' : 'quiet'

function ApplicationsCard({ namespaces, onNavigate }: { namespaces: string[]; onNavigate: () => void }) {
  const { data } = useApplications(namespaces)
  const apps = (data?.applications ?? []).filter((a) => a.category !== 'addon')
  const rank: Record<CardTone, number> = { crit: 0, alert: 1, warn: 2, info: 3, ok: 4, quiet: 5 }
  const sorted = [...apps].sort((a, b) => rank[APP_TONE(a.health)] - rank[APP_TONE(b.health)] || a.name.localeCompare(b.name))
  const bad = apps.filter((a) => ['crit', 'warn'].includes(APP_TONE(a.health))).length
  return (
    <LabCard title="Applications" art="applications" tone={bad ? 'warn' : 'info'} status={data ? `${apps.length} apps${bad ? ` · ${bad} unhealthy` : ''}` : undefined} onNavigate={onNavigate}>
      <div className="space-y-1">
        {sorted.slice(0, 5).map((a) => (
          <div key={a.key} className="flex items-center gap-2 text-xs">
            <span className={clsx('h-1.5 w-1.5 shrink-0 rounded-full', TONE_FILL[APP_TONE(a.health)])} />
            <span className="truncate font-medium text-theme-text-primary">{a.name}</span>
            <span className="truncate text-theme-text-tertiary">{a.namespace ?? `${a.namespaces?.length ?? 0} namespaces`}</span>
            <span className="ml-auto shrink-0 text-theme-text-tertiary">{a.versions?.[0]}</span>
          </div>
        ))}
        {data && apps.length === 0 && <div className="text-xs text-theme-text-tertiary">No applications found in this scope.</div>}
      </div>
    </LabCard>
  )
}

function AllResourcesCard({ data, crds, onNavigate, onNavigateToKind }: {
  data: DashboardResponse
  crds?: DashboardCRDsResponse
  onNavigate: () => void
  onNavigateToKind: (kind: string, group?: string) => void
}) {
  const c = withZeros(data.resourceCounts)
  const n = (v?: number) => v ?? 0
  const groups: { label: string; value: number; kind: string }[] = [
    { label: 'Workloads', value: c.deployments.total + c.statefulSets.total + c.daemonSets.total + c.cronJobs.total, kind: 'deployments' },
    { label: 'Pods', value: c.pods.total, kind: 'pods' },
    { label: 'Services', value: n(c.services), kind: 'services' },
    { label: 'Config & secrets', value: n(c.configMaps) + n(c.secrets), kind: 'configmaps' },
    { label: 'Namespaces', value: n(c.namespaces), kind: 'namespaces' },
    { label: 'Volume claims', value: c.pvcs.total, kind: 'persistentvolumeclaims' },
  ]
  // API plumbing, not something people run.
  const top = (crds?.topCRDs ?? []).filter((crd) => crd.kind !== 'APIService')
  return (
    <LabCard title="All resources" art="resources" tone="info" linkedBody onNavigate={onNavigate}>
      <div className="grid grid-cols-3 gap-x-1 gap-y-0.5">
        {groups.map((g) => (
          <button key={g.label} type="button" onClick={() => onNavigateToKind(g.kind)} className="-mx-1 rounded-md px-1 py-1 text-left hover:bg-theme-hover">
            <div className="num text-base font-semibold leading-tight tabular-nums text-theme-text-primary">{g.value.toLocaleString()}</div>
            <div className="truncate text-[11px] text-theme-text-tertiary">{g.label}</div>
          </button>
        ))}
      </div>
      {top.length > 0 && (
        <div className="mt-auto flex flex-wrap gap-1 pt-2">
          {top.slice(0, 4).map((crd) => (
            <button
              key={`${crd.group}/${crd.name}`}
              type="button"
              onClick={() => onNavigateToKind(crd.name, crd.group)}
              className="rounded-md bg-theme-elevated px-1.5 py-0.5 text-[11px] text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary"
            >
              {crd.kind} <span className="num tabular-nums text-theme-text-tertiary">{crd.count}</span>
            </button>
          ))}
        </div>
      )}
    </LabCard>
  )
}
