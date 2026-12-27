# Node status and removal

This cross-surface contract is implemented in `pkg/health/node_lifecycle.go` and mirrored for raw-node UI in `packages/k8s-ui/src/utils/node-lifecycle.ts`. Shared fixtures compare complete results.

- Active removal requires `ToBeDeletedByClusterAutoscaler:NoSchedule`, `karpenter.sh/disrupted:NoSchedule`, or deletion. A soft autoscaler candidate does not explain readiness loss.
- The SageMaker HyperPod label `sagemaker.amazonaws.com/node-health-status` reads as **Pending replacement (HyperPod)** (`UnschedulablePendingReplacement`) or **Pending reboot (HyperPod)** (`UnschedulablePendingReboot`), amber, with `pending: replacement|reboot`. A pending replacement counts as Removing; a pending reboot does not, because the same node comes back. The label says a repair is due, not that it started: HyperPod acts only with automatic node recovery on, AWS documents a `NoSchedule` taint but no eviction, and the label carries no time. So cordon, uncordon and drain stay available on both, readiness loss stays a problem, and neither raises Removal delayed. An active removal marker or deletion takes over the state. The label's other values change nothing.
- Readiness loss is expected only after a trustworthy removal start; earlier failures and unknown timing remain actionable. CA records Unix seconds; deletion also dates removal. Karpenter's marker alone supplies no start.
- Memory/disk/PID pressure remains critical independently. NetworkUnavailable warns after two minutes; missing/future transition times establish no grace. Known removals warn at 10 minutes and become critical at 30.
- Plain cordon is amber, names no actor and raises no issue. Confirm maintenance finished before uncordoning. GKE host maintenance or upgrades do not establish removal. Kubernetes 1.38's opt-in `DrainInProgress` / `Drained` conditions do not change the node lifecycle label (it stays `Cordoned` because an uncordon outside kubectl or an interrupted drain can leave stale drain conditions behind); on the Node page, active drain conditions and `KubectlDrainFailed` appear as a separate timestamped report alongside the cordon banner, and the drawer conditions list tones them amber.
- A cordon NVSentinel's fault quarantine applied is named on the Node page ("Cordoned by NVSentinel"): an unschedulable node with a non-empty `quarantineHealthEvent`, `quarantineHealthEventIsCordoned: "True"` and no `quarantineHealthEventCordonPreExisting`. A cordon that was already there, which NVSentinel leaves in place on recovery, and a quarantine that only taints read as a plain Cordoned. The status stays Cordoned.

## Surfaces

Table, drawer and topology use lifecycle health. Raw conditions/YAML and historical timeline observations stay visible. REST AI context/MCP expose `nodeSummary.lifecycle` with `readyStatus`; minified list/search rows retain raw Ready separately.

Dashboard/vitals/MCP share exclusive Ready / NotReady / Cordoned / Removing buckets. Independent readiness failure stays NotReady; RemovingUnhealthy is a subset for pressure/prolonged removal. Capacity exposes the same member lifecycle and `nodes.operational` buckets alongside overlapping raw counts. Group readiness, allocatable, requests, scheduler predicates and NodeClaims retain their factual meanings.

NotReady retains its identity. Pressure/network issues have separate identities and condition-specific pod attribution. Removal delayed uses `termination_stuck`, timed from removal onset.

## Health monitor faults

Radar reads a closed list of node conditions written by GPU and node health monitors (`pkg/health/node_faults.go`, shared vectors in `pkg/health/testdata/node_faults.json`). Each row states which status means the fault; any other status, Unknown included, raises nothing, and conditions not on the list stay ignored.

| Monitor | Conditions | Fault when | Severity |
| --- | --- | --- | --- |
| NVSentinel | `GpuMemWatch`, `GpuPcieWatch`, `GpuNvlinkWatch`, `GpuInforomWatch`, `GpuThermalWatch`, `GpuPowerWatch`, `GpuSmWatch`, `GpuPmuWatch`, `GpuMcuWatch`, `GpuDriverWatch`, `GpuNvswitchFatalWatch`, `SysLogsXIDError`, `SysLogsSXIDError`, `SysLogsGPUFallenOff` | True | critical |
| EKS node monitoring agent | `AcceleratedHardwareReady` | **False** | critical |
| AKS GPU health monitoring | `GPUMissing`, `XIDErrors` / `XIDError` | True | critical |
| AKS GPU health monitoring | `NVLinkStatusInactive` / `NVLinkDown` | True | warning |
| node-problem-detector | `KernelDeadlock`, `ReadonlyFilesystem` | True | critical |

