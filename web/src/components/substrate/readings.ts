import { formatDuration, toneFillClass, type BadgeSeverity, type StatusTone } from '@skyhook-io/k8s-ui'
import { isForbiddenError } from '../../api/client'
import { substrateErrorCode } from '../../api/substrateWorkspace'
import type {
  KagentActor,
  KagentAgentRef,
  KagentAttribution,
  KagentUnattributed,
  SubstrateAPITier,
  SubstrateActorState,
  SubstrateAttention,
  SubstrateCode,
  SubstrateCoverage,
  SubstrateRef,
  SubstrateResumesWith,
  SubstrateSnapshot,
  SubstrateStateCounts,
  SubstrateSubject,
  SubstrateTemplateRow,
  SubstratePoolRow,
  SubstrateK8sPool,
  SubstratePoolsCoverage,
  SubstrateLacking,
  SubstrateWorkerImpact,
  SubstrateWorkerRow,
} from '../../api/substrateWorkspace'

// Radar's reading of Substrate values for the screens: labels, tones and the
// sentences that explain them. Pure, so the screens and tests share them.

export const ACTOR_STATE_LABEL: Record<SubstrateActorState, string> = {
  running: 'Running',
  suspended: 'Suspended',
  resuming: 'Resuming',
  suspending: 'Suspending',
  reverting: 'Reverting',
  crashed: 'Crashed',
  deleting: 'Deleting',
  unknown: 'Unknown',
}

/** The states an actor passes through on its way between running and suspended. */
export const IN_PROGRESS_STATES: readonly SubstrateActorState[] = ['resuming', 'suspending', 'reverting', 'deleting']

/** Display order, the state bar's and the legend's. */
export const ACTOR_STATE_ORDER: readonly SubstrateActorState[] = ['crashed', 'resuming', 'suspending', 'reverting', 'deleting', 'running', 'suspended', 'unknown']

// One tone per state, the same on badges, state bars and the placement grid.
// Suspended is where most actors rest, so it reads quietest. A resume,
// suspend, revert or delete in flight is routine: one quiet in-flight tone.
// Amber is kept for a transition that is stuck (actorStateReading), a crash
// reads as a failure.
const STATE_TONE: Record<SubstrateActorState, StatusTone> = {
  running: 'healthy',
  suspended: 'unknown',
  resuming: 'neutral',
  suspending: 'neutral',
  reverting: 'neutral',
  deleting: 'neutral',
  crashed: 'unhealthy',
  unknown: 'unknown',
}

export function actorStateTone(state: SubstrateActorState): StatusTone {
  return STATE_TONE[state] ?? 'unknown'
}

/**
 * A state's fill on a bar or a legend dot. Suspended and Unknown share a grey
 * chip, whose word tells them apart; a bar has no words, so Suspended, a
 * settled state, takes the quiet resting fill, and Unknown keeps Radar's
 * unknown slate: an actor Radar can't place must never read as one at rest.
 */
export function actorStateFill(state: SubstrateActorState): string {
  return state === 'suspended' ? 'bg-theme-border-light' : toneFillClass(actorStateTone(state))
}

/**
 * The tone of an actor whose worker is in trouble: a lost sandbox is lost; an
 * unavailable worker puts it at risk, as the worker's own chip and row say; a
 * draining one is a warning.
 */
export function workerImpactTone(kind: SubstrateWorkerImpact['kind']): StatusTone {
  return kind === 'restarted' ? 'unhealthy' : kind === 'unavailable' ? 'alert' : 'degraded'
}

const TONE_SEVERITY: Record<StatusTone, BadgeSeverity> = {
  healthy: 'success',
  neutral: 'info',
  degraded: 'warning',
  alert: 'alert',
  unhealthy: 'error',
  unknown: 'neutral',
}

export function toneSeverity(tone: StatusTone): BadgeSeverity {
  return TONE_SEVERITY[tone]
}

export interface ActorStateReading {
  label: string
  severity: BadgeSeverity
  /** Why the chip reads as it does, when the state alone doesn't say. */
  title?: string
}

/**
 * An actor's state chip: Substrate's state, qualified when its worker is in
 * trouble ("Running · worker unavailable") or when a transition has held past
 * the stuck threshold ("Resuming · stuck"). Only a stuck transition is amber;
 * one in flight reads in the quiet in-flight tone.
 */
export function actorStateReading(
  state: SubstrateActorState,
  opts: { impact?: Pick<SubstrateWorkerImpact, 'kind' | 'reading'>; updateTime?: string; now?: number } = {},
): ActorStateReading {
  const label = ACTOR_STATE_LABEL[state] ?? state
  if (state === 'crashed') return { label, severity: 'error' }
  if (opts.impact) return { label: `${label} · ${IMPACT_LABEL[opts.impact.kind]}`, severity: toneSeverity(workerImpactTone(opts.impact.kind)), title: opts.impact.reading }
  if (stuckInTransition(state, opts.updateTime, opts.now)) {
    return { label: `${label} · stuck`, severity: 'warning', title: `${label} for longer than ${formatDuration(STUCK_AFTER_MS)}, past Radar’s stuck threshold.` }
  }
  return { label, severity: toneSeverity(actorStateTone(state)) }
}

export const IMPACT_LABEL: Record<SubstrateWorkerImpact['kind'], string> = {
  unavailable: 'worker unavailable',
  draining: 'worker draining',
  restarted: 'sandbox lost',
}

/** The Actors screen's segments: one per state an operator acts on, with the transitions together. */
export type ActorSegment = 'all' | 'crashed' | 'inProgress' | 'suspended' | 'running'

export const ACTOR_SEGMENTS: readonly { id: ActorSegment; label: string; states: readonly SubstrateActorState[] }[] = [
  { id: 'all', label: 'All', states: [] },
  { id: 'crashed', label: 'Crashed', states: ['crashed'] },
  { id: 'inProgress', label: 'In progress', states: IN_PROGRESS_STATES },
  { id: 'suspended', label: 'Suspended', states: ['suspended'] },
  { id: 'running', label: 'Running', states: ['running'] },
]

export function segmentCount(counts: SubstrateStateCounts | undefined, segment: ActorSegment): number | undefined {
  if (!counts) return undefined
  if (segment === 'all') return counts.total
  return ACTOR_SEGMENTS.find((s) => s.id === segment)!.states.reduce((n, s) => n + (counts.byState[s] ?? 0), 0)
}

