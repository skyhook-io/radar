import { useLayoutEffect, useRef, type ReactNode } from 'react'
import { clsx } from 'clsx'
import type { AuditCardVulnerabilities } from '@skyhook-io/k8s-ui'
import { categorizeResources, pluralize } from '@skyhook-io/k8s-ui'
import { Tooltip } from '../ui/Tooltip'
import { formatRelativeAgeTime } from '@skyhook-io/k8s-ui/utils/format'
import { boundedCountLabel } from '@skyhook-io/k8s-ui/utils/resource-coverage'
import { isRadarFeatureUnsupported } from '../../api/radarFeatures'
import { useApplications, type DashboardResponse } from '../../api/client'
import type { APIResource } from '../../types'
import type { ExtendedMainView } from '../../types'
import { trafficSourceName } from '../traffic/sourceName'
import { HomeCard, Figure, formatCount, needAttention, SplitBar, TONE_FILL, type CardTone } from './HomeCard'
import { withZeros } from './HomeTop'
import { cardGridLayout } from './cardGrid'
import { UnreadAreasLine, UnreadAreasProvider } from './homeUnread'
import { useIsFeatureDisabled } from '../../context/NavCustomization'
import { useResourceCounts } from '../../hooks/useResourceCounts'
import { lowerBound } from '../../api/resourceLists'
import { usePrometheusStatus } from '../../api/client'
import { hasPrometheusCharts } from '../../api/prometheusCharts'
import { hasVulnerabilityReports } from '../../api/vulnerabilities'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import {
  AgentsCard,
  AlsoInRadarCard,
  RightsizingCard,
  useOpenRightsizing,
  type Feature,
  BackupsCard,
  CertificatesCard,
  ChangesCard,
  ChecksCard,
  CostCard,
  GitOpsCard,
  HelmCard,
  PostgresCard,
  RolloutsCard,
  VulnerabilitiesCard,
} from './homeStatusCards'

interface Props {
  className?: string
  data: DashboardResponse
  namespaces: string[]
  apiResources?: APIResource[]
  vulnerabilities?: AuditCardVulnerabilities
  onNavigateToView: (view: ExtendedMainView, params?: Record<string, string>) => void
  onNavigateToResourceKind: (kind: string, group?: string, filters?: Record<string, string[]>) => void
  onNavigateToCerts?: () => void
  onNavigateToUpgradeImpact?: () => void
}

// Home's cards: the ways into the cluster first, then one section per question
// (what changed, what is at risk, how the platform services are doing). Each
// card is either calm (a drawing and one sentence) or shows what needs attention.
export function HomeSections(props: Props) {
  const { className, data, namespaces, apiResources, vulnerabilities, onNavigateToView, onNavigateToResourceKind, onNavigateToCerts, onNavigateToUpgradeImpact } = props
  const { data: promStatus } = usePrometheusStatus()
  const prometheus = hasPrometheusCharts(promStatus)
  const openRightsizing = useOpenRightsizing()
  const navigate = useWorkspaceNavigate()
  // An embedding host can turn these off; their cards and pointers go with them.
  const checksDisabled = useIsFeatureDisabled('checks')
  const costDisabled = useIsFeatureDisabled('cost')
  const trafficDisabled = useIsFeatureDisabled('traffic')
  // What this cluster could show but doesn't yet, most useful first. Upgrade
  // impact needs nothing installed; the others name what they need.
  const next = nextMinor(data.cluster.version)
  const features: Feature[] = [
    ...(onNavigateToUpgradeImpact && !checksDisabled ? [{ title: 'Upgrade impact', text: `What breaks on Kubernetes ${next ?? 'the next version'}: removed APIs still in use, and add-ons to upgrade first.`, open: onNavigateToUpgradeImpact }] : []),
    ...(apiResources && !checksDisabled && !hasVulnerabilityReports(apiResources) ? [{ title: 'Vulnerabilities', text: 'Install Trivy Operator to see which running images carry critical CVEs, and which have a fix.', open: () => navigate('/checks/vulnerabilities') }] : []),
    ...(promStatus && !prometheus ? [{ title: 'Rightsizing', text: 'Connect Prometheus to see which workloads request more CPU and memory than they use.', open: openRightsizing }] : []),
  ]
  return (
    <div className={clsx('flex min-w-0 flex-wrap content-start gap-x-4 gap-y-4 2xl:gap-y-6', className)}>
      <UnreadAreasProvider render={(areas) => <UnreadAreasLine areas={areas} />}>
      <Explore data={data} namespaces={namespaces} apiResources={apiResources} trafficDisabled={trafficDisabled} onNavigateToView={onNavigateToView} />
      <Section label="Delivery">
        <ChangesCard namespaces={namespaces} onNavigate={() => onNavigateToView('timeline')} />
        <HelmCard namespaces={namespaces} onNavigate={() => onNavigateToView('helm')} />
        <GitOpsCard data={data} namespaces={namespaces} apiResources={apiResources} showWhenAbsent onNavigate={() => onNavigateToView('gitops')} />
        <RolloutsCard namespaces={namespaces} apiResources={apiResources} onNavigateToKind={onNavigateToResourceKind} />
      </Section>
      <Section label="Posture">
        {!checksDisabled && <ChecksCard data={data} onNavigate={() => onNavigateToView('checks')} onOpenCheck={(checkID) => onNavigateToView('checks', { q: checkID })} />}
        {!checksDisabled && <VulnerabilitiesCard row={vulnerabilities} />}
        {/* Counted only from cert-manager, the certificates are its Certificates, not Secrets the user can't list. */}
        <CertificatesCard data={data} onNavigate={onNavigateToCerts ?? (data.certificateHealth?.certManager && data.certificateHealth.certManager === data.certificateHealth.total ? () => onNavigateToResourceKind('certificates', 'cert-manager.io') : () => onNavigateToResourceKind('secrets', undefined, { type: ['TLS'] }))} />
        {!costDisabled && <CostCard namespaces={namespaces} onNavigate={() => onNavigateToView('cost')} />}
        <RightsizingCard data={data} prometheus={prometheus} />
        <AlsoInRadarCard features={features} />
      </Section>
      <Section label="Platform services">
        <PostgresCard namespaces={namespaces} apiResources={apiResources} />
        <BackupsCard apiResources={apiResources} />
        <AgentsCard namespaces={namespaces} apiResources={apiResources} />
      </Section>
      </UnreadAreasProvider>
    </div>
  )
}

