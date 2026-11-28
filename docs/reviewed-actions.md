# Reviewed Resource Actions HTTP API

Radar serves three strictly disjoint reviewed action route pairs backed by one internal action catalog:

1. **Scalar workload reviewed routes** (`13` actions: `11` workload actions when `features.reviewedWorkloadActions: true`, plus `setPodTemplateLabel` when `features.reviewedRoutingActions: true` and `setContainerResources` when `features.reviewedContainerResources: true`):
   - `POST /api/workloads/{kind}/{namespace}/{name}/actions/preview`
   - `POST /api/workloads/{kind}/{namespace}/{name}/actions/execute`
   - `POST /api/workloads/{kind}/{namespace}/{name}/actions/access` *(when `features.reviewedActionAccess: true`; request `{"action":"<action>"}` → `{"access":"allowed"|"denied"|"unknown"}`, requires an authenticated human user)*
2. **Service routing reviewed routes** (`1` action, when `features.reviewedRoutingActions: true`):
   - `POST /api/services/{namespace}/{name}/actions/preview`
   - `POST /api/services/{namespace}/{name}/actions/execute`
   - `POST /api/services/{namespace}/{name}/actions/access` *(when `features.reviewedActionAccess: true`)*
3. **Typed group-qualified reviewed routes** (`3` actions, advertised in `reviewedActions.actions`):
   - `POST /api/resource-actions/{group}/{kind}/{namespace}/{name}/preview`
   - `POST /api/resource-actions/{group}/{kind}/{namespace}/{name}/execute`
   - `{group}` is required; use the literal `core` for the core API group (`""` in JSON).
   - Typed routes do not expose an `/access` endpoint; hosted clients keep typed-action reviewer eligibility conservatively `"unknown"` when no matching access endpoint exists.

## Capability Discovery

`GET /api/capabilities` publishes the legacy feature flags and the live reviewed-action catalog projection:

- `features.reviewedWorkloadActions` (`bool`): remains `true` for existing scalar clients.
- `features.reviewedRoutingActions` (`bool`): remains `true` for reviewed Deployment Pod-template label and Service selector label routes.
- `features.reviewedContainerResources` (`bool`): remains `true` for reviewed Deployment container CPU and memory changes.
- `features.reviewedActionAccess` (`bool`): `true` when Radar serves the caller RBAC preflight on `/api/workloads/{kind}/{namespace}/{name}/actions/access` and `/api/services/{namespace}/{name}/actions/access`.
- `reviewedActions` (`object`): computed from Radar's live review-capable registrations (currently `17` actions = `13` scalar + `1` Service routing + `3` typed; non-reviewed direct actions such as `batch/Job/suspend`, `batch/Job/resume`, and `external-secrets.io/ExternalSecret/refresh` are not advertised here):
  - `contractVersion` (`int`): current wire contract version (`1`).
  - `actions` (`string[]`): sorted list of supported concrete action IDs formatted as `<group>/<Kind>/<action>` (for example, `apps/Deployment/scale`, `apps/Deployment/setPodTemplateLabel`, `apps/Deployment/rollback`, `batch/CronJob/trigger`, `core/Pod/evict`, `core/Service/setServiceSelectorLabel`; `"core"` represents the core API group).

Clients such as Radar Hub intersect `reviewedActions` with their own trusted action definitions and policy, and fall back to `features.reviewedWorkloadActions` only for older Radar builds that omit `reviewedActions`.