/** The segment a state filter from a link (`?state=`) falls under. */
export function segmentOfState(state: string | null): ActorSegment {
  if (!state) return 'all'
  if (state === 'inProgress') return 'inProgress'
  const seg = ACTOR_SEGMENTS.find((s) => s.id !== 'all' && s.states.includes(state as SubstrateActorState))
  return seg?.id ?? 'all'
}

const FIDELITY_LABEL: Record<NonNullable<SubstrateSnapshot['fidelity']>, string> = {
  memory: 'memory',
  rootfs: 'root filesystem',
  volumes: 'volumes',
}

/** What a snapshot holds, in a word or two. */
export function fidelityLabel(fidelity: SubstrateSnapshot['fidelity']): string {
  return fidelity ? FIDELITY_LABEL[fidelity] : 'unspecified'
}

/** Which generation a resume starts from, and what it gives back: "resumes where it left off", "resumes from gen 6: …". */
export type ResumeCondition = 'compatibleRuntime' | 'runtimeMismatch'

interface ResumeReading {
  newestSnapshot?: SubstrateSnapshot
  resumeGeneration?: number
  resumesWith: SubstrateResumesWith
  resumeCondition?: ResumeCondition
}

export function resumeText(row: ResumeReading): string {
  if (row.resumeGeneration === undefined) return resumesWithText('cold')
  const older = row.newestSnapshot && row.resumeGeneration !== row.newestSnapshot.generation
  const what = row.resumeCondition === 'compatibleRuntime' ? 'resumes where it left off on a compatible runtime' : resumesWithText(row.resumesWith)
  return older ? `resumes from gen ${row.resumeGeneration}: ${what}` : what
}

const RESUME_SENTENCE: Record<SubstrateResumesWith, string> = {
  memory: 'Resumes where it left off: the snapshot holds its memory.',
  filesystem: 'Resumes by restarting the agent on its saved files: the snapshot holds its root filesystem, not its memory.',
  volumes: 'Resumes by restarting the agent with only its saved volumes.',
  cold: 'Boots fresh: there is no snapshot to resume from.',
  unknown: 'What a resume restores is unknown: Substrate names no fidelity for the snapshot.',
}

/**
 * What a resume restores, in a sentence. Memory holds only on a compatible
 * runtime; a known mismatch restarts from the saved files.
 */
export function resumeConditionSentence(resumesWith: SubstrateResumesWith, condition?: ResumeCondition): string {
  if (condition === 'compatibleRuntime') return 'Snapshot holds memory: resumes where it left off on a compatible runtime, otherwise restarts from its saved files.'
  if (condition === 'runtimeMismatch') return 'Restarts from its saved files: no worker of its class can restore its memory.'
  return RESUME_SENTENCE[resumesWith]
}

/** What the next resume does, as a sentence, naming the generation when it is not the newest. */
export function resumeSentence(row: ResumeReading): string {
  if (row.resumeGeneration === undefined) return RESUME_SENTENCE.cold
  const older = row.newestSnapshot && row.resumeGeneration !== row.newestSnapshot.generation
  const sentence = resumeConditionSentence(row.resumesWith, row.resumeCondition)
  return older ? `${sentence} It resumes from generation ${row.resumeGeneration}: the newest is not stored yet.` : sentence
}

/** Why a revert drops a generation newer than the one it keeps. */
export const DISCARD_WHY: Record<string, string> = {
  localOnly: 'only on its node',
  uploadPending: 'its upload may still finish; waiting for it before reverting keeps it',
  uploadAbandoned: 'Substrate will never record its upload',
  incomplete: 'recorded but never captured',
}

/**
 * What a state badge leaves to say: "for 36m", "upload pending for 36m", or
 * the crash message. The badge names the state, so the reason's own state
 * word is not repeated.
 */
export function stateExtra(state: SubstrateActorState, reason: string | undefined): string | undefined {
  if (!reason) return undefined
  const label = ACTOR_STATE_LABEL[state]
  if (label && reason.startsWith(`${label} `)) return reason.slice(label.length + 1)
  if (reason === label) return undefined
  return state === 'crashed' ? reason : reason[0].toLowerCase() + reason.slice(1)
}

/** What a resume from the newest snapshot gives back. */
export function resumesWithText(r: SubstrateResumesWith): string {
  switch (r) {
    case 'memory':
      return 'resumes where it left off'
    case 'filesystem':
      return 'restarts the agent on its saved files'
    case 'volumes':
      return 'restarts the agent with its saved volumes only'
    case 'cold':
      return 'boots fresh'
    default:
      return 'Substrate names no fidelity, so what a resume restores is unknown'
  }
}

/** Where a snapshot's files are kept, in a few words. */
export function durableText(s: SubstrateSnapshot): { text: string; tone: StatusTone; title: string } {
  switch (s.durable) {
    case 'completed':
      return { text: 'stored', tone: 'healthy', title: 'Uploaded to object storage: it survives the loss of the node it was taken on.' }
    case 'pending':
      return {
        text: 'upload pending',
        tone: 'degraded',
        title: s.locality
          ? `Still uploading from node ${s.locality}. Until it completes, the state exists only on that node.`
          : 'Still uploading. Until it completes, the state exists only on the node it was taken on.',
      }
    default:
      return {
        text: s.locality ? `only on ${s.locality}` : 'not stored',
        tone: 'degraded',
        title: s.locality
          ? `Substrate recorded no durable copy: the files exist only on node ${s.locality}.`
          : 'Substrate recorded no durable copy, and names no node holding the files.',
      }
  }
}

/**
 * The one plan for a template whose golden actor and actors were both killed
 * over its memory limit: a new template, which also builds a new golden
 * snapshot, then a revert and template update for each crashed actor. Its
 * commands are the crash group's, in that order. The move is what may drop
 * a snapshot's memory and files, so the step says so beside it, as the
 * server's group step does.
 */
export function memoryRebuildStep(crashed: number): string {
  return crashed === 1
    ? 'Recreate with more memory and identical volumes, mounts and snapshot location. Revert the actor, move it over, then resume. The move may keep only volumes.'
    : 'Recreate with more memory and identical volumes, mounts and snapshot location. Revert the actors, move them over, then resume. The move may keep only volumes.'
}