// A titled group of cards that fills its row: two cards share the width
// rather than leave an empty slot. It hides when none of its cards render.
function Section({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <section className="hidden w-full min-w-0 has-[.home-card]:block">
      <h2 className="mb-1.5 2xl:mb-2 text-xs font-semibold uppercase tracking-wider text-theme-text-tertiary">{label}</h2>
      {/* The showcase only fills a free slot in the first row of four. */}
      <CardGrid className="gap-3 2xl:gap-4 [&>.home-showcase:nth-child(n+5)]:hidden">{children}</CardGrid>
    </section>
  )
}

function CardGrid({ className, children }: { className?: string; children: React.ReactNode }) {
  const ref = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const grid = ref.current
    if (!grid) return
    const layout = () => {
      const cards = [...grid.children].filter((el): el is HTMLElement => el instanceof HTMLElement && getComputedStyle(el).display !== 'none')
      const n = cards.length
      if (!n) return
      const gap = parseFloat(getComputedStyle(grid).columnGap) || 0
      const { tracks, spans } = cardGridLayout(n, grid.clientWidth, gap)
      const template = `repeat(${tracks}, minmax(0, 1fr))`
      if (grid.style.gridTemplateColumns !== template) grid.style.gridTemplateColumns = template
      cards.forEach((card, i) => {
        const span = `span ${spans[i]}`
        if (card.style.gridColumn !== span) card.style.gridColumn = span
      })
    }
    layout()
    const resized = new ResizeObserver(layout)
    resized.observe(grid)
    const changed = new MutationObserver(layout)
    changed.observe(grid, { childList: true, subtree: false })
    return () => {
      resized.disconnect()
      changed.disconnect()
    }
  }, [])
  return <div ref={ref} className={clsx('grid', className)}>{children}</div>
}

/** The ways into the cluster, laid out like the sections below. */
function Explore({ data, namespaces, apiResources, trafficDisabled, onNavigateToView }: {
  data: DashboardResponse
  namespaces: string[]
  apiResources?: APIResource[]
  trafficDisabled: boolean
  onNavigateToView: (view: ExtendedMainView, params?: Record<string, string>) => void
}) {
  return (
    <section className="w-full">
      <h2 className="mb-1.5 2xl:mb-2 text-xs font-semibold uppercase tracking-wider text-theme-text-tertiary">Explore</h2>
      <CardGrid className="gap-3 2xl:gap-4">
        <AllResourcesCard namespaces={namespaces} apiResources={apiResources} onNavigate={() => onNavigateToView('resources')} />
        <ApplicationsCard namespaces={namespaces} onNavigate={() => onNavigateToView('applications')} />
        <TopologyCard data={data} namespaces={namespaces} onNavigate={() => onNavigateToView('topology')} />
        {!trafficDisabled && <TrafficCard data={data} onNavigate={() => onNavigateToView('traffic')} />}
      </CardGrid>
    </section>
  )
}