NVSentinel writes conditions only for fatal health events; EKS sets its condition only for faults that warrant a reboot or replacement; AKS describes NVLink inactivity as reduced multi-GPU performance. A fault is a `node_fault` Issue on the Node, one per condition, carrying the monitor's reason and message, timed from the condition's transition, and gone once the monitor reports recovery. GPU rows link the non-terminal Pods on the node that request accelerators, limited to Pods the caller can read. Cordon, quarantine taints and removal stay separate facts: a quarantined node keeps its fault Issue, and a plain cordon still raises none. A node offering fewer GPUs than it has (capacity above allocatable) is never an Issue.

Critical faults point at the reviewed `core/Node/cordon` action (omitted once the node is unschedulable) and, for NVSentinel and EKS faults, `core/Node/drain` (omitted while NVSentinel's node-drainer owns evacuation: an active quarantine whose `dgxc.nvidia.com/nvsentinel-state` label is not `drain-failed` or `drain-stopped`; a dry-run quarantine or terminal `drain-failed`/`drain-stopped` state keeps the pointer); see [Issue pointers](resource-actions.md#issue-pointers).

The GPUs Devices list offers the same reviewed Cordon, Uncordon and Drain on every GPU node row, with the safety rules above enforced both in the UI and server-side by the reviewed actions: Drain is disabled and refused while NVSentinel owns evacuation (`drain-failed` and `drain-stopped` allow manual drain), and every entry is disabled and refused on a node being removed (a pending HyperPod replacement keeps them), but Drain is not limited to NVSentinel and EKS faults or to faulted nodes. See [GPUs](gpus.md).

A Pending Pod blocked by a quarantine taint is never advised to tolerate or remove it: the scheduling diagnosis says what the taint marks, names a node whose fault has its own Issue, and says the Pod waits for healthy capacity when every candidate node is quarantined (control-plane nodes are candidates only for a Pod that targets nothing else). Every other taint keeps the usual advice.

The same goes for a node NVSentinel cordoned, which most of its default rulesets do instead of tainting, for callers who can list Nodes: the diagnosis names the node, says NVSentinel cordoned it for a fault, and advises against uncordoning it until the fault is fixed. It uses the Node page's rule for "Cordoned by NVSentinel" and also leaves out a dry run, which never cordons. A node somebody else cordoned keeps the usual advice. Beside a node either kind of quarantine holds, a cordoned or not-ready node is named, so the advice to uncordon or recover covers only that node. A caller who can't list Nodes gets the usual advice, since the scheduler says only "node(s) were unschedulable".

Radar recognises a quarantine taint in two ways:

- **NVSentinel's own record on the node**, for callers who can list Nodes: a taint listed in `quarantineHealthEventAppliedTaints` that the node still carries, whatever its key. The record speaks for its own node only: the same taint on another node is ordinary there, though a Pod that targets both still gets no advice to tolerate it. A dry run, a quarantine that ended and a taint that was there before the quarantine don't count.
- **Known taints** (`NodeQuarantineTaints` in `pkg/health/node_faults.go`), for everyone when the scheduler's message names the taint. Newer schedulers say only "untolerated taint(s)", so a caller who can't list Nodes is told Radar can't tell which taint blocks the Pod, and to ask someone who can see the nodes before adding a toleration.

| Applied by | Taint | Marks a node |
| --- | --- | --- |
| NVSentinel rulesets, with the keys its docs suggest (most default rulesets only cordon) | `nvidia.com/gpu-error`, `nvidia.com/gpu-xid-error`, `nvidia.com/gpu-nvlink-error`, `nvidia.com/syslog-xid-error` | quarantined for a GPU fault |
| NVSentinel, by default | `nvsentinel.dgxc.nvidia.com/nvcre-cert-failed` | that failed NVIDIA's cluster readiness certification (certification workloads tolerate it on purpose) |
| NVSentinel janitor | `nvsentinel.dgxc.nvidia.com/external-remediation` | handed over for repair |
| SageMaker HyperPod | `sagemaker.amazonaws.com/node-health-status=Unschedulable` | held back for a detected fault or a deep health check |
| Karpenter node repair | `karpenter.sh/rebooting` | being rebooted to repair it |

The EKS node monitoring agent, AKS and node-problem-detector document no fault taint of their own. `karpenter.sh/disrupted` and AKS's `remediator.kubernetes.azure.com/unschedulable` are not listed: consolidation and scheduled VM events add them too. A Karpenter NodePool that declares one of these taints itself keeps the toleration advice while it has no node.

Wherever Radar colors conditions (the Node page, Diagnose evidence), a listed condition in its fault status reads as a fault (critical in red and counted as failing, warning in amber) and in its other boolean status as healthy (`Unknown` reads as unknown, not recovered); `packages/k8s-ui/src/utils/node-faults.ts` mirrors the table and is checked against the same file. Faults do not change the node's status chip. Capacity above allocatable is shown on the Node page as a neutral fact ("2 of 8 not allocatable").

Every Pod on a faulted node shows the fault in a banner on its page, read from the Node's own Issues (`/api/issues/resource/nodes/_/{node}`), so only a caller who can read the Node sees it; for anyone else that read is refused and the page shows nothing. The Pod's own Issues and every Issues list stay as they are.

Per-device health on the Pod itself comes from the kubelet: with the `ResourceHealthStatus` feature gate, each container status carries `allocatedResourcesStatus`, naming the resource (`nvidia.com/gpu` for a device plugin, `claim:<claim>/<request>` for DRA) and each device's ID and health (`pkg/health/pod_devices.go`). Only an explicit `Unhealthy` on a non-terminal Pod, in a container that has not exited for good (a finished init container no longer holds its device), raises a `device_unhealthy` Issue (critical) on the Pod, folded under its workload like other Pod rows; its message names the container, resource and device ID (plus the DRA driver's message when there is one) and it links the node from the Pod's own `spec.nodeName`. The next step depends on where the device came from: for a device plugin, recreating the Pod gets it a healthy device, because the kubelet withholds an Unhealthy device from the node's allocatable; for DRA it points at the claim and the driver instead, because the allocator does not read device health (only a device taint keeps it from handing the same device back) and a claim another Pod still holds keeps its device. `Healthy`, `Unknown` or no report raise nothing, and the Issue clears when the device reports `Healthy` again or the Pod ends. The status carries no transition time, so the onset is unknown. On the `/gpus` Overview only, these Issues fold under the Node's accelerator fault when it has one (see [GPUs](gpus.md#scope-access--capacity-split)).

