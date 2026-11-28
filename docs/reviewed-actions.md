# Reviewed Workload Actions HTTP API

When `GET /api/capabilities` reports `features.reviewedWorkloadActions: true`, clients can preview and execute bounded workload changes through:

- `POST /api/workloads/{kind}/{namespace}/{name}/actions/preview`
- `POST /api/workloads/{kind}/{namespace}/{name}/actions/execute`

## Capability Discovery

`GET /api/capabilities` publishes both the legacy feature flag and the live reviewed-action catalog projection:

- `features.reviewedWorkloadActions` (`bool`): remains `true` for existing clients.
- `reviewedActions` (`object`): computed from Radar's live review-capable registrations:
  - `contractVersion` (`int`): current wire contract version (`1`).
  - `actions` (`string[]`): sorted list of supported concrete action IDs formatted as `<group>/<Kind>/<action>` (for example, `apps/Deployment/scale`, `argoproj.io/Rollout/restart`, `batch/CronJob/suspend`; `"core"` represents the core API group).

Clients such as Radar Hub intersect `reviewedActions` with their own trusted action definitions and policy, and fall back to `features.reviewedWorkloadActions` only for older Radar builds that omit `reviewedActions`.

Requests bind to the active cluster connection, respect `--namespace-scope`, cap bodies at 2048 bytes (`413`), and decode JSON strictly (`400` on unknown or duplicate keys, trailing tokens, `null` `parameters`, or unsupported fields). For in-cluster permissions, see [In-Cluster RBAC](in-cluster.md#rbac) and [Reviewed workload access](in-cluster.md#reviewed-workload-actions).

## Request Envelope

| Field | Preview | Execute | Notes |
|---|---|---|---|
| `action` | required | required | Action name from the table below. |
| `parameters` | action-specific | action-specific | Strictly decoded JSON object of action arguments. Must be omitted when the action/stage accepts no arguments. |
| `requireUserIdentity` | optional | optional | Set `true` in hosted mode to require an authenticated human Kubernetes user before any cluster read or write. |
| `uid` | omit | required | Target `metadata.uid` returned by preview. Nonempty values are rejected on preview. |
| `reviewToken` | omit | required | Opaque review token returned by preview. Nonempty values are rejected on preview. |
| `expectedResourceVersion` | omit | optional | Exact `metadata.resourceVersion` from preview (also blocks status-only updates). Empty string or `null` is rejected. |

## Supported Actions

| Action | Target kinds | Action IDs | Preview `parameters` | Execute `parameters` | Field |
|---|---|---|---|---|---|
| `scale` | `Deployment`, `StatefulSet`, `Rollout` (`argoproj.io`) | `apps/Deployment/scale`, `apps/StatefulSet/scale`, `argoproj.io/Rollout/scale` | `{"replicas": <0..10000>}` | `{"replicas": <0..10000>}` | `spec.replicas` |
| `pause` / `resume` | `Deployment` | `apps/Deployment/pause`, `apps/Deployment/resume` | omit | omit | `spec.paused` |
| `suspend` / `resume` | `CronJob` | `batch/CronJob/suspend`, `batch/CronJob/resume` | omit | omit | `spec.suspend` |
| `restart` | `Deployment`, `StatefulSet`, `DaemonSet`, `Rollout` (`argoproj.io`) | `apps/Deployment/restart`, `apps/StatefulSet/restart`, `apps/DaemonSet/restart`, `argoproj.io/Rollout/restart` | omit | `{"restartAt": "<preview.after>"}` | `spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]` (`spec.restartAt` on `Rollout`) |

No-argument stages (`pause`, `resume`, `suspend`, and `restart` preview) reject any `parameters` field (including `{}` and `null`).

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

## Identity, Freshness, and Outcomes

- **Preview is read-only:** Preview never writes to Kubernetes. It returns the target identity, `field`, `before` (`null` when `spec.replicas` is unset), `after`, `effect`, `uid`, `resourceVersion`, `generation` (when present), and an opaque `reviewToken`. Admission and write RBAC are evaluated at execute time. When relevant, consult `POST /api/gitops/write-evidence`; autoscalers or GitOps controllers may still reconcile over live changes.
- **Caller identity:** Requests run with the caller's live Kubernetes identity (impersonation or bearer token when auth is enabled). With `requireUserIdentity: true`, Radar rejects disabled auth, local/ServiceAccount/background principals, unverified identity headers, and tokenless user-token callers before any Kubernetes call (`403 workload_action_user_required`).
- **Freshness and staleness:** `reviewToken` is an opaque digest binding the proposal to the target's material state; it carries no permissions and is not an approval record. Clients that collect approvals should record the decision, reviewer, cluster, and exact request before dispatch. Without `expectedResourceVersion`, status-only updates between preview and execute are allowed; with it, any `resourceVersion` change returns `409 workload_changed`.
- **Write outcomes:** Execute reads the live target, validates preconditions, and sends one versioned merge patch pinned to `metadata.uid` and `metadata.resourceVersion` without blind retries. For native `apps`/`batch` workloads, a successful change must advance an existing positive `generation`.

### Important Error Codes

| Status | `error_code` | Meaning |
|---|---|---|
| `400` | *(none)* | Invalid path, malformed/non-strict JSON, invalid/unexpected `parameters`, or unsupported action/kind. |
| `403` | `workload_action_user_required` | `requireUserIdentity: true` without an authenticated human Kubernetes user. |
| `404` | `workload_not_found` | Target resource does not exist. |
| `409` | `workload_action_unchanged` | Target already has the reviewed value; no write was sent. |
| `409` | `workload_changed` | Target state, identity, version, or proposal changed since preview (or API server conflict). |
| `409` | `workload_action_not_stored` | Kubernetes accepted the patch but did not store the reviewed value. |
| `409` | `workload_terminating` / `workload_paused` / `restart_not_applicable` | Target state or rollout strategy cannot accept the action. |
| `502` / `504` | `workload_action_unconfirmed` | Write outcome is unknown (upstream failure, timeout, or non-advancing generation). Inspect the live resource before acting. |
