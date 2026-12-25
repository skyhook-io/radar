/* eslint-disable @typescript-eslint/no-explicit-any */
import { gapReasonText } from '@skyhook-io/k8s-ui/utils/read-actions'
import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { CSS_EASE, DURATION_NORMAL, prefersReducedMotion } from '@skyhook-io/k8s-ui/utils/animation'
import { isProblematicEvent } from '../../utils/resource-hierarchy'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { useRecentChangesRing } from '../../api/timelineSource'
import { getApiBase } from '../../api/config'
import { useNavCustomization } from '../../context/NavCustomization'
import { RIGHTSIZING_SCAN_PATH } from '../../utils/page-links'
import { useLocation } from 'react-router-dom'
import { clsx } from 'clsx'
import { ChevronRight } from 'lucide-react'
import { formatCompactAge } from '@skyhook-io/k8s-ui/utils/format'
import { normalizeSveltosProfile } from '@skyhook-io/k8s-ui/components/gitops/GitOpsTableView'
import { sveltosLevel } from '@skyhook-io/k8s-ui/components/gitops/sveltos-display'
import { SVELTOS_CONFIG_GROUP } from '@skyhook-io/k8s-ui/components/resources/resource-utils-sveltos'
import type { SveltosDeliveryRollup } from '@skyhook-io/k8s-ui/types/sveltos'
import { getArgoApplicationStatus } from '@skyhook-io/k8s-ui/components/resources/resource-utils-argo'
import { getFluxHelmReleaseStatus, getKustomizationStatus } from '@skyhook-io/k8s-ui/components/resources/resource-utils-flux'
import type { AuditCardVulnerabilities } from '@skyhook-io/k8s-ui'
import { cnpgReadyInstances, missingInputsToShow, pluralize, type CNPGFleetRow } from '@skyhook-io/k8s-ui'
import {
  useHelmInventory,
  useOpenCostSummary,
  useRadarFeature,
  useResources,
  type DashboardNetworkPolicyCoverage,
  type DashboardResponse,
} from '../../api/client'
import type { APIResource, HelmRelease, ObservedHelmRelease } from '../../types'
import { useCNPGFleet, cnpgDiscovered } from '../cnpg/useCNPGSidebarWorkspace'
import { useVeleroWorkspace } from '../../api/velero'
import { veleroDiscovered } from '../velero/useVeleroSidebarWorkspace'
import { veleroAttentionCount } from '../velero/attention'
import { useAgentSandboxWorkspace } from '../../api/agentSandbox'
import { agentSandboxDiscovered } from '../agentsandbox/data'
import { useKagentWorkspace } from '../../api/kagent'
import { isRadarFeatureUnsupported } from '../../api/radarFeatures'
import { kagentAgentsServed } from '../kagent/useKagentSidebarWorkspace'
import { useSubstrateWorkspace } from '../../api/substrateWorkspace'
import { substrateDiscovered } from '../substrate/useSubstrateSidebarWorkspace'
import { ClusterScopeNote } from '@skyhook-io/k8s-ui/components/ui/ClusterScopeNote'
import { DEFAULT_COST_CURRENCY, formatProjectedDailyCost, formatProjectedDailyRate, formatProjectedMonthlyRate } from '../cost/format'
import { costWithheldScope } from '../cost/source'
import { useUnreadArea } from './homeUnread'
import { AttentionLine, Figure, FitList, formatCompactCount, formatCount, HomeCard, needAttention, SplitBar, TONE_FILL, type CardTone } from './HomeCard'
import { Tooltip } from '../ui/Tooltip'
import { storedInProtectedNamespace, unexpectedStorageGap } from '../helm/helm-utils'
import { gapSetNamespacesText, lowerBound, unreadNamespacesText } from '../../api/resourceLists'
import { getRolloutStatus, getWorkloadRolloutActivity } from '@skyhook-io/k8s-ui/utils/workload-rollout'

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
    // A cluster clock a little ahead of the browser reads as just now.
    const age = Math.max(0, now - Date.parse(event.timestamp))
    if (age > span) continue
    const slot = Math.round((1 - age / span) * MARKER_SLOTS)
    const kept = bySlot.get(slot)
    // A create or delete in the slot outranks updates; otherwise the newest wins.
    const weight = (e: E) => (e.eventType === 'add' || e.eventType === 'delete' ? 1 : 0)
    if (!kept || weight(event) > weight(kept.event) || (weight(event) === weight(kept.event) && event.timestamp > kept.event.timestamp)) {
      bySlot.set(slot, { event, x: (slot / MARKER_SLOTS) * 100 })
    }
  }
  return [...bySlot.values()]
}

export function ChangesCard({ namespaces, onNavigate }: { namespaces: string[]; onNavigate: () => void }) {
  // One bounded load of the last day, then only what changed since, every few seconds.
  const { data: latest, truncated, isError } = useRecentChangesRing({ namespaces, timeRange: '24h', includeK8sEvents: false, includeManaged: false })
  // The card moves in steps, once per STEP_MS: new changes and the passing of
  // time are applied together, so it never drifts or twitches between steps.
  const latestRef = useRef(latest)
  latestRef.current = latest
  // A frame belongs to one cluster and namespace scope; a new scope shows its
  // own events at once.
  const scope = `${getApiBase()}|${namespaces.join(',')}`
  const scopeRef = useRef(scope)
  scopeRef.current = scope
  const [frame, setFrame] = useState(() => ({ now: Date.now(), events: latest, scope }))
  useEffect(() => {
    const id = window.setInterval(() => {
      if (document.visibilityState === 'visible') setFrame({ now: Date.now(), events: latestRef.current, scope: scopeRef.current })
    }, STEP_MS)
    return () => window.clearInterval(id)
  }, [])
  useEffect(() => {
    if ((!frame.events && latest) || frame.scope !== scope) setFrame({ now: Date.now(), events: latest, scope })
  }, [latest, frame.events, frame.scope, scope])
  const { now, events } = frame.scope === scope ? frame : { now: Date.now(), events: latest }
  const capped = !!truncated
  const motion = !prefersReducedMotion()

  // The ring is loaded once for 24 hours and then only grows, so older events age out here.
  const relevant = useMemo(() => (events ?? []).filter((e) => !NOISE_KINDS.has(e.kind) && now - Date.parse(e.timestamp) <= 24 * 3_600_000), [events, now])
  const total = relevant.length
  const { span, lanes, objects } = useMemo(() => {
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
    return { span, objects: all.length, lanes: all.filter((l) => now - l.newest <= span).slice(0, LANES + 1) }
  }, [relevant, now])

  // Changes and objects this card hasn't drawn before arrive with motion; the first paint has none.
  const seen = useRef<Set<string> | null>(null)
  const seenLanes = useRef<Set<string> | null>(null)
  const fresh = new Set<string>()
  if (seen.current) for (const l of lanes) for (const e of l.events) if (!seen.current.has(e.id)) fresh.add(e.id)
  const freshLanes = new Set(seenLanes.current ? lanes.filter((l) => !seenLanes.current!.has(l.key)).map((l) => l.key) : [])
  // Only what the card holds now: the ring drops old events, and so do these.
  useEffect(() => {
    if (events) seen.current = new Set(events.map((e) => e.id))
  }, [events])
  useEffect(() => {
    if (events) seenLanes.current = new Set(lanes.map((l) => l.key))
  }, [events, lanes])

  return (
    <HomeCard
      title="Recent changes"
      art="changes"
      tone="info"
      status={events ? `${capped ? 'newest ' : ''}${formatCount(total)} ${total === 1 ? 'change' : 'changes'} in 24h` : isError ? 'Couldn’t load' : undefined}
      calm={!!events && relevant.length === 0 && !isError}
      partial={isError && events ? 'the timeline didn’t refresh' : undefined}
      // Capped, the ring may hold only filtered-out kinds; that isn't a quiet day.
      // A quiet card is what Radar recorded, not proof of a quiet day.
      calmText={<>{capped ? 'No changes among the newest events Radar read. Open the timeline for the full day.' : 'Radar recorded no changes in the last 24 hours.'}<div className="mt-1 text-xs text-theme-text-tertiary">Pods, nodes and objects another object owns aren’t shown, and Radar records only while it runs.</div></>}
      onNavigate={onNavigate}
    >
      {!events && isError && <div className="text-xs text-theme-text-secondary">Radar couldn’t read its change history, so this isn’t a quiet-day verdict.</div>}
      {relevant.length > 0 && (
        <>
          <div className="relative overflow-hidden" style={{ height: LANES * LANE_HEIGHT }} aria-label="Most recently changed objects, newest first">
            {lanes.map((lane, i) => (
              <div
                key={lane.key}
                className="absolute inset-x-0 grid grid-cols-[minmax(0,56%)_minmax(0,1fr)_28px] items-center gap-2.5"
                style={{ top: i * LANE_HEIGHT, height: LANE_HEIGHT, transition: motion ? `top ${DURATION_NORMAL}ms ${CSS_EASE}` : undefined, animation: motion && freshLanes.has(lane.key) ? `home-lane-in ${DURATION_NORMAL}ms ${CSS_EASE} both` : undefined }}
              >
                <Tooltip content={`${lane.kind} ${lane.name}`} wrapperClassName="block min-w-0">
                <div className="min-w-0 text-[11px] leading-[14px]">
                  {/* Cut in the middle: generated names differ at the end (…-spoke-a, …-spoke-b). */}
                  <span className="flex min-w-0 font-medium text-theme-text-primary">
                    <span className="truncate">{lane.name.length > 16 ? lane.name.slice(0, -8) : lane.name}</span>
                    {lane.name.length > 16 && <span className="shrink-0">{lane.name.slice(-8)}</span>}
                  </span>
                  <span className="block truncate text-[10px] text-theme-text-tertiary">{lane.kind}</span>
                </div>
                </Tooltip>
                <div className="relative h-3.5">
                  <div className="absolute inset-x-0 top-1/2 h-px bg-theme-border/70" />
                  {laneMarkers(lane.events, now, span).map(({ event: e, x }) => {
                    return (
                      <span
                        key={e.id}
                        className="absolute top-1/2 -translate-y-1/2"
                        // Centred on its time, snapped to MARKER_SLOTS, and never past the now edge.
                        style={{ left: `clamp(0px, calc(${x}% - 5px), calc(100% - 10px))`, transition: motion ? `left ${DURATION_NORMAL}ms ${CSS_EASE}` : undefined }}
                      >
                        <Tooltip content={`${e.kind} ${e.name} · ${e.eventType === 'add' ? 'created' : e.eventType === 'delete' ? 'deleted' : e.diff?.summary || 'updated'} · ${ago(e.timestamp)} ago`}>
                          <span className="block" style={motion && fresh.has(e.id) ? { animation: `home-change-in ${DURATION_NORMAL * 2}ms ${CSS_EASE} both` } : undefined}>
                            <ChangeGlyph type={e.eventType} problem={isProblematicEvent(e)} />
                          </span>
                        </Tooltip>
                      </span>
                    )
                  })}
                </div>
                <span className="text-right text-[11px] tabular-nums text-theme-text-tertiary">{stepAge(now - lane.newest)}</span>
              </div>
            ))}
          </div>
          {/* The track's time axis, under the track column. Each marker's tooltip says what the change was. */}
          <div className="grid grid-cols-[minmax(0,56%)_minmax(0,1fr)_28px] gap-2.5 text-[10px] leading-3 text-theme-text-tertiary">
            {/* The count covers the day; the lanes are only its newest objects, over a shorter span. */}
            <span className="truncate">{objects > Math.min(LANES, lanes.length) ? `Newest ${Math.min(LANES, lanes.length)} of the ${formatCount(objects)} objects that changed` : ''}</span>
            <span className="flex items-center justify-between gap-2">
              <span className="whitespace-nowrap">{SPAN_LABEL[span]}</span>
              <span className="inline-flex shrink-0 items-center gap-1"><span className="h-1.5 w-1.5 rounded-full bg-emerald-500" />now</span>
            </span>
          </div>
        </>
      )}
    </HomeCard>
  )
}

