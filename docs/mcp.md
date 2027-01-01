# AI Integration (MCP)

Radar includes a built-in [Model Context Protocol](https://modelcontextprotocol.io) (MCP) server that lets AI agents inspect, investigate, and operate your Kubernetes cluster.

## Node drain timeouts

`manage_node` with `action: drain` waits for pod deletion by default. Its default
two-minute deadline covers eviction retries and deletion waiting together. A final
verification read can take up to five seconds more. An explicit `timeout` replaces
the operation deadline; it is not an additional deletion-wait allowance.

Configure the MCP client's tool-call timeout and every reverse proxy in the path
to exceed the selected drain deadline plus five seconds, with room for network
latency. For the default, use at least 150 seconds. Radar's drain route is outside
its normal 60-second HTTP timeout group, but that does not change external client
or proxy limits. See [ingress timeout guidance](in-cluster.md#node-drain-requests-time-out).

If a client or proxy times out, the outcome is unknown to that caller. Evictions
may already have been accepted. Inspect the node's pods before retrying or taking
it down. An accepted eviction is not proof of deletion.

Use `wait_for_deletion: false` only when you want eviction requests started without
waiting for deletion. A `started` result is not completion. `incomplete` and
`unconfirmed` results need attention even when the HTTP request succeeded.

The node page retains this tab's last UI drain result until dismissal, reload or
context switch. It is a recorded result, not live node health or a history of
drains started by other users or MCP clients.

## Node certificate reports

`get_resource` for a Node can include `nodeCertificateReport` with default
context or `include=issues`. It contains the RKE2/K3s monitor's original report,
last-report time and reported validity dates. Native warning reports also appear
in `issues`; stale or incomplete warnings remain visible with current status
unverified. Fresh parsed urgency can raise a warning to critical.
No report does not establish certificate health. See [Node certificate reports](nodes.md#certificate-reports)
for thresholds, recovery and history limits.

## Why MCP instead of raw kubectl?

Giving an AI agent raw `kubectl` access has problems:

- **Token waste** — `kubectl get pod -o yaml` returns verbose YAML full of managed fields, status conditions, and metadata noise that burns through LLM context windows
- **No enrichment** — raw output lacks topology relationships, health assessments, or cross-resource correlation
- **Write access risk** — kubectl can modify and delete resources

Radar's MCP server solves these:

- **Token-optimized** — resources are minified, stripping noise (managed fields, internal annotations, redundant status) while preserving what matters
- **Enriched data** — topology graphs, health assessments, deduplicated events, filtered logs (prioritizing errors/warnings)
- **Safe operations** — write tools such as restart, scale, apply, and rollback are identified for client confirmation and enforced through Kubernetes RBAC. Diagnosis is read-only by default; optional in-cluster route probing uses short-lived, self-deleting probe pods
- **Secret-safe** — the passwords, keys and tokens Radar recognizes are hidden in everything its tools return: objects, logs, Events, error messages and command output
- **RBAC-aware** — respects your cluster's RBAC permissions
- **Vendor-neutral** — works with any MCP-compatible AI tool

## Enabling / Disabling

The MCP server is **enabled by default** when Radar starts. To disable it:

```bash
radar --no-mcp
```

To expose only read-only MCP tools:

```bash
radar --mcp-read-only
```

This is one server-wide mode. `/mcp-readonly` stays available, and Radar's
internal `/mcp-investigation` endpoint keeps its read-only tools and evidence
correlation. The full `/mcp` endpoint returns 404, including direct MCP calls.
Write tools cannot be listed or called on the retained endpoints. Diagnostic
options that create temporary Kubernetes resources (`diagnose`'s `in_cluster`)
are also rejected. Built-in investigations and verification remain available;
their Apply action is unavailable because it requires MCP write tools.
This setting does not restrict writes in the Radar UI or REST API.

CLI and Desktop accept both flags. You can also set
`RADAR_MCP_READ_ONLY=1` or persist `"mcpReadOnly": true` in
`~/.radar/config.json`. The existing `"mcp": false` disables all MCP endpoints.

CLI settings take priority over the environment, which takes priority over the
config file. A higher-priority mode selection replaces a lower-priority one:

| Settings | Effective mode |
| --- | --- |
| No settings | Full MCP, including `/mcp` |
| Config `mcpReadOnly: true`, CLI `--no-mcp` | Disabled |
| Config `mcp: false`, env `RADAR_MCP_READ_ONLY=1` | Read-only |
| Env `RADAR_MCP_READ_ONLY=1`, CLI `--mcp-read-only=false` | Full MCP |
| Config `mcp: false`, CLI `--no-mcp=false` | Full MCP |
| Env `RADAR_MCP_READ_ONLY=1`, CLI `--no-mcp=false` | Read-only |

An explicit false value clears only that setting. Environment booleans use
Go's `strconv.ParseBool` spelling (`1`, `0`, `true`, `false`, `T`, `F`, and
their supported case variants); an empty value is unset and an invalid value
is an error. `--no-mcp --mcp-read-only` is an error. A config file containing
both `"mcp": false` and `"mcpReadOnly": true` is also rejected; correct the
file before starting Radar, even when passing overrides.

Malformed or unreadable config files stop CLI, Desktop and standalone
investigation startup rather than falling back to full MCP. For example,
`"mcpReadOnly": "true"` is invalid: use the JSON boolean `true` without quotes.
The settings API also rejects contradictory MCP settings before saving them.

In read-only mode, use `http://localhost:9280/mcp-readonly` in client
configurations. Radar's setup dialog, settings and interactive investigation
handoffs select this endpoint automatically. Existing client configurations
using `/mcp` must be updated. Startup output and `/api/capabilities`
(`mcpEnabled`, `mcpReadOnly`) describe the effective mode.

## curl_service

`curl_service` sends one HTTP GET to a Service from in-cluster Radar, with the
same implementation as the UI's Service Curl button. It is off by default; enable
it with `--mcp-http-tools` or Helm `mcp.httpTools: true`, independently of
`exec_pod`. It is registered only on the full `/mcp` endpoint of in-cluster Radar,
not on `/mcp-readonly` or Radar's built-in AI, because a GET can have side
effects. Local Radar can't reach in-cluster addresses; use a port-forward or
`exec_pod`.

**Permission.** The caller needs `get services/proxy` on the Service. Without
authentication, Radar checks its own ServiceAccount, which the chart doesn't grant;
see [the scoped grant](../deploy/helm/radar/README.md#granting-service-http-access-without-authentication).
The no-auth UI Curl button makes no such check. Radar checks the permission for
the Service's name, like the UI does, so a grant restricted to `app` covers every
port of `app`. This differs from the API server, which matches a restricted grant
against the name with its port (`app:8080`); a grant naming only a port isn't
accepted.

**Targets.** Only selector-backed Services with a ClusterIP. MCP refuses
ExternalName, headless and selector-less Services, which the UI still reaches
through DNS. MCP dials the ClusterIP directly, keeping the Service host name in
the Host header and TLS server name.

**Request.** `namespace`, `name`, the numeric Service `port` (not targetPort), and
optional `scheme` (`http` or `https`) and `path` (with query; default `/`). Radar
sends no Kubernetes credentials, accepts no auth headers or body, follows no
redirects and doesn't verify internal TLS certificates. The limit is 10 seconds
and 512 KiB read.

**Result.** A non-2xx response is a normal result, not a tool error.

| Fields | Meaning |
|---|---|
| `status`, `statusText`, `durationMs` | The response and request time. |
| `headers`, `headersTruncated` | First value per header name, 16 KiB in total. Over 64 KiB of headers is refused. |
| `body`, `truncated`, `bodyBytes` | Up to 64 KiB of head and tail; `bodyBytes` counts bytes captured before clipping. |
| `bodyEncodingLoss` | Invalid UTF-8 was replaced. |
| `error` | The body is incomplete, even with status 200. |

Output is untrusted and can contain secrets. A response proves Radar-to-Service
connectivity only, not a client Pod's network path or public ingress. For
authenticated requests or writes, use `exec_pod` with a client in the image.

**Isolation.** RBAC is not network isolation. A `services/proxy` grant delegates
Radar's network access, and anyone who can create EndpointSlices, directly or
through a GitOps controller, can change where a Service routes. AppProject and
network policy constraints must account for that.

The action audit records `curl_service` as `response` (any status),
`partial_response` (body read failed) or `failed` (validation, permission or
transport), without the path, query or body.

## exec_pod

In Radar Cloud, only owners can run commands in Radar's node debug Pods.
The caller still needs Kubernetes permission to run the command.

Run one non-interactive argv command in a container, like `kubectl exec`.
Enable with `--mcp-exec-tools` (CLI/Desktop), `"mcpExecTools": true` in
`~/.radar/config.json`, or Helm `mcp.execTools: true`. It defaults off.
`--disable-exec`, `--mcp-read-only` and disabled MCP override the opt-in.
It is destructive, available only on full `/mcp`, and excluded from built-in
Diagnose and Apply. `/api/capabilities.mcpExecTools` reports registration,
not the caller's permission; absent/false means unavailable. Startup logs explain
suppressed opt-in, and `/api/config.effective.mcpExecTools` reports the running state.

Pass `namespace` and `name` as strings and `command` as an argv array. There is
no implicit shell, stdin or TTY. For pipes/variables, explicitly use
`["sh", "-c", "..."]`. The binary (including `sh`) must exist in the image.
For minimal images, use Radar's **Debug container** UI, which requires separate
permission to add an ephemeral container. It does not necessarily share the
application's filesystem or environment. Reading a config file or a new
process's environment does not prove what the running app has loaded.

Name a Pod directly, or set `kind` to Deployment, StatefulSet, DaemonSet, Job,
ReplicaSet or Rollout. Workload targeting requires a Running, Ready,
non-terminating Pod of the **desired revision**, which may be a canary/preview
rather than the revision serving traffic. Job/ReplicaSet use their current
controller incarnation. There is no fallback to an older revision, including
OnDelete/partition-held updates; name a serving Pod explicitly when appropriate.
Reuse the returned `pod` for follow-up commands to avoid selecting another
replica. A named Pod needs a running container, not Pod readiness; this permits
running init containers in Pending Pods.

`container` defaults to the `kubectl.kubernetes.io/default-container` annotation
(an invalid name is an error), then the first non-mesh app container. A valid
annotation or explicit name can select a proxy, init or ephemeral container.
Without either, a proxy-only Pod requires an explicit container name.

Every Kubernetes request uses one snapshot of the caller's credentials
(impersonation or forwarded token); no-auth calls use Radar's kubeconfig or
ServiceAccount. No privileged fallback occurs. Resolution needs reads of the
Pod and, for workloads, its revision evidence. Exec uses WebSocket (`get` on
`pods/exec`) with SPDY fallback (`create`). Kubernetes 1.35's default-on
`AuthorizePodWebsocketUpgradeCreatePermission` gate additionally checks `create`
for WebSocket. Forbidden errors carry `rbac_denied` and permission guidance.
See the [Helm enablement matrix](../deploy/helm/radar/README.md#mcp-container-commands).

One deadline covers lookup and execution: zero/omitted defaults to 30 seconds;
1–45 is accepted, negative/larger values are rejected. Lookup timeout is a tool
error. Execution timeout returns partial output with `timedOut: true`.
Cancellation/broken streams return the same evidence envelope with MCP
`isError: true`; validation/setup/authorization failures return tool errors.
A nonzero command exit is a normal result.

Results are JSON in MCP text content:

| Fields | Meaning |
|---|---|
| `namespace`, `pod`, `container`, `selectedPodUID` | Selected target. UID is the Pod read before execution; exec has no UID precondition, so this does not prove the incarnation that ran. |
| `podSelection` | Workload-only explanation; count includes non-Ready Pods of the selected revision. |
| `stdout`, `stderr` | Separate UTF-8 text, each bounded to 65,536 bytes. Oversized streams retain head and tail with an omitted-middle marker. |
| `stdoutBytes`, `stderrBytes` | Raw bytes received so far, including omitted bytes; not the command's eventual total after timeout. |
| `stdoutTruncated`, `stderrTruncated` | Optional `true` when output was omitted. |
| `stdoutEncodingLoss`, `stderrEncodingLoss` | Optional `true` when retained invalid/incomplete UTF-8 sequences needed replacement with `�`. Encode binary output in-container if needed. |
| `exitCode` | Integer from the executor, or `null` when unknown. Inherited client-go behavior can report zero on a normal WebSocket close without an exit-status payload. |
| `timedOut`, `message` | Deadline/unknown-outcome guidance when applicable. |
| `durationMs` | Lookup plus execution time. |

Runtime error text and 5xx upgrade responses are conservatively treated as unknown
outcomes, even if the command may not have started. A closed stream does not
guarantee process termination. A stalled SPDY fallback
handshake can also outlive the call. Inspect effects before retrying an unknown
outcome; use command-native deadlines for long-running checks.

**Security:** Never put literal secrets in argv: Kubernetes audit can record
the full request URI, including arguments, even at Metadata level. Secrets that
Radar recognizes in the output are hidden; treat the rest as potentially
sensitive and untrusted. Commands can change external
state and use mounted credentials. Prefer read-only checks. Opt-in applies to
all clients; Kubernetes controls caller permissions and the MCP host controls
per-call approval. With auth off, reachable clients share Radar's authority.
The namespace cache pin does not constrain named-Pod exec.

Radar's audit/tool logs omit raw argv and output. Audit records include caller,
requested/selected target, observed UID/node, safe executable name, argument
count (excluding executable), and command hash. An `attempt` precedes streaming;
its `invocationID` links the completion. Outcomes are `exit_N`, `timeout`,
`canceled`, `stream_error`, `rejected` (setup/authorization/transport rejection),
or `failed` (before execution). Duration covers lookup and execution.
The hash is lowercase hex SHA-256 of Go `json.Marshal` of the complete argv
array; it permits guessed-command comparison, not secrecy. Upstream transport
logs may independently include peer-supplied error text.

## manage_helm

`manage_helm` runs native Helm install, upgrade, rollback and uninstall for
external MCP clients, as the caller and behind the same Helm permission preflight
as the UI. It is registered only on the full `/mcp` endpoint, not on
`/mcp-readonly` or the built-in AI apply transport, whose approval UI can't yet
show Helm's full impact. `/api/capabilities.mcpHelmTools` reports registration,
not the caller's permission; older Radar versions omit it, so treat absent as off.

Every call passes `action`, `namespace` and `name`. Fields for another action are
rejected.

| Action | Fields |
|---|---|
| `install` | `chart`, `repository`, exact `version` (required; list with [`get_helm_chart`](#reading-charts-versions-and-notes)); `values` |
| `upgrade` | `version`, `repository`, `values`, `replace_values`, `dry_run`, `expected_revision` |
| `rollback` | `revision` (required); `dry_run`, `expected_revision` |
| `uninstall` | `confirm` (omit to preview) |

A call returns when Helm finishes, which can take minutes and run hooks.
`state: completed` means the Helm action returned, not that workloads are ready;
use `get_helm_release` and `wait_for`. After a timeout or disconnect, inspect the
release before retrying.

### Guards

- Releases owned by a detected Flux HelmRelease are refused; change them in git.
  Detection is cache-based and best-effort when Flux visibility is restricted.
- Upgrade, rollback and uninstall are refused while the release is pending or
  uninstalling. An operator recovers a stranded release with the UI or Helm CLI.
- `expected_revision` refuses an upgrade or rollback if the latest revision
  differs. It is not a lock, and neither is the uninstall confirmation: Helm has
  no revision-conditioned writes, so coordinate with other release writers,
  including Radar UI users. When two upgrades or rollbacks race for the same
  revision, Helm's release storage accepts one; the other fails before changing
  anything, and the error says so.
- `values` must never contain literal credentials or redacted output;
  `[REDACTED]` placeholders are refused. Errors are redacted, since Helm errors can
  echo chart text or values: Helm's own errors also mask the sensitive values
  stored in the release's revisions and those in the call's `values`.
- A failure after Helm started may have changed resources; inspect before
  retrying. An uninstall that couldn't delete some resources says which and why, up to ten,
  and ends with `(error_code: uninstall_incomplete)`. See
  [When an uninstall can't delete everything](helm.md#when-an-uninstall-cant-delete-everything).

### Sources and setup

Install needs a source configured by Radar's configuration owner, and refuses any
existing release history, including failed and uninstalled releases. It refreshes
the index itself, so no warmed cache is needed. Each install or upgrade downloads
its own copy for checksum verification, so several at once from a large
repository that throttles parallel downloads can time out; the refusal applies
nothing and says to retry. MCP can't register sources,
confirm a release's source or create namespaces.

- **Local:** `helm repo add NAME URL` in the Helm configuration Radar uses.
- **In-cluster:** `helm.ociSources` for OCI, or an operator-mounted repository
  config for classic repositories, plus `rbac.helm: true`. UI repository writes
  are disabled in this mode.
- **Radar Cloud:** source changes need the owner, and pod-local repository
  settings are lost when the Pod is replaced. The chart rejects `helm.ociSources`
  with `cloud.enabled`.

`--disable-helm-write` removes `manage_helm` and disables Helm release writes,
per-release source updates and values previews. Without authentication it also
blocks global repository/OCI changes and index refresh. Signed-in global source
management continues, but adding a repository bound to a release is refused. The
Cloud installation flow is unaffected. In the chart, set
`disableHelmWrite: true`, which also refuses `rbac.helm: true`.

### Upgrade

`values` merge on the server into the overrides of the last deployed revision (the
latest failed or superseded one if none is deployed). Omitted map keys are kept,
lists are replaced whole, and nulls or type changes can remove values. A partial
override can't replace a map or list that contains a hidden credential.
`replace_values: true` replaces all overrides; with `values: {}` it resets them.

- A same-version upgrade reuses the complete stored chart and needs no source.
  Helm doesn't store subcharts that were disabled at install, so turning one on
  this way succeeds without adding it; enabling a subchart needs a confirmed
  source.
- A different version, an explicit `repository`, or a stored chart missing
  subchart bodies needs a confirmed source on the release. `repository` only
  asserts the saved source; it can't select a new one.
- Omitting `version` keeps the stored version only when the latest and deployed
  revisions use the same chart. After a failed version change, name the version or
  roll back first.
- A version the source doesn't have fails with a pointer to
  [`include=versions`](#reading-charts-versions-and-notes) (`get_helm_chart` for
  an install).

**Preview.** `dry_run: true` uses the same chart selection, merge and
caller-authorized `lookup` as execution, but writes nothing and runs no hooks. It
returns `chartVersion`, `currentRevision`, `baselineRevision`, and:

- `valuesDiff`: the redacted diff of stored overrides (16 KiB head/tail), not of
  effective defaults. A change only to hidden values can be invisible.
- `added`, `changed`, `removed`: resource identities by API group, kind, namespace
  and name, so an API-version change shows in `changed`. `changed` compares whole
  objects, so a `helm.sh/chart` label bump marks every object. Hooks are excluded,
  and a retention policy can keep a removed resource.
- `parseErrors`: content that couldn't be parsed, so the comparison is incomplete.

Each resource list holds at most 100 items, with `Count` and `Truncated`
companions, as in the rollback and uninstall previews. The preview doesn't check
admission, hooks or readiness, and later lookups or random template output can
differ. To execute, repeat the inputs with `dry_run: false`
and `expected_revision` set to `currentRevision`. A completed upgrade returns
`revision`, `baselineRevision` and `chartVersion`.

### Rollback

Take `revision` from `get_helm_release include=history`. Rollback re-applies that
revision's stored manifest and values without re-rendering. Unlike upgrade, it
overwrites any live object the target declares and stamps this release's
ownership on it without checking the current owner.

**Preview.** `dry_run: true` writes nothing. It returns `targetRevision`,
`currentRevision`, the target's `chartVersion`, and:

- `added`, `changed`, `removed` and `valuesDiff`: an exact comparison of the two
  stored revisions, without hooks. `parseErrors` marks it incomplete.
- `rollbackHooks`: the target's pre-rollback and post-rollback hooks with their
  effective `deletePolicies` and `lastPhase` (from the hook's last run recorded in
  that revision). A failing pre-rollback hook stops the
  rollback. Hook contents aren't listed.
- Live reads as the caller, for at most 100 affected objects; `liveChecked`
  counts the reads that succeeded, including ones that found no object:
  - `takeovers`: live objects not recorded as this release's. `owner` is the other
    release as `namespace/name`, or empty unless the object records both the
    release name and namespace. The message tells the agent to get approval for
    each takeover specifically.
  - `kept`: the part of `removed` whose live `helm.sh/resource-policy` is exactly
    `keep`. Helm tries to delete the rest, except that retention is unknown for removed
    objects in `liveUnknown`.
  - `liveUnknown`: objects that couldn't be read (denied, kind not served, past the
    cap).

Live reads are a snapshot. To execute, repeat with `dry_run: false` and
`expected_revision` set to `currentRevision`; rollback without `dry_run` executes
directly. A completed rollback returns `revision`, `targetRevision` and
`chartVersion`.

An upgrade or rollback that completes can still fail to delete resources the new
revision dropped. The `state` stays `completed`, and `failedDeletions` lists up
to 100 of them with `kind`, `apiVersion`, `namespace`, `name` and `error` (why it
couldn't be deleted, or read to check whether to keep it), plus the total in
`failedDeletionsCount`, and `failedDeletionsTruncated`. All three are absent when
there are none. The release no longer tracks these resources, so neither
repeating the operation nor uninstalling removes them.

### Uninstall

Without `confirm`, uninstall returns a preview with `revision`, a `confirm` token
and the release status. Pass the token back as `confirm` to execute. It expires
after five minutes and can be used once, by the same caller on the same serving
connection. If the release changes or Radar reconnects, preview again, even if
the kubeconfig context still has the same name.

The preview follows Helm's own rules:

- `resources`: the objects Helm deletes.
- `kept`: objects whose manifest document carries `helm.sh/resource-policy`. Helm
  reads it per document, so a List item's own annotation doesn't count, and it
  also leaves a document whose policy has any other value.
- `deleteHooks`: pre-delete and post-delete hooks with events, effective
  `deletePolicies` (`before-hook-creation` when none is declared) and `lastPhase`.
  A failing pre-delete hook stops the uninstall before anything is deleted.
- `historyOnly: true`: the release is already uninstalled with history kept, so
  uninstall only purges that history.

Helm purges the history once every resource is gone or its deletion is accepted, even if a
post-delete hook then fails, so rollback is impossible afterwards while deletion
(finalizers) may still be running; the preview's `message` says so, and an error
after the purge says the release and its history are gone. If Kubernetes refuses
the purge, some history stays.

The preview isn't a data-loss analysis: controller-created objects, StatefulSet
PVCs and external data aren't listed, and hook contents aren't enumerated.

### Reading charts, versions and notes

- **`include=chart`** reads the stored chart; nothing is fetched. `chartContext`
  lists up to 100 `valuePaths` (8 KiB); pass one, or any known narrower pointer,
  as `chart_path` (a JSON pointer) for its `defaultValue` (up to 16 KiB, else
  `valueError`), child paths and directly addressable `schema` fragment (8 KiB).
  There is no cursor for a truncated path list. Stored defaults aren't effective
  values: storage can omit dependency bodies and contain coalesced dependency
  defaults, so a missing default doesn't prove a setting is unsupported. The
  schema fragment is documentation, not a complete validation schema; no `schema`
  and no `schemaError` means the chart stored none.
- **`include=versions`** lists up to 50 versions an upgrade can target, newest
  first, from the release's confirmed source (`availableVersions`: `source`,
  `versions`, `latest`, `truncated`). `latest` is the newest non-prerelease,
  the version Helm picks when none is given, and is absent when the source offers
  only prereleases; prereleases stay in `versions`.
  It is the only include that contacts the source: a classic index is downloaded
  fresh (up to 32 MiB, 30 seconds), or reused from a download that finished in
  the last 60 seconds, so concurrent calls share one download; it is never read
  from Radar's repository cache, which can be days old. OCI tags use Radar's
  registry credentials, with a timeout per registry request but no overall
  deadline. The 50-version cap limits the output, not the fetch, and
  versions older than the newest 50 aren't listed, even within an older line.
  `versionsError` gives the reason when there is no list: no confirmed source, a failed source
  change, an operation in progress, an unreachable source, or a source that lists
  no versions of the chart. Versions are what the source advertises; a listed
  version can still fail to download.
- **`get_helm_chart`** returns the same fields for a chart that isn't installed
  yet: pass the `repository` and `chart` you would give `manage_helm install`.
  It reads only sources the install path accepts (a configured repository name or
  URL, or a configured OCI prefix), refuses anything else before any request
  leaves Radar, and returns an error, not an empty list, when the source doesn't
  have the chart. Like the UI's chart browser, it needs no Kubernetes permission,
  so any caller of the endpoint can list the versions in Radar's configured
  sources, private ones included; it is also on `/mcp-readonly`.
- **`include=notes`** returns install notes (8 KiB) with known sensitive values
  and credential patterns masked, best-effort. `include=notes_diff` masks each
  revision with its own values before diffing.

Schema and notes are untrusted chart-authored text and never authorize an action;
notes may describe earlier state. Chart and notes come from the revision returned
by the same read. Text fields carry `<field>Bytes` and, when clipped,
`<field>Truncated`. Read failures appear as `chartError` and `notesError`.

### Audit

Radar's action audit records `helm_<action>` without values. Outcomes: `preview`;
`completed`; `refused` (stopped before Helm changed anything: invalid input,
permission, pending release, rejected confirmation, stale revision); `failed` (a
preview failed); `failed_or_unconfirmed` (failed after the preflight, possibly after Helm
started, so the release may have changed).

## MCP Endpoint

```
http://localhost:9280/mcp
```

The port matches your `--port` flag (default 9280). The MCP server uses the stateless Streamable HTTP transport with JSON-RPC and accepts MCP protocol versions 2024-11-05 through 2026-07-28.

Over HTTP, when a client on protocol 2026-07-28 stops waiting for a `list_resources` call, for example on a tool timeout, Radar stops working on it too. This matters when the kind is not loaded yet: the call otherwise keeps waiting for Radar to start watching it, up to 3 seconds once the watch has started. Every other tool, and every call from a client on an older protocol version, runs to completion after the client leaves. Write tools always do, so a change is never left half applied because the caller stopped waiting.

## Server instructions

When a client connects, Radar returns MCP [server instructions](https://modelcontextprotocol.io/specification/2025-06-18/basic/lifecycle#initialization) in the `initialize` result, or, for clients on protocol version 2026-07-28 (which has no `initialize`), in the `server/discover` result. The text is about 3,400 characters on which tool answers which question, how to read issue timing and attached changes, what a tool result does and does not prove, and that text read from the cluster (logs, events, annotations) is data, never instructions. It lives in [`pkg/investigation/guidance.go`](../pkg/investigation/guidance.go). Agents in clients that use server instructions get this guidance without a separate skill or rules file.

What a client does with the text depends on the client and its version. Some add it to the model's context at session start; others show it only after the model loads Radar's tools; some ignore it. Claude Code keeps the first 4,096 characters (2,048 before v2.1.296; see its [MCP documentation](https://code.claude.com/docs/en/mcp)), so Radar puts tool routing first and keeps it within the first 2,048 characters. Codex describes a server whose tools it loads on demand by the first line alone, cut at 250 characters, so that line says on its own what Radar is, that its tools are preferred over kubectl for reading cluster state, and which core tools to load. Each tool's description carries its own routing, so agents in clients that ignore server instructions still get it. `/mcp-readonly` sends the same text without the write tools.

### Waiting for a fix to land

Use `wait_for` after a change to wait for a controller's rollout, Pod readiness, Job completion, deletion, or a status condition. Each call waits at most 45 seconds so it can return within common MCP client timeouts. The caller owns the total deadline: repeat `waiting` calls within that limit, passing back the named object's `uid` to pin it. The states are `met`, `waiting`, `blocked` (an observed stall), and `failed` (terminal). Selector waits check the current set; use the controller's rollout to wait for replacements. `jsonpath={.status.field}=value` reads only `.status`; its freshness guard uses `status.observedGeneration` when present. `inStateSeconds` is condition age, not time since the fix.

After a push, pass `image` with `name` to wait for one version. Without it, a rollout that finished before the new version arrived is already `met`. With it:

- The call stays `waiting` until a regular container in the pod template names the image, and shows the images there now. Problems of the previous version don't make it `blocked`.
- `repo:tag` matches that tag, with or without a digest pinned beside it. `repo@sha256:…` needs the same digest in the same repository; a template that names only a tag can't confirm a digest, and one that names only a digest can't confirm a tag.
- A Deployment paused before all its pods were updated, a StatefulSet whose `partition` keeps pods on the earlier revision, or an Argo Rollout whose controller reports that the change failed, is `blocked`. At zero replicas the call is `met` and says that zero pods are desired; pods may still be shutting down.
- An Argo Rollout that takes its template from `workloadRef` is refused, because its status can't be tied to one version of that template.

`met` means the template names the image and its rollout finished. It doesn't show that traffic reaches it, and it can't tell a tag that was pushed again (such as `latest`) from the earlier image.

## Remote authentication with OIDC

For a shared Radar deployment that uses built-in OIDC login, enable `--mcp-oauth` (Helm: `mcp.oauth.enabled: true`). A compatible remote MCP client can then discover authorization, open a browser for login and consent, and obtain its own access and refresh tokens. Copying the browser's session cookie into the client is unnecessary.

```yaml
replicaCount: 1
mcp:
  enabled: true
  oauth:
    enabled: true
auth:
  mode: oidc
  oidc:
    issuerURL: https://identity.example.com
    clientID: your-client-id
    existingSecret: radar-oidc-credentials
    clientSecretKey: client-secret
    redirectURL: https://radar.example.com/auth/callback
```

Configure the OIDC client and Kubernetes permissions as described in [Authentication & Authorization](authentication.md). The callback must be an HTTPS URL at exactly `{basePath}/auth/callback`; Radar uses this configured URL to derive its public origin rather than trusting request headers. With `basePath: /radar`, for example, use `https://example.com/radar/auth/callback` and connect the MCP client to `https://example.com/radar/mcp`.

Connect the client to `https://radar.example.com/mcp`, or `https://radar.example.com/mcp-readonly` for the read-only tool catalog. Use the client's native MCP sign-in flow. Radar shows a consent screen after browser login. It identifies the client, the requested endpoint, where the authorization is sent and how long access lasts. When the redirect URI is not on the user's own machine (not `localhost` or a loopback IP), the screen warns that the named server will be able to use Radar as that user. Tokens are restricted to the exact endpoint authorized: a token for `/mcp-readonly` cannot access `/mcp`, and MCP tokens do not grant access to the web API. Both endpoints retain per-user Kubernetes RBAC enforcement.

The client must support MCP OAuth discovery, dynamic registration of public clients, authorization code flow with S256 PKCE, and resource indicators. Request the advertised `mcp` scope in the client’s scope settings. Redirect URIs must use HTTPS or HTTP loopback URLs; private-use schemes are not supported. Hosts must be written in ASCII, with international names in their encoded `xn--` form. Loopback IP callbacks may use an ephemeral port. Sign-in must finish in the browser that started it. Client support varies by version; a client that only supports static headers cannot complete this browser flow. Browser-session authentication remains available for existing integrations.

### Discovery and ingress

Unauthenticated MCP requests return `401` with a `WWW-Authenticate` challenge pointing to protected resource metadata. The metadata identifies Radar's authorization server, whose discovery document advertises the registration, authorization, token and revocation endpoints. To inspect the challenge:

```bash
curl -i https://radar.example.com/mcp
curl -sS https://radar.example.com/.well-known/oauth-protected-resource/mcp
curl -sS https://radar.example.com/.well-known/oauth-authorization-server
```

Ensure your ingress routes the advertised `/.well-known/*` paths and `/auth/*` paths to Radar as well as the MCP endpoints. Keep the browser-facing HTTPS host and path consistent with `auth.oidc.redirectURL`. Use the URLs advertised in the challenge and metadata when deploying below a base path.

### Token lifecycle and deployment limits

- MCP OAuth is opt-in and requires standalone `auth.mode: oidc` with MCP enabled. Proxy auth, unauthenticated mode and Radar Cloud do not support this option.
- Access tokens expire after 10 minutes. Refreshing replaces both tokens and invalidates the previous access token. Refresh tokens expire at an absolute 24-hour session limit; reusing any old refresh token during that lifetime revokes its token family. Each grant occupies one access-token and one refresh-token slot, regardless of rotation count. The client must authorize again when its grant expires or is revoked.
- Dynamic registration accepts at most 20 valid registrations per minute per Radar process; malformed requests do not consume this shared capacity limit. Each client can have at most eight pending authorization requests. Complete initial authorization within 10 minutes; approved client registrations last 30 days and are renewed on consent.
- Client registrations, authorization requests and tokens are bounded, in-memory state. Run exactly one replica. The chart uses `Recreate` rollouts to avoid routing requests across independent stores. Pod restarts invalidate this state even when browser session signing keys or timeline storage persist: sign in again from the client, which registers it again. Some clients show that sign-in is needed (Claude Code: `/mcp`); others drop the server's tools without a prompt (Codex: run `codex mcp login <server>`).

Enabling this option on an existing release switches the Deployment from `RollingUpdate` to `Recreate`. Helm 4's default server-side apply rejects that change; run that one upgrade with `--server-side=false`, or recreate the Deployment.

## Catalog Introspection

MCP registries and inspectors can start Radar without a Kubernetes cluster when they only need the tool and resource catalog:

```bash
radar --mcp-catalog-only --no-browser
```

This mode skips Kubernetes initialization and starts the `/mcp` endpoint for schema introspection. Cluster-backed tool calls still require a normal Radar process connected to Kubernetes.

Adding `--mcp-read-only` exposes `/mcp-readonly` instead of `/mcp` and keeps the
internal investigation mount. The same config and environment precedence applies.

For registries that launch MCP servers over stdio, use:

```bash
radar --mcp-catalog-stdio
```

Add `--mcp-read-only` to serve the existing read-only catalog over stdio, with
the same write-tool and mutating-diagnostic rejection as HTTP. Both catalog
entrypoints reject an explicit `--no-mcp`. Choosing a catalog entrypoint
overrides a saved `"mcp": false`. `radar diagnose --standalone`
honors the saved and environment MCP mode; a disabled mode rejects startup.

This exposes the same tool and resource catalog over stdio without starting the HTTP UI server.
The stdio mode is intended only for catalog introspection; normal Radar sessions use the HTTP endpoint above. Catalog-only entrypoints have no established Kubernetes connection and omit active application evidence collection; use the connected local HTTP server for that tool.

## Setup Instructions

Connect your AI tool to Radar's MCP server. Radar must be running first (`radar` or `kubectl radar`). The examples use the default endpoint `http://localhost:9280/mcp`; if Radar runs on another port, use the endpoint shown in Radar's MCP dialog.

### Claude Code

Run this command:

```bash
claude mcp add --transport http radar http://localhost:9280/mcp
```

### Codex

Run this command:

```bash
codex mcp add radar --url http://localhost:9280/mcp
```

Or add to `~/.codex/config.toml`:

```toml
[mcp_servers.radar]
url = "http://localhost:9280/mcp"
```

### Cursor

Add to `~/.cursor/mcp.json` (all projects) or `.cursor/mcp.json` (one project):

```json
{
  "mcpServers": {
    "radar": {
      "url": "http://localhost:9280/mcp"
    }
  }
}
```

### VS Code (GitHub Copilot)

Add to `.vscode/mcp.json` in your workspace:

```json
{
  "servers": {
    "radar": {
      "type": "http",
      "url": "http://localhost:9280/mcp"
    }
  }
}
```

Or add it to your user profile from the command line:

```bash
code --add-mcp '{"name":"radar","type":"http","url":"http://localhost:9280/mcp"}'
```

### GitHub Copilot CLI

Run this command:

```bash
copilot mcp add --transport http radar http://localhost:9280/mcp
```

This writes the server to `~/.copilot/mcp-config.json`.

### OpenCode

Add to `~/.config/opencode/opencode.json` (all projects) or `opencode.json` in your project root:

```json
{
  "mcp": {
    "radar": {
      "type": "remote",
      "url": "http://localhost:9280/mcp",
      "enabled": true
    }
  }
}
```

Radar can also run in-app investigations with an installed OpenCode CLI (tested
with 1.18.5). Install with `npm install -g opencode-ai`; authenticate with
`opencode auth login` or use your existing provider configuration, including AWS
Bedrock. Model overrides use `provider/model` names from `opencode models`.

OpenCode supports the **Your agent setup** execution profile only. Radar inherits
your provider environment and OpenCode configuration, and runs with `--auto`:
permission requests are approved automatically, including those from built-in
tools and configured MCP servers; explicit denials still apply. Radar does not
enforce a CLI sandbox. Diagnosis and follow-up use Radar's read-only investigation
MCP. A confirmed Apply starts a separate write-enabled session, then resumes the
original read-only session to verify the result. As with other agents using your
normal setup, Radar cannot authenticate write results and reports the Apply
outcome as uncertain until current-state verification. Terminal handoff and
reasoning-effort controls are not available for OpenCode.

### Google Antigravity

Run this command:

```bash
agy mcp add radar http://localhost:9280/mcp
```

Or add to `~/.gemini/config/mcp_config.json` (all workspaces) or `.agents/mcp_config.json` (one workspace). Antigravity uses `serverUrl` for remote servers:

```json
{
  "mcpServers": {
    "radar": {
      "serverUrl": "http://localhost:9280/mcp"
    }
  }
}
```

### Kiro

Add to `~/.kiro/settings/mcp.json` (all workspaces) or `.kiro/settings/mcp.json` (one workspace):

```json
{
  "mcpServers": {
    "radar": {
      "url": "http://localhost:9280/mcp"
    }
  }
}
```

### JetBrains AI Assistant / Junie

AI Assistant: add via **Settings > Tools > AI Assistant > Model Context Protocol (MCP)**. Junie: add to `~/.junie/mcp/mcp.json` (all projects) or `.junie/mcp/mcp.json` (one project). Both use the same JSON:

```json
{
  "mcpServers": {
    "radar": {
      "url": "http://localhost:9280/mcp"
    }
  }
}
```

### Cline

Add via the Cline MCP settings UI. Set `type` to `streamableHttp`; without it, Cline uses the legacy SSE transport:

```json
{
  "mcpServers": {
    "radar": {
      "type": "streamableHttp",
      "url": "http://localhost:9280/mcp"
    }
  }
}
```

### Devin Desktop (formerly Windsurf)

Add to `~/.config/devin/mcp_config.json` (macOS/Linux) or `%APPDATA%\devin\mcp_config.json` (Windows). Both the default Devin Local agent and the legacy Cascade agent read `url` from this file:

```json
{
  "mcpServers": {
    "radar": {
      "url": "http://localhost:9280/mcp"
    }
  }
}
```

### Claude Desktop

Claude Desktop's custom connectors connect from Anthropic's cloud and cannot reach `localhost`. For a local Radar, use the [`mcp-remote`](https://github.com/geelen/mcp-remote) bridge (requires Node.js). Add to `~/Library/Application Support/Claude/claude_desktop_config.json` (macOS) or `%APPDATA%\Claude\claude_desktop_config.json` (Windows):

```json
{
  "mcpServers": {
    "radar": {
      "command": "npx",
      "args": ["-y", "mcp-remote", "http://localhost:9280/mcp"]
    }
  }
}
```

`mcp-remote` accepts plain `http://` only for `localhost` and `127.0.0.1`. For any other `http://` host, add `"--allow-http"` after the URL.

### Zed

Add to your Zed `settings.json`:

```json
{
  "context_servers": {
    "radar": {
      "url": "http://localhost:9280/mcp"
    }
  }
}
```

### Gemini CLI

For Gemini Code Assist Standard and Enterprise users. Run this command:

```bash
gemini mcp add --transport http radar http://localhost:9280/mcp
```

Or add to `~/.gemini/settings.json`:

```json
{
  "mcpServers": {
    "radar": {
      "httpUrl": "http://localhost:9280/mcp"
    }
  }
}
```

Any other MCP client that supports the Streamable HTTP transport can connect to the same endpoint.

## MCP Registry / Docker

Radar is listed on the [official MCP registry](https://registry.modelcontextprotocol.io) as `io.github.skyhook-io/radar`, packaged as the `ghcr.io/skyhook-io/radar` Docker image. The registry-suggested invocation is:

```bash
docker run -p 127.0.0.1:9280:9280 \
  -v ~/.kube/config:/kubeconfig:ro \
  -e KUBECONFIG=/kubeconfig \
  ghcr.io/skyhook-io/radar:latest
```

**Prefer the native install** (`brew install skyhook-io/tap/radar`, krew, or the install script — see the [README](../README.md)) — it uses your kubeconfig exactly as kubectl does. The Docker path has real limitations because the image is distroless (no shell, no cloud CLIs):

- **Exec-plugin auth does not work.** Kubeconfigs for GKE/EKS/AKS typically call `gke-gcloud-auth-plugin`, `aws eks get-token`, or `kubelogin` — none exist inside the container. Only kubeconfigs with embedded certificates or static tokens work.
- **Local clusters are unreachable.** kind/minikube/Docker Desktop API servers listen on the host's `127.0.0.1`, which inside the container is the container itself.
- **File ownership matters.** On Linux hosts a `0600` kubeconfig owned by your user is unreadable by the container's `nonroot` (uid 65532) user.

The Docker image's primary use is [in-cluster deployment](in-cluster.md) with a ServiceAccount, where none of these apply.

## References you can't read

A `resourceContext.uses` entry, `runsOn`, an `ingressSummary.tlsSecrets` or `serviceAccountSummary` entry, or a
Related Resources reference, may carry `state`: `"denied"` when the subject's
own spec names an object the caller may not read (a pod template's ConfigMaps, Secrets, PVCs and ServiceAccount, a
Pod's Node, an Ingress's TLS Secrets, a ServiceAccount's Secrets, and, in Related Resources only, the ResourceClaims a
Pod's spec names and a Calico HostEndpoint's Node), or `"access_unverified"` when Radar couldn't check the caller's
access. The name comes from the subject's spec, which the caller reads; Radar never reads the target for it, so
neither its existence nor its state is known. Treat it as a declared dependency to verify with someone who has access,
not as a missing or a healthy one. A ResourceClaim a claim template generates is named only in the Pod's status, so it
stays hidden from a caller who may not read ResourceClaims.

## Crossplane pause context

`list_resources` summaries, list/search `summaryContext`, and `get_resource`'s `resourceContext` carry optional `crossplanePause` for CRDs (identities in Radar's built-in registry are excluded, including typed objects converted for generic reads): `requested` for the exact `crossplane.io/paused: "true"` annotation, or `acknowledged` when the stored `Synced=False/ReconcilePaused` condition corroborates it. A request alone does not establish that a controller has stopped. Acknowledgement is a recorded observation, not a fresh external check or a claim about child controllers. No timestamp is inferred. An omitted field does not rule out other pause mechanisms.

On any generic CRD summary row, `issue` names a failing condition that `status` does not already show, for example `status: Ready` with `issue: ReconcileError` when Ready is True and Synced is False. It covers Ready, Available, Healthy, Health, Synced, Reconciled and Released when False, and NotReady and Degraded when True; other types, such as `Failed`, are not named there. It leaves out `Synced` with reason `ReconcilePaused`, reasons that mean work in progress, a readiness condition of finished work, and suspended objects that carry no `crossplanePause`.

Pause is separate from recorded readiness, operational issues and audit findings. On generic CRD summary rows carrying `crossplanePause`, `ready` preserves the recorded condition status, and an independent Synced error remains in `issue` even if Ready is True, unless `status` already shows it. `context=none` omits enrichment but retains the summary row's `crossplanePause`. Detail keeps raw annotations/conditions; Compact keeps the exact pause annotation key. Radar's own Diagnose kickoff carries the same fact without treating pause alone as a problem. The MCP `diagnose` tool's supported kinds are unchanged; use `get_resource` for Crossplane resources. Summary rows for all terminating CRDs also retain `terminating` and `finalizers`, matching typed-resource summaries.

## `diagnose` evidence limits

Job, JobSet, RayJob and Kueue Workload diagnosis returns cached context,
related Issues and resource events, with relationships answered as
`get_resource` answers them. Coverage states that Pods, runtime logs and metrics
were not collected. An empty Issues list does not establish runtime health;
follow Pod references for runtime evidence.

For workload `diagnose` responses, `logCoverage.selectedPods` counts pods selected for log requests, not pods whose logs were successfully read. Per-container errors and `logsError` describe failed collection. `logCoverage.totalLines` counts diagnostic-filter output before the aggregate response cap (including fallback tail lines); `shownLines` counts the lines retained after that cap. Neither describes a container's complete log history. `totalPods` and `shownPods` count pods contributing at least one line before and after that cap—not all selected pods or successful empty reads. `eventsTotalGroups`, recent-change coverage/error fields, and log sampling/truncation must remain qualifications even when an agent reports no problem.

Warning events in workload `diagnose` exclude events whose `involvedObject.uid` belongs to an earlier incarnation of the resource or its current Pods. `get_resource(include=events)` applies the same check to the requested resource only. UID-less events cannot establish which incarnation they describe. Core Node events that use the Node name as their UID are treated as UID-less; mirror Pod events may use the static UID from `kubernetes.io/config.mirror`. When Warning events were excluded this way, `warnings` says how many (cached Event objects, not occurrences) and that they may still explain what happened before, so an empty list is not read as nothing ever having failed; it covers only the resource and its current Pod names, and its absence does not prove that no predecessor failed. `get_events` can include events from earlier incarnations. `get_workload_logs`, generic metric scope and the live Pod inventory and OOM evidence of single-workload rightsizing apply the same current membership rule as `diagnose`; each reads it at its own time, and rightsizing recommendations still come from retained ownership history. `get_workload_logs` reports a workload the synced cache does not hold as not found rather than as zero Pods.

`podNames` lists the Pods controlled by the observed workload, with API group, kind, name and UID matched throughout controller ownership. Names are sorted and capped at 50; `podNamesTruncated` marks the cap, and `pods` counts the full set. Scope a follow-up `query_prometheus` to the listed names and namespace (`pod=~'^(a|b)$'`); a prefix such as `pod=~'api-.*'` can include sibling workloads.

When a pending Pod's selector or node affinity matches a Ready Karpenter NodePool, `diagnose` aligns `startupBlockers` and `relatedIssues` to the pool's provisioning status and adds `capacityProvisioning` (`targetPools`, per-pool `pools` failure counts and reasons containing only target pools with observed failures in the trailing 30-minute activity window — omitted when zero failures are observed or history is unavailable — with `reasons[]` carrying `{reason, count}` failure-observation counts per pool, up to 8 bounded `recentEvents` with `recentEventsTruncated` when more exist, string enum `historyUnavailable` set to `"timeline_unavailable"` or `"timeline_query_failed"` when timeline history cannot be read, and boolean `historyTruncated` when timeline history is bounded). When a pending Pod explicitly pins an existing Karpenter NodePool that is `NotReady` or requires permanent taint tolerations the Pod lacks, `diagnose` surfaces that causal diagnosis in `startupBlockers` and `relatedIssues` without attaching launch-failure history in `capacityProvisioning`. The scheduler doesn't retry a Pod right away when a node it can't use joins or when a node leaves, so when its verdict includes tainted or cordoned nodes, the pinned-pool diagnosis judges the pool against the nodes the cluster has now, not the count in the verdict: it applies only while no node carries the pool's label and no node is still registering with Karpenter without a pool label. The "0/N nodes available" in the message is the scheduler's count at its last attempt. Pinned-pool diagnoses require permission to list Karpenter `NodePools` (plus `Nodes` when live node inventory is checked to rule out cordoned or tainted target nodes); launch-history evidence additionally requires listing `NodeClaims` and cluster `Events` as applicable. Callers lacking the required reads see degraded blockers without leaking unread pool or launch-failure data.

When the scheduler names an untolerated taint, the blocker's `cause` compares it with the Pod's tolerations, for example "Blocking taint nvidia.com/gpu=present:NoSchedule. This Pod has no toleration for it." Older schedulers name the taint's key and value; newer ones say only "untolerated taint(s)", so the taints come from the cached nodes the Pod targets through its nodeSelector and required node affinity, leaving out node lifecycle taints. The effect comes from those nodes (`NoSchedule` or `NoExecute`; `PreferNoSchedule` never blocks) and is left out when they disagree or none is cached; a taint the scheduler names that only nodes the Pod doesn't target carry is not named. A taint a health monitor put on the node to quarantine it says so instead, and the action then never suggests tolerating or removing it (see [Health monitor faults](nodes.md#health-monitor-faults)). A target node NVSentinel cordoned is named in the `cause` too, and the action advises against uncordoning it until its fault is fixed; a caller who can't list Nodes gets neither. At most three taints are named. Issues carries the same text as its `cause`. When a Karpenter NodePool diagnosis applies instead (the provisioning status above, or a single NodePool the Pod pins that is NotReady or declares a taint the Pod doesn't tolerate), its cause replaces this one. A caller who can't list NodePools then gets the taints the scheduler named for the provisioning status, and no cause for a pinned NodePool. A caller who can't list Nodes gets only the taints the scheduler named, without their effect; when it names none, there is no `cause`, and the action says Radar can't tell which taint blocks the Pod and to ask someone who can see the nodes before adding a toleration.

When no node satisfies a pending Pod's nodeSelector or required node affinity, the blocker's `message` names the label and what the cached nodes carry instead, for example "no node has tier=gpu — 2 node(s) carry tier: [batch, web]". A caller who can't list Nodes gets the scheduler's own verdict and count ("2 node(s) node affinity/selector mismatch (0/2 nodes available)") and advice based only on that, in Issues, the Pod's detail, Home and `diagnose` alike. The same caller doesn't get the disk compatibility `cause` of a failed volume attach when Radar read the machine type from the Node rather than from the event.

At Detail level (`get_resource`, `diagnose`), a Pod's spec and pod templates keep `tolerations`, `nodeName`, `priorityClassName`, and `schedulerName` unless it is `default-scheduler`. The two tolerations Kubernetes adds to every Pod (`node.kubernetes.io/not-ready` and `node.kubernetes.io/unreachable`, `Exists`, `NoExecute`, 300 seconds) are dropped from a Pod only on an exact match; a pod template keeps them, since only someone declaring them puts them there. Compact level strips all four fields. Other kinds keep fields with these names, such as a Kueue ResourceFlavor's `tolerations` or a Kueue Workload's `priorityClassName`.

For Pod, Deployment, StatefulSet, DaemonSet and Argo Rollout targets, `metrics` is a vitals snapshot captured inside the same call: `cpu` (cores, 5m rate), `memory` (working-set bytes) and `restarts` (counter increase over the trailing 1h, rounded per pod) summed over those pods across `since` (default 1h) at a step that yields at most 60 points per series and keeps the samples within an 8 KiB budget, with sample values rounded to four significant digits. The selected names come from the Pods the observed workload controls at collection time. Names no longer in that set are excluded, but earlier incarnations with the same name can contribute samples within the window; a set larger than 50 is cut to the first 50 by name with `partial: true` and `omittedPods`. The field is omitted when no Prometheus is configured, the workload controls no pods, or the caller cannot `get` the diagnosed resource; when the availability probe does not answer within the 3 s budget the field is present with `error` saying so, rather than vanishing as if no Prometheus existed. Radar starts discovery again in the background when a Prometheus is installed or its connection is lost (see [Metrics charts show "Prometheus not connected"](in-cluster.md#metrics-charts-show-prometheus-not-connected)), so a diagnose that comes after the new backend is ready normally finds it already connected instead of spending its budget on discovery. When Prometheus is configured but unreachable, the branch exceeds its 3 s budget, or the whole field (queries included) exceeds a 24 KiB backstop, `series` is empty and `error` says why; when one category's query fails, that category is left out and named in `error` while the others stand. A category the store answered only in part (a partial response or a warning, such as a shard that did not answer) is kept with `incomplete: true` and an `incompleteNote` repeating what the store reported, because its values may be understated. A workload whose pods the cluster cache cannot establish — a denied lister, an informer still filling, a namespace it does not watch — is reported as an error rather than charted as empty. In a metrics store that may hold several clusters, the queries are kept to this cluster's series and the field carries `clusterScope` (`state`, `labels`, `note`); when Radar can't tell which series are this cluster's, `series` is empty and `error` starts with `metrics withheld:` followed by the reason, rather than charting other clusters' Pods. Each entry carries the PromQL that produced it (`query`), so an empty `series` with no `error` means the window holds no samples, not that nothing was asked. Flat stretches are compressed: the interior of an evenly spaced run of equal values is dropped, keeping the point that opens it and the point that closes it, so an hour of a workload sitting still costs two points rather than sixty. `observedSamples` reports how many points Prometheus actually returned for that category before compression — a two-point series with `observedSamples: 56` is an hour of agreeing samples, one with `observedSamples: 2` is two lonely ones, and the window and step cannot tell them apart on their own because a range query returns nothing for an evaluation with no data. Values are compared after rounding, so movement too small to reach four significant digits is treated as flat; a run is only compressed when its samples are evenly spaced, so a gap in the series survives. The window ends at collection time and is not a shared observation time for the other sources.

Collecting vitals costs one Prometheus round trip on every `diagnose` of a pod-backed workload, plus the cluster check's probes when its cached answer has expired, all inside the same 3s budget, and that wait is the call's critical path: against a healthy backend a diagnose without vitals returns in roughly 130ms and one with them in roughly 650ms, because nothing else `diagnose` does takes long enough to hide it. The queries for the three categories run concurrently with each other and with the rest of the bundle, and the branch is bounded by its own 3s budget, so a slow or unreachable Prometheus delays `diagnose` but never fails it. They are collected by default because an agent that has to ask for resource data can silently never ask, which makes a healthy verdict reached without looking indistinguishable from one where the numbers were fine. If that trade stops being worth it, the whole branch is behind one switch (`DiagnoseMetricsEnabled` in `internal/mcp`): turning it off omits the field and leaves the rest of the bundle and `query_prometheus` untouched, so the data stays reachable on request.

`expectedPreviousLogAbsences` requires container status consistent with no previous instance and either an empty successful read or the specific previous-instance-not-found response. Permission failures, missing pods, unavailable servers, and interrupted reads remain collection errors.

One call combines cached Kubernetes resource state, historical events/changes, and live log requests. Its completion time records when the call finished, not a shared observation time or freshness guarantee for those sources. Event/change timestamps retain their source-specific meaning.

These public MCP fields are available to consumers running the updated Radar server. The investigation contract that turns them into Findings — the prompt suite, the verdict, its parser and the citation binder — lives in `pkg/investigation` and is shared by the OSS engine and Radar Hub; each product supplies its own evidence issuance, run orchestration and store, and declares on its `/agents` entry whether it performs Apply (`apply`) and the verification turn after it (`verification`).

The investigation's final JSON also carries the agent's case: `evidence` (up to 8 items of `ref`, `role`, optional one-sentence `claim` — required for `benign`, `demoted` and `rules_out` — and optional `subject`) and `ruled_out` (up to 5 hypotheses pointing at an evidence item by index). The server binds each item's ref against the run's retained ledger exactly like `root_cause_evidence_refs`: a ref from the current turn must match the exact private-transport payload; a ref from an earlier turn of the same run is accepted on the persisted `radarEvidence` flag its own validator wrote, so a revised assessment can keep resting on a result it can no longer re-read. A failing item is dropped on its own as `unlinked`, and binding runs for every assessment, healthy and inconclusive included. The server-authored `evidence` / `ruledOut` fields are `omitempty`, so a diagnosis with no bindable case carries neither: consumers must treat both as optional.

**Opening an investigation.** `POST /api/diagnose/runs` opens a run with a resource (`kind`, `group`, `namespace`, `name`), with the engineer's own description of a problem (`question`, at most 2000 characters, plus optional `namespaces` to start in and a `lookBack` of `15m`, `1h`, `6h` or `24h`), or with both. A backend that accepts a question says so with `questions: true` on each agent in `GET /api/agents`; the UI offers question entry only then. A question run is always a new run, never focused onto a live run for the same resource. Its opening turn uses `investigation.QuestionTaskPrompt` (no resource) or `investigation.TargetQuestionPrompt` (with a resource, whose health frame is context for the question rather than its agenda), under `investigation.QuestionSystemPrompt`; follow-ups, verification and explanations are unchanged, and the verdict and story contract below are the same. The namespaces are where the agent starts, not a boundary, and the look-back is relative to when the question was asked; every read stays live. A run that re-runs or narrows an earlier question passes that question's `askedAt` (RFC 3339, within the last 30 days) so its look-back still covers the same incident; the summary echoes `askedAt` when it differs from `createdAt`. A run with a question and no resource is read-only: an apply turn is refused, because a confirmed fix binds its writes to the run's resource — investigate the resource the fix changes, then apply it there. In the safeguarded profile that makes the run read-only end to end; a full-local agent keeps the mutation posture of its own configuration, as for any run.

**The example investigation.** Until someone has an investigation of their own, the investigations panel's empty state and the agent setup step link to a bundled example: a finished run recorded on a test cluster (an Argo CD-managed Deployment whose image was edited outside Git to a tag that does not exist), with its identifying values replaced. It opens at the reserved run id `example` (`/investigations/example`, or `?ai-run=example` in the drawer) and replays from the frontend bundle through the same view as a saved run, so it needs no server, endpoint or agent and renders the same against any Radar a host embeds. It is labelled as a sample and is read-only: no follow-up, Apply, status check, explanation, re-run, copy or continue-in-agent, and its evidence cards do not open resources, because those resources are not in the viewer's cluster. The transcript lives in `web/src/components/diagnose/exampleInvestigation.events.json`; its test rejects the values it was recorded with and checks that every citation still lands on a card.

**The story contract.** The last fenced `json` block in the reply that carries a verdict field (`summary`, `root_cause`, `healthy`, `inconclusive`, `steps`, `evidence` or `remediation`) is the verdict and a divider, so a patch or spec quoted in a `json` fence inside the story is never mistaken for it: prose after it is the story (`report`), prose before it the agent's evidence ledger (`notes`, kept in Activity and never shown in Findings); a reply with nothing after the block keeps the older shape, where the prose before it is the story. A block that fails to parse only because quotes inside a string value were left unescaped (`"the "api" Service"`) is repaired once, escaping quotes inside a value that pair the way quotes do in prose (an opening one with text right after it and no letter, digit or JSON punctuation before it, a closing one with text right before it and no letter or digit after it), so a missing comma between entries, or a quote beside a JSON comma or colon, is refused rather than merged; the repair counts only when the result parses and carries a verdict field, so any other malformed block still yields no verdict. The story may place a Radar result with `[[radar:evidence=N]]` alone on a line — N is the 0-based index into `evidence` — or mention it inline, which places the card under that paragraph when no own-line marker places it and otherwise references the placed card (with an arrow saying where it is); `[[radar:evidence=N|compact]]` places the card with its header and role label, without the agent's note; log cards also retain the last two selected log lines, and metrics cards their chart, folded unless it is the cause or the symptom. Each evidence item may carry a `gap`: the agent's own statement of what that result does not cover, rendered under its note. Only a result that returned data can be cited: a call that errored, was denied, or was truncated leaves its item `unlinked`. An inline mention past the placement cap renders as a chip that reveals the card under Captured results. Findings renders the placed result's card at that position from Radar's own record; the agent never authors a card. A marker inside a code span (which may run across lines within a paragraph), a code block, an indented code line or a blockquote is literal text. The ledger's own form, `[[radar:evidence-ref=ev_…]]`, is not a placement: the parser rewrites one that names a cited item to its index, strips any marker from `summary` and `root_cause`, and the renderer shows an unresolvable one as a citation Radar cannot identify rather than as text. At most 6 results are placed; later placements become references; a marker Radar cannot resolve renders a visible note at the sentence rather than vanishing, naming why: "unknown citation" (no such item), "unverified" (the server could not bind its ref) or "unclear citation" (bound, but it matches no single result), with the full reason on hover. A cited call Radar has no card for is not a failure: its sentence links to the raw result in Activity by name ("Search results in Activity"). The caps are the shape of the page and nothing else: at most 8 evidence items, 5 ruled-out hypotheses, 6 steps, 3 unresolved items and 3 root-cause refs, with a 180-rune headline cut at a sentence boundary; no other text is ever cut; a steps, unresolved or ruled-out list that ran past its cap reports the valid entries it lost in `omittedEntries`, evidence losses stay in `unlinkedEvidence`, and more than three root-cause refs still invalidate that set. The verdict adds `summary` (the one-sentence takeaway, ≤ 180 runes, clamped at a sentence boundary; `root_cause` is the two-or-three-sentence paragraph under it), `certainty` (`established` | `likely` | `suspected`, rendered as the agent's word, never a Radar mark), `unresolved` (≤ 3 items, listed under *Still open*, followed by any read Radar could not complete and, on a healthy verdict, each adverse Radar card the agent explained with its note; Radar's routine limits — a capped sample, or history that starts only when Radar started watching or after it evicted older events — sit folded beneath it on one muted *Radar's coverage* line and travel at the end of the channel copy; an adverse card the verdict never addressed, or one the agent calls a cause or symptom, keeps a small amber notice naming it, right under the answer for an unaddressed card and above the answer for a contradicting one; every other caveat stays on the claim it bounds — the gap line under the cause card, the precondition on a step — or inside Captured results), typed `steps` (`text`, `kind` of `mitigate` | `verify` | `investigate`, optional `precondition`; when present the server derives `remediation` from them so one list feeds Apply and `recommended_index`, which may only name a `mitigate` step), and on follow-up turns `revises_assessment`, which the server keeps only on a complete verdict (`summary` plus a root cause, healthy or inconclusive). Findings shows the newest assessment turn — initial, verification, or a question whose verdict revised it — and nothing else; Activity keeps every earlier assessment complete. A run's list entry follows the same rule: `preview` is that assessment's one line and `assessedAt` is when it finished, never an answer or an apply, so a resource's Investigate button can show its newest assessment from the last seven days on the cluster in use (local agents only). With typed steps present, `inconclusive` is cleared only by a non-empty `root_cause` (a mitigation never establishes a cause). No role can hide, collapse, or recolor a card, and a claim that cannot be pinned to exactly one observation shows beside its source under Captured results ("Notes without a card") instead. A subject may omit `name` to cite a listing for what it does not contain (kind and namespace name the listing; uniqueness still decides placement); a subject that names an entry binds to the listing whether or not it holds the entry, and the story card then shows that row inline, or says the entry is not in the listing, or that the name matches several entries. `observation: "resource"` names anything a call returned about a resource: a single resource, a listing, a ranking or posture card, a Helm release, a permissions check or a neighborhood; the stream-shaped kinds (`logs`, `events`, `changes`, `metrics`, `alerts`, `issue`) keep their own word so one word still picks one observation of a diagnose bundle. A receipt is not a kind of its own but what a call of any kind returned when it found nothing (a metric search, a scan with nothing about the target), so a call whose only observation is a receipt is not held to the word; what the subject names still has to match. A subject's `stream` is `current` or `previous` (a container's log streams); any other word there does not cost the citation: one of the evidence words below becomes the `observation` when the agent gave none, and anything else is dropped. `observation` is one of `resource`, `logs`, `events`, `changes`, `metrics` (or `metrics:cpu` / `metrics:memory` / `metrics:restarts` for a diagnose bundle's charts), `alerts` (with `name` as the rule's name, since one rules result holds several rules) or `issue` (`issues` is accepted as an alias); any other word leaves the item unplaced. A placed metrics card shows its chart inline, whatever its role or compact marker: full height as the cause or the symptom, short for any other role. The chart folds behind the card's chevron; it starts open unless the agent placed it compact, and a cause or symptom chart starts open either way, so a role can keep a chart open but never fold it. A folded chart's header carries one line of what it shows: first to last value with any low or peak between them, or the range across several series, and whether samples are missing. A reference that jumps to a folded chart opens it. Only the story's collapsed preview leaves the chart out. Only results Radar projects into cards can be placed (`diagnose`, `get_resource`, non-empty `list_resources`, `list_namespaces`, `list_helm_releases`, `list_packages` and `search`, `get_events`, `get_pod_logs`, `get_workload_logs`, `get_changes`, `get_neighborhood`, `get_topology`, `get_helm_release` with its hooks, revision history and user values, `get_subject_permissions` with its effective rules, `get_prometheus_rules`, `query_prometheus`, `discover_metrics` as a receipt, `issues`, `top_resources` as a ranking with the workload's own row marked, and `get_cluster_audit` or `get_cluster_upgrade_readiness` as a posture card holding only the findings about the investigated resource or its relations, a scan with none becoming a receipt); an empty listing or `get_cluster_overview` can be cited but has no card, so its sentence links to the raw result instead. A placed ranking or posture card shows the rows about the workload inline. Subject matching forgives two agent slips that name no other object: a built-in API group on a core kind (`apps` on a Pod) and a named entry on a listing (a specific ConfigMap cited against the ConfigMaps of a namespace, or a package named by the kind the agent knows it as when the listing holds that name); a vendor group on a core kind (a Knative Service) still names a different object. A metrics chart of the target that covers exactly one of the target's established pods is also that Pod's chart, so a subject naming the Pod places on it: an agent-run `query_prometheus` when every selector names exactly that Pod, and a diagnose bundle's chart (picked by its `metrics:<category>`) when the diagnose call that drew it summed exactly one pod and listed it. A chart over several pods never places a citation of one of them. A question the agent answered with `revises_assessment: false` does not make the assessment "earlier": its reads join Captured results without demoting the headline or the steps. A backend that sends no `summary` and no placement markers renders in the previous shape.

Captured Crossplane resource cards keep declared pause as neutral context and retain the raw `Synced=False/ReconcilePaused` value. Corroborated pause alone does not make the card adverse; independent errors remain adverse. A visible explanation scopes the pause to that resource’s reconciler and describes readiness/errors as last reported. This presentation uses the captured resource, not live replacement data or agent-authored claims.

## Usage freshness

`top_resources` and `GET /api/metrics/top/resources` can return cached CPU
and memory readings through a metrics API outage. `metricsAvailable` means
there is usage data, even when it is old. Check `usageFreshness` before
treating it as current.

- `lastPoll` describes the last completed Pod metrics poll for Pods and
  workloads, or the Node metrics poll for Nodes. A named namespace gets
  its own Pod poll status. Without a namespace, that status covers only
  the namespaces Radar collects.
- `failed` and `partial` include a `warning`. Partial means some namespace
  lists failed. If another namespace succeeds, Radar's usual cleanup still
  drops readings missing for more than five minutes. `succeeded` says the
  API answered, even if it returned old data or omitted objects. `unknown`
  means the last poll skipped this scope or no poll has completed.
- `agesCover: "returned rows only"` limits both ages to the displayed usage,
  including every contribution to a workload total. `oldestSampleAgeSeconds`
  is the age of the oldest known metrics API timestamp by Radar's clock.
  `unknownSampleTime: true` means at least one returned reading has a
  timestamp missing, invalid or ahead of Radar at collection. A detected
  clock rollback can also make the sample age unknown. `oldestPollAgeSeconds` measures from
  the earliest Radar poll that supplied those readings. Radar normally polls
  every 30 seconds.
- Ages are whole seconds at response time. Missing ages are unknown, never
  zero. `usageFreshness` is absent on access denial or without poll or timing
  evidence. None of these fields qualify requests, limits or Pod counts.

## Cost and rightsizing evidence limits

### `recommendationReason` — why a row carries no recommendation

`get_rightsizing` rows may set `recommendedRequest: null`. The accompanying `recommendationReason` says why, and two of the values mean Radar **deliberately declined** to recommend rather than lacking the evidence to try. Reporting those as "no recommendation available" loses the reasoning that produced them:

| Reason | Meaning |
|--------|---------|
| `hpa_managed` | An HPA manages this resource. Review its target before changing the request — the two controls interact. |
| `oom_evidence` | A lower memory request is **withheld** because the container has OOM evidence in the window. Cutting it is the wrong move even though usage looks low. |
| `oom_evidence_unavailable` | Radar could not verify recent OOM history, so it withheld a memory reduction rather than recommend one blind. |
| `hpa_evidence_unavailable` | Radar could not verify HPA ownership. It withholds reductions and flags proposed increases for review. |
| `recommended_request_exceeds_limit` | The evidence-based request would exceed the container's current limit; the limit is the thing to review first. |
| `requests_exceed_pod_limit` | The pod has a pod-level limit (`spec.resources.limits`) and no pod-level request, so its request is the sum of its containers' requests. Applying this increase together with the other containers' requests and the workload's other suggested increases would exceed that limit, which the API server rejects, so the suggestion is withheld and `limitConflict` is set. Each withheld increase may fit on its own; decide how to split the pod limit between containers, or raise it. |
| `request_within_fit_range` | Keep the current request. Radar considers a reduction when the unrounded target is at least 30% below the current request, and an increase when measured demand plus headroom exceeds the current request. The minimum request alone never raises a positive existing request. The rounded recommendation must still move in that direction. |
| `insufficient_history` | Fewer than six hours of samples. Not a verdict of correctly sized. |
| `cluster_scope_withheld` | Radar couldn't keep the metrics store's series to this cluster (it may hold several clusters, a metric lacks this cluster's label, or the check couldn't run), so no workload was measured. `clusterScope.note` on the response says why and what to do. Not a verdict of correctly sized. |
| `pod_level_request` | The pod sets a fixed pod-level request for this resource (`spec.resources`, Kubernetes 1.34+), shown as `podLevelRequest`. The scheduler reserves that value instead of the containers' requests, so Radar suggests no per-container request and does not size the pod-level one. The row has `fit: pod_level_request` and `needsManualReview` with that review reason. Only an explicit pod-level request counts: with a pod-level limit alone, Kubernetes defaults the request to the limit only while no container sets one, so container requests still decide the reservation and are sized as usual. |

`reductionLimited: true` marks a different case: a recommendation exists, but it is a conservative step toward the demand-based target rather than the target itself. Those rows — and only those — also carry `demandTarget: {value, basis}`, the end state the step is heading toward, with `basis` naming how it was derived (`7d Max x 1.15` for memory, `7d P95 x 1.15` for CPU, or the minimum request). `demandTarget` explains the calculation. If `needsManualReview=true`, resolve `reviewReasons` before considering the bounded step in `recommendedRequest`. A CPU limit with missing throttle data caps a cut at half the current request, the same step used for observed throttling. Measured throttling can additionally require manual review. After a change, observe a full window and re-check. A memory target comes from the 7-day max, so a monthly or batch peak outside the window is invisible to it. The engine computes a target before its HPA, OOM and limit checks run, so a withheld row has one internally; it is never emitted there, because it would fill the `null` those checks left on purpose. `observedStatistic` names what `observed` is (`P95` for CPU, `Max` for memory). `bursty` and `p99Usage` qualify CPU rows whose P99 ran far above the P95 the recommendation is built on.

### `managedBy` — source hints for request changes

Rightsizing's `managedBy: {tool, kind, group, namespace, name, signal}` is a separate metadata-based source hint, not the [list/search inspection lead](#managedby--the-top-controller). It reports a controller ownerReference, Sveltos/Flux/Argo CD/Helm metadata, or `addon-manager` in `Reconcile` mode (`EnsureExists` only recreates deleted objects). Inspect that source before changing requests: reconciliation or a later upgrade may overwrite a live patch. `signal` names the evidence; copied labels and retained annotations do not prove current reconciliation.

A missing `managedBy` does **not** mean the workload is unmanaged. Argo CD's default tracking label is also every Helm chart's `app.kubernetes.io/instance`, and Terraform or `kubectl apply` leave nothing distinguishable.

### `vpas` and `vpaTarget`: the VerticalPodAutoscaler's opinion

A workload that a VerticalPodAutoscaler targets carries `vpas: [{name, updateMode, canSetPodRequests}]`. When there is exactly one, each row of a container it recommends for also has `vpaTarget`, the VPA's own target in the units of `observed`. It is a second opinion built from different history and percentiles: it never changes `recommendedRequest`, the classification or the ranking.

- `canSetPodRequests: true` means the update mode is anything but `Off`; `updateMode` is absent when the VPA doesn't set one, and the controller's default also updates Pods. Pods can then run with other requests than the workload declares, so check the VPA before changing the workload. It describes the VPA, not each container: a container policy can still leave one out.
- Several entries in `vpas` conflict with each other, so no `vpaTarget` is picked.
- One entry and no `vpaTarget` means the VPA recommends nothing for that container or resource.
- `vpaGap: {code, action}` means Radar couldn't read VPAs in the workload's namespace; the codes are the ones [resource reads](#resource-reads-coverage-and-errors) use. Without it, a missing `vpas` means no VPA targets the workload.

VPAs are read when the tool answers, with the caller's own `list` access, so they can be newer than a retained scan's `evaluatedAt`.

### `efficiencyPercent` is not request headroom

`get_cost` emits `efficiencyPercent` on namespace and workload rows and `efficiencyPercent` on summary totals. The denominator is **cost allocation, which is the greater of requested and observed** usage — not the request. Two consequences that the numbers alone do not reveal:

- The value is capped at 100 and can never exceed it. A container consuming well above its request reads as ~100%, which is not the same as correctly sized.
- A low value is not by itself a defect and not recoverable money. Bursty workloads, P95-sized requests and HPA headroom all produce low ratios by design.

It answers "how much of what this is costing me is being used", not "how much can I cut". Use `get_rightsizing` for the second question — it applies the OOM and HPA gating above, which a ratio cannot.

`usageUnavailable: true` on a row means the usage evidence behind it is missing or incomplete — the usage query failed, the cost source reported no usage for the row. `efficiencyPercent` is then `null` rather than a number, and `unusedRequestHourlyCost` is not reported. That is distinct from measuring efficiency as zero, which a row using nothing genuinely does and which is emitted as `0`.

### What `hourlyCost` contains, and the two kinds of idle

`view=summary` totals report idle as two figures, because they are recovered by different actions:

- **`unallocatedHourlyCost`** — node compute capacity no workload requested or used. It comes back only when nodes are removed.
- **`unusedRequestHourlyCost`** — capacity requested but not used. It comes back only after rightsizing frees enough requests for a node to be removed.

The two do not overlap. Rows carry `unusedRequestHourlyCost` only; unrequested node capacity belongs to the cluster, so `unallocatedHourlyCost` is `null` on a namespace-scoped or RBAC-narrowed summary, and also when the source did not measure it or GPU spend on the nodes keeps it from being separated — never `0`, which would claim the nodes are fully packed. `unusedRequestHourlyCost` is likewise absent when no namespace has usage evidence, and it covers CPU and memory requests only — idle GPUs are not in it.

`allocatedHourlyCost` always sums the namespace allocations; `allocatedMonthlyProjection` projects that rate over 730 hours. `nodeHourlyCost` independently measures node capacity, with `nodeMonthlyProjection` on the same basis. Node figures are explicit `null` when unmeasured, including namespace-scoped summaries and Kubecost summaries (which do not query node assets). Never add allocation and node totals together: node capacity already contains unallocated capacity. Their component coverage differs, so allocation can exceed node cost. OpenCost allocations include CPU, memory and storage, but not GPU or network.

Workload-view totals carry allocation fields; node-view totals carry node fields. Monthly projections use the same 730-hour convention as the Costs UI. Component names such as `cpuHourlyCost` and `unusedRequestHourlyCost` explicitly identify hourly rates.

### Node rows carry no CPU/memory split

`view=nodes` accepts an optional exact `name` selector. Selection happens before the limit; totals and `nodesNotInCluster` cover only the selected rows. No match returns `reason: node_not_found`. It returns `hourlyCost`, `instanceType` and `region`, and deliberately **omits** per-node CPU and memory components. The OpenCost path derives them from `node_cpu_hourly_cost` / `node_ram_hourly_cost`, which are per-vCPU-hour and per-GiB-hour **unit prices**, while Kubecost reports whole-node **totals** — one field name for two different quantities. Use `hourlyCost` with `instanceType` to compare nodes.

Rows also carry `pool: {name, source}` and `capacityType` (`spot`, `preemptible`, `on-demand`, `reserved`) from node labels, resolved with the same pool rule as the Capacity views. Each is omitted when unknown: a missing spot label only means on-demand on GKE and AKS pool nodes, EKS managed node groups and Karpenter, which label every node's capacity type. `on-demand` is not list price — committed-use and savings-plan discounts are not visible. `nodesNotInCluster` counts nodes the cost source still reports that the cluster no longer has; their rows carry neither field. Each row is a node's rate while it ran, and totals sum every row, so after node churn inside the window they overstate the current run rate. Whether a pool can shrink (autoscaler limits) is not in this response.

### Fleet scan lifecycle

Namespace and cluster rightsizing runs continue in memory after a request ends. Each run has a three-minute ceiling, with 30-second budgets for individual metrics queries. `scanStatus=running` means the rows, counts, and rankings are provisional; follow `nextCall` after `pollAfterSeconds`. Requests wait at most 20 seconds for progress. `finished` means the scan stopped working, while `state` still distinguishes complete, partial, and unavailable evidence. `timed_out` and `cancelled` retain available results.

A normal call reuses the latest matching scan, retained for up to 15 minutes. Use `scan_id` with the same scope and namespaces to inspect an exact snapshot or change presentation filters without querying Prometheus again. After changing workload requests, omit `scan_id` and set `refresh=true` to start fresh. IDs are scoped to the caller and cluster; restart, expiry, or a cluster/backend change requires a new scan. There are at most two active scans, with no queue or automatic retry. Workload scope stays synchronous.

### How scan scopes rank workloads

`scope=namespace` and `scope=cluster` apply the Rightsizing screen's ordering rule, at a coarser grain — the screen ranks each **container** as its own entry while these scopes return **workloads**, so a workload's containers are summed here and the top-N can legitimately differ from the screen's. Both surfaces retain known actionable evidence when another resource lacks data; missing evidence yields `need_data` only when no actionable classification can be established from the available evidence. The rule is:

1. **Reliability priority** — evidenced OOM signals, limit conflicts, and throttled reductions first; then actionable increases and observed shortages with a proposed increase requiring review, ordinary `reduction`, routine `review` (burstiness-only, HPA-only, or scaled-to-zero), `need_data`, and `in_range`. Retained risk history does not promote scaled-to-zero workloads. Priority is computed before response limits; classification/filter values remain unchanged.
2. **`requestDelta`** — the replica-weighted absolute request change (`{cpu, memory}`, formatted quantities such as `-2250m`), normalized so a CPU change and a memory change are comparable.
3. Namespace, kind and name, so repeated scans return a stable order.

The `guaranteed_qos` review reason means Radar observed a Guaranteed Pod. The proposed request needs review because changing it can affect that Pod’s QoS class.

Only actionable rows contribute to request impact. A guarded proposal keeps its measured demand and review reasons. For example, an increase with unknown autoscaler status can rank alongside actionable increases while contributing zero to the delta and remaining in the review class. Unevidenced rows also contribute no delta. Missing evidence for one resource does not hide a known increase or review signal on another resource in the same container. Classification uses evidenced rows; `need_data` applies when none is evidenced, or when the evidenced rows are in range but other rows cannot be judged. Missing CPU/memory delta fields mean zero net change or no eligible evidence; inspect rows to distinguish these. Ranking by the largest *proportional* change instead would put an unrequested 64Mi sidecar above the workload wasting two cores.

`classificationCounts` reports all five classes (`reduction`, `increase`, `review`, `need_data`, `in_range`), including zero counts, across evaluated workloads before classification/row filtering and limits. It excludes workloads not evaluated, so partial scans are not whole-cluster counts; evaluated workloads can still lack evidence. Counts expose every class even when higher-priority entries fill the returned list. Use the `classification` filter to inspect those classes.

`totalWorkloads` is always present on available scans, including zero. It counts workloads matching the selection before the limit; `coverage.workloadsEvaluated` describes the whole scan. Use `classification=reduction|increase|review|need_data|in_range` to select a class before truncation. A classification filter returns every row of matching workloads, while scan effort and coverage stay unchanged.

### Rows that are never omitted

`include_all=true` returns balanced and unevidenced rows too. Workload scope always returns all rows. `evaluatedAt` is evaluation time, not source freshness; workload and scan responses use the same field. Row statistics are `sampleCoverage` (fraction), `p99Usage` (CPU P99), and `throttlePercent` (numeric percentage). `liveInventoryUnavailable` on a workload means current pod OOM status is unknown, even if its rows lack `currentPodOOM`. Workload failure reasons use stable codes: `queries_failed`, `partial_data` (the store answered only partially), `cluster_scope_withheld`, `no_usage_samples`, `no_owner_samples`, `pod_inventory_unreadable`, and `no_containers`. Workload and scan responses carry `clusterScope` (`state`, `labels`, `note`) when Radar checked which cluster the series belong to.

By default a scan returns only `oversized`, `under_requested` and `missing_request` rows and reports the rest in `omitted`. Five exceptions:

- **`scope=workload` returns every row.** The caller named one workload; a handful of rows is the whole answer.
- **A `scaledToZero` workload returns every row.** Unless its evidence is missing (`need_data`), it classifies as `review` — its 7-day history may not describe the next scale-up — and the Rightsizing page lists it among the actions. A DaemonSet with zero desired pods, once its controller has observed its current spec, matches no node right now, so scans skip it, count it in `coverage.daemonSetsWithoutNodes` and name it in `skippedDaemonSets` (first 50, `skippedDaemonSetsTruncated` beyond that); a node pool scaled to zero still has history for it, which `scope=workload` reads as a `scaledToZero` workload. A zero the controller has not yet re-observed (a new DaemonSet, or a changed selector) is scanned instead, as a `scaledToZero` workload. A namespace holding only such DaemonSets is never reported in `namespacesWithoutWorkloads`, and a scope holding nothing else answers `reason: only_daemonsets_without_nodes` rather than `no_workloads`.
- **A returned container keeps its unevidenced rows.** The missing row explains the partial state beside any valid recommendation on the other resource. On scans such a row's `queryError` names the warning code carrying the real error, and `omitted.queryError` counts only the rows still hidden. Known increase/review signals still contribute to the workload classification.
- **A `pod_level_request` row is always returned.** The pod's reservation is a pod-level request Radar does not size, so the workload classifies as `review` rather than looking correctly sized.
- **A row carrying `currentPodOOM`, `windowOomEvidence`, `limitConflict`, significant throttling (≥10%), or an HPA is always returned**, whatever its `fit`. `fit` is settled from the request alone, so the classic OOM shape — request fine, **limit** too low — classifies as `balanced`. A new or frequently crashing Pod can also report an OOM before there are enough usage samples for a sizing decision. The scan returns this row with its evidence and zero actionable delta.

`oomEvidenceAvailable` is emitted on **memory rows only**. It never gates a CPU recommendation, and a literal `false` there would read as an evidence gap. `throttleAvailable` is its CPU counterpart: on CPU rows only, and `false` means throttling was not measured — not that the container is unthrottled.

When a recent container exit has no reliable cause, Radar withholds memory reductions for that container. Check the Pod’s current and last termination state and its events. A generic exit 137 or SIGKILL does not by itself establish an OOM. A verified OOM produces its own review reason.

### `state: partial` always names its cause

A partial response carries a `reason`, and `guidance` names the causes that are actually present rather than listing every field that could explain one. Causes:

| Reason | Cause |
|--------|-------|
| `row_evidence_incomplete` | Rows have insufficient usage history, failed queries, or a proposal blocked or qualified by missing HPA, OOM, QoS, CPU peak or coverage evidence. Cluster coverage is complete. |
| `requested_namespaces_excluded` | A `namespaces` list included names that were not scanned. `excludedNamespaces` lists each with `access_denied`, `outside_namespace_pin`, or `not_cached` (Radar's informer cache does not hold that namespace); report only `effectiveNamespaces`. |
| `namespace_scope_limited` | The scan reached only the namespaces in `effectiveNamespaces` — scope was resolved from this identity's per-namespace access rather than a cluster-wide grant, or radar is pinned with `--namespace-scope`. `remediation` says which. |
| `limited_scope_no_workloads` | No workloads found, and the scan did not cover everything requested. An empty result here is **not** evidence the cluster has no workloads. |

`coverage.partiallyCachedKinds` — kinds whose informer covers only some namespaces — can be the **only** reason a scan is partial, and does **not** mean the kind is unreadable. It is counted separately from `restrictedKinds` and `unavailableKinds`: only those two decide whether every kind is genuinely unreadable (`state: unavailable`, `reason: workload_kinds_unavailable`).

`remediation` accompanies the reason on **every** state, not just `unavailable`.

### The `--namespace-scope` pin is not an access denial

A pin and an RBAC restriction produce the same namespace list. A request the pin excludes returns `reason: outside_namespace_pin` and a `remediation` naming the flag — never `access_denied`, which would tell a cluster-admin their permissions are the problem. That applies to namespaces the caller can see; one they can't is `access_denied` whether or not Radar is pinned to it, so guessing names can't find the pin.

### Trend responses are pre-summarized

Raw `dataPoints` are omitted by default to keep responses small. Pass `include_points=true` with `view=trend` to include them. The default response includes this retry hint; summaries are identical either way.

`view=trend` returns each series with `startHourlyCost`, `endHourlyCost` and `changePercent`, plus `trendTotal` summed across series per timestamp. `trendTotal.from`/`to` are the first and last sample timestamps (RFC3339), possibly shorter than the requested range; `sampleCount` counts timestamps. Rates are hourly, not cumulative spend. `changePercent` is explicitly null for zero starting cost or a single sample. Trend has no monthly projection. Both the total and each series also carry `minHourlyCost`, `peakHourlyCost`, and `peakAt` (the earliest timestamp when the peak repeats). These describe observed samples, not interpolated values or peaks between samples; a series without samples omits these fields. The total peak comes from summed costs at each timestamp, not the sum of each namespace's separate peak. A small endpoint change can conceal an excursion: compare the minimum and peak, then request raw points to inspect the shape. Raw points retain the same namespace aggregation; they do not expand the remainder into individual namespaces.

Only the highest-spending namespaces get individual `type: namespace` series, each with `namespace`. The remainder is a `type: remainder` series with no namespace, distinct from a real namespace named `other`. `seriesCapped: true` reports aggregation; `truncated` is reserved for row-list limits. `namespaceCount` is the full scope's count, and `trendTotal` includes every namespace.

`trendTotal.basis` is `cpu_memory_allocation` for OpenCost via Prometheus (compare `endHourlyCost` with summary `allocatedHourlyCost` minus storage) or `namespace_allocation` for Kubecost (all allocated components, idle excluded). Differences can also come from window alignment.

`effectiveNamespaces` identifies the namespaces actually covered when scope is narrowed. Rightsizing `coverage.successfulBatches` counts batches whose queries all succeeded, not batches attempted.

Both tools return `guidance` as an array of interpretation notes; read notes about missing evidence and scope before reporting a conclusion.

## Resource reads: coverage and errors

Every `list_resources` result says what it covers. A list with no usable
inventory (nothing readable, an oversized result, or a changed connection), and
any `get_resource` failure, is an MCP tool error with a code. Workload and
GitOps `diagnose` root reads apply the same readiness checks. Codes are defined
in `pkg/readreason`, and the coverage types in `pkg/resourceapi`; REST resource
reads and search use the same codes.

### Sveltos delivery

On SveltosCluster, `status` combines readiness and connection. `connection`,
`version` and `issue` appear when reported. `paused` and `pullMode` appear only
when true. ClusterSummary gives `owner` (profile), `target` (cluster), `status`
(delivery) and `issue` (failure or delay). Missing references are unidentified.

On a Profile or ClusterProfile, `status` describes reconciliation. An active
profile can still have failed deliveries. `paused` means the annotation is present.
`strategy` omits the default Continuous mode. `issue` gives a suspension reason
or setup error when reported. Radar skips write conflicts Sveltos is retrying.
`list_resources` groups the profile’s recorded matches by result in
`clusterResults`. An empty object
means no recorded matches. On SveltosClusters and, when Sveltos is installed,
Cluster API Clusters, `profileResults` counts current profiles by result.
`profileResultsPartial: true` means some profiles or results couldn’t be read.
Counts can then miss profiles or include one that no longer matches, and an
empty `profileResults` doesn’t confirm zero matches.
`context=none` skips delivery details on both tools.

`get_resource` returns `resourceContext.sveltos` with profiles on both cluster
kinds, the page state (except on Cluster API Clusters) and up to
25 rows, problems first. Profile `counts` cover all current matches.
`rowsOmitted` counts extra rows, including former matches.

On a DryRun profile, `rows[].preview.report` names a readable ClusterReport
in the target namespace. `preview.plan` keys an entry in `plans` by the reported
actions and object identities. Dry runs prioritize deletes, then failures and conflicts.
`partialSummaries` warns that former matches may be missing. `preview.oldest`
and `newest` span dated object checks, excluding deletes and releases.
`releases` is the controller’s Helm subset of `counts`. In pull mode an Upgrade
can mean a first install. `preview.pullUpgrade` flags upgrades where pull mode
is possible. `preview.previousMode` preserves a previous-mode warning when
the report is inaccessible. Check the row state and counts alongside the
preview state. A failed preview can still contain old actions.
MCP keeps these counts for plans in
the returned rows. REST adds `objects` within a shared 256 KiB budget.
Neither includes report messages or diffs. `preview.state` flags gaps such as
`Empty`, `Partial`, `Failed` or `Unreadable`. Even without a flag, entries can be
missing or predate an edit.

A row’s optional `blockers` lists readable profiles that Sveltos named as
dependencies, dependents holding up cleanup, or conflict holders. Each entry
has a `profile` reference and, when Radar can identify one readable delivery on
that cluster, a `clusterSummary` reference. For a conflict, `object` names a
Helm release or resource that profile holds. An unresolved message stays in
`reason`.

While a limited rollout has clusters waiting, a profile's `rollout` has the
progress and what is blocking it. A row's `rolloutNote` says when its result may
be from the previous version.

On a profile or managed cluster, a row’s `matchReason` explains a named cluster,
set selection, dependency or stale match, and why a former match was dropped.
Radar skips it for a simple label match. `notMatching` lists up to ten clusters or profiles, closest first, with
a `target` and `reason`. `notMatchingOmitted` counts the rest. `matchNotes`
covers the whole list. On a cluster, problems such as an invalid selector or
an unreadable set appear in the affected profile’s `reason`.

On a managed cluster, `counts` include readable results and pending profiles
that list this cluster as a match and have no ClusterSummary yet. Radar excludes
former matches from counts when it can verify them against the owning profile.
An empty `counts` means no results to count in scope. If Radar couldn’t read
the summaries, it returns `unavailable: true`. Only failures recorded on readable
profiles for current matches contribute rows and counts in that case.

**Delivered** means Sveltos recorded delivery. Check workload health separately.

Use `diagnose` on a profile, cluster or ClusterSummary for related Issues and
delivery errors. On the first 25 rows, `failures` gives the feature, retry state,
message and consecutive failures when reported. `conflicts` lists every contested
Helm release with Sveltos’s message, up to ten per row, and counts the rest in
`conflictsOmitted`. `blockers` links the profile that holds one, when Radar can
confirm it. `detailOmitted` counts additional failed or conflicting summaries.
When Radar omits details, it names the first omitted ClusterSummary. Diagnose
that summary by namespace and name for one delivery. Diagnose the SveltosCluster
to see which profiles come closest to matching it, and why they don’t. Use
`namespace=""` when diagnosing a ClusterProfile.

`resumeNote` counts what can lose resources, and flags skipped clusters and
incomplete checks. A paused cluster can lose resources when it resumes. Even a
complete check covers only recorded changes. Source edits can still remove
resources. `leaving` and `joining` list up to 25 clusters each. `leavingOmitted`
and `joiningOmitted` count the rest.

`manage_sveltos` pauses or resumes a profile. Omit namespace for a ClusterProfile.
`action=pause` applies in one call, and changes can continue until Sveltos sees
the pause. `action=resume` can remove deployed resources, so review `resume` in
`diagnose`, call it with `dry_run=true`, then pass the returned `previewDigest` as `preview_digest` to apply. Radar refuses when the profile’s UID,
spec, pause annotation or deletion state changed since the preview. Sources and
cluster matches can change independently. A preview needs read access to the
profile, and applying needs patch access.

### Words first

An agent reading these results has not been trained on Radar's vocabulary, and
a tool description can't carry a manual for it. So every result a model reads
says in words what the codes and coverage say as data, in two parts:

- **What happened**: `summary` for a list, `error` for a failure. What the
  answer covers, what it can't show (a namespace Radar didn't read never reads
  as "none there"), and, when only a person can change that, who: a cluster
  admin for your access, or whoever runs Radar for what it collects. Findings
  shows this to people too.
- **What the agent can do**: `next`, present only when the agent itself can
  change the answer, naming the exact tool and argument. It is absent when only
  a person can change the answer, and when the answer is complete and names
  every namespace it read.

`next` appears for three situations, because only these reliably change an
agent's next move:

| Situation | `next` |
|---|---|
| Part of the answer clears on its own: still loading, a permission check that failed, a watch that failed to start, an unexpected error | Retry, and when: "Retry in a few seconds to read namespace \"gamma\"." (a minute for a load that missed its deadline). While Radar is still connecting to the cluster, the error itself says to retry |
| The answer counts namespaces it can't name, so the agent can't tell whether the one it cares about was read | "To check one namespace, call list_resources again with namespace set to it." |
| The request can't be answered as asked: a get with no namespace, a kind Radar doesn't know, a namespace you can't see, an object that isn't there | The narrower or different call: set `namespace`; `search` for `kind:<kind> <name>` (naming the kind reaches kinds a broad search skips); `list_resources kind=customresourcedefinitions`; `list_namespaces`, when Radar can list namespaces; or the same name under another kind or namespace |

A denial (`user_forbidden`), and anything Radar's own identity or configuration
blocks, has no `next`: retrying won't change it, and its `error` names who can.
Codes and coverage stay for code to branch on and never change spelling; the
sentences may be reworded.

### Lists

`list_resources` always returns one text block holding
`{summary, next?, coverage, items}`, the summary first so it survives
truncation that keeps only the head of a long result:

```json
{
  "summary": "Partial: 1 Service from namespace \"alpha\". Unknown: namespace \"gamma\", because Radar is still loading services there. Other namespaces are unknown: your access covers only namespaces \"alpha\", \"gamma\". A cluster admin can widen your access.",
  "next": "Retry in a few seconds to read namespace \"gamma\".",
  "coverage": {
    "status": "partial",
    "scope": {"type": "namespaces", "namespaces": {"count": 2, "names": ["alpha", "gamma"]}},
    "narrowedBy": ["user_access"],
    "read": {"type": "namespaces", "namespaces": {"count": 1, "names": ["alpha"]}},
    "gaps": [{"code": "kind_sync_pending", "action": "retry", "namespaces": {"count": 1, "names": ["gamma"]}}]
  },
  "items": [{"kind": "Service", "name": "api", "namespace": "alpha"}]
}
```

- **`summary`** is always present and leads with its verdict: `Complete:` when
  Radar read the whole scope ("Complete: 2 services across every namespace.",
  or "Complete within your access: …" when the scope was narrowed), otherwise
  `Partial:`, with each part it didn't read called unknown, why, and who can
  widen it.

- **`scope`** is what the answer is about: `cluster` for a cluster-scoped kind,
  `all_namespaces`, or a namespace set. A namespace you name stays the scope
  even when Radar can't read it.
- **`narrowedBy`** says why an unscoped request covers less than every
  namespace: `user_access` (the namespaces your access allows),
  `namespace_pin` (Radar's `--namespace-scope`), or `namespace_collection`
  (the namespaces Radar collects the kind in, when its identity can't list it
  cluster-wide). It is absent when nothing narrowed the request.
- **`status`** is relative to `scope`: `complete` means Radar's watch of every
  namespace in it has loaded, so missing rows are absent from what Radar
  observes *within that scope* (or do not match `label_selector`, when set);
  `partial` means `gaps` names what it did not read. A complete list with
  `narrowedBy` is still not the cluster. `status` keeps this meaning: watch
  freshness or paging, if added, get fields of their own.
- **`read`** is what Radar read within `scope`. `read` and the gaps don't
  overlap and together make up `scope`, so on a complete answer `read` equals
  `scope`.
- **`gaps[]`** are the reasons the answer isn't complete. Each has a `code`,
  the `action` that code calls for (the same table as below, so a client that
  doesn't know a newer code still knows whether to retry), and where it
  applies. For a namespaced kind every gap states its `namespaces`: a set, or
  `{"extent": "all"}` for every namespace in scope (the kind is still loading
  everywhere, say), or `{"extent": "unknown"}` when Radar can't say which. A
  cluster-scoped kind's gaps have no `namespaces`. A namespace is in at most
  one gap.

Namespace sets are `{count, names}`. `count` is exact. `names`, when present,
lists every member, sorted; it is absent when there are more than the answer
can carry (sixteen on MCP, fewer on REST when one response carries many sets),
and then only `count` says how many. A reader knows a namespace's membership
from `names` or not at all. The same holds for a gap's `kinds` and `objects`.
`items` holds the matching rows within the reported `coverage`, or `[]` when
none match. When `label_selector` is set, `summary` names the selector
(including on empty results) while `coverage` still describes the namespaces
read rather than the filter.

What Radar doesn't collect shows up in one of two ways. When it knows the
namespaces it collects a kind in, an unscoped request is narrowed to them
(`narrowedBy: namespace_collection`) and can be complete within them. A
namespace you name that Radar doesn't collect stays in scope as a
`radar_namespace_not_collected` gap.

A client meeting a value it doesn't know treats it conservatively: an unknown
`code` as an incomplete answer, with no remedy beyond its `action`; an unknown
`narrowedBy` as narrowed; an unknown `scope` type as grounds for no
completeness or absence claim.

Each namespace is read on its own. A namespace whose informer is still loading
becomes a gap, and the other namespaces' rows are still returned. This holds
for built-in kinds too: when Radar watches a kind namespace by namespace, a
namespace whose informer has synced is read even while another is loading. A
namespace you name that Radar doesn't collect, or was refused in, is a gap too;
on an unscoped request those namespaces narrow it (`namespace_collection`) instead.

Secrets, Roles, RoleBindings, LimitRanges, Trivy Operator reports, MetalLB BGPPeers, kagent RemoteMCPServers, ModelConfigs, Harnesses and SandboxTemplates, External Secrets Fakes, GeneratorStates, ClusterGenerators and Webhooks, Logging operator Outputs, ClusterOutputs, SyslogNGOutputs and SyslogNGClusterOutputs, and ClickHouse installations, installation templates and operator configurations need your exact permission
on that kind, not just namespace visibility: namespaces you can see but can't
list them in are a `user_forbidden` gap (or `user_permission_check_failed`
when the check didn't complete), and a get needs `get` in the namespace. A
caller whose access reaches every namespace is checked once, cluster-wide: an
unscoped list of one of these kinds fails with `user_forbidden` unless they
can list it everywhere, and the error says to name a namespace they can list
it in. Cluster-scoped kinds keep exact per-kind permission
checks and fail with `user_forbidden`. Namespace lists use every namespace Radar
knows of, after the list-namespaces permission check.

The browser namespace picker does not scope MCP requests.

### Errors

A list fails only when it returns no usable inventory: Radar read nothing in
its scope, its cluster connection changed mid-read, or the answer was over its
size budget. A failed read's `structuredContent` and its only text block are
the same body, `{error, error_code, next?, coverage?}`. A list's error carries
the `coverage` Radar assessed, without `read`: an error returns no rows. A
request Radar couldn't turn into a scope has none (a namespace you can't see,
or one outside the `--namespace-scope` pin). A get's error has no coverage.

```json
{
  "error": "Radar doesn't collect services in namespace \"read-c\", so it can't say what exists there. It collects services in namespace \"read-a\". Whoever runs Radar can add namespaces with --namespaces, if its kubeconfig identity can list services there.",
  "error_code": "radar_namespace_not_collected",
  "coverage": {
    "status": "partial",
    "scope": {"type": "namespaces", "namespaces": {"count": 1, "names": ["read-c"]}},
    "gaps": [{"code": "radar_namespace_not_collected", "action": "radar_config",
              "namespaces": {"count": 1, "names": ["read-c"]}}]
  }
}
```

Branch on `error_code`. A failure the agent can act on itself carries `next`,
as on lists (`namespace_required`: set `namespace`, or `search` for
`kind:<kind> <name>`; `object_not_found`: the same name under another kind or
namespace, else that `search`). A list that read nothing takes its `next` from
every gap, so a retry that would recover one namespace is offered even when
the code names a denial. `error_code` is the most actionable cause; when
namespaces failed for different reasons, `coverage` has a gap for each, and the
sentence names every cause and the namespaces each affects. When something
other than your own access narrowed an unscoped request (what Radar collects,
or its pin), the sentence says that too. A get of an object that isn't there is
`object_not_found`, and only once Radar has confirmed it read that namespace;
otherwise the code says why it couldn't look. A get that finds its object
returns it even while that kind is still loading: the object exists, and only
a miss needs a complete read.

| Code | Meaning | What resolves it |
|---|---|---|
| `radar_namespace_protected` | Radar protects its own installation namespace. Additional Kubernetes access cannot override this policy. | Radar configuration |
| `user_forbidden` | Your own RBAC denies the exact operation. | Your access |
| `user_no_namespace_access` | Your access reaches no namespace in the request's scope (Radar checks list Pods or Deployments there). | Your access |
| `user_namespace_not_visible` | A namespace you named is not among those you can see, or does not exist; the code doesn't say which. | Check the name, or your access |
| `namespace_not_found` | A namespace you named doesn't exist. Only a caller who can see every namespace is told this, and only when Radar collects Namespaces. It comes before `outside_namespace_pin`: a mistyped name is the likelier cause. REST lists and gets answer the same way, and a missing namespace beside existing ones is a gap while the others are read. | Check the name; `list_namespaces` lists them |
| `user_permission_check_failed` | Radar could not complete your permission check. | Retry |
| `radar_forbidden` | Kubernetes refused Radar's service account or kubeconfig identity. | Radar's access — granting yours does not help |
| `radar_credentials_rejected` | Kubernetes rejected Radar's credentials, on this read or when Radar connected and checked its access. If a read's rejection persists, Radar's connection goes down and reads report `cluster_disconnected`. One recorded at connect leaves that namespace unread, beside the others, until Radar reconnects. | Refresh Radar's credentials; for one recorded at connect, then reconnect Radar (`POST /api/connection/retry`) |
| `radar_namespace_not_collected` | The namespace is outside what Radar collects. | Radar's collection (`--namespaces`, `--max-scope-candidates`, or its RBAC) |
| `kind_sync_pending` | The kind is still loading. | Retry shortly |
| `kind_sync_timed_out` | The kind's initial load missed its deadline; Radar keeps trying. | Retry later; if it persists, Radar's connection or list/watch access |
| `radar_kind_not_collected` | Radar's setup leaves the kind out. | Radar's collection configuration |
| `kind_not_watchable` | The API can't be list/watched. | Use another tool; retrying won't help |
| `kind_unknown` | The kind isn't in the catalog or discovery. Before answering this, Radar refreshes discovery (at most every 30 seconds), so a custom resource installed since the last refresh resolves. When discovery failed for the group the request named, or Radar's last discovery refresh failed outright, the answer is `read_error` instead: the kind may exist behind an API that isn't answering. | Check spelling, `group`, and installation |
| `outside_namespace_pin` | The namespace, one you can see, is outside Radar's `--namespace-scope` pin. A namespace you can't see is `user_namespace_not_visible` whether or not Radar is pinned to it, so guessing names can't find the pin. | Radar's `--namespace-scope` setting |
| `namespace_required` | A namespaced `get_resource` needs a namespace. | Pass `namespace` |
| `object_not_found` | The object is absent from a namespace Radar read in full. | — it is an answer |
| `legacy_group_only` | The object a reference names exists only in an older API group, while the newer group is served and lacks it. A controller that still reads the older group uses it; one that doesn't, such as Traefik 3 for `traefik.containo.us`, ignores it. | Move the object to the newer group if the controller no longer reads the older one |
| `cluster_connecting` | Radar is still connecting. | Retry shortly |
| `cluster_disconnected` | Radar has no working cluster connection; the explanation says why. | Radar's connection |
| `connection_changed` | Radar's cluster connection changed during the read. | Confirm which cluster Radar is on, then retry |
| `response_truncated` | Radar omitted results to keep the response within its byte limit. | — the results it kept are valid |
| `read_error` | An unexpected failure; the explanation says what. | Retry, or investigate |

The same table, as the action each code calls for, is
`pkg/readreason/testdata/actions.json`.

Under Radar Cloud, a denial of a viewer or member also says an owner of their
organization can raise their role, which may grant the permission: the chart
binds each Radar Cloud role to Kubernetes permissions by default, and a cluster
can bind its own. Radar doesn't know which, so a cluster admin stays the first
remedy.

Errors about Radar's own access omit the API server's response, which may name
Radar's identity; the raw cause is logged server-side. Errors, gaps and
summaries name only namespaces the user may read or named themselves.

Findings shows a list's summary as its coverage caveat, including for an empty
partial or narrowed list. A placed story card distinguishes an unread subject namespace
from a missing object in a namespace that was read; when a listing read more
namespaces than it names, the card says how many it read and that the subject's
namespace may not have been one. A bare array comes from a
Radar older than this contract and is never read as complete.

## Available Tools

### Read Tools

To compare replicas, call `top_resources(kind="pods", namespace="shop", workload="Deployment/checkout")`.
The optional `workload` filter requires an explicit namespace and Pod mode (the default).
Signed-in users need permission to get the controller and list Pods in that namespace.
Use `Kind/name` for a Deployment, StatefulSet, DaemonSet, ReplicaSet, Job, CronJob,
Argo Rollout or Argo Workflow. Radar verifies controller references by API group,
kind, name and UID before ranking. It excludes unconfirmed members and completed
Pods (Succeeded or Failed). A missing workload or unreadable inventory returns an error.
A denied namespace returns a reason without workload or membership details.

Filtered results identify the requested controller in `workload` and each row's
`owner`, even if that controller has a parent. Top-level `visiblePods` always counts
confirmed nonterminal members, including Pending and terminating Pods, even when
the count is zero. Only sampled members rank. `skippedNoMetrics` counts unsampled
members when samples were checked and any were missing. `narrowHint` counts
lower-ranked measured Pods excluded by the limit (default 20, maximum 100).
`metricsAvailable: false` means no rows were ranked. Read `reason` to distinguish
zero confirmed members, no samples and unavailable metrics history. Usage samples
match by namespace and Pod name and can predate a same-name replacement.

For interpreting workload bundles, see [`diagnose` evidence limits](#diagnose-evidence-limits), including collection failures, sampling, source timestamps, and the public MCP versus local investigation boundary.

For `get_cost` and `get_rightsizing`, see [Cost and rightsizing evidence limits](#cost-and-rightsizing-evidence-limits) — what each `recommendationReason` means (two of them are deliberate withholdings) and why `efficiencyPercent` is not request headroom.

| Tool | Description | Parameters |
|------|-------------|------------|
| `issues` | "What's broken right now?" — a ranked, curated stream of live operational failures: failing workloads/pods, active native Helm release failures or stuck pending operations (`kind=HelmRelease`, `group=helm.sh`), dangling references, NetworkPolicies that leave a Service's pods with no allowed inbound traffic, pod-startup blockers (unschedulable / admission-rejected / stuck post-bind), False CRD conditions, and TLS certificates live Ingresses and Gateway listeners serve that are expired, not yet valid, or expire within 24 hours (the row's subject is the Secret and it also shows on each Ingress and Gateway, and `kind=Ingress` or `kind=Gateway` matches it; a live Gateway listener (Gateway Programmed for its current generation with an address; listener HTTPS or TLS Terminate, Programmed, not rejected, conflicted or unresolved, with attached routes and exactly one certificate, cross-namespace only with a ReferenceGrant) makes an expired or not-yet-valid certificate critical; Gateways of AWS's Gateway controllers (certificates from ACM) or of a GatewayClass Radar can't read, Gateways naming a GKE certificate map and listeners naming GKE pre-shared or ACM certificates are skipped, and listeners from ListenerSets aren't read; an expired or not-yet-valid certificate is critical when an Ingress using it has a load-balancer address and, for controllers Radar finds by their pods, a ready controller pod, and a warning when no Ingress has an address but the controller has a ready pod; one expiring within 24 hours is always a warning; the message names the certificate's hosts and the action names the owning cert-manager Certificate. A Secret counts for a host (a listener without a hostname serves every name its certificate covers) only when its certificate covers the host and no other currently valid certificate the same controller references does (a wildcard doesn't compete with a certificate naming the host exactly unless it is declared for that host too), and no Secret Radar can't read or one missing for that host could take its place: controllers choose differently between competing certificates, so competing ones are left to audit. Never for Ingresses the AWS Load Balancer Controller serves, whose certificates come from ACM, or for Secrets no live Ingress or Gateway listener uses. Ingress rows need a cluster-wide Ingress inventory. Whether a valid competitor exists is read cluster-wide, so a row's absence can reflect resources the caller can't read). It also reports cert-manager Certificates with a failed issuance after renewal became due while their existing certificate is still reported Ready (`certificate_renewal_failed`); retries remain visible until successful issuance clears the failure, and expiry of the recorded certificate makes the finding critical without claiming a live TLS outage. A Certificate that isn't issued carries `CertificateIssuanceFailed` or `CertificateIssuanceWaiting`, with the cause from its current attempt, and covers its failed CertificateRequest's row, which `kind=CertificateRequest` still finds but a CEL test on `kind` doesn't (it keeps the Ready condition's own reason when Radar finds no current attempt to explain); a first issuance with no recorded failure, an existing issuer and no other row missing its Secret has no row for 5 minutes, so read the Certificate's conditions before calling a new one healthy. It also reports Traefik IngressRoutes that a running Traefik loads (its pod flags enable the CRD provider and its namespace, class, label and entry point settings admit the route) whose route needs a Service, TraefikService or Middleware that doesn't exist, directly or through a chain or errors Middleware; Traefik doesn't load such a router, so the route serves nothing. Not covered: expiry alone beyond 24 hours and other config posture (`get_cluster_audit`); an empty result doesn't rule out failures outside these detectors. No source filter; each row carries a `source` label sliceable via `filter`. Recovered Helm rollbacks are deploy history, not live issues; use `get_changes` for Helm deployment history and `get_helm_release` for native Helm full revision/history/hook diagnostics. Flux `HelmRelease` rows (`group=helm.toolkit.fluxcd.io`) are GitOps reconcilers and should use `diagnose`. For static posture use `get_cluster_audit`; for raw events use `get_events`. | `namespace` (optional), `severity` (optional: `critical,warning`), `kind` (optional), `filter` (optional CEL), `limit` (optional, default 200, max 1000) |
| `diagnose` | Collect a bounded, point-in-time evidence bundle for one narrowed workload, OpenTelemetryCollector/Flagger Canary, GitOps reconciler, or network entry kind in a single call. It supports diagnosis but does not run an agent, provide an authoritative root-cause verdict, or exhaustively read every source. Pod/Deployment/StatefulSet/DaemonSet and Argo Rollout (`kind=Rollout`, `group=argoproj.io`) get minified resource + `resourceContext` + selected, capped current and previous container logs across pods + `crashCause` evidence that pairs active crashloop status with one highest-signal filtered log line (`logLineSelection` states how the line was chosen, in descending confidence: `fatal_pattern`, `last_matched_line`, `traceback_header_only`, `log_tail`) + filtered events + `startupBlockers` + cache-only `runningCode` and GitOps `configRevision` when readable (requires `get pods`, and `get replicasets` for ReplicaSet-derived `since` or a Pod's ReplicaSet controller hop; never contacts a registry; on a Pod target, `runningCode` carries `scope: "owning_workload_cohorts"` and `workload` naming the top owning workload, describing the owning workload's cohorts rather than only that Pod, and `more` names the `get_resource ... include=source` call on that workload); OpenTelemetryCollector/Flagger Canary get root reconciliation, current-UID events and bounded owned-workload bundles; Canary separately includes its declared target; Application/Kustomization/Flux HelmRelease get reconciler status + related parsed issues; Service/Ingress/HTTPRoute/GRPCRoute/Gateway get coverage-honest [reachability evidence](reachability.md): a `summary` (headline + tested/passed/failed/skipped counts over the intended routes), `routes` (per-route outcome + `confidence` - `indirect` = reached only via the API-server proxy, not the live-traffic path), `notTested` (with why + a copyable command), an optional named `brokenRoute` when established, and `path` (hops with static findings). Optional active reachability test (`probe: true`, bounded to a 3s total budget; a timeout returns an honest partial). The returned bundle is frozen from one call, but its sources are not read atomically; preserve its limits, errors, timestamps, and confidence. In `resourceContext`, `issueSummary` uses live-operational `critical`/`warning` and, when the top issue is about another resource (for example the NetworkPolicy isolating a Service), names it in `topSubject`, while `auditSummary` uses the Checks posture-remediation ladder `critical`/`high`/`medium`/`low` (current built-ins are `high`/`medium`) and is mostly latent risk, though some findings (expired certificates, dangling references) can be live failures. See [Sveltos delivery](#sveltos-delivery). | `kind` (required: workload, OpenTelemetryCollector/Flagger Canary, GitOps reconciler, or network entry kind), `group` (optional API group; set it for CRDs or same-kind collisions, for example `argoproj.io` for `Rollout`; built-in groups are inferred when omitted), `namespace` (required, empty for cluster-scoped kinds), `name` (required), `probe` (optional: network kinds only - run DNS/TCP/TLS/HTTP probes as applicable; explicitly non-HTTP Service ports stop at TCP), `in_cluster` (optional on the full `/mcp` endpoint only, **MUTATING** - network kinds only: runs the applicable probe layers from inside the cluster by creating up to 5 short-lived, self-deleting probe pods under your RBAC; the only diagnose option with a side effect, requires `create jobs`, `list pods`, and `get pods/log`; forces `probe` on; omitted from and rejected by `/mcp-readonly`) |
| `get_cluster_overview` | Orientation for a cluster or namespace: which cluster this is (`cluster.name` is the kubeconfig context Radar is connected to, `in-cluster` inside a cluster; `cluster.kubeconfigCluster` is the kubeconfig cluster entry, which several contexts can share), `nodes` (the fleet's readiness and removal counts), `counts` and `podHealth` for the namespaces in scope, `coverage` (the scope, as the caller's access and the `--namespace-scope` pin narrowed it, and a gap for each kind or namespace that wasn't read, including where Radar doesn't collect a kind, each with its read-reason code: a missing count is never zero, and a count with a gap is a lower bound). `issues` summarizes what the `issues` tool returns for the same caller and scope, from the same engine: `total`, `critical`, `warning`, `byCategory` (by the engine's `category_group`), `hotspots` (namespaces with the most critical issues, cluster scope only), up to 5 `top` headlines that cover different categories before repeating one, with issues others are attributed to ahead of those attributed, `uncheckedSources`, and `next` pointing to `issues`. It holds no problem lists, events, Helm status, metrics or changes: those belong to `issues`, `get_events`, `list_helm_releases`, `top_resources` and `get_changes`. A caller who reads only some namespaces gets the overview of those, marked in `coverage`. | `namespace` (optional) |
| `top_resources` | [Cached usage](#usage-freshness) ranked like `kubectl top pods`, joined with K8s context (status, restarts, owner, requests/limits). `kind=nodes` gives the Nodes list's figures for the caller: every Node, with `podCount`, requests, summed limits (`cpuLimitsMilli`, `memoryLimitsMi`; not a cap) and Pods without a limit, qualified by `certainty` (`lower_bound` means at least) and `podCoverage`; sorts `cpu`, `memory`, `cpu_requested`, `memory_requested`, `cpu_limits`, `memory_limits` match the list's: by share of allocatable, except that requests and limits rank by amount while they are lower bounds. See [nodes.md](nodes.md#for-ai-tools). Pod and workload rows give each figure once, in millicores and MiB. Workloads rank by sampled usage. On a partial row, `visiblePods` counts all nonterminal Pods observed under that controller, including Pending and terminating Pods. The other figures, including `pods`, `readyPods` and restarts, cover sampled Pods only. `workloadCoverage` flags partial rows even outside the limit. When a ReplicaSet or Job cannot be matched by UID, the row stays under that controller and the same field warns that one workload may span several rows. `skippedNoMetrics` counts whole workloads omitted for lack of any samples. A sample matches a Pod by namespace and name, regardless of its age. Custom controllers carry `group`. Use for CPU/memory/OOM/load symptoms. | `kind` (optional: `pods` default, `workloads`, `nodes`), `namespace` (optional), `sort` (optional: `cpu` default, `memory`; nodes also `cpu_requested`, `memory_requested`, `cpu_limits`, `memory_limits`), `limit` (optional, default 20, max 100) |
| `list_resources` | List resources of a kind with minified summaries + per-row `summaryContext` (managedBy / health / issueCount), with optional Kubernetes `label_selector` filtering and opt-in `include_labels` (`metadata.labels` per row). Returns `{summary, next?, coverage, items}`: a sentence saying what the rows cover (and the active selector, when set) and what Radar did not read, what you can do to complete it when you can, then the same as data ([lists](#lists)). | `kind` (required), `group` (optional), `namespace` (optional), `label_selector` (optional: Kubernetes label selector), `include_labels` (optional: `true` to include `metadata.labels` on each row, default `false`), `context` (optional: default / `none`) |
| `search` | Find resources by content/term match (config keys, env refs, images, label values, CRD fields, webhook configs, status messages). Tokens AND'd; secret values and CA bundles never indexed. Supports `kind:`/`ns:`/`label:`/`image:` modifiers (a Kind, its plural, or a kubectl short name such as `netpol`, `ing`, `sa`, `quota`, from API discovery, so a CRD's own short names such as `vpa` work too) and CEL `filter`. Searches workloads, Pods, Services, Ingresses, IngressClasses, NetworkPolicies, ConfigMaps, Secrets (names only), PVCs, PVs, StorageClasses, HPAs, PDBs, ResourceQuotas, LimitRanges, ServiceAccounts, Roles, RoleBindings, ClusterRoles, ClusterRoleBindings, Nodes, Namespaces, Events (with `kind:Event`) and watched CRDs; a `kind:` term also searches a large CRD Radar watches only on demand. Endpoints, EndpointSlices and Leases are not searched; use `list_resources`. An IP address, `ip:port` or `[v6]:port` (a client address from a log) matches that whole address only (`10.0.1.2` never matches `10.0.1.23`): a hit with site `ip:<role>` holds it (`podIP`, `hostNetworkPod`, `clusterIP`, `externalIP`, `loadBalancerIP` from status, `node<AddressType>` such as `nodeInternalIP`; `exitedPodIP` is a finished pod's old IP, which a running pod may have been given since, and ranks below a running holder); other sites, such as a Pod's `status.hostIP` or a ConfigMap URL, only mention it. A query of one IP alone whose untruncated hits include no running holder adds `ipHint`: Pod IPs are reused, a deleted pod's IP no longer resolves, and the address may be outside the cluster. Trivy Operator reports match by CVE ID with package and installed/fixed versions, SBOM component, failed check ID and scanned image (`image:`); a secret finding's matched text is never indexed or reachable. Free tokens can land on different findings of one report, so use the CEL `report` binding (`report.vulnerabilities.exists(v, …)`) to match a single finding. A report is scan-time evidence: `summaryContext.managedBy` names the workload and `summaryContext.scanned` the scanned object (`missing` means Radar can't find it). By default Trivy Operator deletes an old ReplicaSet's reports after a rollout; with `vulnerabilityScannerScanOnlyCurrentRevisions: false` they stay, and `scanned.replicas: 0` usually marks one (a Deployment scaled to zero also reads 0). Trivy reports are returned only where the caller may list that report kind. Every result carries `coverage` (`status`, `narrowedBy`, `gaps`), and a partial result, an empty narrowed one, or one with hits that Radar's namespace collection or pin limited adds `coverageHint`; see [Search coverage](#search-coverage-and-cel-object-filters). | `query` (required), `filter` (optional CEL), `limit` (optional) |
| `get_resource` | Inspect one known resource: minified spec, status, and metadata, plus default-on `resourceContext` with relationships and available resource-specific summaries. Operational issues and static audit posture remain distinct; audit findings are mostly latent risk, though some (expired certificates, dangling references) can be live failures. See [integration documentation](integrations.md) for controller-specific context and limits. With `include=identity`, the response includes `identity.uid` and `identity.resourceVersion` together when both are available on the observed object, plus `identity.generation` if the Kubernetes resource records a positive generation. The observation can come from Radar’s informer cache. To act on it, enforce both opaque values as Kubernetes API preconditions when writing. Two matching cached reads alone cannot establish freshness. A replacement or intervening update invalidates the observation. If the object lacks either value, `identityError` explains why the read cannot guard a change. Optional supplemental data adds events, metrics, recent changes, rollback revisions, detailed issue context, or a Node drain estimate. `include=drain-plan` reuses the read-only REST drain estimator with the caller’s credentials and the removal drawer’s explicit options; it returns up to 100 current pods, full summary counts, `drainPlanTotalPods` and `drainPlanPodsTruncated`. It evaluates Eviction API/PDB eligibility, not controller-specific policy or eviction history. `include=gpu` returns as `gpu` the body the REST Node or workload GPU telemetry route returns for the same target, as an instant read through that route's handler and gate (see [gpu-telemetry.md](gpu-telemetry.md)); read `gpu.status` before its devices, since an unreadable value is a state, never `0%`. A target that cannot be using a GPU gets `status: no_gpu_requested` without a Prometheus query: a Pod or workload when it has current Pods and every Pod the read would query (the workload's current Pods, never its template, so a workload and its Pods never disagree) is cached, requests no GPU (HAMi `nvidia.com/gpumem` and `nvidia.com/gpucores` count) and has no resource claim (a workload with no current Pods, such as one scaled to zero, is read and answers as REST does); a Node with no NVIDIA GPU capacity or labels, no GKE `cloud.google.com/gke-accelerator` label and no `hami.io/` annotation, on a cluster that discovery shows serves no DRA ResourceSlices (a failed refresh, or a partial one missing `resource.k8s.io`, reads). The body is bounded for the model: `gpu.summary` covers every device (fresh, stale, without a compute reading, compute min/avg/max over fresh readings, framebuffer totals), `devices` keeps up to 64 (one Node stays whole), those without a fresh reading and the least used first, with `devicesShown`, `devicesTruncated` and a `note` naming per-Pod or per-Node reads and `query_prometheus` for the rest; each device names up to 3 co-resident Pods (`coResidentPodsTotal` when more) and omits `distinctPodUids`. Kinds that route does not serve, including CRDs sharing a builtin name, and route errors without a status (a changed metrics connection) come back as `gpuError`. `include=gpu-advisory` returns as `gpuAdvisory` the GPU efficiency advisory for a Node or workload, the REST advisory route's body built by the same function behind the same per-kind gate, only while the operator has turned it on (see [gpu-telemetry.md](gpu-telemetry.md#efficiency-advisory)); a target that cannot be using a GPU gets `status: no_gpu_requested` without a Prometheus query, as with `include=gpu`; otherwise, and for kinds it does not serve or a refused gate, `gpuAdvisoryError`. Up to 64 devices the body is the route's unchanged; past that it keeps 64, firing ones first, with `summary` over every device (`devices`, `firing`, `suppressed` counts per reason), `devicesShown`, `devicesTruncated` and a `note` naming per-Pod or per-Node reads for the rest; `reviewedActions` is still judged over every device. `include=issues` returns up to three `relatedIssues`, with `relatedIssuesTotal` and `relatedIssuesTruncated`; this is independent of `context=none`. `staleEnv` lists env vars that running containers read from a Secret or ConfigMap key and that started before that key's last data write, so they likely still hold the earlier value until restart: on a Secret or ConfigMap it names the consuming Pods, on a Pod or workload its env vars. It is attached with `context=none` too, shows up to 5 rows with `total`, needs `get` on Pods and on the source's kind, and skips volume mounts, which refresh in place. For a Secret write made before Radar started, the row comes from the Secret's managedFields (`evidenceSource: managed_fields_mtime`), names no key, and says the write may not have touched data; ConfigMap rows come only from changes Radar observed. When every change Radar saw since the container started only reordered the value's comma-separated entries, and its history covers that whole time, the message says only the order changed; reorders of `mon_host` and `mon_initial_members` in Rook's own `rook-ceph-config` Secret (type `kubernetes.io/rook`, controlled by a CephCluster) are left out, since Ceph treats both as sets. For logs use `get_pod_logs`, `get_workload_logs`, or `diagnose` for supported kinds. | `kind` (required), `name` (required), `namespace` (optional — omit for cluster-scoped kinds), `group` (optional, for ambiguous kinds), `include` (optional, comma-separated: `events,metrics,changes,revisions,issues,drain-plan,identity,source,gpu,gpu-advisory`; `revisions` lists rollback targets for Deployment/StatefulSet/DaemonSet/Rollout; `source` reads container registries and returns code repo/commit, `runningSince`/`runningSinceFrom`, `previous`, workload `imageSetBy`, `templateContainers`, and GitOps deployment evidence for workloads while preserving `configRevision` — see [workload-source.md](workload-source.md); without it, a workload's default answer carries `runningCode`, each container's commit from cached registry evidence and the Pod alone (never a registry read; `state: not_read` when nothing is cached, actionable cached failures kept alongside `tag_only` candidates, `setBy` attached only to the template-matching cohort, `more` naming the `get_resource ... include=source` call), and `configRevision`, the GitOps manager's last recorded config revision, not the running code (both require `get pods`, and `get replicasets` for ReplicaSet-derived `runningSince`; rebuilt ReplicaSet rows are image history rebuilt from ReplicaSets, not proof the image ran, and are excluded from `runningSince`; `include=changes` sets `recentChangesCoverageLimited: true` on tracked workloads when `get pods` is denied)), `context` (optional: `basic` default, `none` to omit `resourceContext`; a Pod/template divergence note can still appear in `warnings`, and `staleEnv` still attaches), `relationship` (optional: one relationship field a partial-preview warning named, returned with up to 200 readable references) |
| `get_topology` | Whole-namespace/cluster topology graph (nodes + edges). Supports `view=resources` (default, Kubernetes ownership hierarchy) and `view=architecture` (grouped business services folding platform infra with routes, static inference, and best-effort 15m traffic; no lens signals; capped at 300 non-platform nodes in `graph` or 60 links/domainEdges in `summary`). Use `summary` format for LLM-friendly text chains (or domain/link JSON for `architecture`). In v1.25, `view=traffic` returns an error. Use `view=architecture` for service dependencies or `get_neighborhood` for routes around one Service or Ingress. A request with no `namespace` from a caller who can access only some namespaces covers those alone and says so with `partialScope: true` and `scopeNamespaces`, in both formats. | `namespace` (optional), `view` (optional: `resources` (default) or `architecture`), `include_traffic` (optional boolean for `architecture`, defaults to true, set false to skip observed traffic), `format` (optional: `graph` or `summary`) |
| `get_neighborhood` | BFS-expanded topology neighborhood around one known root — cheaper and clearer than `get_topology` for cross-resource failures (routing, selector/endpoint, refs, owner chains). RBAC-filtered. See [Neighborhoods](#neighborhoods). | `kind` (required), `group` (optional; for kinds that collide across API groups), `namespace` (optional), `name` (required), `profile` (optional: `auto` default / `all`), `hops` (optional, default 1, max 2), `max_nodes` (optional, default 25, max 200) |
| `get_events` | Recent Kubernetes events, deduplicated and sorted **Warning-groups-first then by recency** — all types by default, so warnings lead and lifecycle events follow as timeline evidence. Filter by resource kind/name to scope; `type=Warning` for warnings only, `type=Normal` for lifecycle only. A namespace the caller cannot read returns an empty list with `accessDenied: true`, so an empty result without the marker means nothing is recorded for that scope. A request with no `namespace` means cluster-wide; when the caller may read only some namespaces the answer covers those alone and says so with `partialScope: true` and `scopeNamespaces`, so a narrowed empty result is never read as a clean cluster. When Radar can't check which namespaces the caller can access, the call fails with `error_code: user_permission_check_failed` rather than returning an empty list; retrying can succeed. `get_topology` and `get_cluster_overview` answer the same way. | `namespace` (optional), `limit` (optional, default 20, max 100), `kind` (optional), `name` (optional), `type` (optional: `all` default, `Warning`, `Normal`) |
| `get_changes` | Recent meaningful changes from the Kubernetes cluster timeline plus native Helm release deployment/operation history (`source: helm`) and running-code transitions (`RunningCodeChanged`, old → new commit per container; live observations only — image history rebuilt from ReplicaSets is not proof the image ran and is excluded from `get_changes` ranking; reading `RunningCodeChanged` rows requires `get pods`, and persisted commits are platform-independent). Use to investigate what changed before an incident, including failed upgrades, rollbacks, and current Helm revisions. If the response includes `sourcesErrored`, treat it as partial data for those sources. A namespace query without `kind` or `name` adds `clusterScopedChanges` (see [below](#cluster-scoped-admission-changes-in-a-namespace-view)). Until Radar has connected to the cluster it returns a `cluster_connecting` error rather than an empty list, as the REST API does. Use `get_helm_release include=history,operations` for the full Helm revision trail. For Deployments, StatefulSets, DaemonSets, CronJobs, Jobs, PodDisruptionBudgets, HPAs, Services, Ingresses, Gateway API objects, Argo Rollouts, Argo CD Applications, admission webhook configurations, ResourceQuotas and LimitRanges, a changed desired-state field without its own row appears in the summary as `other spec changes: <fields>` (webhook configurations: `other changes`), with full paths in `fields`; a block added or removed as a whole is named once, and past 25 such fields one `spec (more fields)` row lists the rest by path. In those `other spec changes` rows, values Radar keeps out of the feed (free-form strings such as annotations, expressions and header values, Helm values, anything under a container spec, and large structures) read `(value hidden)`, or `(set)` beside `null` when the field was added or removed. Dedicated rows show their own values with key-aware redaction: env values, command arguments, labels and selector values under secret-looking keys read `[REDACTED]`, and exec probe commands are hidden. A `kind` or `name` filter also returns Nodes owned by another object, such as Karpenter's NodeClaim. For [owned built-ins](#owned-built-ins-in-change-history), pass all three filters. With a `kind` or `name` filter, recorded custom-resource creates and deletes are lifecycle rows; otherwise untracked custom kinds remain excluded from the default feed and from per-issue “no recent changes” claims. This does not enroll additional kinds in recreate joins. Role and RoleBinding changes list in their namespace's feed, ClusterRole and ClusterRoleBinding changes in a cluster-wide one. Their diffs name `rules (changed entries)` (the removed rules as the old value, the added ones as the new), `aggregationRule`, `subjects` and `roleRef` (subjects read `ServiceAccount <namespace>/<name>`, `User <name>` or `Group <name>`); a metadata-only update is not a change, except a ClusterRole label that aggregation reads (an `rbac.authorization.k8s.io/aggregate-to-*` key, or a key some ClusterRole's aggregationRule selects on), which reads `metadata.labels[<key>]`. Every binding create, delete and recreate records the subjects and roleRef it had when the event arrived. A recreate lists what it kept as `subjects (unchanged)` or `roleRef (unchanged)`. A RoleBinding create that grants nothing outside its namespace still reads as a plain create, so install runs stay compact. A binding row's `rank_reason` names the ServiceAccounts it grants to, or no longer grants to, from outside the binding's namespace (any ServiceAccount, for a ClusterRoleBinding), so a grant to another namespace's controller doesn't need a follow-up read. On a generation change, generic custom-resource diffs compare desired state (all top-level fields except `apiVersion`, `kind`, `metadata`, and `status`) and name full paths in `desired state changes:` summaries. An item inserted into or removed from a list is named once rather than shifting every later index, and reordering a list whose items have a `name` reads as `<path> order`; a reorder of a list without names, changing nothing else, reads the same way with the items' positions (`[0 1]` → `[1 0]`). They use the same hidden-value markers, whole-block collapsing and 25-value cap; `desired state (more fields)` lists up to 25 remaining paths and names the omitted-path count when more exist. Qualified sensitive keys also use the configuration-diff redaction policy; bare `key` fields are hidden because their schema is unknown. A generation change with identical desired state falls through to condition/status handling (this also holds for custom kinds with their own rows, such as Argo CD Applications, whose CRD has no status subresource, so every status write bumps generation; their `operation` field, the sync request, is not desired state), except on a CustomResourceDefinition, where it reads `schema or conversion changed` because Radar does not keep those fields. A run of 5 or more plain creates in one namespace (rows with no diff or message, each within 60 s of the previous one, such as an install) is listed under `created` instead of one row each: `first` (timestamp of the earliest create), `count`, `apiVersions` (kind → apiVersion) and `objects`, one `+<seconds after first>s Kind/name` line per object, with ` (used by Kind/name, …)` for a consumed ConfigMap. When a list of readable references is shortened, the group names the affected objects in `consumersTruncatedFor` (`Kind/name`). Lone creates, creates of NetworkPolicies, ResourceQuotas, LimitRanges, HPAs, PodDisruptionBudgets, ReferenceGrants, webhook configurations and GitOps Applications, Kustomizations and HelmReleases, and every delete and non-Secret update stay full rows; a `name=` query returns only full rows. `created` objects count toward `limit`. Each tracked query considers up to 1,000 matching rows per change type (100 with `name`). Explicit kind or name filters also scan up to four times that many rows for custom resources and eligible owned changes. Each scan checks one more row so `narrowHint` can warn when relevant changes may be missing. When the window starts before the history Radar holds (Radar started observing later, or deleted older events to stay within its history size or retention limit), the response carries `historyCoverage` with `incomplete`, `reasons` (`observation_started_late`, `events_evicted`) and `complete_since` (with `events_evicted`, only for callers who can read every namespace); an empty answer is then not evidence that nothing changed. With `kind` naming a custom kind, the response carries `coverage`: where Radar collects that kind now, as `list_resources` reports it (see [Resource reads: coverage and errors](#resource-reads-coverage-and-errors)). Asking may start collecting it, as listing it does. `coverage` says nothing about how much history Radar holds: `narrowHint` leads with any part Radar doesn't collect, and says when collection started if that was inside the window ("Radar has watched widgets only since …"), unless `historyCoverage` in the same response already reports a boundary within a minute of it, or that the start can't be established because Radar watches the kind per namespace. `historyCoverage` stays store-wide. Built-in kinds get no `coverage`. When a custom kind shares its name with a built-in kind or with native Helm history (Knative `Service`, Flux `HelmRelease`), the custom one is checked by itself and named by group in `narrowHint`, without a `coverage` field. Custom kinds in more than one API group, an unknown kind, and a cluster-scoped kind with `namespace` get a sentence instead. A caller limited to some namespaces who names a cluster-scoped kind and no namespace also gets that kind's changes, from the API groups of it they may list; without `kind`, their history stays within their namespaces; a `name` query without `kind` that finds nothing says to pass `kind` to check collection. | `namespace` (optional), `kind` (optional), `name` (optional), `since` (optional, e.g. `1h`, `30m`; default `1h`), `limit` (optional, default 20, max 50) |
| `get_pod_logs` | Pod logs with secret redaction. Without `grep`, prioritizes higher-severity errors/panics/warnings (capped at 50 lines with omitted-range markers) and falls back to recent tail lines; with `grep`, returns only regex-matching lines instead of applying the diagnostic filter. Returns `container` when explicitly requested or resolved from a readable single-container Pod. If Pod metadata is unavailable, the log read still proceeds, but an unspecified container remains unknown. | `namespace` (required), `name` (required), `container` (optional; specify for multi-container Pods), `tail_lines` (optional, default 200), `grep` (optional), `previous` (optional), `since` (optional) |
| `get_workload_logs` | Aggregated logs from all pods of a workload (Deployment, StatefulSet, DaemonSet, Argo Rollout, Job, Argo Workflow). Without `grep`, auto-filters for diagnostic relevance (prioritizing higher-severity lines when capped at 50 lines per stream); with `grep`, returns only matching timestamp-prefixed lines. | `kind` (optional, default `deployment`), `namespace` (required), `name` (required), `container` (optional), `tail_lines` (optional, default 100 per pod), `grep` (optional) |
| `get_cluster_audit` | `missingInputs`, when present, names unavailable inputs in the scan; zero findings do not establish that all checks passed. Static config posture — best-practice findings (Security / Reliability / Efficiency) with remediation. Findings are mostly latent risk, but some (expired certificates, dangling references) can be live failures; check them before dismissing. Finding severity and the explicit `summary.critical`/`high`/`medium`/`low` counts are posture remediation priority; current built-in checks emit `high` or `medium`. For "what's broken right now?" use `issues`. | `namespace` (optional), `category` (optional), `severity` (optional: `critical`, `high`, `medium`, or `low`) |
| `get_cluster_upgrade_readiness` | Upgrade impact analysis for a target Kubernetes minor — the evidenced check catalog (version skew, removed/deprecated API usage across live manifests / Helm sources / API-server metrics, node runtime + cgroup evidence, drain feasibility, webhook readiness, release-specific config checks). The verdict is not a readiness guarantee: `unknown` checks had incomplete evidence, `coverage` states what the caller's RBAC could actually inspect, and `no_access` returns no verdict at all. Tier 1 is one row per check; `check=<id>` expands into findings with evidence + remediation, paged 25 at a time (`offset` + `scan_id` bind pages to one scan snapshot). Results are memoized ~60s per caller; `refresh=true` re-scans after a fix. Fix findings at the source `evidence.source` names — live objects via `patch_resource`/`apply_resource`, Helm findings in the chart, GitOps-managed resources in Git. | `target` (optional, default next minor), `check` (optional), `level` (optional: `blocker`, `warning`, `review`), `offset` (optional), `scan_id` (required when `offset` > 0), `refresh` (optional) |
| `list_vulnerabilities` | Which images that run now carry known CVEs and which workloads run them, from Trivy Operator's VulnerabilityReports. Omitted from `tools/list` once discovery confirms that report kind is not served (kept listed while discovery is incomplete); clients that connected before Radar discovered a newly installed Trivy Operator see it on a subsequent `tools/list` after discovery refreshes. `view=image` (default) lists deployed images, one row per digest however many workloads run it, with their workloads and worst findings; `view=cve` lists CVEs; `view=workload` lists each workload's containers and what their images carry; `view=fix` lists package upgrades, each with the target version (`to`, the lowest listed release that fixes every one of its CVEs under that ecosystem's ordering and each CVE's release lines, or absent with the scanner's `fixedVersions` when no such release can be chosen), the CVEs it clears and the images and workloads that need it. Image findings and a CVE's affected packages carry the same per-CVE `fixTarget` beside the scanner's `fixedVersion`. Every view sorts rows most severe first (the worst severity among the findings the filters keep); within each severity rows with a `kev` CVE among those findings come first, then exposed: rows with an exposed workload, then rows marked `exposureUnknown`, then the rest; then by most exposed workloads (`exposedTotal`) and most workloads. `exposureUnknown` (on image, CVE, fix, workload, clean and unscanned rows) means no workload of the row has a route Radar sees but one runs in a namespace an `exposure.gaps` entry covers, so its exposure is unknown, not absent. In `view=workload` a workload with no finding read (an image not scanned yet) sorts after every workload with findings. `exposed` lists a row's workloads with a route from outside the cluster that Radar sees (a LoadBalancer or NodePort Service, an Ingress with an address, or a Gateway API route on a Gateway with an address), each with its `routes` (`via`, `namespace`, `name`; at most three, `routesTotal` counts them all); `exposedTotal` counts the workloads, and a `view=workload` row carries its own `routes` and `routesTotal`. No `exposed` entry is not proof a workload can't be reached. `exposure.gaps` names the route kinds Radar couldn't read, and where. `exposure.unchecked` lists the route kinds the cluster serves that Radar doesn't follow (Istio `VirtualService` and `Gateway`, Traefik `IngressRoute`, `IngressRouteTCP` and `IngressRouteUDP`, Contour `HTTPProxy`, Knative `Service`), each `{kind, group}`: a workload reached only through one has no `exposed` entry. `view=summary` returns only the totals and coverage, without rows; the summary ignores every filter but the namespace. Only images a Pod that isn't finished or a CronJob that isn't suspended runs are counted; reports about older revisions, removed workloads, or an image the object no longer runs are left out (`coverage.inactiveReports`), unless the build they scanned still runs. `unscanned` lists running images with no report yet: unknown, not clean; `otherBuildScanned` marks one whose report is of another build of its tag, as after the tag moved. Images are matched by the digest each running container reports, so an older build's scan doesn't stand for a tag pushed again, and a scanned build counts for every workload that runs it. Of several reports about one image the findings merge, each once, and `report` names the newest; a started container whose image has no registry digest is unscanned. A finding Trivy left unrated takes the CVSS v3 rating of its score (`severityFromScore`). A CVE's severity is the worst among the findings that pass the filters, `fixable` means at least one affected image has a fixed version, and `fixableImages` counts the images where every package it's in has one. Reports are read only where the caller may list `vulnerabilityreports`; namespaces withheld are `coverage.gaps` (`user_forbidden`, `user_permission_check_failed`), and every workload named is checked against the caller's own access. Each gap's `kinds` names what wasn't read: the reports, or the Pods, CronJobs, Jobs, ReplicaSets or workloads they're joined with (without ReplicaSets the finding counts hold, but a Deployment is named, and counted in workload totals, by its ReplicaSets). A cluster without the report kind returns `kind_unknown`. Rows, and the `clean`, `cleanWorkloads` and `unscanned` lists, are capped at `limit` (`coverage.rowsOmitted`, `cleanOmitted` and `unscannedOmitted` count the rest), and each row's findings, images and workloads at 5, each beside its total. CVE rows and image findings carry `kev` (CISA Known Exploited Vulnerabilities: `dateAdded`, `dueDate`, `ransomwareUse` `known` or `unknown`, `requiredAction`) and `epss` (`score`, `percentile`); image, fix and workload rows count those among the findings the filters keep in `kevCves`, and the summary counts every one in scope in `kevCves`. KEV is matched against the CVE IDs in Trivy's findings, so a KEV CVE Trivy doesn't report is missing and the counts are a minimum. `intel.kev` and `intel.epss` give each feed's `state` (`ready`, `loading`, `unavailable`, `disabled`); unless it is `ready`, a missing `kev` or `epss` is unknown, and `kev: true` fails rather than answering none. | `view` (optional: `image`, `cve`, `workload`, `fix`, `summary`), `namespace` (optional), `severity` (optional, comma-separated), `fixable` (optional), `exposed` (optional, keeps rows with an exposed workload), `kev` (optional, keeps CISA Known Exploited CVEs), `query` (optional), `workload` (optional, `Kind/namespace/name`, an error when it runs nothing Radar can see), `limit` (optional, default 10, max 100) |
| `get_runtime_versions` | Which running workloads use which runtime version, for runtime CVEs (PHP2Shell and the like). For each image a visible Pod runs, Radar reads the image config for the digest the Pod reports and the node's platform (manifest and config only, never layers) and returns the versions it declares: curated keys Docker official images set and images built `FROM` them inherit (`PHP_VERSION`, `NODE_VERSION`, `PYTHON_VERSION`, `GOLANG_VERSION`, `RUBY_VERSION`, `JAVA_VERSION`, `HTTPD_VERSION`, `NGINX_VERSION`, `TOMCAT_VERSION`, `PG_VERSION`, `REDIS_VERSION`, `MONGO_VERSION`, `MARIADB_VERSION`, `MYSQL_VERSION`, `RUST_VERSION`) plus the OCI `version` and `base.name` labels; no other env value is ever read. A declared version is what the image says, not proof of the binary, and runtimes installed from distro packages declare nothing here (Trivy reports cover those; use `search`). `fixed_in` classifies each version against the first fix on its branch: all but the last component for most runtimes (`8.3.36` covers 8.3.x, `17.6` covers 17.x), the major for Node (`22.23.4` covers 22.x), and a single branch for Rust (`1.82.0` covers every earlier version). Prereleases such as `22.23.4-rc.1` count as below their release; a prerelease of a later Node minor or Rust release is `unparsed`, since it may have been cut before the fix landed. Classifications: `declared_below_fix`, `declared_at_or_above_fix`, `branch_not_listed` (no fix was given for that branch, such as an end-of-life line; not a sign it is unaffected), `unparsed`. An image `status` other than `ok` (`no_declaration`, `auth_required`, `not_found`, `rate_limited`, `blocked`, `error`, `not_checked`) means unknown, not absent. `resolvedFrom: spec` or `tag` means the kubelet reported no registry digest, so the image named in the Pod spec is shown without a fix verdict; `platformAssumed` means the node's platform wasn't readable and linux/amd64 was used, so no fix verdict is emitted. Missing runtime declarations stay visible as `no_declaration`, counted as unknown; unsupported or distro version formats remain `unparsed`. Only Pods the caller may list are read. Each image is looked up with its Pods' own pull secrets one at a time, then anonymously; node registry credentials are not used, so images pulled only with node identity may remain unreadable; Radar's own registry credentials are used only when Radar runs locally with auth off. A result read with a credential is cached for that credential only, an anonymous one for everyone. Credentialed lookups require HTTPS, including token exchanges and redirects. The call returns within a 40-second lookup budget. Registry use is bounded: at most 4 lookups run at once across callers and 200 attempts per call, 429s are not retried and pause that registry for 5 minutes, configs over 1 MiB are refused, and only the registry a Pod names may sit on a private or (outside the cluster) loopback address; link-local addresses, and redirects or token endpoints elsewhere on internal addresses, are refused. Behind an HTTP proxy, HTTPS goes through a CONNECT tunnel to the checked address; requests that can't be pinned that way are refused when Radar runs in-cluster. `fixed_in` needs `runtime`. Unknown runtime names and unsupported fixed-release formats return input errors. Manifest GETs can consume registry pull quotas shared with workloads, including Docker Hub account or egress-IP limits; a cold inventory can spend multiple manifest requests per image. Transient lookup failures are cached for 30 seconds. | `namespace` (optional), `runtime` (optional, e.g. `php`), `fixed_in` (optional, comma-separated, e.g. `8.2.35,8.3.36,8.4.27,8.5.12`), `limit` (optional, default 50, max 200) |
| `list_packages` | Installed packages (Helm releases, label-managed workloads, CRDs, Argo Applications, Flux HelmReleases + Kustomizations) with source provenance, versions, and health, in one call. Response includes `sourceLegend` for the stable source codes. The `F` contributor of a Flux HelmRelease with an inline chart carries the version it declares, which can be a range, and of one using `chartRef` the version Flux has deployed; until one is deployed it has no version and uses the HelmRelease's name as the chart. The row's `version` prefers Helm's, which after a failed upgrade can be the failed one. HelmReleases that Flux installs in another cluster are left out. | `namespace` (optional), `source` (optional: `H`/`helm`, `L`/`labels`, `C`/`crds`, `A`/`argocd`, `F`/`fluxcd`), `chart` (optional substring) |
| `list_helm_releases` | List Helm releases with status, resource health, storage namespace, Flux ownership, current `lastOperation`, and a capped `operations` trail when Helm history indicates failed upgrades, rollback-after-failure, rollbacks, or stuck pending operations. Use this first for Helm deployment debugging. When the caller can't read all of Helm's release Secrets, it returns `{summary, releases, observed, storageDenied, storageProtectedNamespace?, objectCoverage}` instead of an array: `observed` rows come from labels and annotations on objects the caller can read, and have no status; `get_helm_release` returns one of them with its objects. When only Radar's own protected namespace is unread, `summary` says the other releases were read from Helm. See [Without access to Secrets](helm.md#without-access-to-secrets). | `namespace` (optional) |
| `get_helm_release` | Returns the release with its owned resources, `hooks` with their outcome, `history` (the newest ten stored revisions; `include=history` returns them all) and the user-supplied `values` (redacted). Detailed Helm release info with owned resources, resource health, Flux ownership, current `lastOperation`, `operationInsight` (active/recovered state, likely resource to inspect, suggested compare), hooks, and failed/running hook diagnostics with live Job/Pod/Event/redacted-log evidence when still available. Use `include=history,operations` for the full Helm revision trail; `include=values` for key-aware redacted user values; `include=chart,notes,versions` for [stored chart defaults, install notes and upgrade versions](#reading-charts-versions-and-notes); `include=diff,values_diff,notes_diff,resource_diff` for revision comparison. Manifest `diff` redacts Secret values while preserving key changes; `notes_diff` uses pattern-based redaction. For releases with `storageNamespace`, pass that value as `namespace`. Without access to Helm's Secrets it returns `{summary, observed, unavailable}`: the release as its objects describe it, with no status or history (see [Without access to Secrets](helm.md#without-access-to-secrets)). | `namespace` (required: Helm storage namespace), `name` (required), `include` (optional: `chart,notes,versions,values,history,operations,diff,values_diff,notes_diff,resource_diff`), `chart_path` (optional JSON pointer with `include=chart`), `diff_revision_1` (required when `include` contains a diff token) / `diff_revision_2` (optional, defaults to current) |
| `get_helm_chart` | [Versions of a chart in a configured source](#reading-charts-versions-and-notes) before it is installed, newest first, with the newest stable as `latest`. | `repository`, `chart` (both required) |
| `list_namespaces` | List all namespaces with status | (none) |
| `get_subject_permissions` | Effective RBAC permissions of a ServiceAccount / User / Group. Without `verb`/`resource`, returns the existing bindings, deduplicated flat rules, and (for SAs) Pods using it. With both fields, runs an authoritative SubjectAccessReview for a ServiceAccount and returns a focused allow/deny result; this requires the caller itself to have `create subjectaccessreviews.authorization.k8s.io`. | `kind` (required: `ServiceAccount`, `User`, or `Group`), `namespace` (required for ServiceAccount; omit for User/Group), `name` (required), `verb` + `resource` (optional pair; ServiceAccount only), `group`, `resource_namespace` (defaults to subject namespace; explicitly empty for a cluster-scoped or cluster-wide API request, not aggregation of namespace-local grants), `subresource`, `resource_name` (optional check refinements) |
| `query_prometheus` | Execute PromQL against the cluster's Prometheus (auto-discovered or `--prometheus-url`; works with PromQL-compatible backends: Thanos, VictoriaMetrics, Mimir). `type=instant` returns current values; `type=range` returns time-series history with automatic step adjustment. Empty results include a bounded list of related active metric names when a metric family can be inferred. Oversized results return a label-cardinality summary + suggested `topk` rewrite instead of raw data. Backend qualifications appear in bounded `warnings` and `infos`, with `annotationsOmitted` for overflow and `partial` when stores did not all answer; common PromQL errors include corrective hints. Every response carries `selectors`, the vector selectors the query reads (metric + label matchers), with `selectorsUnknown: true` when the query could not be tokenized and its scope must be treated as unbounded. | `query` (required), `type` (optional: `instant` default, `range`), `since` (optional, e.g. `30m`, `1h`, `24h`, `7d`; default `1h`), `start` / `end` (optional RFC3339, override `since`), `step` (optional, auto-calculated when omitted), `max_points` (optional, default 300, max 600), `timeout` (optional seconds, default 30, max 180) |
| `discover_metrics` | Discover exact metric names (enriched with type/help from Prometheus metadata) or values of one label before writing PromQL. Lists active series from the last hour; `truncated: true` means narrow the `match` selector. Scoped metric-name regex searches may include bounded `nearMisses` that the fully anchored pattern excluded, with an anchoring hint; these examples are not a complete list. On metrics served from OpenObserve, metric names can't be listed for one cluster, so the result says so in `note`; label values for a named metric still work. | `match` (PromQL series selector; required when `label` is empty), `label` (optional: list values of this label instead of metric names), `limit` (optional, default 100, max 500) |
| `get_prometheus_rules` | List Prometheus alerting/recording rules with PromQL definitions, state, labels, annotations, and active alert instances. Alert-investigation entry point: fetch the rule definition, then run its query with `query_prometheus`. | `type` (optional: `alert`, `record`), `name` / `group` (optional substring filters), `state` (optional: `firing`, `pending`, `inactive`), `limit` (optional, default 50, max 200) |
| `get_cost` | Estimated costs from OpenCost or Kubecost: namespace summary, workload/node breakdown, or summarized trend. Hourly rates and 730-hour projections; availability, scope and missing evidence are explicit. See [evidence limits](#cost-and-rightsizing-evidence-limits). | `view` (summary default, workloads, nodes, trend), `namespace` (required for workloads; filters summary/trend), `kind` + `name` (one workload), `name` (one node), `range` (trend: 6h, 24h default, 7d), `include_points` (trend only, default false), `limit` (row views: 1–100, default 20) |
| `get_rightsizing` | CPU/memory request recommendations using a 7-day Prometheus lookback. Workload scope is cheap; namespace/cluster scans run in the background for up to three minutes. Running responses include `scanId`, `scanStatus`, and `nextCall`; follow that call to retrieve progress without restarting completed batches. Scans are retained up to 15 minutes; use `refresh=true` after changes. Results prioritize evidenced safety risks, then increases, reductions, and routine reviews; ties use replica-weighted request delta. Check confidence and manual-review reasons; reductions do not directly imply bill savings. | `scope` (required: workload, namespace, cluster), `kind` + `name` (workload), `namespace` (workload or namespace scope), `namespaces` (namespace scope only, nonempty array; mutually exclusive with namespace), `include_all` (default false; workload always returns all), `classification` (scan only: reduction, increase, review, need_data, in_range), `limit` (scan only: 1–100, default 20), `scan_id` (retrieve one scan with the same scope/namespaces), `refresh` (scan only; start fresh, cannot combine with scan_id) |

Use `view: "blockers"` on `issues` (or `view=blockers` on `GET /api/issues`)
to combine workload issues that share a verified scheduling blocker on this
cluster. The response sets `scheduling_blocker_view` and returns summaries in
`scheduling_blockers` alongside the ordinary `issues` rows. Both count toward
the response limit. Namespace, kind, and CEL narrow workload issues first. A
severity filter applies to the resulting summaries and ordinary issues. Each
summary counts matching workloads backed by readable Pod and workload evidence.
Use CEL such as `severity == 'warning'` to narrow workload membership by
severity before grouping.
An inconclusive selector or unavailable Node inventory leaves the workload
issues visible.
To see a summary's workloads, use the same view and filters with its ID in
`blocker`. Send the returned `next_member_after` as `after` for the next page.
Use `get_resource` with `include: "scheduling-blocker"` (or `view=blockers`
on the REST resource issues route) to see local issues with the verified
blocker ID attached. That read concerns the requested resource. An absent ID means
Radar did not verify shared blocker membership for that issue.

API group is part of a resource's identity. Radar infers the canonical group for built-in kinds, but callers should pass `group` for a supported CRD or whenever a Kind can exist in more than one group. For example, diagnose an Argo Rollout with:

```json
{"kind":"Rollout","group":"argoproj.io","namespace":"prod","name":"checkout"}
```

This selects the Argo Rollout workload path; it does not imply that `diagnose` supports arbitrary custom resource shapes.

Missing ConfigMaps and Secrets referenced by direct Pod volumes appear in
`issues` only when a regular, init, or ephemeral container mounts that volume.

Running, non-terminating Pods blocked by a declared readiness gate appear as `readiness_failed`
after five minutes with `Ready=False/ReadinessGatesNotReady` and
`ContainersReady=True`. Each transition gets that grace, so a long startup does
not immediately become a gate failure. False, Unknown or absent declared gate conditions
qualify because the kubelet explicitly reports blocked readiness. Onset uses the later transition only when both
are known. A missing transition uses creation time only for grace; with neither
time available, no grace is assumed. Up to five minutes of future clock skew
gets grace; farther-future times establish neither grace nor onset. A separate sane recent
transition still receives its grace. The same state appears in Pod health and
summary rows.

Watched, synchronized custom resources that remain deleting appear in `issues`
as `termination_stuck`, timed from the deletion request. Radar starts no new
watches for this scan; an empty result does not establish that unwatched kinds
are healthy. These findings also feed Active Issues, AI resource/search
summaries, `get_cluster_overview` and `cluster://health`, but not the Home
dashboard's health summary.

A `Ready=False/Deleting` condition is expected during the first 10 minutes of
an actual deletion. This follows Radar's termination warning window, not a
Kubernetes deadline. Other failure conditions remain eligible under the existing
condition selector, including its suspension and whole-object generation gates.
The same window tolerates an API-server deletion timestamp slightly ahead of
Radar's clock; a farther-future timestamp does not establish expected progress.
After that window, or when deletion timing is unavailable, the condition remains
a fallback when no stuck-deletion finding is available. It never takes priority
over an independent error, including a qualified older-generation observation.
Deletion itself advances a custom resource's generation. If its top-level
`status.observedGeneration` then lags, the existing generation gate can withhold
even a pre-deletion error; only a readable stuck-deletion finding covers the
prolonged deletion until that gate clears.

Findings start at warning after 10 minutes. At 30 minutes, controller-owned
finalizers follow this policy:

| Controller evidence | Severity | Next step |
|---|---|---|
| Recognized controller is fully ready | Warning | Check logs, permissions and deletion-blocking dependencies. No removal. |
| Recognized controller is installed but not fully ready | Critical | Repair the controller so it can resume cleanup. No removal. |
| No recognized controller, or all recognized copies are scaled to zero | Warning | Restore it if it should be running. Removal may be offered conditionally. |
| Owner or controller state cannot be established | Warning | Identify and check the controller. No removal. |

A fully ready controller for any finalizer keeps a mixed-finalizer finding at
warning; repair advice for other controllers remains. In-use guards and
GC-only finalizers can reach critical at 30 minutes. Resolve their dependencies
rather than removing them; orphaning preserves dependents.
REST/UI deletes preserve a policy recorded by a `foregroundDeletion` or `orphan` finalizer; otherwise they explicitly request Background propagation, even for terminating resources or when the pre-delete read fails.

The catalog recognizes Argo CD, Flux, VictoriaMetrics and Karpenter through
known finalizer keys and workload identities. Name-only guesses for uncataloged
finalizers never establish ownership. Renamed installs and mirrors can be
recognized through published images; controller-specific identity rules are in
[`pkg/finalizers/catalog.go`](../pkg/finalizers/catalog.go).

Ordinary namespaced subjects require namespace access; Secrets also require
Secret access, and cluster-scoped subjects require list on their exact kind.
Controller evidence follows namespace access for namespaced reads and exact-kind
list for cluster-wide searches. A missing or down controller requires complete
cluster-wide Pod, Deployment,
StatefulSet and DaemonSet visibility. Incomplete inventory cannot enable removal.
A negative search is not proof of an uninstall; a controller may run elsewhere
or use an identity Radar does not recognize.

Only Flux and VictoriaMetrics currently opt into `conditional_cleanup`, separate
from `action`. It contains `condition`, `agent_guidance`, `caution`, and `removals`
with one entry per finalizer (`finalizer`, `patch_resource`, `kubectl`). An agent
may propose removal only after the user confirms intentional uninstall or a
permanent stop. The UI keeps these commands in a collapsed conditional section.

Each command defaults to a server dry run and tests the object's UID and the
finalizer at its index. Review the preview before applying; re-read after every
removal because indices change. Removal bypasses controller cleanup and can
leave Kubernetes resources, infrastructure or storage behind. Dependents with
their own finalizers can remain stuck even after the controller is restored;
older VictoriaMetrics operators place such finalizers on managed objects.

### Search coverage and CEL object filters

`search` scans typed resources (including RBAC, ServiceAccounts, NetworkPolicies,
IngressClasses, LimitRanges and ResourceQuotas) and discovered dynamic kinds,
including admission webhook configurations. A broad search covers the kinds Radar
watches. Large custom kinds that Radar doesn't watch until someone asks are searched
only when a `kind:` term names them: an explicit `kind:` query starts the existing
bounded on-demand watch and waits briefly for initial sync once CRD discovery is
ready. Leases, Endpoints and EndpointSlices, which Radar reads directly instead of
watching, are never warmed; use `list_resources` for them. Alternate built-in groups
of typed kinds are skipped, so `kind:Event` does not duplicate core Events through
`events.k8s.io`. Third-party CRDs named Event are searched normally; only built-in
Events are excluded from broad searches.

Use `kind:Event CertificateExpirationWarning` to find an Event by its reason,
or `kind:Event <text>` to search its message and the resource it concerns.
Matches include the field and an excerpt. Alternate Event APIs use the same
core Event inventory, so these searches also cover reports created through
`events.k8s.io` without returning duplicates.
In the app, an empty broad search offers **Search Events**, which keeps the
query and namespace and adds the Event kind filter. The search syntax help
also lists `kind:Event`.
The app checks `features.searchEventContent` before offering Event text search;
when connected to an older server it shows an update hint and keeps name search.

REST `GET /api/search` accepts `namespaces` (comma-separated) or `namespace`
(single); the plural parameter takes precedence. These are explicit namespace
names, combined as a union with any `ns:` terms in `q`. Hidden, missing and
outside-pin names produce the same coverage gaps as their `ns:` spelling. An
empty parsed list adds no names.

REST search defaults to `context=summary`, including navigation evidence.
`context=status`, used by Omnibar, returns cached health and authorized issue
counts without ownership, relationship-graph or live scan-target lookups;
`context=none` skips enrichment. The same three-second enrichment budget applies
to status and summary. Unrequested fields have no omission note; an unavailable
issue count is qualified by `omitted`. Older Radar versions return their full
summary for `context=status`, which still supplies the fields Omnibar needs.
MCP search keeps full summary context.

Every response includes `coverage`: `{status, narrowedBy?, gaps}`, built from the
same [gaps and codes](#resource-reads-coverage-and-errors) as resource lists. A
gap is either about kinds or about namespaces, and states both axes: `kinds`
(`{count, names}` of `{kind, group}`, an omitted group being core) and
`namespaces`, each listing every member, past its limit only counting them, or
giving an extent: `{"extent": "all"}` for every one in the search's scope, or
`{"extent": "unknown"}` when Radar can't say which. A kind gap reaches all
namespaces when the kind failed everywhere and an unknown part when only some
namespaces failed; a namespace gap reaches all kinds only when every searched
kind was excluded in those namespaces, and otherwise an unknown subset of kinds.
A gap from an unreadable catalog reaches an unknown set of kinds.
`filter_eval_failed` names `objects` whose CEL filter evaluation failed.
`findings_scan_incomplete` lists report `kinds` with
`namespaces: {"extent": "unknown"}` when the findings scan runs out of time,
because findings in unscanned reports may still match.

**`status: "partial"` means this result can't rule out a match for what you
asked: something was loading or failed, a kind or namespace you named couldn't
be searched, or the filter couldn't be evaluated on some objects. `complete`
means no such problem was reported. A broad query searches only what your
access and Radar's collection allow without listing each kind it skipped, so
`narrowedBy` says when that happened (`user_access`, `namespace_pin`,
`namespace_collection`, `kind_collection`): even a complete
search is then no proof that nothing exists outside it.** `kind_collection` means
kinds Radar isn't watching were skipped; naming one with `kind:` searches it.
`namespace_collection` means namespaces Radar doesn't collect were skipped. Result limits (`total` vs `total_matched`, MCP
`narrowHint`) are separate.

What gets reported follows from that:

- **Your access and Radar's setup are the scope of a search, not gaps in it.** A
  kind-level access, setup or query reason (`user_forbidden`, `radar_forbidden`,
  `kind_unknown`) is a gap only for a kind a `kind:` term names; on a broad query
  it adds to `narrowedBy` instead. A namespace reason is a gap only for a
  namespace an `ns:` term, a REST namespace parameter, or the MCP `namespace`
  argument names. So `ns:` alone never yields per-kind gaps, and `kind:` alone
  never yields namespace or collection-scope gaps. A named kind Radar's setup leaves out is
  `radar_kind_not_collected`. Kinds search never covers are outside every search,
  so on a broad query they don't add to `narrowedBy`: Endpoints, EndpointSlices and
  Leases, which Radar reads directly instead of watching, are `kind_not_searchable`
  (read them with `list_resources`), and APIs that can't be listed and watched are
  `kind_not_watchable`.
- **Loading and failures are always reported, folded.** All `kind_sync_pending`
  kinds become one gap whose `kinds` counts distinct kinds and names none. Each
  failure reason (`kind_sync_timed_out`, `read_error`,
  `user_permission_check_failed`, `radar_credentials_rejected`) names its kinds when
  there are at most five, and otherwise only counts them. A query with `kind:` terms
  names every kind it reports, exactly.
- **Only kinds you may read count, and your access comes first.** Your own access is
  checked before a kind's loading, failed or collection state is reported, so a kind
  you can't list never shows up as loading for you, and a named kind that neither
  you nor Radar can read is `user_forbidden` (yours to fix). Radar's own denial
  (`radar_forbidden`) is reported only when you could read the kind. A kind
  search never covers (`kind_not_searchable`, `kind_not_watchable`) is reported
  without a permission check.
- **While discovery is loading** (API discovery, or the CRD discovery that decides
  which custom kinds Radar watches), the response carries a `kind_sync_pending`
  gap whose kinds are `{"extent": "unknown"}` (the set isn't known yet) and no `kind_unknown`: a `kind:`
  term that matched nothing may simply not be discovered yet. When API discovery
  failed for some groups, or its last refresh failed and retained an older snapshot,
  an unmatched `kind:` term is still `kind_unknown`, beside a `read_error` gap whose
  kinds are unknown: the kind may live in a group Radar couldn't discover. For broad searches, incomplete discovery adds `kind_collection`
  to `narrowedBy`. Search reads the in-memory discovery snapshot without refreshing it.
- **A kind Radar doesn't watch yet narrows a broad search** (`kind_collection`),
  for example one too large to watch eagerly; a `kind:` term warms it and reports
  what happens. An access check Radar is still retrying is `kind_sync_pending`;
  one that failed for a reason other than a refusal, or never answered once its
  retries ran out, is `read_error`, which naming the kind retries. Neither is read
  as a deliberate limit. A watch that started but hasn't finished loading by its
  deadline is `kind_sync_timed_out`, which naming the kind can't restart. A
  namespace Radar's own credentials can't list stays outside its collection: on a
  broad search it adds `namespace_collection` to `narrowedBy`, and it is
  `radar_namespace_not_collected` when an `ns:` term names it.
- **Named kinds may warm within one shared two-second deadline.** Broad searches
  do not wait for warm-up. Kinds still loading are reported as `kind_sync_pending`.
  Optional list/search enrichment has a separate three-second budget, including authorization.
  Rows retain health and prepared issue counts after expiry; `omitted` qualifies unfinished fields
  with `budget_exceeded`. Failed or saturated preparation can also omit issue counts, rather than
  imply zero. See [enrichment semantics](ownership.md#the-top-controller).
- **A kind Radar watches namespace by namespace is searched where it has
  loaded.** A namespace whose informer is still loading is a `kind_sync_pending`
  gap for the kind, and the namespaces that are ready still contribute hits.
- **When your namespace access couldn't be determined**, namespaced kinds are not
  searched (fail closed) and the result reports `user_permission_check_failed` (per named
  kind, or one gap whose kinds are unknown), never a namespace code.

| Code | Reported | Meaning | Next step |
|---|---|---|---|
| `kind_sync_pending` | always (folded) | The kind or discovery is still loading, or warming ran out of time. | Retry in a few seconds. |
| `kind_sync_timed_out` | always (folded) | The kind's initial load missed its deadline; Radar keeps trying. | Retry later; if it persists, inspect Radar's connection and list/watch access. |
| `read_error` | always (folded) | A list or discovery failure, or an access check that failed or never answered. | Retry; on a broad search, `kind:` re-checks the kind. |
| `user_permission_check_failed` | always (folded) | Radar could not complete your permission check and failed closed. This is not a denial; authorized namespaces still contribute hits. | Retry. |
| `radar_credentials_rejected` | always (folded) | Kubernetes rejected Radar's own credentials for the kind. | Whoever runs Radar checks its credentials. |
| `user_forbidden` | named `kind:` | Your role cannot list the kind in some or all of the searched namespaces. | Ask for access; authorized namespaces still contribute hits. |
| `radar_forbidden` | named `kind:` | Kubernetes refused Radar's own identity for the kind. | Fix Radar's access; granting the caller access does not help. |
| `radar_kind_not_collected` | named `kind:` | Radar's setup leaves the kind out. | Use `list_resources`, or change Radar's collection. |
| `kind_not_searchable` | named `kind:` | Search doesn't cover the kind: Radar reads Endpoints, EndpointSlices and Leases directly instead of watching them. | Use `list_resources` or `get_resource`. |
| `kind_not_watchable` | named `kind:` | The API can't be listed and watched, so Radar can't collect it. | Read it from the Kubernetes API directly; warming will not help. |
| `kind_unknown` | named `kind:` | A `kind:` term matched no kind in the discovered catalog: it isn't installed on this cluster, or it is misspelled. Reported in your spelling. | Check the spelling, and whether the API is installed here. |
| `namespace_not_found` | named `ns:` | The namespace doesn't exist on this cluster. Only a caller who can see every namespace is told this. | Check the name. |
| `user_namespace_not_visible` | named `ns:` | The namespace isn't among the namespaces you can see, or doesn't exist; the code doesn't say which. | Use a namespace you can see, or ask for access. |
| `outside_namespace_pin` | named `ns:` | Radar's `--namespace-scope` pin leaves the namespace out. | Radar's `--namespace-scope` setting. |
| `radar_namespace_not_collected` | named `ns:` | Radar's cache left kinds unsearched there: `kinds.extent` is `all` only if every searched kind was excluded, otherwise `unknown`. | Widen Radar's collection. |
| `filter_eval_failed` | when the filter fails | The `filter=` expression couldn't be evaluated on some objects Radar read. | Guard missing fields with `has()`. |
| `findings_scan_incomplete` | when the findings search ran out of time | Radar stopped searching Trivy report findings when its time budget ran out, so a CVE or package may be in a report it left out. | Narrow with `kind:`, `ns:` or a more specific term. |

A namespace gap lists the namespaces you named where kinds were missed for that
reason, once per code, never per kind. Every combination of its axes was missed;
`kinds: {"extent": "unknown"}` does not qualify kinds successfully searched there.
A named namespace that doesn't exist is
`namespace_not_found` for a caller whose RBAC covers every namespace, never
searched to a silent empty answer or blamed on the pin (Radar watches
Namespaces cluster-wide, even under the pin; when it can't list them, existence is
unknown and the namespace is treated as existing). For anyone else existence is
never checked, so a namespace outside your RBAC is `user_namespace_not_visible`
whether or not it exists. Kubernetes refusing Radar's own identity is
`radar_forbidden` or `radar_credentials_rejected`: either way it is Radar's access
to fix, not yours.

On a broad search, read-error hints suggest a `kind:` search to re-check; a search that already names the kind reports the failure without
suggesting the same query.

On MCP, a partial result also carries `coverageHint`: an explanation per reason
present, most actionable first (a typo, an unsearchable kind, a failing filter,
loading), at most three sentences and then `+N more reasons.`. A narrowed broad
search with no hits carries one too, saying it doesn't rule out matches outside
your access and Radar's collection (and suggesting `kind:<Kind>` in `query` when
`kind_collection` narrowed it). When a broad search with `kind_collection`
narrowing uses a CEL `filter` referencing `apiVersion` or `kind`, `coverageHint`
clarifies that CEL only filters already-collected kinds and does not widen
collection. A search with hits says so when Radar
collects some kinds only in some namespaces, or is pinned to one, since those
limits come from how Radar is installed; the caller's own access is not
repeated. A named kind denied across the whole
namespace scope suggests trying `ns:<namespace>`; namespace access may differ,
so this is a suggestion, not a promise of access. REST never carries it.
The response is one JSON value, with human-readable `coverageHint` and
`narrowHint` (when present) before the hits, as with `list_resources`.

```json
{"coverageHint": "37 kinds were still loading; retry in a few seconds before concluding absence.",
 "coverage": {"status": "partial", "gaps": [{"code": "kind_sync_pending", "action": "retry", "kinds": {"count": 37}, "namespaces": {"extent": "all"}}]}, …}
{"coverageHint": "Your access doesn't include all Secrets; this result says nothing about the rest. Try narrowing with ns:<namespace>.",
 "coverage": {"status": "partial", "gaps": [{"code": "user_forbidden", "action": "user_access", "kinds": {"count": 1, "names": [{"kind": "Secret"}]}, "namespaces": {"extent": "all"}}]}, …}
{"coverageHint": "Namespace 'payments-prd' doesn't exist on this cluster.",
 "coverage": {"status": "partial", "gaps": [{"code": "namespace_not_found", "action": "change_request", "kinds": {"extent": "all"}, "namespaces": {"count": 1, "names": ["payments-prd"]}}]}, …}
{"coverageHint": "No matches within what your access and Radar's collection cover; that does not rule out matches outside them.",
 "coverage": {"status": "complete", "narrowedBy": ["user_access"], "gaps": []}, …}
{"coverageHint": "For some kinds, Radar searches only the namespaces it collects; matches for them elsewhere aren't included.",
 "coverage": {"status": "complete", "narrowedBy": ["namespace_collection"], "gaps": []}, "hits": [ … ]}
```

`ns:` (and the MCP `namespace` argument) restricts namespaced kinds. A broad `ns:`
query covers namespaced objects only. A cluster-scoped kind named with `kind:`
ignores `ns:`, as kubectl ignores `-n` for it. RBAC namespace limits and
`--namespace-scope` never hide cluster-scoped objects: each cluster-scoped
kind is gated only by the caller's own list permission for it.
Coverage is bounded by the discovered catalog; it cannot describe undiscovered APIs.
Explicit searches share one two-second warmup deadline across matching dynamic
kinds and namespaces, including permission probes and initial sync. The deadline
bounds only how long the search waits: a permission probe other requests share
keeps running, and the watch it grants still starts. A requested namespace can start
its own watch even when another namespace is already cached. Unfinished warming
reports `kind_sync_pending` and preserves cached hits from covered namespaces.
Readiness is judged per namespace: a namespace whose watch is still loading reports
`kind_sync_pending` (`kind_sync_timed_out` once it misses its deadline) without hiding
hits from namespaces that are ready.

Ordinary namespaced kinds, including dynamic CRDs, use the same namespace visibility
policy as resource lists. Secrets, Roles, RoleBindings, LimitRanges, Trivy reports, MetalLB BGPPeers, kagent RemoteMCPServers, ModelConfigs, Harnesses and SandboxTemplates, External Secrets Fakes, GeneratorStates, ClusterGenerators and Webhooks, Logging operator Outputs, ClusterOutputs, SyslogNGOutputs and SyslogNGClusterOutputs, and ClickHouse installations, installation templates and operator configurations
use exact caller list gates. These gates try one cluster-wide check, then bounded parallel namespace
checks only after a denial. Cluster-scoped kinds use an exact cluster-scoped check.

`features.searchCoverage` advertises the coverage response and `object` binding so
embedding hosts can gate them when connected to an older Radar.

CEL exposes `object` (the cached object with Secret data/stringData removed)
alongside the existing `kind`,
`apiVersion`, `metadata`, `spec`, `status`, `labels` and `annotations` shortcuts,
and `report`: a Trivy report's findings, empty for every other object.
Shortcuts project from that same object, preserving fields such as node placement,
Pod IPs, UIDs, generations, finalizers and environment values, with the secrets in them
replaced by `[REDACTED]`. Core Secret
`data`/`stringData` are structurally absent. For `api.kagent.dev` objects, free-text
matches, snippets and CEL filters all use [kagent's credential redaction](integrations.md#kagent).
`metadata.namespace` is `""` for cluster-scoped objects. Other missing fields retain
CEL's normal error semantics; no optional-type extensions are enabled.

Examples:

- RBAC top-level fields: `has(object.subjects) && object.subjects.exists(s, s.kind == "ServiceAccount")`
- Label membership: `"app" in labels && labels["app"] == "cart"`
- Multi-source Argo: `kind == "Application" && has(spec.sources) && spec.sources.exists(s, has(s.repoURL) && s.repoURL.contains("github.com"))`

`has()` takes a field selection (`has(object.subjects)`), not a bare variable
(`has(subjects)`). Use map membership for label keys. Kubernetes omits fields that
are zero or empty (`status.readyReplicas` on a Deployment with none ready), so guard
them with `has()`, and match a zero with `!has(x) || x == 0` under a kind check, since
the bare form also matches every object without that field. Deployments with zero or
unreported ready replicas:
`kind == "Deployment" && (!has(status.readyReplicas) || status.readyReplicas == 0)`. Evaluation/activation errors make the result partial, preserve
`filter_errors` and `filter_error_sample`, and add a `filter_eval_failed` gap whose
`objects` name the failing `{kind, group, namespace, name}` refs (no namespace at
cluster scope) when there are at most 20, and otherwise only count them.
Surviving hits remain available. A valid false predicate is an ordinary non-match.

Issue `hazard`, when present, warns what the suggested or most obvious action could destroy or take over. Today GitOps issues set it when a sync would prune every managed resource or take over another Application's resource. Keep it visible alongside any replacement diagnosis or next step. The complete `action` retains the warning for text consumers. Optional `action_primary`, `action_secondary_title`, and `action_secondary` separate progressive guidance; for `SharedResourceWarning`, secondary entries are ordered move steps, starting with checking `FailOnSharedResource=true` before pausing the current tracker. Stop if takeover is not intended and allowed.

For `issues`, `unchecked_sources` lists the issue sources Radar couldn't check for this answer, so their issues may be missing; don't read the response as healthy for them. Sources: `helm` (failed or stuck Helm releases), `resources` (built-in kinds such as Pods, workloads, PVCs, HPAs and Nodes), `custom_resources` (failing conditions on custom resources), `karpenter` (NodePools, NodeClasses, NodeClaims) and `kueue` (runs Kueue won't admit or stopped, and queues that admit nothing). Reasons: `read_failed` (the read, or a permission check it depended on, failed; also used when one entry's namespaces failed for different reasons), `kind_sync_pending` (still loading, for example right after Radar starts; ask again shortly), `kind_sync_failed` (loading stalled), `collector_access_denied` (Kubernetes refused Radar's own identity, so the caller's permissions can't fix it), `collection_disabled_by_policy` (an operator turned off Radar's Secret access with `rbac.secretAccess: none`, so Helm releases stored in Secrets aren't checked for background callers), `radar_namespace_protected` (Radar never reads Helm's Secrets in its own namespace, whoever asks; expected, not a failure), and `caller_access_denied` (a check needs kinds the caller may not read). A source can have several entries, one per reason, so read all of them. `get_resource`'s `resourceContext.issueSummary.unchecked` carries the gaps Radar attributes to that resource (count can then be 0): its empty issue list is not established. Its absence is not a completeness guarantee. An entry may carry `kinds` (the input kinds that couldn't be read or checked; findings on resources that depend on them may be missing too) and `namespaces` (the gap is limited to those namespaces, whether their read failed, was refused, or wasn't attempted because the caller can't read there; the rest are complete unless another entry names them). Treat any other source or reason as unchecked too. Read `timing_summary` when present; it explains timing combinations that are easy to misread without schema context. The raw provenance fields remain available for filtering. `first_seen` is an evidence-backed lower bound, `onset_unknown` means no contributing signal has a known onset, and `resource_created_at` is resource-age context rather than issue age. A missing `first_seen` is exposed to CEL as `0`; require `first_seen != 0` for any age filter, and also require `onset_coverage_unknown == 0` when the whole row must have exact timing.

Admission webhook configurations list declared in-cluster Service backends in
`dependencies`, even when a readable target is absent. A core Service lists
readable `MutatingWebhookConfiguration` and `ValidatingWebhookConfiguration`
consumers from `admissionregistration.k8s.io` in `dependents`. URL targets and
CRD conversion webhooks are excluded. These references do not establish
reachability, TLS validity or webhook health.

Incomplete admission webhook inventories mark `dependents` in `omitted` with
`cache_cold` (loading or not yet observed), `rbac_denied` (access denied) or
`unavailable` (failed or unsupported reads). Available matches remain listed;
an empty result with an omission does not establish that no webhook uses the
Service.

Resource context distinguishes observed dependency references (`dependencies` and
`dependents`) from autoscalers (`scaledBy`). A Certificate depends on its issuer;
it does not scale it. These references carry API group and namespace identity,
are filtered by the caller's reference permissions, and do not establish that
a controller has successfully reconciled the dependency.

`ruleReferences` and `ruleReferrers` are the links the org's
[relationship rules](configuration.md#custom-relationship-rules) declare: what
the resource names through a rule, and what names it through one, each with
the rule's `label` when it has one. A rule records only that a field names an
object, so these never stand for a dependency, routing or management; the
label is the author's word for the link.

In MCP and REST AI resource context, `dependencies`, `dependents`,
`exposedBy`, `backends`, `selectedBy`, `protects`, `healthChecks`,
`stagedPolicies`, `monitors`, `monitorTargets`, `scaledBy`, `managedBy`,
`ruleReferences`, `ruleReferrers`, `ingressSummary.backendServices` and `cronJobSummary.activeJobs` each preview up
to 20 distinct readable references. Radar samples API groups and kinds in turn.
A readable top controller has a reserved place in `managedBy`. A field marked
`budget_exceeded` in `resourceContext.omitted` has an unknown total. Radar
either found another readable reference or left a permission tuple unchecked
after 80 distinct (group, kind, namespace) decisions for that field. Relationship
sources can make additional checks while collecting candidates. Even an empty
preview can carry this marker. In `get_resource` and `diagnose`, one warning
names the clipped fields and how to get more of one. It omits the `exposes`
alias when the list includes `exposedBy` or `backends`. An explicit denial
records `rbac_denied` and a failed check records `unavailable`. These reasons
can appear together. Unreadable spec generators leave no individual trace in
`managedBy`.

To get more of a clipped field, call `get_resource` for the same resource with
`relationship` set to the field, for example `relationship="dependents"`. That
field then holds up to 200 readable references, with an access-check limit of
800 decisions; every other field keeps its usual preview. `exposes` can't be
expanded: ask for `exposedBy` or `backends`. If the expanded field is clipped again, the warning
says the total is unknown and that Radar can't list more. `relationship` needs
resource context, so it can't be combined with `context=none`.

Storage context uses the same caller-scoped Storage family answers as the drawer. A PVC depends on its
declared PV and StorageClass, including a Pending claim with no volume yet; a PV
depends on its StorageClass and lists its claim as a dependent; a StorageClass
lists its PVs and the claims that declare it. Sampling across kinds leaves room
for volumes even when a StorageClass has hundreds of readable claims. When Radar
is still loading volumes or claims, or doesn't collect claims in every namespace,
a StorageClass's `dependents` are marked `cache_cold` or `unavailable`: an empty
list then doesn't mean the class is unused. These are declarations, not proof
that provisioning, binding or mounting succeeded.

A KEDA ScaledObject summary's `target` includes its API group, for example `Deployment (apps)/web`. Missing or empty target kind and API version default to `Deployment` and `apps/v1`; a `Rollout` target without an API version is reported as `Rollout (apps)/worker`.

A paused ScaledObject or ScaledJob reports the pause in `status`: `Paused`, `Paused at 3 replicas`, `Scale-in paused`, `Scale-out paused` or `Scale-in/out paused`. `Paused, 3 replicas requested` means scaling is paused but KEDA hasn't recorded that count. `Pause requested`, `Pause requested at 5 replicas` and `Resume requested` mean KEDA hasn't confirmed the change. Its `summaryContext.health` is `neutral`. A failed check (`Ready=False`) is reported instead of any pause. An active fallback is reported as `Fallback` with `unhealthy` health, unless KEDA reports a full pause.

HPA `hpaSummary.metrics` matches current values to targets by source and selector. Targets without a current value have `status: missing`; unmatched observations have `status: status_only`. Core Namespace metric names use the HPA's namespace.

Resource context exposes routing direction through `exposedBy` (upstream
resources routing to this resource, including entrypoints reached through a
selecting Service) and `backends` (resources this routes to). The compatibility
field `exposes` is the deduplicated union of both displayed previews (up to
40 references, more when one direction is expanded) and inherits omissions from either direction. Pod containment
shortcuts on Deployments and Nodes are excluded from routing backends. All three
fields carry exact group/kind/namespace/name references readable by the caller. Monitoring uses `monitors` and
`monitorTargets`; policy selections use `protects`, while non-enforcing staged
policies use `stagedPolicies` rather than `selectedBy`. Cluster API Clusters
expose their `healthChecks`; a MachineHealthCheck's Cluster is a dependency.

Resource context's `uses` includes declared PodSpec references from regular,
init and ephemeral containers, projected volumes, image-pull credentials and
volume-driver credentials. It lists each declaration whether or not Radar holds
the object it names, so `omitted` marks a `uses.*` field only when Radar couldn't
read the subject's own spec, never because a declared kind isn't collected or is
still loading. `referencedBy` on core ConfigMaps, Secrets, PVCs and
ServiceAccounts includes both workload templates and actual Pods, including
controlled Pods whose admitted spec may differ from the current template.
ReplicaSet templates remain separate evidence, except that a ReplicaSet scaled
to zero, usually a Deployment's revision kept for rollback, is not counted: an
object only such revisions name reads as unreferenced. `get_resource` on that
ReplicaSet still lists its own template's `uses`. References are scoped and
permission-filtered, with field paths and a bounded visible-only count; they
describe declarations rather than proving a successful mount or active read.
Capped results round-robin readable resource kinds, preserving examples of
workload templates, revision templates and admitted Pods even with many replicas.
If any consumer inventory fails, `omitted` marks `referencedBy` as `unavailable`.
References from inventories that loaded remain available; an empty result with
this omission does not establish that no consumers exist.
Only named PodSpec declarations are included: implicit workload defaults and
template-generated PVC names are not inferred. An absent omission does not by
itself establish cache freshness or complete namespace coverage.

Resource context's `ingressSummary.tlsSecrets` lists named TLS Secrets in the
Ingress's namespace, including ones the caller may not read, which carry
`state` (see [References you can't read](#references-you-cant-read)). A
Secret's `referencedBy` includes readable Ingresses with
the path `spec.tls[].secretName`. Resource-view topology links only observed,
visible TLS Secrets. Empty Secret names do not resolve controller defaults.

In a workload's `appReferences.serviceEnv`, `value` is the normalized endpoint.
For a split host and port, `env` identifies the host variable and `portEnv`
identifies the variable supplying `referencedPort`. The message shows the
assignments when they match the normalized values. Ambiguous declarations
get no port attribution.

When a Service's selected Pods come from more than one workload, resource
context's `serviceSummary.workloads` lists each workload with its Pod and ready
counts, and `diagnose` adds the same breakdown to the Pods hop as an info finding,
for example "Selects 2 pods from 2 workloads: frontend (1), search (1)". This is
context only. Workloads the caller can't read are withheld, and `omitted` says so.

Radar leaves out the "Selector matches no pods" issue and the matching audit finding when a
Service selects no Pods, at least one DaemonSet matches its selector, and every matching
DaemonSet currently wants none because no node matches it (a Windows or GPU agent on a cluster
without such nodes). A matching Deployment, StatefulSet or Argo Rollout rules this out, and
Radar must be able to read all of these kinds and Pods in the namespace. Resource context then
reports `serviceSummary.selectedPods.total: 0` and
`serviceSummary.daemonSetHasNoMatchingNodes: true` instead of the `no_selected_pods` warning,
and a reachability trace or `diagnose` reports `svc:daemonset-no-nodes` on the Service.

Radar raises a `service_mixed_backends` warning, never critical, and resource
context adds the `mixed_backends` warning with the same sentence in
`serviceSummary.mixedBackends`, only when the workloads that receive traffic don't
all serve the Service:

- **Different applications**: they share no image, compared by name without
  registry, tag or digest. "Service X routes to N different applications (…)".
- **A port some don't declare**: some declare the numeric targetPort while others
  declare other ports but not it. "Service X routes to N workloads; Y's pods don't
  declare port P".

For a mismatch, the Pods hop can include `currentTemplateMatchesSelector` on
a workload row. The Service selects the live Pods. A false value means the
current template lacks a matching label, which can happen during a rollout.
Both fields require a complete Pod list. All selected Pods in the row must
receive traffic and trace to the same readable Deployment, StatefulSet or
DaemonSet by UID. For one numeric port gap, the affected row can also include
`declaredPorts` when all replicas agree on up to four same-protocol ports
in a single regular container. A declaration alone cannot confirm a listener.

Deliberate setups stay quiet: stable and canary Deployments, blue/green cutovers,
Argo Rollouts, versions of one app (a shared `app` label and a `version` label on
every Pod), mesh sidecars and headless Services. A new tag or registry is the
same image, and a workload that declares no ports is not evidence. In the MCP `issues` tool
the warning's `correlated_changes` show recent edits to the Service, such as a
selector change.

ServiceAccount `serviceAccountSummary.secretRefs` and
`serviceAccountSummary.imagePullSecrets` list the Secrets the ServiceAccount
declares in each role, capped at 20 references per field; one the caller may not
read carries `state`, as above.
A Secret's `referencedBy` includes declaring ServiceAccounts with `secrets[]`
and `imagePullSecrets[]` paths. When Radar is still loading the Secret's
namespace's ServiceAccounts, failed to, or doesn't collect them there,
`referencedBy` is marked in `omitted` with `cache_cold` or `unavailable`. These declarations do not establish Pod use. Projected bound
tokens are not Secret references.

### Write Tools

| Tool | Description | Parameters |
|------|-------------|------------|
| `manage_helm` | [Native Helm install, upgrade, rollback and uninstall](#manage_helm), with an advisory preview for upgrade and rollback and a preview-then-confirm uninstall. | `action`, `namespace`, `name`; per action `chart`, `repository`, `version`, `values`, `replace_values`, `dry_run`, `expected_revision`, `revision`, `confirm` |
| `apply_resource` | Create or update a Kubernetes resource from YAML. Supports multi-document YAML, per-document partial-failure results, server-side dry-run preview, and SSA ownership-conflict reporting. Secret verification shows key names and omits values. A dry run previews up to 12 changes when the initial read succeeds or confirms the object is absent. If more changes exist, `previewDiff.truncated` is true. | `yaml` (required), `mode` (optional: `apply` or `create`, default `apply`), `dry_run` (optional, default false), `namespace` (optional, override), `verify` (optional, default true: real mutations return post-mutation state, submitted-vs-live diff, workload rollout/pods, and related issues; dry runs return a preview diff), `force` (optional, default false: take SSA field ownership from other managers) |
| `patch_resource` | Patch one existing Kubernetes resource with JSON Patch, JSON Merge Patch, or strategic merge patch. Use for precise field/list edits when you know the exact path and do not want to rewrite the full manifest or take broad server-side-apply ownership. Strategic patch is for built-in Kubernetes kinds and name-keyed list edits, such as changing one container. JSON Patch cannot move or copy Secret values outside `data` or `stringData` or relocate an applied manifest on a Secret. Secret verification shows key names and omits values. A dry run previews up to 12 changes when the initial read succeeds. If more changes exist, `previewDiff.truncated` is true. Kubernetes folds `stringData` into `data`, so JSON Patch checks on Secret `stringData` paths report `not_checked`. | `kind` (required), `name` (required), `namespace` (required for namespaced resources), `group` (optional), `patch_type` (optional: `json` default, `merge`, or `strategic`), `patch` (required JSON string), `dry_run` (optional), `verify` (optional, default true: real mutations return compact post-patch state and JSON Patch field checks; dry runs return a preview diff) |
| `manage_workload` | Restart, scale, or rollback a Deployment, StatefulSet, DaemonSet, or Argo Rollout, or pause and resume a Deployment's rollouts. A restart returns `status: ok` when Kubernetes stores the requested Pod template annotation `kubectl.kubernetes.io/restartedAt` or Rollout `spec.restartAt`. OnDelete leaves existing Pods in place and a StatefulSet partition can exclude Pods. If `status: unconfirmed`, check the marker and Pod creation times before retrying. Note: `scale` is not supported for DaemonSets; scaling a StatefulSet down whose `persistentVolumeClaimRetentionPolicy.whenScaled` is `Delete` also deletes the claims created for the removed pods, and the result says so in `warnings`, after the write, naming up to five when the caller can list them; `pause` and `resume` set `spec.paused` and are Deployment only (a rollback is refused while paused; repeating either changes nothing). Roll back a native Helm release's workload as the release with `manage_helm` rollback where it's available: rolling back the workload alone leaves Helm's record stale, and the next upgrade reapplies the old template. On a Rollout, `rollback` rewrites the pod template and therefore starts a **new** rollout that re-runs every canary step, pause, and analysis — use `manage_rollout` `abort` to revert traffic immediately, or follow the rollback with `promote-full`. | `action` (required: `restart`, `scale`, `rollback`, `pause`, `resume`), `kind` (required), `namespace` (required), `name` (required), `replicas` (for scale), `revision` (for rollback — enumerate with `get_resource include=revisions`) |
| `manage_rollout` | Drive an Argo Rollout's progressive delivery — the verbs with no Deployment equivalent. Omitted from `tools/list` once discovery confirms Argo Rollouts (`argoproj.io` `Rollout`) is not served (kept listed while discovery is incomplete); clients that connected before Radar discovered a newly installed Argo Rollouts see it on a subsequent `tools/list` after discovery refreshes. `abort` reverts traffic to the last stable version at once without touching spec and stays aborted until retried (the incident-response verb); `retry` clears an abort; `promote` clears the current pause to advance one step; `promote-full` skips all remaining steps, pauses, and analysis (emergency hotfix) — it waits for the controller to observe the current pod template first, so straight after a rollback it may report that the controller has not caught up, which is safe to retry; `skip-step` advances exactly one canary step (canary only). Rollback / restart / scale go through `manage_workload` with `kind=rollout`. | `action` (required: `abort`, `retry`, `promote`, `promote-full`, `skip-step`), `namespace` (required), `name` (required) |
| `manage_cronjob` | Trigger, suspend, or resume a CronJob | `action` (required: `trigger`, `suspend`, `resume`), `namespace` (required), `name` (required), `job_name` (optional, `trigger` only: name for the new Job; omitted, the API server generates `<cronjob>-manual-xxxxx`) |
| `manage_gitops` | Manage Argo CD and Flux resources — sync, refresh, terminate, suspend, resume, rollback (Argo), reconcile (Flux), reconcile-with-source (Flux). Omitted from `tools/list` once discovery confirms neither Argo CD (`argoproj.io` `Application`) nor any supported Flux CRD is served (kept listed while discovery is incomplete); clients that connected before Radar discovered a newly installed GitOps controller see it on a subsequent `tools/list` after discovery refreshes. | `action` (required: `sync`, `refresh`, `terminate`, `rollback`, `reconcile`, `sync-with-source`, `suspend`, `resume`), `tool` (required: `argocd` or `fluxcd`), `namespace` (required), `name` (required), `kind` (FluxCD only). For `sync`: `revision` (single-source; omit to deploy the last-compared revision; a different revision is refused while auto-sync is on unless `dry_run`), `prune` (default false), `dry_run`, `force`, `apply_only`, `sync_options` (omit to use the Application's own; a list replaces them). For `rollback` (Argo only): `history_id` (required; the first history entry is 0), `prune`, `dry_run`; refused while the Application has auto-sync enabled; before Argo CD 2.12, rollback across a single-source/multi-source change or of a multi-source entry can deploy the wrong revisions or render nothing; with prune, it can delete resources. This warning applies when the current Application uses `spec.sources` too; Radar does not refuse on controller-version grounds. Per-action input validation rejects flags that don't apply to the action (e.g. `force` on `suspend`) so callers fail loudly instead of silently. |
| `manage_sveltos` | [Pause or resume a Sveltos profile](#sveltos-delivery). Listed when discovery finds Profile or ClusterProfile, or while discovery is incomplete. Resume can remove deployed resources. | `action` (pause or resume), `kind` (Profile or ClusterProfile), `name`, `namespace` (Profile only). Preview with `dry_run=true`, then pass `previewDigest` as `preview_digest` to resume. |
| `manage_node` | Cordon, uncordon, or drain a Kubernetes node. A drain waits by default until the evicted and any already-terminating pods (`terminatingPods`, waited on without redundant eviction calls) are deleted, and reports `outcome` as `complete`, `incomplete`, `unconfirmed` or `started`. Incomplete/unconfirmed results return `partial`: check `errors`, observed `pendingPods`, `unconfirmedPods` and `verificationError`. Expected DaemonSet, static and terminal exclusions are listed in `skippedPods` with `expectedSkip: true`; they do not prevent completion. Completion confirms required workload removal, not overall shutdown safety | `action` (required: `cordon`, `uncordon`, `drain`), `name` (required), `delete_empty_dir_data` (optional, default true), `force` (optional), `wait_for_deletion` (optional, default true), `timeout` (optional, seconds; default 2 minutes when waiting, 60 otherwise) |

When `patch_resource` or `apply_resource` verifies a Deployment after a write, `verification.rollout.replicas` is the controller's `status.replicas` count, including old replicas (zero when omitted). A dry run omits the rollout snapshot.

`complete` requires the controller to have observed the current generation. Total, updated and available replicas must each match the target, with none unavailable. Terminating Pods may still exist. A successful `wait_for` can precede scale-down to the target.

Optional write tools (off by default):

| Tool | Description | Parameters |
| --- | --- | --- |
| `exec_pod` | [One non-interactive container command](#exec_pod), enabled by `--mcp-exec-tools` | `namespace`, `name`, `command` (required argv array); `kind`, `container`, `timeout_seconds` (optional) |
| `curl_service` | [One credential-free in-cluster Service GET](#curl_service), enabled by `--mcp-http-tools` | `namespace`, `name`, numeric `port`; optional `scheme`, `path` |

### Naming a new tool parameter

A tool's arguments are what an agent has to get right to call it, so a new parameter follows these conventions:

- **Object identity:** `kind`, `group`, `namespace`, `name`.
- **Durations:** a deadline is an integer `timeout_seconds`; a lookback window is `since`, a duration string such as `1h`.
- **`force`** only in the meaning `kubectl --force` has for that operation (replace for `manage_gitops`, evict unmanaged pods for `manage_node`). Taking server-side-apply field ownership is `force_conflicts`.
- **`include`** is a comma-separated list of optional extras (`get_resource`, `get_helm_release`). A parameter that picks one of several modes gets its own name.
- **Lists** are JSON arrays, not comma-separated strings.
- **A closed set of values** is a schema `enum`, which needs a hand-written input schema (see `cost_rightsizing_schema.go`); the argument repair then fixes letter case before validation.
- **`dry_run`** previews without changing anything and defaults to false, except where a preview is mandatory (`delete_resource`).
- Names are snake_case (`TestParameterNamingStaysConsistent` enforces it).

Older parameters that predate these conventions keep their names: `timeout` on `manage_node` and `query_prometheus`, `force` on `apply_resource`, `search`'s `include` (one of `summary`, `raw`, `none`, matching the REST search API), the comma-separated `kind` and `severity` of `issues` and `fixed_in` of `get_runtime_versions`, and `get_cost`'s `range` (an enum of windows, not `since`). Most closed sets described only in prose, such as `apply_resource`'s `mode` and `query_prometheus`'s `type`, still match exactly, case included. Renaming an existing parameter is not free even with an alias for the old name: Radar Hub serves one merged tool catalog across clusters that may run different Radar versions, so an agent that sees the new name can send it to a cluster whose older Radar rejects it.

## Related findings in resource context

Resource context can include `relatedFindings`: independently scoped groups of current findings, separate from the parent's health and issue count. Each group's `associatedVia` is its local association anchor and `kinds` identifies the selected resource kinds; each finding keeps its own subject and ID. `checked` counts authorized resource snapshots, not findings; `unknown` counts snapshots the producer could not assess. Neither count implies health. `gaps` describes inventory-read limitations; `truncated` means findings were omitted from output. No prose field is required. An absent or empty list means no groups were supplied; absent findings never establish recovery. Neutral operator facts, resource management and explicit endpoint observations retain their own existing contracts.

## Neighborhoods

`get_neighborhood` (and `GET /api/ai/neighborhood/{kind}/{namespace}/{name}`) walks the relation families out from one root, hop by hop, admitting only objects the caller may read, and also draws what the last hop's objects declare of one another. A related object the caller may not read is left out and noted only as one `omitted` entry. Within `max_nodes`, each hop admits what manages an object first, then what exposes, protects or configures it, then what it manages and its replicas, the root's own descendants before a neighbor's; a cut answer sets `truncated`. A root the caller may read but Radar can't answers with the read's code (and on REST its status) instead of "not found": `kind_sync_pending` while its kind loads (a custom kind nothing has watched yet starts loading on the first request), `radar_kind_not_collected`, `radar_forbidden`, or `cluster_connecting` before discovery has answered; a walk past its deadline is a timeout (504 on REST) with a hint to narrow it.

## Positive evidence for the original issue

On the per-resource HTTP endpoint, request `?coverage=1&recoveryFor=<category>` with the original issue's Radar category. The response retains the usual issue list and coverage. The optional `recovery` object contains the target's Kubernetes `createdAt` and a short `summary` of the observation. A client matching a saved issue should check its identity, current detector result, read coverage and target continuity before reporting that the symptom cleared.

Local Radar and Hub both use this evidence for Findings in an issue-linked investigation. Local Radar validates the issue at admission and keeps its snapshot in existing local investigation history. Findings refreshes the status while visible. The read does not start an agent or persist a recovery verdict. In a verification turn, the agent re-reads evidence for the original symptom and reports what remains uncertain. An embedding host shows this status only by passing `originalIssueRecovery` to `RadarApp`; standalone Radar passes it.

### After a scale

When a safeguarded local Apply confirms a single `manage_workload` scale, Radar records the UID from the patch response, the response time and the requested replica count. The automatic verification turn checks three things before accepting a healthy assessment.

1. **Did the change take effect?** A fresh `get_resource` identity read and a completed `wait_for` rollout must agree on the workload, UID and generation. The controller must have observed that generation and the requested, current and ready counts must agree. This includes a request for zero replicas. Argo Rollouts need a numeric observed generation.
2. **Did the detected issue clear?** If the investigation started from a detected issue, Radar rechecks it using the same rules as Findings. An active issue, a replacement resource or an incomplete read prevents an all-clear.
3. **What did the agent check?** The agent chooses a separate read for the symptom, cites it with `role=symptom` and explains the observation in `claim`. For example, it can compare consumer lag before and after a scale. Radar checks that the cited read came from this verification turn and succeeded. The agent judges whether the signal, time range and coverage support recovery. A new query can still return old data.

If the rollout succeeded but recovery is uncertain, Findings explains what Radar confirmed. Mixed writes, generic patches and uncertain write outcomes keep their usual verification flow.

### Observations by issue

| Original issue | Positive Kubernetes observation |
|---|---|
| Unschedulable pods | The pods have a node assignment and the Scheduled condition is true. |
| Image pull, initialization, container waiting or readiness failure | The affected pod is Running and Ready, or all current replicas of its workload are Running and Ready. |
| Crash loop, OOM, frequent restarts or liveness failures | The pods are Ready, their regular init containers completed, and each application container and native sidecar has run continuously for five minutes. |
| Stalled rollout or degraded Deployment, StatefulSet or DaemonSet | The controller observed the current generation and all desired replicas are updated, ready and available. |
| Pending or lost PVC | The claim is Bound and names its volume. |
| Node readiness and pressure | The node reports Ready, with explicit healthy values for memory, disk, PID pressure and network availability. |
| Pending load balancer | The LoadBalancer Service has an assigned IP or hostname. |

The reader confirms the live resource version as the caller. For observations derived from workload pods, it also verifies the complete, current UID-owned pod set. Zero replicas, missing health signals, incomplete reads and unsupported categories yield no positive observation. Repeated requests are read-only and never start an investigation.

An issue that folds `members` under its subject, such as a Deployment's pods, reports the earliest onset among its current members. A later `first_seen` there can mean an older member left while the symptom continued, so it stays `detected`. A later onset on the same subject remains advisory. A quiet runtime window reports `recently_stable` with evidence and unconfirmed recovery.

## Per-issue change correlation

The `issues` tool and the per-resource issues endpoint answer "what changed on this around the time it broke?" from the same code (`internal/issuecorrelation`). The changes cover the issue's subject, a workload's directly referenced ConfigMaps and Secrets, and for an admission rejection the ResourceQuota, LimitRanges or webhook configuration that rejected it. Status-only rows are never listed. None of it is a causal claim.

| | `issues` tool | `GET /api/issues/resource/{kind}/{namespace}/{name}?correlate=<issueID>` |
|---|---|---|
| Issues correlated | Critical, then warning, up to 10 per single-namespace call (`correlation_truncated` past that) | Only the issue with that ID |
| Window | The last hour, clamped to how long Radar has been recording | From an hour before `first_seen` until now, also when the onset is unknown or a grouped issue's onsets are mixed; the last 24 hours when the issue has no `first_seen`, so a deploy hours before the issue was noticed still shows. The parts before and after `first_seen` are read separately, each with its own read bound, so later changes can't push earlier ones out; a delete and recreate across that point still read as one change |
| Changes kept | The 3 most significant; for an admission rejection, up to 2 policy changes first | Chosen by time from every change read, not by significance: up to 3 at or before `first_seen` (30 s slack), closest first, then up to 2 after it, newest first, from both sides of an admission rejection together; also when the onset is unknown; the 3 newest when the issue has no `first_seen` or a grouped issue's onsets are mixed |
| `no_recent_changes` | See below | Only when every source was read in full and `correlation.unknown` is absent. For an admission rejection on a subject whose own changes Radar doesn't track (a Job, a bare ReplicaSet), the marker carries `scope: "admission_policy"`: only the rejecting policy was checked. The tool says nothing for such a subject |

The tool emits `no_recent_changes` when the subject's own sources were read without saturation, the history covers the window, Radar has recorded for at least 5 minutes, and nothing the answer depends on is unknown. When the subject's own reads found nothing but one of these is unknown, the issue gets no marker and carries `correlation.unknown` instead, with the same `reason` and `kinds` as the endpoint, plus `correlation.history` when the history is incomplete (with `complete_since` withheld after an eviction from callers who can't read every namespace, as on the endpoint). No other `correlation` field is sent:

- the issue's workload is missing from Radar's cache, or an Argo Rollout's template can't be read through its `workloadRef`, so which ConfigMaps and Secrets it uses is unknown (`sources_unresolved`);
- Radar doesn't collect, or is still loading, a referenced source's kind in the namespace (`radar_kind_not_collected`, `radar_namespace_not_collected` or `kind_sync_pending`);
- Radar started watching the subject's, a source's or the policy's kind after the window began (`history_incomplete`, with `correlation.history.reasons` `["observation_started_late"]`). A built-in kind's history counts from when its informer's first list was fully processed, which is always after Radar began recording, and later still for the informers deferred until after the first sync, such as ConfigMaps, Secrets, ResourceQuotas and LimitRanges; a custom resource or webhook configuration kind's from when it was first watched, often only when first needed. For the subject workload and its ConfigMaps and Secrets this doesn't apply when every one of them was created after its kind's watch began, since Radar has seen their whole history. Otherwise, for about the first hour after Radar starts, the tool sends no marker;
- for an admission rejection, the policy side is unknown: reading it failed, the policy can't be identified (the message names none, the named ResourceQuota is gone, no cached webhook configuration declares the webhook), the caller can't list the policy's kind, Radar doesn't collect it or is still loading it, or Radar evicted part of its history in the window.

An issue with neither the marker, changes nor `correlation.unknown` was not answered for another reason: the subject or a source was denied, a read hit its bound, Radar evicted part of the subject's or a source's history in the window, or Radar hasn't recorded for 5 minutes yet.

The tool applies these rules before it says anything about an issue:

- A subject kind Radar doesn't collect in the namespace, or is still loading (including an informer whose change handlers haven't finished its first list), gets no `no_recent_changes` and can't anchor an order sentence.
- A subject kind the caller can't list, or whose permission check fails, is not read: the issue gets no `no_recent_changes` and none of the subject's or its sources' changes, even when the subject has no recorded change. For a workload subject that also means its ConfigMaps and Secrets aren't read, even ones the caller may list, since their names come from the workload's spec. For an admission rejection, changes to a rejecting policy the caller can read are still listed.
- A Rollout that takes its template from `spec.workloadRef` is read through the target only when the caller can list the target's kind (Deployment or ReplicaSet).
- A workload's ConfigMaps and Secrets are resolved once and checked before any is read; a source whose kind wasn't checked is not read.
- For a webhook rejection, the configuration declaring the webhook is looked up only when the caller can list both MutatingWebhookConfigurations and ValidatingWebhookConfigurations. A caller who can list one gets what a caller who can list neither gets: no configuration's changes and no order sentence.
- An order sentence ("the ResourceQuota changed last", "the workload changed last", or that both changed in the same second) needs the workload in Radar's cache and its kind watched since before the window began when it rests on the workload having no newer change, and complete policy evidence: the caller can list the policy's kind, Radar collects it and has synced it (for a webhook, both configuration kinds), no read hit its bound and the history covers the window. Without one, `timing_summary` gets no sentence, an at-creation `issue_timing` is not withdrawn, and the response's `recent_changes` decision follows the unchanged timing.
- A change row the per-kind filter drops after reading leaves the same answer as no row; it doesn't by itself withhold `no_recent_changes`, because every source was checked before it was read.
- The lookback's start for timeline reads is taken once per response and shared by every issue in it. A native Helm release's history is cut off by its own lookback, computed when its releases are listed.

Every source is checked against the caller's list permission before its changes are read. A source the caller can't list is not read, so what Radar says about it does not depend on whether it changed. Neither surface then emits the marker. The endpoint names the kind in `correlation.unknown` either way; the tool names it only for an admission policy, as listed above. When the subject itself is denied, the ConfigMaps and Secrets its spec names aren't read either; for a Rollout that takes its template from `spec.workloadRef`, the target Deployment's or ReplicaSet's kind is checked before its template is read. For a webhook rejection, Radar searches its cache for the configuration declaring the webhook only when the caller can list both webhook configuration kinds. A caller who can list one or neither gets the same answer: the policy side is unknown, no configuration is named, and only the kinds they can't list differ. On both surfaces, Radar says which side of an admission rejection changed last only when it can read and has fully collected the policy side.

With `correlate=`, the response is always the `?coverage=1` envelope, and the named issue also carries:

- `correlated_changes_more_not_shown`: the window held more changes the caller may see than are listed.
- `correlated_changes_incomplete`: a read hit its bound, so older changes in the window were not read. It is sent with an empty `correlated_changes` too; the tool sends it only with changes.
- `correlation`: `window_from`, `window_to`, `observed_since` (when this Radar process started recording), `unknown` (`reason` and `kinds`) and `history` (the `historyCoverage` shape, covering both the subject and an admission policy, with `complete_since`; after an eviction it is sent only to callers who can read every namespace). `unknown.reason` is one of `user_forbidden`, `user_permission_check_failed`, `radar_kind_not_collected`, `radar_namespace_not_collected`, `kind_sync_pending`, `read_error`, `sources_unresolved` or `history_incomplete`. `sources_unresolved` means Radar can't tell which objects the answer depends on: it couldn't read the workload's pod template (`kinds` names the workload), no cached webhook configuration declares the rejecting webhook (both configuration kinds), the named ResourceQuota is gone (`ResourceQuota`), or the rejection names no policy (no `kinds`). Listed changes are real even when `unknown` is set.
- Its timing fields as corrected by the correlation, as the tool corrects them.
- `event_id` on each change read from a timeline event: the ID the Timeline opens with `?event=<id>`. A row with several updates folded into it carries its newest event's ID. Native Helm rows come from release records and have none. The tool never sets it.

Other issues in the response are unchanged. When the ID isn't in the answer (resolved, or outside what the caller may see), the envelope carries `correlation_status: "not_found"`. A native Helm release (`kind` `HelmRelease` or `helmreleases`, `group=helm.sh`) is composed from its release storage read as the caller, and that read also gives its history; when the read is refused or fails, `correlation_status` is `user_forbidden` or `read_error` and `unchecked_sources` names the Helm read. A timeline store or cluster switch during the read fails the request with `connection_changed`. The UI checks the `issueCorrelation` capability before asking, since an older Radar serves the route and ignores `correlate=`.

### One change per issue row

`GET /api/issues/recent-changes?issue=<id>/<kind>/<namespace>/<name>[/<group>]` (repeat `issue=`, at most 50; `_` for a cluster-scoped namespace) returns `{"changes": {"<id>": {"first_seen", "resource_created_at", "change"}}}`: for each issue, the change its collapsed row names. That is the newest change at or before `first_seen` (30 s slack), or the newest in the window when the issue has no `first_seen`; never one after `first_seen`. An issue whose answer is partly unknown gets no change, since the part Radar couldn't read may hold a newer one. With `history_incomplete` the change is named only when it is at or after the point from which Radar holds every source's history (each source kind's watch can start at a different time), so anything Radar missed is older. Each subject is read exactly as the per-resource route reads it with `correlate=<id>`, with the same preflight, per-row gates, window and selection. `change` keeps the object, time, change type, summary, field paths and `event_id`; field values are dropped except on Helm rows.

An issue with no such change is absent from `changes`, whatever the reason: no change, Radar can't tell, the issue isn't correlated or has resolved, or the caller can't read its subject. Absence never means "nothing changed", and an unreadable subject looks the same as a quiet one. `first_seen` and `resource_created_at` are the occurrence the change was read for: an issue's ID survives resolution and recurrence, so a client drops an answer whose occurrence doesn't match its own copy. The route is part of the `issueCorrelation` capability and is never folded into the polled `/api/issues`.

## Strimzi connector evidence

See [Strimzi Kafka connector evidence](integrations.md#strimzi-kafka-connectors) for the Issues/API/MCP coverage, required read access, and operator-snapshot limitations.

`diagnose` accepts `KafkaConnector` and `KafkaConnect` in `kafka.strimzi.io`. For a connector, `operatorSnapshot.state` is `failing`, `recovered` or `unknown`; `reason` explains unknown or failing observations. Recovery requires a current Ready snapshot with the connector and a nonempty task list all `RUNNING`. KafkaConnect reports operator readiness separately; use `issues` to recheck its own condition findings. Diagnosis does not collect Pods, logs or live application evidence. Unavailable cached reads return a coded error; only a miss from a synchronized namespace cache returns `object_not_found`. A context switch during collection discards the result.

The Strimzi producer returns at most five findings and inspects at most 500 namespace inventory entries. Exceeding the inventory budget returns a `list_too_large` gap with no assessed snapshots; it does not return a sample.

Modern worker attribution requires cached `StrimziPodSet` objects (`core.strimzi.io`); the chart’s Strimzi toggle grants Radar collection access. Pod templates remain cached for resource details, with corresponding memory/timeline cost. MCP owner attribution checks exact object access; REST uses its namespace-level Related Resources policy. Direct Strimzi diagnosis and curated Issues follow the namespace-level read policy; the stricter owner check applies to attribution from another resource. To verify recovery of a previously observed connector failure, diagnose that connector directly. A clean parent recheck leaves its earlier related finding unresolved.

## Available Resources

| URI | Description |
|-----|-------------|
| `cluster://health` | Cluster overview, the same as `get_cluster_overview` with no namespace. For a caller who can access only some namespaces it covers those, and its `coverage` says so. |
| `cluster://topology` | Cluster topology graph, the same as `get_topology` with no namespace. For a caller who can access only some namespaces it covers those, marked with `partialScope: true` and `scopeNamespaces`. |
| `cluster://events` | Recent Warning events, up to 50 deduplicated groups, as `{"events": [...]}`: the object `get_events` returns for `type=Warning`, `limit=50`, with the same `partialScope`/`scopeNamespaces` marker and `narrowHint` when more groups exist. |

Each resource answers through the tool named beside it, so access rules, markers and refusals match the tool's. When Radar can't check which namespaces the caller can access, a resource returns `{"error": ..., "error_code": "user_permission_check_failed", "next": ...}`; retrying can succeed.

### Resource client compatibility

Clients that read `cluster://events` must read the event groups from the `events`
field instead of parsing the response as an array. The object also carries scope
and truncation information; preserve it when presenting the events. Clients using
the `get_events` tool already receive this object shape.
To follow a filter or limit hint, call `get_events`; the resource's limit is fixed
at 50 groups.

`cluster://topology` also takes no filter input. To follow a namespace hint in its
response, call `get_topology` with that namespace instead.

`cluster://health` answers like `get_cluster_overview` with no namespace: a caller
who can access only some namespaces gets the overview of those. A failed permission
check is a retryable error, not an empty result.

## Security

- **Safe by design** — most read tools do not change cluster state and are annotated with `readOnlyHint`. On the full `/mcp` endpoint, one exception is `diagnose(in_cluster=true)` on network entry resources, which creates up to five self-deleting probe pods; that full diagnose tool is annotated `readOnlyHint: false` and `destructiveHint: false`, so clients that prompt only on `destructiveHint` will not prompt for it. On `/mcp-readonly`, diagnose omits and rejects `in_cluster` and carries `readOnlyHint`. `collect_application_evidence` also sets both hints to false, so clients must obtain operator approval explicitly; see [local runtime evidence](#explicit-local-runtime-evidence). Write tools (restart, scale, rollback, sync, apply, cordon/drain) are RBAC-enforced and annotated with `destructiveHint` so AI clients can prompt for confirmation. Some are genuinely destructive — `apply_resource force=true` can take field ownership from Helm/Flux, `manage_node drain` evicts pods, and `rollback`/`terminate` overwrite or abort desired state
- **RBAC-aware** — every call enforces RBAC at the same boundary as the REST API:
  - **Local binary**: the cache uses your kubeconfig identity, so MCP can only see what `kubectl` can see for that user
  - **In-cluster (auth enabled)**: read tools intersect namespaced reads with the calling user's RBAC-allowed namespaces; cluster-scoped reads (Nodes, PVs, ClusterRoles, cluster-scoped CRDs) are gated per-kind via SubjectAccessReview, so cluster-wide pod visibility doesn't implicitly grant Node read; write tools, exec, and logs are fully impersonated so the apiserver enforces the user's RBAC end-to-end
  - **In-cluster (no auth)**: every MCP caller shares the pod ServiceAccount's view — only deploy this way when MCP isn't exposed beyond a trusted boundary
- **Audit subject access** — audit findings and counts, including resource summaries, require namespace visibility plus an explicit Secret list grant for Secret subjects or the exact resource list grant for cluster-scoped subjects, including PersistentVolumes. Namespace-local Secret grants are honored even when cluster-wide Secret listing is denied. The HTTP `raw=true` option bypasses local audit settings, never authorization. Unused ConfigMap/Secret and no-consumer PVC findings additionally require adequate reference evidence. `missingInputs` lists only inputs whose absence left a subject unevaluated, such as `configmap-references`, `secret-references` or `pvc-consumers`; a gap that still lets a finding fire is stated in the finding. See [audit evidence under partial access](configuration.md#audit-evidence-under-partial-access) and [storage review checks](configuration.md#storage-review-checks).
- **Prometheus access has two tiers** — PromQL cannot be namespace-scoped server-side (arbitrary queries can aggregate across namespaces), so with auth enabled the unbounded surfaces — `query_prometheus`, `discover_metrics`, `get_prometheus_rules`, and the REST `/prometheus/query` and `/prometheus/cluster` routes — require a SubjectAccessReview for `list pods` across all namespaces, and the denial says so. The curated REST charts (per-resource, per-namespace, HPA) require only reading the resource they chart. Local no-auth mode is unchanged: every caller shares the kubeconfig identity's view
- **Secret redaction** — Secret `.data` and `.stringData` are never exposed; only key names are shown, plus bounded public X.509 certificate metadata parsed from `tls.crt` (subject, issuer, DNS/IP/URI/email SANs, validity dates, key type, serial) when inspecting a single `kubernetes.io/tls` Secret via `get_resource` (subject to Secret RBAC and detail-ceiling checks) — never `tls.key` or raw Secret data. `certificateInfo` describes the stored `tls.crt` bundle only and does not establish chain trust, key matching, or what an endpoint serves live
- **Redaction of every result** — whatever a tool or resource returns passes through [redact](https://github.com/skyhook-io/redact) last, so no tool can skip it: ConfigMap data, environment variables, arguments, annotations, Helm values, logs, Event and status messages, errors, and the output of `exec_pod` and `curl_service`. It hides values with a telling name (`password`, `DB_PASS`, `--token`), passwords in URLs, private keys, and the token formats of several hundred services. Names of Secrets, image digests, UIDs and 40-character commit hashes stay. In logs, Helm diffs and some messages, an unbroken run of 50 or more base64 characters is hidden too, unless it looks like a path, a `sha256:` digest or an ID with its runtime (`containerd://…`). That can be a bare hash. A secret with nothing to tell it by, such as a random string in a plain sentence, is not recognized
- **Hidden values are never written back** — `apply_resource`, `patch_resource` and `manage_helm` refuse input with `[REDACTED]` or another mark that Radar puts in place of a value, such as `[12 lines omitted]`, as it would replace the real value
- **Logs are redacted before they are filtered**, so `grep` can't be used to test what a hidden value is. `search` doesn't find hidden values either

### `resourceContext.manager` — which GitOps manager to look at

`get_resource` and `diagnose` add `resourceContext.manager`: which Argo CD, Flux, Sveltos or native Helm manager to look at, without picking
a winner the evidence doesn't support ([full rules](ownership.md#what-manages-an-object)).

- `listedBy`: managers whose status lists name the resource. `claims`: managers its labels and annotations name, each
  with a `check` (`recorded`, `omitted`, `missing`, `withheld`, …).
- `state`: `agree` (a list and the metadata name the same manager — the strongest answer), `listed` (a list alone,
  which isn't proof the manager applies it), `disagree` (look at both), `shared` (several lists), `claimed` (metadata
  only), `unknown` (Radar couldn't look everywhere) or `none` (nothing Radar can see — **not** "unmanaged").
- `via`: the controller ancestor whose evidence answers (a Pod's Deployment); `listedBy`/`claims` are then its.
  `alsoClaimed` lists other claims on the way, each `on` its object.
- `lead` is where to look first, not a verdict. `narrowed: true` means you may read only part of the evidence.

A Sveltos ClusterProfile or Profile in `claims` names the profile to inspect on the management cluster.
Here `missing` means absent locally, which is normal on a managed cluster. A local match reads
`not-recording`. Helm charts installed by Sveltos identify only their Helm release.

Helm annotations beside an Argo CD or Kustomization manager mean an adopted Helm install: its next upgrade can still
overwrite a change. With this answer present, the metadata-only manager warning is left out for the claims it weighs.
Controller and spec-generator references appear separately in `managedBy` below.

### `managedBy` — the top controller

List/search `summaryContext.managedBy` is one inspection lead: highest readable controller, up to the first GitOps
manager above the object (an Application, not its ApplicationSet), then an observed spec generator, then eligible
GitOps/Helm evidence. A lead with `source: sveltos` comes from delivery annotations and can refer to a profile on the management cluster. For example, a TiDB Pod can lead through its StatefulSet to a summary
reference with `kind: TidbCluster`, `group: pingcap.com`, and `source: native`.

Follow the lead with `get_resource` or `diagnose`. Detail `resourceContext.managedBy` lists controller/spec references,
its controller climb stopping at the first GitOps manager above the object (an Application, not its ApplicationSet);
`resourceContext.manager` retains the GitOps/Helm evidence to inspect before planning edits. A lead is not an edit target,
and absence does not prove unmanaged.

An `omitted` entry such as `{field: "managedBy", reason: "cache_cold"}` qualifies the answer even when a pointer exists.
For an on-demand CRD cache, `list_resources` for that kind can warm it before retrying. See the
[ownership contract](ownership.md#the-top-controller) for eligibility, omission meanings, permissions and Trivy's
scan-time exception.

### Node placement context

For a core Kubernetes Node, `get_resource` includes `resourceContext.referencedBy`
with cached, nonterminal Pods assigned through `spec.nodeName`. Controlled Pods
and assigned Pending Pods are included; unassigned Pods, Pods on other nodes and
completed Pods are excluded. References are permission-filtered per namespace,
sorted deterministically and capped at 20. `total` counts only readable Pods;
`truncated` marks the item cap. This is observed placement in Radar's cache scope,
not a cluster-wide workload count or a list of potential scheduling candidates.
The Node's Pods are read once, for both this list and its coverage.
Unavailable Pod data, including no relationship answer at all, records
`omitted: [{field: "referencedBy", reason:
"unavailable"}]`, distinguishing a failed lookup from an observed empty result.

ConfigMap and Secret reverse-reference context uses the same omission when a
scanned workload or Pod source cannot be read. References from available sources
remain visible. This projection scans selected built-in workload templates and
every Pod, controlled or not; absence of an omission does not establish complete consumer
coverage or prove that a resource is unused. Storage audit uses its own consumer
inventory and coverage rules.

### CertificateSigningRequests

`list_resources` reports a request's state the way kubectl and the kubelet's
client read it: `Pending approval`, `Approved, not issued`, `Issued`, `Denied`
or `Failed`, with the signer as `type` and, for Denied or Failed, the deciding
condition's reason and message as `issue`. Approval alone is not issuance, and
neither waiting state is an Issue. `get_resource` replaces the base64 PEM in
`spec.request` and `status.certificate` with what it decodes to: the subject,
SANs and key the requester asked for, and the subject, issuer and validity of
each returned certificate. Data that cannot be read is `invalid` or `partial`
with its `problems`, never absent. The requested identity is the requester's
claim, not proof of what was approved or issued.

### Pod/template differences in issue context

Existing OOM/restart, unschedulable, and image-pull issues can carry a neutral
`pod_template_divergence` fact. The UI labels it **Pod/template differences** in
the existing Context section, including resource drawers opened from topology.
It adds no issue, severity, health status, topology edge, or audit finding. MCP
`issues` and `diagnose` expose the same fact; `get_resource` requires
`include=issues` for detailed rows and keeps its default issue summary compact.

The baseline is the current template of the Pod's immediate ReplicaSet or Job,
matched by controller reference, API group, and UID. StatefulSet/DaemonSet
revision reconstruction, Pod-level resource budgets, and RuntimeClass overhead
are outside this comparison. OOM context compares lower
memory limits on status-identified OOM containers; scheduling context compares
higher requests, priority class, node selectors, required affinity, and lost or
changed tolerations; image-pull context compares the failing container's image.
Injected containers, equivalent quantities/image spellings, ordinary
limit-to-request defaulting, added tolerations, and preferred affinity stay quiet.
Environment values, commands, and arbitrary spec diffs are excluded.

One fact shows at most three fields, and its candidates are capped; both disclose
truncation, and candidates are found from every difference, not only the shown
ones. Candidate display order does not imply likelihood. A grouped issue
compares at most ten distinct affected Pods in representative order and labels
its first matching witness as an example. A specific Pod lookup compares only
that Pod, including members beyond the group's inline evidence cap. Existing
diagnostic facts take precedence when the four-fact budget is full.

Candidates are current configuration to inspect, **not attribution**: matching
LimitRange defaults for omitted resource keys, the observed global-default
PriorityClass when the template omitted it, and mutating webhooks whose current
core/v1 Pod CREATE rules and selectors match (UPDATE candidates apply only to
image differences). Pod resize subresource rules are not inspected. Namespace selectors use
namespace labels. CEL match conditions are not evaluated; such webhooks are
listed as not evaluated. Fully described webhook candidates show their
configuration's creation time; those past the line cap are named only. CREATE-only configurations newer than the Pod are excluded. Validating
webhooks and Pod Security Admission are not mutation candidates. All named
evidence is permission-filtered before producing prose; unreadable or unsynced
candidate configuration does not suppress an observable Pod/template difference,
and the fact says which candidate sources it could not inspect.
The existing OOM diagnosis also records its template source internally so an
unreadable ReplicaSet limit cannot reappear through the issue cause text.

Comparisons use cached current objects, not an admission-time snapshot. Resizing,
other writers, and later template/configuration edits can explain differences.
Candidate inspection is non-exhaustive and does not perform live admission calls
or start watches. Verify provenance with configuration history or
[Kubernetes admission audit records](https://kubernetes.io/docs/reference/access-authn-authz/extensible-admission-controllers/#monitoring-admission-webhooks).

### Pod/template differences without an issue

`get_resource` (default context) adds `resourceContext.templateDivergence` for
a Pod, ReplicaSet, Deployment or Job whose live Pods differ from the current
template of their own ReplicaSet or Job, so a rolling update is not a
difference; `diagnose` adds it for a Pod or Deployment. It is context, not
proof: a `summary`, the `differences` (for a workload, `podsCompared`,
`podsDiffering` and an `examplePod`), and `sources`, the same candidate list as
the issue fact. StatefulSet and DaemonSet Pods are not compared.

- Reported: resource requests and limits, images, node selector, required
  affinity, removed or changed tolerations, a template-set priority class, and
  the runtime class.
- Quiet: what admission adds routinely (injected containers, volumes and env,
  added tolerations, extended resources, limit-to-request copies, a defaulted
  priority class, a digest pinned onto the template's tag, Istio's `auto`
  image), and resource values while a resize is in progress.

With `context=none`, `get_resource` returns a one-line divergence note in
top-level `warnings`, outside the returned object.

### Owned built-ins in change history

Use `get_changes(namespace="shop", kind="Service", name="web")` to see
recorded selector edits even when another object owns the Service. Pass
all three filters explicitly. A single visible namespace alone doesn't count.
The same lookup includes desired-state changes, creates and deletes for
owned Deployments, StatefulSets, DaemonSets, CronJobs, Services, Ingresses,
NetworkPolicies, HPAs, PodDisruptionBudgets, ResourceQuotas, LimitRanges
and ConfigMaps. Ownership doesn't establish who made a change.

For a controller-owned Pod, the same three filters show in-place edits
to regular and init container images. Radar compares the Pod spec only
when the UID stays the same. An edit can differ from the controller
template and does not establish that the new image ran. Pod replacements
and status-only updates do not qualify.

This applies to records with a matching API group. Check each row's
`apiVersion` when a custom kind shares a name with a built-in. The lookup
can span multiple incarnations of the object. Status-only and running-code
updates on owned built-ins stay out, as do owned ReplicaSets, Jobs,
Endpoints, Secrets and RBAC objects. The additional rows appear only in
`get_changes`, outside the automatic history in resource and issue reports.
Frequent updates can still crowd out older edits. Check `narrowHint`
before treating an empty result as evidence.

### Cluster-scoped admission changes in a namespace view

Secret data updates enter the default `get_changes` and issues `recent_changes` feed when referenced by a workload template or current Pod spec at query time; `kind=Secret` lists all updates. `consumed_by` means referenced by, and `running_previous_value` names Pods likely retaining earlier env values after an observed write; its absence means not established, rather than no stale Pods. Both lists name only workloads and Pods the caller may read: `consumed_by_withheld` and `running_previous_value.withheld` count the rest as `{count, reason: "user_forbidden"}`, so a filtered list is not read as complete. `running_previous_value` appears only for callers who may read Pods in the namespace, and its `pods` count covers only those Pods.

For ConfigMaps and Secrets, each list shows up to five distinct readable names. `consumed_by_truncated: true` means Radar omitted more readable references. `running_previous_value.workloads_truncated: true` means it omitted more readable owners from that list. Each flag appears only when Radar shortens that list. Permission omissions are counted separately. An absent flag does not establish that Radar observed every consumer.

Repeated Secret updates collapse into the newest row with merged changed keys, `updates_in_window` and `first_update_at`; rows carrying stale evidence for different keys stay separate. `kind=Secret` and `name=` queries retain every update.

A namespace `get_changes` (no `kind` or `name`) adds `clusterScopedChanges`; a
single-namespace `issues` answer adds `cluster_scoped_changes` when it has rows
or a coverage gap (notes that only say Radar started inside the window are left
out there). It lists MutatingWebhookConfiguration and
ValidatingWebhookConfiguration changes in the window, capped with truncation
disclosed, each with `applicability` and `applies_because`:

- `applies`: a changed webhook's current selectors and rules reach the namespace.
- `may_apply`: Radar cannot establish that, for example because of unevaluated
  object selectors or CEL, rules of unknown scope, unreadable labels, or a
  deleted or re-scoped webhook.

An empty list is a complete negative only without `error`, `incomplete` or
`truncated`.
Webhooks unchanged in the window are not listed; the Pod/template candidates
above cover them. List order does not indicate likelihood.

### Shared deletion preview

`GET /api/resources/{kind}/{namespace}/{name}/cascade-preview` reads the root
and ownership data as the caller. `basis: ownerReferences` identifies the
ownership projection: `dependents` are observed objects expected to be garbage
collected; `possibleDependents` have unresolved owners or ownership chains.
A live owner outside the deletion closure preserves its dependents.

`coverage` is limited to readable, collected kinds: `narrowed` means restricted
visibility, `notChecked` means cache or discovery gaps, and `truncated` means the
1,000-object cap or deadline was reached. If the root cannot be verified, the
preview returns `rootResolved: false` with an `unavailableReason`.

The dependent lists describe cascading collection. Pending foreground/orphan
propagation is preserved; orphan deletion keeps dependents, so the dialog hides
those lists until force is selected. Force strips finalizers and requests
Background propagation. It can skip remaining cleanup, but cannot undo cleanup
already started.

`controllerTeardown` separately describes recognized Argo CD pruning or Flux
pruning/Helm uninstall on the root. Recorded local members are caller-filtered
and include membership coverage; remote or unknown destinations list no local
inventory. Controller opt-outs and Helm manifests may change the actual cleanup.
Namespace contents, CRD instances and other controller effects are not enumerated;
storage/data removal also depends on reclaim policy and controllers.

The REST preview is advisory: it does not bind a later DELETE to the object
shown in the dialog. Finalizers, admission and reconciliation can change or delay
the result, so the preview does not guarantee completion.

### MCP deletion preview and confirmation

External writable MCP exposes `delete_resource`. It is absent from read-only
mounts and from the built-in `/mcp-apply` transport used by Radar OSS's built-in CLI agents. Hub's sidecar independently enforces its read-only gate; it does not use this new mount.
Built-in deletion stays deferred until the approval flow presents this preview.
There is no new configuration switch.

The default call performs a caller-authenticated server dry-run and returns a
summary, finalizers, propagation, the shared observed-impact preview, and a
five-minute signed confirmation. `dry_run: false` requires that confirmation.
It binds the caller and groups, captured cluster context, root UID,
generation/finalizers (resourceVersion for kinds without generation), and propagation policy.
For a Flux Operator ResourceSet it also binds whether reconciliation is disabled
and whether its inventory contains any entries; a change to either requires another preview.
Root spec/finalizer/incarnation or policy changes require another preview. For roots
with generation, status-only changes before confirmation can proceed with fresh
resourceVersion preconditions. Kinds without generation require another preview
after any update. An API-server conflict returns an error requiring another preview;
the tool does not retry DELETE automatically.

Dependent lists are advisory observations. Confirmation does not compare a child
fingerprint or freeze the cascade: dependents and controller inventory can change
independently of the root, including after preview or confirmation.

GC dependents, possible dependents and controller teardown stay separate.
Counts cover the observed traversal before each 100-reference MCP list cap;
`ownershipCoverage` carries source gaps, caller narrowing and traversal limits.
Namespace contents and CRD instances are never interpreted as an empty list.
A completely unavailable or timed-out impact calculation returns no usable confirmation token. Inspect `cascade.unavailableReason` and `recoveryAction`: connection/cache loading can recover, but access or collection limits require a change. Use the UI or kubectl if Radar cannot provide caller-readable impact. Partial observed projections retain explicit coverage limits. One 40s
budget covers the call, with at most 5s each for enumeration and post-delete
observation. A stuck kubeconfig exec credential refresh can outlive the request
budget, as with other client-go operations.

Accepted deletion is progress even while finalizers hold it. Failed post-delete
observation cannot turn acceptance into failure. An interrupted DELETE with an
uncertain result says to inspect the resource before retrying. The tool never
patches finalizers. Explicit finalizer intervention remains a separate
`patch_resource` action after inspecting cleanup. A webhook whose side-effects declaration prohibits server dry-run prevents this tool from issuing confirmation; the API error identifies the rejecting webhook. The token checks reviewed state, not proof of a human decision: the external MCP host owns per-call approval. Audit records identify caller,
kind/group/target and preview/accepted/failed/unknown outcomes; confirmation
values are omitted from ordinary tool-argument logs.


Confirmation tokens are process-local. Use a single Radar replica or session affinity so preview and confirmation reach the same process; a restart invalidates outstanding tokens. `/mcp-apply` is an authenticated subset of writable `/mcp`, intended for built-in agents, not a private network endpoint.

## Explicit local runtime evidence

After operator approval, call `collect_application_evidence` with `application`, `namespace`, `pod` and `confirm_network_access: true`. Include the suggested `pod_uid` to reject replacements. Radar checks the flag; the client obtains approval. Collection uses a temporary localhost-only Kubernetes port-forward and requires Pod-read/port-forward permissions.

Available through connected full local MCP, outside built-in investigations and Apply. Requires one recognized application container with its default plaintext port declared. Host-network Pods, ambiguous targets, custom ports, credentials, TLS and remote/authenticated/hosted/in-cluster use are unsupported. RabbitMQ metrics and NATS monitoring must be enabled.

| Application | Source | Interpretation |
|---|---|---|
| RabbitMQ | Port 15692 `/metrics` | Node-local disk/memory alarms, plus available disk, memory used and alarm watermarks when reported. Measurements can lag alarms; missing or invalid optional values stay unknown. Both alarm samples must be valid and unambiguous. A malformed metrics document is unavailable (`invalid_alarm_metric`). Another node’s disk/memory alarm can still block publishers. Payloads over 256 KiB are unavailable. |
| NATS | Port 8222 `/jsz` | JetStream counters and optional delivery/acknowledgement positions, activity times and waiting pull requests, capped at 20 consumer rows with coverage. Sequence IDs are decimal strings; sequence differences are not lag. A snapshot does not establish stalled progress. |
| Vault | Port 8200 `/v1/sys/health` | HTTP status, initialization/seal/standby facts, and optional HA connection/removal reports; none establish overall cluster health. |

Vault `haConnectionHealthy` reflects its standby request-forwarding heartbeat; an absent report does not establish connectivity. `removedFromCluster: true` reports removal, including when sealed; `false` does not prove membership. Absent or malformed optional values stay unknown, not false.

`outcome: observed` carries facts; `unavailable` carries a reason without facts. NATS `coverage: partial` means omitted rows cannot be treated as zero. Missing or invalid optional progress fields are omitted, not zero; absent activity timestamps do not mean never active. Pending and `waitingPullRequests` counts are node-reported; a non-leader replica can report zero. Waiting-request zero may also reflect a push consumer. These qualifications travel in result `limitations`, including copied observations. Results describe one endpoint at `observedAt`, not application health. Identity or in-flight context changes discard results, though a replaced Pod may briefly be contacted. Image/identity checks do not attest contents. A manual call without `pod_uid` uses the cluster current at invocation; MCP results do not include its name.

`diagnose` suggests collection only for recognized Vault readiness or RabbitMQ alarm-check failures. Suggestions do not authorize collection. Returned suggestions use `coverageLimited` and `candidatesTruncated` to describe discovery limits; at most three candidates are returned. A missing suggestion is not an all-clear. NATS collection is explicit-only.

## Native operator summaries

Collector, Flagger Canary and Instrumentation rows in `list_resources`, REST AI lists and search summaries include bounded integration-specific facts, without fetching related resources. Full objects remain available through `get_resource`.

- `openTelemetryCollector.reportedPodReadiness` copies the operator's `status.scale.statusReplicas` at its last reconcile: ready/observed Pods for Deployment/StatefulSet, ready/desired-scheduled for DaemonSet. Read failures or a switch to sidecar mode can retain an earlier value. It is not a current runtime readiness check; the observed-Pod denominator can differ from the desired replicas in an ordinary workload summary. `openTelemetryCollector.declaredPipelines` counts configured pipeline names, not functioning pipelines. An absent block means config could not be summarized, not zero pipelines; `count: 0` is a readable config with none declared. Alpha YAML parsing is limited to 64 KiB.
- Flagger `strategy` describes the current declaration: `Canary`, `Blue/green`, `A/B testing`, or a mirroring variant. Optional `flaggerCanary.reportedWeightPercent`, `reportedFailedChecks` and `reportedIterations` copy recorded status counters; omitted means unreported, while zero remains zero. Weight is only shown for weighted canaries, iterations for iteration-based strategies. Flagger does not attest these counters to the current spec, and reported weight is not measured live traffic. Read the full analysis for configured thresholds and limits.
- `openTelemetryInstrumentation.recordedUpgradeBlocks` previews language keys in the operator's recorded `status.upgradeBlockedVersions` as `{count,names,namesTruncated}`; it excludes the arbitrary message values. The native summary is absent without a readable non-empty record; that is not proof there are no blocked upgrades. This is a startup upgrade record, not application health or proof the current image remains blocked.

Pipeline previews contain the first five sorted names; blocked-upgrade previews the first ten. Counts include all names before limits. Names are shortened after 160 UTF-8-safe bytes, so a `namesTruncated` flag means entries were omitted **or** a name was shortened. Neither absence of a summary nor absence of a reported issue establishes healthy telemetry delivery.

## Operator runtime context and Collector diagnosis

Collector and Canary detail context can include `children`: up to 25 current
**direct owner-reference children**, including non-workload resources.

| Field | Meaning |
|---|---|
| `items` | Followable resource references; no grandchildren or guessed names. |
| `complete` | Every direct child in the caller-readable scope is included. False means this was not established (inventory gaps or truncation), not necessarily that children are missing. |
| `narrowed` | Permissions may exclude children; this does not assert hidden children exist. |
| `truncated` | Known children were omitted by the response cap, so `complete` is false. |

An absent block is not an empty inventory. A discarded observation is reported
through `omitted`. Child coverage is separate from runtime health and the apps
workload inventories checked during diagnosis.

`diagnose(kind=OpenTelemetryCollector, group=opentelemetry.io, namespace=..., name=...)`
returns root configuration, Issues, current-UID Warning events and up to three
`ownedWorkloads` bundles for directly controlled Deployments, StatefulSets or
DaemonSets. Each entry contains `ref` and either ordinary workload `diagnosis` or
a collection `error`. `ownedWorkloadsTruncated` marks the three-bundle cap;
apps workload inventory gaps are qualified separately in `warnings`. Follow child references or use
`list_resources` for apps Deployments, StatefulSets or DaemonSets in the namespace.
Inspect selected candidates with `get_resource`/`diagnose`; these are leads, not
exhaustive operator membership. Retry loading inventories; request access only
when a denied read prevents the needed conclusion.
`container`, `tail_lines` and `since` apply to each bundle; malformed `since`
values are input errors.

Cached Pod/Event evidence follows the [namespace read policy](authentication.md#read-granularity-namespace-level).
Operator roots and child references require exact-kind Get; live logs and metrics
retain their own authorization.

Sidecar mode runs inside application Pods: diagnose those Pods. Zero replicas,
no observed children and successful reconciliation do not establish runtime
health or telemetry delivery. The Collector drawer shows up to three current
workloads; other direct children remain followable through Related Resources.

### Flagger root diagnosis

`diagnose(kind=Canary, group=flagger.app, ...)` uses the same root event/Issue and owned-workload path. `declaredTarget` is the explicit Flagger target reference, **not** an owned child or the stable primary. It has a workload bundle for supported apps Deployments/DaemonSets, or an explicit collection error/follow-up. The stable primary appears only when currently observed as a direct owned workload; Radar never fabricates `-primary` names. This keeps the parked canary target (often zero replicas) separate from the serving primary.

A recorded `Failed` phase describes Flagger's last rollout result. Current-UID Warning events may explain it, while an empty event sample does not prove no prior failure. Neither the phase nor configured weight establishes live availability or traffic distribution. Provider endpoints, live traffic and telemetry delivery are not probed.

## Kueue pending position

Workload `get_resource` may include `scheduling.observations[].kueue.pendingPosition`:
Kueue's snapshot ordering, read as the caller, not admission order or a start time.
Absent, unlisted or capped results do not establish that it is no longer pending.
See [the integration limits and required access](integrations.md#pending-position-kueues-visibility-api).

## Auto-instrumentation reference context

Pod and supported workload detail reads can include `resourceContext.autoInstrumentation.openTelemetry`. It evaluates declared injection requests for a hypothetical new Pod, even when the subject is an existing Pod. It does not establish observed injection, application health or telemetry delivery.

### Fields and resolution states

| Field | Meaning |
|---|---|
| `requestsIfPodCreatedNow` | Per-component requests evaluated against current annotations, Namespace defaults and Instrumentation objects. These may have changed since an existing Pod was created. |
| `language` | The exact `instrumentation.opentelemetry.io/inject-` annotation suffix: `apache-httpd`, `dotnet`, `go`, `java`, `nginx`, `nodejs`, `php`, `python`, `ruby` or `sdk`. SDK selects environment-variable injection rather than a language auto-instrumentation library. |
| `source`, `annotationPath` | The effective annotation's source and JSON pointer. Template paths distinguish workload metadata from the Pod template. |
| `namespaceDefaultsUnknown` | Namespace inheritance could not be read, including when no Pod annotation is present. |
| `assumesOperatorCRDMode` | Default selection assumes Instrumentation CRs; an operator using inline instrumentation can behave differently. |
| `ignoredWorkloadMetadataAnnotations` | Injection keys on workload metadata, where the mutator does not read them. Use Pod/template or Namespace annotations instead. |

Each request's `resolution` concerns only that component's reference lookup:

| Resolution | Meaning |
|---|---|
| `resolved`, `missing` | A named Instrumentation reference was found or absent. `missing` requires synced inventory and caller access. |
| `unknown` | The reference or inherited Namespace annotation could not be established; this is not absence. Coordinates from a caller-readable annotation may remain visible without disclosing whether the target exists. |
| `disabled` | An explicit false annotation. |
| `invalid_reference` | An invalid name or namespace. |
| `default_resolved`, `default_missing`, `default_ambiguous` | Default selection found one, no, or multiple Instrumentation CRs in the readable namespace, with `assumesOperatorCRDMode: true`. |

### Selection and unknown results

A named or false Pod annotation wins. Pod=true can inherit a named Namespace annotation; true/default selection uses the operator's CRD-mode rules.

| Available qualifiers | What remains unknown | Next evidence |
|---|---|---|
| `namespaceDefaultsUnknown: true`, Pod `true`, no selected ref | A hidden Namespace might supply a named selection | Read this Namespace's annotations with an authorized identity |
| `instrumentation` coordinates present with `resolution: unknown` | The caller-readable named reference could not be checked | Read that Instrumentation, or check its cache coverage/access |
| `assumesOperatorCRDMode: true`, `resolution: unknown` | Default-selection inventory could not be checked | List Instrumentations in the Pod's namespace with an authorized identity, or confirm the CRD is installed and its cache is collected/synced |

The CRD-mode flag is absent for unreadable Namespace inheritance: Pod=true could inherit a named reference, so default selection has not been established.

### Limits and inspection

Reference resolution is not admission success or a prediction of the combined webhook outcome. A failing selection for another requested language can prevent all injection. Language feature gates can disable injection even when a reference resolves. Container-targeting rules can also prevent mutation, sometimes without a Warning event. Inspect the actual Pod spec, init-container status, events and operator logs; this context does not infer injector identity. Native Warning events, including observed `InstrumentationRequestRejected`, remain available through existing UID-filtered Pod diagnosis/event paths.

Supported sources are Pods, apps workloads, Jobs/CronJobs and inline Argo Rollout Pod templates. An absent block does not establish that no requests exist: unreadable Namespace defaults or unresolved templates may be outside the evidence. The outer `autoInstrumentation` object is not an exhaustive injector inventory; native provider blocks retain their own selection rules. An unavailable OTel observation records field `autoInstrumentation.openTelemetry` in `omitted`, without declaring other providers unavailable.

REST AI and MCP detail reads share this projection. Basic list summaries do not perform related-object lookups. UI inspection uses existing annotations, YAML and events; this configuration context creates no global Issue, additional Pod warning banner or outage classification.