/** The recovery step for a kagent session's actor, which kagent recovers itself (pkg/substrate kagentActorStep). */
export const KAGENT_RECOVER_STEP = 'This actor looks like a kagent session. Recover it through kagent (its RevertSession API, or Recover on the chat where offered) or delete the chat there. Moved to another template with kubectl ate, it can’t be recovered.'

/** The step for a standalone kagent sandbox's actor, which has no chat to recover (pkg/substrate kagentSandboxStep). */
export const KAGENT_SANDBOX_STEP = 'This actor looks like a kagent sandbox. If so, delete the sandbox through kagent (its SandboxService) and create a new one; don’t move or revert it with kubectl ate.'

/**
 * kagent's step for an actor it runs: a sandbox's, else a session's, naming the Agent when the session
 * is attributed to one (pkg/substrate KagentStepForAgent).
 */
export function kagentRecoverStep(k?: { sandbox?: boolean } & Partial<KagentActor>): string {
  if (k?.sandbox || k?.kind === 'sandbox') return KAGENT_SANDBOX_STEP
  return k?.kind === 'agentSession' && k.agent
    ? KAGENT_RECOVER_STEP.replace('This actor looks like a kagent session', `This actor is a session of kagent Agent ${agentText(k.agent)}`)
    : KAGENT_RECOVER_STEP
}

/** What Radar can't see of a kagent session: its chat. */
export const KAGENT_OUTCOME = 'Conversation outcome: not visible to Radar. kagent keeps chats in its own database, and a suspended actor can follow a failed model call.'

export function agentText(a: KagentAgentRef): string {
  return `${a.namespace}/${a.name}`
}

/** The /actors `agent` parameter for an Agent. */
export function agentFilterValue(a: KagentAgentRef): string {
  return agentText(a)
}

/**
 * A kagent session id short enough for a row. kagent's ids are UUIDv7, whose
 * leading digits are a timestamp shared by sessions started together, so the
 * short form is the random tail.
 */
export function shortSessionId(id: string): string {
  const hex = id.replace(/-/g, '')
  return hex.length > 8 ? `…${hex.slice(-8)}` : id
}

function agentList(agents: KagentAgentRef[] | undefined): string {
  const names = (agents ?? []).map(agentText)
  return names.length <= 1 ? names.join('') : `${names.slice(0, -1).join(', ')} and ${names[names.length - 1]}`
}

/**
 * Why a kagent session is tied to no Agent, in a sentence; atespace is the actor's, which kagent makes
 * its Agent's namespace.
 */
export function kagentUnattributedText(k: KagentUnattributed, atespace: string, coverage?: SubstratePoolsCoverage): string {
  switch (k.reason) {
    case 'earlierRevision':
      return `Not tied to an Agent: its template is named for ${agentList(k.candidates) || 'an Agent'}, but for neither of its current revisions. It may be an earlier session of it, or of a deleted Agent with the same name.`
    case 'agentNotReadable':
      return `Not tied to an Agent: Radar didn’t read kagent Agents in namespace ${atespace} (${kagentUnreadWhy(coverage, atespace)}).`
    case 'noAgent':
      return `Not tied to an Agent: no kagent Agent in namespace ${atespace} has a revision with this template.`
    case 'ambiguous':
      return `Not tied to an Agent: ${agentList(k.candidates)} each make a template with this name.`
    case 'templateUnknown':
      return 'Not tied to an Agent: kagent did not name its template.'
    default:
      return 'Not tied to an Agent.'
  }
}

/** The failed golden snapshot step for a kagent Agent's template, which kagent owns and rebuilds (pkg/substrate KagentGoldenStep). */
export function kagentGoldenStep(agent: KagentAgentRef, memory: boolean): string {
  return memory
    ? `Raise config.runtimeDefaults.memory in kagent’s Helm values; Agent ${agentText(agent)} then gets a new revision and template. Don’t recreate this one.`
    : `Fix the cause on Agent ${agentText(agent)}: kagent owns this template and rebuilds it itself. The Agent’s Ready condition says when it retries.`
}

/** What a template is to kagent, in a few words; undefined for a template kagent doesn't own. */
export function kagentTemplateText(k?: KagentAttribution): string | undefined {
  if (k?.kind === 'agentSession') {
    const which = k.earlierRevision
      ? `an earlier revision${k.revision ? ` (${k.revision})` : ''}, before the one new sessions start on`
      : k.newSessions ? 'the revision new sessions start on' : k.desired ? 'its desired revision, not yet the one new sessions start on' : 'a current revision'
    return `kagent Agent ${agentText(k.agent)}’s template for ${which}`
  }
  return k?.kind === 'sandbox' ? 'A kagent sandbox’s template' : undefined
}

/**
 * An actor as a compact list shows it: a kagent session by its short id, with its Agent's name (or that
 * it is a sandbox) beside it; anything else by its name.
 */
export function compactActorLabel(a: { name: string; kagent?: KagentActor }): { name: string; agent?: string } {
  if (!a.kagent) return { name: a.name }
  const k = a.kagent
  const agent = k.kind === 'agentSession' ? `Agent ${k.agent.name}` : k.kind === 'sandbox' ? 'kagent sandbox' : undefined
  return { name: `session ${shortSessionId(k.sessionId)}`, agent }
}

/**
 * Why Radar couldn't read the kagent Agents in a namespace, from the Agents' coverage: a few words for
 * "Radar couldn't read kagent Agents in <ns> (…)".
 */
export function kagentUnreadWhy(cov: SubstratePoolsCoverage | undefined, namespace: string): string {
  if (!cov) return 'not read'
  if (cov.state === 'denied' || cov.deniedNamespaces?.includes(namespace)) return 'you can’t list them'
  if (cov.state === 'syncing') return 'still syncing'
  if (cov.state === 'uncached' || cov.uncachedNamespaces?.includes(namespace)) return 'Radar doesn’t collect them there'
  if (cov.state === 'error') return 'the read failed'
  return 'not read'
}

/** What a kagent-filtered list can't say where the Agents weren't read, in a sentence; undefined when they all were. */
export function kagentUnreadText(unread: string[] | undefined, cov: SubstratePoolsCoverage | undefined): string | undefined {
  if (!unread?.length) return undefined
  const where = unread.map((ns) => `${ns} (${kagentUnreadWhy(cov, ns)})`).join(', ')
  return `Radar couldn’t read kagent Agents in ${where}, so a session there could be any Agent’s: counts of an Agent’s sessions are lower bounds, and a session not tied to an Agent may belong to one.`
}

