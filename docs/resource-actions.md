# Resource Actions API

Radar exposes one generic, reviewed resource-action API alongside its frozen legacy per-action routes. The generic API puts the action identity in the URL path, the target in the request body, and links preview to execute through a copy-through `fromPreview` block carrying a canonical `v1:sha256:` digest and per-object write preconditions.

## Endpoints

| Endpoint | Purpose |
| --- | --- |
| `GET /api/resource-actions` | Static, caller-independent catalog of reviewable actions with closed JSON Schema parameter definitions (`contractVersion: 1`). |
| `POST /api/resource-actions/{group}/{kind}/{verb}/access` | Advisory `SelfSubjectAccessReview` check for the current caller's Kubernetes permissions (`{"target":{...}}` -> `{"access":"allowed"|"denied"|"unknown"}`). |
| `POST /api/resource-actions/{group}/{kind}/{verb}/preview` | Read-only preparation of the exact change, redacted deltas/detail, warnings, facts, and opaque copy-through `fromPreview`. |
| `POST /api/resource-actions/{group}/{kind}/{verb}/execute` | Re-validates `fromPreview` under the acting caller, enforces atomic write preconditions, and dispatches the write (`200` `applied`/`noop` with `effects`, or `202` `accepted`). |
| `POST /api/resource-actions/{group}/{kind}/{verb}/observe` | Read-only inspection of attempt-specific dispatch evidence (`{"executionId","dispatch":{"state","terminal"}}`) for actions with `observe: true`. |

- `{group}` uses the literal `core` for the core API group (`""`), e.g. `/api/resource-actions/core/Pod/evict/preview`.
- Request bodies are strictly decoded (closed schemas): unknown fields, duplicate keys, `null` bodies, and trailing tokens are rejected with `400 invalid_request`. `fromPreview.preconditions` entries are opaque JSON objects to clients and strictly parsed inside Radar.
- `target` carries `{namespace?, name}`. `namespace` is required for namespaced actions and rejected for cluster-scoped actions. Group, kind, and `apiVersion` never appear in the request target body.
- `facts` entries use `{"state":"known","value":...}` (with literal `value: null` for known absence) or `{"state":"incomplete","reason":"..."}` (no `value` field).
- `GET /api/capabilities` advertises `features.resourceActions: true` and `reviewedActions: {contractVersion: 1, actions: [...]}`.

## Caller Identity and Authorization

- Every preview, access, observe, and execute call runs under the caller's request-bound cluster connection (`X-Radar-Connection`) and Kubernetes identity. Radar never falls back to its own ServiceAccount to satisfy a denied read or write.
- Read-only stages (`access`, `preview`, `observe`) may run under an authorized read-only background identity (such as `radar:ai:*` / `radar:system:*`) subject to that identity's own Kubernetes RBAC.
- `execute` requires an acting human identity whenever Radar runs with authentication enabled, in cloud mode, over a configured cloud tunnel, or on a request carrying the trusted tunnel marker — enforced server-side with `401`/`403 identity_required`, without relying on a request flag.
- `preview` echoes `previewedAs` and fresh execute responses (`200 applied`/`noop` with `effects`, and `202 accepted` without `effects`) echo `executedAs` (`{user, groups}`). In auth-disabled mode, Radar reports the request-local label `local-kubeconfig` (kubeconfig mode) or `in-cluster-serviceaccount` (in-cluster mode) rather than fabricating a Kubernetes username.
- Recovered replay responses (`applied` recovered from a native restart marker or deterministic CronJob Job) and matching duplicate `AlreadyExists` Job receipts omit `executedAs` because Kubernetes attempt markers do not record which principal originally dispatched the write.
- Replay recovery is scoped to the action and target while matching `(actionId, targetUID, digest)` evidence survives; Hub owns global execution ID uniqueness and durable attempt records.

## Canonical Digest (v1) and Redaction

The preview digest has format `v1:sha256:<64-lowercase-hex>` over the deterministic canonical JSON of `DigestInput`:

- Included: digest version (`1`), `actionId`, `actionVersion`, target `(group, kind, namespace?, name, uid, apiVersion)`, normalized `parameters`, normalized `changes`, and any resolved lookup inputs that change what gets written, rolled out, or how disruption safety applies (e.g. rollback ReplicaSet UID, exact unstructured live/target templates and non-kept annotations, CronJob `spec.jobTemplate`, Pod eviction controller identity/`phase`/`bypassesPdb`, and for restarts: canonical SHA-256 of the live pod template — failing closed if missing or empty — material replica count except DaemonSet, full native `spec.strategy`/`spec.updateStrategy`, relevant `spec.paused`, old restart marker/cutoff, and for `spec.workloadRef` Rollouts the referenced workload identity/UID, `spec.workloadRef`, and referenced pod template hash).
- Excluded: `resourceVersion`, `facts`, `warnings`, display strings (`summary`, `message`), caller identity, and execute-time one-off values (generated restart timestamps, derived Job names, `executionId`).
- Normalization rules:
  - Object keys are sorted lexicographically by UTF-8 byte order; arrays preserve element order.
  - Integer-valued numbers encode in base-10 without fractional or exponent parts; non-integer finite floats use shortest round-trip decimal formatting (`NaN`/`Inf` rejected).
  - Strings use standard JSON escaping with HTML escaping disabled (`<`, `>`, `&` unescaped).
  - Explicit `null` values encode as `null` while absent optional struct fields are omitted, distinguishing `null` from omitted.
  - Omitted booleans (`spec.paused`, `spec.suspend`) normalize to `false` for intent; omitted `spec.replicas` normalizes to `1` for intent. All seven scalar actions use fresh `metadata.uid` + `metadata.resourceVersion` merge patches.
- Redaction by omission: raw pod templates, secret/env values, arbitrary annotation values, and per-value hashes/lengths are omitted from public `changes`, `detail`, errors, and logs. Rollback previews surface only bounded structural sections, container image transitions, and changed annotation keys.
- Golden digest vectors and consumer wire fixtures live in `pkg/resourceactions/testdata/`.

## Error Envelope and Dispatch Semantics

Every error from `/api/resource-actions/...` returns:

```json
{
  "code": "...",
  "message": "...",
  "retry": "none | later | reapprove",
  "executionId": "...",
  "dispatch": "not_dispatched | unknown | applied"
}
```

| HTTP | `code` | `retry` | `dispatch` |
| --- | --- | --- | --- |
| 400 | `invalid_request`, `preview_required` | `none` | `not_dispatched` |
| 401/403 | `identity_required`, `forbidden` | `none` | `not_dispatched` |
| 404 | `action_not_found`, `target_not_found` | `none` | `not_dispatched` |
| 409 | `invalid_request` (changed `X-Radar-Connection` on `access`/`preview`/`observe`; reload guidance) | `none` | `not_dispatched` |
| 409 | `preview_mismatch`, `target_replaced`, `action_version_mismatch`, `api_version_unavailable` | `reapprove` | `not_dispatched` |
| 409 | `execution_conflict` | `none` | `not_dispatched` |
| 422 | `action_not_applicable` | `none` | `not_dispatched` |
| 429/503 | `temporarily_unavailable` | `later` | `not_dispatched` |
| 503 | `dispatch_unknown` | `none` | `unknown` |

`retry: later` is never emitted when the primary write's outcome is unknown; the sole post-POST `429 temporarily_unavailable` (`dispatch: not_dispatched`, `retry: later`) case is `core/Pod/evict` when Kubernetes explicitly returns HTTP 429 with a `policy/v1` `DisruptionBudget` status cause (Radar never automatically retries this write; see the `core/Pod/evict` guarantee below for the unhealthy-Pod `DisruptionTarget` status caveat). A successful Kubernetes API response that does not confirm the expected stored values (for example, when admission mutates or strips the change, or an eviction 2xx response does not decode to `Status{status: "Success"}`) is reported as `503 dispatch_unknown` (`dispatch: unknown`, `retry: none`).

## Observe Semantics (v1)

- `/observe` is a read-only check for actions with `observe: true` and emits `dispatch.state` values `"landed"` or `"unknown"` only (v1 has no `"accepted"` observe state).
- An error returned by `/observe` sets `dispatch: "not_dispatched"` about **that read-only `/observe` request itself**; callers must not infer from an `/observe` error that the original `/execute` write was not dispatched or failed.
- v1 `/observe` only observes attempts created for the current `actionVersion` (mismatched `fromPreview.actionVersion` returns `409 action_version_mismatch`).
- Absent evidence (`"unknown"`) never implies that the original write failed:
  - Native restarts (`apps/Deployment/restart`, `apps/StatefulSet/restart`, `apps/DaemonSet/restart`): the target workload's pod-template annotations are the sole evidence carrier. If the target is missing or replaced with a different UID, `/observe` returns terminal unknown (`{"state":"unknown","terminal":true}`) so callers stop polling; an absent or overwritten marker on the same-UID target returns non-terminal unknown (`{"state":"unknown","terminal":false}`).
  - `batch/CronJob/trigger`: `/observe` checks the deterministic `batch/v1` Job independently of the source CronJob. Deleting or replacing the source CronJob does not prevent observing matching Job evidence (`landed`), and a missing Job returns non-terminal unknown (`{"state":"unknown","terminal":false}`).

