# Workload source (running commit & deployed revision)

`GET /api/workloads/{kind}/{namespace}/{name}/source` answers two separate questions about a running workload without conflating them:

1. **Code source (`images[]`):** Which source repository and commit built the container images currently running in the workload's Pods?
2. **Deployment source (`deployment`):** Which Git repository, chart, and revision did the workload's GitOps manager last deploy?

Keeping these apart matters: an application repository's commit (baked into the container image) and a GitOps repository's commit (synced by Argo CD or Flux) are often in different repositories and advance on different schedules.

Supported workload kinds are `Deployment`, `ReplicaSet`, `StatefulSet`, `DaemonSet`, `Rollout`, `Job`, `CronJob`, and `Workflow` (singular or plural). Pod membership is resolved by controller ownership (`k8s.WorkloadPods`), never by label selector.

## Image source detection order

For each distinct `(container, recorded digest, platform)` group across the workload's eligible Pods, Radar fetches the image's manifest/config (and, when the recorded digest is an OCI image index, its BuildKit SLSA provenance attestation) and resolves **repository** and **revision** independently, highest trust first:

| Precedence | `from` value | Source |
|---|---|---|
| 1 | `provenance` | BuildKit SLSA provenance attestation (`https://slsa.dev/provenance/v0.2` or `/v1`) attached to the OCI image index — parses both BuildKit's resolved remote-Git `configSource` (`invocation.configSource` in v0.2, `buildDefinition.externalParameters.configSource` in v1) and the client-supplied `vcs` extension, preferring `configSource` when both exist and differ (retaining the other in `source.alternatives`) |
| 2 | `oci-label` | Image config labels `org.opencontainers.image.source` and `org.opencontainers.image.revision` |
| 3 | `label-schema` | Legacy image config labels `org.label-schema.vcs-url` and `org.label-schema.vcs-ref` |
| 4 | `pod-env` | Literal container env vars `DD_GIT_REPOSITORY_URL` and `DD_GIT_COMMIT_SHA` on the Pod spec (when all Pods in the group agree) |
| 5 | `image-env` | Image config `ENV` entries `DD_GIT_REPOSITORY_URL` and `DD_GIT_COMMIT_SHA` |
| Candidate only | `image-tag` | A 7–40 hex commit-like image tag (with at least one `a–f` letter, optional `sha-` prefix) emitted only as `revisionCandidate` when no revision was resolved |

A non-suspect `pod-env` fact outranks an inheritable fact (`oci-label`, `label-schema`, `image-env`) flagged `suspect: "may_be_inherited"`; the displaced suspect fact is retained in `source.alternatives`.

### Why provenance beats labels

Container image config labels are **inherited across `FROM`**. Popular base images (Chainguard, Bitnami, distroless, and internal corporate base images) commonly set `org.opencontainers.image.source` and `org.opencontainers.image.revision` to the base image's repository and commit. If an application build forgets to overwrite those labels, reading labels first silently attributes the workload to the base image's repository.

BuildKit SLSA provenance attestations are generated per build rather than inherited from a base layer, so provenance always outranks labels. Because repository and revision are resolved independently, a build whose provenance or labels supply only one field can still combine facts from two origins, and every fact reports its `from` origin.

When a lower-precedence source disagrees with the winning value, it is recorded in `source.alternatives` (up to 4 entries). Inheritable values (`oci-label`, `label-schema`, `image-env`) are flagged with `suspect: "may_be_inherited"` when any of these hold:

- Provenance reports a different repository or revision.
- `org.opencontainers.image.created` is more than 24 hours older than the image config's `created` timestamp (suppressed for repository facts when the repository owner matches the running image reference's first path component after the registry host and the repository leaf matches the image leaf after lowercasing and removing `-`, `_`, and `.`, e.g. `argoproj/argo-cd` ↔ `quay.io/argoproj/argocd`; revision facts still flag stale `created`).
- The label repository matches `org.opencontainers.image.base.name`.

A `may_be_inherited` fact also carries `suspectBecause`, naming the rule that flagged it: `provenance_differs`, `names_base_image` or `label_older_than_image` (the first of these that holds, in that order); other suspect codes never carry it.

When repository and revision resolve from **different** origins, if exactly one origin is inheritable (`oci-label`, `label-schema`, `image-env`) that inheritable fact is flagged with `suspect: "unpaired"` (unless already flagged `may_be_inherited`); when both origins are inheritable, the lower-precedence fact is flagged `unpaired` so callers treat the cross-origin pairing as unverified.

