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
- `org.opencontainers.image.created` is more than one hour older than the image config's `created` timestamp (suppressed for repository facts when the repository owner matches the running image reference's first path component after the registry host, case-insensitive; revision facts still flag stale `created`).
- The label repository matches `org.opencontainers.image.base.name`.

When repository and revision resolve from **different** origins and the lower-precedence fact comes from an inheritable origin (`oci-label`, `label-schema`, `image-env`), that lower fact is flagged with `suspect: "unpaired"` (unless already flagged `may_be_inherited`) so callers treat the cross-origin pairing as unverified.

A provenance revision ending in `-dirty` is stripped to the commit SHA and flagged with `suspect: "dirty_checkout"`.

## Response fields and unknown reasons

The endpoint responds with `Cache-Control: private, no-store`:

- **`workload`**: `{group, kind, namespace, name}` of the requested workload.
- **`observedAt`**: RFC 3339 UTC timestamp when Radar assembled the response.
- **`images`**: One entry per distinct `(container, digest, platform)` group across eligible Pods (empty array `[]` when the workload has no eligible Pods). Replicated workloads (`Deployment`, `ReplicaSet`, `StatefulSet`, `DaemonSet`, `Rollout`) include only active (non-completed) Pods; batch workloads (`Job`, `CronJob`, `Workflow`) also include completed (`Succeeded`/`Failed`) Pods, newest first, capped at 20 Pods per container name:
  - `container`, `kind` (`container` | `sidecar` | `init` | `ephemeral`), `image`, `digest`, `platform`, `platformAssumed`, `pods`. Each Pod uses only its own Node's platform (never borrowed from another Pod). When a Pod's platform is unknown (`platformAssumed: true`) and an OCI index has exactly one runnable non-attestation manifest, Radar selects it and reports its real platform with `platformAssumed: false`. When the index has multiple runnable children (up to 4), Radar reads them and reports `source` only if all children agree on repository and revision; otherwise it reports `unknown.reason: "platform_unknown"`. When a Node reports a variant, descriptor selection matches it exactly and refuses ambiguous variants (`platform_unknown`).
  - `source`: `{repository?, revision?, revisionCandidate?, alternatives?}` where each fact is `{value, from, suspect?}`. Repository URLs are normalized and redacted (userinfo, query, fragment dropped; `http://` stays `http://`; SCP/SSH rewrite to `https://` only for `github.com`, `gitlab.com`, and `bitbucket.org`, keeping `ssh://host/path` for other hosts).
  - `provenance`: `read` | `none` | `no_index` | `unreadable` | `not_checked`. When provenance retrieval fails (e.g. HTTP 429 or deadline) or hits the attestation/layer cap with matching candidates remaining, already-read image config evidence is preserved and `provenance` reports `unreadable`; if no source evidence was found at all, `unknown.reason` reports the provenance failure (`rate_limited`, `budget_exhausted`, or `registry_unavailable`) instead of `no_source_metadata`.
  - `unknown`: `{reason}` when no source evidence could be resolved or the registry read failed.