/** An integration whose objects Radar couldn't read: it says so instead of disappearing. A failed read says only that, with the server's reason when there is one. */
function UncheckedCard({ title, art, what, detail, failed, reason, keepCard, onNavigate }: { title: string; art: Parameters<typeof HomeCard>[0]['art']; what: string; detail?: string; failed?: boolean; reason?: string; keepCard?: boolean; onNavigate: () => void }) {
  // Nothing readable is what this user's access, or Radar's, allows; it stays
  // that way between visits, so it's named in one line rather than a card.
  // A failed read can clear on retry, so it keeps its card, as does a partial
  // read whose readable part was simply empty.
  const inLine = useUnreadArea(failed || keepCard ? undefined : { title, why: `Radar couldn’t read ${what} everywhere, and found none where it could, so this isn’t a health verdict.${detail ? ` ${detail}.` : ''}` })
  if (inLine) return null
  if (failed) {
    return (
      <HomeCard title={title} art={art} tone="quiet" status="Couldn't check" onNavigate={onNavigate}>
        <div className="text-xs text-theme-text-secondary">Radar couldn’t read {what}, so this isn’t a health verdict.</div>
        {reason && <div className="mt-2 line-clamp-2 break-all font-mono text-[11px] text-theme-text-tertiary">{reason}</div>}
      </HomeCard>
    )
  }
  return (
    <HomeCard title={title} art={art} tone="quiet" status="Couldn't check" partial="some namespaces weren’t read" partialDetail={detail} onNavigate={onNavigate}>
      <div className="text-xs text-theme-text-secondary">{keepCard ? `Radar has found no ${what} so far, and not everything was read, so this isn’t a health verdict.` : `Radar couldn’t read ${what} everywhere, and none were readable, so this isn’t a health verdict.`}</div>
    </HomeCard>
  )
}

// ── Helm ─────────────────────────────────────────────────────────────────────