/** A short label for a table cell: the Agent, a sandbox, or why neither. */
export function kagentCellText(k: KagentAttribution): string {
  if (k.kind === 'agentSession') return agentText(k.agent)
  if (k.kind === 'sandbox') return 'kagent sandbox'
  switch (k.reason) {
    case 'earlierRevision':
      return 'earlier revision'
    case 'agentNotReadable':
      return 'Agent unknown'
    case 'ambiguous':
      return 'ambiguous'
    default:
      return 'no Agent'
  }
}

/** `kubectl ate revert actor`, which returns a crashed actor to suspended at its newest stored snapshot. */
export function revertCommand(ref: SubstrateRef): string {
  return `kubectl ate revert actor ${ref.name} -a ${ref.atespace}`
}

/** `kubectl ate get actor-template … -o yaml`: the template's full spec. */
export function templateYamlCommand(ref: SubstrateRef): string {
  return `kubectl ate get actor-template ${ref.name} -a ${ref.atespace} -o yaml`
}

export function refText(ref: SubstrateRef): string {
  return `${ref.atespace} / ${ref.name}`
}

const ATTENTION_TONE: Record<SubstrateAttention['severity'], Exclude<StatusTone, 'healthy'>> = {
  critical: 'unhealthy',
  alert: 'alert',
  warning: 'degraded',
  // Expected and still within its budget, such as a drain before its Pod's deadline.
  info: 'neutral',
}

/** A row's tone, by the house's four steps: critical red, alert orange, warning amber, info blue. */
export function attentionTone(a: Pick<SubstrateAttention, 'severity'>): Exclude<StatusTone, 'healthy'> {
  return ATTENTION_TONE[a.severity] ?? 'degraded'
}

/** The worst tone among rows, or undefined when there are none. */
export function worstAttentionTone(rows: Pick<SubstrateAttention, 'severity'>[]): Exclude<StatusTone, 'healthy'> | undefined {
  const order: SubstrateAttention['severity'][] = ['critical', 'alert', 'warning', 'info']
  const worst = order.find((s) => rows.some((r) => r.severity === s))
  return worst ? ATTENTION_TONE[worst] : undefined
}

export type AttentionArea = 'actors' | 'templates' | 'workers' | 'pools' | 'nodes'

const RULE_AREA: Record<SubstrateAttention['rule'], AttentionArea> = {
  crashedActors: 'actors',
  stuckTransition: 'actors',
  uploadOverdue: 'actors',
  goldenSnapshotFailed: 'templates',
  noMatchingPool: 'templates',
  missingTemplate: 'templates',
  workerUnavailable: 'workers',
  workerDraining: 'workers',
  workerRestarting: 'workers',
  poolShort: 'pools',
  poolFull: 'pools',
  poolNoRoom: 'pools',
  nodeUploadsOverdue: 'nodes',
}

/** Which screen a needs-attention row belongs to. */
export function attentionArea(a: Pick<SubstrateAttention, 'rule'>): AttentionArea {
  return RULE_AREA[a.rule] ?? 'actors'
}

/** The areas whose rules need Substrate's API, so a zero there is unknown while it is not read. */
export const API_AREAS: ReadonlySet<AttentionArea> = new Set(['actors', 'templates', 'workers'])

/** The atespace/name of a filter value for the /actors `template` parameter. */
export function templateFilterValue(ref: SubstrateRef): string {
  return `${ref.atespace}/${ref.name}`
}

/** A subject's words for a link: "Actor research / lit-review-0193", "the 14 actors". */
export function subjectLabel(s: SubstrateSubject, count?: number): string {
  switch (s.kind) {
    case 'Actors':
      return count !== undefined ? `Show the ${count === 1 ? 'actor' : `${count} actors`}` : 'Show the actors'
    case 'Actor':
    case 'ActorTemplate':
      return `${s.atespace ?? ''} / ${s.name ?? ''}`
    case 'WorkerPool':
    case 'Pod':
    case 'Worker':
    case 'Agent':
      return `${s.namespace ?? ''} / ${s.name ?? ''}`
    default:
      return s.name ?? ''
  }
}

export const SUBJECT_KIND_LABEL: Record<SubstrateSubject['kind'], string> = {
  Actor: 'Actor',
  ActorTemplate: 'Template',
  Worker: 'Worker',
  WorkerPool: 'Pool',
  Node: 'Node',
  Pod: 'Pod',
  Actors: 'Actors',
  Agent: 'Agent',
}

/** Coverage that is not a full read: counts over it are lower bounds, and its empty list proves nothing. */
export function coverageInPart(cov: SubstrateCoverage | undefined): boolean {
  return !cov || cov.state !== 'full'
}

/** A coverage that could not be read at all. */
export function coverageUnread(cov: SubstrateCoverage | undefined): boolean {
  return !cov || cov.state === 'denied' || cov.state === 'failed'
}

/** Why a kind was not read in full, in a clause: "Substrate denied atespaces a, b". */
export function coverageReason(cov: SubstrateCoverage | undefined, noun: string): string {
  if (!cov) return `${noun} were not read`
  if (cov.state === 'partial') {
    if (cov.code === 'incomplete' && cov.message) return cov.message
    if (cov.code === 'capExceeded' && cov.cap === undefined && cov.count === undefined && cov.message) return cov.message
    if (cov.code === 'capExceeded') return `Radar read the first ${cov.cap ?? cov.count ?? 'few'} ${noun} and stopped there`
    if (cov.code === 'scoped') return `Substrate would not list atespaces, so Radar read only ${cov.readAtespaces?.length ? cov.readAtespaces.join(', ') : 'the atespaces set in the connection'}; others are unknown`
    if (cov.unreadAtespaces?.length) return `Radar ran out of time before reading ${cov.unreadAtespaces.length === 1 ? 'atespace' : 'atespaces'} ${cov.unreadAtespaces.join(', ')}`
    if (cov.deniedAtespaces?.length) return `Substrate denied ${cov.deniedAtespaces.length === 1 ? 'atespace' : 'atespaces'} ${cov.deniedAtespaces.join(', ')}`
    return `some ${noun} could not be read`
  }
  if (cov.state === 'denied') return `Substrate denied permission to list ${noun}${cov.message ? `: ${cov.message}` : ''}`
  if (cov.state === 'failed') return `${noun} could not be read${cov.message ? `: ${cov.message}` : ''}`
  return ''
}