- **`deployment`** (omitted when `deploymentUnknown` is set):
  - `scope`: always `"manager"` — reports the manager's last deployed state, not proof about this individual workload.
  - `manager`: `{group, kind, namespace, name}` of the single GitOps manager lead.
  - `tool`: `argocd` | `flux`.
  - `syncStatus`: optional sync state when known (e.g. `Synced`, `OutOfSync`, `Reconciling`).
  - `sources`: array of `{repoURL?, path?, chart?, ref?, revision?, targetRevision?}` (URLs strictly parsed as hierarchical URLs on allowed schemes `http`, `https`, `ssh`, `git`, `oci`, `s3`, `gs`, or schemeless SCP/Bucket endpoints, with userinfo/query/fragment stripped; empty `[]` when the manager has not yet recorded a deployed revision/history).
    - **Argo CD `Application`**: reports what was **deployed** — revision(s) and source(s) paired from the newest `status.history[]` entry, else a succeeded non-dry-run **full** `status.operationState.syncResult` (excluding selective syncs with `operation.sync.resources`). Never promotes `status.sync` comparison state into a deployment (comparison goes only to `syncStatus` and `latestRevision`) and never reads current `spec.source(s)`. Preserves each multi-source entry's `ref` alias.
    - **Flux `Kustomization`**: parses `status.lastAppliedRevision` (e.g. `main@sha1:<sha>` → `ref: "main"`, `revision: "<sha>"`) and `syncedAt` from status always. Includes `repoURL`, `path`, and `targetRevision` only when the current spec and referenced source object provably produced `lastAppliedRevision` (`Ready=True`, `observedGeneration == generation`, `lastAttemptedRevision == lastAppliedRevision`, and matching source artifact); otherwise omits them and sets `sourceCurrent: false`. Emits `sources: []` (with `syncStatus` when known) if `status.lastAppliedRevision` is empty.
    - **Flux `HelmRelease`**: reads `chart`, deployed version, and `syncedAt` strictly from the deployed `status.history` snapshot (never `spec`). Includes `repoURL` and `targetRevision` only under the same readiness condition (and when no newer failed history entry supersedes the deployed release and the backing source is current); otherwise omits them and sets `sourceCurrent: false`. Emits `sources: []` (with `syncStatus` when known) if no deployed release is recorded.
  - `syncedAt`: RFC 3339 timestamp from the deployed entry when known (for Argo CD: the chosen `status.history[]` entry's `deployedAt` or succeeded full `status.operationState.finishedAt`; for Flux: the matching succeeded history entry or deployed release `lastDeployed`).
  - `latestRevision`: optional compared revision(s) from Argo CD `status.sync.revision(s)` when it differs from the deployed revision(s) (e.g. while `OutOfSync` or before any full sync has been recorded).
  - `sourceCurrent`: omitted unless `false`, which indicates a Flux manager has a deployed revision/release whose current spec or referenced source object is not proven to have produced it (so `repoURL`, `path`, and `targetRevision` were omitted).
- **`deploymentUnknown`** (omitted when `deployment` is set): `{reason}`.

### Image `unknown.reason` values

| Reason | Meaning |
|---|---|
| `no_source_metadata` | The image config (and index provenance, if any) was read cleanly, but contained no VCS labels, provenance, `DD_GIT_*` env, or commit-like tag. |
| `platform_unknown` | The Pod's platform is unknown (or ambiguous across variants in the OCI index) and the multi-arch index has either more than 4 runnable children or children whose source evidence disagrees. |
| `registry_auth_required` | The registry rejected anonymous access and the caller had no authorized pull Secret or ambient credentials that could read the image. |
| `registry_blocked` | Radar's network guard refused the registry address or redirect (loopback under strict policy — in-cluster, auth enabled, or shared listener — link-local, credentials over plain HTTP, or unpinned proxy under strict policy). |
| `registry_unavailable` | Network, TLS, or upstream registry error (including unreadable or capped BuildKit provenance when no other source evidence was found). |
| `rate_limited` | The registry returned HTTP 429 (backed off per registry host) while reading the image or its provenance (when no other source evidence was found). |
| `image_not_found` | The recorded digest no longer exists in the registry (or is hidden behind auth). |
| `image_identity_unknown` | The Pod has no registry digest in `status.*ContainerStatuses[].imageID` (e.g. Pending, image not yet pulled, or node-loaded tarball). |
| `budget_exhausted` | The per-request registry lookup budget (8s), uncached group cap (32), or outstanding lookup cap elapsed before the fetch finished (including provenance reads when no other source evidence was found). |

### Deployment `deploymentUnknown.reason` values

| Reason | Meaning |
|---|---|
| `no_manager` | The ownership view found no GitOps manager or claim for the workload within what Radar collects and the caller may read (including a stale claim whose named manager is `missing`). |
| `manager_unknown` | No manager evidence was readable for the workload because ownership collection gaps prevented a complete check (`unknown`). |
| `manager_ambiguous` | Multiple managers record the workload (`shared`), a recorder and a claim disagree (`disagree`), or a claim was `omitted`, `remote`, `unresolved`, or too weak (only a non-copied Argo `tracking-id` claim with `unreadable` or `unchecked` check is accepted without a recorder match). |
| `manager_unreadable` | A single manager lead was identified, but the caller lacks exact `get` access to the manager (or its namespace) or it is absent from the informer cache. |
| `manager_unsupported` | The manager kind does not expose cache-only deployment source metadata (including native Helm releases, whose release Secret payloads are stripped from Radar's informer cache). |
| `manager_unavailable` | Radar's ownership read session is unavailable (e.g. cache not ready or no dependent kinds collected). |

## CI setup for best coverage

To give Radar accurate, tamper-evident commit attribution:

1. **Keep BuildKit provenance enabled (recommended).** `docker buildx build` emits SLSA provenance by default (`--provenance=mode=min` or `mode=max`) and records the Git source and revision in provenance automatically (`BUILDX_GIT_INFO`, on unless disabled) when building from a Git checkout, even if `.git` is excluded from the build context by `.dockerignore`; `BUILDX_GIT_LABELS` additionally writes OCI labels. Provenance requires a builder that stores attestations (for example, `docker/setup-buildx-action`'s `docker-container` driver) and pushing the OCI image index rather than stripping attestations.
2. **Set OCI labels on the final stage.** Use `docker/metadata-action` (or explicit `--label` flags) to set `org.opencontainers.image.source`, `org.opencontainers.image.revision`, and `org.opencontainers.image.created` so single-manifest images and child-digest pulls still carry fresh, non-inherited metadata.
3. **Or pass `DD_GIT_*` environment variables.** Setting `DD_GIT_REPOSITORY_URL` and `DD_GIT_COMMIT_SHA` on the Pod spec (`env`) or image (`ENV`) works even when the container registry is unreachable or private without readable pull Secrets.

## Authorization and private-registry credentials

- **Endpoint gate:** Requires namespace access, `get` on the workload kind, `list pods`, and `get pods` in the workload's namespace.
- **Node platform:** Reading each Pod's own Node OS/architecture from the cache requires `list nodes` (platforms are never borrowed from another Pod). When a Pod's platform is unknown (`platformAssumed: true`), a single-platform OCI index reveals its real platform; a multi-arch index checks up to 4 runnable children and reports source only when all agree, otherwise `platform_unknown`.
- **Private registries:** Uses the same per-mode network rules as Java4Shell and guarded image inspection, and the same credential rules except for signed-in users (below) — see [Java4Shell registry access](authentication.md#java4shell-registry-access). In particular:
  - In **local loopback** mode with auth off, Radar may use readable workload pull Secrets and ambient credentials on the host, and allows loopback connections only for the registry endpoint named by the Pod (still requiring HTTPS whenever a request may carry credentials).
  - Under **strict address policy** (running in-cluster, auth enabled, or on a shared listener), loopback addresses and unpinned proxies are refused (`registry_blocked`).
  - Matching guarded image inspection (`inspector.go`), authenticated private reads allow a second private token or blob host (RFC 1918 / CGNAT) while still blocking link-local metadata, loopback under strict policy, and plain-HTTP credentials; anonymous reads restrict private addresses strictly to the Pod's named registry.
  - On a **shared listener without authentication** (`auth.mode: none` on `0.0.0.0`, including the default Helm chart and Docker image), Radar's own ambient cloud/Docker credentials are disabled; only Pod pull Secrets held in Radar's cache are used, and cross-site browser reads are refused.
  - When **signed in**, any user who can `get` the Pod may have Radar read its image's source with Radar's own credentials and all of the Pod's pull Secrets held in Radar's cache, without `get` on the Secret or `create pods/exec`. This differs from Java4Shell and image inspection, which read the image's files and keep the stricter rule: this read fetches only manifests, the image config and provenance, and returns repository and commit values. Viewers and the hosted AI reader therefore get the same private-image coverage as Radar itself.
  - Registry lookups are cached by `(digest, platform, policy, credential identity)` with normalized, length-bounded (≤512 bytes) values under an 8 MiB LRU byte budget, so a cached private result is only ever served to callers authorized for that exact credential. Anonymous successes are cached for 24 hours, pull-Secret successes (keyed by Secret UID and resourceVersion) for 1 hour, and ambient (`radar`) credential successes for 5 minutes.
- **Deployment block:** Uses the REST ownership view (`ownershipAccess`) to select the manager lead, then checks exact `get` access (`agentOwnershipAccess`) on the manager and on any referenced Flux source (cross-namespace sources the caller cannot read omit `repoURL`).

## Known limits

- **Child-digest pulls cannot see provenance:** If a kubelet records a single-platform child manifest digest rather than the multi-arch OCI image index digest, BuildKit's attestation manifest is not reachable from that digest (`provenance: "no_index"`). Radar deliberately never resolves a mutable tag to look for an index. Labels and `DD_GIT_*` env still work.
- **Manager-level deployment facts:** `deployment` reports what the Argo CD Application or Flux Kustomization/HelmRelease last deployed (`scope: "manager"`), not proof that this specific workload's running Pods match that revision (for instance, during a rollout or when a resource is ignored/drifted).
- **Flux `HelmRelease` `spec.chartRef` omits `targetRevision`:** For Flux v2 `HelmRelease` objects using `spec.chartRef` (instead of `spec.chart.spec.version`), `targetRevision` is not populated; the deployed chart version and source URL are still reported.
- **Image automation is not modelled:** Tools such as Argo CD Image Updater or Flux Image Update Automation that rewrite image tags outside or ahead of the recorded manifest revision are not modelled separately; the image row shows the commit of the image actually running, while `deployment` shows the manager's last deployed revision.
- **Informer-cache-only deployment reads:** The deployment block makes no live Kubernetes API calls. Native Helm releases return `manager_unsupported` because Radar's informer cache strips Helm release Secret payloads to digests.

## History

When a workload's running container image digest changes while Radar is running, Radar records an informer update row on the workload's timeline with `reason: "RunningCodeChanged"`.

- **When rows are written:** Radar tracks the set of running registry image digests per regular container for `Deployment`, `StatefulSet`, and `DaemonSet` roots (following controller owner references with UID checks). Initial sync establishes the baseline without emitting rows. After sync completes, Radar writes one row when:
  - a new digest starts its first running Pod for a container that previously ran another digest (including across a scale-to-zero or `Recreate` gap; if multiple old digests were still running, all of them are listed as old), or
  - an aborted rollout returns the container's running cohort to a single earlier digest different from the last announced digest (`transition: "rolled_back"`).
- **What each row contains:** One `FieldChange` per container at `running.<container>` with `oldValue` (array of sides, one per prior digest) and `newValue` (the new side, including `transition: "started" | "rolled_back"`). Each side records `digest`, `image`, `platform`, resolved `repository` / `revision` / `revisionCandidate` facts, `provenance`, and `unknown` when unresolved. `diff.summary` and `message` carry a standalone summary (for example `api: acme/api 3f2a1bc → 9e01d7a`). Source metadata is resolved asynchronously at transition time with a 10-second per-job budget; if resolution is unavailable, times out, or the queue is full, Radar still writes the row with digests and `unknown: "not_resolved"`.
- **Background credential rule:** Resolution runs server-side without a requesting user, using a fixed process-wide policy set at startup:
  - **Auth enabled:** Radar's ambient credentials plus the Pod's cached pull Secrets.
  - **Auth disabled, in-cluster or shared listener:** the Pod's cached pull Secrets only (no ambient Radar credentials).
  - **Auth disabled, local loopback (not in-cluster):** Radar's ambient credentials plus the Pod's cached pull Secrets.
- **Access and visibility:** `RunningCodeChanged` rows live in the workload's normal timeline and appear in workload history (`/api/workloads/{kind}/{namespace}/{name}/history`) and MCP `get_changes`. Anyone authorized to read the workload's history can read these rows.
- **Limits:**
  - Only transitions observed while Radar is running are recorded; Radar does not reconstruct historical digests from before startup or during downtime.
  - Rows follow the configured timeline store's retention and capacity limits.
  - Scoped to `Deployment`, `StatefulSet`, and `DaemonSet` roots (Argo Rollouts, Workflows, Jobs, and CronJobs are not tracked yet).
