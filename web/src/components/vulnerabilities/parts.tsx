import { createContext, useContext, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { clsx } from 'clsx'
import { Flame, Globe, ShieldAlert } from 'lucide-react'
import type { LucideIcon } from 'lucide-react'
import { Tooltip, WithTooltip } from '../ui/Tooltip'
import { Badge } from '@skyhook-io/k8s-ui/components/ui/Badge'
import { CertaintyGlyph, gapReasonText, VULN_SEVERITY_BAR, VULN_SEVERITY_TEXT, type Certainty } from '@skyhook-io/k8s-ui'
import { SEVERITY_TEXT } from '@skyhook-io/k8s-ui/utils/badge-colors'
import { TRANSITION_MENU, overlayExitMs, overlayTransitionStyle } from '@skyhook-io/k8s-ui/utils/animation'
import { useAnimatedUnmount } from '../../hooks/useAnimatedUnmount'
import type {
  ExposedWorkload,
  RiskyWorkload,
  VulnerabilityRiskFactor,
  VulnerabilityRiskSetting,
  VulnerabilitiesResponse,
  VulnerabilityCounts,
  VulnerabilityEPSS,
  VulnerabilityFeedStatus,
  VulnerabilityGap,
  VulnerabilityIntel,
  VulnerabilityKEV,
  VulnerabilityRoute,
  VulnerabilitySeverity,
  VulnerabilityWorkloadRef,
} from '../../api/vulnerabilities'

export const SEVERITIES: { key: VulnerabilitySeverity; label: string; letter: string }[] = [
  { key: 'critical', label: 'Critical', letter: 'C' },
  { key: 'high', label: 'High', letter: 'H' },
  { key: 'medium', label: 'Medium', letter: 'M' },
  { key: 'low', label: 'Low', letter: 'L' },
]

const upper = (s: VulnerabilitySeverity) => s.toUpperCase()

const InRowSummaryContext = createContext(false)

/**
 * Marks a row's summary: the content beside its toggle, which the toggle
 * takes its name from. A tooltip's trigger there doesn't take focus, which
 * would add a Tab stop for every tip in every row, nor carry its tip as a
 * label, which would become part of the toggle's name. The tip still shows
 * on hover.
 */
export function InRowSummary({ children }: { children: ReactNode }) {
  return <InRowSummaryContext.Provider value>{children}</InRowSummaryContext.Provider>
}

/** A tooltip trigger's focus and label: none in a row's summary, where its text alone counts. */
export function useTipTarget(label?: string): { tabIndex?: number; 'aria-label'?: string } {
  if (useContext(InRowSummaryContext)) return {}
  return label ? { tabIndex: 0, 'aria-label': label } : { tabIndex: 0 }
}

export function totalFindings(c: VulnerabilityCounts): number {
  return c.critical + c.high + c.medium + c.low + c.unknown
}

/** Stacked bar of findings per severity; letters keep it readable without color. */
export function SeverityBar({ counts, className }: { counts: VulnerabilityCounts; className?: string }) {
  const total = totalFindings(counts)
  return (
    <div className={clsx('flex min-w-0 flex-col gap-1', className)}>
      <div className="flex h-1.5 overflow-hidden rounded-full bg-theme-elevated" aria-hidden>
        {total > 0 && [...SEVERITIES, { key: 'unknown' as const }].map(({ key }) => (
          counts[key] > 0 ? <span key={key} className={VULN_SEVERITY_BAR[upper(key)]} style={{ width: `${(100 * counts[key]) / total}%` }} /> : null
        ))}
      </div>
      <SeverityCounts counts={counts} />
    </div>
  )
}

/**
 * An image reference split for display: the last path segment with its tag
 * (what tells images apart) and the registry/repository path before it.
 */
export function imageParts(ref: string): { name: string; path: string } {
  const bare = ref.split('@')[0]
  const slash = bare.lastIndexOf('/')
  return slash < 0 ? { name: bare, path: '' } : { name: bare.slice(slash + 1), path: bare.slice(0, slash) }
}

/**
 * An image's name and tag, with the full reference on hover, and the
 * scanned digest under it when there is one: rows leave the digest out.
 */
export function ImageName({ image, digest, className }: { image: string; digest?: string; className?: string }) {
  const { name } = imageParts(image)
  const label = <span className={clsx('truncate font-mono', className)}>{name}</span>
  if (!digest || image.includes(digest)) return <WithTooltip tip={image}>{label}</WithTooltip>
  return (
    <Tooltip content={<span className="flex flex-col gap-0.5"><span>{image}</span><span className="opacity-80">{digest}</span></span>} delay={300}>
      {label}
    </Tooltip>
  )
}

export function SeverityCounts({ counts }: { counts: VulnerabilityCounts }) {
  if (totalFindings(counts) === 0) {
    return <span className="text-xs text-theme-text-tertiary">No CVEs reported</span>
  }
  // Zeros are left out: "H 1" reads faster than "C 0 H 1 M 0 L 0".
  return (
    <span className="flex flex-wrap gap-x-2.5 font-mono text-xs tabular-nums">
      {SEVERITIES.filter(({ key }) => counts[key] > 0).map(({ key, letter, label }) => (
        <WithTooltip key={key} tip={`${counts[key]} ${label}`}>
          <span className={VULN_SEVERITY_TEXT[upper(key)]}>{letter}&thinsp;{counts[key]}</span>
        </WithTooltip>
      ))}
      {counts.unknown > 0 && (
        <WithTooltip tip={`${counts.unknown} not yet rated by the scanner`}>
          <span className="text-theme-text-tertiary">? {counts.unknown}</span>
        </WithTooltip>
      )}
    </span>
  )
}

/**
 * A severity in a table cell: its word in the severity's colour, no pill,
 * so the colour that decides priority stands out from the marks around it.
 * fromScore: the scanner gave no severity; Radar rated the CVSS score.
 */
export function SeverityText({ severity, fromScore, score }: { severity: VulnerabilitySeverity; fromScore?: boolean; score?: number }) {
  const label = SEVERITIES.find((s) => s.key === severity)?.label ?? 'Unknown'
  const text = <span className={clsx('w-fit justify-self-start text-xs font-medium', VULN_SEVERITY_TEXT[upper(severity)], fromScore && 'underline decoration-dotted underline-offset-2')}>{label}</span>
  return fromScore ? <WithTooltip tip={`Trivy gave no severity; rated from its CVSS score${score !== undefined ? ` (${score.toFixed(1)})` : ''}`}>{text}</WithTooltip> : text
}

/**
 * An installed version and the one to move to. The scanner lists one fix
 * per maintained branch ("v0.38.0, v0.36.1"); the target is the smallest
 * above the installed version, with the full list on hover. When Radar
 * couldn't pick a target, the scanner's list stands as written, without
 * an arrow or the color of a recommendation.
 */
export function FixVersion({ installed, fixed, target, showInstalled = true, className }: { installed: string; fixed?: string; target?: string; showInstalled?: boolean; className?: string }) {
  if (!target && fixed) {
    return (
      <WithTooltip tip={`Installed ${installed}. The scanner lists ${fixed} as fixed, but Radar couldn't confirm it's above the installed version.`}>
        <span className={clsx('min-w-0 truncate font-mono text-theme-text-secondary', className)}>
          {showInstalled && <span className="text-theme-text-tertiary">{installed} · </span>}fixed in {fixed}
        </span>
      </WithTooltip>
    )
  }
  const tip = target ? `${installed} → ${target}${fixed && fixed !== target ? ` (fixed releases: ${fixed})` : ''}` : undefined
  return (
    <WithTooltip tip={tip}>
      {/* The installed side gives way first: the target is what to act on. */}
      <span className={clsx('flex min-w-0 items-baseline font-mono', className)}>
        {showInstalled && <span className="min-w-0 shrink-[100] truncate text-theme-text-tertiary">{installed}</span>}
        {showInstalled && <span className="shrink-0 whitespace-pre text-theme-text-tertiary"> → </span>}
        {target ? <span className={clsx('min-w-0 truncate', SEVERITY_TEXT.success)}>{target}</span> : <span className="min-w-0 truncate text-theme-text-tertiary">no fix yet</span>}
      </span>
    </WithTooltip>
  )
}

// Keys are the scanner's package types and, for reports without them, the
// ecosystem Radar reads from the package URL (deb, pypi, golang, …).
const ECOSYSTEMS: Record<string, string> = {
  deb: 'OS package (deb)', apk: 'OS package (apk)', rpm: 'OS package (rpm)',
  pypi: 'Python package', gem: 'Ruby gem', cocoapods: 'CocoaPods pod', maven: 'Java library', golang: 'Go module',
  cargo: 'Rust crate', pub: 'Dart package', hex: 'Elixir package', swift: 'Swift package', rustbinary: 'Rust crate, compiled in',
  debian: 'Debian package', ubuntu: 'Ubuntu package', alpine: 'Alpine package', wolfi: 'Wolfi package', chainguard: 'Chainguard package',
  redhat: 'RPM package', centos: 'RPM package', rocky: 'RPM package', alma: 'RPM package', amazon: 'RPM package', oracle: 'RPM package',
  fedora: 'RPM package', suse: 'RPM package', 'cbl-mariner': 'RPM package', azurelinux: 'RPM package', photon: 'RPM package',
  gobinary: 'Go module, compiled in', gomod: 'Go module', npm: 'npm package', 'node-pkg': 'npm package', yarn: 'npm package', pnpm: 'npm package', bun: 'npm package',
  'python-pkg': 'Python package', pip: 'Python package', pipenv: 'Python package', poetry: 'Python package', uv: 'Python package',
  jar: 'Java library', pom: 'Java library', gradle: 'Java library', sbt: 'Java library',
  gemspec: 'Ruby gem', bundler: 'Ruby gem', 'rust-binary': 'Rust crate, compiled in',
  composer: 'PHP package', nuget: '.NET package', 'dotnet-core': '.NET package',
}

/** The scanner's package type in words ("gobinary" → "Go module, compiled in"). */
export function ecosystemLabel(packageType?: string): string | undefined {
  if (!packageType) return undefined
  return ECOSYSTEMS[packageType.toLowerCase()] ?? packageType
}

type WorkloadKey = { kind: string; namespace: string; name: string }

/** A row's exposed workloads by kind/namespace/name, so any container of one matches. */
export type ExposureLookup = Map<string, ExposedWorkload>

const exposureKey = (w: WorkloadKey) => `${w.kind}/${w.namespace}/${w.name}`

export function exposureLookup(exposed: ExposedWorkload[] | undefined): ExposureLookup {
  return new Map((exposed ?? []).filter((w) => w.routes.length > 0).map((w) => [exposureKey(w), w]))
}

export function routesFor(exposure: ExposureLookup | undefined, w: WorkloadKey): ExposedWorkload | undefined {
  return exposure?.get(exposureKey(w))
}

export function routeText(r: VulnerabilityRoute): string {
  return `${r.via} ${r.namespace}/${r.name}`
}

/** "A, B, C and 197 more": the routes listed, and how many the list leaves out. */
export function routeListText(routes: VulnerabilityRoute[], total = routes.length): string {
  const more = total - routes.length
  return `${routes.map(routeText).join(', ')}${more > 0 ? ` and ${more} more` : ''}`
}

export function routesTip(routes: VulnerabilityRoute[], total = routes.length): string {
  return `Exposed via ${routeListText(routes, total)}`
}

/**
 * The words and mark for exposure, in one place. "Exposed" is the term
 * container security tools use for a workload reachable from outside the
 * cluster (Sysdig: "publicly or ingress exposed"); it doesn't claim the
 * internet, which tools keep for "internet-facing"; the tooltips say it may
 * be internal only. The globe stays as the mark people recognise for exposure.
 */
export const EXPOSURE = {
  icon: Globe as LucideIcon,
  chip: 'Exposed',
  column: 'Exposed via',
  unknown: 'Exposure unknown',
  chipTip: "Only rows affecting a workload reachable from outside the cluster: a LoadBalancer or NodePort Service, or an Ingress or Gateway API route with an address. It may be internal only; firewalls, security groups and NetworkPolicies aren't checked. Not counted yet: hostNetwork and hostPort Pods, service meshes and custom routers.",
  unknownTip: "Radar couldn't read every route kind that could reach this workload, so it may be exposed.",
}

/** The mark on a workload with a route from outside the cluster; absence gets none. */
export function ExposedMark({ exposed, tip }: { exposed?: ExposedWorkload; tip?: string }) {
  const text = tip ?? (exposed ? routesTip(exposed.routes, exposed.routesTotal) : undefined)
  const Icon = EXPOSURE.icon
  return (
    <WithTooltip tip={text}>
      <Icon className="h-3 w-3 shrink-0 self-center text-theme-text-secondary" role="img" aria-label={text} />
    </WithTooltip>
  )
}

const workloadKey = (w: VulnerabilityWorkloadRef) => `${w.group}/${w.kind}/${w.namespace}/${w.name}`

/** The distinct workloads in a list of workload containers. */
export function distinctWorkloads(workloads: VulnerabilityWorkloadRef[]): VulnerabilityWorkloadRef[] {
  return [...new Map(workloads.map((w) => [workloadKey(w), w])).values()]
}

/**
 * The names behind a row's workload count, for its tooltip: "web, worker
 * and 4 more, in 2 namespaces". total is how many workloads the row counts,
 * when the list is capped; capped says the list is cut short with no total.
 * first names the workloads to lead with, so the row's exposure and risk
 * badge each have a name in the list.
 */
export function workloadNamesTip(workloads: VulnerabilityWorkloadRef[], { total, capped = false, listed = 6, first = [] }: { total?: number; capped?: boolean; listed?: number; first?: ((w: VulnerabilityWorkloadRef) => boolean)[] } = {}): string | undefined {
  const distinct = distinctWorkloads(workloads)
  if (distinct.length === 0) return undefined
  const rank = (w: VulnerabilityWorkloadRef) => {
    const i = first.findIndex((f) => f(w))
    return i < 0 ? first.length : i
  }
  const all = distinct.map((w, i) => ({ w, i })).sort((a, b) => rank(a.w) - rank(b.w) || a.i - b.i).map(({ w }) => w)
  const names = all.slice(0, listed).map((w) => w.name)
  const more = (total ?? all.length) - names.length
  const named = more > 0 ? `${names.join(', ')} and ${more} more` : capped ? `${names.join(', ')} and more` : listWords(names)
  const namespaces = distinctNamespaces(all)
  const partial = capped || (total !== undefined && total > all.length)
  return `${named}, in ${partial ? 'at least ' : ''}${namespaces} ${namespaces === 1 ? 'namespace' : 'namespaces'}`
}

/**
 * The tooltip for a count of workloads that lists no names: how many are
 * externally exposed, and the first few with their routes.
 */
export function exposedCountTip(exposed: ExposedWorkload[], exposedTotal: number, workloads?: number, listed = 3): string {
  const shown = exposed.slice(0, listed).map((w) => `${w.name} (${routeListText(w.routes, w.routesTotal)})`)
  const more = exposedTotal - shown.length
  // By image the row counts containers, which can't be set against workloads.
  const lead = workloads === undefined
    ? `${exposedTotal} ${exposedTotal === 1 ? 'workload running it is' : 'workloads running it are'}`
    : `${exposedTotal} of ${workloads} ${workloads === 1 ? 'workload is' : 'workloads are'}`
  return `${lead} exposed: ${shown.join(', ')}${more > 0 ? ` and ${more} more` : ''}`
}

/**
 * "3 exposed" with the mark, after a row's workload count; "exposure
 * unknown" when none is known exposed but some may be; nothing otherwise.
 * workloads is the count beside it when exact, for the tooltip's "N of M".
 */
export function ExposedCount({ exposed, total, workloads, unknown }: { exposed?: ExposedWorkload[]; total?: number; workloads?: number; unknown?: boolean }) {
  const Icon = EXPOSURE.icon
  const tip = total ? exposedCountTip(exposed ?? [], total, workloads) : `${EXPOSURE.unknown}. ${EXPOSURE.unknownTip}`
  const target = useTipTarget(tip)
  if (!total) {
    if (!unknown) return null
    return (
      <WithTooltip tip={EXPOSURE.unknownTip}>
        <span className="whitespace-nowrap text-xs text-theme-text-tertiary" {...target}>{EXPOSURE.unknown.toLowerCase()}</span>
      </WithTooltip>
    )
  }
  const text = `${total} exposed`
  return (
    <WithTooltip tip={tip}>
      <span className="inline-flex items-center gap-1 whitespace-nowrap text-xs text-theme-text-secondary" {...target}>
        <Icon className="h-3 w-3 shrink-0" aria-hidden />
        {text}
      </span>
    </WithTooltip>
  )
}

/**
 * The words for risky Pod settings, in one place; the CSV uses the same
 * labels (TestRiskLabelsMatchTheScreen). They follow the Best practices
 * checks (Privileged container, Run as non-root, Host network/PID/IPC,
 * sensitive host path, runtime socket, privilege escalation, capabilities)
 * and claim no more than the Pod spec shows: with no UID set, the image's
 * USER decides, which Radar doesn't read, so the word is "may". Listed
 * most serious first: the order the risk filter and the risk badge use.
 */
export const RISK_FACTORS: Record<VulnerabilityRiskFactor, { label: string; tip: string }> = {
  privileged: { label: 'Privileged', tip: 'Privileged mode gives a container every host capability, so compromising it reaches the node.' },
  hostAccess: { label: 'Host access', tip: "Sharing the host's network, PID or IPC namespace, or mounting the container runtime socket or a sensitive host path, lets a compromised container reach the node." },
  runsAsRoot: { label: 'Runs as root', tip: 'runAsUser is 0: a compromised process is root in its container.' },
  mayRunAsRoot: { label: 'May run as root', tip: "Nothing in the Pod spec rules root out (runAsNonRoot, or a non-root runAsUser), so the image's USER decides. Radar doesn't read the image's USER." },
  dangerousCapabilities: { label: 'Dangerous capabilities', tip: 'Added capabilities such as SYS_ADMIN, NET_ADMIN or ALL give near-root powers; NET_RAW, SYS_PTRACE, MKNOD and DAC_OVERRIDE allow packet spoofing, process injection or device access. The same lists the capability checks use.' },
  privilegeEscalation: { label: 'Allows privilege escalation', tip: "allowPrivilegeEscalation isn't set to false, so a process can gain more privileges than its parent, through a setuid binary for example. Most specs leave it unset." },
  hostPort: { label: 'Host port', tip: "A container binds a port on the node's own address, so it answers there without a Service. The Exposed mark doesn't count host ports." },
}

export const RISK_ORDER = Object.keys(RISK_FACTORS) as VulnerabilityRiskFactor[]

/**
 * The factors that always bring up the risk badge. The others are common,
 * so they bring it up only while the risk filter selects them, and
 * otherwise count in its "+N".
 */
export const SERIOUS_RISKS: VulnerabilityRiskFactor[] = ['privileged', 'hostAccess', 'runsAsRoot']

/** The answer's risky workloads by group/kind/namespace/name; any container of one matches. */
export type RiskLookup = Map<string, RiskyWorkload>

type RiskKey = WorkloadKey & { group: string }

const riskKey = (w: RiskKey) => `${w.group}/${exposureKey(w)}`

export function riskLookup(podRisk: VulnerabilitiesResponse['podRisk']): RiskLookup {
  return new Map((podRisk?.workloads ?? []).map((w) => [riskKey(w), w]))
}

/**
 * The view's risk lookup, so a workload name anywhere in the tables can carry
 * its marks, the factors the risk filter selects, which show as marks too,
 * and how to open a workload the risk badge's popover names.
 */
export const RiskContext = createContext<{ lookup: RiskLookup; selected: ReadonlySet<VulnerabilityRiskFactor>; onOpen?: (w: RiskKey) => void } | undefined>(undefined)

export function useWorkloadRisk(w: RiskKey): RiskyWorkload | undefined {
  return useContext(RiskContext)?.lookup.get(riskKey(w))
}

/** The risk badge's words: its lead factor and how many more, or null for no badge. */
export function riskBadgeLabel(factors: VulnerabilityRiskFactor[] | undefined, selected?: ReadonlySet<VulnerabilityRiskFactor>): string | null {
  const present = RISK_ORDER.filter((f) => factors?.includes(f))
  const lead = present.find((f) => SERIOUS_RISKS.includes(f) || selected?.has(f))
  if (!lead) return null
  return present.length > 1 ? `${RISK_FACTORS[lead].label} +${present.length - 1}` : RISK_FACTORS[lead].label
}

/** The risk badge's name: "Privileged and 5 more risky settings", or null for no badge. */
export function riskBadgeSummary(factors: VulnerabilityRiskFactor[] | undefined, selected?: ReadonlySet<VulnerabilityRiskFactor>): string | null {
  const present = RISK_ORDER.filter((f) => factors?.includes(f))
  const lead = present.find((f) => SERIOUS_RISKS.includes(f) || selected?.has(f))
  if (!lead) return null
  const more = present.length - 1
  return more > 0 ? `${RISK_FACTORS[lead].label} and ${more} more risky ${more === 1 ? 'setting' : 'settings'}` : RISK_FACTORS[lead].label
}

/**
 * A factor's name in the risk popover, and one short line on why it matters.
 * The longer explanations stay with the risk filter and the docs.
 */
export const RISK_WHY: Record<VulnerabilityRiskFactor, { label: string; why: string }> = {
  privileged: { label: 'Privileged', why: 'Full access to the node if compromised' },
  hostAccess: { label: 'Host access', why: "Shares the node's network, processes or files" },
  runsAsRoot: { label: 'Runs as root', why: 'Root inside the container' },
  mayRunAsRoot: { label: 'May run as root', why: 'No user set, so the image decides' },
  dangerousCapabilities: { label: 'Dangerous capabilities', why: 'Kernel powers beyond the default set' },
  privilegeEscalation: { label: 'Privilege escalation', why: 'A process can gain more privileges' },
  hostPort: { label: 'Host port', why: 'Listens directly on a node port' },
}

// What the factor itself states, whatever the workload: each factor's rule
// (pkg/audit PodRisks) admits only this setting.
const RISK_RULE: Partial<Record<VulnerabilityRiskFactor, string>> = {
  runsAsRoot: 'runAsUser 0',
  mayRunAsRoot: 'runAsNonRoot not set',
  privilegeEscalation: 'not disabled',
}

const HOST_NAMESPACES: Record<string, string> = { hostNetwork: 'hostNetwork', hostPID: 'hostPID', hostIPC: 'hostIPC' }

// The key setting in one of the checks' messages, such as "Volume "x" mounts
// sensitive host path /etc" → "hostPath /etc"; null where there is none.
function settingKey(s: VulnerabilityRiskSetting): string | null {
  switch (s.factor) {
    case 'hostAccess': {
      if (s.check && HOST_NAMESPACES[s.check]) return HOST_NAMESPACES[s.check]
      if (/root filesystem/.test(s.message)) return 'hostPath /'
      const path = s.message.match(/\s(\/\S*)$/)?.[1]
      return path ? `hostPath ${path}` : null
    }
    case 'dangerousCapabilities':
      return s.message.match(/capability (\S+)$/)?.[1] ?? null
    case 'hostPort':
      return s.message.match(/host port (\d+)/)?.[1] ?? null
    default:
      return null
  }
}

const MAX_EVIDENCE = 3

/**
 * The specific settings behind a factor on these workloads, short: "hostNetwork,
 * hostPID", "SYS_ADMIN", "9100". Read from the settings the answer carries,
 * which come only for the serious factors and the ones the risk filter
 * selects; a factor whose rule admits one setting says it without them.
 * Empty for Privileged, whose evidence is the workloads, and where nothing
 * specific is known.
 */
export function riskEvidence(factor: VulnerabilityRiskFactor, workloads: RiskyWorkload[]): string[] {
  if (RISK_RULE[factor]) return [RISK_RULE[factor]!]
  const keys = workloads.flatMap((w) => w.settings.filter((s) => s.factor === factor).map(settingKey))
  const distinct = [...new Set(keys.filter((k): k is string => !!k))]
  return distinct.length > MAX_EVIDENCE ? [...distinct.slice(0, MAX_EVIDENCE), `+${distinct.length - MAX_EVIDENCE} more`] : distinct
}

export interface RiskEntry {
  factor: VulnerabilityRiskFactor
  label: string
  why: string
  serious: boolean
  /** The settings behind it, short; see riskEvidence. */
  evidence: string[]
  /** The workloads to name with it, carrying the factor; empty when the popover is one workload's and its settings say enough. */
  workloads: RiskyWorkload[]
}

/**
 * The risk popover's entries: one per factor, serious first, then the
 * others in RISK_ORDER. own: the popover is one workload's, so it names
 * the workload only where nothing else says what was found.
 */
export function riskEntries(factors: VulnerabilityRiskFactor[] | undefined, workloads: RiskyWorkload[], own = false): RiskEntry[] {
  const present = RISK_ORDER.filter((f) => factors?.includes(f))
  const ordered = [...present.filter((f) => SERIOUS_RISKS.includes(f)), ...present.filter((f) => !SERIOUS_RISKS.includes(f))]
  return ordered.map((f) => {
    const carrying = workloads.filter((w) => w.factors.includes(f))
    const evidence = f === 'privileged' ? [] : riskEvidence(f, carrying)
    const named = f === 'privileged' || evidence.length === 0 || !own
    return { factor: f, ...RISK_WHY[f], serious: SERIOUS_RISKS.includes(f), evidence, workloads: named ? carrying : [] }
  })
}

const POPOVER_WIDTH = 288

/**
 * A row's or workload's risk factors as one small gray badge: the most
 * serious factor and a count of the rest, "Privileged +2". Only a serious
 * factor, or one the risk filter selects, brings it up: the common ones
 * alone would put it on nearly every row. It is a button: a click opens a
 * popover with every factor, what was found and why it matters, each
 * workload named a link to it. workloads are the risky workloads behind the
 * badge; own marks a workload's own badge.
 */
export function RiskBadge({ factors, workloads = [], own = false, className }: { factors?: VulnerabilityRiskFactor[]; workloads?: RiskyWorkload[]; own?: boolean; className?: string }) {
  const risk = useContext(RiskContext)
  const label = riskBadgeLabel(factors, risk?.selected)
  const summary = riskBadgeSummary(factors, risk?.selected)
  const [open, setOpen] = useState(false)
  const { shouldRender, isOpen } = useAnimatedUnmount(open, overlayExitMs('menu'))
  const buttonRef = useRef<HTMLButtonElement | null>(null)
  const panelRef = useRef<HTMLDivElement | null>(null)
  const [anchor, setAnchor] = useState<{ left: number; top: number } | null>(null)
  const panelId = useId()

  const placed = anchor !== null

  const close = (refocus = true) => {
    setOpen(false)
    if (refocus) buttonRef.current?.focus()
  }

  // Runs again once the popover is drawn (placed), to measure its height.
  useLayoutEffect(() => {
    if (!open) return
    const place = () => {
      const r = buttonRef.current?.getBoundingClientRect()
      if (!r) return
      const height = panelRef.current?.offsetHeight ?? 0
      const below = r.bottom + 4
      // Above the badge when it wouldn't fit below, as near a page's end.
      const top = height > 0 && below + height > window.innerHeight - 8 && r.top - 4 - height >= 8 ? r.top - 4 - height : below
      setAnchor({ left: Math.max(8, Math.min(r.left, window.innerWidth - POPOVER_WIDTH - 8)), top })
    }
    place()
    window.addEventListener('scroll', place, true)
    window.addEventListener('resize', place)
    return () => {
      window.removeEventListener('scroll', place, true)
      window.removeEventListener('resize', place)
    }
  }, [open, shouldRender, placed])

  useEffect(() => {
    if (open && placed && shouldRender) panelRef.current?.focus()
  }, [open, placed, shouldRender])

  useEffect(() => {
    if (!open) return
    const onDown = (e: PointerEvent) => {
      const t = e.target as Node
      if (buttonRef.current?.contains(t) || panelRef.current?.contains(t)) return
      // Focus in the popover goes back to the badge; a control clicked
      // outside takes it next, as a click does.
      close(!!panelRef.current?.contains(document.activeElement))
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      e.stopPropagation()
      close()
    }
    window.addEventListener('pointerdown', onDown)
    window.addEventListener('keydown', onKey)
    return () => {
      window.removeEventListener('pointerdown', onDown)
      window.removeEventListener('keydown', onKey)
    }
  }, [open])

  if (!label) return null
  const entries = riskEntries(factors, workloads, own)

  // Drawn at the end of the page, so tabbing past either end of it goes
  // back to the badge rather than to the end of the document.
  const onPanelKey = (e: React.KeyboardEvent) => {
    if (e.key !== 'Tab') return
    const focusable = Array.from(panelRef.current?.querySelectorAll<HTMLElement>('button:not([disabled])') ?? [])
    const active = document.activeElement
    const leaving = e.shiftKey ? active === panelRef.current || active === focusable[0] : focusable.length === 0 || active === focusable[focusable.length - 1]
    if (leaving) {
      e.preventDefault()
      close()
    }
  }

  const openWorkload = (w: RiskyWorkload) => {
    close()
    risk?.onOpen?.(w)
  }

  return (
    <>
      <button
        ref={buttonRef}
        type="button"
        data-risk-badge
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={shouldRender ? panelId : undefined}
        aria-label={summary ?? undefined}
        onClick={() => setOpen((o) => !o)}
        className={clsx('inline-flex h-4 shrink-0 items-center rounded font-sans focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-theme-text-primary/20', className)}
      >
        <Badge severity="neutral" size="sm" className={clsx('whitespace-nowrap py-0 leading-4 transition-colors hover:text-theme-text-primary', open && 'text-theme-text-primary')}>
          <ShieldAlert className="h-3 w-3" aria-hidden />
          {label}
        </Badge>
      </button>
      {shouldRender && anchor && createPortal(
        <div
          ref={panelRef}
          id={panelId}
          role="dialog"
          aria-label="Risky settings"
          tabIndex={-1}
          inert={!open}
          onKeyDown={onPanelKey}
          style={{ position: 'fixed', left: anchor.left, top: anchor.top, width: POPOVER_WIDTH, ...overlayTransitionStyle(isOpen, 'menu') }}
          className={clsx(
            'z-50 origin-top-left rounded-md border border-theme-border bg-theme-surface p-3 text-xs shadow-theme-lg focus:outline-none',
            TRANSITION_MENU,
            isOpen ? 'opacity-100 translate-y-0 scale-100' : 'opacity-0 -translate-y-1 scale-[0.97]',
            !open && 'pointer-events-none',
          )}
        >
          <ul className="flex flex-col gap-2">
            {entries.map((e) => (
              <li key={e.factor} data-risk-factor={e.factor} className="flex flex-col gap-0.5">
                <span className={e.serious ? 'text-theme-text-primary' : 'text-theme-text-secondary'}>
                  <span className="font-medium">{e.label}</span>
                  {(e.evidence.length > 0 || e.workloads.length > 0) && ': '}
                  {e.evidence.join(', ')}
                  {e.workloads.length > 0 && (
                    <>
                      {e.evidence.length > 0 && ' in '}
                      {risk?.onOpen ? (
                        <button type="button" onClick={() => openWorkload(e.workloads[0])} className="text-accent-text hover:underline">{e.workloads[0].name}</button>
                      ) : e.workloads[0].name}
                      {e.workloads.length > 1 && <span className="text-theme-text-tertiary">{` +${e.workloads.length - 1} more`}</span>}
                    </>
                  )}
                </span>
                <span className="text-theme-text-tertiary">{e.why}</span>
              </li>
            ))}
          </ul>
        </div>,
        document.body,
      )}
    </>
  )
}

/** A workload's own risk badge, from the view's lookup. */
export function WorkloadRiskBadge({ workload, className }: { workload: RiskKey; className?: string }) {
  const risk = useWorkloadRisk(workload)
  return risk ? <RiskBadge factors={risk.factors} workloads={[risk]} own className={className} /> : null
}

/** A row's risk badge: its factors, and the risky workloads among those it lists. */
export function RowRiskBadge({ factors, workloads, className }: { factors?: VulnerabilityRiskFactor[]; workloads: VulnerabilityWorkloadRef[]; className?: string }) {
  const lookup = useContext(RiskContext)?.lookup
  const risky = distinctWorkloads(workloads).map((w) => lookup?.get(riskKey(w))).filter((w): w is RiskyWorkload => !!w)
  return <RiskBadge factors={factors} workloads={risky} className={className} />
}

/**
 * A row's workloads on one line: how many and how many of them are
 * exposed, "6 · 4 exposed". The names are on the count's tooltip, exposed
 * and badged workloads first, and in the expanded row. total is the row's
 * workload count; without one the count is read from the listed workloads,
 * a floor when capped.
 */
export function WorkloadsCell({ workloads, total, capped = false, exposed, exposedTotal, exposureUnknown }: {
  workloads: VulnerabilityWorkloadRef[]
  total?: number
  capped?: boolean
  exposed?: ExposedWorkload[]
  exposedTotal?: number
  exposureUnknown?: boolean
}) {
  const risk = useContext(RiskContext)
  const exposedLookup = exposureLookup(exposed)
  const names = workloadNamesTip(workloads, {
    total,
    capped,
    first: [
      (w) => !!routesFor(exposedLookup, w),
      (w) => !!risk && riskBadgeLabel(risk.lookup.get(riskKey(w))?.factors, risk.selected) !== null,
    ],
  })
  const atLeast = total === undefined && capped
  const count = total ?? distinctWorkloads(workloads).length
  const exposure = !!exposedTotal || !!exposureUnknown
  const shown = `${atLeast ? '≥ ' : ''}${count}`
  const target = useTipTarget(`${atLeast ? 'At least ' : ''}${count} ${count === 1 ? 'workload' : 'workloads'}: ${names}`)
  return (
    <span className="flex min-w-0 items-center gap-1.5 whitespace-nowrap text-xs">
      <WithTooltip tip={names}>
        <span
          className={clsx('font-mono font-medium tabular-nums text-theme-text-primary', names && 'underline decoration-dotted underline-offset-2')}
          {...(names ? target : {})}
        >
          {shown}
        </span>
      </WithTooltip>
      {exposure && (
        <>
          <span aria-hidden className="text-theme-text-tertiary">·</span>
          <ExposedCount exposed={exposed} total={exposedTotal} workloads={atLeast ? undefined : count} unknown={exposureUnknown} />
        </>
      )}
    </span>
  )
}

/** Whether an exposure gap covers this namespace, so its routes are unknown. */
export function exposureUnknownIn(gaps: VulnerabilityGap[] | undefined, namespace: string): boolean {
  return (gaps ?? []).some((g) => {
    const ns = g.namespaces
    if (!ns) return true
    if (ns.extent !== undefined) return true
    // Past the name cap the set only counts: any namespace may be in it.
    return (ns.names ?? []).includes(namespace) || (ns.names ?? []).length < ns.count
  })
}

const pluralKind = (kind: string) => (/(s|x|ch|sh)$/.test(kind) ? `${kind}es` : `${kind}s`)

function listWords(words: string[]): string {
  return words.length <= 1 ? words.join('') : `${words.slice(0, -1).join(', ')} and ${words[words.length - 1]}`
}

/** The sentence for route kinds Radar couldn't read, or null when none. */
export function exposureGapSentence(gaps: VulnerabilityGap[] | undefined): string | null {
  if (!gaps || gaps.length === 0) return null
  const describe = (list: VulnerabilityGap[]) => listWords([...new Set(list.map((g) => {
    const kinds = g.kinds?.names?.length ? listWords(g.kinds.names.map((k) => pluralKind(k.kind))) : 'routes'
    const ns = g.namespaces
    let where = ''
    if (ns?.extent === 'unknown') where = ' in some namespaces'
    else if (ns && ns.extent === undefined) where = ` in ${ns.count} ${ns.count === 1 ? 'namespace' : 'namespaces'}`
    return `${kinds}${where}`
  }))])
  // user_forbidden: route kinds the caller can't read for these workloads' namespaces.
  const hidden = gaps.filter((g) => g.code === 'user_forbidden')
  const unread = gaps.filter((g) => g.code !== 'user_forbidden')
  const sentences: string[] = []
  if (unread.length) sentences.push(`Radar couldn't read ${describe(unread)}, so some workloads may be exposed without the mark.`)
  if (hidden.length) {
    const kinds = listWords([...new Set(hidden.flatMap((g) => (g.kinds?.names ?? []).map((k) => pluralKind(k.kind))))])
    const namespaces = new Set(hidden.flatMap((g) => g.namespaces?.names ?? []))
    const where = namespaces.size ? `workloads in ${namespaces.size} ${namespaces.size === 1 ? 'namespace' : 'namespaces'}` : 'these workloads'
    sentences.push(`Your access doesn't cover all ${kinds || 'routes'} that could reach ${where}, so those without a route you can see read Exposure unknown.`)
  }
  return sentences.join(' ')
}

export function distinctNamespaces(workloads: VulnerabilityWorkloadRef[]): number {
  return new Set(workloads.map((w) => w.namespace)).size
}

type KindName = { kind: string; group?: string }

const REPORT_KIND = 'VulnerabilityReport'

// What a gap left unread: the reports when it names no kind.
function gapKinds(gap: VulnerabilityGap): KindName[] {
  return gap.kinds?.names?.length ? gap.kinds.names : [{ kind: REPORT_KIND }]
}

const kindWords = (kinds: KindName[]) => kinds.map((k) => (k.kind === REPORT_KIND ? 'reports' : `${k.kind}s`)).join(', ')

// Codes for a kind Radar doesn't hold, rather than one the caller may not read.
const COLLECTION_CODES = new Set(['radar_kind_not_collected', 'radar_namespace_not_collected', 'kind_sync_pending', 'kind_sync_timed_out'])

/**
 * A gap that leaves the finding counts exact: where Radar doesn't hold
 * ReplicaSets, a Deployment's containers are named, and counted, by their
 * ReplicaSets, but their findings are read. A ReplicaSet the caller may not
 * read is withheld.
 */
function namesOnly(gap: VulnerabilityGap): boolean {
  return COLLECTION_CODES.has(gap.code) && gapKinds(gap).every((k) => k.kind === 'ReplicaSet')
}

/**
 * How many CVEs an upgrade clears at one severity, right-aligned for a
 * column of them; a dash for none. Upgrade lists show Critical and High
 * only: those decide which upgrade comes first.
 */
export function ClearedCount({ count, severity }: { count: number; severity: 'critical' | 'high' }) {
  return <span className={clsx('text-right font-mono tabular-nums', count > 0 ? VULN_SEVERITY_TEXT[upper(severity)] : 'text-theme-text-tertiary')}>{count > 0 ? count : '–'}</span>
}

/** Why a build of a moved tag stays unscanned, and the ways out: for a tooltip. */
export const OTHER_BUILD_TIP = "These Pods pulled the tag before it moved. Trivy scans only the build the tag points to now, so this one won't be scanned. Pin the image by digest to keep scans matched, or redeploy so the Pods pull the current build."

/** Whether a Deployment may count once per ReplicaSet in the workload totals. */
export function workloadsByReplicaSet(coverage: VulnerabilitiesResponse['coverage']): boolean {
  return coverage.gaps.some(namesOnly)
}

/** Whether what Radar read covers the scope: unlisted rows don't count. */
export function readsComplete(coverage: VulnerabilitiesResponse['coverage']): boolean {
  return !coverage.truncated && coverage.gaps.every(namesOnly)
}

function gapWhere(gap: VulnerabilityGap): string {
  const ns = gap.namespaces
  if (!ns) return ''
  // A kind not collected or not loaded at all has no namespaces to name.
  if (ns.extent === 'unknown') return gap.code === 'radar_namespace_not_collected' ? ' in some namespaces' : ''
  const names = ns.names ?? []
  const count = ns.count ?? names.length
  if (count === 0) return ''
  const list = names.length > 0 ? ` (${names.slice(0, 5).join(', ')}${count > 5 ? ', …' : ''})` : ''
  return ` in ${count} ${count === 1 ? 'namespace' : 'namespaces'}${list}`
}

function gapPart(gap: VulnerabilityGap): string {
  if (gap.code === 'user_no_namespace_access') return "You don't have access to any namespace."
  const kinds = gapKinds(gap)
  if (kinds.some((k) => k.kind === 'Namespace')) {
    return "Radar can't list namespaces, so it checked only those that hold reports."
  }
  const words = kindWords(kinds)
  const where = gapWhere(gap)
  let part: string
  switch (gap.code) {
    case 'user_forbidden':
      part = `Your access doesn't include ${kinds[0].kind === REPORT_KIND ? 'the reports' : `some ${words}`}${where}`
      break
    case 'user_permission_check_failed':
      part = `Radar couldn't check your access to ${words}${where}; refresh to check again`
      break
    case 'radar_kind_not_collected':
    case 'radar_namespace_not_collected':
      part = `Radar doesn't collect ${words}${where}`
      break
    case 'kind_sync_pending':
      part = `${capitalize(words)}${where} are still loading`
      break
    case 'kind_sync_timed_out':
      part = `${capitalize(words)}${where} didn't finish loading`
      break
    default:
      part = `Radar couldn't read ${words}${where} (${gapReasonText(gap.code)})`
  }
  const kind = kinds[0].kind
  if (kind === REPORT_KIND) return `${part}.`
  const collection = COLLECTION_CODES.has(gap.code) && kinds.length === 1
  if (collection && kind === 'Pod') return `${part}, so what runs there is unknown and its reports aren't counted.`
  if (namesOnly(gap)) return `${part}, so Deployments there are named and counted by their ReplicaSets.`
  if (collection && kind === 'CronJob') return `${part}, so CronJob scans there aren't counted.`
  // A Job's Pods can't be traced to the CronJob Trivy scanned them through.
  if (collection && kind === 'Job') return `${part}, so scans of Jobs and of the CronJobs they ran there aren't counted.`
  // Objects the caller may not read: their scans are withheld.
  return `${part}; their scans aren't counted.`
}

const capitalize = (s: string) => s.charAt(0).toUpperCase() + s.slice(1)

/** The sentence for coverage gaps, or null when none. */
export function gapSentence(gaps: VulnerabilityGap[], { counts = true } = {}): string | null {
  if (gaps.length === 0) return null
  const parts = [...new Set(gaps.map(gapPart))]
  if (counts && !gaps.every(namesOnly)) parts.push('Counts cover the rest.')
  return parts.join(' ')
}

/**
 * How exactly the finding totals are known. A running image without a
 * report, or reports the caller can't read, make the totals lower bounds;
 * with nothing scanned they are unknown, never zero. Rows the response
 * doesn't list don't: the totals are counted before rows are capped.
 */
export function findingsCertainty(data: Pick<VulnerabilitiesResponse, 'summary' | 'coverage'>): 'exact' | 'lower_bound' | 'unknown' {
  const partial = data.summary.imagesUnscanned > 0 || !readsComplete(data.coverage)
  if (data.summary.imagesScanned === 0 && partial) return 'unknown'
  return partial ? 'lower_bound' : 'exact'
}

/** A finding total under its certainty: "—" when unknown, "≥ n" when a bound. */
export function FindingTotal({ value, certainty, className }: { value: number; certainty: Certainty; className?: string }) {
  if (certainty === 'unknown') {
    return <span className={clsx('font-mono text-theme-text-tertiary', className)}>—</span>
  }
  return (
    <span className={clsx('inline-flex items-baseline gap-1.5', className)}>
      {certainty === 'lower_bound' && <CertaintyGlyph certainty="lower_bound" title="At least: some running images have no report, or some reports aren't readable" />}
      <span className="font-mono">{value}</span>
    </span>
  )
}

// The installed side of an upgrade: two versions read fine, more push the
// version to move to out of the cell, so they collapse to a count (the
// full list is in the row's tooltip and expanded detail).
export function installedLabel(from: string[]): string {
  return from.length > 2 ? `${from.length} versions` : from.join(', ')
}

const UNCHECKED_NAMES: Record<string, string> = {
  'networking.istio.io/VirtualService': 'Istio VirtualServices',
  'networking.istio.io/Gateway': 'Istio Gateways',
  'traefik.io/IngressRoute': 'Traefik IngressRoutes',
  'traefik.containo.us/IngressRoute': 'Traefik IngressRoutes',
  'traefik.io/IngressRouteTCP': 'Traefik IngressRouteTCPs',
  'traefik.containo.us/IngressRouteTCP': 'Traefik IngressRouteTCPs',
  'traefik.io/IngressRouteUDP': 'Traefik IngressRouteUDPs',
  'traefik.containo.us/IngressRouteUDP': 'Traefik IngressRouteUDPs',
  'projectcontour.io/HTTPProxy': 'Contour HTTPProxies',
  'serving.knative.dev/Service': 'Knative Services',
}

/** The sentence for route kinds this cluster serves that Radar doesn't follow, or null. */
export function uncheckedRoutesSentence(unchecked: { kind: string; group?: string }[] | undefined): string | null {
  if (!unchecked || unchecked.length === 0) return null
  const names = [...new Set(unchecked.map((k) => UNCHECKED_NAMES[`${k.group ?? ''}/${k.kind}`] ?? pluralKind(k.kind)))]
  return `This cluster has ${listWords(names)}, which Radar doesn't follow yet, so workloads they route to aren't marked.`
}

// CISA's Known Exploited Vulnerabilities catalog and FIRST's EPSS, as the
// page and the CSV name them.
export const KEV = {
  icon: Flame as LucideIcon,
  chip: 'Known exploited',
  badge: 'KEV',
  chipTip: "Only CVEs in CISA's Known Exploited Vulnerabilities catalog (KEV): exploited in the wild. US federal agencies must fix these by the catalog's due date (BOD 22-01).",
  countTip: "The count comes from Trivy's findings, so it can miss some.",
  noData: 'no data',
  loading: 'Loading KEV data',
  notApplied: "The Known exploited filter can't be applied, so every row is listed.",
  noCatalog: 'This Radar has no data on known exploited CVEs.',
  downloadBlocked: "The Known exploited filter can't be applied, so the file would list every row. Remove the filter to download them all.",
}

/** A feed's copy is usable: entries missing from it are not listed. */
export function feedReady(feed?: VulnerabilityFeedStatus): boolean {
  return feed?.state === 'ready'
}

function dateLabel(iso: string): string {
  const d = new Date(`${iso}T00:00:00Z`)
  return Number.isNaN(d.getTime()) ? iso : d.toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric', timeZone: 'UTC' })
}

export function kevTip(kev: VulnerabilityKEV): string {
  return [
    "In CISA's Known Exploited Vulnerabilities catalog.",
    `Added ${dateLabel(kev.dateAdded)}.`,
    `Federal due date ${dateLabel(kev.dueDate)}.`,
    kev.ransomwareUse === 'known' ? 'Known to be used in ransomware campaigns.' : 'Ransomware use: not known.',
    kev.requiredAction ? `Required action: ${kev.requiredAction}` : '',
  ].filter(Boolean).join(' ')
}

/** The KEV mark on a CVE; absence gets none, and the page says when the catalog is missing. */
export function KevBadge({ kev }: { kev?: VulnerabilityKEV }) {
  const target = useTipTarget(kev && `Known exploited. ${kevTip(kev)}`)
  if (!kev) return null
  // The tooltip's wrapper is the flex item on a name's line: it keeps its width.
  return (
    <Tooltip content={kevTip(kev)} delay={300} wrapperClassName="h-4 shrink-0">
      <span className="inline-flex h-4 shrink-0 items-center" {...target}>
        <Badge severity="error" size="sm" className="whitespace-nowrap py-0 leading-4">{KEV.badge}{kev.ransomwareUse === 'known' ? ' · ransomware' : ''}</Badge>
      </span>
    </Tooltip>
  )
}

/** How many of a row's CVEs KEV lists, as a mark beside its counts. */
export function KevCount({ count, what = 'of these CVEs' }: { count?: number; what?: string }) {
  const tip = `${count} ${what} ${count === 1 ? 'is' : 'are'} in CISA's Known Exploited Vulnerabilities catalog.`
  const target = useTipTarget(tip)
  if (!count) return null
  return (
    <Tooltip content={tip} delay={300} wrapperClassName="h-4 shrink-0">
      <span className="inline-flex h-4 shrink-0 items-center" {...target}>
        <Badge severity="error" size="sm" className="whitespace-nowrap py-0 leading-4">{count} {KEV.badge}</Badge>
      </span>
    </Tooltip>
  )
}

function ordinal(n: number): string {
  const v = n % 100
  const suffix = v >= 11 && v <= 13 ? 'th' : ['th', 'st', 'nd', 'rd'][n % 10] ?? 'th'
  return `${n}${suffix}`
}

/** EPSS as a percent with its percentile; "?" when the scores couldn't be loaded. */
export function EpssValue({ epss, feed }: { epss?: VulnerabilityEPSS; feed?: VulnerabilityFeedStatus }) {
  const pct = (epss?.score ?? 0) * 100
  const label = pct >= 10 ? `${pct.toFixed(0)}%` : pct >= 1 ? `${pct.toFixed(1)}%` : `${pct.toFixed(2)}%`
  const tip = epss && `EPSS by FIRST: a ${label} chance of exploitation activity in the next 30 days, scored at or above ${Math.floor(epss.percentile * 100)}% of CVEs.`
  const scored = useTipTarget(tip)
  const unscored = useTipTarget()
  if (!feedReady(feed)) {
    return <WithTooltip tip={feedNote('EPSS', feed) ?? undefined}><span className="text-theme-text-tertiary" {...unscored}>?</span></WithTooltip>
  }
  if (!epss) return <WithTooltip tip="FIRST scores CVE IDs only, and not this one."><span className="text-theme-text-tertiary" {...unscored}>—</span></WithTooltip>
  const percentile = ordinal(Math.min(99, Math.floor(epss.percentile * 100)))
  return (
    <WithTooltip tip={tip}>
      <span className="flex flex-col items-end tabular-nums" {...scored}>
        <span className="text-theme-text-primary">{label}</span>
        <span className="text-[11px] text-theme-text-tertiary">{percentile} pct</span>
      </span>
    </WithTooltip>
  )
}

/** What a feed that isn't ready means for the page, or null when it is ready or turned off. */
export function feedNote(name: 'KEV' | 'EPSS', feed?: VulnerabilityFeedStatus): string | null {
  const what = name === 'KEV' ? "CISA's Known Exploited Vulnerabilities catalog" : "FIRST's EPSS scores"
  if (!feed) return null
  switch (feed.state) {
    case 'ready':
      return feed.stale ? `${name} data may be out of date: Radar Cloud couldn't refresh ${what}${feed.error ? ` (${feed.error})` : ''}.` : null
    case 'loading':
      return `Radar is loading ${what} from Radar Cloud.`
    default:
      return noFeedNote(name, what, feed)
  }
}

// Without a feed the page is complete without it, so the note says why
// calmly, not that something failed. Radar's copy comes from Radar Cloud,
// so the setting to change, when there is one, is Radar Cloud's.
function noFeedNote(name: 'KEV' | 'EPSS', what: string, feed: VulnerabilityFeedStatus): string {
  const setting = name === 'KEV' ? 'HUB_KEV_FEED' : 'HUB_EPSS_FEED'
  if (feed.state === 'disabled' && feed.downloadsOff) return `Feed downloads are turned off on this Radar Cloud, so it has no copy of ${what}. Its administrator can set ${setting} to a file.`
  if (feed.state === 'disabled') return `${name} is turned off on this Radar Cloud (${setting}).`
  return `${what} isn't available from Radar Cloud right now${feed.error ? ` (${feed.error})` : ''}. Radar asks again within the hour.`
}

/**
 * Which copy of the feeds Radar holds and when Radar Cloud last checked it,
 * for the Known exploited chip's tooltip: "Radar Cloud's CISA catalog
 * 2026.11.20, checked 3m ago. EPSS scores from 2026-11-22." A stale copy
 * says why it is stale.
 */
export function feedStatusText(intel: VulnerabilityIntel, age: (iso: string) => string): string {
  const parts: string[] = []
  const kev = intel.kev
  if (kev.state === 'ready') {
    const checked = kev.checkedAt ?? kev.loadedAt
    parts.push(`Radar Cloud's CISA catalog ${kev.version ?? 'loaded'}${checked ? `, checked ${age(checked)}` : ''}.`)
    if (kev.stale) parts.push(`Out of date: Radar Cloud couldn't refresh it${kev.error ? ` (${kev.error})` : ''}.`)
  }
  const epss = intel.epss
  if (epss.state === 'ready' && epss.version) parts.push(`EPSS scores from ${epss.version}.`)
  return parts.join(' ')
}

/**
 * The page's notes about the feeds, for the coverage line: loading, and a
 * copy that couldn't be refreshed. A feed this Radar doesn't have gets no
 * note here; the Known exploited chip says so calmly, and EPSS is simply
 * not offered.
 */
export function intelNotes(intel?: VulnerabilityIntel): { label: string; tip: string; warn: boolean }[] {
  if (!intel) return []
  const out: { label: string; tip: string; warn: boolean }[] = []
  if (intel.kev.state === 'loading') out.push({ label: KEV.loading, tip: feedNote('KEV', intel.kev) ?? '', warn: false })
  if (intel.kev.state === 'ready' && intel.kev.stale) out.push({ label: 'KEV data may be out of date', tip: feedNote('KEV', intel.kev) ?? '', warn: true })
  if (intel.epss.state === 'ready' && intel.epss.stale) out.push({ label: 'EPSS data may be out of date', tip: feedNote('EPSS', intel.epss) ?? '', warn: true })
  return out
}