A provenance revision ending in `-dirty` is stripped to the commit SHA and flagged with `suspect: "dirty_checkout"`.

## Response fields and unknown reasons

The endpoint responds with `Cache-Control: private, no-store` (on both success and error responses):

- **`workload`**: `{group, kind, namespace, name}` of the requested workload.
- **`observedAt`**: RFC 3339 UTC timestamp when Radar assembled the response.
- **`images`**: One entry per distinct `(container, digest, platform)` group across eligible Pods (empty array `[]` when the workload has no eligible Pods). Replicated workloads (`Deployment`, `ReplicaSet`, `StatefulSet`, `DaemonSet`, `Rollout`) include only active (non-completed) Pods and sort rows by container kind, container name, and `pods` descending; batch workloads (`Job`, `CronJob`, `Workflow`) also include completed (`Succeeded`/`Failed`) Pods, capped at 20 newest Pods per container name, and sort rows newest-first by `newestPodAt` (then by `pods`):
  - `container`, `kind` (`container` | `sidecar` | `init` | `ephemeral`), `image`, `digest`, `platform`, `platformAssumed`, `pods`, `newestPodAt` (RFC 3339 timestamp of the newest `creationTimestamp` among Pods in the row). Each Pod uses only its own Node's platform (never borrowed from another Pod). When a Pod's platform is unknown (`platformAssumed: true`) and an OCI index has exactly one runnable non-attestation manifest, Radar selects it and reports its real platform with `platformAssumed: false`. When the index has multiple matching runnable children (up to 4, including when a Node reports `linux/arm` without variant), Radar reads them and reports `source` only if all children agree on repository and revision; otherwise it reports `unknown.reason: "platform_unknown"`. `arm64` and `arm64/v8` are treated as equal, and an index with no matching platform reports `platform_unknown`.
  - `source`: `{repository?, revision?, revisionCandidate?, alternatives?}` where each fact is `{value, from, suspect?, suspectBecause?}`. Repository URLs are normalized and redacted (userinfo, query, fragment dropped; `http://` stays `http://`; SCP/SSH rewrite to `https://` only for `github.com`, `gitlab.com`, and `bitbucket.org`, keeping `ssh://host/path` for other hosts; DNS-shaped hosts or zone-free IP literals only; percent-encoded spaces `%20` allowed in paths).
  - `provenance`: `read` | `none` | `no_index` | `unreadable` | `not_checked`. When provenance retrieval fails (e.g. HTTP 429 or deadline) or hits the attestation/layer cap with matching candidates remaining, already-read image config evidence is preserved and `provenance` reports `unreadable`; if no source evidence was found at all, `unknown.reason` reports the provenance failure (`rate_limited`, `budget_exhausted`, or `registry_unavailable`) instead of `no_source_metadata`.
  - `unknown`: `{reason}` when no source evidence could be resolved or the registry read failed.
  - `runningSince`: RFC 3339 time this row's digest started running in the workload, and `runningSinceFrom` naming the rule that answered it. `recorded`: the newest `RunningCodeChanged` row (see [History](#history)) for this workload, cluster and container, when its new digest is this row's digest. `replicaset`: otherwise, for a Deployment and a caller who can `get` its ReplicaSets, the creation time of the one ReplicaSet whose Pods run this digest, when every Pod of that ReplicaSet runs it, the ReplicaSet's template image for that container is pinned by digest, and the ReplicaSet was created for its current revision (no `deployment.kubernetes.io/revision-history`). Omitted when neither applies (including mutable-tag ReplicaSets, which could have been re-pulled after creation), and when the newest matching row's time is approximate.
  - `previous`: `{revision?, repository?, image?, digest?}`, the old side of the same recorded change, only with `runningSinceFrom: "recorded"` and only when the old side had a single unambiguous digest (omitted when multiple old digests were present or truncated via `omittedOld`). `revision` and `repository` appear only when the recorded facts were not suspect and differ from the current commit; on a same-commit rebuild they (and any identical image tag) are omitted so `previous` carries only the differing tag or digest.
