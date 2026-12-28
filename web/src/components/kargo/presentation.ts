import {
  getPromotionPhaseTone,
  getWarehouseStatus,
  issueTitle,
  type HealthLevel,
  type Issue,
  type StatusBadge,
} from '@skyhook-io/k8s-ui'
import type { KargoFreightRefView, KargoLagView, KargoPromotionView, KargoStageView, KargoWarehouseView } from '../../api/kargo'
import type { WorkspaceKindCoverage } from '../workspace/coverage'

/** The Stage's state as Kargo's own UI names it, with a tone. */
export function stagePhaseTone(phase: string): HealthLevel {
  switch (phase) {
    case 'Ready': return 'healthy'
    case 'Failed': return 'unhealthy'
    case 'Promoting':
    case 'Verifying':
    case 'Reconciling': return 'neutral'
    default: return 'unknown'
  }
}

export function promotionTone(phase: string | undefined): HealthLevel {
  return getPromotionPhaseTone(phase)
}

const FAILURE_CAUSE_MAX = 140
const FAILURE_TAIL_MIN = 80

/**
 * A failed promotion as the page shows it: the cause leading, the step it
 * stopped at, and Kargo's full message for the tooltip. A long error chain
 * ("a: b: c: d") keeps its outer error and its innermost ones, which say why,
 * so a clamped line doesn't cut the reason off.
 */
export function promotionFailure(p: Pick<KargoPromotionView, 'failedStep' | 'failure' | 'failureCause'>): { cause: string; step?: string; full: string } {
  const full = p.failure?.trim()
  if (!full) return { cause: 'Kargo recorded no reason.', step: p.failedStep, full: 'Kargo recorded no reason.' }
  return { cause: shortenErrorChain(p.failureCause?.trim() || full), step: p.failedStep, full }
}

export function shortenErrorChain(text: string): string {
  if (text.length <= FAILURE_CAUSE_MAX) return text
  const segments = text.split(': ')
  if (segments.length < 2) return text
  let start = segments.length - 1
  while (start > 1 && segments.slice(start).join(': ').length < FAILURE_TAIL_MIN) start--
  const tail = segments.slice(start).join(': ')
  const withHead = `${segments[0]}: … ${tail}`
  return withHead.length <= FAILURE_CAUSE_MAX ? withHead : `… ${tail}`
}

/** The lag answer's tone: behind is the reader's question, not a fault; unknown reads as unknown. */
export function lagTone(lag: KargoLagView): HealthLevel {
  // Nothing offered yet, or a version the stage moved off: neither is the stage being up to date.
  if (lag.reason === 'nothingUpstream' || lag.reason === 'heldBefore') return 'neutral'
  if (lag.state === 'current') return 'healthy'
  if (lag.state === 'unknown') return 'unknown'
  // A failure upstream is that stage's, and it is red there; here it only explains the wait.
  return lag.reason === 'lastPromotionFailed' ? 'unhealthy' : 'neutral'
}

export function warehouseStatus(wh: KargoWarehouseView): StatusBadge {
  return getWarehouseStatus({ status: { conditions: wh.conditions } })
}

/** The discovery error Kargo reports on a Warehouse, if any. */
export function warehouseError(wh: KargoWarehouseView): string | undefined {
  const healthy = wh.conditions?.find((c) => c.type === 'Healthy')
  return healthy?.status === 'False' ? healthy.message || healthy.reason : undefined
}

/** The metric Argo Rollouts names in a failed analysis message ("Metric \"error-rate\" assessed Failed ..."). */
export function failedMetric(message: string | undefined): string | undefined {
  return message?.match(/Metric "([^"]+)"/)?.[1]
}

/** One thing about a stage that needs a look, as the map, the list and the counts all read it. */
export interface StageSignal {
  kind: 'promotion' | 'verification' | 'health' | 'stage' | 'upstream'
  tone: HealthLevel
  /** Counts toward "failing": the stage's delivery or its current version is broken. */
  failing: boolean
  label: string
  /** The label with what failed, short enough for a map node: "Verification failed: error-rate". */
  brief?: string
  detail?: string
  /** Kargo's own message, when detail shortens it. */
  full?: string
}

