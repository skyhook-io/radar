import { formatBytes } from '@skyhook-io/k8s-ui/utils/format'
import type { AggregatedFlow, TrafficFlow, TrafficPortSource, TrafficWarningKind } from '../../types'
import type { TrafficEndpointPair, TrafficEndpointRef, TrafficMatch } from '../../api/traffic'
import type { TrafficGraphSelection } from './TrafficGraph'

/**
 * Does a flow fall into one of the selected HTTP status ranges?
 *
 * Shared by the graph's aggregated filter and the flow list's per-row filter.
 * They read different fields — one has a bucket histogram and an error count, the
 * other a single status code and an error rate — but the rule has to be the same,
 * and keeping it in one place is what stops the two from drifting apart.
 *
 * `hasErrors` exists because a rate-based source (Beyla, Istio) measures a 5xx
 * rate rather than observing individual responses. It has no status code to offer
 * and no bucket to match, so a filter that insists on one hides precisely the
 * traffic the user asked to see.
 *
 * @param ranges  selected buckets, e.g. {"2xx", "5xx"}; empty means no filtering
 * @param buckets buckets this flow actually reports
 * @param hasErrors whether the flow carries a non-zero error signal
 */
export function matchesStatusRanges(
  ranges: Set<string>,
  buckets: string[],
  hasErrors: boolean
): boolean {
  if (ranges.size === 0) return true
  if (ranges.has('5xx') && hasErrors) return true
  return buckets.some(b => ranges.has(b))
}

/** Buckets an aggregated flow reports, from its status histogram. */
export function bucketsFromCounts(counts: Record<string, number> | undefined): string[] {
  if (!counts) return []
  return Object.keys(counts).filter(k => (counts[k] ?? 0) > 0)
}

/** The single bucket a raw flow reports, if it carries a status code at all. */
export function bucketsFromStatus(httpStatus: number | undefined): string[] {
  if (!httpStatus) return []
  return [`${Math.floor(httpStatus / 100)}xx`]
}

/**
 * Does this source measure rates rather than counting individual events?
 *
 * Beyla and Istio read counters out of Prometheus, so what they report per edge is
 * a per-second rate: "connections" is really requests per second, and the error
 * count is errors per second. Hubble observes individual flows and reports genuine
 * counts; Caretta reports no count at all (see reportsVolumeCounts). The
 * distinction changes units, labels and the sensible scale of a volume filter, so
 * it lives in one place rather than being re-derived wherever it is needed.
 */
export function isRateBasedSource(source: string | undefined): boolean {
  return source === 'istio' || source === 'beyla'
}

/** Sources that never record HTTP or DNS: they see connections only. Hubble is
 *  not one of them, because it records HTTP whenever an L7 policy asks for it. */
export function sourceNeverRecordsL7(source: string | undefined): boolean {
  return source === 'calico' || source === 'caretta'
}

/** Whether any edge carries HTTP, gRPC or DNS detail. */
export function flowsHaveL7(flows: AggregatedFlow[] | undefined): boolean {
  return flows?.some(f => f.l7Protocol || f.topHTTPPaths || f.topDNSQueries) ?? false
}

/**
 * Does this source report a per-edge count or rate at all? Caretta reports only the
 * bytes moved in the window, so its edges carry a zero count that must be neither
 * printed nor filtered on.
 */
export function reportsVolumeCounts(source: string | undefined): boolean {
  return source !== 'caretta'
}

/**
 * The request and 5xx rates of an edge from a rate-based source, unrounded.
 *
 * requestCount / errorCount carry the same figures rounded with a floor of one,
 * which keeps a trickle visible but makes their ratio meaningless at low rates:
 * 0.3 req/s with 0.01 err/s rounds to one of each, a 100% error rate. The counts
 * are only read when the rates are absent — Radar Hub renders clusters whose
 * Radar predates requestRate / errorRate, and for those they are all there is.
 */
export function requestRateOf(flow: Pick<AggregatedFlow, 'requestRate' | 'requestCount'>): number {
  return flow.requestRate ?? flow.requestCount ?? 0
}
export function errorRateOf(flow: Pick<AggregatedFlow, 'errorRate' | 'errorCount'>): number {
  return flow.errorRate ?? flow.errorCount ?? 0
}

/**
 * An edge's protocol as "application / transport", or one name when the two
 * are the same: a mesh source reports HTTP as both, and "HTTP / HTTP" reads as
 * two protocols.
 */
export function protocolLabel(l7Protocol: string | undefined, protocol: string): string {
  if (!l7Protocol || l7Protocol.toLowerCase() === protocol.toLowerCase()) return l7Protocol || protocol
  return `${l7Protocol} / ${protocol}`
}

export function protocolName(protocol: string): string {
  return protocol.toLowerCase() === 'grpc' ? 'gRPC' : protocol.toUpperCase() || 'Unknown'
}

export interface ProtocolData {
  protocol: string | null
  sent: number
  recv: number
}

type ByteFigures = Pick<AggregatedFlow, 'bytesByProtocol' | 'bytesSent' | 'bytesRecv'>

const transportProtocols = new Set(['tcp', 'udp', 'icmp', 'icmpv6', 'sctp'])

export function isPayloadProtocol(protocol: string): boolean {
  return !transportProtocols.has(protocol.toLowerCase())
}

/** The protocols an edge's traffic was observed on, payload protocols first,
 *  whether or not they carried byte figures. */
export function protocolsOf(flow: Pick<AggregatedFlow, 'bytesByProtocol'>): string[] {
  return Object.keys(flow.bytesByProtocol ?? {})
    .sort((a, b) => Number(isPayloadProtocol(b)) - Number(isPayloadProtocol(a)) || a.localeCompare(b))
}