- **`deployment`** (omitted when `deploymentUnknown` is set):
  - `scope`: always `"manager"` — reports the manager's last deployed state, not proof about this individual workload.
  - `manager`: `{group, kind, namespace, name}` of the single GitOps manager lead.
  - `tool`: `argocd` | `fluxcd`.
  - `syncStatus`: optional sync state when known (e.g. `Synced`, `OutOfSync`, `Reconciling`).
  - `sources`: array of `{repoURL?, path?, chart?, ref?, appliedRef?, revision?, comparedRevision?, targetRevision?}` (URLs strictly parsed as hierarchical URLs on allowed schemes `http`, `https`, `ssh`, `git`, `oci`, `s3`, `gs`, schemeless SCP/Bucket endpoints, or host-only FQDN OCI registries, with userinfo/query/fragment stripped; empty `[]` when the manager has not yet recorded a deployed revision/history).
    - **Argo CD `Application`**: reports what was **deployed** — revision(s) and source(s) paired from the newest `status.history[]` entry, else a succeeded non-dry-run **full** `status.operationState.syncResult` (excluding selective syncs with `operation.sync.resources`). Never promotes `status.sync` comparison state into a deployment (comparison goes only to `syncStatus` and per-source `comparedRevision` when the positional `status.sync.revision(s)` entry differs from the deployed revision) and never reads current `spec.source(s)`. Preserves each multi-source entry's `ref` alias in `ref`.
    - **Flux `Kustomization`**: parses `status.lastAppliedRevision` (splitting on the last `@`, e.g. `main@sha1:<sha>` → `appliedRef: "main"`, `revision: "<sha>"`), sets `comparedRevision` from `status.lastAttemptedRevision`'s revision when it differs from `lastAppliedRevision`, and reads `syncedAt` from status. Always sets `path` from the Kustomization's own `spec.path`. When the referenced source object is readable, sets `repoURL` and `targetRevision` from it even if the source artifact or spec has moved past `lastAppliedRevision`, setting `sourceCurrent: false` whenever readiness, generation, or artifact revision cannot be confirmed; omits `repoURL` and `targetRevision` only when the source object cannot be read (missing, denied, or cross-namespace without access). Emits `sources: []` (with `syncStatus` when known) if `status.lastAppliedRevision` is empty.
    - **Flux `HelmRelease`**: reads `chart`, deployed version, and `syncedAt` strictly from the deployed `status.history` snapshot (never `spec`), and sets `comparedRevision` from `status.lastAttemptedRevision` when it differs from `lastAppliedRevision` and the deployed version. When the backing source object is readable, sets `repoURL` (and `targetRevision` from `spec.chart.spec.version`) from it even if the release or source has changed since the deployed snapshot, setting `sourceCurrent: false`; omits `repoURL` and `targetRevision` only when the backing source cannot be read. Emits `sources: []` (with `syncStatus` when known) if no deployed release is recorded.
  - `syncedAt`: RFC 3339 timestamp from the deployed entry when known (for Argo CD: the chosen `status.history[]` entry's `deployedAt` or succeeded full `status.operationState.finishedAt`; for Flux: the matching succeeded history entry or deployed release `lastDeployed`).
  - `sourceCurrent`: omitted unless `false`, which indicates the manager's source has changed (or couldn't be confirmed) since the recorded deployment; `repoURL` and `path` are the current ones when readable.
- **`deploymentUnknown`** (omitted when `deployment` is set): `{reason, tool?}`. When `reason` is `manager_unsupported` because the lead is a native Helm release, `tool` is set to `"helm"`.
- **`imageSetBy`**: `{"<container>": {manager}}`, the field manager that owns each template container's image on the workload now (`spec.template.spec.containers[name].image` in its managedFields; the latest write wins when several share it). Deployments, StatefulSets and DaemonSets only. Captured during the informer transform before managedFields are dropped (keyed by UID and resourceVersion, cleaned on delete), so reading it makes no live cluster API GET. Omitted when no owner was captured or the object's UID differs from the one the response describes.
- **`templateContainers`**: names of the containers and init containers declared in the workload's own Pod template, read from the informer cache. An image row whose `container` is missing here was added to the Pods by something else, such as a service-mesh injector (`istio-proxy`). Omitted when the template can't be read: Workflows, Rollouts that reference another workload's template, or a workload absent from the cache.

### Image `unknown.reason` values

