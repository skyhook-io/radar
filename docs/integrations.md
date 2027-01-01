# Ecosystem Integrations

Radar automatically discovers and displays **any** Custom Resource Definition (CRD) in your cluster — no configuration needed. For popular tools, Radar adds dedicated capabilities described below, including detail views, topology edges, smart table columns, and AI-optimized summaries. Coverage varies by integration.

Operational Issues in an open resource detail view refresh after observed root
resource changes, coalesced to limit expensive checks. A once-per-minute visible-tab
refresh covers Pod-only changes and findings that depend on elapsed time. Returning
to a stale view refreshes it without requiring the detail view to be reopened.

Cluster-scoped drawers retain refresh-on-reopen/focus instead of automatic polling: their Issues request scans the whole cluster. A PersistentVolume's drawer also rereads them when the volume changes, which is rare.

## Longhorn

[Longhorn](https://longhorn.io/) provides replicated block storage. Radar reads its `Volume`, `Engine` and `Replica` objects (`longhorn.io/v1beta2`), read-only. Fields are those of the v1beta2 types in Longhorn 1.10 to 1.13; one a version doesn't write reads as unknown.

### What Radar Shows

**Volume drawer:**
- Size, actual size, data locality, access mode, frontend and data engine.
- **Healthy replicas** out of the requested number. The healthy count comes only from the Volume's Engine (`status.replicaModeMap`, mode `RW`); when Radar can't read the Engine it reads `?`, never the requested count, and the drawer says the Engine read failed.
- State, robustness, node, `lastDegradedAt`, `lastAutoSalvagedAt` (Longhorn 1.11+) and `lastBackupAt`, plus the Volume's conditions (`OfflineRebuilding`, `Scheduled`, …).
- **Degraded** is amber: how long it has lasted (from `lastDegradedAt`), and "Rebuilding" with each replica's progress only when the Engine's `status.rebuildStatus` reports one (the replica is named from `status.currentReplicaAddressMap`, otherwise shown by address). When the Volume's `Scheduled` condition is False, it says Longhorn can't place a new replica. **Faulted** (no usable replica) is the red banner. With Longhorn's `auto-salvage` setting on (the default), a faulted Volume is often salvaged within seconds; `lastAutoSalvagedAt` then shows when.
- Conditions whose normal value is False (`Restore`, `TooManySnapshots`, `WaitForBackingImage`, `BackingImageIncompatible`, `OfflineRebuilding`) read as fine when False.
- While a volume migrates it has two Engines; Radar reads the active one (`spec.active`), and unknown when it can't tell. A detached volume's Engine isn't running, so its healthy count reads `?` with that reason.
- Radar's cache keeps an Engine without the status maps it never reads (`snapshots`, `backupStatus`, `restoreStatus`, `purgeStatus`, `cloneStatus`, `replicaTransitionTimeMap`), which grow with every snapshot and backup; an Engine's YAML in Radar omits them.
- **Last seen by Longhorn:** the PVC and pods from `status.kubernetesStatus`, as history. Each row has its time: "last seen 3h ago" from `lastPVCRefAt` / `lastPodRefAt`, or "no end recorded" when Longhorn records none (it clears the time while the reference holds, as of its last update). A time Radar can't place (in the future, unparseable) is shown as written. They are plain text, never relationships or topology edges. With auth on, the section shows only when the caller's namespace list includes that namespace; this tidies the view and is not access control. The recorded namespace, claim and pod names are fields of the Volume itself, so anyone who can read the Volume sees them in its YAML, the API and the AI context, as with kubectl; the drawer only leaves the section out for users who can't see that namespace. With auth off (the default for a Radar you run yourself) it always shows, so a deleted namespace's history stays visible; with auth on, a deleted namespace isn't in anyone's list, so its history shows only in the YAML.
- **Current use** is under Related Resources: the PV whose `spec.csi.driver` is `driver.longhorn.io` and whose `volumeHandle` is the Volume's name. From there the PV leads on to its claim and the pods using it.

**PersistentVolume drawer:** a Longhorn PV's Related Resources include its Volume, when Radar has exactly one cached Volume with that name and the caller may list Longhorn Volumes in its namespace. Two Volumes with one name (a leftover second install) link neither way. Until Radar has read every Volume (while it starts, or after a list error), neither direction links, and the answer reports that it couldn't check rather than an empty one. AI context lists the same links, the Volume under the PV's `dependencies` and the PV under the Volume's `dependents`, and marks the field when a link was withheld or couldn't be checked.

**Status badge (drawer header):** Healthy, Degraded (amber), Faulted (red), Detached (neutral), Unknown. The Volumes table keeps the CRD's printer columns (State, Robustness, Scheduled, Size, Node), so robustness reads there as Longhorn writes it.

**Kind collisions:** Longhorn serves `nodes` and `volumes` plurals. Only the core `Node` gets the Node drawer, status, Debug Shell, cordon, uncordon and drain; a Longhorn `Node` renders generically. A `volumes` plural from any other group renders generically too.

### Issues

| Condition | Severity | Category |
|---|---|---|
| Volume `status.robustness: faulted` | critical | Volume faulted |
| Volume `status.robustness: degraded` (onset `lastDegradedAt`) | warning | Volume degraded |

A detached volume is not an issue. Like other namespaced Issues, they are visible to callers with access to the Longhorn namespace (usually `longhorn-system`).

### Access

The chart grants `get`/`list`/`watch` on `volumes`, `engines` and `replicas` behind `rbac.crdGroups.longhorn` (default on). For Radar Cloud callers the read baseline grants them: they hold no credentials (`spec.fromBackup` is a backup URL, not a secret). Namespace-scoped callers usually can't read them, since they live in the Longhorn namespace.

## OpenTelemetry Operator

Radar provides native resource details for `opentelemetry.io` **OpenTelemetryCollector**
and **Instrumentation**. Native list columns add reconciliation/configuration status
while retaining mode, version, image, management and instrumentation settings.

Collector details show deployment mode, management state, the reported Pod-count
snapshot, version/image and configured pipelines. Each pipeline lists receiver,
processor and exporter component names; components declared as connectors are
marked explicitly. Five pipelines are shown initially, with a control to show all.
Collector `v1beta1` structured configuration and served `v1alpha1` YAML configuration
are supported. An unreadable preview directs you to YAML rather than claiming the
configuration has no pipelines.

**Reconciliation is separate from runtime health.** The operator writes `Ready=True`
when reconciliation succeeds, even if collector Pods are unready. Radar labels
this **Reconciled**, with a neutral status. Earlier-generation observations are
**Status stale**. Inspect the generated Deployment, DaemonSet or StatefulSet through
existing ownership/Related Resources for current workload readiness. Reported Pod
counts are a reconciliation-time snapshot: ready/observed total for Deployment
and StatefulSet, or ready/desired scheduled Pods for DaemonSet.
Neither readiness nor configuration proves telemetry delivery.

Instrumentation details show the declared OTLP endpoint, propagators, sampler and
runtime images. The configuration is **Configured**, not healthy; blocked automatic
image upgrades are highlighted. This does not attribute injected Pods or infer
collector relationships from endpoint strings.

**REST and MCP:** existing resource list/get tools gain concise native summaries.
Collector summaries include reconciliation state, mode, version and image.
The optional `openTelemetryCollector.reportedPodReadiness` is the operator's Pod-count snapshot,
not current readiness; read failures or a switch to sidecar mode can retain an
earlier value. `openTelemetryCollector.declaredPipelines` gives the declared count and
up to five sorted names, with truncation reported. That block is omitted when
configuration cannot be previewed; omission does not mean zero pipelines. Alpha
YAML previews are limited to 64 KiB. Instrumentation summaries name up to ten
languages under `openTelemetryInstrumentation.recordedUpgradeBlocks`, using the
same `{count,names,namesTruncated}` preview as declared pipelines,
without copying arbitrary status messages. These are additive summary fields;
no new MCP tool is introduced. Existing generic ownership remains;
no endpoint-derived topology edges, telemetry queries, or new Issues source are added.
Existing condition Issues surface managed reconciliation failures and status-read
errors with the operator's message; unmanaged and stale observations are suppressed.
A status-read warning does not establish a Collector Pod failure.

| Resource | Group | Topology | Detail View | AI Summary |
|---|---|---|---|---|
| OpenTelemetryCollector | opentelemetry.io | No dedicated nodes or edges; owned-workload navigation is in Related Resources | Reconciliation, reported Pods and pipeline components | Reconciliation, mode, version and image |
| Instrumentation | opentelemetry.io | No inferred injected-workload edges | Injection settings and blocked upgrades | Configuration and upgrade state |

**Permissions:** the Helm chart already collects `opentelemetry.io` resources when
`rbac.crdGroups.opentelemetry` is enabled. The Cloud integration-read baseline does
not grant these full objects to default caller tiers: collector configuration and
instrumentation environment values can contain credentials. Supply explicit
customer-managed read permissions for caller-authorized tools when needed. This
baseline exception is not a full-object UI/REST confidentiality guarantee; runtime
response authorization remains separate. It does not revoke
permissions already granted by other roles.

### Instrumentation upgrade history

The neutral “Upgrade block recorded” status describes `status.upgradeBlockedVersions`, written during an operator startup upgrade pass. A record can remain after a manual image change; it is not a current compatibility or runtime-health verdict. The drawer shows at most ten recorded languages, with shortened labels and a link to full YAML for remaining entries. Compact agent summaries retain their bounded language preview; detail reads retain native status without a duplicate context block.

## Logging operator

Radar provides native details for the Logging operator's (`logging.banzaicloud.io`, formerly Banzai Cloud, now kube-logging) **Logging**, **Flow**, **ClusterFlow**, **Output**, **ClusterOutput** and **FluentbitAgent** resources, and tells on every Pod whether its logs are shipped. Syslog-ng kinds, `LoggingRoute`, `HostTailer`, `EventTailer` and `NodeAgent` keep the generic view. The Helm chart collects these kinds with `rbac.crdGroups.loggingOperator` (on by default), and Outputs and ClusterOutputs only when it grants Secrets.

| Resource | Group | Topology | Detail View | AI Summary |
|---|---|---|---|---|
| Logging | `logging.banzaicloud.io` | No dedicated nodes | Control namespace, aggregator, configuration check results, operator problems | Generic |
| Flow, ClusterFlow | `logging.banzaicloud.io` | No dedicated nodes | Scope, selection rules in order, filters, outputs, operator status and problems | Generic |
| Output, ClusterOutput | `logging.banzaicloud.io` | No dedicated nodes | Output type and redacted address only, operator status and problems | Type and status in lists |
| FluentbitAgent | `logging.banzaicloud.io` | No dedicated nodes | Logging ref, operator problems | Generic |

**Flow drawer:** the scope (the Flow's namespace, or every namespace for a ClusterFlow), its `match` rules in order (`select`/`exclude` with labels, container names, hosts, namespaces, `namespaces_regex`), filters, and the outputs it sends to. The deprecated `outputRefs` are listed as ignored by the operator, which renders only `globalOutputRefs` and `localOutputRefs`. A ClusterFlow outside the control namespace of every Logging with its `loggingRef` is marked, unless that Logging sets `allowClusterResourcesFromAllNamespaces`, and so is a Flow or ClusterFlow whose `loggingRef` no Logging has. An invalid Flow (`match` together with `selectors`, `select` and `exclude` in one `match` entry, an output ref no output of its Logging backs, or, for a namespaced Flow, a `protected` ClusterOutput) says so, and that unless its Logging sets `skipInvalidResources` the operator renders none of that Logging's configuration while it stays invalid; a missing output is claimed only when Radar read the Loggings and that output kind in every namespace, and ClusterOutputs are looked up in the control namespace of the Logging that processes the Flow (the rule is under Log shipping below). When several Loggings process it, it is called invalid only if none of them can render it, and when only a namespace selector could admit it, nothing is claimed about its outputs. An Output or ClusterOutput the operator reports `active: false` without problems reads "Not in use": the operator marks an output active only while a valid Flow, the default flow or the error output uses it. An empty `match: []` selects no pod (the operator renders a route with no match rules), unlike an absent `match`, which selects every pod in scope.

**Output drawer:** only the output type (`loki`, `s3`, `elasticsearch`, …) and, for types with a `url`, `endpoint` or `host`, that address without userinfo, query or fragment. Other output settings are never rendered; the YAML tab shows them to people allowed to read the object. AI list summaries name only the type and status; detail context keeps the output with its literal credential values blanked.

**Log shipping on the Pod drawer:** which Flows route the pod's logs to an active output, and where; "Selected, but its logs go nowhere" when a selecting Flow is reported inactive, names no output, or none of its outputs exists and is active (an output with no reported state, or an output kind Radar couldn't read, makes it "may be shipped"); the Logging's `defaultFlow` (its `globalOutputRefs`) when no Flow of that Logging selects some container of the pod, whose logs the operator routes there; or "No Logging operator Flow selects this pod" with the Flows that excluded it, the invalid Flows that would select it, and the closest Flow and what it lacks (for example `label app.example.com/logs=true`). Matching follows the operator: a namespaced Flow sees only its own namespace; per container, the first rule whose conditions all hold decides, and no matching rule means not selected; an absent `match` selects everything in scope; the deprecated `selectors` are used only when `match` is empty. A ClusterFlow's `namespaces_regex` is evaluated as the operator's label router does (any pattern matching anywhere in the namespace name); a pattern Go's RE2 can't compile, or one containing a comma (which fluentd splits), can't be evaluated, and neither can `namespace_labels`: the pod "may be selected" when such a rule would change what the rules after it decide. An invalid Flow, including one naming an output that doesn't exist for its Logging (only when Radar read that output kind; otherwise the answer stays "may be shipped") and a namespaced Flow naming a `protected` ClusterOutput, is ignored, and the deprecated `outputRefs` are not destinations. With `skipInvalidResources` off (the operator's default), one invalid Flow or ClusterFlow anywhere its Logging watches, or a `defaultFlow` or `errorOutputRef` naming a ClusterOutput Radar didn't find, stops the operator rendering that Logging's configuration, so the Logging's selecting routes read "may be shipped": Radar can't tell what the configuration still running ships. Radar reads Flows and Outputs in every namespace for this when it can. When it can read them only in the pod's namespace, a route of a Logging that takes Flows from other namespaces and doesn't skip invalid ones is still listed, with a note that an invalid Flow Radar couldn't check would stop it, and the answer is never "shipped" on that route alone; the same holds for an invalid Flow only a namespace selector could admit, and for Flows, ClusterFlows or outputs Radar couldn't read at all. A pod annotated `fluentbit.io/exclude` with `true`, `on` or `yes` is never called shipped (the forms for one container or stream are not read): Fluent Bit drops its logs while `K8S-Logging.Exclude` is on, the operator's default, and Radar doesn't read the collector's setting. Radar checks Flows and outputs, not whether a Fluent Bit collector runs for the Logging. An empty `match: []` selects nothing. Flows of a Logging that doesn't exist and ClusterFlows outside their Logging's control namespace (unless it sets `allowClusterResourcesFromAllNamespaces`, which also lets its ClusterOutputs live in any namespace) are ignored and never decide. When Radar couldn't read a kind, the section says so and never says no Flow selects the pod. The section covers Logging operator Flows only; logs shipped by syslog-ng flows or another agent are not seen. A selecting Flow with filters adds that some lines may be dropped.

The section reads `GET /api/logging/pods/{namespace}/{name}`. Its answer is provider-neutral: `providers` lists the installed shippers Radar understands (today `logging-operator`), each row of `routes` carries its `provider`, its own `kind` and `group` (Flow, ClusterFlow) and its `destinations` (Output, ClusterOutput), and `readErrors` names unread kinds by group and resource, so another shipper would add rows rather than fields. The read is gated on the caller being able to get the pod. Flows, Loggings and outputs are read with Radar's identity and projected to names, the selection decision and each output's kind, name, type and active state. Only the routes that decide the caller's pod are sent: those that select, may select or exclude it, invalid ones that would select it (and invalid Flows in its namespace), the default flow, and the single closest miss, whose namespace and node conditions are replaced by "a namespace or node condition", and whose own namespace and destination namespaces are left empty, unless the caller may list that route's kind. An invalid route is sent without the conditions it lacks. So a caller who can't list Flows sees the names that decide their pod but not the rest of the cluster's routing, and no output configuration leaves the server. Several Loggings may share a `loggingRef`; a Flow belongs to the one that watches its namespace, and a ClusterFlow to the one whose control namespace it is in. A Flow no such Logging watches is ignored; one that several do reads "may be selected", since each renders it with its own outputs: a destination they resolve differently is sent as `unresolved` and reads "differs by Logging", the Flow is invalid only when none of them can render it, and where it is invalid it blocks each of them that doesn't skip invalid resources. Radar uses the Logging's `status.watchNamespaces` (what the operator resolved, `*` for all) when reported; otherwise `watchNamespaces`, where a present but empty `watchNamespaceSelector` watches every namespace, and a Flow only a non-empty selector could admit (Radar doesn't evaluate it) reads "may be selected".

**Pipeline page (`/logging`):** reached from **Pipeline** under the Logging category of the Resources sidebar. Per Logging: its collectors (fluent-bit DaemonSets in its `fluentBitAgentNamespace`, which defaults to the control namespace, owned by the Logging or by a FluentbitAgent with its `loggingRef`) with ready/desired, its aggregator (the fluentd or syslog-ng StatefulSet owned by the Logging or by the detached FluentdConfig / SyslogNGConfig its status names), its routes (Flows and ClusterFlows with the running pods each selects for certain, and the `defaultFlow` with the pods that have a container no Flow of that Logging selects) and the destinations they name (type, redacted address, active state and operator problems). A collector or aggregator Radar didn't find reads "Not found in <namespace>". An invalid route (see the Pod section: conflicting match fields, an output ref no output of its Logging backs, claimed only where Radar read that output kind in full, or a namespaced Flow naming a `protected` ClusterOutput) is marked "invalid" and counts no pods. While a Logging has one and doesn't set `skipInvalidResources`, or its `defaultFlow` names a ClusterOutput Radar didn't find, the operator renders none of its configuration: the Logging carries a warning and its routes count only as "may be selected" (lower bounds), judged from the Flows the page read. A destination a route names but its Logging can't resolve (another `loggingRef`, or outside the control namespace) reads "not found" even when an output of that name exists. A Flow several Loggings process appears under each of them, counts only as "may be selected", and a destination they resolve differently reads "differs by Logging". Below it, the running pods no Logging operator route selects, listed up to 500; a Logging with a `defaultFlow` leaves none. Radar reads only Logging operator Flows, so another agent may still ship those pods' logs. The namespace picker narrows the pod counts.

The page reads `GET /api/logging/pipeline`, gated on `list loggings`. Every other kind is read as far as the caller may list it, namespace by namespace (`readWorkspaceKind`), and the collector and aggregator workloads need `list daemonsets` in the collector namespace and `list statefulsets` in the control namespace. A kind withheld or unread is reported as a gap and left out, never shown as empty. Pods are counted only in namespaces the caller can see. A count is a lower bound ("≥N", and an unknown "?" rather than 0) when the caller sees only some namespaces, a kind was withheld, or a rule Radar doesn't evaluate (`namespace_labels`, `watchNamespaceSelector`) could decide. A pod only such a rule could select is neither counted nor listed as unrouted, nor is a pod an unread Flow (in its namespace) or unread ClusterFlow (in a control namespace) could route. The answer has the same provider-neutral shape as the Pod section: `providers[]` with `instances`, `routes` and `destinations`. The page refetches when a Logging operator object changes and polls every minute for pod changes (pod events don't refetch it: each refetch rescans every pod). The sidebar count is fetched only while a Logging kind is open in Resources (as CloudNativePG's sidebar metrics are); elsewhere Pipeline shows no count.

**Issues:** an Output, ClusterOutput, Flow or ClusterFlow whose `status.problemsCount` is above zero raises a warning (`LoggingOutputProblem` / `LoggingFlowProblem`) with the operator's first problem; a Flow or ClusterFlow with `status.active: false` and no problems raises `LoggingFlowInactive`. A missing `status.active` is unknown, not inactive. These kinds carry no conditions, so the generic condition pass doesn't see them.

## Flagger

Radar provides native details and concise REST/MCP summaries for `flagger.app`
**Canary** and **MetricTemplate** resources, with native list columns for recorded state, strategy, canary target, reported
weight and requested suspension. The unstable top-level transition timestamp is
not used as a failure-onset column.

Canary details distinguish recorded rollout phase from a requested suspension.
The recorded phase stays visible while suspension is requested. Normal analysis,
confirmation waits and promotion are neutral states; a failed last
rollout remains visible even when suspension is requested. Flagger does not publish
an observed generation, so its recorded phase is not proof that the latest spec
has been reconciled. `Promoted=False` alone is not treated as a failure.

The drawer links to the canary-side target, optional HPA/KEDA scaler and metric
templates, including template namespace overrides. Links follow the controller's
native clients: templates always resolve as `flagger.app` MetricTemplates; target
kind determines the apps/core/Knative identity. Built-in metrics and inline queries
are labeled without inventing template links. Blue/green, A/B and mirrored analysis
are identified; reported canary weight is shown for weighted canaries, not as a
live traffic measurement. MetricTemplate details show provider configuration and
query text without rendering provider headers or fetching external metrics.

A Deployment target is normally scaled to zero between analyses while its primary
continues serving. Generated primary resources appear through existing ownership
in Related Resources; Radar does not manufacture primary links from naming guesses.
DaemonSet targets are parked using a node selector rather than zero replicas.

**Issues:** collected Canaries in the caller-visible namespace scope with `status.phase=Failed` produce a warning
for the last recorded rollout. The onset comes from the matching failed `Promoted` condition’s last-transition
time when valid; the top-level timestamp is rewritten on scheduler ticks and is
not used. Without that condition the onset remains unknown. Inspect the Canary's events for the
cause. A failed new rollout does not imply the primary is down. Suspended failed
rollouts remain visible; ordinary waiting/progress and `Promoted=False` remain quiet.
No new workflow actions, topology edge types, traffic queries or MCP tools are added.

Compact REST/MCP summaries also identify the configured strategy and carry the
reported counters under `flaggerCanary`: weight percentage for weighted analysis, iteration
for iteration-based analysis, and failed checks when reported. A reported zero
is retained; an absent counter means unreported, not zero. These counters are
controller snapshots, with the same freshness limits as the recorded phase.

| Resource | Group | Topology | Detail View | AI Summary |
|---|---|---|---|---|
| Canary | flagger.app | Drawn whether or not it has an owner, with a manages edge to the workload its `targetRef` names; a Canary at its confirmation gate reads as waiting for approval, and a collapsed namespace counts it | Recorded rollout, analysis and explicit refs | Recorded outcome, suspension and target |
| MetricTemplate | flagger.app | No new edges | Provider and query configuration | Provider type and configuration state |

**Access limitation:** existing namespace-authorized REST, YAML and MCP paths can
return full Canary and MetricTemplate objects, including credential-bearing
webhook metadata and provider headers, to callers with namespace visibility.
Native summaries omit those fields; this integration does not add a per-kind
response-authorization or redaction boundary.

**In-cluster collection is opt-in:** set `rbac.crdGroups.flagger=true` in the Radar
Helm chart to grant its collector `get/list/watch` on Canaries and MetricTemplates.
Without collection access, in-cluster browsing and failed-rollout Issues for these
kinds are unavailable. Locally, Radar uses the current Kubernetes identity's access.
The Cloud integration-read baseline does not add these resources to generated
caller-role grants. That baseline is not a deny rule for the response paths above.
Default collector/caller access for existing integrations is unchanged.

### Flagger dependency checks

Issues reports missing declared Flagger targets, analysis MetricTemplates and provider Secrets used by those templates. These are warnings about release reconciliation/evaluation, not proof the stable primary is down. Suspended/deleting Canaries produce no reference warnings; skipped analysis suppresses only analysis-reference warnings; zero target replicas are valid.

Absence is reported only from an already watched, synced inventory covering the referenced namespace. Unwatched, unsynced or unreadable dependencies produce no missing-reference finding; the scan starts no watches and makes no provider requests. Secret checks use metadata existence, never values. Findings depending on another namespace or Secret inventory are withheld unless the caller may read that evidence. Generated primary workloads and Services are not declared prerequisites.


## k3s Helm controller

k3s and RKE2 install add-ons (Traefik, CoreDNS and whatever the admin adds) through their Helm controller: a `HelmChart` renders into a `helm-install-<name>` Job that installs a normal Helm release, and a `HelmChartConfig` of the same name and namespace overrides its values.

**Helm view.** The release's `controller` names the HelmChart (tool `k3s`) and the HelmChartConfig, so it carries a `k3s` badge, and its drawer says it is managed by k3s and names the `HelmChart` and the `HelmChartConfig` (or says to create one), with links to each. An upgrade or rollback from Radar is overwritten the next time helm-controller runs the install Job (when the HelmChart or its HelmChartConfig changes), so the upgrade-available hint and "Choose chart source" are hidden; MCP `manage_helm` refuses writes to it (an uninstall is pointed at deleting the HelmChart or, for one k3s applies from a server manifest (`objectset.rio.cattle.io/owner-gvk` is a `k3s.cattle.io` Addon), at the servers' `--disable <name>` flag, since k3s re-applies a deleted one). Flux wins if a Flux `HelmRelease` also matches, and two HelmCharts installing the same release credit neither. Issues still report a failed k3s release, and its Helm revisions stay in recent changes, since k3s keeps no change history of its own.

**Detail views.** The `HelmChart` drawer shows what helm-controller reports (`JobCreated` / `Failed`), the chart (a chart served by k3s itself reads "Bundled with k3s", and one carried only in `spec.chartContent`, as RKE2 packages its add-ons, reads "Inline chart archive"), the target namespace and release with a link to it in the Helm view, the install Job, and who manages the object. The `HelmChartConfig` drawer links its `HelmChart`. **Values stay out of the views**: `spec.valuesContent`, the structured `spec.values` and `spec.set` can carry credentials, so drawers, table cells and the resource bodies sent to AI (`get_resource`, `list_resources`, search result bodies, the AI resource API) show only a line count, the number of top-level `values` keys and the `set` keys (an inline `spec.chartContent` archive and the applied-object copies in the `objectset.rio.cattle.io/applied` and last-applied annotations are omitted from those bodies too). Not filtered yet, as for any custom resource: search match snippets quote the matched value text, an MCP dry-run patch preview shows old and new values, change history shows numeric values, and the `set` values appear in the install Job's arguments. The YAML tab shows the object as stored to whoever can read it.

`HelmChart` shares its kind and plural with Flux's `source.toolkit.fluxcd.io` HelmChart; every view is gated on the `helm.cattle.io` group, and a Flux HelmChart keeps its generic drawer and printer columns.

**In-cluster.** The chart toggle `rbac.crdGroups.k3sHelm` is **off by default** (read-baseline decision `withhold`, because the values can carry credentials). Local runs use your own kubeconfig and are unaffected.

| Resource | Group | Topology | Detail View | AI Summary |
|----------|-------|----------|-------------|------------|
| HelmChart | `helm.cattle.io/v1` | — | Yes | Values omitted from resource bodies |
| HelmChartConfig | `helm.cattle.io/v1` | — | Yes | Values omitted from resource bodies |

## System Upgrade Controller

