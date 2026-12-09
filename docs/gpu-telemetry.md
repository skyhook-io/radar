# GPU telemetry (DCGM)

Radar reads GPU compute utilization and framebuffer memory from your existing Prometheus-compatible backend (Prometheus, VictoriaMetrics, Thanos Query, or Grafana Mimir) scraping NVIDIA DCGM Exporter. It exposes curated, scope-checked, dual-schema endpoints without exposing raw PromQL to the browser.

- **Engine & normalization:** `internal/prometheus/gpu.go`
- **HTTP handlers & RBAC gates:** `internal/prometheus/gpu_handlers.go`
- **Capability flag:** `GET /api/capabilities` advertises `features.gpuTelemetry: true`
- **Demo cluster:** `make gpu-metrics-demo` (fake GPU nodes and a static DCGM exposition, both schemas; see `scripts/gpu-metrics-demo/README.md`)

## Routes

All routes accept an optional `?range=10m|30m|1h|3h|6h|12h|24h|48h|7d|14d` query parameter (omitted/blank performs an instant read; unrecognized non-blank values normalize to `1h`).

| Route | Required RBAC | Notes |
|-------|---------------|-------|
| `GET /api/prometheus/gpu/cluster` | `list pods` (all namespaces) + `list nodes` | Redacts Pod identity on devices in namespaces where the caller lacks `get pods` or the cache is pinned away. |
| `GET /api/prometheus/gpu/nodes/{name}` | `get nodes` | Same per-namespace Pod redaction as cluster scope. |
| `GET /api/prometheus/gpu/workloads/{kind}/{namespace}/{name}` | `get <kind>` in `{namespace}` (+ `list pods` in `{namespace}` for controller kinds) | Accepts `Pod`, `Deployment`, `StatefulSet`, `DaemonSet`, `ReplicaSet`, `Job`, `CronJob` (case-insensitive; canonical casing echoed in `target.kind`). Controller kinds resolve current owned Pods (capped at 500). |

