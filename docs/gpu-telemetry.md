# GPU telemetry (DCGM)

Radar reads GPU compute utilization and framebuffer memory from your existing Prometheus-compatible backend (Prometheus, VictoriaMetrics, Thanos Query, or Grafana Mimir) scraping NVIDIA DCGM Exporter. It exposes curated, scope-checked, dual-schema endpoints without exposing raw PromQL to the browser.

- **Engine & normalization:** `internal/prometheus/gpu.go`
- **Shared node sharing classifier:** `pkg/accelerators/sharing.go`
- **HTTP handlers & RBAC gates:** `internal/prometheus/gpu_handlers.go`
- **Capability flag:** `GET /api/capabilities` advertises `features.gpuTelemetry: true`
- **Demo cluster:** `make gpu-metrics-demo` (fake GPU nodes and a static DCGM exposition, both schemas; see `scripts/gpu-metrics-demo/README.md`)

## Routes

All routes accept an optional `?range=10m|30m|1h|3h|6h|12h|24h|48h|7d|14d` query parameter (omitted/blank performs an instant read; unrecognized non-blank values normalize to `1h`). On range requests that reach telemetry collection, the response includes `range`, `start`, `end`, and `stepSeconds`; these fields are omitted on pre-collection handler failures (such as `access_denied`, `prometheus_unavailable`, or workload Pod-scope resolution failures).

| Route | Required RBAC | Notes |
|-------|---------------|-------|
| `GET /api/prometheus/gpu/cluster` | `list pods` (all namespaces) + `list nodes` | Redacts Pod identity (`pod`, `attributionMismatch`, `distinctPodUids`, `coResidentPods`) on devices in namespaces where the caller lacks `get pods` or the cache is pinned away. Range `samples` contain only numeric device metrics. |
| `GET /api/prometheus/gpu/nodes/{name}` | `get nodes` | Same per-namespace Pod redaction as cluster scope. |
| `GET /api/prometheus/gpu/workloads/{kind}/{namespace}/{name}` | `get <kind>` in `{namespace}` (+ `list pods` in `{namespace}` for controller kinds) | Accepts `Pod`, `Deployment`, `StatefulSet`, `DaemonSet`, `ReplicaSet`, `Job`, `CronJob` (case-insensitive; canonical casing echoed in `target.kind`). Controller kinds resolve current owned Pods (capped at 500): `pods` reports the selected Pod count (including explicit `0`, populated before backend/scope checks), and `podsTotal` is emitted for any positive workload scope total (not only when capped). |

