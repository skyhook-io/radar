# Sveltos

## Resources

| Resource | API Group | Topology | Drawer | GitOps |
|----------|-----------|----------|--------|--------|
| ClusterProfile, Profile | `config.projectsveltos.io/v1beta1` | Generic | Yes | Rows and profile details |
| ClusterSummary | `config.projectsveltos.io/v1beta1` | Generic | Yes | Delivery by cluster |
| SveltosCluster | `lib.projectsveltos.io/v1beta1` | Generic | Yes | Links from delivery targets |
| Set, ClusterSet | `lib.projectsveltos.io/v1beta1` | Generic | Yes | Targeting explanations (`spec.setRefs`) |
| Classifier | `lib.projectsveltos.io/v1beta1` | Generic | Yes | Classification rules, assigned labels and per-cluster results |
| ClusterConfiguration | `config.projectsveltos.io/v1beta1` | Generic | Yes | What each profile applied to a cluster |
| ClusterReport | `config.projectsveltos.io/v1beta1` | Generic | Yes | Dry-run plans, with Secret-bearing diffs withheld |

## GitOps views

On the management cluster, **GitOps** shows Sveltos ClusterProfiles and Profiles. Select **Sveltos** in the Tool filter to see them together. Destination counts the last targets Sveltos recorded in the profile's `status.matchingClusters`. Sync shows reported delivery, failures, resource and Helm conflicts, blocked or in-progress targets, targets that haven't started or whose state is unknown, and observed cleanup. Health is empty because these rows describe delivery. A profile that failed to deliver, or conflicts with another profile, counts in a red **Failed** tile rather than Out of sync; the tile shows whenever the list has Sveltos rows, and the **Degraded** tile hides when no row on the list has a health value. A Helm source shows the declared chart repository and version, labelling templated fields as set per cluster. Radar masks chart repository URL credentials on the board and in summaries and configuration. The profile’s **YAML** tab shows the object as stored. Raw manifests sourced from ConfigMaps or Secrets show a reference count.

The **Clusters** scope lists the managed clusters: every SveltosCluster registration the caller can read, and any Cluster API Cluster a readable profile targets. Each row shows the connection (readiness and connection status as one badge, with Sveltos' failure message when it can't reach the cluster), Kubernetes version, push or pull mode, with the agent's last report for pull mode, how many profiles target the cluster, and a delivery badge with problem counts and a short reason when available. Hover or focus the reason to read the full controller message. Clusters with `connectionStatus: "Down"` or `ready: false` sort first, followed by clusters with a failed, conflicting or blocked profile. An empty complete cluster rollup reads **No profiles**. Where Radar couldn't read a namespace's profiles or summaries, counts are lower bounds or **Unknown**. A cluster's page puts connection and Kubernetes version in the header and shows delivery counts and filter chips above the profile list. The list shows each profile's state for that cluster (including rollout position and unreconciled drift), linking to the profile with the cluster pinned; **Applied** loads the objects and Helm releases recorded in the cluster's `ClusterConfiguration` on demand, linking management-cluster (`Local`) objects to Radar's drawer while leaving remote objects plain text; and **YAML** shows the cluster object. A Cluster API target’s Sveltos connection status is unknown. Radar uses the CAPI object, when readable, for registration and eligibility facts.

Open a profile for its selector, explicit cluster and set references, dependencies, sync mode, stop-matching behavior (`WithdrawPolicies` by default removes deployed objects when a cluster stops matching; `LeavePolicies` leaves them in place), rollout limit and tier. **Managed by** links to an Argo CD Application or Flux reconciler when Radar's ownership answer identifies it. The **Clusters** tab links to the cluster registrations and shows feature statuses, Helm release status and errors, dependency messages and cleanup. Cleanup shows recorded blockers and whether objects are being removed or left in place. **Spec** and **YAML** show the profile configuration and the full object. Stuck deletions of `ClusterProfile`, `Profile`, `ClusterSummary`, or `SveltosCluster` objects name the responsible Sveltos controller (`addon-controller` or `sc-manager`).

## Why a cluster is targeted

On a cluster’s **Profiles** tab, expand a recorded profile and select **Why targeted?** to inspect the cluster’s label values alongside the profile’s selector clauses. On a profile’s **Clusters** tab, open **Why isn’t a cluster targeted?** to find readable registrations outside its recorded `status.matchingClusters` (the profile’s `/targeting/candidates` route). Both paths fetch the named cluster’s explanation on demand (the profile’s `/targeting?target=<type>/<namespace>/<name>` route).