/** An edge's Data per protocol, payload protocols first. Only protocols that
 *  carried bytes: a zero there usually means not measured (a failed byte query,
 *  a source that reports none), and "0 B" would read as a measurement. A Radar
 *  that predates the breakdown sends only the cross-protocol sum, which can
 *  already mix HTTP and gRPC under one protocol name, so it comes back as one
 *  figure with no protocol claimed. */
export function dataByProtocol(flow: ByteFigures): ProtocolData[] {
  const buckets = flow.bytesByProtocol
  if (!buckets) return [{ protocol: null, sent: flow.bytesSent, recv: flow.bytesRecv }]
  return protocolsOf(flow)
    .map(protocol => ({ protocol, sent: buckets[protocol].bytesSent, recv: buckets[protocol].bytesRecv }))
    .filter(e => e.sent + e.recv > 0)
}

/** The span a rate-based source's byte totals cover, in seconds: the view's
 *  range, five minutes when it is under a minute, at most an hour — the same
 *  rule the server's rate window follows. */
export function rateWindowSeconds(timeRange: string): number {
  const m = /^(\d+)([smh])$/.exec(timeRange)
  const seconds = m ? Number(m[1]) * ({ s: 1, m: 60, h: 3600 } as const)[m[2] as 's' | 'm' | 'h'] : 0
  return seconds < 60 ? 300 : Math.min(seconds, 3600)
}

/** Label for an edge a rate-based source measured only in bytes: its
 *  throughput per protocol over the window, never added across protocols.
 *  Empty without a per-protocol breakdown: an older Radar's byte sum can mix
 *  TCP and UDP under one protocol name, so no protocol can be claimed for it. */
export function throughputLabel(flow: ByteFigures, windowSeconds: number): string {
  if (!flow.bytesByProtocol) return ''
  return dataByProtocol(flow)
    .map(e => {
      const perSecond = (e.sent + e.recv) / windowSeconds
      return `${protocolName(e.protocol!)} · ${perSecond < 1 ? '<1 B' : formatBytes(perSecond)}/s`
    })
    .join(' · ')
}

/** Data across several edges, added only within each protocol. */
export function totalDataByProtocol(flows: ByteFigures[]): ProtocolData[] {
  if (!flows.some(f => f.bytesByProtocol)) {
    return [{ protocol: null, sent: flows.reduce((n, f) => n + f.bytesSent, 0), recv: flows.reduce((n, f) => n + f.bytesRecv, 0) }]
  }
  return dataByProtocol({ bytesSent: 0, bytesRecv: 0, bytesByProtocol: flows.reduce<AggregatedFlow['bytesByProtocol']>((acc, f) => mergeProtocolBytes(acc, f.bytesByProtocol), undefined) })
}

function mergeProtocolBytes(a: AggregatedFlow['bytesByProtocol'], b: AggregatedFlow['bytesByProtocol']): AggregatedFlow['bytesByProtocol'] {
  if (!b) return a
  const merged = { ...a }
  for (const [protocol, bytes] of Object.entries(b)) {
    const prev = merged[protocol]
    merged[protocol] = { bytesSent: (prev?.bytesSent ?? 0) + bytes.bytesSent, bytesRecv: (prev?.bytesRecv ?? 0) + bytes.bytesRecv }
  }
  return merged
}

/**
 * The volume shown for an edge. For a rate-based source `connections` is its
 * request rate rounded with a floor of one — the graph sizes, sorts and filters
 * on that integer — so what is printed is the unrounded rate where the edge has
 * one. An edge with no HTTP rate (plain TCP) keeps its connection figure.
 */
export function displayVolume(flow: Pick<AggregatedFlow, 'requestRate' | 'connections'>, isRateBased: boolean): number {
  return isRateBased && flow.requestRate ? flow.requestRate : flow.connections
}

/**
 * A merged edge records the weight behind its average latency on itself, so a
 * later `{...flow}` copy — the Internet collapse, addon grouping — carries it.
 * Client-only: the server never sends it.
 */
type LatencyWeighted = AggregatedFlow & { latencyWeight?: number }

/**
 * How much traffic an edge's average latency stands for: its request rate, or
 * one for an edge with no rate, summed through merges. Zero when it has none.
 * Used to average latencies so a slow trickle does not stand for a busy path.
 */
export function latencyWeightOf(flow: AggregatedFlow): number {
  const merged = (flow as LatencyWeighted).latencyWeight
  if (merged !== undefined) return merged
  return flow.avgLatencyMs ? (flow.requestRate || flow.latencySamples || 1) : 0
}

/**
 * Fold one aggregated flow's volume into another's, for the client-side merges
 * that collapse several edges into one. Every figure displayVolume or the error
 * rate reads has to be summed here: a field left out keeps only the first
 * merged edge's value.
 */
