# Resource action API

Radar uses one API for previewing a Kubernetes action, checking the caller's permissions, and applying the previewed change. Hub can use it for actions proposed by an agent and approved by a person. Radar UI and MCP choose which actions to expose.

| Endpoint | Purpose |
|---|---|
| `POST /api/resource-actions/access` | Check the current caller's Kubernetes permissions for a particular action and target. Returns `{actionId, access}`, with `allowed`, `denied`, or `unknown`. |
| `POST /api/resource-actions/preview` | Read the target and prepare the exact change. Returns `{actionId, target, parameters?, previewToken, change}`. |
| `POST /api/resource-actions/execute` | Apply the previewed change as the current caller. Returns `{actionId, target, outcome, result}`. |

## Capability discovery

`GET /api/capabilities` publishes `features.resourceActions` for the endpoint family and `reviewedActions: {contractVersion, actions}` for the installed handlers. IDs use `<group>/<Kind>/<action>`, such as `apps/Deployment/scale` and `core/Pod/evict`. The capability describes agent support. The access endpoint checks one caller's permissions on one target. Kubernetes enforces permissions on each actual preview or write.

## Request and response

All three endpoints use the same request fields.

| Field | Meaning |
|---|---|
| `actionId` | Required. Selects the operation and the target API group and kind. |
| `target` | Required. Supply `name`, plus `namespace` for a namespaced action. Omit `namespace` for cluster-scoped actions. |
| `parameters` | Action-specific object. On execute, send the exact `parameters` returned by preview. Omit it for stages with no arguments. |
| `requireUserIdentity` | Optional. Hosted clients set it to `true` to require an authenticated human Kubernetes user. |
| `review` | Required on execute. Copy `target.uid` to `review.uid` and `previewToken` to `review.token`. Set `review.resourceVersion` to require the exact preview version, including status changes. Omit `review` on preview and access. |

The response target includes the resolved group, kind, name, namespace when applicable, UID, resource version, and generation when available. Execute responses identify the pre-write target. The result gives post-write details when applicable. The preview token binds the change to observed state. Hub authorizes the human decision and Kubernetes authorizes operations under the caller's identity.

Requests use the bound cluster connection and namespace scope. JSON inputs reject unknown and duplicate fields and request bodies over 2048 bytes return 413. Clients accept new descriptive response fields and validate the fields needed for the requested action. See [in-cluster RBAC](in-cluster.md#rbac) for caller authentication.

## Actions and outcomes

| Action | Supported targets | Preview input | Verified outcome |
|---|---|---|---|
| Scale | Deployment, StatefulSet, Argo Rollout | `{replicas}`, 0 through 10,000 | `stored` |
| Restart | Deployment, StatefulSet, DaemonSet, Argo Rollout | Omit parameters. Radar returns `restartAt` for execute. | `stored` |
| Pause or resume rollout | Deployment | Omit parameters | `stored` |
| Suspend or resume schedule | CronJob | Omit parameters | `stored` |
| Roll back | Deployment | `{revision}` | `stored` with the verified template digest and stored version. |
| Run now | CronJob | Omit parameters. Radar returns the exact `jobName` for execute. | `created` with verified child Job identity and provenance. A receipt can indicate recovery of an earlier create. |
| Evict | Pod | Omit parameters | `accepted` when Kubernetes accepts the eviction. Pod termination and replacement have their own lifecycle. |

For field changes, `change` includes `field`, `before`, and `after`. Execute confirms the stored resource version and generation in `result`. Rollback previews show bounded, redacted paths. CronJob execute uses the preview's fixed name and can look up provenance after an ambiguous create without sending a second write. Pod eviction uses a single eviction request pinned to the verified UID and submits the latest verified resource version. Kubernetes can replace the RV precondition in some PDB paths. The preview reports disruption budget context when available.

### Scale example

Preview locally:

```bash
curl -X POST http://localhost:9280/api/resource-actions/preview \
  -H 'Content-Type: application/json' \
  -d '{"actionId":"apps/Deployment/scale","target":{"namespace":"shop","name":"checkout"},"parameters":{"replicas":5}}'
```

Execute using the preview's values:

```bash
curl -X POST http://localhost:9280/api/resource-actions/execute \
  -H 'Content-Type: application/json' \
  -d '{"actionId":"apps/Deployment/scale","target":{"namespace":"shop","name":"checkout"},"parameters":{"replicas":5},"review":{"uid":"<preview.target.uid>","token":"<preview.previewToken>","resourceVersion":"<preview.target.resourceVersion>"}}'
```

## Stable error codes

| Status | `error_code` | Meaning |
|---|---|---|
| `400` | *(none)* | Invalid action ID, target, parameters, or request body. |
| `403` | `workload_action_user_required` | `requireUserIdentity: true` without an authenticated human Kubernetes user. |
| `404` | `workload_not_found` | Target resource does not exist (or Pod is already gone). |
| `404` | `rollback_revision_not_found` | Requested historical Deployment revision was not found on preview. |
| `409` | `workload_action_unchanged` | Target already has the reviewed value or template; no write was sent. |
| `409` | `workload_changed` | Target state, identity, version, or proposal changed since preview (or Kubernetes rejected the write/eviction precondition with `409 Conflict`). |
| `409` | `workload_action_not_stored` | Kubernetes accepted the write but did not store the reviewed value, template, or provenance. |
| `409` | `job_name_occupied` | Trigger Job name already exists from an unrelated Job; refresh preview for a new name. |
| `409` | `workload_terminating` / `workload_paused` / `pod_evict_not_applicable` / `restart_not_applicable` | Target state, controller ownership, local storage, or rollout strategy cannot accept the action. |
| `429` | `pod_eviction_pdb_blocked` | Kubernetes temporarily refused eviction due to a PodDisruptionBudget (`DisruptionBudget` cause). |
| `429` | `pod_eviction_throttled` | Kubernetes API server temporarily throttled the eviction request (without a `DisruptionBudget` cause). |
| `502` / `504` | `workload_action_unconfirmed` | Write or eviction outcome is unknown (upstream failure, timeout, or non-advancing generation). Inspect the live resource before acting. |
