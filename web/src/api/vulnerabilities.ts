import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { ReadGap } from '@skyhook-io/k8s-ui/types/read-coverage'
import type { ResourceReadCoverage } from '@skyhook-io/k8s-ui/types/resource-coverage'
import type { APIResource } from '../types'
import { ApiError, apiFetch, fetchJSON, maskDisabledQuery, useRadarFeature } from './client'
import { useIsFeatureDisabled } from '../context/NavCustomization'
import { readActionFor } from '@skyhook-io/k8s-ui/utils/read-actions'
import { apiUrl, getApiBase } from './config'
import { httpStatusMessage, readErrorResponse } from './httpErrors'
import { shouldRetryRadarQuery } from './radarFeatures'

// Mirrors internal/vulnerabilities/types.go.

/** 'summary' is the totals and coverage without rows, for a page that shows counts. */
export type VulnerabilityView = 'image' | 'fix' | 'cve' | 'workload' | 'summary'
export type VulnerabilitySeverity = 'critical' | 'high' | 'medium' | 'low' | 'unknown'

export interface VulnerabilityCounts {
  critical: number
  high: number
  medium: number
  low: number
  unknown: number
}

export interface VulnerabilityWorkloadRef {
  kind: string
  group: string
  namespace: string
  name: string
  container?: string
}

/** A route from outside the cluster to a workload. via: LoadBalancer, NodePort, Ingress or a Gateway API route kind. */
export interface VulnerabilityRoute {
  via: string
  namespace: string
  name: string
}

/** A workload with a route from outside the cluster; never a container. */
export interface ExposedWorkload {
  kind: string
  group: string
  namespace: string
  name: string
  /** At most three in a list read; routesTotal counts them all. */
  routes: VulnerabilityRoute[]
  routesTotal?: number
}

/**
 * The row's workloads with a route from outside the cluster, capped in a list
 * read; exposedTotal is the full count.
 */
export interface VulnerabilityExposure {
  exposed?: ExposedWorkload[]
  exposedTotal?: number
  /** None of the row's workloads is known exposed, but some are where Radar couldn't read every route kind. */
  exposureUnknown?: boolean
  /** The risky Pod settings of the row's workloads, together. Absent from an older Radar. */
  riskFactors?: VulnerabilityRiskFactor[]
}

/**
 * A Pod setting that widens what a compromised container reaches, read from
 * the workload's Pod specs with the Best practices checks' rules.
 * mayRunAsRoot: nothing in the spec rules root out and no UID is set, so the
 * image's USER decides; a workload that runs as root doesn't also carry it.
 */
export type VulnerabilityRiskFactor = 'privileged' | 'hostAccess' | 'runsAsRoot' | 'mayRunAsRoot' | 'dangerousCapabilities' | 'privilegeEscalation' | 'hostPort'

/** A setting behind a risk factor: the Best practices check that flags it, in that check's words. */
export interface VulnerabilityRiskSetting {
  factor: VulnerabilityRiskFactor
  /** Absent where no check flags the setting (a host port). */
  check?: string
  message: string
}

/** A workload with a risk factor, never a container. */
export interface RiskyWorkload {
  kind: string
  group: string
  namespace: string
  name: string
  factors: VulnerabilityRiskFactor[]
  settings: VulnerabilityRiskSetting[]
}

/** CISA Known Exploited Vulnerabilities entry. dueDate is the BOD 22-01 federal remediation date. */
export interface VulnerabilityKEV {
  dateAdded: string
  dueDate: string
  /** "known" when CISA knows of ransomware campaigns using it; "unknown" is CISA's word for not known, not "no". */
  ransomwareUse: 'known' | 'unknown'
  requiredAction?: string
  name?: string
}

/** FIRST EPSS: probability of exploitation in the next 30 days, and its percentile among scored CVEs. */
export interface VulnerabilityEPSS {
  score: number
  percentile: number
}