export function mergeFlowVolume(into: AggregatedFlow, flow: AggregatedFlow): void {
  // A metric-based source reports only an average latency per edge, so the
  // merged edge's is theirs weighted by request rate. The weight behind a merged
  // average is carried apart from the edge's request rate, which also counts
  // traffic that had no latency measured: weighting by that would make the
  // result depend on the order the edges arrived in.
  const wInto = latencyWeightOf(into)
  const wFlow = latencyWeightOf(flow)
  if (wFlow > 0) {
    if (wInto > 0) {
      into.avgLatencyMs = (into.avgLatencyMs! * wInto + flow.avgLatencyMs! * wFlow) / (wInto + wFlow)
      // Percentiles of two edges cannot be combined into a percentile of both,
      // so a merged edge that had latency on both sides keeps only the average.
      delete into.latencyP50Ms
      delete into.latencyP95Ms
      delete into.latencyP99Ms
    } else {
      into.avgLatencyMs = flow.avgLatencyMs
      into.latencyP50Ms = flow.latencyP50Ms
      into.latencyP95Ms = flow.latencyP95Ms
      into.latencyP99Ms = flow.latencyP99Ms
    }
  }
  const weighted: LatencyWeighted = into
  weighted.latencyWeight = wInto + wFlow
  into.bytesByProtocol = mergeProtocolBytes(into.bytesByProtocol, flow.bytesByProtocol)
  into.connections += flow.connections
  into.bytesSent += flow.bytesSent
  into.bytesRecv += flow.bytesRecv
  into.flowCount += flow.flowCount
  if (flow.requestCount) into.requestCount = (into.requestCount || 0) + flow.requestCount
  if (flow.errorCount) into.errorCount = (into.errorCount || 0) + flow.errorCount
  if (flow.requestRate) into.requestRate = (into.requestRate || 0) + flow.requestRate
  if (flow.errorRate) into.errorRate = (into.errorRate || 0) + flow.errorRate
  // New objects rather than in-place sums: a merged edge starts as a shallow
  // copy of the server's, so its maps are still the server's.
  into.httpStatusCounts = sumCounts(into.httpStatusCounts, flow.httpStatusCounts)
  into.verdictCounts = sumCounts(into.verdictCounts, flow.verdictCounts)
  into.dropReasons = sumCounts(into.dropReasons, flow.dropReasons)
}

function sumCounts(a: Record<string, number> | undefined, b: Record<string, number> | undefined): Record<string, number> | undefined {
  if (!b) return a
  if (!a) return { ...b }
  const sum = { ...a }
  for (const [k, v] of Object.entries(b)) sum[k] = (sum[k] ?? 0) + v
  return sum
}

/**
 * How much of the requested window the flows cover, as a short label: "last
 * 1m 40s". Null when the whole window is covered. Measured back from when the
 * data was collected, not from now.
 */
export function coverageLabel(coveredSince: string | undefined, collectedAt: string | undefined): string | null {
  if (!coveredSince || !collectedAt) return null
  const seconds = Math.max(0, Math.round((Date.parse(collectedAt) - Date.parse(coveredSince)) / 1000))
  if (!Number.isFinite(seconds)) return null
  const m = Math.floor(seconds / 60)
  const s = seconds % 60
  return `last ${m > 0 ? `${m}m ${s}s` : `${s}s`}`
}

/** A per-second rate, precise enough to tell a trickle from nothing: 0.30, 12, 1.2K. */
export function formatRate(rate: number): string {
  if (rate >= 1000) return `${(rate / 1000).toFixed(1)}K`
  if (rate >= 10) return rate.toFixed(0)
  if (rate >= 1) return rate.toFixed(1)
  if (rate >= 0.01) return rate.toFixed(2)
  if (rate > 0) return '<0.01'
  return '0'
}

/**
 * Narrow a set of chosen filter values to the ones still offered.
 *
 * The filter controls are built from what the flows actually contain, so a choice
 * can outlive its button: pick 5xx, let the errors stop, and the toggle disappears
 * while the selection keeps filtering — a blank map with nothing left to clear it.
 * Applying the intersection at the point of use rather than editing the stored
 * selection means the choice is ignored while it is unavailable and takes effect
 * again by itself if the traffic comes back.
 */
export function keepAvailable(selected: Set<string>, available: string[]): Set<string> {
  if (selected.size === 0) return selected
  const offered = new Set(available)
  const kept = new Set<string>()
  for (const value of selected) {
    if (offered.has(value)) kept.add(value)
  }
  return kept
}

/** Volume-filter steps for a source that counts events. */
export const CONNECTION_THRESHOLDS = [
  { value: 0, label: 'All traffic' },
  { value: 100, label: '100+ connections' },
  { value: 1000, label: '1K+ connections' },
  { value: 10000, label: '10K+ connections' },
  { value: 100000, label: '100K+ connections' },
]

/**
 * Volume-filter steps for a source that measures rates. Both the unit and the
 * scale differ: a busy service runs at single-digit requests per second, so the
 * connection steps above would filter the whole map away.
 */
export const RATE_THRESHOLDS = [
  { value: 0, label: 'All traffic' },
  { value: 1, label: '1+ req/s' },
  { value: 10, label: '10+ req/s' },
  { value: 100, label: '100+ req/s' },
  { value: 1000, label: '1K+ req/s' },
]

export function volumeThresholds(isRateBased: boolean | undefined) {
  return isRateBased ? RATE_THRESHOLDS : CONNECTION_THRESHOLDS
}

/** Which quantity the volume filter is counting. */
export type VolumeUnit = 'connections' | 'rate'

export function volumeUnit(isRateBased: boolean | undefined): VolumeUnit {
  return isRateBased ? 'rate' : 'connections'
}

/**
 * A volume threshold only means something alongside the unit it was chosen under.
 * 100 appears in both scales — "100+ connections" and "100+ req/s" — so the number
 * alone cannot say whether a stored choice still applies, and carrying it across a
 * source change turns a mild connection filter into a rate filter that hides every
 * edge while the dropdown still looks deliberately set. Falls back to no filtering
 * when the unit has changed, because there is no honest conversion between them.
 */
export function effectiveThreshold(value: number, chosenUnit: VolumeUnit, currentUnit: VolumeUnit): number {
  return chosenUnit === currentUnit ? value : 0
}

/**
 * Is this endpoint kind drawn outside the cluster's workloads?
 *
 * "External" is what every source reports for the world outside; Hubble also
 * tells nodes (`Host`) and endpoints it could not identify (`Unknown`) apart,
 * because a policy evaluation treats each differently. The graph does not:
 * none of them is a workload, so they take the external node's place and
 * styling, and stay out of namespace counts.
 */