/** What each API tier state means for the reader, and what to do about it. */
export interface TierReading {
  title: string
  detail: string
  nextStep?: string
  /** A command that checks or does the next step, shown as a copyable chip. */
  command?: string
  tone: StatusTone
}

const CODE_READING: Partial<Record<SubstrateCode, Omit<TierReading, 'detail'> & { detail?: string }>> = {
  notConfigured: { title: 'Not connected', tone: 'unknown', nextStep: 'Choose who Radar reads Substrate as, in Settings → Agent Substrate.' },
  targetChanged: {
    title: 'Saved for another cluster',
    tone: 'unknown',
    detail: 'The connection was saved while this context pointed at another cluster, so Radar does not use it here.',
    nextStep: 'Review it in Settings → Agent Substrate.',
  },
  sharedRadar: {
    title: 'Needs sign-in',
    tone: 'unknown',
    detail: 'This Radar is shared without sign-in, so it can’t tell who is asking and doesn’t read Substrate’s API.',
    nextStep: 'Turn on sign-in for this Radar; then each person sees what their own Kubernetes access allows.',
  },
  apiDisabled: {
    title: 'Turned off for this Radar',
    tone: 'unknown',
    detail: 'The operator turned off reading Substrate’s API here.',
    nextStep: 'Ask your operator to set substrate.api.enabled in Radar’s Helm values.',
  },
  mintDenied: {
    title: 'Couldn’t create the shared identity’s token',
    tone: 'unhealthy',
    detail: 'Radar needs Kubernetes credentials that can create a token for ate-system/ate-client.',
    nextStep: 'Check your Kubernetes credentials. If Kubernetes denied the token request, ask a cluster admin for create on serviceaccounts/token for ate-client in ate-system.',
    command: 'kubectl auth can-i create serviceaccounts/ate-client --subresource=token -n ate-system',
  },
  userTokenRequired: { title: 'Sign-in token required', tone: 'unhealthy' },
  notInstalled: { title: 'API server not found', tone: 'unknown', nextStep: 'Check that Substrate’s API server runs as Service ate-system/api, or set its endpoint in Settings → Agent Substrate, under Advanced.' },
  tls: { title: 'TLS check failed', tone: 'unhealthy', nextStep: 'Check the CA file and server name in Settings → Agent Substrate, under Advanced, or that the cluster’s trust bundle for Substrate exists.' },
  unreachable: { title: 'API server unreachable', tone: 'unhealthy', nextStep: 'Check that the API server’s Pods are running, then retry; with a custom endpoint, check it is reachable from this machine.' },
  unauthenticated: { title: 'Substrate rejected the identity', tone: 'unhealthy', nextStep: 'Check that the token is current, or choose another identity.' },
  denied: { title: 'Substrate denied the read', tone: 'unhealthy', nextStep: 'Ask a Substrate owner to grant this identity the viewer role, or choose another identity.' },
  settingsFile: { title: 'Radar couldn’t read its saved connection', tone: 'unhealthy', nextStep: 'Check that ~/.radar/substrate.json is readable, then choose the identity again.' },
  invalidSettings: { title: 'The connection settings are invalid', tone: 'unhealthy', nextStep: 'Check the token file and CA file paths, then save again.' },
  contextChanged: { title: 'The connection changed during the read', tone: 'unknown', nextStep: 'Retry: Radar reads again through the new connection.' },
  failed: { title: 'Reading Substrate failed', tone: 'unhealthy', nextStep: 'Retry; if it keeps failing, read the API server’s log.' },
}

/**
 * The same codes for a signed-in person on an in-cluster Radar or Radar Hub,
 * who reads as ate-client with nothing to configure: no Advanced fields, no
 * other identity to choose, no "this machine". Steps name what they can ask
 * for instead.
 */
const NO_FORM_READING: Partial<Record<SubstrateCode, Omit<TierReading, 'detail'> & { detail?: string; withReason?: boolean }>> = {
  notInstalled: {
    title: 'Substrate isn’t installed here',
    tone: 'unknown',
    detail: 'Substrate’s shared client identity (ate-system/ate-client) doesn’t exist here.',
    nextStep: 'Check that Substrate is installed in ate-system.',
    command: 'kubectl -n ate-system get sa ate-client',
  },
  tls: {
    title: 'Radar couldn’t verify Substrate’s API server',
    tone: 'unhealthy',
    detail: 'Radar couldn’t verify {endpoint} from inside the cluster.',
    withReason: true,
    nextStep: 'Ask your operator to check the certificate Radar trusts for it: the cluster’s trust bundle for Substrate, or the substrate.api.caConfigMap and serverName Helm values.',
  },
  unreachable: {
    title: 'Radar couldn’t reach Substrate’s API server',
    tone: 'unhealthy',
    detail: 'Radar couldn’t reach {endpoint} from inside the cluster.',
    withReason: true,
    nextStep: 'Check that Substrate’s API server Pods are running.',
    command: 'kubectl -n ate-system get pods',
  },
  unauthenticated: {
    title: 'Substrate didn’t accept the shared identity’s token',
    tone: 'unhealthy',
    detail: 'Substrate didn’t accept the token Radar created for ate-system/ate-client: it checks who issued a token and for which audience, before any role.',
    withReason: true,
    nextStep: 'Ask a Substrate operator to check that its API server trusts this cluster’s ServiceAccount tokens for the audience api.ate-system.svc. A role grant won’t fix this.',
  },
  denied: {
    title: 'Substrate refused the shared identity',
    tone: 'unhealthy',
    detail: 'Substrate denied ate-system/ate-client the read: it isn’t granted in this install.',
    withReason: true,
    nextStep: 'Ask a Substrate operator to grant it the viewer role; until then, this Radar can’t read Substrate as it stands.',
  },
}

/**
 * The steps that send the reader to Settings → Agent Substrate, as they read
 * inside it: the form is on the same page. notConfigured's detail already says
 * what to do there.
 */