export function HelmCard({ namespaces, onNavigate }: { namespaces: string[]; onNavigate: () => void }) {
  // One read answers the card: releases from Helm's records where they could be
  // read, and from the labels Helm puts on objects where they couldn't.
  const { data: inventory, isError: inventoryFailed, error: inventoryError } = useHelmInventory(namespaces, { poll: true })
  const all = inventory?.releases ?? []
  const observed = inventory?.observed ?? []
  const storageUnread = unexpectedStorageGap(inventory)
  const onlyProtectedUnread = !!inventory?.storageDenied && !storageUnread
  // Records went unread for more than Radar protecting its own namespace.
  const statusNotRead = !!storageUnread || observed.some((r) => !storedInProtectedNamespace(r, inventory))
  const noneFound = !!inventory && all.length === 0 && observed.length === 0
  // Only once every readable object was searched for Helm's labels does "none" mean none here.
  // No namespace's records were read: refused everywhere in scope, or the picked
  // namespaces all named among the refused. A partial gap keeps its names.
  const unreadEverywhere = !onlyProtectedUnread && (!!inventory?.storageReadNowhere || storageUnread?.extent === 'all' || (namespaces.length > 0 && namespaces.every((ns) => inventory?.storageDenied?.names?.includes(ns))))
  const denied = noneFound && unreadEverywhere && !inventoryFailed && inventory.objectCoverage?.status === 'complete'
  // Still running only while a kind is loading or Radar is connecting; any other gap is a reason to name.
  const gaps = inventory?.objectCoverage?.gaps ?? []
  const loading = (code: string) => code === 'kind_sync_pending' || code === 'cluster_connecting'
  const searching = gaps.some((gap) => loading(gap.code))
  // Lasting reasons are named even while other kinds still load.
  const searchGaps = [...new Set(gaps.filter((gap) => !loading(gap.code)).map((gap) => gapReasonText(gap.code)))].join('; ')
  const unfinished = searchGaps ? 'some objects weren’t read' : searching ? 'the label search isn’t finished' : undefined
  // Radar's own Secret collection is off: no one's access is at fault.
  const recordsWhy = inventory?.storageNotCollected ? 'Radar doesn’t collect Secrets here, so Helm’s release records aren’t read' : 'Helm keeps its release records in Secrets, which can’t be read here'
  // Any failed read, including an older Radar's 403, which can't tell the
  // caller's refusal from Radar's own, keeps a card with its reason.
  const inLine = useUnreadArea(denied ? { title: 'Helm', why: `${recordsWhy}, and no object Radar searched carries Helm’s release labels.` } : undefined)
  if (inLine) return null
  const reason = inventoryError instanceof Error ? inventoryError.message : undefined
  if (!inventory) return inventoryFailed ? <UncheckedCard failed reason={reason} title="Helm" art="helm" what="Helm releases" onNavigate={onNavigate} /> : null
  // Zero releases with namespaces unread is a partial answer, not an empty cluster.
  // An empty answer whose refresh failed may no longer be empty.
  if (noneFound && inventoryFailed) return <UncheckedCard failed reason={reason} title="Helm" art="helm" what="Helm releases" onNavigate={onNavigate} />
  // No records readable anywhere, or none but the protected namespace's left
  // unread, and the label search incomplete: say both, and why it's incomplete.
  if (noneFound && (unreadEverywhere || (onlyProtectedUnread && gaps.length > 0))) {
    return (
      <HomeCard title="Helm" art="helm" tone="quiet" status="Couldn't check" partial={searching ? 'the label search isn’t finished' : 'some objects weren’t searched'} onNavigate={onNavigate}>
        <div className="text-xs text-theme-text-secondary">{onlyProtectedUnread ? '' : `${recordsWhy}. `}{searching ? 'Radar is still searching the objects you can read for Helm’s labels' : 'Radar couldn’t search every object you can read for Helm’s labels'}{searching && searchGaps ? `, and couldn’t search some of them (${searchGaps})` : !searching && searchGaps ? ` (${searchGaps})` : ''}, so this isn’t a health verdict.</div>
      </HomeCard>
    )
  }
  // Some records were read and held none: a partial answer, kept as a card.
  if (noneFound) return storageUnread ? <UncheckedCard keepCard={!denied} title="Helm" art="helm" what="Helm releases" detail={inventory.storageNotCollected ? recordsWhy : gapSetNamespacesText(storageUnread)} onNavigate={onNavigate} /> : null
  if (all.length === 0) return <ObservedHelmCard releases={observed} partial={inventoryFailed ? { text: 'the release list didn’t refresh', detail: reason } : statusNotRead ? { text: 'release status not read', detail: OBSERVED_DETAIL } : unfinished ? { text: unfinished, detail: searchGaps || undefined } : undefined} onNavigate={onNavigate} />
  const isFailed = (r: { status: string }) => r.status === 'failed'
  // Uninstalling is a release mid-operation too.
  const isPending = (r: { status: string }) => r.status.startsWith('pending') || r.status === 'uninstalling'
  const isDegraded = (r: { status: string; resourceHealth?: string }) => r.status === 'deployed' && !!r.resourceHealth && !['healthy', 'unknown', 'neutral'].includes(r.resourceHealth)
  const failed = all.filter(isFailed)
  const pending = all.filter(isPending)
  const degraded = all.filter(isDegraded)
  const rank = (r: HelmRelease) => (isFailed(r) ? 0 : isPending(r) ? 1 : isDegraded(r) ? 2 : 3)
  // Broken first, then the most recently changed.
  const shown = [...all].sort((a, b) => rank(a) - rank(b) || Date.parse(b.updated) - Date.parse(a.updated))
  // With Helm's records readable in only some namespaces, releases elsewhere come from labels.
  const observedBad = observed.filter(observedUnhealthy)
  const bad = failed.length + pending.length + degraded.length + observedBad.length
  // Uninstalled with kept history is a fact, not a gap; an unknown status is a gap.
  const notDeployed = all.filter((r) => r.status !== 'deployed' && r.status !== 'unknown' && !isFailed(r) && !isPending(r))
  const statusUnknown = all.filter((r) => r.status === 'unknown').length
  const healthUnknown = all.filter((r) => r.status === 'deployed' && r.resourceHealth === 'unknown').length
  // A refresh that failed comes first: the rows shown may no longer be current.
  const unread = inventoryFailed
    ? "the release list didn’t refresh"
    : inventory.storageNotCollected
      ? "Radar doesn’t collect Helm’s release records here"
      : storageUnread
        ? "some namespaces weren’t read"
        : unfinished
          ? unfinished
          : statusNotRead
            ? 'release status not read'
            : all.some((r) => r.statusUnreadCount)
              ? "some workloads’ live status wasn’t read"
              : statusUnknown
                ? `${statusUnknown} ${statusUnknown === 1 ? 'release reports' : 'releases report'} an unknown status`
                : healthUnknown
                  ? `workload health unknown for ${healthUnknown} ${healthUnknown === 1 ? 'release' : 'releases'}`
                  : undefined
  return (
    <HomeCard
      title="Helm"
      art="helm"
      tone={failed.length ? 'crit' : pending.length || degraded.length || observedBad.length ? 'warn' : 'ok'}
      status={failed.length ? `${failed.length} failed` : pending.length ? `${pending.length} pending` : degraded.length + observedBad.length ? `${degraded.length + observedBad.length} unhealthy` : notDeployed.length ? `${notDeployed.length} ${[...new Set(notDeployed.map((r) => r.status))].join(', ')}` : `${formatCount(all.length + observed.length)} ${all.length + observed.length === 1 ? 'release' : 'releases'}`}
      // Cached releases whose latest refresh failed can't certify the present.
      calm={bad === 0 && !inventoryFailed && !storageUnread && !unfinished && observed.length === 0 && notDeployed.length === 0 && statusUnknown === 0 && healthUnknown === 0}
      partial={unread}
      partialDetail={inventoryFailed ? reason : storageUnread ? gapSetNamespacesText(storageUnread) : searchGaps || (!unfinished && statusNotRead ? OBSERVED_DETAIL : undefined)}
      calmText={onlyProtectedUnread ? 'All releases read from Helm are deployed, and their workloads are healthy.' : 'All deployed, and their workloads are healthy.'}
      onNavigate={onNavigate}
    >
      <FitList
        // A card never fits more than a few dozen; the rest is only a count.
        rows={[...shown.filter((r) => rank(r) < 3), ...observedBad, ...shown.filter((r) => rank(r) === 3), ...observed.filter((r) => !observedUnhealthy(r))].slice(0, 40).map((r) => {
          if (!('status' in r)) {
            return <AttentionLine key={`${r.namespace}/${r.name}`} tone={observedUnhealthy(r) ? 'warn' : 'quiet'} name={r.name} reason={observedReason(r)} keepReason={!observedUnhealthy(r)} tip={observedTip(r)} />
          }
          // A release whose health left objects out isn't shown as healthy.
          const unchecked = r.statusUnreadCount ? `${r.statusUnreadCount} ${r.statusUnreadCount === 1 ? 'object' : 'objects'} not checked` : undefined
          const tone: CardTone = isFailed(r) ? 'crit' : isPending(r) || isDegraded(r) ? 'warn' : unchecked ? 'quiet' : 'ok'
          const why = isFailed(r) || isPending(r) ? r.status : isDegraded(r) ? (r.healthIssue ?? r.healthSummary ?? `resources ${r.resourceHealth}`) : unchecked ?? (r.chart === r.name ? r.chartVersion : `${r.chart} ${r.chartVersion}`)
          return <AttentionLine key={`${r.namespace}/${r.name}`} tone={tone} name={r.name} reason={why} keepReason={tone === 'ok' && r.chart === r.name} age={ago(r.updated)} tip={`Namespace ${r.namespace} · chart ${r.chart} ${r.chartVersion} · revision ${r.revision}, ${r.status}${Number.isNaN(Date.parse(r.updated)) ? '' : ` ${new Date(r.updated).toLocaleDateString(undefined, { dateStyle: 'medium' })}`}`} />
        })}
        more={(n) => { const hidden = n + Math.max(0, shown.length + observed.length - 40); return `+${hidden} more ${hidden === 1 ? 'release' : 'releases'}` }}
      />
    </HomeCard>
  )
}

const observedUnhealthy = (r: ObservedHelmRelease) => r.resourceHealth === 'degraded' || r.resourceHealth === 'unhealthy'
const observedTip = (r: ObservedHelmRelease) => `Namespace ${r.namespace} · ${formatCount(r.resourceCount ?? 0)} objects with Helm’s labels · release status not read`
const observedReason = (r: ObservedHelmRelease) => observedUnhealthy(r) ? (r.healthIssue ?? r.healthSummary ?? `resources ${r.resourceHealth}`) : r.chart && r.chart !== r.name ? `${r.chart} ${r.chartVersion ?? ''}`.trim() : (r.chartVersion ?? '')

const OBSERVED_DETAIL = 'Listed from the labels Helm puts on objects. Helm’s own records are Secrets, which weren’t read here, so a failed or pending release isn’t shown as one.'

// Releases found from the labels and annotations Helm puts on objects. Their
// Helm status (failed, pending) is in Helm's own records, which weren't read,
// so the card never gives an all-clear; it shows the health of their objects.
function ObservedHelmCard({ releases, partial, onNavigate }: { releases: ObservedHelmRelease[]; partial?: { text: string; detail?: string }; onNavigate: () => void }) {
  const bad = releases.filter(observedUnhealthy)
  const shown = [...releases].sort((a, b) => Number(observedUnhealthy(b)) - Number(observedUnhealthy(a)) || a.name.localeCompare(b.name))
  return (
    <HomeCard
      title="Helm"
      art="helm"
      tone={bad.length ? 'warn' : 'quiet'}
      status={bad.length ? `${bad.length} with unhealthy workloads` : `${formatCount(releases.length)} found from labels`}
      partial={partial?.text}
      partialDetail={partial?.detail}
      onNavigate={onNavigate}
    >
      <FitList
        rows={shown.slice(0, 40).map((r) => (
          <AttentionLine
            key={`${r.namespace}/${r.name}`}
            tone={observedUnhealthy(r) ? 'warn' : 'quiet'}
            name={r.name}
            reason={observedReason(r)}
            keepReason={!observedUnhealthy(r)}
            tip={observedTip(r)}
          />
        ))}
        more={(n) => { const hidden = n + Math.max(0, shown.length - 40); return `+${hidden} more ${hidden === 1 ? 'release' : 'releases'}` }}
      />
    </HomeCard>
  )
}

// ── GitOps ───────────────────────────────────────────────────────────────────

// Flux keeps Ready from the last spec it reconciled. Until its controller
// observes the current generation (or while that controller isn't running),
// Ready says nothing about what the object now asks for.
function fluxObservedStatus<T extends { level: string; text: string }>(obj: any, status: T): T | { text: string; level: 'unknown' } {
  const generation = obj?.metadata?.generation
  const observed = obj?.status?.observedGeneration
  if (!obj?.spec?.suspend && typeof generation === 'number' && (typeof observed !== 'number' || observed < generation) && status.level === 'healthy') {
    return { ...status, text: 'Not yet reconciled', level: 'unknown' }
  }
  return status
}

type GitOpsStatus = {
  level: string
  text: string
  sync?: string
  deliveryState?: string
  unread?: boolean
}

// An object being deleted keeps the last sync and health it reported, which
// say nothing about what its finalizers are still waiting on.
function terminating(obj: any, status: GitOpsStatus): GitOpsStatus {
  return obj?.metadata?.deletionTimestamp ? { ...status, text: 'Terminating', level: 'unknown', deliveryState: 'Terminating' } : status
}

