/* eslint-disable @typescript-eslint/no-explicit-any */
import { useEffect, useMemo, useRef, useState } from 'react'
import { CSS_EASE, DURATION_NORMAL, prefersReducedMotion } from '@skyhook-io/k8s-ui/utils/animation'
import { isProblematicEvent } from '../../utils/resource-hierarchy'
import { useWorkspaceNavigate } from '../../components/workspace/useWorkspaceNavigate'
import { useRecentChangesRing } from '../../api/timelineSource'
import { useNavCustomization } from '../../context/NavCustomization'
import { RIGHTSIZING_SCAN_PATH } from '../../utils/page-links'
import { useLocation } from 'react-router-dom'
import { clsx } from 'clsx'
import { ChevronRight } from 'lucide-react'
import { formatCompactAge, parseQuantity } from '@skyhook-io/k8s-ui/utils/format'
import { getArgoApplicationStatus, getRolloutStatus } from '@skyhook-io/k8s-ui/components/resources/resource-utils'
import { getKustomizationStatus } from '@skyhook-io/k8s-ui/components/resources/resource-utils-flux'
import type { AuditCardVulnerabilities } from '@skyhook-io/k8s-ui'
import {
  useCapacityOverview,
  useHelmInventory,
  useOpenCostSummary,
  useResources,
  type DashboardHelmSummary,
  type DashboardResponse,
} from '../../api/client'
import type { APIResource, HelmRelease } from '../../types'
import { useCNPGFleet, cnpgDiscovered } from '../../components/cnpg/useCNPGSidebarWorkspace'
import { useVeleroWorkspace } from '../../api/velero'
import { veleroDiscovered } from '../../components/velero/useVeleroSidebarWorkspace'
import { veleroAttentionCount } from '../../components/velero/attention'
import { useAgentSandboxWorkspace } from '../../api/agentSandbox'
import { agentSandboxDiscovered } from '../../components/agentsandbox/data'
import { useKagentWorkspace } from '../../api/kagent'
import { kagentAgentsServed } from '../../components/kagent/useKagentSidebarWorkspace'
import { useSubstrateWorkspace } from '../../api/substrateWorkspace'
import { substrateDiscovered } from '../../components/substrate/useSubstrateSidebarWorkspace'
import { coverageIsLowerBound, humanizeCode } from '../../components/capacity/shared'
import { withZeros } from './LabHomeTop'
import { AttentionLine, Figure, FitList, formatCompactCount, formatCount, LabCard, SplitBar, TONE_FILL, type CardTone } from './LabCard'

const ago = (iso?: string) => (iso ? formatCompactAge(iso) : '')
const levelTone = (level: string): CardTone =>
  level === 'unhealthy' ? 'crit' : level === 'alert' ? 'alert' : level === 'degraded' ? 'warn' : level === 'healthy' ? 'ok' : 'quiet'
const has = (resources: APIResource[] | undefined, group: string, name: string) => !!resources?.some((r) => r.group === group && r.name === name)

// ── Recent changes ───────────────────────────────────────────────────────────

const NOISE_KINDS = new Set(['Pod', 'ReplicaSet', 'Event', 'Endpoints', 'EndpointSlice', 'Lease', 'Node', 'ControllerRevision'])

// The live window widens until it holds a few objects, so a quiet cluster still
// shows its latest changes; a busy one shows the last 15 minutes moving.
const LIVE_SPANS = [5 * 60_000, 15 * 60_000, 60 * 60_000, 6 * 3_600_000, 24 * 3_600_000]
const SPAN_LABEL: Record<number, string> = { [LIVE_SPANS[0]]: '5m ago', [LIVE_SPANS[1]]: '15m ago', [LIVE_SPANS[2]]: '1h ago', [LIVE_SPANS[3]]: '6h ago', [LIVE_SPANS[4]]: '24h ago' }
// One marker per slot of the track: an object that changes every few seconds reads as a trail, not a stack of 200 dots.
const MARKER_SLOTS = 120
const LANES = 4
const STEP_MS = 5000
const LANE_HEIGHT = 32

/** The Timeline's own marker vocabulary: one hue for activity, the shape says what happened. */
function ChangeGlyph({ type, problem }: { type: string; problem: boolean }) {
  const color = problem ? 'text-amber-500 dark:text-amber-400' : 'text-blue-600 dark:text-blue-400'
  if (type === 'add') return <span className={color} style={{ display: 'block', width: 0, height: 0, borderLeft: '5px solid transparent', borderRight: '5px solid transparent', borderBottom: '8px solid currentColor' }} />
  if (type === 'delete') return <span className={color} style={{ display: 'block', width: 0, height: 0, borderLeft: '5px solid transparent', borderRight: '5px solid transparent', borderTop: '8px solid currentColor' }} />
  return <span className={clsx(color, 'block h-2 w-2 rounded-full bg-current')} />
}

/** An age read off the card's own step clock, so it changes only when the card steps. */
function stepAge(ms: number) {
  const sec = Math.max(0, Math.round(ms / 1000))
  if (sec < 60) return `${sec}s`
  if (sec < 3600) return `${Math.floor(sec / 60)}m`
  if (sec < 86400) return `${Math.floor(sec / 3600)}h`
  return `${Math.floor(sec / 86400)}d`
}

function laneMarkers<E extends { id: string; timestamp: string; eventType: string }>(events: E[], now: number, span: number) {
  const bySlot = new Map<number, { event: E; x: number }>()
  for (const event of events) {
    const age = now - Date.parse(event.timestamp)
    if (age < 0 || age > span) continue
    const x = (1 - age / span) * 100
    const slot = Math.round((x / 100) * MARKER_SLOTS)
    const kept = bySlot.get(slot)
    // A create or delete in the slot outranks updates; otherwise the newest wins.
    const weight = (e: E) => (e.eventType === 'add' || e.eventType === 'delete' ? 1 : 0)
    if (!kept || weight(event) > weight(kept.event) || (weight(event) === weight(kept.event) && event.timestamp > kept.event.timestamp)) bySlot.set(slot, { event, x })
  }
  return [...bySlot.values()]
}