const IN_SETTINGS_STEP: Partial<Record<SubstrateCode, string | undefined>> = {
  notConfigured: undefined,
  targetChanged: 'Review it below, then save it for this cluster.',
  notInstalled: 'Check that Substrate’s API server runs as Service ate-system/api, or set its endpoint under Advanced.',
  tls: 'Check the CA file and server name under Advanced, or that the cluster’s trust bundle for Substrate exists.',
}

export function tierReading(tier: SubstrateAPITier, { inSettings = false }: { inSettings?: boolean } = {}): TierReading {
  if (tier.state === 'connected') return { title: 'Connected', detail: '', tone: 'healthy' }
  if (tier.state === 'connecting') return { title: 'Connecting', detail: 'The connection is saved; Radar is reading Substrate’s API for the first time.', tone: 'unknown' }
  const noForm = tier.code ? tier.identity?.mode === 'sharedAsCaller' && NO_FORM_READING[tier.code] : undefined
  if (noForm) {
    // The plain state is Radar's; the server's own words follow as its reason.
    const { withReason, ...reading } = noForm
    const own = noForm.detail?.replace('{endpoint}', tier.endpoint ?? 'Substrate’s API server')
    return { ...reading, detail: withReason && tier.reason ? `${own} ${tier.reason}` : own ?? tier.reason ?? '' }
  }
  const code = tier.code ?? (tier.state === 'notConfigured' ? 'notConfigured' : undefined)
  const known = code ? CODE_READING[code] : undefined
  const detail = tier.reason ?? known?.detail ?? 'Radar has not read Substrate’s API.'
  if (known) {
    const nextStep = inSettings && code && code in IN_SETTINGS_STEP ? IN_SETTINGS_STEP[code] : known.nextStep
    return { ...known, nextStep, detail: known.detail && !tier.reason ? known.detail : detail }
  }
  if (tier.state === 'notConfigured') return { title: 'Not connected', tone: 'unknown', detail, nextStep: inSettings ? undefined : CODE_READING.notConfigured!.nextStep }
  return { title: 'Not read', tone: 'unknown', detail }
}

/** The shared identity in words: who Substrate sees, and that it is not the user. */
export function sharedIdentityText(principal: string): string {
  return `${principal}, the identity kubectl ate uses when no --token-file is given. It is not you: Substrate shows Radar what that identity may see.`
}

/** Countable bar segments: one per actor while it is small enough to count, then proportional. */
export const COUNTABLE_LIMIT = 80

export interface BarSegment {
  state: SubstrateActorState
  count: number
  /** Share of the bar, 0–1. */
  share: number
}

export function stateBarSegments(counts: SubstrateStateCounts): { segments: BarSegment[]; countable: boolean } {
  const segments = ACTOR_STATE_ORDER.map((state) => ({ state, count: counts.byState[state] ?? 0 }))
    .filter((s) => s.count > 0)
    .map((s) => ({ ...s, share: counts.total > 0 ? s.count / counts.total : 0 }))
  return { segments, countable: counts.total > 0 && counts.total <= COUNTABLE_LIMIT }
}

/** "2,104"; undefined (not read) never renders as 0. */
export function countText(n: number | undefined, unknown = 'unknown'): string {
  return n === undefined ? unknown : n.toLocaleString('en-US')
}

/** Bytes as Kubernetes writes them: 2Gi, 512Mi. */
export function bytesText(bytes: number): string {
  const units = ['', 'Ki', 'Mi', 'Gi', 'Ti']
  let v = bytes
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  const rounded = Number.isInteger(v) ? String(v) : v.toFixed(1).replace(/\.0$/, '')
  return `${rounded}${units[i]}`
}

/** Millicores as Kubernetes writes them: 2, 500m. */
export function cpuText(milli: number): string {
  return milli % 1000 === 0 ? String(milli / 1000) : `${milli}m`
}

export interface GoldenReading {
  label: string
  severity: BadgeSeverity
  /** What the state means, in a sentence. */
  meaning: string
}

/**
 * A template's golden snapshot as the reader should take it. A build no pool
 * can run never finishes (Substrate retries it), so it reads as blocked.
 */
export function goldenReading(t: Pick<SubstrateTemplateRow, 'golden' | 'matchingPools' | 'matchingPoolsComplete' | 'kagent'>): GoldenReading {
  switch (t.golden.state) {
    case 'ready':
      return { label: 'Ready', severity: 'success', meaning: 'New actors start from the golden snapshot.' }
    case 'failed':
      if (t.kagent?.kind === 'agentSession') {
        return { label: 'Failed', severity: 'warning', meaning: `New actors without a seed tag start from a cold boot. ${kagentGoldenStep(t.kagent.agent, t.golden.cause === 'memoryLimit')}` }
      }
      // New actors boot cold; nothing is lost: the warning of its Needs attention row.
      return { label: 'Failed', severity: 'warning', meaning: 'The build failed and Substrate does not retry it: new actors not seeded from a tag start from a cold boot, not a prepared snapshot. Templates can’t be edited: recreate it to build again.' }
    case 'disabled':
      return { label: 'Disabled', severity: 'neutral', meaning: 'The template turns golden snapshots off: every new actor boots cold.' }
  }
  // At risk, not lost: the alert of its Needs attention row.
  if (t.golden.blocked === 'noMatchingPool') {
    return { label: 'Can’t build: no pool can run it', severity: 'alert', meaning: 'The build runs as an actor on a worker, and no pool’s labels match the template’s worker selector, so it retries without end. New actors can’t run either.' }
  }
  return { label: 'Building', severity: 'warning', meaning: 'Substrate is warming the template up; new actors boot cold until it is ready.' }
}

export interface PoolReading {
  label: string
  severity: BadgeSeverity
  meaning: string
  controllerFinding?: boolean
  /** Kubernetes' own phase for the WorkerPool ("Scaling"), shown beside as its cause or context. */
  kubernetes?: string
}

/**
 * One reading of a pool, the same in its list and on its page: Substrate's
 * capacity verdict with the count behind it, and Kubernetes' phase as context.
 */