function profileStatus(profile: any, rollup?: SveltosDeliveryRollup) {
  const { delivery, suspended } = normalizeSveltosProfile(profile, rollup)
  const { outcome, detail, text, partial } = delivery!
  const level = sveltosLevel(outcome)
  const unread = !rollup || !!rollup.partial || !!rollup.counts['No access'] || !!rollup.counts.Unavailable
  const paused = suspended && level !== 'unhealthy'
  const incomplete = partial && level === 'healthy'
  const deliveryState = incomplete && !unread ? 'Not reported' : outcome
  return {
    level: paused ? 'neutral' : incomplete ? 'unknown' : level,
    deliveryState: paused ? 'Paused' : deliveryState,
    text: text !== outcome ? detail : detail ? `${outcome} · ${detail}` : outcome,
    unread,
  }
}

const gitOpsTools = {
  argocd: { title: 'Argo CD', namespace: 'argocd', reading: 'applications', objects: 'Argo CD applications', noun: 'application', short: 'app' },
  fluxcd: { title: 'Flux', namespace: 'flux-system', reading: 'Flux objects', objects: 'Flux objects', noun: 'Flux object', short: 'object' },
  sveltos: { title: 'Sveltos', namespace: 'projectsveltos', reading: 'profiles', objects: 'Sveltos profiles', noun: 'profile', short: 'profile' },
}

function useGitOpsSource(
  resources: APIResource[] | undefined, namespaces: string[], tool: keyof typeof gitOpsTools,
  kind: string, group: string, noun: string,
  status: (obj: any, rollup?: SveltosDeliveryRollup) => GitOpsStatus,
) {
  const enabled = has(resources, group, kind)
  const q = useResources<any>(kind, namespaces, group, { enabled, summary: true })
  const rows = (q.data ?? []).map(obj => ({
    id: `${kind}/${obj.metadata.namespace}/${obj.metadata.name}`,
    name: obj.metadata.name,
    ...terminating(obj, status(obj, q.sveltos?.[obj.metadata.uid])),
  }))
  return { enabled, tool, kind, noun, q, rows }
}

export function GitOpsCard({ data, namespaces, apiResources, showWhenAbsent, onNavigate }: { data: DashboardResponse; namespaces: string[]; apiResources?: APIResource[]; showWhenAbsent?: boolean; onNavigate: () => void }) {
  const sources = [
    useGitOpsSource(apiResources, namespaces, 'argocd', 'applications', 'argoproj.io', 'application', a => ({
      ...getArgoApplicationStatus(a), sync: a.status?.sync?.status,
    })),
    useGitOpsSource(apiResources, namespaces, 'fluxcd', 'kustomizations', 'kustomize.toolkit.fluxcd.io', 'Kustomization', k => fluxObservedStatus(k, getKustomizationStatus(k))),
    useGitOpsSource(apiResources, namespaces, 'fluxcd', 'helmreleases', 'helm.toolkit.fluxcd.io', 'HelmRelease', h => fluxObservedStatus(h, getFluxHelmReleaseStatus(h))),
    useGitOpsSource(apiResources, namespaces, 'sveltos', 'clusterprofiles', SVELTOS_CONFIG_GROUP, 'profile', profileStatus),
    useGitOpsSource(apiResources, namespaces, 'sveltos', 'profiles', SVELTOS_CONFIG_GROUP, 'profile', profileStatus),
  ].filter(s => s.enabled)
  if (!sources.length) {
    if (!showWhenAbsent || !apiResources) return null
    return (
      <HomeCard title="GitOps" art="gitops" tone="quiet" status="Not found" calm calmText="No Argo CD, Flux or Sveltos in this cluster. When you install one, its sync or delivery status appears here." onNavigate={onNavigate} />
    )
  }
  const tools = [...new Set(sources.map(s => s.tool))]
  const single = tools.length === 1 ? gitOpsTools[tools[0]] : undefined
  const title = single ? `GitOps · ${single.title}` : 'GitOps'
  const noun = sources.length === 1 ? sources[0].noun : single?.noun ?? 'GitOps object'
  const what = new Intl.ListFormat('en', { type: 'disjunction' }).format(tools.map(tool => gitOpsTools[tool].objects))
  const sveltos = tools.includes('sveltos')
  const reading = single?.reading ?? (sveltos ? 'GitOps objects' : 'applications')
  const profileSources = sources.filter(s => s.tool === 'sveltos')
  const profiles = profileSources.flatMap(s => s.rows)
  const apps = sources.filter(s => s.tool !== 'sveltos').flatMap(s => s.rows)
  const rows = [...apps, ...profiles]
  const argoRows = sources.find(s => s.tool === 'argocd')?.rows ?? []
  const synced = argoRows.filter((r) => r.sync === 'Synced').length
  const outOfSync = argoRows.filter((r) => r.sync === 'OutOfSync').length
  const unknownHealth = rows.some(r => r.level === 'neutral' || r.level === 'unknown')
  const unhealthy = rows.filter((r) => r.level === 'unhealthy').length
  const degraded = rows.filter((r) => r.level === 'degraded' || r.level === 'alert').length
  // Uninstalling Sveltos can leave its CRDs and namespace behind. Without
  // profiles, a missing or unchecked controller holds nothing up.
  const noProfiles = profileSources.every(s => s.q.data?.length === 0 && !s.q.isError)
  const controllers = data.gitopsControllers?.controllers.filter(c => c.tool !== 'sveltos' || (sveltos && !(noProfiles && c.total === 0)))
  const crashing = controllers?.find(c => c.status === 'crashing')
  const controllerDown = controllers?.find(c => c.status === 'degraded' || c.status === 'pending')
  const bad = rows.filter(r => r.level !== 'healthy' && r.level !== 'neutral' && r.level !== 'unknown')
    .sort((a, b) => Number(b.level === 'unhealthy') - Number(a.level === 'unhealthy') || a.name.localeCompare(b.name) || a.id.localeCompare(b.id))
  const queries = sources.map(s => s.q)
  const neverLoaded = (q: typeof queries[number]) => q.isError && !q.data
  // A source whose list never loaded is named; the rest still count.
  const listNames = (matches: typeof sources) => {
    const split = matches.filter(s => s.tool === 'sveltos').length === 1 && profileSources.length === 2
    return [...new Set(matches.map(s => s.tool === 'sveltos' && split
      ? (s.kind === 'clusterprofiles' ? 'ClusterProfiles' : 'namespaced Profiles')
      : gitOpsTools[s.tool].title))]
  }
  const failedSources = listNames(sources.filter(s => neverLoaded(s.q)))
  const loaded = queries.every((q) => q.data || q.isError)
  // A crashing or stopped controller is news whether or not the lists loaded.
  if (queries.every(neverLoaded) && !crashing && !controllerDown) {
    return (
      <HomeCard title={title} art="gitops" tone="quiet" status="Couldn't check" onNavigate={onNavigate}>
        <div className="text-xs text-theme-text-secondary">Radar couldn’t read the {reading}, so this isn’t a health verdict.</div>
      </HomeCard>
    )
  }
  if (!loaded && !crashing && !controllerDown) {
    return (
      <HomeCard title={title} art="gitops" tone="quiet" onNavigate={onNavigate}>
        <div className="text-xs text-theme-text-tertiary">Reading {reading}…</div>
      </HomeCard>
    )
  }
  // A list that read only part of its scope, or that Radar's collection
  // narrowed, can't certify the rest; neither can a failed refresh. An older
  // Radar's unknown coverage is no evidence of a gap.
  const partlyRead = queries.some(q => q.isError || lowerBound(q.coverage))
  // Cached lists whose latest refresh failed are stale, not namespace gaps.
  const staleSources = listNames(sources.filter(s => s.q.isError && s.q.data))
  // Controllers Radar couldn't read can't vouch for the apps they reconcile.
  // Only the tools this card shows, including a controller namespace the
  // caller can't see, which stays unnamed.
  const unchecked = data.gitopsControllers?.uncheckedTools ?? []
  const uncheckedNamespaces = tools.filter(tool => unchecked.includes(tool) && !(tool === 'sveltos' && noProfiles)).map(tool => gitOpsTools[tool].namespace)
  const controllersUnread = uncheckedNamespaces.length
    ? (data.gitopsControllers?.unreadNamespaces ?? []).filter(ns => uncheckedNamespaces.includes(ns))
    : undefined
  const unreadResults = profiles.some(row => row.unread)
  const deliveryCounts = new Map<string, number>()
  for (const row of profiles) {
    if (!row.deliveryState || row.unread || (row.level !== 'neutral' && row.level !== 'unknown')) continue
    deliveryCounts.set(row.deliveryState, (deliveryCounts.get(row.deliveryState) ?? 0) + 1)
  }
  const deliveryNote = [...deliveryCounts].sort(([a], [b]) => a.localeCompare(b))
    .map(([state, n]) => `${n} ${state.toLowerCase()}`).join(' · ')
  const summary = profiles.length > 0 && apps.length > 0
    ? <>{pluralize(apps.length, argoRows.length === apps.length ? 'application' : 'object')} synced and healthy. {pluralize(profiles.length, 'profile')} delivered.</>
    : <><span className="font-medium text-theme-text-primary">{pluralize(rows.length, profiles.length ? 'profile' : noun)}</span> {profiles.length ? 'delivered.' : 'synced and healthy.'}</>
  const objects = single && single !== gitOpsTools.fluxcd ? single.reading : 'objects'
  // A complete read of only what the user may see doesn't say the cluster has none.
  const narrowedByAccess = queries.some((q) => q.coverage && q.coverage.status !== 'unknown' && !!q.coverage.narrowedBy?.includes('user_access'))
  if (rows.length === 0 && !partlyRead && !crashing && !controllerDown && !controllersUnread) {
    return (
      <HomeCard title={title} art="gitops" tone="quiet" status={namespaces.length ? 'None in the picked namespaces' : narrowedByAccess ? 'None you can see' : `No ${objects}`} calm calmText={namespaces.length ? `No ${what} in the picked namespaces.` : narrowedByAccess ? `No ${what} in the namespaces you can read.` : `No ${what} yet.`} onNavigate={onNavigate} />
    )
  }
  const complete = !unknownHealth && !partlyRead && !controllersUnread && !unreadResults
  const gaps = [
    failedSources.length && `${failedSources.join(' and ')} couldn’t be read`,
    staleSources.length && `${staleSources.join(' and ')} didn’t refresh`,
    partlyRead && !failedSources.length && !staleSources.length && 'some namespaces weren’t read',
    controllersUnread && `controller health not checked${controllersUnread.length ? ` (${controllersUnread.join(', ')})` : ''}`,
    unreadResults && 'some delivery results couldn’t be read',
  ].filter(Boolean).join(' · ')
  const count = pluralize(rows.length, single?.short ?? 'object')
  const missed = failedSources.length > 0 || unreadResults || queries.some(q => lowerBound(q.coverage))
  const status = bad.length ? needAttention(bad.length, missed) : rows.length ? count : 'None you can see'
  return (
    <HomeCard
      title={title}
      art="gitops"
      tone={crashing || unhealthy ? 'crit' : controllerDown || degraded || outOfSync ? 'warn' : rows.length && (!sveltos || complete) ? 'ok' : 'quiet'}
      status={crashing ? `${crashing.name} ${crashing.crashReason ?? 'crashing'}` : controllerDown ? `${controllerDown.name} ${controllerDown.total ? `${controllerDown.ready}/${controllerDown.total} ready` : 'not running'}` : status}
      calm={rows.length > 0 && bad.length === 0 && !crashing && !controllerDown && outOfSync === 0 && complete}
      partial={gaps || undefined}
      partialDetail={partlyRead && !failedSources.length && !staleSources.length ? unreadNamespacesText(queries.map(q => q.coverage)) : undefined}
      calmText={summary}
      onNavigate={onNavigate}
    >
      {/* Empty but not a complete read: the rest may be where Radar couldn't look. */}
      {rows.length === 0 && !crashing && !controllerDown && <div className="text-xs text-theme-text-secondary">No {what} in what Radar could read here.</div>}
      {rows.length > 0 && <div className="space-y-2">
        {argoRows.length > 0 && (
          <BarRow label="Sync" value={`${synced}/${argoRows.length}`} parts={[{ value: synced, tone: 'ok' }, { value: outOfSync, tone: 'warn' }, { value: argoRows.length - synced - outOfSync, tone: 'quiet' }]} />
        )}
        {apps.length > 0 && <GitOpsBar label="Health" rows={apps} />}
        {profiles.length > 0 && <GitOpsBar label="Delivery" rows={profiles} />}
      </div>}
      <div className="space-y-1 pt-3">
        {deliveryNote && <div className="text-xs text-theme-text-secondary">{deliveryNote}</div>}
        {bad.slice(0, 2).map((r) => (
          <AttentionLine key={r.id} tone={levelTone(r.level)} name={r.name} keepReason reason={r.text} />
        ))}
      </div>
    </HomeCard>
  )
}