Rancher, k3s and RKE2 upgrade nodes with [system-upgrade-controller](https://github.com/rancher/system-upgrade-controller): a `Plan` (`upgrade.cattle.io/v1`) selects Nodes with `spec.nodeSelector` and runs one upgrade Job per Node, `spec.concurrency` at a time.

**Plan drawer.** Status reads `Not valid` when the controller rejected the Plan (`Validated=False`); `Failed` when it reports a failed upgrade Job, a node selection or job validation error (`Complete=False` with `JobFailed`, `SelectNodesFailed` or `ValidationFailed`); `Version not resolved` when `LatestResolved=False` (the controller sets it when the Plan has neither `spec.version` nor `spec.channel`, which passes `Validated`, so Radar raises no Issue for it; a channel it fails to poll leaves the condition as it was); `Waiting for window` outside `spec.window`; `Not ready` when the controller holds the Plan back with neither of those conditions False (`Complete=False` with `NotReady`: it could not poll the channel before it ever resolved a version); `In progress` while it is applying to a Node or otherwise `Complete=False`; `Complete` when `Complete=True`; and `Not reported` otherwise. Target shows the version (or channel), the upgrade image, concurrency, service account, cordon and drain settings, the Secret names it mounts, and how many env variables and env sources the upgrade and prepare containers get (never their values). Progress lists the Nodes the controller would select (it also requires a `kubernetes.io/hostname` label and skips Nodes whose `plan.upgrade.cattle.io/<plan>` label is `disabled`), each **upgraded** (that label equals the Plan's `status.latestHash`), **upgrading** (its hostname is in `status.applying`, which holds hostnames, not Node names) or **pending**, with an "N of M nodes upgraded" bar, capped at 50 rows. Progress needs the Node list: when Radar can't read every Node it says progress is unknown instead of showing "0 of 0", and a selector with an operator Radar doesn't evaluate is named rather than guessed. A null `nodeSelector` selects no Node, an empty one every Node, as the controller reads it.

**Issues.** A Plan the controller rejected raises a warning Issue (`UpgradePlanInvalid`) with the controller's message. A failed upgrade Job is already reported by the Job checks.

**Upgrade impact.** When Plans that upgrade the distribution itself exist (an upgrade image ending in `k3s-upgrade` or `rke2-upgrade`), the Upgrade impact page lists them with their version and state, linking to each, even when its own scan fails; when the caller could list Plans in only some namespaces the count reads "at least". Other Plans, such as Rancher's system-agent upgrader, appear only in their own list.

**Values.** Env values (`spec.upgrade.envs`, `spec.prepare.envs`) are shown in no drawer section and are redacted from AI context. The YAML tab shows the object as stored to whoever can read it.

**In-cluster.** The chart toggle `rbac.crdGroups.systemUpgrade` is **off by default** (read-baseline decision `withhold`: Plan env can carry values, and `spec.secrets` names Secrets mounted into upgrade Jobs). Local runs use your own kubeconfig.

| Resource | Group | Topology | Detail View | AI Summary |
|----------|-------|----------|-------------|------------|
| Plan | `upgrade.cattle.io/v1` | — | Yes | Env values redacted |

---

## ConfigMap and Secret reflection (Reflector)

[EmberStack Reflector](https://github.com/emberstack/kubernetes-reflector) copies
core Secrets and ConfigMaps between namespaces using annotations. It needs no CRDs.

**Resource details:** ordinary Secrets and ConfigMaps are unchanged. Mirrors show compact source navigation and edit guidance before their data, after Secret identity and certificate-expiry alerts. Detailed settings follow the data in a collapsible **Reflector** section
showing source/mirror role, automatic versus manual mirrors, reflection permission,
and configured namespace name patterns and label selectors. Visible sources and
mirrors are linked directly. Source section titles show the visible mirror count; expanding shows five mirrors initially, with a control to show all. Automatic creation requires reflection permission;
name patterns and selectors are alternatives within each rule on controller versions
that support selectors. Radar displays these rules without predicting a destination
set or evaluating the controller's regular expressions.

**Recorded copy evidence:** mirrors show `reflected-version` and `reflected-at` when
present. When the source is visible, Radar compares its observed resource version
with the mirror's recorded version. These cached observations can lag reconciliation.
This is metadata evidence, not a content or
health check: metadata-only changes advance source versions, and editing a mirror
can leave its recorded version unchanged. Mirror details and Secret edit confirmation
explain that local changes may persist until a source update overwrites them.

**Configuration checks:** local warnings identify malformed or self-referencing
source declarations, invalid boolean settings, automatic creation without reflection
permission, sources with visible mirrors but disabled reflection, and mirror chains that do not propagate updates as ordinary sources.
These appear in resource details, not as cluster-wide health findings.

**Topology:** when both objects are visible, the mirror's `reflects` annotation
creates a **Reflects to** configuration edge from source to mirror, including mirrors
with a different name. It represents a declaration, not Kubernetes ownership or
successful synchronization. Namespace filters apply. Secret nodes are hidden by
default and require Secret list access when included. The REST resource-detail relationship response also
identifies reflection sources and mirrors explicitly.

**Unused resource checks:** observed consumption of a mirror also counts as use of
its visible same-kind source, including declared chains. Automatic mirrors with
visible sources are exempt when unused, but their existence alone does not prove
source use. Without adequate consumer inventory, a source is unknown rather than
unused; see [audit evidence under partial access](configuration.md#audit-evidence-under-partial-access).

**Agent context (MCP and REST):** `get_resource` and the REST AI resource context expose an optional `resourceContext.reflection` block. It separates `declaredSource` from an authorized observed `source`, includes recorded copy metadata and the authorized source resource version, and lists up to 20 `visibleMirrors` with `truncated` when more authorized mirrors were observed. This lookup spans namespaces in the available cache independently of the resource-context graph. Unreadable endpoints and their versions are withheld; omitted-field reasons describe unavailable cache evidence or denied access. These observations do not prove complete distribution or synchronization health.

**Partial visibility:** unavailable sources are not called missing, and visible mirror
counts are not expected totals. Radar does not diagnose absent mirrors, name conflicts,
controller availability, or synchronization lag. Controller configuration and version
can further restrict eligible namespaces. Inspect controller logs when a declared
relationship is not being reconciled.

| Resource | Group | Topology | Detail View |
|----------|-------|----------|-------------|
| ConfigMap | Core | Source → mirror configuration edge | Reflection settings, visible mirrors, source navigation, copy-version evidence, local configuration warnings |
| Secret | Core | Source → mirror configuration edge when included and authorized | Same metadata-only reflection details; values remain behind existing reveal controls |

---

## Karpenter

[Karpenter](https://karpenter.sh/) is the standard node autoscaler for Kubernetes, replacing Cluster Autoscaler on AWS (EKS), Azure (AKS NAP), and generic clusters.

### What Radar Shows

**Capacity view:** When Radar discovers Karpenter NodePools (and the current identity can list them), a cluster-wide **Capacity** view appears in navigation — a read-only diagnosis surface across four screens:
- **Overview** — fleet KPIs with claim lifecycle detail, a cluster scheduling-capacity bar (scheduled requests vs allocatable, in-flight claim capacity beyond the allocatable edge, pending demand as a not-to-scale count), prioritized operational signals, and the NodePool inventory
- **NodePool detail** — the capacity ledger (configured limit, provisioned, headroom, allocatable, scheduled requests, unallocated, actual usage) plus claim lifecycle, fleet composition, and workload attribution
- **Demand** — pending pods grouped by scheduling signature, each group evaluated against every NodePool's declared constraints with per-predicate evidence
- **Activity** — provisioning, disruption, interruption, and termination episodes classified from Karpenter's exact event vocabulary

Every quantity carries per-value certainty (`= ≥ ≤ ?`): unavailable is never rendered as zero, partial is never rendered as exact, and **scheduling capacity is kept structurally distinct from actual usage** — Karpenter schedules on pod requests, so usage is an efficiency signal, never scheduler headroom. Issues, Pending-pod drawers, and the Home posture card deep-link into the right diagnosis. Full reference: [Capacity documentation](capacity.md).

**Node removal:** Nodes marked for removal show an operational lifecycle status while keeping readiness and independent failures visible. The drawer shows current pods and a read-only drain/PDB estimate. See [Node status and removal](nodes.md) for the shared UI/API/MCP contract.

**Topology:** Full provisioning chain — NodePool → NodeClaim → Node → Pod. See which NodePool owns which NodeClaims, which Nodes they provisioned, and what Pods are running on them. NodePool → NodeClass edges show the provider-specific configuration each pool uses.

<p align="center">
  <img src="screenshots/integrations/karpenter-topology.png" alt="Karpenter Topology" width="800">
  <br><em>Karpenter in Topology View — NodePool → NodeClaim provisioning chain</em>
</p>

**NodePool Detail View:**
- Status conditions (Ready)
- Clickable NodeClass reference (EC2NodeClass, AKSNodeClass, or generic)
- Resource limits (CPU, memory)
- Disruption policy and consolidation settings
- Disruption budget reasons, termination grace period, and requirement `minValues`
- Instance requirements (types, zones, architectures)
- Template labels applied to provisioned nodes

<p align="center">
  <img src="screenshots/integrations/karpenter-nodepool-detail.png" alt="NodePool Detail" width="800">
  <br><em>NodePool Detail View — Status, related NodeClaims, and full specification</em>
</p>

**NodeClaim Detail View:**
- Provisioning timeline with timestamps
- Status conditions (Initialized, Launched, Registered, Ready)
- Instance type, capacity, and zone
- Requirements (instance types, architectures, OS)
- Clickable Node and NodeClass references

**NodeClass Detail View** (EC2NodeClass, AKSNodeClass, etc.):
- AMI selector terms and aliases
- Block device mappings (volume type, size, encryption)
- IAM role configuration
- Subnet and security group discovery tags
- Instance metadata options (IMDS configuration)

**Resource Browser:** Smart columns show status, NodeClass reference, limits, and disruption policy at a glance.

<p align="center">
  <img src="screenshots/integrations/karpenter-nodepools-list.png" alt="NodePool List" width="800">
  <br><em>NodePool Resource Browser — Status, NodeClass, limits, and disruption policy at a glance</em>
</p>

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| NodePool | `karpenter.sh/v1` | Yes | Yes | Yes |
| NodeClaim | `karpenter.sh/v1` | Yes | Yes | Yes |
| EC2NodeClass | `karpenter.k8s.aws/v1` | Yes | Yes | Yes |
| AKSNodeClass | `karpenter.azure.com/v1alpha2` | Yes | Generic | Yes |
| GCENodeClass | `karpenter.k8s.gcp/v1alpha1` | Yes | Generic | Yes |

All provider-specific NodeClass variants are automatically detected and supported.

---

## Cluster API (CAPI)

[Cluster API](https://cluster-api.sigs.k8s.io/) is the Kubernetes sub-project for declarative cluster lifecycle management. Used by platform teams to provision and manage workload clusters.

### What Radar Shows

**Topology:** Full CAPI ownership chain — ClusterClass → Cluster → KubeadmControlPlane → Machine → Node, and Cluster → MachineDeployment → MachineSet → Machine → Node. MachineHealthCheck → Cluster protection edges. Machine → Node edges use status.nodeRef (semantic, not owner-ref).

ClusterClass links use the namespace declared by the Cluster, defaulting to the Cluster’s namespace when omitted. Both `spec.topology.classRef` and the older supported `class`/`classNamespace` API fields are read. Owner links require the declared API group as well as kind and name; same-named resources from unrelated groups remain distinct.

**Cluster Detail View:**
- Phase, version, cluster class, control plane endpoint
- Control plane and worker replica counts (v1beta2-aware)
- Control plane and infrastructure references (clickable)
- ClusterClass topology section (worker MachineDeployments table)
- "Connect to Cluster" button — auto-connects Radar to the workload cluster
- "Download Kubeconfig" button
- Conditions

**Machine Detail View:**
- Phase, role (Control Plane / Worker), version, provider ID
- Clickable Node reference (via status.nodeRef)
- Addresses table, node info (OS, architecture, kernel, kubelet)
- Bootstrap and infrastructure references

**MachineDeployment Detail View:**
- Phase, replicas (desired/ready/available/up-to-date), strategy
- Version, cluster name
- Machine template references
- Owned machines label hint (copyable)

**KubeadmControlPlane Detail View:**
- Replicas, version, initialized status (v1beta2-aware)
- Machine template with drain/volume detach/deletion timeouts
- Kubeadm config highlights (cert SANs)
- Last remediation info
- Owned machines label hint

**ClusterClass Detail View:**
- Infrastructure, control plane, worker topology tables
- Variables with schema types
- Patches with definitions and enabledIf expressions

**MachineHealthCheck Detail View:**
- Expected/healthy machine counts, remediations allowed
- Label selector display
- Unhealthy conditions tables (v1beta1 + v1beta2 formats)
- Remediation template

**Additional renderers:** MachineSet, MachinePool, MachineDrainRule, KubeadmConfig/Template

**Resource Browser:** Smart columns for all CAPI kinds — phase badges, replica counts, cluster names, roles, versions.

**Machine conditions:** A modern `status.v1beta2.conditions` True resolves the same-named deprecated failure in a v1beta1 Machine response. Expected progress stays selected so this cleanup cannot reveal a new warning behind it. Unknown, including aggregate Ready, does not establish recovery, so it does not suppress the deprecated failure; this preserves diagnostics for provisioned Machines whose nodes never join. Failed/stuck phase detections retain priority; their condition detail uses this selection rule, including the expected-progress exception. Legacy-only and direct v1beta2 responses keep their existing interpretation. Other CAPI kinds, renamed condition types, progress rules and timers are unchanged.

**Topology-controlled badge:** Resources managed by ClusterClass (label `topology.cluster.x-k8s.io/owned`) show a warning banner.

**Fleet topology mode:** Dedicated "Fleet" view filters to CAPI and infrastructure provider resources only, giving a clean cluster-management view without application workload noise. Groups start expanded by default.

![CAPI Fleet Topology — 5 GKE clusters with MachineDeployments, MachinePools, and provider resources](images/capi/fleet-topology.png)

**Resource browser** with smart columns per CAPI kind — Provider detection, phase badges, replica counts:

![CAPI Cluster list with Provider column](images/capi/cluster-list.png)

**Cluster detail view** with Connect to Cluster and Download Kubeconfig actions, provider detection, and clickable references to infrastructure resources:

![Cluster detail with Connect button and provider references](images/capi/cluster-detail.png)

### Infrastructure Provider Renderers

Radar has first-class renderers for **AWS (CAPA)**, **GCP (CAPG)**, and **Azure (CAPZ)** infrastructure provider resources. These surface provider-specific operational data — instance types, scaling config, VPC/subnet topology, managed service addons — that would otherwise be buried in raw YAML.

**AWS EKS control plane** — VPC topology with subnets (Public/Private badges), security groups, EKS addons, IAM roles:

![AWSManagedControlPlane with VPC, subnets, and IAM details](images/capi/aws-controlplane.png)

**GCP GKE control plane** — project, location, release channel, and conditions timeline with left-aligned timestamps:

![GCPManagedControlPlane with conditions timeline](images/capi/gcp-controlplane.png)

**Managed machine pools**: Instance/VM types, scaling config (autoscaling min/max), capacity type badges (On-Demand/Spot), node management (auto-repair/upgrade), labels and taints.

**Azure AKS**: Location, resource group, SKU tier, network plugin/policy, System/User mode badges, Regular/Spot priority, availability zones.

**Individual machines**: Instance type/state badges, provider IDs, addresses, conditions.

**Templates and cluster stubs**: Lightweight renderers for instance templates (with resolved capacity) and cluster infrastructure stubs (endpoint + failure domains).

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| Cluster | `cluster.x-k8s.io` | Yes | Yes | Yes |
| ClusterClass | `cluster.x-k8s.io` | Yes | Yes | Yes |
| Machine | `cluster.x-k8s.io` | Yes | Yes | Yes |
| MachineSet | `cluster.x-k8s.io` | Yes | Yes | Yes |
| MachineDeployment | `cluster.x-k8s.io` | Yes | Yes | Yes |
| MachinePool | `cluster.x-k8s.io` | Yes | Yes | Yes |
| MachineHealthCheck | `cluster.x-k8s.io` | Yes | Yes | Yes |
| MachineDrainRule | `cluster.x-k8s.io` | No | Yes | No |
| KubeadmControlPlane | `controlplane.cluster.x-k8s.io` | Yes | Yes | Yes |
| KubeadmControlPlaneTemplate | `controlplane.cluster.x-k8s.io` | No | Generic | No |
| KubeadmConfig | `bootstrap.cluster.x-k8s.io` | No | Yes | No |
| KubeadmConfigTemplate | `bootstrap.cluster.x-k8s.io` | No | Generic | No |
| AWSManagedControlPlane | `controlplane.cluster.x-k8s.io` | Yes | Yes | No |
| AWSManagedMachinePool | `infrastructure.cluster.x-k8s.io` | Yes | Yes | No |
| AWSMachine | `infrastructure.cluster.x-k8s.io` | Yes | Yes | No |
| AWSMachineTemplate | `infrastructure.cluster.x-k8s.io` | No | Yes | No |
| AWSManagedCluster | `infrastructure.cluster.x-k8s.io` | No | Yes | No |

---

## KEDA

[KEDA](https://keda.sh/) (Kubernetes Event-Driven Autoscaling) is a CNCF graduated project that scales workloads based on external event sources — queues, streams, cron schedules, Prometheus metrics, and 60+ other triggers.

### What Radar Shows

**Topology:** ScaledObject → target workload (Deployment, StatefulSet, or Rollout). ScaledObject and ScaledJob triggers also link to observed TriggerAuthentication or ClusterTriggerAuthentication resources. Authentication is a dependency, not an autoscaler target; omitted kind defaults to a same-namespace TriggerAuthentication. Cluster-scoped targets retain per-kind read gating. These declarations do not prove credential validity or trigger readiness. Applications configuration references and counts exclude authentication objects the caller cannot read.

<p align="center">
  <img src="screenshots/integrations/keda-topology.png" alt="KEDA Topology" width="800">
  <br><em>KEDA in Topology View — ScaledObject → Deployment → Pod scaling chain</em>
</p>

**ScaledObject Detail View:**
- Status conditions (Ready, Active, Paused, Fallback)
- Target workload reference
- Min/Max/Idle replica configuration
- Polling interval and cooldown period
- Trigger list with type and metadata
- Generated HPA name
- Pause state, and whether KEDA has confirmed it (see [Pause states](#keda-pause-states))

<p align="center">
  <img src="screenshots/integrations/keda-scaledobject-detail.png" alt="ScaledObject Detail" width="800">
  <br><em>ScaledObject Detail View — Status conditions, target workload, triggers, and replica configuration</em>
</p>

**ScaledJob Detail View:**
- Status conditions
- Pause state, and whether KEDA has confirmed it
- Job target reference
- Scaling strategy (default, custom, accurate, eager)
- Success/failure limits
- Trigger list

**TriggerAuthentication Detail View:**
- Pod identity provider and configuration
- Secret references with linked Secret navigation
- Environment variable mappings
- External secret providers (HashiCorp Vault, Azure Key Vault, AWS Secrets Manager)

**Resource Browser:** Smart columns show status, target workload, trigger count, and replica range at a glance.

<p align="center">
  <img src="screenshots/integrations/keda-scaledobjects-list.png" alt="ScaledObject List" width="800">
  <br><em>ScaledObject Resource Browser — Status, target workload, trigger count, and replica range</em>
</p>

### KEDA pause states

Radar reads KEDA's pause annotations the way KEDA does. The resource list, detail pages, topology and AI summaries all use the same rule. Applications uses it for ScaledJobs: a confirmed pause shows as Paused unless the latest Job is running, failed or can't be scheduled.

| Annotation (`autoscaling.keda.sh/…`) | Effect |
|---|---|
| `paused` | Stops scaling and keeps the current replicas. A ScaledJob starts no new Jobs. |
| `paused-replicas: "N"` | Stops scaling and holds the workload at N. It pauses whatever its value, even next to `paused: "false"`. ScaledObject only. |
| `paused-scale-in`, `paused-scale-out` | Stop one direction only (KEDA 2.18 and later). During a scale-out pause triggers can't start Pods from 0. KEDA can still raise the workload to its minimum, but not from 0 while a trigger is active or when `idleReplicaCount` is set. ScaledObject only. |

A value that isn't a boolean, such as `yes` or an empty string, counts as true for `paused` and the two one-way annotations. KEDA 2.12 pauses on `paused` whatever its value, even `"false"`; Radar follows the newer rule.

| Status | Meaning |
|---|---|
| Paused | KEDA confirmed the pause. AI summaries add a held count: `Paused at 3 replicas`, or `Paused, 3 replicas requested` while KEDA's status doesn't record that count. Some KEDA versions, including 2.18 and 2.19, can leave out a count the workload already runs. |
| Scale-in paused, Scale-out paused, Scale-in/out paused | KEDA confirmed a one-way pause. |
| Pause requested | The annotation is set, but KEDA's status doesn't confirm it yet. AI summaries add a requested count. |
| Resume requested | No annotation pauses scaling any more, but KEDA still reports `Paused=True`. |

`Ready=False` shows the failure instead of the pause, and an active fallback shows as Fallback. Once KEDA reports a full pause, Radar ignores the Fallback condition, because a fallback no longer changes the replica count. The detail page explains the pause in every case.

KEDA sets the same `Paused=True` for a full and a one-way pause, so switching between them reads as confirmed before KEDA has acted. On KEDA 2.18 and 2.19, going from a one-way pause to `paused: "true"` never takes effect, whether you add it or replace the one-way annotation: KEDA keeps scaling and its HPA stays. Remove both annotations, wait until the status is no longer paused, then set `paused: "true"` again.

KEDA sometimes keeps `Paused=True` after a resume although it is acting on its triggers again ([kedacore/keda#6982](https://github.com/kedacore/keda/issues/6982), also seen on 2.21.1). Radar shows Resume requested there. If a ScaledObject's Last Active keeps updating, KEDA is checking its triggers; its HPA shows the current scaling. If a ScaledJob keeps getting new Jobs, KEDA has resumed it.

### Pause and resume autoscaling

A ScaledObject's page offers **Pause…**. Keep the current replicas, or hold the workload at a count you choose. While it is paused, the page offers **Resume…** and **Set replicas…**. A ScaledJob's page offers **Pause…** and **Resume…**.

| Action | What Radar writes on the ScaledObject or ScaledJob |
|---|---|
| Pause, keep the current replicas | `paused: "true"`, and removes `paused-replicas` |
| Pause at a count, or Set replicas | `paused-replicas: "N"`, and removes `paused` |
| Resume | removes both |

On a ScaledJob, KEDA reads only `paused`, so Radar writes only that one.

- Radar changes only these annotations, in one write. KEDA acts on them later: for a ScaledObject it deletes or recreates its HPA and scales the workload, for a ScaledJob it stops or starts creating Jobs. Until KEDA reports the change, the page shows Pause requested or Resume requested. If that stays, check that the KEDA operator is running.
- Radar shows one-way pauses but doesn't set or remove them. If one is set, Pause and Resume say what it means.
- KEDA can keep reporting Paused after a resume that worked. KEDA 2.19 and older can then ignore the next pause, so Radar warns before you confirm it.
- If a ScaledJob was edited while paused, resuming deletes the Jobs KEDA created before the edit, even ones still running. KEDA 2.14.0 and older always delete all of its Jobs. The `gradual` rollout strategy prevents both. Radar warns before you confirm.
- `paused` needs KEDA 2.12 for a ScaledObject and 2.11 for a ScaledJob. An older KEDA pauses a ScaledObject only on `paused-replicas` and can't pause a ScaledJob.
- When Argo CD, Flux or Helm manages the object, the dialog says whether it can revert the change.

These are reviewed actions (`keda.sh/ScaledObject/pause` and `/resume`, `keda.sh/ScaledJob/pause` and `/resume`, see [Resource Actions](resource-actions.md)). They need `get` and `patch` on `scaledobjects.keda.sh` or `scaledjobs.keda.sh`. Without that the buttons stay visible, turned off, and say what is missing. In Radar Cloud, Owners get both by default through the [managed KEDA grant](../deploy/helm/radar/README.md#cloud-owner-permissions). The chart gives Radar's own ServiceAccount no such right; add it with `rbac.additionalRules` where Radar runs without sign-in. If KEDA's admission webhook refuses the change, Radar shows its reason.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| ScaledObject | `keda.sh/v1alpha1` | Yes | Yes | Yes |
| ScaledJob | `keda.sh/v1alpha1` | Yes | Yes | Yes |
| TriggerAuthentication | `keda.sh/v1alpha1` | When referenced | Yes | Yes |
| ClusterTriggerAuthentication | `keda.sh/v1alpha1` | When referenced | Yes | Yes |

---

## Vertical Pod Autoscaler (VPA)

[VPA](https://github.com/kubernetes/autoscaler/tree/master/vertical-pod-autoscaler) automatically adjusts CPU and memory requests/limits for pods based on observed usage.

### What Radar Shows

**Topology:** VPA nodes appear in the Resources view with `EdgeUses` edges to target workloads, grouped in the Scalers section alongside HPA and KEDA.

**Detail View:** Target workload, update mode, per-container resource recommendations (target, lower bound, upper bound, uncapped), resource policy, and conditions. Each recommendation sits under the container's declared requests, read from the target's pod template (a CloudNativePG Cluster's `spec.resources` for its `postgres` container); pods an updating VPA has resized may differ, and a target Radar can't read leaves the row out. A Pod's containers show the recommended target of the one VPA that targets the Pod's Deployment (else its direct owner, such as a StatefulSet or CloudNativePG Cluster), linking to it; with several VPAs on one owner, a conflict VPA itself refuses, none is shown. Prometheus-backed rightsizing for a Deployment, StatefulSet or DaemonSet shows the same VPA's target beside Radar's own suggestion, and says when the VPA's update mode lets it set other requests on Pods. It is a second opinion: it doesn't change Radar's suggestion.

Target links use the API group in `targetRef.apiVersion`. Built-in targets without an API version use their standard group. A VPA that targets a CloudNativePG `Cluster` appears under the Cluster's Related Resources, and the VPA's scale target is the Cluster; topology has no CNPG Cluster node, so there is no edge.

**Problem Detection:** Alerts for unsupported configurations, missing recommendations, and low confidence scores.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| VerticalPodAutoscaler | `autoscaling.k8s.io/v1` | Yes | Yes | — |

---

## Gateway API

[Gateway API](https://gateway-api.sigs.k8s.io/) is the next-generation Kubernetes networking API, replacing Ingress with more expressive routing, traffic splitting, and multi-tenant support.

### What Radar Shows

**Topology:** Full network path — GatewayClass → Gateway → HTTPRoute/GRPCRoute/TCPRoute/TLSRoute/UDPRoute → Service → Pod, with a ListenerSet drawn between the Gateway it names and the routes that name it. Visualize how traffic flows from the gateway controller through routes to your backend services.

<p align="center">
  <img src="screenshots/integrations/gateway-topology.png" alt="Gateway API Topology" width="800">
  <br><em>Gateway API in Topology View — GatewayClass → Gateway → HTTPRoute → Service traffic path</em>
</p>

**Gateway Detail View:** Listeners, addresses, attached routes, and status conditions. A listener the controller reports as failing is named with its reason at the top of the page and on its card, and counted in the list, unless the report is about an earlier version of the Gateway. Each listener also lists direct routes bound to it with their controller status (accepted, rejected, unresolved references, pending, unknown, or no status) and reason; Gateway-wide or port-scoped aggregate routes and routes naming a missing listener appear in their own sections. "ListenerSets" says which ListenerSets the Gateway allows and how many are attached; the API's default is none.

**ListenerSet Detail View:** Whether its Gateway accepted it and why not, the linked Gateway, and the same listener cards as a Gateway. A controller can report the set as Programmed while one of its listeners is dead, so failing listeners are counted from each listener's own conditions, on the page and in the list. A set no controller has reported on reads "Waiting for a Controller". After an edit, a report on the earlier version isn't used: the set reads "Pending", and its listeners don't count as failing, until the controller reports again. The page still shows the last report, marked as old. Route counts, and the number of attached ListenerSets on a Gateway, are always the last reported ones, also after an edit.

**BackendTLSPolicy Detail View:** The Services it applies to (one port or all), the server name, the names the backend's certificate must match, and the trusted CA. Policy Status shows each Gateway's (or other ancestor's) answer; a failure several of them report is shown once, with their names. A Gateway is linked only when the controller reported its namespace. "Not reported" means no controller has written a status, which usually means no route uses a target as a backend. "Accepted" means the controller took the settings, not that a TLS connection was tested. Reports on an earlier version of the policy read "Pending", as for a ListenerSet. When only some are old and the current ones accept the policy, it reads "Accepted (1/2)" in grey: an old report can stay after its controller was removed. A `v1alpha2` policy, whose fields have other names, gets the generic page and reads "See YAML" in the list.

**ReferenceGrant Detail View:** Which kinds in which namespaces may refer to what in this one. A target without a name reads "Any Service in this namespace", and API groups are shown as written, since a wrong group never matches. A ReferenceGrant has no status, so Radar shows no health for it.

**GatewayClass Detail View:** Controller name, description, parameters reference, and status conditions.

**HTTPRoute Detail View:** Rules with path/header matching, backend references, filters, and weights. **Serves** names the hostnames the route actually answers when it sets none of its own or a wildcard: each route hostname intersected with the hostname of every listener it attaches to (skipping listeners that rejected it, failed, or don't admit its namespace). A name that a more specific listener on the same port takes is left out, or listed under "except" when it sits inside a served wildcard and nothing else serves it to the route; names admitted only through a namespace selector read "maybe". Each parent in Parent Status shows its own conditions with reason and message; there is no route-level Conditions section, since the conditions belong to each parent. Backend readiness is in the network trace.

**GRPCRoute Detail View:** Service/method matching, backend references, and filters.

**Issues:** A Gateway or GatewayClass that is not Accepted or Programmed, and each failing listener of a Gateway that is (Conflicted, not Accepted, not Programmed, or with unresolved references such as a missing certificate Secret). Listeners failing for the same reason share one issue that names them. A route a parent Gateway rejected is an issue on the route.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| GatewayClass | `gateway.networking.k8s.io/v1` | Yes | Yes | Yes |
| Gateway | `gateway.networking.k8s.io/v1` | Yes | Yes | Yes |
| ListenerSet | `gateway.networking.k8s.io/v1` | Yes | Yes | — |
| HTTPRoute | `gateway.networking.k8s.io/v1` | Yes | Yes | Yes |
| GRPCRoute | `gateway.networking.k8s.io/v1` | Yes | Yes | Yes |
| TCPRoute | `gateway.networking.k8s.io/v1alpha2` | Yes | Yes | Yes |
| TLSRoute | `gateway.networking.k8s.io/v1alpha2` | Yes | Yes | Yes |
| UDPRoute | `gateway.networking.k8s.io/v1alpha2` | Yes | Yes | Yes |
| BackendTLSPolicy | `gateway.networking.k8s.io/v1` | — | Yes | — |
| ReferenceGrant | `gateway.networking.k8s.io/v1`, `v1beta1` | — | Yes | — |

---

## Traefik

[Traefik](https://traefik.io/) is a modern reverse proxy and ingress controller for Kubernetes, with dynamic configuration, middleware chains, and advanced traffic management via CRDs.

### What Radar Shows

**Topology:** Full Traefik routing path — IngressRoute → Middleware → Service (or TraefikService → Service) with TLS and transport configuration edges. See how traffic flows from entrypoints through middleware chains and weighted/mirroring TraefikServices to backend Kubernetes Services. Both **Resources** and **Traffic** view modes are supported.

**IngressRoute / IngressRouteTCP / IngressRouteUDP Detail View:**
- Entry points and TLS configuration (secret, cert resolver, TLS options/stores)
- Route match expressions with priority and kind badges
- Per-route services with port, weight, and ServersTransport links
- Per-route middleware references with cross-namespace indicators
- Aggregated middleware chain with numbered ordering
- Alert banners for no-route or no-service configurations

**Request path** (top of the IngressRoute drawer): one line per rule — entry points → match → its Middlewares in order → its backends (several are joined by "/": Traefik load-balances across them by weighted round robin, it doesn't chain them) — with each backend's ready pods ("2 of 2 pods ready") and the route's TLS: the certificate's expiry when it names a Secret (Traefik loads `tls.crt` from a Secret of any type, so Radar reads an Opaque one too; "expires in 12d", amber within 14 days, red once expired), "requested from ACME resolver `le`" for a `certResolver`, and for `tls: {}` that Traefik picks the certificate from its TLS store by SNI. A route without `spec.tls` reads "No TLS declared on this route": an entry point's `http.tls` in Traefik's static configuration can still add TLS, and Radar doesn't read it. A named Secret Radar doesn't find reads amber: Traefik logs the error and serves another certificate from its store. A Middleware or backend reads **missing** only when the same evidence as the missing-reference Issue (below) proves it: a running Traefik v3 loads the route, the inventory is synced cluster-wide, and the caller may read everything behind that answer. Otherwise it reads "can't tell" — always for the legacy `traefik.containo.us` group, a `name@provider` reference, a refused cross-namespace reference, or a target namespace the caller can't see — never missing. A chain or errors Middleware that exists but leads to a missing member or errors-page Service is not marked missing itself: the step reads "references missing Middleware `ns/name`" (or the Service), and the route still gets `middleware_missing`, because Traefik drops the router either way. Ready counts come from the pods the Service selects, as the network trace counts them (a `publishNotReadyAddresses` Service counts every pod with an IP); a selectorless Service shows no count, never "0 of 0". Where the caller may list the Service, a backend `port` that matches none of its ports reads "no port N on this Service" (Traefik, v2 and v3, matches a number against `spec.ports[].port` and a name against `spec.ports[].name`, and drops the router otherwise; an ExternalName Service takes any number). The certificate's expiry is read only where the caller may list Secrets in the route's namespace, and only the expiry date leaves Radar; when Radar can't read the Secret from its cache it says whether Secrets are still loading, failed to load, or are not collected in that namespace. A Middleware step used by several IngressRoutes says "used by N routes". A Middleware that **exists** may still fail to build (for example a BasicAuth with no users on Traefik 3.6.19+/3.7.3+), which Traefik reports only in its log and dashboard. Ready counts show only for a Service Traefik routes to (not a refused cross-namespace reference) where the caller may list both Services and Pods in its namespace, and a reference's verdict only where the caller may list that kind in every namespace behind it.

**Middleware drawer — Used by:** the IngressRoutes whose rules use the Middleware, each linked, counted over the routes the caller can see ("in namespaces you can view" when the caller can't see every namespace; an empty list then is not proof it is unused). Only direct references count: a route that reaches it through a chain Middleware or a `name@provider` reference isn't listed, and the drawer says so. Neither is a route in another namespace when the running Traefik that loads it refuses cross-namespace references (`allowCrossNamespace` off), since Traefik drops that route; the "used by N routes" count on the IngressRoute drawer leaves it out the same way. Middlewares an entry point adds (`entryPoints.<name>.http.middlewares` in Traefik's static configuration) aren't read, so they appear neither here nor in the request path. Routes are matched to the Middleware by namespace and name, not API group: a legacy `traefik.containo.us` route counts toward a `traefik.io` Middleware of the same name, although Traefik v3 doesn't load that group, so the list errs toward "in use". At most 200 routes are listed, without pod counts or certificates, which this drawer doesn't show. Gateway API HTTPRoutes and GRPCRoutes that run the Middleware through an `ExtensionRef` filter (Traefik's Gateway provider, `group: traefik.io`) are listed too, from the Middleware's Related Resources, which link them both ways: under Configuration on the route and Used By on the Middleware.

Both read `GET /api/traefik/routes` (`?namespace=&name=[&group=]` for one IngressRoute, `?middleware=ns/name` for one Middleware's users; only `?namespaces` narrows the read), in both `traefik.io` and `traefik.containo.us`, composed from Radar's caches in one request: one row per rule with `hosts` parsed from `Host(...)`/`HostRegexp(...)`, per-kind `coverage`, and problem codes (`backend_missing`, `backend_port_missing`, `backend_not_ready`, `middleware_missing`, `cert_expired`, `cert_expiring`, `duplicate_host` for the same normalized rule on overlapping entry points in another IngressRoute, `gateway_route_host` when an HTTPRoute or GRPCRoute the caller can read names one of the rule's `Host()` values exactly or under a wildcard, listed in `gatewayRoutes`). `gateway_route_host` is a migration hint: Radar doesn't join Gateway listeners or Traefik's static configuration to entry points, so it doesn't say which router wins; `HostRegexp` values, rules with a negation (`!`) and routes without `hostnames` aren't compared, and the Middleware form doesn't read Gateway routes. The IngressRoute drawer shows both host notes under each rule. A rule of a child IngressRoute (`spec.parentRefs`, Traefik 3.6 multi-layer routing) carries its `parents`: Traefik matches it only after a parent's rule, so the request path starts it "after" the parent instead of at entry points, and it is never compared for `duplicate_host`. `usedBy` counts distinct IngressRoutes over every route the caller can see, including Middlewares a rule names on a backend (`services[].middlewares`, applied by Traefik v3); the request path does not draw those backend-level steps. The single-route and Middleware forms build full rows only for the routes they return; the plain list stops at 5,000 rows (`truncated`). On a Radar without the endpoint the drawers look as before. IngressRouteTCP/UDP are not covered.

**Resource Browser:** Smart columns show entry points, hosts (extracted from match expressions), route summaries, TLS status, and middleware counts. All 10 Traefik kinds have dedicated table columns — Middleware shows type, TraefikService shows type and targets, ServersTransport shows insecure/serverName, TLSOption shows min TLS version.

**Middleware / MiddlewareTCP Detail View:** type-aware rendering — `chain` links its member middlewares, auth middlewares (basicAuth/digestAuth/forwardAuth) show **secret references only, never values**, `errors` shows its service and status mapping, and unknown/plugin types fall back to a key/value view with nested credential keys redacted.

**TraefikService Detail View:** weighted backends with weight bars, mirroring (primary plus mirrors with percentages), and the load-balancing strategy.

**TLSOption Detail View:** minimum/maximum TLS versions, cipher suites, and client-auth configuration.

**ServersTransport / ServersTransportTCP Detail View:** SNI, an `insecureSkipVerify` warning banner, CA/client-cert secret references, and timeouts.

**Secret safety:** inline credentials in a Traefik CRD spec are redacted in the AI/MCP context (`get_resource`) — credential keys and high-confidence secret patterns are masked — and the Middleware detail renderer shows secret *references* only, never values. Reference names (`secretName`, `basicAuth.secret`, `rootCAsSecrets`) are preserved so you can still diagnose a bad reference. The raw YAML view still shows the object as stored in the cluster.

### Cluster Audit checks

Traefik ships no admission webhook or linter, so a typo'd reference is accepted, and Traefik then does not load any router that needs it: the route serves nothing (a 404 unless another router matches) and the error shows only in Traefik's log and dashboard. When a running Traefik loads the IngressRoute, `issues` reports it as a live failure on the IngressRoute (see [MCP](mcp.md)). Whether a running Traefik loads it follows that Traefik's version, read from its image tag: from 3.7 the route's class is `spec.ingressClassName` when set (even empty), else the `kubernetes.io/ingress.class` annotation; earlier 3.x reads only the annotation. With a tag that names no minor version (`traefik:v3`), the route counts as loaded only when both rules admit it; an image pinned only by digest names no version, so Radar doesn't treat it as Traefik v3. Radar's Cluster Audit catches the common dangling-reference cases as **Reliability** checks:

| Check | What it catches |
|-------|-----------------|
| `traefikRouteMissingService` | An IngressRoute referencing a Service or TraefikService that doesn't exist |
| `traefikRouteMissingMiddleware` | An IngressRoute referencing a Middleware that doesn't exist |
| `traefikChainMissingMiddleware` | A `chain` Middleware listing a member Middleware that doesn't exist |
| `traefikErrorsMissingService` | An `errors` Middleware whose `errors.service` references a Service that doesn't exist |

These checks are **inventory-authoritative**: a "missing X" finding is asserted only when that target kind is served by a cluster-wide synced informer, so a namespace-scoped (RBAC-limited) cache skips the check rather than fabricating a false positive. Matching is group-aware — a `traefik.io` reference is not satisfied by a `traefik.containo.us` object — and cross-namespace references resolve correctly.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| IngressRoute | `traefik.io/v1alpha1` | Yes | Yes | — |
| IngressRouteTCP | `traefik.io/v1alpha1` | Yes | Yes | — |
| IngressRouteUDP | `traefik.io/v1alpha1` | Yes | Yes | — |
| Middleware | `traefik.io/v1alpha1` | Yes | Yes | — |
| MiddlewareTCP | `traefik.io/v1alpha1` | Yes | Yes | — |
| TraefikService | `traefik.io/v1alpha1` | Yes | Yes | — |
| ServersTransport | `traefik.io/v1alpha1` | Yes | Yes | — |
| ServersTransportTCP | `traefik.io/v1alpha1` | Yes | Yes | — |
| TLSOption | `traefik.io/v1alpha1` | Yes | Yes | — |
| TLSStore | `traefik.io/v1alpha1` | Yes | Generic | — |

The legacy `traefik.containo.us` API group (pre-v2.11) is warm-listed alongside `traefik.io` so older clusters don't pay first-list latency.

---

## Contour

[Contour](https://projectcontour.io/) is a Kubernetes ingress controller using Envoy proxy, providing a powerful HTTPProxy CRD with route delegation, weighted routing, TLS termination, and TCP proxying.

### What Radar Shows

**Topology:** Full Contour routing path — HTTPProxy (root) → HTTPProxy (child, via delegation) → Service, with TLS secret configuration edges. Root proxies with `spec.virtualhost` appear as entry points; child proxies referenced via `spec.includes` are connected via delegation edges. Both **Resources** and **Traffic** view modes are supported.

TLS references resolve local Secret names and delegated `namespace/name` names consistently, including client CA/CRL and upstream validation bundles. Configuration graphs reuse cached Secret metadata even when general Secret display is disabled; unavailable metadata remains unknown. Declared references do not establish that Contour has accepted or authorized TLS delegation, and topology does not serialize Secret values.

<p align="center">
  <img src="screenshots/integrations/contour-topology.png" alt="Contour Topology" width="800">
  <br><em>Contour in Topology View — HTTPProxy → Service routing with delegation</em>
</p>

**HTTPProxy Detail View:**
- Status banner for invalid or orphaned proxies
- Virtual host FQDN and TLS configuration with clickable Secret links
- Routes with prefix/header conditions and backend services (name, port, weight)
- Delegation includes with cross-namespace indicators and condition prefixes
- TCP proxy services for passthrough configurations
- Status conditions (Valid/Invalid/Orphaned)

**Resource Browser:** Smart columns show FQDN, route count, include count, TLS status (shield icon), and validity status at a glance.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| HTTPProxy | `projectcontour.io/v1` | Yes | Yes | Yes |

---

## cert-manager

[cert-manager](https://cert-manager.io/) automates TLS certificate management — issuing, renewing, and revoking certificates from Let's Encrypt, Vault, Venafi, and other issuers.

### What Radar Shows

**Topology:** Certificates, CertificateRequests, Orders and Challenges in the graph link to the observed Issuer or ClusterIssuer named by `spec.issuerRef`. Only issuers in `cert-manager.io` are linked; omitted kind and group default to `Issuer` and `cert-manager.io`. A ClusterIssuer appears only to callers allowed to read ClusterIssuers. Owner references connect the provisioning chain. Issuer links show dependencies, not issuance success.

<p align="center">
  <img src="screenshots/integrations/certmanager-topology.png" alt="cert-manager Topology" width="800">
  <br><em>cert-manager in Topology View — Certificate → CertificateRequest provisioning chain</em>
</p>

**Certificate Detail View:**
- Status conditions (Ready) with color-coded expiry warnings
- Validity period with progress bar (green → yellow → red as expiry approaches)
- Subject, DNS names, issuer reference
- Renewal time and last failure

**Renew now:** asks cert-manager for a new certificate at once, as `cmctl renew` does. The dialog shows what changes and what could go wrong, such as an authority's rate limits, an issuer that isn't ready, or a private key that stays the same. A working certificate stays in use until the new one is issued.
- It needs `get` on the Certificate and `update` on `certificates/status`, which cert-manager's default roles give to `edit` and `admin`. Without them there is no button.
- Radar says "Renewal requested" while cert-manager works. Whether it worked shows in the Certificate's own status: a new revision and new dates, or a failed attempt and its reason.
- If the renewal of a working certificate fails, cert-manager tries again only when that certificate is due. Failures add up until one attempt succeeds: each one doubles the wait between automatic retries, up to 32 hours by default.
- The button is disabled while cert-manager is already issuing. A renewal does nothing until that attempt ends, and Radar can't cancel one. If the attempt doesn't end, look at the Certificate's events and its newest CertificateRequest. While the current certificate still works, there may be no Issue about it.
- If an approval policy denied the last request, delete that CertificateRequest before you renew. Otherwise the renewal can fail on the old denial.
- It is off on a [shared Radar without sign-in](authentication.md#without-authentication).
- Before you renew because a private key leaked, set `spec.privateKey.rotationPolicy` to `Always`. With `Never`, and before cert-manager 1.18 also with no policy set, the new certificate keeps the old key. The dialog warns in both cases.
- cert-manager doesn't issue on its own for a second Certificate that uses the same Secret, but a renewal does, and replaces what the Secret holds. The dialog names the other Certificates if you can list them.

**Stuck certificates:** when a Certificate isn't ready, or its renewal failed, its Issue says where the current attempt stopped, quotes what the controller or certificate authority reported there, names and links that object, and gives the next step. Radar follows the attempt from the Certificate to its CertificateRequest, the Issuer or ClusterIssuer, and for ACME the Order and Challenge.

- **Only the current attempt counts.** That is the one CertificateRequest owned by the Certificate, for the revision after the issued one and for the issuer the Certificate names now. A request that failed before the current attempt began is ignored. So is a newer request that cert-manager hasn't picked up after a failed attempt. When several requests match, none is quoted.
- **Timing.** A recorded failure (a denied, invalid or failed request, a failed Order or Challenge, or a failed attempt on the Certificate) is an Issue at once, and stays one while cert-manager retries. So is an issuer that doesn't exist. A Certificate that was never issued, whose Secret doesn't exist and that has no recorded failure becomes an Issue after 5 minutes; until then its page says the certificate is being issued and shows its conditions. There is no such wait once another Issue the user can see, such as a Pod's or an Ingress's, reports its Secret missing: the Certificate's Issue then tells the real cause. A reissue has no such wait.
- **Access.** The explanation uses only objects whose pages the user could open: the CertificateRequest, Issuer, Order and Challenge follow the user's access to the namespace, and a ClusterIssuer needs the user's own permission to get and list ClusterIssuers. Without it, the Issue says so and quotes the CertificateRequest instead. cert-manager's default `view` aggregation leaves out ClusterIssuers.
- **One Issue per failure.** A failed CertificateRequest that its Certificate's Issue covers has no Issue of its own; the request, Order and Challenge pages show the Certificate's. Filtering issues by `kind=CertificateRequest`, `Order` or `Challenge` returns it too.
- **Not covered:** a Certificate that cert-manager never gave a Ready condition, and reasons cert-manager writes only to Events, such as a solver that matches no domain. For those the Issue points to the events of the Order, or of the Certificate when cert-manager hasn't created a CertificateRequest.

**Renewal failures:** Issues and AI issue context warn when cert-manager reports a failed issuance after the scheduled renewal time while the existing certificate is still reported Ready. The finding includes the latest failure time, the cause found as above, expiration and whether a retry is in progress; successful issuance clears it. It remains visible and becomes critical if the recorded validity expires before the Ready condition changes; it does not establish a live TLS outage. Detection uses current-generation Certificate status, without reading Secret values. Disabled renewal, early reissuance failures, stale or incomplete status, and stalled renewals without a reported failure are not covered.

**Dashboard:** Certificate health card showing healthy/warning/critical/expired certificate counts across all namespaces.

**Secret certificates.** Open a Secret to inspect PEM certificates under any data key. The drawer names the key, preserves certificate order within each bundle, and shows the subject, organization, issuer, DNS and IP alternative names, serial number, key type and validity dates. The dashboard's Secret expiry counts use the serving certificate in a TLS Secret's `tls.crt`.

<p align="center">
  <img src="screenshots/integrations/certmanager-certificate-detail.png" alt="Certificate Detail" width="800">
  <br><em>Certificate Detail View — Validity progress bar, DNS names, issuer reference, and status conditions</em>
</p>

<p align="center">
  <img src="screenshots/integrations/certmanager-certificates-list.png" alt="Certificate List" width="800">
  <br><em>Certificate Resource Browser — Ready status, domains, issuer, and expiry date at a glance</em>
</p>

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| Certificate | `cert-manager.io/v1` | Yes | Yes | — |
| CertificateRequest | `cert-manager.io/v1` | Yes | Yes | — |
| Issuer | `cert-manager.io/v1` | Yes | Yes | — |
| ClusterIssuer | `cert-manager.io/v1` | Yes | Yes | — |
| Order | `acme.cert-manager.io/v1` | Yes | Yes | — |
| Challenge | `acme.cert-manager.io/v1` | Yes | Yes | — |

---

Integration members for Metrics, Argo CD, cost, and traffic are available from the first request after Radar connects to Kubernetes. Discovery can continue in the background. Saving settings cancels work on the replaced members and refreshes affected views. See [Connection lifecycle](connection-lifecycle.md#connection-identity).

## Prometheus Operator

[Prometheus Operator](https://prometheus-operator.dev/) simplifies Prometheus setup on Kubernetes, providing CRDs for defining monitoring targets, alerting rules, and scrape configurations declaratively.

Looking for CPU, memory, throttling or HTTP request charts? See
[Workload metrics](workload-metrics.md). Those charts read a Prometheus-compatible
backend and do not require Prometheus Operator. This integration page describes
inspection of the Operator's Kubernetes resources and scrape configuration.

### What Radar Shows

**ServiceMonitor Detail View:**
- Status conditions
- Job label and scrape endpoint configuration (port, path, interval, scheme)
- Service selector (matchLabels)
- Namespace selector scope

**PrometheusRule Detail View:**
- Rule group breakdown with per-group rule counts
- Alert rules vs recording rules summary
- Group evaluation intervals

**PodMonitor Detail View:**
- Pod metrics endpoint configuration (port, path, interval, scheme)
- Pod selector (matchLabels)
- Namespace selector scope

**Resource Browser:** Smart columns show status, endpoint count, selectors, and job labels at a glance.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| ServiceMonitor | `monitoring.coreos.com/v1` | Service selection and scrape configuration | Yes | — |
| PodMonitor | `monitoring.coreos.com/v1` | Pod selection and scrape configuration | Yes | — |
| PrometheusRule | `monitoring.coreos.com/v1` | — | Yes | — |
| Alertmanager | `monitoring.coreos.com/v1` | — | Generic | — |

---

## VictoriaMetrics chart reads

The Helm chart grants Radar cluster-wide `get/list/watch` on VMAgent, VMCluster
and VMSingle (`vmagents`, `vmclusters`, `vmsingles` in
`operator.victoriametrics.com`) whenever it grants cluster-wide Secrets reads:
`rbac.secrets: true`, `rbac.helm: true`, auth enabled (`auth.mode != none`), or
cloud mode. These objects can carry inline credentials, so they share the same
grant decision as Secrets, and `rbac.secretAccess: none` removes both. There is
no separate VictoriaMetrics setting.

This rule excludes VMUser/VMAuth, alerting and scrape/probe resources, and the
Logs, Traces, Distributed and Anomaly families. The wildcard
`rbac.crdGroups.all: true` still grants `get/list/watch` on every API group and
resource, including core Secrets and these excluded kinds. See the
[chart reference](../deploy/helm/radar/README.md#crd-access).

---

## Trivy Operator

[Trivy Operator](https://aquasecurity.github.io/trivy-operator/) continuously scans your cluster for vulnerabilities, misconfigurations, exposed secrets, and license compliance issues.

### Checks › Vulnerabilities

**Checks → Vulnerabilities** (REST `/api/vulnerabilities`, MCP `list_vulnerabilities`) rolls the VulnerabilityReports up to the images that run now: which images carry Critical and High CVEs, which of those have a fix, and which workloads and namespaces run them. General image scanning requires Trivy Operator. The report views in Checks and workload drawers and the vulnerability summary on Home require the VulnerabilityReport kind. The rollup is not part of Issues or of the Best practices queue and score.

**Check for Java4Shell** runs on demand in the same tab, including in clusters without Trivy Operator. It uses image metadata for the digest of each visible running container to compare its declared `JAVA_VERSION` with the [Java4Shell advisory](https://github.com/advisories/GHSA-6g7j-4xh3-xq2q). An affected version declaration is a reason to confirm the installed JVM and its vendor's fix. The table groups replicas by workload, container and image build, and prioritizes groups with Pods running on nodes that report AVX-512 VBMI via Node Feature Discovery. Missing CPU labels or access to Nodes leave the capability unknown. A flag in the Pod spec is shown as declared, and does not change the priority. Where Trivy serves reports, **Find in Trivy reports** searches what those reports recorded for the same CVE.

The report explains why some containers could not be checked and names the registries that required authentication or throttled the scan. **Show skipped images** lists the affected workloads and running Pod counts. Images that set `JAVA_HOME` without a version declaration appear first with a prompt to verify the installed Java version. Rows link to the workload when Radar can resolve its owner, or to the visible Pod. Results list up to 100 matching and 100 unassessed groups and keep container totals for the full scope Radar checked. **Download JSON** saves the displayed result, its check time, context and namespace coverage.

When a node lacks an observed VBMI label, Radar can infer that VBMI is absent for a small set of documented x86 instance types. It reads the cloud provider and instance type from the Node object. The supported families are [AWS C6a, M6a and R6a](https://aws.amazon.com/blogs/compute/tuning-guide-for-amd-amazon-ec2-instances/), [Google Cloud C2 and C2D](https://docs.cloud.google.com/compute/docs/machine-resource), and [Azure Dav4 and Dasv4](https://learn.microsoft.com/en-us/azure/virtual-machines/sizes/general-purpose/d-family#dav4-and-dasv4-series). The documented processors for those families predate [Intel Xeon VBMI support](https://www.intel.com/content/www/us/en/support/articles/000058341.html) or [AMD EPYC AVX-512 support](https://www.amd.com/en/blogs/2022/amd-ecosystem-poised-and-ready.html). The UI and CLI show the instance type at check time alongside the affected Java declaration. Other x86 instance types without observed CPU evidence stay unknown.

Deployment, StatefulSet and DaemonSet drawers surface reported image vulnerabilities when the workload has findings. Open a finding to see the workload’s reports in **Checks → Vulnerabilities**.

For headless checks, run `radar check java4shell` or `kubectl radar check java4shell`. [Java4Shell CLI flags and exit codes](configuration.md#java4shell-cli)

The check follows the namespace selection, Radar's collection and the caller's list access to Pods and Nodes. It reads image manifests and configs for the registry digests those Pods report. Private lookups follow [Java4Shell registry access](authentication.md#java4shell-registry-access), and images Radar cannot read stay unassessed. Results count assessed versions outside the affected ranges by Java major. Ordinary Java 8 builds can appear here, while Oracle Java 8 Performance Pack `8u511b33-perf` is in the affected range.

The UI and CLI report progress by distinct image, platform and credential group. The UI allows four lookups in flight. The CLI allows eight overall, with at most four for Docker Hub. Both pace lookup starts at eight per second, with an initial burst of four and a five-minute registry budget. Radar waits at least one second between Amazon ECR Public manifest requests, including the requests within a single multi-platform lookup. Other registries continue checking during that wait. Each scan allows 24 uncached Docker Hub groups to protect the shared pull quota. Radar runs one advisory check at a time and shares registry rate-limit backoff with its runtime inventory. The UI can retain the running request as you navigate in Radar. Use **Cancel check** to stop it, or close the browser connection. A repeat check on the same Radar instance can reuse cached public results. Private registry access is checked on each new scan. If the scan stops before reading every image, narrow the namespace selection or use `radar check java4shell -n NAMESPACE`.

- **By fix** (default): the fixable findings as a list of package upgrades (below).
- **By image**: one row per running image, however many workloads run it, with its findings by severity, how many have a fix, and the workloads that run it. The image's OS sits on its name's line as quiet text, such as `nginx:1.18.0 · debian 10.9 · end of life`, or in the OS column when that is on. The scanned digest is in the name's tooltip.
- **By CVE**: each CVE with the images and workloads that carry it, and how many of its images have a fixed release.
- **By workload**: each workload's containers and what their images carry (two lines at most: past two, the first and how many more, each on hover), and its routes from outside the cluster. When the cluster has a Live Traffic source, an exposed workload's expanded row has a **See traffic** link, beside Open and All its CVEs, that opens Live Traffic focused on that workload. The link says nothing about who reached it: Live Traffic shows callers from inside the cluster too.

In every view a row's KEV pill and risk badge sit right after its name, on its first line, such as `CVE-2023-44487  KEV  Privileged +5`, with the description on the line below. A click anywhere on a row opens or closes it, except on its risk badge or a link, and except at the end of a drag that selects text. From the keyboard, the chevron is the row's button.

Every view lists the most severe rows first, and exposed first within each severity: rows with an exposed workload, then rows whose exposure is unknown, then the rest. Within that, rows with more exposed workloads come first, then rows in more workloads. A row's exposure is unknown when none of its workloads has a route Radar sees, but one runs in a namespace where Radar couldn't read every kind of route. In By workload, a workload with no findings read yet (its images aren't scanned) comes after every workload with findings. A workload is exposed when Radar sees a route to it from outside the cluster. A globe icon marks that workload in By workload and in expanded rows, and its tooltip names the route, such as `LoadBalancer kube-system/traefik`. Rows that span workloads say on one line how many workloads they affect and how many of those are exposed ("6 · 3 exposed", or "6 · exposure unknown"), with the names on the count's tooltip and in the expanded row. The **Exposed** chip keeps only those rows and combines with the other filters. Radar counts these routes:

- a LoadBalancer Service that selects the workload's Pods and has an address or node ports
- a NodePort Service that selects them
- an Ingress with an address whose backend Service selects them
- an HTTPRoute, GRPCRoute, TCPRoute, TLSRoute or UDPRoute attached to a Gateway that has an address, whose backend Service selects them. A backend that a request mirror copies requests to counts too. A route attached through a ListenerSet counts when that ListenerSet is attached to such a Gateway: the Gateway's `spec.allowedListeners` allows it and the ListenerSet's status says `Accepted=True`. A route the Gateway rejected (`Accepted=False`) doesn't count, and neither does a backend with weight 0 or a mirror set to copy no requests, since they get no traffic.

A route is something Radar sees configured, not proof that traffic reaches the workload: a NetworkPolicy or a firewall can still block it. "Outside the cluster" isn't the same as public: an internal LoadBalancer or a NodePort on private nodes counts too. When the Gateway controller reports that a route refers to a Service in another namespace it isn't allowed to (`ResolvedRefs=False`, `RefNotPermitted`), Radar checks that route's cross-namespace backends against the ReferenceGrants in their namespaces: a backend no grant allows doesn't count, and where Radar can't read the grants, or you may not, those workloads read Unknown. Until a controller writes that status, a route to a Service in another namespace counts, so such a workload can be marked although the route doesn't reach it. Where Radar or you can't read the ListenerSet a route is attached through, the namespaces of that route's backends read Unknown; one that doesn't exist carries no traffic.

Radar does not count these, so a workload reached only through one of them has no mark: an Ingress or Gateway without an address, hostNetwork and hostPort Pods, Istio Gateways and VirtualServices, Traefik IngressRoutes, Contour HTTPProxies, Knative Services, and Services without a selector. No mark never means a workload can't be reached. When the cluster serves any of those Istio, Traefik, Contour or Knative route kinds, the API lists them in `exposure.unchecked`. Where Radar can't read Ingresses, Gateways or routes, the page says so and those workloads read Unknown rather than unmarked. The same goes for your own access: Services and Ingresses you can't read in a workload's namespace, or Gateways and routes you can't read in every namespace (a shared Gateway can sit in any of them), leave your workloads without a route you can see reading Unknown. This depends only on your access, never on what exists where you can't look. Gateways and routes are read in every namespace you can see, whatever the namespace picker shows, since a shared Gateway often sits in its own namespace.

**Risky Pod settings.** A workload whose Pods run with a setting that lets a compromised container reach the node, or run as root, carries a gray risk badge beside its name, and a row shows one badge for its workloads: the most serious factor present and how many more, such as **Privileged +2**. Click the badge for every factor, serious ones first: what Radar found, such as `Host access: hostNetwork, hostPID`, `Runs as root: runAsUser 0` or `Privileged: node-agent`, and one line on why it matters. Where the row spans workloads, the first workload with the factor is named, and links to it, with how many more. Radar reads them from the specs of the Pods that run (and a CronJob's template) with the Best practices checks' rules, so it reads nothing extra and no wider than your access to Pods:

- **Privileged**: a container sets `securityContext.privileged: true` (the Privileged container check).
- **Host access**: the Pod sets `hostNetwork`, `hostPID` or `hostIPC`, or a container mounts the container runtime socket or a sensitive host path (`/`, `/etc`, `/proc`, `/sys`, `/var/run`, `/var/log`, `/root`), as the host and host path checks flag them.
- **Runs as root**: the effective `runAsUser` is 0.

A Windows Pod (`spec.os.name: windows`, or a node selector or required node affinity on `kubernetes.io/os=windows`) has no root or privilege escalation factor: its user is `runAsUserName`, and `allowPrivilegeEscalation` can't be set there.

Only containers that keep running count: an init container that runs to completion doesn't, a sidecar (`restartPolicy: Always`) does, and a host path counts only when such a container mounts it. The badge's popover shortens what the checks say to the key setting, such as `hostPath /var/run/docker.sock`, `SYS_ADMIN` or a host port's number.

Radar also reads four common factors. Most workloads carry some of them, so on their own they bring up no badge: on a row that has one they count in its **+N**, and its popover lists them after the serious ones, muted. Radar sends what was found behind a common factor only while the risk filter selects it, so otherwise the popover names the workloads that carry it, or for May run as root and Allows privilege escalation the setting their rule admits (`runAsNonRoot not set`, `not disabled`).

- **May run as root**: no setting rules root out, so the image's `USER` decides. Radar doesn't read the image's `USER`.
- **Dangerous capabilities**: a container adds a capability the capability checks flag: `SYS_ADMIN`, `NET_ADMIN` or `ALL`, or `NET_RAW`, `SYS_PTRACE`, `MKNOD` or `DAC_OVERRIDE`.
- **Allows privilege escalation**: a container doesn't set `allowPrivilegeEscalation: false`, as the Privilege escalation check reads it.
- **Host port**: a container sets `hostPort`. No Best practices check flags this, and the Exposed mark doesn't count it.

The **Serious risk** chip keeps only the rows with a workload that is privileged, has host access or runs as root, in one click. It leaves out the common factors, which mark most workloads. It sets `risk=privileged,hostAccess,runsAsRoot` and is on exactly when the link selects those three and nothing else. It is hidden when no workload in scope has a serious factor, unless the link sets it. **More filters** holds a **Risk factors** checklist of all seven, each with how many workloads in scope carry it. Select some to keep only the rows with a workload that carries any of them. A selected common factor also brings up the badge. Selecting **May run as root** keeps workloads that run as root too, and its count includes them. With **Exposed** on as well, one workload must be both exposed and carry a selected factor. Neither the chip nor the checklist shows when no workload in scope has any factor, unless the link sets one. A row's names tooltip lists its exposed workloads first, then the ones behind its badge. REST: `risk=privileged,hostAccess,runsAsRoot,mayRunAsRoot,dangerousCapabilities,privilegeEscalation,hostPort` (any of them). Every row's `riskFactors` and the CSV always carry every factor.

**Download CSV** saves the view you're on, with its search, severity, has-a-fix and namespace filters, as one row per item. The file lists everything the table shortens: every CVE ID an upgrade clears, every image and every workload. Each row starts with `cluster`, `scanned` (the oldest scan the row draws on, in UTC) and `status`: `ok`, or why the row has no findings, such as `not scanned` for a running image without a report, `partly scanned` for a workload with some containers unscanned, `not read` for an image past Radar's findings limit, and `no access`, `loading` or `read failed` for namespaces Radar couldn't read. Multi-value cells are separated by `; `. The `exposed_workloads` column lists the row's exposed workloads with their routes, such as `Deployment kube-system/traefik (LoadBalancer kube-system/traefik)`. It is empty when Radar sees no route and `unknown` where Radar couldn't read routes. With the Exposed filter, the namespaces where Radar couldn't read routes are rows too. Rows follow the page's order. Every view has a `risk_factors` column with the row's marks, such as `Privileged; Host access` or `May run as root; Allows privilege escalation`, with every factor whether or not the page shows it, empty when there are none. REST: `GET /api/vulnerabilities/export?view=image|fix|cve|workload|findings` with the same filters as `/api/vulnerabilities`, plus `exposed=1`, `eol=1` and `risk=`.

The findings export (`view=findings`) is one row per finding, image and workload container, the shape a compliance tracker such as a POA&M takes. After `cluster`, `scanned` and `status` its columns are `cve`, `severity`, `score`, `title`, `package`, `package_type`, `installed_version`, `fixed_version`, `fix_target`, `fix_available` (`yes` or `no`), `image`, `digest`, `namespace`, `workload_kind`, `workload`, `container`, `exposure`, `routes` and `link`. `exposure` is `exposed`, `unknown` (Radar couldn't read every kind of route in that namespace), or empty when Radar sees no route, and `routes` names the workload's routes, such as `LoadBalancer kube-system/traefik`. A running image that isn't scanned, or whose findings weren't read, is a row per workload container with the finding cells empty. A workload filter, the Exposed filter or a risk filter (Serious risk or Risk factors) keeps only that workload's, the exposed workloads' or the selected workloads' rows. Severity words are `Critical`, `High`, `Medium`, `Low` and `Unrated` in every export. Radar Cloud's fleet view writes the same columns, one row per item per cluster.

**Known exploited and EPSS, from Radar Cloud.** A Radar connected to Radar Cloud gets Radar Cloud's copy of CISA's Known Exploited Vulnerabilities catalog (KEV) and FIRST's EPSS scores. Radar downloads neither feed itself, and a Radar without Radar Cloud has neither. Radar asks Radar Cloud only when the page, an export or MCP reads the feeds and its last check is more than 5 minutes old; a Radar nobody reads them on asks nothing. The read answers at once with the copy Radar holds, and the check runs behind it, downloading a copy only when Radar Cloud's has changed. Until a copy arrives the feeds read as loading. After 30 seconds without one they read as unavailable, with the reason: Radar hasn't connected to Radar Cloud, Radar Cloud hasn't answered, or Radar Cloud is still loading its copy. The next read asks again and the feeds turn ready when a copy arrives. KEV is matched against the CVE IDs in Trivy's findings, so a KEV CVE Trivy doesn't report is missing and every KEV count is a minimum. A row's KEV count follows the page's filters, as its findings and the sort do. REST: `kev=1` keeps CVEs in the catalog. Without a ready catalog it is refused with 503: `kev_loading` while the copy is on its way, `kev_unavailable` with the reason otherwise. The CSV is refused the same way, never written without the filter. CSV: the CVE and findings views add `kev` (`yes`, `no`, or `unavailable` without the catalog), `kev_date_added`, `kev_due_date`, `kev_ransomware`, `kev_catalog_version`, `epss`, `epss_percentile` and `epss_score_date`. The image, fix and workload views add `kev_cves` and `kev_catalog_version`. Every row checked against a feed names its catalog version or score date, so a `no` is known to hold for that catalog version. A Radar without Radar Cloud writes none of these columns.

On the page, the **Known exploited** chip appears once an image has been scanned, so its count of 0 means none were found. A link with the Known exploited filter that this Radar can't apply (its catalog isn't available, or the Radar has none) lists every row and says the filter can't be applied, and why. The CSV downloads are off until the filter is removed, since the file would list every row. KEV never makes the page refresh more often than usual: a first answer whose feeds are still loading is read once more 45 seconds later, when Radar reports them as ready or unavailable.

Without Trivy Operator the page says what it would show and links to the install guide; the Java4Shell check above it still works. An image whose OS release Trivy reports as end of life (`os.eosl`) reads "end of life" next to its OS, in gray with a calendar mark. The **OS end of life** filter in **More filters** keeps only those images; images not scanned yet stay listed because their OS is unknown. More columns are off by default. Turn them on from the page's ⋮ menu, below the downloads, and the choice is kept in your browser. A column is offered only when the answer has data for it, so a Radar or Trivy that doesn't report a field shows no empty column. By image offers **OS**, **Scanner** (the Trivy version that wrote the newest report) and **Package URL** (each finding's purl, in an expanded image). By CVE offers **Published** and **Age**, from Trivy's vulnerability database: Age is the days since the CVE was published, not how long it has been in the cluster. Every CSV carries more fields from Trivy's reports than the table shows. The image view adds `os_end_of_life` (`yes`, `no` only when the report states `eosl: false`, and empty otherwise: Trivy writes nothing both for "no" and for an OS it has no end-of-life data for), `scanner` and `scanner_version`. The CVE view adds `published`, `last_modified` and `days_since_published` (empty when Trivy has no date); `days_since_published` counts to when the file was made. The findings view adds all of these, plus `package_url` and `os`. REST: `eol=1` is that filter, and `summary.imagesOsEndOfLife` counts those images.

**Owner** (By workload, off by default: turn it on with **Show Owner** in the page's ⋮ menu) says who deploys each workload, from what Radar already reads: its Sveltos ClusterProfile or Profile from delivery annotations, its Helm release and chart (the workload's `helm.sh/chart` label, which for a subchart's workload names the subchart), or its Argo CD Application or Flux Kustomization or HelmRelease with the repository and path that object deploys from, or its Flux Operator ResourceSet, and a team label. The manager is the one Related Resources' ownership answer leads with, read as the viewer: a manager or Flux source the viewer can't read adds no repository. Repository addresses lose any credentials, a query and a fragment, and any user name but `git`; an address without a scheme that holds `?` or `#` is left out, since a credential can't be told apart there. A multi-source Argo CD Application names no single chart: each Helm source keeps its own in the tooltip. When two or more Argo CD or Flux objects list a workload, or the controller that runs it, the one the ownership answer leads with is shown and marked as shared. Radar names the app and the repository, not the file to change, since an image tag can come from CI, an image override or a values file. A workload Radar finds nothing for shows nothing; `Unknown` means the evidence disagrees or couldn't all be read. `Not checked` means your access stopped the lookup: you can't read the workload itself or the app its labels name, or you can't read Argo CD Applications, Flux Kustomizations, Flux HelmReleases or Flux Operator ResourceSets in every namespace, so an app there could list it without Radar being allowed to say. When none of the listed workloads has an owner, the menu item reads "none found" only if Radar could look everywhere with your access, and the column is then left out; otherwise it reads "not checked with your access", its tooltip naming the reads your access doesn't cover (including namespaces, for the team label), and the column stays available. Radar says this from your access alone, never from whether such an app exists. When your access doesn't cover namespaces, a workload with no team label of its own reads "team not checked" rather than a blank, and its CSV `team` cell stays empty. A native Helm release is read from the workload's own `meta.helm.sh` annotations, so it needs no access to Helm's release Secrets. The team is the value of the `team` label, read on the workload, else on its namespace; the key is not configurable. Hovering a workload in the other views shows the same owner. The workload and findings CSVs add `owner_kind` (`helm_release`, `argocd_application`, `flux_kustomization`, `flux_helmrelease`, `flux_resourceset`, `sveltos_clusterprofile`, `sveltos_profile`, or `unknown`, which covers not checked too), `owner` (namespace/name or a ClusterProfile name), `source_repo`, `source_path` (one entry per repository, in the same order, empty where a source has no path), `chart` and `team`, whatever the table shows. REST and MCP answers carry `owners` and `ownership`: an owner with `managerUnknown` and `managerUnchecked` was not checked with the caller's access, and `ownership.unchecked` lists the kinds that access doesn't reach (`partial` when it reaches some namespaces). Owners are read on every request, whatever the columns shown, since every view's workload hover shows them; it is a walk over Radar's caches with the caller's memoized permission checks, not an API call per workload.

The filters sit on one line with the view switcher. **Severity** opens a checklist of Critical, High, Medium, Low and Unrated with their finding counts, and reads **Severity** with none selected, the severity's name with one, such as **Critical**, and **Severity: 2** with more (`severity=`). **Known exploited**, **Exposed** and **Serious risk** are chips of their own. **More filters** holds **Fix available** (not in By fix, which lists only fixable findings), **OS end of life** (when Radar reports end-of-life data and an image in scope has it) and **Risk factors** (when Radar reports Pod risk), and counts the ones that are on, such as **More filters · 2**. The risk factors count as one, and not when they are the Serious risk chip's three. Severity and has-a-fix filters apply to every view. A finding Trivy left unrated (common for Go modules) is rated from its CVSS score. A CVE counts once per package version in an image, so totals can be lower than the summaries in Trivy Operator's own reports.

**By fix** groups an image's fixable findings by package and installed version into one upgrade, and says every CVE it clears. The target is the lowest listed release that fixes every one of those CVEs, read with the package's own versioning (Debian, Alpine, RPM, PEP 440, RubyGems, Maven, or semver for npm, Go, Cargo, NuGet and the like), and images needing the same upgrade of the same package share a row. A scanner lists one fix per maintained branch, so for `6.11.4` with `8.0.1, 7.5.5, 6.11.6` the target is `6.11.6`; a release above one CVE's fix that sits on a branch lacking another's (with `7.5.5, 6.11.6` listed, `7.5.4`) moves up to that branch's fix. The ecosystem comes from the finding's package type when Trivy Operator is configured to write it (`trivy.additionalVulnerabilityReportFields`), else from its package URL, which it writes by default. Where Radar can't order the versions (no ecosystem, one it doesn't know, or a version that doesn't parse) the row shows the scanner's listed releases and picks none.

**Which reports count.** A report counts when the object it scanned (a Deployment's ReplicaSet, a CronJob, a StatefulSet, a DaemonSet, a Job, or a Pod whose controller Trivy doesn't scan through) still runs that container and image: Pods that aren't finished, and CronJobs that aren't suspended. Reports about older revisions or removed workloads are left out and counted, unless the build they scanned still runs.

- Images are matched by the digest Kubernetes reports for each running container (by the reference its spec names until it starts), so a tag pushed again, such as `:latest`, doesn't carry the older build's scan, and every workload running a scanned build shares its findings. A started container whose image has no registry digest, such as a locally loaded one, reads as not scanned.
- Of several reports about one image, every finding any of them lists counts once for every workload running it, so an ignore policy scoped to one workload doesn't clear another's CVEs. A CVE the vulnerability database later withdrew stays until the older report is rescanned.
- One multi-platform image digest is credited with the platform Trivy scanned.
- An image without findings reads as having no reported CVEs: Trivy Operator's own filters (`trivy.ignoreUnfixed`, `trivy.severity`, ignore policies) decide what a report lists.

**Unknown is never clean.** A running image with no report is listed as not scanned yet, never as clean. While any running image is unscanned or some reports aren't readable, the totals read as lower bounds (`≥`); with nothing scanned they read as unknown. Reports are read only where the caller may list them, as everywhere else, and withheld namespaces are named.

### What Radar Shows

**VulnerabilityReport Detail View:** Severity breakdown (Critical/High/Medium/Low), affected images, and CVE counts.

**ConfigAuditReport Detail View:** Pass/fail checks with severity levels.

**SbomReport and ClusterSbomReport:** Radar's cache keeps each report without its components' `properties` and `bom-ref` and without the dependency graph, which together are about three quarters of a report. Lists, columns, search and AI summaries use only the component name, version, type, purl and licenses and the summary counts. Opening a report reads it from the API server, so its detail view, YAML and MCP `get_resource` show the whole object.

**VulnerabilityReport and ClusterVulnerabilityReport:** Radar's cache keeps each vulnerability's `vulnerabilityID`, `severity`, `resource`, `installedVersion`, `fixedVersion`, `title`, `primaryLink`, `packageType`, `packagePURL`, `publishedDate`, `lastModifiedDate`, `score`, and `cvsssource`, stripping descriptions, links, CVSS maps, and target metadata that lists, search, and the vulnerability engine never read. Opening a single report fetches the full object from the API server.

**PolicyReport, ClusterPolicyReport, Report, and ClusterReport:** Radar's cache strips `results[].properties`, `results[].timestamp`, and `results[].scored`, which are unused by the policy index, handlers, and table columns. Opening a single report fetches the full object from the API server.

**Resource Browser:** Smart columns show severity counts and scan status at a glance.

**Search (UI, REST `/api/search`, MCP `search`):** reports are searchable by CVE ID, SBOM component name and version, failed check ID and the scanned image, so `CVE-2026-109618` or `image:php kind:VulnerabilityReport` finds every report that lists it. Severity words and titles are not indexed, and a secret finding's matched text is never indexed, never exposed to the CEL `filter`, and redacted from what AI agents receive (MCP `get_resource`, `search` with `include=raw`). The `filter` binds `report` to the findings (vulnerabilities, components, checks, secrets without their match) for single-finding predicates such as `report.vulnerabilities.exists(v, v.vulnerabilityID == "CVE-2026-109618" && v.resource.contains("php"))`. The global search UI identifies the matching report; it does not display package versions or workload attribution in the result row. REST and MCP search summaries include the matched finding, package and installed/fixed versions when available, and the workload behind the scanned object; ReplicaSet summaries also include replica count. With Trivy Operator's default `operator.vulnerabilityScannerScanOnlyCurrentRevisions: true`, an old ReplicaSet's reports are deleted after a rollout. With it set to `false` they stay, and a replica count of 0 usually marks one, though a Deployment scaled to zero also reads 0. A report is evidence about the scanned image at scan time: a CVE published after the last scan is absent until Trivy rescans with an updated database, and runtimes built from source (such as the official `php` images) are not detected by Trivy at all. With auth enabled, search returns a report only where the user may `list` that report kind, not wherever they may list Pods. When a search could not cover every report, the results say why: access to some namespaces' reports couldn't be confirmed in this search, because its limit on access checks was reached or a check failed (searching again checks more), or the search ran out of time before reading every report's findings (narrow with `ns:`).

**Resources table:** on a report kind's table, the search box also matches findings: CVE ID with package and versions, SBOM component, failed check ID, secret rule ID and target, and the scanned image. A row that matched only through its findings is tagged *in findings*, with the finding on hover. Regex mode matches names and namespaces only, and a very large list stops after 200,000 findings and says some weren't searched.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| VulnerabilityReport | `aquasecurity.github.io/v1alpha1` | — | Yes | — |
| ConfigAuditReport | `aquasecurity.github.io/v1alpha1` | — | Yes | — |
| ExposedSecretReport | `aquasecurity.github.io/v1alpha1` | — | Yes | — |
| ClusterComplianceReport | `aquasecurity.github.io/v1alpha1` | — | Yes | — |
| SbomReport | `aquasecurity.github.io/v1alpha1` | — | Yes | — |
| RbacAssessmentReport | `aquasecurity.github.io/v1alpha1` | — | Yes | — |
| ClusterRbacAssessmentReport | `aquasecurity.github.io/v1alpha1` | — | Yes | — |
| InfraAssessmentReport | `aquasecurity.github.io/v1alpha1` | — | Yes | — |
| ClusterInfraAssessmentReport | `aquasecurity.github.io/v1alpha1` | — | Yes | — |
| ClusterSbomReport | `aquasecurity.github.io/v1alpha1` | — | Yes | — |

---

## Bitnami Sealed Secrets

[Sealed Secrets](https://sealed-secrets.netlify.app/) encrypts Kubernetes Secrets so they can be safely stored in Git. The controller decrypts them in-cluster at deploy time.

### What Radar Shows

**Topology:** SealedSecret → Secret → workload when Secret metadata is visible, or SealedSecret → workload when Secret reads are restricted. Only SealedSecrets that configure a visible workload are included.

**SealedSecret Detail View:** Encrypted data keys, template metadata, and the target Secret's scope and namespace.

**Controller and sealing keys** (a section of the SealedSecret drawer): the controller that serves the SealedSecret's namespace and whether it is ready, how many SealedSecrets are synced and not synced (marked as limited to the namespaces you can list when that is not cluster-wide), and that controller's sealing keys with their certificate dates, marking the one that seals new secrets. When the controller reports `Synced=False` for a reason other than an existing Secret it does not manage, it suggests re-sealing as one possible fix: the SealedSecret may have been sealed with a different scope, name or namespace, for another cluster or controller, or with a key the controller no longer holds. When an issue shown above already gives the repair, it shows only the command that prints the controller's certificate. Radar shows dates only and never calls a key expired or compromised.

**When a key can't be decrypted.** The controller reports `Synced=False` with `no key could decrypt secret (<keys>)`, which reads like a lost sealing key but can just mean a value sealed with the wrong scope. Radar's issue names the failing keys and, unless the controller reported another error too, how many of the SealedSecret's keys they are. It gives the likely causes for its scope, and suggests the repair. The Issues page, the drawer and the MCP tools show that one explanation, with the controller's own message kept as `raw_message`; a workload whose Secret was never created points to that SealedSecret's issue. One bad key holds back the whole Secret: the controller updates none of its keys, and a Secret it created earlier keeps its old values. Correcting only the SealedSecret's scope annotation doesn't make a current controller try again; it reacts to a changed `spec` or a restart. After a restart the message can still name the keys that failed before; `kubeseal --validate` checks the current ones. When the message names no keys (the deprecated `spec.data`) or Radar doesn't recognize it, the issue shows the controller's message alone.

**Which controller.** Candidates are Deployments labelled `app.kubernetes.io/name=sealed-secrets` or named `sealed-secrets-controller`. Radar reads each candidate's flags from its Deployment (arguments, or the `SEALED_SECRETS_*` environment variables the controller also accepts) to know which namespaces it serves, as the controller decides: with `--additional-namespaces` its own namespace plus that list, with `--all-namespaces=false` only its own, otherwise every namespace. A controller that names the SealedSecret's namespace (an upstream multi-tenant setup) beats one that serves every namespace. Among controllers serving every namespace, kubeseal's default `kube-system/sealed-secrets-controller` wins, then the only one in `kube-system`, so a look-alike Deployment elsewhere can't blank the section. When no controller serves the namespace the section says so; when several serve it equally, or one's scope can't be read (a flag set from a ConfigMap or Secret, `envFrom`, or a `--label-selector`, which Radar can't check here), the section says Radar can't tell which one unseals it and reads no keys. The only controller on the cluster is used even when its scope can't be read. "Ambiguous" is the same answer for every caller and never names the candidates: like "denied" versus "not found", it only reveals that look-alike controllers exist.

**Which key seals new secrets.** The controller loads the Secrets labelled `sealedsecrets.bitnami.com/sealed-secrets-key: active` plus the Secret named by its `--key-prefix` (default `sealed-secrets-key`) whatever that one's label; other label values read "Not used". It seals with the newest loaded key by its `--key-order-priority`: certificate start date by default, or Secret creation time (common after restoring keys from a backup), ties going to the earliest created. Radar follows the same setting; when it can't be read, no key is marked and the section says why.

**Re-seal command.** The section shows a `kubeseal --fetch-cert` command only where Radar knows it reaches the controller serving the namespace: `kubeseal --controller-namespace <namespace> --controller-name <Deployment name> --fetch-cert` when the caller can see that controller, or a bare `kubeseal --fetch-cert` when the caller can't see it but it sits at kubeseal's default location (`kube-system/sealed-secrets-controller`). The answer's `atKubesealDefault` says so even to a caller denied the controller: upstream installs let every authenticated user `get` that Service by name, so kubeseal already reveals it. Otherwise (ambiguous, not served, not found, loading or failed) it gives the advice in words, since a guessed command could fetch another controller's certificate and a re-seal with it fails without saying why. `kubeseal --controller-name` names a Service; the standard installs (upstream manifest, upstream and Bitnami charts) name it like the Deployment. Where a hand-written install names them differently, kubeseal reports the missing Service.

The section reads `GET /api/sealedsecrets/controller?sealedSecretNamespace=<SealedSecret namespace>` (without it, kubeseal's defaults pick the controller). Each part has its own gate, and a denied part is a state in a 200, never a 403 for the whole answer: the controller needs `get deployments` in its namespace, the keys need `list secrets` there, and the totals cover the SealedSecrets the caller can list. Keys come from Radar's Secret cache and only the public `tls.crt` is read: key names and certificate dates are returned, never `tls.key`, the certificate, labels or annotations. When Radar does not collect Secrets in that namespace, is still loading them (the section refreshes until they arrive) or failed to load them, the section says so instead of showing none; likewise for the controller while Deployments are loading or failed to load, or when Radar watches Deployments in some namespaces only and the controller is not among them. Only the key's first certificate counts. A key whose certificate does not parse is listed without dates and never marked as the one sealing new secrets. On a Radar without the endpoint (Radar Hub against an older cluster) the section is absent, including when that Radar answers before its capabilities have loaded.

**Sealing certificate.** `GET /api/sealedsecrets/cert?sealedSecretNamespace=<namespace>` returns `{certPem, certFingerprint, controller: {namespace, name}}`. Send the namespace of the Secret that will be sealed. Radar requires one controller whose scope covers that namespace, with a complete Deployment cache. Omit the query to use the controller view’s default selection. It prefers the standard kube-system controller, then a unique kube-system candidate, then a single cluster-wide candidate. The reply contains one current PEM certificate with an RSA public key. Its fingerprint is lowercase hex SHA-256 of the certificate’s DER. Responses containing the certificate use `Cache-Control: no-store`.

If the controller runs in Radar’s protected namespace, Radar refuses the certificate request in both credential modes.

Radar reads only `/v1/cert.pem` on the Service named like the controller Deployment. It uses the `http` port or the only TCP port. The Service must select pods. In-cluster Radar connects directly. Other modes use the API server’s services proxy. With auth on, the caller needs `get services/proxy` on the same `http:<service>:<port-name>` resource that kubeseal uses. A human caller in user-token mode must supply their Kubernetes token. Fetches time out after five seconds, carry a 64 KiB limit and follow no redirects.

The `sealedSecretsCert` capability signals endpoint support. A 404 from a supported Radar version distinguishes `notInstalled`, `notFound` and `serviceNotFound`. Overlapping or unknown controller scope yields 409 `ambiguous` or `unknown`. Invalid namespaces yield 400. A refused permission yields 403. In user-token mode a missing person’s token yields 403 with `reason: user_token_required`. A switched connection yields 409 `connection_changed`. A namespace outside collection yields 409 `radar_namespace_not_collected`. Pending, timed-out or disabled collection is reported with its standard Radar read error code. A bad upstream response yields 502 `upstream`.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| SealedSecret | `bitnami.com/v1alpha1` | Yes | Yes | — |

---

## GitOps

See the main [README](../README.md#gitops) for the user-facing overview. This section covers integration coverage and capabilities.

### FluxCD

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| GitRepository | `source.toolkit.fluxcd.io/v1` | Yes | Yes | — |
| OCIRepository | `source.toolkit.fluxcd.io/v1beta2` | Yes | Yes | — |
| HelmRepository | `source.toolkit.fluxcd.io/v1` | Yes | Yes | — |
| Bucket / HelmChart | `source.toolkit.fluxcd.io` | When referenced | Generic | — |
| ExternalArtifact | `source.toolkit.fluxcd.io/v1` | When referenced | Yes | — |
| ArtifactGenerator | `source.extensions.fluxcd.io/v1beta1` (source-watcher) | When referenced | Yes | — |
| Kustomization | `kustomize.toolkit.fluxcd.io/v1` | Yes | Yes | Yes |
| HelmRelease | `helm.toolkit.fluxcd.io/v2` | Yes | Yes | Yes |
| Alert | `notification.toolkit.fluxcd.io/v1` (v1beta3, v1beta2 still read) | — | Yes | — |

**Workflow operations**: Reconcile, Reconcile-with-source (Kustomization/HelmRelease), Suspend/Resume.

**Source relationships**: Topology, Related Resources and REST/MCP context link
observed Flux sources in both directions within Radar's namespace scope.
Kustomizations use `spec.sourceRef`; HelmReleases use `spec.chart.spec.sourceRef`
or `spec.chartRef`. Inline releases also link the generated HelmChart named by
`status.helmChart`; an observed HelmChart links its source in its own namespace.
An ExternalArtifact links the ArtifactGenerator named by its `spec.sourceRef`, and a
generator links the GitRepository / OCIRepository / Bucket / HelmChart /
ExternalArtifact in its `spec.sources` (with their aliases). Its artifact count
reads the ExternalArtifacts in `status.inventory`, not the Namespaces
source-watcher 2.3 also records there, and shows `-` when Radar can't read an
inventory. These upstream hops follow only objects already reached
from a root, at most eight levels, so a release that consumes one of a
generator's artifacts never pulls in the generator's other artifacts. A
generator paused with `source.extensions.fluxcd.io/reconcile: disabled` is
Suspended, not failing, in every surface (tree, topology, table, drawer, Issues).
`spec.dependsOn` links a Kustomization or HelmRelease to the objects of the same
kind it waits for (an entry without a namespace means its own namespace).
These are dependencies, not owners: topology draws each source upstream, with
the edge pointing into the object that reads it. A link does not prove that Flux
permits the reference or has produced an artifact.

**Diagnosis**: Conditions extracted to issues (Ready=False, Stalled=True, Reconciling=True). The Activity tab lists `status.history` and the root's recent notable events; the timeline names a HelmRelease's chart and release change. Per-resource diff not yet available for Flux (HelmRelease-installed resources don't carry `last-applied-configuration`; tracked in [#601](https://github.com/skyhook-io/radar/issues/601)).

### Flux Operator

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| FluxInstance | `fluxcd.controlplane.io/v1` | — | Yes | — |
| FluxReport | `fluxcd.controlplane.io/v1` | — | Yes | — |
| ResourceSet | `fluxcd.controlplane.io/v1` | — | Yes | — |
| ResourceSetInputProvider | `fluxcd.controlplane.io/v1` | — | Yes | — |

When the cluster serves FluxReport and the caller can read one, the GitOps page
shows a collapsed **Flux** card above the table: the distribution version, the
operator version, controller readiness and per-kind reconciler counts (total,
failing, suspended), all read from the report. The counts are the operator's
own, so the card attributes them to it. No readable report means
no card; Radar never shows zeros for a report it could not read. The status of
all four kinds reads `Suspended` when the object carries
`fluxcd.controlplane.io/reconcile: disabled` (they have no `spec.suspend`).
What a ResourceSet applied names it as its manager, from the ResourceSet's
`status.inventory` and the `resourceset.fluxcd.controlplane.io` labels on each
object ([how](ownership.md#what-manages-an-object)): the drawer's **Managed by**
opens the ResourceSet, edits warn that it may overwrite them, and deleting a
ResourceSet lists what Flux Operator prunes with it. Neither applies to a
FluxInstance yet, and Radar doesn't read the ResourceSet's own reconcile policy
for the edit warning. A ResourceSet that hasn't recorded an inventory yet can't be
checked, so until it does an object nothing else names reads as manager unknown,
as with a Kustomization.
In a ResourceSetInputProvider URL, user info, every query value and the fragment
are redacted in its column and drawer; the YAML view shows the object as stored, and MCP hides the secrets it recognizes.

### ArgoCD

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| Application | `argoproj.io/v1alpha1` | Yes | Yes | Yes |
| ApplicationSet | `argoproj.io/v1alpha1` | — | Generic | — |
| AppProject | `argoproj.io/v1alpha1` | — | Generic | — |

**Workflow operations**: Sync (with options dialog: prune, dry-run, apply-only, force, replace, server-side apply, sync-options), Refresh, Hard refresh, Terminate, Suspend/Resume auto-sync, Rollback to historical revision, Selective sync of marked resources.

**Diagnosis**:
- **Per-resource field diff** computed from each resource's `kubectl.kubernetes.io/last-applied-configuration` annotation vs live spec — works for any Argo client-side-applied resource without calling the Argo API
- **Recent events** surfaced inline per managed resource (5 most recent, namespace-RBAC-filtered)
- **Stuck-drift-loop detector** — flags `sync=OutOfSync ∧ opPhase=Succeeded ∧ applied sources/revisions match the desired comparison ∧ auto-sync on ∧ reconciledAt<30min` with the likely cause (mutating webhook, sibling controller, schema migration)
- **Manual-drift detector** — calls out OutOfSync apps with auto-sync disabled
- **Argo Application conditions** extracted to issues (ComparisonError, OrphanedResourceWarning, etc.) with type-aware severity and per-condition action text
- **Operation-failure parser** recognizes 11 patterns: annotation-too-large, label-too-long, hook failure, admission webhook denial, RBAC, conflict, immutable field, schema migration, connectivity, etc.

**Limitations**:
- SSA-applied resources (`ServerSideApply=true` sync-option) lack the `last-applied-configuration` annotation, so the local diff described above is unavailable for those rows. Configuring the [Argo CD API integration](gitops.md#argo-cd-api-integration-deep-diff) covers them: Radar then asks argocd-server for the Git-rendered desired state and diffs against that, which is canonical rather than annotation-derived. An annotation-free local fallback via `metadata.managedFields` is still tracked in [#601](https://github.com/skyhook-io/radar/issues/601).
- Single-cluster only: Application↔resource edges only render when Radar is connected to the cluster where the managed resources live (not necessarily the cluster running the Argo controller).

---

## Sveltos

[Sveltos](https://projectsveltos.github.io/sveltos/) deploys add-ons and applications from one
management cluster to many others. Connect Radar to the management cluster to see which clusters each
profile targets, what Sveltos delivered to them and why a delivery failed.

Start in **GitOps**. [Sveltos profiles](gitops.md#sveltos-profiles) appear beside Argo CD and Flux, and
[**Clusters**](gitops.md#managed-clusters) lists the clusters Sveltos manages. Failed deliveries also
appear in Issues. When you connect Radar to a managed cluster, it names the profile behind resources
delivered from manifests or Kustomize.

<p align="center">
  <img src="screenshots/integrations/sveltos-profiles-list.png" alt="Sveltos profiles in the GitOps view" width="800">
  <br><em>Sveltos profiles in GitOps — how many clusters failed, and why</em>
</p>

<p align="center">
  <img src="screenshots/integrations/sveltos-profile-detail.png" alt="Sveltos ClusterProfile detail page" width="800">
  <br><em>A profile's page — what it deploys and the result on each matching cluster</em>
</p>

The Helm chart enables read-only access to ClusterProfiles, Profiles, ClusterSummaries,
SveltosClusters, Sets, ClusterSets, both kinds of Classifier and their reports by default (`rbac.crdGroups.sveltos`). Browse them
in Resources. Profiles and summaries can include inline Helm values. Classifiers can contain
scripts and reports can contain controller errors.

- **ClusterProfile and Profile** show the sources, sync mode, reconciliation state
  and last recorded matches. **Deployment sources** lists Helm releases, policies
  and Kustomize inputs, including values sources and management-cluster deployments.
  Template inputs, patches and checks appear separately. Hover over an underlined
  **Set per cluster** to see the template. Links use the Profile namespace or, for a ClusterProfile,
  the explicit source namespace. A missing match list is not a count. A profile
  paused before its first evaluation has no recorded targets.
  Choose **Pause…** or **Resume…** in the GitOps row menu, drawer or full page.
  Pausing leaves deployed resources in place. Before Sveltos 1.19, clusters that
  already have the profile can still apply changes from referenced ConfigMaps,
  Secrets and Flux sources, retry failures and correct drift if drift detection
  is enabled. On those versions, resume a paused profile to let deletion proceed.
  Resuming can roll out pending changes immediately and remove resources from
  clusters that no longer match. OneTime can retry all configured features if any
  are unfinished. DryRun previews changes without deploying them. Before 1.19,
  previews for existing clusters can still refresh during a pause, and a change
  to the sync mode reaches those clusters only after you resume.
  **On resume** compares the profile with the copy each readable ClusterSummary
  received. It names sections that differ, including edits made before the pause.
  A namespaced Profile pins its management references to its namespace. OneTime
  skips later edits for existing matches. Radar checks current matches against
  the last recorded list and excludes clusters it can see are paused.
  Sveltos 1.19 and later also record pending changes to sources and Helm releases
  while paused. Radar counts clusters with the same change together. New changes
  can take several seconds to appear or go unreported. DryRun records no
  pending deployments.
  The review uses the same access as delivery results. Radar reports gaps and
  lists up to 50 distinct changes, with removals first. Counts and edits exclude
  departing clusters.
  On clusters that still match, dropping a Helm release, policy or Kustomization
  can uninstall the release or remove resources even with LeavePolicies. Radar
  names the release or source and the clusters affected. Setting a chart to
  Uninstall removes the release even if this profile never installed it. Local
  sources deploy on the management cluster. Radar says so when an edited template
  or remote URL can't be compared. Another profile can take over a release.
  OneTime cleanup follows each departing summary’s saved policy. A missing
  required source can block deployment. Open a ClusterSummary for individual changes.
  The dialog reads the profile again after the action preview. Sources and matches
  can still change before confirmation.

- **ClusterSummary** shows what one cluster received. Follow the profile and
  cluster references, inspect failures by feature, see who manages a conflicting
  Helm release and read dependency messages. Pending changes appear only while
  reconciliation is paused. A dry run
  previews changes. Real errors during a preview still appear as failures.
  A pause appears alongside recorded failures. The list and details mark each
  configured feature missing from status as **Not reported**.
  With `ContinuousWithDriftDetection`, each feature shows the last time Sveltos
  saw each object change on the cluster. Sveltos keeps this history after
  redeployment. Excluded fields can keep their changed values. Paused and
  in-progress results name the last changed object while a redeploy is pending.
  Resuming can overwrite changes on the cluster.
- **SveltosCluster** shows readiness, connection failures, Kubernetes version,
  push or pull mode, pause state and the kubeconfig Secret reference.
- **Cluster API Cluster** shows the same profile results and installation records below its Cluster API details when Sveltos is installed. The status badge describes the Cluster API object.
- **Classifier and ManagementClusterClassifier** show the labels to set, version checks,
  resource filters and scripts, followed by the clusters with problems first. Radar never
  runs a script. A Classifier evaluates managed clusters. A ManagementClusterClassifier
  runs on the management cluster and records only the clusters its script returned.
  Its own status carries script and permission failures.
- **Labels from Sveltos** groups the current value, managing classifier and competing
  requests by key on both kinds of cluster. Radar flags a missing or changed value
  against the manager’s request. A conflict links to the reported holder only when
  Radar can read that classifier.
- **Set and ClusterSet** show the recorded selection first, then other matches,
  explicitly listed clusters and clusters whose labels match now. Profiles that use
  the set follow. A missing or zero replica limit selects nothing. Sveltos keeps
  eligible selections before filling free slots and skips disconnected SveltosClusters.
  A missing explicitly listed SveltosCluster stops selection updates, even if it was
  selected before deletion. Remove the reference or register the cluster. A cluster
  matched only by selector drops out after deletion. Sveltos skips the connection
  lookup for Cluster API references.

Radar joins ClassifierReports and ManagementClusterClassifierReports in each
target namespace and skips the agent’s local copy. A failed evaluation can leave
an earlier match in place. “No match reported” can also mean a script failed silently.
The list shows requested labels and counts distinct matching clusters. A failed evaluation
or deployment, a contested key or a missing or changed managed label counts once
per affected cluster. “Failed” beside the count means the management classifier
itself failed. Counts can still reflect its last successful run. A pending evaluation
alone needs no action.

Names recorded in a readable set or report remain visible. Radar counts every
recorded selection against the limit, even when a cluster appears twice. It needs
cluster access to check the current labels and a complete read for that kind
in that namespace to confirm absence.
Only readable profiles and classifiers contribute their own details. Counts marked
“in view” cover readable evidence. Radar names the resources it couldn’t check.

Resource details include `sveltos.classification.labels` on a cluster,
`sveltos.classification.clusters` on a classifier and `sveltos.selection` on a set.
Classifier list responses include `sveltosClassifications` keyed by object UID.
Radar shows up to 200 clusters, 200 profiles or 200 label keys. Omitted counts
distinguish these limits from incomplete reads.

With normal signed-in impersonation, your Kubernetes identity needs `get` and
`patch` on `profiles.config.projectsveltos.io` in its namespace or on
`clusterprofiles.config.projectsveltos.io` cluster-wide. In Radar Cloud, Owners with the built-in
`admin` or `cluster-admin` role get both by default through the
[managed Sveltos grant](../deploy/helm/radar/README.md#cloud-owner-permissions).
With `rbac.namespaces` set, it covers only Profiles in those namespaces.
With constrained impersonation, the ceiling also needs `edit` in the Profile namespace or
`{resource: clusterprofiles.config.projectsveltos.io, verbs: [patch]}` under
`auth.impersonation.clusterScoped`. In shared mode without sign-in, the chart's ServiceAccount
needs patch access through `rbac.additionalRules`.

A profile's **Matching clusters** and a managed cluster's **Profiles on this
cluster** show each delivery result, problems first. Radar uses readable
ClusterSummaries and the profile’s own record of failed writes. A failed write
takes precedence for a current match unless the summary is being deleted. When
another write got there first, Sveltos retries within seconds and the result
reads **Pending**. Results for former matches are listed separately.

Lists longer than ten rows have search and show up to 25 rows per page.
Filter deliveries by result. Counts include every row in the section.
Follow a blocking profile to its ClusterSummary on that cluster. During cleanup,
follow the delivery that still needs this profile. For a Helm conflict, Radar
checks the named manager’s release record before linking it. A former match
shows the saved cleanup rule for OneTime or when deletion starts and the
profile agrees. During deletion the ClusterSummary lists
features awaiting cleanup and the last releases recorded as managed. Another profile
can take over a release before cleanup finishes.

**Delivered earlier** marks a past success Radar can't confirm for the current
profile: the profile is paused, suspended or unreadable, the
SveltosCluster is paused, down or not ready, all features were last applied
before this registration, or the cluster may still be waiting for a profile edit.
Radar doesn't judge delivery by the readiness of Cluster API clusters.
**Dry run failed** means the preview failed; nothing was deployed.

**Clusters not matched** and **Profiles not on this cluster** explain what is in the
way, closest first: labels, readiness, a set's limit or a bad selector. Matches
come from Sveltos, so a paused profile can keep an old one; Radar says when the
rules disagree with it. “No matches recorded” can also mean Sveltos hasn't
evaluated the profile yet.

In the resource API, a cluster's page also says which Helm releases each profile
manages there: a row in `sveltos.results.rows` carries `syncMode` and
`"releases": [{"namespace":"shop","name":"catalog"}]`. They are the releases its
ClusterSummary lists as `Managing` in `status.helmReleaseSummaries`. A release
stays listed when an upgrade fails, because the profile still manages it, and in a
dry run, which leaves the earlier list alone. Radar leaves out a release that the
same summary also reports in `Conflict`, and every release once the profile stops
matching, its charts are being removed or the summary is being deleted. Profile
pages don't carry the field.

With an update limit, a cluster holds its rollout slot until delivery succeeds
or the cluster is paused. A failing cluster can therefore stop the others.
Radar shows the progress while clusters are waiting, and warns when every slot
is held by a cluster that needs attention and a waiting cluster may be ready.
**Updated** counts clusters that received the current profile, even if a
delivery failed since. The limit doesn't cover changes inside a referenced
ConfigMap, Secret or Flux source.

MCP exposes the same [delivery results and profile counts](mcp.md#sveltos-delivery).

References and release holders reflect what Sveltos recorded. Opening a link
reads the target with the viewer's own permissions. Sets use their own spec
and status directly.

On ClusterSummary, SveltosCluster and Cluster API Cluster, **Installed by Sveltos** and the profile rows show
the Helm releases and objects Sveltos recorded. Radar and signed-in viewers need `get` on
`clusterconfigurations.config.projectsveltos.io` in the cluster’s namespace. A summary for a
SveltosCluster checks the registration for pull mode only when the profile has no items.
Radar strips Helm repository URLs from ClusterConfiguration responses because they may contain credentials.
Hub requests the record automatically only when Radar advertises `sveltosInventory`.
Failed attempts can leave gaps and dry runs preserve earlier records. Radar links only
management-cluster objects and doesn’t verify current presence or enumerate objects inside releases.

ClusterConfiguration links to the labeled cluster and each recorded profile.
Search long inventories by kind, namespace or name.

### Which cluster a registration points to

On a Sveltos management cluster, `GET /api/sveltos/destinations` helps you tell
which real cluster a registration points to. It lists the SveltosClusters and
Cluster API Clusters you can see, with the API server address and CA
fingerprints recorded for each:

```json
{
  "destinations": [
    {
      "registration": {"group": "lib.projectsveltos.io", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
      "server": "https://gateway.example:9443",
      "pathHash": "sha256:852d…",
      "caFingerprints": ["sha256:424b…"]
    },
    {
      "registration": {"group": "lib.projectsveltos.io", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b"},
      "unresolvedReason": "pull_mode"
    }
  ],
  "coverage": {
    "SveltosCluster": {"status": "complete", "scope": {"type": "all_namespaces"}, "read": {"type": "all_namespaces"}, "gaps": []},
    "Cluster": {"status": "complete", "scope": {"type": "all_namespaces"}, "read": {"type": "all_namespaces"}, "gaps": []}
  }
}
```

**Rows.** Join `registration` to a profile result's `target` or an owner's
`cluster` by group, kind, namespace and name. Check both `coverage` keys. Each
follows the [resource list coverage](mcp.md#resource-reads-coverage-and-errors)
rules and describes the registrations, not their Secrets. A row missing because
of a gap or a narrower scope says nothing about that target. Once discovery
confirms that Cluster API isn't installed, `Cluster` has no rows and no gap of
its own. Until then it has a `kind_sync_pending` gap.

**Failures.** Check `error_code`. It's `kind_unknown` (400) when the cluster
doesn't have SveltosCluster, `kind_sync_pending` (503) while Radar can't tell
yet, and `connection_changed` (409) when Radar switches clusters during the
read. A Radar without this endpoint answers 404.

**Who sees what.** The namespace filter (`namespaces`) and namespace pin apply.
Locally Radar uses your kubeconfig. Signed-in callers, including Hub users, see
the same rows as in Radar's resource lists. Namespace visibility is enough for
both kinds. On a shared listener without sign-in, anyone who can reach Radar
sees the registrations Radar can list.

Radar reads the referenced Secrets with its own identity. A viewer needs no
Secret grant. Radar skips Secrets in its protected installation namespace.
Anyone who can create or edit a SveltosCluster can reference any Secret Radar
can read in its namespace. An ambiguous key reveals that the Secret exists and
has several keys. Selecting a key can reveal whether it holds a kubeconfig and
where it points. A CA reference can reveal certificate fingerprints. For a
kubeconfig, a missing Secret and a denied read give different results, which can
reveal named grants.

**Where the facts come from.** With `spec.workloadIdentity`, Radar uses its
`endpoint` and the `ca.crt` in its optional CA Secret. With `spec.pullMode` it
reads no Secret and answers `pull_mode`. Otherwise it uses the current context
in the registration's kubeconfig. It never connects to the managed cluster.
Credentials, user information, path text, query, fragment, certificates and
parse errors stay out of the answer.

**Comparing addresses.** Compare `server` and `pathHash` together, after passing
the other address through `urlutil.SplitServer`. It lowercases the scheme and
host, omits default ports (443 for HTTPS and 80 for HTTP), removes trailing
slashes and hashes the remaining escaped path with SHA-256. The root path has no
hash. A shared gateway can route each path to a different cluster. A different
address doesn't prove a different cluster: one cluster can have public, private
and in-cluster addresses. Treat the registration as a claim. An editor can
supply both the address and the certificates.

**Comparing certificates.** `caFingerprints` holds the SHA-256 of each distinct
certificate in the CA bundle as `sha256:<hex>`, sorted. Compare the entire set.
Several clusters can share even the full bundle. A single match in a partial
inventory proves little. For a self-registration, the internal Service address
can recur on other clusters. Rely on certificates alone only with independent
evidence that the bundle belongs to one cluster. Leave ambiguous or conflicting
matches unresolved.

Missing fingerprints give no evidence of mismatch, and no reason goes with them.
Radar omits them when it can't read the CA Secret, the kubeconfig has no inline
CA or skips verification, or the bundle has no valid certificate or more than 16
distinct ones.

**Rows without an address.** `unresolvedReason` replaces `server`. The cluster
may still be one you know. It can't be matched by address. Treat a value you
don't know like `secret_unreadable`.

| `unresolvedReason` | Meaning | Is there an address? |
|---|---|---|
| `pull_mode` | The agent connects back. There is no outbound address. | No |
| `no_kubeconfig` | The Secret or key is missing, empty or malformed. | No |
| `no_server` | The workload identity has no endpoint, or the kubeconfig's current context leads to no server. | No |
| `invalid_server` | The address isn't HTTP or HTTPS, has no usable host or uses a port outside 1–65535. | No |
| `ambiguous_key` | Several keys exist and the registration selects none. | Maybe |
| `secret_unreadable` | Policy, permissions or a read failure prevented the lookup. | Maybe |

Radar fetches each uncached Secret once per request. Live reads share a
ten-second budget. When time runs out, remaining live kubeconfig lookups report
`secret_unreadable`. A workload identity keeps its endpoint even if the CA
lookup times out.

To stop these lookups, set `rbac.secretAccess: none` in Helm or
`--secret-access=none` on the server. Radar's own identity then reads no Secrets
for any feature. A workload identity endpoint remains visible because it comes
from the registration itself.

### Dry runs

On a DryRun Profile or ClusterProfile, expand a group to see the clusters
and objects behind its counts. For one or two clusters, expand the counts
on each row. Groups share actions, sources and object identities, including
Helm chart versions where Sveltos reports them. Open a cluster’s report for its diffs. Large previews keep
counts and link to reports when the object lists exceed 256 KiB.

On push-mode clusters, Helm reports releases only. Open **View dry run** on a
ClusterSummary for its report.

Reports can be empty, partial or left over from earlier settings. Sveltos writes
each feature separately and records no profile revision. A matching ClusterSummary
can’t date a report. Pull-mode agents report objects separately from Helm releases.
A pull-mode release can report Upgrade even on first install. An explicit
uninstall can report just a release delete without any Helm objects. Local sources can
be absent. Object ages use resource.lastAppliedTime where present, excluding
deletes and releases. They date individual checks. Former matches retain their
reports even on failure. Mixed actions can include an old install preview.

If you want to discard pending changes, request deletion first. Switching to
Continuous beforehand can deploy them. In dry run Sveltos retains ClusterSummaries
for removal previews, blocking deletion while any remain. Once deletion is pending,
switching to Continuous lets Sveltos use the profile’s cleanup rule.
LeavePolicies can keep resources despite reported deletes. OneTime can keep an older rule because it skips the usual summary refresh.

The chart grants the ServiceAccount read access to ClusterReports with
`rbac.crdGroups.sveltos` enabled and `rbac.secretAccess=auto` when sign-in,
Radar Cloud, `rbac.helm` or `rbac.secrets` enables Secret reads. Signed-in viewers
also need permission to read ClusterReports in the namespace of the target
Cluster or SveltosCluster on the management cluster.
The overview hides core Secret diff values and error details. Helm values can
come from Secrets, so their diffs open only on request. AI and MCP resource
answers omit those diffs and core Secret messages. The YAML contains the original
values. Other manifests can also contain credentials.

### Resources delivered by Sveltos

On a delivered resource, **Tracked by** names the profile from the object's annotations. For a lasting
change, open the profile on the management cluster and update the manifest or configuration it uses.
When managers disagree, hover to compare the annotations with the managers' status lists.
If Radar can read a matching profile here, select the chip to inspect it.
Standalone Radar checks only the current cluster.

In Radar Hub, the chip links to the profile on its management cluster and names that
cluster, and the edit warning links there too. Hover to see how delivery stands.
**Managed by** means the profile keeps delivering here and its last delivery
succeeded. Otherwise the chip stays **Tracked by**. Pods and ReplicaSets add
**via Deployment** when their Deployment names the profile. An object from a chart
keeps its Helm link and shows the profile that manages the release beside it. If
profiles on two management clusters match, Radar links both. No link can mean the
viewer can't read the profile's delivery results, or Hub couldn't tell which cluster
this is.

| Delivery | What Radar shows |
|---|---|
| Raw manifests or Kustomize | Sveltos ClusterProfile or Profile. The Profile namespace is missing on pull-mode clusters and with Sveltos before 1.17. |
| Helm chart installed by Sveltos | The Helm release. The chart's objects carry no Sveltos attribution. |
| Controller-generated resources | The profile through the controller that carries the annotations. |

Before an edit, Radar warns that Sveltos may overwrite the change.
Drift detection can undo a manual change. Continuous can overwrite it on the next delivery that changes
the resource. OneTime leaves the change alone. The annotations don't say which mode applies.
See [ownership](ownership.md#what-manages-an-object) for the metadata and local checks.

For ClusterProfile and Profile lists, `?include=summary&targets=1` adds
`sveltos[uid].targets` to the delivery results. Each matching target with readable results includes
a cluster reference, its delivery state and any managed Helm releases (namespace and name).
Dry runs and targets being removed are excluded. If the targets take more than 1.5 MiB, the list leaves them all out.

A delivered workload can still be failing. For a profile and one of its clusters, read
[`GET /api/workloads/managed-health`](helm.md#workload-health-per-release) on that cluster and on the management
cluster, and count each matching row once:

- **Manifests and Kustomize:** match `owners.sveltos.profile` and `owners.sveltos.cluster` to the profile and target
  in its delivery results. Take `Remote` rows from the managed cluster and `Local` rows from the management cluster.
- **Rows without `cluster`:** pull-mode clusters and Sveltos before 1.17 don't record it. On the managed cluster,
  match the profile's kind and name, unless `deploymentType` is `Local`: the workload was delivered to the cluster
  that answered. A Profile only reaches clusters in its own namespace, so its name is enough.
- **Helm charts:** on the managed cluster, match `releaseNamespace` and `releaseName` in `owners.helm` to a release
  that the profile's ClusterSummary lists as `Managing` in `status.helmReleaseSummaries`. If the same summary also
  records `Conflict` for that release, another profile manages it. Sveltos updates this list only when it deploys, so it can be out of date, for example
  while the profile is in dry run. If two profiles list a release as `Managing`, credit neither.

If a row's two owners lead to different profiles or clusters, call it ambiguous instead of counting it for both. Rows
repeat what the annotations say: a copied object keeps its marks, and two management clusters with the same profile and
cluster names look alike. Deleted workloads and other kinds of objects aren't covered.

Radar watches profiles, summaries, Sets, ClusterSets, cluster registrations,
and classifiers at startup. Classifier reports follow normal CRD discovery.
A collection above the eager limit (100 objects) starts its watch on demand when
a classifier list, classifier detail or cluster detail needs it. The first read
can show incomplete results while the cache fills.
A dry-run profile or the ClusterReport list starts the report watch. AI summaries use the same status
as the resource pages for profiles, summaries and cluster registrations.

| Resource | Timeline updates |
|---|---|
| ClusterProfile, Profile | Matches, clusters starting and finishing updates, targets where setup failed, pause, resume, forced redeploys, the service account labels, spec edits (inline values hidden) |
| ClusterSummary | Changes detected on the cluster (latest objects per feature), delivery and feature states, requested chart versions per release, redeploy requests, changes waiting for resume, and profiles holding up delivery or deletion. |
| ClusterReport (on demand) | Dry run plan changed, without values. Timestamp updates alone add no row. |
| SveltosCluster | Connection state, Kubernetes version, labels and spec edits |

Radar records when deletion starts. For a rollout with an update limit, it shows
up to three names per list and counts the rest. Sveltos clears its progress lists
when it sends the last batch. Open the ClusterSummaries to check how that batch
finished. A requested version on a summary shows when the target received the
request. Check the next delivery result to see whether it succeeded. Radar skips
other copied profile settings, retry counts,
repeated errors, hashes and timers.

Timeline colors follow the registration and delivery states. A paused profile or
successful dry run is neutral. A planned conflict or suspended rollout is amber.
A failed cleanup is red. Dry run report rows and active profiles without
delivery results have no health color.
Recent changes beside Issues and in AI tools include profile edits, pause and
resume requests, forced redeploys, changes to a profile’s service account labels, and registration label edits that can change which profiles match.
To see delivery on a target, filter recent changes by ClusterSummary. The default
list shows the initiating profile edit once. A summary only records selected
delivery changes, so Radar can’t rule out a recent profile edit from its history alone.

| Issue | Severity |
|---|---|
| Sveltos marked the cluster down | Critical when `status.connectionStatus` is `Down` |
| SveltosCluster is not ready | Warning 15 minutes after registration if Sveltos reports a readiness problem or a pull-mode cluster has yet to report. Down takes priority. |
| The latest profile didn’t reach a cluster | One warning per profile for current matches in `status.failedClusters`. The Issue names up to three targets and quotes the first target’s error. |
| Sveltos delivery failed | Critical after three consecutive failures of a feature or when Sveltos marks the failure non-retriable. Warning otherwise, including summary and chart errors without a feature count. |
| Sveltos profiles are in conflict | Warning when profiles claim the same resource or Helm release |

The grace period gives you time to install `sveltos-applier` on the managed
cluster in pull mode. An empty status leaves timeline health unknown in both
modes. In push mode, Radar waits for a readiness result or error before warning.

A reader limited to one namespace sees the registrations, Profiles and summaries
they can read there. A ClusterProfile’s own history and setup errors require
cluster-wide access to that kind. Radar reads target names from the visible
object’s status. A pause or dry run suppresses Issues on that object.

Radar skips a ClusterSummary awaiting deletion and the API server’s concurrent
update retry.

Radar groups summaries by profile and reason when you can read the owner.
Each group lists up to three cluster names from visible summaries and counts the rest. A conflict
and a failed delivery on different summaries of a profile have separate rows. A summary
with both counts as failed until the failure is fixed, and its page shows both. If the owner
is hidden, you see each readable summary separately. Open a summary for the target cluster and the
controller’s latest message. Paused deliveries, dry runs, dependency waits and cleanup
alone raise no delivery issue. While Helm is blocked, starting a new rollout, in a dry run or
being removed, Radar ignores release errors and conflicts from the previous attempt. A failed readiness or liveness
check can mark a reachable cluster down. An unreachable cluster can cause delivery failures
on each profile targeting it.

Open overviews for profiles, ClusterSummaries, SveltosClusters, Sets, ClusterSets and both classifier kinds refresh every 30 seconds to pick up changes between state transitions. Retries without a diff send no change frame.

Search, MCP and AI context omit inline chart values, Kustomize values, patch bodies
and SveltosCluster data from redacted objects. They and Issues also hide template and
patch input quoted in a resource's status errors. Kubernetes Events appear as Sveltos
wrote them, and resource pages still show the full configuration to readers. Avoid
inline credentials in profiles.

With authentication enabled, ClusterReports, ClusterConfigurations, ConfigurationBundles,
HealthCheckReports and EventReports require permission on the specific kind because
they can contain Secret data or objects from other namespaces.

---

## Argo Rollouts

[Argo Rollouts](https://argoproj.github.io/rollouts/) provides progressive delivery strategies including blue-green and canary deployments.

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| Rollout | `argoproj.io/v1alpha1` | Yes | Yes | Yes |
| AnalysisRun | `argoproj.io/v1alpha1` | Yes | Yes | Yes |
| AnalysisTemplate | `argoproj.io/v1alpha1` | — | Yes | — |
| ClusterAnalysisTemplate | `argoproj.io/v1alpha1` | — | Yes | — |
| Experiment | `argoproj.io/v1alpha1` | — | Yes | — |

### What Radar Shows

**Control surface:** Set image updates one or more regular or init-container images on the Rollout's pod template or supported `workloadRef` target. Radar reads the current images before editing, rejects stale changes instead of overwriting them, and lets the Rollout controller start the resulting canary or blue-green rollout. A paused Rollout saves the template change but does not start rolling out until it is resumed. Promote, Promote full, Skip step, Retry, and Abort are also available on the Rollout detail page, each gated on a live capability probe (`patch rollouts` and `patch rollouts/status` are separate grants). Promote is also on the card of a Rollout waiting for promotion or on an inconclusive analysis, in the GitOps tree and topology, shown only when the same probe allows `promote`; that request names the pause the card showed (`{gate}`), and Radar refuses it with 409 `pause_changed` once the Rollout no longer waits there (capability `rolloutPromoteGate`). Rollback goes through revision history, with an opt-in "skip canary steps" follow-up for hotfixes.

**Rollout visibility:** Radar keeps serving readiness separate from transient rollout activity. Resource tables, drawers, full workload views, and Applications show the active step, progress, pause, or failure without marking capacity served by the stable revision as unavailable.

**Canary/blueGreen progression:** The Rollout detail page renders a connected step timeline — every canary step in declaration order, with the current step highlighted and, for an analysis step, its live AnalysisRun status shown inline alongside a clickable link to the AnalysisTemplate/ClusterAnalysisTemplate it references. A blueGreen Rollout gets an equivalent derived phase list (preview scaled up → pre/post-promotion analysis → awaiting promotion → active cutover), since blueGreen has no `steps[]` array of its own to render directly.

**ReplicaSet progression:** A ReplicaSets section lists every revision the Rollout owns (newest first), each with its Current/Stable/Rolling-out role badge, image, replica count, and — expandable per revision — its live pods with ready/phase status. Read-only; rollback stays on the existing revision-history dialog. Built entirely from the same `useWorkloadRevisions`/`useWorkloadPods` endpoints already used elsewhere for workload rollback, joined client-side by each pod's own pod-template-hash label — no new backend endpoint needed for this part.

**AnalysisRun history:** Beyond the four "currently active" analysis slots (step / background / pre-promotion / post-promotion), an AnalysisRun History section lists the Rollout's full AnalysisRun history — phase, trigger, and metrics passing/total — via a dedicated `GET /api/rollouts/{ns}/{name}/analysisruns` endpoint gated on listing AnalysisRuns directly (a separate RBAC grant from the Rollout's own `patch` capability).

**AnalysisTemplate / ClusterAnalysisTemplate / Experiment:** Full detail renderers — metric definitions (provider, interval, count, success/failure conditions) for the templates; templates, duration, and per-template replica/analysis status for Experiment. Reached both directly and via the step-timeline/Analysis-section links above.

**Why it's stuck:** `InconclusiveAnalysisRun` names nothing on its own, so Radar resolves the AnalysisRun the controller recorded and surfaces the deciding metric — its success/failure condition, latest measured value, and message. The same verdict reaches AI agents through the Rollout's `issue` field.

**Topology:** Rollout → active AnalysisRun (`uses`), labelled by trigger (step / background / pre-promotion / post-promotion). Only the runs the Rollout's status points at are graphed — historical runs would grow the graph without bound. (The full AnalysisRun history above is a detail-page list, not a topology change — the graph's "only active runs" bound is unchanged.)

**Timeline:** Step index, traffic weights, pause conditions, abort/promote-full, and stable-ReplicaSet moves are all recorded as distinct events; a Rollout sits in `Progressing` for the whole canary, so phase alone would show nothing.

---

## Argo Workflows

[Argo Workflows](https://argoproj.github.io/workflows/) is a container-native workflow engine for orchestrating parallel jobs on Kubernetes.

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| Workflow | `argoproj.io/v1alpha1` | — | Yes | — |
| WorkflowTemplate | `argoproj.io/v1alpha1` | — | Yes | — |
| CronWorkflow | `argoproj.io/v1alpha1` | — | Generic | — |

**Stop a Workflow** with `POST /api/workflows/{namespace}/{name}/stop` (capability `workflowStop`). Send a JSON object with the reviewed Workflow's `metadata.uid` as `uid` and an explicit `strategy` of `Stop` or `Terminate`. An in-place `argo retry` preserves the Workflow UID, so callers that must stop only the execution they reviewed should also send its reviewed `resourceVersion`. Missing either required field or supplying an unknown strategy returns 400. The body limit is 1 KiB.

Argo reconciles `spec.shutdown` asynchronously. Stop allows exit handlers to run. Terminate skips them and can escalate an existing Stop. Older Argo controllers (for example, v3.5) may leave shutdown pending while the Workflow is globally suspended, so watch `status.phase` for completion. Radar checks the Workflow in this order.

1. A different UID means the name now identifies another run. Radar returns 409 `workflow_replaced`.
2. A finished run returns 409 `workflow_finished`.
3. If the stored shutdown already satisfies the request, Radar returns 200 with that `shutdown` and `changed: false`. A stored Terminate satisfies either strategy.
4. If a patch is still needed and the caller supplied a stale version, Radar returns 409 `workflow_changed`.

Radar patches at the version it just read. With a caller-supplied version, a patch conflict returns 409 `workflow_changed` immediately. Otherwise Radar reads the Workflow again and repeats all four checks. If all four patch attempts conflict, it returns 409 `workflow_changed`.

After Kubernetes accepts the patch, Radar returns 200 with the stored `shutdown`, including a strategy rewritten by admission or an empty string if admission removed it. `changed` is true only if the stored strategy differs from the value Radar read for that patch. A patch rejected by Kubernetes as invalid returns 422.

Kubernetes checks the caller's `get` permission on the Workflow for the read and `patch` for a write. On a shared listener without authentication, anyone who can reach Radar can stop Workflows its Kubernetes identity can read and patch. The stock chart's Argo permissions are read-only. Same-origin and [connection binding](connection-lifecycle.md) checks apply.

In the UI, a Workflow's detail page, and the run view of a CronWorkflow, WorkflowTemplate or ClusterWorkflowTemplate for its selected child Workflow, offer **Stop…** while the run has not finished (phase other than Succeeded, Failed or Error). The dialog explains both strategies and defaults to Stop. While a Stop is in progress, the button becomes **Terminate…**, and once a Terminate is stored, it disappears. Until the run finishes, the page header (or the selected run's header in a run view) shows **Stopping** or **Terminating**, because `spec.shutdown` records the request and the phase stays Running until Argo acts. An unconfirmed dialog closes when the run finishes, is terminated, starts deleting, or restarts under the same UID (`argo retry`, recognised by a new `status.startedAt`). The button appears only when the connected Radar advertises `workflowStop` and `capabilities.workloadWrites.workflows` (a `patch argoproj.io/workflows` access check in the Workflow's namespace) is true. On an older Radar, it renders disabled with an upgrade note. The UI sends the Workflow's UID and never its `resourceVersion`, because Argo's status updates change the version continually. Pinning the version would refuse almost every Stop on a running Workflow.

**Submit a WorkflowTemplate** with `POST /api/workflowtemplates/{namespace}/{name}/submit` (capability `workflowTemplateSubmit`). The WorkflowTemplate page shows it as **Submit…** when the caller may create Workflows in the namespace (`workloadWrites.createWorkflows`). After a submit, Radar opens the new Workflow's page, as Argo's UI does. Radar creates a Workflow whose `spec.workflowTemplateRef` names the template, as `argo submit --from workflowtemplate/<name>` does, and answers 200 with its `namespace`, `name` and `uid`. Every body field is optional, and an empty body is accepted; the body limit is 256 KiB.

- `parameters`, an object of name to string value, is checked against what the template declares: its `spec.arguments.parameters`, and the inputs of its entrypoint template, which Argo fills from a Workflow's arguments by name. A parameter needs a value from the request unless the template gives it one (`value`, an input's `default`, or a `valueFrom.configMapKeyRef`; other `valueFrom` sources have nothing to read for a submitted run). As in Argo's validation, an argument with an `enum` needs a literal `value`. A value must be one of the parameter's `enum` when it has one, including the enum of the entrypoint input an argument of the same name feeds. A `null` value is refused, and so is a name the template doesn't declare: Argo would accept it and ignore it, so Radar treats it as a typo. All of these return 400 `invalid_parameters`, naming each problem. Radar sends only the values in the request, in the template's order; Argo fills in the rest from the template.
- A template without `spec.entrypoint` returns 400 `workflow_template_no_entrypoint`: a Workflow that references it can't start. Choosing an entrypoint is not supported.
- `name` names the Workflow (at most 63 characters, a DNS subdomain). `generateName` sets the prefix instead (at most 58 characters). They can't be combined, and without either Radar uses `<template>-`, with the template name cut to fit. An explicit `name` that already exists returns 409 `workflow_name_taken`.

When Submit fails without a definite answer from the server (a network error, timeout, or 5xx), the dialog locks resubmission with a warning to check the runs below and refreshes the template's run list. A definite refusal (400, 403, 404, 409) keeps the form open with the error.

The Workflow carries Argo's `workflows.argoproj.io/workflow-template` label, as Argo's CLI and UI set it, and the template's `workflows.argoproj.io/controller-instanceid` label when it has one, so a controller started with an instance ID picks the run up. Radar copies no other labels and has no instance ID of its own: where the controller runs with one, label the template with it, or the run is created and never picked up. Argo runs the Workflow's pods with the service account the template sets, or Argo's configured default, never the caller's.

The template read and the create both run as the caller: `get workflowtemplates` and `create workflows` in the namespace. A namespace outside the `--namespace-scope` pin is refused with 403 before any Kubernetes call. On a shared listener without authentication, anyone who can reach Radar can start runs of templates its Kubernetes identity can read, if that identity may create Workflows. The stock chart's Argo permissions are read-only, so this needs a grant beyond the chart. Same-origin and connection binding checks apply. ClusterWorkflowTemplates are not supported yet.

---

## Istio

[Istio](https://istio.io/) is the most widely adopted service mesh, providing traffic management, security (mTLS), and observability for microservices.

### What Radar Shows

**Topology:** Full Istio traffic path — IstioGateway → VirtualService → Service, and DestinationRule → Service configuration edges. See how traffic flows through gateway listeners, virtual service routing rules, and into backend services.

Service links accept short names in the rule's namespace or full `name.namespace.svc.<domain>` names. Radar reads a unique registry domain from standard observed Istiod Deployments' `--domain` argument, using Istio's `cluster.local` default when no override is observed. Conflicting or unresolved control-plane arguments leave FQDN links unresolved. External control planes and nonstandard launch configurations may therefore need additional domain discovery; arbitrary dotted hosts are not treated as local Services.

**Live Traffic:** the Traffic view reads Istio's standard Prometheus metrics: `istio_requests_total` (with its 5xx rate and request/response bytes) for HTTP and gRPC edges, and `istio_tcp_received_bytes_total` / `istio_tcp_sent_bytes_total` for TCP edges, as rates over the view's time range (5 minutes when it is under a minute). A rate needs two samples per series, so a range shorter than two scrape intervals shows no traffic; the map then says to choose a longer range. TCP edges appear whenever bytes move in the view's range, including on long-lived connections, and show data volume (byte rates × the window) with no request rate; on the map, an edge with no request rate is labelled with its throughput per protocol (for example `TCP · 2.4 KB/s`); against an older Radar that sends no per-protocol breakdown those labels stay empty. Radar reads the receiving side's report: the destination sidecar (`reporter="destination"`) or, in ambient mode, the destination's waypoint proxy (`reporter="waypoint"`). It never adds the receiving and calling sides' reports together. In ambient mode:
- Workloads behind a waypoint get HTTP and gRPC edges from the waypoint's metrics. ztunnel also reports the hops into and out of the waypoint. Radar recognizes waypoint Deployments by their labels, as Kiali does (`gateway.istio.io/managed=istio.io-mesh-controller`, or, without that label, a `gateway.networking.k8s.io/gateway-name` containing "waypoint"), and leaves those hops out, so the map draws client → server without the proxy in between. If Radar cannot list Deployments, it cannot recognize waypoints and the hops stay on the map.
- A request into an ambient namespace (labeled `istio.io/dataplane-mode=ambient`) that no waypoint reported, such as an ingress gateway or sidecar calling a workload with no waypoint, is read from the calling proxy's report (`reporter="source"`), as Kiali does. Those figures are used only when the receiving side counted none of that client's requests to the same workload, Service and protocol in the view's time range. When it counted some, its figures are used, so requests that skipped the waypoint are not counted. Radar finds ambient namespaces from its Namespace cache; without it, these reports are not read and the ztunnel check below is off. The query names every ambient namespace and is sent in a POST body; when the namespaces are too many to fit Radar's 16 KB query limit (several hundred, depending on name length), Radar skips these reports and the map says so.
- Traffic between ambient workloads without a waypoint has no L7 metrics. It appears as TCP edges from ztunnel. When a call's HTTP figures come from the calling proxy (no waypoint or sidecar received it) and ztunnel reports TCP between the same workloads, Data shows HTTP payload bytes and ztunnel TCP connection bytes side by side by protocol. These measurements can describe the same calls and are never added together.
- Prometheus has to scrape ztunnel and the waypoint proxies. When the view includes ambient traffic but Radar finds no ztunnel metrics (no `istio_build{component="ztunnel"}` series and no ztunnel TCP reports into an ambient namespace), the map says so, because TCP traffic into ambient workloads without a waypoint is then missing rather than idle.

The volume filter uses request rate: setting it above zero hides TCP-only edges. Edge sizing, sorting and the busiest-edge highlight also use request rate. Radar Hub connected to an older Radar retains its connection-open rate behavior until that Radar is upgraded.

**VirtualService Detail View:**
- HTTP/TCP/TLS routing rules with match conditions
- Destinations with weight distribution bars
- Fault injection and traffic mirroring detection (AlertBanner warnings)
- Retry policies, timeouts, and CORS settings
- Gateway references with clickable links

**DestinationRule Detail View:**
- Target service host with clickable link
- Traffic policy: connection pool (TCP/HTTP limits), load balancer algorithm, outlier detection (ejection settings), TLS mode
- Subset definitions with labels and per-subset traffic policy overrides

**Gateway Detail View (networking.istio.io):**
- Server configurations with port, protocol, and hosts
- TLS settings per server (mode, credential references)
- Workload selector labels

**ServiceEntry Detail View:**
- Hosts, location (MESH_EXTERNAL/MESH_INTERNAL), resolution strategy
- Ports with protocol badges
- Endpoint addresses with port mappings and labels

**PeerAuthentication Detail View:**
- mTLS mode with color-coded badges (STRICT/PERMISSIVE/DISABLE)
- Scope indicator (workload-scoped vs namespace-wide)
- Port-level mTLS overrides

**AuthorizationPolicy Detail View:**
- Action badge (ALLOW/DENY/CUSTOM/AUDIT) with rule breakdown
- Source principals, namespaces, IP blocks
- Operation matching (hosts, ports, methods, paths)
- Deny-all and allow-nothing detection (AlertBanner)

**Resource Browser:** Smart columns show status badges, hosts, gateways, route counts, mTLS modes, actions, and load balancer algorithms at a glance.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| VirtualService | `networking.istio.io/v1` | Yes | Yes | — |
| DestinationRule | `networking.istio.io/v1` | Yes | Yes | — |
| Gateway | `networking.istio.io/v1` | Yes | Yes | — |
| ServiceEntry | `networking.istio.io/v1` | — | Yes | — |
| PeerAuthentication | `security.istio.io/v1` | — | Yes | — |
| AuthorizationPolicy | `security.istio.io/v1` | — | Yes | — |

---

## Velero

[Velero](https://velero.io/) provides backup and restore capabilities for Kubernetes cluster resources and persistent volumes.

On a Backup or Restore, open **Log** and choose **Download log** once the log
has lines. The file includes lines outside the current filters. It uses the
same redaction setting as the tab and marks any truncation on the last line.
See [Contents and log](velero.md#contents-and-log) for download limits and permissions.

### What Radar Shows

**Velero views** (the Overview at `/velero`, under the Velero category in the Resources sidebar, and Radar's own lists for the Schedule and BackupStorageLocation kinds): what needs attention, every schedule read against Velero's controller (next run, late or held, newest and newest successful run), and each storage location with the backups targeting it and the schedules writing to it. The Schedule drawer adds a Schedule activity section with recent runs. A Backup's drawer offers **Delete backup**, which asks Velero to delete it through a DeleteBackupRequest; the generic Delete, which would only remove the object, is not offered. Sources, certainty and states: [velero.md](velero.md).

**Backup Detail View:**
- Phase with color-coded badge, start/completion timestamps, duration
- Progress bar during in-progress backups (items backed up percentage)
- Scope filters: included/excluded namespaces and resources, label selectors
- Storage location and volume snapshot locations
- Options: TTL, snapshot volumes, default filesystem backup
- Error/warning detection (AlertBanner for failed or partial backups with validation errors)

**Restore Detail View:**
- Phase badge, source backup reference, duration
- Progress bar during in-progress restores
- Scope filters: included/excluded namespaces and resources
- Restore options: PV restoration, existing resource policy
- Error detection (AlertBanner for failed or partial restores)

**Schedule Detail View:**
- Cron schedule (monospace), last backup timestamp
- Pause state detection (AlertBanner when paused)
- Validation failure detection (AlertBanner)
- Backup template: storage location, TTL, namespace/resource filters, snapshot settings

**BackupStorageLocation Detail View:**
- Phase (Available/Unavailable), last validation and sync times
- Provider configuration: bucket, prefix, region, access mode
- Provider-specific config key-value pairs

**VolumeSnapshotLocation Detail View:**
- Provider name and configuration parameters

**Resource Browser:** Smart columns show phase badges, storage location, namespace counts, duration, expiry (with color-coded warnings), and error/warning counts. VolumeSnapshotLocation shows provider and config — deliberately no status column, since the VSL controller never populates `status.phase`.

### Backup failures on the Problems surface

Velero reports every outcome through `status.phase` and has no `status.conditions` on any of its CRDs, so Radar reads phases directly rather than through the generic CRD-condition fallback. These become Issues (`/api/issues`, the Problems surface, MCP `issues`):

| Detection | Trigger | Severity |
|-----------|---------|----------|
| `BackupFailed` | `Backup.status.phase == Failed` | critical |
| `BackupValidationFailed` | `phase == FailedValidation`; message from `status.validationErrors` | critical |
| `BackupPartiallyFailed` | `PartiallyFailed`, `FinalizingPartiallyFailed`, `WaitingForPluginOperationsPartiallyFailed` | warning |
| `RestoreFailed` / `RestoreValidationFailed` / `RestorePartiallyFailed` | the same phases on `Restore` | critical / critical / warning |
| `ScheduleValidationFailed` | `phase == FailedValidation`, or non-empty `status.validationErrors` | critical |
| `BackupStorageLocationUnavailable` | `BSL.status.phase == Unavailable` | critical |
| `BackupRepositoryNotReady` | `BackupRepository.status.phase == NotReady` | warning |
| `VeleroRunStalled` | a `Backup` or `Restore` still in `InProgress`, `WaitingForPluginOperations` or `Finalizing` whose `status.startTimestamp` is older than its `spec.itemOperationTimeout` (Velero's built-in four hours when it declares none). `Deleting` is excluded — its `startTimestamp` belongs to the original run. The message is worded per phase: see the limitation below | warning |
| `BackupRepositoryMaintenanceFailed` | the newest entry in a usable (not NotReady) `BackupRepository`'s `status.recentMaintenance` has `result: Failed`. Its maintenance Jobs crash-loop in Velero's namespace with nothing else naming the repository | warning |
| `VeleroServerNotRunning` | the Velero server Deployment (the one running `velero server`) is readable and has no pods. Filed on the Deployment | critical |
| `VeleroScheduleLate` | the Velero views' **Late** reading: past the next run by 5 minutes with the zone certain and the namespace's Backups read, while the server runs. Critical from three missed scheduled times | warning / critical |
| `VeleroScheduleCannotRun` | **Cannot run** (name over 63 characters, or its storage location is `ReadOnly`, so Velero rejects every backup; that finding reaches only a caller who may list storage locations there, since namespace access does not authorize them) or **Always due** (a cron with no future time) | critical |
| `VeleroScheduleHeld` | **Held** by a run Velero has not started for 10 minutes, unless the server is down | warning |
| `VeleroScheduleNotValidated` | not validated 5 minutes after creation, unless the server is down | warning |
| `VeleroLocationValidationOverdue` | a location's validation is overdue or never happened, unless the server is down | warning |

The last six are readings, from the same rules as the Velero views (`pkg/velero`), raised only when certain: a schedule is judged only with its namespace's Backups read in full, and "probably late" (zone not confirmed) or "late or held" stay readings on the Velero views. While the server is down its consequences (held runs, overdue validation) are not raised again; late schedules are, since each is a backup that will not exist. Each records the reads it rests on (`RequiredReads`: schedules, backups and the namespace's Deployments). Like the other Velero Issues, they are shown to a caller with access to the namespace; Radar checks namespaced evidence at namespace granularity, and per kind only for the kinds the authentication model lists (Secrets and a few others). The Velero views check each kind exactly.

They roll up under three categories, split by what you'd go and look at: `backup_failed` for runs that already have an outcome, `backup_target_unavailable` for the location/repository kinds, and `backup_stalled` for `VeleroRunStalled`, a stopped server and schedules that are late, held or not validated. A run with no verdict is not a failed run — it has no error to read, only a controller to check — and calling it one puts "Backup failed" above a message saying it is still in progress.

**Supersession.** Velero retains failed `Backup` objects until their TTL expires, so a raw phase-to-issue mapping would keep one bad night red for days. Backups group by the `velero.io/schedule-name` label; only the newest run that already has an outcome raises an issue (the two `*PartiallyFailed` phases count — the partial failure is a fact even though Velero is still finalizing), a later `Completed` clears the series, and an in-progress run neither clears nor raises. Ad-hoc (unlabelled) backups are their own series, so nothing clears them, and a failed or rejected one stays critical. When a `Completed` backup in the same Velero namespace started after it was created, its Cause names that backup as context, without judging whether it saved the same data. The start time is what counts, since backup sync recreates an old backup with a new creation time, and a backup created earlier but queued until after the failure still saved its data later. A schedule's run created with Back up now carries the schedule label, so it supersedes the schedule's failures like any run. Restores get no supersession — they are one-off operator actions, not a recurring series.

<a id="one-fault-one-issue"></a>**One fault, one issue.** A stopped server stops every schedule, and an unavailable location fails every run that writes to it, so a cluster with a hundred schedules would otherwise raise a hundred and one Issues for one fault. The fault's own Issue names what it covers as affected resources (the Issues page's *Missed runs* and *Rejected runs*), and those raise nothing of their own while it lasts, as a Kueue queue's Issue covers the runs it blocks:

- **Stopped server:** every schedule that is **Late** in that namespace while the Deployment has no pods. Lateness from before the outage is included: the schedule is missing backups and nothing runs it until the server starts. A schedule wrong for another reason (cannot run, rejected, held while the server runs) stays its own Issue, and while the server can't be read lateness is its own Issue too.
- **Unavailable location:** a Backup or Restore in `FailedValidation` whose only validation error is Velero's own statement that this location is unavailable (`backup can't be created because BackupStorageLocation <name> is in Unavailable status.` or `The BSL <name> is unavailable, cannot retrieve the backup`). Any other error, another location, or a run that failed later (`Failed`, `PartiallyFailed`) stays its own Issue: depending on a location is not being failed by it.

When the fault clears, its Issue goes and each covered run that a later run has not superseded is raised again on its own. The covered resources are redacted to what the caller can read, with no count of the rest; they also make the fault's Issue appear on each covered resource, so a schedule's drawer shows the stopped server.

**A paused Schedule is not an issue.** Pausing is operator intent; the Schedule list and detail view show the state without adding queue noise.

**Namespace attribution.** Issues attribute to the Velero object's own namespace (`velero`, or `kommander` on NKP). They are therefore admin-visible, but *not* visible to a user whose namespace view-filter excludes the Velero namespace — including one scoped only to the namespace whose data was lost. Surfacing a failure against the *protected* namespaces needs the protection-coverage model and is not part of this.

**What is not an Issue.** A run's *absence* is raised only when Radar is certain of it: a stopped server, a late schedule with its zone known and its Backups read, a schedule that cannot run, a held run, a schedule never validated (the readings above). Estimates — "probably late" under an unconfirmed zone, "late or held" when Backups were not read — stay readings on the [Velero views](velero.md). Whether a namespace or workload is covered by any schedule at all is not modelled. **Treat "no Velero issues" as "nothing Radar can be sure of looks wrong", not as "every workload is backed up."**

### Supported CRDs

| CRD | Group | Topology | Detail View | Issues | AI Summary |
|-----|-------|----------|-------------|--------|------------|
| Backup | `velero.io/v1` | — | Yes | Yes | — |
| Restore | `velero.io/v1` | — | Yes | Yes | — |
| Schedule | `velero.io/v1` | — | Yes | Yes | — |
| BackupStorageLocation | `velero.io/v1` | — | Yes | Yes | — |
| VolumeSnapshotLocation | `velero.io/v1` | — | Yes | — | — |
| BackupRepository | `velero.io/v1` | — | Yes | Yes | — |

**Limitations**:
- **A backup's phase is not its restorability.** A `Completed` backup can sit on an Unavailable storage location or be past its TTL. The BackupStorageLocation page shows stored and restorable counts. Unavailable means it cannot restore now; expired means Velero intends to delete it, so Radar excludes it even if garbage collection has not run yet. A backup counts against a location by its `spec.storageLocation`, which Velero fills when it first processes the backup; one Velero has not processed yet counts against none.
- **Stalled-run detection depends on the phase.** `WaitingForPluginOperations` is measured against Velero's `spec.itemOperationTimeout`. For `InProgress` and `Finalizing`, that duration is only a yardstick because Velero defines no deadline. Radar reports the distinction and elapsed time without guessing at a cause. If the field is absent, Radar uses Velero's built-in four-hour default; a controller-level override is not visible in the resource.
- **Fetching run messages needs a live controller and reachable storage.** Radar creates a `DownloadRequest` and follows Velero's pre-signed object-storage URL. A stopped controller or a URL unreachable from Radar returns an explicit error. A Radar only you can reach uses a port-forward when the URL names a Service in the cluster; otherwise set `publicUrl` on a storage location of Velero's AWS plugin (see [Reaching the object store](velero.md#reaching-the-object-store)). Contents and log tabs use the same mechanism, with explicit size limits and coverage (see [Velero pages](velero.md#contents-and-log)). The Volumes tab adds the durable volume record and UID-matched current PodVolumeBackup/Restore and DataUpload/Download operations, with per-kind coverage and optional node-agent context; see [Volumes](velero.md#volumes).

---

## External Secrets Operator

[External Secrets Operator](https://external-secrets.io/) (ESO) synchronizes secrets from external providers (AWS Secrets Manager, HashiCorp Vault, Azure Key Vault, GCP Secret Manager, and more) into Kubernetes Secrets.

### What Radar Shows

**ExternalSecret Detail View:**
- Sync status badge, last sync time, refresh interval
- Store reference with clickable link and kind indicator
- Secret mappings table (secret key → remote key, property, version)
- Data sources with type badges
- Target secret configuration and creation policies
- Sync failure detection (AlertBanner when Ready condition is False)
- **Sync Requested**: a sync asked for but not completed, whether from Radar, kubectl or another tool. It stays until the operator reports a later sync, and says when it has no effect

**ExternalSecret refresh overdue**

An ExternalSecret can keep reporting `Ready=True` long after its operator stops refreshing it. Radar warns when a scheduled refresh is late by more than one full interval or five minutes, whichever is longer. A one-minute schedule gets six minutes from the last sync. An hourly schedule gets two hours. The warning gives the last recorded sync and interval. It reads only the ExternalSecret and cannot tell whether a value rotated or why the refresh is late.

- Applies to `external-secrets.io` v1 and v1beta1 with `SecretSynced`, a periodic schedule (default one hour), and a valid `status.refreshTime` for the current generation. Editing the spec can hide a warning until the operator syncs that generation. A failing condition takes precedence.
- Skips sync windows, immutable targets, `creationPolicy: None`, non-Secret targets, `CreatedOnce`, `OnChange`, and zero or invalid intervals. A stopped operator can trigger warnings even during planned maintenance. A fast Radar clock or a stale watch after laptop sleep can also make a refresh look late.
- Home and Issues group multiple overdue refreshes per cluster. Expand the Issues row to see each schedule. Counts, REST and MCP retain individual findings (`secret_refresh_overdue`) after other warnings, subject to the usual result limits. The detail page shows the warning alongside the operator's reported status. The resource table shows the operator's status alone.

**PushSecret Detail View:**
- Sync status, last sync time, refresh interval, and **Sync Requested** as on an ExternalSecret, except while the status is Source deleted. With an interval of 0 the page says that after a successful push the operator runs it again only on a change or a request
- Source: the Secret, the label selector or the generator, and every destination store
- What happens to entries that already exist in the provider (`updatePolicy`) and which recorded entries are removed later (`deletionPolicy`). With `IfNotExists`, a later change to the source doesn't reach an existing entry. With `Delete`, the operator asks the provider to remove them, and that can include entries that existed before the PushSecret; some providers keep entries the operator didn't create. When the source Secret is gone, operator 2.4.1 or newer also asks for removal: at the next refresh, or with an interval of 0 at the next change or requested sync. A label selector that matches no Secret removes nothing, and the operator then forgets the entries
- Mappings (Secret key → remote key, property) and bulk rules (`dataTo`)
- Entries the operator recorded in each store, by name
- Template: key names only. Template text and provider `metadata` can hold values, so the page doesn't show them; they are in the YAML
- A failed push is an Issue while Radar watches PushSecrets: from the start with up to 100 of them, otherwise once someone opens the list. How much its message says depends on the operator version; the operator's log has the full error. An error in the template is only in that log: the operator doesn't report it on the object

**Sync now** (ExternalSecret and PushSecret) asks the operator for a sync at once, by writing the time to the `external-secrets.io/force-sync` annotation. Radar says "requested"; the result comes from the object's status.
- It needs `get` and `patch` on the object. Without them there is no button.
- For an ExternalSecret one click sends the request. Radar asks first when the sync can lose something: a generator would replace the current value, `deletionPolicy` is `Delete` or `Merge`, or `refreshPolicy` is `OnChange`, where nothing else refreshes the Secret. It also asks when `syncWindows` is set, because a requested sync ignores the windows.
- On a schedule with the default `deletionPolicy: Retain`, one click is enough. The sync still removes a key that disappeared from a `dataFrom` source, and with `creationPolicy: Orphan` it overwrites edits made by hand, as the next refresh would.
- A PushSecret always asks, because it writes to the provider. The dialog names the source and stores, says whether existing entries are overwritten, and warns when `deletionPolicy: Delete` can delete entries from a provider or a generator makes a new value.
- The button is disabled, with the reason, where a sync would change nothing. That is an ExternalSecret that has synced and has `refreshPolicy: CreatedOnce` or `refreshInterval` 0 (unless `refreshPolicy: OnChange`), where the operator ignores requests, or `spec.target.immutable`, where it never changes the Secret.
- In a few rare cases Radar refuses although the operator would act on the request. Set the annotation with kubectl there:
  - interval 0 with operator 0.10 or older
  - `CreatedOnce`, interval 0 or an immutable target, when the first sync found nothing in the provider and created no Secret. For the first two with `creationPolicy: Orphan`, the operator ignores the annotation too: switch to `refreshPolicy: OnChange`
  - an immutable target, when its Secret was deleted by hand (`creationPolicy: Orphan`) or the provider no longer has the value (`deletionPolicy: Delete`)
- On an ExternalSecret that a ClusterExternalSecret created, the sync usually runs, but Last Sync may not change: the ClusterExternalSecret restores the object at once, so the operator's status write is lost, and a busy operator can miss the request. To sync every namespace and see it recorded, set the annotation on the ClusterExternalSecret itself (operator 0.20.4 or newer).
- On a PushSecret that a ClusterPushSecret created, one request can push twice, because the ClusterPushSecret removes the request and the operator treats that as another change. The dialog says so when a generator would then make a second new value.
- The time comes from Radar's clock. If it runs more than ten seconds ahead of the operator's, a completed request can still show as not completed.

**ClusterExternalSecret Detail View:**
- Overview: provisioned vs failed namespace counts
- Namespace selection: listed names and every label selector. The operator selects a namespace that matches any of them
- Provisioned namespaces (green badges)
- Failed namespaces with per-namespace error details (AlertBanner)
- ExternalSecret spec: refresh interval, store reference, data/source counts

**SecretStore / ClusterSecretStore Detail View:**
- Provider with color-coded badge (AWS orange, Azure/GCP blue, Vault purple, etc.)
- Provider-specific details: region, vault URL, project ID, authentication method
- Connection status with reason and last transition
- Retry settings
- Readiness detection (AlertBanner when not Ready)

**Resource Browser:** Smart columns show sync status, store reference, provider type, refresh interval, and last sync time.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| ExternalSecret | `external-secrets.io/v1` | — | Yes | — |
| ClusterExternalSecret | `external-secrets.io/v1` | — | Yes | — |
| SecretStore | `external-secrets.io/v1` | — | Yes | — |
| ClusterSecretStore | `external-secrets.io/v1` | — | Yes | — |
| PushSecret | `external-secrets.io/v1alpha1` | — | Yes | — |

---

## Secrets Store CSI Driver

The [Secrets Store CSI Driver](https://secrets-store-csi-driver.sigs.k8s.io/) mounts secrets from an external store (Vault, AWS, Azure, GCP and others) into Pods as a CSI volume. A volume with `csi.driver: secrets-store.csi.k8s.io` names a SecretProviderClass in the Pod's namespace; after a successful mount the driver writes a SecretProviderClassPodStatus owned by that Pod.

### What Radar Shows

**Pod Detail View — Secrets Store CSI section** (only for Pods with such a volume):
- Each volume, the containers and paths that mount it, and a link to its SecretProviderClass
- The class's provider and synced Kubernetes Secrets (names, types and keys)
- Mount state from the driver status matched by the Pod's UID and class, with object IDs and versions
- The kubelet's latest `FailedMount` message for that volume while the Pod waits

| State | Source |
|---|---|
| Mounted | SecretProviderClassPodStatus with `mounted: true`, owned by this Pod |
| Mount failed | Warning `FailedMount` event naming the volume, while the Pod has not started |
| Not mounted yet | Pod pending, no status and no failure event |
| Mount not recorded | Pod started but the driver wrote no status for it |
| Status shared | Another volume of this Pod uses the same class. The driver keeps one status per Pod and class, naming only the volume mounted last, so this volume has none of its own |
| Class not found | A complete read of the namespace's classes has no class with that name |
| No permission / could not read all / unavailable | The class or status read was denied, partial, or the API is not served |

The driver never writes a status for a failed or pending mount, so a missing status is never shown as success. A status left by an earlier Pod with the same name is ignored.

**SecretProviderClass Detail View:**
- Provider and synced Secrets (names, types and keys)
- Pods in the namespace whose volumes name the class, with each Pod's mount state

Provider `parameters` are not summarized. This is presentation only, not a redaction boundary: the YAML view and REST reads return the full object to callers who can read it. MCP reads hide the secrets they recognize.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| SecretProviderClass | `secrets-store.csi.x-k8s.io/v1` | — | Yes | — |
| SecretProviderClassPodStatus | `secrets-store.csi.x-k8s.io/v1` | — | Pod drawer | — |

Collection is on by default in the Helm chart (`rbac.crdGroups.secretsStoreCsi`) and reads only these two kinds. For Radar Cloud callers, SecretProviderClass is withheld from the default integration-read grants (its `parameters` are free-form) and SecretProviderClassPodStatus is granted; see [the default read policy](cloud-rbac-baseline.md).

Tested with driver 1.6.1 and the HashiCorp Vault provider (chart 0.34.1) on kind.

---

## CSI Volume Snapshots

[CSI volume snapshots](https://kubernetes.io/docs/concepts/storage/volume-snapshots/) (`snapshot.storage.k8s.io`) are served by the external-snapshotter CRDs and its snapshot controller, and taken by each CSI driver's `csi-snapshotter` sidecar. A VolumeSnapshot (namespaced) is bound to a VolumeSnapshotContent (cluster-scoped), which records the snapshot on the storage system; a VolumeSnapshotClass (cluster-scoped) names the driver and deletion policy.

### What Radar Shows

**VolumeSnapshot:** status, ready to use, the source PVC or, for a pre-provisioned snapshot, the content it names, the snapshot class, the bound content (`status.boundVolumeSnapshotContentName`, the observed binding rather than the requested source), restore size, when the snapshot was taken, and the controller's error. Source PVC, class and content are links.

**VolumeSnapshotContent:** status, the VolumeSnapshot it names (marked "not bound yet" until the controller records the snapshot's UID), driver, deletion policy and what it means, class, the source volume handle or pre-provisioned snapshot handle, the reported snapshot handle, restore size (reported in bytes), creation time (reported in nanoseconds) and the error.

**VolumeSnapshotClass:** driver, deletion policy, whether it is the default class for its driver (`snapshot.storage.kubernetes.io/is-default-class`) and its parameters. CSI parameters name credential Secrets; they do not hold their values.

All three kinds have curated table columns. Status reads:

| Status | Source |
|---|---|
| Ready | `status.readyToUse: true` |
| Error | `status.error` while not ready. The snapshot controller keeps retrying and clears the error once the snapshot is ready, so an error never outranks `readyToUse` |
| Not ready | `status.readyToUse: false` with no error, for example while the driver uploads the snapshot |
| Pending | A VolumeSnapshot not yet bound to a content, or a content with no status (its driver's sidecar has not processed it) |
| Readiness unknown | Bound, but no `readyToUse` reported |
| Terminating | `metadata.deletionTimestamp` is set |

A missing restore size or creation time reads "Not reported", never zero. Ready means the CSI driver can restore a volume from the snapshot; it does not establish application consistency or that a restore was ever tested. Not every snapshot has a source PVC: a pre-provisioned snapshot names an existing content instead.

A VolumeSnapshot with `status.error` that is not ready to use produces one warning in Issues (including the API and MCP), `VolumeSnapshotError`, quoting the controller's message, which the API says should not contain sensitive information. Its onset is the error's own time. A VolumeSnapshotContent produces no separate Issue: the controller copies its error onto the bound snapshot, and the content drawer shows it. MCP list summaries carry the same status, readiness, source, driver, deletion policy and restore size.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| VolumeSnapshot | `snapshot.storage.k8s.io/v1` | — | Yes | Yes |
| VolumeSnapshotContent | `snapshot.storage.k8s.io/v1` | — | Yes | Yes |
| VolumeSnapshotClass | `snapshot.storage.k8s.io/v1` | — | Yes | Yes |

Collection is on by default in the Helm chart (`rbac.crdGroups.volumeSnapshots`) and reads these three kinds, plus the group snapshot kinds in `groupsnapshot.storage.k8s.io`, which Radar shows generically. Radar Cloud's default integration-read role grants all three, as the cluster read already grants PersistentVolumes and StorageClasses; see [the default read policy](cloud-rbac-baseline.md).

Checked against snapshot-controller v8.6.0 and the csi-hostpath driver on kind: ready dynamic snapshots with Delete and Retain classes, a missing class, a missing PVC, an unbound PVC, and pre-provisioned contents with a valid and an unknown snapshot handle.

Related Resources links each VolumeSnapshot to its observed bound VolumeSnapshotContent (`status.boundVolumeSnapshotContentName`), its VolumeSnapshotClass, and its source PersistentVolumeClaim, each controller-bound VolumeSnapshotContent (`spec.volumeSnapshotRef.uid` set) to its VolumeSnapshot and class, and each PersistentVolumeClaim restored via `spec.dataSource` or `spec.dataSourceRef` to its source VolumeSnapshot. Unbound requested content names are not treated as bindings; cluster-scoped reads follow the caller's RBAC and report withheld targets cleanly.

Not covered: display topology graph nodes, VolumeGroupSnapshots, and snapshot creation, deletion or restore actions.

---

## Rook Ceph

[Rook](https://rook.io/) runs Ceph on Kubernetes. Radar reads its `CephCluster` and `CephBlockPool` objects (`ceph.rook.io/v1`), read-only, from the Kubernetes API alone: no Ceph dashboard, toolbox commands or metrics. Fields are those Rook's controllers write as of v1.21; one a version doesn't write reads as unknown.

### What Radar Shows

**CephCluster drawer:**
- **Ceph health** as Rook last read it from `ceph status` (`status.ceph`): the reported health, when Rook checked it (`lastChecked`), when it last changed and from what (`lastChanged`, `previousHealth`), and every health check with its code, severity and message, HEALTH_ERR first.
- **Cluster:** Rook's phase and message, the Ceph version Rook detected and the image in the spec, FSID, external mode, configured monitor and manager counts, data dir host path and network provider. A note shows while Rook hasn't finished reconciling the latest spec (`observedGeneration` behind `generation`).
- **Storage:** raw capacity used, total and available with when Rook last updated it, OSDs by object store (`status.storage.osd.storeType`), device classes and the node and device selection settings.
- A banner when Rook's last reconcile failed, quoting the error, and when the health is stale or health checks are disabled.

**CephBlockPool drawer:** status and Rook's message, the pool name in Ceph and its ID, data protection (replica size, or erasure-coded data and coding chunks, with safe-replica, per-failure-domain and hybrid-storage settings), failure domain (`spec.failureDomain`, or the default Rook records in `status.info`), device class, CRUSH root, compression, target size ratio, quotas, mirroring (mode, snapshot schedules and the health Rook reports in `status.mirroringStatus.summary`) and parameters. A banner when Rook failed to configure the pool, or when deletion is blocked (`DeletionIsBlocked` / `PoolDeletionIsBlocked`), with Rook's reason.

Configuration is kept apart from observed health. A replica size or failure domain says how Ceph should place data, not that the data has those copies now; placement-group health is in the CephCluster's Ceph health. Both drawers say so.

**CephCluster status:**

| Status | Source |
|---|---|
| HEALTH_ERR (red) | Current `status.ceph.health` |
| Reconcile failed (amber) | The condition named by `status.phase` is False (Rook writes `Progressing` False with the error in `status.message` and keeps retrying). Ceph itself can still be healthy |
| HEALTH_WARN (amber), HEALTH_OK (green) | Current `status.ceph.health` |
| Health checks disabled | `spec.healthCheck.daemonHealth.status.disabled`: Rook stops refreshing the health, so what is left is not current |
| Health stale | Rook has not refreshed `lastChecked` in three health-check intervals (`spec.healthCheck.daemonHealth.status.interval`, default 60s), and never less than ten minutes, or the report has no check time or one more than five minutes ahead of Radar's clock. When `ceph status` fails Rook writes a fresh HEALTH_ERR instead, so a stale report usually means the operator is not running |
| Rook phase (`Progressing`, `Ready`, `Connected`, …) | No health reported yet, for example while the cluster is created |
| Not reported | No status |
| Terminating | `metadata.deletionTimestamp` is set |

HEALTH_ERR outranks a failed reconcile, which outranks HEALTH_WARN and HEALTH_OK. A stale, disabled or missing report never reads as healthy. The operator's `ROOK_CEPH_STATUS_CHECK_INTERVAL` overrides the spec interval but is not visible to Radar, so a longer interval set only there can read as stale.

**CephBlockPool status:** Rook's `status.phase`: Ready (Rook configured the pool), Progressing, Failure, or Not reported without a status; Deletion blocked or Terminating while it is deleted.

**Tables:** CephClusters show status, health check codes and raw capacity used from the current report, phase, message, Ceph version and configured monitors; external mode and when Rook last checked the health are in the column picker. Capacity sorts by the share used. CephBlockPools show status, data protection, failure domain, device class and mirroring mode. These curated columns replace Rook's printer columns; the data dir host path and FSID move to the drawer.

### Issues

| Condition | Severity | Reason |
|---|---|---|
| CephCluster with current `status.ceph.health: HEALTH_ERR` | critical | `CephHealthError` |
| CephCluster with current `status.ceph.health: HEALTH_WARN` | warning | `CephHealthWarning` |
| CephCluster whose last reconcile failed | warning | `CephClusterReconcileFailed` |
| CephBlockPool with `status.phase: Failure` | warning | `CephBlockPoolFailure` |

All fall under "Controller reports a problem". The health Issue quotes up to five health checks and counts the rest; its onset is `status.ceph.lastChanged`, when Rook saw the health change, and unknown for a cluster that has reported the same health since its first check. HEALTH_WARN stays a warning: Ceph raises it for routine states such as a rebalance as well as for real risk. A stale or disabled report raises nothing; the drawer shows it as such. Rook rewrites the failed-reconcile condition on every retry and records no time with a pool's phase, so their onset is unknown. A cluster can carry the health and reconcile Issues at once. MCP list summaries carry the same status, plus the Rook phase, Ceph version, external mode and current raw capacity for clusters, and data protection and failure domain for pools.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| CephCluster | `ceph.rook.io/v1` | — | Yes | Yes |
| CephBlockPool | `ceph.rook.io/v1` | — | Yes | Yes |

Collection is on by default in the Helm chart (`rbac.crdGroups.rook`) and reads these two kinds, plus the other `ceph.rook.io` kinds, which Radar shows generically. Radar Cloud's default integration-read role grants CephBlockPools but not CephClusters: `spec.cephConfig` accepts literal values, which can include credentials. Radar still shows a CephCluster to anyone who can see its namespace. See [the default read policy](cloud-rbac-baseline.md).

The status rules are checked against Rook v1.21's status writers with fixtures shared by the backend and the UI (`pkg/rook/testdata/status.json`); those fixtures are shaped from the controller code, not captured from a running cluster.

Not covered: storage relationships (CSI StorageClass parameters naming a pool or cluster), other Rook kinds (CephFilesystem, CephObjectStore, CephNFS, RADOS namespaces, mirroring peers), and any Ceph or Rook actions.

---

## Strimzi Kafka connectors

Connector details separate desired settings from the operator-reported connector and task states, show worker addresses and optional automatic-restart history, and link to KafkaConnect. Failed tasks override an otherwise Ready badge; stale, paused or incomplete observations never establish health. The view reads the existing custom resource without contacting Kafka Connect or requiring application credentials.

Radar surfaces failure evidence from `KafkaConnector` resources in `kafka.strimzi.io` through Issues, including the API and MCP. A connector can remain `RUNNING` while an individual task is `FAILED`; Radar checks both. Explicit connector/task failures and `NotReady=True` produce one warning per connector, attributed to Strimzi's operator snapshot. Task IDs are bounded; configurations, exception messages and stack traces are not included in the issue.

Radar's collector needs Kubernetes read access to the connector CRs, with no Kafka credentials or additional settings. Connectors managed only through the Connect REST API are outside this coverage. Radar does not connect to Connect or Kafka directly. Radar Cloud's default integration-read role does not add `kafkaconnectors` access because full connector objects can contain credentials. Radar's resource views and curated findings follow its [namespace-level read policy](authentication.md#read-granularity-namespace-level); withholding a full-object Kubernetes grant does not independently restrict those views.

Missing or malformed observations do not establish health. Radar suppresses these warnings when the observed generation is absent or differs from the resource generation, reconciliation is paused, or the resource is terminating. Matching generations only establishes that Strimzi processed that specification; runtime state can change before the next reconciliation. Intentional `PAUSED`/`STOPPED` states and task-count differences are not treated as failures. Failure onset is unknown because operator condition timestamps do not reliably establish when a task failed.

The source contract is Strimzi's [KafkaConnector status schema](https://strimzi.io/docs/operators/1.2.0/configuring.html#type-KafkaConnectorStatus-reference) and [connector management documentation](https://strimzi.io/docs/operators/1.2.0/deploying.html#con-switching-api-to-kafka-connector-str). Discovery uses the served preferred version; partial-discovery recovery probes `v1` and `v1beta2`.

`diagnose` supports `KafkaConnector` and `KafkaConnect` using cached operator status. KafkaConnect and related resource details can show up to five connector findings, linked by connector labels and a verified ownership chain. Findings keep the connector as their subject and do not change the viewed resource’s health. Missing findings do not establish recovery.

Unreadable owner links omit this context. MCP requires exact owner-object read permissions; the UI follows namespace-level Related Resources access, so their coverage may differ. Modern worker attribution also requires StrimziPodSet collection. See [MCP semantics and access requirements](mcp.md#strimzi-connector-evidence).

## Strimzi Kafka clusters and node pools

`Kafka` and `KafkaNodePool` resources in `kafka.strimzi.io` have curated tables and drawers. The Kafka drawer shows the reported Kafka and metadata versions, with the declared version alongside when they differ (Strimzi keeps the old reported version while an upgrade has not succeeded), the metadata mode Strimzi reports, the cluster ID, the node pools Strimzi lists in `status.kafkaNodePools` (each links to its pool), and a listener table that joins declared listeners (`spec.kafka.listeners`) with the addresses Strimzi reports. The node pool drawer shows the owning Kafka (from the `strimzi.io/cluster` label), roles, assigned and desired replicas, node IDs, declared storage volumes and resource requests/limits. Listener certificates and authentication secrets are never read, and free-form condition messages stay in YAML because they can echo configuration.

Strimzi marks a failed Kafka reconciliation with `NotReady=True`, never `Ready=False`, so Radar reads that condition. A Kafka's status badge reads **Ready** only when the operator has processed the current generation and reports `Ready=True`; it reads **Not ready** for `NotReady=True`, **Creating** while a new cluster's first reconciliation is still running, and **Reconciliation paused**, **Status stale** or **Status unknown** (never healthy) for a paused, outdated or unreported status. A `Warning` condition is shown as a warning, not a failure: the Kafka table's **Warnings** column lists their reasons, as Strimzi's own printer columns do, and the drawer of a Ready Kafka shows them in a banner, because some (such as `KafkaStorage` on a single node with ephemeral storage) mean data loss on restart. Ready means Strimzi reconciled the resource; it does not establish that clients can reach the brokers.

Strimzi never writes `Ready` or `NotReady` on a KafkaNodePool. It writes the pool's status (node IDs, roles, replicas and any `Warning` conditions) partway through reconciling the owning Kafka, before brokers roll. A pool therefore reads **Accepted** when that status matches its current generation, **Not applied** when its current status reports different replicas or roles than its spec (Strimzi refuses a scale-down or role removal while those brokers hold partitions, and records the reason as a `ScaleDownPreventionCheck` warning on the Kafka only), **Warnings** when it carries a `Warning` condition (for example `KafkaStorage`, meaning a storage change was ignored), **Status stale** when it is outdated, and **Not reconciled** when Strimzi has never written it (such as a pool whose `strimzi.io/cluster` label names no Kafka). None of these say whether the brokers are healthy; that is the owning Kafka's status. Strimzi honours `strimzi.io/pause-reconciliation` only on the Kafka, so Radar ignores it on a pool. A pool's assigned replica count is the number of node IDs Strimzi allocated, not the number of running broker Pods.

A `NotReady=True` Kafka whose status matches its current generation produces one warning in Issues (including the API and MCP), and so does a `KafkaConnect`, `KafkaMirrorMaker2`, `KafkaBridge`, `KafkaUser` or `KafkaRebalance`: Strimzi reports a failure the same way on all of them. Paused, stale, missing, creating or terminating status produces none, the condition message is left out of the issue, and KafkaNodePools produce none. A `KafkaTopic` with `NotReady=True` (older releases) follows the same rules; with `Ready=False` (current ones) it is read like any custom resource, so its issue includes the condition message and a pause clears it only once Strimzi rewrites the status. The five kinds after Kafka, and KafkaTopic, have no curated screens; their drawer badge shows the `NotReady` reason in amber, or a topic's `Ready=False` reason in red. Their table is Strimzi's own printer columns, as in `kubectl get`: the **Ready** column is blank for an object that failed with `NotReady=True`, and KafkaRebalance has a **Status** column instead. Radar Cloud's default integration-read role grants none of these kinds: Kafka, KafkaNodePool, KafkaConnect and KafkaConnector are withheld because their specs can carry credentials, and the others have no entry. The issues follow Radar's namespace access, like the resource lists. Kafka, KafkaNodePool, KafkaConnect and KafkaConnector are watched at startup when installed. The others follow Radar's rule for any custom resource: watched at startup up to 100 objects, and from the first time someone opens the kind above that. No extra Helm setting is needed beyond the existing `rbac.crdGroups.strimzi`.

Checked against a running Strimzi 1.3.1 operator, which serves only `kafka.strimzi.io/v1`. Earlier releases serving `v1beta2` are read with the same field paths but were not run.

Related Resources links a Kafka to its KafkaNodePools (Manages) and each pool back to its Kafka (Managed By), from the `strimzi.io/cluster` label: Strimzi sets no owner reference between them. Below a pool, owner references lead to its StrimziPodSet and on to the broker and controller Pods, and back.

Topology draws the same chain: Kafka → KafkaNodePool → StrimziPodSet → Pods, plus the Deployments Strimzi runs for the Kafka (such as the entity operator) and the Services that select the pod sets' Pods. Each Kafka and pool shows its status badge's text, and a pod set shows its ready Pods (`2/2 ready`). A pool whose Kafka doesn't exist is drawn on its own. Pod sets of other Strimzi kinds, such as KafkaConnect, are drawn with their Pods but not linked to that kind.

Not covered: PodDisruptionBudget and NetworkPolicy links to the pod sets in Topology, curated screens for kinds other than Kafka, KafkaNodePool and KafkaConnector, and any connection to Kafka itself.

## CloudNativePG

[CloudNativePG](https://cloudnative-pg.io/) (CNPG) is the Kubernetes operator for PostgreSQL, covering the full lifecycle from bootstrapping to monitoring, with high availability, automated failover, and backup management.

Beyond the per-kind views below, CloudNativePG gets its own views under Resources (`/cnpg`): the fleet, backups and recovery evidence, declarations, pooling and the operator. Each Cluster has a page organized by task (what needs attention, replication, storage, performance, backups) and guarded actions such as switchover, fencing, backup setup and restore, each followed until Radar observes the outcome. Radar does not provision object storage or credentials. Design detail is in [cnpg.md](cnpg.md).

**Fleet:** every Cluster ordered by urgency, each with its top problem.

![CloudNativePG Clusters view: three PostgreSQL clusters, two needing attention, each with its top problem](images/cnpg/cnpg-fleet.png)

**Cluster page:** the cause first, then one line per health dimension.

![A Cluster stuck because its first instance can't be scheduled: the scheduler's reason first, then Serving, Replication, Storage and Backups at a glance](images/cnpg/cnpg-cluster-overview.png)

### What Radar Shows

**Cluster Detail View:**
- Phase, instances ready/desired, primary instance, image version
- Instance node distribution (which K8s nodes run each PostgreSQL instance)
- Storage configuration: data size, storage class, WAL storage
- Backup configuration: destination, retention policy, last successful backup, recovery point
- Monitoring: PodMonitor integration, custom query ConfigMaps
- Replication settings (for replica clusters), with per-instance role and timeline ID
- PostgreSQL parameters
- Health detection (AlertBanner for degraded clusters, failover/switchover in progress)
- **WAL archiving failure** — a first-class AlertBanner driven by the `ContinuousArchiving` condition. This is the classic silent CNPG incident: the cluster keeps serving traffic normally while the recovery point stops advancing. The condition proves the last archive attempt failed, so Radar reports "archiving failing since &lt;time&gt; — the recovery point may not be advancing" and deliberately does not claim an exact RPO
- **Last-backup failure** — driven by the `LastBackupSucceeded` condition. CNPG also sets this condition False with reason `BackupStarted` while a backup is merely in flight; Radar ignores that state rather than alerting on every backup run

**Backup Detail View:**
- Phase, backup method, duration, start/stop timestamps
- Cluster reference with clickable link
- Destination path and server name
- Backup target
- Failure detection (AlertBanner with error message)

**ScheduledBackup Detail View:**
- Cron schedule, last/next schedule timestamps
- Suspension detection (AlertBanner when paused)
- Backup configuration: cluster reference, method, owner reference settings

**Pooler Detail View:**
- Type (read-write/read-only) with colored badge, pool mode
- Instances scheduled/desired (not readiness — see below)
- Cluster reference with clickable link
- PgBouncer parameters
- Degraded state detection (AlertBanner when not all instances are scheduled)

Note `Pooler.status.instances` counts pods *trying to be scheduled*, not ready pods — a Pooler whose PgBouncer pods are all Pending still reports the full count. Radar labels the declared `spec.instances` count neutrally as **N instances requested**; actual readiness lives on the Deployment CNPG generates for the Pooler (same name, same namespace).

**Resource Browser:** Smart columns show status, instance counts (with degraded highlighting), primary instance, image tag, storage size, cluster reference, and schedule expressions.

### Phase classification

Cluster phases are full English sentences (`Cluster is unrecoverable and needs manual intervention`), not enum tokens, and are matched on equality. They are bucketed as healthy / transient / failing / terminal / attention; terminal phases outrank instance counts, so an unrecoverable cluster whose pods happen to still be Ready is still rendered red. "Terminal" means reconciliation is blocked, not that the operator gave up: it retries every one of them, the plugin phases clear on their own once the plugin loads and answers, and the banner quotes the operator's `status.phaseReason`. An unrecognized phase from a newer CNPG minor surfaces verbatim as unknown rather than being guessed at.

Backup phases are lowercase tokens. `walArchivingFailing` is treated as a cluster-level signal, not an ordinary backup failure — archiving is broken upstream of that Backup, so the whole recovery window is affected.

The taxonomy is defined twice — TypeScript for the badge, Go for the issue detector — and pinned by `TestCNPGPhaseTaxonomyMatchesFrontend`, which fails if the two drift.

### Backup: in-tree vs the barman-cloud plugin

In-tree `spec.backup.barmanObjectStore` is deprecated as of CNPG 1.26. Clusters migrated to the [barman-cloud plugin](https://github.com/cloudnative-pg/plugin-barman-cloud) keep their config in an `ObjectStore` CR (`barmancloud.cnpg.io/v1`), and CNPG stops populating `status.lastSuccessfulBackup` / `firstRecoverabilityPoint` by design. Radar detects the plugin from `spec.plugins[]`, names the ObjectStore and resolved server key, and says so explicitly — rather than rendering an empty backup section that reads identically to "no backups configured".

The `ObjectStore` itself is rendered: destination and credential provider (never the credentials), retention, and `status.serverRecoveryWindow` per PostgreSQL server — `firstRecoverabilityPoint`, `lastSuccessfulBackupTime`, `lastFailedBackupTime`. Note the field names differ from the Cluster's (`lastSuccessfulBackupTime`, not `lastSuccessfulBackup`); reading the Cluster's spelling off an ObjectStore silently yields nothing.

Two states carry the weight. A failure newer than the last success means the window has stopped advancing while its oldest point still ages out under retention — shrinking from both ends, so it is called out rather than left to be inferred from two timestamps. An ObjectStore with an empty `serverRecoveryWindow` is reported as holding nothing restorable rather than as healthy: on the plugin path the Cluster publishes no recovery point of its own, so a green badge here would be the only claim on screen and it would be wrong.

`Backup` and `ScheduledBackup` with `spec.method: plugin` name the plugin and suppress the in-tree `destinationPath` / `serverName` rows, which are never populated on that path. For barman-cloud, their destination comes from the Cluster’s plugin entry; their own plugin parameters are ignored. The standalone renderers explain this without presenting a parameter as a destination link. Workspace destination links are inferred from the current Cluster configuration. Radar does not model third-party plugin destinations.

### Declarative objects: Database, Publication, Subscription

CNPG can manage PostgreSQL-side objects from Kubernetes. All three report through `status.applied`, and it has **three** values, not two: `true`, `false` with the operator's message, and absent — meaning not reconciled yet. Absent is rendered as pending rather than failed; treating it as failure condemns every object in its first seconds.

The names in these specs are PostgreSQL names, not Kubernetes names: a Publication `demo-app-pub` declares `dbname: demo_app`, and the Database CR that owns `demo_app` is called `demo-app`. Radar resolves them back to the CRs so the reference is a link rather than a dead string, and falls back to plain text when nothing matches. The Database detail runs the lookup in the other direction, listing what publishes from and subscribes into it — a link the API only models one way.

`databaseReclaimPolicy` (and its publication/subscription twins) decides whether deleting the manifest drops the real object. `delete` is called out as destructive; CNPG defaults to `retain`, and defaulting the other way in the UI would warn about data loss that is not going to happen.

A declared object the operator could not apply raises an **Issue** (`CNPGDeclarativeNotApplied`, warning) carrying the operator's own message. This is the one CNPG failure with no other signal: the CR exists, the cluster is healthy, every count is green, and the database simply is not there. Only `applied: false` raises it — an absent `applied` means not yet reconciled, and reporting that would flag every declarative object for the first seconds of its life.

The operator's primary budget (`<cluster>-primary`, `minAvailable: 1`) always allows 0 disruptions. On a healthy HA Cluster that is expected protection: the operator switches over before a drain evicts the primary. When Radar verifies that (the budget's exact shape and owner UID, reconciliation not disabled on the Cluster, a healthy phase with all instances ready, no pending switchover or maintenance window, the primary and a ready standby on separate schedulable Nodes, with no drain taint and no hard taint the instance doesn't tolerate), the budget is not an Active Issue. A single-instance Cluster keeps the warning with maintenance-window advice. An HA Cluster outside that layout keeps the warning with the reason (the same one the Cluster's HA details show) and the advice to check the Cluster and its standbys rather than relax the budget; when Radar can't see the Pods or Nodes behind the reason, the warning stays generic. A rolling update or switchover passes through not-ready states, so while the Cluster's `Ready=False` is less than 5 minutes old and the reason is one of those (instances not ready, phase not healthy, switchover pending), the budget stays out of Active Issues; the Cluster's HA details still show the live reason. The verification is checked against the caller's exact `list` access to Nodes, Clusters and Pods (Clusters only for the single-instance advice); a caller missing any of them gets the generic warning, so hidden evidence changes nothing they see. The drain plan and Upgrade impact still report the budget as a blocker.

### Image catalogs

`ImageCatalog` and `ClusterImageCatalog` pin one PostgreSQL image per major version. A Cluster that references one carries **no `spec.imageName` at all**; the resolved image lives in `status.image`, so anything reading spec alone shows a dash where an image is running.

A cluster asking for a major the catalog does not list reports "incomplete or invalid image catalog" and stops — and that is invisible from the cluster side, where the reference looks fine. The catalog page lists the clusters pinned to it and separates out those asking for a version it does not carry.

### Cluster Audit checks

| Check | What it catches |
|-------|-----------------|
| `cnpgNoDeclarativeBackup` | A CNPG Cluster with a backup destination and no ScheduledBackup targeting it |
| `cnpgNoBackupDestination` | A CNPG Cluster that declares no backup destination: no barman-cloud plugin with an ObjectStore, no in-tree `barmanObjectStore` with a `destinationPath`, no `volumeSnapshot` (any other enabled CNPG-I plugin counts as a destination) |
| `cnpgNoWALArchiving` | A CNPG Cluster with a destination but no WAL archiving path, for example volume snapshots only: no in-tree `destinationPath`, no barman-cloud plugin with an ObjectStore (it archives WAL whether or not it is marked `isWALArchiver`, because CNPG hands every WAL file to each enabled archive-capable plugin), and no other plugin marked `isWALArchiver`. A Cluster whose only other plugin is a third-party one not marked `isWALArchiver` is not evaluated, since it may archive. CNPG may still report ContinuousArchiving as working: with no archiver at all it accepts each WAL file without keeping it |
| `cnpgSingleInstance` | A CNPG Cluster with `spec.instances` 1 or unset, so there is no standby to fail over to |
| `cnpgInTreeBackupDeprecated` | A CNPG Cluster configured with the in-tree `barmanObjectStore` and a `destinationPath` (deprecated since CNPG 1.26), even beside an enabled barman-cloud plugin: CNPG accepts the plugin there only as a non-archiver |

All five are posture findings (warning, default severity Medium, not badge-worthy) that state what the Cluster declares to CNPG. A dump job or storage snapshots outside CNPG are invisible to them, so none says a database has no backups. One cause gives one finding: a Cluster with no destination gets `cnpgNoBackupDestination` only, and neither the WAL rule nor the schedule rule evaluates it.

The schedule rule is deliberately narrow: the absence of a ScheduledBackup does not prove a cluster is unprotected (on-demand Backups and external schedulers exist), so the finding asserts only that no schedule is *declared*. All three `spec.method` values — `barmanObjectStore`, `volumeSnapshot` and `plugin` — count as a declared schedule. Suspended schedules count as present, since suspension is deliberate operator intent. It does not run at all unless a synced cluster-wide ScheduledBackup informer backs the inventory, because absence would otherwise be unprovable. The other four read only the Cluster object and need no other inventory. All five obey `radarhq.io/ignore-checks` on the Cluster or its Namespace.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| Cluster | `postgresql.cnpg.io/v1` | — | Yes | — |
| Backup | `postgresql.cnpg.io/v1` | — | Yes | — |
| ScheduledBackup | `postgresql.cnpg.io/v1` | — | Yes | — |
| Pooler | `postgresql.cnpg.io/v1` | — | Yes | — |
| ObjectStore | `barmancloud.cnpg.io/v1` | — | Yes | — |
| Database | `postgresql.cnpg.io/v1` | — | Yes | — |
| Publication | `postgresql.cnpg.io/v1` | — | Yes | — |
| Subscription | `postgresql.cnpg.io/v1` | — | Yes | — |
| DatabaseRole | `postgresql.cnpg.io/v1` | — | Yes | — |
| ImageCatalog | `postgresql.cnpg.io/v1` | — | Yes | — |
| ClusterImageCatalog | `postgresql.cnpg.io/v1` | — | Yes | — |

**Limitations**:
- The image-catalog and backup views describe what the cluster reports. A `ScheduledBackup`'s cron is CloudNativePG's six-field form (seconds first) and is shown verbatim rather than translated, because reading it as a five-field expression would state the wrong time.

---

## Crossplane

[Crossplane](https://crossplane.io/) extends Kubernetes with declarative cloud-resource management. Operators define platform APIs (`CompositeResourceDefinition`s + `Composition`s), and provider packages reconcile real cloud resources from `Managed Resource` CRs in any cloud or SaaS. Radar treats every provider as a first-class integration without needing per-provider code — detection is heuristic, based on spec shape.

### What Radar Shows

**Sidebar:** All Crossplane resources land under a single "Crossplane" group, including provider-shipped MR groups (`*.upbound.io`, `*.crossplane.io` subgroups). Provider-Kubernetes and Provider-Helm config groups are first-class.

**Managed Resource Detail View** (the generic MR renderer — works for every provider, including Upbound AWS/GCP/Azure, provider-kubernetes, provider-helm, and any community provider):
- Kind, API group, external-name annotation, deletion + management policies
- Neutral pause chip plus visible reconciliation context when `crossplane.io/paused` is exactly `"true"`; distinguishes a request from recorded `Synced=False/ReconcilePaused` acknowledgement. Acknowledged pause shows readiness as last reported, and the expected pause condition adds no failing-condition count. Independent failures stay visible.
- Alert banner when `Synced=False` or `Ready=False` with the upstream cloud error verbatim
- Linked `ProviderConfig` and (when this MR is composed) linked parent Composite via owner-ref walk
- Collapsed `spec.forProvider` and `status.atProvider` JSON for deep diagnosis

**Composite / Claim Detail View** — the killer feature:
- Linked Composition and CompositionRevision (when pinned)
- **Composed Resources list** — every entry in `spec.crossplane.resourceRefs` (v2) or `spec.resourceRefs` (v1) rendered as a clickable row with **its own live status badge**, fetched per-row via React Query. Clicking opens the composed resource's drawer.
- The same neutral pause context as managed resources, scoped to this resource’s reconciler; it does not assert that composed resources or the bound XR are paused.
- For v1 Claims: linked bound XR

**Composition Detail View:**
- Mode badge (`Pipeline` violet vs `Resources` neutral)
- Backed by linked XRD
- Pipeline mode: numbered step cards, each with linked Function package, input kind, and expandable raw input
- Resources mode: list of composed-resource templates with patch counts

**XRD Detail View:**
- Generated CR section: kind, plural, group, scope (v2 only — `Cluster` vs `Namespaced` badge)
- Claim names (v1)
- Versions table with `served` / `referenceable` / `deprecated` badges
- Default + enforced Composition links
- Connection-secret keys
- `Established` / `Offered` conditions

**Provider / Function / Configuration Detail View** (shared renderer):
- Package OCI image, pull policy, revision activation policy
- Current revision + identifier
- Linked DeploymentRuntimeConfig (when set)
- Linked package dependencies
- For Configurations: list of installed XRDs/Compositions/Functions from `status.objectRefs`
- Alert banners for `Installed=False` (install failed) or `Healthy=False` (controller unhealthy)

**ProviderConfig Detail View:**
- API group, credentials source (`InjectedIdentity`, `Secret`, etc.)
- "N in use" status badge from `status.users`
- Linked credentials Secret when applicable

**Resource Browser:** MR list shows kind / external name / provider config / status; Provider list shows package, revision, status; Composition list shows mode, composite kind, function count; XRD list shows generated kind and claim kind.

**Topology:** Radar connects a v1 Claim to its bound XR, and an XR to its composed Managed Resources. Edges follow Crossplane's v1 and v2 spec references; only resources Radar already watches and can read are shown.

**Pause display:** Exact annotation intent plus recorded `Synced=False/ReconcilePaused` also qualifies pause context before an XR or Claim has resource references; this does not infer its resource type or enable composite-specific features. An annotation-only request without a recognized Crossplane shape remains unclassified. A neutral chip stays beside the row name, including XR/Claim tables using CRD printer columns. Condition-derived printer values retain their raw text; only exact condition-source metadata plus corroborated pause changes the expected Synced=False or recorded Ready=True tone. Older Radar servers omit that source metadata, so their printer cells keep generic tones alongside the neutral pause chip. Deletion requested while pause intent is set gets an inline warning that reconciliation may defer this resource’s controller cleanup. No pause age or freshness is inferred from condition transition times. Without exact annotation intent, `ReconcilePaused` remains an alert with its raw reason. A newer UI against a server predating the pause Issue rule can still show that server’s warning Issue.

For shape-detected XRs and Claims without printer columns, the primary table status, filter and sort share the Crossplane status helper even when unpaused, matching the detail header.

The topology graph retains its recorded readiness color and does not add this pause chip; opening the resource shows the reconciliation context.

**Issues:** `Synced=False/ReconcilePaused` does not add a warning when `crossplane.io/paused` is exactly `"true"`. Other failure conditions remain eligible under the usual condition and generation filters; unlike Cluster Audit, the pause annotation does not exclude the whole resource from Issues. Pausing through empty `managementPolicies` is not covered by this rule.

**Agent context:** AI resource summaries, per-row `summaryContext` (REST/MCP list and search), resource detail `resourceContext`, and the Diagnose kickoff health frame expose optional `crossplanePause`. `requested` means `crossplane.io/paused` is exactly `"true"`; `acknowledged` additionally has a recorded `Synced=False/ReconcilePaused` condition. This is annotation intent and stored controller evidence, independent of readiness and Issues. It does not establish freshness, matching generation, a pause start time, or the state of any child/provider controller. Omission makes no claim about management-policy pause or a prior resume. Summary rows retain the fact with `context=none`; generic CRD rows carrying `crossplanePause` retain an independent Synced failure in `issue` even when Ready is True. Compact retains the exact pause annotation and raw conditions; other Crossplane annotation keys are not broadly allowed through.

**Operation context:** Delete confirmations identify annotated paused MR/XR/Claim resources holding a known Crossplane finalizer, whose controller cleanup is deferred; force delete can bypass that cleanup and leave external or related resources behind. YAML apply review and direct-save confirmations distinguish Kubernetes accepting edits from the resource controller acting on them. Review states whether the server preview keeps or clears a pause request; unavailable previews label unverified pause state. Direct editor saves also explain that omitting the annotation from server-side apply YAML does not guarantee removal. Removing `crossplane.io/paused` requests resumption; it does not prove the controller resumed or that related controllers paused. Generic Apply without a live preview labels existing pause state as unknown and explains that omitting the annotation from server-side apply YAML does not guarantee removal. A known pause uses the exact annotation value `"true"`; empty `managementPolicies` alone is outside this annotation-only context.

Resources without a known Crossplane spec shape qualify for operation context only when the exact pause annotation is corroborated by `Synced=False/ReconcilePaused`. A single-target editor retains that raw evidence when review YAML omits status; generic Apply with no such evidence does not infer controller identity from the annotation alone.


**Cluster Audit:** New `crossplaneStuck` check flags MRs/XRs/Claims reporting `Ready=False` or `Synced=False` for more than 5 minutes (Medium) or 30 minutes (High). Synced=False takes priority over Ready=False because it usually indicates the actionable problem (bad ProviderConfig, malformed spec, missing IAM). Same severity ramp as `stuckTerminating` for cross-surface consistency. Paused resources are deliberately suppressed.

### v1 vs v2 Path Handling

Crossplane v2 moved several fields under `spec.crossplane.*`. Radar's renderers and detectors check the v2 path first, fall back to v1 — no version detection needed. Fields handled this way:

- `spec.crossplane.providerConfigRef` ↔ `spec.providerConfigRef`
- `spec.crossplane.resourceRefs` ↔ `spec.resourceRefs`
- `spec.crossplane.compositionRef` ↔ `spec.compositionRef`
- `spec.crossplane.compositionRevisionRef` ↔ `spec.compositionRevisionRef`
- `spec.crossplane.managementPolicies` ↔ `spec.managementPolicies`
- `spec.crossplane.deletionPolicy` ↔ `spec.deletionPolicy`

### Detection Heuristic (How Generic Renderers Match)

- **Managed Resource**: presence of `spec.providerConfigRef` (v1 or v2 path)
- **Composite / Claim**: presence of `spec.resourceRefs` (v1 or v2 path) AND not an MR
- **v1 Claim**: also has `spec.resourceRef` (singular, pointing at the bound XR) + `spec.compositionRef`

The set of MR CRD kinds is unbounded — every provider ships its own. Detection by spec shape lets Radar handle providers it has never seen without per-provider code.

### RBAC

The Helm chart's `rbac.crdGroups.crossplane: true` toggle grants read access to:
- `crossplane.io`, `pkg.crossplane.io`, `apiextensions.crossplane.io` (Crossplane core)
- `kubernetes.crossplane.io`, `helm.crossplane.io` (provider-kubernetes + provider-helm — useful in non-cloud installs)

For Upbound provider CRDs (`s3.aws.upbound.io`, `compute.gcp.upbound.io`, etc.), list them in `rbac.additionalCrdGroups` — Kubernetes RBAC has no `apiGroups` wildcards. Alternative: set `rbac.crdGroups.all: true`, which grants `get/list/watch` on every API group and resource, core Secrets included (simpler, much broader).

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| Managed Resources (any provider) | `*.upbound.io`, `kubernetes.crossplane.io`, `helm.crossplane.io`, `*.crossplane.io` | Yes | Yes | — |
| Composite Resources (XRs) | user-defined groups | Yes | Yes | — |
| Claims (v1) | user-defined groups | Yes | Yes | — |
| CompositeResourceDefinition | `apiextensions.crossplane.io/v1`, `v2` | — | Yes | — |
| Composition | `apiextensions.crossplane.io/v1` | — | Yes | — |
| CompositionRevision | `apiextensions.crossplane.io/v1` | — | Yes | — |
| Provider | `pkg.crossplane.io/v1` | — | Yes | — |
| Function | `pkg.crossplane.io/v1` | — | Yes | — |
| Configuration | `pkg.crossplane.io/v1` | — | Yes | — |
| ProviderConfig | per-provider group | — | Yes | — |

### Out of Scope

Deferred to a future "full Crossplane" pass:

- `Usage` / `ClusterUsage` rendering (delete-protection visualization)
- Cloud-console deep links from `external-name`
- Provider controller pod link with one-click log access
- Connection-secret link on XRs
- Mutating actions (force-reconcile, pause/unpause via `crossplane.io/paused`, manual sync)
- Composition revision diff view (compare adjacent `CompositionRevision`s)
- Per-XR insights pipeline (drift / events / plan / history surface — same shape as the GitOps detail page)
- Per-provider specialized renderers (e.g. an S3-specific section that calls out bucket policy / versioning) — generic MR renderer covers the daily need; specialize on user demand

---

## Kyverno

[Kyverno](https://kyverno.io/) is a Kubernetes-native policy engine for validation, mutation, generation, and image verification — no new language required, policies are written as Kubernetes resources.

### What Radar Shows

**Policy / ClusterPolicy Detail View:**
- Enforcement badge: what the policy does at admission, not just what `validationFailureAction` reads. Enforce in red, Audit in yellow, and **Background only** (or **Inactive**, when background scanning is off too) in orange for a policy that declares Enforce but is kept out of the admission webhook by `spec.admission: false`
- Configuration: admission and background scanning, webhook timeout, failure policy, schema validation
- Rule type summary (validate/mutate/generate/verifyImages counts)
- Individual rules with type badges and match/exclude indicators
- Auto-generated rules list

**PolicyReport / ClusterPolicyReport Detail View:**
- Visual result bar chart (pass/fail/warn/error/skip proportions)
- Scope and source information
- Individual results with status badges, severity levels, policy/rule names
- Expandable details: message, category, source, affected resources
- Problem detection (AlertBanner for failures or errors)

**Resource Browser:** Smart columns show status (colored by worst outcome), enforcement at admission, rule counts, and pass/fail/warn/error/skip breakdowns.

### The per-policy resource view

A resource page answers "which policies does this break". The policy page answers the other direction: **which resources does this policy cover, and what happens to them**, grouped by rule.

Keep these semantics in mind when reading the results:

- **Report producers share the same fields.** Trivy and Falco can write their own identifiers into `results[].policy`; Radar labels those results by producer instead of presenting them as Kyverno policy outcomes.
- **Status wording follows the rule type.** For example, a mutating rule's `fail` means the mutation was not applied, while a generate rule's `pass` means the resource was generated.
- **Enforcement follows declared operations.** A CREATE-only policy rejects new resources, not updates to existing ones. A resource already failing that rule is grandfathered until it is recreated.

Passing resources are available behind an **all N passing** disclosure. Large subject lists are initially bounded, with a **Load the rest** control when more results are available.

**GlobalContextEntry** gets its own view because a policy referencing an entry that never resolves fails at evaluation time with no obvious cause. Kyverno records success as `status.lastRefreshTime` and records failure as *nothing at all* — no message, no condition, no reason. So the page reports "has refreshed" versus "has never refreshed" (with the entry's age turning the second into a diagnosis) and says outright that Kyverno records no reason, rather than inventing one.

The count of queued work appears **on the policy itself**, above its configuration. The section is silent when a policy has nothing queued, so it stays out of the way for policies that only validate.

**UpdateRequest** is where a generation or mutate-existing operation that silently stopped is diagnosed: the policy may report Ready while the target never appears, with a request sitting in `Pending` as the remaining evidence. Radar handles both Kyverno request shapes and links each request to the trigger resources it records.

**EphemeralReport** holds a background scan's findings before they are folded into a PolicyReport. Kyverno deletes these reports quickly after processing, so an empty list normally means the work completed rather than that reporting is unavailable.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| Policy | `kyverno.io/v1` | — | Yes | — |
| ClusterPolicy | `kyverno.io/v1` | — | Yes | — |
| PolicyReport | `wgpolicyk8s.io/v1alpha2` | — | Yes | Yes |
| ClusterPolicyReport | `wgpolicyk8s.io/v1alpha2` | — | Yes | Yes |
| UpdateRequest | `kyverno.io/v2` | — | Yes | — |
| GlobalContextEntry | `kyverno.io/v2` | — | Yes | — |
| EphemeralReport | `reports.kyverno.io/v1` | — | Yes | — |
| ClusterEphemeralReport | `reports.kyverno.io/v1` | — | Yes | — |

PolicyReport findings are policy posture, not live operational failure, so they are **not** part of the `/api/issues` stream. They surface per-resource: the PolicyReport detail view (above) and the `resourceContext` policy rollup on a resource fetched via `get_resource`. (The cluster audit — `/api/audit` + MCP `get_cluster_audit` — is radar's own static best-practice scanner and does **not** include PolicyReport results.)

**Limitations**:
- Queued work (`UpdateRequest`) is only shown for policies that generate or mutate existing resources, and only while it is in flight — Kyverno deletes these seconds after the work completes, so an empty section is the normal resting state rather than evidence that nothing ran.
- Coverage counts describe the whole cluster within what the caller is authorized to read; per-rule subject lists are capped by the server and additionally follow the namespace view filter. The screen states which number it is showing, but the two are not interchangeable.
- Radar authorizes the `wgpolicyk8s.io` and `openreports.io` report families separately at each subject scope. A grant to read `policyreports` does not imply `clusterpolicyreports`, while a namespace-restricted caller can still see findings for namespaces they may read. Findings from an unreadable family are withheld from both lists and counts, and the number withheld is reported.

---

## Knative

[Knative](https://knative.dev/) extends Kubernetes with serverless capabilities: scale-to-zero, request-driven autoscaling, event-driven architectures, and simplified service deployment.

### What Radar Shows

**Topology:** Full Knative Serving chain — Route → KnativeService → Configuration → Revision → Deployment → Pod. Eventing flow — PingSource → Broker → Trigger → subscriber target. See how traffic is split across revisions, which configurations are active, and how events flow from sources through brokers to triggers.

Event destinations retain the reference’s API group, kind, namespace and name. Missing or conflicting identity remains unresolved rather than borrowing a same-named core Service. `Trigger.spec.brokerRef` uses its explicit Broker namespace and name; the older `spec.broker` field remains local to the Trigger. Channel objects and their observed backing channels are separate resources, and cached owner references establish their management links.

<p align="center">
  <img src="screenshots/integrations/knative-topology.png" alt="Knative Topology" width="800">
  <br><em>Knative in Topology View — Serving chain and Eventing flow</em>
</p>

**KnativeService Detail View:**
- Status with URL and ingress readiness
- Latest ready and latest created revision links
- Scaling configuration (min/max scale, concurrency, timeout)
- Traffic split across revisions with percentage bars
- Container template (image, ports, env, resources)
- Conditions (Ready, RoutesReady, ConfigurationsReady)

<p align="center">
  <img src="screenshots/integrations/knative-service-detail.png" alt="Knative Service Detail" width="800">
  <br><em>KnativeService Detail View — URL, scaling, traffic splits, and conditions</em>
</p>

**Revision Detail View:**
- Container image with tag
- Concurrency model and container concurrency limit
- Timeout and scaling bounds (min/max)
- Traffic percentage (active vs inactive)
- Conditions (Ready, ContainerHealthy, ResourcesAvailable, Active)

**Route Detail View:**
- URL and domain
- Traffic targets with revision names and percentage distribution
- Conditions (Ready, AllTrafficAssigned, IngressReady)

**Configuration Detail View:**
- Latest created and latest ready revision references
- Generation tracking
- Conditions (Ready)

**Broker Detail View:**
- Address (internal URL for event delivery)
- Delivery configuration (dead letter sink, retry, backoff)
- Conditions (Ready, Addressable, FilterReady, IngressReady, TriggerChannelReady)

**Trigger Detail View:**
- Broker reference
- Subscriber target (service, URI, or Kubernetes reference)
- Event filter attributes
- Delivery configuration (dead letter sink)
- Conditions (Ready, BrokerReady, SubscriberResolved, DependencyReady)

**Source Detail Views (PingSource, ApiServerSource, ContainerSource, SinkBinding):**
- Sink target reference
- Source-specific configuration:
  - PingSource: cron schedule, data payload, content type
  - ApiServerSource: API resources watched, event mode, service account
  - ContainerSource: container image and arguments
  - SinkBinding: subject reference (Deployment, Job, etc.)
- Conditions (Ready, Deployed, SinkProvided)

**Networking Detail Views (Ingress, Certificate, ServerlessService):**
- KnativeIngress: ingress class, visibility, TLS hosts, rules with path/host routing
- KnativeCertificate: domain names, DNS names, not-after expiry
- ServerlessService: mode (Proxy/Serve), network status

**Flow Detail Views (Sequence, Parallel):**
- Sequence: ordered list of steps with subscriber references
- Parallel: branches with filter and subscriber configurations
- Reply/channel template settings

**Resource Browser:** Smart columns show status, URLs, latest revisions, traffic splits, schedules, sinks, brokers, subscribers, and filters at a glance.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| Service | `serving.knative.dev/v1` | Yes | Yes | — |
| Configuration | `serving.knative.dev/v1` | Yes | Yes | — |
| Revision | `serving.knative.dev/v1` | Yes | Yes | — |
| Route | `serving.knative.dev/v1` | Yes | Yes | — |
| DomainMapping | `serving.knative.dev/v1beta1` | — | Yes | — |
| Broker | `eventing.knative.dev/v1` | Yes | Yes | — |
| Trigger | `eventing.knative.dev/v1` | Yes | Yes | — |
| EventType | `eventing.knative.dev/v1beta2` | — | Yes | — |
| Channel | `messaging.knative.dev/v1` | — | Yes | — |
| InMemoryChannel | `messaging.knative.dev/v1` | — | Yes | — |
| Subscription | `messaging.knative.dev/v1` | — | Yes | — |
| PingSource | `sources.knative.dev/v1` | Yes | Yes | — |
| ApiServerSource | `sources.knative.dev/v1` | Yes | Yes | — |
| ContainerSource | `sources.knative.dev/v1` | Yes | Yes | — |
| SinkBinding | `sources.knative.dev/v1` | Yes | Yes | — |
| Sequence | `flows.knative.dev/v1` | — | Yes | — |
| Parallel | `flows.knative.dev/v1` | — | Yes | — |
| Ingress | `networking.internal.knative.dev/v1alpha1` | — | Yes | — |
| Certificate | `networking.internal.knative.dev/v1alpha1` | — | Yes | — |
| ServerlessService | `networking.internal.knative.dev/v1alpha1` | — | Yes | — |

## Metrics backend discovery

Prometheus discovery watches Services and Pods through the cache of the
connection it serves. When you select **Discover** on a Hub-managed agent,
Radar checks Hub’s metrics-source decision before choosing the client to
connect. Automatic connects use the agent’s current decision.

## OpenCost and Kubecost

[OpenCost](https://www.opencost.io/) is a CNCF tool for Kubernetes cost monitoring, exposing cloud provider pricing and workload resource allocation as Prometheus metrics.

Radar supports two read-only cost sources. **Automatic** prefers usable OpenCost
metrics from Prometheus, then tries a Kubecost 3 Aggregator when those metrics
are absent. If neither source is found, Cost reports that state and retries
discovery.

If discovered Prometheus candidates are unreachable or detection times out,
Automatic can use a working Kubecost temporarily. The next Cost request after
one minute rechecks Prometheus and switches back when OpenCost metrics are usable.
If Kubecost cannot be discovered either, Cost remains unavailable and retries.
Settings → Metrics shows the Prometheus connection failure, including any
NetworkPolicy diagnosis. Other Prometheus configuration or query failures do
not start a new source switch; Cost shows the failure when it has no working
fallback.

Pin a source in Settings → Cost or Helm to prevent Automatic selection.
Local CLI/Desktop saves the choice per context in `clusters.json`; shared
installations use operator configuration.

Local Settings tests Kubecost mode, and Automatic with any Kubecost override
(URL, API key or cluster ID), before saving; a failed test blocks the save.
While disconnected, Radar saves an explicit URL without verification if the
cluster ID is unavailable and reports that the check was deferred.
Automatic without Kubecost overrides, or Prometheus mode, saves a preference
without asserting that the backend is reachable.

For Kubecost, Radar auto-discovers only an active Aggregator StatefulSet and its matching Service.
It tries the official named `tcp-api` port 9004 first. When that port rejects unauthenticated access
and no API key is configured, Radar falls back only to the same Service's exact `tcp-api-rbac` port
9008, which Kubecost exposes for internal clients when SAML or OIDC is enabled. An explicitly
configured key is never bypassed this way: a rejected key remains an authentication error.
In-cluster Radar connects through Service DNS; local Radar uses a scoped port-forward to the selected
port. An explicit URL is required for federated agent-only clusters, which have a FinOps Agent but no
local Aggregator. A Service exposing only port 9008 is not auto-discovered; configure that endpoint
explicitly. Radar accepts either a root API URL or one ending in `/model`, can send an optional
service-account key as `X-API-KEY`, and requires an exact cluster ID
to filter a central Aggregator. It detects one literal `CLUSTER_ID` from an active FinOps Agent or
Aggregator; indirect, missing, or conflicting values require an override. Local CLI/Desktop stores
Kubecost settings per kubeconfig context, and binds every saved URL, API key and cluster-ID override
to that context's cluster identity. Switching contexts restores that context's own settings; changing
its underlying cluster identity pauses them until you confirm. An explicit central Aggregator URL and
key can be copied through **Copy settings from…**. Later edits are independent, and cluster IDs
are not copied. See [local integration connections](configuration.md#local-integration-connections).
Shared installations bind a cluster-ID override saved in `config.json` to the active kubeconfig
context. An API key requires an explicit Aggregator URL. To upgrade from discovery with a key,
set the URL and re-enter the key, or clear the key for unauthenticated discovery.

In shared Settings, a path change on the same server keeps the key. To change the
scheme, host or port, enter a replacement key or choose **Remove** in **Settings → Cost**.
If the key controls are hidden, select **Automatic** or **Kubecost** to edit them.
For `PUT /api/integrations/cost`, omit `apiKey` to keep the saved key or send
`"apiKey": ""` to remove it. Changing or clearing the server while implicitly
keeping a key returns HTTP 400 before Radar contacts the new server or saves changes.
Omitting `url` or `clusterId` clears that field. To switch to **OpenCost metrics**
and preserve the Kubecost connection, resend the existing URL and cluster ID
and omit the key. Substitute your current endpoint and filter in this example.

```json
{"source":"prometheus","url":"https://cost.example.com/model","clusterId":"production-a"}
```

The response names the selected backend, which can differ from the requested
preference in Automatic mode. A newly supplied key requires an explicit URL
even if inactive. Use the final URL directly. Radar refuses redirects to a
different scheme, host or port. Failed connection checks leave the previous
settings in place, including a key you tried to remove.

Before a Helm upgrade, set `cost.kubecost.url` if you use
`cost.kubecost.existingSecret`. Rendering fails without the URL. For environment
configuration, set `RADAR_KUBECOST_URL` alongside `RADAR_KUBECOST_API_KEY`.
Desktop and CLI users with a cluster-only Aggregator need a reachable endpoint.
See the [local migration steps](configuration.md#local-integration-connections).

OpenCost-compatible Prometheus data powers current cost and historical charts. Kubecost REST powers
the current namespace summary, workload/application compute allocation, node costs, and the cluster
namespace trend from the allocation history retained by its Aggregator. Workload and application
history remain unavailable for Kubecost. Radar never mixes current data from one source with history
from another.

Cost values contain no reliable per-response currency metadata. When the selected source is tied to
the connected cluster, Radar looks for `currencyCode` in the pricing ConfigMap referenced by an
active OpenCost/Kubecost workload, or literal `DISPLAY_CURRENCY` on an active Kubecost Deployment or
StatefulSet. `DISPLAY_CURRENCY` takes precedence; conflicting or indirect values are treated as
ambiguous. A manually configured Prometheus URL skips cluster inference because it may serve another
cluster, while a selected Kubecost source still uses its connected-cluster workload evidence. If
evidence is unavailable, Radar uses USD. Override the label in Settings → Cost or
`opencostCurrency` (CLI: `--opencost-currency`; Helm: `cost.currency`). Radar labels values but does
not convert them. The Settings currency preference saves independently of the live source action,
so changing its label never requires the source probe to succeed.

### What Radar Shows

**Resource Costs** 

**Dashboard Cost Card:** Cluster hourly cost and projected monthly cost, top 5 most expensive namespaces with a horizontal bar chart. Clicking navigates to the full Cost Insights view.

**Cost Insights View (`/cost`):**
- Header: cluster hourly/monthly cost, efficiency %, idle cost projection
- Resource cost split bar: CPU / Memory / Storage percentage breakdown
- Cost trend chart with 6h/24h/7d range selector and per-namespace hover tooltips for OpenCost or retained Kubecost allocation history
- Namespace breakdown table (sortable by cost, efficiency, CPU/memory split) — click any row to expand per-workload costs on demand
- Node costs table: instance type, region, and hourly/monthly pricing per machine
- Efficiency color coding: green (50%+), amber (25–50%), red (below 25%)

### Prerequisites

One of:

1. OpenCost-compatible cost metrics scraped into Prometheus; or
2. A Kubecost 3 Aggregator in the connected cluster; or
3. An explicit central Kubecost Aggregator URL and cluster ID for a federated agent-only cluster.

Cost data is not CRD-based — no custom resources are required. Cost views appear when either path
returns usable current allocation data. Configure declarative Kubecost access with
`cost.source`, `cost.kubecost.url`, `cost.kubecost.clusterId`, and an optional Secret in the Helm
chart.

---

## Dynamic Resource Allocation (DRA)

[Dynamic Resource Allocation](https://kubernetes.io/docs/concepts/scheduling-eviction/dynamic-resource-allocation/) is Kubernetes' structured device-allocation API (GA in 1.34), replacing opaque extended-resource integers for GPUs and other accelerators. These are built-in `resource.k8s.io` APIs, not CRDs — Radar discovers them automatically when the cluster serves the group.

### What Radar Shows

**ResourceClaim Detail View:** Allocation lifecycle status (Pending → Allocated → reserved), device requests with their DeviceClass (handles v1 `exactly`/`firstAvailable` and v1beta1 request shapes), allocated driver/pool/device results, reserved-for consumers with Pod links, and per-device health conditions when drivers report them. An allocated-but-unreserved claim is flagged — long-lived, it leaks a device.

**Related Resources:** Pods show their ResourceClaims (direct and template-generated); ResourceClaims link back to their DeviceClasses and the Pods holding the reservation.

**Resource Browser:** Claims list with allocation status, device class, allocated driver, and reservation columns. ResourceSlices list the per-node device inventory each driver publishes (driver, pool, node, device count).

### Supported Kinds

| Kind | Group | Topology | Detail View | AI Summary |
|------|-------|----------|-------------|------------|
| ResourceClaim | `resource.k8s.io` (v1, v1beta2) | Relationships | Yes | Yes |
| ResourceClaimTemplate | `resource.k8s.io` (v1, v1beta2) | — | Yes | Yes |
| DeviceClass | `resource.k8s.io` (v1, v1beta2) | Relationships | Yes | Yes |
| ResourceSlice | `resource.k8s.io` (v1, v1beta2) | — | Yes | Yes |

---

## Certificate Signing Requests

[CertificateSigningRequests](https://kubernetes.io/docs/reference/access-authn-authz/certificate-signing-requests/) are how kubelets and other clients ask a signer for an X.509 certificate. This is the built-in, cluster-scoped `certificates.k8s.io/v1` API, not a CRD; Radar lists it under **Other Kubernetes APIs**. Support is read-only: Radar does not approve, deny or sign requests.

### What Radar Shows

**Status:** The table, the detail header, MCP and AI context share one reading, the one `kubectl` and client-go's `WaitForCertificate` use: **Pending approval**, **Approved, not issued** (approved, but the signer has not returned a certificate), **Issued**, **Denied** and **Failed**. Denied and Failed are final, and a certificate counts as issued only once the request is Approved. Waiting for an approver or a signer does not raise an Issue.

**Detail View:** The deciding condition's reason, message and time; the signer, usages and requested duration; the requester (username, UID, groups and extra) as the API server recorded it; the identity decoded from the PKCS#10 request (subject, organizations, DNS/IP/email/URI SANs, key and signature algorithm), labelled as what was asked for rather than what was authorized or issued; and each returned certificate (subject, SANs, issuer, serial and validity) in the same view TLS Secrets use. Missing, malformed or partly unreadable data is reported as such, never as "no certificate".

**Resource Browser:** Status, signer and requester columns.

**AI Summary:** `list_resources` reports the state with the signer as `type`; `get_resource` replaces the base64 PEM payloads with what they decode to. See [MCP](mcp.md#certificatesigningrequests).

**RBAC:** The Helm chart grants read-only `get/list/watch` on `certificatesigningrequests` together with RBAC objects: with authentication on or in cloud mode, or with `rbac.viewRBAC: true` on a no-auth install. Without it, the CertificateSigningRequest list is not shown. Radar Cloud's default tier bindings withhold it because a request records its requester's identity; see [the default read policy](cloud-rbac-baseline.md).

### Supported Kinds

| Kind | Group | Topology | Detail View | AI Summary |
|------|-------|----------|-------------|------------|
| CertificateSigningRequest | `certificates.k8s.io` (v1) | — | Yes | Yes |

---

## NVIDIA GPU Operator

The [NVIDIA GPU Operator](https://docs.nvidia.com/datacenter/cloud-native/gpu-operator/latest/) manages the GPU software stack (driver, container toolkit, device plugin, DCGM) on Kubernetes. For physical GPU inventory, sharing-mode classification, live DCGM compute and VRAM telemetry, 24h compute-quiet efficiency advisories, and NVSentinel/kubelet fault diagnosis, see the [GPUs Workspace](gpus.md), [GPU Telemetry (DCGM)](gpu-telemetry.md), and [Node Health Monitor Faults](nodes.md#health-monitor-faults).

### What Radar Shows

**ClusterPolicy Detail View:** Operator state (ready / notReady / disabled), enabled components (driver, toolkit, device plugin, DCGM exporter, GFD, MIG manager, …), and MIG strategy. NVIDIA's ClusterPolicy shares its kind name with Kyverno's — Radar disambiguates by API group everywhere.

**NVIDIADriver Detail View:** Driver rollout state, type, version, image/repository, precompiled flag, and node selector.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| ClusterPolicy | `nvidia.com/v1` | — | Yes | Yes |
| NVIDIADriver | `nvidia.com/v1alpha1` | — | Yes | Yes |

---

## Network Policies

[Network Policies](https://kubernetes.io/docs/concepts/services-networking/network-policies/) control pod-to-pod and pod-to-external traffic at the network level. Radar supports standard Kubernetes NetworkPolicy, Cilium policies, and [Calico policies](https://docs.tigera.io/calico/latest/network-policy/), showing which policies exist and which workloads they select, which workloads no policy selects, and - when Hubble reports a policy drop - what the plugin recorded and what Radar can determine from the current Kubernetes NetworkPolicies. Applicable Cilium policies are listed, but their rules are not evaluated.

### Why was this flow dropped?

With Hubble as the traffic source, expand a dropped flow in the Traffic view to see the reason the network plugin reported. For policy drops, Radar also shows the deny policy the plugin named, if any, and checks the current Kubernetes NetworkPolicies against that connection. The panel answers in that order: what the plugin recorded, what current policies say, and what Radar could not check.

Radar reads policies as they are now and says so. The plugin's deny attribution and Radar's current-policy check are separate things, and the panel keeps them apart. When missing information — the pod is gone, the flow record has no direction, you cannot read the peer's namespace — keeps Radar from completing the check, the panel explains why instead of guessing. Applicable Cilium policies are listed, but their rules are not evaluated.

The common case is a default-deny policy with nothing that allows the client. Cilium reports the drop as a policy drop but names no policy, because no rule matched. Radar's own check names the policy that isolates the pod and explains what it does.

<p align="center">
  <img src="screenshots/integrations/netpol-drop-default-deny.png" alt="Dropped flow with a default-deny NetworkPolicy named by Radar's check" width="900">
  <br><em>Hubble reports POLICY_DENIED without naming a policy. The current check lists deny-echo-ingress and explains that it has no allow rules</em>
</p>

When the plugin does name the policy — an explicit Cilium deny rule — that is the headline, shown if you have permission to read that policy. The current Kubernetes NetworkPolicy check appears under it as a note; it may find an allow, no matching allow, or an incomplete result.

<p align="center">
  <img src="screenshots/integrations/netpol-drop-cilium-attributed.png" alt="Dropped flow attributed by Hubble to a CiliumNetworkPolicy" width="900">
  <br><em>Hubble names a Cilium deny policy as the reason for the drop. The current Kubernetes NetworkPolicy check appears below it</em>
</p>

Cilium policies can allow or deny traffic on their own terms, alongside Kubernetes ones, and Radar does not evaluate their rules. So when a Cilium policy governs the pod in the flow's direction, Radar states the Kubernetes-only result as a result, lists the Cilium policy as *can't evaluate*, and does not call the connection allowed or denied.

<p align="center">
  <img src="screenshots/integrations/netpol-drop-cilium-capped.png" alt="Dropped flow where a Cilium policy caps the Kubernetes-only verdict" width="900">
  <br><em>A Cilium policy also applies. Radar shows the Kubernetes-only result and cannot determine the combined result</em>
</p>

Each policy row says what it does to this connection in plain words: *allows this traffic*, *no matching allow rule*, or *can't evaluate*. NetworkPolicies combine their allow rules, so a policy with no matching rule does not override another policy's allow; the panel shows this reminder when several policies apply and at least one has no matching allow rule.

Radar runs the current-policy check only when the plugin reports a policy drop. For other drops (an unroutable address, a malformed packet) the panel shows the reported reason and says that Radar checks NetworkPolicies only for policy drops. If the plugin reported no reason, the panel says Radar cannot tell whether a policy was involved. A policy drop over a protocol other than TCP, UDP or SCTP cannot be checked against port rules, and the panel says so.

The panel shows when the flow was seen and when the policies were checked, and refreshes every 30 seconds while the row is open. Policies may have changed since the drop: a current allow does not confirm that a new connection will succeed. What the panel does not do yet: propose the rule that would allow the traffic, or tell you whether a policy changed after the drop.

The panel shows only what you could read yourself: listing policies and reading the pod in that namespace are required, a peer pod or Namespace you cannot read is left unresolved, and a policy name reported by the plugin is withheld when you cannot list policies of that kind. In the Helm chart, the Cloud cluster-read role grants Cilium policy reads under `rbac.crdGroups.cilium` so Radar can identify the Cilium policies that apply; it still does not evaluate their rules.

### What Radar Shows

**Topology:** Kubernetes, Cilium, and Calico policy nodes appear in the topology graph with edges connecting them to the Deployments, StatefulSets, and DaemonSets they protect. Calico matching evaluates workload, namespace, and service-account selectors. Staged Calico policies use dashed edges and preview styling so they are not mistaken for enforced protection; a staged policy whose `stagedAction` is `Delete` or `Ignore` draws no edge at all, because promoting it would remove protection rather than add it.

<p align="center">
  <img src="screenshots/integrations/calico-policy-topology.png" alt="Calico policy topology" width="900">
  <br><em>Calico policy topology — enforced relationships use solid edges; staged previews use dashed edges</em>
</p>

**Dashboard Coverage Card:** The home dashboard includes a Network Policy Coverage card showing total policy count, the percentage of workloads covered by at least one enforced policy, and a count of uncovered workloads. Workloads in the Ignored Namespaces of Checks Settings (`audit.ignoredNamespaces`) are not counted, the same as their checks findings. Workloads that run with `hostNetwork: true` are not counted either: they use the node's network, where whether a network policy applies depends on the network plugin. The card shows how many workloads it left out for each reason. When staged Calico policies exist, it separately shows projected coverage if those policies were applied. That projection can be **lower** than today's coverage — a staged deletion removes the protection of the policy it names — and the bar marks the part that would be lost.

<p align="center">
  <img src="screenshots/integrations/calico-dashboard-coverage.png" alt="Network Policy Coverage Card with staged Calico coverage" width="354">
  <br><em>Dashboard coverage separates enforced protection from the projected result of applying staged policies</em>
</p>

**Policy Flow:** A NetworkPolicy's drawer starts with its pod selector and which directions it restricts, then shows one card per rule: its ports, and the Pods, namespaces and IP ranges it allows, grouped by kind. Long lists fold behind "+N more" and can be filtered and copied. The drawer shows what this one policy allows: other traffic in a restricted direction is denied unless another policy allows it.

<p align="center">
  <img src="screenshots/integrations/netpol-policy-flow.png" alt="NetworkPolicy Policy Flow: applies to app=api, restricts ingress and egress, and one inbound rule allowing app=web Pods in team=frontend namespaces and 10.0.0.0/8 except 10.0.1.0/24 on TCP 8080 and 9000-9100" width="548">
  <br><em>Policy Flow: who the policy applies to, then one card per rule</em>
</p>

**Standard NetworkPolicy Detail View:**
- Pod selector and namespace selector rules, shown the way Kubernetes applies them: a peer with both selectors is one condition (pods matching X in namespaces matching Y), not two
- Ingress and egress rules with CIDR blocks, ports, port ranges, and protocols
- Policy types as the API server applies them: a policy with no `policyTypes` isolates ingress, and egress only when it has egress rules
- Related resources showing protected workloads

**Cilium Policy Detail View:**
- Endpoint selector targeting
- Ingress/egress rules with allow and deny semantics
- Cilium-specific entity selectors (world, cluster, host)
- CIDR rules, port/protocol specifications
- Related workloads with clickable links

<p align="center">
  <img src="screenshots/integrations/netpol-cilium-renderer.png" alt="CiliumNetworkPolicy Detail" width="400">
  <br><em>CiliumNetworkPolicy Detail — endpoint selector, ingress deny from world, egress allow to cluster</em>
</p>

**Calico Policy Detail View:**
- Flow diagram for ordered ingress and egress rules, including Allow, Deny, Log, and Pass actions
- Workload, namespace, and service-account selectors
- Tier, order, policy types, pre-DNAT, apply-on-forward, and do-not-track settings
- Calico entities, CIDRs, ports, protocols, HTTP matches, and ICMP matches
- Staged action and preview styling for staged policy variants

<p align="center">
  <img src="screenshots/integrations/calico-networkpolicy-detail.png" alt="Calico NetworkPolicy detail" width="380">
  &nbsp;&nbsp;
  <img src="screenshots/integrations/calico-staged-policy-detail.png" alt="Calico staged NetworkPolicy detail" width="380">
  <br><em>Enforced and staged policy flows — staged rules are explicitly marked as evaluated but not enforced</em>
</p>

**Calico Infrastructure Detail Views:** IPPool details show CIDR, encapsulation, NAT, block size, assignment mode, and node selectors. HostEndpoints show interface, expected IP addresses, profiles, and a link to the owning Node. Tier details show order and default action, and policies link back to their Tier.

Radar recognizes both `projectcalico.org` and `crd.projectcalico.org`. A cluster
running the Calico API server serves the same stored policies under both, so each
policy appears once, identified by kind, namespace and name. The API group stays
part of resource navigation and authorization — it is what keeps Calico
`NetworkPolicy` distinct from Kubernetes `networking.k8s.io` NetworkPolicy — and
a policy is shown to anyone authorized to list it under **either** group, since
either grant is enough to read it.

### Supported Resources

| Resource | Group | Topology | Detail View | AI Summary |
|----------|-------|----------|-------------|------------|
| NetworkPolicy | `networking.k8s.io/v1` | Yes | Yes | Yes |
| CiliumNetworkPolicy | `cilium.io/v2` | Yes | Yes | Yes |
| CiliumClusterwideNetworkPolicy | `cilium.io/v2` | Yes | Yes | Yes |
| NetworkPolicy | `projectcalico.org/v3`, `crd.projectcalico.org/v1` | Yes | Yes | Yes |
| GlobalNetworkPolicy | `projectcalico.org/v3`, `crd.projectcalico.org/v1` | Yes | Yes | Yes |
| StagedNetworkPolicy | `projectcalico.org/v3`, `crd.projectcalico.org/v1` | Yes (preview) | Yes | Yes |
| StagedGlobalNetworkPolicy | `projectcalico.org/v3`, `crd.projectcalico.org/v1` | Yes (preview) | Yes | Yes |
| StagedKubernetesNetworkPolicy | `projectcalico.org/v3`, `crd.projectcalico.org/v1` | Yes (preview) | Yes | Yes |
| IPPool | `projectcalico.org/v3`, `crd.projectcalico.org/v1` | No | Yes | Yes |
| HostEndpoint | `projectcalico.org/v3`, `crd.projectcalico.org/v1` | No | Yes | Yes |
| Tier | `projectcalico.org/v3`, `crd.projectcalico.org/v1` | No | Yes | Yes |

### Calico Coverage Limits

Radar statically evaluates Calico selectors against workload pod templates and the Namespace and ServiceAccount objects it can read. The result describes declared policy coverage, not live CNI enforcement or packet-level behavior. Missing labels or RBAC-restricted resources can prevent a relationship from being inferred, and staged policies are never included in enforced coverage. The projected "if staged" figure assumes every staged policy is promoted at once; it is a projection of the declared rules, not a simulation of what the data plane would do.

---

## MetalLB

[MetalLB](https://metallb.io/) (`metallb.io`) gives LoadBalancer Services an address from an IPAddressPool and announces it from the cluster's nodes, over layer 2 (ARP/NDP) or BGP. It reads its objects only from its own namespace (usually `metallb-system`); its admission webhook refuses them anywhere else.

### What Radar Shows

**IPAddressPool:** status, address ranges, auto assign (when off, only Services that request the pool get its addresses), avoid buggy IPs, assigned and available addresses per IP family, and service allocation (priority, namespaces and selectors). Counts are addresses, not Services: Services can share an address. A Service records the pool its address came from in the `metallb.io/ip-allocated-from-pool` annotation.

**L2Advertisement / BGPAdvertisement:** the pools announced, by name (linked) or selector, and "All pools" when neither is set; the nodes allowed to announce; interfaces (L2); peers (linked), communities, local preference, AS-path prepend and aggregation lengths (BGP); Service selectors. Selectors in one list are ORed.

**BGPPeer:** peer address or unnumbered interface, port, peer ASN (or the dynamic ASN mode), local ASN, source address, router ID, VRF, BFD profile, eBGP multi-hop, graceful restart, timers and node selectors. A password set inline in `spec.password` is shown as "Set inline (not shown)"; a password Secret is named, never read.

**ConfigurationState:** whether a MetalLB component accepted the configuration. The controller writes one (`controller`) and each speaker one per node (`speaker-<node>`), labelled `metallb.io/component-type` and `metallb.io/node-name`. The drawer shows the component, links the node and lists the errors.

All five kinds have curated table columns, which keep the fields of MetalLB's own printer columns. Status reads:

| Kind | Status | Source |
|---|---|---|
| IPAddressPool | Available | `status` counters with addresses free in each family the pool has |
| IPAddressPool | Exhausted, IPv4 exhausted, IPv6 exhausted | No available addresses, in every family or in one of a dual-stack pool's. A new Service that can only use the pool stays pending |
| IPAddressPool | No addresses | Every counter is zero. The controller reports this for a pool it has not loaded, for example after rejecting the configuration |
| IPAddressPool | Not reported | No `status`: MetalLB before 0.15, or a pool the controller has not reconciled |
| ConfigurationState | Valid, Invalid, Unknown | `status.result` |
| ConfigurationState | Not reported | No `status.result` yet |

MetalLB reports the largest 64-bit count for an IPv6 range with 62 or more host bits; Radar shows any count beyond 2^53 as unlimited. Advertisements and peers are configuration and carry no status. None of these views show whether a BGP session is established or an address is reachable.

**Related Resources:** a LoadBalancer Service that has an address links to the pool MetalLB took it from, and the pool lists its Services. The Service names only the pool, not its namespace, so neither direction links while two pools share a name or Radar hasn't read every pool. An advertisement links to the pools it names or selects, or to every pool when it does neither; a BGPAdvertisement also links to its peers, or to every peer when it names none. These links are configuration, not proof of announcement. They are not drawn in the Topology graph.

**Service:** a LoadBalancer Service shows the pool it requests (`metallb.io/address-pool`, or the older `metallb.universe.tf` name), the pool its address came from, and the nodes that announce it, read from ServiceL2Status and ServiceBGPStatus. For layer 2 that is the node receiving the address's traffic, with its interfaces. For BGP it is every node configured to advertise the address, with the peers; MetalLB doesn't report whether those sessions are up. "MetalLB hasn't reported a node for this Service" appears only when both kinds were read. The statuses are read per Service when its page is open (`GET /api/services/{namespace}/{name}/metallb-announcements`), and Radar doesn't watch them on its own, since there is one per Service and node; opening either kind's list does. They live in MetalLB's namespace, so the caller needs their own `list` permission on them there; without it the section says so. When Radar itself can't list them cluster-wide, it lists them in the namespaces of the pools it can read.

**Issues (pending Service):** a LoadBalancer Service without an address for 5 minutes is a `LoadBalancer pending` issue. With MetalLB, it says that the requested pool doesn't exist, has no free addresses, or has none in the IP family the Service needs; or, when the Service requests no pool, that every pool that assigns addresses automatically is full, that none does, or that MetalLB has no pools. Each of these needs every pool to be read and its counters reported; otherwise the issue only points to the Service's events and MetalLB's controller logs. So does a Service that requests a specific address, or an automatic pool reserved with `serviceAllocation` that still has free addresses. A caller without access to the pool's namespace, or without cluster-wide `list` on pools when the answer rests on all of them, gets that same plain form. A Service with a `loadBalancerClass` and no MetalLB annotation keeps the general advice, because Radar doesn't know which class MetalLB serves.

**Issues (configuration):** a ConfigurationState whose result is `Invalid` produces a warning, `MetalLBConfigurationInvalid`, quoting the component's errors. Invalid means a reconciler could not parse the configuration; the component keeps the last configuration it accepted. Failures that are not parse errors leave the result Valid, so Valid does not prove addresses are announced. Every speaker parses the same objects, so one bad object makes them all Invalid: states with the same errors in the same namespace produce one Issue, on the controller's state when it shares them and otherwise on the first speaker's by name, and the message counts the others. A speaker that alone rejects a node-scoped object (a BGPPeer or BGPAdvertisement whose node selector matches only some nodes) reports different errors and gets its own Issue. The reconcilers rewrite the condition time on every pass, so the onset is unknown.

**MCP:** list summaries carry each pool's status, addresses, counters and "Requested only" when auto assign is off; each advertisement's mode and pools; each peer's address, iBGP/eBGP and ASNs (never the password); and each ConfigurationState's result, component and node.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| IPAddressPool | `metallb.io/v1beta1` | — | Yes | Yes |
| L2Advertisement | `metallb.io/v1beta1` | — | Yes | Yes |
| BGPAdvertisement | `metallb.io/v1beta1` | — | Yes | Yes |
| BGPPeer | `metallb.io/v1beta2`, `v1beta1` | — | Yes | Yes |
| ConfigurationState | `metallb.io/v1beta1` | — | Yes | Yes |

**Helm:** `rbac.crdGroups.metallb` (default on) grants read on these resources and on ServiceL2Status and ServiceBGPStatus only. BGPPeers can hold the session password inline, so the chart reads them only when it also reads Secrets (`rbac.secrets`, `rbac.helm`, authentication enabled, or cloud mode, and never with `rbac.secretAccess: none`), like VictoriaMetrics; otherwise the BGPPeer list is not collected. BFD profiles and communities are not read. Radar Cloud's default integration-read role grants pools, advertisements, ConfigurationStates and the ServiceL2Status / ServiceBGPStatus reports, and withholds BGPPeers because `spec.password` can hold the session password inline; see [the default read policy](cloud-rbac-baseline.md).

**Access:** with authentication, BGPPeers are one of the kinds Radar checks per user, like Secrets: seeing `metallb-system` is not enough to list, open, count or search them; the caller needs their own `list` (or `get`) on BGPPeers there. See [Authentication](authentication.md).

Checked against MetalLB v0.16.2 (native mode) on kind: an exhausted pool with a pending Service, a dual-stack pool with auto assign off and service allocation, advertisements by name, by selector and for every pool, a peer with an inline password, and a peer naming a missing password Secret, which made the speaker's ConfigurationState Invalid while the controller's stayed Valid.

Not covered: the Topology graph, BFDProfile and Community views, and FRR-K8s configuration.

---

## Multus (secondary networks)

[Multus](https://github.com/k8snetworkplumbingwg/multus-cni) attaches extra network interfaces to a Pod. The Pod records what it asked for in the `k8s.v1.cni.cncf.io/networks` annotation and what Multus attached in `k8s.v1.cni.cncf.io/network-status`. OpenShift uses the same annotations for its secondary networks.

### What Radar Shows

**Detail View:** A Pod's **Secondary Networks** section lists each attachment with its interface, every IP address (so a dual-stack attachment shows both), MAC address and a default-network marker. Each row is labelled **Reported** when the `network-status` annotation lists it, **Requested only** when it does not, and a reported attachment that nothing requested says so. A definition name links to its `NetworkAttachmentDefinition` when Radar can read it; otherwise the row says the definition was not found, that you lack permission to read it, or that it could not be checked.

The `networks` annotation may be a comma-separated list (`name`, `namespace/name`, `name@interface`) or a JSON list. A definition attached more than once appears once per attachment. A name without a namespace is read as the Pod's namespace. An annotation Radar cannot read is shown with the reason and its raw value, never as "no networks". The section does not appear for a Pod that only has its default network, which is every Pod on some clusters.

Requested is not attached, and a reported interface does not show that the Pod can reach anything on that network.

**Helm:** `rbac.crdGroups.multus` (default on) grants read on `network-attachment-definitions` in `k8s.cni.cncf.io`, and nothing else in that group.

Topology, Issues, MCP summaries and `MultiNetworkPolicy` are not covered.

### Supported CRDs

| CRD | Group | Topology | Detail View | AI Summary |
|-----|-------|----------|-------------|------------|
| NetworkAttachmentDefinition | `k8s.cni.cncf.io/v1` | No | Generic, linked from the Pod | — |

---

## GPU, Batch & Inference Ecosystem

Radar supports GPU scheduling, distributed training, and inference-serving CRDs with **status badges, smart table columns, status filters, and sidebar grouping** across every kind below, plus native detail views, Issues, Topology, and REST/MCP context for **Kueue**, **KubeRay**, **KServe**, and **JobSet**:

- **Kueue** (`ClusterQueue`, `LocalQueue`, `Workload`, `ResourceFlavor`, `AdmissionCheck`, plus Cluster Autoscaler `ProvisioningRequest`): native detail views for admission paths, quota accounting, and policy; pending queue position via the visibility API; Issues and Timeline admission history; reviewed **Stop / Resume** actions; and `/capacity` integration for awaiting-admission rollups and `ResourceFlavor` nominal quota vs observed node capacity ([Capacity](capacity.md#overview)).
- **KServe** (`InferenceService`, `LLMInferenceService`): native detail drawers, tiered root-cause Issues, and bounded REST/MCP serving context for `v1beta1` `InferenceService`.
- **KubeRay** (`RayCluster`, `RayJob`, `RayService`): native detail views, owned-Pod **Logs** tab on `RayCluster`, active/pending revision inspection on `RayService`, and REST/MCP serving context.
- **JobSet** (`v1alpha2`): typed definition and lifecycle detail, contextual execution drilldown across controller-owned member Jobs (Pods, comparison table, logs, and activity), Topology (`JobSet → member Job → Pod`), Kueue admission cards, and REST/MCP execution context.
- Other scheduling, batch, and model-serving kinds below use the standard spec/status renderer with curated columns, status badges, and API-group disambiguation.

For hardware-level GPU inventory, utilization, and runtime telemetry across these workloads, see:

- **[GPUs Workspace (`docs/gpus.md`)](gpus.md)** — unit-honest accelerator inventory across exclusive GPUs, MIG slices, time-slicing, MPS, HAMi, DRA, and non-GPU accelerators (Neuron, TPU, Gaudi), plus reviewed GPU node Cordon/Uncordon/Drain and Kueue Stop/Resume actions.
- **[GPU Telemetry (`docs/gpu-telemetry.md`)](gpu-telemetry.md)** — live DCGM compute & VRAM metrics (dual-schema OpenMetrics + legacy), 24h compute-quiet efficiency advisories (enabled by default), and MCP `include=gpu,gpu-advisory`.
- **[LLM Serving Metrics (`docs/workload-metrics.md`)](workload-metrics.md#llm-serving-metrics-vllm--sglang)** — vLLM and SGLang KV/token cache occupancy, waiting queues, and TTFT p50/p95 on the Workload **Metrics** tab.
- **[Node Health Monitor Faults (`docs/nodes.md`)](nodes.md#health-monitor-faults)** — NVSentinel, EKS, AKS, and kubelet `ResourceHealthStatus` per-device faults.

The CRD views below report Kubernetes resource state and admission/execution relationships rather than simulating a scheduler: Kueue's request-based quota accounting remains distinct from observed hardware capacity ([compared side-by-side in Capacity](capacity.md#overview)) and from measured DCGM utilization ([GPU Telemetry](gpu-telemetry.md)), and JobSet's current CPU/memory observations remain separate from declared extended-resource requests.

### Kueue + Cluster Autoscaler

| Resource | Group | Status source |
|----------|-------|---------------|
| ClusterQueue | `kueue.x-k8s.io` (v1beta2, v1beta1) | `Active` condition |
| LocalQueue | `kueue.x-k8s.io` | `Active` condition |
| Workload | `kueue.x-k8s.io` | Admitted / Evicted / Preempted / Finished conditions |
| ResourceFlavor | `kueue.x-k8s.io` | — |
| AdmissionCheck | `kueue.x-k8s.io` | `Active` condition |
| ProvisioningRequest | `autoscaling.x-k8s.io` (v1, v1beta1) | Provisioned / Failed / CapacityRevoked / BookingExpired conditions |

Workload detail shows PodSet counts and controller-evaluated resource requests,
quota reservations and assigned flavors, admission-check states and messages,
and conditions. Reservation is distinguished from admission; resource totals are
requests, not measured usage.

Its **admission path** connects the owner, submission LocalQueue, its current
ClusterQueue, reservation ClusterQueue and assigned ResourceFlavors. Missing,
replaced and unreadable objects are distinguished. Per-flavor rejection reasons
are one controller report, not attempt order or history; unrecognized text stays
verbatim. Remote cluster names are reported without following them.

LocalQueue and ClusterQueue detail separate Active state and freshness from
configured stop policy. Pending/reserving/admitted counts are not additive;
quota is requested capacity, not utilization or available hardware. Per-flavor
rows compare reservations, admitted usage, nominal quota and borrowing/lending
limits. Both v1beta1 and v1beta2 queue shapes are supported. Related flavors, AdmissionChecks and
cohort peers are read as the viewer; Cohort objects are not read. A LocalQueue
also shows namespace eligibility. Denied or incomplete reads never prove an
object missing. An intentionally stopped parent softens a LocalQueue's alert
only when fresh evidence establishes that the stop is its sole cause; table
status retains the LocalQueue's own report.

#### Workloads in a queue

Queue detail lists and filters member Workloads by admission state. A
ClusterQueue row distinguishes submission through a LocalQueue's **current**
target from the Workload's recorded reservation; these can name different queues.
Finished and deleting Workloads remain listed while retained, so Radar's member
counts can differ from Kueue's live counts. List order is not admission order.

Workloads and LocalQueues require exact per-kind list access in each namespace.
Unread namespaces and unresolved submission membership are disclosed, with
counts shown as lower bounds. A denied Workload read can still leave readable
LocalQueues and their controller counts. Empty means confirmed empty only with
complete, unnarrowed coverage and no unresolved submission membership.

AdmissionCheck detail distinguishes controller readiness from a Workload's check
result and links the built-in provisioning configuration. ProvisioningRequest
detail shows native outcomes, reasons, requested Pod counts and PodTemplate
references, without treating provisioning as proof of running Pods. Both supported
AdmissionCheck versions and ProvisioningRequest v1/v1beta1 have native detail.
Workloads with admission checks also list currently retained, controller-owned
ProvisioningRequests from the same namespace and cluster, with explicit lookup
errors and bounded results. Requests may be cleaned up after completion or
eviction; an empty list is not evidence that no request was made. The Workload's
check message remains the primary explanation, and requests are not assigned to
individual checks by parsing their names.

#### Admission state classification

Job, JobSet and RayJob admission cards distinguish lifecycle, waiting blockers,
withdrawal and disruption using the Workload's own status. The Workload table
and detail retain native condition headlines, which can differ from the card.
REST AI detail and MCP `get_resource` include the same bounded admission context
for v1beta2 and v1beta1 Workloads, with explicit truncation markers.

This is a controller report, not a causal diagnosis: named queues and checks
are not independently verified by the classification. Flavor fit describes only
Kueue's last attempt. Stale evidence is marked; an absent stale marker does not
confirm freshness, and transition times do not date scheduling attempts.
Older Kueue wording is best-effort; unrecognized reasons remain visible.
Radar does not infer fairness, Pod placement, physical capacity or runtime health.

#### Kueue in Issues

Issues surfaces actionable admission blockers, Kueue-stopped runs and broken
queue configuration. Waiting for quota, preemption, checks or backoff, deliberate
pauses, stale reports and uncertain flavor fit remain admission context.
Pending or having no Pods alone is never an Issue. New configuration gets a
short grace period; recovered queues suppress outdated blocked reports.

Findings follow the run's controller chain; queue incidents group affected runs.
Links follow the viewer's access. Broken-queue checks require
ClusterQueue list permission; missing access or collection appears as unchecked
coverage on affected resource pages and counts, rather than a healthy answer.
ClusterQueue findings appear only in views not narrowed to namespaces.

`diagnose` on Job, JobSet, RayJob or Kueue Workload returns cached context,
related Issues and resource events, with relationships answered as
`get_resource` answers them. It collects no Pods, runtime logs or metrics.
Follow Workload references for admission and Pods for
runtime diagnosis. An empty Issues list does not establish runtime health;
undecided Workloads, unrecognized reasons and MultiKueue handoff are not covered.

**Admission history.** A queued root's Timeline includes controller-owned
Workloads and their ProvisioningRequests by owner UID. It records observed
admission, check, reservation, requeue and configuration changes, suppressing
counter-only and quantity-only retry noise. It cannot reconstruct unwatched
transitions or deleted provisioning attempts. Initial rows marked "from metadata"
date only the last status transition, not its current reason or message.

Coverage says when observation started late, retention removed rows, ownership
records expired, or access/collection withheld related kinds. A gap never asserts
that a hidden resource exists; an empty Timeline is not proof nothing happened.
History belongs to the root workload; queue-scoped history is not provided.

#### Pending position (Kueue's visibility API)

When Kueue's visibility API is installed, pending Workload detail and admission
cards show its reported LocalQueue and ClusterQueue positions with the read time.
REST/MCP context carries the result on the Workload, not its parent Job.
This is snapshot ordering, not promised admission order or a start time.

The read runs as the viewer and requires `get localqueues/pendingworkloads` in
`visibility.kueue.x-k8s.io` in that namespace; without authentication it uses
Radar's identity. Access failures and unavailable APIs are shown explicitly.
An unlisted Workload is not proven absent from the queue; a capped result leaves
position unknown. Other namespaces contribute only to the ahead count, never
names. Radar never derives position from timestamps or resource list order.

#### Stop and Resume a Workload

A Kueue Workload's page — and any Kueue-backed row in `/gpus/workloads` — offers **Stop** while it is active and **Resume** while
it is stopped, as `kueuectl stop workload` and `kueuectl resume workload` do:
the only write is `spec.active` (`false` to stop, `true` to resume) on the
Workload. Kueue then evicts an admitted Workload and suspends its Job, and keeps
it out of the queue until it is resumed. Radar never suspends the Job itself.
An omitted `spec.active` reads as active, Kueue's default.

Both are reviewed actions (`kueue.x-k8s.io/Workload/stop` and `/resume`, see
[Resource Actions](resource-actions.md)): the preview shows the change and the
write is bound to the Workload the user reviewed. The button appears only when
the caller may `get` and `patch` that Workload, and not on a finished or
deleting Workload; Radar refuses both actions on one, including when it
finishes after the preview.

#### Capacity integration

On clusters with Kueue installed, `/capacity` surfaces both **Kueue admission** (workloads actively awaiting admission, blocked/on-hold workloads, and admitted workloads with pending Pods) and **Kueue ResourceFlavor vs node capacity** (comparing each `ResourceFlavor`'s ClusterQueue nominal quota against the observed `status.allocatable` of label-matched nodes, highlighting overlapping flavor selectors and undeclared permanent node taints). See [Capacity Overview](capacity.md#overview).

### KubeRay

| Resource | Group | Status source |
|----------|-------|---------------|
| RayCluster | `ray.io/v1` | head/worker readiness, suspension and native runtime detail |
| RayJob | `ray.io/v1` | application/controller lifecycle, submission and runtime detail, Kueue admission |
| RayService | `ray.io/v1` | lifecycle conditions; native serving and revision detail |
| RayCronJob | `ray.io/v1` | suspend |

RayCluster detail separates head readiness from ready, running and desired worker
Pod counts. Worker-group sizing and autoscaling are declared configuration; they
do not imply per-group health. The OSS host provides a bounded Pod list filtered
by the current RayCluster controller UID, with head/group selection and ordinary
Pod navigation. Controller-reported counts use Ray labels and may differ from
that owned-Pod list. Missing access, cache warming and recreated roots are explicit;
no RayCluster-wide log stream or lifecycle actions are added.

The RayCluster **Logs** tab uses current owner-UID-matched Pods, with per-Pod
Runtime Pods buttons. It opens the least healthy Pod, selecting an unfinished
regular init container for a Pending or Failed Pod when identifiable, otherwise
an application container. Native sidecars are not selected first.

Each Pod list is capped at 200; narrow to the head or a worker group to reach
others. Unreadable owned lists fall back to recorded Pods with an explanation;
older Radars show an upgrade note. Logs are container output, not Ray session
files under `/tmp/ray`, and deleted Pods have no retrievable logs. Already loaded
lines may remain visible. RayClusters served before `ray.io/v1` use generic logs.

RayJob detail separates the controller lifecycle from the last reported application
state, with links to the runtime RayCluster and a UID-verified submitter Job for
Pods and logs. Submission modes, retries, deadlines and declared cleanup policy
remain distinct from observed execution. Externally managed jobs do not resolve
reported runtime names against the local cluster. Kueue-managed RayJobs show
admission separately; admission does not establish that the application is running.

RayService detail separates proxy readiness, rollout and suspension from active/pending
runtime revisions. It shows native Serve application/deployment states and messages,
with reported target capacity and configured route weights kept distinct from measured
traffic. Missing application snapshots are unreported, including during `NewCluster`
upgrades; they do not establish an outage. Lifecycle badges use controller conditions,
not the deprecated `serviceStatus` field as proof of readiness. Positive readiness and rollout freshness compare
the root observed generation because KubeRay does not restamp unchanged conditions.
Suspension and failure observations remain visible when reconciliation retains an
earlier generation.

The OSS host reads at most the two named RayClusters and shows their directly observed
conditions only after checking their controller owner against the RayService UID.
Unreadable, missing and mismatched children are explicit. Embedded RayCluster status is
not treated as live runtime evidence. Revision links navigate to the exact `ray.io`
resource; this does not add a Ray topology adapter or generated-Service inventory.

For an exact `ray.io/v1` RayService, REST AI detail and MCP `get_resource`
include `resourceContext.serving.rayService` with named active/pending revisions, native
observed generation (compare with `resource.metadata.generation`), requested suspension, declared upgrade strategy, reported percentages, and up to eight name-sorted
Serve application states per revision (with explicit truncation). Readiness,
upgrade/rollback, and suspension conditions remain independent in the existing
`statusSummary`: a healthy active service can coexist with a failing pending revision. Requested suspension is
separate from controller acknowledgement. Embedded RayCluster conditions are
deliberately excluded: changes to them alone
do not trigger RayService status writes. Missing percentages stay absent (normal
for non-incremental upgrades) and explicit zero stays zero. Traffic percentages
represent configured route weights, not measured requests.

The projection follows KubeRay v1.7.0 and performs no child reads. It does not use
deprecated state fallbacks or infer health from cluster names. Ready means proxy
endpoints exist, not that every application is healthy; inspect the native app
states and, when truncated, the full resource. During `NewCluster` upgrades,
KubeRay clears the active application map while reconciling the pending revision;
absence is not proof of an outage. Application messages, deployment
status and the cross-revision endpoint count remain on the resource. Suspension
tears down owned resources; resume creates new clusters.

The [KubeRay controller lane](../scripts/kuberay-demo/README.md)
checks a real healthy active revision and failed pending revision through REST
and MCP; incremental Gateway traffic shifting is outside that lane's proof.

### KServe

| Resource | Group | Status source | Detail View |
|----------|-------|---------------|-------------|
| InferenceService | `serving.kserve.io/v1beta1` | Ready condition + modelStatus.transitionStatus | Native |
| LLMInferenceService | `serving.kserve.io` (v1alpha2, v1alpha1) | Ready / tiered root-cause conditions | Native |
| ServingRuntime / ClusterServingRuntime | `serving.kserve.io/v1alpha1` | spec.disabled | Generic |
| InferenceGraph | `serving.kserve.io/v1alpha1` | Ready condition | Generic |
| TrainedModel | `serving.kserve.io/v1alpha1` | Ready condition | Generic |

**InferenceService detail (`serving.kserve.io/v1beta1`):** surfaces deployment
mode, predictor model state (`BlockedByFailedLoad` / `InvalidSpec` alerts and
the `lastFailureInfo` retention caveat), Knative revisions and declared traffic
splits, Standard-mode canaries, status-only links to `ServingRuntime` /
`ClusterServingRuntime` (falling back to plain text for declared runtime names),
and ModelMesh isolation. Because KServe copies `status.observedGeneration` from
the last reconciled child Deployment or Knative Service rather than the
`InferenceService`'s own `metadata.generation`, Radar never compares them as
staleness.

**LLMInferenceService detail (`serving.kserve.io/v1alpha1`, `v1alpha2`):**
surfaces the served model, disaggregated decode/prefill replica counts,
plain-word parallelism, links to controller-managed router `Gateway`s,
`HTTPRoute`s, and `InferencePool`s (`inference.networking.k8s.io`), and neutral
informational conditions (`PerModelPathsDropped`, `DisaggregatedSetUsed`,
`ModelExpressReady`).

**Issues:** `InferenceService` (`v1beta1`) checks `PredictorReady`,
`TransformerReady`, `ExplainerReady`, and `CanaryPredictorReady` in addition to
default conditions, stays exempt from stale-`observedGeneration` suppression,
and stays quiet when intentionally stopped (`serving.kserve.io/stop: "true"`
with `Stopped=True`). `LLMInferenceService` selects the most specific
root-cause failing condition (`PresetsCombined` first, then leaf workload,
scaling, tokenizer, evictor, scheduler, and router conditions, then aggregates),
filters `WVAUnsupported`, and stays quiet on intentional stops.

**REST & MCP context:** For `serving.kserve.io/v1beta1` InferenceServices, REST
AI detail and MCP `get_resource` include a bounded serving summary: reported
mode/runtime names, predictor model transitions and failure evidence, Knative
revisions and configured traffic, and Standard-mode canaries. Absent facts
remain unreported, not healthy or zero. A Ready root can still report a
non-ready transformer. Per-field notes explain writer-specific limits beside
the relevant raw fields; their reference release is not a detected controller
version. Model state and failure history can outlive a rollout; configured
traffic and ready-copy counts do not prove what serves — confirm with Pod,
route, and request evidence. This reads only the root (runtime names are
unverified selections); ModelMesh gets only mode/runtime names, and
`LLMInferenceService` and list/search summaries are excluded from the MCP
serving summary. Raw spec/status remains available. Standard-mode status has
live v0.20.0 proof; Knative traffic and serving-old/failing-new cases use
writer-derived fixtures, not live proof.

For vLLM (`vllm:*`, `kserve_vllm:*`) and SGLang (`sglang:*`) serving metrics on
the underlying workload's **Metrics** tab, see
[LLM serving metrics](workload-metrics.md#llm-serving-metrics-vllm--sglang).

### Gateway API Inference Extension

| Resource | Group | Status source |
|----------|-------|---------------|
| InferencePool | `inference.networking.k8s.io/v1` and `inference.networking.x-k8s.io/v1alpha2` | per-parent Accepted + ResolvedRefs |
| InferenceObjective | `llm-d.ai/v1alpha2` and `inference.networking.x-k8s.io/v1alpha2` | Accepted / Ready condition |

### Batch: LeaderWorkerSet, JobSet, Volcano, Kubeflow Training

| Resource | Group | Status source | Topology |
|----------|-------|---------------|----------|
| LeaderWorkerSet | `leaderworkerset.x-k8s.io/v1` | Available / Progressing conditions | No |
| JobSet | `jobset.x-k8s.io/v1alpha2` | Root terminal state, conditions and reported child counts | Yes: JobSet → member Job → Pod |
| Job (Volcano) | `batch.volcano.sh/v1alpha1` | state.phase — disambiguated from batch/v1 Jobs by group | No |
| Queue (Volcano) | `scheduling.volcano.sh/v1beta1` | state (Open/Closed) | No |
| PodGroup (Volcano) | `scheduling.volcano.sh/v1beta1` | phase + Unschedulable condition | No |
| JobFlow / JobTemplate | `flow.volcano.sh/v1alpha1` | state.phase / — | No |
| Queue (KAI) | `scheduling.run.ai/v2` | Orphan / OverQuota conditions + allocation | No |
| PodGroup (KAI) | `scheduling.run.ai/v2alpha2` | phase + scheduling conditions | No |
| PyTorchJob / TFJob | `kubeflow.org/v1` | JobCondition pattern | No |
| MPIJob | `kubeflow.org` (v1, v2beta1) | JobCondition pattern | No |
| TrainJob | `trainer.kubeflow.org/v1alpha1` | Complete / Failed / Suspended conditions + active child jobs | No |

"No" means no dedicated nodes: a kind appears only when something already drawn owns it.

For `jobset.x-k8s.io/v1alpha2` JobSets, REST AI detail and MCP `get_resource`
include `resourceContext.execution`: root lifecycle and outcome, controller evidence,
requested suspension, and JobSet-specific role, child-Job, and recreation counts.
Missing observations remain distinct from zero. Activity does not guarantee running
Pods, and a suspension request does not prove observed suspension or its cause.
Root outcomes require root evidence; child failures alone are not terminal.
Native spec/status remain available. Generic JobSet `diagnose` returns this cached
context, related Issues and resource events; it does not collect runtime logs or
metrics, infer admission causes, or replace the JobSet→Job→Pod ownership chain.

Job and JobSet drawer and fullscreen details connect the root to exact
controller-owned Kueue Workloads, showing each admission decision, native reason, queues, checks, and
disruption evidence independently of execution. The lookup preserves multiple
records, reports unavailable observations explicitly, and permission-filters
resource links. Ordinary Jobs without Kueue hints or observed admission evidence
remain quiet. It does not infer admission from suspension or local Job absence.

JobSet detail also provides controller-owned member Jobs with role, index, group,
and restart-attempt metadata. Select a Job to inspect its Pods and logs, or follow
its backlink to the owning JobSet. Member and Pod lists show their limits explicitly;
missing children do not imply success, and unreadable data is reported as unavailable.
The Overview also composes typed root lifecycle, per-role observations, dependencies,
completion/restart policies, and controller conditions alongside member investigation.
The member comparison table filters roles, names, and states across all retained Jobs,
with current CPU/memory usage and explicit reporting coverage. Whole-JobSet totals
include members outside the displayed window; missing or stale samples are not zeros.
Extended-resource requests are declared demand, not GPU/TPU utilization. Logs can be
scoped to one Job (live) or a role/all current members (bounded snapshots with source
attribution and read failures). Historical goodput and archived logs are not collected.

**Topology:** the resources view draws JobSets, including roots with no Jobs,
and their exact controller-owned member Jobs and Pods. Status uses the same
root lifecycle as detail; child failures alone do not make the root failed.
Declared Job counts can exceed created members. Only v1alpha2 is interpreted;
other served versions show unknown status and a warning without member links.

With Jobs hidden, current member Pods attach to the JobSet. Pods from earlier
same-named Jobs stay separate. The JobSet Topology tab shows at most 24 members,
favoring failed and active Jobs, and clicking a member opens its Overview.
Traffic, scheduling and dependency edges are not provided.

Volcano Job, the Volcano/KAI Queues and PodGroups, and KAITO Workspaces share kind names with other resources — Radar disambiguates by API group in tables, filters, and status badges.

### Model serving operators: KAITO, NVIDIA NIM, AMD

| Resource | Group | Status source |
|----------|-------|---------------|
| Workspace (KAITO) | `kaito.sh` (v1beta1) | ResourceReady / InferenceReady / WorkspaceSucceeded conditions |
| RAGEngine (KAITO) | `kaito.sh` (v1beta1, v1alpha1) | ResourceReady / ServiceReady conditions |
| NIMService / NIMCache / NIMPipeline | `apps.nvidia.com/v1alpha1` | status.state |
| DeviceConfig (AMD GPU Operator) | `amd.com/v1alpha1` | Ready condition + component DaemonSet rollout counts |

---

## Agent runtimes: Agent Sandbox, Agent Substrate and kagent

Radar reads three projects that run AI agents on Kubernetes. [Agent Sandbox](https://github.com/kubernetes-sigs/agent-sandbox) gives each agent a sandboxed Pod. [Agent Substrate](https://github.com/agent-substrate/substrate) runs many mostly idle agents on a small pool of warm worker Pods. [kagent](https://github.com/kagent-dev/kagent) defines agents, models and MCP tools on top of Agent Substrate. Radar gives each runtime a workspace with status, Issues and an Overview for its main kinds.

| Resource | Group | Status source |
|----------|-------|---------------|
| Sandbox | `agents.x-k8s.io` (v1beta1) | `Ready` condition and its reason; `Suspended` while `spec.operatingMode` is Suspended |
| SandboxClaim | `extensions.agents.x-k8s.io` (v1beta1) | `Ready` condition and its reason |
| SandboxWarmPool | `extensions.agents.x-k8s.io` (v1beta1) | ready versus desired sandboxes; `observedGeneration` |
| SandboxTemplate | `extensions.agents.x-k8s.io` (v1beta1) | — |
| WorkerPool | `ate.dev` (v1) | per-class `Resolved` condition in `status.sandboxClasses[]`; ready versus desired workers |
| SandboxConfig, CSIDriverConfig | `ate.dev` (v1, cluster-scoped) | — (printer columns) |

**Ready=False is not always a failure.** Agent Sandbox reports every non-running state as `Ready=False`, so Radar reads the reason, in the controller's own order (reconcile errors first, then the suspension, then Pod state). One reading in `pkg/health` serves Issues and AI summaries; the UI mirrors it, and `pkg/health/testdata/agent_sandbox.json` pins both:

- **Settled** (neutral, never an Issue): Suspended once the `Suspended` condition says the Pod is gone, Expired (`SandboxExpired`, a claim's `ClaimExpired`), Finished (`PodSucceeded`).
- **In progress** (amber): Suspending (`SandboxSuspended` while the Pod still terminates), Provisioning (`DependenciesNotReady`, a claim's `SandboxNotReady` and `SandboxCreatePending`), Binding (`AdoptionConflict`), Terminating, the scheduler's reason when `PodScheduled` is False (orange), and Updating when the condition was recorded for an older generation. These raise no Issue for 30 minutes; one that lasts longer is reported, because a sandbox whose Pod or Service is never created has no other finding to fall back on. The clock starts at the resume when the `Suspended` condition records one, since Kubernetes keeps Ready's transition time across a reason change. A suspension has no reliable start time, so Suspending never raises an Issue of its own; a Pod that never terminates is reported as a stuck deletion.
- **Attention** (amber, a warning Issue): `ReconcilerError` (the controller retries it), and **Suspension blocked** (Issue reason `PodNotOwned`) when a suspension is refused because the Pod the controller tracks for the Sandbox is not owned by it. Ready keeps its ordinary suspension reason then, so Radar reads the refusal from the `Suspended` condition, adds what unblocks it (check who owns that Pod, the one its `agents.x-k8s.io/pod-name` annotation names or else the one with its own name, before removing it; or recreate the Sandbox under another name), and reports it at once: nothing is being torn down, so waiting changes nothing.
- **Failed** (red, a critical Issue): a hard container failure the controller names in its message (`ImagePullBackOff`, `CrashLoopBackOff` and the like), `PodFailed`, `InvalidConfiguration`, `MultiplePods`, or a claim forwarding its Sandbox's failure.
- **A claim that can't bind** (a warning Issue): the claim's own errors, `WarmPoolNotFound`, `TemplateNotFound`, `InvalidMetadata`, `EnvVarsInjectionRejected`, `VolumeClaimTemplatesError` and `SandboxMissing`. Fixing the claim binds it; a `SandboxMissing` claim is deleted and created again.

A claim forwards its Sandbox's reason; an in-progress or settled forwarded reason is left for the Sandbox to report, so it raises no Issue on the claim.

**WorkerPool.** Its only condition, `Resolved`, sits per sandbox class in `status.sandboxClasses[]`, where Radar's generic condition handling never looks. A class that does not resolve to a usable SandboxConfig (`SandboxConfigNotFound`, `SandboxConfigDeleting`, `SandboxClassMismatch`, `DefaultConfigNotFound`) can cause a pool Issue, since Substrate keeps ready workers running on the last resolved config but cannot start new ones. The pool gets one configuration Issue with the strongest condition's severity and the evidence from each affected class. A current failure is **critical** (red) when workers are wanted and none is ready. Other unresolved conditions are warnings. A condition recorded for an older generation is reported as such rather than trusted, and a spec edit is not read as recovery. `pkg/health` holds this reading for AI summaries, and `pkg/health/testdata/substrate_workerpool.json` pins the UI to it. Workers that are not ready are left to the worker Deployment the pool owns. A Deployment that is never created has nothing to report it, and Substrate's controller only logs a rejected create (an admission policy, or a ServiceAccount or Deployment it may not create), so Radar raises a critical `DeploymentNotCreated` Issue when a pool wants workers, every class has resolved on the current generation, and 10 minutes later there is still no `status.selector` and no worker Pod. The pool's status then reads **Provisioning stalled** (red), from the same rule in `pkg/health`, so the badge and the Issue agree. A SandboxConfig stuck deleting because a pool still uses it is attributed to `ate-controller` (finalizer `sandboxconfig.ate.dev/workerpool-protection`).

**Worker Pods.** A Pod labelled `ate.dev/worker-pool` shows its pool on Overview. Current actor assignments and links to the actors depend on a usable Substrate API read. Pod Logs and Metrics cover the shared worker Pod.

**Agent Substrate health (Prometheus).** With [Prometheus connected](workload-metrics.md#what-radar-discovers-automatically), a WorkerPool, and a Node that runs Substrate's `atelet`, get an Agent Substrate section at the top of their Overview tab (capacity on a WorkerPool, snapshot uploads on a Node) and charts on their Metrics tab, from the metrics Substrate exports. The section gives the verdict, a sentence saying what it means for someone who has not met Substrate before, and the facts behind it. They are aggregates: Substrate keeps actor names out of metric labels.

<p align="center">
  <img src="screenshots/integrations/agent-substrate-workerpool.png" alt="WorkerPool drawer with the Agent Substrate capacity section" width="800">
  <br><em>A WorkerPool short of workers: the verdict, what it means, and the facts behind it</em>
</p>

The verdict and the capacity and snapshot facts read now; resume p95, failed resumes and crashes summarize the charts' hour:

| Resource | Verdict (wire `state`) | Means | Facts |
|---|---|---|---|
| WorkerPool | **Short of workers** (amber), `workerShortfall` | Substrate's own `SubstrateWorkerPoolCapacityNotDelivered` condition has held at every minute for the last five (six one-minute points), and holds now: schedulable workers, the highest count any API replica reports for each state and class summed, are below the fewest desired | Schedulable workers of desired, first: the comparison Substrate's alert makes, the highest count any API replica reports for each worker state and class, summed (while replicas disagree, more than any one replica's total), out of the fewest desired over five minutes; workers with free slots, of schedulable workers in the states Substrate defines (averaged across replicas, shown as approximate when fractional); resume p95 and failed resumes of actors placed on this pool, and crashes, over the hour |
| WorkerPool | **Full** (neutral), `noFreeActorSlots` | No API replica sees a free actor slot (an idle or partial worker) | |
| WorkerPool | Free slots, `freeActorSlots` | Some worker has a free actor slot. Substrate counts slots by actors alone, so an actor that needs more CPU or memory than a worker has left can still fail to place, and that failure names no pool: it is in neither the pool's charts nor its failed resumes | |
| WorkerPool | No schedulable workers, `noSchedulableWorkers` | No schedulable worker of a known class, and none short | |
| Node | **Uploads overdue** (amber), `uploadsOverdue` | Some actor's snapshot upload to object storage is overdue | Overdue uploads by band, worst first; oldest snapshot not yet in storage |
| Node | No overdue uploads, `noUploadsOverdue` | atelet counts no overdue upload. Snapshots with no storage destination are not counted, so this is not proof that every snapshot is saved; the oldest unsaved snapshot fact shows that | |

Facts are uncolored. An hourly fact is computed from the data Prometheus holds for the hour, so a gap in collection makes the crash count cover less than the hour; the fact's tooltip says so. One Radar could not read says **Unavailable** with the reason (the same reason its chart gives), never 0, and so does an hourly fact whose own population (successful resumes, all resumes, crashes) stopped reporting: the hour's number would count only the time before. One whose series exist but recorded nothing for this pool or node says **None**. When the verdict cannot be read it says **Unknown** with the reason, as it does when workers report a state Substrate's registry does not define.

Only Short of workers needs the controller's `ate.workerpool.desired_workers`. Substrate's bundled Prometheus does not collect the controller's metrics, so without it the pool is still judged Full, Free slots or No schedulable workers from the API server's counts, and the section's sentence says the shortfall cannot be judged and why. An info mark carries the note when Radar could not confirm the series belong to this cluster.

| Resource | Chart | Series (each counts only what Substrate attributes) |
|---|---|---|
| WorkerPool | Workers by state | `ate_workerpool_workers`, averaged across API replicas (each reports the whole fleet) by pool, state and sandbox class; each line names its class, and class `unknown` is not capacity |
| WorkerPool | Ready and desired workers | `ate_workerpool_{desired,ready}_workers` |
| WorkerPool | Resume time (p50, p95), Failed resumes (%) | `ate_actor_lifecycle_operation_duration_seconds`, operation `resume`: only resumes of actors placed on this pool |
| WorkerPool | Placement time (p95) | `ate_scheduler_assignment_duration_seconds`, outcome `assigned`. A placement that found no capacity names no pool, so it is not counted |
| WorkerPool | Actor crashes per minute | `ate_actor_crashes_total`: only actors that had a worker of this pool |
| Node | Oldest snapshot not yet in storage | `atelet_snapshot_undurable_age_max_seconds` |
| Node | Actors with overdue uploads | `atelet_snapshot_upload_overdue_actors` by band |
| Node | Snapshot upload time, Failed uploads | `atelet_snapshot_upload_duration_seconds` |
| Node | Restore and checkpoint time | `ate_actor_{restore,checkpoint}_duration_seconds`, phase `total` (the two overlap; they are not added) |

- **Names.** The table uses the names Substrate's exporter and Prometheus's OTLP receiver produce by default (`ate_actor_crashes_total`, `*_seconds_bucket`, labels such as `ate_workerpool_name`). Radar also reads the dotted UTF-8 names Google Managed Prometheus keeps, with or without unit suffixes (`ate.actor.lifecycle.operation.duration_bucket`, labels such as `ate.workerpool.name`), and copies dotted labels to underscore names before grouping, since GMP rejects dotted labels in a `by` clause. It finds which names Prometheus holds by listing metric names over the range (a partial list is an error). Each component (`ateapi`, `atecontroller`, `atelet`) is resolved on its own, so an API server scraped under underscore names next to a controller pushing dotted names over OTLP reads correctly. When Prometheus holds more than one name for a component's series (both spellings, or with and without unit suffixes), the one with series for this pool or node within this cluster is read. Two spellings with series refuse that component's charts, and two suffix styles of one instrument with series refuse only the charts reading that instrument: after a pipeline changes how it names metrics, that lasts until the range no longer spans the change, and for good if the component is exported twice. Native histograms read as not found.
- **Empty and sparse charts.** A chart whose first sample comes well after the range starts says so ("No samples before 08:33"), rather than leaving most of the plot blank unexplained. A WorkerPool with no metrics whose status reports 0 worker Pods says so, instead of explaining metric names.
- **Nodes.** atelet's series are attributed by the `node` label a Kubernetes scrape adds, as in Substrate's reference Prometheus configuration. Series without it are reported as not attributable rather than guessed from current Pods. A Node whose cluster serves no WorkerPools, or that runs no atelet, shows no section.
- **Accuracy.** Each family's cluster identity is checked over the chart's range (ambiguous and mismatched identities are reported, not charted). A partial or warning answer from Prometheus is an error, not a chart. A family that is summed or averaged and arrives through more than one scrape job is reported instead of being counted twice, and copies that differ only by an HA Prometheus pair's or a deduplicating store's replica label (`prometheus`, `prometheus_replica`, `replica`, `__replica__`) are collapsed. On a Node, duplicate scrape jobs are judged within that node's series. A chart that combines two families is drawn only when both resolve to the same cluster identity, and a Node's attribution is decided within this cluster's series.
- **Access.** `GET /api/prometheus/substrate/workerpools/{namespace}/{name}` requires `get` on that WorkerPool; `GET /api/prometheus/substrate/nodes/{name}` requires `get` on Nodes. A Node's verdict and charts count every actor Substrate places on that node, including actors of WorkerPools in namespaces the caller cannot read: they show counts, timings and overdue state, never actor or pool names, the same policy as the Node's CPU and memory charts. Both take `range` (`10m` … `14d`, default `1h`; an unknown value is served as `1h` and the response's `range` says so), are read-only, and are advertised by the `substrateHealthMetrics` capability, so Radar Hub asks only a Radar that serves them.

**Not covered:** kagent is read on its own, [below](#kagent). Topology shows the generic owner edges only (WorkerPool → Deployment → Pods; Sandbox → Pod).

**Chart RBAC.** `rbac.crdGroups.agentSandbox` (`agents.x-k8s.io`, `extensions.agents.x-k8s.io`) and `rbac.crdGroups.agentSubstrate` (`ate.dev`) grant read access and are on by default. Sandboxes and SandboxTemplates carry Pod templates, which can hold inline environment values; with authentication on, users see them in namespaces they can read, like the Pods and Deployments there.

### Agent Sandbox workspace

When the `agents.x-k8s.io` CRDs are discovered, Agent Sandbox joins the **Agents** row in **Resources → Integrations**, which it shares with [Agent Substrate](#agent-substrate-workspace). The runtimes present are named beneath the row, and its badge counts what needs attention across them; hover for each runtime's count and scope. The namespace filter applies to Agent Sandbox, since its objects live in the namespaces that use them. [kagent](#kagent) adds a **kagent** section with **Overview**, **Agents**, **MCP servers** and **Models**. Older Radars show a single **Agents** destination for kagent.

| Screen | What it answers |
|---|---|
| **Overview** (`/agent-sandbox`) | What needs attention, most urgent first, each with Radar's reading and a next step; and **At a glance**: the controller, Sandboxes, claims and the warm reserve, with what expired in the last 7 days |
| **Sandboxes** | Every Sandbox, problems first, with its reason, its claim or warm pool, its expiry and age |
| **Claims** | Every claim: whether it is bound, its warm pool and its expiry |
| **Warm pools** | Ready of desired sandboxes, the template, and the claims that use each pool |

<p align="center">
  <img src="screenshots/integrations/agent-sandbox-overview.png" alt="Agent Sandbox Overview: Needs attention and At a glance, with the Agents row open in the sidebar" width="800">
  <br><em>The Overview: what needs attention, most urgent first, each with a next step; the controller, sandboxes, claims and warm reserve at a glance</em>
</p>

A Sandbox, claim or warm pool opens on an **Overview** of that object (its problem and next step, its Pod's logs where you may read them, and the objects it relates to), with **Spec & status** and **YAML** beside it.

**When something shows.** A Sandbox or claim still starting after 5 minutes appears on the Overview as an early look; after 30 minutes it is also listed in Radar's Issues, so a slow image pull or a node scale-up is not an incident. A failed Sandbox, a claim the controller can't bind, a refused suspension and a stopped controller show at once. Radar checks the controller at `agent-sandbox-system/agent-sandbox-controller`.

**What you can read.** Everything is read with your own Kubernetes access, and needs no access to Pods. Where you can read only some namespaces or kinds, a count shows as a lower bound ("≥3") or as unknown, never as zero, and an object Radar couldn't read says "not read", never "not found". Against an older Radar, `/agent-sandbox` says it needs a newer version.

The rules behind each reading are in [agent-sandbox.md](agent-sandbox.md).

### Agent Substrate workspace

When the `ate.dev` CRDs are discovered, the **Agents** row in **Resources → Integrations** opens the Agent Substrate workspace (`/substrate`): an Overview of what needs attention, then Actors, Templates, Workers and Pools, with a page for each actor, template and WorkerPool. It is read-only. Actors, templates, workers and atespaces live in Substrate's own API server, not in Kubernetes, so Radar needs to know who to read them as: set this up in **Settings → Agent Substrate** on a local Radar ([configuration](configuration.md#agent-substrate-connection)); on an in-cluster Radar or Radar Hub, people who sign in read with their own Kubernetes access ([authentication](authentication.md#agent-substrate-api)). Without that, the workspace shows the Kubernetes and Prometheus readings only.

### kagent

[kagent](https://github.com/kagent-dev/kagent) (CNCF) runs AI agents on Kubernetes. An Agent pairs a template for its prompt, model and MCP tools with a Harness that defines its runtime and [Agent Substrate](#agent-substrate-workspace) WorkerPool. kagent prepares each revision as a golden snapshot before starting new sessions on it. Radar gives kagent 1.x (`api.kagent.dev/v1alpha3`) read-only workspace views. kagent 0.x (`kagent.dev`) appears through generic resource discovery.

When kagent’s Agent kind is discovered, kagent joins the **Agents** row in **Resources → Integrations**. The namespace picker narrows configuration inventory and findings. kagent’s badge counts configuration findings. Substrate’s badge counts runtime problems such as crashes and exhausted pools.

| Screen | What it shows |
|---|---|
| **Overview** (`/kagent`) | Prepared and blocked Agents, configuration findings grouped by dependency, affected Agents, and session counts linked to Substrate’s Actors list |
| **Agents** (`/kagent/agents`) | Latest-change status, revision new sessions use, model, MCP tools, and session and crash counts. Each Agent has **Sessions** and **Revisions** tabs |
| **MCP servers** (`/kagent/mcpservers`) | Each RemoteMCPServer’s controller discovery status, offered tools when known, and Agent consumers |
| **Models** (`/kagent/models`) | ModelConfig resolution and credential status, provider and model, Secret and key names, Agent consumers, and ModelProviderConfigs |

A broken edit can leave the last prepared revision serving new sessions. Radar shows the latest change and the revision new sessions use, and reports critical preparation failures when no session can start. Session evidence comes from Agent Substrate when connected. kagent’s **Ready** condition says it can start sessions. **Conversation outcomes are unavailable in Radar.**

**Credentials and permissions**

- With authentication enabled, `RemoteMCPServer`, `ModelConfig`, `Harness` and `SandboxTemplate` in `api.kagent.dev` require exact-kind Kubernetes access across lists, details, search, Issues, MCP and AI context. [Authentication](authentication.md#read-granularity-namespace-level)
- The Helm chart enables `rbac.crdGroups.kagent` by default. It collects those four credential-bearing kinds only when the installation grants Secrets through `rbac.secrets`, `rbac.helm`, authentication or cloud mode. Radar Cloud’s caller baseline withholds them. [Cloud RBAC baseline](cloud-rbac-baseline.md)
- Radar redacts inline headers, tokens, environment values, URL credentials and queries, and credential-bearing command arguments in rendered views and summaries. The raw YAML is available to callers with permission to read the object.

Status rules, credential audit and workspace contracts are in [kagent.md](kagent.md). Runtime attribution is in [Agent Substrate](substrate.md#which-agent-a-session-belongs-to).

## Local runtime evidence: RabbitMQ, NATS and Vault

When Radar runs locally, MCP clients can use `collect_application_evidence` to read one Pod endpoint after operator approval:

| Integration | Endpoint | Evidence |
|---|---|---|
| RabbitMQ | Port 15692, `/metrics` | Node-reported disk/memory alarms, optional resource measurements and watermarks |
| NATS | Port 8222, `/jsz` | JetStream pending, acknowledgement-pending and redelivery counts; delivery/acknowledgement positions, activity times and waiting pull requests when reported |
| Vault | Port 8200, `/v1/sys/health` | HTTP status, initialization/seal/standby state, and HA connection/removal facts when reported |

Requires Pod-read/port-forward permissions, a recognized application image and its declared default plaintext port. RabbitMQ metrics and NATS monitoring must already be enabled. Credentials, TLS, custom ports, authenticated/remote/hosted/in-cluster deployments and built-in investigations are unsupported.

In local resource details, use **Collect RabbitMQ evidence**, **Collect NATS evidence** or **Collect Vault evidence** to select a Pod and collect explicitly after a permission check. **Retry permission check** does not contact the application; neither does opening or refreshing a resource. Results show the target, observation time and selected-Pod scope. **Collection limits** expands the qualifications; **Copy observation** always includes them. If a Pod is missing from discovery, open it directly. Resource or cluster changes clear results; a replaced Pod requires a new selection and explicit collection.

These are selected-endpoint observations, not automatic Issues or an application health verdict. See [MCP collection and result semantics](mcp.md#explicit-local-runtime-evidence).

## Chaos Mesh

[Chaos Mesh](https://chaos-mesh.org/) injects faults into Kubernetes workloads using `chaos-mesh.org/v1alpha1` custom resources. Radar watches `PodChaos`, `NetworkChaos`, `StressChaos`, `DNSChaos`, `HTTPChaos`, `IOChaos`, `TimeChaos`, and `Schedule` when those CRDs are installed (zero extra API calls or informers when absent) and surfaces active experiments as diagnostic context so operators and AI agents do not misdiagnose game-day or forgotten chaos injections as application bugs.

### What Radar Shows

- **Issues (`diagnostic_context`):** Workload, Pod, and Service issues whose pods (or pod template when no pods exist) match an active or recently injected experiment carry an `active_chaos_experiment` fact linking the experiment and, when present, its owning `Schedule`. Collapsed rows show a `Chaos active` / `Chaos match` chip, and expanded rows highlight the experiment above the suggested next step.
- **Issues queue strip & resource drawer (`cluster_context.active_chaos` / `active_chaos`):** The Issues queue shows a top-of-queue notice whenever active or recent Chaos Mesh experiments target the viewed namespaces, and Pod, Service, and workload detail drawers surface targeting experiments even when no operational issues have fired (such as latency or HTTP error injection on healthy pods).
- **MCP `diagnose` (`activeChaos`) and Diagnose Findings pane:** Shows matching active Chaos Mesh experiments for diagnosed workloads and network entrypoints (`Service`, `Ingress`, `HTTPRoute`, `GRPCRoute`) with state (`injecting`, `recovering`, `recently_injected`, `selected`, `scheduled`), fault parameters, mode, and clickable links to the experiment and owning `Schedule`.

Paused, finished, expired, unreconciled, remote-cluster (`spec.remoteCluster`), and idle recurring `Schedule` objects are excluded. Completed one-shot `PodChaos` (`pod-kill` / `container-kill`) experiments stay visible for a 15-minute window after injection so the restarts they caused are still explained. When `status.experiment.containerRecords` is populated, Radar uses those records as authoritative for primary pod matching so `mode: one` / `fixed` experiments do not blame unselected sibling pods. `HTTPChaos` summaries report fault modes (`abort`, `delay`, `replace`, `patch`) without copying inline header or body payloads.

### Access

The Helm chart grants `get`/`list`/`watch` on the 8 `chaos-mesh.org` resources behind `rbac.crdGroups.chaosMesh` (default on) and includes them in the Radar Cloud read baseline (`deploy/helm/radar/files/integration-read-baseline.yaml`). When authentication is enabled, each caller sees only Chaos Mesh experiments in namespaces where they hold `list` access on that chaos resource.

## Any Other CRD

Radar automatically discovers and displays **every** CRD installed in your cluster — no configuration or plugins required. Resources appear in the sidebar, can be filtered and searched, and show full YAML with syntax highlighting in the detail drawer. The integrations above add richer presentation, but every CRD is browsable out of the box.
