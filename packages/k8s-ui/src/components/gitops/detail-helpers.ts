import { argoApplicationSetConditionsToGitOpsStatus, argoStatusToGitOpsStatus, fluxConditionsToGitOpsStatus, type FluxCondition, type GitOpsStatus } from '../../types/gitops'
import type { GitOpsChange, GitOpsInsightRef, GitOpsIssue } from '../../types/gitops-insights'
import type { GitOpsResourceTree } from '../../types/gitops-tree'
import { formatCompactAge } from '../../utils/format'
import { apiVersionToGroup } from '../../utils/navigation'
import { FLUX_OPERATOR_GROUP, isFluxOperatorPaused } from '../resources/resource-utils-flux-operator'

// =============================================================================
// Shared helpers used by both per-cluster Radar's GitOps detail view (OSS
// web/src/components/gitops/GitOpsView.tsx) and Radar Hub's fleet GitOps
// detail page (radar-hub-web/src/pages/fleet/GitOpsDetailPage.tsx). Lives
// here so the two surfaces can't drift on what "in-cluster" means, how
// rollback ids parse, or how terminating tooltips read.
// =============================================================================

// formatGitOpsSourceUrl drops the protocol prefix from a Git source URL
// so the row reads as "github.com/org/repo" instead of the redundant
// "https://github.com/org/repo". Leaves non-https URLs alone so SSH-style
// origins (`git@github.com:org/repo`) and HTTP-only on-prem mirrors still
// render as the user wrote them.
export function formatGitOpsSourceUrl(repo: string): string {
  return repo.replace(/^https?:\/\//, '')
}

// formatGitOpsDestination collapses the canonical in-cluster API server
// URL to the literal "in-cluster" so the destination cell reads cleanly
// for the common case. Empty/whitespace-only server also renders as
// "in-cluster" — matches Argo's default-when-unspecified semantics
// (controller-managed apps without an explicit destination target the
// same cluster the controller runs in). Any other server URL gets its
// protocol stripped for the same reason as the source. Namespace is
// appended on the same line so operators see "<host>, Namespace: <ns>"
// without two lookups.
export function formatGitOpsDestination(server: string | undefined, namespace: string | undefined): string {
  // Normalize: trim whitespace, drop any trailing slash so Argo 2.13's
  // "https://kubernetes.default.svc/" variant (the in-cluster URL with a
  // trailing slash that some controller versions emit) matches the literal
  // we collapse to "in-cluster".
  let host = (server || '').trim().replace(/\/+$/, '')
  if (host === '' || host === 'https://kubernetes.default.svc' || host === 'in-cluster') {
    host = 'in-cluster'
  } else {
    host = host.replace(/^https?:\/\//, '')
  }
  return namespace ? `${host}, Namespace: ${namespace}` : host
}

// gitOpsInsightChangeKey produces the legacy 3-part key (without API group)
// retained for callers whose refs omit group.
export function gitOpsInsightChangeKey(ref: { kind: string; namespace?: string; name: string }): string {
  return `${ref.kind}/${ref.namespace || ''}/${ref.name}`
}

// gitOpsInsightResourceKey produces the group-aware key so same-named
// resources from distinct API groups never collide in plan or focus lookups.
export function gitOpsInsightResourceKey(ref: { group?: string; kind: string; namespace?: string; name: string }): string {
  return `${ref.group || ''}/${ref.kind}/${ref.namespace || ''}/${ref.name}`
}

export type GitOpsIssueSelectResolution =
  | { kind: 'focus-change'; focusKey: string }
  | { kind: 'open-resource'; ref: GitOpsInsightRef }
  | { kind: 'show-changes' }

// resolveGitOpsIssueSelection maps a clicked issue in GitOpsIssuesBand to a
// safe UI navigation target:
//   - Prefer focusing a matching row in the Resources table, honoring API group
//     when authoritative (explicitly populated or SyncWaveBlocked, where empty
//     group denotes the core API group).
//   - Operation-error refs parsed from controller text omit namespace; retry
//     matching by kind + name before assuming the resource is absent so clicks
//     focus the namespaced row instead of opening an empty-namespace drawer.
//   - Fall back to opening the resource drawer directly only for operation-only
//     refs with complete identity (explicit namespace, or SyncWaveBlocked whose
//     refs come directly from syncResult).
export function resolveGitOpsIssueSelection(
  issue: Pick<GitOpsIssue, 'reason' | 'refs'> & { scope?: GitOpsIssue['scope'] },
  changes: ReadonlyArray<Pick<GitOpsChange, 'ref'>>,
): GitOpsIssueSelectResolution | null {
  const ref = issue.refs?.[0]
  if (!ref) return null
  const hasGroup = ref.group !== undefined && ref.group !== ''
  const groupAuthoritative = hasGroup || issue.reason === 'SyncWaveBlocked' || issue.scope === 'resource'
  const hasNamespace = !!ref.namespace

  const exactMatches = changes.filter((c) =>
    c.ref.kind === ref.kind &&
    c.ref.name === ref.name &&
    (c.ref.namespace || '') === (ref.namespace || '') &&
    (!groupAuthoritative || (c.ref.group || '') === (ref.group || '')),
  )
  if (exactMatches.length === 1) {
    return { kind: 'focus-change', focusKey: gitOpsInsightResourceKey(exactMatches[0]!.ref) }
  }
  if (exactMatches.length > 1) {
    return { kind: 'show-changes' }
  }

  if (!hasNamespace) {
    const looseMatches = changes.filter((c) =>
      c.ref.kind === ref.kind &&
      c.ref.name === ref.name &&
      (!groupAuthoritative || (c.ref.group || '') === (ref.group || '')),
    )
    if (looseMatches.length === 1) {
      return { kind: 'focus-change', focusKey: gitOpsInsightResourceKey(looseMatches[0]!.ref) }
    }
    if (looseMatches.length > 1) {
      return { kind: 'show-changes' }
    }
  }

  if (hasNamespace || issue.reason === 'SyncWaveBlocked') {
    return { kind: 'open-resource', ref }
  }
  return { kind: 'show-changes' }
}

// parseArgoRollbackID parses an Argo HistoryItem.id into the int64 the
// rollback API needs. Argo's controller numbers history from 0, so "0" is
// the first deploy and a valid target. Returns null when:
//   - id is missing or empty
//   - id is not a plain non-negative integer: Flux condition rows reuse the
//     same slot for condition.type, and Number() would also read "", " ",
//     "0x1f" or "1e3" as a number and route the rollback to a wrong entry
//   - id is negative
export function parseArgoRollbackID(id: string | undefined): number | null {
  if (!id || !/^\d+$/.test(id)) return null
  const n = Number(id)
  return Number.isSafeInteger(n) ? n : null
}

// describeGitOpsTerminating renders the two tooltip strings the detail
// header + action buttons need when a resource is mid-deletion.
// Returns:
//   chipTooltip:           "Pending deletion 21d ago. Finalizers: foo, bar.
//                           Mutating actions are disabled until cleanup completes."
//   actionDisabledTooltip: "Disabled — resource is pending deletion (21d)"
//
// The age formatter shares its tier breakpoints with
// pkg/gitops/insights/insights.go::formatAgeShort + pkg/audit/checks.go::
// formatDurationShort so UI, lifecycle Issue messages, and audit findings
// agree on units. Empty input → empty suffix.
export function describeGitOpsTerminating(summary?: {
  terminationStartedAt?: string
  finalizers?: string[]
}): { chipTooltip: string; actionDisabledTooltip: string } {
  const ageText = formatCompactAge(summary?.terminationStartedAt)
  const ageSuffix = ageText ? ` for ${ageText}` : ''
  const finalizers = summary?.finalizers ?? []
  const finSuffix = finalizers.length > 0 ? ` Finalizers: ${finalizers.join(', ')}.` : ''
  const ageInline = ageText ? ` (${ageText})` : ''
  return {
    chipTooltip: `Pending deletion${ageSuffix}.${finSuffix} Mutating actions are disabled until cleanup completes.`,
    actionDisabledTooltip: `Disabled — resource is pending deletion${ageInline}`,
  }
}

const FLUX_KIND_GROUPS: Readonly<Record<string, string | undefined>> = {
  gitrepositories: 'source.toolkit.fluxcd.io',
  ocirepositories: 'source.toolkit.fluxcd.io',
  helmrepositories: 'source.toolkit.fluxcd.io',
  helmcharts: 'source.toolkit.fluxcd.io',
  buckets: 'source.toolkit.fluxcd.io',
  kustomizations: 'kustomize.toolkit.fluxcd.io',
  helmreleases: 'helm.toolkit.fluxcd.io',
  alerts: 'notification.toolkit.fluxcd.io',
  resourcesets: FLUX_OPERATOR_GROUP,
}
const ARGO_CD_KINDS = new Set(['applications', 'applicationsets', 'appprojects'])


// getGitOpsResourceStatus dispatches sync/health extraction by kind. Argo
// Applications read from .status (rich operationState + sync state); Argo
// ApplicationSets read their controller health or generator conditions; Flux kinds read
// .status.conditions + .spec.suspend. Returns null if the resource has
// no recognizable status (e.g. just-created, status not yet populated).
export function getGitOpsResourceStatus(kind: string, resource: any): GitOpsStatus | null {
  // Existing callers also pass status-only objects with a controller-specific
  // kind. A loaded API identity, when present, must agree with that kind.
  const group = resource?.apiVersion ? apiVersionToGroup(resource.apiVersion)
    : ARGO_CD_KINDS.has(kind) ? 'argoproj.io' : FLUX_KIND_GROUPS[kind]
  const tool = getGitOpsTool(kind, group)
  if (!tool) return null
  if (kind === 'applications') {
    return argoStatusToGitOpsStatus(resource?.status ?? {})
  }
  // ApplicationSets carry Argo's generator conditions, not Flux's. Without
  // this they fall through to the Flux reader below, which looks for Ready /
  // Reconciling / Stalled, finds none, and reports a failing generator as
  // Unknown.
  if (kind === 'applicationsets') {
    return argoApplicationSetConditionsToGitOpsStatus(
      (resource?.status?.conditions ?? []) as FluxCondition[],
      resource?.status?.health
    )
  }
  if (tool === 'argo') return null
  const conditions = (resource?.status?.conditions ?? []) as FluxCondition[]
  // Flux Operator pauses by annotation, and records the generation it acted on
  // only on the condition.
  const operator = group === FLUX_OPERATOR_GROUP
  return fluxConditionsToGitOpsStatus(conditions, operator ? isFluxOperatorPaused(resource) : resource?.spec?.suspend === true, {
    generation: resource?.metadata?.generation,
    observedGeneration: operator ? conditions.find(c => c.type === 'Ready')?.observedGeneration : resource?.status?.observedGeneration,
  })
}


// getGitOpsTool decides the controller family from the API group, the same
// rule the backend applies (pkg/gitops ToolFor). The kind alone is not
// identity: SIG Apps (app.k8s.io) defines an Application too, and argoproj.io
// is shared with Argo Rollouts and Workflows. null means the object is not a
// supported GitOps resource and has no GitOps view or operations.
export function getGitOpsTool(kind: string, group: string | undefined): 'argo' | 'flux' | null {
  if (group === 'argoproj.io') return ARGO_CD_KINDS.has(kind) ? 'argo' : null
  if (group && FLUX_KIND_GROUPS[kind] === group) return 'flux'
  return null
}

// gitOpsDetailGroup is the API group a detail page acts on: the fetched
// object's own apiVersion once it has loaded, the route's group before that.
export function gitOpsDetailGroup(routeGroup: string, resource: { apiVersion?: string } | null | undefined): string {
  return resource?.apiVersion ? apiVersionToGroup(resource.apiVersion) : routeGroup
}

// isDestinationRef reports whether a resource named on a remote GitOps
// object's page lives on its destination cluster, where this cluster's API
// would answer for a different, same-named object. Only nodes the tree marks
// local (the root, Flux sources and dependencies) are local. A ref the tree
// doesn't list, such as an operation error naming just kind and name, is
// treated as remote, since it came from the destination's reconcile.
export function isDestinationRef(
  tree: GitOpsResourceTree | null | undefined,
  remoteDestination: boolean | undefined,
  ref: { group?: string; kind: string; namespace?: string; name: string },
): boolean {
  if (!remoteDestination) return false
  const node = tree?.nodes.find((n) =>
    n.ref.kind === ref.kind &&
    n.ref.name === ref.name &&
    (n.ref.namespace || '') === (ref.namespace || '') &&
    (n.ref.group || '') === (ref.group || ''))
  return node ? !!node.remote : true
}