Radar evaluates targeting rules on the server:
- A namespaced `Profile` only targets clusters in its own namespace; a cluster in another namespace immediately reads as a non-match.
- Otherwise, a cluster matches if any of `spec.clusterRefs` (with `Profile` forcing the reference namespace to the profile’s namespace), `spec.setRefs` (`status.selectedClusterRefs` of each referenced `ClusterSet` or same-namespace `Set`), `spec.clusterSelector`, or an observed reverse `dependsOn` matches.
- An empty selector matches no clusters. A selector requires an eligible cluster: a ready `SveltosCluster` that isn’t being deleted (connection loss alone does not block selector matching), or a Cluster API `v1beta2` `Cluster` with an initialized control plane and no deletion timestamp. Explicit references and set membership can match independently of selector eligibility.
- An unreadable registration, an unreadable `Set` or `ClusterSet`, or incomplete sibling `ClusterProfile`/`Profile` reads read **Can’t tell** (`unknown`) with a coverage gap on the corresponding kind in `coverage` rather than claiming a non-match. An invalid selector (malformed clause or invalid Kubernetes label key/value — which stops Sveltos from reconciling the whole profile regardless of explicit refs or sets), a pre-`v1beta2` Cluster API cluster, or an optional controller setting that Radar does not read (`--capi-onboard-annotation` for Cluster API selector matches, or automatic dependency deployment when only a dependent profile points at this profile) reads **Can’t tell** (`unknown`) in `verdict` and `checks` without a coverage gap.
- SveltosCluster registrations follow namespace visibility. Cluster API registrations and sets require caller `list` on the relevant kinds. Radar reports its evaluation beside Sveltos’ recorded `status.matchingClusters` (`match`, `no_match`, or `not_evaluated` for paused profiles without a recorded list) and flags disagreements when both sides are known. Terminating profiles (`metadata.deletionTimestamp` set) read as being deleted and are never flagged as disagreements. Profile, ClusterSummary, and cluster pause flags (`spec.paused` or the Cluster API `cluster.x-k8s.io/paused` annotation) and disconnected status appear alongside the checks because they can stop delivery even after selection.

## Delivery and evidence

Radar joins ClusterSummaries by profile owner UID. Delivery means Sveltos reports `Provisioned` for all the target's features without a resource or Helm conflict. A failed profile update leaves earlier feature status visible and keeps that target out of the delivery count. A Helm release in `Managing` can still fail to install, and a release in `Conflict` shows the conflicting claim. A configured feature without a status reads **Not reported**. A matched cluster without a summary reads **Not started** when Radar read that namespace. Elsewhere it reads **Unknown**, and positive counts may be lower bounds. Cleanup keeps controller removal states and summaries for clusters that no longer match. Profile failures for former targets stay out of the current count.

In the resource browser, ClusterProfile and Profile lists show sync mode, matching clusters and reconciliation, and the ClusterSummary list shows the profile, the cluster and the feature statuses Sveltos last recorded. Those columns read only the listed object, so they are not a delivery result: the drawer has the summary's diagnostics, and the GitOps pages have the delivery state and rollout position.

DryRun reads **Dry run · no new changes**, whatever transient status Sveltos reports while it re-runs the plan. OneTime applies once and does not apply later spec changes. Paused profiles keep their recorded failures visible. When a paused profile has no recorded target list, Sync reads **Paused · targets not evaluated** and Destination shows a dash. The profile header shows any suspension reason Sveltos recorded. Issues surfaces failed features, summary reconciliation failures, resource and Helm conflicts, unreconciled drift past a 5-minute grace (`SveltosDriftDetected`), and SveltosCluster connection failures. The cluster drawer shows reported readiness and connection status separately.

An expanded target shows what Radar knows beyond its delivery state:

- **Staged rollout.** While the profile is active and either rollout list has entries, targets in `status.updatedClusters` or `status.updatingClusters` show **Updated** or **Updating** alongside delivery. Outside both lists, a target can show **Waiting** (“Sveltos has not reached this cluster in the current rollout”) or **Paused** (“Cluster reconciliation is paused”). An existing OneTime ClusterSummary outside both lists has no rollout position. When the profile sets a nonzero `maxUpdate`, eligible targets are waiting, and every slot holder is visible with a recorded failure, including a retry with a retained failure, Radar shows **Rollout delayed** and names the holders. A failing feature retains its failure during a retry, and its **Last attempt** shows the attempt timestamp.
- **Drift.** Radar shows the last detection time and the objects Sveltos recorded at that time. Earlier detections show each object's own time, within Sveltos' bounded history of the latest detection per object. The same line says whether Sveltos has reapplied the profile since.
- **Dry-run plan.** Radar reads the target's `ClusterReport` on demand via `GET /api/sveltos/profiles/{kind}/{namespace}/{name}?target=<type>/<ns>/<name>&include=evidence` and groups fleet plans via the profile’s `/plan` route. Target plans include recorded deletes for sources removed from the profile. Helm release entries identify the release by `ref.releaseName` and `ref.releaseNamespace` and retain the chart `version` when reported. Kubernetes resource entries use `ref.kind`, `ref.namespace`, and `ref.name`. Radar omits no-action entries and reports their count in `entriesExcludedNoAction`. A report with only unchanged entries reads **No changes reported**. Missing entries for configured features read as pending. Sveltos can reuse reports across spec edits and write partial results on errors. Radar shows the last reported conflicts and names configured features whose failures may have left the plan partial. When a former target still has a report that does not describe removal, Radar shows **Awaiting a removal preview from Sveltos**. The fleet groups matching plans by their visible action and resource outline and counts unavailable targets separately; plans in a group share the same visible actions and refs and may still differ in diffs or messages. Radar joins a report only in its target’s summary namespace. See [ClusterReport access](#clusterreport-access).
- **Applied objects.** Expanding a target fetches `ClusterConfiguration` evidence on demand (`include=evidence`), and the cluster detail **Applied** tab fetches `GET /api/sveltos/clusters/{type}/{namespace}/{name}?include=applied`. Objects applied on the management cluster (`Local`) link to Radar's drawer; remote objects and Helm releases stay plain text in standalone Radar. Records from before the current cluster registration appear without live links. Applied evidence defaults missing deployment types in the controller record to `Remote`. A returned record supports a positive result. Coverage determines what Radar can say when it finds no record. The `evidence` and `applied` includes use `features.sveltos`.

Delivery rollups count targets on a profile and profile deliveries on a registration. Profile rollups carry `scope` (`all` or `selected_targets`). Registration rollups omit it. Zero-valued counts are omitted except for `total`. These counts can overlap. Removal previews are listed separately and stay out of the delivery counts and profile state filters.

| Field under `counts` | Meaning |
|---|---|
| `total` | Observed deliveries in scope, excluding cleanup and dry-run removal previews. |
| `delivered` | Deliveries in the delivered state. |
| `failed` | Failed deliveries. |
| `conflict` | Deliveries with a Helm conflict. |
| `waiting` | Deliveries waiting for a rollout wave. |
| `provisioning` | Provisioning deliveries. |
| `blocked` | Deliveries blocked by a dependency. |
| `wouldConflict` | Dry-run deliveries that report a conflict. |
| `dryRun` | Deliveries in the dry-run state. |
| `paused` | Deliveries in the paused state. |
| `cleanup` | Observed cleanup records. |
| `unread` | Unknown deliveries whose target namespace lacked ClusterSummary read coverage. |
| `awaitingStatus` | Deliveries that have not started or are unknown without a known ClusterSummary read gap. |

Profile detail `stateCounts` is keyed by the individual states and backs the state filters. `delivery.counts` groups the same targets and merges not-started and unknown ones. Delivery rollups report count certainty as `exact`, `lower_bound`, or `unknown`. A disconnected cluster can keep its rollout slot. Pausing a holder releases its slot. Namespace filters scope target rows, while rollout evaluation can still use holders the caller is allowed to read. A nonempty `rolloutHaltedBy` names the slot holders of a halted rollout. When all recorded targets fall outside the caller’s access or namespace filter, the target page is empty and delivery certainty is `unknown`.

## Pause and resume

**Pause** sets the `profile.projectsveltos.io/paused` annotation to request suspension. **Resume** removes it. A paused profile stops acting on changes to its spec and to which clusters match it, and what it already deployed stays in place. From Sveltos 1.19 its ClusterSummaries pause too. Earlier versions can keep retrying them and correcting drift. The confirmation shows the last recorded target count where available, and Resume also shows the profile’s targeting rule.

While a delivery is paused, Sveltos 1.19 and later record what is waiting in
`status.pendingFeatures`. Radar shows it per cluster as **Waiting to deploy**
(`pendingFeatures` on profile targets, the ClusterSummary drawer and MCP), and
Resume lists the distinct changes. The list can be incomplete: Sveltos writes it
only when it next evaluates the ClusterSummary, and it never includes edits to
the paused profile's own spec. No list therefore does not mean nothing is waiting.

The header reads **Pause requested** until Sveltos reports the pause and
**Resume requested** while Sveltos still reports suspension after the annotation
was removed. Radar displays the recorded suspension reason and checks GitOps
ownership of the annotation because a sync can overwrite it. The actions are
available on the profile header and the board row menu. Resume remains available
during deletion so Sveltos can finish cleanup.

`POST /api/sveltos/profiles/{kind}/{namespace}/{name}/{pause|resume}` takes
`{uid}` for Pause and `{uid, generation}` for Resume. Use
`clusterprofiles/_` or `profiles/{namespace}`. The profile summary and detail
include `generation` and report the controller's `suspensionReason` beside `pauseState` when recorded. The write uses the tab’s cluster connection, the served
`config.projectsveltos.io` resource from discovery, and the process namespace
pin for Profiles.