function GitOpsBar({ label, rows }: { label: string; rows: GitOpsStatus[] }) {
  const healthy = rows.filter(r => r.level === 'healthy').length
  const degraded = rows.filter(r => r.level === 'degraded' || r.level === 'alert').length
  const unhealthy = rows.filter(r => r.level === 'unhealthy').length
  return <BarRow label={label} value={`${healthy}/${rows.length}`} parts={[
    { value: healthy, tone: 'ok' },
    { value: degraded, tone: 'warn' },
    { value: unhealthy, tone: 'crit' },
    { value: rows.length - healthy - degraded - unhealthy, tone: 'quiet' },
  ]} />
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

export function RolloutsCard({ namespaces, apiResources, onNavigateToKind }: { namespaces: string[]; apiResources?: APIResource[]; onNavigateToKind: (kind: string, group?: string) => void }) {
  const present = has(apiResources, 'argoproj.io', 'rollouts')
  const { data: rollouts, coverage, isError } = useResources<any>('rollouts', namespaces, 'argoproj.io', { enabled: present })
  const partlyRead = isError || lowerBound(coverage)
  if (!present) return null
  if (!rollouts?.length) return partlyRead ? <UncheckedCard failed={isError} title="Argo Rollouts" art="rollouts" what="Rollouts" detail={unreadNamespacesText([coverage])} onNavigate={() => onNavigateToKind('rollouts', 'argoproj.io')} /> : null
  // The shared activity rule also catches a change the controller hasn't picked
  // up yet, while the phase still reads Healthy.
  const moving = rollouts.filter((r) => ['Progressing', 'Paused'].includes(r.status?.phase) || getWorkloadRolloutActivity(r, 'rollout').active)
  // Stalled covers what Issues reports too: a passed progress deadline, an abort, an invalid spec.
  const degraded = rollouts.filter((r) => getRolloutStatus(r).level === 'unhealthy' || r.status?.phase === 'Degraded' || getWorkloadRolloutActivity(r, 'rollout').phase === 'stalled')
  const paused = rollouts.filter((r) => r.status?.phase === 'Paused')
  const unreported = rollouts.filter((r) => !r.status?.phase)
  return (
    <HomeCard
      title="Argo Rollouts"
      art="rollouts"
      tone={degraded.length ? 'crit' : moving.length ? 'info' : 'ok'}
      status={degraded.length ? `${degraded.length} degraded` : moving.length ? `${moving.length} in progress` : `${rollouts.length} rollouts`}
      calm={moving.length === 0 && degraded.length === 0 && unreported.length === 0 && !partlyRead}
      partial={isError ? 'Argo Rollouts didn’t refresh' : partlyRead ? 'some namespaces weren’t read' : unreported.length ? `${unreported.length} report no phase yet` : undefined}
      partialDetail={partlyRead && !isError ? unreadNamespacesText([coverage]) : undefined}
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
                <span className="text-theme-text-secondary">{isDegraded ? r.status?.message || getWorkloadRolloutActivity(r, 'rollout').detail || 'degraded' : blueGreen ? (r.status?.phase === 'Paused' ? 'blue-green: waiting to promote' : 'blue-green: preview starting') : steps.length ? `step ${Math.min(index + 1, steps.length)} of ${steps.length}` : r.status?.phase || 'applying change'}{weight !== undefined ? ` · set to ${weight}% traffic` : ''}</span>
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
    </HomeCard>
  )
}

// ── CloudNativePG ────────────────────────────────────────────────────────────

export function PostgresCard({ namespaces, apiResources }: { namespaces: string[]; apiResources?: APIResource[] }) {
  const navigate = useWorkspaceNavigate()
  const present = cnpgDiscovered(apiResources)
  const { fleet, query } = useCNPGFleet(namespaces, present, false)
  if (!present) return null
  // An older Radar without the workspace has nothing to say here; a failed read does.
  if (!fleet) return query.isError && !isRadarFeatureUnsupported(query.error) ? <UncheckedCard failed title="Postgres" art="cnpg" what="Postgres clusters" onNavigate={() => navigate('/cnpg')} /> : null
  if (fleet.rows.length === 0) {
    // Only the Cluster read decides; other kinds still loading say nothing about clusters.
    const clusters = query.data?.coverage.clusters?.state ?? 'uncached'
    if (clusters === 'error') return <UncheckedCard failed title="Postgres" art="cnpg" what="Postgres clusters" onNavigate={() => navigate('/cnpg')} />
    return clusters === 'partial' || clusters === 'denied' || clusters === 'uncached' ? <UncheckedCard title="Postgres" art="cnpg" what="Postgres clusters" onNavigate={() => navigate('/cnpg')} /> : null
  }
  const attention = fleet.rows.filter((r) => r.attention)
  const protection = fleet.categoryCounts.protection
  const incomplete = fleet.incompleteKinds.length ? `${fleet.incompleteKinds.join(', ')} not fully read` : undefined
  // Unreported readiness isn't ready: it keeps the card from its all-clear.
  const short = (r: CNPGFleetRow) => r.readinessContradicted || r.instances.ready === null || r.instances.ready < (r.instances.desired ?? 0)
  const notReady = fleet.rows.filter((r) => !r.hibernated && short(r))
  return (
    <HomeCard
      title="Postgres"
      art="cnpg"
      tone={attention.some((r) => r.problems.some((p) => p.severity === 'critical')) ? 'crit' : attention.length ? 'warn' : 'ok'}
      status={attention.length ? needAttention(fleet.attentionCount) : `${fleet.rows.length} ${fleet.rows.length === 1 ? 'cluster' : 'clusters'}`}
      calm={attention.length === 0 && notReady.length === 0}
      // Cached clusters whose latest refresh failed can't certify the present.
      partial={query.isError ? 'Postgres didn’t refresh' : incomplete}
      calmText={fleet.rows.every((r) => r.hibernated) ? 'All clusters hibernated; no backup or archiving failures reported.' : 'All running instances ready; no backup or archiving failures reported.'}
      onNavigate={() => navigate('/cnpg')}
    >
      <div className="space-y-1.5">
        {[...attention, ...fleet.rows.filter((r) => !r.attention)].slice(0, 4).map((r) => {
          // The Pods' own count when the operator's status claims more.
          const shown = cnpgReadyInstances(r)
          return (
            <div key={r.key} className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 text-xs">
              <span className="truncate font-medium text-theme-text-primary">{r.name}</span>
              <span className={clsx('text-[11px] tabular-nums', !r.hibernated && r.instances.ready !== null && short(r) ? 'text-red-600 dark:text-red-400' : 'text-theme-text-tertiary')}>
                {r.hibernated ? 'hibernated' : r.instances.ready === null ? 'readiness not reported' : `${shown.text} instances ready`}
              </span>
                      <span className={clsx('col-span-2 truncate text-[11px]', r.problems.some((p) => p.severity === 'critical') ? 'text-red-600 dark:text-red-400' : r.attention ? 'text-amber-600 dark:text-amber-400' : 'text-theme-text-tertiary')}>
                {r.attention ? r.problems[0]?.title ?? r.protection.summary.text : r.protection.summary.text}
              </span>
            </div>
          )
        })}
      </div>
      {protection > 0 && <div className="mt-auto pt-2 text-xs text-theme-text-tertiary">{protection} with backup or archiving problems</div>}
    </HomeCard>
  )
}

// ── Velero ───────────────────────────────────────────────────────────────────

const LATE_STATES = new Set(['late', 'probablyLate', 'lateOrHeld', 'held', 'rejected', 'cannotRun'])
// The states in which Velero's model says a schedule is running when it should.
const ON_TIME_STATES = new Set(['onSchedule', 'due', 'alwaysDue'])

export function BackupsCard({ apiResources }: { apiResources?: APIResource[] }) {
  const navigate = useWorkspaceNavigate()
  const present = veleroDiscovered(apiResources)
  const { data, isError, error } = useVeleroWorkspace({ enabled: present })
  if (!present) return null
  if (!data) return isError && !isRadarFeatureUnsupported(error) ? <UncheckedCard failed title="Backups" art="velero" what="Velero’s schedules and backups" onNavigate={() => navigate('/velero')} /> : null
  if (!data.installed) return null
  const attention = veleroAttentionCount(data)
  if (data.schedules.length === 0) {
    if (attention.lowerBound && !attention.count) return <UncheckedCard title="Backups" art="velero" what="Velero schedules" onNavigate={() => navigate('/velero')} />
    // No schedules, but Velero itself or a one-off run can still need a look.
    return attention.count ? <HomeCard title="Backups" art="velero" tone="warn" status={needAttention(attention.count, attention.lowerBound)} partial={attention.lowerBound ? 'some Velero data couldn’t be read' : undefined} onNavigate={() => navigate('/velero')} /> : null
  }
  const newestGood = data.schedules
    .map((s) => s.runs.newestCompleted?.completed)
    .filter((t): t is string => !!t)
    .sort()
    .at(-1)
  const failedNewest = data.schedules.filter((s) => s.runs.newest && /Failed/.test(s.runs.newest.phase ?? ''))
  // Broken schedules come first, so the rows show what the status counts.
  const scheduleRank = (s: (typeof data.schedules)[number]) => (failedNewest.includes(s) ? 0 : s.attention || LATE_STATES.has(s.state) ? 1 : s.state === 'paused' ? 2 : 3)
  const n = attention.count ?? 0
  const paused = data.schedules.filter((s) => s.state === 'paused').length
  // "On time" needs a positive verdict for each schedule, not only the absence of a problem.
  const unassessed = data.schedules.filter((s) => s.state !== 'paused' && !s.attention && !LATE_STATES.has(s.state) && !ON_TIME_STATES.has(s.state)).length
  // A schedule whose Backups weren't read has unknown runs, not missing ones.
  const runsUnread = data.schedules.filter((s) => s.runs.read === 'unknown').length
  // Read, active and never completed: the row says "no good run", so the card can't be calm.
  const neverGood = data.schedules.filter((s) => s.state !== 'paused' && s.runs.read !== 'unknown' && !s.runs.newestCompleted?.completed).length
  return (
    <HomeCard
      title="Backups"
      art="velero"
      tone={failedNewest.length ? 'crit' : n ? 'warn' : 'ok'}
      status={n ? needAttention(n, attention.lowerBound) : unassessed ? `${unassessed} with timing unknown` : newestGood ? `Last good ${ago(newestGood)} ago` : undefined}
      calm={n === 0 && failedNewest.length === 0 && paused === 0 && unassessed === 0 && runsUnread === 0 && neverGood === 0}
      // Cached schedules whose latest refresh failed can't certify the present.
      partial={isError ? 'Velero didn’t refresh' : attention.lowerBound ? "some Velero data couldn’t be read" : runsUnread ? `backups weren’t read for ${runsUnread} ${runsUnread === 1 ? 'schedule' : 'schedules'}` : undefined}
      calmText={<><span className="font-medium text-theme-text-primary">{data.schedules.length} schedules</span> on time{newestGood ? `; the last good backup finished ${ago(newestGood)} ago.` : '.'}</>}
      onNavigate={() => navigate('/velero')}
    >
      <div className="space-y-1.5">
        {[...data.schedules].sort((a, b) => scheduleRank(a) - scheduleRank(b)).slice(0, 4).map((s) => {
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
                {failed ? `${s.runs.newest?.phase}` : s.state === 'paused' ? 'paused' : s.runs.read === 'unknown' ? 'runs not read' : last ? `${ago(last)} ago` : 'no good run'}
              </span>
            </div>
          )
        })}
      </div>
      {data.schedules.length > 4 && <div className="mt-auto pt-2 text-xs text-theme-text-tertiary">+{data.schedules.length - 4} more schedules</div>}
    </HomeCard>
  )
}