export function ChangesCard({ namespaces, onNavigate }: { namespaces: string[]; onNavigate: () => void }) {
  // One bounded load of the last day, then only what changed since, every few seconds.
  const { data: latest, truncated } = useRecentChangesRing({ namespaces, timeRange: '24h', includeK8sEvents: false, includeManaged: false })
  // The card moves in steps, once per STEP_MS: new changes and the passing of
  // time are applied together, so it never drifts or twitches between steps.
  const latestRef = useRef(latest)
  latestRef.current = latest
  const [frame, setFrame] = useState(() => ({ now: Date.now(), events: latest }))
  useEffect(() => {
    const id = window.setInterval(() => {
      if (document.visibilityState === 'visible') setFrame({ now: Date.now(), events: latestRef.current })
    }, STEP_MS)
    return () => window.clearInterval(id)
  }, [])
  useEffect(() => {
    if (!frame.events && latest) setFrame({ now: Date.now(), events: latest })
  }, [latest, frame.events])
  const { now, events } = frame
  const capped = !!truncated
  const motion = !prefersReducedMotion()

  const relevant = useMemo(() => (events ?? []).filter((e) => !NOISE_KINDS.has(e.kind)), [events])
  const total = useMemo(() => relevant.filter((e) => now - Date.parse(e.timestamp) <= 24 * 3_600_000).length, [relevant, now])
  const { span, lanes } = useMemo(() => {
    const byObject = new Map<string, { key: string; name: string; kind: string; newest: number; events: typeof relevant }>()
    for (const e of relevant) {
      const key = `${e.kind}/${e.namespace}/${e.name}`
      const t = Date.parse(e.timestamp)
      const lane = byObject.get(key) ?? { key, name: e.name, kind: e.kind, newest: 0, events: [] }
      lane.newest = Math.max(lane.newest, t)
      lane.events.push(e)
      byObject.set(key, lane)
    }
    const all = [...byObject.values()].sort((a, b) => b.newest - a.newest)
    const span = LIVE_SPANS.find((w) => all.filter((l) => now - l.newest <= w).length >= Math.min(LANES, all.length)) ?? LIVE_SPANS[LIVE_SPANS.length - 1]
    // One lane more than shows: it sits under the clip edge, so a pushed-out lane slides away instead of vanishing.
    return { span, lanes: all.filter((l) => now - l.newest <= span).slice(0, LANES + 1) }
  }, [relevant, now])

  // Changes and objects this card hasn't drawn before arrive with motion; the first paint has none.
  const seen = useRef<Set<string> | null>(null)
  const seenLanes = useRef<Set<string> | null>(null)
  const fresh = new Set<string>()
  if (seen.current) for (const l of lanes) for (const e of l.events) if (!seen.current.has(e.id)) fresh.add(e.id)
  const freshLanes = new Set(seenLanes.current ? lanes.filter((l) => !seenLanes.current!.has(l.key)).map((l) => l.key) : [])
  useEffect(() => {
    if (!events) return
    seen.current ??= new Set()
    for (const e of events) seen.current.add(e.id)
  }, [events])
  useEffect(() => {
    if (!events) return
    seenLanes.current ??= new Set()
    for (const l of lanes) seenLanes.current.add(l.key)
  }, [events, lanes])

  return (
    <LabCard
      title="Timeline · Recent changes"
      art="changes"
      tone="info"
      status={events ? `${capped ? 'newest ' : ''}${total} in 24h` : undefined}
      calm={!!events && relevant.length === 0}
      calmText="Radar saw no changes in the last 24 hours."
      onNavigate={onNavigate}
    >
      <div className="relative overflow-hidden" style={{ height: LANES * LANE_HEIGHT }} aria-label="Most recently changed objects, newest first">
        {lanes.map((lane, i) => (
          <div
            key={lane.key}
            className={clsx('absolute inset-x-0 grid grid-cols-[minmax(0,56%)_minmax(0,1fr)_28px] items-center gap-2.5', motion && freshLanes.has(lane.key) && 'lab-lane-in')}
            style={{ top: i * LANE_HEIGHT, height: LANE_HEIGHT, transition: motion ? `top ${DURATION_NORMAL}ms ${CSS_EASE}` : undefined }}
          >
            <div className="min-w-0 text-[11px] leading-[14px]" title={`${lane.kind} ${lane.name}`}>
              {/* Cut in the middle: generated names differ at the end (…-spoke-a, …-spoke-b). */}
              <span className="flex min-w-0 font-medium text-theme-text-primary">
                <span className="truncate">{lane.name.length > 16 ? lane.name.slice(0, -8) : lane.name}</span>
                {lane.name.length > 16 && <span className="shrink-0">{lane.name.slice(-8)}</span>}
              </span>
              <span className="block truncate text-[10px] text-theme-text-tertiary">{lane.kind}</span>
            </div>
            <div className="relative h-3.5">
              <div className="absolute inset-x-0 top-1/2 h-px bg-theme-border/70" />
              {laneMarkers(lane.events, now, span).map(({ event: e, x }) => {
                return (
                  <span
                    key={e.id}
                    className="absolute top-1/2 -translate-y-1/2"
                    // Centred on its time, but never past the now edge.
                    style={{ left: `clamp(0px, calc(${x}% - 5px), calc(100% - 10px))`, transition: motion ? `left ${DURATION_NORMAL}ms ${CSS_EASE}` : undefined }}
                    title={`${e.kind} ${e.name} · ${e.eventType === 'add' ? 'created' : e.eventType === 'delete' ? 'deleted' : e.diff?.summary || 'updated'} · ${ago(e.timestamp)} ago`}
                  >
                    <span className={clsx('block', motion && fresh.has(e.id) && 'lab-change-in')}>
                      <ChangeGlyph type={e.eventType} problem={isProblematicEvent(e)} />
                    </span>
                  </span>
                )
              })}
            </div>
            <span className="text-right text-[11px] tabular-nums text-theme-text-tertiary">{stepAge(now - lane.newest)}</span>
          </div>
        ))}
        {events && lanes.length === 0 && <div className="pt-6 text-center text-xs text-theme-text-tertiary">No changes in the last 24 hours</div>}
      </div>
      {/* The track's time axis, under the track column. Each marker's tooltip says what the change was. */}
      <div className="grid grid-cols-[minmax(0,56%)_minmax(0,1fr)_28px] gap-2.5 text-[10px] leading-3 text-theme-text-tertiary">
        <span />
        <span className="flex items-center justify-between gap-2">
          <span className="whitespace-nowrap">{SPAN_LABEL[span]}</span>
          <span className="inline-flex shrink-0 items-center gap-1">{motion && <span className="h-1.5 w-1.5 animate-pulse rounded-full bg-emerald-500" />}now</span>
        </span>
      </div>
    </LabCard>
  )
}

// ── Helm ─────────────────────────────────────────────────────────────────────