The caller needs Kubernetes `get` to verify the reviewed object and `patch`
to change the annotation. `GET /api/gitops/capabilities/{kind}/{namespace}/{name}`
preflights those grants. With authentication off, the write uses Radar’s own
Kubernetes identity behind the browser origin guard, including on a shared
listener. Radar Cloud grants Owner access by default through
`cloud.defaultRbac.integrationWrite.sveltos.owner`.

Radar patches against the live resource version. On a conflict it rereads and
retries once if the reviewed fields still match. A replaced UID, changed Resume
generation, Pause during deletion, or admission reverting the requested change
returns 409. Permission and admission denials return 403 with `rbac_denied`
or `admission_denied`.

A 200 response includes `outcome`, `pauseAnnotationPresent`, and `pauseState`.
The outcome is `applied` or `already_in_desired_state`. The annotation field
reports the write immediately, while `pauseState` reflects the reconciliation lifecycle.

## Access

Namespaced ClusterSummary and SveltosCluster inventory reads follow Radar’s
namespace visibility policy and the `--namespace-scope` pin, including when
registrations inform rollout position, manager links and targeting. Profile reads
also require per-kind `list` or `get` on Profiles and cluster-scoped
ClusterProfiles. Reading CAPI registrations also requires exact access on
`clusters.cluster.x-k8s.io`. A readable profile can still identify its
recorded CAPI targets within the pin. Destination lookups have
[additional checks](#destination-identity).

In-cluster operators control collection through `rbac.crdGroups.sveltos`.
ClusterConfiguration, ConfigurationBundle, HealthCheckReport and EventReport
require caller `list` or `get` on the kind. The latter three can carry whole
objects, including Secrets. See the [Radar Cloud default grants](cloud-rbac-baseline.md).

## ClusterReport access

ClusterReports can contain whole-object diffs. Across cache and direct reads,
YAML, plans, REST, AI context, MCP, search, counts and Issues, Radar withholds
Secret-object and Helm values diffs and scrubs remaining text for credentials.
This policy applies to `config.projectsveltos.io/ClusterReport`. The
`openreports.io` kind has its own policy.

With authentication enabled, the caller first needs namespace visibility.
Radar then uses the corresponding `list` or `get` grant in that namespace.

| Grant | What Radar returns |
|---|---|
| Exact `clusterreports` | Redacted report text, including text for a Secret-source profile. This grant works independently of ClusterSummary access. |
| `clustersummaries` with no exact report grant, including an unanswered exact check | Redacted report text when Radar can establish a plain embedded profile spec from matching ClusterSummary evidence. A Secret content source in the profile or matching summary withholds all diffs and Sveltos messages (`secret_source_profile`). Inconclusive ownership or spec evidence yields `detail: "structure"` with `withheldReasons: ["owner_unresolved"]`. |
| Neither grant | The report is withheld. |

Secret content sources include `templateResourceRefs`, `policyRefs`,
`valuesFrom`, `kustomizationRefs` and `patchesFrom`. Fetch credentials such
as `registryCredentialsConfig` and `remoteURL.secretRef` are separate.
A plain current profile alone cannot establish that an older report came
from a plain spec. The matching ClusterSummary must also supply usable
evidence. Sveltos can keep a prior report until its next reconcile. With authentication
off, readers receive the redacted report through Radar’s Kubernetes access.

Broad search matches report identity and safe structural fields. Explicit
`kind:ClusterReport` search can match authorized report text. Timeline stores
one bounded marker for a structural report change. SSE delivers structural
frames only with a cached permit or with authentication off. Message-only
updates produce neither timeline entries nor SSE frames.

## HTTP API

A `target` uses `<sveltos|capi>/<namespace>/<name>` in API requests and browser URLs. Routes accepting several targets use repeated parameters.

- `GET /api/sveltos/overview` returns compact profile delivery rows (`include=profiles`, the default), registration rows (`include=registrations`), and optional destination identities (`include=destinations`). Both pages share `limit` (default 200, maximum 1,000). Continue them independently with `profilesCursor` and `registrationsCursor`. Both are pages under their section keys, with independent opaque seek cursors, per-kind `resourceapi.Coverage` and a 2 MiB encoded-size guard. The response marks incomplete reads with `profilesPartial` and `registrationsPartial`. The latter reflects coverage of SveltosCluster and Cluster API Cluster registrations. A size-limited page signals continuation with `nextCursor`. Profile rows report completeness through `delivery.certainty`. Omitted `profiles` or `registrations` pages were not requested. `counts` contains `clusterProfiles` and `profiles` when profiles are requested. The registration total is `registrations.total`. A requested section can return an empty page. A scoped profile row can include `profileRollout: {haltedBy?, waitingTargets?, totalTargets?, partial?}` for the visible profile-wide rollout. The board shows that evidence beside a scoped Waiting state. Read `sveltosInstalled` from `GET /api/capabilities` for management API discovery. A registration row carries `ref.uid` when Radar read the registration object. Synthetic rows omit it.
- Both `GET /api/sveltos/overview` and `GET /api/sveltos/join-inventory` accept repeated `target=<type>/<ns>/<name>` and optional `namespaces`. Omitting `target` reads the caller's visible scope. On overview reads, `target` narrows registration rows even with `include=destinations` alone. Radar resolves destination identities only for the selected registrations. More than 1,024 target parameters or 512 KiB of raw query returns HTTP 414 with `error_code: "targets_limit_exceeded"`, `maxTargets`, and `maxBytes`.
- `GET /api/sveltos/join-inventory` accepts `cursor` and pages active profile membership under `relations` with up to 5,000 rows and 3 MiB per page. Keep the filters fixed across pages. With `target` filters, namespaced reads use the target namespaces within any explicit namespace filter. ClusterProfiles stay cluster-wide. Each relation carries `verification: {status, reason?}`, `healthApplies` and confirmed `helmReleases: [{releaseNamespace, releaseName}]`. Check `verification` independently of `healthApplies`. Dry runs, deleting or cleaning deliveries, stale registration bindings, and targets with no ClusterSummary in a readable namespace suppress health. Failed and in-progress updates can leave earlier workloads running. A relation identifies the profile under `profileRef`, with its UID in `profileRef.uid`. `deploysLocally` is true when a policy or kustomization reference in the profile or its matched ClusterSummary specifies `deploymentType: Local`. `deploysRemotely` is true when either spec includes a Helm chart or a policy or kustomization reference with a non-Local deployment type (including an omitted type), when the summary records Helm releases, or when summary evidence could not be read. Confirmed Helm releases have valid coordinates, recorded `Managing` status, and a recorded chart version, values hash, or applied content hash. Pull-mode releases with staged content require a recorded apply. The response includes per-kind `coverage`, `sessionGen` and `inventoryDigest`. The relation’s `targetKey` (`<sveltos|capi>/<ns>/<name>`) equals the managed-health `registeredCluster` stamp Hub joins on.
- Applied inventory remains available in profile detail (`target` with `include=evidence`), cluster detail (`include=applied`), and the ClusterConfiguration drawer. Applied Helm charts use `releaseName`, `releaseNamespace` and `repositoryURL`.
- `GET /api/workloads/managed-health` has no parameters and is advertised by `features.managedWorkloadHealth`. It reads the cached Deployments, StatefulSets, DaemonSets, Rollouts, Jobs and CronJobs the caller can list, within Radar’s namespace scope. With authentication off, it uses Radar’s Kubernetes access behind the browser origin guard. It grades from parent status when child evidence is unreadable and marks coverage partial. A running Job grades as Progressing on its own. Only failed or degraded child Jobs affect a CronJob’s grade. Managed health covers Sveltos and Helm owners. One row per set of those owner stamps carries the observed level, counts and optional `worst` workload identity. The response carries a single `observedAt` for the read. The Sveltos owner stamp carries `registeredCluster` and `deploymentType`, with an empty string for either missing stamp. A dual-stamped row contributes once. The response reads no Secrets and clips at 1 MiB, exposing `response_truncated` in coverage.
- `GET /api/sveltos/profiles/{kind}/{namespace}/{name}` returns delivery, pause and write-guard facts, relationships and secondary read coverage, with `targets`, `cleanup`, and `removalPreviews` pages. Use `clusterprofiles` with namespace `_`, or `profiles` with the profile namespace. Use `namespaces`, `cursor`, `limit`, `q` and `state` to scope, page or filter targets. A `target` returns `selectedTarget` with membership `active`, `cleanup`, `removal_preview`, `not_targeted`, or `unverified`. Read per-kind gaps from the profile-level `coverage` and use the targeting route for explanations. `include=evidence` requires `target` and adds applied objects or a redacted dry-run plan for that target. Cleanup and removal previews each show up to 500 inline items and report the observed total. Accepted `state` values are `failed`, `conflict`, `would_conflict`, `blocked`, `provisioning`, `waiting`, `not_started`, `unknown`, `paused`, `dry_run`, and `delivered`. `refresh=1` performs one caller-authorized live profile read on this page route.
- The profile's `/plan?namespaces=` returns dry-run plan groups under `planOverview`, with per-kind coverage and `evidenceTruncated` when plan evidence was clipped.
- The profile's `/targeting?target=<type>/<ns>/<name>` returns one `explanation` with per-kind coverage. Its optional `targetDelivery` describes delivery on that target. Each check has `result` and `text`. The verdict is `match`, `no_match` or `unknown`. Recorded targeting is `match`, `no_match` or `not_evaluated`.
- The profile's `/targeting/candidates?q=&namespaces=` returns up to 50 readable registrations outside the recorded matching clusters. The response contains `items`, `total` and per-kind `coverage`. Each route applies the 2 MiB guard to its own response. These three routes use the profile page's authorization and the `features.sveltos` integration flag. Hub web can call them through `/c/{clusterId}/api/sveltos/...`.
- `GET /api/sveltos/clusters/{type}/{namespace}/{name}` uses `type=sveltos` or `type=capi` and returns the profiles recorded for the cluster. Request `include=applied` for per-profile ClusterConfiguration objects. If applied evidence is unavailable, check `appliedState` and coverage. A synthetic registration can report `registrationState: "not_registered"`, `"unreadable"`, or `"unknown"`.
- `GET /api/sveltos/managers` resolves managers of Helm releases (`kind=HelmRelease&group=helm.sh`) and Sveltos-annotated objects against up to 32 registrations supplied as `target` keys (repeat the query parameter). Supply `kind` for every lookup, and `name` and `namespace` for Helm releases. For annotated objects supply `ownerKind`, `ownerName`, and exactly one `target`. Manager `evidence` is `provisioned`, `managing`, `failed`, `removing`, `paused`, `dry_run`, or `conflict`. Single-resource reads attach `sveltos` drawer facts for ClusterProfile, Profile, ClusterSummary, ClusterReport, ClusterConfiguration and SveltosCluster. Where available, `modeNote` is an object with `code` and `text`. The `features.sveltos` capability advertises these endpoints, drawer facts and the pause/resume writes.

A Sveltos page carries `items`, the pre-packing observed `total`, and `nextCursor` when the route supports continuation and more rows follow. On profile targets, `reset` marks a cursor invalidated by profile recreation. A page with fewer items than its total shows only part of the observed list. Per-kind coverage and `partial` describe limits on observation. Profile and cluster detail apply row and string caps and a 2 MiB envelope guard. The profile guard preserves selected target evidence and cursor progress. Cluster detail rows put the profile identity under `profile` and the single-target delivery summary under `targetDelivery`, including `targetDelivery.stopMatchingBehavior`. Cleanup rows use `state: "cleanup"` and carry the ClusterSummary’s evaluated state as `recordedState` and any recorded blocker as `reason`.

## Destination identity

When `include=destinations` is requested on `GET /api/sveltos/overview`, Radar inventories SveltosCluster registrations and Cluster API Clusters named by a profile's current `status.matchingClusters`. Radar uses the registration's `spec.workloadIdentity.endpoint`, or reads a kubeconfig Secret in the registration's namespace and takes the server from its current context. Sveltos defaults to `<name>-sveltos-kubeconfig`. When no key is configured, the Secret must contain exactly one key. Cluster API uses `<name>-kubeconfig`, key `value`. Pull-mode registrations report `pull_mode`.

Each registration's `destination` exposes `server` as scheme, host and port. `pathHash` is empty for an empty or root path. For other paths it is `sha256:` followed by the lowercase hex SHA-256 of the URL's decoded path as returned by Go's `url.Parse`. Consumers matching a connection through a gateway should compare both fields. Destinations with no usable URL carry an `unresolvedReason` of `secret_unreadable`, `ambiguous_key`, `pull_mode`, `no_endpoint` or `invalid_url`. Per-kind `coverage` reports read completeness, narrowing and gaps (`user_forbidden`, `user_permission_check_failed`, `kind_sync_pending`, `kind_sync_timed_out`, `radar_forbidden`, `radar_namespace_not_collected`, `list_too_large`) using Radar's standard coverage contract.

Each destination includes `caFingerprints`, a sorted array of `sha256:<hex>` digests of the certificate DER from the current context's inline `certificate-authority-data` (kubeconfig registrations) or from the `ca.crt` key of the same-namespace Secret named by `spec.workloadIdentity.caSecretRef` (workload identity registrations, read under Radar's own Secret identity unless `spec.workloadIdentity.insecureSkipTLSVerify` is true). Radar uses the first 16 distinct usable certificates. The field is omitted when TLS verification is disabled (`insecure-skip-tls-verify` / `spec.workloadIdentity.insecureSkipTLSVerify`), when a workload identity registration has no readable `caSecretRef` (or no usable `ca.crt` data), or when there are no usable inline CA certificates. Radar ignores `certificate-authority` file paths in registration Secrets. A destination with no usable API server URL can still carry fingerprints from its inline CA. On connect to Hub, Radar sends its own fingerprints as the comma-separated `X-Radar-Cluster-CA-Fingerprints` header, using the mounted ServiceAccount CA in-cluster or the active kubeconfig's CA locally.