/** One feed's copy. Only `ready` lets a missing entry mean "not listed". */
export interface VulnerabilityFeedStatus {
  state: 'ready' | 'loading' | 'unavailable' | 'disabled'
  origin?: 'public' | 'mirror' | 'file'
  version?: string
  count?: number
  loadedAt?: string
  /** When Radar last tried to load the feed, whether or not that worked. */
  checkedAt?: string
  /** Off because feed downloads are turned off and the feed is a URL; a file would load. */
  downloadsOff?: boolean
  stale?: boolean
  error?: string
}

export interface VulnerabilityIntel {
  kev: VulnerabilityFeedStatus
  epss: VulnerabilityFeedStatus
}

/** Rows carrying KEV and EPSS. Absent entries mean "not listed" only when the feed is ready. */
export interface VulnerabilityIntelFields {
  kev?: VulnerabilityKEV
  epss?: VulnerabilityEPSS
}

export interface VulnerabilityFinding extends VulnerabilityIntelFields {
  id: string
  severity: VulnerabilitySeverity
  /** The scanner gave no severity; this is the CVSS rating of score. */
  severityFromScore?: boolean
  score?: number
  package: string
  installedVersion: string
  fixedVersion?: string
  /** The smallest fixed version above the installed one, when Radar can order the package's versions. */
  fixTarget?: string
  packageType?: string
  title?: string
  link?: string
  /** The scanner's package URL (purl) for this package version. */
  packageUrl?: string
}

/** The tool that wrote an image's newest report. */
export interface VulnerabilityScanner {
  name: string
  version?: string
}

export interface VulnerableImage extends VulnerabilityExposure {
  id: string
  image: string
  digest?: string
  os?: string
  /** The scanner reports the OS release as end of life (Trivy's eosl). */
  osEndOfLife?: boolean
  scanner?: VulnerabilityScanner
  scannedAt: string
  counts: VulnerabilityCounts
  fixable: VulnerabilityCounts
  matching: number
  /** Past the request's findings budget: counts unknown, not zero. */
  findingsUnread?: boolean
  /** Distinct CVEs in the image that KEV lists. */
  kevCves?: number
  workloads: VulnerabilityWorkloadRef[]
  workloadsTotal: number
  findings: VulnerabilityFinding[]
  findingsTotal: number
  report: { kind: string; group?: string; namespace?: string; name: string }
}

export interface VulnerabilityCVEImage {
  imageId: string
  image: string
  packages: { package: string; installedVersion: string; fixedVersion?: string; fixTarget?: string }[]
  workloads: VulnerabilityWorkloadRef[]
  workloadsTotal: number
}

export interface VulnerabilityCVE extends VulnerabilityExposure, VulnerabilityIntelFields {
  id: string
  severity: VulnerabilitySeverity
  score?: number
  packages: string[]
  fixable: boolean
  /** Of `images`, the ones where every package the CVE is in has a fixed version. */
  fixableImages: number
  title?: string
  link?: string
  /** The earliest publication date among its findings; not when it was found here. */
  publishedAt?: string
  images: number
  workloads: number
  affected: VulnerabilityCVEImage[]
}

export interface VulnerabilityFix extends VulnerabilityExposure {
  package: string
  packageType?: string
  /** The lowest listed release that fixes every listed CVE; absent when none can be chosen from the scanner's versions. */
  to?: string
  /** Each distinct fixed-version text the scanner wrote, when there is no target. */
  fixedVersions?: string[]
  from: string[]
  severity: VulnerabilitySeverity
  counts: VulnerabilityCounts
  cves: string[]
  cvesTotal: number
  kevCves?: number
  images: number
  workloads: number
  affected: { imageId: string; image: string; installedVersions: string[]; workloads: VulnerabilityWorkloadRef[]; workloadsTotal: number }[]
}