/**
 * Everything about a stage that needs a look, worst first. The version a stage
 * runs and its delivery are separate facts: a stage can run a healthy version
 * while the promotion of the next one failed, so each gets its own signal.
 */
export function stageSignals(stage: KargoStageView): StageSignal[] {
  const out: StageSignal[] = []
  const last = stage.lastPromotion
  if (last && (last.phase === 'Failed' || last.phase === 'Errored')) {
    const failure = promotionFailure(last)
    out.push({ kind: 'promotion', tone: 'unhealthy', failing: true, label: `Promotion ${last.phase.toLowerCase()}`, brief: failure.step ? `Promotion ${last.phase.toLowerCase()} at ${failure.step}` : undefined, detail: failure.step ? `At step ${failure.step}: ${failure.cause}` : failure.cause, full: failure.full })
  }
  const v = stage.verification
  if (v?.failed) {
    const label = v.phase === 'Error' ? 'Verification couldn’t run' : 'Verification failed'
    const metric = failedMetric(v.message)
    out.push({ kind: 'verification', tone: 'unhealthy', failing: true, label, brief: metric ? `${label}: ${metric}` : undefined, detail: v.message })
  }
  if (stage.health?.status === 'Unhealthy') {
    out.push({ kind: 'health', tone: 'unhealthy', failing: true, label: 'Unhealthy', detail: stage.health.issues?.join(' ') || undefined })
  }
  // Kargo marks a stage Failed for reasons that aren't any of the above, such as
  // a reconcile error; its message is on the stage's Ready condition.
  if (stage.phase === 'Failed' && !out.some((s) => s.failing)) {
    out.push({ kind: 'stage', tone: 'unhealthy', failing: true, label: 'Not ready', detail: 'Kargo reports this stage failed. Open it for Kargo’s message.' })
  }
  if (stage.missingUpstream?.length) {
    out.push({ kind: 'upstream', tone: 'unknown', failing: false, label: `Takes versions from ${stage.missingUpstream.join(', ')}`, detail: 'Radar can’t read that stage: it doesn’t exist, or you can’t read it.' })
  }
  return out
}

export function stageFailing(stage: KargoStageView): boolean {
  return stageSignals(stage).some((s) => s.failing)
}

/** Whether a version can go to the stage now and waits for a person to promote it. */
export function stageReady(stage: KargoStageView): boolean {
  return !stage.currentPromotion && stage.whyNotHere.some(readyToPromote)
}

const readyToPromote = (lag: KargoLagView) => !!lag.ready || lag.reason === 'autoPromotionOff'

/** How copy names a version: its alias, else its short name. */
export function freightLabel(f: Pick<KargoFreightRefView, 'name' | 'alias'>): string {
  return f.alias ?? f.name.slice(0, 7)
}

/** A stage without promotion steps: Kargo records no version on it, however many went through. */
export const PASSES_THROUGH = 'Passes versions through'

const BEHIND_TEXT: Record<string, string> = {
  notVerifiedUpstream: 'Newer version not verified upstream',
  verifyingUpstream: 'Newer version verifying upstream',
  verificationFailedUpstream: 'Newer version failed upstream',
  soaking: 'Newer version soaking upstream',
  autoPromotionOff: 'Newer version ready to promote',
  lastPromotionFailed: 'Promotion of newer version failed',
}

