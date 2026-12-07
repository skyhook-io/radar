# GPUs Workspace (`/gpus`)

The `/gpus` workspace provides a unit-honest accelerator inventory, device view, and workload view inside Resources → Integrations.

## Discovery

Radar shows the **GPUs** row under Resources → Integrations when the caller can observe **any** real GPU evidence across readable namespaces (evaluated independently of the Namespace Picker, within caller RBAC and any `--namespace-scope` deployment pin):

1. A `Node` advertising `status.allocatable > 0` on a recognized GPU count key (`*/gpu`, `nvidia.com/gpu.shared`, `nvidia.com/mig-*`, `nvidia.com/vgpu`, `gpu.intel.com/i915`, `gpu.intel.com/xe`).
2. A non-terminal `Pod` in a readable namespace requesting a recognized GPU count key.
3. A non-finished Kueue `Workload` (`kueue.x-k8s.io`) requesting a recognized GPU count key.
4. A populated GPU DRA `ResourceSlice` (`resource.k8s.io`, known GPU driver with at least one whole-GPU device) or a typed GPU `ResourceClaim`.

Operator CRDs alone (`ClusterPolicy`, `NVIDIADriver`, `DeviceConfig`), zero-node Karpenter `NodePool`s, terminal Pods, finished Kueue Workloads, and non-GPU-only clusters (Neuron/TPU/Gaudi without GPUs) never trigger `/gpus` discovery.

## Accelerator-Class Ledger & Unit Honesty

- Classes group by `(family, vendor, product, sharing, migProfile, resourceKey, unit)` and report plain per-unit `Allocatable` and `Requested` quantities.
- Different units (`gpu`, `mig_slice`, `share`, `vgpu`, `dra_device`, `neuron_device`, `neuron_core`, `tpu_chip`, `gaudi_card`) are never summed together.
- Sharing mode is resolved strictly from node/device labels and annotations; unlabeled `nvidia.com/gpu` renders as **Sharing unknown** rather than assuming exclusive physical cards.
- Physical GPU inventory is computed once per Node from provable device or parent evidence (`nvidia.com/gpu.count` outside single-mode MIG, `nvidia.com/gpu.replicas`, or HAMi node registration), independently of class rows, so MIG slices and virtual shares are never double-counted.
- Non-GPU accelerators (AWS Neuron, Google TPU, Intel Gaudi) appear under **Other accelerators (not counted as GPUs)**.

## Scope, Access & `/capacity` Split

- **Overview (`/gpus`)** and **Devices (`/gpus/devices`)** keep hardware supply cluster-wide. Single-node classes link directly to that Node; multi-node classes open `/gpus/devices?class=<id>`.
- **Workloads (`/gpus/workloads`)** applies the Namespace Picker and resolves each GPU Pod up to its highest readable controller root through `pkg/ownership`, counting each Pod once.
- When `list nodes` is denied, `/api/gpus/*` returns HTTP 200 with `coverage.nodes.state = "denied"`, collapses classes to requested-by-caller rows from readable Pods, and links to `/gpus/workloads` instead of `/capacity`.
- Cluster scheduling bars, node provisioning, and Kueue admission remain owned by `/capacity`; `/gpus` links there when accessible.

## API

All endpoints are advertised by `FeatureCapabilities.gpuWorkspace`:

- `GET /api/gpus/workspace?namespaces=&view=` — discovery, coverage, physical inventory, accelerator classes, bounded GPU-related Issues (cap 5), telemetry status, waiting summary, and namespace workload counts (`view=sidebar` returns a lightweight discovery + attention-count response without telemetry probes or ownership walks).
- `GET /api/gpus/devices?class=&q=&limit=&offset=` — bounded, searchable, paginated node/device rows ordered problems first.
- `GET /api/gpus/workloads?namespaces=&class=&q=&limit=&offset=` — bounded, searchable, paginated root GPU workloads.
