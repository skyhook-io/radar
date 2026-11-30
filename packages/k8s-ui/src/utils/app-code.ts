// Which code each environment of an application runs, and whether two
// environments run the same code. Pure: the host supplies each environment's
// workload source reads (GET /workloads/.../source) and this module decides
// what can honestly be said about them.
//
// The rules that keep "Same" honest:
// - Only images a Pod is actually running count: a row needs a registry digest
//   and a verified revision (never a tag-derived candidate, never a revision
//   flagged as possibly inherited or unpaired).
// - Only containers declared in the workload's own Pod template count, so a
//   proxy a service mesh injects into Pods never reads as a second repo.
// - Workloads pair one-to-one across environments. An unpaired workload, an
//   unreadable environment, or a container known on one side only blocks
//   "Same"; a confident difference still reads as "Differs".
// - Commits compare as full SHAs, or as a prefix of at least 7 characters
//   within the same repository.

import type { WorkloadDeploymentSource, WorkloadImageSource, WorkloadSourceResponse } from '../types/workload-source'
import { buildCommitBrowseUrl, buildForgeRepoBrowseUrl, formatRepoDisplayName, shortCommitSha } from './git-provider-urls'
import { stripEnvAffix } from './applications'

export interface AppCodeWorkloadRef {
  kind: string
  group?: string
  namespace: string
  name: string
}

/** One workload's source read, as the host's query reports it. */
export type AppCodeWorkloadRead =
  | { workload: AppCodeWorkloadRef; status: 'loading' }
  | { workload: AppCodeWorkloadRef; status: 'unreadable'; denied?: boolean; message?: string }
  | { workload: AppCodeWorkloadRef; status: 'ready'; source: WorkloadSourceResponse }

/** One environment instance of the app and its workloads' source reads. */
export interface AppCodeEnvInput {
  appKey: string
  env: string
  workloads: AppCodeWorkloadRead[]
  /** False when the app has workloads the source read doesn't cover, so the
   *  environment's code is never fully known. */
  complete?: boolean
  /** A short note about the environment's rollout, e.g. "New version can't start". */
  rolloutNote?: string
  /** A source read failed to refresh, so what's shown may be out of date. */
  stale?: boolean
  /** Why no code can be read for this environment (shown in place of a commit). */
  codeNote?: string
  /** The image version the environment runs (its tag or app version), shown
   *  when no commit is known. */
  version?: string
  /** The environment instance's health and serving readiness, for display. */
  health?: string
  ready?: number
  desired?: number
}

export interface AppCommit {
  repository?: string
  revision: string
}

export interface AppCodeContainer {
  container: string
  commits: AppCommit[]
  /** Some running image of this container (one with a registry digest) names
   *  no verified commit: its code could match or differ. */
  unresolved?: boolean
  /** Some Pod reports this container without a registry digest (not pulled
   *  yet, or loaded onto the node directly): the code may not be all known. */
  pending?: boolean
}

export type AppCodeWorkloadStatus = 'known' | 'unknown' | 'unreadable' | 'loading'

export interface AppCodeWorkload {
  workload: AppCodeWorkloadRef
  status: AppCodeWorkloadStatus
  /** Containers with at least one running, verified commit. */
  containers: AppCodeContainer[]
  /** Template containers whose running commit is not known, with the
   *  digest@platform of each image their Pods run (empty when a Pod has none). */
  unknownContainers: Array<{ container: string; digests: string[] }>
  deployment?: WorkloadDeploymentSource
}

export type AppCodeEnvStatus = 'known' | 'partial' | 'unknown' | 'unreadable' | 'loading'

export interface AppCodeEnv {
  /** Every unreadable workload was refused by the viewer's permissions. */
  denied?: boolean
  appKey: string
  env: string
  status: AppCodeEnvStatus
  workloads: AppCodeWorkload[]
  /** Distinct running commits across the environment's workloads. */
  commits: AppCommit[]
  deployment?: WorkloadDeploymentSource
  /** Why there's no deployment source, when the reads say: "Not managed by
   *  GitOps", "Installed with Helm", or "Unknown". */
  deliveryNote?: string
  rolloutNote?: string
  /** Every workload of the environment has a source read. */
  complete: boolean
  codeNote?: string
  version?: string
  health?: string
  ready?: number
  desired?: number
}

