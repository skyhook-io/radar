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

import type {
  ImageSourceSuspect,
  ImageSourceUnknownReason,
  WorkloadDeploymentSource,
  WorkloadImageSource,
  WorkloadSourceResponse,
} from '../types/workload-source'
import { buildCommitBrowseUrl, buildForgeRepoBrowseUrl, formatRepoDisplayName, shortCommitSha } from './git-provider-urls'
import { stripEnvAffix } from './applications'
import { stripTrailingSlashes } from './url-path'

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
  | { workload: AppCodeWorkloadRef; status: 'ready'; source: WorkloadSourceResponse; stale?: boolean }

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
  /** The environment instance's health and serving readiness, for display. */
  health?: string
  ready?: number
  desired?: number
  /** How many workloads the environment has, when the host read none of them. */
  workloadCount?: number
}

export interface AppCommit {
  repository?: string
  revision: string
  /** When every running image with this commit had started (the latest
   *  runningSince among them); absent when any of them doesn't say. */
  since?: string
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
  /** No-metadata template containers (such as third-party sidecars) kept out of
   *  unknownContainers and unknownReasons, still tracked by digest@platform so
   *  differing sidecar images across environments block "Same code". */
  quietContainers: Array<{ container: string; digests: string[] }>
  /** Why a counted container's commit isn't known, one entry per container
   *  that has a running image without a usable commit. */
  /** `images` (the image references) is set for registry_auth_required, so
   *  the fix can be matched to the registry. */
  unknownReasons: Array<{ container: string; reason: AppCodeUnknownReason; images?: string[] }>
  deployment?: WorkloadDeploymentSource
  /** Refresh failed; source data came from a cached snapshot. */
  stale?: boolean
}

/** The server's image unknown reason, or why the client didn't use a value it got. */
export type AppCodeUnknownReason =
  | ImageSourceUnknownReason
  | ImageSourceSuspect
  | 'provenance_unreadable'
  | 'no_commit_recorded'
  | 'tag_only'
  | 'not_resolved'
  | (string & {})

const UNKNOWN_REASON_LABEL: Record<string, string> = {
  registry_auth_required: 'needs registry access',
  registry_blocked: 'registry address blocked',
  rate_limited: 'registry rate-limited',
  registry_unavailable: "registry couldn't be reached",
  provenance_unreadable: "build info couldn't be read",
  budget_exhausted: 'registry read timed out',
  image_not_found: 'image not found in the registry',
  no_source_metadata: "image doesn't record its commit",
  no_commit_recorded: 'image names a repository but no commit',
  image_identity_unknown: 'image not pulled yet',
  platform_unknown: 'platform unknown',
  may_be_inherited: 'commit label may come from the base image',
  unpaired: "repository and commit come from different sources",
  dirty_checkout: 'built from a modified checkout',
  no_build_timestamp: 'image has no build timestamp to verify its commit label',
  tag_only: 'only a tag, unverified',
  not_resolved: "commit wasn't read when the change was recorded",
}

export function unknownReasonLabel(reason: AppCodeUnknownReason): string {
  return UNKNOWN_REASON_LABEL[reason] ?? "couldn't be read"
}

function unknownReasonOf(row: WorkloadImageSource): AppCodeUnknownReason {
  if (!row.digest) return 'image_identity_unknown'
  if (row.source.revision?.suspect) return row.source.revision.suspect
  // A registry failure is the actionable reason even when the tag looks like a commit.
  if (row.unknown?.reason && row.unknown.reason !== 'no_source_metadata') return row.unknown.reason
  if (row.source.revisionCandidate) return 'tag_only'
  if (row.provenance === 'unreadable') return 'provenance_unreadable'
  if (row.unknown?.reason) return row.unknown.reason
  // No unknown reason but no usable commit: the image named something (a
  // repository) without a commit. Not the same as recording nothing at all.
  return 'no_commit_recorded'
}

/** A workload whose every counted container runs a verified commit. */
export function workloadFullyKnown(w: AppCodeWorkload): boolean {
  return w.status === 'known' && w.unknownContainers.length === 0 && !w.containers.some((c) => c.unresolved || c.pending)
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
  rolloutNote?: string
  /** Every workload of the environment has a source read. */
  complete: boolean
  /** Refresh failed on at least one workload; cached code may be out of date. */
  stale?: boolean
  health?: string
  ready?: number
  desired?: number
  workloadCount?: number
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

const FULL_SHA = /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/
const SHORT_SHA = /^(?:[0-9a-f]{7,40}|[0-9a-f]{64})$/

// Template containers when the server lists them. Without templateContainers
// (an older Radar, or a workload whose template couldn't be read), both regular
// containers (kind: "container") and native sidecars (kind: "sidecar") count;
// init and ephemeral containers never count.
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
    ...(row.runningSince ? { since: row.runningSince } : {}),
  }
}