export function isExternalKind(kind: string): boolean {
  const k = kind.toLowerCase()
  return k === 'external' || k === 'host' || k === 'unknown'
}

/**
 * Is a drop a NetworkPolicy question at all?
 *
 * Only on positive evidence: Hubble's two policy drop reasons — `POLICY_DENIED`
 * (no rule allowed it) and `POLICY_DENY` (an explicit deny rule) — or the
 * plugin naming the policy itself. A drop with no reported reason is not
 * assumed to be one. The two codes are spelled differently enough that a
 * substring test on either misses the other.
 */
export function isPolicyDropReason(dropReasonDesc: string | undefined, deniedByCount: number): boolean {
  // deniedByCount includes references withheld for permissions: the plugin
  // still named a policy.
  if (deniedByCount > 0) return true
  const code = (dropReasonDesc ?? '').toUpperCase()
  return code === 'POLICY_DENIED' || code === 'POLICY_DENY'
}

/**
 * Drop each HTTP REQUEST record that has a matching RESPONSE: the response
 * carries the status and latency, so it stands for the call. A request with no
 * response stays, because a missing response is worth seeing.
 *
 * `callerOriented` is the server saying its responses run caller → callee on
 * the server's port, like their requests, so they match on endpoints, route and
 * port exactly. Without it the server is a Radar that predates that — Radar Hub
 * renders clusters running such builds — whose responses run server → client on
 * the client's ephemeral port, so they match reversed and without the port.
 * The orientation is taken from the server, never inferred from which records
 * happen to be in the window.
 */
export function dedupeHTTPPairs(flows: TrafficFlow[], callerOriented: boolean): TrafficFlow[] {
  const isHTTP = (f: TrafficFlow, type: string) => f.l7Protocol === 'HTTP' && f.l7Type === type
  const call = (from: string, to: string, f: TrafficFlow) =>
    callerOriented
      ? `${from}|${to}|${f.httpMethod}|${f.httpPath}|${f.port}`
      : `${from}|${to}|${f.httpMethod}|${f.httpPath}`

  const answered = new Set<string>()
  for (const f of flows) {
    if (!isHTTP(f, 'RESPONSE')) continue
    answered.add(callerOriented
      ? call(f.source.name, f.destination.name, f)
      : call(f.destination.name, f.source.name, f))
  }
  return flows.filter(f => !(isHTTP(f, 'REQUEST') && answered.has(call(f.source.name, f.destination.name, f))))
}

/**
 * A graph edge, carrying the server edges merged into it. The graph renames and
 * merges endpoints (external services, the Internet node, the addon group), so
 * these are what a selection is traced back through to ask the server for its
 * records.
 */
export type GraphFlow = AggregatedFlow & { rawPairs?: TrafficEndpointPair[] }

/**
 * The port an edge merged from several shows: its lowest real one, whatever
 * order the parts arrived in (0 means none was reported, so it shows only
 * when no part has a port). The Internet node groups by it and selections
 * find the edge by it, so it must not change from one refresh to the next.
 */
export function mergedEdgePort(a: number, b: number): number {
  if (a === 0) return b
  if (b === 0) return a
  return Math.min(a, b)
}

/**
 * The port as text, or null when there is none to show. A port taken from the
 * destination's Services is declared, not observed, so it always says so.
 */
export function portLabel(port: number, portSource?: TrafficPortSource): string | null {
  if (portSource === 'serviceMultiple') return 'multiple (from Service)'
  if (port <= 0) return null
  return portSource === 'service' ? `${port} (from Service)` : String(port)
}

/** mergedEdgePort, keeping the shown port's marking with it. An observed port
 *  outranks the same number taken from a Service. */
export function mergeEdgePortInto(
  into: { port: number; portSource?: TrafficPortSource },
  from: { port: number; portSource?: TrafficPortSource },
): void {
  const port = mergedEdgePort(into.port, from.port)
  if (port === 0) {
    if (from.portSource) into.portSource = from.portSource
  } else if (port !== into.port) {
    into.portSource = from.portSource
  } else if (port === from.port && !from.portSource) {
    into.portSource = undefined
  }
  into.port = port
}

/**
 * Whether an edge carries a port: its own, or one of the edges merged into it.
 * A merged edge shows one of its ports, so a selection made on another must
 * still find it.
 */
export function edgeCarriesPort(flow: GraphFlow, port: number | undefined): boolean {
  return port === undefined || flow.port === port || !!flow.rawPairs?.some(p => p.port === port)
}

/**
 * Of the edges between a selection's endpoints, the ones it means: those on
 * its exact port when any are, else those with the port merged in. Two edges
 * can join the same endpoints (the Internet node keeps ports apart), and the
 * one shown on a port must win over one that merely carries it.
 */
export function edgesOnPort<T>(candidates: T[], flowOf: (c: T) => GraphFlow | undefined, port: number | undefined): T[] {
  if (port === undefined) return candidates
  const exact = candidates.filter(c => flowOf(c)?.port === port)
  if (exact.length > 0) return exact
  return candidates.filter(c => {
    const flow = flowOf(c)
    return !!flow && edgeCarriesPort(flow, port)
  })
}

export function endpointPair(flow: AggregatedFlow): TrafficEndpointPair {
  const ref = (e: AggregatedFlow['source']) => ({
    namespace: e.namespace || undefined,
    name: e.name,
    kind: e.kind,
    ...(e.workloadKind && { workloadKind: e.workloadKind }),
  })
  return {
    source: ref(flow.source),
    destination: ref(flow.destination),
    port: flow.port,
    ...(flow.directionUnknown && { directionUnknown: true }),
    ...(flow.likelyOverlay && { likelyOverlay: true }),
  }
}

