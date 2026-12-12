import { useMemo } from 'react'
import {
  getGitOpsResourceStatus,
  gitOpsOwnerFromRelationships,
  type ManagerAnswer,
  type GitOpsOwnerRef,
  type GitOpsStatus,
  type HelmOwnerRef,
} from '@skyhook-io/k8s-ui'
import type { Relationships, ResourceRef } from '../types'
import { kindToPluralWithGroup } from '../utils/navigation'
import { useResource, useResourceWithRelationships, useResources } from '../api/client'

export interface ResolvedGitOpsOwner {
  manager?: ManagerAnswer
  /** GitOps owner, with an Argo Application's namespace filled in when the
   *  tracking label omitted it and exactly one Application matches. */
  owner: GitOpsOwnerRef | null
  /** Owner as reported by relationships, before namespace resolution. */
  rawOwner: GitOpsOwnerRef | null
  /** The owner CR (Application / Kustomization / HelmRelease). */
  ownerObject: any
  ownerPending: boolean
  ownerVerified: boolean
  /** The Argo CD tracking label named no namespace and Radar filled it in
   *  from a single Application of that name. */
  ownerMatchedByName: boolean
  ownerStatus: GitOpsStatus | null
  /** The label/annotation that ties the object to its owner. */
  ownerSource: string | null
  helmOwner: HelmOwnerRef | null
  helmSource: string | null
  /** A parent (e.g. the Deployment of a ReplicaSet) consulted when the
   *  object carries no GitOps ownership itself. */
  inheritedLookupRef: ResourceRef | null
  lookupPending: boolean
  lookupError: boolean
  /** The parent was read but the server sent no relationships for it (its
   *  topology isn't built yet), so an inherited owner is unknown, not absent. */
  relationshipsUnavailable: boolean
}

