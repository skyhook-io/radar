// GET /api/gitops/outside-changes/{kind}/{namespace}/{name}: fields of a Flux
// root's managed objects last written by a person's tool rather than Flux.

export type GitOpsOutsideOutcome = 'reverted' | 'reported' | 'stays' | 'may-overwrite' | 'ignored' | 'excluded' | 'opted-out' | 'unconfirmed' | 'suspended' | 'unknown'

export interface GitOpsOutsideRef {
  group: string
  kind: string
  namespace: string
  name: string
}

export interface GitOpsOutsideChange {
  manager: string
  tool: string
  operation: string
  time?: string
  paths: string[]
  morePaths: number
  // Current values for allowlisted scalar paths only (replicas, images,
  // resource requests and limits). managedFields carry no old value.
  values?: Record<string, string>
  outcome: GitOpsOutsideOutcome
  harmless: boolean
}

export interface GitOpsOutsideObject {
  ref: GitOpsOutsideRef
  changes: GitOpsOutsideChange[]
}

export interface GitOpsOutsideCoverage {
  listed: number
  // by: whose access was refused, the signed-in user's or Radar's own.
  denied?: { resource: string; namespace: string; by?: 'user' | 'radar' }[]
  // The LIST errored for a reason other than RBAC.
  failed?: { resource: string; namespace: string }[]
  skipped?: string[]
  notChecked?: string[]
  labelScan?: boolean
  // A Kustomization without a readable inventory: its members are unknown.
  noInventory?: boolean
  // The root applies to another cluster (spec.kubeConfig).
  remote?: boolean
  truncated?: boolean
  // Tree members a LIST on Flux's labels didn't return, so they weren't
  // checked; unlistedMore counts those past the server's cap.
  unlisted?: GitOpsOutsideRef[]
  unlistedMore?: number
  // The caller may not read some of the root's members.
  hiddenMembers?: boolean
  // Members' namespaces that --namespace-scope excludes.
  outsidePin?: string[]
}

export interface GitOpsOutsideChanges {
  root: GitOpsOutsideRef
  policy?: { tool: string; driftDetection?: string; suspended: boolean; interval?: string }
  count: number
  objects: GitOpsOutsideObject[]
  harmless: { tool: string; count: number }[]
  otherWriters: { manager: string; objects: number }[]
  driftEvents: { type: string; reason: string; message: string; count?: number; lastTimestamp: string }[]
  coverage: GitOpsOutsideCoverage
}
