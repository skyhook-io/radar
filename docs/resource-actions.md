# Resource Actions API

Radar exposes one generic, reviewed Resource Actions API alongside its frozen legacy per-action routes. The Resource Actions API puts the action identity in the URL path, the target in the request body, and links preview to execute through a copy-through `fromPreview` block carrying a canonical `v1:sha256:` digest and per-object write preconditions.

## Endpoints

| Endpoint | Purpose |
| --- | --- |
| `GET /api/resource-actions` | Static, caller-independent catalog of reviewable actions with closed JSON Schema parameter definitions (`contractVersion: 1`). |
| `POST /api/resource-actions/{group}/{kind}/{verb}/access` | Advisory `SelfSubjectAccessReview` check for the current caller's Kubernetes permissions (`{"target":{...}}` -> `{"access":"allowed"|"denied"|"unknown"}`). |
| `POST /api/resource-actions/{group}/{kind}/{verb}/preview` | Read-only preparation of the exact change, redacted deltas/detail, warnings, facts, and opaque copy-through `fromPreview`. |
| `POST /api/resource-actions/{group}/{kind}/{verb}/execute` | Re-validates `fromPreview` under the acting caller, enforces atomic write preconditions, and dispatches the write (`200` `applied`/`noop` with `effects`, or `202` `accepted`). |
| `POST /api/resource-actions/{group}/{kind}/{verb}/observe` | Read-only inspection of attempt-specific dispatch evidence (`{"executionId","dispatch":{"state","terminal"}}`) for actions with `observe: true`. |

- `{group}` uses the literal `core` for the core API group (`""`), e.g. `/api/resource-actions/core/Pod/evict/preview`.
- Request bodies are capped at 16 KiB (16,384 bytes). Bodies above that limit return HTTP `413` with error code `invalid_request` (`retry: none`, `dispatch: not_dispatched`).
- Request bodies are strictly decoded against closed schemas: unknown fields, duplicate keys, `null` bodies, non-objects, and trailing tokens after the JSON object are rejected with `400 invalid_request`. `fromPreview.preconditions` entries are opaque JSON objects to clients and strictly parsed inside Radar.
- `target` carries `{namespace?, name}`. `namespace` is required for namespaced actions and rejected for cluster-scoped actions. Both `name` and any required `namespace` must be non-empty strings without leading or trailing whitespace and valid Kubernetes path-segment names (cannot be `.` or `..`, and cannot contain `/` or `%`; invalid segments return `400 invalid_request`). Group, kind, and `apiVersion` never appear in the request target body.
- `parameters` must satisfy the closed JSON Schema published for that action in `GET /api/resource-actions`. Actions without parameters accept omitted `parameters` or `{}` (`null` and unknown keys return `400 invalid_request`). Integer parameters (`replicas` in `0` to `10000` for scale actions, and `revision` in `1` to `9007199254740991`, i.e. `2^53 - 1`, for `apps/Deployment/rollback`) accept any JSON number spelling of an exact integer within range (`1`, `1.0`, `1e0`, `1.0e1`, `100e-2`, and `-0.0` for `0`), parsed exactly without `float64` rounding. Non-integral values (`1.5`, `1e-1`, `1.00000000000000001`), quoted strings (`"2"`), and out-of-range values return `400 invalid_request`. `apps/Deployment/setContainerResources` takes `{"container", "resource": "cpu"|"memory", "request"?, "limit"?}` with a valid DNS-1123 regular container name (`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`, 1–63 chars) and at least one positive non-empty Kubernetes quantity string (`""` and `null` are invalid; omitted `request` or `limit` retains the existing value; up to 40 characters using a plain decimal with at most 9 fractional digits and no sign, whitespace, or scientific notation). CPU accepts exact integer millicores from `1m` to `9223372036854775807m` (`2^63 - 1` millicores) with `""` or `m`, and memory accepts exact integer bytes from `1` to `9223372036854775807` (`2^63 - 1` bytes) with `""`, decimal SI (`k`, `M`, `G`, `T`, `P`, `E`), or binary SI (`Ki`, `Mi`, `Gi`, `Ti`, `Pi`, `Ei`); the published JSON Schema checks label/quantity spelling and per-dimension unit suffixes, while strict positivity, exact millicore/byte integrality, and `int64` upper bounds are enforced during parameter validation.
- `actionVersion` is published per action in `GET /api/resource-actions` (currently `1` for every v1 action). On `/preview`, `actionVersion` is optional and defaults to the server's current version when omitted. Passing a mismatched `actionVersion` on `/preview`, or a mismatched positive `fromPreview.actionVersion` on `/execute` or `/observe`, returns `409 action_version_mismatch` (`retry: reapprove` on `/preview` and `/execute`, `retry: none` on `/observe`; `dispatch: not_dispatched`). A non-positive `fromPreview.actionVersion` on `/execute` or `/observe` returns `400 invalid_request`.
- `executionId` is required on `/execute` and `/observe` and must be 1 to 128 ASCII characters from `[A-Za-z0-9._:-]`. Invalid or empty values return `400 invalid_request` without echoing the invalid string. Early handler refusals and audit records echo or store `executionId` only when it satisfies this grammar. Because observable actions persist `executionId` in cluster annotations (including native workload pod templates, which propagate to Pods), callers should supply opaque, non-identifying IDs.
- `facts` entries use `{"state":"known","value":...}` (with literal `value: null` for known absence) or `{"state":"incomplete","reason":"..."}` (no `value` field, with optional `reason`).
- `GET /api/capabilities` advertises `features.resourceActions: true` and `reviewedActions: {contractVersion: 1, actions: [...]}`.