// ── AI agents (Agent Substrate, Agent Sandbox, kagent) ────────────────────────

export function AgentsCard({ namespaces, apiResources }: { namespaces: string[]; apiResources?: APIResource[] }) {
  const navigate = useWorkspaceNavigate()
  const sub = substrateDiscovered(apiResources)
  const box = agentSandboxDiscovered(apiResources)
  const kag = kagentAgentsServed(apiResources)
  const substrateQ = useSubstrateWorkspace(sub, { pollMs: 60_000 })
  const sandboxQ = useAgentSandboxWorkspace(namespaces, { enabled: box })
  const kagentQ = useKagentWorkspace(namespaces, kag)
  const kagentSupport = useRadarFeature('kagentWorkspace').support
  const { data: substrate } = substrateQ
  const { data: sandbox } = sandboxQ
  const { data: kagent } = kagentQ
  if (!sub && !box && !kag) return null
  // Not loaded yet is not "not read": only a failed query is a gap.
  const unread = (on: boolean, q: { data?: unknown; isError: boolean; error: unknown }) => on && !q.data && q.isError && !isRadarFeatureUnsupported(q.error)
  const tooOld = (on: boolean, q: { data?: unknown; error: unknown }) => on && !q.data && isRadarFeatureUnsupported(q.error)
  const kagentTooOld = kag && !kagent && (kagentSupport === 'unsupported' || isRadarFeatureUnsupported(kagentQ.error))
  const pending = (on: boolean, q: { data?: unknown; isError: boolean }) => on && !q.data && !q.isError
  // Cached data whose latest refresh failed is stale: it can't certify the present.
  const stale = (on: boolean, q: { data?: unknown; isError: boolean }) => on && !!q.data && q.isError
  // A source still loading holds the verdict: the ones read so far can't clear it.
  const reading = [
    pending(sub, substrateQ) && 'Agent Substrate',
    pending(box, sandboxQ) && 'Agent Sandbox',
    pending(kag, kagentQ) && !kagentTooOld && 'kagent',
  ].filter(Boolean) as string[]
  const rows: { key: string; label: string; path: string; figures: string; problem?: string; tone: CardTone }[] = []
  if (sub && substrate) {
    const a = substrate.summary.actors
    const w = substrate.summary.workers
    const crit = substrate.needsAttention.some((x) => x.severity === 'critical')
    rows.push({
      key: 'substrate', label: 'Agent Substrate', path: '/substrate',
      figures: [a && `${a.total} actors`, w && `${w.active}/${w.total} workers`].filter(Boolean).join(' · '),
      problem: substrate.needsAttention.length ? `${needAttention(substrate.needsAttention.length)}${a?.crashed ? ` · ${a.crashed} crashed` : ''}` : undefined,
      tone: crit ? 'crit' : substrate.needsAttention.length ? 'warn' : 'ok',
    })
  }
  if (box && sandbox) {
    const s = sandbox.counts.sandboxes
    rows.push({
      key: 'sandbox', label: 'Agent Sandbox', path: '/agent-sandbox',
      figures: s ? `${s.running} running of ${s.total}` : '',
      problem: sandbox.attentionTotal ? `${needAttention(sandbox.attentionTotal)}${s?.unschedulable ? ` · ${s.unschedulable} unschedulable` : ''}` : undefined,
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
    unread(sub, substrateQ) && 'Agent Substrate not read',
    unread(box, sandboxQ) && 'Agent Sandbox not read',
    unread(kag, kagentQ) && 'kagent not read',
    tooOld(sub, substrateQ) && 'Agent Substrate needs a newer Radar',
    tooOld(box, sandboxQ) && 'Agent Sandbox needs a newer Radar',
    kagentTooOld && 'kagent needs a newer Radar',
    stale(sub, substrateQ) && 'Agent Substrate didn’t refresh',
    stale(box, sandboxQ) && 'Agent Sandbox didn’t refresh',
    stale(kag, kagentQ) && 'kagent didn’t refresh',
    sub && substrate && substrate.apiTier.state !== 'connected' && "Agent Substrate’s API isn’t connected",
    sub && substrate && substrate.checks.some((c) => !c.ran) && "some Agent Substrate checks didn’t run",
    // A check that ran over a partial list can't clear what it didn't see.
    sub && substrate && substrate.apiTier.state === 'connected' && (['actors', 'workers', 'templates'] as const).some((k) => substrate.coverage[k] && substrate.coverage[k]!.state !== 'full') && "some Agent Substrate objects weren’t read",
    sub && substrate && substrate.coverage.pools.state !== 'full' && "some WorkerPools weren’t read",
    box && sandbox && (!sandbox.attentionComplete || sandbox.counts.sandboxes?.lowerBound) && "some sandboxes weren’t read",
    kag && kagent && (kagent.counts.findings.lowerBound || kagent.counts.agents.lowerBound) && "some kagent objects weren’t read",
  ].filter(Boolean) as string[]
  // Nothing read and something failed: no verdict either way.
  const unchecked = rows.length === 0 && gaps.length > 0
  const worst: CardTone = bad.some((r) => r.tone === 'crit') ? 'crit' : bad.length ? 'warn' : unchecked ? 'quiet' : 'ok'
  const only = rows.length === 1 ? rows[0] : undefined
  const loading = rows.length === 0 && gaps.length === 0
  const partial = [...gaps, ...(rows.length && reading.length ? [`reading ${reading.join(', ')}…`] : [])]
  return (
    <HomeCard
      title={only?.label ?? 'AI agents'}
      art="agents"
      tone={worst}
      status={bad.length ? (only ? only.problem : needAttention(bad.length)) : unchecked ? 'Couldn’t check' : undefined}
      calm={rows.length > 0 && bad.length === 0}
      partial={partial.length ? partial.join('; ') : undefined}
      calmText={<>{rows.map((r) => <div key={r.key}><span className="font-medium text-theme-text-primary">{r.label}</span> · {r.figures}</div>)}<div className="text-theme-text-tertiary">Nothing needs attention.</div></>}
      onNavigate={() => navigate((bad[0] ?? rows[0])?.path ?? (sub ? '/substrate' : box ? '/agent-sandbox' : '/kagent'))}
    >
      {loading && <div className="text-xs text-theme-text-tertiary">Reading {reading.join(', ') || 'agent workspaces'}…</div>}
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
    </HomeCard>
  )
}

// ── Cost ─────────────────────────────────────────────────────────────────────

export function CostCard({ namespaces, onNavigate }: { namespaces: string[]; onNavigate: () => void }) {
  const { data } = useOpenCostSummary(true, namespaces)
  // Costs withheld in a shared metrics store say why; any other unavailable
  // answer leaves the card out.
  const withheld = costWithheldScope(data)
  if (withheld) {
    return (
      <HomeCard title="Cost" art="cost" tone="warn" status="Withheld" onNavigate={onNavigate}>
        <ClusterScopeNote scope={withheld} title="Costs withheld for this cluster" />
      </HomeCard>
    )
  }
  if (!data?.available || data.totalHourlyCost === undefined) return null
  const currency = data.currency ?? DEFAULT_COST_CURRENCY
  const hourly = data.totalHourlyCost
  const idle = data.totalIdleCost !== undefined && hourly ? (data.totalIdleCost / hourly) * 100 : undefined
  const top = [...(data.namespaces ?? [])].sort((a, b) => b.hourlyCost - a.hourlyCost).slice(0, 3)
  const maxNs = Math.max(0.0001, ...top.map((n) => n.hourlyCost))
  return (
    <HomeCard title="Cost" art="cost" tone="quiet" status={`${formatProjectedMonthlyRate(hourly, currency)} at today's rate`} onNavigate={onNavigate}>
      <div className="flex flex-wrap gap-x-6 gap-y-3">
        <Figure value={formatProjectedDailyCost(hourly, currency)} label="per day" />
        {idle !== undefined && !data.efficiencyUnavailable && <Figure value={`${Math.round(idle)}%`} label="idle" tone={idle > 40 ? 'warn' : undefined} />}
      </div>
      <div className="mt-3 space-y-1">
        {top.map((n) => (
          <div key={n.name} className="grid grid-cols-[minmax(0,96px)_1fr_auto] items-center gap-3 text-xs">
            <span className="truncate text-theme-text-secondary">{n.name}</span>
            <div className="h-1.5 rounded-full bg-theme-elevated"><div className="h-full rounded-full bg-theme-text-tertiary/60" style={{ width: `${(n.hourlyCost / maxNs) * 100}%` }} /></div>
            <span className="num tabular-nums text-theme-text-primary">{formatProjectedDailyRate(n.hourlyCost, currency)}</span>
          </div>
        ))}
      </div>
    </HomeCard>
  )
}

// ── Checks, vulnerabilities, certificates ───────────────────────────────────────


// Workloads the coverage figure leaves out, so "all covered" isn't read as every workload.
function npNotCounted(np: DashboardNetworkPolicyCoverage) {
  const parts = [
    np.ignoredNamespaceWorkloads && `${formatCount(np.ignoredNamespaceWorkloads)} in namespaces ignored in Checks settings`,
    np.hostNetworkWorkloads && `${formatCount(np.hostNetworkWorkloads)} on the host network, where network policies may not apply`,
  ].filter(Boolean)
  return parts.length ? ` Not counted: ${parts.join('; ')}.` : ''
}

export function ChecksCard({ data, onNavigate, onOpenCheck }: { data: DashboardResponse; onNavigate: () => void; onOpenCheck?: (checkID: string) => void }) {
  const a = data.audit
  if (!a) return null
  const np = data.networkPolicyCoverage
  const missing = missingInputsToShow(a)
  // An all-clear needs something checked and every input read.
  const verdict = a.danger ? `${formatCount(a.danger)} high` : a.warning ? `${formatCount(a.warning)} medium` : missing.length ? 'Partly checked' : a.passing ? 'All passing' : 'Nothing checked yet'
  // A standing backlog, not breakage: the frame stays neutral so red keeps meaning "broken now"; the figures carry the colour.
  const cats = Object.entries(a.categories).filter(([, c]) => c.danger + c.warning > 0).sort(([, x], [, y]) => y.danger - x.danger || y.warning - x.warning).slice(0, 3)
  return (
    <HomeCard title="Best practices" art="checks" tone={verdict === 'All passing' ? 'ok' : 'quiet'} status={verdict} partial={missing.length ? `${missing.join(', ')} not read` : undefined} onNavigate={onNavigate} linkedBody={!!onOpenCheck}>
      {/* Orange for High, as the Checks page colours it; red is for Critical, which these checks don't raise. */}
      <SplitBar parts={[{ value: a.danger, tone: 'alert' }, { value: a.warning, tone: 'warn' }, { value: a.passing, tone: 'ok' }]} />
      <div className="mt-3 flex flex-wrap gap-x-6 gap-y-3">
        <Figure value={a.danger} label="high" tone={a.danger ? 'alert' : undefined} />
        <Figure value={a.warning} label="medium" tone={a.warning ? 'warn' : undefined} />
        <Figure value={a.passing} label="passing" />
      </div>
      <div className="space-y-0.5 pt-3">
        {cats.map(([name, c]) => (
          <div key={name} className="flex justify-between gap-3 text-xs">
            <span className="whitespace-nowrap text-theme-text-secondary">{name}</span>
            <Tooltip content={`${formatCount(c.danger)} high · ${formatCount(c.warning)} medium · ${formatCount(c.passing)} passing`} wrapperClassName="min-w-0">
              <span className="truncate tabular-nums text-theme-text-tertiary">{[c.danger && `${formatCompactCount(c.danger, 1000)} high`, c.warning && `${formatCompactCount(c.warning, 1000)} medium`].filter(Boolean).join(' · ')}</span>
            </Tooltip>
          </div>
        ))}
        {/* One line, not a card: coverage moves when someone writes policies. It includes Cilium and Calico, so the audit link below is a separate, narrower action. */}
        {np && (np.totalWorkloads > 0 || !!np.ignoredNamespaceWorkloads || !!np.hostNetworkWorkloads) && (
          <div className="flex justify-between gap-3 text-xs">
            <span className="whitespace-nowrap text-theme-text-secondary">Network policy</span>
            <Tooltip content={`${formatCount(np.coveredWorkloads)} of ${formatCount(np.totalWorkloads)} workloads are matched by an enforced network policy${np.coveredWorkloadsIfStaged !== undefined && np.coveredWorkloadsIfStaged !== np.coveredWorkloads ? `; ${formatCount(np.coveredWorkloadsIfStaged)} would be once the staged policy changes apply` : ''}.${npNotCounted(np)}`} wrapperClassName="min-w-0">
              <span className="truncate tabular-nums text-theme-text-tertiary">
                {np.totalWorkloads === 0 ? 'no workloads assessed' : `${formatCompactCount(np.coveredWorkloads, 1000)} of ${formatCompactCount(np.totalWorkloads, 1000)} covered`}
                {/* Staged changes can take protection away; the projected figure stays visible when it differs. */}
                {np.coveredWorkloadsIfStaged !== undefined && np.coveredWorkloadsIfStaged !== np.coveredWorkloads && ` · ${formatCompactCount(np.coveredWorkloadsIfStaged, 1000)} after staged`}
              </span>
            </Tooltip>
          </div>
        )}
        {onOpenCheck && np && (
          <Tooltip content="Checks only Kubernetes NetworkPolicies, not Cilium or Calico policies" wrapperClassName="mt-1 self-start">
            <button
              type="button"
              aria-label="Show workloads not selected by a Kubernetes NetworkPolicy"
              onClick={() => onOpenCheck('networkPolicyMissing')}
              className="rounded text-left text-xs font-medium text-accent hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent"
            >
              Kubernetes NetworkPolicy gaps
            </button>
          </Tooltip>
        )}
      </div>
    </HomeCard>
  )
}

export function VulnerabilitiesCard({ row }: { row?: AuditCardVulnerabilities }) {
  if (!row) return null
  if (row.readFailed) {
    return <HomeCard title="Vulnerabilities" art="vulnerabilities" tone="quiet" status="Couldn't check" partial="the scan reports couldn't be read" onNavigate={row.onNavigate} />
  }
  if (row.certainty === 'unknown') {
    return <HomeCard title="Vulnerabilities" art="vulnerabilities" tone="quiet" status="No reports yet" calm calmText="Radar has no scan report it can read for the running images yet, so there’s nothing to count." onNavigate={row.onNavigate} />
  }
  const lb = row.certainty === 'lower_bound' ? '≥' : ''
  // Like Best practices, a backlog: a neutral frame, coloured figures.
  return (
    <HomeCard
      title="Vulnerabilities"
      art="vulnerabilities"
      tone={row.imagesWithCritical || row.fixableCriticalHigh ? 'quiet' : 'ok'}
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
    </HomeCard>
  )
}

export function CertificatesCard({ data, onNavigate }: { data: DashboardResponse; onNavigate: () => void }) {
  const health = data.certificateHealth
  const c = health?.onlyProtectedUnread ? { ...health, partial: false, unread: false } : health
  const secretsUnchecked = (data.resourceCounts?.accessUnchecked ?? []).includes('secrets')
  // Unread here means no TLS Secret and no cert-manager Certificate was readable.
  const inLine = useUnreadArea(c?.unread && !secretsUnchecked ? { title: 'Certificates', why: 'TLS Secrets can’t be read here, and Radar found no cert-manager Certificate with an expiry to stand in for them.' } : undefined)
  if (inLine) return null
  if (!c || (c.total === 0 && !c.partial && !c.unread)) return null
  if (c.unread) {
    return (
      <HomeCard title="Certificates" art="certificates" tone="quiet" status="Couldn't check" onNavigate={onNavigate}>
        <div className="text-xs text-theme-text-secondary">{secretsUnchecked ? 'Access to Secrets couldn’t be checked here, so certificates aren’t checked.' : 'Secrets can’t be listed here, so certificates aren’t checked.'}</div>
      </HomeCard>
    )
  }
  // Nothing found in a partial read is not "no certificates".
  if (c.total === 0) {
    return (
      <HomeCard title="Certificates" art="certificates" tone="quiet" partial={secretsUnchecked ? 'access to Secrets couldn’t be checked everywhere' : 'Secrets weren’t read in every namespace'} onNavigate={onNavigate}>
        <div className="text-xs text-theme-text-secondary">No TLS certificates in the Secrets Radar could read, so this isn’t a verdict for the rest.</div>
      </HomeCard>
    )
  }
  const bad = c.expired + c.critical
  // Red for what's broken now, orange for what breaks within a week; the figures keep their own colours.
  return (
    <HomeCard
      title="Certificates"
      art="certificates"
      tone={c.expired ? 'crit' : c.critical ? 'alert' : c.warning ? 'warn' : 'ok'}
      status={c.expired ? `${c.expired} expired` : c.critical ? `${c.critical} expire within a week` : c.warning ? `${c.warning} expiring` : undefined}
      calm={bad === 0 && c.warning === 0 && !c.partial}
      partial={c.partial ? (c.certManager ? 'other TLS Secrets weren’t read' : secretsUnchecked ? 'access to Secrets couldn’t be checked everywhere' : 'Secrets weren’t read in every namespace') : undefined}
      calmText={<><span className="font-medium text-theme-text-primary">{c.total} certificates</span>, none expiring soon.</>}
      onNavigate={onNavigate}
    >
      <Tooltip content={soonestTip(c.soonest)} wrapperClassName="!block">
        <SplitBar parts={[{ value: c.expired, tone: 'crit' }, { value: c.critical, tone: 'alert' }, { value: c.warning, tone: 'warn' }, { value: c.healthy, tone: 'ok' }]} />
      </Tooltip>
      <div className="mt-3 flex flex-wrap gap-x-6 gap-y-3">
        <Figure value={c.expired} label="expired" tone={c.expired ? 'crit' : undefined} tip={soonestTip(c.soonest)} />
        <Figure value={c.critical} label="≤ 7 days" tone={c.critical ? 'alert' : undefined} tip={soonestTip(c.soonest)} />
        <Figure value={c.warning} label="≤ 30 days" tone={c.warning ? 'warn' : undefined} tip={soonestTip(c.soonest)} />
      </div>
      <div className="mt-auto pt-2 text-xs text-theme-text-tertiary">{c.certManager === c.total ? `${formatCount(c.total)} cert-manager certificates` : `${formatCount(c.total)} TLS certificates Radar could read${c.certManager ? `, ${formatCount(c.certManager)} from cert-manager` : ''}`}</div>
    </HomeCard>
  )
}

function soonestTip(soonest?: { namespace: string; name: string; daysLeft: number }[]): ReactNode {
  if (!soonest?.length) return undefined
  return (
    <div className="space-y-0.5">
      <div className="text-theme-text-tertiary">Expiring first</div>
      {soonest.map((s) => (
        <div key={`${s.namespace}/${s.name}`} className="flex justify-between gap-4">
          <span>{s.name} <span className="text-theme-text-tertiary">{s.namespace}</span></span>
          <span className="tabular-nums">{s.daysLeft < 0 ? `expired ${-s.daysLeft}d ago` : s.daysLeft === 0 ? 'today' : `${s.daysLeft}d`}</span>
        </div>
      ))}
    </div>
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
  // Requests and usage both cluster-wide, or the difference means nothing. A
  // Radar that omits requestsNamespaces for a narrowed read predates nodePools,
  // so nodePools is what makes the omission mean "the whole cluster".
  // Usage must cover every node too: metrics-server can answer for some nodes
  // only, and the missing ones' requests would read as idle. A pool has a usage
  // figure once any of its nodes was sampled, so the cluster-wide counts of
  // unsampled nodes below are what rule out a partial figure.
  const pools = data.nodePools
  const poolsReported = !!pools && pools.pools.every((p) => p.cpuUsageMillis !== undefined)
  // Unknown requests are zeros on the wire, and usage that left nodes out would overstate the idle figure.
  const idle = m?.cpu && m.usageAvailable && poolsReported && !m.requestsNamespaces && !m.requestsUnavailable && !m.requestsLoading && !m.requestsFailed && !m.usageUnreportedNodes && !m.usageMissingNodes ? Math.max(0, m.cpu.requestsMillis - m.cpu.usageMillis) / 1000 : undefined
  return (
    <HomeCard title="Rightsizing" art="cost" tone="info" status="From Prometheus" onNavigate={open}>
      {idle !== undefined && idle >= 0.5 && (
        <div className="flex items-baseline gap-2">
          <span className="num text-2xl font-semibold leading-none tabular-nums text-theme-text-primary">{idle < 10 ? idle.toFixed(1) : formatCount(Math.round(idle))}</span>
          <span className="text-xs leading-snug text-theme-text-secondary">CPU cores requested but not in use right now</span>
        </div>
      )}
      <p className="mt-2.5 text-xs leading-snug text-theme-text-secondary">Compare each workload’s requests with what it used, and get values to set. Runs when you start it.</p>
    </HomeCard>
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
    <HomeCard className="home-showcase" linkedBody title="Also in Radar" tone="quiet" onNavigate={features[0].open}>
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
    </HomeCard>
  )
}
