import type { ResourceCoverage } from '../../types/resource-coverage'
import { matchesLabelSelector, unsupportedSelectorOperator } from '../../utils/label-selector'
import { apiVersionToGroup } from '../../utils/navigation'
import { sveltosClusterConnection } from './sveltos-clusters'
import {
  isSveltosPaused, namespaceWasRead, sveltosTargetKey, SVELTOS_CAPI_GROUP, SVELTOS_CLUSTER_GROUP, SVELTOS_CONFIG_GROUP,
  type SveltosCluster, type SveltosClusterRef, type SveltosProfile, type SveltosTargetDelivery,
} from './sveltos'

export interface SveltosCapiCluster {
  apiVersion: string
  kind: 'Cluster'
  metadata: SveltosCluster['metadata']
  spec?: { paused?: boolean }
  status?: {
    conditions?: { type: string; status: string }[]
    initialization?: { controlPlaneInitialized?: boolean }
  }
}

export type SveltosRegistration = SveltosCluster | SveltosCapiCluster

export interface SveltosSet {
  apiVersion: string
  kind: 'Set' | 'ClusterSet'
  metadata: { name: string; namespace?: string }
  status?: { selectedClusterRefs?: SveltosClusterRef[] }
}

type Match = 'match' | 'no-match' | 'unknown'
type Check = { result: Match; text: string }

interface TargetingInputs {
  registration?: SveltosRegistration
  sets?: readonly SveltosSet[]
  setCoverage?: ResourceCoverage
  relatedProfiles?: readonly SveltosProfile[]
  autoDeployDependencies?: boolean
  /** Undefined when the controller setting is unread; an empty string disables selective onboarding. */
  capiOnboardAnnotation?: string
  delivery?: SveltosTargetDelivery
}

function selectorChecks(profile: SveltosProfile, inputs: TargetingInputs) {
  const selector = profile.spec?.clusterSelector ?? {}
  const clauses = [
    ...Object.entries(selector.matchLabels ?? {}).map(([key, value]) => ({ key, operator: 'In', values: [value] })),
    ...(selector.matchExpressions ?? []),
  ]
  if (!clauses.length) {
    const empty: Check = { result: 'no-match', text: 'Empty selector matches no clusters' }
    return { outcome: empty, checks: [empty], empty: true }
  }

  const { registration, capiOnboardAnnotation } = inputs
  const labels = registration ? registration.metadata.labels ?? {} : undefined
  const eligibility: Check[] = []
  if (!registration) {
    eligibility.push({ result: 'unknown', text: 'Cluster registration is unreadable' })
  } else if (registration.metadata.deletionTimestamp) {
    eligibility.push({ result: 'no-match', text: 'Cluster is being deleted' })
  } else if (registration.kind === 'SveltosCluster') {
    const ready = registration.status?.ready === true
    eligibility.push({ result: ready ? 'match' : 'no-match', text: ready ? 'Cluster is ready' : 'Cluster is not ready' })
  } else {
    if (registration.apiVersion === `${SVELTOS_CAPI_GROUP}/v1beta2`) {
      const initialized = registration.status?.conditions?.some(c => c.type === 'ControlPlaneInitialized' && c.status === 'True')
        || registration.status?.initialization?.controlPlaneInitialized === true
      eligibility.push({
        result: initialized ? 'match' : 'no-match',
        text: initialized ? 'Cluster API control plane is initialized' : 'Cluster API control plane is not initialized',
      })
    } else {
      eligibility.push({ result: 'unknown', text: 'Cluster API v1beta2 control plane status is unreadable' })
    }
    if (capiOnboardAnnotation === undefined) {
      eligibility.push({ result: 'unknown', text: 'Sveltos’ Cluster API onboarding setting is unreadable' })
    } else if (capiOnboardAnnotation) {
      const present = Object.hasOwn(registration.metadata.annotations ?? {}, capiOnboardAnnotation)
      eligibility.push({
        result: present ? 'match' : 'no-match',
        text: present ? `Cluster has onboarding annotation ${capiOnboardAnnotation}`
          : `Cluster lacks onboarding annotation ${capiOnboardAnnotation}`,
      })
    }
  }
  const conditions = clauses.map((clause): Check => {
    const { key, operator, values = [] } = clause
    const condition = `Selector ${key} ${operator}${values.length ? ` [${values.join(', ')}]` : ''}`
    const term = { matchExpressions: [clause] }
    if (unsupportedSelectorOperator(term) !== undefined || !key || (operator === 'In' || operator === 'NotIn') !== (values.length > 0)) {
      return { result: 'unknown', text: `${condition} cannot be evaluated` }
    }
    if (!labels) return { result: 'unknown', text: `${condition} · cluster labels are unreadable` }
    const actual = Object.hasOwn(labels, key) ? `cluster has ${key}=${labels[key] || '""'}` : `cluster has no ${key} label`
    return { result: matchesLabelSelector(term, labels) ? 'match' : 'no-match', text: `${condition} · ${actual}` }
  })
  const checks = [...eligibility, ...conditions]
  const outcome = checks.find(check => check.result === 'no-match')
    ?? eligibility.find(check => check.result === 'unknown')
    ?? conditions.find(check => check.result === 'unknown')
    ?? { result: 'match', text: 'Cluster matches the selector' } satisfies Check
  return { outcome, checks, empty: false }
}