AI clients read the Node and workload routes through MCP `get_resource` with `include=gpu`: the same handler serves it, so the body under `gpu` (an instant read, no `range`), its states and its gate are the route's own. `get_resource`'s own read gate applies first. MCP adds two things: a target that cannot be using a GPU is answered `no_gpu_requested` without querying (decided from the Pods the read would query, or the Node's GPU signals; the REST routes never return this state), and the device list is bounded with a summary over all devices. See [mcp.md](mcp.md).

## Response states

Callers must inspect `status` before interpreting `devices` or device counts. Missing, denied, or failed reads never collapse into `0%`; fresh measured `0%` is returned as `status: "available"` with `computePercent: 0` and `fresh: true`.

| `status` | HTTP | `schema` | Key fields | Meaning |
|----------|------|----------|------------|---------|
| `available` | `200` | `openmetrics` \| `legacy` \| `mixed` | `devices[]`, `observedPhysicalDeviceCount`, optional `reason` | At least one usable curated compute or framebuffer reading matched the target. `observedPhysicalDeviceCount` is omitted on all non-available states so unavailable responses never serialize as `0`. `reason` is populated when ambiguous `vgpu`-labeled compute or framebuffer-used series were withheld without an unattributed whole-device substitute while other readings survived. |
| `prometheus_unavailable` | `200` | `none` | `reason` | No Prometheus backend is configured or reachable. |
| `query_failed` | `200` / `502` / `503` | `none` | `reason` | Upstream query failed, timed out, returned partial/warning data, or cluster cache could not resolve workload Pods. Upstream URLs and raw error bodies are sanitized from `reason` and recorded via `internal/errorlog`. |
| `access_denied` | `403` | `none` | `reason`, `error` | Caller lacks Kubernetes RBAC permission or the cluster cache is namespace-pinned away from the target. Zero Prometheus queries are issued. |
| `scope_unprovable` | `200` | `none` | `reason`, `clusterScope` | `ResolveChartScope` withheld the read because this cluster's identity could not be proven in a shared/multi-cluster store. |
| `no_dcgm_series` | `200` | `none` | `reason`, `clusterScope` | Prometheus is reachable and passed cluster-scope checks, but the scoped presence probe found zero `DCGM_FI_*` series. |
| `no_series_for_target` | `200` | `none` | `reason`, `clusterScope` | No usable curated measurements matched this target — either `DCGM_FI_*` series exist without matching curated metrics for this target, matching series were intentionally withheld (for example, `vgpu`-labeled series with ambiguous per-Pod vs whole-device provenance on a shared GPU without unattributed whole-device metrics, named directly in `reason`), or a workload controls zero current Pods (which short-circuits to `no_series_for_target` before probing DCGM). |

HTTP `400` (`{"error": ...}`) is returned for unsupported workload kinds, and HTTP `409` when the Prometheus connection changes mid-request.

## Dual-schema normalization & preference

DCGM Exporter v4.9+/v4.10+ switched to OpenMetrics suffixes (`_RATIO`, `_BYTES`) and lowercase `hostname` (note `hostname` switched in `4.6.0-4.8.3` ahead of the `4.9.0` metric rename), while 2.x–4.8 uses percent (or 0–1 `GR_ENGINE_ACTIVE`), MiB counters, and `Hostname` (`<=4.8.2`) or `hostname` (`4.8.3+`). Radar probes its curated metrics over the requested window (instant or full `?range=` span; only the wildcard `DCGM_FI_.*` fallback caps lookback at `1h`), accepts `hostname`, `Hostname`, `node`, and `kubernetes_node` for cluster-scope verification regardless of schema, and normalizes them into a single contract:

- **Compute preference per timestamp (no double-summing):**
  1. `DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO` (`openmetrics`, `0–1` scaled `×100`)
  2. `DCGM_FI_PROF_GR_ENGINE_ACTIVE` (`legacy`, `0–1` scaled `×100`)
  3. `DCGM_FI_DEV_GPU_UTIL_RATIO` (`openmetrics`, `0–1` scaled `×100`)
  4. `DCGM_FI_DEV_GPU_UTIL` (`legacy`, `0–100`)
- **Framebuffer preference per timestamp (all output in bytes):**
  - `DCGM_FI_DEV_FB_USED_BYTES` / `DCGM_FI_DEV_FB_FREE_BYTES` (`openmetrics`) over `DCGM_FI_DEV_FB_USED` / `DCGM_FI_DEV_FB_FREE` (`legacy`, `MiB × 1048576`).
  - `fbTotalBytes` is observed `used + free` from the latest timestamp where both were present for compatible attributions (never pairing pod-attributed `FB_USED` with unattributed whole-GPU `FB_FREE` on a shared GPU).
- **Node & device identity:** Matches `hostname`, `Hostname`, `node`, and `kubernetes_node` (preferring live cached Kubernetes Nodes), and accepts both uppercase `UUID` and lowercase `uuid` alongside `gpu`, `device`, `GPU_I_ID`, `GPU_CI_ID`, and `GPU_I_PROFILE`. When MIG slice series exist for a physical GPU at a given timestamp, parent-GPU-only compute, framebuffer-used, and framebuffer-free samples at those timestamps are suppressed metric-by-metric so phantom parent rows drop while preserving pre-MIG history and parent-scope readings when the corresponding slice metric is unavailable.
- **Schema summary:** Top-level `schema` reports `openmetrics`, `legacy`, `mixed` (both contributed winning points across devices or a mid-range exporter upgrade), or `none`.

## Attribution provenance & sharing honesty

Every returned device carries both `provenance` and `readingScope` (`"pod"` or `"device"`):

- **`uid_verified`:** `pod_uid` matched the live cached Kubernetes Pod's UID (and Node placement agreed when the device node is a live cached Node).
- **`pod_label_only`:** Series carried `exported_pod`/`pod` and `exported_namespace`/`namespace` (accounting for per-target `honor_labels: true` vs `false`, while ignoring `dcgm-exporter` self-labels) without live UID verification.
- **`device_only`:** Unassigned GPU, `pod_uid` or live Node placement mismatch (`attributionMismatch: true`), shared physical GPU (`readingScope: "device"`), or RBAC-redacted Pod (`podAccessWithheld: true`).

Sharing modes (`sharing`, using `pkg/accelerators.SharingMode`; `dra` is never emitted by DCGM telemetry):

- **`exclusive`:** Pod informer is synced (`InformerSynced("pods")`), affirmative 1:1 node evidence exists (`nvidia.com/gpu.replicas=1` with no conflicting count, or `cloud.google.com/gke-accelerator-count` / `nvidia.com/gpu.count` is at least the advertised `nvidia.com/gpu` capacity/allocatable with no sharing strategy), and no sharing signal is active.
- **`mig`:** Unshared NVIDIA Multi-Instance GPU partitioning (direct DCGM MIG slice labels `GPU_I_ID`, `GPU_CI_ID`, `GPU_I_PROFILE` backed by cached Node evidence, all-MIG Node capacity, GKE `cloud.google.com/gke-gpu-partition-size`, or active `nvidia.com/mig.strategy=single` with a valid `-MIG-<profile>` in `nvidia.com/gpu.product`, excluding `-MIG-INVALID`). When MIG time-slicing or MPS is active on the slice (per-profile `nvidia.com/mig-<profile>.sharing-strategy` / `.replicas` / `-SHARED` on `.product`, `.shared` key suffix, node `sharing-strategy`, or GKE `cloud.google.com/gke-gpu-sharing-strategy`), `sharing` reports `time_sliced` or `mps` with `readingScope: "device"` while co-residency stays scoped to series-observed Pods on that slice rather than the whole node.
- **`time_sliced`:** Explicit `sharing-strategy=time-slicing` (or GKE `cloud.google.com/gke-gpu-sharing-strategy=time-sharing`), `-SHARED` product suffix, `nvidia.com/gpu.shared` capacity/allocatable, `replicas > 1` or GKE `cloud.google.com/gke-max-shared-clients-per-gpu > 1` (even when `nvidia.com/mps.capable=true` is present), or `capacity["nvidia.com/gpu"] > nvidia.com/gpu.count` when `nvidia.com/gpu.replicas` is not explicitly `1`.
- **`mps`:** Explicit `sharing-strategy=mps` (per-profile `nvidia.com/mig-<profile>.sharing-strategy=mps` first, then node `nvidia.com/gpu.sharing-strategy=mps`, or GKE `cloud.google.com/gke-gpu-sharing-strategy=mps`). Hardware capability alone (`nvidia.com/mps.capable=true`) never implies active MPS.
- **`hami`:** HAMi Node/Pod resources (`nvidia.com/gpumem`, `nvidia.com/gpucores`, `nvidia.com/gpumem-percentage`, `nvidia.com/vgpu`) or `hami.io/*` labels/annotations.
- **`unknown`:** Missing Node cache, unsynced or namespace-pinned Pod cache, unlabeled GPU capacity without affirmative 1:1 count/replica evidence (which preserves `readingScope: "pod"` when a single Pod is attributed and no positive sharing signal exists), conflicting `replicas=1` vs `capacity > gpu.count` (e.g. heterogeneous nodes or stale labels, which forces `readingScope: "device"`), conflicting GKE vs NVIDIA physical counts, conflicting strong HAMi and explicit NVIDIA sharing strategies (forces `readingScope: "device"`), invalid `replicas`, unrecognized `sharing-strategy`, disagreeing MIG profiles when telemetry lacks a matching profile, or runtime sharing evidence (`vgpu` label or multi-Pod same-timestamp co-residency) without configuration labels (which forces `readingScope: "device"`).

Rules for shared devices (`time_sliced`, `mps`, `hami`, shared MIG, invalid/unrecognized strategy, conflicting sharing/count evidence, disagreeing shared MIG profiles, or runtime sharing/co-residency):

- Readings stay physical/slice-device scoped (`readingScope: "device"`, `provenance: "device_only"`, `pod: nil`) and are **never divided across co-resident Pods**. Under `KubernetesVirtualGPUs=true`, `dcgm-exporter` attaches `vgpu` both to per-process `DEV_GPU_UTIL*` / `FB_USED*` series and to fallback copies when process collection fails; those `vgpu`-labeled series have ambiguous provenance, so they are withheld from whole-device compute/used metrics (regardless of whether `pod` labels were retained) and unattributed whole-device series win tie-breaks over per-pod series. Whenever withholding leaves compute or framebuffer-used readings without a whole-device substitute (including when `FB_FREE` or `GR_ENGINE` survives), `reason` explicitly reports the omission.
- On workload routes, if the caller lacks cluster-scoped `get nodes`, `coResidentPods` only includes visible series-observed Pods and `coResidentWithheld` is suppressed to `0` so namespace-scoped callers cannot count hidden other-tenant GPU Pods on the node.

## Phase-1 boundaries & design notes

- **Cluster scope (`ViewScopeUnlabeled`):** GPU routes follow Radar's repo-wide `ResolveChartScope` contract (`internal/prometheus/view_scope.go`). Single-cluster OSS backends without partition labels return `ViewScopeUnlabeled` (`Withheld: false`), while ambiguous multi-cluster stores fail closed with `scope_unprovable`.
- **Lean range samples:** `GPUSamplePoint` intentionally carries only numeric values (`timestamp`, `computePercent`, `fbUsedBytes`, `fbFreeBytes`) to keep 7d/14d payloads compact. Pod attribution and `distinctPodUids` live on `GPUDeviceTelemetry`. The efficiency advisory reads per-sample attribution server-side (below) rather than inferring it from chart samples.
- **Instant sample timestamps:** Instant queries use Prometheus's evaluation timestamp bounded by Prometheus's lookback delta (default 5m, matching `gpuMaxFreshSampleAge = 5m`). `lastSampleTimestamp` reflects the latest timestamp across merged compute and framebuffer samples on the device timeline, while `sampleAgeSeconds` and `fresh` track the latest compute sample when `computePercent` is present (falling back to `lastSampleTimestamp` when compute is absent).

## Efficiency advisory

Whether one Pod's GPU has been compute-quiet: graphics-engine activity (or GPU utilization where profiling metrics are absent) with a time-weighted p95 under 5% for 24 hours. It judges compute only; memory in use is reported as a fact and never decides it. The rules and every suppression reason live in `pkg/gpuadvisory`.

**Off unless the operator sets `RADAR_GPU_ADVISORY`.** Two levels:

| Value | Capabilities | UI |
|---|---|---|
| unset, or anything else | neither flag | Nothing, and no request. The routes answer 404 and MCP answers `gpuAdvisoryError`. |
| `on` (also `1`, `true`) | `gpuAdvisory: true` | Firing GPUs and the Pod UID setup hint only. |
| `validation` | `gpuAdvisory: true`, `gpuAdvisoryValidation: true` | Also one "No advisory: …" line per GPU that did not fire. |

REST and MCP answer the same in both levels, with a decision and reason for every GPU; only the UI hides the reasons under `on`. `features.gpuAdvisory` advertises both routes. A Radar that sends `gpuAdvisory` without `gpuAdvisoryValidation` gets the `on` view.

- **Workload, REST:** `GET /api/prometheus/gpu/workloads/{kind}/{namespace}/{name}/advisory`. Same kinds, gate, Pod scope, status codes and cluster-scope checks as the workload route above.
- **Node, REST:** `GET /api/prometheus/gpu/nodes/{name}/advisory`. The node route's gate (`get nodes`, refused with 403 before any query) and its Pod redaction: a GPU whose Pod is in a namespace the caller cannot `get pods` in (or outside the cache's namespaces) reads `access_denied` and names no Pod. Each GPU is judged on its current Pod's own samples, other Pods and earlier incarnations dropped as the workload read does, so it gets the same decision as on that workload's Metrics tab. A firing GPU carries `workload`: the Pod's controller, followed by owner reference UID through `pkg/ownership` one hop further from a ReplicaSet to its Deployment or from a Job to its CronJob when the caller can `get` that ReplicaSet or Job. A controller the caller cannot read is still named (the reference is on an object it read); one that is gone or was replaced by a same-named object ends the walk. The Node page badges that device "compute-quiet 24h" and links to the workload, or to the Pod when it has no controller.
- **MCP:** `get_resource` with `include=gpu-advisory` on a Node or the workload kinds. It adds the matching route's gate to `get_resource`'s own read check (`get nodes` for a Node; for a workload the same gate function as REST: `get` on the kind in its namespace, plus `list pods` for a controller), and returns the same response, built by the same function. Like `include=gpu`, a target that cannot be using a GPU answers `status: no_gpu_requested` without a Prometheus query.

