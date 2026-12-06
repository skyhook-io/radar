import { clsx } from 'clsx'
import type { AuditCardVulnerabilities } from '@skyhook-io/k8s-ui'
import { categorizeResources } from '@skyhook-io/k8s-ui'
import { useApplications, type DashboardCRDsResponse, type DashboardHelmSummary, type DashboardResponse } from '../../api/client'
import type { APIResource } from '../../types'
import type { ExtendedMainView } from '../../types'
import { trafficSourceName } from '../../components/home/TrafficSummary'
import { getNetworkPolicyResourceTarget } from '../../utils/navigation'
import { LabCard, Figure, SplitBar, TONE_FILL, type CardTone } from './LabCard'
import { withZeros } from './LabHomeTop'
import { useResourceCounts } from '../../hooks/useResourceCounts'
import { usePrometheusStatus } from '../../api/client'
import { hasPrometheusCharts } from '../../api/prometheusCharts'
import { hasVulnerabilityReports } from '../../api/vulnerabilities'
import { useWorkspaceNavigate } from '../../components/workspace/useWorkspaceNavigate'
import {
  AgentsCard,
  AlsoInRadarCard,
  NetworkPolicyCard,
  RightsizingCard,
  useOpenRightsizing,
  type Feature,
  BackupsCard,
  CapacityLabCard,
  CertificatesCard,
  ChangesCard,
  ChecksCard,
  CostLabCard,
  GitOpsCard,
  HelmCard,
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
  onNavigateToUpgradeImpact?: () => void
  /** Sections by the question each answers; Capacity and Storage move into the top section. */
  grouped?: boolean
  order?: string
}

// The lab's Home: a status grid where each card is either calm (a drawing and
// one sentence) or shows what needs attention, then the four ways into the
// cluster as full cards.
export function LabHomeCards(props: Props) {
  const { className, data, namespaces, helmData, apiResources, vulnerabilities, capacityCardPossible, onNavigateToView, onNavigateToResourceKind, onNavigateToCerts, onNavigateToUpgradeImpact, grouped, order } = props
  const { data: promStatus } = usePrometheusStatus()
  const prometheus = hasPrometheusCharts(promStatus)
  const openRightsizing = useOpenRightsizing()
  const navigate = useWorkspaceNavigate()
  // The ungrouped layout keeps its own card; grouped Posture folds this into Best practices.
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
  // What this cluster could show but doesn't yet, most useful first. Upgrade
  // impact needs nothing installed; the others name what they need.
  const next = nextMinor(data.cluster.version)
  const features: Feature[] = [
    ...(onNavigateToUpgradeImpact ? [{ title: 'Upgrade impact', text: `What breaks on Kubernetes ${next ?? 'the next version'}: removed APIs still in use, and add-ons to upgrade first.`, open: onNavigateToUpgradeImpact }] : []),
    ...(apiResources && !hasVulnerabilityReports(apiResources) ? [{ title: 'Vulnerabilities', text: 'Install Trivy Operator to see which running images carry critical CVEs, and which have a fix.', open: () => navigate('/checks/vulnerabilities') }] : []),
    ...(promStatus && !prometheus ? [{ title: 'Rightsizing', text: 'Connect Prometheus to see which workloads request more CPU and memory than they use.', open: openRightsizing }] : []),
  ]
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
        <CostLabCard namespaces={namespaces} onNavigate={() => onNavigateToView('cost')} />
        <RightsizingCard data={data} prometheus={prometheus} />
        <AlsoInRadarCard features={features} />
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
      <div className={clsx('flex min-w-0 flex-wrap content-start gap-x-4 gap-y-4 2xl:gap-y-6', className)}>
        <Explore data={data} namespaces={namespaces} apiResources={apiResources} onNavigateToView={onNavigateToView} />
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
      <Explore data={data} namespaces={namespaces} apiResources={apiResources} onNavigateToView={onNavigateToView} />
    </div>
  )
}

// A titled group of cards that fills its row: two cards share the width
// rather than leave an empty slot. It hides when none of its cards render.
function Section({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <section className="hidden w-full min-w-0 has-[.lab-card]:block">
      <h2 className="mb-1.5 2xl:mb-2 text-xs font-semibold uppercase tracking-wider text-theme-text-tertiary">{label}</h2>
      {/* The showcase only fills a free slot in the first row of four. */}
      <div className="grid grid-cols-[repeat(auto-fit,minmax(220px,1fr))] gap-3 2xl:gap-4 [&>.lab-showcase:nth-child(n+5)]:hidden">{children}</div>
    </section>
  )
}