Hub compares two facts: a CA fingerprint that uniquely identifies a cluster, and the API server URL. When both point to the same cluster the match is exact. When they point to different clusters there is no match. The CA alone gives an inferred match. The URL alone gives an exact match and permits reading workloads there only when it carries a gateway path. Hub requires certificate or API address evidence for a destination match. When Radar could not determine an endpoint, `unresolvedReason` says why: `pull_mode`, `no_endpoint`, `invalid_url`, `secret_unreadable` or `ambiguous_key`. The last two mean the endpoint remains unknown. This lets managed clusters correlate even when they lack the `kube-public/cluster-info` ConfigMap that advertises their API server URL. Hub can also link a resource to a management profile when its `projectsveltos.io/cluster` annotation is corroborated by readable Sveltos delivery evidence. Radar labels that match with its annotation source.

The SveltosCluster inventory (`include=registrations`) and single-registration reads for either kind (`GET /api/sveltos/clusters/{type}/{namespace}/{name}`) follow Radar's namespace visibility policy and `--namespace-scope` pin. Listing Cluster API registration objects requires exact `list` access. Destination identity enrichment (`include=destinations`) additionally requires exact `list` access on the registration kind in each source namespace before Radar resolves kubeconfig or workload-identity CA Secrets. SveltosCluster registrations use `sveltosclusters.lib.projectsveltos.io`, and Cluster API registrations use `clusters.cluster.x-k8s.io`. A readable profile can supply CAPI targets from its `status.matchingClusters`, subject to Radar's process namespace pin. Radar resolves kubeconfig Secrets and workload-identity `spec.workloadIdentity.caSecretRef` CA Secrets only for authorized visible targets, using its ServiceAccount or local kubeconfig identity as in the Argo destination registry. Without authentication, reads use Radar's own Kubernetes access, and anyone who can reach a shared listener can read the derived delivery and identity fields; the browser origin guard applies, and Radar neither connects to destinations nor returns kubeconfig or CA Secret contents. Set `sveltos.destinations.enabled: false` (`RADAR_SVELTOS_DESTINATIONS_ENABLED=false`) to disable destination identity resolution. Every overview returns `destinationsDisabled: true` when disabled, regardless of its includes. The overview continues to return requested registrations, omits `destination` on each row, and makes no Secret or workload-identity reads (`GET /api/sveltos/join-inventory` returns membership relations only and performs no destination enrichment regardless of this toggle). By default `sveltos.destinations.enabled` is true. The chart reuses the existing Secret read grant for Argo destinations. Grant access to both kubeconfig Secrets and any same-namespace `spec.workloadIdentity.caSecretRef` CA Secrets for CA fingerprint matching. Kubernetes RBAC cannot filter Secret reads by label. For a grant scoped to a specific namespace, use `rbac.namespaces` or supply namespaced Roles and bindings. `rbac.secretAccess: manual` requires operator-managed Secret grants. `rbac.secretAccess: none` blocks all kubeconfig and workload-identity CA Secret reads even when another binding grants them.

