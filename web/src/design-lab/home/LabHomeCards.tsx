import { clsx } from 'clsx'
import type { AuditCardVulnerabilities } from '@skyhook-io/k8s-ui'
import { useApplications, type DashboardCRDsResponse, type DashboardHelmSummary, type DashboardResponse } from '../../api/client'
import type { APIResource } from '../../types'
import type { ExtendedMainView } from '../../types'
import { trafficSourceName } from '../../components/home/TrafficSummary'
import { getNetworkPolicyResourceTarget } from '../../utils/navigation'
import { LabCard, TONE_FILL, type CardTone } from './LabCard'
import { withZeros } from './LabHomeTop'
import { useResourceCounts } from '../../hooks/useResourceCounts'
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
  const { className, data, namespaces, helmData, apiResources, vulnerabilities, capacityCardPossible, onNavigateToView, onNavigateToResourceKind, onNavigateToCerts, grouped, order } = props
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
        <HelmCard data={helmData} namespaces={namespaces} onNavigate={() => onNavigateToView('helm')} />
        <GitOpsCard data={data} apiResources={apiResources} showWhenAbsent onNavigate={() => onNavigateToView('gitops')} />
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
        <Explore data={data} namespaces={namespaces} apiResources={apiResources} onNavigateToView={onNavigateToView} onNavigateToResourceKind={onNavigateToResourceKind} />
        {order === 'platform-first' ? [delivery, platform, posture] : [delivery, posture, platform]}
      </div>
    )
  }
  return (
    <div className={clsx('min-w-0 space-y-6', className)}>
      <div className="grid grid-cols-[repeat(auto-fill,minmax(300px,1fr))] gap-4 [&>*:empty]:hidden">
        <ChangesCard namespaces={namespaces} onNavigate={() => onNavigateToView('timeline')} />
        <HelmCard data={helmData} namespaces={namespaces} onNavigate={() => onNavigateToView('helm')} />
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
      </div>
      <Explore data={data} namespaces={namespaces} apiResources={apiResources} onNavigateToView={onNavigateToView} onNavigateToResourceKind={onNavigateToResourceKind} />
    </div>
  )
}

// A titled group of cards that fills its row: two cards share the width
// rather than leave an empty slot. It hides when none of its cards render.
function Section({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <section className="hidden w-full min-w-0 has-[.lab-card]:block">
      <h2 className="mb-2.5 text-xs font-semibold uppercase tracking-wider text-theme-text-tertiary">{label}</h2>
      <div className="grid grid-cols-[repeat(auto-fit,minmax(300px,1fr))] gap-4">{children}</div>
    </section>
  )
}

/** The four ways into the cluster: four short cards across, or two by two when the column is narrow. */
function Explore({ data, namespaces, apiResources, onNavigateToView, onNavigateToResourceKind }: {
  data: DashboardResponse
  namespaces: string[]
  apiResources?: APIResource[]
  onNavigateToView: (view: ExtendedMainView, params?: Record<string, string>) => void
  onNavigateToResourceKind: (kind: string, group?: string, filters?: Record<string, string[]>) => void
}) {
  return (
    <section className="@container w-full">
      <h2 className="mb-2.5 text-xs font-semibold uppercase tracking-wider text-theme-text-tertiary">Explore</h2>
      <div className="grid grid-cols-1 gap-3 @[420px]:grid-cols-2 @[840px]:grid-cols-4">
        <AllResourcesCard data={data} namespaces={namespaces} apiResources={apiResources} onNavigate={() => onNavigateToView('resources')} onNavigateToKind={onNavigateToResourceKind} />
        <ApplicationsCard namespaces={namespaces} onNavigate={() => onNavigateToView('applications')} />
        <TopologyCard data={data} onNavigate={() => onNavigateToView('topology')} />
        <TrafficCard data={data} onNavigate={() => onNavigateToView('traffic')} />
      </div>
    </section>
  )
}

function TopologyCard({ data, onNavigate }: { data: DashboardResponse; onNavigate: () => void }) {
  const c = withZeros(data.resourceCounts)
  const workloads = c.deployments.total + c.statefulSets.total + c.daemonSets.total
  return (
    <LabCard compact title="Topology" art="topology" tone="info" status={`${c.services ?? 0} services`} onNavigate={onNavigate}>
      <p className="text-xs leading-snug text-theme-text-secondary">How ingresses, services and {workloads} workloads connect, across {c.namespaces ?? 0} namespaces.</p>
    </LabCard>
  )
}