/** The four ways into the cluster: four short cards across, or two by two when the column is narrow. */
function Explore({ data, namespaces, apiResources, onNavigateToView }: {
  data: DashboardResponse
  namespaces: string[]
  apiResources?: APIResource[]
  onNavigateToView: (view: ExtendedMainView, params?: Record<string, string>) => void
}) {
  return (
    <section className="@container w-full">
      <h2 className="mb-1.5 2xl:mb-2 text-xs font-semibold uppercase tracking-wider text-theme-text-tertiary">Explore</h2>
      <div className="grid grid-cols-1 gap-3 2xl:gap-4 @[560px]:grid-cols-2 @[1440px]:grid-cols-4">
        <AllResourcesCard namespaces={namespaces} apiResources={apiResources} onNavigate={() => onNavigateToView('resources')} />
        <ApplicationsCard namespaces={namespaces} onNavigate={() => onNavigateToView('applications')} />
        <TopologyCard data={data} onNavigate={() => onNavigateToView('topology')} />
        <TrafficCard data={data} onNavigate={() => onNavigateToView('traffic')} />
      </div>
    </section>
  )
}

// Topology and Traffic are illustrated, not previewed: a real graph at card size
// is unreadable. The drawing names no objects and the text carries the real facts.
function TopologyCard({ data, onNavigate }: { data: DashboardResponse; onNavigate: () => void }) {
  const c = withZeros(data.resourceCounts)
  const workloads = c.deployments.total + c.statefulSets.total + c.daemonSets.total
  const entry = [c.ingresses && `${c.ingresses} ${c.ingresses === 1 ? 'ingress' : 'ingresses'}`, c.gateways && `${c.gateways} ${c.gateways === 1 ? 'gateway' : 'gateways'}`, c.routes && `${c.routes} routes`].filter(Boolean).join(' · ')
  return (
    <LabCard hero title="Topology" art="topology" tone="info" status="How the cluster connects" onNavigate={onNavigate}>
      <div className="grid grid-cols-2 gap-x-3 gap-y-2">
        <Figure value={c.services ?? 0} label="services" />
        <Figure value={workloads} label="workloads" />
      </div>
      <p className="mt-2.5 text-xs leading-snug text-theme-text-secondary">
        {entry ? `Traffic enters through ${entry}.` : 'No ingresses or gateways in this scope.'} Across {c.namespaces ?? 0} namespaces.
      </p>
    </LabCard>
  )
}

function TrafficCard({ data, onNavigate }: { data: DashboardResponse; onNavigate: () => void }) {
  const source = data.trafficSummary ? trafficSourceName(data.trafficSummary.source) : undefined
  return (
    <LabCard hero title="Live Traffic" art="traffic" tone={source ? 'info' : 'quiet'} status={source ? `From ${source}` : 'No source yet'} onNavigate={onNavigate}>
      <p className="text-[13px] leading-snug text-theme-text-secondary">
        {source ? 'Which services talk to each other, on which ports, and how much, as it happens.' : 'See which services talk to each other, on which ports, and how much.'}
      </p>
      {!source && <p className="mt-2 text-xs leading-snug text-theme-text-tertiary">Works with Hubble (Cilium), Istio or Beyla. Open it to see what this cluster needs.</p>}
    </LabCard>
  )
}

const APP_TONE = (health: string): CardTone =>
  /unhealthy|failed|missing|error/i.test(health) ? 'crit' : /degraded|warning|progress/i.test(health) ? 'warn' : /healthy|ok/i.test(health) ? 'ok' : 'quiet'

