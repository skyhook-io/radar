import type { RadarUpgradeRequirement } from './fetch-error'

export type ImageSourceOrigin =
  | 'provenance'
  | 'oci-label'
  | 'label-schema'
  | 'pod-env'
  | 'image-env'
  | 'image-tag'

export type ImageSourceSuspect = 'may_be_inherited' | 'dirty_checkout' | 'unpaired' | 'no_build_timestamp'

/** Which rule flagged a fact as may_be_inherited. */
export type ImageSourceSuspectBecause =
  | 'provenance_differs'
  | 'label_older_than_image'
  | 'names_base_image'
  | (string & {})

export interface ImageSourceFact {
  value: string
  from: ImageSourceOrigin
  suspect?: ImageSourceSuspect
  /** Set with suspect "may_be_inherited" by a Radar that names the rule. */
  suspectBecause?: ImageSourceSuspectBecause
}

export type ImageSourceAlternativeField = 'repository' | 'revision'

export interface ImageSourceAlternative extends ImageSourceFact {
  field: ImageSourceAlternativeField
}

export interface ImageSourceEvidence {
  repository?: ImageSourceFact
  revision?: ImageSourceFact
  revisionCandidate?: ImageSourceFact
  alternatives?: ImageSourceAlternative[]
}

export type ImageSourceContainerKind = 'container' | 'sidecar' | 'init' | 'ephemeral'

export type ImageProvenanceStatus =
  | 'read'
  | 'none'
  | 'no_index'
  | 'unreadable'
  | 'not_checked'

export type ImageSourceUnknownReason =
  | 'no_source_metadata'
  | 'platform_unknown'
  | 'registry_auth_required'
  | 'registry_blocked'
  | 'registry_unavailable'
  | 'rate_limited'
  | 'image_not_found'
  | 'image_identity_unknown'
  | 'budget_exhausted'

export interface ImageSourceUnknown {
  reason: ImageSourceUnknownReason | (string & {})
}

export interface WorkloadImageSource {
  container: string
  kind: ImageSourceContainerKind
  image: string
  digest?: string
  platform?: string
  platformAssumed?: boolean
  pods: number
  newestPodAt?: string
  source: ImageSourceEvidence
  provenance: ImageProvenanceStatus
  unknown?: ImageSourceUnknown
  /** When this digest started running in the workload (RFC3339). Absent when
   *  not known, and from an older Radar. */
  runningSince?: string
  /** Where runningSince came from: a recorded running-code change (including
   *  non-approximate rebuilt ReplicaSet rows when the caller can get
   *  replicasets), or the creation of the digest-pinned, never-reused
   *  ReplicaSet that runs this digest. */
  runningSinceFrom?: 'recorded' | 'replicaset' | (string & {})
  /** What the container ran before, from that same recorded change (only with
   *  runningSinceFrom: 'recorded' and a single unambiguous old digest).
   *  revision and repository are present only when verified and different. */
  previous?: { revision?: string; repository?: string; image?: string; digest?: string }
}

/** The field manager that owns a container's image in the workload's template. */
export interface ImageSetBy {
  manager: string
}

export interface WorkloadSourceRef {
  group: string
  kind: string
  namespace: string
  name: string
}

export type DeploymentTool = 'argocd' | 'fluxcd'

export type DeploymentSyncStatus = 'Synced' | 'OutOfSync' | 'Reconciling' | (string & {})

export interface DeploymentSourceEntry {
  repoURL?: string
  path?: string
  chart?: string
  ref?: string
  appliedRef?: string
  revision?: string
  comparedRevision?: string
  targetRevision?: string
}

export interface WorkloadDeploymentSource {
  scope: 'manager'
  manager: WorkloadSourceRef
  tool: DeploymentTool | (string & {})
  syncStatus?: DeploymentSyncStatus
  sources: DeploymentSourceEntry[]
  syncedAt?: string
  sourceCurrent?: boolean
}

export type DeploymentUnknownReason =
  | 'no_manager'
  | 'no_manager_found'
  | 'manager_unknown'
  | 'manager_ambiguous'
  | 'manager_unreadable'
  | 'manager_unsupported'
  | 'manager_unavailable'

export interface WorkloadDeploymentUnknown {
  reason: DeploymentUnknownReason | (string & {})
  tool?: string
}

export interface WorkloadSourceResponse {
  workload: WorkloadSourceRef
  observedAt: string
  images: WorkloadImageSource[]
  deployment?: WorkloadDeploymentSource
  deploymentUnknown?: WorkloadDeploymentUnknown
  /** Containers and init containers declared in the workload's own Pod
   *  template. Image rows for other containers were added to the Pods by
   *  something else (a service-mesh injector). Absent when unreadable. */
  templateContainers?: string[]
  /** Who owns each regular container's image in the workload's template now,
   *  keyed by container (init containers and native sidecars are not included).
   *  Captured from managedFields in the informer cache. Absent when unavailable
   *  or from an older Radar. */
  imageSetBy?: Record<string, ImageSetBy>
}

export type WorkloadSourceState =
  | { status: 'loading' }
  | { status: 'error'; message: string; onRetry?: () => void }
  | { status: 'unsupported'; upgrade?: RadarUpgradeRequirement }
  | { status: 'ready'; data: WorkloadSourceResponse; refreshError?: string; onRetry?: () => void }
