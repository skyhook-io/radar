# Agent Substrate workspace

A view over [Agent Substrate](https://github.com/agent-substrate/substrate): which actors are not running as they should, why, and whether the workers and pools have room for them. Radar only reads: it never creates, suspends, resumes or deletes actors. The per-kind readings the workspace builds on (WorkerPool status, Issues, Prometheus charts) are in [integrations.md](integrations.md#agent-runtimes-agent-sandbox-agent-substrate-and-kagent).

## Terms

| Term | Meaning |
|---|---|
| Actor | A sandboxed agent process that Substrate runs on a worker, suspends to a snapshot and resumes. kagent runs one per chat session ([kagent sessions](#kagent-sessions)) |
| Atespace | Substrate's tenancy: every actor and template belongs to one. It is not a Kubernetes namespace |
| Template | An actor template: the containers, resource limits, volumes and worker selector an actor runs with. Templates are immutable |
| Snapshot | One generation of an actor's saved state. Its files are on the node first, then copied durably to object storage |
| Golden snapshot | The startup snapshot Substrate builds for a template by running a golden actor, so new actors start from a prepared state instead of a cold boot |
| Worker | Substrate's registration of one worker Pod, which hosts actors up to its actor capacity |
| WorkerPool | The Kubernetes object (`ate.dev`) whose controller runs a pool's worker Pods through a Deployment |
| Epoch | A worker process's generation number. An actor records the epoch it started running under. A worker whose registered epoch is ahead of its observed one has restarted, and actors that ran under the old process lost their sandboxes |
| atelet | Substrate's node agent. Its metrics report snapshot uploads |

## How the pieces fit

Substrate keeps actors, templates, workers and atespaces in its own API server (PostgreSQL behind gRPC), not in Kubernetes. Kubernetes holds only the WorkerPools, their worker Pods and the SandboxConfigs. The workspace joins the two and says which side each value came from.

```mermaid
flowchart LR
  subgraph kube["Kubernetes: Radar's cache, read as the caller"]
    WP[WorkerPool] --> DEP[Deployment] --> POD[worker Pod] --> NODE[Node]
  end
  subgraph api["Substrate's API: gRPC through a port-forward or an endpoint"]
    ATS[atespace] --> ACT[actor]
    ATS --> TPL[template]
    WRK[worker]
  end
  PROM[(Prometheus)]
  ACT -- runs with --> TPL
  ACT -- assigned to --> WRK
  WRK -- registers --> POD
  TPL -- selector matches labels --> WP
  PROM -. pool capacity .-> WP
  PROM -. snapshot uploads .-> NODE
```

The two sides meet in two places: each worker registers one Pod, and a template's worker selector matches pool labels. Without Substrate's API, Radar shows only the Kubernetes side and Prometheus.

## Code boundaries

- `pkg/substrate` is the read model and every derivation: actor rows, resume source, pool joins and capacity, template rows, eligible pools, log filtering and the needs-attention rules. It is pure (no gRPC, no `internal/` imports), so Radar Hub can reuse it. Its types are also the wire shapes of `/api/substrate/*`. What an omitted field means depends on the field: an omitted object or measurement is unknown, never zero; an omitted list or map on something Substrate returned is empty (no snapshots; a selector that matches every pool); an omitted boolean is false; and a list a response builds from reads is `[]` when read and empty, absent when not read.
- `internal/substrate` is the client: the connection settings store, the dial (port-forward or endpoint, TLS, tokens), one shared fleet snapshot and point reads, conversion from Substrate's API types, and error codes. It imports Substrate's published v1 API from `go.ate.dev/substrate/api/ateapi/v1`.
- `internal/server/substrate_workspace_handlers.go` serves the routes and decides who may read what ([API](#api)).
- `web/src/api/substrateWorkspace.ts` holds fetching and wire types; `web/src/components/substrate/` the screens. `host.tsx` composes the WorkerPool kind into Radar's generic views; `workspaceRoute.ts` the route metadata.

The procedure for updating Substrate's API dependency is under [Updating the Substrate API](#updating-the-substrate-api).

## Where it lives

When the `ate.dev` CRDs are discovered, the Resources sidebar's **Integrations** block lists Substrate in the **Agents** row, with the agent runtimes present beneath ("Agent Substrate", joined by "Agent Sandbox" and/or "kagent" when [Agent Sandbox](integrations.md#agent-sandbox-workspace) or [kagent](kagent.md) are installed too). The row's badge adds up each runtime's attention items; Substrate's are its non-informational fleet findings, and one finding can group many actors. With multiple runtimes, the opened row groups the available destinations under **Substrate**, **Sandbox** and **kagent**. Each runtime has its own Overview and screens, and moving between them keeps the row open. Each destination's badge counts the objects its own **Needs attention** filter includes. The Actors filter covers reported crashes, unavailable or restarted workers, and stuck transitions. The Templates filter covers failed golden starts, selectors that match no pool, and templates with actors in the Actors filter. Opened, it lists these destinations; SandboxConfig and CSIDriverConfig stay under **Other kinds**.

| Destination | Route | Answers |
|---|---|---|
| Overview | `/substrate` | **Needs attention** leads with the strongest findings and folds remedies and commands under Details. **At a glance** covers actors, worker capacity, template startup, snapshot uploads and Prometheus delivery metrics. Coverage, connection and atespace inventory share a disclosure |
| Actors | `/substrate/actors` | Reported phase distribution and a separate **Needs attention** filter. Filter by atespace, template, pool, worker or name. Counts cover the filtered read before paging |
| Templates | `/substrate/templates` | Startup snapshots, actors needing attention, label-matched pools and per-actor resources. Blocked and failed starts sort first |
| Workers | `/substrate/workers` | Substrate workers and Kubernetes Pod readiness. Expand assigned actors or open the Pod. The Pod shows a Substrate context card with links back to the pool and the assignments |
| Pools | `/resources/workerpools?apiGroup=ate.dev` | Compare workers accepting actors, slots on active workers, Kubernetes readiness and the strongest finding. Pools named only by Substrate link to their worker inventory |

Badges leave out `info` rows (a drain still within its deadline). A badge whose rules could not be evaluated, because their inputs were not read, reads as a lower bound (≥N), and its zero as unknown.

**Pages.**

| Page | Route | Holds |
|---|---|---|
| Actor | `/substrate/actors/<atespace>/<name>` | Overview shows the leading problem, current-template recovery and the recommended move, placement, recent logs and outbound policy. Recovery steps show the target and consequences before commands. Snapshots leads with the recorded resume source. Logs distinguishes an unread source from zero matches and offers an external query when worker logs are gone. Egress and Spec show the policy and the recorded configuration |
| Template | `/substrate/templates/<atespace>/<name>` | Overview shows startup, placement and actor findings. Configuration is folded there and available in Spec. Environment values are redacted when secret-shaped |
| WorkerPool | `/substrate/workerpools/<namespace>/<name>` | Overview separates desired replicas, controller report, observed Pods and Substrate registrations. It keeps the placement grid for registered workers, template matches, metrics availability and folded sandbox class conditions. Workers links an empty registry back to the cause. Spec & status groups desired, reported and condition evidence |

## Navigation

- **Two drawers.** Kubernetes objects (WorkerPools, worker Pods, Nodes) open in the app's resource drawer (`?drawer=`). Actors are not Kubernetes objects: they open in Substrate's own drawer (`?actor=<atespace>/<name>`), which shows the actor page's Overview with **Open actor**, **Snapshots** and **Logs**. One drawer is open at a time.
- **Links.** A Needs attention row links to the recorded object or to a filtered inventory. **View all crashed actors** includes failed golden builders, whose recovery is tracked on their templates. **View all suspended actors** opens the broader phase for an overdue-upload finding.
- **Context.** Page URLs carry `ctx=<kube context>`, kept across a context switch, so an actor of the same name in another cluster never opens.
- **Namespace filter.** It does not apply: actors live in atespaces, which are Substrate's tenancy, not namespaces. The header's picker is disabled with a tooltip on every Substrate screen and on the Pools list. The Actors screen has an Atespace filter instead.

## Three sources

The Overview's coverage and connection disclosure and the lists name their sources: Substrate's API (connected or why not, who Radar reads as, the endpoint, how old the read is), Prometheus (connected or not), and Kubernetes (always).

| Source | What it holds | Read as | Where |
|---|---|---|---|
| Kubernetes | WorkerPools (desired and ready workers, sandbox classes, Radar's WorkerPool verdict), worker Pod readiness, Node readiness | WorkerPools as the caller, through the workspace coverage machinery; Nodes only when the caller may list them; Pod readiness from Radar's cache, shown only beside the API's workers | Everywhere Radar runs |
| Substrate's API | Actors, templates, workers, atespaces, an actor's egress policy | Saved local identity, or ate-client minted with each signed-in caller's own access ([Connecting](#connecting-to-substrates-api)) | Private local Radar, or signed-in callers whose own Kubernetes access can mint `ate-client` |
| Prometheus | Charts and hourly facts on the WorkerPool and Node pages | Radar's Prometheus connection | Wherever Prometheus is connected ([integrations.md](integrations.md#agent-runtimes-agent-sandbox-agent-substrate-and-kagent)) |

Without the API, the workspace still shows pools from Kubernetes ("3 ready of 5, worker Pods, from Kubernetes"), says actors, templates and workers are kept in Substrate's API, and offers to connect when this Radar can.

### Where each value comes from

| Value | Source | When it can't be read |
|---|---|---|
| Actor state, template, assignment (worker, pool, Pod, node, epoch), crash message and time, snapshots | `ListActors` in the shared read; `GetActor`, fresh, on an actor's page and drawer | "Not connected" with the reason. A partial read (atespaces denied, read only through the settings' scope, or the cap reached) says so, and counts over it are lower bounds |
| How long a state has held | The actor's or worker's last update time, as a lower bound ("at least 12m"): Substrate records no transition time, but every state change updates the object | Absent when Substrate reports no update time; on a worker row, `heldForSeconds` is then absent |
| Golden snapshot | The template's golden status: ready (with its tag), failed (terminal, with Substrate's message), building, or disabled. A building snapshot that no pool can run reads `blocked: noMatchingPool`: Substrate retries it without end and never fails it | The template list was not read |
| Worker state, capacity, allocated, epochs, sandbox classes | `ListWorkers` | Missing allocation reads as zero reservations when capacity is reported. Missing capacity reads as unknown. If the API is unavailable, the screen shows “Not connected” or the coverage reason |
| A free actor slot on a worker (`hasFreeSlot`) | Actors allocated below the worker's actor capacity, the dimension Substrate's own capacity metrics count. Substrate treats an unreported dimension as zero, so no capacity is no slot. A free slot does not mean a given actor fits: placement also books its CPU and memory, runtime overhead included | — |
| Worker Pod Ready | Radar's Pod cache, in namespaces where the caller may list Pods | Absent when the Pod is not cached, or the caller may not list Pods in its namespace |
| WorkerPool desired, reported readiness, observed readiness and finding | `kubernetes.desired` is `spec.replicas`, `kubernetes.reportedReady` is `status.readyReplicas`, and `kubernetes.pods.ready` counts observed, non-terminating Ready Pods. Without a complete worker registry, capacity can use observed Pod readiness or the controller's report | `reportedReady` is absent when the controller has supplied no count, including when Pod counts are available. Pod counts require `list pods` and collected Pods. Pool inventory requires `list workerpools.ate.dev` |
| Node Ready (for the upload rule) | Radar's synced Node cache, when the caller may list Nodes | The node's state is unknown, and the row does not escalate on it |
| Atespaces | `ListAtespaces`, else the settings' scoped atespaces. Each row says how much of its actors and templates was read (`actorsRead`, `templatesRead`: `full`, `partial`, `denied` or `unread`), with counts only when full or partial | The list is absent when atespaces were neither listed nor scoped; atespaces outside the scope stay unknown |
| Egress | `GetActorEgressPolicy`: the rules' destinations, not the whole policy | With no policy, or one with no rules, it says Substrate denies all outbound traffic, as its egress gateway does; the error when the read failed |

#### What a resume restores

`resumesWith` and `resumeCondition` on an actor:

- **Source.** The newest snapshot with local files or a completed durable copy. With none, the actor reads `cold`: it boots fresh.
- **Template.** A snapshot stamped with a template UID the actor no longer runs restores only its volumes, whatever its fidelity. When the snapshot is stamped and the actor's template was not read, the answer is `unknown`. An unstamped snapshot is read by its fidelity alone.
- **Fidelity.** `rootfs` restores the filesystem, `volumes` the volumes, and `memory` is read as below. A snapshot that names no known fidelity reads `unknown`.
- **Memory.** Substrate restores memory only on a worker whose runtime can restore the snapshot: the same class, the same non-empty schema, every snapshot attribute present on the worker with an equal value, and CPU features a subset of the worker's. Otherwise it places the actor on another runtime of the class and restores the filesystem. So:
  - a resuming actor whose snapshot and assignment both record a runtime reads `memory` or `filesystem` with `runtimeMismatch`, decided by the worker it was placed on;
  - an unpinned actor reads `filesystem` with `runtimeMismatch` when the complete worker list has active workers of its class matching both the template's and the actor's selector, and none of their runtimes is compatible;
  - any other memory snapshot, including one that records no runtime, reads `memory` with `compatibleRuntime`.

#### Pools that match a template's selector

`matchingPools` applies Substrate's equality-only worker selector to every pool Radar knows: the WorkerPool's labels, else the labels Substrate copies onto that pool's workers. An empty selector matches every pool.

- `[]` (none) only with `matchingPoolsComplete`, when every WorkerPool was read.
- `null` when Radar cannot say: no pool list was read, or nothing on a partial list matches.
- Otherwise the pools found, which on a partial list may not be all of them.

#### Pool capacity

`capacity` on a pool row:

- `short`: fewer workers take actors than the pool wants.
- `full`: a complete worker read finds active workers, none with a free slot. A complete read with no active worker gives no verdict unless the pool is short.
- `noRoom`: active workers have free slots, but none can fit a fresh actor of any template that matches their live worker labels. Radar compares the CPU and memory a worker has left with the template's limits plus the worker's default runtime memory overhead, including the fixed overhead on a zero-limit template. `lacking` names the dimensions that bind. It needs every worker and every template read, and a template that matches a worker with a free slot.
- `free`: some active worker has a free slot, which even a partial worker read can show. A free slot can fit one template while another needs more, and resume placement can also depend on snapshot locality and runtime.

#### Actor logs

- **Where.** The assigned worker Pod's log (`origin: worker`), filtered to the actor's container output, lifecycle events and worker records. An actor without a worker is searched for in up to 6 Pods on its last node (`origin: lastNode`). Each line, and `memoryKill` evidence, names its source Pod and namespace.
- **Limits.** Each Pod search requests up to 20,000 lines and 8 MiB, then makes up to two shorter requests if the byte cap cut off the newest lines: at most 24 MiB across three requests per Pod. A kubelet logs-unavailable notice or a failed retry makes that Pod unreadable. If the final request still hits the byte cap, the Pod has `searched[].truncated: true`: its matches cover only the part read, and Radar does not use it to attribute a memory-limit kill. `searched[].matched` counts every selected line in the scan, before the newest requested matches are kept.
- **Refresh.** The Overview preview and the Logs tab poll assigned-worker logs, and read last-node logs on open, on a phase or worker change, or on refresh.
- **Outcomes.** `podsDenied` and `logsDenied` report Kubernetes access limits; `podsNotCollected` means the Pod cache lacks the collection. A last-node search that could read no stream it attempted returns 502 `logsUnavailable`. `noMatch` means at least one log was read and none matched; `partial`, that other logs could not be searched; `windowFull`, that a scan reached its line or byte limit.
- **Memory-limit kills.** The newest logged memory-limit kill attempt is returned as `memoryKill`. It is `current` only when Substrate recorded a memory-limit crash, the log line is within 10 minutes before that crash, no execution start or restore came between them, and no later failed kill was logged for the actor. Only a current kill supplies the revert and template-update steps; other attempts remain log evidence.

#### Worker and pool rows

- **Worker rows** (`/workers`, the pool page) carry `workerState` when the worker is draining, unavailable, or active with a registration Substrate has not reconciled (`reconciling`), with how many actors are still assigned and, when actor coverage is complete, how many lost their sandboxes. An assignment counts as a lost sandbox only if the actor ran under a recorded worker epoch. Partial or unread actor lists leave both counts unknown; the restart and drain findings qualify the actors they did see.
- **What a worker means for an actor** is `workerImpact`: on actor rows in lists, at `row.workerImpact` in actor detail, and on assigned actor entries in worker and pool responses. It may include the Pod's `podState` for `unavailable`, or a `deadline` for `draining`. `command` is omitted when the step has no command.
- **Pool readiness** counts the worker Pods Radar's cache holds in namespaces where the caller may list Pods (`kubernetes.pods`: created, ready, terminating, and `oldestNotReadySince` when known). The oldest current unready, non-terminating worker uses its Ready condition's last transition, else the Pod's creation time. `status.readyReplicas` is cited only where it disagrees.

### Coverage, budgets and freshness

- **Coverage.** Each API kind carries `full` (every page of every scope read), `partial`, `denied` or `failed`, with a `code` unless full (`denied`, `scoped`, `capExceeded`, `unreachable`, `unauthenticated`, `failed`). Read atespace by atespace, coverage also names `readAtespaces` and `deniedAtespaces`.
- **Budgets.** A snapshot reads at most 50,000 actors and 10,000 of each other kind, across every atespace, in pages of 1,000. Past that, the kind is partial with `capExceeded` and keeps what was read: never a silent truncation. When Radar reads atespace by atespace, it also names the atespaces the budget left unread in `unreadAtespaces`. Separate single-atespace reads share a 50,000-actor budget across cached and in-flight reads, claiming space as they keep actors, and one atespace can use all of it when it is free. A read that finds no budget left when it tries to keep its first actor reports that atespace unread, partial with `capExceeded`; that result is not cached and evicts no earlier read.
- **Consistency.** A read's pages are not one point in time: an actor created or deleted during it may be missed, and Radar keeps the newest entry it saw for each actor.
- **Freshness.** One read of every kind serves all requests for 5 seconds after it completes. After that, a request starts a new read and, while it runs, is answered from the last good read for up to 2 minutes after that read completed, with `refreshing: true` and, when the newest read failed, `lastError` (`code`, `message`, `at`). Past 2 minutes a failed read is the answer. A read with no usable kind and at least one failed kind fails the tier with `failed`. `readStartedAt` and `readAt` bound the read the counts come from. With nothing usable, fleet routes wait for the read. On managed Radar, status and connection checks can wait for the caller's token proof, then return `connecting` while the first fleet read runs.
- **One actor.** Actor detail and logs read the actor fresh. Detail enriches it from an existing snapshot when there is one, and otherwise reads its template and assigned worker by point lookup; it also re-reads the assigned worker when the snapshot is older than five seconds. Coverage carries the fleet snapshot where available and marks a successful point read `partial` for that kind; a denied point read reports `denied`, other failures `failed` with their code. A worker a point read confirms gone is excluded from pool matching on that actor's page, and a template Substrate confirms absent can raise the missing-template finding.
- **Lifecycle.** Each admitted cluster connection owns its Substrate client, snapshots and caller proofs. Retirement cancels API work, closes the gRPC client and stops its automatic port-forward. Retirement or a settings change discards the previous reads and cancels any still running, and the next read dials with the new settings.

## Connecting to Substrate's API

Substrate authorizes by its own roles. Radar reads it only as an identity the requesting person could use themselves.

| Radar | Reads Substrate as | Otherwise |
|---|---|---|
| Private local: CLI or Desktop, authentication off, loopback listener | The identity saved in **Settings → Agent Substrate** for this kube context | `notConfigured` until one is saved |
| Signed-in Radar: OSS with proxy or OIDC sign-in, and Radar Hub | `ate-system/ate-client`, for each person whose own Kubernetes access can create its token, whatever their Hub role | `mintDenied`, or `userTokenRequired` ([Signed-in reads](#signed-in-reads)) |
| Shared without sign-in: Docker, in-cluster, or a local non-loopback listener | No one. Refused before any saved file, mint, dial or cache is touched. Port-forwarding to a shared Pod does not make it private local Radar | `sharedRadar` |
| Any installation other than private local with `substrate.api.enabled=false` (`RADAR_SUBSTRATE_API_ENABLED=false`) | No one, checked before sign-in. Private local settings do not depend on it | `apiDisabled` |

These codes appear in the 200 response as `apiTier.code` on `GET /status` and `GET /workspace`, and as `access.code` on `GET /connection`. On API-tier routes, `sharedRadar`, `apiDisabled`, `mintDenied` and `userTokenRequired` return 403, and `notConfigured` returns 409 ([API](#api)). Who qualifies, the built-in roles that already do and how to grant access are in [authentication.md](authentication.md#agent-substrate-api).

### Signed-in reads

Signed-in reads use `sharedAsCaller`: the principal `system:serviceaccount:ate-system:ate-client`, reached through each person's own access (impersonated, or with their own Kubernetes token in Radar Hub's user-token mode) and never through a ServiceAccount fallback.

- **Per-person proof.** Before any read, including a warm-cache read, each person proves their access with a TokenRequest (audience `api.ate-system.svc`, one-hour lifetime). A proof lasts at most 50 minutes, and one person's proof never authorizes another. A request with no user or no usable user client gets `mintDenied`. In user-token mode a non-system user must send a Kubernetes token on every request, even with a recent proof; Radar reports `userTokenRequired` before consulting the cache.
- **Refusals.** A TokenRequest refused with Kubernetes 401 or 403 gets `mintDenied` even while another person's snapshot is warm. Radar reuses that refusal for the same identity for one minute.
- **Constrained impersonation.** The TokenRequest also needs `operate` in `ate-system` ([authentication.md](authentication.md#constrained-impersonation)); without it Radar answers `mintDenied` with the ceiling's message, naming that grant. WorkerPools, read from Kubernetes as the person, need nothing extra.
- **One shared token.** Reads share one connection and one token, and warm callers keep reading while another caller mints. After Substrate rejects the token, the next signed-in request can mint a replacement, at most once per 30 seconds per cluster connection; per-person refusals do not use up that window. Installing a replacement clears a cached `unauthenticated` failure so Radar can read again immediately. Background refreshes never mint.
- **Audit volume.** Kubernetes audit logs show roughly one TokenRequest per active authorized person per hour, and at most one per minute for each identity that keeps being refused.
- **Exposure.** The token is never logged or returned. It and the proofs are retired with the cluster connection. `ate-client` is usually a global owner in Substrate; Radar calls only its read RPCs, pinned by `TestRadarCallsOnlyReadRPCs`.

### Managed installation

The operator configures OSS and Hub agents through Helm values, or environment variables, then rolls out Radar. Settings shows effective values and the requesting person's own access outcome; it never writes installation settings. No operator token Secret is supported and the chart adds no permission for Radar's ServiceAccount to mint tokens. See the [chart's Substrate settings and caller Role](../deploy/helm/radar/README.md#agent-substrate-api).

| Helm value | Environment | Default |
|---|---|---|
| `substrate.api.enabled` | `RADAR_SUBSTRATE_API_ENABLED` (boolean) | `true` |
| `substrate.api.endpoint` | `RADAR_SUBSTRATE_ENDPOINT` | `api.ate-system.svc:443`, direct dial |
| `substrate.api.serverName` | `RADAR_SUBSTRATE_SERVER_NAME` | `api.ate-system.svc` |
| `substrate.api.caConfigMap` (`name`, `key`, default `ca.crt`) | `RADAR_SUBSTRATE_CA_FILE`, a PEM path mounted read-only | Live ClusterTrustBundle |
| `substrate.api.atespaces` | `RADAR_SUBSTRATE_ATESPACES`, comma list | `[]`; fallback only if listing is denied, at most 64 unique DNS-1123 labels |

When the managed API is enabled, invalid environment values are logged and set its state to failed with `invalidSettings`. An absent CA ConfigMap or key lets the Pod start and the missing CA file is reported as `invalidSettings`. When it is disabled, Radar skips validating the unused settings. Managed GET responses name the trust source (`clusterTrustBundle` or `caFile`), never its path, and include atespaces only after this caller is connected.

### Private local connection

**Identity.** **Settings → Agent Substrate** asks who Radar reads Substrate as. The section appears only for a cluster that serves Substrate's API (`ate.dev`), or one that still has a saved connection, so it can be disconnected:

- **Shared** (`shared`): Radar mints tokens for `ate-system/ate-client`, as `kubectl ate` does without `--token-file` (audience `api.ate-system.svc`, one hour, re-minted 10 minutes before expiry). Everyone who can create a token for that ServiceAccount is the same principal, `system:serviceaccount:ate-system:ate-client`. Minting needs `create serviceaccounts/token` in `ate-system`.
- **Token file** (`tokenFile`): Radar sends the bearer token in a local file, read on every call, so a rotated token is picked up without reconnecting. Substrate does not say who a token authenticates as, so the source line names only "a token file".
- **Atespaces** (optional): for a token that may read some atespaces but not list them. Radar reads the named atespaces (up to 64) one by one; the rest stay unknown. When Substrate lists atespaces, the list is ignored.

When Substrate denies a list across atespaces, Radar lists the atespaces it may see and reads each one, eight at a time. Atespaces it is refused are named in the coverage, and the kind is partial with code `denied`.

**Local endpoint.** By default a private local Radar port-forwards to Service `ate-system/api` port 443 (resolving a named target port as kubectl does), and checks the server's certificate against the cluster's live ClusterTrustBundles for Substrate's signer (`servicedns.podcert.ate.dev/identity`, label `podcert.ate.dev/canarying=live`) and the name `api.ate-system.svc`. Under **Advanced**:

- **Endpoint** (`host:port`) dials directly instead of port-forwarding.
- **CA file** (PEM) verifies the endpoint instead of the trust bundles.
- **Server name** overrides the TLS name checked.

CA file and server name apply only with an endpoint. Connections use TLS 1.3, and the token is sent only after the handshake verifies the server. Error text never carries the token.

**Where settings live.** `~/.radar/substrate.json`, next to `clusters.json`, keyed by the kube context's binding; [configuration.md](configuration.md#agent-substrate-connection) says why it is a separate file. It holds paths, never a token. A context with no entry is `notConfigured`.

- **Target.** Each entry records the Kubernetes target fingerprint and `config.TargetIdentity`. A changed target pauses the connection (`targetChanged`) until the person reviews the current target and saves with `action: "reconfirm"`, or disconnects.
- **Revisions.** Saves carry a content revision; a concurrent CLI or Desktop save, or a hand edit, gets 409 `conflict`.
- **Destination consent.** Changing endpoint, CA file or server name while keeping the same identity and token path requires `confirmDestination: true` (otherwise 409 `confirmDestination`) before any probe sends a credential.

### Connection states

| API tier `state` | Meaning |
|---|---|
| `connected` | A snapshot or the actor detail was read. `refreshing` and `lastError` mark an older read served while a refresh runs, or after one failed |
| `connecting` | The first read for the saved or managed connection is still running |
| `notConfigured` | This context has no saved connection (code `notConfigured`) |
| `disabled` | `sharedRadar` (no sign-in) or `apiDisabled` (turned off by the operator) |
| `failed` | One of the codes below |

`connected` and `connecting` carry no code. A `failed` tier carries:

| Code | Meaning |
|---|---|
| `targetChanged` | The kube context now points at a different cluster; review it and reconfirm, or disconnect |
| `contextChanged` | The context or settings changed during the read; safe to retry |
| `notInstalled` | There is no Service `ate-system/api` to port-forward to, or no ServiceAccount `ate-system/ate-client` to mint for |
| `tls` | The server's certificate did not verify |
| `unreachable` | Radar could not reach the API |
| `unauthenticated` | Substrate rejected the credential |
| `settingsFile` | `~/.radar/substrate.json` could not be read |
| `mintDenied`, `userTokenRequired` | See [Signed-in reads](#signed-in-reads) |
| `invalidSettings` | The installation's or the saved settings are invalid, or the saved token file is unreadable or empty |
| `failed` | Any other failure |

## Needs attention

`pkg/substrate.NeedsAttention` applies every rule to one read. A rule runs only when the lists it needs were read, at least in part; a rule whose inputs were not read is skipped, never read as "none". The workspace also returns `checks`, each rule with whether it ran and why not (`collecting` when it waits only on Radar's first collection from a connected Prometheus, which a later read has; the Overview says those are still running, not that they could not run), and `notAssessed`, the health surfaces no rule reads (API operation errors, resumes that fail before placement, request routing and egress, worker log collection), so an empty list says what was checked.

Severities follow the house's four steps: `critical` (something is already lost or down), `alert` (at risk, nothing lost yet), `warning`, and `info`, an expected state still within its budget, shown so the operator knows it is in progress. Rows are ordered by severity, then by rule in the table's order (what already broke actors first, what may lose state last), then newest `since` first. A row's `since` is the newest change among what it covers, a lower bound on how long the condition has held; the thresholds below are measured the same way.

| Rule | Raised when | Severity | Needs |
|---|---|---|---|
| `crashedActors` | An actor crashed | Critical | Actors |
| `noMatchingPool` | A template's worker selector matches no known pool | Alert | Templates, and every WorkerPool |
| `missingTemplate` | Actors name a template Substrate does not have | Warning | Actors, and every template |
| `workerUnavailable` | A worker has been unavailable for more than 5 minutes | Alert | Workers (Pods for the cause) |
| `workerDraining` | A draining worker still holds actors, or its assignments were not all read | Info until the deadline, then warning | Workers (actors for the affected count) |
| `workerRestarting` | A worker's registered epoch is ahead of its observed one | Critical when actors lost their sandboxes, otherwise warning | Workers (actors for the loss) |
| `poolShort` | Fewer workers take actors than the pool wants | Warning; critical in the cases below | WorkerPools, workers or Prometheus |
| `poolFull` | No active worker in the pool has a free actor slot | Warning | Every worker, or Prometheus |
| `poolNoRoom` | Active workers have free slots, but not the CPU or memory for any template that can run on them | Warning | Every worker and every template |
| `stuckTransition` | Actors have been resuming, suspending, reverting or deleting for more than 5 minutes | Warning | Actors |
| `goldenSnapshotFailed` | A template's golden snapshot failed | Warning | Templates |
| `nodeUploadsOverdue` | A node's atelet counts snapshot uploads past their deadline | Alert; critical when the node is NotReady or gone | Prometheus, and a node running workers |
| `uploadOverdue` | A suspended actor's newest snapshot is still pending upload more than 10 minutes after its last update | Alert however long it waits; critical when the node holding the files is NotReady or gone | Actors (Nodes for the escalation) |

"Every" in Needs means a complete read: a namespace pin, or a caller limited to some namespaces, reads only their WorkerPools, which cannot show that none matches; a denied template list cannot show that a template is missing.

**Rule notes.**

- **`crashedActors`.** One row covering every crashed actor, grouped by template and by crash message, naming the latest. A group whose crashes are all memory-limit kills (the worker's "killed for exceeding its memory limit") carries `cause: memoryLimit`. Its revert is `command` and its template update `thenCommand` ([Recovery steps](#recovery-steps)).
- **`noMatchingPool`.** Alert whether or not an actor is waiting, since none of the template's actors can be placed. The row also says when its golden snapshot cannot be built for the same reason.
- **`missingTemplate`.** One row per template. Substrate refuses to resume these actors (`FailedPrecondition`) without changing their state, so no other rule sees them.
- **`workerUnavailable`.** Substrate's controller marks a worker unavailable when its Pod stops being Ready with an IP, and available once it is again, so the row reads the Pod from Radar's cache: not Ready or no IP means Kubernetes is the cause; Ready with an IP means the controller has not marked it available yet (read its log); an unread Pod says both. Alert with or without actors assigned, the tone of the worker's own chip. Suspended actors are left out of the affected count.
- **`workerDraining`.** Draining only stops new placements: Substrate neither suspends nor moves the actors, and crashes any still assigned when the Pod is gone. The deadline is the worker Pod's `deletionTimestamp` from Radar's Pod cache or, when Radar cannot read it, the drain's start plus the 60 minutes Substrate gives worker Pods. Suspended actors are left out of the affected count.
- **`workerRestarting`.** The worker's process restarted and Substrate has not yet reconciled the registration. Actors still assigned that ran under the earlier process lost their sandboxes; suspended actors keep their snapshots when the assignment is released. When sandboxes were lost, the row leads with them ("3 actors lost their sandboxes when … restarted"), links to them (`/actors?worker=<pod>&impact=restarted`) and gives steps for each phase.
- **`poolShort`.** Counts active workers from Substrate when every worker was read, else ready worker Pods from Kubernetes. A partial worker list (capped, or partly denied) proves a free slot it saw but never a shortfall or a full pool; placement then carries `complete: false`. Prometheus alone can also raise it: Substrate's own capacity alert condition held for 5 minutes (`workerShortfall`), or no schedulable worker of a known class (`noSchedulableWorkers`). Critical when no worker takes actors and the pool is not still converging (pending, resolving, scaling down, scaling with a worker Pod not Ready for under 5 minutes or with Pods unread, or another phase under 5 minutes old), or when Prometheus counts no schedulable worker. The same row also carries the WorkerPool's own health from `pkg/health`, even when no worker is short: an unresolved sandbox class or missing SandboxConfig is a warning when the pool is degraded, and critical when it is unhealthy (as is Provisioning stalled).
- **`poolFull`.** From a complete worker read, or from Prometheus when no Substrate API server sees a free slot. It counts slots only; CPU and memory are `poolNoRoom`'s. A pool short of workers reads `short`, not full.
- **`poolNoRoom`.** Capacity `noRoom` ([Pool capacity](#pool-capacity)): a warning like `poolFull`, since nothing new is placed and nothing is lost. The reading names what binds and, when one dimension alone blocks every template, the most a worker has unbooked against the smallest booking. The step is to add workers or recreate the templates with lower limits; where actor names suggest kagent sessions, it says to check kagent's `config.runtimeDefaults.cpu` and `.memory` before lowering limits.
- **`stuckTransition`.** One row per state, saying which worker each actor waits on.
- **`goldenSnapshotFailed`.** New actors not seeded from a tag start from a cold boot. The golden actor, named the template's UID in its atespace, belongs to this row rather than `crashedActors`, and its page points here. Substrate does not retry and templates are immutable, so the step is to recreate the template, with a higher memory limit when the golden actor was killed for exceeding it (`golden.cause: memoryLimit`). The reading drops Substrate's reason code (`GoldenActorCrashed:`).
- **`nodeUploadsOverdue`.** By band (1–5m, 5–15m, over 15m), with the oldest state not yet stored. atelet's clock runs across suspend and resume, so it covers actors `uploadOverdue` cannot.
- **`uploadOverdue`.** Broken down by the node holding the files. The 10 minutes is Radar's threshold on the actor's last change, not Substrate's upload deadline.

**Prometheus inputs.** Prometheus verdicts are read for the pools the caller read as WorkerPools and, when the caller may read Nodes, for the nodes running workers. `service` on the workspace says whether they were read and why not; `collecting` there means the first collection has not answered yet. Unknown node verdicts leave the node-upload check incomplete.

**What a row carries.**

- A title, and Radar's reading. Its first sentence is the cause or what is at risk, with any qualifier, and is all the Overview shows; mechanics such as epochs follow it under Details. Readings never embed a clock time: deadlines and times are fields, which the UI formats.
- A next step (one action, at most 25 words), the `command` that runs it when one does, and `thenCommand`, run after it, when the step takes two. A row covering several actors writes `<name>` and `<atespace>` in its command.
- Its subject and related links, how many things it covers, and up to 20 sample actors.

On an actor's page, `ActorAttention` returns the rows that cover that actor, judged on the fresh read, with the command filled in and the crash step following that actor's own crash message.

### Recovery steps

- **Memory-limit crash.** Revert the actor with `kubectl ate revert actor`. Once it is suspended, move it with `kubectl ate update actor <name> -a <atespace> --template <new-template>` to a template with more memory and the same volumes, mounts and snapshot location, then resume it. What the move keeps follows the snapshot the revert keeps: a snapshot stamped with the old template restores only its volumes on the new one, an unstamped root-filesystem snapshot its saved files, and with none the actor boots fresh.
- **Failed golden snapshot with crashed actors.** When a template's golden actor and its actors were killed over the same memory limit, the template page leads with one plan in its crash callout: recreate the template with a higher memory limit and the same volumes, mounts and snapshot location; revert the crashed actors; update their template once suspended; then resume.
- **Worker restarted.** Suspended and resuming actors are not affected. An actor that can be reverted now gets the revert; one deleting or reverting gets wait guidance; any other waits for Substrate to reconcile the worker and mark it crashed, then reverts. On an actor's page, the revert preview applies whenever Substrate accepts a revert: running, crashed, or suspended with a local copy of the last assigned generation.
- **Worker unavailable.** The step finds the cause, as in the `workerUnavailable` note: the worker Pod's events and statuses, or Substrate's controller log.
- **Worker draining.** The step offers a synchronous suspend (`--mode sync`) from running or suspending, and says to wait for object storage to hold the snapshot before the worker Pod is gone.
- **kagent.** None of these commands is offered for actors kagent runs; see [kagent sessions](#kagent-sessions).

[Command targeting](#command-targeting) lists the flags Radar can fill in.

### kagent sessions

kagent 1.x runs each chat session as one Substrate actor named `session-<session UUID>`, and runs its lifecycle itself: before any operation it checks the actor's UID and template, and it treats an actor moved to another template as lost, after which the session can only be deleted (kagent's `observeCrash` and `RevertSession`).

- **Detection.** On a cluster that serves kagent's API (`api.kagent.dev`), Radar marks actors with that name as possible kagent sessions (`kagent: {sessionId}`), inferred from the name alone. The marking holds on every read: the shared snapshot and the direct reads of one actor (its page, its logs, an exact-name search).
- **Steps.** No step offers `kubectl ate update actor --template` or `kubectl ate revert actor` for them. The crash rows, the template groups (`kagent: true`), the actor page, a lost sandbox after a worker restart and a logged memory-limit kill all say to recover the session through kagent. Either call its `SessionService/RevertSession`, which restores a crashed actor's last snapshot and marks the interrupted turn failed (valid only once Substrate marks the actor crashed; kagent 1.0.1 has no button or CLI command for it, later versions add Recover on the chat), or delete the chat in kagent ("Stop active turns and delete"), which always works.
- **Memory-limit kills** also say the session keeps the template it started with, so it may be killed again, and that kagent sets every agent's memory in its Helm value `config.runtimeDefaults.memory`.
- **Mixed crashes.** A copyable command runs for every actor it covers, so neither the crash row nor a template group that holds any actor kagent runs offers one. The crash row's step still says to revert the other actors and adds that kagent sessions recover in kagent; such a template group is marked `kagent: true` and its step adds kagent's for those actors.
- **Sandboxes.** kagent also names the actor of a standalone sandbox `session-<UUID>`, under a template named `sandbox-<40 hex>`. A sandbox has no chat and no `RevertSession`, so Radar marks it `kagent: {sessionId, sandbox: true}` from its template's name, and its steps say to delete the sandbox through kagent's SandboxService and create a new one, never to move or revert it with kubectl ate.

#### Which Agent a session belongs to

Substrate's objects carry no label or annotation naming a kagent Agent: kagent links them only by name. For each Agent revision it creates an ActorTemplate in the Agent's namespace (the atespace), named `<Agent name>-<first 12 hex of the revision digest>`, the name lowercased, underscores made hyphens, cut to 50 characters with trailing hyphens trimmed (kagent's `revisionActorTemplateName`); its sandboxes run on `sandbox-<40 hex>` templates. An Agent's `status.desiredRevision` and `status.latestSuccessfulRevision` are full SHA-256 digests, and kagent starts new sessions on the latest successful one, so while an edit is blocked (desired ≠ latest successful), new sessions still start on the earlier revision.

Radar reads kagent's Agents (`api.kagent.dev`) **as the caller**, per request, through the workspace coverage machinery, and matches each kagent session's actor against them (`pkg/substrate.KagentIndex`). Only exact matches count. An actor's `kagent` (on `/actors` rows, the actor page's `row`, and a worker's assigned actors) is `{sessionId, kind, …}`:

| `kind` | Means |
|---|---|
| `agentSession` | Its template is exactly the template of one Agent's current revision: `agent` names the Agent, `revision` the full digest, `newSessions` that it is the latest successful revision (the one new sessions start on), `desired` that it is the desired one. Or, with `earlierRevision: true`, provably the Agent's template for an earlier revision (below); `revision` is then the 12 hex its name carries |
| `sandbox` | Its template is a kagent sandbox's (`sandbox-<40 hex>`); no Agent is needed |
| `unattributed` | Neither; `reason` says why |

| `reason` | Means |
|---|---|
| `earlierRevision` | The template is named for an Agent the caller can read, for neither current revision, and Radar can't prove it is that Agent's (below). `candidates` names the Agent as a hint; it is never counted as the Agent's |
| `agentNotReadable` | The caller can't list Agents in the template's namespace, or Radar has not read them there |
| `noAgent` | No Agent read in that namespace has a name that produces the template |
| `ambiguous` | Current revisions of more than one Agent produce the same name (two names sharing their first 50 characters and a 12-hex revision prefix); `candidates` names them, and neither counts the actors |
| `templateUnknown` | kagent's naming could not have made the template, or it is in another atespace than the actor |

**Earlier revisions.** A session keeps the revision it started on, so a configuration change can leave sessions on a revision the Agent no longer names. Radar credits a template named for exactly one readable Agent when either the template's `createTime` or any session actor's `createTime` on that template is at least 2 seconds after the Agent's `metadata.creationTimestamp`. The margin covers the Kubernetes timestamp's one-second precision and clock skew. The result is `agentSession` with `earlierRevision`. A deleted Agent can leave templates of the same shape because kagent digests the Agent UID into each revision. A checkpoint fork can create a new actor on one of those templates after the Agent is recreated under the same name. If the actor meets the timing rule, Radar counts the fork toward the replacement Agent. See [kagent attribution](kagent.md#screens-and-navigation).

If several readable Agents meet the timing rule, attribution is `ambiguous`. A name match stays an `earlierRevision` hint if no timestamps meet the rule or if the template prefix is 49 characters or longer. A deleted Agent whose name began with this one's (its name plus `-old`) was cut to the same prefix at 50 characters, or at 49 once the cut trimmed the hyphen. A deleted Agent whose name continued this one's with two or more hyphens up to the 50th character can still share its prefix.

A template judged on its own counts as an Agent's earlier revision only when a kagent session's actor runs on it: anyone can create a template named `<agent>-<12 hex>` after the Agent, and only kagent runs sessions on its own; a current revision's template, matched by the full digest, needs none. A template row (`/templates`, a template's page, the actor page's `template`) carries `kagent` only when it is an Agent revision's (`agentSession`, naming the Agent) or a sandbox's. For such an Agent's template the failed golden snapshot row never says to recreate the template: kagent owns it, creates one per revision, and itself deletes a failed one and creates it again on a backoff, saying so in the Agent's `Ready` condition (`ActorTemplateRetrying`); the step is to fix the cause on the Agent, or, for a memory-limit kill, to raise `config.runtimeDefaults.memory`. Crash groups and the actor page's kagent step name the Agent when the session is attributed.

**Coverage.** Each response that attributes says how much of the Agents it read, as `kagentAgents` (the Kubernetes side's `KindCoverage`, as for pools), absent when the cluster doesn't serve kagent's API. An attributed count is a lower bound when the actors or Agents it depends on were only partly read, or when unread templates could establish more earlier-revision matches. What the caller can't read is `agentNotReadable`, never "no Agent". Radar never waits for its watch of Agents to sync: it reads what has synced and reports the rest as `syncing`, so attribution never slows a Substrate answer; the actor log route reads Agents only to name one in a kagent memory-limit step.

**Where it is kept.** Attribution depends on the Agents the caller may read, so it is joined per request. The shared Substrate read and its index supply only actor and template evidence (`Index.ByTemplate`, `Index.KagentTemplates`).

**Run modes.** Local: the kubeconfig identity's access to Agents. In-cluster with sign-in, and Radar Hub: each person's own access, through the same per-user namespace RBAC as every workspace kind; two people on one Radar can see different attributions of the same actor. A shared Radar without sign-in never gets here: every Substrate API route, the sessions summary included, answers 403 `sharedRadar`.

**What Radar can't see.** The conversation: kagent keeps chats in its own database, and a suspended actor can follow a failed model call, so an actor's state is not a session's outcome.

### Command targeting

The actor page uses the step for the phase Substrate reports. After a worker restart, recovery through kagent waits until Substrate records the crash. Copyable `kubectl ate` commands require an absolute kubeconfig path and the context name inside that file. A local direct endpoint can be included when usable from the workstation with the cluster's default trust and server name. For a saved token file identity, commands include `--token-file` with the saved path. For the shared identity, use Kubernetes credentials that can mint `ate-client`. Actor changes require the corresponding Substrate permissions. Managed Radar, Cluster API kubeconfigs, cluster-only DNS, and custom TLS settings get instructions for reaching the relevant Substrate instance.

## API

Routes are registered in `internal/server/server.go` and advertised by the `substrateWorkspace` capability, so Radar Hub asks only a Radar that serves them. The `substrateLocalConnection` capability identifies private local installations where Settings can check for saved connections even without WorkerPool discovery. All are read-only except `PUT /connection`. "API tier" means the route needs Substrate's API: a request the gate refuses answers 403 `sharedRadar`, `apiDisabled`, `mintDenied` or `userTokenRequired`; a tier that is not connected answers 409 (`notConfigured`, `targetChanged`, `settingsFile`, `contextChanged`) or 503 with the code. A bad `PUT /connection` body is 400 `invalidSettings`. Assigned-worker log stream errors and last-node searches where all attempted streams were unreadable return 502 `logsUnavailable`.

| Route (under `/api/substrate`) | Returns | Gate |
|---|---|---|
| `GET /status` | WorkerPool discovery, whether the synced cache holds Service `ate-system/api` when it watches that namespace and the caller may read the Service, the API tier, `coverage.pools`, and `canConfigure` for private local editing. It may wait for managed caller proof. It reports `connecting` during the first fleet read | Connected to a cluster. Refuses API access without sign-in, caller proof, or when the operator disables it |
| `GET /connection` | Discriminated `view: local` (saved settings or null, saved, targetChanged, current target, revision) or `view: managed` (enabled, readsAs, endpoint, serverName, trust source, Helm keys). In the managed view, `endpoint` and `serverName` are blank when the operator disables the API or installation settings fail validation. `atespaces` appears only when connected. Both views carry `sharedPrincipal` and this caller's API tier as `access` | Every mode. Managed reads may mint with the caller's own access. Private local reads require a Kubernetes connection and return 500 `settingsFile` if the saved settings cannot be read |
| `PUT /connection` | On success, 200 with the same local view as GET. The body is `{target, revision, settings, confirmDestination?, action?: "save" \| "reconfirm"}`. Identity `none` removes the entry. 409 `targetChanged`, `contextChanged`, `conflict` or `confirmDestination`. 400 invalid settings, 413 over 16 KiB, 500 `settingsFile`, or 502 when the isolated probe fails and the prior settings and connection stay active | Private local only: an in-cluster Radar or Radar Hub answers 403 `operator_managed` (its settings are Helm's), a local Radar on a shared listener 403 `sharedRadar`. Prepare → isolated probe → target/revision recheck under lock → atomic commit → activate |
| `GET /workspace` | Fleet summary (including actor and template attention counts), Needs attention, `checks`, `notAssessed`, actor states, pool rows (with Prometheus verdicts), `service`, atespaces, per-kind coverage | WorkerPools as the caller everywhere; the API parts only where the API is read |
| `GET /actors` | Actor rows (a crash whose message Substrate's worker writes for a memory-limit kill carries `cause: memoryLimit`, which the list shows as a short label, the message on hover), `total` (after all filters, before paging), per-state `counts` and `attentionCount` (before `state`, `attention` and paging), `coverage`, `workerCoverage` for the worker-derived readings, and `sources` | API tier |
| `GET /actors/{atespace}/{name}` | The actor read fresh, its template (with `matchingPools`), worker, related links, findings evaluated for that actor, egress and the coverage of the supporting reads | API tier; 404 when Substrate has no such actor, 403 when it denies it |
| `GET /actors/{atespace}/{name}/logs` | The actor's lines, from its worker Pod or the node it last ran on ([Actor logs](#actor-logs)). A stamped UID excludes records from an earlier actor with the same name. Options are `source` (`all`, the default, or `containers`, `lifecycle` or `worker`), `container` (not with `lifecycle` or `worker`, whose lines no container emits), `tailLines` (default 500, at most 5,000) | API tier, plus the caller's access to the worker Pods' namespace and to their logs. Outcome codes are under [Actor logs](#actor-logs); a denied assigned-worker log read returns 403 `denied` |
| `GET /workers` | Workers with their state, how long it has held, a free slot, Pod readiness and their actors, and counts by state. Rows carry the strongest worker finding's severity when present; `pool` narrows to one pool | API tier |
| `GET /templates`, `GET /templates/{atespace}/{name}` | Template rows with container names, or one template with its spec, actor phase and attention counts, matching pools, and worker coverage. Spec container entries are full definitions. Unrecognized volume types read as `unknown`. Env values replaced in the spec carry `redacted: true`; empty env values remain empty | API tier |
| `GET /workerpools/{namespace}/{name}` | One pool's row, its strongest `attention` finding when present, its workers, the templates whose selector matches it, and `coverage.pools`. A directly read WorkerPool can enrich a row already named by registered workers. When a known pool's Pod counts are unavailable, `podRead` distinguishes denied access from missing collection | API tier, and `get workerpools` in that namespace. 404 only when a direct read finds no WorkerPool and every worker was read; 503 `incomplete` when absence cannot be proven |
| `GET /kagent/agents/{namespace}/{name}/sessions` | One kagent Agent's sessions ([Which Agent](#which-agent-a-session-belongs-to)): `sessions` (attributed actors by state, on current and earlier revisions), `onEarlierRevisions` (how many of them are on earlier revisions), `complete` (false: counts are lower bounds; it needs every actor in the atespace read and, when a session was left a hint, every template, since a template missing from a partial read has no `createTime` to prove it), `needAttention` with the first 5 crashed or stuck as `attention` rows, `revisions` (each current revision's template, `newSessions`, `desired`, `ambiguous`, `sessions`), `hintedEarlierRevisions` (sessions on templates named for it that Radar can't prove are its: a hint, not counted) and `hintShared`, `sources` (`snapshot`, or `atespace` when the shared read doesn't hold the Agent's atespace and Radar reads it directly), `coverage.actors` and `coverage.templates`. Advertised by `kagentAttribution` | API tier, and `list agents` (api.kagent.dev) in the namespace: an Agent is attributed only when no other Agent there produces the same template name. 403 when the caller may not list them, 503 `incomplete` when Radar has not read them there, 404 when the cluster doesn't serve kagent or has no such Agent |
| `GET /kagent/summary` | Bounded per-caller Agent session summaries and placement for the latest successful revision's actual template; `kagentWorkspace`. Shape, bounds and certainty in [kagent.md](kagent.md#runtime-summary-and-sessions-filter) | Same API-tier gate and caller's Agents list as the per-Agent sessions route; no log reads |

When `service.read` is false, the zeros in `poolsUnknown`, `nodesOverdue`, and `nodesUnknown` carry no Prometheus observations. `mostFailedResumes` is present only when some pool reports a positive failed-resume percentage. The `poolService` check requires at least one pool verdict from Prometheus and a known verdict for every pool queried. This coverage is also required for the Prometheus path of the `poolFull` check.

**`/actors` filters.** All combine.

- `state`: one or more reported actor states, comma-separated (an unknown state is 400).
- `attention=1`: select reported crashes, actors on unavailable or restarted workers, and stuck transitions. The count uses the same predicates as attention-first ordering.
- `atespace`: one atespace. When the shared read does not hold all of it (partial, or capped), Radar reads that atespace directly, under the same 50,000-actor budget, and `sources` says `atespace`.
- `template` and `pool`: `<atespace>/<name>` and `<namespace>/<name>`, or a bare name to match it in any atespace or namespace.
- `worker`: a worker Pod name or Substrate's worker name.
- `node` with `nodeHas`: `running` (the actor's worker is on that node) or `localSnapshot` (its newest snapshot is not durably stored and its files are on that node, so losing the node loses that state). `node` without one of them is 400.
- `q`: a case-insensitive substring of the actor's name, within what was read. When `atespace` is set and that atespace's direct read is itself capped, Radar also looks the exact name up with `GetActor` and adds it (`sources` gains `actor`).
- `impact`: `unavailable`, `draining` or `restarted`, the actors whose worker's state means that for them (`workerImpact.kind`). An incomplete worker read qualifies the filtered result, including an empty result. Any other value is 400.
- `agent`: `<namespace>/<name>`, the kagent sessions attributed to that Agent for the caller (anything else is 400). The atespace defaults to the Agent’s namespace. `kagent` accepts `agentSession`, `sandbox`, `unattributed` or `sessions` (see below). Both apply before counts and paging. With either (other than `kagent=sandbox`), `kagentUnread` names the atespaces holding kagent sessions whose Agents Radar did not read for the caller (`kagentAgents` says why): there a session could be any Agent's, so an Agent's `total` and `counts` are lower bounds and an unattributed session may belong to an Agent, and the list says so rather than that nothing matches. When unread templates could tie more earlier-revision sessions to an Agent, the Agent-filtered list also reports `kagentTemplatesPartial: true`. The `agent` filter and original `kagent` values are advertised by `kagentAttribution`: a Radar without it ignores them and lists every actor, so the UI sends them only to one that advertises it.
- `kagent=sessions`: under `kagentWorkspace`, the union of attributed Agent sessions and unattributed kagent-shaped actors, excluding standalone sandboxes. In both `kagent=sessions` and `kagent=agentSession`, `namespace` / `namespaces` narrows atespaces and intersects `atespace`. The process namespace pin applies.
- `sort`: `updated` (default, newest change first), `attention` (crashed, then on a worker that is unavailable or restarted under them, then stuck past 5 minutes, longest waiting first, then the rest, newest first) or `name`; anything else is 400.
- `limit` (default 100, clamped to 1–1,000) and `offset` (default 0, clamped to 0–50,000). A value that isn't a number takes the default.

## Testing

`make substrate-demo` (read `scripts/substrate-demo/README.md` first) runs a fake Substrate API server on this machine against real WorkerPools and worker Pods in an existing cluster. It is not a kind cluster: the context defaults to `radar-test-nonprod` (`--context`). It serves Substrate's real wire protocol with deterministic data, including injected faults. The fixture does not drive `poolNoRoom` or serve Substrate metrics for Prometheus-backed findings. Open **Settings → Agent Substrate**, then enter the endpoint settings the script prints.

Unit tests: `pkg/substrate/*_test.go` (rules, derivations, log filtering), `internal/substrate/manager_test.go`, `internal/server/substrate_workspace_handlers_test.go` (gates, coverage, shared Radar), and `web/src/components/substrate/*.test.tsx`.

## Updating the Substrate API

The API package lives in Substrate's server module, so `go get go.ate.dev/substrate@<version>` resolves the whole module's requirements. Check `git diff go.mod` after the bump and reject it if any other direct dependency changes version or if the bump introduces a new major version into `go.mod`. Then run `go test ./internal/substrate/... ./scripts/substrate-demo/fakeapi` and `go test ./internal/server -run Substrate`.
