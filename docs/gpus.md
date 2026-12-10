# GPUs Workspace (`/gpus`)

The `/gpus` workspace is a standalone top-level view on the primary navigation rail (positioned between **Capacity** and **Cost**) providing a unit-honest accelerator inventory, device view, and workload view.

## Discovery

Radar shows the top-level **GPUs** rail item (and `Go to GPUs` in the command palette) when the caller can observe **any** real GPU evidence across readable namespaces (evaluated independently of the Namespace Picker, within caller RBAC and any `--namespace-scope` deployment pin):

1. **GPU Nodes:** a `Node` advertising `status.allocatable > 0` or `status.capacity > 0` on a recognized GPU count key (`*/gpu`, `nvidia.com/gpu.shared`, `nvidia.com/mig-*`, `nvidia.com/vgpu`, `gpu.intel.com/i915`, `gpu.intel.com/xe`).
2. **GPU Pods:** a non-terminal `Pod` in a readable namespace requesting a recognized GPU count key.
3. **Kueue GPU Workloads:** a non-finished Kueue `Workload` (`kueue.x-k8s.io`) requesting a recognized GPU count key.
4. **GPU DRA inventory or claims:**
   - A populated `ResourceSlice` (`resource.k8s.io`) in the winning pool generation from a known GPU driver with whole-GPU (`""`, `"gpu"`, `"amdgpu"`), `"mig"`, or AMD partition (`"amdgpu-partition"`, `"amdgpu-synthetic-partition"`) devices.
   - Static DRA MIG and AMD partition devices without shared/consumed counters are counted per profile; counter-backed/overlapping dynamic placements stay `unquantified`.
   - Devices carrying `NoSchedule`/`NoExecute` taints remain in advertised `allocatable` supply and are surfaced separately in `taintedCount` (claims with matching tolerations can still schedule onto them).
   - An allocated GPU `ResourceClaim` whose non-`adminAccess` `status.allocation.devices.results[].driver` names a known GPU driver (`adminAccess: true` diagnostic attachments are excluded so monitoring pods do not appear as GPU holders or trigger discovery).
   - While a known GPU DRA driver's winning pool generation is still publishing (`observedSlices < spec.pool.resourceSliceCount`), `?view=sidebar` keeps discovery open and `/api/gpus/workspace` reports `coverage.resourceSlices.state = "syncing"`.

Operator CRDs alone (`ClusterPolicy`, `NVIDIADriver`, `DeviceConfig`), zero-node Karpenter `NodePool`s, terminal Pods, finished Kueue Workloads, and non-GPU-only clusters (Neuron/TPU/Gaudi without GPUs) never trigger `/gpus` discovery.

## Accelerator-Class Ledger & Unit Honesty

- Classes group by `(family, vendor, product, sharing, resourceKey, optional migProfile, optional sharingFactor > 1)` and report plain per-unit `allocatable` and `requested` quantities. Because `product` derives from mutable node/DRA labels, treat `class.id` as an opaque per-observation key rather than a stable cross-cluster join ID.
- Different units (`gpu`, `mig_slice`, `share`, `vgpu`, `dra_device`, `dra_claim`, `neuron_device`, `neuron_core`, `tpu_chip`, `gaudi_card`) are never summed together. `unitLabel` carries the plural display noun; `unit` is the machine-readable enum.
- Sharing mode (`exclusive`, `mig`, `time_sliced`, `mps`, `hami`, `dra`, `unknown`) is resolved from node labels/annotations and resource-key conventions (or `dra` for DRA ResourceSlices). Unlabeled `nvidia.com/gpu` renders as **Sharing unknown** rather than assuming exclusive physical cards.
- For DRA classes, `resourceKey` uses the synthetic `"dra:<driver>"` identifier and `requested` is `unknown` (DRA claim demand is not summed into class rows yet). Non-node-local DRA pool slices leave `nodeName: ""` and populate `poolName`.
- Physical GPU inventory is computed once per identified GPU Node from provable physical card evidence (`nvidia.com/gpu.count` outside single-mode MIG, `nvidia.com/gpu.replicas`, or HAMi `GPU-` physical UUIDs), independently of class rows, so MIG slices and virtual shares are never double-counted. `provableNodes` and `observedGpuNodes` are omitted when Node inventory is unreadable.
- Non-GPU accelerators (`family: "other_accelerator"` — AWS Neuron, Google TPU, Intel Gaudi) appear under **Separate units · excluded from headline** alongside MIG/shared/DRA classes (and unconfirmed-sharing classes when exclusive GPUs are also present) once GPUs open the workspace.

## Scope, Access & `/capacity` Split