// Resolves who manages a resource: its own GitOps/Helm tracking metadata or,
// failing that, the metadata of the workload that owns it.
export function useResolvedGitOpsOwner({
  kind,
  group,
  namespace,
  name,
  relationships,
  resource,
  enabled = true,
  cacheScope,
  apiBase,
}: {
  kind: string
  group?: string
  namespace: string
  name: string
  relationships: Relationships | undefined
  resource: any
  enabled?: boolean
  /** Keeps these reads apart from the shared resource cache (see useResource). */
  cacheScope?: string
  /** Override the Radar API base for owner and inherited-owner reads without mutating global apiBase. */
  apiBase?: string
}): ResolvedGitOpsOwner {
  const manager = enabled ? relationships?.ownership?.manager : undefined
  const active = enabled && Boolean(relationships)
  const relationshipGitopsOwner = useMemo(
    () => (active ? gitOpsOwnerFromRelationships(relationships) : null),
    [active, relationships],
  )
  const inheritedLookupRef = useMemo(
    () =>
      active && !manager
        ? findInheritedGitOpsLookupRef(relationships, relationshipGitopsOwner, { kind, namespace, name, group })
        : null,
    [active, manager, relationships, relationshipGitopsOwner, kind, namespace, name, group],
  )
  const inherited = useResourceWithRelationships<any>(
    inheritedLookupRef ? kindToPluralWithGroup(inheritedLookupRef.kind, inheritedLookupRef.group ?? '') : '',
    inheritedLookupRef?.namespace ?? '',
    inheritedLookupRef?.name ?? '',
    inheritedLookupRef?.group,
    { cacheScope, apiBase },
  )
  const inheritedGitopsOwner = useMemo(
    () => (inheritedLookupRef ? gitOpsOwnerFromRelationships(inherited.data?.relationships) : null),
    [inheritedLookupRef, inherited.data?.relationships],
  )
  const relationshipHelmOwner = useMemo(
    () => (active ? nativeHelmOwnerFromRelationships(relationships, resource?.metadata?.namespace ?? namespace) : null),
    [active, relationships, resource?.metadata?.namespace, namespace],
  )
  const inheritedHelmOwner = useMemo(
    () =>
      inheritedLookupRef
        ? nativeHelmOwnerFromRelationships(
            inherited.data?.relationships,
            inherited.data?.resource?.metadata?.namespace ?? namespace,
          )
        : null,
    [inheritedLookupRef, inherited.data?.relationships, inherited.data?.resource?.metadata?.namespace, namespace],
  )

  const rawOwner = relationshipGitopsOwner ?? inheritedGitopsOwner
  const gitOpsSourceResource = relationshipGitopsOwner ? resource : inherited.data?.resource
  const helmOwner = relationshipHelmOwner ?? inheritedHelmOwner
  const helmSourceResource = relationshipHelmOwner ? resource : inherited.data?.resource

  const shouldResolveArgoNamespace = !manager && rawOwner?.tool === 'argocd' && !rawOwner.namespace
  const argoQuery = useResources<any>('applications', undefined, 'argoproj.io', {
    enabled: shouldResolveArgoNamespace,
    cacheScope,
    apiBase,
  })
  const argoApplications = argoQuery.data
  const owner = useMemo(() => manager ? rawOwner : resolveGitOpsOwner(rawOwner, argoApplications), [manager, rawOwner, argoApplications])

  const ownerGroup = owner ? gitOpsOwnerGroup(owner) : ''
  const shouldFetchOwner = Boolean(owner?.namespace)
  const ownerQuery = useResource<any>(
    shouldFetchOwner ? owner!.kind : '',
    owner?.namespace ?? '',
    owner?.name ?? '',
    ownerGroup,
    { enabled: shouldFetchOwner, cacheScope, apiBase },
  )
  const ownerObject = shouldFetchOwner ? ownerQuery.data : undefined

  const ownerStatus = useMemo(() => deriveGitOpsOwnerStatus(owner, ownerObject), [owner, ownerObject])
  const ownerSource = useMemo(
    () => manager ? null : describeGitOpsOwnerSource(rawOwner, gitOpsSourceResource),
    [manager, rawOwner, gitOpsSourceResource],
  )
  const helmSource = useMemo(() => manager ? null : describeHelmOwnerSource(helmOwner, helmSourceResource), [manager, helmOwner, helmSourceResource])

  return {
    manager,
    owner,
    rawOwner,
    ownerObject,
    ownerPending: Boolean(shouldFetchOwner && ownerQuery.isLoading && !ownerQuery.data),
    ownerVerified: Boolean(shouldFetchOwner && ownerQuery.data),
    ownerMatchedByName: Boolean(shouldResolveArgoNamespace && owner?.namespace),
    ownerStatus,
    ownerSource,
    helmOwner,
    helmSource,
    inheritedLookupRef,
    lookupPending: Boolean((inheritedLookupRef && inherited.isPending) || (shouldResolveArgoNamespace && argoQuery.isPending)),
    lookupError: Boolean(inheritedLookupRef && inherited.isError),
    relationshipsUnavailable: Boolean(inheritedLookupRef && inherited.data && !inherited.data.relationships),
  }
}

export function gitOpsOwnerGroup(owner: GitOpsOwnerRef): string {
  if (owner.tool === 'argocd') return 'argoproj.io'
  if (owner.kind === 'kustomizations') return 'kustomize.toolkit.fluxcd.io'
  return 'helm.toolkit.fluxcd.io'
}

/** The owner as the singular Kind + group the server's APIs take. */
export function gitOpsOwnerKindRef(owner: GitOpsOwnerRef): { kind: string; group: string } {
  if (owner.tool === 'argocd') return { kind: 'Application', group: 'argoproj.io' }
  if (owner.kind === 'kustomizations') return { kind: 'Kustomization', group: 'kustomize.toolkit.fluxcd.io' }
  return { kind: 'HelmRelease', group: 'helm.toolkit.fluxcd.io' }
}

function resolveGitOpsOwner(owner: GitOpsOwnerRef | null, argoApplications: any[] | undefined): GitOpsOwnerRef | null {
  if (!owner || owner.namespace || owner.tool !== 'argocd') return owner
  const matches = (argoApplications ?? []).filter((app) => app?.metadata?.name === owner.name)
  if (matches.length !== 1) return owner
  const namespace = matches[0]?.metadata?.namespace
  return namespace ? { ...owner, namespace } : owner
}

