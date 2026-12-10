// What a node's controller is doing right now, read from the node data the
// server sets beside its status (pkg/topology/activity.go): rollout, awaiting
// and inFlight. Shared by the GitOps tree and topology so both say the same
// thing. A Radar that predates these keys sends none, and nothing shows.
//
//   working   a controller is at it: a GitOps pass running or just requested,
//             or a workload rollout moving. Spins.
//   unanswered  a reconcile request the controller hasn't picked up past
//             REQUEST_GRACE_MS: a running controller answers within seconds,
//             so this points at one that isn't running. Still, amber.
//   awaiting  nothing happens until it's approved: an Argo Rollout on a pause
//             only a promote lifts, a Flagger Canary at its confirmation
//             webhook (which may be a person or automation). Still.
//   holding   a rollout under way that isn't moving and isn't waiting for a
//             promote: a timed pause, a paused Deployment, OnDelete waiting
//             for Pods to be deleted. Still.
//   blocked   a rollout that can't proceed: its new revision cannot start, or
//             its controller stalled or aborted it. Shown even when the
//             workload's old Pods keep it healthy. Still.
export type NodeActivity =
  | { kind: 'working'; label?: string; since?: string; timeout?: string; note?: string; requested?: boolean }
  | { kind: 'awaiting'; label: string; note?: string; gate?: string }
  | { kind: 'holding'; label: string; phase: string; note?: string }
  | { kind: 'blocked'; label: string; note?: string }
  | { kind: 'unanswered'; label: string; requestedAt?: string; note: string }

// REQUEST_GRACE_MS is how long a reconcile request spins before it reads as
// not picked up.
const REQUEST_GRACE_MS = 2 * 60_000

type Data = Record<string, unknown> | undefined

function record(value: unknown): Record<string, unknown> | undefined {
  return value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : undefined
}

function text(value: unknown): string | undefined {
  return typeof value === 'string' && value !== '' ? value : undefined
}

export function nodeActivity(data: Data, now: number = Date.now()): NodeActivity | undefined {
  const awaiting = record(data?.awaiting)
  const awaitingLabel = text(awaiting?.label)
  if (awaitingLabel) return { kind: 'awaiting', label: awaitingLabel, note: text(awaiting?.detail), gate: text(awaiting?.gate) }

  const inFlight = record(data?.inFlight)
  if (inFlight) {
    if (inFlight.requested === true) {
      // The graph isn't rebuilt when a request outlasts its grace, so it is
      // told here. One that can't be dated has no grace to give.
      const requestedAt = text(inFlight.requestedAt)
      const at = Date.parse(requestedAt ?? '')
      if (Number.isFinite(at) && now - at < REQUEST_GRACE_MS) {
        return { kind: 'working', label: 'Reconcile requested', timeout: text(inFlight.timeout), note: 'Requested; the controller has not picked it up yet', requested: true }
      }
      return { kind: 'unanswered', label: 'Not picked up yet', requestedAt, note: "Flux hasn't handled this reconcile request; check that its controller is running" }
    } else {
      return { kind: 'working', since: text(inFlight.since), timeout: text(inFlight.timeout), note: text(inFlight.message) }
    }
  }

  const rollout = record(data?.rollout)
  const label = text(rollout?.label)
  const phase = text(rollout?.phase)
  if (!rollout || !label || !phase) return undefined
  if (phase === 'stalled') return { kind: 'blocked', label, note: text(rollout.detail) }
  if (rollout.active !== true) return undefined
  if (phase === 'applying' || phase === 'progressing') return { kind: 'working', label, note: text(rollout.detail) }
  if (phase === 'paused' || phase === 'waiting' || phase === 'partition-reached') {
    return { kind: 'holding', label, phase, note: text(rollout.detail) }
  }
  return undefined
}

// nodeChanging is work actually under way: a running pass or a moving
// rollout, not a request. Graphs that aren't rebuilt when a request outlasts
// its grace (topology's edges and namespace counts) count only these.
export function nodeChanging(data: Data, now: number = Date.now()): boolean {
  const activity = nodeActivity(data, now)
  return activity?.kind === 'working' && !activity.requested
}

// activityTicks reports activity whose display changes with time alone: an
// elapsed time, a request's grace running out, or how long ago an unanswered
// request was made. A moving rollout carries none.
export function activityTicks(activity: NodeActivity | undefined): boolean {
  if (activity?.kind === 'unanswered') return Boolean(activity.requestedAt)
  return activity?.kind === 'working' && (Boolean(activity.since) || Boolean(activity.requested))
}

// activityLapsesAt is when the node's activity changes by itself, if it does:
// a request outlasting its grace. The moment a graph showing it must look
// again without being told.
export function activityLapsesAt(data: Data): number | undefined {
  const inFlight = record(data?.inFlight)
  if (inFlight?.requested !== true) return undefined
  const at = Date.parse(text(inFlight.requestedAt) ?? '')
  return Number.isFinite(at) ? at + REQUEST_GRACE_MS : undefined
}

// parseSpecDuration reads a spec timeout as written ("10m", "5m0s", "1h30m",
// "90s") in milliseconds; undefined for anything else.
export function parseSpecDuration(value?: string): number | undefined {
  if (!value || !/^(\d+(\.\d+)?(h|m|s|ms))+$/.test(value)) return undefined
  const units: Record<string, number> = { h: 3_600_000, m: 60_000, s: 1000, ms: 1 }
  let total = 0
  for (const [, amount, , unit] of value.matchAll(/(\d+(\.\d+)?)(ms|h|m|s)/g)) total += Number(amount) * units[unit]
  return total
}