export function HelmCard({ data, namespaces, onNavigate }: { data?: DashboardHelmSummary; namespaces: string[]; onNavigate: () => void }) {
  const { data: inventory } = useHelmInventory(namespaces)
  if (!data || data.total === 0 && !data.restricted && !data.error) return null
  if (data.restricted || data.error) {
    return (
      <LabCard title="Helm" art="helm" tone="quiet" status="Couldn't check" partial={data.restricted ? "you can’t read Helm’s release records" : "the read of Helm’s release records failed"} onNavigate={onNavigate}>
        <div className="text-xs text-theme-text-secondary">Radar couldn't read Helm releases, so this isn't a health verdict.</div>
        {data.error && <div className="mt-2 line-clamp-2 break-all font-mono text-[11px] text-theme-text-tertiary" title={data.error}>{data.error}</div>}
      </LabCard>
    )
  }
  const all = inventory?.releases ?? []
  const isFailed = (r: { status: string }) => r.status === 'failed'
  const isPending = (r: { status: string }) => r.status.startsWith('pending')
  const isDegraded = (r: { status: string; resourceHealth?: string }) => r.status === 'deployed' && !!r.resourceHealth && !['healthy', 'unknown', 'neutral'].includes(r.resourceHealth)
  const failed = (inventory ? all : data.releases).filter(isFailed)
  const pending = (inventory ? all : data.releases).filter(isPending)
  const degraded = (inventory ? all : data.releases).filter(isDegraded)
  const rank = (r: HelmRelease) => (isFailed(r) ? 0 : isPending(r) ? 1 : isDegraded(r) ? 2 : 3)
  // Broken first, then the most recently changed.
  const shown = [...all].sort((a, b) => rank(a) - rank(b) || Date.parse(b.updated) - Date.parse(a.updated))
  const bad = failed.length + pending.length + degraded.length
  const unread = data.unreadNamespaces || inventory?.storageDenied ? "some namespaces weren’t read" : all.some((r) => r.statusUnreadCount) ? "some workloads’ live status wasn’t read" : undefined
  return (
    <LabCard
      title="Helm"
      art="helm"
      tone={failed.length ? 'crit' : pending.length || degraded.length ? 'warn' : 'ok'}
      status={failed.length ? `${failed.length} failed` : pending.length ? `${pending.length} pending` : degraded.length ? `${degraded.length} unhealthy` : `${formatCount(data.total)} releases`}
      calm={bad === 0}
      partial={unread}
      calmText="All deployed, and their workloads are healthy."
      onNavigate={onNavigate}
    >
      {inventory ? (
        <FitList
          // A card never fits more than a few dozen; the rest is only a count.
          rows={shown.slice(0, 40).map((r) => {
            const tone: CardTone = isFailed(r) ? 'crit' : isPending(r) || isDegraded(r) ? 'warn' : 'ok'
            const why = isFailed(r) || isPending(r) ? r.status : isDegraded(r) ? (r.healthIssue ?? r.healthSummary ?? `resources ${r.resourceHealth}`) : `${r.chart} ${r.chartVersion}`
            return <AttentionLine key={`${r.namespace}/${r.name}`} tone={tone} name={r.name} reason={why} age={r.updated ? formatCompactAge(r.updated) : undefined} />
          })}
          more={(n) => `+${n + Math.max(0, shown.length - 40)} more ${n === 1 ? 'release' : 'releases'}`}
        />
      ) : (
        <div className="text-xs text-theme-text-tertiary">Reading releases…</div>
      )}
    </LabCard>
  )
}

// ── GitOps ───────────────────────────────────────────────────────────────────

export function GitOpsCard({ data, apiResources, showWhenAbsent, onNavigate }: { data: DashboardResponse; apiResources?: APIResource[]; showWhenAbsent?: boolean; onNavigate: () => void }) {
  const argo = has(apiResources, 'argoproj.io', 'applications')
  const flux = has(apiResources, 'kustomize.toolkit.fluxcd.io', 'kustomizations')
  const { data: apps } = useResources<any>('applications', undefined, 'argoproj.io', { enabled: argo })
  const { data: kss } = useResources<any>('kustomizations', undefined, 'kustomize.toolkit.fluxcd.io', { enabled: flux })
  if (!argo && !flux) {
    if (!showWhenAbsent || !apiResources) return null
    return (
      <LabCard title="GitOps" art="gitops" tone="quiet" status="Not found" calm calmText="No Argo CD or Flux in this cluster. When one is installed, its apps, sync state and drift show here." onNavigate={onNavigate} />
    )
  }
  const rows = [
    ...(apps ?? []).map((a) => ({ name: a.metadata.name, sync: a.status?.sync?.status as string | undefined, health: a.status?.health?.status as string | undefined, level: getArgoApplicationStatus(a).level })),
    ...(kss ?? []).map((k) => ({ name: k.metadata.name, sync: undefined, health: undefined, level: getKustomizationStatus(k).level })),
  ]
  // Argo applications come first in rows; only they have a sync status.
  const argoRows = rows.slice(0, (apps ?? []).length)
  const synced = argoRows.filter((r) => r.sync === 'Synced').length
  const outOfSync = argoRows.filter((r) => r.sync === 'OutOfSync').length
  const unknownHealth = rows.filter((r) => r.level === 'neutral' || r.level === 'unknown').length
  const healthy = rows.filter((r) => r.level === 'healthy').length
  const unhealthy = rows.filter((r) => r.level === 'unhealthy').length
  const degraded = rows.filter((r) => r.level === 'degraded' || r.level === 'alert').length
  const crashing = data.gitopsControllers?.controllers.find((c) => c.status === 'crashing')
  const controllerDown = data.gitopsControllers?.controllers.find((c) => c.status === 'degraded' || c.status === 'pending')
  const bad = rows.filter((r) => r.level !== 'healthy' && r.level !== 'neutral' && r.level !== 'unknown').sort((a, b) => (a.level === 'unhealthy' ? -1 : 0) - (b.level === 'unhealthy' ? -1 : 0))
  const title = argo && flux ? 'GitOps' : argo ? 'Argo CD' : 'Flux'
  const loaded = (!argo || apps) && (!flux || kss)
  return (
    <LabCard
      title={title}
      art="gitops"
      tone={crashing || unhealthy ? 'crit' : degraded || outOfSync ? 'warn' : 'ok'}
      status={crashing ? `${crashing.name} ${crashing.crashReason ?? 'crashing'}` : controllerDown ? `${controllerDown.name} ${controllerDown.ready}/${controllerDown.total} ready` : bad.length ? `${bad.length} need attention` : `${rows.length} apps`}
      calm={!!loaded && rows.length > 0 && bad.length === 0 && !crashing && !controllerDown && outOfSync === 0 && unknownHealth === 0}
      partial={loaded && rows.length === 0 ? 'no applications are readable here' : undefined}
      calmText={<><span className="font-medium text-theme-text-primary">{rows.length} {argo ? 'applications' : 'Kustomizations'}</span> synced and healthy.</>}
      onNavigate={onNavigate}
    >
      <div className="space-y-2">
        {argo && (
          <BarRow label="Sync" value={`${synced}/${argoRows.length}`} parts={[{ value: synced, tone: 'ok' }, { value: outOfSync, tone: 'warn' }, { value: argoRows.length - synced - outOfSync, tone: 'quiet' }]} />
        )}
        <BarRow label="Health" value={`${healthy}/${rows.length}`} parts={[{ value: healthy, tone: 'ok' }, { value: degraded, tone: 'warn' }, { value: unhealthy, tone: 'crit' }, { value: rows.length - healthy - degraded - unhealthy, tone: 'quiet' }]} />
      </div>
      <div className="space-y-1 pt-3">
        {bad.slice(0, 2).map((r) => (
          <AttentionLine key={r.name} tone={levelTone(r.level)} name={r.name} reason={[r.health, r.sync].filter(Boolean).join(' · ') || r.level} />
        ))}
      </div>
    </LabCard>
  )
}