| Reason | Meaning |
|---|---|
| `no_source_metadata` | The image config (and index provenance, if any) was read cleanly, but contained no VCS labels, provenance, `DD_GIT_*` env, or commit-like tag. |
| `platform_unknown` | The Pod's platform is unknown, unmatched in the OCI index, or matches multiple children whose source evidence disagrees (or exceeds 4 runnable children). |
| `registry_auth_required` | The registry rejected anonymous access and the caller had no authorized pull Secret or ambient credentials that could read the image. |
| `registry_blocked` | Radar's network guard refused the registry address or redirect (always-blocked addresses including link-local, AWS IPv6 IMDS `fd00:ec2::254`, Alibaba IMDS `100.100.100.200`, `0.0.0.0/8`, and NAT64 `64:ff9b::/96` / `64:ff9b:1::/48`; loopback under strict policy — in-cluster, auth enabled, or shared listener; a public registry redirecting or pointing its token realm into private/CGNAT space; credentials over plain HTTP; or unpinned proxy under strict policy). |
| `registry_unavailable` | Network, TLS, or upstream registry error (including unreadable or capped BuildKit provenance when no other source evidence was found). |
| `rate_limited` | The registry returned HTTP 429 (backed off per registry host and credential class — anonymous vs authenticated — so anonymous 429s do not block pull Secrets) while reading the image or its provenance (when no other source evidence was found). |
| `image_not_found` | The recorded digest no longer exists in the registry (or is hidden behind auth). |
| `image_identity_unknown` | The Pod has no registry digest in `status.*ContainerStatuses[].imageID` (e.g. Pending, image not yet pulled, or node-loaded tarball). |
| `budget_exhausted` | The per-request registry lookup budget (8s), uncached group cap (32), or outstanding lookup cap elapsed before the fetch finished (including provenance reads when no other source evidence was found). |

### Deployment `deploymentUnknown.reason` values