AI clients read the Node and workload routes through MCP `get_resource` with `include=gpu`: the same handler serves it, so the body under `gpu` (an instant read, no `range`), its states and its gate are the route's own. `get_resource`'s own read gate applies first. MCP adds two things: a target that cannot be using a GPU is answered `no_gpu_requested` without querying (decided from the Pods the read would query, or the Node's GPU signals; the REST routes never return this state), and the device list is bounded with a summary over all devices. See [mcp.md](mcp.md).

## Response states

Callers must inspect `status` before interpreting `devices` or device counts. Missing, denied, or failed reads never collapse into `0%`; fresh measured `0%` is returned as `status: "available"` with `computePercent: 0` and `fresh: true`.

| `status` | HTTP | `schema` | Key fields | Meaning |
|----------|------|----------|------------|---------|
| `available` | `200` | `v4.10` \| `legacy` \| `mixed` | `devices[]`, `physicalDeviceCount`, `logicalDeviceCount` | At least one usable curated compute or framebuffer reading matched the target. |
| `prometheus_unavailable` | `200` | `none` | `reason` | No Prometheus backend is configured or reachable. |
| `query_failed` | `200` / `502` / `503` | `none` | `reason` | Upstream query failed, timed out, returned partial/warning data, or cluster cache could not resolve workload Pods. Upstream URLs and raw error bodies are sanitized from `reason` and recorded via `internal/errorlog`. |
| `access_denied` | `403` | `none` | `reason`, `error` | Caller lacks Kubernetes RBAC permission or the cluster cache is namespace-pinned away from the target. Zero Prometheus queries are issued. |
| `scope_unprovable` | `200` | `none` | `reason`, `clusterScope` | `ResolveChartScope` withheld the read because this cluster's identity could not be proven in a shared/multi-cluster store. |
| `exporter_absent` | `200` | `none` | `reason`, `clusterScope` | Prometheus is reachable and passed cluster-scope checks, but the scoped presence probe found zero `DCGM_FI_*` series. |
| `no_series_for_target` | `200` | `none` | `reason`, `clusterScope` | `DCGM_FI_*` series exist in the store, but no usable curated measurements matched this target (including a workload controlling zero current Pods or an exporter missing all 8 curated metrics). |

HTTP `400` (`{"error": ...}`) is returned for unsupported workload kinds, and HTTP `409` when the Prometheus connection changes mid-request.

## Dual-schema normalization & preference

DCGM Exporter v4.9+/v4.10+ switched to OpenMetrics suffixes (`_RATIO`, `_BYTES`) and lowercase `hostname`, while 2.x–4.8 uses percent (or 0–1 `GR_ENGINE_ACTIVE`), MiB counters, and `Hostname`. Radar probes all 8 curated metrics over the requested window (instant or full `?range=` span; only the wildcard `DCGM_FI_.*` fallback caps lookback at `1h`) and normalizes them into a single contract:

- **Compute preference per timestamp (no double-summing):**
  1. `DCGM_FI_PROF_GR_ENGINE_UTIL_RATIO` (`v4.10`, `0–1` scaled `×100`)
  2. `DCGM_FI_PROF_GR_ENGINE_ACTIVE` (`legacy`, `0–1` scaled `×100`)
  3. `DCGM_FI_DEV_GPU_UTIL_RATIO` (`v4.10`, `0–1` scaled `×100`)
  4. `DCGM_FI_DEV_GPU_UTIL` (`legacy`, `0–100`)
- **Framebuffer preference per timestamp (all output in bytes):**
  - `DCGM_FI_DEV_FB_USED_BYTES` / `DCGM_FI_DEV_FB_FREE_BYTES` (`v4.10`) over `DCGM_FI_DEV_FB_USED` / `DCGM_FI_DEV_FB_FREE` (`legacy`, `MiB × 1048576`).
  - `fbTotalBytes` is `used + free` from the latest timestamp where both were observed for compatible attributions (usable VRAM; excludes driver-reserved `FB_RESERVED`).
- **Node & device identity:** Matches `hostname`, `Hostname`, `node`, and `kubernetes_node` (preferring live cached Kubernetes Nodes), and accepts both uppercase `UUID` and lowercase `uuid` alongside `gpu`, `device`, `GPU_I_ID`, `GPU_CI_ID`, and `GPU_I_PROFILE`.
- **Schema summary:** Top-level `schema` reports `v4.10`, `legacy`, `mixed` (both contributed winning points across devices or a mid-range exporter upgrade), or `none`.

## Attribution provenance & sharing honesty

Every returned device carries both `provenance` and `readingScope` (`"pod"` or `"device"`):

- **`uid_verified`:** `pod_uid` matched the live cached Kubernetes Pod's UID (and Node placement agreed when the device node is a live cached Node).
- **`name_matched`:** Series carried `exported_pod`/`pod` and `exported_namespace`/`namespace` (accounting for per-target `honor_labels: true` vs `false`, while ignoring `dcgm-exporter` self-labels) without live UID verification.
- **`device_only`:** Unassigned GPU, `pod_uid` mismatch (`podUidMismatch: true`), shared physical GPU (`readingScope: "device"`), or RBAC-redacted Pod (`podAccessWithheld: true`).

Sharing modes (`sharingMode`):

- **`exclusive`:** Pod informer is synced (`InformerSynced("pods")`), `nvidia.com/gpu.count` is known when `nvidia.com/gpu` capacity is present, and no sharing signal is active.
- **`mig`:** Direct DCGM MIG slice labels (`GPU_I_ID`, `GPU_CI_ID`, `GPU_I_PROFILE`) or all-MIG Node capacity. If MIG time-slicing/MPS (`nvidia.com/gpu.sharing-strategy`, `nvidia.com/gpu.replicas > 1`, `nvidia.com/mig-*.replicas > 1`, `nvidia.com/gpu.shared`, or multi-Pod same-timestamp series) is active on the slice, `readingScope` stays `"device"` and co-residency is scoped to series-observed Pods on that slice rather than the whole node.
- **`time_sliced`:** Explicit `nvidia.com/gpu.sharing-strategy=time-slicing`, `-SHARED` product suffix, `nvidia.com/gpu.shared` capacity/allocatable, `nvidia.com/gpu.replicas > 1`, `capacity["nvidia.com/gpu"] > nvidia.com/gpu.count`, or multiple Pods observed on the same device at the same timestamp.
- **`mps`:** Explicit `nvidia.com/gpu.sharing-strategy=mps`.
- **`hami`:** HAMi Node/Pod resources (`nvidia.com/gpumem`, `nvidia.com/gpucores`, `nvidia.com/gpumem-percentage`, `nvidia.com/vgpu`) or `hami.io/*` labels/annotations.
- **`unknown`:** Missing Node cache, unsynced or namespace-pinned Pod cache, missing `nvidia.com/gpu.count` on a GPU-capacity Node, invalid `nvidia.com/gpu.replicas`, or unrecognized `nvidia.com/gpu.sharing-strategy`.

Rules for shared devices (`time_sliced`, `mps`, `hami`, shared `mig`, invalid/unrecognized strategy):

- Readings stay physical/slice-device scoped (`readingScope: "device"`, `provenance: "device_only"`, `pod: nil`) and are **never divided across co-resident Pods**.
- On workload routes, if the caller lacks cluster-scoped `get nodes`, `coResidentPods` only includes visible series-observed Pods and `coResidentWithheld` is suppressed to `0` so namespace-scoped callers cannot count hidden other-tenant GPU Pods on the node.

## Phase-1 boundaries & design notes

- **Cluster scope (`ViewScopeUnlabeled`):** GPU routes follow Radar's repo-wide `ResolveChartScope` contract (`internal/prometheus/view_scope.go`). Single-cluster OSS backends without partition labels return `ViewScopeUnlabeled` (`Withheld: false`), while ambiguous multi-cluster stores fail closed with `scope_unprovable`.
- **Lean range samples:** `GPUSamplePoint` intentionally carries only numeric values (`timestamp`, `computePercent`, `fbUsedBytes`, `fbFreeBytes`) to keep 7d/14d payloads compact. Pod attribution and `distinctPodUids` live on `GPUDeviceTelemetry`. Downstream efficiency advisory logic must perform its own server-side continuity and exclusivity checks rather than inferring exclusivity from chart sample DTOs.
- **Instant sample timestamps:** Instant queries use Prometheus's evaluation timestamp bounded by Prometheus's lookback delta (default 5m, matching `gpuMaxFreshSampleAge = 5m`). `lastSampleTimestamp` reflects the latest timestamp across merged compute and framebuffer samples on the device timeline, while `sampleAgeSeconds` and `fresh` track the latest compute sample when `computePercent` is present (falling back to `lastSampleTimestamp` when compute is absent).