function BarRow({ label, value, parts }: { label: string; value: string; parts: { value: number; tone: CardTone }[] }) {
  return (
    <div className="grid grid-cols-[52px_1fr_auto] items-center gap-3 text-xs">
      <span className="text-theme-text-secondary">{label}</span>
      <SplitBar parts={parts} />
      <span className="num tabular-nums text-theme-text-primary">{value}</span>
    </div>
  )
}

// ── Argo Rollouts ────────────────────────────────────────────────────────────

export function RolloutsCard({ apiResources, onNavigateToKind }: { apiResources?: APIResource[]; onNavigateToKind: (kind: string, group?: string) => void }) {
  const present = has(apiResources, 'argoproj.io', 'rollouts')
  const { data: rollouts } = useResources<any>('rollouts', undefined, 'argoproj.io', { enabled: present })
  if (!present || !rollouts?.length) return null
  const moving = rollouts.filter((r) => ['Progressing', 'Paused'].includes(r.status?.phase))
  const degraded = rollouts.filter((r) => getRolloutStatus(r).level === 'unhealthy' || r.status?.phase === 'Degraded')
  const paused = rollouts.filter((r) => r.status?.phase === 'Paused')
  const unreported = rollouts.filter((r) => !r.status?.phase)
  return (
    <LabCard
      title="Argo Rollouts"
      art="rollouts"
      tone={degraded.length ? 'crit' : moving.length ? 'info' : 'ok'}
      status={degraded.length ? `${degraded.length} degraded` : moving.length ? `${moving.length} in progress` : `${rollouts.length} rollouts`}
      calm={moving.length === 0 && degraded.length === 0 && unreported.length === 0}
      partial={unreported.length ? `${unreported.length} report no phase yet` : undefined}
      calmText="All on their stable version."
      onNavigate={() => onNavigateToKind('rollouts', 'argoproj.io')}
    >
      <div className="space-y-2.5">
        {[...degraded, ...moving.filter((r) => !degraded.includes(r))].slice(0, 2).map((r) => {
          const blueGreen = !!r.spec?.strategy?.blueGreen
          const steps: any[] = r.spec?.strategy?.canary?.steps ?? []
          const index = Math.min(r.status?.currentStepIndex ?? 0, steps.length)
          const weight: number | undefined = steps.slice(0, index).reverse().find((step) => step.setWeight !== undefined)?.setWeight
          const isDegraded = degraded.includes(r)
          return (
            <div key={r.metadata.uid ?? r.metadata.name}>
              <div className="flex items-baseline gap-2 text-xs">
                <span className="font-medium text-theme-text-primary">{r.metadata.name}</span>
                <span className="text-theme-text-secondary">{isDegraded ? r.status?.message || 'degraded' : blueGreen ? (r.status?.phase === 'Paused' ? 'blue-green: waiting to promote' : 'blue-green: preview starting') : steps.length ? `step ${index} of ${steps.length}` : r.status?.phase}{weight !== undefined ? ` · set to ${weight}% traffic` : ''}</span>
                {r.status?.phase === 'Paused' && <span className="ml-auto text-theme-text-tertiary">paused</span>}
              </div>
              <div className="mt-1 flex gap-[2px]">
                {!blueGreen && (steps.length ? steps : [0]).map((_, i) => (
                  <div key={i} className={clsx('h-1.5 flex-1 rounded-full', isDegraded ? 'bg-red-500/70' : i < index ? 'bg-sky-500' : 'bg-theme-elevated')} />
                ))}
              </div>
            </div>
          )
        })}
      </div>
      <div className="flex flex-wrap gap-x-6 gap-y-3 pt-3">
        <Figure value={rollouts.length} label="rollouts" />
        <Figure value={paused.length} label="paused" tone={paused.length ? 'warn' : undefined} />
        <Figure value={degraded.length} label="degraded" tone={degraded.length ? 'crit' : undefined} />
      </div>
    </LabCard>
  )
}

// ── CloudNativePG ────────────────────────────────────────────────────────────