export interface VulnerabilityWorkloadContainer {
  name: string
  image: string
  imageId?: string
  scanned: boolean
  scannedAt?: string
  findingsUnread?: boolean
  counts?: VulnerabilityCounts
  fixable?: VulnerabilityCounts
}

export interface VulnerabilityWorkload {
  kind: string
  group: string
  namespace: string
  name: string
  counts: VulnerabilityCounts
  fixable: VulnerabilityCounts
  kevCves?: number
  containers: VulnerabilityWorkloadContainer[]
  routes?: VulnerabilityRoute[]
  routesTotal?: number
  /** No route seen, but Radar couldn't read every route kind that could reach it. */
  exposureUnknown?: boolean
  riskFactors?: VulnerabilityRiskFactor[]
}

export interface VulnerabilitySummary {
  imagesScanned: number
  imagesClean: number
  imagesUnscanned: number
  imagesWithCritical: number
  /** Scanned images whose OS the scanner reports as end of life. Absent from an older Radar, which ignores the eol filter. */
  imagesOsEndOfLife?: number
  fixableCriticalHighCves: number
  workloadsWithCriticalOrHigh: number
  /** Distinct CVEs in scope that KEV lists; absent from an older Radar. */
  kevCves?: number
  workloads: number
  counts: VulnerabilityCounts
  newestScan?: string
  oldestScan?: string
}

/** Where a workload's manager deploys from; credentials removed. path is in that repository. */
export interface VulnerabilityOwnerSource {
  repo: string
  path?: string
  /** A Helm source's chart in a multi-source Argo CD Application, where the manager names no single chart. */
  chart?: string
}

/**
 * The Helm release, Argo CD Application or Flux Kustomization / HelmRelease
 * that deploys a workload. It names the app and the repository, never the
 * file to change: an image tag can come from CI, an override or a values file.
 */
export interface VulnerabilityOwnerManager {
  tool: 'helm' | 'argocd' | 'fluxcd'
  kind: string
  group?: string
  namespace: string
  name: string
  /** A Helm release's helm.sh/chart label (a subchart's workload names the subchart), or the chart a Flux or Argo CD source names. */
  chart?: string
  /** Empty for a Helm release, which records none, and where the caller can't read the manager or its source. */
  sources?: VulnerabilityOwnerSource[]
  /** Two or more Argo CD or Flux objects list the workload, or what runs it; this is the one Radar leads with. */
  shared?: boolean
}

/** What Radar knows of who owns a workload. A workload with nothing known is left out of `owners`. */
export interface VulnerabilityWorkloadOwner {
  kind: string
  group: string
  namespace: string
  name: string
  manager?: VulnerabilityOwnerManager
  /** No manager could be named, but the evidence doesn't say there is none. */
  managerUnknown?: boolean
  /** With managerUnknown: the caller's access stopped the lookup, so "none" was never checked. */
  managerUnchecked?: boolean
  team?: string
  teamFrom?: 'workload' | 'namespace'
}

/**
 * A kind that could name an owner which the caller's access kept Radar from
 * reading in full: an Argo CD or Flux kind, or Namespace for the team label.
 * partial: readable in some namespaces, not every one.
 */
export interface VulnerabilityOwnerRead {
  kind: string
  group?: string
  partial?: boolean
}

/** A shared read gap; `kinds` names what wasn't read, absent meaning the reports themselves. */
export type VulnerabilityGap = ReadGap