## Certificate reports

RKE2 and K3s node certificate warnings appear on the Node with the original
monitor report, reported validity dates and last-report time. A fresh warning
appears in Issues as soon as the native monitor reports it, including inside
its renewal window. Radar does not impose a separate 30-day warning cutoff.
Fresh reports become critical under 7 days to expiry or when they report an
invalid certificate. Unknown validity dates remain a warning with the original
report. A validity report that disagrees with Radar's clock shows the reported
clock/validity problem; expiry inside 7 days remains critical even when the
monitor's expired state disagrees with Radar's clock.

Reports older than two hours or spanning a history gap remain visible as
warning Issues with current status unverified. Their last-report time and
original text stay available; a stale report does not claim a current failure
or become critical as its old expiry date passes. Expiry of the Kubernetes
Event does not remove the retained timeline report. A later
`CertificateExpirationOK` supersedes an earlier warning as a reported outcome.
Silence or a CA-only warning does not establish leaf renewal. The warning can
be shown only while its report remains in the existing timeline retention.

Fresh live reports are usable when Event collection covers `default`, including
immediately after Radar starts. For retained reports, the existing timeline's
retention, restart gaps and collection limits apply.
Reports dated in the future or before the current Node's creation are ignored.
Missing reports do not establish certificate health. Radar interprets
`CertificateExpirationWarning`; the native monitor checks certificate bundles,
which can include CA certificates. A restart can renew eligible node certificates;
CAs need separate rotation. The separate `CACertificateExpirationWarning` is not
evaluated here. Node report visibility follows the Node's
cluster-scoped read permission. Node Ready and removal health remain separate.

The resource Issues endpoint's `coverage=1` response can include
`node_certificate_report`. REST AI detail and MCP `get_resource` include the
same assessment as `nodeCertificateReport` with context enabled; MCP also
includes it with `include=issues`. Its `uid` binds the response to the current
Node view; a native name-valued Event UID does not prove a Node incarnation.

## Drain evidence

UI/REST/MCP share a read-only current pod/PDB estimate. MCP `get_resource include=drain-plan` returns at most 100 pods with total/truncation, complete summary counts and explicit options. Read errors and incomplete budget checks are visible.

It is not an eviction history or progress measure. DaemonSet/static/completed pods are *skipped by the estimate*; controller-specific do-not-disrupt/safe-to-evict policies are unevaluated. Known removal, other than a pending HyperPod replacement, hides scheduling actions and uncordon advice.