/** Adds a merged edge's pairs to the edge it was merged into. The target owns
 *  its array, so merging appends in place: copying it on every merge is
 *  quadratic, and an ingress with tens of thousands of distinct clients
 *  collapses into a single Internet edge. */
export function mergeRawPairs(into: GraphFlow, from: GraphFlow): void {
  const target = into.rawPairs ?? (into.rawPairs = [])
  for (const pair of from.rawPairs ?? []) target.push(pair)
}

/**
 * Merges inbound traffic from the internet (an outside source to an inside
 * destination) into one "Internet" source per destination and port. A source
 * the plugin classified as a private network stays as it is: it is the
 * cluster owner's own network (Calico's "Private network" and NetworkSets),
 * not the internet. An unclassified source is merged, as every source's was
 * before plugins classified any.
 */
export function collapseInternetFlows(flows: GraphFlow[]): GraphFlow[] {
  const internetFlowsMap = new Map<string, GraphFlow>() // destKey -> aggregated flow
  const nonInternetFlows: GraphFlow[] = []

  for (const flow of flows) {
    const fromInternet = isExternalKind(flow.source.kind) && flow.source.network !== 'private'
    if (!fromInternet || isExternalKind(flow.destination.kind)) {
      nonInternetFlows.push(flow)
      continue
    }
    // Key on destination + port, and on whether the direction is known: this
    // collapse merges genuinely different external clients, so one of them
    // arriving unoriented must not take the arrowhead off another's traffic.
    const orientation = flow.directionUnknown ? '|u' : '|o'
    const destKey = flow.destination.namespace
      ? `${flow.destination.namespace}/${flow.destination.name}:${flow.port}${orientation}`
      : `${flow.destination.name}:${flow.port}${orientation}`

    const existing = internetFlowsMap.get(destKey)
    if (existing) {
      mergeFlowVolume(existing, flow)
      mergeRawPairs(existing, flow)
      mergeEdgePortInto(existing, flow)
    } else {
      internetFlowsMap.set(destKey, {
        ...flow,
        rawPairs: [...(flow.rawPairs ?? [])],
        source: { name: 'Internet', namespace: '', kind: 'Internet' },
      })
    }
  }

  return [...nonInternetFlows, ...Array.from(internetFlowsMap.values())]
}

export function groupAddonFlows(flows: GraphFlow[], isAddon: (name: string, namespace: string | undefined) => boolean): GraphFlow[] {
  let internet: GraphFlow | undefined
  let kubernetes: GraphFlow | undefined
  const grouped: GraphFlow[] = []
  for (const flow of flows) {
    if (flow.source.kind === 'Internet' && isAddon(flow.destination.name, flow.destination.namespace)) {
      if (!internet) {
        internet = {
          connections: 0, bytesSent: 0, bytesRecv: 0, flowCount: 0, lastSeen: flow.lastSeen,
          source: { name: 'addon-internet', namespace: '', kind: 'AddonInternet' },
          destination: { name: 'addon-group-target', namespace: '', kind: 'AddonGroupTarget' },
          protocol: flow.protocol, port: flow.port, portSource: flow.portSource, l7Protocol: flow.l7Protocol,
          rawPairs: [],
        }
      }
      mergeEdgePortInto(internet, flow)
      if (internet.protocol !== flow.protocol) internet.protocol = 'mixed'
      if (internet.l7Protocol !== flow.l7Protocol) internet.l7Protocol = 'mixed'
      mergeFlowVolume(internet, flow)
      mergeRawPairs(internet, flow)
      grouped.push({ ...flow, source: { name: 'addon-internet', namespace: '', kind: 'SkipEdge' } })
    } else if (isAddon(flow.source.name, flow.source.namespace) && flow.destination.name === 'kubernetes' &&
      (!flow.destination.namespace || flow.destination.namespace === 'default')) {
      if (!kubernetes) {
        kubernetes = {
          connections: 0, bytesSent: 0, bytesRecv: 0, flowCount: 0, lastSeen: flow.lastSeen,
          source: { name: 'addon-group-source', namespace: '', kind: 'AddonGroupSource' },
          destination: { name: 'kubernetes', namespace: 'default', kind: 'Service' },
          protocol: flow.protocol, port: flow.port, portSource: flow.portSource, l7Protocol: flow.l7Protocol,
          rawPairs: [],
        }
      }
      mergeEdgePortInto(kubernetes, flow)
      if (kubernetes.protocol !== flow.protocol) kubernetes.protocol = 'mixed'
      if (kubernetes.l7Protocol !== flow.l7Protocol) kubernetes.l7Protocol = 'mixed'
      mergeFlowVolume(kubernetes, flow)
      mergeRawPairs(kubernetes, flow)
      grouped.push({ ...flow, destination: { ...flow.destination, kind: 'SkipEdge' } })
    } else {
      grouped.push(flow)
    }
  }
  if (internet) grouped.push(internet)
  if (kubernetes) grouped.push(kubernetes)
  return grouped
}

// The renderer draws the addon group's virtual endpoints as one group node.
function selectableId(e: { namespace?: string; name: string; kind?: string }): string {
  if (e.kind === 'AddonGroupTarget' || e.kind === 'AddonGroupSource') return 'addon-group'
  return graphEndpointId(e)
}

/**
 * A record's endpoint as the graph names it: a pod with a known workload is
 * drawn as that workload. Mirrors the server's graphEndpoint (pkg/traffic),
 * which builds the aggregation the graph is drawn from — the two have to agree
 * for a record to be found under its node.
 */