export function poolReading(p: Pick<SubstratePoolRow, 'capacity' | 'lacking' | 'placement' | 'kubernetes'>, finding?: SubstrateAttention): PoolReading {
  const reading = poolCapacityReading(p)
  const k = p.kubernetes
  if (k?.health === 'unhealthy' || (k?.health === 'degraded' && k.healthDetail && finding?.severity !== 'critical' && finding?.severity !== 'alert')) {
    const label = k.healthReason === 'SandboxConfigNotFound' ? 'Sandbox configuration missing'
      : k.healthReason === 'Provisioning stalled' ? 'Provisioning stalled' : 'Sandbox configuration unresolved'
    return { ...reading, label, severity: k.health === 'unhealthy' ? 'error' : 'warning', controllerFinding: true }
  }
  if (finding) return { ...reading, severity: toneSeverity(attentionTone(finding)) }
  return reading
}

function poolCapacityReading(p: Pick<SubstratePoolRow, 'capacity' | 'lacking' | 'placement' | 'kubernetes'>): PoolReading {
  const kubernetes = p.kubernetes?.healthReason || undefined
  const desired = p.kubernetes?.desired
  switch (p.capacity) {
    case 'short': {
      const observed = p.placement?.complete ? p.placement.workers.active : undefined
      const have = observed ?? p.kubernetes?.pods?.ready ?? p.kubernetes?.reportedReady
      const count = have === undefined ? '' : ` · ${have} of ${desired ?? '?'} ${observed === undefined ? 'Pods ready' : 'active'}`
      return {
        label: `Short of workers${count}`,
        severity: 'warning',
        meaning: 'Fewer workers take actors than the pool wants. New and resuming actors may wait or fail to start.',
        kubernetes,
      }
    }
    // Slots are utilization, not health: only a pool that can place nothing new blocks work, and only that gets emphasis.
    case 'full':
      return { label: 'No free actor slots', severity: 'warning', meaning: 'No active worker has a free actor slot, so Substrate places no more actors in this pool. New actors whose selectors match only this pool cannot start.', kubernetes }
    // As blocking as a full pool: the warning of its Needs attention row (poolNoRoom).
    case 'noRoom': {
      const what = lackingText(p.lacking)
      return {
        label: `No ${what} left for an actor`,
        severity: 'warning',
        meaning: `Active workers have free actor slots, but none has the ${what} left for an actor of any template that can run on this pool, so new and resuming actors wait for a worker.`,
        kubernetes,
      }
    }
    case 'free':
      return { label: 'Free actor slots', severity: p.placement?.complete && p.kubernetes?.health === 'healthy' ? 'success' : 'neutral', meaning: 'At least one active worker has a free actor slot. Whether an actor fits depends on its size and its snapshot’s restore constraints.', kubernetes }
    case undefined:
      return { label: 'Unknown', severity: 'neutral', meaning: 'Neither Kubernetes nor Substrate was read well enough to say.', kubernetes }
  }
}

/** What a pool's free slots lack, in words: "CPU", "memory", "CPU or memory". */
export function lackingText(lacking: SubstrateLacking | undefined): string {
  switch (lacking) {
    case 'cpu':
      return 'CPU'
    case 'memory':
      return 'memory'
  }
  return 'CPU or memory'
}

/**
 * Why a pool's Substrate read failed, in words. Only notFound proves the pool
 * is gone; incomplete means Radar read too little to tell either way.
 */
export function poolReadFailure(error: unknown, namespace: string): string {
  const code = substrateErrorCode(error)
  const message = error instanceof Error ? error.message : undefined
  if (code === 'notFound') return 'There is no WorkerPool by this name, and Substrate has no workers for one.'
  if (code === 'incomplete') return `Radar can’t tell whether this pool exists: it read too little of the WorkerPools or of Substrate’s workers${message ? ` (${message})` : ''}.`
  if (code === 'denied' && isForbiddenError(error)) return `Reading this WorkerPool requires get on workerpools.ate.dev in namespace ${namespace}.`
  if (code === 'mintDenied' || code === 'userTokenRequired' || code === 'denied') {
    const { detail, nextStep } = tierReading({ state: 'failed', code, reason: message })
    return [detail, nextStep].filter(Boolean).join(' ')
  }
  return `Radar couldn’t read the pool from Substrate’s API${message ? `: ${message.replace(/\.+$/, '')}` : ''}.`
}

/** A worker's memory-limit kill of the actor's sandbox, in words: "the worker killed its sandbox over its memory limit of 2Gi (it used 2Gi)". */
export function memoryKillText(kill: { limitBytes: number; usageBytes?: number }): string {
  return `the worker killed its sandbox over its memory limit of ${bytesText(kill.limitBytes)}${kill.usageBytes ? ` (it used ${bytesText(kill.usageBytes)})` : ''}`
}

/**
 * The timing that ties a kill to the crash, the evidence the server's
 * `current` rests on: "2m before this crash". Undefined unless the kill is
 * tied to the present crash and both times are known.
 */
export function killTie(kill: { time?: string; current: boolean }, crashTime: string | undefined): string | undefined {
  return kill.current ? killTiming(kill, crashTime) : undefined
}

export function killTiming(kill: { time?: string }, crashTime: string | undefined): string | undefined {
  if (!kill.time || !crashTime) return undefined
  const gap = Date.parse(crashTime) - Date.parse(kill.time)
  if (!Number.isFinite(gap) || gap < 0) return undefined
  return `${formatDuration(gap)} before this crash`
}

/** A kill line's label in the log, qualified by whether Radar can tie it to the crash. */
export function killLineLabel(kill: { time?: string; current: boolean }, crashTime: string | undefined): string {
  if (!kill.current) return 'memory-limit kill attempt'
  const tie = killTie(kill, crashTime)
  return tie ? `memory-limit kill · ${tie}` : 'memory-limit kill'
}