For RV-guarded writes (`resource_version` strategy), `/execute` validates the `fromPreview` envelope (`uid`, `actionVersion`, `apiVersion`, canonical target), prepares against the live object, verifies `uid` and digest, and dispatches with the **fresh** prepared `metadata.uid` + `metadata.resourceVersion` guard (not the old preview-time RV). On a definitive Kubernetes `409 Conflict`, Radar re-checks replay evidence and re-prepares once (with a fixed execute timestamp):

- If the live `resourceVersion` did not advance (`latestRV == sentRV`), the `409` did not come from an etcd RV mismatch (e.g. an admission webhook `409`); Radar does **not** retry and returns `422 action_not_applicable` (`retry: none`, `dispatch: not_dispatched`). (Assumes standard Kubernetes linearizable quorum `GetOptions{}` reads.)
- If `uid` changed -> `409 target_replaced` (`retry: reapprove`); if digest changed -> `409 preview_mismatch` (`retry: reapprove`); no retry.
- If `latestRV != sentRV` and `uid` + digest still match, Radar retries the write **at most once** using the newly prepared guard. A second guarded conflict returns `503 temporarily_unavailable` (`dispatch: not_dispatched`, `retry: later`).
- Non-RV-guarded writes (`core/Pod/evict`, `batch/CronJob/trigger`), validation/admission refusals (`422`/`400`), and `5xx`/transport/unconfirmed results (`dispatch_unknown`) never retry.

## Per-Action Guarantee Sheet