| Reason | Meaning |
|---|---|
| `no_manager` | The ownership view found no GitOps manager or claim for the workload within what Radar collects and the caller may read (including a stale claim whose named manager is `missing`). |
| `no_manager_found` | Nothing names a GitOps manager (no manager's list, label or annotation), but some managers' records couldn't be checked: unreadable, deploying to another cluster, or a Flux HelmRelease from before Flux 2.8, which keeps no inventory. GitOps tools stamp what they apply, so this usually means none. |
| `manager_unknown` | Radar couldn't follow the workload's controller chain or read the workload itself, so it can't say what manages it. |
| `manager_ambiguous` | Multiple managers record the workload (`shared`), a recorder and a claim disagree (`disagree`), or a claim was `omitted`, `remote`, `unresolved`, or too weak (non-copied Argo `tracking-id`, Flux `HelmRelease`, and Flux `Kustomization` claims with `unreadable` or `unchecked` checks are accepted without a recorder match). |
| `manager_unreadable` | A single manager lead was identified, but the caller lacks exact `get` access to the manager (or its namespace) or it is absent from the informer cache. |
| `manager_unsupported` | The manager kind does not expose cache-only deployment source metadata (including native Helm releases, which also set `tool: "helm"` because Radar's informer cache strips Helm release Secret payloads). |
| `manager_unavailable` | Radar's ownership read session is unavailable or the permission check on the manager was transiently undecided. |

## MCP: `runningCode` in `get_resource`

MCP `get_resource` with `include=source` returns a compact copy of this response. Without it, a workload read (default `context`, no `include=source`) also carries a short `runningCode` block so an agent sees what each container runs without asking:

```json
"runningCode": {
  "containers": [
    {"name": "app", "repo": "github.com/acme/api", "commit": "8d2a797", "from": "provenance", "since": "2026-11-30T09:02:00Z", "setBy": "argocd-controller"},
    {"name": "worker", "repo": "github.com/acme/api", "unverified": {"value": "3bddd44", "reason": "tag_only"}},
    {"name": "web", "state": "not_read"},
    {"name": "proxy", "state": "unknown", "reason": "no_source_metadata"}
  ],
  "more": "include=source"
}
```

- **Cache-only.** `runningCode` never contacts a registry. It uses registry results already cached by an earlier source read (the REST endpoint, the UI, or `include=source`), looked up under the same credentials an `include=source` read by this caller would use, plus what the Pod itself says (`DD_GIT_*` env, commit-like tags).
- **One entry per regular or sidecar container.** Init and ephemeral containers appear only with `include=source`. A container running more than one distinct answer (mid-rollout) gets one entry each, with `pods`. At most 10 entries; `omitted` counts the rest.
- **`commit`** (short SHA) and its origin `from` appear only for a revision with no `suspect` code. A suspect revision goes in `unverified: {value, reason}` with the suspect code (`may_be_inherited`, `unpaired`, `dirty_checkout`); a commit-like image tag with no revision gives `reason: "tag_only"`.
- **`repo`** is the normalized repository without its scheme, present only when the repository fact is not suspect.
- **Mid-rollout:** when a container runs more than one answer, each entry carries `pods`, and the one whose Pods started most recently has `newest: true` (the version the rollout is moving to). A tie or missing start times marks none.
- **`state: "not_read"`**: nothing is cached for that image and the Pod names no commit; `include=source` reads the registry.
- **`state: "unknown"`** with a `reason`: Radar read the image and found no commit. The reason is one from the table above, or `no_commit_recorded` (the image names a repository but no commit) or `provenance_unreadable` (it names a repository and its build provenance couldn't be read, so a commit may exist).
- **`since`** is the entry's `runningSince` from the REST response. When one entry merges rows whose times differ (one commit in two digests), it is omitted.
- **`setBy`** is the `manager` from `imageSetBy` for that container, read from the informer transform capture with no live cluster API GET or registry read; omitted when unavailable.
- **Omitted silently** when any `include=source` gate refuses the caller, the read fails, the kind is not a supported workload, or `context=none` is set. `include=source` returns the full `source` block instead of `runningCode`.

MCP `diagnose` carries the same `runningCode` and `configRevision` for a supported workload target, or for a Pod the workload at the top of its controller chain (a Deployment above its ReplicaSet), named in `runningCode.workload`. The same gates apply to that workload; a refusal omits both fields.

`configRevision: {manager, revision}` sits beside it when the workload's GitOps manager recorded a single deployed revision (the `deployment` block's `sources[].revision`, short when it is a SHA). It is the manager's last recorded deployment of its config source, read from the informer cache, and says nothing about the code the containers run.

## CI setup for best coverage

To give Radar accurate, tamper-evident commit attribution:

1. **Keep BuildKit provenance enabled (recommended).** `docker buildx build` emits SLSA provenance by default (`--provenance=mode=min` or `mode=max`) and records the Git source and revision in provenance automatically (`BUILDX_GIT_INFO`, on unless disabled) when building from a Git checkout, even if `.git` is excluded from the build context by `.dockerignore`; `BUILDX_GIT_LABELS` additionally writes OCI labels. Provenance requires a builder that stores attestations (for example, `docker/setup-buildx-action`'s `docker-container` driver) and pushing the OCI image index rather than stripping attestations.
2. **Set OCI labels on the final stage.** Use `docker/metadata-action` (or explicit `--label` flags) to set `org.opencontainers.image.source`, `org.opencontainers.image.revision`, and `org.opencontainers.image.created` so single-manifest images and child-digest pulls still carry fresh, non-inherited metadata.
3. **Or pass `DD_GIT_*` environment variables.** Setting `DD_GIT_REPOSITORY_URL` and `DD_GIT_COMMIT_SHA` on the Pod spec (`env`) or image (`ENV`) works even when the container registry is unreachable or private without readable pull Secrets.

## Authorization and private-registry credentials

- **Endpoint gate:** Requires namespace access, `get` on the workload kind, `list pods`, and `get pods` in the workload's namespace. `runningSince` reads only rows about the workload itself, which workload history already shows to anyone with namespace access; its `replicaset` rule also needs `get replicasets`. `imageSetBy` uses the same workload/Pod read gate and is served from the informer transform capture.
- **Node platform:** Reading each Pod's own Node OS/architecture from the cache requires `list nodes` (platforms are never borrowed from another Pod). When a Pod's platform is unknown (`platformAssumed: true`), a single-platform OCI index reveals its real platform; a multi-arch index checks up to 4 runnable children and reports source only when all agree, otherwise `platform_unknown`.
- **Private registries:** Uses Radar's guarded registry transport and per-mode network rules, with a looser credential rule for signed-in users (below) — see [Java4Shell registry access](authentication.md#java4shell-registry-access). In particular:
  - In **local loopback** mode with auth off, Radar may use readable workload pull Secrets and ambient credentials on the host, and allows loopback connections only for the registry endpoint named by the Pod (still requiring HTTPS whenever a request may carry credentials).
  - Under **strict address policy** (running in-cluster, auth enabled, or on a shared listener), loopback addresses and unpinned proxies are refused (`registry_blocked`).
  - Always-blocked addresses are refused in every mode before any private-address exception: link-local, unspecified, multicast, AWS EC2 IPv6 IMDS (`fd00:ec2::254/128`), Alibaba Cloud IMDS (`100.100.100.200/32`), `0.0.0.0/8`, and NAT64 (`64:ff9b::/96` and `64:ff9b:1::/48`).
  - Authenticated reads allow a second private token or blob host (RFC 1918 / CGNAT) **only when the Pod's named registry itself resolves to private/CGNAT space** (or is an IP literal in that space), while still requiring HTTPS whenever credentials are sent. An authenticated read also talks to the named registry only over HTTPS, so a plain-HTTP answer (which the client accepts for private-IP, `localhost` and `.local` registries) can never choose where the credentials go. A public named registry can never redirect or point its token realm into private/CGNAT space (`registry_blocked`). Anonymous reads restrict private addresses strictly to the Pod's named registry.
  - On a **shared listener without authentication** (`auth.mode: none` on `0.0.0.0`, including the default Helm chart and Docker image), Radar's own ambient cloud/Docker credentials are disabled; only Pod pull Secrets held in Radar's cache are used, and cross-site browser reads are refused.
  - When **signed in**, any user who can `get` the Pod may have Radar read its image's source with Radar's own credentials and all of the Pod's pull Secrets held in Radar's cache, without `get` on the Secret or `create pods/exec`. Image inspection reads image files, while Java4Shell reads only the image manifest and config; both keep their existing stricter credential rules unchanged. The workload source read fetches manifests, image config, and BuildKit provenance and returns only repository and commit values, so viewers and the hosted AI reader get the same private-image coverage as Radar itself.
  - **Upgrade note:** Upgrading an installation that already sets `RADAR_ECR_REGISTRIES` (or its legacy name `RADAR_JAVA4SHELL_ECR_REGISTRIES`) or runs with GKE Workload Identity ADC extends that ambient private-registry metadata access to all signed-in Pod readers for workload source lookups. Setting `RADAR_ECR_REGISTRIES=""` explicitly overrides the legacy variable.
  - Registry lookups are cached by `(digest, platform, policy, credential identity)` with normalized, length-bounded (≤512 bytes) values under an 8 MiB LRU byte budget, so a cached private result is only ever served to callers authorized for that exact credential. Anonymous successes are cached for 24 hours, pull-Secret successes (keyed by Secret UID and resourceVersion) for 1 hour, ambient (`radar`) credential successes for 5 minutes, and ambient (`radar`) credential failures for 30 seconds (so a fresh `docker login` takes effect quickly).
- **Deployment block:** Uses the REST ownership view (`ownershipAccess`) to select the manager lead, then checks exact `get` access (`agentOwnershipAccess`) on the manager and on any referenced Flux source (cross-namespace sources the caller cannot read omit `repoURL`).

## Known limits

- **Child-digest pulls cannot see provenance:** If a kubelet records a single-platform child manifest digest rather than the multi-arch OCI image index digest, BuildKit's attestation manifest is not reachable from that digest (`provenance: "no_index"`). Radar deliberately never resolves a mutable tag to look for an index. Labels and `DD_GIT_*` env still work.
- **Manager-level deployment facts:** `deployment` reports what the Argo CD Application or Flux Kustomization/HelmRelease last deployed (`scope: "manager"`), not proof that this specific workload's running Pods match that revision (for instance, during a rollout or when a resource is ignored/drifted).
- **Flux `HelmRelease` `spec.chartRef` omits `targetRevision`:** For Flux v2 `HelmRelease` objects using `spec.chartRef` (instead of `spec.chart.spec.version`), `targetRevision` is not populated; the deployed chart version and source URL are still reported.
- **Image automation is not modelled:** Tools such as Argo CD Image Updater or Flux Image Update Automation that rewrite image tags outside or ahead of the recorded manifest revision are not modelled separately; the image row shows the commit of the image actually running, while `deployment` shows the manager's last deployed revision.
- **Informer-cache-only deployment reads:** The deployment block makes no live Kubernetes API calls. Native Helm releases return `manager_unsupported` because Radar's informer cache strips Helm release Secret payloads to digests.

## Applications: code by environment

The application page reads this endpoint for every workload of every environment it groups (up to 24 workloads; beyond that the Environments panel keeps each environment's state and says that code isn't compared) and shows:

- **Environments panel on Overview:** one row per environment with its health and readiness, the commit it runs, what deployed it, a stuck rollout, and whether its code matches the environment being viewed ("same code", or "differs" with a compare link between two full commits in one GitHub or GitLab repository). Multi-workload apps add a workload × environment grid: a workload's name opens it in the environment being viewed, and a muted cell ("commit not known", "can't read") opens that workload, whose Source block has the reason, or switches to the other environment it belongs to. Single-workload apps, which open the workload page directly, show it at the top of the workload's Overview. Each environment is compared with the one being viewed; no environment order (dev → prod) is assumed.
- **Environment pills:** unchanged, except that each pill's tooltip names its commit.
- **Header:** Version (the image tags, or the app's declared version) and, beside it, Code (the verified commits of the environment on screen). Code is left out when no commit is verified and names what is missing when only part is known. The Workloads table has a Code column.
- **Since and set by:** the workload's Source block says, per container, since when its image runs (`runningSince`, with its source on hover), what ran before (`previous`) and who set the image (`imageSetBy`; when a GitOps manager owns the workload and any other client set the image, it reads `"image set outside <Manager> (<client>)"` in amber — e.g. `"image set outside Argo CD (kubectl)"` or `"image set outside Flux (helm)"`; otherwise `"image set by <client>"`). An environment's single commit shows "since …" in the Environments panel and the header Code fact's tooltip. A change rebuilt from a reused ReplicaSet (`approximateTime`) shows "after <time>" and "time approximate" on Deploys and the Timelines, and is never placed under a delivery.
- **Private registries:** where a commit isn't known because Radar needs registry access, the UI adds the fix only when it is certain how Radar reaches registries: a local Radar on loopback with authentication off, or a signed-in local Radar ("Log in to the registry (docker login / cloud CLI) on the machine running Radar."); a signed-in in-cluster Radar on EKS ("Give Radar's ServiceAccount ECR read (IRSA) and set RADAR_ECR_REGISTRIES.") or GKE ("Give Radar's ServiceAccount Artifact Registry read (Workload Identity)."), and the cloud fixes only for that cloud's registries (a private ECR host like `123456789012.dkr.ecr.us-east-1.amazonaws.com`; `gcr.io`, `*.gcr.io` or `*-docker.pkg.dev`). Otherwise only the docs link shows, since Radar's own credentials are off on a shared listener without authentication.
- **Third-party sidecars:** a container whose image records no commit at all, next to one that does, stays unnamed as unknown and allows "Same" when both environments run its same image digest and platform; differing sidecar digests downgrade the comparison to unknown.

What counts, so that "Same" is never claimed without proof:

- Only images a Pod runs (a registry digest) with a verified revision count. Tag-derived candidates and revisions flagged `may_be_inherited` or `unpaired` never do.
- Only containers in `templateContainers` count; without it, regular containers (`kind: "container"`) and native sidecars (`kind: "sidecar"`) both count. Init and ephemeral containers never count.
- Workloads pair one-to-one across environments (same kind and name, else the name without its environment affix). An unpaired workload, an unreadable environment, a workload kind this endpoint doesn't cover, or a container whose commit is known on one side only rules out "Same"; a confident difference still reads "Differs".
- Commits are equal as full SHAs, or as a 7+ character prefix within the same repository. A container with no commit on either side counts as the same only when both run the same image digests.

The Deploys tab shows the `RunningCodeChanged` rows described below among the app's GitOps deliveries. Each says who set the image (from `setBy`): `"image set by Argo CD"` when set by the app's GitOps manager, `"image set outside <Manager> (<client>)"` in amber when set by any other client (e.g. `"image set outside Argo CD (kubectl)"` or `"image set outside Flux (helm)"`), or `"image set by <client>"` without a GitOps manager. A change set by the app's own GitOps manager is shown under the delivery that shipped it: the closest earlier successful delivery within 30 minutes (falling back to a later one only when none earlier qualifies in the window), with no other delivery or outside exact-time change in between (approximate-time rebuilt rows do not act as barriers); any other change stands alone by time. Each Argo CD or Flux delivery says "shipped code" when changes sit under it, or "code not recorded" when it predates the dated recording boundary that draws the history divider (when no dated boundary is known, neither the divider nor "code not recorded" is shown); otherwise it carries no label. Consecutive deliveries of one revision that shipped no code collapse into one row with a count and time range. The application Timeline shows the same rows (including "From ReplicaSet history" for rebuilt rows) and names the image edit each one followed. Deploys, the application Timeline and the workload and cluster Timelines draw a change the same way: the old commit struck through, the new one, and a Compare link when both are full commits in one GitHub or GitLab repository (including rollbacks, with a single "Rolled back" label). A side with no verified commit shows its image tag or short digest (or `tag <value>` for a commit-like tag); the expanded Timeline row says in words why its commit isn't known.

## History

When a workload's running container image digest changes while Radar is running, Radar records an informer update row on the workload's timeline with `reason: "RunningCodeChanged"`.

- **When rows are written:** Radar tracks the set of running registry image digests per regular container for `Deployment`, `StatefulSet`, and `DaemonSet` roots (following controller owner references with UID checks). Initial sync establishes the baseline without emitting rows. After sync completes, Radar writes one row when:
  - a new digest starts its first running Pod for a container that previously ran another digest (including across a scale-to-zero or `Recreate` gap; if multiple old digests were still running, all of them are listed as old), or
  - an aborted rollout returns the container's running cohort to a single earlier digest different from the last announced digest (`transition: "rolled_back"`).
- **What each row contains:** One `FieldChange` per container at `running.<container>` with `oldValue` (array of sides, one per prior digest) and `newValue` (the new side plus event-level metadata: `transition: "rolled_back"` for rollbacks and omitted for ordinary changes, `omittedOld`, `setBy`, `reconstructed`, `approximateTime`). Each side records `digest` (omitted on tag-only rebuilt rows), `image`, resolved `repository` / `revision` / `revisionCandidate` facts, `provenance`, and `unknown` when unresolved. `diff.summary` and `message` carry a standalone summary (for example `api: acme/api 3f2a1bc → 9e01d7a`). Source metadata is resolved asynchronously at transition time with a 45-second per-job budget; if resolution is unavailable, times out, or the queue is full, Radar still writes the row with digests and `unknown: "not_resolved"`.
- **Background credential rule:** Resolution runs server-side without a requesting user, using a fixed process-wide policy set at startup:
  - **Auth enabled:** Radar's ambient credentials plus the Pod's cached pull Secrets.
  - **Auth disabled, in-cluster or shared listener:** the Pod's cached pull Secrets only (no ambient Radar credentials).
  - **Auth disabled, local loopback (not in-cluster):** Radar's ambient credentials plus the Pod's cached pull Secrets.
- **Who set the image:** the new side carries `setBy: {manager}`, the field manager that last wrote that container's image in the workload's template (read once from the object's managedFields), recorded only when that write's timestamp is no more than 30 minutes before and no more than 1 minute after the change was observed (the timestamp is kept internal and not emitted on the wire).
- **Access and visibility:** `RunningCodeChanged` rows live in the workload's normal timeline and appear in workload history (`/api/workloads/{kind}/{namespace}/{name}/history`) and MCP `get_changes`, rebuilt rows included (marked `source: "replicaset_history"` there). With authentication enabled, reading `RunningCodeChanged` rows requires `get pods` in the workload's namespace (matching `/source`), in addition to read access to the workload itself.
- **Limits:**
  - Rows are recorded live while Radar is running. After a restart, Radar rebuilds a Deployment's recent image changes from its ReplicaSets (each keeps its template's images and creation time): consecutive revisions only, skipping unfinished rollouts, within the store's retention or 7 days, the newest 5 per Deployment and at most 500 rows per run. Rebuilt rows have `source: "historical"` and `reconstructed: true`, name images by tag, and carry a commit only for a digest-pinned image Radar had already read. Config changes and StatefulSet or DaemonSet changes made while Radar was down are not rebuilt.
  - A revision whose ReplicaSet a rollback reused (it carries `deployment.kubernetes.io/revision-history`, or was created before the revision it followed) keeps its first creation time, so its rebuilt row's time is only a lower bound: the later of the two ReplicaSets' creation times. Its new side has `approximateTime: true` and its summary ends "(from ReplicaSet history, time approximate)". MCP `get_changes` ranking and issue correlation leave these rows out; workload history still lists them, and `/source` never dates a digest from one.
  - Rows follow the configured timeline store's retention and capacity limits.
  - Scoped to `Deployment`, `StatefulSet`, and `DaemonSet` roots (Argo Rollouts, Workflows, Jobs, and CronJobs are not tracked yet).
