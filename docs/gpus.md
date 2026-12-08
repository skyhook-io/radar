# GPUs Workspace (`/gpus`)

The `/gpus` workspace is a standalone top-level view on the primary navigation rail (positioned between **Capacity** and **Cost**) that provides a unit-honest accelerator inventory, device view, and workload view.

## Discovery

Radar shows the top-level **GPUs** rail item (and `Go to GPUs` in the command palette) when the caller can observe **any** real GPU evidence across readable namespaces (evaluated independently of the Namespace Picker, within caller RBAC and any `--namespace-scope` deployment pin):

1. A `Node` advertising `status.allocatable > 0` on a recognized GPU count key (`*/gpu`, `nvidia.com/gpu.shared`, `nvidia.com/mig-*`, `nvidia.com/vgpu`, `gpu.intel.com/i915`, `gpu.intel.com/xe`).
2. A non-terminal `Pod` in a readable namespace requesting a recognized GPU count key.
3. A non-finished Kueue `Workload` (`kueue.x-k8s.io`) requesting a recognized GPU count key.
4. A populated GPU DRA `ResourceSlice` in the winning pool generation (`resource.k8s.io`, known GPU driver with at least one retained device — excluding entries whose explicit `type` attribute is non-`"gpu"`, retaining untyped entries) or an allocated GPU `ResourceClaim` (`status.allocation.devices.results[].driver` referencing a known GPU driver).

Operator CRDs alone (`ClusterPolicy`, `NVIDIADriver`, `DeviceConfig`), zero-node Karpenter `NodePool`s, terminal Pods, finished Kueue Workloads, and non-GPU-only clusters (Neuron/TPU/Gaudi without GPUs) never trigger `/gpus` discovery.

## Accelerator-Class Ledger & Unit Honesty

- Classes group by `(family, vendor, product, sharing, resourceKey, optional migProfile, optional sharingFactor > 1)` and report plain per-unit `allocatable` and `requested` quantities. Because `product` derives from mutable node/DRA labels, treat `class.id` as an opaque per-observation key rather than a stable cross-cluster join ID.
- Different units (`gpu`, `mig_slice`, `share`, `vgpu`, `dra_device`, `dra_claim`, `neuron_device`, `neuron_core`, `tpu_chip`, `gaudi_card`) are never summed together. `unitLabel` always carries the plural display noun; `unit` is the machine-readable enum.
- Sharing mode (`exclusive`, `mig`, `time_sliced`, `mps`, `hami`, `dra`, `unknown`) is resolved from node labels/annotations and resource-key conventions (or `dra` for DRA ResourceSlices). Unlabeled `nvidia.com/gpu` renders as **Sharing unknown** rather than assuming exclusive physical cards.
- For DRA classes, `resourceKey` uses the synthetic `"dra:<driver>"` identifier and `requested` is `unknown` (DRA claim demand is not summed into class rows yet). Non-node-local DRA pool slices leave `nodeName: ""` and populate `poolName`.
- Physical GPU inventory is computed once per identified GPU Node from provable physical card evidence (`nvidia.com/gpu.count` outside single-mode MIG, `nvidia.com/gpu.replicas`, or HAMi `GPU-` physical UUIDs), independently of class rows, so MIG slices and virtual shares are never double-counted. `provableNodes` and `observedGpuNodes` are omitted when Node inventory is unreadable.
- Non-GPU accelerators (`family: "other_accelerator"` — AWS Neuron, Google TPU, Intel Gaudi) appear under **Other accelerators (not counted as GPUs)** once GPUs open the workspace.

## Scope, Access & `/capacity` Split