function TrafficCard({ data, onNavigate }: { data: DashboardResponse; onNavigate: () => void }) {
  const source = data.trafficSummary ? trafficSourceName(data.trafficSummary.source) : undefined
  return (
    <LabCard compact title="Live Traffic" art="traffic" tone={source ? 'info' : 'quiet'} status={source ? `From ${source}` : 'No source yet'} onNavigate={onNavigate}>
      <p className="text-xs leading-snug text-theme-text-secondary">
        {source ? 'Which services talk to each other, on which ports, and how much.' : 'Connect Hubble, Istio or Beyla to see which services talk to each other.'}
      </p>
    </LabCard>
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
    <LabCard compact title="Applications" art="applications" tone={bad ? 'warn' : 'info'} status={data ? `${apps.length} apps${bad ? ` · ${bad} unhealthy` : ''}` : undefined} onNavigate={onNavigate}>
      <div className="space-y-0.5">
        {sorted.slice(0, 3).map((a) => (
          <div key={a.key} className="flex items-center gap-2 text-xs">
            <span className={clsx('h-1.5 w-1.5 shrink-0 rounded-full', TONE_FILL[APP_TONE(a.health)])} />
            <span className="truncate font-medium text-theme-text-primary">{a.name}</span>
            <span className="ml-auto shrink-0 text-theme-text-tertiary">{a.versions?.[0]}</span>
          </div>
        ))}
        {data && apps.length === 0 && <div className="text-xs text-theme-text-tertiary">No applications found in this scope.</div>}
      </div>
    </LabCard>
  )
}

function AllResourcesCard({ data, namespaces, apiResources, onNavigate, onNavigateToKind }: {
  data: DashboardResponse
  namespaces: string[]
  apiResources?: APIResource[]
  onNavigate: () => void
  onNavigateToKind: (kind: string, group?: string) => void
}) {
  // The Resources sidebar's own counts, so the card and the sidebar agree.
  const { data: counts } = useResourceCounts(namespaces)
  const listable = (apiResources ?? []).filter((r) => r.verbs.includes('list'))
  const custom = listable.filter((r) => r.isCrd)
  let objects = 0
  let kindsInUse = 0
  let customInUse = 0
  let uncounted = 0
  for (const r of listable) {
    const n = counts?.counts[r.group ? `${r.group}/${r.kind}` : r.kind]
    if (n === undefined) { uncounted++; continue }
    objects += n
    if (n > 0) { kindsInUse++; if (r.isCrd) customInUse++ }
  }
  // Kinds the sidebar hasn't counted yet (shown there as "–") make every sum a floor.
  const floor = uncounted > 0 || (counts?.forbidden?.length ?? 0) > 0 ? '≥' : ''
  const c = withZeros(data.resourceCounts)
  return (
    <LabCard compact title="All resources" art="resources" tone="info" status={apiResources ? `${custom.length} custom kinds installed` : undefined} linkedBody onNavigate={onNavigate}>
      <div className="grid grid-cols-3 gap-x-1">
        <button type="button" onClick={onNavigate} className="-mx-1 min-w-0 rounded-md px-1 py-0.5 text-left hover:bg-theme-hover" title={floor ? 'Some kinds haven’t been counted yet' : undefined}>
          <div className="num text-sm font-semibold leading-tight tabular-nums text-theme-text-primary">{counts ? `${floor}${objects.toLocaleString()}` : '–'}</div>
          <div className="truncate text-[11px] text-theme-text-tertiary">objects</div>
        </button>
        <button type="button" onClick={onNavigate} className="-mx-1 min-w-0 rounded-md px-1 py-0.5 text-left hover:bg-theme-hover">
          <div className="num text-sm font-semibold leading-tight tabular-nums text-theme-text-primary">{counts ? `${floor}${kindsInUse}` : '–'}</div>
          <div className="truncate text-[11px] text-theme-text-tertiary">kinds in use</div>
        </button>
        <button type="button" onClick={() => onNavigateToKind('namespaces')} className="-mx-1 min-w-0 rounded-md px-1 py-0.5 text-left hover:bg-theme-hover">
          <div className="num text-sm font-semibold leading-tight tabular-nums text-theme-text-primary">{(c.namespaces ?? 0).toLocaleString()}</div>
          <div className="truncate text-[11px] text-theme-text-tertiary">namespaces</div>
        </button>
      </div>
      {counts && <div className="mt-1.5 truncate text-[11px] text-theme-text-tertiary">{floor}{customInUse} of the custom kinds have objects</div>}
    </LabCard>
  )
}