export function PostgresCard({ namespaces, apiResources }: { namespaces: string[]; apiResources?: APIResource[] }) {
  const navigate = useWorkspaceNavigate()
  const present = cnpgDiscovered(apiResources)
  const { fleet } = useCNPGFleet(namespaces, present, false)
  if (!present || !fleet || fleet.rows.length === 0) return null
  const attention = fleet.rows.filter((r) => r.attention)
  const protection = fleet.categoryCounts.protection
  const incomplete = fleet.incompleteKinds.length ? `${fleet.incompleteKinds.join(', ')} not fully read` : undefined
  return (
    <LabCard
      title="Postgres"
      art="cnpg"
      tone={attention.some((r) => r.problems.some((p) => p.severity === 'critical')) ? 'crit' : attention.length ? 'warn' : 'ok'}
      status={attention.length ? `${fleet.attentionCount} need attention` : `${fleet.rows.length} clusters`}
      calm={attention.length === 0}
      partial={incomplete}
      calmText="All instances ready; no backup or archiving failures reported."
      onNavigate={() => navigate('/cnpg')}
    >
      <div className="space-y-1.5">
        {[...attention, ...fleet.rows.filter((r) => !r.attention)].slice(0, 4).map((r) => {
          const ready = r.instances.ready ?? 0
          const desired = r.instances.desired ?? 0
          return (
            <div key={r.key} className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 text-xs">
              <span className="truncate font-medium text-theme-text-primary">{r.name}</span>
              <span className={clsx('text-[11px] tabular-nums', r.hibernated ? 'text-theme-text-tertiary' : ready < desired ? 'text-red-600 dark:text-red-400' : 'text-theme-text-tertiary')}>
                {r.hibernated ? 'hibernated' : `${ready}/${desired} instances ready`}
              </span>
                      <span className={clsx('col-span-2 truncate text-[11px]', r.problems.some((p) => p.severity === 'critical') ? 'text-red-600 dark:text-red-400' : r.attention ? 'text-amber-600 dark:text-amber-400' : 'text-theme-text-tertiary')}>
                {r.attention ? r.problems[0]?.title ?? r.protection.summary.text : r.protection.summary.text}
              </span>
            </div>
          )
        })}
      </div>
      {protection > 0 && <div className="mt-auto pt-2 text-xs text-theme-text-tertiary">{protection} with backup or archiving problems</div>}
    </LabCard>
  )
}

// ── Velero ───────────────────────────────────────────────────────────────────

const LATE_STATES = new Set(['late', 'probablyLate', 'lateOrHeld', 'held', 'rejected', 'cannotRun'])

export function BackupsCard({ apiResources }: { apiResources?: APIResource[] }) {
  const navigate = useWorkspaceNavigate()
  const present = veleroDiscovered(apiResources)
  const { data } = useVeleroWorkspace({ enabled: present })
  if (!present || !data?.installed || data.schedules.length === 0) return null
  const attention = veleroAttentionCount(data)
  const newestGood = data.schedules
    .map((s) => s.runs.newestCompleted?.completed)
    .filter((t): t is string => !!t)
    .sort()
    .at(-1)
  const failedNewest = data.schedules.filter((s) => s.runs.newest && /Failed/.test(s.runs.newest.phase ?? ''))
  const n = attention.count ?? 0
  const paused = data.schedules.filter((s) => s.state === 'paused').length
  return (
    <LabCard
      title="Backups"
      art="velero"
      tone={failedNewest.length ? 'crit' : n ? 'warn' : 'ok'}
      status={n ? `${attention.lowerBound ? '≥' : ''}${n} need attention` : newestGood ? `Last good ${ago(newestGood)} ago` : undefined}
      calm={n === 0 && failedNewest.length === 0 && paused === 0}
      partial={attention.lowerBound ? "some Velero data couldn’t be read" : undefined}
      calmText={<><span className="font-medium text-theme-text-primary">{data.schedules.length} schedules</span> on time{newestGood ? `; the last good backup finished ${ago(newestGood)} ago.` : '.'}</>}
      onNavigate={() => navigate('/velero')}
    >
      <div className="space-y-1.5">
        {data.schedules.slice(0, 4).map((s) => {
          const last = s.runs.newestCompleted?.completed
          const failed = failedNewest.includes(s)
          const tone: CardTone = failed ? 'crit' : s.attention || LATE_STATES.has(s.state) ? 'warn' : s.state === 'paused' ? 'quiet' : 'ok'
          return (
            <div key={`${s.namespace}/${s.name}`} className="grid grid-cols-[minmax(0,1fr)_auto] gap-3 text-xs">
              <span className="flex min-w-0 items-center gap-2">
                <span className={clsx('h-1.5 w-1.5 shrink-0 rounded-full', TONE_FILL[tone])} />
                <span className="truncate text-theme-text-primary">{s.name}</span>
                <span className="truncate text-theme-text-tertiary">{s.cron}</span>
              </span>
              <span className={clsx('tabular-nums', tone === 'crit' ? 'text-red-600 dark:text-red-400' : tone === 'warn' ? 'text-amber-600 dark:text-amber-400' : 'text-theme-text-secondary')}>
                {failed ? `${s.runs.newest?.phase}` : s.state === 'paused' ? 'paused' : last ? `${ago(last)} ago` : 'no good run'}
              </span>
            </div>
          )
        })}
      </div>
      {data.schedules.length > 4 && <div className="mt-auto pt-2 text-xs text-theme-text-tertiary">+{data.schedules.length - 4} more schedules</div>}
    </LabCard>
  )
}

// ── AI agents (Agent Substrate, Agent Sandbox, kagent) ────────────────────────