**Scale pointer.** When every GPU of a Deployment or StatefulSet fires, the workload response carries `reviewedActions`, a list of pointers each with `action_id` (`apps/Deployment/scale` or `apps/StatefulSet/scale`), `target` (`{namespace, name}`, as that action's preview takes it) and `evidence` (`gpu_advisory:compute_quiet`, then `gpu_device:<node>/<uuid or index>` per GPU). Each pointer has the same shape as the `reviewed_actions` on Issues. One busy or unjudged GPU means no pointer: scaling down would take that GPU too. So does one the read did not see: every current Pod must show as many GPUs as it requests, no current Pod may hold a resource claim (its GPU count is not in its requests), and the Pod list must not be cut by the 500-Pod cap. A pointer is not an approval; running it still takes the action's preview and execute. The UI's only control for it is "Scale on Overview", shown only when the response carries the pointer, the caller can scale the workload, and the advisory's last refresh succeeded.

The read queries the 24h window at a 1-minute step, at most four queries at a time under the one request timeout. It reads only what the rules use: the compute metrics, framebuffer used (evidence only) and never framebuffer free. Compute metrics are also read under `timestamp()` at the same step: a step whose reading was scraped more than a minute before it is a repeat (Prometheus's lookback, where no staleness marker ended the series) and is dropped, so an outage counts as a gap and an old reading is not fresh. Readings without any scrape times read `query_failed`, not a missing series. Each sample keeps its own `pod_uid`, provenance (classified per sample like the device summary: `uid_verified`, `pod_label_only`, or `device_only` on a mismatch or shared device), device and node. Sharing mode is the device's read-time classification for every sample: Node labels have no history in Prometheus, so a sharing change shows only through the same-timestamp multi-Pod signal. A workload read queries only its own Pods, so for each exclusive GPU it also reads every Pod on that GPU by UUID; two Pods reporting at one timestamp make it `sharing_unknown`, without naming the other Pod. A Pod holding a resource claim reads `dra`. Workload filtering drops earlier Pod incarnations before evaluation, so a recreated Pod reads as `window_incomplete` until it has a full window of its own; so does any Pod created less than 24h ago, even when its first reading falls within the 10-minute allowance at the window start. A Pod the cache no longer holds reads `pod_recreated`. Every sample carries the device's UUID; a device whose readings name no UUID reads `device_unknown`.

Response: `status` (the telemetry state; `devices` is empty unless `available`), `windowSeconds`, `thresholdPercent`, and per GPU its `sharing` (as on telemetry) and `fire` with `p50Percent`, `p95Percent`, `windowStart`, `windowEnd` and `vramUsedBytes` when collected, or one `reason` from `pkg/gpuadvisory`. Serving Pods (KServe InferenceService and LLMInferenceService, Knative Service, KubeRay RayService, recognized by their controllers' Pod labels) read `serving`. `no_pod_uid` means dcgm-exporter runs without `--kubernetes-enable-pod-uid`, its default; the UI says so for a GPU that has a Pod. A GPU with no Pod on it (readings attributed to no Pod) reads `device_only`, never `no_pod_uid`.

### Fleet read: `GET /api/gpus/advisories`

Every GPU the caller can see, judged by the same node advisory (no second rule set). Same `RADAR_GPU_ADVISORY` toggle: 404 while it is off. `features.gpuAdvisoryFleet` advertises the route. The `/gpus` Overview and the Home Capacity card read it ([gpus.md](gpus.md#scope-access--capacity-split)).

**One background read per metrics connection, under Radar's identity.** The first request starts it; every later request only reads what it holds. It reads each Node holding a bound Pod with an exclusive whole-GPU request (the only GPUs the advisory can fire for), with the node advisory read above, and keeps each Node's decisions with the time it was read. Bounds, all Go durations, a minute at least:

| Setting | Default | |
|---|---|---|
| `RADAR_GPU_ADVISORY_FLEET_REFRESH` | `10m` | Each Node is read again at most this often. A decision can be this old plus one pass. |
| `RADAR_GPU_ADVISORY_FLEET_PASS_DEADLINE` | `3m` | One pass stops here. Nodes it did not reach are read first by the next pass, 10 seconds later (never read first, then oldest), so a large fleet takes several passes and no Node is starved. |
| `RADAR_GPU_ADVISORY_FLEET_IDLE_STOP` | `30m` | Refreshing stops after this long without a request, and the next request starts it again. |

A Node read older than two refresh intervals and a pass (23 minutes by default) is withheld as `evaluation_expired` until it is read again, so failing or stopped refreshes never keep old decisions counted as current.

A pass resolves cluster scope and the fleet-wide DCGM presence probe once, then reads two Nodes at a time; every query of the pass, probes included, goes through one limiter of four concurrent queries. Each Node read keeps the 25s query timeout; a Node whose read fails (for example a high-churn Node over Prometheus's 10 MiB response cap) reads `query_failed` and the others are unaffected. Decisions are dropped, and a pass in flight publishes nothing more, when the metrics backend changes (discovery generation or backend epoch); closing the connection stops the read. Rough load at 1000 GPUs on 125 Nodes: 125 Node reads of 3-6 range queries each per 10 minutes. When Radar's Pod cache does not cover every namespace (`--namespace-scope`, or a namespace-limited ServiceAccount) no GPU can be proven unshared: the read never runs and the response says `status: pod_cache_scoped`.

**Projected per request, never cached per user.** The denominator is the caller's `/gpus` Pods (the Workloads tab's list scope and coverage): every bound, non-terminal Pod's requests on an exclusive whole-GPU class, so a GPU without a decision is counted as not judged instead of disappearing. A held decision counts for a Pod only when its Pod UID is the live Pod's: deleted, recreated or moved Pods drop it. Decisions whose readings carry no Pod UID (`no_pod_uid`, `pod_label_only`) are joined by name, only for their reason. Rows, counts, coverage and the oldest read time come from the caller's Pods only, so a hidden namespace never shows in any of them. A caller who cannot `list nodes` has no proven exclusive GPUs (`*/gpu` stays neutral without its Node): they get the rows and `computeQuietGpus`, with `classSplit: needs_node_access`, `classes: []` and `coverage.total: null`. Workload rows use `/api/gpus/workloads` IDs and root resolution.

Response: `status` (`available`, `pod_cache_scoped`, `prometheus_unavailable`), `mode` (`on` or `validation`), `windowSeconds`, `thresholdPercent`, `refreshIntervalSeconds`, `computeQuietGpus`, `lowerBound` (the caller's Pod read is partial for the selected namespaces), `coverage` (`judged` = active + compute-quiet, `total`, `oldestEvaluatedAt`), `classSplit`, `classes` (per exclusive class: `requested = active + computeQuiet + notJudged`, with `notJudgedByReason`), `rows` (per workload: `computeQuietGpus` and its GPUs, each the node advisory's device decision plus `evaluatedAt`; at most 200, `rowsTotal` counts them all) and `selectedNamespaces`. `active` means only `activity_above_threshold`: a serving, shared or unmeasured GPU is not judged. Not-judged reasons are `pkg/gpuadvisory`'s, the Node read's telemetry state, `not_evaluated` (its Node was not read yet), `evaluation_expired`, `no_reading` (its Node was read but showed no decision for it), `pod_cache_scoped` or `prometheus_unavailable`. Unlike the per-workload and per-Node routes, `rows` hold only firing GPUs under `on`; `validation` also lists every other GPU with a decision. The counts and reasons are the same in both modes.
