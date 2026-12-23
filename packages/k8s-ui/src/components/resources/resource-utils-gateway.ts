// Gateway API ListenerSet, BackendTLSPolicy and ReferenceGrant
// (gateway.networking.k8s.io). Other projects can publish the same plurals, so
// the column reader is gated on the group.
import type { ResourceRef } from '../../types'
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

export function getListenerSetStatus(data: any): GatewayKindStatus {
  const accepted = findCondition(data?.status?.conditions, 'Accepted')
  if (accepted?.status === 'False') {
    return { text: 'Not Accepted', level: 'unhealthy', color: healthColors.unhealthy, reason: problemLine(problemOf(accepted)) }
  }
  const programmed = findCondition(data?.status?.conditions, 'Programmed')
  if (accepted?.status === 'True' && programmed?.status === 'False') {
    return { text: 'Not Programmed', level: 'degraded', color: healthColors.degraded, reason: problemLine(problemOf(programmed)) }
  }
  const status = getGatewayStatus(data)
  if (status.level === 'unknown') {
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

export function getBackendTLSPolicyStatus(data: any): GatewayKindStatus {
  const status = getGatewayPolicyStatus(data)
  return status
    ? { text: status.text, level: status.tone, color: healthColors[status.tone], reason: status.reason }
    : { text: 'Not reported', level: 'unknown', color: healthColors.unknown, reason: 'No controller has reported on this policy.' }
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
 * Status entries of the listeners the controller reports as failing. A listener
 * removed from the spec keeps its entry until the controller catches up, and doesn't count.
 */
export function failingListeners(data: any): any[] {
  const names = new Set(list(data?.spec?.listeners).map((l: any) => l?.name))
  return list(data?.status?.listeners).filter((l: any) => names.has(l?.name) && isListenerFailing(l))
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
  const ancestors = list(data?.status?.ancestors)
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
  const refs = list(validation?.caCertificateRefs)
  if (refs.length > 0) {
    return `${refs[0]?.kind || '?'}/${refs[0]?.name || '?'}${refs.length > 1 ? ` +${refs.length - 1}` : ''}`
  }
  return validation?.wellKnownCACertificates === 'System' ? 'System trust store' : validation?.wellKnownCACertificates || 'Not set'
}

function policyTargetText(ref: any): string {
  const name = ref?.name || '?'
  const target = ref?.kind === 'Service' && !ref?.group ? name : `${kindLabel(ref?.kind, ref?.group)}/${name}`
  return ref?.sectionName ? `${target}:${ref.sectionName}` : target
}

/** Text for one curated column, or undefined when another reader owns it. */
export function getGatewayApiColumnValue(resource: any, column: string): string | undefined {
  if (!isApiGroup(resource?.apiVersion, GATEWAY_API_GROUP)) return undefined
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