/** The stage's one-line state for a map node or a list row: the first problem, else what it is doing. */
export function stageSummary(stage: KargoStageView): { tone: HealthLevel; text: string; brief?: string; detail?: string; full?: string } {
  const [first] = stageSignals(stage)
  if (first && stage.currentPromotion) {
    return { tone: first.tone, text: 'Promoting now', detail: `${first.label}${first.detail ? `: ${first.detail}` : ''}`, full: first.full }
  }
  if (first) return { tone: first.tone, text: first.label, brief: first.brief, detail: first.detail, full: first.full }
  if (stage.currentPromotion) return { tone: 'neutral', text: 'Promoting now' }
  if (stage.controlFlow) return { tone: 'neutral', text: PASSES_THROUGH }
  const v = stage.verification
  if (stage.verificationConfigured && v && (v.phase === 'Running' || v.phase === 'Pending')) return { tone: 'neutral', text: 'Verifying' }
  const neverHeld = stage.current.length === 0
  const behind = stage.whyNotHere.find(readyToPromote) ?? stage.whyNotHere.find((l) => l.state === 'behind')
  // Neutral even when the blocker is a failure: that failure is the upstream stage's, and it is red there.
  if (behind) {
    const text = behind.ready ? BEHIND_TEXT.autoPromotionOff : BEHIND_TEXT[behind.reason] ?? 'Behind upstream'
    const detail = behind.ready && behind.newest
      ? `${freightLabel(behind.ready)} can be promoted now. ${freightLabel(behind.newest)} is newer and can’t yet: ${behind.message}`
      : behind.message
    // A stage that has never held a version has nothing for this one to be newer than.
    return { tone: 'neutral', text: neverHeld ? text.replace(/^Newer version/, 'First version') : text, detail }
  }
  if (neverHeld) return { tone: 'unknown', text: 'Waiting for a first version' }
  const unknown = stage.whyNotHere.find((l) => l.state === 'unknown')
  if (unknown) return { tone: 'unknown', text: 'Newest version: unknown', detail: unknown.message }
  const tone = stagePhaseTone(stage.phase)
  // The newest version offered is one the stage ran and moved off: an older build made later, or a
  // rollback from a newer one. The two look the same, so this says only what happened.
  const ranBefore = stage.whyNotHere.find((l) => l.reason === HELD_BEFORE)
  if (ranBefore) return { tone, text: MOVED_OFF_NEWEST, detail: ranBefore.message }
  const unread = [...new Set(stage.whyNotHere.flatMap((l) => l.unreadUpstream ?? []))]
  if (unread.length) return { tone, text: 'Up to date, as far as Radar can see', detail: unreadUpstreamNote(unread) }
  return { tone, text: 'Up to date' }
}

/** What the page leaves out without the project's Freight, and why it couldn't be read. */
export function freightUnreadNotice(cov: WorkspaceKindCoverage | undefined, project: string): string {
  const yet = cov?.state === 'syncing' ? ' yet' : ''
  return `${unreadReason(cov, 'Freight', project)}, so version names (aliases) and how long each stage has held its version aren’t shown${yet}. The versions themselves come from the stages.`
}

/** The lag reason for a newest version the stage ran before the one it holds now. */
export const HELD_BEFORE = 'heldBefore'
/** What the map, the list and the drawer call it: true after a rollback and when an older build was made later. */
export const MOVED_OFF_NEWEST = 'Moved off the newest version'

type UnreadKind = 'stages' | 'Freight' | 'warehouses'

/**
 * Why a kind's objects in a project aren't on the page, as the start of a
 * sentence ("You don’t have access to Freight in shop"): the reader's access,
 * Radar's own, a load in progress, or a failed read.
 */
export function unreadReason(cov: WorkspaceKindCoverage | undefined, kind: UnreadKind, project: string): string {
  const named = `${kind[0].toUpperCase()}${kind.slice(1)} in ${project}`
  if (cov?.state === 'denied' || cov?.deniedNamespaces?.length) return `You don’t have access to ${kind} in ${project}`
  if (cov?.state === 'uncached' || cov?.uncachedNamespaces?.length) return `The account Radar connects to the cluster with can’t read ${kind} in ${project}`
  if (cov?.state === 'syncing') return `${named} ${kind === 'Freight' ? 'is' : 'are'} still loading`
  return `${named} couldn’t be read`
}

/** Why "up to date" or "already here" is qualified: the upstream stages it doesn't cover. */
export function unreadUpstreamNote(stages: string[]): string {
  return `Radar can’t read ${stages.length === 1 ? 'stage' : 'stages'} ${stages.join(' and ')}, so a newer version may be there.`
}

/** The Warehouses the project's Kargo findings name, each once. */
export function failingWarehouses(issues: Issue[]): string[] {
  return [...new Set(issues.filter((i) => i.kind === 'Warehouse').map((i) => i.name))]
}