/** Local date and time to the second, for a tooltip beside a relative time. */
export function localTime(iso: string): string {
  return new Date(iso).toLocaleString(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit' })
}

/** "12m ago", or "in 12m" for a time ahead; a timestamp Radar can't parse is returned as is. */
export function relativeTime(iso: string, now = Date.now()): string {
  const t = Date.parse(iso)
  if (!Number.isFinite(t)) return iso
  const s = Math.round((t - now) / 1000)
  if (s > 60) return `in ${formatDuration(s * 1000)}`
  if (s > -5) return 'just now'
  return `${formatDuration(-s * 1000)} ago`
}

/** A container line newer than this says the actor is still running. */
export const RECENT_OUTPUT_MS = 5 * 60_000

/**
 * Whether the actor's own output says it is still running, for an actor on a
 * worker Substrate no longer trusts: the newest container line read. Undefined
 * when the log was not read.
 */
export function servingEvidence(lines: { kind: string; time?: string }[] | undefined, now = Date.now()): { recent: boolean; at?: string } | undefined {
  if (!lines) return undefined
  let newest: number | undefined
  let at: string | undefined
  for (const l of lines) {
    if (l.kind !== 'container' || !l.time) continue
    const t = Date.parse(l.time)
    if (Number.isFinite(t) && (newest === undefined || t > newest)) {
      newest = t
      at = l.time
    }
  }
  return { recent: newest !== undefined && now - newest < RECENT_OUTPUT_MS, at }
}

/**
 * A reading's first sentence, shown in full, and the rest, which waits for
 * Details: a row never shows a sentence cut off.
 */
export function splitReading(reading: string): [string, string | undefined] {
  const m = /^(.+?[.!?])\s+(?=[A-Z0-9])/.exec(reading)
  if (!m) return [reading, undefined]
  const rest = reading.slice(m[0].length).trim()
  return [m[1], rest || undefined]
}

/**
 * Codes that end a detail read for good: the object is gone, access was taken
 * away, or the connection no longer stands. A page shows the failure, not the
 * last answer it kept; any other refresh failure keeps that answer, marked stale.
 */
const DEFINITIVE_CODES = new Set<SubstrateCode>(['notFound', 'denied', 'mintDenied', 'userTokenRequired', 'unauthenticated', 'notConfigured', 'sharedRadar', 'apiDisabled', 'targetChanged'])

export function definitiveFailure(code: SubstrateCode | undefined): boolean {
  return !!code && DEFINITIVE_CODES.has(code)
}

function sentences(text: string): string[] {
  return text.split(/(?<=[.!?])\s+(?=[A-Z0-9])/).map((x) => x.trim()).filter(Boolean)
}

const norm = (x: string) => x.toLowerCase().replace(/[.!?:;,]+$/g, '').replace(/\s+/g, ' ').trim()

const STOP = new Set(['a', 'an', 'the', 'on', 'of', 'to', 'it', 'its', 'is', 'and', 'or', 'in', 'for', 'only', 'also', 'so'])
const words = (x: string) => norm(x).split(/[^a-z0-9’']+/).filter((w) => w && !STOP.has(w))

/**
 * A reading without the sentences its next step already says, so a banner
 * states each fact once: where the action is. A sentence counts as said when
 * nearly all of its words are in the step, however the step words it.
 */
export function withoutRepeats(reading: string | undefined, nextStep: string | undefined): string | undefined {
  if (!reading || !nextStep) return reading
  const step = new Set(words(nextStep))
  const said = (x: string) => {
    const w = words(x)
    return w.length >= 3 && w.filter((t) => step.has(t)).length / w.length >= 0.85
  }
  const kept = sentences(reading).filter((x) => !said(x))
  return kept.length ? kept.join(' ') : undefined
}

/** The tone of an actor's cell in the placement grid: its badge's, worker impact first. */
export function placementTone(state: SubstrateActorState, impact: SubstrateWorkerImpact['kind'] | undefined): StatusTone {
  return impact && state !== 'crashed' ? workerImpactTone(impact) : actorStateTone(state)
}

const WORKER_STATE_LABEL: Record<SubstrateWorkerRow['state'], { label: string; severity: BadgeSeverity }> = {
  active: { label: 'Active', severity: 'success' },
  draining: { label: 'Draining', severity: 'info' },
  // At risk, nothing lost yet: the tone of its Needs attention row.
  unavailable: { label: 'Unavailable', severity: 'alert' },
  unknown: { label: 'Unknown', severity: 'neutral' },
}

/**
 * A worker's chip. A registration ahead of what Substrate reconciled is part
 * of it, and lost sandboxes turn it red: a green "Active" over lost actors
 * would say the opposite of the actors' own rows. The chip stays one line; the
 * screens say how many were lost beside it (workerState.lost).
 */
export function workerStateReading(w: Pick<SubstrateWorkerRow, 'state' | 'workerState' | 'attentionSeverity'>): { label: string; severity: BadgeSeverity; title: string } {
  const base = WORKER_STATE_LABEL[w.state]
  const ws = w.workerState
  const title = ws?.reading ?? 'Substrate’s state for the worker. Only active workers take new actors.'
  const label = ws?.kind === 'reconciling' ? `${base.label} · reconciling` : base.label
  const finding = w.attentionSeverity
  const severity = finding === 'info' ? 'info' : finding ? toneSeverity(attentionTone({ severity: finding }))
    : ws?.kind === 'reconciling' ? ws.lost ? 'error' : w.state === 'unavailable' ? 'alert' : 'warning'
    : base.severity
  return { label, severity, title }
}

/** What Kubernetes says about a worker's Pod, in one phrase; terminating comes first, since a Ready Pod being deleted is not counted ready. */
export function workerPodText(w: Pick<SubstrateWorkerRow, 'podReady' | 'podTerminating'>): string | undefined {
  if (w.podTerminating) return 'Pod terminating'
  if (w.podReady === undefined) return undefined
  return w.podReady ? 'Pod ready' : 'Pod not ready'
}

/** A Substrate reason code Kubernetes-style messages lead with ("GoldenActorCrashed: …"): the words after it say the same, plainly. */
export function withoutReasonCode(message: string): string {
  return message.replace(/^[A-Z][A-Za-z]+:\s+/, '')
}

/** Ready worker Pods: Radar's own count when it holds the Pods, else the WorkerPool's status. */
export function poolReadyPods(k: Pick<SubstrateK8sPool, 'reportedReady' | 'pods'>): number | undefined {
  return k.pods?.ready ?? k.reportedReady
}

// Radar's stuck rule (pkg/substrate StuckAfter): a transition held longer than this is stuck.
export const STUCK_AFTER_MS = 5 * 60_000

/** A resume, suspend, revert or delete that has held past Substrate's stuck threshold. */
export function stuckInTransition(state: SubstrateActorState, updateTime: string | undefined, now = Date.now()): boolean {
  if (!IN_PROGRESS_STATES.includes(state) || !updateTime) return false
  const t = Date.parse(updateTime)
  return Number.isFinite(t) && now - t > STUCK_AFTER_MS
}