### Response Shapes and Guaranteed Effects

- `PreviewResponse` always includes `actionId`, `actionVersion`, `target` (`namespace?`, `name`, `uid`, `apiVersion`), `previewedAs` (`{user, groups}` with `[]` when empty), `summary`, `changes` (`[]` when empty, each carrying a `deltas` array), `facts` (`{}` when empty), `warnings` (`[]` when empty), and `fromPreview`. `detail` is optional and omitted for actions without a preview detail schema. Inside `ObjectRef`, `apiVersion` and `kind` are always present, and `namespace`, `name`, and `uid` are optional (for example, `batch/CronJob/trigger` preview omits `name` and `uid` on the planned `Job`).
- `ExecuteResponse` always includes `executionId` and `outcome` (`"applied"`, `"noop"`, or `"accepted"`). `executedAs` is optional: populated on fresh `200 applied`, `200 noop`, and `202 accepted` responses, and omitted on recovered replay or matching duplicate `AlreadyExists` responses (Kubernetes attempt markers do not record which principal originally dispatched the write).
- Guaranteed `effects`:
  - `200 applied`: `effects` is always present and lists each persisted Kubernetes object (`object` plus optional `resourceVersion` and `generation` when populated on the object). Fresh writes populate `effects` from the write response; recovered replay and matching duplicate `AlreadyExists` responses populate `resourceVersion` and `generation` from a later read of the evidence carrier, which may reflect subsequent updates by other actors.
  - `200 noop`: `effects` is always `[]`.
  - `202 accepted` (`core/Pod/evict`): `effects` is omitted because the Kubernetes Eviction API returns `Status{status: "Success"}` with no updated Pod object.
- `ObserveResponse` always includes `executionId` and `dispatch` (`{"state": "landed" | "unknown", "terminal": boolean}`).

### Preview Warnings and Detail Schemas

Preview `warnings` entries have shape `{"code": "...", "severity": "warn", "message": "..."}`. In v1, `"warn"` is the only emitted warning severity, and five warning codes are defined (all emitted by `core/Pod/evict`):

| Warning `code` | Meaning |
| --- | --- |
| `pdb_may_block` | A matching `PodDisruptionBudget` may block eviction (multiple matching PDBs, unreconciled `observedGeneration < generation`, or `disruptionsAllowed <= 0`). |
| `pdb_unchecked` | Namespace `PodDisruptionBudgets` could not be listed as the caller (when `bypassesPdb` is false). Kubernetes still enforces PDBs at eviction time. |
| `bypasses_pdb` | Kubernetes eviction bypasses `PodDisruptionBudgets` for `Pending` Pods. |
| `recreated_on_same_node` | The target Pod is owned by a `DaemonSet` and will be replaced on the same node. |
| `job_pod_eviction` | The target Pod is owned by a `Job`, so eviction can count against `backoffLimit` and cause the Job to fail. |

Three v1 actions populate `preview.detail` (all other v1 actions omit `detail`):

- **`apps/Deployment/rollback`**:
  - Always present: `revision` (integer), `replicaSetName` (string), `replicaSetUid` (string).
  - Optional (omitted when empty):
    - `changedSections` (`string[]`, sorted, capped at 16 items): structural sections differing between live and target state (`annotations`, `containers`, `initContainers`, `podAnnotations`, `podLabels`, `podSpec`, `scheduling`, `securityContext`, `serviceAccount`, `template`, `volumes`).
    - `imageChanges` (`Array<{container, before, after}>`, sorted by `container` across `containers` and `initContainers`, capped at 16 items): named container image transitions. Both `before` and `after` are strings, with `""` representing an added container (`before: ""`), a removed container (`after: ""`), or an unset image. `changes[].deltas` includes in-place image transitions at the same container name and array index, and `detail.imageChanges` includes all named container image transitions including additions, removals, and reordered containers.
    - `changedAnnotationKeys` (`string[]`, sorted, capped at 16 items): changed non-kept Deployment annotation keys (values are omitted).
- **`apps/Deployment/setContainerResources`**:
  - Always present: `container` (string), `resource` (`"cpu"` | `"memory"`), `before` (`{request, limit}` with canonical quantity strings or `null` when unset), `after` (`{request, limit}` with canonical quantity strings or `null` when unset), and `rollout` (string rollout note).
  - Optional (omitted on no-op): `notes` (`string[]`) carrying scheduling, aggregate replica-delta, HPA utilization, inherited-limit, CPU throttling or memory OOM-kill, QoS class shift, and admission/readiness guidance.
