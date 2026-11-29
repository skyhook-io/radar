// What a node's controller is doing right now, read from the node data the
// server sets beside its status (pkg/topology/activity.go): rollout, awaiting
// and inFlight. Shared by the GitOps tree and topology so both say the same
// thing. A Radar that predates these keys sends none, and nothing shows.
//
//   working   a controller is at it: a GitOps pass running or requested, or a
//             workload rollout moving. Spins.
//   awaiting  nothing happens until it's approved: an Argo Rollout on a pause
//             only a promote lifts, a Flagger Canary at its confirmation
//             webhook (which may be a person or automation). Still.
//   holding   a rollout under way that isn't moving and isn't waiting for a
//             promote: a timed pause, a paused Deployment, OnDelete waiting
//             for Pods to be deleted. Still.
export type NodeActivity =
  | { kind: 'working'; label?: string; since?: string; timeout?: string; note?: string }
  | { kind: 'awaiting'; label: string; note?: string }
  | { kind: 'holding'; label: string; phase: string; note?: string }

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
  if (awaitingLabel) return { kind: 'awaiting', label: awaitingLabel, note: text(awaiting?.detail) }

  const inFlight = record(data?.inFlight)
  if (inFlight) {
    if (inFlight.requested === true) {
      // An unanswered request lapses at `until`; the graph isn't rebuilt
      // when it does, so it is let go here.
      const until = Date.parse(text(inFlight.until) ?? '')
      if (!Number.isFinite(until) || now < until) {
        return { kind: 'working', label: 'Reconcile requested', timeout: text(inFlight.timeout), note: 'Requested; the controller has not picked it up yet' }
      }
    } else {
      return { kind: 'working', since: text(inFlight.since), timeout: text(inFlight.timeout), note: text(inFlight.message) }
    }
  }

  const rollout = record(data?.rollout)
  const label = text(rollout?.label)
  const phase = text(rollout?.phase)
  if (!rollout || rollout.active !== true || !label || !phase) return undefined
  if (phase === 'applying' || phase === 'progressing') return { kind: 'working', label, note: text(rollout.detail) }
  if (phase === 'paused' || phase === 'waiting' || phase === 'partition-reached') {
    return { kind: 'holding', label, phase, note: text(rollout.detail) }
  }
  return undefined
}

// activityLapsesAt is when the node's activity lapses by itself, if it does: the
// moment a graph showing it must look again without being told.
export function activityLapsesAt(data: Data): number | undefined {
  const inFlight = record(data?.inFlight)
  if (inFlight?.requested !== true) return undefined
  const until = Date.parse(text(inFlight.until) ?? '')
  return Number.isFinite(until) ? until : undefined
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