function ApplicationsCard({ namespaces, onNavigate }: { namespaces: string[]; onNavigate: () => void }) {
  const { data } = useApplications(namespaces)
  const apps = (data?.applications ?? []).filter((a) => a.category !== 'addon')
  const tally = { crit: 0, alert: 0, warn: 0, info: 0, ok: 0, quiet: 0 } as Record<CardTone, number>
  for (const a of apps) tally[APP_TONE(a.health)]++
  const bad = tally.crit + tally.warn
  const problems = apps.filter((a) => ['crit', 'warn'].includes(APP_TONE(a.health)))
  return (
    <LabCard title="Applications" art="applications" tone={tally.crit ? 'crit' : bad ? 'warn' : 'info'} status={data ? `${apps.length} apps${bad ? ` · ${bad} unhealthy` : ''}` : undefined} onNavigate={onNavigate}>
      {data && apps.length > 0 && (
        <>
          <SplitBar parts={[{ value: tally.crit, tone: 'crit' }, { value: tally.warn, tone: 'warn' }, { value: tally.ok, tone: 'ok' }, { value: tally.quiet, tone: 'quiet' }]} />
          <div className="mt-1.5 text-[11px] text-theme-text-tertiary">
            {[tally.ok && `${tally.ok} healthy`, tally.warn && `${tally.warn} degraded`, tally.crit && `${tally.crit} unhealthy`, tally.quiet && `${tally.quiet} no health reported`].filter(Boolean).join(' · ')}
          </div>
          {problems.length === 0 && (
            <p className="mt-2 text-xs leading-snug text-theme-text-secondary">
              {tally.ok ? `All ${tally.ok} apps that report health are healthy.` : 'No app reports its health.'}
            </p>
          )}
          {problems.slice(0, 4).map((a) => (
            <div key={a.key} className="mt-1.5 flex items-center gap-2 text-xs">
              <span className={clsx('h-1.5 w-1.5 shrink-0 rounded-full', TONE_FILL[APP_TONE(a.health)])} />
              <span className="truncate font-medium text-theme-text-primary">{a.name}</span>
              <span className="ml-auto shrink-0 text-theme-text-tertiary">{a.health}</span>
            </div>
          ))}
        </>
      )}
      {data && apps.length === 0 && <div className="text-xs text-theme-text-tertiary">No applications found in this scope.</div>}
    </LabCard>
  )
}

// The Resources sidebar's own categories and counts, so the card and the sidebar agree.
const RESOURCE_GROUPS = ['Workloads', 'Networking', 'Configuration', 'Storage', 'Access Control']

function AllResourcesCard({ namespaces, apiResources, onNavigate }: {
  namespaces: string[]
  apiResources?: APIResource[]
  onNavigate: () => void
}) {
  const { data: counts } = useResourceCounts(namespaces)
  const listable = (apiResources ?? []).filter((r) => r.verbs.includes('list'))
  const count = (r: APIResource) => counts?.counts[r.group ? `${r.group}/${r.kind}` : r.kind]
  const sum = (rs: APIResource[]) => rs.reduce((n, r) => n + (count(r) ?? 0), 0)
  const categories = categorizeResources(listable)
  const rows = RESOURCE_GROUPS.map((name) => ({ name, objects: sum(categories.find((c) => c.name === name)?.resources ?? []) }))
  const custom = listable.filter((r) => r.isCrd)
  const customInUse = custom.filter((r) => (count(r) ?? 0) > 0).length
  rows.push({ name: `Custom resources · ${customInUse} kinds`, objects: sum(custom) })
  const uncounted = listable.some((r) => count(r) === undefined) || (counts?.forbidden?.length ?? 0) > 0
  return (
    <LabCard title="All resources" art="resources" tone="info" status={apiResources ? `${listable.length} kinds installed` : undefined} onNavigate={onNavigate}>
      <div className="space-y-1" title={uncounted ? 'Kinds Radar hasn’t loaded yet, or can’t read, aren’t counted' : undefined}>
        {rows.map((row) => (
          <div key={row.name} className="flex items-baseline gap-2 text-xs">
            <span className="truncate text-theme-text-secondary">{row.name}</span>
            <span className="min-w-4 flex-1 border-b border-dotted border-theme-border" />
            <span className="num shrink-0 tabular-nums text-theme-text-primary">{counts ? row.objects.toLocaleString() : '–'}</span>
          </div>
        ))}
      </div>
    </LabCard>
  )
}

function nextMinor(version?: string): string | undefined {
  const m = version?.match(/^v?(\d+)\.(\d+)/)
  return m ? `${m[1]}.${Number(m[2]) + 1}` : undefined
}