export function graphEndpoint(e: TrafficFlow['source']): { namespace?: string; name: string } {
  if (e.kind === 'Pod' && e.workload && e.namespace && e.workload !== e.name) return { namespace: e.namespace, name: e.workload }
  return e
}

export function graphEndpointId(e: { namespace?: string; name: string }): string {
  return e.namespace ? `${e.namespace}/${e.name}` : e.name
}

export function pairKey(source: { namespace?: string; name: string }, destination: { namespace?: string; name: string }, port: number, directionUnknown?: boolean, likelyOverlay?: boolean): string {
  return `${graphEndpointId(source)}->${graphEndpointId(destination)}:${port}${directionUnknown ? ':u' : ''}${likelyOverlay ? ':v' : ''}`
}

/**
 * Whether a record belongs to the selected edges, in the grouping the graph
 * draws (`drawn`). Without `responsesCallerOriented` the server sends an HTTP
 * response as it was observed, server to client on the client's port, so a
 * response is then also matched to an edge running the other way. Its port says nothing about which of the
 * caller's edges it answers, so it is matched to each of them; other traffic
 * between the same endpoints is not, being on edges of its own.
 */
export function selectedEdgeMatcher(
  pairs: TrafficEndpointPair[] | null,
  responsesCallerOriented: boolean,
  drawn: (e: TrafficFlow['source']) => { namespace?: string; name: string },
): (f: TrafficFlow) => boolean {
  if (!pairs) return () => true
  const keys = new Set(pairs.map(p => pairKey(p.source, p.destination, p.port, p.directionUnknown, p.likelyOverlay)))
  const callers = responsesCallerOriented ? null : new Set(pairs.map(p => `${graphEndpointId(p.source)}->${graphEndpointId(p.destination)}`))
  return f => {
    const src = drawn(f.source)
    const dst = drawn(f.destination)
    if (keys.has(pairKey(src, dst, f.port, f.directionUnknown, f.likelyOverlay))) return true
    // The response travels callee to caller: reversed, it is the edge's.
    return !!callers && f.l7Protocol === 'HTTP' && f.l7Type === 'RESPONSE' &&
      callers.has(`${graphEndpointId(dst)}->${graphEndpointId(src)}`)
  }
}

/**
 * The server edges behind the selected node or edge, deduplicated and in a
 * stable order — the server returns its aggregation in no particular order,
 * and the result keys the records query. Null when the selection traces back
 * to none. `inAddonGroup` says which endpoints the addon group node holds
 * while addons are grouped, so selecting the group selects their traffic too.
 */
export function selectionRawPairs(
  flows: GraphFlow[],
  selection: TrafficGraphSelection | null,
  inAddonGroup?: (e: { namespace?: string; name: string }) => boolean,
): TrafficEndpointPair[] | null {
  if (!selection) return null
  const pairs = new Map<string, TrafficEndpointPair>()
  const groupId = (e: GraphFlow['source']) =>
    inAddonGroup && selection.nodeId === 'addon-group' && inAddonGroup(e) ? 'addon-group' : selectableId(e)
  const touching = flows.filter(flow => {
    const sourceId = groupId(flow.source)
    const destId = groupId(flow.destination)
    return selection.type === 'node'
      ? sourceId === selection.nodeId || destId === selection.nodeId
      : sourceId === selection.sourceId && destId === selection.destId &&
        !!flow.directionUnknown === !!selection.directionUnknown && !!flow.likelyOverlay === !!selection.likelyOverlay
  })
  // An edge stands for its port; an edge merged from several ports shows one
  // of them and carries the rest (edgesOnPort).
  const selected = selection.type === 'node' ? touching : edgesOnPort(touching, f => f, selection.port)
  for (const flow of selected) {
    for (const pair of flow.rawPairs ?? []) {
      pairs.set(pairKey(pair.source, pair.destination, pair.port, pair.directionUnknown, pair.likelyOverlay), pair)
    }
  }
  if (pairs.size === 0) return null
  return Array.from(pairs.entries()).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)).map(([, pair]) => pair)
}

/**
 * What to ask the server for, for the records behind a selection traced to
 * `pairs` (selectionRawPairs). A node that is one server endpoint is sent as
 * that endpoint: a busy node has too many edges to name each within a URL.
 * The answer then holds its hidden edges too, so the caller keeps the pairs
 * to narrow it. Anything else — an edge, a node merged from several
 * endpoints — is sent as its edges.
 */
export function selectionMatch(
  pairs: TrafficEndpointPair[] | null,
  selection: TrafficGraphSelection | null,
): TrafficMatch | null {
  if (!pairs) return null
  if (selection?.type !== 'node') return { pairs }
  const refKey = (r: TrafficEndpointRef) => `${graphEndpointId(r)}|${r.kind ?? ''}`
  // Only pods can be named to the source; any other endpoint sent alone would
  // fetch everything, while its edges still name the pods at their far ends.
  const nameable = (r: TrafficEndpointRef) => r.kind === 'Pod' || r.kind === 'Workload'
  let only: TrafficEndpointRef | undefined
  for (const p of pairs) {
    const side = graphEndpointId(p.source) === selection.nodeId ? p.source
      : graphEndpointId(p.destination) === selection.nodeId ? p.destination
        : undefined
    if (!side || !nameable(side) || (only && refKey(side) !== refKey(only))) return { pairs }
    only = side
  }
  return only ? { endpoints: [only] } : { pairs }
}

/**
 * How costly the graph is to draw. The layout runs on the main thread and its
 * cost grows faster than linearly, edges more than nodes, so edges count
 * double, as Weave Scope weighs them. Laying out whole namespaces of a dense
 * service graph took 0.55s at a score of 493, 2s at 728, 4.5s at 1,433, 13s
 * at 1,883 and 32s at 2,329; larger graphs overflowed ELK's stack.
 */