export interface VulnerabilitiesResponse {
  source: string
  view: VulnerabilityView
  summary: VulnerabilitySummary
  images?: VulnerableImage[]
  cves?: VulnerabilityCVE[]
  workloads?: VulnerabilityWorkload[]
  fixes?: VulnerabilityFix[]
  /** Scanned images with no findings, kept out of the rows unless searched for. */
  clean?: { id: string; image: string; osEndOfLife?: boolean; scannedAt: string; workloads: VulnerabilityWorkloadRef[]; workloadsTotal: number; report: VulnerableImage['report'] }[]
  /** Workloads whose every container is scanned and clean. */
  cleanWorkloads?: VulnerabilityWorkloadRef[]
  /** otherBuildScanned: Trivy's report is of another build of this tag, as after the tag moved. */
  unscanned?: ({ image: string; otherBuildScanned?: boolean; workloads: VulnerabilityWorkloadRef[]; workloadsTotal: number } & VulnerabilityExposure)[]
  /**
   * Present when this Radar checks exposure; absent from an older Radar, where
   * exposure is unknown, never none. gaps: route kinds Radar couldn't read.
   */
  exposure?: {
    gaps?: VulnerabilityGap[]
    /** Route kinds this cluster serves that Radar doesn't follow (Istio, Traefik IngressRoute, Contour, Knative). */
    unchecked?: { kind: string; group?: string }[]
  }
  /**
   * Present when this Radar reads risky Pod settings; absent from an older one.
   * workloads: those the rows name with any factor, with settings only for the
   * serious three and the factors the risk filter selects. counts: workloads
   * in scope with each factor, before the filters.
   */
  podRisk?: {
    workloads?: RiskyWorkload[]
    counts: Record<VulnerabilityRiskFactor, number>
  }
  /** The owners of the workloads the answer names. Present with `ownership` from a Radar that reads owners. */
  owners?: VulnerabilityWorkloadOwner[]
  /**
   * Absent from an older Radar: owners are unknown there. unavailable: why none could be read this time.
   * unchecked: what the caller's access kept Radar from reading; absent from a Radar that doesn't say.
   */
  ownership?: { teamLabel: string; unavailable?: string; unchecked?: VulnerabilityOwnerRead[] }
  /** The exploit-intelligence feeds; absent from a Radar that predates them, where KEV and EPSS are unknown. */
  intel?: VulnerabilityIntel
  coverage: {
    complete: boolean
    gaps: VulnerabilityGap[]
    inactiveReports: number
    truncated?: boolean
    rowsOmitted?: number
    cleanOmitted?: number
    unscannedOmitted?: number
  }
}

export interface VulnerabilitiesParams {
  view: VulnerabilityView
  namespaces?: string[]
  severities?: VulnerabilitySeverity[]
  fixableOnly?: boolean
  /** Only rows affecting a workload with a route from outside the cluster. */
  exposed?: boolean
  /** Only images whose OS the scanner reports as end of life. */
  osEndOfLife?: boolean
  /** Only rows affecting a workload with any of these risk factors. */
  risk?: VulnerabilityRiskFactor[]
  /** Only CVEs in CISA's KEV catalog. Send only to a Radar whose answers carry `intel`. */
  kev?: boolean
  query?: string
  workload?: { kind: string; group?: string; namespace: string; name: string }
}

export interface Java4ShellFinding {
  workload: VulnerabilityWorkloadRef
  container: string
  image: string
  digest: string
  version: string
  fixedIn?: string
  pods: number
  vbmiPods: number
  unknownCPUPods: number
  noVBMIByInstanceType?: Record<string, number>
  mitigationDeclaredPods: number
}

export const JAVA4SHELL_CVE = 'CVE-2026-114938'

export interface Java4ShellUnassessed {
  workload: VulnerabilityWorkloadRef
  container: string
  image: string
  digest?: string
  reason: string
  pods: number
}

export interface Java4ShellResult {
  findings: Java4ShellFinding[]
  containers: number
  matches: number
  findingGroups: number
  unassessed: Record<string, number>
  unassessedRows: Java4ShellUnassessed[]
  unassessedGroups: number
  authRequiredRegistries?: string[]
  rateLimitedRegistries?: string[]
  unaffectedByMajor?: Record<string, number>
  coverage: ResourceReadCoverage
  workload?: VulnerabilityWorkloadRef
}