/**
 * How many stages fail and how many Warehouses have a problem, worded the same
 * on the page, in the project picker and in the sidebar. Empty when nothing does.
 */
export function failingSummary(stages: number, warehouses: number): string {
  return [
    stages > 0 && `${stages} failing`,
    warehouses > 0 && `${warehouses} ${warehouses === 1 ? 'warehouse with a problem' : 'warehouses with problems'}`,
  ].filter(Boolean).join(', ')
}

/** Kargo findings that share a cause: the same kind of failure, at the same step, with the same error once names and ids are set aside. */
export interface KargoProblemGroup {
  key: string
  /** Short and stable for the URL (?cause=), from the key. */
  id: string
  kind: 'promotion' | 'verification' | 'warehouse' | 'other'
  title: string
  /** The shared error, from the first stage. */
  cause?: string
  /** Kargo's full message, from the first stage. */
  full?: string
  stages: string[]
  /** Warehouses the finding is about, for a Warehouse's own problem. */
  warehouses: string[]
  /** Stages that aren't failing themselves but wait on a version these stages haven't passed. */
  blocks: string[]
  issues: Issue[]
}

/** A short id for a group key, stable across refetches while the cause stays the same. */
export function causeId(key: string): string {
  let h = 5381
  for (let i = 0; i < key.length; i++) h = ((h << 5) + h + key.charCodeAt(i)) >>> 0
  return h.toString(36)
}

/** Lag reasons that mean "the newer version hasn't passed a stage upstream", as opposed to waiting on a soak, a manual promotion or its own failed promotion. */
const WAITS_ON_UPSTREAM = new Set(['verificationFailedUpstream', 'notVerifiedUpstream'])

/**
 * Stages that aren't failing themselves but wait on a newer version that a
 * stage in `from` hasn't passed, directly or through another waiting stage.
 * A wait counts only when its lag names one of those stages (or, when Kargo
 * names none, a direct upstream is one of them).
 */
export function blockedDownstream(from: string[], stages: KargoStageView[]): string[] {
  const blocked = new Set(from)
  const out: string[] = []
  let grew = true
  while (grew) {
    grew = false
    for (const s of stages) {
      if (blocked.has(s.name) || stageFailing(s)) continue
      const waits = s.whyNotHere.some((l) => l.state === 'behind' && WAITS_ON_UPSTREAM.has(l.reason)
        && (l.stages?.length ? l.stages.some((u) => blocked.has(u)) : s.upstream?.some((u) => blocked.has(u))))
      if (waits) {
        blocked.add(s.name)
        out.push(s.name)
        grew = true
      }
    }
  }
  return stages.filter((s) => out.includes(s.name)).map((s) => s.name)
}

/** Stage, Freight and run names, temp paths and ids differ per stage; the error that remains is the cause. */
export function normalizeCause(text: string, stage: string): string {
  const escaped = stage.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  return text
    .replace(stage ? new RegExp(`(?<![\\w-])${escaped}(?![\\w-])`, 'g') : /$^/, '<stage>')
    .replace(/\/tmp\/\S*/g, '<path>')
    .replace(/\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b/gi, '<id>')
    .replace(/\b[0-9a-f]{7,40}\b/gi, '<id>')
    .replace(/\b[0-9a-z]{26}\b/g, '<id>')
    .replace(/\s+/g, ' ')
    .trim()
}

function issueStage(issue: Issue, stages: KargoStageView[]): KargoStageView | undefined {
  if (issue.kind === 'Stage') return stages.find((s) => s.name === issue.name)
  if (issue.kind === 'Promotion') return stages.find((s) => s.lastPromotion?.name === issue.name)
  return undefined
}

/**
 * The project's Kargo findings grouped by cause, the largest group first. A
 * finding Radar can't tie to a stage's own failure record stays on its own.
 */