export type AppCodeVerdict = 'same' | 'differs' | 'unknown'

export interface AppCodeWorkloadComparison {
  /** The workload in the viewed environment, or the other side when unpaired. */
  name: string
  viewed?: AppCodeWorkload
  other?: AppCodeWorkload
  verdict: AppCodeVerdict
  compareUrl?: string
}

export interface AppCodeEnvComparison {
  env: AppCodeEnv
  verdict: AppCodeVerdict
  workloads: AppCodeWorkloadComparison[]
  /** Set when exactly one container pair differs and both sides are full SHAs in one forge repo. */
  compareUrl?: string
}

const FULL_SHA = /^[0-9a-f]{40}$/
const SHORT_SHA = /^[0-9a-f]{7,40}$/

// Template containers when the server lists them. An older Radar doesn't: then
// regular containers and native sidecars, which are both declared in the template.
function counted(row: WorkloadImageSource, template: ReadonlySet<string> | null): boolean {
  if (row.kind === 'init' || row.kind === 'ephemeral') return false
  return template ? template.has(row.container) : true
}

function runningRow(row: WorkloadImageSource, template: ReadonlySet<string> | null): AppCommit | null {
  if (!counted(row, template)) return null
  if (!row.digest) return null
  const revision = row.source.revision
  if (!revision || revision.suspect || !revision.value) return null
  const repo = row.source.repository
  return {
    revision: revision.value.trim().toLowerCase(),
    repository: repo && !repo.suspect && repo.value ? repo.value : undefined,
  }
}