export function useJava4ShellCheck(namespaces: string[], context: string, workload?: VulnerabilityWorkloadRef) {
  const checksDisabled = useIsFeatureDisabled('checks')
  const { guard } = useRadarFeature('runtimeAdvisoryChecks')
  const { guard: guardProgress, support: progressSupport } = useRadarFeature('runtimeAdvisoryProgress')
  const client = useQueryClient()
  const base = getApiBase()
  const query = new URLSearchParams()
  if (workload) {
    query.set('workloadKind', workload.kind)
    query.set('workloadGroup', workload.group)
    query.set('workloadNamespace', workload.namespace)
    query.set('workloadName', workload.name)
  } else if (namespaces.length > 0) {
    query.set('namespaces', [...namespaces].sort().join(','))
  }
  const suffix = query.size ? `?${query}` : ''
  const path = '/vulnerabilities/java4shell' + suffix
  const queryKey = ['java4shell', base, context, path]
  const progressKey = [...queryKey, 'progress']
  const activeKey = ['java4shell-active', base]
  const { data: progress } = useQuery<Java4ShellProgress | null>({ queryKey: progressKey, enabled: false })
  const { data: activeScan } = useQuery<AbortController | null>({ queryKey: activeKey, enabled: false, gcTime: 6 * 60 * 1000 })
  const check = useQuery({
    queryKey,
    queryFn: async (request) => {
      if (progressSupport !== 'supported') {
        return guard(() => fetchJSON<Java4ShellResult>(path, { signal: request.signal, cache: 'no-store' }))
      }
      if (client.getQueryData(activeKey)) throw new Error('A Java4Shell check is already running.')
      const scan = new AbortController()
      client.setQueryData(activeKey, scan)
      client.setQueryData(progressKey, null)
      // The streaming request can finish while the user visits another Radar view.
      try {
        return await guardProgress(() => streamJava4Shell(apiUrl('/vulnerabilities/java4shell/stream' + suffix, base), update => {
          client.setQueryData(progressKey, update)
        }, scan.signal))
      } finally {
        if (client.getQueryData(activeKey) === scan) client.setQueryData(activeKey, null)
      }
    },
    enabled: false,
    retry: false,
  })
  const cancel = !checksDisabled && activeScan ? () => activeScan.abort(new DOMException('Java4Shell check canceled.', 'AbortError')) : undefined
  return { ...maskDisabledQuery(check, checksDisabled), progress: checksDisabled ? undefined : progress, cancel }
}

interface Java4ShellProgress {
  done: number
  total: number
}

type Java4ShellStreamMessage =
  | { type: 'progress'; progress: Java4ShellProgress }
  | { type: 'result'; report: Java4ShellResult }
  | { type: 'error'; error: string }

export async function streamJava4Shell(url: string, onProgress: (progress: Java4ShellProgress) => void, signal?: AbortSignal): Promise<Java4ShellResult> {
  const response = await apiFetch(url, { cache: 'no-store', signal })
  if (!response.ok) {
    const { body, unknownRoute } = await readErrorResponse(response)
    throw new ApiError(body.error || httpStatusMessage(response.status, response.statusText), response.status, body, { unknownRoute })
  }
  if (!response.body) throw new Error('Radar did not return a Java4Shell scan.')

  const reader = response.body.getReader()
  const decoder = new TextDecoder()
  let pending = ''
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      pending += decoder.decode(value, { stream: true })
      let index: number
      while ((index = pending.indexOf('\n')) >= 0) {
        const message = JSON.parse(pending.slice(0, index)) as Java4ShellStreamMessage
        pending = pending.slice(index + 1)
        if (message.type === 'result') return message.report
        if (message.type === 'error') throw new Error(message.error)
        if (message.type === 'progress') onProgress(message.progress)
      }
    }
    throw new Error('The Java4Shell scan ended before Radar returned a result. Run the check again.')
  } finally {
    await reader.cancel().catch(() => {})
  }
}