export function findInheritedGitOpsLookupRef(
  relationships: Relationships | undefined,
  directOwner: GitOpsOwnerRef | null,
  current: ResourceRef,
): ResourceRef | null {
  if (relationships?.ownership?.manager || directOwner) return null
  const inheritedManagerRefs = (relationships?.managedBy ?? []).filter(
    (ref) => !gitOpsOwnerFromRelationships({ managedBy: [ref] }) && !isNativeHelmManager(ref),
  )
  const candidates = [relationships?.deployment, ...inheritedManagerRefs, relationships?.owner].filter(
    Boolean,
  ) as ResourceRef[]

  return candidates.find((ref) => !isCurrentResource(ref, current)) ?? null
}

export function nativeHelmOwnerFromRelationships(
  relationships: Relationships | undefined,
  fallbackNamespace: string,
): HelmOwnerRef | null {
  const answer = relationships?.ownership?.manager
  const ref = answer ? answer.lead : relationships?.managedBy?.[0]
  if (!ref || !isNativeHelmManager(ref)) return null
  return {
    namespace: ref.namespace || fallbackNamespace,
    name: ref.name,
  }
}

function isCurrentResource(ref: ResourceRef, current: ResourceRef): boolean {
  return (
    kindToPluralWithGroup(ref.kind, ref.group ?? '') === kindToPluralWithGroup(current.kind, current.group ?? '') &&
    ref.namespace === current.namespace &&
    ref.name === current.name &&
    (ref.group ?? '') === (current.group ?? '')
  )
}

function isNativeHelmManager(ref: ResourceRef): boolean {
  return ref.kind === 'HelmRelease' && ref.group !== 'helm.toolkit.fluxcd.io'
}

export function describeGitOpsOwnerSource(owner: GitOpsOwnerRef | null, resource: any): string | null {
  if (!owner || !resource) return null
  const labels = resource.metadata?.labels ?? {}
  const annotations = resource.metadata?.annotations ?? {}

  if (owner.tool === 'fluxcd') {
    const nameKey = owner.kind === 'helmreleases' ? 'helm.toolkit.fluxcd.io/name' : 'kustomize.toolkit.fluxcd.io/name'
    const nsKey =
      owner.kind === 'helmreleases' ? 'helm.toolkit.fluxcd.io/namespace' : 'kustomize.toolkit.fluxcd.io/namespace'
    // Cite the origin labels only when they name the manager shown: labels a
    // controller copied from an ancestor's metadata name a different one.
    if (labels[nameKey] === owner.name && labels[nsKey] === owner.namespace) {
      return `${nameKey}=${labels[nameKey]}, ${nsKey}=${labels[nsKey]}`
    }
    return null
  }

  const trackingID = annotations['argocd.argoproj.io/tracking-id']
  if (trackingID) return `argocd.argoproj.io/tracking-id=${trackingID}`
  const argoInstance = labels['argocd.argoproj.io/instance']
  if (argoInstance) return `argocd.argoproj.io/instance=${argoInstance}`
  return null
}

function describeHelmOwnerSource(owner: HelmOwnerRef | null, resource: any): string | null {
  if (!owner || !resource) return null
  const annotations = resource.metadata?.annotations ?? {}
  const releaseName = annotations['meta.helm.sh/release-name']
  const releaseNamespace = annotations['meta.helm.sh/release-namespace']
  if (releaseName || releaseNamespace) {
    return `meta.helm.sh/release-name=${releaseName ?? ''}, meta.helm.sh/release-namespace=${releaseNamespace ?? ''}`
  }
  return null
}

function deriveGitOpsOwnerStatus(owner: GitOpsOwnerRef | null, resource: any): GitOpsStatus | null {
  if (!owner || !resource || !hasGitOpsStatusPayload(owner, resource)) return null
  return getGitOpsResourceStatus(owner.kind, resource)
}

function hasGitOpsStatusPayload(owner: GitOpsOwnerRef, resource: any): boolean {
  if (owner.kind === 'applications') {
    const status = resource.status ?? {}
    return Boolean(status.sync?.status || status.health?.status || status.operationState?.phase)
  }
  if (resource.spec?.suspend === true) return true
  return Array.isArray(resource.status?.conditions) && resource.status.conditions.length > 0
}