- **Overview (`/gpus`)** answers three operator questions from Kubernetes data alone: (1) how GPUs are allocated — a summary headline (`whole GPUs / GPUs · requested · unallocated · GPU requests pending`), fixed 100%-of-allocatable per-class allocation bars, an **In their own units** sub-group for MIG/shared/DRA/non-GPU accelerators, physical card inventory, and compact telemetry status; (2) **Needs attention** — inline Issues-backed GPU faults and pending workloads grouped by canonical Radar Issue ID/Owner with affected Pod count, GPU demand, and waiting age, linking to `/issues` and `/capacity` (with a terse GPU Kueue awaiting count); and (3) **Who holds GPUs** — top-8 server-side bound-Pod rankings grouped by **Workload** or **Namespace** (honoring the Namespace Picker, with exact namespace drill-down into `/gpus/workloads?namespaces=<ns>`).
- **Devices (`/gpus/devices`)** keeps hardware supply cluster-wide. Single-node classes with `exact` node certainty link directly to that Node; multi-node classes open `/gpus/devices?class=<id>`.
- **Workloads (`/gpus/workloads`)** applies the Namespace Picker and resolves each active accelerator-requesting Pod (including DRA-only Pods referencing readable GPU `ResourceClaim`s) up to its highest readable controller root through `pkg/ownership` with exact per-hop `get` authorization (`agentOwnershipAccess`), counting each Pod once.
- When `list nodes` is denied, `/api/gpus/*` returns HTTP 200 with `coverage.nodes.state = "denied"`, collapses extended-resource classes to requested-only rows from readable Pods (while independently readable DRA slices remain visible), omits `provableNodes`/`observedGpuNodes`, keeps node-denied holder requests in neutral `otherUnits`, omits unallocated totals, and links to `/gpus/workloads` instead of `/capacity`.
- `waiting.unscheduledGpuPods` and `waiting.unscheduledGpuRequests` count non-terminal, unbound GPU Pods (and their neutral scheduling-effective `*/gpu` request totals) excluding deleting, scheduling-gated (e.g. Kueue pre-admission), and DaemonSet Pods. `waiting.kueueAwaitingWorkloads` carries a terse count of GPU Kueue Workloads actively awaiting admission (reusing `pkg/schedulinginsight.KueueClassification.ActivelyAwaitingAdmission`) linking to `/capacity`. Cluster scheduling bars, node provisioning, and Kueue reason/queue tables remain owned by `/capacity`.

## API Contract (`FeatureCapabilities.gpuWorkspace`)

- `GET /api/gpus/workspace?namespaces=` — returns `GPUWorkspaceResponse`: discovery (`discovered`, `discoverySources` from `nodes | pods | kueueWorkloads | resourceSlices | resourceClaims`), `coverage` (all five source keys), `physicalInventory`, `classes` (`[]`, with per-node `unallocated` and optional `notAllocatable` when `capacity > allocatable`), capped grouped `attention` (`[]`, max 5, with optional `affectedCount`, `gpuRequested`, `waitingSince`) + `attentionTotal`/`deviceAttentionCount`/`workloadAttentionCount`/`attentionLowerBound`, `waiting` (`unscheduledGpuPods`, `unscheduledGpuRequests`, optional `kueueAwaitingWorkloads`), `capacityAccessible`, and (when discovered) `telemetry` (`prometheus_unavailable | not_queried | configured_failed`), `workloadsInScope`, and optional `holders` (top-8 bound-Pod `byWorkload` and `byNamespace` rankings scoped by `?namespaces=` with structured `otherUnits`).
- `GET /api/gpus/workspace?view=sidebar` — returns the minimal discovery-only `GPUWorkspaceSidebarResponse` DTO (`context`, `discovered`) with early positive exit and without issue composition, ownership walks, or telemetry probes.
- `GET /api/gpus/devices?class=&q=&limit=&offset=` — bounded (`limit` default 50, max 200; `offset` 0-based), searchable, paginated `DeviceRow` list ordered problems first, plus unfiltered `classes` catalog for filter labels.
- `GET /api/gpus/workloads?namespaces=&class=&q=&limit=&offset=` — bounded, searchable, paginated `GPUWorkloadRow` list (`status: running | pending | degraded`; `nodes` holds a sorted 5-node preview while `nodeCount` reports all distinct bound nodes and `?q=` searches the full node set), plus `visibleTotal`, `selectedNamespaces`, and unfiltered `classes` catalog.