// What an answer is about, apart from its filters: the workload and the
// namespaces. An answer about another one is never shown as a placeholder.
function subjectOfPath(path: unknown): string {
  if (typeof path !== 'string') return ''
  const q = new URLSearchParams(path.split('?')[1] ?? '')
  return [q.get('workloadKind'), q.get('workloadNamespace'), q.get('workloadName'), q.get('namespaces')].join('/')
}

/** The cluster doesn't serve the report kind: no scanner, not a failure. */
export function isKindUnknown(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404 && error.data?.error_code === 'kind_unknown'
}

/** A workload as the tab's `workload` URL filter writes it: Kind/namespace/name. */
export function workloadParam(w: { kind: string; namespace: string; name: string }): string {
  return `${w.kind}/${w.namespace}/${w.name}`
}

export function parseWorkloadParam(value: string | null): { kind: string; namespace: string; name: string } | undefined {
  const parts = (value ?? '').split('/')
  if (parts.length !== 3 || parts.some((p) => p === '')) return undefined
  return { kind: parts[0], namespace: parts[1], name: parts[2] }
}

// Trivy Operator's VulnerabilityReport is the one source the rollup reads;
// the Vulnerabilities tab, Home tile and drawer section show only when the
// cluster serves it.
export function hasVulnerabilityReports(resources: APIResource[] | undefined): boolean {
  return !!resources?.some((r) => r.group === 'aquasecurity.github.io' && r.name === 'vulnerabilityreports')
}

export function vulnerabilitiesPath(p: VulnerabilitiesParams): string {
  const params = new URLSearchParams()
  params.set('view', p.view)
  if (p.namespaces && p.namespaces.length > 0) params.set('namespaces', p.namespaces.join(','))
  if (p.severities && p.severities.length > 0) params.set('severity', p.severities.join(','))
  if (p.fixableOnly) params.set('fixable', '1')
  if (p.exposed) params.set('exposed', '1')
  if (p.osEndOfLife) params.set('eol', '1')
  if (p.risk && p.risk.length > 0) params.set('risk', p.risk.join(','))
  if (p.kev) params.set('kev', '1')
  if (p.query?.trim()) params.set('q', p.query.trim())
  if (p.workload) {
    params.set('workloadKind', p.workload.kind)
    params.set('workloadNamespace', p.workload.namespace)
    params.set('workloadName', p.workload.name)
    if (p.workload.group) params.set('workloadGroup', p.workload.group)
  }
  return `/vulnerabilities?${params.toString()}`
}

// GET /api/vulnerabilities/export: the same view and filters as CSV, listing
// every row and every value the table shortens.
/** What a CSV export lists: a view's rows, or every finding (one row per CVE, image and workload). */
export type VulnerabilityExportView = VulnerabilityView | 'findings'

export async function fetchVulnerabilitiesCSV(p: VulnerabilitiesParams, as: VulnerabilityExportView = p.view): Promise<string> {
  const query = new URLSearchParams(vulnerabilitiesPath(p).split('?')[1])
  query.set('view', as)
  const path = `/vulnerabilities/export?${query.toString()}`
  const response = await apiFetch(`${getApiBase()}${path}`, { cache: 'no-store' })
  if (!response.ok) {
    const { body, unknownRoute } = await readErrorResponse(response)
    throw new ApiError(body.error || httpStatusMessage(response.status, response.statusText), response.status, body, { unknownRoute })
  }
  return response.text()
}

// vulnerabilities-by-<view>-<cluster>-<YYYY-MM-DD>.csv, on the local date.
export function vulnerabilitiesCSVFilename(view: VulnerabilityExportView, cluster: string, now = new Date()): string {
  const safe = cluster.replace(/[^A-Za-z0-9._-]+/g, '-').replace(/^[-.]+|-+$/g, '') || 'cluster'
  const pad = (n: number) => String(n).padStart(2, '0')
  return `vulnerabilities-${view === 'findings' ? 'findings' : `by-${view}`}-${safe}-${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}.csv`
}