## Drain completion

Drain waits by default until the Pods whose evictions were accepted—and any
eligible Pods already terminating when the drain ran—are deleted. Already-
terminating Pods are waited on without sending redundant eviction calls (unless
a legacy caller explicitly supplies a shorter `gracePeriodSeconds`). An accepted
eviction alone is not completion. DaemonSet, static and completed Pods excluded
by the operation do not prevent completion.

A deadline can leave Pods pending deletion. If Radar cannot verify deletion,
it reports unconfirmed Pods and a verification error instead of claiming the
node is drained. REST outcomes distinguish `complete`, `incomplete`,
`unconfirmed` and `started`; `waitForDeletion: false` returns after evictions
are accepted. Review the per-Pod results before proceeding with node removal.

The same drain is a reviewed action, `core/Node/drain`, so Radar Hub can propose
it and a person approves it: its preview is the drain plan, its approval is
bound to the pods the plan evicts and the skipped pods that would leave it
incomplete, and it waits for deletion within a 45-second bound. An incomplete
reviewed drain is reported as partial, listing each remaining Pod and why it
remains, only when Radar can account for all of them; otherwise its outcome is
unknown. See [resource-actions.md](resource-actions.md#partially-applied).

## Scheduled resource requests

`GET /api/nodes/{name}/allocated` (capability `nodeAllocatedResources`) sums
non-terminal scheduled Pod requests on the Node using the same Kubernetes
scheduler accounting as Capacity (`capacity.AccountNodeScheduledRequests`),
ignoring the UI namespace picker so a view filter cannot make a Node look
under-requested. Reads are backed by the Pod informer's `spec.nodeName` index
(`k8score.PodNodeNameIndex` / `ResourceCache.ReadablePodsByNode`), avoiding
full-cluster Pod scans (O(pods-on-node) per queried store) across cluster-wide,
single-namespace, multi-namespace partitioned, and paged Pod informers while
enforcing the same per-namespace readiness and RBAC boundaries. The response
always binds `nodeUid`, includes `requestingPods` (per-resource count of
non-terminal bound Pods requesting a positive quantity; omitted via `omitempty`
when 0 observed Pods request resources on an observed Node as well as when
`certainty` is `unknown`), and carries explicit `podCoverage` (`pkg/resourceapi`)
plus `certainty` (`exact`, `lower_bound`, `unknown`):

- `exact` holds only when Pods were read across `all_namespaces` with no
  narrowing or gaps.
- `lower_bound` applies whenever per-user namespace visibility,
  `--namespace-scope`, partial sync, or namespace-scoped Pod collection narrows
  the read.
- `unknown` omits `requests` and `requestingPods` so denied or uncollected Pods
  never display as `0`.

The Node detail drawer fetches this endpoint for every Node when the server
advertises `nodeAllocatedResources`:

- **CPU and Memory cards** show a `Requested` row alongside live metrics-server
  `In Use` usage (and still display `Requested` when metrics-server is
  unavailable). `exact` shows the formatted quantity and `%` of
  `status.allocatable` (preserving the `<1%` and `>100%` boundaries, with one
  decimal just below 100%);
  `lower_bound` renders a `≥` certainty glyph with floor-rounded quantities
  (never rounding upward) and omits `%`, or `None visible` when zero visible
  requests were observed so a partial read never looks like an idle Node;
  `unknown`, fetch errors, or failed capability checks render `?` `Unavailable`
  with a coverage/error tooltip; in-flight capability/request loads show a `–`
  placeholder to avoid layout shift. On older Radar servers without
  `nodeAllocatedResources`, the CPU and Memory `Requested` rows are omitted
  cleanly rather than fabricating `0`.
- **Accelerators sub-group** renders accelerator rows labeled `Requested` on
  Nodes advertising accelerator capacity, and degrades to `Needs newer Radar`
  on older Radar agents under Hub.

### In the Nodes list

`GET /api/metrics/top/nodes?coverage=1` returns the same sums for every Node at
once (CPU, memory and the count of non-terminal Pods, in one pass over the
readable Pods) beside live usage: `{nodes, certainty, podCoverage}`, where
`certainty` and `podCoverage` apply to every row and mean what they mean above.
It is gated on `list nodes` (403; the bare array below answers `[]`), sums the
Pods `/api/resources/pods` would show the caller, and ignores the namespace
picker. `cpuRequest` (nanocores), `memoryRequest` (bytes) and `podCount` are
`0` when the readable Pods add up to nothing, and absent when `certainty` is
`unknown`. One answer adds up at most 50,000 Pods: above that it returns usage
only, with a `list_too_large` gap. Without `coverage=1` the answer is a bare
array carrying the caller's visible Pod count and no requests, because it cannot
say that a sum is partial. A Radar with the envelope advertises
`topNodesCoverage`. An older one ignores the parameter and answers with the
array.

- The **CPU** and **Memory** bars mark exact requests with a line, capped at the
  end of the bar; the tooltip lists used, requested and allocatable. A Node with
  no metrics-server sample keeps the bar and its marker, with usage as `–`. A
  lower bound draws no line and says "at least" in the tooltip. Both sort by the
  share of allocatable in use; a Node with no sample sorts below zero.
- **CPU requested** shows by default while the Radar reports requests and any Pod
  is readable, and stays hidden once a user hides it. **Memory requested** is off
  by default. Exact values show and sort by the share of allocatable; lower bounds
  show `≥`, or "None visible" when no readable Pod requests any, and sort by
  amount; unknown shows `?` with the reason and sorts below zero.
- When the table is short of room, **Conditions** hides before **Pods**, because
  **Status** marks the same problems.
- **Pods** shows `≥` for a lower bound, "None visible" when no Pod is readable,
  and `?` when Pods were not added up.
- After a failed refresh the last figures stay and the CPU, Memory and requested
  tooltips say when they last loaded. After a 403 they go.
- `≥` or `?` beside a heading gives the reason when its figures are partial or
  unknown for the whole list: **CPU requested**, **Memory requested** and
  **Pods**. When requests are unknown and a requested column does not show, `?`
  is on **CPU** or **Memory**, whose bars then have no line. After a failed
  refresh all of these show `?`, because usage is old too.
- While the sums are partial, a line above the table says what they cover.
- Selecting a namespace does not change any of these. An older Radar has no limit
  of its own, so the list asks it only when no namespace is selected and the
  cluster has at most 50,000 Pods. Otherwise the cells show `-`, also when figures
  were loaded before a namespace was selected.

### Limits

`/api/nodes/{name}/allocated` and each `top/nodes?coverage=1` row also carry the
Pods' CPU and memory limits (`limits`; `cpuLimit` nanocores, `memoryLimit`
bytes) and how many Pods have no limit (`unlimitedPods`; `cpuUnlimitedPods`,
`memoryUnlimitedPods`, `0` included). They are present exactly when the
requests are, and the same certainty and coverage qualify them. A Radar with
them advertises `nodeLimits`.