- **`core/Pod/evict`**:
  - Always present: `pdbChecked` (boolean, `true` when namespace PDBs were listed and evaluated under the caller's client, `false` when the Pod bypasses PDBs or PDB listing failed).
  - Optional (omitted when empty, `false`, or unset): `nodeName` (string), `phase` (string), `controller` (`{apiVersion?, kind, name, uid?}` where `kind` and `name` are always present on the object), `recreatedOnSameNode` (boolean), `bypassesPdb` (boolean), `matchingPdbs` (`string[]`, sorted `namespace/name` entries), `pdbMayBlock` (boolean), `blockingPdb` (`namespace/name` string), and `pdbReason` (string).
  - PDB predictions (`matchingPdbs`, `pdbMayBlock`, `blockingPdb`, `pdbReason`) are read-only advisory evaluations computed under the caller's client from the Pod's labels, readiness, and PDB fields (`unhealthyPodEvictionPolicy` `AlwaysAllow` and `IfHealthyBudget`, `observedGeneration < generation`, `disruptionsAllowed <= 0`, and multiple matching PDBs). Kubernetes enforces live PDB state at execute time.

## Caller Identity and Authorization

- Every preview, access, observe, and execute call runs under the caller's request-bound cluster connection (`X-Radar-Connection`) and Kubernetes identity. Radar never falls back to its own ServiceAccount to satisfy a denied read or write.
- Read-only stages (`access`, `preview`, `observe`) may run under an authorized read-only background identity (such as `radar:ai:*` / `radar:system:*`) subject to that identity's own Kubernetes RBAC.
- `execute` requires an acting human identity whenever Radar runs with authentication enabled, in cloud mode, over a configured cloud tunnel, or on a request carrying the trusted tunnel marker — enforced server-side with `401`/`403 identity_required`, without relying on a request flag.
- In auth-disabled mode, `previewedAs` and fresh `executedAs` report the request-local label `local-kubeconfig` (kubeconfig mode) or `in-cluster-serviceaccount` (in-cluster mode) rather than fabricating a Kubernetes username.
- Replay recovery is scoped to the action and target while matching `(actionId, targetUID, digest)` evidence survives; Hub owns global execution ID uniqueness and durable attempt records.

## Canonical Digest (v1) and Redaction

The preview digest has format `v1:sha256:<64-lowercase-hex>` over the deterministic canonical JSON of `DigestInput`:

- Included: digest version (`v: 1`), `actionId`, `actionVersion`, target `(group, kind, namespace?, name, uid, apiVersion)` (where `group` is `""` for core), normalized `parameters`, normalized `changes`, and any resolved lookup inputs that change what gets written, rolled out, or how disruption safety applies:
  - `apps/Deployment/rollback`: `replicaSetName`, `replicaSetUid`, live normalized `spec.replicas`, full live `spec.strategy`, exact unstructured live/target templates, live/target non-kept annotations, and `noop`.
  - `apps/Deployment/setContainerResources`: `container`, `resource`, checked canonical `before` and `after` `{request, limit}` pairs, `noop`, canonical SHA-256 of the live pod template (`podTemplateHash`, never exposed in preview output), normalized `spec.replicas`, full live `spec.strategy`, and `paused`.
  - `batch/CronJob/trigger`: `cronJobApiVersion`, `cronJobKind`, and checked `spec.jobTemplate` (`spec` and non-empty `metadata.labels`).
  - `core/Pod/evict`: `phase`, `bypassesPdb`, and controller identity (`controllerKind`, `controllerName`, `controllerUid`).
  - Restarts: canonical SHA-256 of the live pod template (failing closed with `422` if missing or empty), normalized `spec.replicas` (Deployment, StatefulSet, Rollout), full native `spec.strategy` or `spec.updateStrategy`, `spec.paused` (Deployment, Rollout), raw prior restart marker or cutoff (plus `alreadyCovered` for Rollouts), and for `spec.workloadRef` Rollouts the referenced workload identity/UID, raw `spec.workloadRef`, and referenced pod template hash.
- Excluded: `resourceVersion`, `facts`, `warnings`, display strings (`summary`, `message`), caller identity, and execute-time one-off values (generated restart timestamps, derived Job names, `executionId`).
- Normalization rules:
  - Object keys are sorted lexicographically by UTF-8 byte order; arrays preserve element order.
  - Exact 64-bit signed (`int64`) and unsigned (`uint64`) integers encode in base-10 without fractional or exponent parts. Whole-valued finite `float64` numbers in `[-2^53, 2^53]` (`-9007199254740992` to `9007199254740992`) also encode in base-10 without fractional or exponent parts, and `-0.0` encodes as `0`. Other finite floats (fractional numbers and whole floats outside `[-2^53, 2^53]`) use shortest round-trip Go `%g` formatting. `NaN` and `Inf` are rejected.
  - Strings use standard JSON escaping with HTML escaping disabled (`<`, `>`, `&` unescaped).
  - Explicit `null` values encode as `null` while absent optional struct fields are omitted, distinguishing `null` from omitted.
  - Omitted booleans (`spec.paused`, `spec.suspend`) normalize to `false` for intent; omitted `spec.replicas` normalizes to `1` for intent. All seven scalar actions use fresh `metadata.uid` + `metadata.resourceVersion` merge patches.
- Redaction by omission: raw pod templates, secret/env values, arbitrary annotation values, and per-value hashes/lengths are omitted from public `changes`, `detail`, errors, and logs. Rollback previews surface only bounded structural sections, container image transitions, and changed annotation keys.
- Native restart timestamp display: on `apps/Deployment/restart`, `apps/StatefulSet/restart`, and `apps/DaemonSet/restart`, an existing `kubectl.kubernetes.io/restartedAt` annotation appears in `changes[].deltas[].before` only when it parses as a valid RFC3339 timestamp (including fractional nanoseconds). Invalid or arbitrary strings are suppressed (`before: null`) from preview output, while the raw annotation value remains bound in the canonical digest.
- Golden digest vectors and consumer wire fixtures live in `pkg/resourceactions/testdata/`.

## Preview Facts

`POST /api/resource-actions/{group}/{kind}/{verb}/preview` populates best-effort operational context in `facts` (never included in `fromPreview.digest`). Facts reuse the live target already fetched as the caller during preview preparation (no second target GET) together with the request-bound connection's informer caches and caller-authorized RBAC checks.

### Applicability

Keys are emitted only for applicable action IDs and omitted otherwise:

| Fact key | Emitted on | Omitted on |
| --- | --- | --- |
| `autoscaler` | Scale actions (`apps/Deployment/scale`, `apps/StatefulSet/scale`, `argoproj.io/Rollout/scale`) | All other actions |
| `gitops` | In-place workload mutations (`apps/Deployment/scale`, `apps/StatefulSet/scale`, `argoproj.io/Rollout/scale`, `apps/Deployment/restart`, `apps/StatefulSet/restart`, `apps/DaemonSet/restart`, `argoproj.io/Rollout/restart`, `apps/Deployment/pause`, `apps/Deployment/resume`, `apps/Deployment/rollback`, `apps/Deployment/setContainerResources`, `batch/CronJob/suspend`, `batch/CronJob/resume`) | Non-mutating or separate-object actions (e.g. `batch/CronJob/trigger`, which creates a separate Job, and `core/Pod/evict` return `"facts": {}`) |

### Wire Shape

Each entry in `facts` uses one of three closed shapes:

- **Known present:** `{"state": "known", "value": { ... }}` (no `reason` field). A positive `controllers` list reports verified evidence that the caller can read — it is **not** a claim that those controllers are the sole or complete inventory (another controller in an unreadable namespace, an unread kind, or with unreadable status may still exist).
- **Known absent:** `{"state": "known", "value": null}` (no `reason` field). Emitted only when Radar has complete, authorized coverage across every served relevant kind (and for GitOps, cluster-wide list access across all served GitOps kinds with no unconfirmed live metadata claims).
- **Incomplete:** `{"state": "incomplete", "reason": "<readreason.Code>"}` (no `value` field).

`autoscaler` known value (`AutoscalerFactValue`):

```json
{
  "state": "known",
  "value": {
    "controllers": [
      {
        "group": "autoscaling",
        "kind": "HorizontalPodAutoscaler",
        "namespace": "prod",
        "name": "web-hpa"
      }
    ]
  }
}
```

- `controllers`: ordered list of readable `HorizontalPodAutoscaler` (`autoscaling`) and KEDA `ScaledObject` (`keda.sh`) controllers that Radar found targeting `spec.replicas` on the workload (KEDA before HPA, then by name). `VerticalPodAutoscaler` is excluded because it tunes container resources rather than `spec.replicas`. Contains only identity fields (`group`, `kind`, `namespace`, `name`).

`gitops` known value (`GitOpsFactValue`):

```json
{
  "state": "known",
  "value": {
    "controllers": [
      {
        "group": "argoproj.io",
        "kind": "Application",
        "namespace": "argocd",
        "name": "web-app",
        "auto": true,
        "selfHeal": true,
        "prune": true
      }
    ],
    "via": {
      "group": "apps",
      "kind": "Deployment",
      "namespace": "prod",
      "name": "web"
    }
  }
}
```

- `controllers`: readable Argo CD `Application` or Flux `Kustomization`/`HelmRelease` controllers whose local status or inventory records the workload (or its controller ancestor). Contains identity fields (`group`, `kind`, `namespace`, `name`) and only the supported boolean **controller-wide** reconcile policy settings that are known for that controller (`auto`, `selfHeal`, `prune`, `suspended`; omitted when inapplicable or when the controller spec is not cached; never raw objects or capability maps).
  - These policy flags describe the controller's spec settings, **not** a per-field or per-object remediation promise. Per-target opt-outs (such as Flux `reconcile: disabled`, `ssa: Ignore`, or HelmRelease `driftDetection: disabled` annotations) and per-field rules (such as Argo CD `spec.ignoreDifferences` on `/spec/replicas`) are evaluated by `POST /api/gitops/write-evidence`.
  - Metadata-only claims whose controller status/inventory omits the workload (`omitted`), cannot be read (`unreadable`), or cannot be read by the caller (`withheld`) never become confirmed controllers in `value.controllers`; they degrade to `incomplete`.
- `via` (optional): controller ancestor identity (`group`, `kind`, `namespace`, `name`) when GitOps management is inherited through an owner reference.

### When a Fact Is Incomplete

A fact degrades to `{"state": "incomplete", "reason": "..."}` — never failing the preview, never leaking hidden controller names, and never reporting false known absence (`value: null`) — when:

- The caller lacks permission to list the relevant autoscaler or GitOps resources (`user_forbidden`), or a permission check cannot be completed (`user_permission_check_failed`).
- A served autoscaler or GitOps kind is not collected or not yet synced in Radar's informer caches (`radar_kind_not_collected`, `cluster_connecting`, `kind_sync_pending`).
- The bound cluster connection changed or caches were replaced mid-read (`connection_changed`).
- A workload carries a metadata-only GitOps claim whose controller omits the workload from its inventory or has unreadable/remote status, or the live target's UID disagrees with the cache entry (`read_error`).

## Error Envelope and Dispatch Semantics

Every error returned by a Resource Actions handler under `/api/resource-actions/...` uses the JSON error envelope (`code`, `message`, `retry`, and `dispatch` are always present; `executionId` is optional and appears only on `/execute` and `/observe` errors when the request carried a valid `executionId`):

```json
{
  "code": "...",
  "message": "...",
  "retry": "none | later | reapprove",
  "executionId": "...",
  "dispatch": "not_dispatched | unknown"
}
```

Errors generated by pre-handler HTTP middleware (such as authentication middleware returning `401`/`403` or same-origin/CSRF middleware returning `403 cross_origin_refused`) are returned outside this Resource Actions error envelope.

Response objects are additive-only and response enums on the wire (including error `code`, error `dispatch`, and `warning.severity`) are open to readers; clients must ignore unknown response fields. Request schemas remain closed. Bump `actionVersion` when a change alters how an approved preview is interpreted or executed (routine implementation-only guard improvements keep the current `actionVersion`), and gate contract-wide wire changes behind `contractVersion`. Clients must apply conservative fallbacks when encountering an unrecognized enum value:

- Handle an unknown error `code` according to the response's `retry` and `dispatch` fields.
- Treat an unknown `dispatch` value as `"unknown"`.
- Treat an unknown `warning.severity` value as a warning that blocks automatic execution.

| HTTP | `code` | `retry` | `dispatch` |
| --- | --- | --- | --- |
| 400 | `invalid_request`, `preview_required` | `none` | `not_dispatched` |
| 401/403 | `identity_required`, `forbidden` | `none` | `not_dispatched` |
| 404 | `action_not_found`, `target_not_found` | `none` | `not_dispatched` |
| 409 | `connection_changed` (changed `X-Radar-Connection` across `access`, `preview`, `execute`, and `observe` — reload or reconnect) | `none` | `not_dispatched` |
| 409 | `target_replaced` (target UID changed after preview — select the target again and never automatically re-preview the replacement) | `none` | `not_dispatched` |
| 409 | `preview_mismatch`, `action_version_mismatch`, `api_version_unavailable` | `reapprove` (`none` on `/observe`) | `not_dispatched` |
| 409 | `execution_conflict` | `none` | `not_dispatched` |
| 413 | `invalid_request` (request body exceeds 16 KiB) | `none` | `not_dispatched` |
| 422 | `action_not_applicable` | `none` | `not_dispatched` |
| 429/503 | `temporarily_unavailable` | `later` | `not_dispatched` |
| 503 | `dispatch_unknown` | `none` | `unknown` |

### Single-Attempt Write Dispatch and Unknown Fallback

- No HTTP response causes Radar or `client-go` to transparently resend an `/execute` write (scalar patches, native and Rollout restarts, Deployment rollback, CronJob trigger, and Pod eviction): Radar strips `Retry-After` on marked writes so `client-go` never resends on `429` or `5xx`, and refuses `3xx` HTTP redirects before `net/http` follows them. Underlying `net/http` and HTTP/2 transport logic may still perform low-level connection retries only when the protocol proves the server did not process the request (for example, nothing was written to the wire or an HTTP/2 `REFUSED_STREAM` reset). Read-only calls and legacy routes keep their normal client behavior.
- In the `/execute` dispatch path (both the initial attempt and any guarded retry), any unclassified non-action error, `5xx` response, transport error, redirect refusal, or unconfirmed `2xx` response (for example, admission mutating or stripping expected stored values, or an eviction `2xx` response failing to decode to `Status{status: "Success"}`) maps to `503 dispatch_unknown` (`dispatch: unknown`, `retry: none`). Synthetic non-Kubernetes write replies likewise do not prove refusal and normally map to `503 dispatch_unknown`, unless matching `batch/CronJob/trigger` evidence recovers the result.
- `retry: later` is never emitted when the primary write's outcome is unknown. After a write is sent, `429 temporarily_unavailable` (`dispatch: not_dispatched`, `retry: later`) is emitted only where the classifier proves the request was refused before persistence: `core/Pod/evict` receiving HTTP `429` with a `policy/v1` `DisruptionBudget` status cause (see `Pod Eviction Error Classification and Caveats` below). Every other post-write `429` maps to `503 dispatch_unknown` (`dispatch: unknown`, `retry: none`).

## Observe Semantics (v1)

- `/observe` is a read-only check for actions with `observe: true` (`apps/Deployment/restart`, `apps/StatefulSet/restart`, `apps/DaemonSet/restart`, and `batch/CronJob/trigger`). Calling `/observe` for an action with `observe: false` returns `422 action_not_applicable` (`retry: none`, `dispatch: not_dispatched`).
- `/observe` emits `dispatch.state` values `"landed"` (`terminal: true`) or `"unknown"` (`terminal: true` or `false`) only (v1 has no `"accepted"` observe state).
- An error returned by `/observe` sets `dispatch: "not_dispatched"` about **that read-only `/observe` request itself** and never emits `retry: "reapprove"`. No `/observe` error proves that the original `/execute` write failed or authorizes approving a new write; genuinely transient read failures remain `retry: "later"`.
- v1 `/observe` binds to the current `actionVersion` and served `apiVersion` (mismatched `fromPreview.actionVersion` returns `409 action_version_mismatch` with `retry: "none"`, mismatched `fromPreview.apiVersion` returns `409 api_version_unavailable` with `retry: "none"`, missing `fromPreview` returns `400 preview_required`, and invalid `executionId` returns `400 invalid_request`).
- Absent evidence (`"unknown"`) never implies that the original write failed:
  - Native restarts (`apps/Deployment/restart`, `apps/StatefulSet/restart`, `apps/DaemonSet/restart`): the target workload's pod-template annotations are the sole evidence carrier. If the target is missing or replaced with a different UID, `/observe` returns terminal unknown (`{"state":"unknown","terminal":true}`) so callers stop polling. An absent or overwritten marker on the same-UID target returns non-terminal unknown (`{"state":"unknown","terminal":false}`). A matching `executionId` with mismatched provenance or a missing restart timestamp returns `409 execution_conflict`.
  - `batch/CronJob/trigger`: `/observe` checks the deterministic `batch/v1` Job independently of the source CronJob. Valid receipt recovery (`landed`) lasts while the Job and its matching CronJob controller `ownerReference` and attempt annotations survive (default cascading garbage collection deletes owned Jobs, yielding non-terminal `unknown`, and orphan deletion strips the controller `ownerReference`, leaving incomplete provenance that returns `409 execution_conflict`). A missing Job returns non-terminal unknown (`{"state":"unknown","terminal":false}`), and a Job at the derived name with mismatched or incomplete provenance returns `409 execution_conflict`.

### RV-Guarded Writes and Bounded Retry

**Guard rule:** For RV-guarded writes (`resource_version` strategy), `/execute` validates `fromPreview` (`uid`, `actionVersion`, `apiVersion`, canonical target), prepares against the live object, verifies `uid` and digest, and dispatches with the **fresh** prepared `metadata.uid` + `metadata.resourceVersion` guard (not the old preview-time RV). On a definitive Kubernetes `409 Conflict`, Radar re-checks replay evidence and re-prepares once (with a fixed execute timestamp):

- If `latestRV == sentRV`, Radar does **not** retry and returns `422 action_not_applicable` (`retry: none`, `dispatch: not_dispatched`).
- If `uid` or the digest changed, Radar does **not** retry: for observable actions, a final bounded replay lookup runs first and can recover an unattributed `200 applied` or return the lookup error; otherwise, a changed `uid` returns `409 target_replaced` (`retry: none`, `dispatch: not_dispatched`) and a changed digest returns `409 preview_mismatch` (`retry: reapprove`, `dispatch: not_dispatched`).
- If `latestRV != sentRV` and both `uid` and digest still match, Radar performs **at most one** guarded retry using the newly prepared UID + RV precondition (or returns `200 noop` if re-prepare finds a matching no-op). A second guarded conflict returns `503 temporarily_unavailable` (`dispatch: not_dispatched`, `retry: later`).
- Non-RV-guarded writes (`core/Pod/evict`, `batch/CronJob/trigger`), validation/admission refusals (`422`/`400`), and `5xx`/transport/redirect/unconfirmed/unclassified dispatch errors (`dispatch_unknown`) never retry.

**Limitations:** A moved `resourceVersion` does not prove the `409` originated from etcd optimistic concurrency (for example, an admission webhook `409` can coincide with a concurrent status-driven RV bump), so the single retry remains guarded by the fresh read, matching UID, and matching digest. Detecting an unchanged `resourceVersion` (`latestRV == sentRV`) assumes standard Kubernetes linearizable quorum `GetOptions{}` reads.

## Per-Action Guarantee Sheet

| Action ID | Object and Write | Guard | Evidence and Observe | No-op and Outcome |
| --- | --- | --- | --- | --- |
| `apps/Deployment/scale` | PATCH Deployment `spec.replicas` | Fresh UID + RV merge patch; at most one guarded retry per the 409 rule above. | No attempt marker. `observe: false`. | Equal desired count -> `200 noop` (no write). Verified stored count -> `200 applied`. |
| `apps/StatefulSet/scale` | PATCH StatefulSet `spec.replicas` | Fresh UID + RV merge patch; at most one guarded retry per the 409 rule above. | No attempt marker. `observe: false`. | Equal desired count -> `200 noop`. Verified stored count -> `200 applied`. |
| `argoproj.io/Rollout/scale` | PATCH Rollout `spec.replicas` (discovered served Rollout GVR; missing CRD returns `409 api_version_unavailable`) | Fresh UID + RV merge patch; at most one guarded retry per the 409 rule above. | No attempt marker. `observe: false`. | Equal desired count -> `200 noop`. Verified stored count -> `200 applied`. |
| `apps/Deployment/pause` | PATCH Deployment `spec.paused=true` | Fresh UID + RV merge patch; at most one guarded retry per the 409 rule above. | No attempt marker. `observe: false`. | Already paused -> `200 noop`. Verified paused -> `200 applied`. |
| `apps/Deployment/resume` | PATCH Deployment `spec.paused=false` | Fresh UID + RV merge patch; at most one guarded retry per the 409 rule above. | No attempt marker. `observe: false`. | Already unpaused -> `200 noop`. Verified unpaused (including omitted `spec.paused`) -> `200 applied`. |
| `batch/CronJob/suspend` | PATCH CronJob `spec.suspend=true` | Fresh UID + RV merge patch; at most one guarded retry per the 409 rule above. | No attempt marker. `observe: false`. | Already suspended -> `200 noop`. Verified suspended -> `200 applied`. |
| `batch/CronJob/resume` | PATCH CronJob `spec.suspend=false` | Fresh UID + RV merge patch; at most one guarded retry per the 409 rule above. | No attempt marker. `observe: false`. | Already unsuspended -> `200 noop`. Verified unsuspended -> `200 applied`. |
| `apps/Deployment/restart` | PATCH pod-template `kubectl.kubernetes.io/restartedAt` plus attempt markers on Deployment | Fresh UID + RV merge patch; at most one guarded retry per the 409 rule above (fixed execute timestamp). Digest covers canonical pod template hash, normalized `spec.replicas`, full `spec.strategy`, `spec.paused`, and raw prior restart marker. Checks termination and pause. | `radar.skyhook.io/execution-id` + `radar.skyhook.io/action-provenance` on pod-template annotations. `observe: true`. Replay checks marker before preparing; missing or different-UID target returns terminal `unknown` on `/observe` (and `target_not_found`/`target_replaced` on `/execute`); overwritten/absent marker on same UID returns non-terminal `unknown`. | Fresh restart writes; verified marker -> `200 applied`. Matching replay -> `200 applied` without another write. |
| `apps/StatefulSet/restart` | PATCH pod-template restart timestamp + attempt markers on StatefulSet | Fresh UID + RV merge patch; at most one guarded retry per the 409 rule above (fixed execute timestamp). Digest covers canonical pod template hash, normalized `spec.replicas`, full `spec.updateStrategy`, and raw prior restart marker. Checks termination, `OnDelete`, and positive partition. | Same pod-template marker, provenance, and terminal/non-terminal `/observe` rules. `observe: true`. | Fresh restart writes; verified marker -> `200 applied`. Matching replay -> `200 applied`. |
| `apps/DaemonSet/restart` | PATCH pod-template restart timestamp + attempt markers on DaemonSet | Fresh UID + RV merge patch; at most one guarded retry per the 409 rule above (fixed execute timestamp). Digest covers canonical pod template hash, full `spec.updateStrategy`, and raw prior restart marker (no replica count). Checks termination and `OnDelete`. | Same pod-template marker, provenance, and terminal/non-terminal `/observe` rules. `observe: true`. | Fresh restart writes; verified marker -> `200 applied`. Matching replay -> `200 applied`. |
| `argoproj.io/Rollout/restart` | PATCH only `spec.restartAt` on Rollout (discovered served Rollout GVR; missing CRD returns `409 api_version_unavailable`) | Fresh UID + RV merge patch; at most one guarded retry per the 409 rule above (fixed execute timestamp). Digest covers canonical pod template hash, normalized `spec.replicas`, full `spec.strategy`, `spec.paused`, and prior cutoff. When `spec.workloadRef` is set (`Deployment`, `ReplicaSet`, or `PodTemplate`), the referenced workload is read under the caller-bound client in the same namespace (and checked by `/access`); malformed, forbidden, missing, or unsupported refs fail closed. Cross-object limit: the referenced template is checked during prepare and rechecked on retry, while the atomic execution guard covers only the Rollout write, not the referenced object. | No attempt marker (a pod-template annotation would change the template hash and trigger a new canary). `observe: false`. | Existing cutoff at least as recent is labeled as a no-op in preview and returns `200 noop`. Verified stored cutoff -> `200 applied`. |
| `apps/Deployment/rollback` | JSON Patch Deployment `spec.template` (`replace`) and merged annotations (`add`) from selected owned ReplicaSet (no write to ReplicaSet) | Fresh `/metadata/resourceVersion` + `/metadata/uid` `replace` ops on Deployment (no RFC 6902 `test` ops); at most one guarded retry per the 409 rule above. Digest covers ReplicaSet name/UID, live normalized `spec.replicas`, full live `spec.strategy`, exact unstructured live/target templates, non-kept annotations, and `noop`. Uses the exact digested template. | No attempt marker. `observe: false`. | Matching deployable template -> `200 noop` (skips metadata-only rollback). Verified stored template and non-kept annotations -> `200 applied`. When neither template has unknown fields, comparison uses Kubernetes typed semantic equality; when either carries unknown unstructured fields, comparison falls back conservatively to canonical JSON equality after ignoring only `pod-template-hash`. In the rare case where unknown fields coexist with an API-normalized known field difference (for example, `"500m"` vs `"0.5"`), confirmation reports `503 dispatch_unknown` rather than a false `200 applied`. |
| `apps/Deployment/setContainerResources` | Strategic Merge Patch Deployment `spec.template.spec.containers` keyed by regular container `name`, setting only supplied `cpu` or `memory` `requests`/`limits` (omitted values retained; no deletion) | Fresh `metadata.uid` + `metadata.resourceVersion` strategic merge patch; at most one guarded retry per the 409 rule above. Requires Deployment `get` and `patch` only. Refuses terminating or paused Deployments, Pod-level resource budgets on the selected dimension, missing/non-regular containers, unsupported live quantities, and (for non-no-op edits) limit edits without an explicit request when request is absent or resulting `request > limit` (`422 action_not_applicable`). Digest covers source UID, normalized parameters, container/dimension, checked canonical `before`/`after` pairs, `noop`, canonical live pod template hash (`podTemplateHash`), normalized `spec.replicas`, full `spec.strategy`, and `paused`. | No attempt marker. `observe: false`. | Matching canonical pair -> `200 noop` (no write, including unchanged limit-only containers without a request). Stored response must match UID, semantic checked pair, advancing `resourceVersion` and `generation`, and preserve all other Deployment `spec` fields -> `200 applied`; admission rewriting intended values or other spec fields returns `503 dispatch_unknown`. |
| `batch/CronJob/trigger` | CREATE `batch/v1` Job from the checked CronJob `spec.jobTemplate` | Atomic Create on deterministic Job name derived from `(namespace, cronJobName, executionId)`. Source CronJob UID (`uid_only` guard, ignoring status-only RV churn) and checked template are bound to the digest and verified before Create (cross-object check and create are not atomic together). | Deterministic Job name + non-blocking controller `ownerReferences` (omitting `blockOwnerDeletion` to match `kubectl create job --from` least-privilege RBAC) + `radar.skyhook.io/execution-id` + `radar.skyhook.io/action-provenance`. Verification checks matching provenance metadata only (it does not verify the stored Job spec). Replay and `observe: true` inspect the Job independently of the CronJob, recovering receipts while the Job and its matching controller `ownerReference` survive (cascading GC deletes owned Jobs; orphan GC strips the `ownerReference` and returns `409 execution_conflict` for incomplete provenance). `/access` checks named `cronjobs get` and namespace `jobs get` and `jobs create`. | No ordinary no-op. Fresh Create -> `200 applied` with `executedAs`. Matching replay or `AlreadyExists` duplicate receipt -> unattributed `200 applied` (omits `executedAs`). |
| `core/Pod/evict` | POST Pod `eviction` subresource (`policy/v1`) with response retries disabled and redirects refused, requiring verified `Status{status: "Success"}` decoding. Radar never automatically retries this write. | Atomic Pod UID precondition (`deleteOptions.preconditions.uid`) and API-enforced PodDisruptionBudgets. Terminal (`Succeeded`/`Failed`), mirror, terminating, unmanaged, and `emptyDir` Pods fail Prepare with `422 action_not_applicable`. Preview digest also binds `phase` and `bypassesPdb` so non-terminal phase drift on the same UID fails pre-dispatch with `409 preview_mismatch` (`retry: reapprove`), without implying Pod phase is atomically guarded on the eviction POST itself. | No attempt marker. `observe: false`. Post-POST classification and upstream PDB caveats are detailed below. | Confirmed `Status{status: "Success"}` eviction POST -> `202 accepted` with `executedAs` (no `effects`). |

### Pod Eviction Error Classification and Caveats

- **Pre-dispatch checks and terminal Pods**: Radar's positively identified caller authentication, namespace-pin, and pre-dispatch `Pods.Get` authorization denials occur before any eviction `POST` and remain `401`/`403` `identity_required` or `forbidden` (`dispatch: not_dispatched`, `retry: none`). During Prepare (on `/preview` or `/execute`), a Pod in a terminal phase (`Succeeded` or `Failed`), or a mirror, terminating, unmanaged, or `emptyDir`-using Pod, fails with `422 action_not_applicable` (`dispatch: not_dispatched`, `retry: none`). A replaced Pod (changed UID) fails with `409 target_replaced` (`dispatch: not_dispatched`, `retry: none`), and non-terminal phase or `bypassesPdb` drift on the same UID fails with `409 preview_mismatch` (`dispatch: not_dispatched`, `retry: reapprove`).
- **Post-POST failures**: Once the `POST` is sent, a `401` or `403` does not establish whether the denial came from RBAC, admission, or the eviction handler itself, so post-POST `401`/`403` (including Kubernetes 1.37+ `403 Forbidden` responses carrying the typed `DisruptionBudget` cause) stay `503 dispatch_unknown` (`dispatch: unknown`, `retry: none`), alongside generic `429`, `409`, `5xx`, transport or redirect loss, and unreadable/missing/non-`Success` `2xx` receipts.
- **PDB `429` classification, `DisruptionTarget`, and PDB status caveats**: Only HTTP `429 TooManyRequests` carrying `policy/v1` `DisruptionBudget` in `status.details.causes` maps to `429 temporarily_unavailable` (`dispatch: not_dispatched`, `retry: later`) for the eviction itself (Radar never automatically retries this write). On an unhealthy-Pod delete conflict, Kubernetes can update the Pod's `DisruptionTarget` status condition before returning a PDB-marked `429`. In addition, Kubernetes' eviction handler can update the selected PDB's status (`disruptedPods` and `disruptionsAllowed`) before the UID-guarded Pod delete runs and refuses a replacement Pod with a different UID. The UID precondition prevents deleting the replacement Pod, and the disruption controller reconciles the PDB status later. Operators should still inspect both the Pod and the PodDisruptionBudget before retrying manually.
- **Upstream Kubernetes evidence**:
  - Kubernetes v1.34.12 (representative of EKS 1.34 eviction handler semantics): [pkg/registry/core/pod/storage/eviction.go#L268-L341](https://github.com/kubernetes/kubernetes/blob/v1.34.12/pkg/registry/core/pod/storage/eviction.go#L268-L341) and [pkg/registry/core/pod/storage/eviction.go#L378-L402](https://github.com/kubernetes/kubernetes/blob/v1.34.12/pkg/registry/core/pod/storage/eviction.go#L378-L402).
  - Kubernetes v1.37.2 (adds typed `DisruptionBudget` cause to `403 Forbidden` responses): [pkg/registry/core/pod/storage/eviction.go#L379-L431](https://github.com/kubernetes/kubernetes/blob/v1.37.2/pkg/registry/core/pod/storage/eviction.go#L379-L431).

## Frozen Legacy Routes and Installed MCP Compatibility

Existing per-action HTTP routes (`/api/workloads/...`, `/api/cronjobs/...`) and installed MCP tools (`manage_workload`, `manage_cronjob`) remain frozen aliases sharing the same underlying write builders (`pkg/k8score`, `pkg/rollouts`). Callers that historically PATCH without a GET (scale, pause/resume, CronJob suspend/resume, and unconditional StatefulSet/DaemonSet restart) keep their PATCH-only permission footprint, request/response shapes, and explicit legacy restart preconditions (`workloadRestartPreconditions`).