export function groupKargoProblems(issues: Issue[], stages: KargoStageView[], warehouses: KargoWarehouseView[] = []): KargoProblemGroup[] {
  const groups = new Map<string, Omit<KargoProblemGroup, 'id' | 'blocks'>>()
  for (const issue of issues) {
    const stage = issueStage(issue, stages)
    let key = `issue|${issue.id}`
    let group: Omit<KargoProblemGroup, 'stages' | 'issues' | 'key' | 'id' | 'blocks' | 'warehouses'> = { kind: 'other', title: issueTitle(issue), cause: issue.message?.trim() }
    const warehouse = issue.kind === 'Warehouse' ? warehouses.find((w) => w.name === issue.name) : undefined
    const last = stage?.lastPromotion
    const v = stage?.verification
    const recorded = last?.failureCause || last?.failure
    // Without a recorded error two failures share nothing Radar can see, so each stays on its own.
    if (stage && issue.reason === 'KargoPromotionFailed' && issue.kind === 'Promotion' && last && recorded && (last.phase === 'Failed' || last.phase === 'Errored')) {
      const failure = promotionFailure(last)
      key = `promotion|${last.phase}|${failure.step ?? ''}|${normalizeCause(recorded, stage.name)}`
      group = { kind: 'promotion', title: `Promotion ${last.phase.toLowerCase()}${failure.step ? ` at step ${failure.step}` : ''}`, cause: failure.cause, full: failure.full }
    } else if (stage && issue.reason === 'KargoVerificationFailed' && issue.kind === 'Stage' && v && (v.phase === 'Failed' || v.phase === 'Error') && v.message) {
      key = `verification|${v.phase}|${normalizeCause(v.message, stage.name)}`
      const label = v.phase === 'Error' ? 'Verification couldn’t run' : 'Verification failed'
      const metric = failedMetric(v.message)
      group = { kind: 'verification', title: metric ? `${label}: ${metric}` : label, cause: v.message }
    } else if (warehouse) {
      const healthy = warehouse.conditions?.find((c) => c.type === 'Healthy')
      const error = warehouseError(warehouse) ?? issue.message?.trim()
      group = {
        kind: 'warehouse',
        title: healthy?.reason === 'DiscoveryFailed' ? `Warehouse ${warehouse.name} can’t discover new versions` : `Warehouse ${warehouse.name} reports a problem`,
        cause: error ? shortenErrorChain(error) : undefined,
        full: error,
      }
    }
    const existing = groups.get(key)
    if (existing) {
      existing.issues.push(issue)
      if (stage && !existing.stages.includes(stage.name)) existing.stages.push(stage.name)
    } else {
      groups.set(key, { key, ...group, stages: stage ? [stage.name] : [], warehouses: warehouse ? [warehouse.name] : [], issues: [issue] })
    }
  }
  const order = (g: KargoProblemGroup) => (g.kind === 'promotion' ? 0 : g.kind === 'verification' ? 1 : g.kind === 'warehouse' ? 2 : 3)
  const warehouseStages = (names: string[]) => stages.filter((s) => s.warehouses?.some((w) => names.includes(w))).map((s) => s.name)
  return [...groups.values()].map((g) => ({
    ...g,
    id: causeId(g.key),
    blocks: g.stages.length ? blockedDownstream(g.stages, stages) : [],
    // A Warehouse that can't discover versions holds back the stages it feeds.
    ...(g.kind === 'warehouse' ? { blocks: warehouseStages(g.warehouses) } : {}),
  })).sort((a, b) => b.issues.length - a.issues.length || order(a) - order(b) || a.title.localeCompare(b.title))
}

/** Stages that need attention first, then pipeline order. */
export function stageListOrder(stages: KargoStageView[]): KargoStageView[] {
  return stages.map((s, i) => ({ s, i, failing: stageFailing(s) })).sort((a, b) => Number(b.failing) - Number(a.failing) || a.i - b.i).map((x) => x.s)
}

/**
 * The list's rows, problems first: a chosen cause's stages when one is
 * chosen, and only those that need attention when the list is narrowed to them.
 */
export function stageListRows(stages: KargoStageView[], filter: 'all' | 'attention', only?: string[]): KargoStageView[] {
  return stageListOrder(stages).filter((s) => (!only || only.includes(s.name)) && (filter === 'all' || stageFailing(s)))
}