// GET /api/vulnerabilities. Filters run server-side so the summary always
// describes the unfiltered scope and every surface (REST, MCP) filters alike.
/** Looks up a workload's owner; the container, if any, is ignored. */
export type OwnerLookup = (w: { kind: string; group?: string; namespace: string; name: string }) => VulnerabilityWorkloadOwner | undefined

export function ownerLookup(owners: VulnerabilityWorkloadOwner[] | undefined): OwnerLookup {
  const byKey = new Map((owners ?? []).map((o) => [`${o.namespace}/${o.group}/${o.kind}/${o.name}`, o]))
  return (w) => byKey.get(`${w.namespace}/${w.group ?? ''}/${w.kind}/${w.name}`)
}

// Radar reports a feed as loading for at most 30 seconds after it starts
// asking Radar Cloud, then as ready or unavailable.
const INTEL_LOADING_RECHECK = 45_000

/**
 * How soon a read refreshes. The tab's tables can run to megabytes and scans
 * change hourly, so they refresh every five minutes; Home's totals and one
 * workload's rows are small and stay at a minute. KEV and EPSS never make it
 * poll: a first answer whose feeds are still loading gets one look once
 * Radar has stopped reporting them as loading, then the usual interval.
 */
export function vulnerabilitiesRefetchInterval(p: Pick<VulnerabilitiesParams, 'view' | 'workload'>, data: VulnerabilitiesResponse | undefined, answers: number): number {
  const normal = p.view === 'summary' || p.workload ? 60_000 : 300_000
  const intel = data?.intel
  const loading = !!intel && (intel.kev.state === 'loading' || intel.epss.state === 'loading')
  return loading && answers <= 1 ? Math.min(normal, INTEL_LOADING_RECHECK) : normal
}

export function useVulnerabilities(p: VulnerabilitiesParams, enabled = true) {
  const checksDisabled = useIsFeatureDisabled('checks')
  const { guard, gatedKey } = useRadarFeature('vulnerabilities')
  const path = vulnerabilitiesPath(p)
  const query = useQuery<VulnerabilitiesResponse>({
    queryKey: ['vulnerabilities', path, ...gatedKey],
    queryFn: ({ signal }) => guard(() => fetchJSON<VulnerabilitiesResponse>(path, signal)),
    enabled: !checksDisabled && enabled,
    // A read that settles by itself (the kind still syncing on a cold start,
    // the connection just changed) keeps retrying, so callers show their
    // loading state rather than an error.
    retry: (failures, error) => (readSettles(error) ? failures < 8 : shouldRetryRadarQuery(failures, error)),
    staleTime: 30_000,
    refetchInterval: (query) => vulnerabilitiesRefetchInterval(p, query.state.data, query.state.dataUpdateCount),
    refetchIntervalInBackground: false,
    // Keep showing the last answer, dimmed, while the tab's filters or view
    // change (the summary is the same in every view; a caller shows rows
    // only once data.view matches), but never carry one workload's or
    // namespace scope's answer to another.
    placeholderData: checksDisabled
      ? undefined
      : (prev, prevQuery) => (subjectOfPath(prevQuery?.queryKey[1]) === subjectOfPath(path) ? prev : undefined),
  })
  return maskDisabledQuery(query, checksDisabled)
}

// Whether a failed read settles by itself: Radar still loading the kind or
// Radar Cloud's KEV catalog, or its connection just changed. A 503 naming
// something to fix doesn't.
export function readSettles(error: unknown): boolean {
  if (!(error instanceof ApiError)) return false
  const code = error.data?.error_code
  if (error.status === 503 && code === 'kev_loading') return true
  return error.status === 409 || (error.status === 503 && (code === undefined || readActionFor(code) === 'retry'))
}