export function graphSize(flows: AggregatedFlow[]): { nodes: number; edges: number; score: number } {
  const nodes = new Set<string>()
  for (const flow of flows) {
    nodes.add(graphEndpointId(flow.source))
    nodes.add(graphEndpointId(flow.destination))
  }
  return { nodes: nodes.size, edges: flows.length, score: nodes.size + 2 * flows.length }
}

/** Above this the graph is not drawn until the view is narrowed (about 1.5s of layout). */
export const GRAPH_DRAW_BUDGET = 600
/** Above this it is not drawn at all (about 5s of layout, freezing the tab). */
export const GRAPH_DRAW_CEILING = 1500

/** 5xx responses on an edge: counted where the source observes responses,
 *  a per-second rate where it measures one. */
export function flowErrors(flow: AggregatedFlow): number {
  return flow.httpStatusCounts?.['5xx'] || errorRateOf(flow)
}

export function flowDrops(flow: AggregatedFlow): number {
  return flow.verdictCounts?.dropped ?? 0
}

/** Whether this edge carries HTTP responses, so its 5xx count is a measured
 *  zero rather than unknown; plain TCP has none. Zero rates and counts are left
 *  out of the response, so a healthy HTTP edge shows only by its requests or
 *  protocol. */
export function hasStatusData(flow: AggregatedFlow): boolean {
  return (!!flow.httpStatusCounts && Object.keys(flow.httpStatusCounts).length > 0) ||
    !!flow.requestRate || !!flow.requestCount || !!flow.errorRate || !!flow.errorCount ||
    flow.l7Protocol === 'HTTP' || flow.l7Protocol === 'gRPC'
}

/**
 * A workload (or any endpoint) the view is narrowed to: it and everything it
 * talks to. Identified by namespace and name, the way the graph names nodes,
 * so it means the same thing whether pods are grouped or not — ungrouped, it
 * is the pods the workload owns.
 */
export interface TrafficFocus {
  namespace?: string
  name: string
}

/** The focus as the URL carries it: "ns/name", or "/name" for an endpoint
 *  with no namespace, whose name can itself hold a slash (a CIDR). */
export function focusParam(focus: TrafficFocus): string {
  return `${focus.namespace ?? ''}/${focus.name}`
}

export function parseFocus(value: string | null): TrafficFocus | null {
  if (!value) return null
  const slash = value.indexOf('/')
  if (slash < 0) return null
  const namespace = value.slice(0, slash)
  const name = value.slice(slash + 1)
  if (!name) return null
  return namespace ? { namespace, name } : { name }
}

/** The graph's id for the focused node. */
export function focusId(focus: TrafficFocus): string {
  return graphEndpointId(focus)
}

export function touchesFocus(e: AggregatedFlow['source'], focus: TrafficFocus): boolean {
  if ((e.namespace || undefined) !== focus.namespace) return false
  return e.name === focus.name || (e.kind === 'Pod' && e.workload === focus.name)
}

/** The edges with the focus at either end. */
export function focusNeighborhood<T extends AggregatedFlow>(flows: T[], focus: TrafficFocus): T[] {
  return flows.filter(f => touchesFocus(f.source, focus) || touchesFocus(f.destination, focus))
}

export interface EndpointSummary {
  id: string
  name: string
  namespace?: string
  kind: string
  workloadKind?: string
  volume: number
  errors: number
  drops: number
}

/** Every endpoint drawn from these flows, with the traffic on its edges. The
 *  options a focus can be chosen from, so each one has something to show.
 *  Pods drawn ungrouped also offer their workload, which a focus covers whole. */
export function endpointSummaries(flows: AggregatedFlow[]): EndpointSummary[] {
  const byId = new Map<string, EndpointSummary>()
  const add = (e: { namespace?: string; name: string; kind: string; workloadKind?: string }, flow: AggregatedFlow, seen: Set<string>) => {
    const id = graphEndpointId(e)
    if (seen.has(id)) return
    seen.add(id)
    let s = byId.get(id)
    if (!s) {
      s = { id, name: e.name, namespace: e.namespace || undefined, kind: e.kind, workloadKind: e.workloadKind, volume: 0, errors: 0, drops: 0 }
      byId.set(id, s)
    }
    s.volume += flow.connections
    s.errors += flowErrors(flow)
    s.drops += flowDrops(flow)
  }
  for (const flow of flows) {
    const seen = new Set<string>()
    for (const e of [flow.source, flow.destination]) {
      add(e, flow, seen)
      if (e.kind === 'Pod' && e.namespace && e.workload && e.workload !== e.name) {
        add({ namespace: e.namespace, name: e.workload, kind: 'Workload', workloadKind: e.workloadKind }, flow, seen)
      }
    }
  }
  return Array.from(byId.values())
}

/** Where the problems are first, then the busiest. */
export function byProblemsThenVolume(a: { errors: number; drops: number; volume: number }, b: { errors: number; drops: number; volume: number }): number {
  const pa = a.errors > 0 || a.drops > 0 ? 1 : 0
  const pb = b.errors > 0 || b.drops > 0 ? 1 : 0
  if (pa !== pb) return pb - pa
  if (a.drops + a.errors !== b.drops + b.errors) return b.drops + b.errors - (a.drops + a.errors)
  return b.volume - a.volume
}

/**
 * Search results for a query: a name that starts with the query before one
 * that only contains it, and within each, problems first, then volume.
 */
