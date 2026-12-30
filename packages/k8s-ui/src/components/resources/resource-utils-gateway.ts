// Gateway API ListenerSet, BackendTLSPolicy and ReferenceGrant
// (gateway.networking.k8s.io). Other projects can publish the same plurals, so
// the column reader is gated on the group.
import type { ResourceRef } from '../../types'
import { isConditionStale, staleConditionsNote } from '../../utils/condition-generation'
import { GATEWAY_API_GROUP, gatewayParentResourceRef } from '../../utils/gateway-references'
import { ancestorLabel, getGatewayPolicyStatus, isPolicyEffectFailure } from './gateway-policy-status'
import { isApiGroup } from './resource-utils-cnpg'
import { getGatewayAttachedRoutes, getGatewayListeners, getGatewayStatus, healthColors, type StatusBadge } from './resource-utils'

export type GatewayKindStatus = StatusBadge & { reason?: string }

export interface ConditionProblem { type: string; reason: string; message: string }

const list = (value: any): any[] => (Array.isArray(value) ? value : [])
const findCondition = (conditions: any, type: string) => list(conditions).find((c: any) => c?.type === type)
const problemOf = (c: any): ConditionProblem => ({ type: c?.type || '', reason: c?.reason || `${c?.type}=${c?.status}`, message: c?.message || '' })

export const problemLine = ({ reason, message }: ConditionProblem) => (message ? `${reason}: ${message}` : reason)

/** The conditions reported for the current spec. Older ones are history, not a verdict on it. */
export function currentConditions(conditions: any, generation?: number): any[] {
  return list(conditions).filter(c => !isConditionStale(c, generation))
}

/**
 * The note for a listener's or ancestor's report that is old: it has conditions
 * and none is about the current spec. One left-over condition beside current
 * ones doesn't make a report old.
 */
export function oldReportNote(conditions: any, generation?: number): string | undefined {
  return currentConditions(conditions, generation).length > 0 ? undefined : staleConditionsNote(list(conditions), generation)
}

/** Listener or ancestor status entries with only their current conditions. */
function currentEntries(entries: any, data: any): any[] {
  return list(entries).map(e => ({ ...e, conditions: currentConditions(e?.conditions, data?.metadata?.generation) }))
}

export function getListenerSetStatus(data: any): GatewayKindStatus {
  const reported = list(data?.status?.conditions)
  const conditions = currentConditions(reported, data?.metadata?.generation)
  const accepted = findCondition(conditions, 'Accepted')
  if (accepted?.status === 'False') {
    return { text: 'Not Accepted', level: 'unhealthy', color: healthColors.unhealthy, reason: problemLine(problemOf(accepted)) }
  }
  const programmed = findCondition(conditions, 'Programmed')
  if (programmed?.status === 'False') {
    return { text: 'Not Programmed', level: 'degraded', color: healthColors.degraded, reason: problemLine(problemOf(programmed)) }
  }
  const status = getGatewayStatus({ status: { conditions } })
  if (status.level === 'unknown') {
    const stale = accepted ? undefined : staleConditionsNote(reported, data?.metadata?.generation)
    if (stale) return { ...status, text: 'Pending', reason: stale }
    return { ...status, text: accepted?.reason || 'Not reported', reason: accepted?.message || 'No controller has reported on this ListenerSet.' }
  }
  if (status.level === 'degraded') {
    return { ...status, reason: programmed ? problemLine(problemOf(programmed)) : undefined }
  }
  return status
}

const NAMESPACES_TEXT: Record<string, string> = { Same: 'Same namespace', All: 'All namespaces', Selector: 'Selected namespaces' }
export const allowedNamespacesText = (from: string): string => NAMESPACES_TEXT[from] ?? from

/**
 * Which ListenerSets a Gateway lets add listeners to it, and how many have.
 * The count is left out when none are allowed: Istio keeps the last one it wrote.
 */
export function gatewayListenerSetsText(gateway: any): string {
  const from = gateway?.spec?.allowedListeners?.namespaces?.from
  if (!from) return 'None allowed (default)'
  if (from === 'None') return 'None allowed'
  const attached = gateway?.status?.attachedListenerSets
  return `Allowed from: ${allowedNamespacesText(from).toLowerCase()}`
    + (attached === 1 ? ', 1 attached; its listeners are on its own page' : attached > 1 ? `, ${attached} attached; their listeners are on their own pages` : '')
}

/** v1alpha2 has other spec fields (`targetRef`, `tls`), which the page and columns would call not set. */
export function isBackendTLSPolicyV1Alpha2(resource: any): boolean {
  return resource?.kind === 'BackendTLSPolicy' && resource.apiVersion === `${GATEWAY_API_GROUP}/v1alpha2`
}