- **Overview (`/gpus`)** answers three operator questions from Kubernetes data alone:
  - **Fleet allocation:** headline summary (`whole GPUs` when exclusive GPUs are present, or `GPU units` when only unconfirmed-sharing `*/gpu` keys exist — never summing the two — plus `requested · unallocated · GPU pods pending`, labeled as Kubernetes allocation), fixed 100%-of-allocatable per-class occupancy bars, a **Separate units · excluded from headline** sub-group, physical card inventory, and compact Prometheus connection status.
  - **Needs attention:** cluster-wide Issues-backed GPU faults and pending workloads grouped by canonical Radar Issue ID within the caller's authorized ownership boundary (with affected Pod count, GPU demand, waiting age, and rebound `redacted:<id>` IDs + Pod `issueTarget` fallback when the authorized root diverges from the Issue's own owner), linking to `/issues`, `/gpus/devices`, `/gpus/workloads`, and `/capacity/demand` (falling back to `/capacity` when Karpenter `NodePools` are denied).
  - **Who holds GPUs:** top-8 server-side bound-Pod rankings grouped by **Workload** or **Namespace** (honoring the Namespace Picker, keeping MIG/shared/DRA/node-denied holdings structured in `otherUnits`, reporting omitted non-exclusive holders beyond the top-8 preview, and drilling into `/gpus/workloads?ns=<ns>` via a local URL filter without mutating the global Namespace Picker).
- **Devices (`/gpus/devices`)** keeps hardware supply cluster-wide. Single-node classes with `exact` node certainty link directly to that Node; multi-node classes open `/gpus/devices?class=<id>`. DRA rows display their `sliceName` and open the `ResourceSlice` drawer when `get resourceslices` is allowed.
- **Workloads (`/gpus/workloads`)** applies the Namespace Picker (or a local `?ns=<ns>` / `?scope=all` drill-down chip) and resolves each active accelerator-requesting Pod up to its highest readable controller root through `pkg/ownership` with exact per-hop `get` authorization (`agentOwnershipAccess`), counting each Pod once.
- When `list nodes` is denied, `/api/gpus/*` returns HTTP 200 with `coverage.nodes.state = "denied"`, collapses extended-resource classes to requested-only rows from readable Pods (while independently readable DRA slices remain visible), omits `provableNodes`/`observedGpuNodes`, keeps node-denied holder requests in neutral `otherUnits`, marks `unallocated` as `unknown`, and links to `/gpus/workloads` instead of `/capacity`.
- `waiting.unscheduledGpuPods` and `waiting.unscheduledRequestsByKey` count non-terminal, unbound GPU Pods (excluding deleting, scheduling-gated, and DaemonSet Pods) and their per-resource-key requests. `waiting.kueueAwaitingWorkloads` carries a terse count of GPU Kueue Workloads actively awaiting admission (reusing `pkg/schedulinginsight.KueueClassification.ActivelyAwaitingAdmission`). Cluster scheduling bars, node provisioning, and Kueue queue tables remain owned by `/capacity`.

## API Contract (`FeatureCapabilities.gpuWorkspace`)

- `GET /api/gpus/workspace?namespaces=` (`GPUWorkspaceResponse`):
  - **Discovery & coverage:** `discovered`, `discoverySources` (`nodes | pods | kueueWorkloads | resourceSlices | resourceClaims`), `coverage` (all 5 source keys), `forcedNamespace`, and `unresolvedDemand` (when any readable Pod or Kueue Workload has unresolved DRA demand).
  - **Supply ledger:** `physicalInventory` and `classes` (`[]`, carrying `allocatable`, `requested`, `unallocated`, optional `maxNodeUnallocated` when fragmented across multi-node schedulable GPUs, optional `unavailableUnallocated`, optional `excessRequested`, extended-resource `notAllocatable`, DRA `taintedCount` scoped to the same pool set as `allocatable`, `poolIncomplete`, `poolDuplicate`, and `unquantified`).
  - **Attention & waiting:** `attention` (up to 50 folded items in one snapshot, previewing 5 locally), `attentionTotal`, `deviceAttentionCount`, `workloadAttentionCount`, `attentionLowerBound`, and `waiting` (`unscheduledGpuPods`, `unscheduledRequestsByKey`, optional `kueueAwaitingWorkloads`).
  - **Holders & links (when discovered):** `prometheus` (`connected | configured_failed | absent | unknown`), `workloadsInScope`, `holders` (top-8 bound-Pod `byWorkload` and `byNamespace` rankings with `gpus`, `otherUnits`, `lowerBound`, and `omittedNonExclusive*`), `capacityDemandAccessible`, and optional `nodeReadOnly`.
- `GET /api/gpus/workspace?view=sidebar` (`GPUWorkspaceSidebarResponse`): minimal discovery-only DTO (`context`, `discovered`) with early positive exit and without issue composition, ownership walks, or telemetry probes.
- `GET /api/gpus/devices?class=&q=&limit=&offset=`: bounded (`limit` default 50, max 200; `offset` 0-based), searchable (Node, pool, `sliceName`, product, resource key, sharing, MIG profile), paginated `DeviceRow` list ordered problems first (with DRA `taintedCount` and `sliceName` separate from extended-resource `notAllocatable`, plus `nodeReadOnly` / `sliceReadOnly`), and unfiltered `classes` catalog.
- `GET /api/gpus/workloads?namespaces=&class=&q=&limit=&offset=`: bounded, searchable, paginated `GPUWorkloadRow` list (`status: running | pending | degraded`; `nodes` holds a 5-node preview while `nodeCount` reports all distinct bound nodes and `?q=` searches the full node set), plus `visibleTotal`, `selectedNamespaces`, `unresolvedDemand`, and unfiltered `classes` catalog.