export function searchEndpoints(summaries: EndpointSummary[], query: string, limit = 50): EndpointSummary[] {
  const q = query.trim().toLowerCase()
  const rank = (s: EndpointSummary) => {
    if (!q) return 1
    const name = s.name.toLowerCase()
    if (name === q) return 0
    if (name.startsWith(q)) return 1
    if (name.includes(q)) return 2
    if (s.id.toLowerCase().includes(q)) return 3
    return -1
  }
  return summaries
    .map(s => ({ s, r: rank(s) }))
    .filter(x => x.r >= 0)
    .sort((a, b) => a.r - b.r || byProblemsThenVolume(a.s, b.s))
    .slice(0, limit)
    .map(x => x.s)
}

export interface NamespaceSummary {
  name: string
  endpoints: number
  connections: number
  volume: number
  errors: number
  drops: number
}

/**
 * Per namespace, what narrowing to it would show. Narrowing keeps an edge
 * when either end is in the namespace, as the server does, so a cross-namespace
 * edge counts toward both of its namespaces, and its far end toward the
 * namespace's endpoints.
 */
/** Whether the namespace's own view — its edges, with either end in it — would
 *  be over the draw budget, judged from the traffic already fetched. Picking it
 *  fetches that namespace on its own, which can bring in more. */
export function namespaceOverBudget(ns: NamespaceSummary): boolean {
  return ns.endpoints + 2 * ns.connections > GRAPH_DRAW_BUDGET
}

export function namespaceSummaries(flows: AggregatedFlow[]): NamespaceSummary[] {
  const byNs = new Map<string, { endpoints: Set<string>; connections: number; volume: number; errors: number; drops: number }>()
  for (const flow of flows) {
    const namespaces = new Set([flow.source.namespace, flow.destination.namespace].filter(Boolean))
    for (const ns of namespaces) {
      let s = byNs.get(ns)
      if (!s) {
        s = { endpoints: new Set(), connections: 0, volume: 0, errors: 0, drops: 0 }
        byNs.set(ns, s)
      }
      s.endpoints.add(graphEndpointId(flow.source))
      s.endpoints.add(graphEndpointId(flow.destination))
      s.connections += 1
      s.volume += flow.connections
      s.errors += flowErrors(flow)
      s.drops += flowDrops(flow)
    }
  }
  return Array.from(byNs.entries())
    .map(([name, s]) => ({ name, endpoints: s.endpoints.size, connections: s.connections, volume: s.volume, errors: s.errors, drops: s.drops }))
    .sort((a, b) => byProblemsThenVolume(a, b) || a.name.localeCompare(b.name))
}

/** The edges as table rows, problems first, then volume, breaking zero-count ties by bytes. */
export function connectionRows<T extends AggregatedFlow>(flows: T[]): T[] {
  const keyed = flows.map(flow => ({
    flow,
    errors: flowErrors(flow),
    drops: flowDrops(flow),
    volume: flow.connections,
    bytes: flow.bytesSent + flow.bytesRecv,
  }))
  keyed.sort((a, b) => byProblemsThenVolume(a, b) || b.bytes - a.bytes)
  return keyed.map(k => k.flow)
}

/**
 * The verdict filter's choices, from the verdicts the flows contain. Caretta
 * and Istio report every flow forwarded unless they saw an error, and Beyla
 * reports no verdict unless it saw one, so when forwarded is the only verdict
 * present the filter would match everything and none is offered. Any other verdict, even one without a chip of its own (Hubble
 * also reports redirected, audit and more), makes Forwarded a real choice.
 */
export function verdictChoices(seen: Iterable<string>): string[] {
  const present = new Set(seen)
  if (present.size === 1 && present.has('forwarded')) return []
  return ['forwarded', 'dropped', 'error'].filter(v => present.has(v))
}

/** Whether an empty map with this warning is worth fetching again at once. Only
 *  a transient one (or one from a Radar that sends no kind) may clear on its own;
 *  the rest are the answer, and polling them costs the source a burst of queries. */
export function warningRetries(kind: TrafficWarningKind | undefined): boolean {
  return kind !== 'partial' && kind !== 'incomplete' && kind !== 'cluster' && kind !== 'setup'
}

/** Title of the banner shown beside flows that carry a warning. */
export function warningBannerTitle(kind: TrafficWarningKind | undefined): string {
  switch (kind) {
    // About values on edges that are shown - a port reported as 0, UDP as TCP -
    // so "unreliable", not "incomplete", which would send the reader looking
    // for missing workloads.
    case 'partial': return 'Some values on this map are unreliable'
    case 'cluster': return "This map may include other clusters' traffic"
    case 'setup': return 'The traffic source needs attention'
    default: return 'Some traffic may be missing from this map'
  }
}

/** Headline of the empty map when the source explained why it is empty. */
export function emptyWarningHeadline(kind: TrafficWarningKind | undefined): string {
  switch (kind) {
    case 'partial': return 'No traffic Radar can place on the map'
    case 'incomplete': return 'No traffic seen, but some may be missing'
    case 'cluster': return 'No traffic labeled as this cluster'
    case 'setup': return 'No traffic: the traffic source needs attention'
    default: return 'Unable to fetch traffic data'
  }
}

export function formatConnections(count: number): string {
  if (count >= 1_000_000_000) return `${(count / 1_000_000_000).toFixed(1)}B`
  if (count >= 1_000_000) return `${(count / 1_000_000).toFixed(1)}M`
  if (count >= 1_000) return `${(count / 1_000).toFixed(0)}K`
  return count.toString()
}

// A volume in the source's own unit: a rate to two significant places for a
// rate-based source, a whole count otherwise.
export function formatVolume(volume: number, isRateBased: boolean): string {
  return isRateBased ? formatRate(volume) : formatConnections(volume)
}

/** Ports a traffic card lists before "+N more". */
export const MAX_VISIBLE_PORTS = 4