export function getBackendTLSPolicyStatus(data: any): GatewayKindStatus {
  const reported = list(data?.status?.ancestors)
  const ancestors = currentEntries(reported, data)
  const status = getGatewayPolicyStatus({ status: { ancestors } })
  if (!status) return { text: 'Not reported', level: 'unknown', color: healthColors.unknown, reason: 'No controller has reported on this policy.' }
  const old = oldPolicyReports(data)
  const unexplained = status.tone === 'degraded' && status.text.startsWith('Pending') && !status.reason
  if (old && unexplained) {
    // An entry can outlive its controller, so "Pending" could stay for good.
    // Not green either: that controller, if it still runs, may refuse the policy.
    const current = ancestors.filter(a => a.conditions.length > 0)
    const now = getGatewayPolicyStatus({ status: { ancestors: current } })
    const text = now?.tone === 'healthy' ? `${now.text} (${current.length}/${reported.length})` : status.text
    return { text, level: 'unknown', color: healthColors.unknown, reason: old.text }
  }
  const reason = unexplained ? staleConditionsNote(reported.flatMap(a => list(a?.conditions)), data?.metadata?.generation) : status.reason
  return { text: status.text, level: status.tone, color: healthColors[status.tone], reason }
}

/** What to say about the policy's old reports, or undefined when it has none. */
export function oldPolicyReports(data: any): { all: boolean; text: string } | undefined {
  const reports = list(data?.status?.ancestors)
  const notes = reports.map(a => oldReportNote(a?.conditions, data?.metadata?.generation)).filter((note): note is string => !!note)
  if (notes.length === 0) return undefined
  if (notes.length === reports.length) return { all: true, text: notes[0] }
  return { all: false, text: `${notes.length} of ${reports.length} reports ${notes.length === 1 ? 'is' : 'are'} from before the last edit` }
}

const isFailed = (c: any) => c?.status === 'False' && c.reason !== 'Pending'

/**
 * Whether the controller reports that this listener doesn't work. An unresolved
 * reference alone isn't enough: a listener with one bad certificate out of two
 * keeps serving the good one. It is enough when the controller reports nothing
 * else, as Traefik does for a listener it gave up on. `Pending` is a listener
 * still being set up.
 */
export function isListenerFailing(listenerStatus: any): boolean {
  const conditions = listenerStatus?.conditions
  const accepted = findCondition(conditions, 'Accepted')
  const programmed = findCondition(conditions, 'Programmed')
  return findCondition(conditions, 'Conflicted')?.status === 'True' || isFailed(accepted) || isFailed(programmed)
    || (!accepted && !programmed && isFailed(findCondition(conditions, 'ResolvedRefs')))
}

/**
 * Status entries of the listeners the controller reports as failing for the
 * current spec. A listener removed from it keeps its entry until the
 * controller catches up, and doesn't count.
 */
export function failingListeners(data: any): any[] {
  const names = new Set(list(data?.spec?.listeners).map((l: any) => l?.name))
  return currentEntries(data?.status?.listeners, data).filter(l => names.has(l.name) && isListenerFailing(l))
}

/**
 * What the controller says is wrong with a listener, most specific first.
 * Controllers repeat one cause across conditions, so repeats are dropped, and
 * `Programmed=False` ("see other conditions") is used only when nothing else explains it.
 */
export function listenerProblems(listenerStatus: any): ConditionProblem[] {
  const conditions = listenerStatus?.conditions
  const conflicted = findCondition(conditions, 'Conflicted')
  const specific = [
    conflicted?.status === 'True' ? conflicted : undefined,
    ...['ResolvedRefs', 'Accepted'].map(type => findCondition(conditions, type)).filter(isFailed),
  ].filter(Boolean)
  const programmed = findCondition(conditions, 'Programmed')
  const found = specific.length > 0 ? specific : isFailed(programmed) ? [programmed] : []
  return dropRepeats(found.map(problemOf))
}

function dropRepeats(problems: ConditionProblem[]): ConditionProblem[] {
  return problems.filter((p, i) => problems.findIndex(q => (p.message ? q.message === p.message : q.reason === p.reason)) === i)
}

export interface PolicyFailure extends ConditionProblem {
  /** Every ancestor that reported this same failure. */
  ancestors: string[]
}

/**
 * The policy's distinct failures, each with the Gateways (or other ancestors)
 * that report it. Controllers give one cause for both `Accepted` and
 * `ResolvedRefs`; `Accepted` comes first because it is the policy's own verdict.
 */