| Action ID | Object and Write | Guard | Evidence and Observe | No-op and Outcome |
| --- | --- | --- | --- | --- |
| `apps/Deployment/scale` | PATCH Deployment `spec.replicas` | Fresh UID + RV merge patch (`metadata.uid` + `metadata.resourceVersion`), with at most one bounded retry on proven RV conflict. | No attempt marker. `observe: false`. | Equal desired count -> `200 noop` (no write). Verified stored count -> `200 applied`. |
| `apps/StatefulSet/scale` | PATCH StatefulSet `spec.replicas` | Fresh UID + RV merge patch, with at most one bounded retry on proven RV conflict. | No attempt marker. `observe: false`. | Equal desired count -> `200 noop`. Verified stored count -> `200 applied`. |
| `argoproj.io/Rollout/scale` | PATCH Rollout `spec.replicas` (discovered served Rollout GVR; missing CRD returns `409 api_version_unavailable`) | Fresh UID + RV merge patch, with at most one bounded retry on proven RV conflict. | No attempt marker. `observe: false`. | Equal desired count -> `200 noop`. Verified stored count -> `200 applied`. |
| `apps/Deployment/pause` | PATCH Deployment `spec.paused=true` | Fresh UID + RV merge patch, with at most one bounded retry on proven RV conflict. | No attempt marker. `observe: false`. | Already paused -> `200 noop`. Verified paused -> `200 applied`. |
| `apps/Deployment/resume` | PATCH Deployment `spec.paused=false` | Fresh UID + RV merge patch, with at most one bounded retry on proven RV conflict. | No attempt marker. `observe: false`. | Already unpaused -> `200 noop`. Verified unpaused (including omitted `spec.paused`) -> `200 applied`. |
| `batch/CronJob/suspend` | PATCH CronJob `spec.suspend=true` | Fresh UID + RV merge patch, with at most one bounded retry on proven RV conflict. | No attempt marker. `observe: false`. | Already suspended -> `200 noop`. Verified suspended -> `200 applied`. |
| `batch/CronJob/resume` | PATCH CronJob `spec.suspend=false` | Fresh UID + RV merge patch, with at most one bounded retry on proven RV conflict. | No attempt marker. `observe: false`. | Already unsuspended -> `200 noop`. Verified unsuspended -> `200 applied`. |
| `apps/Deployment/restart` | PATCH pod-template `kubectl.kubernetes.io/restartedAt` plus attempt markers on Deployment | Fresh UID + RV merge patch, with at most one bounded retry on proven RV conflict (fixed execute timestamp). Digest covers canonical pod template hash, normalized `spec.replicas`, full `spec.strategy`, `spec.paused`, and prior restart marker. Checks termination and pause. | `radar.skyhook.io/execution-id` + `radar.skyhook.io/action-provenance` on pod-template annotations. `observe: true`. Replay checks marker before preparing; missing or different-UID target returns terminal `unknown` on `/observe` (and `target_not_found`/`target_replaced` on `/execute`); overwritten/absent marker on same UID returns non-terminal `unknown`. | Fresh restart writes; verified marker -> `200 applied`. Matching replay -> `200 applied` without another write. |
| `apps/StatefulSet/restart` | PATCH pod-template restart timestamp + attempt markers on StatefulSet | Fresh UID + RV merge patch, with at most one bounded retry on proven RV conflict (fixed execute timestamp). Digest covers canonical pod template hash, normalized `spec.replicas`, full `spec.updateStrategy`, and prior restart marker. Checks termination, `OnDelete`, and positive partition. | Same pod-template marker, provenance, and terminal/non-terminal `/observe` rules. `observe: true`. | Fresh restart writes; verified marker -> `200 applied`. Matching replay -> `200 applied`. |
| `apps/DaemonSet/restart` | PATCH pod-template restart timestamp + attempt markers on DaemonSet | Fresh UID + RV merge patch, with at most one bounded retry on proven RV conflict (fixed execute timestamp). Digest covers canonical pod template hash, full `spec.updateStrategy`, and prior restart marker (no replica count). Checks termination and `OnDelete`. | Same pod-template marker, provenance, and terminal/non-terminal `/observe` rules. `observe: true`. | Fresh restart writes; verified marker -> `200 applied`. Matching replay -> `200 applied`. |
| `argoproj.io/Rollout/restart` | PATCH only `spec.restartAt` on Rollout (discovered served Rollout GVR; missing CRD returns `409 api_version_unavailable`) | Fresh UID + RV merge patch, with at most one bounded retry on proven RV conflict (fixed execute timestamp). Digest covers canonical pod template hash, normalized `spec.replicas`, full `spec.strategy`, `spec.paused`, and prior cutoff. When `spec.workloadRef` is set (`Deployment`, `ReplicaSet`, or `PodTemplate`), the referenced workload is read under the caller-bound client in the same namespace (and checked by `/access`); malformed, forbidden, missing, or unsupported refs fail closed. Cross-object limit: the referenced template is checked during prepare and rechecked on retry, while the atomic execution guard covers only the Rollout write, not the referenced object. | No attempt marker (a pod-template annotation would change the template hash and trigger a new canary). `observe: false`. | Existing cutoff at least as recent is labeled as a no-op in preview and returns `200 noop`. Verified stored cutoff -> `200 applied`. |
| `apps/Deployment/rollback` | JSON Patch Deployment `spec.template` (`replace`) and merged annotations (`add`) from selected owned ReplicaSet (no write to ReplicaSet) | Fresh `/metadata/resourceVersion` + `/metadata/uid` `replace` ops on Deployment (no RFC 6902 `test` ops), with at most one bounded retry on proven RV conflict. Resolves revision to the same ReplicaSet UID and canonical unstructured template/annotations; uses the exact digested template. | No attempt marker. `observe: false`. | Matching deployable template -> `200 noop` (skips metadata-only rollback). Verified stored template and non-kept annotations -> `200 applied`. |
| `batch/CronJob/trigger` | CREATE `batch/v1` Job from the checked CronJob `spec.jobTemplate` | Atomic Create on deterministic Job name derived from `(namespace, cronJobName, executionId)`. Source CronJob UID (`uid_only` guard, ignoring status-only RV churn) and checked template are bound to the digest and verified before Create (cross-object check and create are not atomic together). | Deterministic Job name + controller `ownerReferences` + `radar.skyhook.io/execution-id` + `radar.skyhook.io/action-provenance`. Verification checks matching provenance metadata only (it does not verify the stored Job spec). Replay and `observe: true` inspect the Job independently of the CronJob, recovering receipts even after source edits/deletion. `/access` checks `cronjobs get`, `jobs get`, and `jobs create`. | No ordinary no-op. Fresh Create -> `200 applied` with `executedAs`. Matching replay or `AlreadyExists` duplicate receipt -> unattributed `200 applied` (omits `executedAs`). |
| `core/Pod/evict` | POST Pod `eviction` subresource (`policy/v1`) once with client retries disabled (`MaxRetries(0)`) and verified `Status{status: "Success"}` decoding; Radar never automatically retries this write | Atomic Pod UID precondition (`deleteOptions.preconditions.uid`) and API-enforced PodDisruptionBudgets. The preview digest also binds `phase` and `bypassesPdb` so a `Pending -> Running` (or other phase) transition detected at execute fails pre-dispatch with `409 preview_mismatch` (`retry: reapprove`), without implying that Pod phase is atomically guarded on the eviction POST itself. | No attempt marker. `observe: false`. Pre-dispatch identity/permission denials stay `identity_required`/`forbidden`. Post-POST, only HTTP `429` with a `policy/v1` `DisruptionBudget` cause maps to `429 temporarily_unavailable` (`dispatch: not_dispatched`, `retry: later`) for the eviction itself (caveat below); all other post-POST failures — `401`, `403` (with or without `DisruptionBudget` cause), generic `429`, `409`, `5xx`, transport loss, and empty/unreadable/non-`Success` 2xx receipts — map to `503 dispatch_unknown` (`dispatch: unknown`, `retry: none`). | Confirmed `Status{status: "Success"}` eviction POST -> `202 accepted` with `executedAs` (no `effects`). |