export function AgentsCard({ namespaces, apiResources }: { namespaces: string[]; apiResources?: APIResource[] }) {
  const navigate = useWorkspaceNavigate()
  const sub = substrateDiscovered(apiResources)
  const box = agentSandboxDiscovered(apiResources)
  const kag = kagentAgentsServed(apiResources)
  const { data: substrate } = useSubstrateWorkspace(sub, { pollMs: 60_000 })
  const { data: sandbox } = useAgentSandboxWorkspace(namespaces, { enabled: box })
  const { data: kagent } = useKagentWorkspace(namespaces, kag)
  if (!sub && !box && !kag) return null
  const rows: { key: string; label: string; path: string; figures: string; problem?: string; tone: CardTone }[] = []
  if (sub && substrate) {
    const a = substrate.summary.actors
    const w = substrate.summary.workers
    const crit = substrate.needsAttention.some((x) => x.severity === 'critical')
    rows.push({
      key: 'substrate', label: 'Agent Substrate', path: '/substrate',
      figures: [a && `${a.total} actors`, w && `${w.active}/${w.total} workers`].filter(Boolean).join(' · '),
      problem: substrate.needsAttention.length ? `${substrate.needsAttention.length} need attention${a?.crashed ? ` · ${a.crashed} crashed` : ''}` : undefined,
      tone: crit ? 'crit' : substrate.needsAttention.length ? 'warn' : 'ok',
    })
  }
  if (box && sandbox) {
    const s = sandbox.counts.sandboxes
    rows.push({
      key: 'sandbox', label: 'Agent Sandbox', path: '/agent-sandbox',
      figures: s ? `${s.running} running of ${s.total}` : '',
      problem: sandbox.attentionTotal ? `${sandbox.attentionTotal} need attention${s?.unschedulable ? ` · ${s.unschedulable} unschedulable` : ''}` : undefined,
      tone: sandbox.attentionTotal ? 'warn' : 'ok',
    })
  }
  if (kag && kagent) {
    const c = kagent.counts
    rows.push({
      key: 'kagent', label: 'kagent', path: '/kagent',
      figures: `${c.agents.n} agents · ${c.mcpServers.n} MCP servers`,
      problem: c.findings.n ? `${c.findings.n} findings${c.critical.n ? `, ${c.critical.n} critical` : ''}` : undefined,
      tone: c.critical.n ? 'crit' : c.findings.n ? 'warn' : 'ok',
    })
  }
  const bad = rows.filter((r) => r.problem)
  const gaps = [
    sub && !substrate && 'Agent Substrate not read yet',
    sub && substrate && substrate.apiTier.state !== 'connected' && "Agent Substrate’s API isn’t connected",
    sub && substrate && substrate.checks.some((c) => !c.ran) && "some Agent Substrate checks didn’t run",
    box && sandbox && (!sandbox.attentionComplete || sandbox.counts.sandboxes?.lowerBound) && "some sandboxes weren’t read",
    kag && kagent && (kagent.counts.findings.lowerBound || kagent.counts.agents.lowerBound) && "some kagent objects weren’t read",
  ].filter(Boolean) as string[]
  const worst: CardTone = bad.some((r) => r.tone === 'crit') ? 'crit' : bad.length ? 'warn' : 'ok'
  const only = rows.length === 1 ? rows[0] : undefined
  return (
    <LabCard
      title={only?.label ?? 'AI agents'}
      art="agents"
      tone={worst}
      status={bad.length ? (only ? only.problem : `${bad.length} need attention`) : undefined}
      calm={rows.length > 0 && bad.length === 0}
      partial={gaps.length ? gaps.join('; ') : undefined}
      calmText={<>{rows.map((r) => <div key={r.key}><span className="font-medium text-theme-text-primary">{r.label}</span> · {r.figures}</div>)}<div className="text-theme-text-tertiary">Nothing needs attention.</div></>}
      onNavigate={() => navigate((bad[0] ?? rows[0])?.path ?? '/')}
    >
      <div className="space-y-2.5">
        {rows.map((r) => (
          <div key={r.key} className="text-xs">
            <div className="flex items-baseline gap-2">
              <span className={clsx('relative top-[-1px] h-1.5 w-1.5 shrink-0 rounded-full', TONE_FILL[r.tone])} />
              <span className="font-medium text-theme-text-primary">{r.label}</span>
              <span className="ml-auto text-theme-text-tertiary">{r.figures}</span>
            </div>
            {r.problem && <div className={clsx('pl-3.5', r.tone === 'crit' ? 'text-red-600 dark:text-red-400' : 'text-amber-600 dark:text-amber-400')}>{r.problem}</div>}
          </div>
        ))}
      </div>
    </LabCard>
  )
}

// ── Storage ──────────────────────────────────────────────────────────────────

export function StorageCard({ data, onNavigateToKind }: { data: DashboardResponse; onNavigateToKind: (kind: string) => void }) {
  const p = withZeros(data.resourceCounts).pvcs
  if (!p || p.total === 0) return null
  const lost = p.unbound
  return (
    <LabCard
      title="Storage"
      art="storage"
      tone={lost > 0 ? 'crit' : p.pending ? 'warn' : 'ok'}
      status={lost > 0 ? `${lost} not bound` : p.pending ? `${p.pending} pending` : `${p.total} volume claims`}
      calm={p.pending === 0 && lost === 0}
      calmText="All bound."
      onNavigate={() => onNavigateToKind('persistentvolumeclaims')}
    >
      <SplitBar parts={[{ value: p.bound, tone: 'ok' }, { value: p.pending, tone: 'warn' }, { value: lost, tone: 'crit' }]} />
      <div className="mt-3 flex flex-wrap gap-x-6 gap-y-3">
        <Figure value={p.bound} label="bound" />
        <Figure value={p.pending} label="pending" tone={p.pending ? 'warn' : undefined} />
        <Figure value={lost} label="lost or released" tone={lost ? 'crit' : undefined} />
      </div>
    </LabCard>
  )
}

// ── Capacity ─────────────────────────────────────────────────────────────────

export function CapacityLabCard({ enabled, onNavigate }: { enabled: boolean; onNavigate: () => void }) {
  const { data } = useCapacityOverview({ enabled })
  if (!enabled || !data || data.groups.length === 0) return null
  const denied = data.state === 'denied'
  const actions = data.summary.actions ?? []
  const worst = actions.find((a) => a.highestSeverity === 'critical') ?? actions.find((a) => a.highestSeverity === 'warning')
  const pending = data.summary.pendingPodCount ?? 0
  const pendingFloor = coverageIsLowerBound(data.coverage.pods) ? '≥' : ''
  const groups = [...data.groups].sort((a, b) => b.nodeCount - a.nodeCount).slice(0, 4)
  return (
    <LabCard
      title="Capacity"
      art={worst || pending ? 'capacity-alert' : 'capacity'}
      tone={worst?.highestSeverity === 'critical' ? 'crit' : worst || pending ? 'warn' : 'ok'}
      status={pending ? `${pendingFloor}${pending} pods waiting` : worst ? humanizeCode(worst.code) : `${data.groups.length} node groups`}
      partial={denied ? "Karpenter’s objects aren’t readable to you" : undefined}
      onNavigate={onNavigate}
    >
      <div className="space-y-1.5">
        <div className="grid grid-cols-[minmax(0,92px)_1fr_1fr] gap-3 text-[11px] text-theme-text-tertiary"><span /><span>CPU</span><span>Memory</span></div>
        {groups.map((g) => {
          const share = (resource: string) => {
            const alloc = parseQuantity(g.allocatable?.resources[resource]) ?? 0
            const req = parseQuantity(g.scheduledRequests?.resources[resource]) ?? 0
            return alloc ? Math.round((req / alloc) * 100) : undefined
          }
          return (
            <div key={g.id} className="grid grid-cols-[minmax(0,92px)_1fr_1fr] items-center gap-3 text-xs">
              <span className="truncate text-theme-text-secondary" title={`${g.name} · ${g.readyNodeCount}/${g.nodeCount} nodes ready`}>{g.name}</span>
              {(['cpu', 'memory'] as const).map((resource) => {
                const pct = share(resource)
                return (
                  <span key={resource} className="flex items-center gap-2">
                    <span className="h-2 flex-1 rounded-full bg-theme-elevated">
                      <span className={clsx('block h-full rounded-full', (pct ?? 0) >= 90 ? 'bg-amber-500' : 'bg-sky-500/70')} style={{ width: `${Math.min(100, pct ?? 0)}%` }} />
                    </span>
                    <span className="num w-8 text-right tabular-nums text-theme-text-primary">{pct !== undefined ? `${pct}%` : '—'}</span>
                  </span>
                )
              })}
            </div>
          )
        })}
      </div>
      <div className="mt-auto pt-2 text-xs text-theme-text-tertiary">Share of each node group already reserved by running pods</div>
    </LabCard>
  )
}

