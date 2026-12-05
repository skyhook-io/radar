import { clsx } from 'clsx'
import { ArrowRight, Boxes, LayoutGrid } from 'lucide-react'
import type { AuditCardVulnerabilities } from '@skyhook-io/k8s-ui'
import { useApplications, type DashboardCRDsResponse, type DashboardHelmSummary, type DashboardResponse } from '../../api/client'
import type { APIResource } from '../../types'
import type { ExtendedMainView } from '../../types'
import { TopologyPreview } from '../../components/home/TopologyPreview'
import { TrafficSummary } from '../../components/home/TrafficSummary'
import { getNetworkPolicyResourceTarget } from '../../utils/navigation'
import { useLab } from '../labContext'
import { Drawing } from '../PageDrawing'
import { CARD_DRAWINGS } from '../cardDrawings'
import { TONE_FILL, type CardTone } from './LabCard'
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
}

// The lab's Home: a status grid where each card is either calm (a drawing and
// one sentence) or shows what needs attention, then the four ways into the
// cluster as full cards.
export function LabHomeCards(props: Props) {
  const { className, data, namespaces, helmData, crdsData, apiResources, vulnerabilities, capacityCardPossible, onNavigateToView, onNavigateToResourceKind, onNavigateToCerts } = props
  return (
    <div className={clsx('min-w-0 space-y-6', className)}>
      <div className="grid grid-flow-row-dense grid-cols-[repeat(auto-fill,minmax(300px,1fr))] gap-4 [&>*:empty]:hidden">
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
        <CertificatesCard data={data} onNavigate={onNavigateToCerts ?? (() => onNavigateToResourceKind('secrets', undefined, { type: ['TLS'] }))} />
        <NetworkPolicyCard
          data={data}
          onNavigate={() => {
            const target = getNetworkPolicyResourceTarget(data.networkPolicyCoverage)
            if (target) onNavigateToResourceKind(target.kind, target.group)
            else onNavigateToView('resources')
          }}
        />
      </div>

      <section>
        <h2 className="mb-3 text-xs font-medium text-theme-text-tertiary">Explore the cluster</h2>
        <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
          <Example><TopologyPreview counts={data.resourceCounts} onNavigate={() => onNavigateToView('topology')} /></Example>
          <Example><TrafficSummary data={data.trafficSummary} onNavigate={() => onNavigateToView('traffic')} /></Example>
          <ApplicationsCard namespaces={namespaces} onNavigate={() => onNavigateToView('applications')} />
          <AllResourcesCard data={data} crds={crdsData} onNavigate={() => onNavigateToView('resources')} onNavigateToKind={onNavigateToResourceKind} />
        </div>
      </section>
    </div>
  )
}

// Topology and Live Traffic draw a fixed sketch, not this cluster: say so.
function Example({ children }: { children: React.ReactNode }) {
  return (
    <div className="relative">
      {children}
      <span className="pointer-events-none absolute right-4 top-[52px] rounded-full bg-theme-elevated px-2 py-0.5 text-[10px] font-medium text-theme-text-tertiary">Example, not this cluster</span>
    </div>
  )
}

function ExploreFrame({ icon: Icon, title, fact, art, children, footer, onNavigate }: {
  icon: typeof Boxes
  title: string
  fact?: string
  art: 'applications' | 'resources'
  children: React.ReactNode
  footer: string
  onNavigate: () => void
}) {
  const { homeArt, art: style } = useLab()
  return (
    <div className="flex h-[260px] flex-col overflow-hidden rounded-xl bg-theme-surface shadow-theme-sm">
      <button type="button" onClick={onNavigate} className="flex items-center justify-between gap-3 border-b border-theme-border/50 px-5 py-3 text-left">
        <span className="flex items-center gap-2">
          {homeArt === 'on' ? <Drawing drawing={CARD_DRAWINGS[art]} drawingStyle={style === 'off' ? 'mixed' : style} tone="info" size={20} /> : <Icon className="h-4 w-4 text-theme-text-tertiary" />}
          <span className="text-xs font-semibold uppercase tracking-wider text-theme-text-secondary">{title}</span>
        </span>
        {fact && <span className="truncate text-[11px] tabular-nums text-theme-text-tertiary">{fact}</span>}
      </button>
      <div className="min-h-0 flex-1 overflow-hidden px-3 py-2">{children}</div>
      <button
        type="button"
        onClick={onNavigate}
        className="group flex items-center justify-end gap-1.5 border-t border-theme-border/50 px-4 py-1.5 text-[10px] font-semibold uppercase tracking-wider text-theme-text-secondary hover:text-theme-text-primary"
      >
        {footer}
        <ArrowRight className="h-3.5 w-3.5 transition-transform group-hover:translate-x-0.5" />
      </button>
    </div>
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
    <ExploreFrame icon={LayoutGrid} art="applications" title="Applications" fact={data ? `${apps.length} apps${bad ? ` · ${bad} unhealthy` : ''}` : undefined} footer="Open applications" onNavigate={onNavigate}>
      <div className="divide-y divide-theme-border/40">
        {sorted.slice(0, 6).map((a) => (
          <div key={a.key} className="flex items-center gap-2 px-2 py-1.5 text-xs">
            <span className={clsx('h-1.5 w-1.5 shrink-0 rounded-full', TONE_FILL[APP_TONE(a.health)])} />
            <span className="truncate font-medium text-theme-text-primary">{a.name}</span>
            <span className="truncate text-theme-text-tertiary">{a.namespace ?? `${a.namespaces?.length ?? 0} namespaces`}</span>
            <span className="ml-auto shrink-0 text-theme-text-tertiary">{a.versions?.[0]}</span>
          </div>
        ))}
        {data && apps.length === 0 && <div className="px-2 py-6 text-xs text-theme-text-tertiary">No applications found in this scope.</div>}
      </div>
    </ExploreFrame>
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
    { label: 'Ingress & routes', value: n(c.ingresses) + n(c.routes) + n(c.gateways), kind: 'ingresses' },
    { label: 'Config & secrets', value: n(c.configMaps) + n(c.secrets), kind: 'configmaps' },
    { label: 'Namespaces', value: n(c.namespaces), kind: 'namespaces' },
  ]
  // API plumbing, not something people run.
  const top = (crds?.topCRDs ?? []).filter((crd) => crd.kind !== 'APIService')
  return (
    <ExploreFrame icon={Boxes} art="resources" title="All resources" fact={top.length ? 'Most-used custom kinds below' : undefined} footer="Browse resources" onNavigate={onNavigate}>
      <div className="grid grid-cols-3 gap-1">
        {groups.map((g) => (
          <button key={g.label} type="button" onClick={() => onNavigateToKind(g.kind)} className="rounded-md px-2 py-1.5 text-left hover:bg-theme-hover">
            <div className="num text-lg font-semibold leading-tight tabular-nums text-theme-text-primary">{g.value.toLocaleString()}</div>
            <div className="truncate text-[11px] text-theme-text-tertiary">{g.label}</div>
          </button>
        ))}
      </div>
      {top.length > 0 && (
        <div className="mt-2 flex flex-wrap gap-1.5 px-1">
          {top.slice(0, 6).map((crd) => (
            <button
              key={`${crd.group}/${crd.name}`}
              type="button"
              onClick={() => onNavigateToKind(crd.name, crd.group)}
              className="rounded-md bg-theme-elevated px-2 py-0.5 text-[11px] text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary"
            >
              {crd.kind} <span className="num tabular-nums text-theme-text-tertiary">{crd.count}</span>
            </button>
          ))}
        </div>
      )}
    </ExploreFrame>
  )
}