- A Pod is unlimited for a resource when it sets no Pod-level limit and any of
  its containers, init containers included, sets none. A limit of `0` is none,
  as the kubelet reads it. It still adds the limits
  its other containers declare, as `kubectl describe node` does, so a total with
  unlimited Pods is not a ceiling.
- Limits use the same status-aware accounting as requests. They match
  `kubectl describe node` for ordinary Pods; during an in-place resize Radar
  counts the larger of the spec and the running limit, and kubectl the spec.
- Summed limits often exceed allocatable. That is overcommit, not an error:
  nothing turns amber or red, and limits are not drawn on bars or charts.
- The Node page shows a **Limits** row under **Requested** on the CPU and Memory
  cards, with "N Pods have no limit" when any have none.
- The Nodes list has **CPU limits** and **Memory limits** columns, off by
  default, shown and sorted like the requested columns, with "N no limit"
  on a second line (`≥N` while the sums are partial). The CPU and Memory bar tooltips add a Limits line.

### For AI tools

`top_resources kind=nodes` gives the Nodes list's figures for the same caller:
every Node, those without a metrics sample included (their usage left out),
with `status` in the list's words, `podCount`, requests, summed limits (`cpuLimitsMilli`, `memoryLimitsMi`,
named apart from a Pod's limit fields) and the unlimited counts, qualified by
one `certainty` and `podCoverage`. Percentages are of allocatable, worded as
the list words them, and only on exact figures. The sorts are the list's:
`cpu` and `memory` by share in use, `cpu_requested`, `memory_requested`,
`cpu_limits` and `memory_limits` by share when exact and by amount when a lower
bound. The answer is in millicores and MiB only, starts with a `summary`, and
returns at most 100 rows with `totalNodes`. `metricsAvailable` is about usage
alone: without samples the rows still carry allocatable and the Pod sums. The Pod read uses the MCP target
resolution, so the one difference from the list is how a failed namespace
discovery reads: REST falls back to candidate namespaces, MCP reports the Pod
figures unknown.