Requests on these route pairs bind to the active cluster connection, respect `--namespace-scope`, cap bodies at 2048 bytes (`413`), and decode JSON strictly (`400` on unknown or duplicate keys, trailing tokens, `null` `parameters`, or unsupported fields). For in-cluster permissions, see [In-Cluster RBAC](in-cluster.md#rbac) and [Reviewed workload access](in-cluster.md#reviewed-workload-actions).

## Request Envelope

| Field | Preview | Execute | Notes |
|---|---|---|---|
| `action` | required | required | Action name from the tables below. |
| `parameters` | action-specific | action-specific | Strictly decoded JSON object of action arguments. Must be omitted when the action/stage accepts no arguments. |
| `requireUserIdentity` | optional | optional | Set `true` in hosted mode to require an authenticated human Kubernetes user before any cluster read or write. |
| `uid` | omit | required | Target `metadata.uid` returned by preview. Nonempty values are rejected on preview. |
| `reviewToken` | omit | required | Opaque review token returned by preview. Nonempty values are rejected on preview. |
| `expectedResourceVersion` | omit | optional | Exact `metadata.resourceVersion` from preview (also blocks status-only updates). Empty string or `null` is rejected. |

## Supported Scalar Actions (`/api/workloads/.../actions/{preview|execute}`)

| Action | Target kinds | Action IDs | Preview `parameters` | Execute `parameters` | Field |
|---|---|---|---|---|---|
| `scale` | `Deployment`, `StatefulSet`, `Rollout` (`argoproj.io`) | `apps/Deployment/scale`, `apps/StatefulSet/scale`, `argoproj.io/Rollout/scale` | `{"replicas": <0..10000>}` | `{"replicas": <0..10000>}` | `spec.replicas` |
| `pause` / `resume` | `Deployment` | `apps/Deployment/pause`, `apps/Deployment/resume` | omit | omit | `spec.paused` |
| `suspend` / `resume` | `CronJob` | `batch/CronJob/suspend`, `batch/CronJob/resume` | omit | omit | `spec.suspend` |
| `restart` | `Deployment`, `StatefulSet`, `DaemonSet`, `Rollout` (`argoproj.io`) | `apps/Deployment/restart`, `apps/StatefulSet/restart`, `apps/DaemonSet/restart`, `argoproj.io/Rollout/restart` | omit | `{"restartAt": "<preview.after>"}` | `spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]` (`spec.restartAt` on `Rollout`) |
| `setPodTemplateLabel` | `Deployment` *(when `features.reviewedRoutingActions: true`)* | `apps/Deployment/setPodTemplateLabel` | `{"labelKey": "<key>", "labelValue": "<value>"}` | `{"labelKey": "<key>", "labelValue": "<value>"}` | `spec.template.metadata.labels["<key>"]` |
| `setServiceSelectorLabel` | `Service` *(via `/api/services/...`)* | `core/Service/setServiceSelectorLabel` | `{"labelKey": "<key>", "labelValue": "<value>"}` | `{"labelKey": "<key>", "labelValue": "<value>"}` | `spec.selector["<key>"]` |
| `setContainerResources` | `Deployment` *(when `features.reviewedContainerResources: true`)* | `apps/Deployment/setContainerResources` | `{"container": "<name>", "resource": "cpu"\|"memory", "request"?: "<qty>", "limit"?: "<qty>"}` | same as preview | `spec.template.spec.containers[name="<name>"].resources` |

For label actions, an explicit empty string `""` is a valid Kubernetes label value (`null` is rejected), and other keys remain intact. For `setContainerResources`, omit `request` or `limit` to preserve the live setting (at least one must be provided; empty string or `null` is rejected).

## Supported Typed Actions (`/api/resource-actions/{group}/{kind}/{namespace}/{name}/{preview|execute}`)

| Action | Group / Kind | Action ID | Preview `parameters` | Execute `parameters` | Effect |
|---|---|---|---|---|---|
| `rollback` | `apps` / `Deployment` | `apps/Deployment/rollback` | `{"revision": <int64 >= 1>}` | `{"revision": <int64 >= 1>}` | Resolves an owned ReplicaSet for the selected historical revision, summarizes redacted `changedPaths`, patches the Deployment conditionally, and verifies stored template/annotations and advancing `generation`. |
| `trigger` | `batch` / `CronJob` | `batch/CronJob/trigger` | omit | `{"jobName": "<preview.change.jobName>"}` | Freezes one child Job name and payload digest, creates that named Job with provenance verification, and performs one read-only recovery lookup on ambiguous transport failures without sending a second write. |
| `evict` | `core` / `Pod` | `core/Pod/evict` | omit | omit | Verifies the Pod is controller-managed and eligible (refuses terminal, mirror, terminating, unmanaged, and `emptyDir` Pods), attaches optional observational PDB context, and submits a single `policy/v1` `pods/eviction` POST (`MaxRetries(0)`). |

No-argument stages (`pause`, `resume`, `suspend`, `restart` preview, `trigger` preview, and `evict` preview/execute) reject any `parameters` field (including `{}` and `null`).

### Typed Response Envelopes

- **Preview (`TypedReviewPreview`):** `{"actionId": "<id>", "target": {...}, "reviewToken": "<sha256-hex>", "change": {...}}`.
  - `target` carries `group` (`""` for core), `kind`, `namespace`, `name`, `uid`, `resourceVersion`, and `generation` (when present).
  - Hub Web never receives `reviewToken`; `@skyhook-io/k8s-ui` exposes the token-free projection `TypedReviewDetails` (`actionId`, `target`, `change`) and `isTypedReviewDetails`.
- **Execute (`TypedReviewExecuteResult`):** `{"actionId": "<id>", "target": {...}, "result": {...}}`.
  - `target` retains the verified pre-write source object (`resourceVersion` / `generation` just before mutation); post-write stored metadata lives in `result` (for example `DeploymentRollbackResult.resourceVersion` and `generation`; `DeploymentRollbackResult.revision` identifies the selected historical revision restored, while Kubernetes assigns the new active revision number separately).
  - For `core/Pod/evict`, `change.controller` is required on preview, `change.disruption` is omitted when PDB status was not checked or unavailable (never representing zero matching budgets), and `result` is `{"accepted": true}`. Eviction can interrupt the workload and its controller determines what happens next (for a Job-owned Pod, eviction can cause the Job to fail rather than creating a replacement); API acceptance is separate from Pod termination, replacement, or completion.

## Examples

### Scale (local preview and execute)

These examples work with default local auth. Hosted clients also include `"requireUserIdentity": true`.

Preview:

```bash
curl -X POST http://localhost:9280/api/workloads/Deployment/shop/checkout/actions/preview \
  -H 'Content-Type: application/json' \
  -d '{"action":"scale","parameters":{"replicas":5}}'
```

Execute (using `uid`, `reviewToken`, and optionally `resourceVersion` from the preview response):

```bash
curl -X POST http://localhost:9280/api/workloads/Deployment/shop/checkout/actions/execute \
  -H 'Content-Type: application/json' \
  -d '{"action":"scale","parameters":{"replicas":5},"uid":"<preview.uid>","reviewToken":"<preview.reviewToken>","expectedResourceVersion":"<preview.resourceVersion>"}'
```

### Restart

Preview omits `parameters` (`{"action":"restart"}`) and returns a UTC marker in `after`; execute echoes that exact value in `parameters`: `{"action":"restart","parameters":{"restartAt":"<preview.after>"},"uid":"<preview.uid>","reviewToken":"<preview.reviewToken>"}`.

### Pod Eviction (typed route)

Preview:

```bash
curl -X POST http://localhost:9280/api/resource-actions/core/Pod/shop/checkout-0/preview \
  -H 'Content-Type: application/json' \
  -d '{"action":"evict"}'
```

Execute:

```bash
curl -X POST http://localhost:9280/api/resource-actions/core/Pod/shop/checkout-0/execute \
  -H 'Content-Type: application/json' \
  -d '{"action":"evict","uid":"<preview.target.uid>","reviewToken":"<preview.reviewToken>"}'
```

## Identity, Freshness, and Outcomes

- **Preview is read-only:** Preview never writes to Kubernetes. Admission and write RBAC are evaluated at execute time. When relevant, consult `POST /api/gitops/write-evidence`; autoscalers or GitOps controllers may still reconcile over live changes.
- **Caller identity:** Requests run with the caller's live Kubernetes identity (impersonation or bearer token when auth is enabled). With `requireUserIdentity: true`, Radar rejects disabled auth, local/ServiceAccount/background principals, unverified identity headers, and tokenless user-token callers before any Kubernetes call (`403 workload_action_user_required`).
- **Freshness and staleness:** `reviewToken` is an opaque digest binding the proposal to the target's material state; it carries no permissions and is not an approval record. Clients that collect approvals should record the decision, reviewer, cluster, and exact request before dispatch. Without `expectedResourceVersion`, status-only updates between preview and execute's verified read are allowed; with `expectedResourceVersion`, any `resourceVersion` change returns `409 workload_changed`.
- **Write outcomes and preconditions:**
  - Scalar routes and Deployment rollback read the live target, validate preconditions, and send one versioned patch pinned to `metadata.uid` and `metadata.resourceVersion` without blind retries. For native `apps`/`batch` workloads, a successful change must advance an existing positive `generation`.
  - Pod eviction reads and verifies the live Pod, then submits a single `policy/v1` eviction POST (`MaxRetries(0)`) with both the mandatory Pod `uid` and the latest verified Pod `resourceVersion` in `deleteOptions.preconditions`. Kubernetes keeps the caller's `uid` precondition across eviction paths (rejecting a replaced Pod with `409 workload_changed`), whereas Kubernetes eviction storage can overwrite a caller-supplied `resourceVersion` precondition when evicting an unhealthy Pod allowed by a PDB, so same-UID writes between Radar's read and the eviction are not guaranteed to return `409` on every path. Node drain retains its existing separate eviction loop.
  - CronJob trigger validates the live CronJob and creates the named Job once; on ambiguous transport/5xx errors it performs at most one read-only provenance lookup (`batch/v1` Job `get`).

### Routing Evidence and Refusals

- **Deployment label (`setPodTemplateLabel`):** Checks the full Deployment selector, rejects paused Deployments and `pod-template-hash`, and lists namespace Services as the caller to report `deploymentServiceImpact` (`existingServiceSelectors`, `newServiceSelectors`). Radar refuses rollouts that would drop Pods from a currently matching Service (`409 routing_deployment_would_drop_services` with `affectedServices.count` and up to 10 sorted `names`) and rechecks at execute. Wait for new Pods to become Ready before changing a Service selector.
- **Service selector (`setServiceSelectorLabel`):** Only applies to non-ExternalName Services with an existing selector. Lists matching Pods and EndpointSlices as the caller (refusing incomplete lists above 500 matching objects or Services with >64 ports) and returns pre-write `routingImpact` (`publishedReadyPods`, `publishedOtherEndpointEntries`, `currentReadyPods`, `proposedReadyPods`, `addedReadyPods`, `removedReadyPods`, `namedTargetPorts`, `publishNotReadyAddresses`, `verifyEndpointSlices`). Radar refuses selectors matching zero Ready Pods (`409 routing_no_ready_pods`) or unresolved named target ports/protocols (`409 routing_action_not_applicable`), and invalidates the review if backing Pod or EndpointSlice membership changes (`409 routing_review_changed`). Pod and EndpointSlice membership can still change after the final evidence read. After execute, inspect `routingImpact.verifyEndpointSlices` to verify asynchronous EndpointSlice publication.

### Container Resource Semantics and Refusals

- **Sizing parameters (`setContainerResources`):** Targets one regular container and one dimension (`cpu` or `memory`), returning `container`, `resource`, and `before`/`after` pairs (`{"request": ..., "limit": ...}`, `null` when unset). CPU accepts cores and `m` down to 1m; memory accepts whole bytes and Kubernetes decimal/binary units (`500M`, `512Mi`). Supply positive plain decimal strings with at most nine fractional digits and no exponents; Radar normalizes equivalent values for review.
- **Preconditions and outcomes:** Setting a `limit` when no live request exists requires an explicit `request` (`409 resource_request_required`). Radar also refuses missing/init containers (`resource_container_missing`), `request > limit` (`resource_request_exceeds_limit`), conflicting Pod-level budgets (`resource_pod_budget`), unsupported live quantities (`resource_quantity_unsupported`), and paused Deployments (`workload_paused`). Execute uses a strategic merge patch for the named container and confirms the rest of `spec` is preserved (`workload_action_not_stored` otherwise). Preview reads only the Deployment and does not evaluate namespace quotas or admission policies; HPAs, VPAs, or GitOps controllers may still react to or override the change.

### Stable Error Codes (`pkg/resourceactions`) and Routing Refusals

| Status | `error_code` | Meaning |
|---|---|---|
| `400` | *(none)* / `routing_invalid_label` | Invalid path, malformed/non-strict JSON, invalid/unexpected `parameters`, unsupported action/kind, or Deployment selector mismatch. |
| `403` | `workload_action_user_required` / `routing_evidence_denied` | `requireUserIdentity: true` without an authenticated human Kubernetes user, or caller lacks RBAC to list routing evidence. |
| `404` | `workload_not_found` | Target resource does not exist (or Pod is already gone). |
| `404` | `rollback_revision_not_found` | Requested historical Deployment revision was not found on preview. |
| `409` | `workload_action_unchanged` | Target already has the reviewed value or template; no write was sent. |
| `409` | `workload_changed` / `routing_review_changed` | Target state, identity, version, proposal, or backing routing membership changed since preview (or Kubernetes rejected the write/eviction precondition with `409 Conflict`). |
| `409` | `workload_action_not_stored` | Kubernetes accepted the write but did not store the reviewed value, template, or provenance (or altered sibling labels). |
| `409` | `job_name_occupied` | Trigger Job name already exists from an unrelated Job; refresh preview for a new name. |
| `409` | `workload_terminating` / `workload_paused` / `pod_evict_not_applicable` / `restart_not_applicable` | Target state, controller ownership, local storage, or rollout strategy cannot accept the action. |
| `409` | `routing_no_ready_pods` / `routing_deployment_would_drop_services` / `routing_action_not_applicable` / `routing_evidence_incomplete` | Routing preconditions or evidence caps prevented preview or execute. |
| `429` | `pod_eviction_pdb_blocked` | Kubernetes temporarily refused eviction due to a PodDisruptionBudget (`DisruptionBudget` cause). |
| `429` | `pod_eviction_throttled` | Kubernetes API server temporarily throttled the eviction request (without a `DisruptionBudget` cause). |
| `502` / `504` | `workload_action_unconfirmed` | Write or eviction outcome is unknown (upstream failure, timeout, or non-advancing generation). Inspect the live resource before acting. |
