import { CURRENT_ROUND, type PollAnswers, type PollCondition, type PollQuestion, type PollRound } from './pollDefinition'

function met(c: PollCondition, answers: PollAnswers): boolean {
  const chosen = answers[c.question]?.choices ?? []
  return chosen.some((id) => c.anyOf.includes(id))
}

/**
 * The questions this person will see, in order. Recomputed after each answer.
 * Options that can't apply to this person are left out.
 * Conditions read only answers to questions still on the path: an answer left
 * behind by going Back and changing an earlier one must not show a question.
 */
export function visibleQuestions(answers: PollAnswers, round: PollRound = CURRENT_ROUND): PollQuestion[] {
  const onPath: PollAnswers = {}
  const out: PollQuestion[] = []
  for (const q of round.questions) {
    if (q.showIf && !met(q.showIf, onPath)) continue
    const options = q.options.filter((o) => !o.hideIf || !met(o.hideIf, onPath))
    out.push(options.length === q.options.length ? q : { ...q, options })
    if (answers[q.id]) onPath[q.id] = answers[q.id]
  }
  return out
}

/**
 * Drops answers to questions that are no longer asked. Going Back and
 * changing the Radar Cloud answer must not send blockers for the branch the
 * person left.
 */
export function pruneAnswers(answers: PollAnswers, round: PollRound = CURRENT_ROUND): PollAnswers {
  const out: PollAnswers = {}
  for (const q of visibleQuestions(answers, round)) {
    const a = answers[q.id]
    if (!a) continue
    const allowed = new Set(q.options.map((o) => o.id))
    const choices = (a.choices ?? []).filter((id) => allowed.has(id))
    const keepText = q.kind === 'text' || (q.textOption !== undefined && choices.includes(q.textOption))
    const text = keepText ? a.text?.trim() ?? '' : ''
    if (choices.length || text) out[q.id] = { ...(choices.length ? { choices } : {}), ...(text ? { text } : {}) }
  }
  return out
}

/**
 * Applies a click on an option, enforcing the question's own rules: one
 * choice for single, and an exclusive option such as "None of these".
 */
export function toggleChoice(q: PollQuestion, current: string[] | undefined, id: string): string[] {
  const chosen = current ?? []
  if (q.kind === 'single') return chosen[0] === id ? [] : [id]
  if (chosen.includes(id)) return chosen.filter((c) => c !== id)
  if (q.exclusive && id === q.exclusive) return [id]
  const without = q.exclusive ? chosen.filter((c) => c !== q.exclusive) : chosen
  return [...without, id]
}

export interface PollScreen {
  id: string
  title?: string
  questions: PollQuestion[]
}

/** The visible questions grouped into screens: consecutive questions sharing a screen id are asked together. */
export function pollScreens(answers: PollAnswers, round: PollRound = CURRENT_ROUND): PollScreen[] {
  const out: PollScreen[] = []
  for (const q of visibleQuestions(answers, round)) {
    const last = out[out.length - 1]
    if (q.screen && last?.id === q.screen) last.questions.push(q)
    else out.push({ id: q.screen ?? q.id, title: q.screenTitle, questions: [q] })
  }
  return out
}

/** The step after the last screen, the offer of a call. */
export const REACHED_CALL = 'call'

/**
 * Whichever of two opened screens comes later in the poll. Compared by the
 * round's own order, not by position on this person's path: an answer changed
 * after going Back adds or removes screens and shifts every position after it.
 * A screen the person opened still counts once a later answer drops it.
 */
export function furthestScreen(reached: string | null, opened: string, round: PollRound = CURRENT_ROUND): string {
  if (reached === null) return opened
  const order = [...round.questions.map((q) => q.screen ?? q.id), REACHED_CALL]
  return order.indexOf(opened) > order.indexOf(reached) ? opened : reached
}

/**
 * The options in this person's order. A shuffled question keeps one order for
 * the whole poll (the seed is fixed when it opens). Its free-text option and
 * its exclusive one, such as "None of these", always come last.
 */
export function orderedOptions(q: PollQuestion, seed: number) {
  const options = q.options
  if (!q.shuffle) return options
  const pinned = [q.textOption, q.exclusive]
  const last = options.filter((o) => pinned.includes(o.id))
  const rest = options.filter((o) => !pinned.includes(o.id))
  let state = (seed ^ hash(q.id)) >>> 0 || 1
  const rand = () => {
    state ^= state << 13
    state ^= state >>> 17
    state ^= state << 5
    return (state >>> 0) / 0x100000000
  }
  for (let i = rest.length - 1; i > 0; i--) {
    const j = Math.floor(rand() * (i + 1))
    ;[rest[i], rest[j]] = [rest[j], rest[i]]
  }
  return [...rest, ...last]
}

function hash(text: string): number {
  let h = 2166136261
  for (let i = 0; i < text.length; i++) h = Math.imul(h ^ text.charCodeAt(i), 16777619)
  return h >>> 0
}

export type ClosingLine =
  | { kind: 'enough' }
  | { kind: 'self_host'; interested: boolean }
  | { kind: 'free_tier' }
  | { kind: 'short'; lead: 'first_heard' | 'heard' | 'looked' | null }
  | null

/**
 * The one line under the thank-you, chosen only from the Radar Cloud answers
 * (first match wins). Lines that mention Radar Cloud need its hints to be on
 * here; "Good to hear" does not mention it and always shows. A hosting
 * objection is answered even when open-source Radar is enough: that Radar Cloud
 * can run in their own network may be news to them. Someone who said yes or
 * maybe to exactly that is `interested` and gets the way to set it up; someone
 * who said no gets no offer.
 */
export function closingLine(answers: PollAnswers, cloudHints: boolean): ClosingLine {
  const status = answers.cloud?.choices?.[0]
  const blockers = answers.cloud_blocker?.choices ?? []
  const wontHost = blockers.includes('cant_connect') || blockers.includes('not_comfortable')
  const selfHosted = answers.self_hosted?.choices?.[0]
  if (status === 'use') return { kind: 'enough' }
  if (cloudHints && wontHost && selfHosted !== 'no') {
    return { kind: 'self_host', interested: selfHosted === 'yes' || selfHosted === 'maybe' }
  }
  if (blockers.includes('oss_enough')) return { kind: 'enough' }
  if (!cloudHints || wontHost) return null
  if (blockers.includes('price')) return { kind: 'free_tier' }
  if (status === 'first_heard' || status === 'heard') return { kind: 'short', lead: status }
  if (status === 'looked' || status === 'tried') return { kind: 'short', lead: 'looked' }
  return { kind: 'short', lead: null }
}

const EMAIL = /^[^\s@]+@[^\s@]+\.[^\s@]+$/

export function looksLikeEmail(value: string): boolean {
  return EMAIL.test(value.trim())
}

export function newSubmissionId(): string {
  const bytes = new Uint8Array(16)
  crypto.getRandomValues(bytes)
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('').replace(/^(.{8})(.{4})(.{4})(.{4})/, '$1-$2-$3-$4-')
}