export function policyFailures(data: any): PolicyFailure[] {
  const failures: PolicyFailure[] = []
  const ancestors = currentEntries(data?.status?.ancestors, data)
  const labels = ancestors.map(a => ancestorLabel(a) || 'unnamed')
  for (const [i, ancestor] of ancestors.entries()) {
    // Two controllers can report on one Gateway.
    const shared = labels.filter(l => l === labels[i]).length > 1 && ancestor?.controllerName
    const label = shared ? `${labels[i]} (${ancestor.controllerName})` : labels[i]
    const failed = list(ancestor?.conditions).filter(isPolicyEffectFailure)
    const verdictFirst = [...failed.filter(c => c.type === 'Accepted'), ...failed.filter(c => c.type !== 'Accepted')]
    for (const problem of dropRepeats(verdictFirst.map(problemOf))) {
      const same = failures.find(f => f.reason === problem.reason && f.message === problem.message)
      if (!same) failures.push({ ...problem, ancestors: [label] })
      else if (!same.ancestors.includes(label)) same.ancestors.push(label)
    }
  }
  return failures
}

export function listenerSetGatewayRef(data: any): ResourceRef | undefined {
  const ref = data?.spec?.parentRef
  return ref?.name ? gatewayParentResourceRef(ref, data?.metadata?.namespace || '') : undefined
}

const CORE_KINDS = ['Service', 'Secret', 'ConfigMap']

/**
 * The kind alone when its group is the expected one, else with the group. A
 * grant whose group is wrong for its kind allows nothing, so it must not read
 * like a right one.
 */
function kindLabel(kind: string | undefined, group: string | undefined): string {
  const name = kind || '?'
  if ((group ?? '') === (CORE_KINDS.includes(name) ? '' : GATEWAY_API_GROUP)) return name
  return group ? `${name}.${group}` : `${name} (core group)`
}

function trustedCAText(validation: any): string {
  if (!validation) return '-'
  const refs = list(validation.caCertificateRefs)
  if (refs.length > 0) {
    return `${refs[0]?.kind || '?'}/${refs[0]?.name || '?'}${refs.length > 1 ? ` +${refs.length - 1}` : ''}`
  }
  return validation.wellKnownCACertificates === 'System' ? 'System trust store' : validation.wellKnownCACertificates || 'Not set'
}

function policyTargetText(ref: any): string {
  const name = ref?.name || '?'
  const target = ref?.kind === 'Service' && !ref?.group ? name : `${kindLabel(ref?.kind, ref?.group)}/${name}`
  return ref?.sectionName ? `${target}:${ref.sectionName}` : target
}

/** Text for one curated column, or undefined when another reader owns it. */
export function getGatewayApiColumnValue(resource: any, column: string): string | undefined {
  if (!isApiGroup(resource?.apiVersion, GATEWAY_API_GROUP)) return undefined
  if (isBackendTLSPolicyV1Alpha2(resource) && ['targets', 'hostname', 'ca'].includes(column)) return 'See YAML'
  const spec = resource?.spec
  switch (`${resource?.kind}:${column}`) {
    case 'ListenerSet:status': return getListenerSetStatus(resource).text
    case 'ListenerSet:gateway': {
      const ref = listenerSetGatewayRef(resource)
      if (!ref) return '-'
      return ref.namespace === resource?.metadata?.namespace ? ref.name : `${ref.namespace}/${ref.name}`
    }
    case 'ListenerSet:listeners': {
      const failing = failingListeners(resource).length
      return `${failing > 0 ? `${failing} failing · ` : ''}${getGatewayListeners(resource)}`
    }
    case 'ListenerSet:routes':
      return list(resource?.status?.listeners).length > 0 ? String(getGatewayAttachedRoutes(resource)) : '-'
    case 'BackendTLSPolicy:status': return getBackendTLSPolicyStatus(resource).text
    case 'BackendTLSPolicy:targets': return list(spec?.targetRefs).map(policyTargetText).join(', ') || '-'
    case 'BackendTLSPolicy:hostname': return spec?.validation?.hostname || '-'
    case 'BackendTLSPolicy:ca': return trustedCAText(spec?.validation)
    case 'ReferenceGrant:from':
      return list(spec?.from).map((f: any) => `${kindLabel(f?.kind, f?.group)} in ${f?.namespace || '?'}`).join(', ') || '-'
    case 'ReferenceGrant:to':
      return list(spec?.to).map((t: any) => {
        const kind = kindLabel(t?.kind, t?.group)
        return t?.name ? `${kind}/${t.name}` : `any ${kind}`
      }).join(', ') || '-'
  }
  return undefined
}

export function sessionPersistenceText(session: any): string {
  // Gateway API 1.7 moved sessionName and cookieConfig into header and cookie.
  const type = session.type || 'Cookie'
  const cookie = type === 'Cookie' ? session.cookie ?? session.cookieConfig : undefined
  return [
    type,
    (type === 'Header' ? session.header?.name : cookie?.name) ?? session.sessionName,
    cookie?.lifetimeType,
    cookie?.path && `path ${cookie.path}`,
    session.idleTimeout && `idle timeout ${session.idleTimeout}`,
    session.absoluteTimeout && `absolute timeout ${session.absoluteTimeout}`,
  ].filter(Boolean).join(' · ')
}