export function explainSveltosTargeting(profile: SveltosProfile, cluster: SveltosClusterRef, inputs: TargetingInputs) {
  const key = sveltosTargetKey(cluster)
  const hasCluster = (refs?: readonly SveltosClusterRef[]) => refs?.some(ref => sveltosTargetKey(ref) === key) === true
  const profilePaused = isSveltosPaused(profile)
  const recorded = hasCluster(profile.status?.matchingClusters) ? 'match'
    : profilePaused && profile.status?.matchingClusters == null ? 'not-evaluated' : 'no-match'
  const namespaced = profile.kind === 'Profile'
  const namespace = profile.metadata.namespace ?? ''
  const clusterRefs = namespaced
    ? profile.spec?.clusterRefs?.map(ref => ({ ...ref, namespace }))
    : profile.spec?.clusterRefs
  const explicit: Check = hasCluster(clusterRefs)
    ? { result: 'match', text: 'Cluster is explicitly referenced' }
    : { result: 'no-match', text: 'No explicit reference to this cluster' }
  const selector = selectorChecks(profile, inputs)
  const setKind = namespaced ? 'Set' : 'ClusterSet'
  const setScopeRead = namespaced ? namespaceWasRead(inputs.setCoverage, namespace)
    : inputs.setCoverage?.status === 'complete' && inputs.setCoverage.read?.type === 'cluster'
  const setChecks = [...new Set(profile.spec?.setRefs)].map((name): Check => {
    const set = inputs.sets?.find(item => item.kind === setKind && apiVersionToGroup(item.apiVersion) === SVELTOS_CLUSTER_GROUP
      && (item.metadata.namespace ?? '') === namespace && item.metadata.name === name)
    const identity = `${setKind} ${namespace ? `${namespace}/` : ''}${name}`
    if (!set) return setScopeRead ? { result: 'no-match', text: `${identity} was not found` }
      : { result: 'unknown', text: `Radar couldn't read ${identity}` }
    return hasCluster(set.status?.selectedClusterRefs)
      ? { result: 'match', text: `${identity} selected this cluster` }
      : { result: 'no-match', text: `${identity} did not select this cluster` }
  })

  const namespaceBlock: Check | undefined = namespaced && cluster.namespace !== namespace
    ? { result: 'no-match', text: `Profile only targets clusters in ${namespace} · this cluster is in ${cluster.namespace}` }
    : undefined
  const dependent = inputs.relatedProfiles?.find(other => other.kind === profile.kind
    && (other.metadata.namespace ?? '') === namespace
    && other.metadata.name !== profile.metadata.name
    && apiVersionToGroup(other.apiVersion) === SVELTOS_CONFIG_GROUP
    && other.spec?.dependsOn?.includes(profile.metadata.name)
    && hasCluster(other.status?.matchingClusters))
  const dependency: Check[] = dependent ? [{
    result: inputs.autoDeployDependencies === undefined ? 'unknown' : inputs.autoDeployDependencies ? 'match' : 'no-match',
    text: `${dependent.metadata.name} depends on this profile and targets this cluster · ${
      inputs.autoDeployDependencies === undefined ? 'Radar couldn’t read the automatic dependency deployment setting'
        : `automatic dependency deployment is ${inputs.autoDeployDependencies ? 'enabled' : 'disabled'}`
    }`,
  }] : []
  const paths = [explicit, ...setChecks, selector.outcome, ...dependency]
  const decisive = namespaceBlock ?? paths.find(check => check.result === 'match') ?? paths.find(check => check.result === 'unknown')
    ?? (selector.empty ? (setChecks[0] ?? (profile.spec?.clusterRefs?.length ? explicit : selector.outcome)) : selector.outcome)
  const registration = inputs.registration
  const clusterPaused = registration?.spec?.paused === true || (
    registration?.kind === 'Cluster' && Object.hasOwn(registration.metadata.annotations ?? {}, 'cluster.x-k8s.io/paused')
  )
  const disconnected = registration?.kind === 'SveltosCluster' && sveltosClusterConnection(registration).disconnected

  return {
    verdict: decisive.result,
    reason: decisive.text,
    checks: namespaceBlock ? [namespaceBlock] : [
      ...selector.checks,
      explicit,
      ...setChecks,
      ...dependency,
    ],
    recorded,
    disagreement: decisive.result !== 'unknown' && recorded !== 'not-evaluated' && decisive.result !== recorded,
    delivery: inputs.delivery,
    profilePaused,
    clusterPaused,
    disconnected,
  }
}