// ── Cost ─────────────────────────────────────────────────────────────────────

export function CostLabCard({ namespaces, onNavigate }: { namespaces: string[]; onNavigate: () => void }) {
  const { data } = useOpenCostSummary(true, namespaces)
  if (!data?.available || data.totalHourlyCost === undefined) return null
  const cur = data.currency === 'USD' || !data.currency ? '$' : `${data.currency} `
  const perDay = data.totalHourlyCost * 24
  const idle = data.totalIdleCost !== undefined && data.totalHourlyCost ? (data.totalIdleCost / data.totalHourlyCost) * 100 : undefined
  const top = [...(data.namespaces ?? [])].sort((a, b) => b.hourlyCost - a.hourlyCost).slice(0, 3)
  const maxNs = Math.max(0.0001, ...top.map((n) => n.hourlyCost))
  return (
    <LabCard title="Cost" art="cost" tone="quiet" status={`≈ ${cur}${Math.round(perDay * 30).toLocaleString()} / month at today's rate`} onNavigate={onNavigate}>
      <div className="flex flex-wrap gap-x-6 gap-y-3">
        <Figure value={`${cur}${Math.round(perDay).toLocaleString()}`} label="per day" />
        {idle !== undefined && !data.efficiencyUnavailable && <Figure value={`${Math.round(idle)}%`} label="idle" tone={idle > 40 ? 'warn' : undefined} />}
      </div>
      <div className="mt-3 space-y-1">
        {top.map((n) => (
          <div key={n.name} className="grid grid-cols-[minmax(0,96px)_1fr_auto] items-center gap-3 text-xs">
            <span className="truncate text-theme-text-secondary">{n.name}</span>
            <div className="h-1.5 rounded-full bg-theme-elevated"><div className="h-full rounded-full bg-theme-text-tertiary/60" style={{ width: `${(n.hourlyCost / maxNs) * 100}%` }} /></div>
            <span className="num tabular-nums text-theme-text-primary">{cur}{Math.round(n.hourlyCost * 24)}/d</span>
          </div>
        ))}
      </div>
    </LabCard>
  )
}

// ── Checks, vulnerabilities, certificates, network policy ─────────────────────

export function ChecksCard({ data, onNavigate }: { data: DashboardResponse; onNavigate: () => void }) {
  const a = data.audit
  if (!a) return null
  const np = data.networkPolicyCoverage
  const cats = Object.entries(a.categories).filter(([, c]) => c.danger + c.warning > 0).sort(([, x], [, y]) => y.danger - x.danger || y.warning - x.warning).slice(0, 3)
  return (
    <LabCard title="Best practices" art="checks" tone={a.danger ? 'crit' : a.warning ? 'warn' : 'ok'} status={a.danger ? `${formatCount(a.danger)} high` : a.warning ? `${formatCount(a.warning)} medium` : 'All passing'} partial={a.missingInputs?.length ? `${a.missingInputs.join(', ')} not read` : undefined} onNavigate={onNavigate}>
      <SplitBar parts={[{ value: a.danger, tone: 'crit' }, { value: a.warning, tone: 'warn' }, { value: a.passing, tone: 'ok' }]} />
      <div className="mt-3 flex flex-wrap gap-x-6 gap-y-3">
        <Figure value={a.danger} label="high" tone={a.danger ? 'crit' : undefined} />
        <Figure value={a.warning} label="medium" tone={a.warning ? 'warn' : undefined} />
        <Figure value={a.passing} label="passing" />
      </div>
      <div className="space-y-0.5 pt-3">
        {cats.map(([name, c]) => (
          <div key={name} className="flex justify-between gap-3 text-xs">
            <span className="whitespace-nowrap text-theme-text-secondary">{name}</span>
            <span className="truncate tabular-nums text-theme-text-tertiary" title={`${formatCount(c.danger)} high · ${formatCount(c.warning)} medium · ${formatCount(c.passing)} passing`}>{[c.danger && `${formatCompactCount(c.danger, 1000)} high`, c.warning && `${formatCompactCount(c.warning, 1000)} medium`].filter(Boolean).join(' · ')}</span>
          </div>
        ))}
        {/* One line, not a card: coverage moves when someone writes policies, and only Kubernetes NetworkPolicy objects count. */}
        {np && np.totalWorkloads > 0 && (
          <div className="flex justify-between gap-3 text-xs">
            <span className="whitespace-nowrap text-theme-text-secondary">Network policy</span>
            <span className="truncate tabular-nums text-theme-text-tertiary" title={`${formatCount(np.coveredWorkloads)} of ${formatCount(np.totalWorkloads)} workloads are matched by an enforced Kubernetes NetworkPolicy`}>{formatCompactCount(np.coveredWorkloads, 1000)} of {formatCompactCount(np.totalWorkloads, 1000)} covered</span>
          </div>
        )}
      </div>
    </LabCard>
  )
}

export function VulnerabilitiesCard({ row }: { row?: AuditCardVulnerabilities }) {
  if (!row) return null
  if (row.readFailed) {
    return <LabCard title="Vulnerabilities" art="vulnerabilities" tone="quiet" status="Couldn't check" partial="the scan reports couldn't be read" onNavigate={row.onNavigate} />
  }
  const lb = row.certainty === 'lower_bound' ? '≥' : ''
  return (
    <LabCard
      title="Vulnerabilities"
      art="vulnerabilities"
      tone={row.imagesWithCritical ? 'crit' : row.fixableCriticalHigh ? 'warn' : 'ok'}
      status={row.imagesWithCritical ? `${lb}${row.imagesWithCritical} images with critical CVEs` : undefined}
      calm={row.imagesWithCritical === 0 && row.fixableCriticalHigh === 0}
      partial={row.certainty !== 'exact' ? "some running images aren’t scanned or their reports aren’t readable" : undefined}
      calmText="No critical CVEs in the scanned images."
      onNavigate={row.onNavigate}
    >
      <div className="flex flex-wrap gap-x-6 gap-y-3">
        <Figure value={`${lb}${row.imagesWithCritical}`} label="images with critical" tone={row.imagesWithCritical ? 'crit' : undefined} />
        <Figure value={`${lb}${row.fixableCriticalHigh}`} label="fixable critical + high" tone={row.fixableCriticalHigh ? 'warn' : undefined} />
      </div>
    </LabCard>
  )
}