/** A repository's identity for equality: the forge URL when known. */
export function repoIdentity(repo: string | undefined): string {
  if (!repo) return ''
  const forge = buildForgeRepoBrowseUrl(repo)
  if (forge) return forge.toLowerCase()
  return repo.trim().toLowerCase().replace(/^[a-z][a-z0-9+.-]*:\/\//, '').replace(/\/+$/, '').replace(/\.git$/, '')
}

/** 'same' and 'differs' only when the evidence proves it. */
export function compareCommits(a: AppCommit, b: AppCommit): AppCodeVerdict {
  const ra = a.revision
  const rb = b.revision
  if (FULL_SHA.test(ra) && FULL_SHA.test(rb)) return ra === rb ? 'same' : 'differs'
  const repo = repoIdentity(a.repository)
  const sameRepo = repo !== '' && repo === repoIdentity(b.repository)
  if (!SHORT_SHA.test(ra) || !SHORT_SHA.test(rb)) return ra === rb && sameRepo ? 'same' : 'unknown'
  if (!ra.startsWith(rb) && !rb.startsWith(ra)) return 'differs'
  return sameRepo ? 'same' : 'unknown'
}

function sameCommit(a: AppCommit, b: AppCommit): boolean {
  return compareCommits(a, b) === 'same'
}

function addDistinct(list: AppCommit[], commit: AppCommit) {
  const existing = list.findIndex((c) => sameCommit(c, commit) || (c.revision === commit.revision && repoIdentity(c.repository) === repoIdentity(commit.repository)))
  if (existing === -1) {
    list.push(commit)
  } else if (commit.revision.length > list[existing].revision.length) {
    list[existing] = { ...commit, repository: commit.repository ?? list[existing].repository }
  }
}

export function summarizeWorkload(read: AppCodeWorkloadRead): AppCodeWorkload {
  if (read.status !== 'ready') {
    return { workload: read.workload, status: read.status, containers: [], unknownContainers: [] }
  }
  const source = read.source
  const template = source.templateContainers?.length ? new Set(source.templateContainers) : null
  const byContainer = new Map<string, AppCommit[]>()
  const digests = new Map<string, Set<string>>()
  const unresolved = new Set<string>()
  const pending = new Set<string>()
  for (const row of source.images) {
    if (!counted(row, template)) continue
    const ds = digests.get(row.container) ?? new Set<string>()
    // A multi-arch index digest names a different image per platform, so a
    // digest without a known platform can't show two Pods run the same image.
    if (row.digest && row.platform && !row.platformAssumed) ds.add(`${row.digest}@${row.platform}`)
    digests.set(row.container, ds)
    const commit = runningRow(row, template)
    if (!commit) {
      if (!row.digest) pending.add(row.container)
      else {
        unresolved.add(row.container)
        if (!row.platform || row.platformAssumed) pending.add(row.container)
      }
      continue
    }
    const list = byContainer.get(row.container) ?? []
    addDistinct(list, commit)
    byContainer.set(row.container, list)
  }
  const containers = [...byContainer.entries()]
    .map(([container, commits]): AppCodeContainer => ({
      container,
      commits,
      ...(unresolved.has(container) ? { unresolved: true } : {}),
      ...(pending.has(container) ? { pending: true } : {}),
    }))
    .sort((a, b) => a.container.localeCompare(b.container))
  const unknownContainers = [...digests.entries()]
    .filter(([c]) => !byContainer.has(c))
    .map(([container, ds]) => ({ container, digests: pending.has(container) ? [] : [...ds].sort() }))
    .sort((a, b) => a.container.localeCompare(b.container))
  return {
    workload: read.workload,
    status: containers.length > 0 ? 'known' : 'unknown',
    containers,
    unknownContainers,
    deployment: source.deployment,
  }
}

export function summarizeEnv(input: AppCodeEnvInput): AppCodeEnv {
  const workloads = input.workloads.map(summarizeWorkload)
  const commits: AppCommit[] = []
  for (const w of workloads) for (const c of w.containers) for (const commit of c.commits) addDistinct(commits, commit)
  let status: AppCodeEnvStatus
  if (workloads.some((w) => w.status === 'loading')) status = 'loading'
  else if (workloads.length > 0 && workloads.every((w) => w.status === 'unreadable')) status = 'unreadable'
  else if (commits.length === 0) status = 'unknown'
  else if (
    input.complete === false ||
    input.stale ||
    workloads.some((w) => w.status !== 'known' || w.unknownContainers.length > 0 || w.containers.some((c) => c.unresolved || c.pending))
  ) status = 'partial'
  else status = 'known'
  return {
    appKey: input.appKey,
    env: input.env,
    status,
    workloads,
    commits,
    deployment: workloads.find((w) => w.deployment)?.deployment,
    deliveryNote: deliveryNote(input.workloads),
    rolloutNote: input.rolloutNote,
    complete: input.complete !== false && !input.stale,
    codeNote: input.codeNote,
    version: input.version || undefined,
    health: input.health,
    ready: input.ready,
    desired: input.desired,
    denied: status === 'unreadable' && input.workloads.every((w) => w.status !== 'unreadable' || w.denied === true),
  }
}

/** One-to-one pairing: exact kind+name first, then the env-affix-stripped stem.
 *  Returns null for a workload with no unique counterpart. */
function pairWorkloads(
  viewed: AppCodeWorkload[],
  other: AppCodeWorkload[],
  envTokens: ReadonlySet<string>,
): Array<[AppCodeWorkload | undefined, AppCodeWorkload | undefined]> {
  const pairs: Array<[AppCodeWorkload | undefined, AppCodeWorkload | undefined]> = []
  const used = new Set<AppCodeWorkload>()
  const sameKind = (a: AppCodeWorkloadRef, b: AppCodeWorkloadRef) => a.kind === b.kind && (a.group ?? '') === (b.group ?? '')
  const pending: AppCodeWorkload[] = []
  for (const v of viewed) {
    const exact = other.filter((o) => !used.has(o) && sameKind(o.workload, v.workload) && o.workload.name === v.workload.name)
    const twins = viewed.filter((x) => sameKind(x.workload, v.workload) && x.workload.name === v.workload.name)
    if (exact.length === 1 && twins.length === 1) {
      used.add(exact[0])
      pairs.push([v, exact[0]])
    } else {
      pending.push(v)
    }
  }
  for (const v of pending) {
    const stem = stripEnvAffix(v.workload.name, envTokens)
    const candidates = other.filter((o) => !used.has(o) && sameKind(o.workload, v.workload) && stripEnvAffix(o.workload.name, envTokens) === stem)
    const rivals = pending.filter((p) => p !== v && sameKind(p.workload, v.workload) && stripEnvAffix(p.workload.name, envTokens) === stem)
    if (candidates.length === 1 && rivals.length === 0) {
      used.add(candidates[0])
      pairs.push([v, candidates[0]])
    } else {
      pairs.push([v, undefined])
    }
  }
  for (const o of other) if (!used.has(o)) pairs.push([undefined, o])
  return pairs
}

function compareContainerSets(a: AppCodeContainer, b: AppCodeContainer): AppCodeVerdict {
  // Mid-rollout a container runs several commits; equal only when each side's
  // commits all match the other side's, and no running image on either side
  // hides its commit.
  const matchAll = (xs: AppCommit[], ys: AppCommit[]) => xs.every((x) => ys.some((y) => sameCommit(x, y)))
  if (matchAll(a.commits, b.commits) && matchAll(b.commits, a.commits)) {
    return a.unresolved || b.unresolved || a.pending || b.pending ? 'unknown' : 'same'
  }
  // A running image whose commit is hidden could be the missing match.
  if (a.unresolved || b.unresolved) return 'unknown'
  const anyUnknown = a.commits.some((x) => b.commits.some((y) => compareCommits(x, y) === 'unknown'))
  if (a.commits.length === 1 && b.commits.length === 1) return compareCommits(a.commits[0], b.commits[0])
  return anyUnknown ? 'unknown' : 'differs'
}

/** A direct comparison of two commits' trees (not from their merge base), so
 *  a rollback to an older commit still shows what changed. */
export function buildCommitCompareUrl(repository: string | undefined, from: string, to: string): string | undefined {
  if (!FULL_SHA.test(from) || !FULL_SHA.test(to) || from === to) return undefined
  const commitUrl = buildCommitBrowseUrl(repository, to)
  if (!commitUrl) return undefined
  if (commitUrl.startsWith('https://github.com/')) return commitUrl.replace(`/commit/${to}`, `/compare/${from}..${to}`)
  if (commitUrl.startsWith('https://gitlab.com/')) return commitUrl.replace(`/-/commit/${to}`, `/-/compare/${from}...${to}?straight=true`)
  return undefined
}

function compareWorkloads(viewed: AppCodeWorkload | undefined, other: AppCodeWorkload | undefined): AppCodeWorkloadComparison {
  const name = (viewed ?? other)!.workload.name
  if (!viewed || !other || viewed.status !== 'known' || other.status !== 'known') {
    return { name, viewed, other, verdict: 'unknown' }
  }
  let verdict: AppCodeVerdict = 'same'
  const differing: Array<[AppCodeContainer, AppCodeContainer]> = []
  const names = new Set([
    ...viewed.containers.map((c) => c.container),
    ...other.containers.map((c) => c.container),
    ...viewed.unknownContainers.map((c) => c.container),
    ...other.unknownContainers.map((c) => c.container),
  ])
  for (const container of names) {
    const a = viewed.containers.find((c) => c.container === container)
    const b = other.containers.find((c) => c.container === container)
    if (!a || !b) {
      // Neither side names a commit (e.g. a vendor proxy declared in the
      // template): the same image digests are still the same code.
      const ua = viewed.unknownContainers.find((c) => c.container === container)
      const ub = other.unknownContainers.find((c) => c.container === container)
      const sameImages = !!ua && !!ub && ua.digests.length > 0 && ua.digests.length === ub.digests.length && ua.digests.every((d, i) => d === ub.digests[i])
      if (!sameImages && verdict === 'same') verdict = 'unknown'
      continue
    }
    const v = compareContainerSets(a, b)
    if (v === 'differs') {
      verdict = 'differs'
      differing.push([a, b])
    } else if (v === 'unknown' && verdict === 'same') {
      verdict = 'unknown'
    }
  }
  // One link only when one container differs; it would hide the others.
  let compareUrl: string | undefined
  if (differing.length === 1) {
    const [a, b] = differing[0]
    if (a.commits.length === 1 && b.commits.length === 1 && repoIdentity(a.commits[0].repository) === repoIdentity(b.commits[0].repository)) {
      compareUrl = buildCommitCompareUrl(b.commits[0].repository, b.commits[0].revision, a.commits[0].revision)
    }
  }
  return { name, viewed, other, verdict, compareUrl }
}

/** Compare every other environment with the viewed one. */
export function compareEnvironments(envs: AppCodeEnv[], viewedKey: string, envTokens: ReadonlySet<string> = new Set()): AppCodeEnvComparison[] {
  const viewed = envs.find((e) => e.appKey === viewedKey)
  if (!viewed) return []
  return envs
    .filter((e) => e.appKey !== viewedKey)
    .map((env) => {
      if (viewed.status === 'loading' || env.status === 'loading' || viewed.status === 'unreadable' || env.status === 'unreadable') {
        return { env, verdict: 'unknown' as const, workloads: [] }
      }
      const workloads = pairWorkloads(viewed.workloads, env.workloads, envTokens).map(([v, o]) => compareWorkloads(v, o))
      const complete = viewed.complete && env.complete
      const verdict: AppCodeVerdict = workloads.some((w) => w.verdict === 'differs')
        ? 'differs'
        : complete && workloads.length > 0 && workloads.every((w) => w.verdict === 'same')
          ? 'same'
          : 'unknown'
      const differing = workloads.filter((w) => w.verdict === 'differs')
      return { env, verdict, workloads, compareUrl: differing.length === 1 ? differing[0].compareUrl : undefined }
    })
}

/** The chip beside the environment pills. */
/** The verdict across environments, relative to the viewed one. */
export function codeChipLabel(comparisons: AppCodeEnvComparison[], multiWorkload: boolean, viewed?: AppCodeEnv): { label: string; verdict: AppCodeVerdict } | null {
  if (comparisons.length === 0) return null
  const differing = comparisons.filter((c) => c.verdict === 'differs')
  if (differing.length > 0) {
    if (multiWorkload) {
      const names = new Set(
        differing.flatMap((c) =>
          c.workloads
            .filter((w) => w.verdict === 'differs')
            .map((w) => { const x = (w.viewed ?? w.other)!.workload; return `${x.namespace}/${x.group ?? ''}/${x.kind}/${x.name}` }),
        ),
      )
      return { label: names.size === 1 ? '1 workload differs' : `${names.size} workloads differ`, verdict: 'differs' }
    }
    return { label: 'Differs', verdict: 'differs' }
  }
  if (comparisons.every((c) => c.verdict === 'same')) return { label: 'Same code', verdict: 'same' }
  if ((viewed?.commits.length ?? 0) > 0 || comparisons.some((c) => c.env.commits.length > 0)) {
    return { label: 'Code', verdict: 'unknown' }
  }
  return null
}

/** Short text for an environment pill: one commit, a count, or nothing. */
export function envCommitLabel(env: AppCodeEnv | undefined): string | null {
  if (env?.status === 'unreadable') return '—'
  if (!env || env.commits.length === 0) return null
  if (env.commits.length === 1) return shortCommitSha(env.commits[0].revision)
  return `${env.commits.length} commits`
}

export function commitRepoLabel(commit: AppCommit): string {
  return commit.repository ? formatRepoDisplayName(commit.repository) : ''
}


// ---------------------------------------------------------------------------
// Recorded running-code changes (RunningCodeChanged timeline rows).

export interface AppCodeSide {
  digest?: string
  repository?: string
  revision?: string
  unknown?: string
}

export interface AppCodeChange {
  id: string
  timestamp: string
  workload: AppCodeWorkloadRef
  container: string
  from: AppCodeSide[]
  /** Older digests the row recorded only as a count. */
  omittedFrom: number
  to: AppCodeSide
  rolledBack: boolean
}

export const RUNNING_CODE_CHANGED_REASON = 'RunningCodeChanged'

interface RecordedSide {
  digest?: string
  repository?: { value?: string; suspect?: string }
  revision?: { value?: string; suspect?: string }
  unknown?: string
  transition?: string
  omittedOld?: number
}

interface RecordedEvent {
  id: string
  timestamp: string
  kind: string
  apiVersion?: string
  namespace: string
  name: string
  reason?: string
  diff?: { fields: Array<{ path: string; oldValue: unknown; newValue: unknown }> }
}

function toSide(raw: RecordedSide): AppCodeSide {
  const revision = raw.revision?.value && !raw.revision.suspect ? raw.revision.value.toLowerCase() : undefined
  const repository = raw.repository?.value && !raw.repository.suspect ? raw.repository.value : undefined
  return { digest: raw.digest, repository, revision, unknown: raw.unknown }
}

function sides(value: unknown): RecordedSide[] {
  if (!value || typeof value !== 'object') return []
  return (Array.isArray(value) ? value : [value]) as RecordedSide[]
}

function groupOf(apiVersion: string | undefined): string {
  if (!apiVersion || !apiVersion.includes('/')) return ''
  return apiVersion.split('/')[0]
}

/** The recorded running-code changes of the given workloads, newest first. */
export function appCodeChangesFromEvents(events: RecordedEvent[], workloads: AppCodeWorkloadRef[]): AppCodeChange[] {
  const wanted = new Set(workloads.map((w) => `${(w.group ?? '').toLowerCase()}/${w.kind.toLowerCase()}/${w.namespace}/${w.name}`))
  const out: AppCodeChange[] = []
  for (const e of events) {
    if (e.reason !== RUNNING_CODE_CHANGED_REASON || !e.diff) continue
    const group = groupOf(e.apiVersion)
    if (!wanted.has(`${group.toLowerCase()}/${e.kind.toLowerCase()}/${e.namespace}/${e.name}`)) continue
    for (const field of e.diff.fields) {
      if (!field.path.startsWith('running.')) continue
      const to = sides(field.newValue)[0]
      if (!to) continue
      const from = sides(field.oldValue)
      out.push({
        id: `${e.id}/${field.path}`,
        timestamp: e.timestamp,
        workload: { kind: e.kind, group, namespace: e.namespace, name: e.name },
        container: field.path.slice('running.'.length),
        from: from.map(toSide),
        omittedFrom: Math.max(0, ...from.map((s) => s.omittedOld ?? 0), to.omittedOld ?? 0),
        to: toSide(to),
        rolledBack: to.transition === 'rolled_back',
      })
    }
  }
  return out.sort((a, b) => Date.parse(b.timestamp) - Date.parse(a.timestamp))
}

/** The environment others are compared with: the highest-ranked one (prod
 *  before staging before dev) whose code is known, else the first known, else
 *  the first. */
export function baselineEnv(envs: AppCodeEnv[], rank: (env: string) => number | null): AppCodeEnv | undefined {
  const byRank = (list: AppCodeEnv[]) => [...list].sort((a, b) => (rank(b.env) ?? -1) - (rank(a.env) ?? -1))
  const known = envs.filter((e) => e.commits.length > 0 && e.status !== 'unreadable' && e.status !== 'loading')
  return byRank(known)[0] ?? byRank(envs)[0]
}

function deliveryNote(reads: AppCodeWorkloadRead[]): string | undefined {
  const ready = reads.filter((r): r is Extract<AppCodeWorkloadRead, { status: 'ready' }> => r.status === 'ready')
  if (ready.length === 0 || ready.some((r) => r.source.deployment)) return undefined
  const reasons = ready.map((r) => r.source.deploymentUnknown)
  if (reasons.every((u) => u?.reason === 'no_manager' || u?.reason === 'no_manager_found')) return 'Not managed by GitOps'
  if (reasons.some((u) => u?.tool === 'helm')) return 'Installed with Helm'
  return 'Unknown'
}