### Pod Eviction Error Classification and Caveats

- **Single attempt, no automatic retries**: `core/Pod/evict` sends at most one `policy/v1` eviction `POST` with `MaxRetries(0)` and never retries automatically on `429` or any other failure. Callers receive `202 accepted` (with `executedAs`, without `effects`) only when the 2xx response decodes to `metav1.Status` with `status: "Success"`.
- **Pre-dispatch vs. post-POST failures**: Radar's positively identified caller authentication, namespace-pin, and pre-dispatch `Pods.Get` authorization denials occur before any eviction `POST` and remain `401`/`403` `identity_required` or `forbidden` (`dispatch: not_dispatched`, `retry: none`). Once the `POST` is sent, a `401` or `403` does not establish whether the denial came from RBAC, admission, or the eviction handler itself, so post-POST `401`/`403` (including Kubernetes 1.37+ `403 Forbidden` responses carrying the typed `DisruptionBudget` cause) stay `503 dispatch_unknown` (`dispatch: unknown`, `retry: none`), alongside generic `429`, `409`, `5xx`, transport loss, and unreadable/missing/non-`Success` 2xx receipts.
- **PDB `429` classification and unhealthy-Pod `DisruptionTarget` caveat**: Only HTTP `429 TooManyRequests` carrying `policy/v1` `DisruptionBudget` in `status.details.causes` maps to `429 temporarily_unavailable` (`dispatch: not_dispatched`, `retry: later`) for the eviction itself. On an unhealthy-Pod delete conflict, Kubernetes can update the Pod's `DisruptionTarget` status condition before returning a PDB-marked `429`; operators should still inspect the Pod and PodDisruptionBudget before retrying manually.
- **Upstream Kubernetes evidence**:
  - Kubernetes v1.34.12 (representative of EKS 1.34 eviction handler semantics): [pkg/registry/core/pod/storage/eviction.go#L268-L341](https://github.com/kubernetes/kubernetes/blob/v1.34.12/pkg/registry/core/pod/storage/eviction.go#L268-L341) and [pkg/registry/core/pod/storage/eviction.go#L378-L402](https://github.com/kubernetes/kubernetes/blob/v1.34.12/pkg/registry/core/pod/storage/eviction.go#L378-L402).
  - Kubernetes v1.37.2 (adds typed `DisruptionBudget` cause to `403 Forbidden` responses): [pkg/registry/core/pod/storage/eviction.go#L379-L431](https://github.com/kubernetes/kubernetes/blob/v1.37.2/pkg/registry/core/pod/storage/eviction.go#L379-L431).

## Frozen Legacy Routes and Installed MCP Compatibility

Existing per-action HTTP routes (`/api/workloads/...`, `/api/cronjobs/...`) and installed MCP tools (`manage_workload`, `manage_cronjob`) remain frozen aliases sharing the same underlying write builders (`pkg/k8score`, `pkg/rollouts`). Callers that historically PATCH without a GET (scale, pause/resume, CronJob suspend/resume, and unconditional StatefulSet/DaemonSet restart) keep their PATCH-only permission footprint, request/response shapes, and explicit legacy restart preconditions (`workloadRestartPreconditions`).
