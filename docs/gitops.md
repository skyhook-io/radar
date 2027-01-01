# GitOps (Argo CD, Flux and Sveltos)

Radar's GitOps view gives Argo CD and Flux first-class treatment. Instead of treating Applications and Kustomizations as generic CRDs, you get a typed fleet view, a per-app detail page that diagnoses *why* something is misbehaving, and the controls you'd otherwise reach for `argocd` / `flux` CLI to run. [Sveltos profiles](#sveltos-profiles) appear in the same view with their delivery result on each cluster.

The hard part of GitOps tooling isn't sync — it's diagnosis. Radar surfaces drift, recent events, controller-failure attribution, and lifecycle state inline so you don't have to context-switch between `kubectl get`, `argocd app diff`, controller logs, and a YAML viewer to understand a stuck reconcile.

<p align="center">
  <img src="screenshots/gitops-view.png" alt="GitOps fleet view" width="800">
  <br><em>Fleet view — Argo + Flux applications side-by-side with sync, health, source, destination, and lifecycle state</em>
</p>

## Supported CRDs

| Tool | Kinds |
|------|-------|
| **FluxCD** | `GitRepository`, `OCIRepository`, `HelmRepository`, `Bucket`, `Kustomization`, `HelmRelease`, `Alert` |
| **ArgoCD** | `Application`, `ApplicationSet`, `AppProject` |
| **Flux Operator** | `FluxInstance`, `FluxReport`, `ResourceSet`, `ResourceSetInputProvider` (resource views and the Flux card; not GitOps rows). What a `ResourceSet` applied reads **Managed by** it |
| **Sveltos** | `ClusterProfile`, `Profile` |

## Home

The Home card counts each Application, Kustomization, HelmRelease and Sveltos profile once. With one tool, the title names it, as in **GitOps · Argo CD**. With several, it's just **GitOps**. Select it to open the fleet view. The sync bar covers Argo CD applications only. The health bar covers Argo CD and Flux. The delivery bar counts delivered Sveltos profiles and names failed, conflicting or blocked profiles with the number of affected targets. Paused profiles and missing results stay out of the delivered count.

Radar checks controller Pods in `argocd`, `flux-system` and, when either profile API is served, `projectsveltos`, even outside the picked namespaces. It needs permission to list Pods there. A skipped check prevents an all-clear. Radar names the namespace only if you can see it. All `addon-controller` shards share one ready count. Radar flags a missing `addon-controller` only when profiles exist and it can see `projectsveltos` or a `sc-manager` Pod there. Radar also flags an unhealthy `sc-manager` when present because it updates SveltosCluster readiness. Pod counts alone can’t identify an absent shard.

## Sveltos profiles

Open the row menu for a ClusterProfile or Profile to choose **Pause…** or **Resume…**.
Before you confirm Resume, check which clusters could lose resources, which now
match, and which edits are waiting. Removing a source can delete resources
even on clusters that still match. The same [review](integrations.md#sveltos)
appears on the paused profile. A cluster with its own pause stays paused.
Resume waits for the check to finish. If Radar cannot read the reviewed version,
the dialog warns you and lets you decide.

**Sync** shows the most urgent delivery result for current matches. **Failed** with **1 of 2** means delivery failed on one of two clusters. The **Failed** tile selects confirmed failures and conflicts. It shows a lower bound when some results are missing and disappears when none are readable. **Suspended** includes paused profiles. **Delivered** counts as Synced. Sveltos doesn’t report workload health. **Unknown** means this cluster’s Radar is too old to report delivery.

**Activity** shows when Sveltos last applied the profile successfully to any cluster it matches now. Failed attempts and dry runs don’t count. A profile that was never applied shows when it was created.

A profile with delivery problems names one affected cluster and its reason. **Rollout stuck** means other clusters are waiting for an update slot. Hover or focus to read the full message.

A namespace selection filters profiles. A ClusterProfile still covers all its matching clusters. **No access** and **Unavailable** count results you or Radar can’t read. Open a row to see the result for each cluster.

## Managed clusters

In **GitOps → Clusters**, start with **Not connected** to find clusters Sveltos can’t reach or hasn’t marked ready. **With delivery problems** finds clusters where a profile failed, hit a conflict or reported another problem. The Delivery column shows the reason from the first problem on the cluster page. Open the cluster to see which profiles are affected. A connected cluster can still have failed deliveries.

Sveltos can pause a cluster on a schedule. The list then shows when updates start again, and the cluster page also shows when the window closes.

The namespace selection filters cluster registrations. Radar shows every SveltosCluster and any Cluster API cluster with a current profile result or pending match. Sveltos reports connections only for SveltosClusters. Pausing one leaves connection checks running. A ≥ count is a lower bound. **1 of 2 visible** means you or Radar can’t read every profile. The cluster may have more results, and a visible one may come from a profile that no longer matches it.

## Fleet view

Open **GitOps** in the sidebar to see Argo CD, Flux and Sveltos in one table or tile view. Search by tool name, resource name or source. Argo CD and Flux rows show resolved source URLs (`github.com/owner/repo`).

- **Filters**: Tool (mixed lists), Sync, Health, Project, Namespace, Labels, Automation (auto-sync / manual / suspended), Lifecycle (active / terminating), Argo CD kind (Applications / ApplicationSets, shown once a cluster has ApplicationSets)
- **Modes**: Applications / Sources / Projects / Alerts
- **Default sort**: smart-tiered by urgency — Failed > Terminating > Degraded > Missing > OutOfSync > Suspended > Progressing > Synced
- **Live updates**: rows follow changes to Applications, ApplicationSets, Kustomizations, HelmReleases, Flux sources, Sveltos profiles, ClusterSummaries and SveltosClusters within about 15 seconds through the live event stream. The totals behind the empty state refresh when a GitOps object is added or deleted. A 2-minute poll is the fallback. Some spec-only edits, such as a change to a Kustomization's `interval`, produce no live event and wait for the poll

**Flux card.** With [Flux Operator](https://fluxcd.control-plane.io/operator/) installed, a collapsed card above the table summarizes its FluxReport (read as the caller, cluster-wide within their access): `Flux <version> · <ready> of <total> controllers ready · Flux Operator reports <m> failing`; a report that lists no controllers or reconcilers says `controllers unknown` and leaves the failing count out rather than showing zeros. It refreshes with the table. Opened, it shows who installed Flux, the operator version, a link to the FluxInstance, each controller's readiness, and the reconciler counts per kind: total, failing and suspended (Flux Operator's own `running` counts every unsuspended object, failing ones included, so Radar shows the total instead). Kinds with nothing failing or suspended and fewer than three objects fold into an **Also** line. The counts are Flux Operator's own, and the card says so. The card shows no report time: the operator sets Ready on every run, so its transition time moves only when Ready flips. If several reports are readable, the first by namespace and name is shown with `1 of N`. When Flux below 2.8 runs HelmReleases, the card adds a brief note that Flux does not record HelmRelease inventories and that Radar maps HelmRelease resources from Flux labels; on Flux 2.8+ (or unknown versions) the note is omitted. The open/closed state is kept in the browser. A host that passes no `headerSlot` to `GitOpsTableView` (k8s-ui) shows no card.

The **Activity** column and cards name the event beside its age: a Flux apply (**Applied** when it succeeded, **Apply attempt** when it did not), a Helm deployment, an Argo sync attempt or deployment, or a status change. When Flux apply or deployment timing is unavailable, they show the latest recorded condition transition as **Status changed**. If neither event date is available, they show the resource's creation date with a **Created** label. An old deployment date does not make a healthy application stale.

## Argo CD and Flux detail pages

Click an Argo CD or Flux row to open a detail page with three top-level tabs. The header keeps
the app identity and controller status above its source, destination, and action
buttons. Use **App details** for the full repository and path when present.
The Resources tab groups filtering and inventory scope controls together.
An issue's **Error details** disclosure shows the full message and raw diagnostic
when they differ. Coverage warnings appear above the tabs. Topology and Activity also show resource counts for degraded, missing, and out-of-sync resources when present.

The revision and its controller's activity time are separate facts. Flux Kustomizations show their latest recorded apply: **Last applied** when it succeeded, or **Last apply attempt** when it did not. Flux re-applies on every interval, so a successful re-apply with no changes also moves **Last applied**. A source, dependency or build failure before apply may not add a history entry, so the time can stay on the previous apply while the Kustomization reports a failure. Flux HelmReleases show **Last deployed** for the currently deployed chart, even if a newer upgrade failed. Argo Applications show **Last checked**, when Argo compared the application with Git. These dates are not Git commit ages. Missing dates are left out, including when an older Radar cannot supply the required history.

For a Flux Kustomization or HelmRelease the revision information in the header reads as a chain: **Source** (what the primary source has fetched, and when) → **Applied** (the last successful apply; a Kustomization records it only after the apply and its health checks pass) → the number of objects it manages, from `status.inventory` (a HelmRelease without one shows no count). The primary source is the Kustomization's `sourceRef`, the HelmRelease's `chartRef`, or for an inline chart the generated HelmChart (not the HelmRepository, whose revision is an index digest). Digests are compared by value, so `v1@sha256:abc` and `sha256:abc` match; a HelmChart is compared by chart version. A HelmRelease compared by digest shows its deployed chart version with the digest beside it. Before the first apply the chain shows the fetched source alone. A HelmRelease with no deployed release in `status.history` (for example, a failed first install) also shows the fetched source alone. When the two differ, the Applied step turns amber and **Pending: source is ahead of the last successful apply** appears; while the object is suspended that wait is expected, so the step stays neutral and reads **Source is ahead (suspended)**. When Flux recorded an applied revision but Radar can't read what was applied (a HelmRelease whose deployed release has no OCI digest, such as a chart from an ExternalArtifact or a release made before Flux recorded digests), the strip keeps the plain **Revision** line and says nothing about freshness. When Radar can't tell, because the source isn't readable by you, isn't on this cluster, or either side is missing, the chain shows the Applied step alone and says nothing about freshness. While its latest reconcile succeeded (Ready is True), a Kustomization also shows **next run in ~Nm**: its last successful apply plus `spec.interval`. It is an estimate: a new source revision starts a run sooner. It is hidden while suspended, once the time has passed, and whenever the latest reconcile did not succeed, because Flux then retries on `spec.retryInterval` or a dependency's requeue, and a failure before apply leaves no history entry to count from.

Flux resource drawers show the configured reconciliation interval or **Paused**. They do not calculate a next-run countdown from the last reconciliation request: that request does not establish the controller's schedule. Argo's drawer also omits a countdown because its configured reconciliation interval is not available in the Application status.

Helm **History** keeps the recorded start time of each attempt beside its release status, including failed installs and upgrades. **Current Release** still describes the deployed snapshot. The requested chart version constraint remains in the drawer's **Chart** section and the Resources **Version** cell tooltip. Flux revision and additional-info sections retain **Last handled manual request** as the raw acknowledgement token, which may be arbitrary text rather than a date.

In the Resources table, **Last Updated** uses the recorded Flux apply or Helm deployment time when available. Otherwise it keeps the last Ready status change; the cell tooltip names that fallback. A status change is not an apply or deployment time.

<p align="center">
  <img src="screenshots/gitops-detail-drift.png" alt="GitOps detail page with stuck-drift-loop diagnosis" width="800">
  <br><em>Detail page — the diagnosis pipeline names the cause; field-level drift renders inline</em>
</p>

### Topology tab

Graph or table sub-modes. The graph starts from the resources the controller recorded and follows owner references to what they create: Prometheus → StatefulSet → Pod, Certificate → CertificateRequest, and on into nested Applications and Kustomizations. A HelmRelease without a recorded inventory is found by Flux's origin labels (`helm.toolkit.fluxcd.io/name` and `/namespace`), leaving out Helm hooks and objects a controller generated, which show under that controller when the tree reaches it. Filter by kind, sync, health, role, namespace, or search. Large Pod sets appear as groups; click a group to expand.

You see only the resources you can read. A readable resource under a hidden parent stays visible. Resources on another cluster, from a remote Application or a Flux object with `spec.kubeConfig`, are not expanded. When Radar can't read part of the tree, a **Limited resource view** notice says so.

Radar Hub also reads the destination cluster of a remote Argo CD Application. It shows the resources Argo CD recorded, with their rollout and deletion state from the cluster they run in. When Argo CD has recorded none, as when it lost access to the destination, Hub shows the live resources that carry the Application's tracking metadata, with an unknown sync state.

For Flux, the graph also shows where the root's content comes from. Its sources sit to the left of the root, with arrows pointing into it: the GitRepository, OCIRepository, Bucket or ExternalArtifact a Kustomization reads, the Kustomizations it `dependsOn`, and for a HelmRelease the chart chain. An inline `spec.chart` release draws release ← generated HelmChart (`status.helmChart`) ← the chart's source (HelmRepository, GitRepository or Bucket), so a chart that fails to pull shows as its own red node; `spec.chartRef` draws the referenced HelmChart, OCIRepository or ExternalArtifact; an ExternalArtifact made by an ArtifactGenerator (Flux 2.7+, source-watcher) continues to that generator and its sources, labelled with their aliases. A generator fed by another generator's artifact is followed the same way. Only the artifact the root consumes is drawn, never the generator's other artifacts. The walk stops after eight upstream levels (four nested generators), and never revisits an object, so a cycle ends; when it stops with more to follow, the card where it stopped reads **chain continues…** and a notice names the object to open to follow it further. A generator paused with `source.extensions.fluxcd.io/reconcile: disabled` reads as Suspended, not failing, even though it keeps its last Ready condition. Source cards show what each kind has: the URL, the fetched revision, for a HelmChart the requested chart and version, or for an ArtifactGenerator how many ExternalArtifacts its inventory lists (not the Namespaces it manages; no count when Radar can't read an inventory). A generator that isn't Ready, and isn't paused, raises a warning, since the artifacts it generates may then be out of date. The Kustomization and HelmRelease drawers list `spec.healthCheckExprs` (HelmRelease from Flux 2.8) under **Health checks (expressions)**; Flux records no result per expression, so the Ready condition still names what failed. Sources are dependencies, not managed resources: they are counted separately and listed under the **Dependency** role. A source the root also manages, like a bootstrap Kustomization's own GitRepository, stays with the managed resources.

GitOps CRs that are themselves managed (a child Application from an app-of-apps parent, a Kustomization referenced by another Kustomization, ApplicationSet children) render with a small `Argo` or `Flux` tool badge and a `→` chevron — click to open that CR's own GitOps detail page. The child page's breadcrumb shows the lineage `GitOps / parent-ns/parent / child-ns/child`; the parent segment is clickable to navigate back.

**What is changing now.** A card whose controller is at work shows the same spinner as the fleet row, with how long the pass has run. The time turns amber once it passes half the object's `spec.timeout`, and the hover shows the controller's own message. This covers a Flux reconcile running, a reconcile requested in the last 2 minutes, an Argo CD sync running, and a workload rolling out. The edges out of a working card march; past 60 marching edges, once marching edges times shown cards pass 25,000, or past 12 working cards, they stay dashed and still, and card clocks tick every 5 seconds instead of every second. A card nothing will change until it's approved gets an amber hand, an amber ring and the wait's name. That means an Argo Rollout waiting for promotion (a canary pause step with no duration, or a blue-green cut-over with auto-promotion off), an Argo Rollout paused on an inconclusive analysis or experiment, or a Flagger Canary at its confirmation gate. A reconcile request Flux still hasn't picked up after 2 minutes stops spinning and reads, in amber, "Not picked up yet" with how long ago it was made, for as long as it goes unanswered: a running controller answers within seconds, so this usually means Flux's controller isn't running. A rollout holding between steps (a timed pause, a paused Deployment, OnDelete waiting for Pods to be deleted) gets a pause or clock icon and no motion. A rollout that can't proceed gets a red cross and says why: **New revision cannot start** names the problem of the new revision's Pods (Deployments, StatefulSets and Argo Rollouts), the same reading the Applications list gives. A new Pod no node could take for 5 minutes counts too: before that, a cluster autoscaler may still be adding the node. A DaemonSet isn't checked, because its current revision lives in ControllerRevisions, which topology doesn't read: one whose new Pods can't start still reads as rolling out. The tree doesn't name the Pod, because not everyone who can read the workload can read its Pods. A rollout its controller stalled or aborted says so too, even when its old Pods keep it healthy. Flagger's confirmation webhook may be answered by a person or by automation; Radar can't tell which. An Argo Rollout waiting for promotion or on an inconclusive analysis also gets a Promote button on its card, in the tree and in topology, when the user may promote it (the same check as the Rollout's own page). It opens a confirmation, and the promote applies only to the pause the card showed: if the Rollout has moved on since (promoted by someone else, or retried and paused again), Radar refuses with 409 `pause_changed` and changes nothing. There is no button on an inconclusive experiment, which promote can't move past, on a Flagger gate, or on a resource of a remote tree. Against a Radar without the `rolloutPromoteGate` capability, cards show no button. The top-left corner counts the cards in progress, waiting for approval or unable to proceed, and the requests not picked up. Terminating and missing cards show none of this. Suspended cards, and Suspended in the filter rail, use the neutral (blue) tone; Progressing is yellow in both. In Radar Hub, a resource on a destination cluster shows what that cluster reports. Against a Radar that predates these readings, cards look as they did before.

### Changes tab

Per managed resource, in one row:

- **Sync status** chip (`Synced`, `OutOfSync`, etc.) with the health chip beside it
- **Field-level drift** computed inline from each resource's `kubectl.kubernetes.io/last-applied-configuration` annotation vs live cluster state. You see actual `spec.X removed / spec.Y added` entries — no `argocd app diff` round-trip needed. Live objects are pulled via a dedicated direct-GET path so the dynamic informer cache doesn't have to retain the annotation cluster-wide. When the [Argo CD API integration](#argo-cd-api-integration-deep-diff) is connected, an expanded row instead shows the field list from Argo's own diff above the YAML diff, which also covers Git changes that haven't synced yet. That list shows at most 50 fields and says so when it was cut. It is left out for a resource missing on one side (not yet created, or pending prune), where the YAML diff shows the whole object. Rows with Argo's diff don't show the collapsed row's "N diff" badge: it counts the last-applied list, which misses unsynced Git changes, so it would undercount. The OutOfSync badge still marks the row. Without Argo's diff, an out-of-sync row in an Argo CD Application still expands: when Radar has no field list (Argo CD reports the resource out of sync but the last-applied comparison finds nothing), it says so and links to connecting Argo CD; when it has one, a line under the list notes that it can miss unsynced Git changes. When Argo CD is configured but its diff is unavailable, both link to its settings instead
- **Recent events** (5 most recent, namespace-RBAC-filtered) so `ImagePullBackOff`, `FailedScheduling`, webhook denials, PVC pending, etc. show up next to the resource that caused them
- **Open** button — drops into the standard resource drawer

Resource guidance helpers accept named `{ hazard?, rolledBack?, blockedBy? }` context. A supplied sync hazard takes precedence over wave-gating and rollback advice for non-Synced Missing rows and OutOfSync/Missing status explanations, deferring to the sync warning above. A Missing row still reported Synced asks for a refresh.

OutOfSync alerts in the Issues band at the top of the page are clickable — they jump to the affected row and highlight it for ~4 seconds.

### Activity tab

Operation history with deploy timestamps, the git revision deployed, who initiated the sync (human user or automation), an outcome chip per row, per-revision **Compare** controls (for eligible retained revisions; renders live diffs when Argo CD is connected, or links to Git commit comparison and Settings when disconnected), and per-revision **Rollback** buttons for Argo. In-progress (`Running` or `Terminating`) operations pin to the top of the timeline. History `rollbackable` only reports whether an entry has an ID and recorded source(s); auto-sync, lifecycle, in-flight operations and RBAC are separate checks.

On single-Git-source Argo CD Applications targeting the connected cluster with at least two distinct eligible retained revisions, each eligible history entry offers an inline **Compare** panel (with a direction-swap control and a Git comparison link when the host is supported) to compare rendered manifests against any other eligible retained revision whose source settings match the Application's current spec. Argo CD history does not record each revision's historical destination namespace, so both revisions are rendered with the Application's current `spec.destination.namespace`.

For Argo CD Applications and ApplicationSets, Activity merges recent Kubernetes events on the root resource alongside sync history: all Warning events (omitting a duplicate single-occurrence failure event already shown by the current operation row) plus notable Normal events such as health and sync status transitions (`ResourceUpdated`), while filtering routine reconcile noise (`StatusRefreshed`, `OperationStarted`, `OperationCompleted`, `ResourceCreated`, and ApplicationSet `"created"`/`"updated"`). Repeated Warnings coalesce with occurrence counts and first/last times; Normal status transitions stay separated across deploys. Reading events requires `list events` access in the resource's namespace; when events are loading, denied, or unavailable, Activity discloses that inline rather than alerting other tabs. Up to 20 notable root events are shown (prioritizing Warnings while keeping recent status transitions visible), subject to cluster event retention; for in-cluster Applications, managed-resource events appear under **Resources**.

For Flux, the rows come from the object's own `status.history`, newest first. A Kustomization row is one rendered manifest set and outcome, as Flux records them: the revision it last reconciled, when it was first and last reconciled, how long the last run took (**took**), how many runs it had and whether they succeeded (**Applied** or **Failed** with Flux's status). Flux keys an entry on the manifest digest and the outcome, so a new commit that renders the same manifests updates the existing row, and the same manifests failing and succeeding are two rows. Flux keeps the last 5 entries. A HelmRelease row is one Helm release: chart version, release number and Helm status, as many as `maxHistory` keeps. The root's recent events are merged in: every Warning, and Normal events other than `ReconciliationSucceeded` and `ArtifactUpToDate`, which repeat on every interval. Reading events requires `list events` access in the resource's namespace (disclosed inline in Activity when denied or unavailable) and shows up to 20 notable events, prioritizing Warnings. While Ready is False or Stalled is True, that condition sits on top, so a release that fails before any Helm action still shows why. A Flux without `status.history` keeps the condition rows.

### ApplicationSet health

ApplicationSet fleet/detail health, resource badges and drawer banners use the controller's `status.health.status` when populated. GitOps health tooltips and non-healthy drawer banners preserve its message. When health is absent or empty (older controllers, or status not yet rewritten after an upgrade), conditions resolve in order: `ErrorOccurred=True`, `RolloutProgressing=True`, `ResourcesUpToDate=True`, then Unknown. Generation success does not imply a progressive rollout has finished. Health is controller-reported state, not proof the controller is currently running.

In resource conditions, `InvalidRolloutConfig=True` is a problem independently of overall health. `RolloutProgressing` describes activity: neither True nor False is rendered as a failed condition.

## Diagnosis pipeline

The Issues band at the top of the detail page surfaces eight classes of problems:

- **Operation failures** (Argo) — the parser recognizes known controller failures (annotation-too-large, label-too-long, hook failure, admission webhook denial, RBAC, conflict, immutable field, schema migration, connectivity, etc.) and rewrites each into a plain-English cause
- **Proactive sync windows** (Argo) — when Radar can read the Application's `AppProject` in the controller namespace recorded in `status.controllerNamespace` (populated by Argo CD 2.8+, subject to caller `get appprojects` RBAC; denied access emits a coverage warning) and verify inherited `globalProjects` from `argocd-cm` (subject to caller `get configmaps` RBAC), it evaluates the combined `spec.syncWindows` at the current time. While a sync is `Running` or `Terminating`, Radar defers to the controller's live `status.operationState` (enriching a controller-held `"blocked by sync window"` operation with matching window details and reopening time). Otherwise, if an active deny window, absence of an active allow window, or an invalid matching window schedule/duration currently restricts syncs:
  - Healthy `Synced` Applications show the active window calmly as a header chip (with local wall-clock reopening time) rather than an Issues-band banner (unless a matching window is malformed and blocks all syncs). Manual-only Applications suppress the auto-sync pause chip when manual sync is allowed.
  - `OutOfSync` Applications (automated or manual under a full deny) and failed operations raise an advisory `SyncWindowBlocked` warning in both the detail page and cluster Issues — suppressing false `StuckDriftLoop` / `OutOfSync` / `OutOfSyncManual` noise for callers authorized to read the policy while preserving any `StuckDriftLoop` already established before the freeze began — and refresh the detail page automatically across window boundaries (including after tab sleep or network reconnect).
  - Sync-window status is advisory only and never disables actions: opening **Sync…** (from the detail page, fleet table, or resource drawer) or **Roll back** while manual syncs appear blocked warns that Radar submits the operation immediately — so Argo CD 2.11+ holds it (including dry-runs) as `Running` while the window holds, whereas controllers before 2.11 (or a window ending/changing first) can execute immediately — and labels the confirmation **Submit sync** / **Submit dry-run** / **Submit rollback**. Sync hazards (`SharedResourceWarning`, prune-all) take precedence over manual-sync advice. Unreadable `AppProject`s, missing `controllerNamespace`, unreadable or broken `globalProjects` inheritance (except when a known local active full deny settles the current verdict), or ambiguous cluster selectors are treated as unknown rather than guessing; unrecognized `timeZone` values fall back to UTC (matching Argo CD).
- **Sync wave gating** (Argo) — when a terminal failed non-dry-run sync attempt for the current comparison stopped in an earlier sync phase or wave (for example, a `PreSync` hook or wave `-1` resource failed before `OutOfSync` wave `0` resources ran), Radar raises a `SyncWaveBlocked` warning naming the blocking phase/wave and resources, and annotates waiting wave headers (when sorted in apply order) and waiting `OutOfSync`/`Missing` resource rows in the Resources tab. Already-`Synced` resources, preflight validation failures (automatic dry-run or task validation before waves start), manually terminated operations, prune tasks (which run in reverse wave order or `PruneLast`), promoted `Namespace`/`CustomResourceDefinition` dependencies, `Sync`-phase hooks without a persisted `syncWave`, hooks whose namespace matches neither `spec.destination.namespace` nor any non-pruned declared resource, and resources skipped by selective sync or `ApplyOutOfSyncOnly` do not trigger this diagnosis (retrying `Running` operations are not diagnosed until terminal). Under `ApplyOutOfSyncOnly=true`, waiting eligibility reflects the current comparison's `OutOfSync` state because Argo CD does not record per-resource drift at operation start. When per-user RBAC is enabled, unauthorized blockers, unresolvable CRDs, and operation-only hooks on remote-destination Applications are withheld from `SyncWaveBlocked` and `blockedBy`, and unauthorized waiters are excluded from wave counts (the Application CR's own top-level `operationMessage` remains subject to `get applications` access)
- **Stuck-drift loop** — when sync succeeded at the current desired comparison’s sources and revisions but the app is *still* OutOfSync with auto-sync on and a recent reconcile, something is mutating resources after each apply. The Issue calls out likely culprits (mutating webhook, sibling controller, schema migration). An older successful apply or rollback against different desired sources/revisions remains ordinary pending drift, including after auto-sync is re-enabled behind a sync window. Missing apply/comparison evidence does not establish a loop
- **Manual drift without auto-sync** — drift exists but auto-sync is disabled. The Issue asks you to review the desired changes and sync policy before deciding whether to sync, unless a sync would be hazardous (see below). Auto-sync being off does not rule out another controller initiating a sync, including ApplicationSet RollingSync. The visible sync-mode label is "Auto-sync off"; API responses retain "Manual". A rollback marker in the latest operation, if successful, instead gives an informational note naming the applied revision(s) and recorded initiator; resource rows explain that Sync can undo the rollback (a current sync hazard replaces that advice, since the hazard is the more urgent consequence), including Missing rows while the current comparison is Unknown. Rows use `summary.rollbackRevision`, the revision(s) deployed by the latest successful marked rollback, only while effective auto-sync is off, independently of the OutOfSync-only informational note. Its absence does not mean no rollback happened. This records the last rollback, not the current live state: later changes can also show as drift. Syncing or enabling auto-sync deploys the current revision and can undo the rollback. A marked, completed rollback whose result sources or revisions differ from the requested ones instead gives a warning in both detail and cluster Issues, even if the app is Synced. A known requested target with no recorded applied revisions warns that the rollback target could not be verified. This operation-outcome warning uses the shared diagnosis and remains stable while that operation is latest, independently of the manual-drift timer. It belongs to the GitOps operation-failure category, with a distinct issue identity so current sync errors, operation failures or drift loops do not absorb its warning and recovery advice. Cluster Issues retains its delayed manual-drift warning after a successful rollback, with guidance to fix or revert Git before syncing again. Dry runs and failed or pending operations do not qualify. A later operation, including a dry-run, replaces the rollback evidence even if it does not move the app; Radar then returns to ordinary diagnosis. Argo's native rollback and a sync to an older revision have indistinguishable durable operation records, so Radar does not infer a rollback from old revisions or expiring audit events.
- **Flux source and dependency failures** — when Flux reports that a Kustomization or HelmRelease is waiting on its source, chart or `dependsOn` target, the Issue links the object Flux names, so one click opens the failing GitRepository or HelmChart. A source that fails to fetch while the root is still Ready gets a warning: Flux can keep applying the last artifact it fetched, so new commits don't land while the fetch keeps failing
- **Argo Application conditions** — `ComparisonError` (verify repo creds), `OrphanedResourceWarning`, `InvalidSpecError`, etc. extracted into typed-severity Issues
- **Per-resource health** — Degraded / Missing children get a critical Issue each, deduped against any operation failure that already named the same resource (no triplicate rendering). See [Per-resource health](#per-resource-health) for where that health comes from
- **Pending deletion** (lifecycle) — see [Lifecycle awareness](#lifecycle-awareness) below

**Blocked empty auto-sync** — when an OutOfSync Application reports "auto-sync will wipe out all resources", the render includes none of the resources the Application manages, and Argo refuses the auto-sync. Radar explains the guard rather than suggesting a retry. The visible action warns that Argo CD marked every listed resource for pruning (usually because the source rendered none of them), so a sync with Prune enabled could delete all of them (pruning a rendered Namespace deletes its contents, regardless of their Prune options); `Prune=false` blocks direct Argo pruning and `Prune=confirm` requires confirmation. It then points to the source path, targetRevision, Helm values, and Kustomize or directory include/exclude settings. A closed disclosure, "If removing all managed resources is intended", offers the two deliberate paths: remove a generated Application from its ApplicationSet generator first (otherwise it will be recreated) and delete it if the ApplicationSet sync policy keeps it, or delete a plain Application directly (cleanup follows the cascade/resources finalizer choice and `Delete=false` / `Delete=confirm`, not Prune options); alternatively, set `syncPolicy.automated.allowEmpty: true` on the Application or its ApplicationSet template, which disables the empty-render guard for all future syncs. API and MCP consumers still receive the complete `action` text; optional `action_primary`, `action_secondary_title`, and `action_secondary` fields let the Issues UI separate that guidance (camelCase on GitOps insights). Radar offers no automatic fix for this guard. The detail page and cluster Issues both name this diagnosis `AutoSyncBlockedEmpty`, with an "Auto-sync blocked to prevent deleting managed resources" headline and the controller's own message (which leads with the revision SHA) kept as the raw error. Radar checks the current policy and last-compared resources before trusting the condition: auto-sync on with prune and without `allowEmpty`, OutOfSync, and a nonempty `status.resources[]` with every entry marked `requiresPruning: true`. A deny sync window can leave the condition behind after the render recovers or the policy changes, so the condition alone doesn't count. Argo does not re-evaluate the condition while a sync window blocks auto-sync, so it can outlive the empty render; a leftover condition on a Synced/Unknown Application, or on one that drifted for another reason, produces no critical issue, and the drift is reported as drift. When the latest comparison failed (sync status Unknown or a `ComparisonError` condition), `status.resources[]` does not establish the current render. The sync-hazard warning says Argo CD marked every listed resource for pruning, but the latest comparison may be incomplete so the resource list may be stale or partial. It asks to check comparison status and refresh before syncing, keeps the conditional pruning danger, and withholds sync shortcuts.

**Sync advice and its hazards** — the top row of the issue stack shows its next step, not only its cause, so its guidance is on screen without expanding the stack. A failed operation is shown above the stack as a failure card with its cause, its next step and any one-click fix. The drift rows (`ManualDrift`, `SelfHealDisabled`, cluster `OutOfSyncManual`) normally end in "review the diff, then sync". They change when a sync would do more than reconcile drift: while the empty-render guard holds, no drift row (nor `StuckDriftLoop`) is shown because the guard explains the OutOfSync; when every resource requires pruning without the guard (a manual Application), the advice warns that a pruning sync could delete every listed resource, subject to direct Argo prune exclusions and confirmations (these do not protect contents of a pruned Namespace); when the Application carries a `SharedResourceWarning`, the advice says to resolve ownership first and names the other Application, since a successful sync can take over tracking unless `FailOnSharedResource=true` is set; while the other Application still declares them, its next sync can take tracking back; to leave them with that Application, it says to remove them from this Application's source before syncing. The shared-resource row gives the move order: Argo names the Application that tracks the resource now, so removing it from that one's source first could let its pruning sync delete the resource. The move advice is a 7-step numbered sequence under "To move it to this Application": (1) check this Application's sync options for `FailOnSharedResource=true` (stop unless taking ownership is intended and allowed); (2) note the resource's live UID first; (3) note the current tracker's auto-sync settings (including prune and self-heal), disable auto-sync if on, do not sync it manually during the move, and disable auto-sync in its ApplicationSet or parent Application template/Git too if managed; (4) confirm live auto-sync is off on the current tracker (ApplicationSet sync policies can block template updates), then finish or terminate any active or retrying operation and confirm none remains (disabling auto-sync does not stop a running sync); (5) confirm neither the tracker nor the resource is being deleted (stop and recover if deletion has started); (6) sync this Application, then confirm the live resource's tracking metadata names this Application and its UID is unchanged (if tracking did not move, the UID changed, or the resource is deleting, was deleted, or was replaced, stop and recover); (7) remove the resource from the old tracker's source, then restore its previous auto-sync settings. Resource rows defer their generic sync/create advice to the warning above when a sync hazard is present. The shared missing-resource helper accepts named `hazard` and `rolledBack` context. Rollback context warns that sync can recreate the missing resource and undo the rollback; when both contexts are supplied, hazard advice takes precedence. The resource-status explanation also prioritizes hazards for Missing or OutOfSync rows. The same hazards remove a failed sync's one-click fix (create the namespace, then sync with pruning) on the detail page and in cluster Issues. Cluster Issues carries the warning separately in optional `hazard`, also retaining it in the complete `action` text. Absence means no warning was supplied, not that syncing is safe; older producers omit it. The Issues UI shows the warning independently of any host-supplied diagnosis or next step. The detail page's failure card shows it as a warning under the title, ahead of the cause: a cause can end in its own sync advice ("Create it, or enable CreateNamespace=true … so Argo creates it on sync"), and the card's next step (including a remote Application's "create the namespace on the destination cluster") stays below it.

The cluster-wide **Issues** view reports Application error conditions even during Progressing health, and alongside Degraded health with Argo's health message preserved. Transient problems stay suppressed during Running operations and for non-failed suspended Applications; resource warnings remain visible in both states. A failed operation outranks Degraded health: its row is reported and the Degraded rollup is not, whether or not Argo wrote an operation message. A failed operation with a nonempty message suppresses only a SyncError whose message starts with "Failed sync attempt to" or "Failed last sync attempt to"; an unrelated condition (including an empty-render guard for a different revision) still surfaces. Independent operation and condition failures retain distinct issue IDs and guidance. With an empty operation message, the cluster view uses the actionable condition instead of a generic operation failure.

`SharedResourceWarning` and `OrphanedResourceWarning` remain warning-level findings in the `gitops_resource_warning` category, one issue per Application and warning type. `RepeatedResourceWarning` is info-level because an override can be intentional: it remains on the Application detail page, while the critical/warning-only live Issues stream (including MCP `issues` and `diagnose.relatedIssues`) excludes it from rows and totals. Its category remains `gitops_resource_warning` at classification. The message aggregates resource/owner evidence with at most three examples and a remaining count. Fingerprints depend only on the condition type, so changing resources or counts does not start a new alert episode. Onset uses the earliest valid lastTransitionTime currently reported for that type. Argo preserves the timestamp only when the incoming message equals the existing first condition's message for that type; changing counts or resource messages can reset onset while the issue ID stays stable. Orphan warnings retain Argo's orphaned-resource count: resources in the destination namespace that Argo CD doesn't associate with any Application, including resources whose tracker Argo does not watch. Repeated-resource guidance explains that Argo keeps the last rendered occurrence, including for single-source Applications; an override can be intentional. Shared-resource guidance carries `action_primary`, `action_secondary_title`, and `action_secondary` (camelCase on GitOps insights), with the move steps in order and the full joined guidance in `action`. It names the other Application(s) parsed from Argo's "is part of applications A and B" message. Argo's orphan condition carries only a count, so its guidance points to `argocd app resources <namespace>/<name> --orphaned` or the Application's orphaned-resources view in the Argo CD UI to see which resources. Orphan exclusions are configured through the AppProject's `spec.orphanedResources.ignore`, while `spec.orphanedResources.warn` controls warning emission.

**Structured remediation** — when the diagnosis pipeline recognizes a fixable failure (e.g. Argo operation error "namespace X not found"), the Issue carries a primary-blue action button that performs the fix in one click. Duplicate per-resource Missing issues + SyncError condition rows are then suppressed so the user sees one clear "create the namespace and retry" path instead of three.

While an operation is running, the page polls every 2s; otherwise on-demand.

### Per-resource health

The health chip on each managed resource (tree node, Resources table, per-resource Issues) comes from one of two places, and Radar tells you which:

- **Argo CD's own verdict.** Argo evaluates every managed resource it has a health check for (built-in checks for core kinds and many CRDs, plus your `resource.customizations`) and rolls the results up into the Application's health. Up to Argo CD 2.x this per-resource result was also written into the Application object (`status.resources[].health`), and that is what Radar reads.
- **Argo CD's verdict, read from its API server.** Argo CD 3.0 changed the default: the controller no longer persists per-resource health into the Application (`status.resourceHealthSource: appTree`, controlled by `controller.resource.health.persist` in `argocd-cmd-params-cm`). The app-level health still rolls up, but every managed resource in the object is left without one. When Radar sees that and can reach argocd-server, it asks the server for the same per-resource verdicts (the Application's `resource-tree`, which the server keeps in its own cache) and shows those. This works with the Argo CD integration connected (Settings → Argo CD), and, without any setup, on installs that allow anonymous read (`users.anonymous.enabled`); the credential-free read accepts argocd-server's default self-signed certificate, since it sends nothing that needs protecting. Once an anonymous read has succeeded, the connection counts as the integration: Settings shows it as connected with no token needed, and the Git-rendered diff works over it too. A reachable server that refuses the read (the default) stays "not connected" — reachability alone is not an integration. The answer is accepted only when it is about the same Application (matching UID) and the Application deploys to the connected cluster. With the integration configured and no usable answer (token rejected, server unreachable, a different install answering), the notice says so and why instead of quietly showing Radar's read.
- **Radar's own read.** When Argo's verdicts are not in the object and cannot be fetched, Radar reads the live resources itself through its issues engine (crash loops, image pulls, failed `Ready` conditions and so on) and reports what it finds. Those rows carry a **Detected by Radar** marker, and a notice above the Issues band says that the problems listed are Radar's findings. Radar only reports problems this way; it never marks a resource Healthy on Argo's behalf, and a resource it has nothing on is shown without a health value.

Two things follow from that. A resource Argo has no health check for (so Argo ignores it) can still show a Radar finding if it is unhealthy: that is Radar's read, not a change in Argo's verdict, and the marker says so. And an Application that deploys to another cluster gets neither: Radar can only read the cluster it is connected to, so it derives nothing and says why.

To see Argo's per-resource verdicts instead of Radar's read, connect Radar to your Argo CD server in Settings (the notice links there), or set `controller.resource.health.persist: "true"` in `argocd-cmd-params-cm` and restart the application controller. Radar switches to Argo's values automatically either way.

Flux records no health per object in its inventory. A managed object that is itself a Flux reconciler reports its own verdict from its conditions, as on its own page: a Kustomization, HelmRelease, source, ArtifactGenerator, or a Flux Operator ResourceSet, ResourceSetInputProvider or FluxInstance. A Flux Operator object with `fluxcd.controlplane.io/reconcile: disabled` reads as Suspended. Alerts and Providers have had no status since notification v1beta3, so they show a health only when `spec.suspend` is set (Suspended); otherwise they have none.

## Lifecycle awareness

When a GitOps resource is being deleted (`metadata.deletionTimestamp` set), its Sync and Health values are leftovers from the last reconcile *before* deletion was triggered. Showing them as if they're current produces contradictory state ("Syncing · Progressing · Terminating") that misleads operators into trying to fix routine sync problems on a resource the cluster is actively tearing down.

Radar treats Terminating as a distinct lifecycle phase that dominates other status:

- **Detail header**: orange `[Terminating]` chip replaces Sync/Health badges. Source / Revision / Last reconcile / Sync mode metadata swaps to `Pending deletion · Finalizers`, with the original fields behind a "Show pre-deletion metadata" toggle
- **Action buttons**: Sync, Reconcile, Suspend / Resume, Rollback, Sync-with-source disable with a tooltip explaining why. Refresh and Terminate stay enabled — they're read-only / cleanup-only verbs
- **Lifecycle banner**: a dedicated orange banner above the Issues band; pre-deletion failures collapse behind a `Pre-deletion issues (N)` disclosure
- **Severity ramp**: info <5min, warning 5-30min, alert >30min. Past 30min the Issue's Cause line names the controller responsible for the finalizer and reports its pod state ("helm-controller is not running in flux-system"). No matching pods in Argo CD’s conventional namespace is inconclusive: its controller may run elsewhere or outside the cluster (Amazon EKS Capabilities)
- **Fleet view**: `—` in Sync/Health columns, orange row stripe, `[TERMINATING]` chip in the leftmost slot, `Pending Nago` instead of "Last Sync"
- **Topology**: orange left-stripe on the root + children; stale sync/health chips suppressed
- **Cluster Audit**: `stuckTerminating` check across all typed K8s resources with the same 5-minute/30-minute thresholds, presented as Medium/High posture priority
- **Mutating ops** (`Sync`, `Reconcile`, `Rollback`, `SetAutoSync`, `SyncWithSource`) return `ErrResourceTerminating` (HTTP 409) on zombies, including over MCP

## Operations

### Argo CD

| Operation | What it does |
|---|---|
| **Sync…** | Opens a dialog with prune / dry-run / apply-only / force / replace / server-side apply. Prune starts off. Replace and Server-side apply start from the Application's `syncPolicy.syncOptions`; changing one keeps the Application's other options, listed read-only under **Also used for this sync**. A resource drawer's **Sync…** opens the same dialog when its host forwards the options (`argoSyncDialog`); otherwise it syncs at once with the Application's own options, without pruning. Force-only routes via `syncStrategy.hook.force` so PreSync / PostSync hooks still run; ApplyOnly uses `syncStrategy.apply` |
| **Refresh** | Re-fetches the source repo |
| **Hard refresh** | Sets `RefreshType=hard` to bypass repo-cache |
| **Terminate** | Cancels an in-flight operation |
| **Suspend / Enable auto-sync** | Suspend saves the whole `automated` block and removes it, or, for an Application an ApplicationSet owns, switches it off with `automated.enabled: false` (Argo CD 3.1+); Enable restores it. See [suspend and resume](#suspend-and-resume) |
| **Rollback** | Pick a prior history entry by ID (Argo numbers history from 0). Written the way argocd-server writes it: a sync operation pinned to that entry's revision(s) and source(s), apply strategy (hooks don't run), the app's sync options and no retry strategy, Prune / DryRun off unless chosen. Refused with 409 while auto-sync is enabled, as Argo CD refuses it; `automated.enabled: false` counts as off only on Argo CD 3.1+ controllers (older ones treat any automated block as on), while Radar's suspend removes the block unless an ApplicationSet owns the Application |
| **Selective sync** | From the Topology tab, mark individual resources and sync only those |

On Argo CD before 2.12, rolling back across a single-source/multi-source change or to a multi-source entry can deploy the wrong revisions or render nothing; with prune, it can delete resources. Radar cannot detect the controller version; the rollback confirmation warns when either the current Application uses `spec.sources` (even one source) or the history entry is multi-source. History exposes this as `rollbackMultiSourceWarning`; hosts pass it to `RollbackDialog.multiSourceWarning`. This remains a warning, not a refusal.

Rollback and enabling auto-sync on an Application with `automated.enabled: false` require affirmative `argoRollbackSync` support from the connected Radar. While capabilities load, the controls say “Checking this cluster's Radar…”. If capabilities fail, they say support could not be checked and ask you to refresh. Only a known absent flag shows the upgrade note. Confirmation/execution rechecks support; other features keep their existing loading behavior.

### How Radar performs Argo actions

Radar writes Argo CD operations straight into the Application through the Kubernetes API, as the signed-in user (impersonated when auth is on, including Radar Cloud), the way Argo CD core and `kubectl` do. It doesn't go through argocd-server, so it needs no Argo CD account or token and works on core installs. Kubernetes RBAC decides who may act: `get` and `patch` on `applications.argoproj.io`, which also allows editing the Application's spec, its project included.

**Still enforced**, by the Argo CD application controller when it runs the operation:

- **Sync windows** (controller enforcement since 2.11). A sync a window denies isn't refused: it waits as Running, shown as a `SyncWindowBlocked` issue, and runs once allowed.
- **AppProject limits** for the project the Application names: allowed destinations and the resource allow and deny lists. Source-repository restrictions apply to the spec, not to a source carried in the operation.
- **Source integrity** rules for Git sources the project's policy covers.
- **Controller events and `status.history`.**

**Not enforced**, because they live in argocd-server:

- **Argo CD RBAC**: local users, SSO groups and project roles.
- **argocd-server's request checks**: refusing a sync a window blocks right now, refusing local manifests while auto-sync is on, the server-wide switch that disables `Replace`, and resolving revisions through repo-server when the request arrives.
- **argocd-server's audit event** naming the user. The Kubernetes audit log records Radar's write under the impersonated user instead.

How each operation is written:

- **One conditional write, like argocd-server's `SetAppOperation`.** Radar refuses with 409 while another operation is queued or running. Otherwise one write installs the operation and clears the previous one's finished state, so a manual sync can't inherit an earlier automated sync's state. The write is conditional on `resourceVersion`; on a conflict Radar re-reads and repeats every check, up to three times.
- **Prune is off** unless asked for, in the dialog, REST and MCP, as in Argo CD's UI and CLI.
- **Sync options are inherited.** A sync that names none uses the Application's `syncPolicy.syncOptions`; a list replaces them for that sync (`[]` means none). Syncs also carry the Application's `syncPolicy.retry`.
- **An omitted revision deploys the commit Argo last compared** (`status.sync.revision(s)`), when that comparison was for the Application's current source(s). Otherwise the controller resolves the target when the sync runs. Refresh first if you need a newer commit. Radar's resource dry-run pins the same way, so it checks what the selective sync deploys. A hydrated Application (`spec.sourceHydrator`) syncs the hydrator's sync source, which Radar names in the operation, and is never pinned.
- **Revision overrides** are single-source only, and refused (409) while auto-sync is on unless it's a dry run, since auto-sync would revert them. The target compared against is the source's `targetRevision` (default `HEAD`), or `syncSource.targetBranch` for a hydrated Application.
- **A queued sync** (behind a sync window, say) deploys the source(s) the Application had when you asked; later source edits don't update it. Terminating it shows Terminating until a window allows the controller to act; what was already applied stays.
- **Attribution.** `operation.initiatedBy.username` is the user's email when Radar Cloud forwards one, otherwise the authenticated username, or `radar` without per-user auth; `operation.info` adds `Initiated via: Radar`. Anyone who may patch the Application can write any name there; the Kubernetes audit log is the authoritative record.

**Argo CD before 2.12:** a multi-source controller doesn't reliably honor the sources and revisions an operation carries; it may sync the spec's current ones. Radar can't detect the controller version.

#### Suspend and resume

- **Suspend** saves the whole `automated` block (`prune`, `selfHeal`, `allowEmpty`, …) in the `radarhq.io/suspended-automated` annotation and removes it. Removal works with any controller. The exception is an Application an ApplicationSet owns. There, an ApplicationSet that manages `prune` or `selfHeal` would put the block back, and Argo CD reads a block without `enabled: false` as auto-sync on. So Radar switches the block off in place with `automated.enabled: false`, keeping the other fields. Auto-sync then stays off only if the ApplicationSet doesn't overwrite `enabled`, which means ignoring `/spec/syncPolicy/automated/enabled` in `ignoreApplicationDifferences` (or a create-only policy): on each update the ApplicationSet replaces the spec with its template and keeps only the fields it ignores. When it doesn't, it writes the template back within about a second, so after an in-place suspend Radar re-reads the Application for up to 2 seconds and, if auto-sync is already back on, says so and names that setting instead of reporting a suspend. Argo CD added the field in 3.1. Radar dry-runs the proposed suspension, including the saved-settings annotations, to see whether the API server keeps the field. It then makes one write. Radar reports Kubernetes authorization and admission denials. When a webhook doesn't support dry runs, Radar removes the block as on older versions. On older versions the field is pruned, so Radar removes the block and the result says the ApplicationSet may turn auto-sync back on: nothing on those versions can keep it off. A newer CRD in front of an older controller (an upgrade in progress) keeps the field without honouring it. Suspending an Application whose auto-sync is already off changes nothing, so the saved settings can't be overwritten.
- **Enable** restores the newest settings it finds: a block switched off in place (`automated.enabled: false`, which it keeps minus `enabled`), else the saved block. An Application Radar never suspended gets `prune` and `selfHeal` off, as Argo CD's UI and CLI do: new commits sync automatically, but a live edit alone doesn't trigger a sync. The next sync, from a new commit, still overwrites any live edit to a resource it applies. Turn self-heal on in the Application's `syncPolicy` to have Argo revert live edits as soon as they happen.
- A parent ApplicationSet or Application may overwrite a child's auto-sync setting; an ApplicationSet may also control when the child syncs. When existing readable relationships name a parent, both **Enable auto-sync** and **Disable auto-sync** tooltips advise reviewing its template/policy or source first. For a known ApplicationSet parent, Enable also warns that pending changes may apply immediately and bypass rollout ordering. Parent ownership alone does not prove RollingSync is active. No additional parent reads are made.

### Flux

| Operation | What it does |
|---|---|
| **Reconcile** | Annotates `reconcile.fluxcd.io/requestedAt` to trigger a single reconcile |
| **Sync with source** (Kustomization / HelmRelease) | Requests the reconciles `flux reconcile --with-source` makes, upstream first: the source, then the resource. For a HelmRelease the source is its chart (the generated HelmChart of an inline `spec.chart`, named from the current spec, or the HelmChart / OCIRepository named by `spec.chartRef`), and a HelmChart's own source is reconciled before it, so a new chart version in the repository is picked up. A suspended or Terminating object anywhere in that chain fails the request with 409 before anything is written. Unlike the CLI, Radar does not wait for each step to finish. An ExternalArtifact comes from another controller, so only the resource is reconciled. Objects are patched at the API version the cluster serves |
| **Suspend / Resume** | Toggles `spec.suspend` |

### Action permissions

`GET /api/gitops/capabilities/{kind}/{namespace}/{name}` reviews named API operations at their served API versions as the caller. Every action needs `patch`; actions with lifecycle preflights also need `get`.
In user-token mode, people are checked with a `SelfSubjectAccessReview` using
only their own token, preserving the identity the API server authenticates.
An unavailable client or failed review leaves permissions unknown. A person
without a token also gets unknown answers. Actions are unavailable to
tokenless background identities, which can only read. Impersonated requests
use `SubjectAccessReview` with the same implicit authentication group as the
Kubernetes impersonated request.
Refresh only needs `patch`, and its capability check does not read the target.
Flux checks read the target as the caller to resolve any source reference. Flux
Sync with source also needs `get` and `patch` on every source it reconciles,
including each namespace: a HelmRelease using a HelmChart needs both the chart
and its upstream repository. ExternalArtifact is not read or patched. Capability action keys map selective sync to
`sync`, hard refresh to `refresh`, resource validation to `validate`, and the Flux
source chain to `sync-with-source`.

Each action has one of four answer forms:

- `{allowed:true}`: the required, known API operations passed permission checks.
- `{allowed:false, denied:[…]}`: operations checked and denied, as
  `{verb, group, resource, namespace, name, kind, source}` tuples. A denied read
  can prevent discovering later Flux source hops, so this is not guaranteed to
  list every missing grant. `source:true` marks a Flux source the action also reconciles.
- `{reason}`: unknown because a check failed or expired; permit an attempt.
- `{unsupported:true, reason}`: the action cannot run on this object or in this session regardless of role.

Each distinct operation is reviewed once per request. A confirmed Kubernetes authorization denial reading a Flux target denies
every action on that read and still reports a missing `patch`. Unexpected read
errors leave permissions unavailable. Sync with source on an object with no source Radar can reconcile
(for example, a Kustomization without `sourceRef`)
reports `unsupported` with a reason, and the action itself answers 400.
Disabled controls explain the denied permission. Controls stay enabled while the first check loads or fails. Failed refetches
preserve each action's last confirmed permissions or unsupported result for up to two minutes; after
that, the action becomes unknown and permits an attempt. Only a recent confirmed
denial or unsupported result disables an action. After a failed first check or
expiry, the detail page and open row action menu show “Couldn't check your permissions. You can still try.”
without disabling the unknown actions; initial loading and closed rows show no notice. Compact
denied actions expose their reason on touch and through an accessible description
before focus. Lifecycle restrictions still apply; Refresh and
Terminate remain available during deletion when permitted.
A connected Radar without the `gitopsActionCapabilities` feature flag retains
its existing action controls.

### Action errors

GitOps actions run with Radar's configured Kubernetes identity for the request.
Kubernetes authorization denials return HTTP 403 with `error_code: "rbac_denied"`,
a readable summary and the exact verb, resource, namespace and object name.
Recognized admission webhook and policy refusals return HTTP 403 with
`error_code: "admission_denied"` and a summary naming the object and the policy.
Both responses retain the original message as `error`. Sync and selective dry-run
errors appear beside the dialog controls. Notifications identify the original
request target, and **Error details** exposes the original message for copying.

If Flux Sync with source fails after requesting earlier reconciles, the response
and UI identify the accepted requests. Controller completion is reported by Flux.
The MCP `manage_gitops` tool returns the same classified codes. Its `raw_error`
field preserves the original diagnostic, including permission details added by
the authorizer. It includes any accepted reconcile requests in its error.

### Keyboard shortcuts (per-app detail page)

| Key | Action |
|---|---|
| `s` | Sync (opens the options dialog for Argo) / Reconcile (Flux) |
| `r` | Refresh (Argo) |
| `Shift+R` | Hard refresh (Argo) |
| `t` | Terminate running sync (Argo, only when an op is in flight) |

## Argo CD API integration (deep diff)

Radar's inline field-level drift approximates desired state from the
`kubectl.kubernetes.io/last-applied-configuration` annotation — absent under
server-side apply and Helm-installed resources. Connecting Radar to the
argocd-server API upgrades the Changes tab with the **canonical Git-rendered
diff**: desired (rendered from Git, with Argo's own normalizations and every
`ignoreDifferences` rule applied — including jq rules Radar can't evaluate)
vs live, per managed resource, as a full YAML line diff.

The same connection lets you compare the Kubernetes resources Argo renders at
two retained Git sync revisions — both in an application's **Deploys** tab
(against the previous sync) and inline in a GitOps Application's **Activity**
tab (against any other eligible retained revision via `previousSyncID`). A
Kustomize image override, for example, appears as a change to the workload's
container image. Expand **Deployment metadata** to inspect changes to the
`build.run.url`, `deployment-id`, and `deployment-timestamp` annotations. Other
annotations and labels remain with their resource. A change confined to
annotations on a pod template can still trigger a rollout.

This comparison works for retained syncs on a single Git source targeting the
connected cluster (adjacent by default, or any pair of distinct revisions when
`previousSyncID` is specified). Both history entries must match the Application's
current rendering options. Argo CD history does not record each revision's
historical destination namespace; both commits are rendered on demand using the
Application's current source settings, destination namespace
(`spec.destination.namespace`), renderer, and dependencies. Changes to the
tracked tag or branch are supported because Radar requests each commit by SHA.
Use workload **Revisions** to inspect the pod templates the controller retained.
Without an Argo API connection, the sync can still link to the commits and their
comparison on supported Git hosts.

Setup (Settings → Argo CD; the API is `PUT /api/integrations/connections` in
local CLI and Desktop, and `PUT /api/integrations/argocd` in Radar Cloud):

1. Create a get-only local account in `argocd-cm` (`accounts.radar: apiKey`)
   and grant it `p, role:radar, applications, get, */*, allow` in
   `argocd-rbac-cm`, then mint a token
   (`argocd account generate-token --account radar`). A project-scoped token
   works too. Don't use an admin/personal token.
2. Enter a trusted Argo CD server URL reachable from Radar, then paste the
   token or choose **Connect using CLI token** for that server. Discovery works
   only without a token. If you previously used discovery with a token, enter
   the URL and supply the token again. Prefer HTTPS with a trusted certificate.

For the shared `PUT /api/integrations/argocd`, send `argoCdUrl` and
`argoCdInsecureTls` on every save. Omission resets them to an empty URL
and false. Omit `argoCdToken` to keep the saved token on the same origin,
or send an empty string to remove it. For CLI import, send `useCliToken: true`
with the explicit URL and omit the token. CLI import wins over a token on
the shared endpoint. The local profile endpoint rejects that combination.

Before a Helm upgrade, set `argocd.url` if you use `argocd.token` or
`argocd.existingSecret`. Rendering fails without the URL. For environment
configuration, set `RADAR_ARGOCD_URL` alongside the token or token file.

For Desktop or CLI with a cluster-only Service, follow the
[local migration steps](configuration.md#local-integration-connections).
Automatic port-forwarding through discovery is unavailable with a token.

Behavior and guarantees:

- The token is transport, not authorization: for `resource-diff`, every request
  passes Radar's own per-user RBAC (Application access + a `get`
  SubjectAccessReview on the target resource's kind) before Argo is consulted.
  For `sync-diff`, Radar authorizes access to the Application (and its
  namespace pin) before rendering, then filters every rendered object through
  per-resource Kubernetes RBAC and namespace-pin checks before returning any
  change (omitting unauthorized resources). Users can never see manifests
  through Radar's token that Radar's RBAC would deny.
- **Secret manifests are structurally redacted** — for top-level Secrets,
  `data`/`stringData` values are masked per key: a value that is the same on
  both sides reads `<redacted:unchanged>`, and a value that differs reads
  `<redacted:desired>` and `<redacted:live>` in `resource-diff`, or
  `<redacted:before>` and `<redacted:after>` in `sync-diff`. Because standard
  Argo CD `/manifests` responses pre-mask top-level Secret values (replacing
  each value with `++++++++`) before Radar receives them, `sync-diff` reliably
  detects added or removed Secret keys and metadata changes, whereas value-only
  rotations of an existing key may appear unchanged unless the Argo CD server
  returns distinct values. In `sync-diff`, whole `Secret` or `SecretList`
  objects embedded inside custom resources are instead stripped to opaque
  `{apiVersion, kind}` placeholders (reported via `secretsMasked: true`), so
  value changes inside embedded Secrets are not shown. There is no un-redact
  option.
- Local CLI/Desktop tokens live in `~/.radar/clusters.json` (written `0600`)
  and are never returned by Settings APIs. Unchanged credentials are preserved;
  explicit removal deletes only this context's saved settings and credentials.
- A token is bound to the server it was issued for: changing the Argo CD URL
  origin requires replacing or clearing the token.
- On local CLI/Desktop, every saved token is stored for one kubeconfig context and bound to that
  cluster's identity. If the identity changes, the connection pauses until you
  review it in Settings, so the token is never sent to another cluster's
  argocd-server (see [cluster identity and recovery](configuration.md#cluster-identity-and-recovery)).
  Explicit endpoints can be reused across contexts through **Copy settings
  from…**, creating independent settings whose later edits affect only that
  context. Older global settings are imported
  automatically only when kubeconfig has a single context; otherwise choose
  **Previous global settings** in the same picker.
- Argo CD *core* installs have no argocd-server — Radar degrades to the
  annotation-based drift view. Same when the server is unreachable or the
  token expires; the Changes tab keeps working, only the deep diff goes away.

### When Radar connects, and what pages do while it can't

With a configured Argo CD URL, Radar connects in the background at startup,
after a context switch and after a settings save. Use the final URL directly.
A redirect may change the path but must keep the same scheme, host and effective port.
With neither a URL nor a token, Radar can discover a server for anonymous
reads, including via port-forwarding outside the cluster. Page loads never
wait for this connection.

What an Application page does meanwhile:

- **Connecting** (no connection yet, nothing has failed): the page says Radar
  is still connecting and asks again every 2 seconds.
- **Retrying** (argocd-server didn't answer, refused the connection, or a
  proxy in front of it answered 502, 503 or 504): the page shows why Argo's
  answer is missing and asks again every 30 seconds. Radar re-checks the
  server at most every 30 seconds, and only while a page has asked in that
  time, so a closed page stops the retries. Only the page whose own read
  failed keeps asking; pages for other Applications that loaded fine don't.
- **Settled**: once Argo's answer is in, or the failure needs you (a rejected
  token, a certificate Radar can't verify), the page stops asking.
- **Radar didn't answer** (the page's own request to Radar failed while it was
  waiting): the page asks again every 30 seconds until Radar answers. It
  stops if Radar answers that the Application is gone or that you can't read
  it.

A timed-out per-resource health read is reused for up to 15 seconds, so
requests that arrive after it, from the same page or other viewers, don't each
wait out their own attempt. Requests that arrive at the same moment still read
separately. Settings shows the last failed read until a read succeeds, or
for two minutes after the last page stopped asking.

The gitops-demo cluster mints a ready-to-use token into
`scripts/gitops-demo/.radar-argocd-token` (see the demo section below).

### Provisioning the token per deployment shape

Settings edits are for local CLI/Desktop. Shared OSS installations are
operator-controlled and read-only in Settings. Pick by how Radar runs:

| Deployment | How to provision | Notes |
|------------|------------------|-------|
| **Local / desktop** | Settings → Argo CD (set the URL, then paste or choose "Connect using CLI token") | Interactive; per-context settings persist to `~/.radar/clusters.json`. |
| **In-cluster** | Helm `argocd.url` with `argocd.existingSecret` (or `argocd.token`) | Declarative, survives restarts, read-only in the UI. |
| **Radar Cloud** | The customer's in-cluster Radar carries the token (as above); the token never reaches the hub. | Same env path; the hub proxies to the binary, which holds the credential. |

When a token is provided via the environment, the integration becomes
**environment-managed**: the Settings card renders read-only and `PUT
/api/integrations/argocd` returns `409` — the deployment is the source of truth.
The env token is held in memory only, never written to any local Radar file.
On local CLI/Desktop, environment overrides apply only to the launch context
and target, not every context subsequently selected. See
[local integration connections](configuration.md#local-integration-connections).

Environment variables (read once at startup):

- `RADAR_ARGOCD_TOKEN` — the API token. `RADAR_ARGOCD_TOKEN_FILE` (a mounted-secret
  path) takes precedence and is preferred — a file isn't exposed via
  `/proc/<pid>/environ`.
- `RADAR_ARGOCD_URL` — explicit `argocd-server` URL; required with a token or
  token file. Use HTTP or HTTPS without embedded credentials, query parameters
  or fragments. Setting only the environment URL blocks the integration
  until the token is provided or the override is removed. The chart emits
  `argocd.url` only with a chart-managed token. For mounted files, set both
  `RADAR_ARGOCD_TOKEN_FILE` and `RADAR_ARGOCD_URL` in `env`.
- `RADAR_ARGOCD_INSECURE_TLS` — `true` to skip TLS verification (self-signed
  server). Leave unset otherwise; it exposes the token on the path to the server.

Helm (`deploy/helm/radar`), preferring a pre-created Secret so the token never
lands in the release state:

```yaml
argocd:
  existingSecret: radar-argocd-token   # Secret with a `token` key (recommended)
  # token: argo_xxx                    # or inline (dev only — lands in release values)
  url: https://argocd.example.com
  # insecureTls: false
```

Scoping and lifecycle:

- **Scope the Secret per cluster.** The token authenticates to *one* `argocd-server`;
  configure the matching URL and Secret together for each deployment.
- **Rotation requires a pod restart** — env vars and Secret-backed env are read at
  startup and don't hot-reload. Roll the Deployment to pick up a new token.
- **Invalid env config fails closed.** If the env vars are set but don't resolve to
  a usable token (unreadable/empty file, invalid URL, non-boolean TLS), Radar does
  NOT fall back to a previously UI-set on-disk token — it disables the deep diff
  (annotation-drift fallback) and surfaces the reason on the Settings card. Fix the
  deployment and restart. Removing the env vars entirely returns control to any
  on-disk config; on a persistence-enabled deployment, clear both to fully remove a
  credential.
- Deep-diff cross-cluster destinations are refused: a Radar SAR can only authorize
  a read against its own cluster, so Applications targeting a remote
  `spec.destination` fall back to annotation drift.

## Cross-linking from the rest of Radar

The GitOps tab isn't the only place GitOps ownership matters. Surfaces across Radar know about GitOps and route into the right detail page when they should:

- **K8s resource drawer** — the header chip reads `relationships.ownership.manager` ([states](ownership.md#what-manages-an-object)): **Managed by** for `agree`, **Listed by** for `listed` and `shared`, **Tracked by** for `claimed` and `disagree` (with a warning for `disagree`), and **via <Kind>** when a controller ancestor answers. `unknown`/`none` show no chip; native Helm keeps its Helm chip. The tooltip says what names each manager; the manager's sync status shows only for `agree`. Several candidates open a menu naming each; only managers Radar found are linked, and an Application's namespace is never guessed. Older Radars without the answer keep the metadata-based chip. For a Flux manager, the tooltip of a **Tracked by** chip says what its inventory shows. A Kustomization whose `status.inventory` doesn't list the object usually means the object was removed from the source while `prune: false`, or the latest apply hasn't finished. For a HelmRelease, the usual causes are a Helm hook, an object kept by `helm.sh/resource-policy: keep`, or an unfinished release. When Radar can't read an inventory at all, the tooltip says so: a Kustomization records one once an apply succeeds, and a HelmRelease from Flux 2.8, whose helm-controller records it at each install or upgrade, so one on older Flux, or not upgraded since then, has none. An inventory with an entry Radar can't parse reads the same way.
- **Flux `dependsOn`** — a Kustomization or HelmRelease listed in another one's `spec.dependsOn` shows that one under **Required By**, and the dependent shows it under **Depends On**. Only the same kind counts, as in Flux; an entry without a namespace means the dependent's namespace. The Revision section of both drawers is open by default and marks an attempted revision that differs from the applied one (for a HelmRelease, the deployed chart version, or `status.lastAppliedRevision` when there is no release history) as **not the last successful apply**. Flux records the applied revision only after the apply and its health checks succeed, so the attempted revision's objects may already be in the cluster.
- **Flux drawers** — the Kustomization and HelmRelease drawers list `status.inventory`, the objects the last apply recorded, when the controller records one, with the count in the section title.
- **Related Resources in the resource drawer**:
  - **Owner** and **Children** come from owner references, the links Kubernetes' garbage collector follows. A Deployment's or Rollout's old ReplicaSets (no Pods, not the current revision) sit behind *Show N older ReplicaSets*.
  - **Managed By** names the managers whose recorded lists (`status.resources`, `status.inventory`) name the object, plus other controllers that manage it without an owner reference (a cert-manager Certificate for its Secret). **Manages** on a manager lists its members, capped at 500 (`500+`). A recorded list is what the controller compared or applied, so it can include objects it doesn't sync ([ownership](ownership.md#the-model)).
  - The group is titled **Listed By** when every entry is a manager whose list names the object while its metadata doesn't confirm it (`listed`, `shared`, `disagree`, no via), as the chip words it.
  - Managed By is hidden only when the chip already says the same: a direct `agree`/`listed` answer whose single manager equals the group's single entry, with no manager coverage note.
  - When Radar couldn't check everything a group needs (a kind it doesn't collect, a namespace outside its scope, a manager kind loading or refused, a list for a cluster it can't confirm is this one), the group says so rather than showing a short list as complete. An unreadable list and a manager kind discovery missed appear only in the hint, since either could name any object; a manager whose list can't be read still appears where the graph links it.
  - Flux records no destination with its inventory, so after a `spec.kubeConfig` change the list names the previous destination's objects until the next reconcile.
- **Argo CD external links** — `link.argocd.argoproj.io/<name>` annotations (`url` or `title|url`) on any object show under **External Info** in its drawer and on the Pod, workload, Job and standard full pages (not the CloudNativePG Cluster, kagent Agent, Substrate WorkerPool, Capacity NodePool or GitOps detail pages), with Argo CD's titles and order. Only `http` and `https` addresses become links; other values show as text.
- **Topology** — clicking an Argo / Flux CR node opens its GitOps detail page directly, not the generic drawer
- **Timeline** — lane labels for Argo / Flux CRs route to detail
- **Helm view** — releases installed by Flux's helm-controller (detected via a HelmRelease CR lookup keyed by `<storageNamespace>/<releaseName>`, since Flux's labels live on the *managed* resources, not the release Secret) carry a `Flux` badge in the list and an amber `Managed by Flux · ns/name` link in the drawer, warning that `helm upgrade` would be reverted at the next reconcile
- **Flux source CR drawers** — Related Resources › **Required by** lists the Kustomizations, HelmReleases and HelmCharts that read the source, within Radar's namespace scope. Answers "if I edit this, what gets affected on the next reconcile?"

## Revert warnings before a write

Before Radar writes to an object a GitOps controller or a Helm release owns, the dialog says what will happen to the change: **will revert**, **may revert**, an informational note, or nothing, with the reasons and a link to the owner. Set image and the Diagnose **Apply** dialog use it. A possible revert asks for an acknowledgment, which clears whenever the verdict changes.

Radar's caches strip `managedFields` and the last-applied annotation, so the browser asks the server: `POST /api/gitops/write-evidence` with `{kind, group, namespace, name, paths[], owner?}`. The server reads the target, and its Argo CD Application or Flux Kustomization/HelmRelease owner, **as the caller**, and returns per field path:

- whether the path is in the last client-side apply (`present` / `absent` / `no-annotation`);
- which field managers own it, and whether one is the owner's own controller (`approximate` when a manager owns only an ancestor or part of the path, e.g. one container's image under `containers[*]`);
- whether an ignore rule covers it: `effective` (Argo `ignoreDifferences` with `RespectIgnoreDifferences`, Flux `driftDetection.ignore`, or a reconcile opt-out annotation; Flux's `ssa: IfNotPresent` is read from the live object, which doesn't prove the source declares it, so it stays **may revert**), `comparison-only` (Argo without `RespectIgnoreDifferences`: self-heal won't react, the next sync overwrites), or `unevaluated` (a jq rule, a rule that covers only some of the entries a wildcard matches, or a Flux Kustomization's `spec.ignore`, which Flux documents as keeping a live edit but which hasn't been checked against a live controller). Argo's instance-wide ignore rules in `argocd-cm` aren't read, so a field only they cover still reads as the source setting it. `RespectIgnoreDifferences` counts only from the Application's own sync options: Argo reads it from the sync operation, never from a resource's `sync-options` annotation. Argo matches a `managedFieldsManagers` rule against the field's live owner, and the write makes Radar the owner, so a rule naming another manager doesn't count and one naming Radar's own (`radar`) is `unevaluated`. Argo rules match `group`/`kind` `"*"`; Flux targets are anchored regular expressions, as in Kustomize;
- a wildcard path (`containers[*].image`) is judged per entry of the live object: the source must declare every container, or a rule cover every container, before the verdict is certain. When the source declares only some, the field is `partial` and the verdict is **may revert**; a wildcard that matches nothing (no init containers) is `empty` and adds no verdict. Set image uses the wildcard only until the dialog lists the containers; then it asks about each container by name (so the evidence can't predate the list) and judges the ones you change;
- and the owner's sync policy (auto, self-heal, prune, suspended).

The response also includes `manager`, the server's answer from the live target ([states](ownership.md#what-manages-an-object)); it replaces whatever the browser cached or sent as a hint, and its lead picks the policy read. `ownerTracksTarget` says whether that Application's status lists the target. The dialog asks every time it opens. If the server couldn't finish (`managerUnavailable`), or the request fails while the cached answer names a manager, the dialog asks for an acknowledgment instead of trusting the old answer, says why in words, and, when the cause is passing (still loading, a read that failed), to reopen it. A failed request while the cached answer names no manager stays quiet: an object adopted since the cache last saw it goes unwarned, accepted so a flaky request doesn't warn on every edit.

| Answer | Field write | Delete |
|---|---|---|
| `agree` | from the field evidence and policy; can be **will revert** | **will revert** with self-heal, else **may revert** |
| `listed` | **may revert**: Radar can't confirm the manager applies the object | same |
| `claimed` | **may revert** | same |
| `disagree`, `shared`, several claims | **may revert**, naming every candidate and linking each one Radar found; no one candidate's exemption applies | same |
| via an ancestor, no claim on the object | note: generated from the parent | note: its controller recreates it (a CronJob's Job isn't recreated) |
| chain Radar couldn't read | **may revert** | same |
| `unknown` from coverage gaps, `none` | nothing | nothing |

Helm annotations beside an Argo CD or Kustomization manager (an adopted install) keep **may revert** even when that manager ignores the field. The answer is the caller's: with `narrowed` it may be incomplete, and a manager they can't read may still revert a change the visible one exempts. Status writes, new child objects, operator-owned deletes and empty wildcard paths keep their own rules. Values from a newer Radar this UI doesn't know count as unconfirmed; older Radars without `manager` keep the previous classifier.

It never returns managedFields or last-applied content, only these facts. Bodies are capped at 16 KiB (413) and at 64 paths; unknown fields are rejected (400). Wildcards in one request expand to at most 256 live entries; a path past that carries an `error` (read as **may revert**) instead of a verdict. Kubernetes 403/404 pass through.

The classification is `evaluateGitOpsWriteGuard` in k8s-ui (`utils/gitops-write-guard.ts`), shown by `GitOpsWriteWarning`; the hook is `web/src/hooks/useGitOpsWriteGuard.ts`. Ownership comes from the manager answer when present, with browser-side parent lookup retained only for older Radars. When the server hasn't built either yet, the parent can't be read, or the server reports a manager the browser can't resolve (the Diagnose run's `managedBy`), ownership is treated as unknown: **may revert**, with an acknowledgment. A Radar without the endpoint (no `gitopsWriteEvidence` capability) gets the same conservative warning, whose reason says it needs a newer Radar; the write itself still works. The copy never promises a change won't be reverted.

## Changes made outside Flux

A Flux Kustomization or HelmRelease detail page has an **Outside Flux** tab. It lists the fields of the objects the root manages that a person's tool wrote, rather than Flux. When there are any, the header shows **N objects changed outside Flux**, leaving out changes the root's policy leaves alone (drift-ignore rules, an object that opts out of reconciliation, a suspended root). When the scan was partial (cut short, denied, failed, or members it couldn't list or resolve, hidden ones and those outside `--namespace-scope` included) the counts read **≥N**; when Radar checked no object (another cluster, no inventory, every LIST denied), there is no count.

- **Evidence.** Kubernetes records which field manager last wrote each field (`metadata.managedFields`); Radar's caches strip it, so the tab lists the members' metadata live, as you, one LIST per resource and namespace by the root's Flux labels (`helm.toolkit.fluxcd.io/name` / `kustomize.toolkit.fluxcd.io/name` and their `namespace`). The members come from the GitOps tree, and a listed object that isn't one of them is left out even when it carries the labels; a HelmRelease whose inventory Radar can't read is checked for common kinds (Deployment, StatefulSet, DaemonSet, Service, ConfigMap, Ingress, CronJob, Job, ServiceAccount, Role, RoleBinding, PersistentVolumeClaim) in its target namespace.
- **What counts as a hand edit.** Managers whose name starts with `kubectl`, Lens (`node-fetch`), k9s, OpenLens, Headlamp, the Kubernetes dashboard and Radar's own writes. The root's controller (`helm-controller` or `kustomize-controller`) is not reported. Other controllers, operators and the `helm` CLI (often the install from before Flux adopted a release) are listed under **Other controllers and tools** with an object count, never as edits. Writes through the `status` subresource are controllers' and are left out. A write through `scale` is classified by its manager like any other, so `kubectl scale` is listed and an HPA's scaling falls under other controllers.
- **Fields Flux owns too.** A write that changes a value takes the field from every other manager, so when Kubernetes lists both a person's tool and the root's controller as owners, the edit has since been made in the source too, and it isn't listed. List members owned one by one, such as finalizers, are compared one by one.
- **Emptied containers.** When one manager owns only a map or list whose keys another manager now owns (Kubernetes keeps that entry after the keys move), it changed no value and isn't listed. A field with a single owner of its whole value, such as container `args`, a Service `selector` or Ingress `rules`, is listed.
- **Folded actions.** A `kubectl rollout restart` annotation, Lens's edit-marker label and a Flux reconcile request annotation change no desired state; they are counted in a folded line, not as edits. An entry that mixes them with real fields reports the real fields only.
- **Values.** managedFields carry no values, so there is no "old → new". The current value is shown only for `spec.replicas`, container images and resource requests and limits; never env values, labels, annotations or data. Radar reads an object in full, as you, only when a hand edit touched one of those fields or the release's drift `ignore` rules name the object; when that read fails, the value isn't shown and the field doesn't read as ignored.
- **What Flux does**, from the root's policy, in the present tense: a HelmRelease with `driftDetection.mode: enabled` reverts the field on its next run only if the chart sets it (helm-controller's drift detection compares only the fields the chart renders), so an edit still listed after a run stays; `warn` reports the drift and leaves it, `disabled` or unset leaves it until a Helm upgrade or rollback, which resets it if the chart sets it; a Kustomization may overwrite it on its next run. A path covered by the release's drift `ignore` rules reads as ignored, and when one edit touched both covered and other fields, they get separate rows. An object opted out with a reconcile annotation (`kustomize.toolkit.fluxcd.io/reconcile: disabled`, `kustomize.toolkit.fluxcd.io/ssa: Ignore`) reads as opting out of Flux reconciliation. `ssa: IfNotPresent` does not: Flux reads it from the source, so one added by hand protects nothing, and Radar says it can't confirm where it came from. `helm.toolkit.fluxcd.io/driftDetection: disabled` only excludes the object from drift detection, and reads that way: a Helm upgrade or rollback still resets the fields the chart sets. While the root is suspended, Flux changes nothing until it resumes; other writers still can. When Radar can't tell (it couldn't read the policy or the object, an ignore rule that would cover the field selects objects by label or annotation, or the path is too deep to check), it says so. The time under each tool is that manager's last write to the object, which Kubernetes records per manager, not per field.
- **Flux reported drift.** `DriftDetected` Warning events on the root are listed above the table. Radar reads at most the 5 newest events for the object, as on the Activity tab.
- **Bounds and coverage.** At most 40 LISTs, 2,000 objects (those that carry the labels but aren't members included) and 8 seconds per request; each LIST asks for no more than the objects still allowed and pages on. Nothing is cached on the server, so a change to your access applies on the next request (requests of yours for the same root that arrive while one is running share its answer); the page's header count and tab share one request, and a Flux suspend, resume or reconcile from Radar refreshes it. A root that applies to another cluster (`spec.kubeConfig`) is not scanned, and when Radar can't read a Kustomization's inventory (Flux records one once an apply succeeds), the tab says its objects are unknown. A kind that can't be listed (the tab says whether your access or Radar's own was denied), a list that failed for another reason, a kind Radar can't resolve and a truncated scan are named under the list, as are members the LIST by Flux's labels didn't return (their labels were removed by hand and Flux hasn't re-applied them, or the object is gone), up to 20 by name. **Secrets are never listed**: a LIST would return their data.
- **On the resource itself.** A resource Radar names a Flux Kustomization or HelmRelease as its own manager for (listed in its status, or labelled by one that exists here, not inherited from a parent such as a Pod's Deployment) shows **Edited outside Flux · <field> · <tool>, <age>** next to the GitOps chip, for its newest hand edit, leaving out edits the root's policy leaves alone (drift-ignore rules, an object that opts out, a suspended root); the tooltip lists every edited field. It reads only that object and its Flux root, as you (`GET /api/gitops/field-writers/{kind}/{ns}/{name}`), and never for a Secret.
- **Without authentication** the LISTs use Radar's own identity, like every other read, and the answer holds only manager names, times, field paths and the allowed values.

## MCP integration

`manage_gitops` MCP tool exposes the Argo CD and Flux actions to AI agents with per-action input validation:

- Argo: `sync`, `refresh`, `terminate`, `rollback`, `suspend`, `resume`
- Flux: `reconcile`, `sync-with-source`, `suspend`, `resume`

Where Sveltos is installed, `manage_sveltos` pauses and resumes its profiles.

Argo `sync` doesn't prune unless `prune: true`, and uses the Application's own sync options unless `sync_options` names others. See [How Radar performs Argo actions](#how-radar-performs-argo-actions).

`get_resource` Summary carries lifecycle signal (`terminating`, `finalizers`) so AI agents can distinguish a zombie from a live resource and won't suggest `Sync` on something pending deletion.

See [MCP server](mcp.md) for the full tool list and security model.

## Demo cluster

`make gitops-demo` bootstraps a `kind` cluster pre-loaded with Argo CD + Flux + a curated set of fixtures covering every UI state the GitOps tab needs to render. Defaults to Argo CD `v3.5.2` + Flux `v2.4.0`; override Argo with `ARGOCD_VERSION`.

```bash
make gitops-demo              # bootstrap + apply fixtures
make gitops-demo-drift        # induce stable drift on guestbook-drift
make gitops-demo-down         # teardown
make gitops-demo-status       # inventory what's installed
```

Fixtures cover healthy + drifted + broken-sync + broken-path + manual-sync + suspended + rollback history + ApplicationSet → 3 children + Flux Kustomization with `dependsOn` chain + HelmRelease (managed-resources tree) + Flux zombie (Terminating lifecycle) + broken Kustomization (missing namespace) + broken HelmRelease (no-such-version, retry counter). See `scripts/gitops-demo/README.md` for the full matrix.

## RBAC

Reading status only needs the default ClusterRole's read access on `argoproj.io` / `*.toolkit.fluxcd.io` / `*.projectsveltos.io` (enabled by default in the Helm chart's `rbac.crdGroups.argo` / `.flux` / `.sveltos`).

Kubernetes RBAC controls [GitOps actions](#action-permissions). Standard
Radar Cloud Owners receive the [managed Argo CD and Sveltos grants](../deploy/helm/radar/README.md#cloud-owner-permissions).
Flux uses the caller's Kubernetes roles. For a shared Radar install with
authentication disabled, actions use Radar's ServiceAccount. Configure that
account's grants with `rbac.additionalRules`.

Lifecycle Issues check finalizer owners through Pods in `argocd` and `flux-system`. Without access, the Issue still appears without the controller status.

## Single-cluster scope

Radar shows GitOps connections only when the controller and managed resources live in the same cluster. ArgoCD's hub-spoke pattern (controller in one cluster, workloads in another) means Application → resource edges won't render when you're connected to the ArgoCD hub. Flux typically deploys to its own cluster, so connections usually work.

## See also

- [MCP server](mcp.md) — how AI agents drive GitOps operations and read lifecycle signal
- [Integrations & CRDs](integrations.md) — full CRD support matrix for Argo CD, Flux, and everything else
- [Configuration](configuration.md) — cluster connection, multi-context kubeconfig handling
