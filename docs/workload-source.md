# Workload source (running commit & deployed revision)

`GET /api/workloads/{kind}/{namespace}/{name}/source` answers two separate questions about a running workload without conflating them:

1. **Code source (`images[]`):** Which source repository and commit built the container images currently running in the workload's Pods?
2. **Deployment source (`deployment`):** Which Git repository, chart, and revision did the workload's GitOps manager last sync?

Keeping these apart matters: an application repository's commit (baked into the container image) and a GitOps repository's commit (synced by Argo CD or Flux) are often in different repositories and advance on different schedules.

## Image source detection order

For each distinct `(container, recorded digest)` group across the workload's active Pods, Radar fetches the image's manifest/config (and, when the recorded digest is an OCI image index, its BuildKit SLSA provenance attestation) and resolves **repository** and **revision** independently, highest trust first:

| Precedence | `from` value | Source |
|---|---|---|
| 1 | `provenance` | BuildKit SLSA provenance attestation (`https://slsa.dev/provenance/v0.2` or `/v1`) attached to the OCI image index |
| 2 | `oci-label` | Image config labels `org.opencontainers.image.source` and `org.opencontainers.image.revision` |
| 3 | `label-schema` | Legacy image config labels `org.label-schema.vcs-url` and `org.label-schema.vcs-ref` |
| 4 | `pod-env` | Literal container env vars `DD_GIT_REPOSITORY_URL` and `DD_GIT_COMMIT_SHA` on the Pod spec (when all Pods in the group agree) |
| 5 | `image-env` | Image config `ENV` entries `DD_GIT_REPOSITORY_URL` and `DD_GIT_COMMIT_SHA` |
| Candidate only | `image-tag` | A 7–40 hex commit-like image tag (with at least one `a–f` letter, optional `sha-` prefix) emitted only as `revisionCandidate` when no revision was resolved |

### Why provenance beats labels

Container image config labels are **inherited across `FROM`**. Popular base images (Chainguard, Bitnami, distroless, and internal corporate base images) commonly set `org.opencontainers.image.source` and `org.opencontainers.image.revision` to the base image's repository and commit. If an application build forgets to overwrite those labels, reading labels first silently attributes the workload to the base image's repository.

BuildKit SLSA provenance attestations are generated per build rather than inherited from a base layer, so provenance always outranks labels. Because repository and revision are resolved independently, a build whose provenance or labels supply only one field can still combine facts from two origins, and every fact reports its `from` origin.

When a lower-precedence source disagrees with the winning value, it is recorded in `source.alternatives` (up to 4 entries). Inheritable values (`oci-label`, `label-schema`, `image-env`) are flagged with `suspect: "may_be_inherited"` when any of these hold:

- Provenance reports a different repository or revision.
- `org.opencontainers.image.created` is more than one hour older than the image config's `created` timestamp.
- The label repository matches `org.opencontainers.image.base.name`.

A provenance revision ending in `-dirty` is stripped to the commit SHA and flagged with `suspect: "dirty_checkout"`.

## Response fields and unknown reasons

The endpoint responds with `Cache-Control: private, no-store`:

- **`workload`**: `{group, kind, namespace, name}` of the requested workload.
- **`observedAt`**: RFC 3339 UTC timestamp when Radar assembled the response.
- **`images`**: One entry per distinct `(container, digest)` group across running/pending Pods (empty array `[]` when the workload has no active Pods):
  - `container`, `kind` (`container` | `sidecar` | `init` | `ephemeral`), `image`, `digest`, `platform`, `platformAssumed`, `pods`.
  - `source`: `{repository?, revision?, revisionCandidate?, alternatives?}` where each fact is `{value, from, suspect?}`. Repository URLs are normalized and redacted (userinfo, query, fragment dropped).
  - `provenance`: `read` | `none` | `no_index` | `unreadable` | `not_checked`.
  - `unknown`: `{reason}` when no source evidence could be resolved or the registry read failed.
- **`deployment`** (omitted when `deploymentUnknown` is set):
  - `scope`: always `"manager"` — reports the manager's synced state, not proof about this individual workload.
  - `manager`: `{group, kind, namespace, name}` of the single GitOps manager lead.
  - `tool`: `argocd` | `flux` | `helm`.
  - `sources`: array of `{repoURL?, path?, chart?, ref?, revision?, targetRevision?}` (URLs redacted via `prom.SafeAddress` / normalized).
    - **Argo CD `Application`**: pairs `status.sync.revision` with `status.sync.comparedTo.source`, or `status.sync.revisions[i]` with `status.sync.comparedTo.sources[i]` positionally — never current `spec.source(s)`.
    - **Flux `Kustomization`**: parses `status.lastAppliedRevision` (e.g. `main@sha1:<sha>` → `ref: "main"`, `revision: "<sha>"`) and resolves `spec.sourceRef` from the informer cache when the caller can read it.
    - **Flux `HelmRelease`**: reads the deployed release from `status.history` (`chart`, deployed version, `lastDeployed`) and resolves the chart source URL from the cache when readable.
  - `syncedAt`: RFC 3339 timestamp when known (for Argo CD: `status.operationState.finishedAt` when the operation succeeded, was not a dry run, and its `syncResult` revision(s) match `status.sync`, else the newest matching `status.history[]` entry; for Flux: the matching succeeded history entry or deployed release `lastDeployed`).
- **`deploymentUnknown`** (omitted when `deployment` is set): `{reason}`.