## Ownership and attribution

On the managed cluster, the resource header and the MCP `get_resource` and AI detail manager answers read Sveltos ownership annotations on raw and Kustomize objects. Radar opens a readable local ClusterProfile when it finds one. A ClusterProfile absent locally is attributed to another cluster based on the annotation, and a Profile without a namespace stays unresolved. The write guard warns that Sveltos may revert edits when the live object claims a profile.

In Radar Hub, a Helm release or a resource carrying Helm release annotations can link to the Sveltos profile on its management cluster. The same lookup can link an annotated raw resource to its profile across clusters. The header distinguishes reported delivery, management, conflict, failure, dry run, pause and removal. The [destination identity rules](#destination-identity) explain how Hub verifies these links. Helm does not stamp the Sveltos profile onto the release, so standalone Radar has no Helm attribution.

## Live updates

SSE change frames set `displayChanged: true` for updates that affect the Sveltos display, including relevant status, label, and owner changes.

## MCP

`list_resources`, `get_resource`, and `diagnose` reuse Radar's caller-authorized Sveltos readers (`pkg/sveltos` + `ClusterSummary` joins) with namespace sets capped at `16` (`MCPSetLimit`):

- **`list_resources` (`clusterprofiles`, `profiles`, `sveltosclusters`, and Cluster API `clusters` in group `cluster.x-k8s.io` when Sveltos is installed):** attaches a compact `sveltos` delivery block on profile rows (`syncMode`, `paused`, `pauseState`, `delivery` with `counts` and `certainty`) or `sveltosCluster` summary on up to `200` cluster rows (prioritizing disconnected and unhealthy clusters) unless `context=none`, and reports evidence coverage in `relatedCoverage`. Profile enrichment can include `clustersummaries`, `clusterreports`, `sveltosclusters`, and `clusters`. Registration enrichment can also include `clusterprofiles` and `profiles`. The `sveltosclusters` kind returns SveltosCluster registrations only. List CAPI registrations with `kind=clusters&group=cluster.x-k8s.io`. An omitted `sveltos` or `sveltosCluster` block means the row was not enriched. In an enriched cluster block, omitted `profileCount`, `unevaluatedProfiles`, and `profilesPartial` mean the profile count projection was unavailable. `profileCount` counts observed deliveries on the cluster. `unevaluatedProfiles` counts visible paused profiles without recorded targeting. A present zero is an observed count. Check `profilesPartial` and `delivery.certainty` before treating it as complete.
- **`get_resource` (`ClusterProfile`, `Profile`, `ClusterSummary`, `SveltosCluster`, CAPI `Cluster` when Sveltos is detected):** keeps the redacted raw object (inline Helm/Kustomize values and patches stripped) and attaches a bounded `resourceContext.sveltos` sample. The 64 KiB response budget includes the resource, status summary and context.
- **`diagnose` (`ClusterProfile`, `Profile`, `ClusterSummary`, `SveltosCluster`, and CAPI `Cluster` when Sveltos is installed):** accepts an empty or `_` namespace for cluster-scoped `ClusterProfile`; returns the stripped object, bounded `resourceContext.sveltos` delivery facts (with caller-authorized parent profile context for `ClusterSummary` and `truncated: true` when clipped), and related Sveltos issues. The object, status summary and delivery facts share a 64 KiB budget.
- **`manage_gitops` (`tool=sveltos`):** use `action=pause` or `action=resume` with `name` and `kind=ClusterProfile` (omit `namespace`) or `kind=Profile` (require `namespace` within the process pin). A connection must be ready, and the caller needs Kubernetes `get` to verify the reviewed object and `patch` when a change is needed. Pass the reviewed profile’s `metadata.uid` as `uid`. For Resume also pass `metadata.generation` as `generation`. Status writes can change the live patch version while those review fields stay valid. On a patch conflict Radar rereads and retries once if the review fields still match. A successful call reports `outcome: "applied"` after the annotation write or `outcome: "already_in_desired_state"` if the annotation already matched. `pauseState` can still be `pause_requested` or `resume_requested` while the controller catches up.

For enriched profile reads, `get_resource` and `diagnose` return optional `sveltosStatus` beside `resource`. It holds `matchingClustersTotal`, `matchingClustersTruncated` and the equivalent fields for updated, updating and failed clusters when the controller reports those lists. Counts include the caller-visible entries before the sample cap. When visibility is restricted, `clusterRefsScope: "visible_namespaces_only"` qualifies ClusterProfile counts. The response budget includes this block, which can survive compaction of `resource`. Profile context exposes `stopMatchingBehavior` directly when observed.

Profile and cluster contexts use bounded MCP projections of the caller-authorized Sveltos reads. Read `targets.items`, `targets.total`, `cleanup.items`, and `planOverview.items` on profile context. Cluster context includes recorded targeting profiles and applied evidence. Target rows carry `rolloutPosition` during an active wave and cleanup rows carry recorded blockers in `reason`. Dry-run conflicts reflect the last report. A former target awaiting removal evidence reports `removalPreviewPending`. When Sveltos has recorded no targets in the readable scope, use `diagnose` with `target=<type>/<namespace>/<name>` to investigate a specific cluster. Read the answer at `resourceContext.sveltos.profile.selectedTarget.targeting`. The reference, verdict, recorded verdict and reason survive packing. Check `checks.total` for the number of checks before trimming. A list can have fewer sampled items than its observed total, and `coverage` describes collection gaps. MCP sets `truncated: true` on profile or cluster context when it clips that context or compacts the resource to its identity.

In profile and cluster contexts, the delivery state uses `not_started` and `dry_run`, targeting uses `no_match` and `not_evaluated`, and registration absence uses `not_registered`. A selected target uses `active`, `cleanup`, `removal_preview`, `not_targeted`, or `unverified`. `modeNote` carries `{code,text}`. Delivery counts include `awaitingStatus` when there are targets awaiting status. Read `delivery.certainty` for count certainty and check `delivery.rolloutHaltedBy` for halted rollouts. When compaction omits the holders, the headline remains in `delivery.badgeLabel`.

For a local test environment with multiple registrations, see the [Sveltos demo fixture](../scripts/sveltos-demo/README.md).