export function CertificatesCard({ data, onNavigate }: { data: DashboardResponse; onNavigate: () => void }) {
  const c = data.certificateHealth
  if (!c || c.total === 0) return null
  const bad = c.expired + c.critical
  return (
    <LabCard
      title="Certificates"
      art="certificates"
      tone={bad ? 'crit' : c.warning ? 'warn' : 'ok'}
      status={c.expired ? `${c.expired} expired` : c.critical ? `${c.critical} expire within a week` : c.warning ? `${c.warning} expiring` : undefined}
      calm={bad === 0 && c.warning === 0}
      calmText={<><span className="font-medium text-theme-text-primary">{c.total} certificates</span>, none expiring soon.</>}
      onNavigate={onNavigate}
    >
      <SplitBar parts={[{ value: c.expired, tone: 'crit' }, { value: c.critical, tone: 'alert' }, { value: c.warning, tone: 'warn' }, { value: c.healthy, tone: 'ok' }]} />
      <div className="mt-3 flex flex-wrap gap-x-6 gap-y-3">
        <Figure value={c.expired} label="expired" tone={c.expired ? 'crit' : undefined} />
        <Figure value={c.critical} label="≤ 7 days" tone={c.critical ? 'alert' : undefined} />
        <Figure value={c.warning} label="≤ 30 days" tone={c.warning ? 'warn' : undefined} />
      </div>
      <div className="mt-auto pt-2 text-xs text-theme-text-tertiary">{formatCount(c.total)} TLS certificates Radar could read</div>
    </LabCard>
  )
}

export function NetworkPolicyCard({ data, onNavigate }: { data: DashboardResponse; onNavigate: () => void }) {
  const n = data.networkPolicyCoverage
  if (!n || n.totalWorkloads === 0) return null
  const pct = Math.round((n.coveredWorkloads / n.totalWorkloads) * 100)
  const staged = n.coveredWorkloadsIfStaged !== undefined ? Math.round((n.coveredWorkloadsIfStaged / n.totalWorkloads) * 100) : undefined
  const gain = Math.max(0, (n.coveredWorkloadsIfStaged ?? n.coveredWorkloads) - n.coveredWorkloads)
  const notCounted = (n.ignoredNamespaceWorkloads ?? 0) + (n.hostNetworkWorkloads ?? 0)
  return (
    <LabCard title="Network policy" art={pct < 50 ? 'netpol-alert' : 'netpol'} tone="quiet" status={`${n.totalPolicies} ${n.totalPolicies === 1 ? 'policy' : 'policies'}`} onNavigate={onNavigate}>
      <div className="flex items-baseline gap-2">
        <span className="num text-2xl font-semibold leading-none tabular-nums text-theme-text-primary">{pct}%</span>
        <span className="text-xs text-theme-text-secondary">of workloads matched by an enforced policy</span>
      </div>
      <SplitBar className="mt-3" parts={[{ value: n.coveredWorkloads, tone: 'ok' }, { value: gain, tone: 'info' }, { value: n.totalWorkloads - n.coveredWorkloads - gain, tone: 'quiet' }]} />
      <div className="mt-auto pt-2 text-xs text-theme-text-tertiary">
        {n.coveredWorkloads} of {n.totalWorkloads} workloads{notCounted ? ` (${notCounted} not counted: system namespaces or host network)` : ''}{staged !== undefined && staged !== pct ? ` · ${staged}% if staged policies enforce` : ''}
      </div>
    </LabCard>
  )
}

// ── Rightsizing and the features worth knowing about ─────────────────────────

/** Opens the rightsizing scan the way its own links do, through the host in Radar Hub. */
export function useOpenRightsizing() {
  const { search } = useLocation()
  const { fleetTakeoverHref, onHostNavigate } = useNavCustomization()
  const navigate = useWorkspaceNavigate()
  return () => {
    const href = fleetTakeoverHref?.('rightsizing', search)
    if (href && onHostNavigate) onHostNavigate(href)
    else if (href) window.location.assign(href)
    else navigate(RIGHTSIZING_SCAN_PATH)
  }
}

// No scan runs from Home: a scan reads Prometheus for minutes. The card says
// what one finds, with the one cheap fact that motivates it.
export function RightsizingCard({ data, prometheus }: { data: DashboardResponse; prometheus: boolean }) {
  const open = useOpenRightsizing()
  if (!prometheus) return null
  const m = data.metrics
  // Requests and usage both cluster-wide, or the difference means nothing.
  const idle = m?.cpu && m.usageAvailable && !m.requestsNamespaces ? Math.max(0, m.cpu.requestsMillis - m.cpu.usageMillis) / 1000 : undefined
  return (
    <LabCard title="Rightsizing" art="cost" tone="info" status="From Prometheus" onNavigate={open}>
      {idle !== undefined && idle >= 0.5 && (
        <div className="flex items-baseline gap-2">
          <span className="num text-2xl font-semibold leading-none tabular-nums text-theme-text-primary">{idle < 10 ? idle.toFixed(1) : formatCount(Math.round(idle))}</span>
          <span className="text-xs leading-snug text-theme-text-secondary">CPU cores requested but not in use right now</span>
        </div>
      )}
      <p className="mt-2.5 text-xs leading-snug text-theme-text-secondary">Compare each workload’s requests with what it used, and get values to set. Runs when you start it.</p>
    </LabCard>
  )
}

export interface Feature {
  title: string
  text: string
  open: () => void
}

// Fills the section's last slot only. The grid hides it once it would be a
// fifth card, so it never pushes a real card to a second row.
export function AlsoInRadarCard({ features }: { features: Feature[] }) {
  if (features.length === 0) return null
  return (
    <LabCard className="lab-showcase" linkedBody title="Also in Radar" tone="quiet" onNavigate={features[0].open}>
      <div className="-mx-2 space-y-0.5">
        {features.slice(0, 2).map((f) => (
          <button key={f.title} type="button" onClick={f.open} className="group/f block w-full rounded-md px-2 py-1.5 text-left hover:bg-theme-hover">
            <span className="flex items-center gap-1 text-xs font-semibold text-theme-text-primary">
              {f.title}
              <ChevronRight className="h-3 w-3 text-theme-text-tertiary transition-transform group-hover/f:translate-x-0.5" />
            </span>
            <span className="block text-xs leading-snug text-theme-text-secondary">{f.text}</span>
          </button>
        ))}
      </div>
    </LabCard>
  )
}