### Image `unknown.reason` values

| Reason | Meaning |
|---|---|
| `no_source_metadata` | The image config (and index provenance, if any) was read, but contained no VCS labels, provenance, `DD_GIT_*` env, or commit-like tag. |
| `registry_auth_required` | The registry rejected anonymous access and the caller had no authorized pull Secret or ambient credentials that could read the image. |
| `registry_blocked` | Radar's network guard refused the registry address or redirect (loopback in-cluster, link-local, plain HTTP with credentials, or unpinned proxy). |
| `registry_unavailable` | Network, TLS, or upstream registry error. |
| `rate_limited` | The registry returned HTTP 429 (backed off per registry host). |
| `image_not_found` | The recorded digest no longer exists in the registry (or is hidden behind auth). |
| `image_identity_unknown` | The Pod has no registry digest in `status.*ContainerStatuses[].imageID` (e.g. Pending, image not yet pulled, or node-loaded tarball). |
| `budget_exhausted` | The per-request registry lookup budget (8s) elapsed before the fetch finished. |

### Deployment `deploymentUnknown.reason` values

| Reason | Meaning |
|---|---|
| `no_manager` | The ownership view found no GitOps manager or claim for the workload within what Radar collects and the caller may read. |
| `manager_ambiguous` | Multiple managers record the workload (`shared`), a recorder and a claim disagree (`disagree`), collection gaps prevented a complete check (`unknown`), or only a weak/unresolved claim exists. |
| `manager_unreadable` | A single manager lead was identified, but the caller lacks exact `get` access to the manager (or its namespace) or it is absent from the informer cache. |
| `manager_unsupported` | The manager kind does not expose cache-only deployment source metadata (including native Helm releases, whose release Secret payloads are stripped from Radar's informer cache). |

## CI setup for best coverage

To give Radar accurate, tamper-evident commit attribution:

1. **Keep BuildKit provenance enabled (recommended).** `docker buildx build` emits SLSA provenance by default (`--provenance=mode=min` or `mode=max`) and pushes an OCI image index containing the platform manifest and its attestation manifest. Ensure your build runs inside a Git checkout (with `BUILDX_GIT_LABELS=1` or default BuildKit VCS context) and push the index rather than stripping attestations.
2. **Set OCI labels on the final stage.** Use `docker/metadata-action` (or explicit `--label` flags) to set `org.opencontainers.image.source`, `org.opencontainers.image.revision`, and `org.opencontainers.image.created` so single-manifest images and child-digest pulls still carry fresh, non-inherited metadata.
3. **Or pass `DD_GIT_*` environment variables.** Setting `DD_GIT_REPOSITORY_URL` and `DD_GIT_COMMIT_SHA` on the Pod spec (`env`) or image (`ENV`) works even when the container registry is unreachable or private without readable pull Secrets.

## Authorization and private-registry credentials

- **Endpoint gate:** Requires the same permissions as `/api/workloads/{kind}/{namespace}/{name}/pods` (namespace access, `get` on the workload kind, `list pods`) plus `get pods` in the workload's namespace.
- **Node platform:** Reading the Node's OS/architecture from the cache requires `list nodes`; otherwise Radar assumes `linux/amd64` (`platformAssumed: true`).
- **Private registries:** Uses the exact same per-mode credential, permission, and network rules as Java4Shell — see [Java4Shell registry access](authentication.md#java4shell-registry-access). In particular:
  - In **local loopback** mode with auth off, Radar may use readable workload pull Secrets and ambient credentials on the host.
  - On a **shared listener without authentication** (`auth.mode: none` on `0.0.0.0`, including the default Helm chart and Docker image), Radar's own ambient cloud/Docker credentials are disabled; only Pod pull Secrets held in Radar's cache are used, and cross-site browser reads are refused.
  - When **signed in**, pull Secrets require `get` on that exact Secret (or `create pods/exec` in the namespace), and Radar's ambient credentials require `create pods/exec`. Viewers and the hosted AI reader therefore get private-image coverage only through pull Secrets they can `get`.
  - Registry lookups are cached by `(digest, platform, credential identity)`, so a cached private result is only ever served to callers authorized for that exact credential.
- **Deployment block:** Uses the REST ownership view (`ownershipAccess`) to select the manager lead, then checks exact `get` access (`agentOwnershipAccess`) on the manager and on any referenced Flux source (cross-namespace sources the caller cannot read omit `repoURL`).

## Known limits

- **Child-digest pulls cannot see provenance:** If a kubelet records a single-platform child manifest digest rather than the multi-arch OCI image index digest, BuildKit's attestation manifest is not reachable from that digest (`provenance: "no_index"`). Radar deliberately never resolves a mutable tag to look for an index. Labels and `DD_GIT_*` env still work.
- **Manager-level deployment facts:** `deployment` reports what the Argo CD Application or Flux Kustomization/HelmRelease synced (`scope: "manager"`), not proof that this specific workload's running Pods match that revision (for instance, during a rollout or when a resource is ignored/drifted).
- **Image automation is not modelled:** Tools such as Argo CD Image Updater or Flux Image Update Automation that rewrite image tags outside or ahead of the recorded manifest revision are not modelled separately; the image row shows the commit of the image actually running, while `deployment` shows the manager's last synced revision.
- **Informer-cache-only deployment reads:** The deployment block makes no live Kubernetes API calls. Native Helm releases return `manager_unsupported` because Radar's informer cache strips Helm release Secret payloads to digests.