// Topology and Traffic are illustrated, not previewed: a real graph at card size
// is unreadable. The drawing names no objects and the text carries the real facts.
export function TopologyCard({ data, namespaces, onNavigate }: { data: DashboardResponse; namespaces: string[]; onNavigate: () => void }) {
  const c = withZeros(data.resourceCounts)
  // A kind Radar can't list counts as zero on the wire; it says so in restricted.
  const unread = new Set(c.restricted ?? [])
  const workloadsUnread = ['deployments', 'statefulsets', 'daemonsets'].some((k) => unread.has(k))
  const workloads = c.deployments.total + c.statefulSets.total + c.daemonSets.total
  // A picked scope names itself; the cluster-wide count would describe namespaces the card isn't showing.
  // Namespaces Radar can't list make the cluster-wide count a floor.
  const namespaceCount = boundedCountLabel(c.namespaces ?? 0, unread.has('namespaces'))
  const across = namespaces.length === 1 ? `In ${namespaces[0]}.` : namespaces.length > 1 ? `Across the ${namespaces.length} picked namespaces.` : namespaceCount === '–' ? 'Namespaces can’t be listed here.' : `Across ${namespaceCount} namespaces.`
  const entry = [c.ingresses && `${c.ingresses} ${c.ingresses === 1 ? 'ingress' : 'ingresses'}`, c.gateways && `${c.gateways} ${c.gateways === 1 ? 'gateway' : 'gateways'}`, c.routes && `${c.routes} ${c.routes === 1 ? 'route' : 'routes'}`].filter(Boolean).join(' · ')
  return (
    <HomeCard hero title="Topology" art="topology" tone="info" status="How the cluster connects" onNavigate={onNavigate}>
      <div className="grid grid-cols-2 gap-x-3 gap-y-2">
        <Figure value={unread.has('services') ? '—' : c.services ?? 0} label="services" />
        <Figure value={workloadsUnread ? (workloads ? `≥${formatCount(workloads)}` : '—') : workloads} label="workloads" />
      </div>
      <p className="mt-2.5 text-xs leading-snug text-theme-text-secondary">
        {entryText(entry, unread)} {across}
      </p>
    </HomeCard>
  )
}

function entryText(entry: string, unread: Set<string>): string {
  const missing = ['ingresses', 'gateways', 'routes'].filter((k) => unread.has(k))
  if (entry) return `Traffic enters through ${entry}${missing.length ? `; Radar couldn’t count ${missing.join(' or ')}` : ''}.`
  return missing.length ? `Radar couldn’t count ${missing.join(' or ')} here.` : 'No ingresses or gateways in this scope.'
}

function TrafficCard({ data, onNavigate }: { data: DashboardResponse; onNavigate: () => void }) {
  const source = data.trafficSummary ? trafficSourceName(data.trafficSummary.source) : undefined
  return (
    <HomeCard hero title="Live Traffic" art="traffic" tone={source ? 'info' : 'quiet'} status={source ? `From ${source}` : 'No source yet'} onNavigate={onNavigate}>
      <p className="text-[13px] leading-snug text-theme-text-secondary">
        {source ? 'Which services talk to each other, on which ports, and how much, as it happens.' : 'See which services talk to each other, on which ports, and how much.'}
      </p>
      {!source && <p className="mt-2 text-xs leading-snug text-theme-text-tertiary">Works with Hubble (Cilium), Istio or Beyla. Open it to see what this cluster needs.</p>}
    </HomeCard>
  )
}

const APP_TONE = (health: string): CardTone =>
  /unhealthy|failed|missing|error/i.test(health) ? 'crit' : /degraded|warning|progress/i.test(health) ? 'warn' : /healthy|ok/i.test(health) ? 'ok' : 'quiet'