function laterSince(a: string | undefined, b: string | undefined): string | undefined {
  if (!a || !b) return undefined
  return Date.parse(a) >= Date.parse(b) ? a : b
}

/** A repository's identity for equality: the forge URL when known. */
export function repoIdentity(repo: string | undefined): string {
  if (!repo) return ''
  const forge = buildForgeRepoBrowseUrl(repo)
  if (forge) return forge.toLowerCase()
  return stripTrailingSlashes(repo.trim().toLowerCase().replace(/^[a-z][a-z0-9+.-]*:\/\//, '')).replace(/\.git$/, '')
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
    return
  }
  const prev = list[existing]
  const since = laterSince(prev.since, commit.since)
  const merged = commit.revision.length > prev.revision.length ? { ...commit, repository: commit.repository ?? prev.repository } : { ...prev }
  if (since) merged.since = since
  else delete merged.since
  list[existing] = merged
}

export function summarizeWorkload(read: AppCodeWorkloadRead): AppCodeWorkload {
  if (read.status !== 'ready') {
    return { workload: read.workload, status: read.status, containers: [], unknownContainers: [], quietContainers: [], unknownReasons: [] }
  }
  const source = read.source
  const template = source.templateContainers?.length ? new Set(source.templateContainers) : null
  const byContainer = new Map<string, AppCommit[]>()
  const digests = new Map<string, Set<string>>()
  const unresolved = new Set<string>()
  const pending = new Set<string>()
  const reasons = new Map<string, AppCodeUnknownReason>()
  const reasonImages = new Map<string, Set<string>>()
  const otherUnknown = new Set<string>()
  for (const row of source.images) {
    if (!counted(row, template)) continue
    const ds = digests.get(row.container) ?? new Set<string>()
    // A multi-arch index digest names a different image per platform, so a
    // digest without a known platform can't show two Pods run the same image.
    if (row.digest && row.platform && !row.platformAssumed) ds.add(`${row.digest}@${row.platform}`)
    digests.set(row.container, ds)
    const commit = runningRow(row, template)
    if (!commit) {
      // During a rollout one container can run several images; a registry
      // failure is more actionable than missing labels, so it wins.
      const reason = unknownReasonOf(row)
      if (reason !== 'no_source_metadata') otherUnknown.add(row.container)
      const prev = reasons.get(row.container)
      if (!prev || (prev === 'no_source_metadata' && reason !== 'no_source_metadata')) reasons.set(row.container, reason)
      if (reason === 'registry_auth_required') reasonImages.set(row.container, (reasonImages.get(row.container) ?? new Set()).add(row.image))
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
  // A container whose image records no commit at all, beside one that does, is
  // usually a third-party sidecar: keep it out of unknownReasons so it isn't
  // named as unknown, while still tracking its digest@platform in
  // quietContainers so differing sidecar images block "Same code". A workload
  // with no verified commit keeps every reason.
  const quiet = (c: string) => byContainer.size > 0 && !byContainer.has(c) && !otherUnknown.has(c) && reasons.get(c) === 'no_source_metadata'
  const unknownContainers = [...digests.entries()]
    .filter(([c]) => !byContainer.has(c) && !quiet(c))
    .map(([container, ds]) => ({ container, digests: pending.has(container) ? [] : [...ds].sort() }))
    .sort((a, b) => a.container.localeCompare(b.container))
  const quietContainers = [...digests.entries()]
    .filter(([c]) => quiet(c))
    .map(([container, ds]) => ({ container, digests: pending.has(container) ? [] : [...ds].sort() }))
    .sort((a, b) => a.container.localeCompare(b.container))
  return {
    workload: read.workload,
    status: containers.length > 0 ? 'known' : 'unknown',
    containers,
    unknownContainers,
    quietContainers,
    unknownReasons: [...reasons.entries()]
      .filter(([container]) => !quiet(container))
      .map(([container, reason]) => (reason === 'registry_auth_required' && reasonImages.has(container)
        ? { container, reason, images: [...reasonImages.get(container)!].sort() }
        : { container, reason }))
      .sort((a, b) => a.container.localeCompare(b.container)),
    deployment: source.deployment,
    ...(read.stale ? { stale: true } : {}),
  }
}

export function summarizeEnv(input: AppCodeEnvInput): AppCodeEnv {
  const workloads = input.workloads.map(summarizeWorkload)
  const stale = Boolean(input.stale || workloads.some((w) => w.stale))
  const commits: AppCommit[] = []
  for (const w of workloads) for (const c of w.containers) for (const commit of c.commits) addDistinct(commits, commit)
  let status: AppCodeEnvStatus
  if (workloads.some((w) => w.status === 'loading')) status = 'loading'
  else if (workloads.length > 0 && workloads.every((w) => w.status === 'unreadable')) status = 'unreadable'
  else if (commits.length === 0) status = 'unknown'
  else if (
    input.complete === false ||
    stale ||
    workloads.some((w) => !workloadFullyKnown(w))
  ) status = 'partial'
  else status = 'known'
  return {
    appKey: input.appKey,
    env: input.env,
    status,
    workloads,
    commits,
    deployment: workloads.find((w) => w.deployment)?.deployment,
    rolloutNote: input.rolloutNote,
    complete: input.complete !== false && !stale,
    ...(stale ? { stale: true } : {}),
    health: input.health,
    ready: input.ready,
    desired: input.desired,
    ...(input.workloadCount !== undefined ? { workloadCount: input.workloadCount } : {}),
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
  if (!FULL_SHA.test(from) || !FULL_SHA.test(to) || from.length !== to.length || from === to) return undefined
  const commitUrl = buildCommitBrowseUrl(repository, to)
  if (!commitUrl) return undefined
  if (commitUrl.startsWith('https://github.com/')) return commitUrl.replace(`/commit/${to}`, `/compare/${from}..${to}`)
  if (commitUrl.startsWith('https://gitlab.com/')) return commitUrl.replace(`/-/commit/${to}`, `/-/compare/${from}...${to}?straight=true`)
  return undefined
}

function compareWorkloads(viewed: AppCodeWorkload | undefined, other: AppCodeWorkload | undefined): AppCodeWorkloadComparison {
  const name = (viewed ?? other)!.workload.name
  if (!viewed || !other || viewed.status !== 'known' || other.status !== 'known' || viewed.stale || other.stale) {
    return { name, viewed, other, verdict: 'unknown' }
  }
  let verdict: AppCodeVerdict = 'same'
  const differing: Array<[AppCodeContainer, AppCodeContainer]> = []
  const names = new Set([
    ...viewed.containers.map((c) => c.container),
    ...other.containers.map((c) => c.container),
    ...viewed.unknownContainers.map((c) => c.container),
    ...other.unknownContainers.map((c) => c.container),
    ...viewed.quietContainers.map((c) => c.container),
    ...other.quietContainers.map((c) => c.container),
  ])
  for (const container of names) {
    const a = viewed.containers.find((c) => c.container === container)
    const b = other.containers.find((c) => c.container === container)
    if (!a || !b) {
      // Neither side names a commit (e.g. a vendor proxy declared in the
      // template): the same image digests are still the same code.
      const ua = viewed.unknownContainers.find((c) => c.container === container) ?? viewed.quietContainers.find((c) => c.container === container)
      const ub = other.unknownContainers.find((c) => c.container === container) ?? other.quietContainers.find((c) => c.container === container)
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
      if (viewed.status === 'loading' || env.status === 'loading') {
        return { env, verdict: 'unknown' as const, workloads: [] }
      }
      const workloads = pairWorkloads(viewed.workloads, env.workloads, envTokens).map(([v, o]) => compareWorkloads(v, o))
      if (viewed.status === 'unreadable' || env.status === 'unreadable') {
        return { env, verdict: 'unknown' as const, workloads }
      }
      if (viewed.stale || env.stale) {
        return {
          env,
          verdict: 'unknown' as const,
          workloads: workloads.map((w) => (w.verdict === 'unknown' ? w : { ...w, verdict: 'unknown' as const, compareUrl: undefined })),
        }
      }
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

/** True when an image tag is the commit it was built from (CI tagging images
 *  with the SHA), so showing both would repeat one fact. */
export function tagIsCommit(tag: string | undefined, commits: AppCommit[]): boolean {
  const t = tag?.trim().toLowerCase() ?? ''
  return SHORT_SHA.test(t) && commits.some((c) => c.revision.startsWith(t))
}

/** Every tag shown for the app is one of the environment's verified commits. */
export function tagsAreCommits(tags: string[], env: AppCodeEnv | undefined): boolean {
  return !!env && env.commits.length > 0 && tags.length > 0 && tags.every((t) => tagIsCommit(t, env.commits))
}

/** Whether the Version fact should show the image tags: not when every tag is
 *  one of the environment's verified commits, and not yet while that
 *  environment's code is still loading and every tag looks like a SHA (it
 *  would show, then vanish). */
export function showTagsAsVersion(tags: string[], env: AppCodeEnv | undefined): boolean {
  if (tags.length === 0) return false
  if (env?.status === 'loading' && tags.every((t) => SHORT_SHA.test(t.trim().toLowerCase()))) return false
  return !tagsAreCommits(tags, env)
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
  /** The image reference; the only identity a side rebuilt from a ReplicaSet may have. */
  image?: string
  repository?: string
  revision?: string
  unknown?: string
  /** A commit the image names that Radar can't vouch for: one flagged as
   *  possibly inherited or unpaired (`suspect` says which), or a commit-like
   *  image tag (`suspect` is "tag_only"). Never set with `revision`. */
  unverified?: { value: string; suspect: string }
}

export type GitOpsManager = 'argocd' | 'flux'

export function normalizeGitOpsManager(tool: string | undefined | null): GitOpsManager | undefined {
  if (!tool) return undefined
  const t = tool.toLowerCase()
  if (t === 'argocd') return 'argocd'
  if (t === 'flux' || t === 'fluxcd') return 'flux'
  return undefined
}

const GITOPS_MANAGER_LABEL: Record<GitOpsManager, string> = {
  argocd: 'Argo CD',
  flux: 'Flux',
}

/** Who last wrote the container's image in the workload's template when Radar
 *  saw the change (the field manager), and what that means to a reader. */
export interface AppCodeSetter {
  manager: string
  by: 'argocd' | 'flux' | 'helm' | 'kubectl' | 'radar' | 'other'
  /** Human-readable client label for UI copy (e.g. "Argo CD", "Flux", "kubectl", "helm", "Radar", or raw manager). */
  client?: string
}

const SETTER_CLIENT_BY_KIND: Partial<Record<AppCodeSetter['by'], string>> = {
  argocd: 'Argo CD',
  flux: 'Flux',
  helm: 'helm',
  kubectl: 'kubectl',
  radar: 'Radar',
}

export function codeSetter(manager: string | undefined): AppCodeSetter | undefined {
  if (!manager) return undefined
  const m = manager.toLowerCase()
  if (m === 'argocd-controller' || m === 'argocd-application-controller' || m.startsWith('argocd')) {
    return { manager, by: 'argocd', client: 'Argo CD' }
  }
  if (m === 'kustomize-controller' || m === 'helm-controller') {
    return { manager, by: 'flux', client: 'Flux' }
  }
  if (m === 'helm') {
    return { manager, by: 'helm', client: 'helm' }
  }
  if (m === 'radar' || m === 'kubectl-radar') {
    return { manager, by: 'radar', client: 'Radar' }
  }
  if (m.startsWith('kubectl')) {
    return { manager, by: 'kubectl', client: 'kubectl' }
  }
  return { manager, by: 'other', client: manager }
}

/** Older Argo CD versions record client-side-apply writes under
 *  kubectl-client-side-apply, which cannot be distinguished from a manual
 *  kubectl apply. */
export function isAmbiguousGitOpsSetter(
  setBy: AppCodeSetter | undefined,
  gitopsManager?: GitOpsManager | 'fluxcd' | null,
): boolean {
  if (!setBy) return false
  return (
    normalizeGitOpsManager(gitopsManager) === 'argocd' &&
    setBy.manager.toLowerCase() === 'kubectl-client-side-apply'
  )
}

/** Wording and alert state for who set a workload's image.
 *  When a GitOps manager owns the workload and any other client set the image,
 *  returns "image set outside <Manager> (<client>)" with outsideManager=true;
 *  otherwise "image set by <client>". Under Argo CD, kubectl-client-side-apply
 *  stays neutral ("image set by kubectl apply") because older Argo CD versions
 *  write under that manager too. */
export function codeSetterDisplay(
  setBy: AppCodeSetter,
  gitopsManager?: GitOpsManager | 'fluxcd' | null,
): { text: string; outsideManager: boolean } {
  if (isAmbiguousGitOpsSetter(setBy, gitopsManager)) {
    return {
      text: 'image set by kubectl apply',
      outsideManager: false,
    }
  }
  const client = setBy.client ?? SETTER_CLIENT_BY_KIND[setBy.by] ?? setBy.manager
  const manager = normalizeGitOpsManager(gitopsManager)
  if (manager && setBy.by !== manager) {
    return {
      text: `image set outside ${GITOPS_MANAGER_LABEL[manager]} (${client})`,
      outsideManager: true,
    }
  }
  return {
    text: `image set by ${client}`,
    outsideManager: false,
  }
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
  setBy?: AppCodeSetter
  /** Rebuilt from the workload's ReplicaSets after Radar restarted, not seen live. */
  reconstructed?: boolean
  /** The rebuilt row's time is only the earliest the change could have
   *  happened, not when it did. */
  approximateTime?: boolean
}

export const RUNNING_CODE_CHANGED_REASON = 'RunningCodeChanged'

interface RecordedSide {
  digest?: string
  image?: string
  repository?: { value?: string; suspect?: string }
  revision?: { value?: string; suspect?: string }
  revisionCandidate?: { value?: string }
  unknown?: string
  omittedOld?: number
}

interface RecordedNewSide extends RecordedSide {
  setBy?: { manager?: string }
  reconstructed?: boolean
  transition?: 'rolled_back' | (string & {})
  approximateTime?: boolean
}

export interface RunningCodeEvent {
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
  const unverified = revision
    ? undefined
    : raw.revision?.value && raw.revision.suspect
      ? { value: raw.revision.value.toLowerCase(), suspect: raw.revision.suspect }
      : raw.revisionCandidate?.value
        ? { value: raw.revisionCandidate.value.toLowerCase(), suspect: 'tag_only' }
        : undefined
  return { digest: raw.digest, image: raw.image, repository, revision, unknown: raw.unknown, ...(unverified ? { unverified } : {}) }
}

function sides(value: unknown): RecordedSide[] {
  if (!value || typeof value !== 'object') return []
  return (Array.isArray(value) ? value : [value]) as RecordedSide[]
}

function groupOf(apiVersion: string | undefined): string {
  if (!apiVersion || !apiVersion.includes('/')) return ''
  return apiVersion.split('/')[0]
}

export type RunningCodeFieldChange = Omit<AppCodeChange, 'id' | 'timestamp' | 'workload'>

/** One recorded running.<container> field, parsed; null for any other path. */
export function parseRunningCodeField(field: { path: string; oldValue: unknown; newValue: unknown }): RunningCodeFieldChange | null {
  if (!field.path.startsWith('running.')) return null
  const to = sides(field.newValue)[0] as RecordedNewSide | undefined
  if (!to) return null
  const from = sides(field.oldValue)
  return {
    container: field.path.slice('running.'.length),
    from: from.map(toSide),
    omittedFrom: Math.max(0, ...from.map((s) => s.omittedOld ?? 0), to.omittedOld ?? 0),
    to: toSide(to),
    rolledBack: to.transition === 'rolled_back',
    ...(codeSetter(to.setBy?.manager) ? { setBy: codeSetter(to.setBy?.manager) } : {}),
    ...(to.reconstructed ? { reconstructed: true } : {}),
    ...(to.approximateTime ? { approximateTime: true } : {}),
  }
}

/** The running-code changes one RunningCodeChanged row records, one per container. */
export function codeChangesOfEvent(e: RunningCodeEvent): AppCodeChange[] {
  if (e.reason !== RUNNING_CODE_CHANGED_REASON || !e.diff) return []
  const workload = { kind: e.kind, group: groupOf(e.apiVersion), namespace: e.namespace, name: e.name }
  return e.diff.fields.flatMap((field) => {
    const parsed = parseRunningCodeField(field)
    return parsed ? [{ id: `${e.id}/${field.path}`, timestamp: e.timestamp, workload, ...parsed }] : []
  })
}

/** The recorded running-code changes of the given workloads, newest first. */
export function appCodeChangesFromEvents(events: RunningCodeEvent[], workloads: AppCodeWorkloadRef[]): AppCodeChange[] {
  const wanted = new Set(workloads.map((w) => `${(w.group ?? '').toLowerCase()}/${w.kind.toLowerCase()}/${w.namespace}/${w.name}`))
  const out: AppCodeChange[] = []
  for (const e of events) {
    if (e.reason !== RUNNING_CODE_CHANGED_REASON || !e.diff) continue
    const group = groupOf(e.apiVersion)
    if (!wanted.has(`${group.toLowerCase()}/${e.kind.toLowerCase()}/${e.namespace}/${e.name}`)) continue
    out.push(...codeChangesOfEvent(e))
  }
  return out.sort((a, b) => Date.parse(b.timestamp) - Date.parse(a.timestamp))
}

/** Why a change's side names no verified commit, in words; null when it does. */
export function codeSideUnknownText(side: AppCodeSide): string | null {
  if (side.revision) return null
  // As in unknownReasonOf: a registry failure is the actionable reason even
  // when a tag or label names a commit.
  if (side.unknown && side.unknown !== 'no_source_metadata') return unknownReasonLabel(side.unknown)
  if (side.unverified) return unknownReasonLabel(side.unverified.suspect)
  return unknownReasonLabel(side.unknown ?? 'no_commit_recorded')
}

const DOCKER_HUB_HOSTS = new Set([
  'docker.io',
  'index.docker.io',
  'registry-1.docker.io',
  'registry.hub.docker.com',
])

/** Canonicalizes an OCI image reference for equality checks: expands Docker Hub
 *  short names to docker.io/library/<name>, collapses Docker Hub aliases to
 *  docker.io, defaults an omitted tag to :latest when no digest is present, and
 *  lowercases registry/repo/digest while preserving tag casing. */
export function normalizeImageRef(ref: string): string {
  const trimmed = ref.trim()
  if (!trimmed) return ''

  const at = trimmed.lastIndexOf('@')
  const namePart = at >= 0 ? trimmed.slice(0, at) : trimmed
  const digestPart = at >= 0 ? trimmed.slice(at + 1).toLowerCase() : ''

  const slash = namePart.lastIndexOf('/')
  const colon = namePart.lastIndexOf(':')
  const repoPart = colon > slash ? namePart.slice(0, colon) : namePart
  let tagPart = colon > slash ? namePart.slice(colon + 1) : ''
  if (!tagPart && !digestPart) tagPart = 'latest'

  let registry: string
  let repo: string
  const firstSlash = repoPart.indexOf('/')
  if (firstSlash < 0) {
    registry = 'docker.io'
    repo = `library/${repoPart.toLowerCase()}`
  } else {
    const first = repoPart.slice(0, firstSlash).toLowerCase()
    const rest = repoPart.slice(firstSlash + 1).toLowerCase()
    if (first === 'localhost' || first.includes('.') || first.includes(':')) {
      registry = first
      repo = rest
      if (DOCKER_HUB_HOSTS.has(registry)) {
        registry = 'docker.io'
        if (!repo.includes('/')) repo = `library/${repo}`
      }
    } else {
      registry = 'docker.io'
      repo = `${first}/${rest}`
    }
  }

  let out = `${registry}/${repo}`
  if (tagPart) out += `:${tagPart}`
  if (digestPart) out += `@${digestPart}`
  return out
}

function sha256DigestOf(ref: string): string | null {
  const at = ref.lastIndexOf('@')
  const tail = (at >= 0 ? ref.slice(at + 1) : ref).trim().toLowerCase()
  return tail.startsWith('sha256:') ? tail : null
}

/** Reports whether a running container row matches a workload template's
 *  declared image reference. When the template pins a digest, compares digests
 *  (or normalized refs); otherwise strips any trailing @sha256:... pinned by an
 *  admission webhook before comparing normalized references. */
export function imageMatchesTemplate(
  rowImage: string,
  rowDigest: string | undefined,
  templateImage: string | undefined,
): boolean {
  const tmpl = templateImage?.trim()
  if (!tmpl) return false
  const pod = rowImage.trim()
  if (tmpl.includes('@')) {
    if (rowDigest) {
      const td = sha256DigestOf(tmpl)
      const pd = sha256DigestOf(rowDigest)
      if (td && pd && td === pd) return true
    }
    return Boolean(pod && normalizeImageRef(pod) === normalizeImageRef(tmpl))
  }
  if (!pod) return false
  const at = pod.lastIndexOf('@')
  const unpinned = at >= 0 && pod.slice(at + 1).toLowerCase().startsWith('sha256:') ? pod.slice(0, at) : pod
  return normalizeImageRef(unpinned) === normalizeImageRef(tmpl)
}