export function ApplicationsCard({ namespaces, onNavigate }: { namespaces: string[]; onNavigate: () => void }) {
  const { data, isError, error } = useApplications(namespaces)
  const apps = (data?.applications ?? []).filter((a) => a.category !== 'addon')
  const tally = { crit: 0, alert: 0, warn: 0, info: 0, ok: 0, quiet: 0 } as Record<CardTone, number>
  for (const a of apps) tally[APP_TONE(a.health)]++
  const bad = tally.crit + tally.warn
  const problems = apps.filter((a) => ['crit', 'warn'].includes(APP_TONE(a.health)))
  // A calm card still answers "what shipped last": the apps whose pod template changed most recently.
  const tooOld = isRadarFeatureUnsupported(error, 'applications')
  const failed = isError && !tooOld
  // A failed poll over cached apps keeps the figures but can't vouch they're current.
  const stale = failed && !!data
  const latest = apps
    .map((app) => ({ app, at: app.workloads.reduce((max, w) => (w.latestRevisionAt && w.latestRevisionAt > max ? w.latestRevisionAt : max), '') }))
    .filter((x) => x.at)
    .sort((x, y) => y.at.localeCompare(x.at))
    .slice(0, 3)
  return (
    <HomeCard
      title="Applications"
      art="applications"
      tone={tally.crit ? 'crit' : bad ? 'warn' : 'info'}
      status={data ? `${pluralize(apps.length, 'app')}${bad ? ` · ${needAttention(bad)}` : ''}` : tooOld ? 'Needs a newer Radar' : failed ? 'Couldn’t load' : undefined}
      partial={stale ? 'the applications didn’t refresh' : undefined}
      onNavigate={onNavigate}
    >
      {!data && tooOld && <div className="text-xs text-theme-text-secondary">Applications need a newer Radar in this cluster.</div>}
      {!data && failed && <div className="text-xs text-theme-text-secondary">Radar couldn’t read the applications, so this isn’t a health verdict.</div>}
      {!data && !isError && <div className="text-xs text-theme-text-tertiary">Reading applications…</div>}
      {data && apps.length > 0 && (
        <>
          <SplitBar parts={[{ value: tally.crit, tone: 'crit' }, { value: tally.warn, tone: 'warn' }, { value: tally.ok, tone: 'ok' }, { value: tally.quiet, tone: 'quiet' }]} />
          <div className="mt-1.5 text-[11px] text-theme-text-tertiary">
            {[tally.ok && `${tally.ok} healthy`, tally.warn && `${tally.warn} degraded`, tally.crit && `${tally.crit} unhealthy`, tally.quiet && `${tally.quiet} no health reported`].filter(Boolean).join(' · ')}
          </div>
          {problems.length === 0 && !stale && (
            <p className="mt-2 text-xs leading-snug text-theme-text-secondary">
              {tally.ok ? tally.ok === 1 ? 'The one app that reports health is healthy.' : `All ${tally.ok} apps that report health are healthy.` : 'No app reports its health.'}
              {data.access ? data.access.restricted && ' Namespaces that can’t be read here aren’t included.' : ' Radar couldn’t confirm it read every namespace.'}
            </p>
          )}
          {problems.length === 0 && latest.length > 0 && (
            <div className="mt-3">
              <div className="mb-1 text-[11px] font-medium text-theme-text-tertiary">Latest rollouts</div>
              {latest.map(({ app, at }) => (
                <div key={app.key} className="flex items-baseline gap-2 py-0.5 text-xs">
                  <span className="min-w-0 truncate font-medium text-theme-text-primary">{app.name}</span>
                  {app.versions?.length === 1 && <span className="min-w-0 truncate text-theme-text-tertiary">{app.versions[0]}</span>}
                  <span className="ml-auto shrink-0 tabular-nums text-theme-text-tertiary">{formatRelativeAgeTime(at, '')}</span>
                </div>
              ))}
            </div>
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
      {data && apps.length === 0 && <div className="text-xs text-theme-text-tertiary">{data.access?.restricted ? 'None among the namespaces Radar can read.' : 'No applications found in this scope.'}</div>}
    </HomeCard>
  )
}

// The Resources sidebar's own categories and counts, so the card's numbers match the sidebar's.
const RESOURCE_GROUPS = ['Workloads', 'Networking', 'Configuration', 'Storage', 'Access Control']

export function AllResourcesCard({ namespaces, apiResources, onNavigate }: {
  namespaces: string[]
  apiResources?: APIResource[]
  onNavigate: () => void
}) {
  const { data: counts } = useResourceCounts(namespaces)
  const listable = (apiResources ?? []).filter((r) => r.verbs?.includes('list'))
  const key = (r: APIResource) => (r.group ? `${r.group}/${r.kind}` : r.kind)
  const count = (r: APIResource) => counts?.counts[key(r)]
  // A kind counted in only part of the scope makes its group's total a floor.
  // Secrets uncounted only in Radar's own namespace don't: nobody can act on that.
  const ownGap = (kindKey: string) => !!counts?.onlyProtectedSecretsUnread && kindKey === 'Secret'
  const partial = (r: APIResource) => !ownGap(key(r)) && lowerBound(counts?.coverage?.[key(r)])
  // Radar doesn't count some kinds at all (Leases, Events); a kind it was
  // refused adds nothing, so its group's total is a floor. A group with no
  // counted kind has no total.
  const forbidden = new Set(counts?.forbidden ?? [])
  const unavailable = new Set(counts?.unavailable ?? [])
  const sum = (rs: APIResource[]) => ({
    kinds: rs,
    denied: rs.length > 0 && rs.every((r) => forbidden.has(key(r))),
    objects: rs.some((r) => count(r) !== undefined) ? rs.reduce((n, r) => n + (count(r) ?? 0), 0) : undefined,
    // Beside a kind Radar couldn't count, the gap in Secrets still marks the total.
    floor: rs.some((r) => partial(r) || (ownGap(key(r)) ? rs.some((o) => unavailable.has(key(o))) : forbidden.has(key(r)))),
  })
  const categories = categorizeResources(listable)
  const rows = RESOURCE_GROUPS.map((name) => ({ name, ...sum(categories.find((c) => c.name === name)?.resources ?? []) }))
  const custom = listable.filter((r) => r.isCrd)
  const customInUse = custom.filter((r) => (count(r) ?? 0) > 0).length
  rows.push({ name: `Custom resources · ${customInUse} kinds`, ...sum(custom) })
  // Radar sends nothing for kinds it never counts: some built-in ones, and
  // custom ones that can't be both listed and watched. Any other custom kind
  // hasn't loaded, nor is one whose verbs are missing known to be uncountable.
  const countable = (r: APIResource) => !r.verbs?.length || (r.verbs.includes('list') && r.verbs.includes('watch'))
  const uncounted = unavailable.size > 0 || [...forbidden].some((k) => !ownGap(k)) ||
    Object.entries(counts?.coverage ?? {}).some(([k, c]) => !ownGap(k) && lowerBound(c)) ||
    (apiResources ?? []).some((r) => r.isCrd && countable(r) && count(r) === undefined)
  return (
    <HomeCard title="All resources" art="resources" tone="info" status={apiResources ? `${listable.length} kinds installed` : undefined} onNavigate={onNavigate}>
      <div className="space-y-1">
        {rows.map((row) => (
          <Tooltip key={row.name} content={groupTip(row.kinds, count)} wrapperClassName="!block">
          <div className="flex items-baseline gap-2 text-xs">
            <span className="truncate text-theme-text-secondary">{row.name}</span>
            <span className="min-w-4 flex-1 border-b border-dotted border-theme-border" />
            <span className="num shrink-0 tabular-nums text-theme-text-primary">
              {(() => {
                const label = counts && row.objects !== undefined ? boundedCountLabel(row.objects, row.floor) : '–'
                if (label !== '–') return label
                // A dash is several different answers; hovering says which.
                const why = !counts ? 'Counting…'
                  : row.objects === 0 ? 'None found in what you can read, but some of these kinds can’t be listed here.'
                  : row.denied ? 'You can’t list these kinds here, so they aren’t counted.'
                  : 'Radar hasn’t counted these kinds yet.'
                return <Tooltip content={why}><span className="cursor-default text-theme-text-tertiary">–</span></Tooltip>
              })()}
            </span>
          </div>
          </Tooltip>
        ))}
        {uncounted && <p className="pt-1 text-[11px] text-theme-text-tertiary">Kinds Radar hasn’t loaded yet, or can’t read everywhere, aren’t fully counted.</p>}
      </div>
    </HomeCard>
  )
}

/** The kinds behind a group's total, largest first. */
function groupTip(kinds: APIResource[], count: (r: APIResource) => number | undefined): ReactNode {
  const counted = kinds.map((r) => ({ r, n: count(r) })).filter((k) => (k.n ?? 0) > 0).sort((a, b) => b.n! - a.n!)
  if (counted.length === 0) return undefined
  const shown = counted.slice(0, 8)
  return (
    <div className="space-y-0.5">
      {shown.map(({ r, n }) => <div key={`${r.group}/${r.kind}`} className="flex justify-between gap-4"><span>{r.kind}</span><span className="tabular-nums">{formatCount(n!)}</span></div>)}
      {counted.length > shown.length && <div className="text-theme-text-tertiary">+{counted.length - shown.length} more kinds</div>}
    </div>
  )
}

function nextMinor(version?: string): string | undefined {
  const m = version?.match(/^v?(\d+)\.(\d+)/)
  return m ? `${m[1]}.${Number(m[2]) + 1}` : undefined
}
