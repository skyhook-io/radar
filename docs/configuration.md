# Configuration

This document covers Radar's command-line flags and cluster connection behavior. The [CLI reference](https://radarhq.io/docs/configuration/cli) on the docs site covers subcommands.

## CLI flags

Common startup flags for `radar` and `kubectl radar`. `radar --help` lists every flag for the
installed version. Several flags also take a persistent default from `~/.radar/config.json`; see
[Persistent Configuration](#persistent-configuration).

| Flag | Default | Description |
|------|---------|-------------|
| `--kubeconfig` | `~/.kube/config` | Path to primary kubeconfig file |
| `--kubeconfig-dir` | | Comma-separated directories containing additional kubeconfig files |
| `--remote-cluster` | `false` | Radar Cloud only. Read the cluster in `--kubeconfig` from a pod that runs on another cluster. Radar reaches it only through its API server, never by Service address, and turns off port forwarding, the local terminal and context switching. Requires `--kubeconfig` with one file. Helm: `remoteCluster.kubeconfigSecret`, see [Reading another cluster](../deploy/helm/radar/README.md#reading-another-cluster) |
| `--namespace` | (context namespace) | Initial namespace filter (supports multi-select in the UI; also used as RBAC fallback for namespace-scoped users). Unset, Radar uses your saved pick, then the kubeconfig context's namespace, then all namespaces ([Namespace Picker](#namespace-picker)) |
| `--namespaces` | (context namespace) | Initial namespace filters as a comma-separated list, e.g. `--namespaces ns1,ns2,ns3`. Use this when your identity can list resources in specific namespaces but cannot list namespaces cluster-wide. |
| `--namespace-scope` | `false` | Pin namespaced informer caches to a **single** namespace for large clusters (scoping to multiple namespaces is not supported yet). Requires `--namespace`, a kubeconfig context namespace, or a saved local single-namespace pick. Local mode can rebuild the cache when switching namespaces; auth/cloud mode locks the shared cache to the startup namespace. |
| `--port` | `9280` | Server port |
| `--listen-address` | `127.0.0.1` | HTTP listen IP address (IPv4 or IPv6), or `localhost`. Bind a specific local IP or use `0.0.0.0` for all interfaces. Non-loopback access needs authentication and network controls. |
| `--base-path` | | Serve Radar under a URL prefix such as `/radar`. Use when an ingress forwards a subpath without stripping it — everything, including `/api/health`, moves under the prefix. Not supported with `--cloud-url`. |
| `--allowed-hosts` | | Comma-separated hostnames, besides `localhost`, IP addresses and Kubernetes Service names, that an unauthenticated non-loopback listener answers, e.g. `radar.internal`. Other hostnames are refused so DNS rebinding cannot reach Radar. Exact names, or `*.example.com` for names under a domain (not the domain itself); `*` turns the check off. Env: `RADAR_ALLOWED_HOSTS`. See [HTTP Listener](#http-listener) |
| `--trusted-origins` | | Comma-separated origins, besides the address Radar is opened at, that may use Radar's API, including changes and terminals, e.g. `http://radar.internal`. Set this when a proxy in front of Radar rewrites the `Host` header and changes fail with "Radar refused this request". Exact origins, no wildcards. Does not apply to `/mcp` (see `RADAR_MCP_TRUSTED_ORIGINS`). Env: `RADAR_TRUSTED_ORIGINS` |
| `--no-browser` | `false` | Don't auto-open browser |
| `--browser` | | Browser to use when opening the UI, e.g. `firefox`, `google-chrome`, or `Google Chrome` on macOS |
| `--timeline-storage` | `memory` | Timeline storage backend: `memory`, `sqlite`, or `postgres` |
| `--timeline-db` | `~/.radar/timeline.db` | Path to SQLite database (when using sqlite storage) |
| `--timeline-max-size` | `1Gi` | Maximum SQLite DB + WAL size before pruning oldest events (e.g. `800Mi`, `8Gi`; `0` disables) |
| `--history-limit` | `10000` | Maximum events to retain in timeline (memory only) |
| `--show-secrets-in-logs` | `false` | Show logs as they are in the log viewers and their downloads. By default Radar hides the passwords, keys and tokens it recognizes there. What AI agents read, Helm hook evidence and reports made for sharing are redacted either way. Lines of a private key whose first line is not among the lines read are shown. So is a Kubernetes Secret printed as YAML where Radar reads a log line by line (streams, Velero and Substrate logs, and the logs in CloudNativePG reports), as only its last lines tell what it is |
| `--disable-exec` | `false` | Disable pod terminal, debug shells, pod file browsing, CloudNativePG sessions and MCP `exec_pod` |
| `--disable-helm-write` | `false` | Disable release writes, per-release source updates, values previews and `manage_helm`; also global repository/OCI changes without auth. Signed-in global source management and Cloud install/upgrade continue |
| `--disable-self-upgrade` | `false` | Disable upgrading Radar from Radar Cloud, even when Radar's ServiceAccount may patch its own Deployment. Radar Cloud offers no one-click upgrade; upgrade with Helm. Set by the chart's `disableSelfUpgrade` |
| `--secret-access` | `auto` | `manual` reads Secrets wherever Radar's RBAC allows, like `auto`, and tells clients a cluster admin chose where, so views name the namespaces Radar doesn't collect Secrets in. `none` stops Radar from reading Secrets with its own identity: no Secret cache, no TLS Secrets for certificates or traffic sources, no Helm release checks for background callers. Without auth, Helm release and repository changes are off too, as with `--disable-helm-write`. A signed-in person's own reads still work: their Secrets list and Secret pages are read from Kubernetes as them on each request, and nothing they read is kept. Set by the chart's `rbac.secretAccess`; see [Hardening Radar's permissions](security-hardening.md) |
| `--disable-local-terminal` | `false` | Disable the host local terminal |
| `--disable-auto-port-forward` | `false` | Never open a port-forward on Radar's own initiative (metrics, traffic, cost, Argo CD, Agent Substrate and Velero downloads). Port-forwards you start still work. See [Automatic port-forwarding](#automatic-port-forwarding) |
| `--debug-image` | `busybox:latest` | Default image for ephemeral debug containers and node debug pods. On a running Pod, **Debug** opens a target container and image chooser. The chooser shows this default. Leave it unchanged or clear the field to use the server setting. If built-in restricted PodSecurity rejects the default pod debug container, Radar retries with a restricted-compatible Linux security context using the target/pod non-root UID, or UID `65532` by default; point at a compatible mirror for air-gapped / private-registry clusters. |
| `--list-page-size` | `0` (automatic) | Load Pods and ReplicaSets in pages of this many objects when Radar first connects. `0` pages only where [First load of a large cluster](#first-load-of-a-large-cluster) says so. No effect where the first load is streamed. Try `2000` if a very large cluster fails to sync. |
| `--context-switch-timeout` | See description | Overrides the target connectivity check (normally 5s, or 11s with a kubeconfig exec credential plugin). Synchronous switches and in-cluster recovery use a 30s initialization deadline by default. Setting this option overrides that deadline too. Widen on high-latency control planes — see [Tuning for slow clusters](#tuning-for-slow-or-high-latency-clusters). Env: `RADAR_CONTEXT_SWITCH_TIMEOUT`. |
| `--first-paint-backstop` | `5m` | Hard upper bound on the initial critical-cache sync wait before Radar falls through to a partial-data render. Env: `RADAR_FIRST_PAINT_BACKSTOP`. |
| `--namespace-list-timeout` | `5s` | Timeout for the cluster-wide namespace LIST used to decide if the user is RBAC-namespace-restricted. A timeout on a slow control plane is misreported in the UI as "Limited list — RBAC". Env: `RADAR_NAMESPACE_LIST_TIMEOUT`. |
| `--max-scope-candidates` | `20` | Cap on the namespace-fallback probe fanout (used by accounts that can list namespaces cluster-wide but not list a specific kind cluster-wide). Raise above `20` for clusters with more than 20 namespaces. Env: `RADAR_MAX_SCOPE_CANDIDATES`. |
| `--prometheus-url` | (auto-discover) | Manual PromQL-compatible query URL, including Prometheus, VictoriaMetrics, Thanos, or Mimir (skips auto-discovery). In local CLI/Desktop mode, applies only to the launch's initial context and never inherits saved headers. |
| `--prometheus-single-cluster` | `false` | Declare the backend dedicated to this cluster for rightsizing and other supported metrics views, replacing automatic identity matching. [Scope and lifetime](workload-metrics.md#optional-operator-override). |
| `--prometheus-cluster-label` | (automatic matching) | Optional cluster labels for rightsizing and other supported metrics views on a shared backend, also used for the Caretta/Beyla/Istio traffic map on a metrics store you configured, e.g. `cluster=production` (repeatable, ANDed). Alternative to `--prometheus-single-cluster`; leave both unset for automatic matching. Not persisted. |
| `--prometheus-header` | | HTTP header sent with every Prometheus request, format `Key=Value` (repeatable). Required for auth-protected backends. In local CLI/Desktop mode, requires `--prometheus-url` in the same launch and applies only to the launch's initial context. |
| `--prometheus-header-from-env` | | HTTP header sent with every Prometheus request, sourced from an environment variable, format `Key=ENV_VAR` (repeatable). In local CLI/Desktop mode, requires `--prometheus-url` in the same launch and applies only to the launch's initial context. |
| `--beyla-job-selector` | (empty) | Beyla Live Traffic matcher fragment (empty matches Beyla/Alloy jobs there). Workload charts use it only with an explicit scope override and accept one `job` equality or regex matcher. Automatic workload matching discovers custom jobs without it. [Details](workload-metrics.md#request-sources). |
| `--opencost-currency` | (auto-detect, then USD) | Override the ISO 4217 currency label for OpenCost values. Radar labels values but does not convert them. |
| `--auth-mode` | `none` | Authentication mode: `none`, `proxy`, or `oidc` ([details](authentication.md)) |
| `--no-mcp` | `false` | Disable all MCP endpoints |
| `--mcp-read-only` | `false` | Expose only read-only MCP tools; disable `/mcp` (env: `RADAR_MCP_READ_ONLY`) |
| `--mcp-oauth` | `false` | Let remote MCP clients sign in through Radar's OIDC login with OAuth (Helm: `mcp.oauth.enabled`). Requires standalone `--auth-mode=oidc` (not Radar Cloud), MCP enabled and a single replica ([authentication](authentication.md), [MCP](mcp.md)) |
| `--mcp-catalog-stdio` | `false` | Start only the MCP catalog over stdio for registry introspection |
| `--version` | | Show version and exit |

### Tuning for slow or high-latency clusters

In the local cluster picker, Radar checks the target before closing sessions on a connected cluster. You can cancel during that check. Once the switch starts replacing caches, dismissing the progress display or refreshing the tab lets the switch continue. The picker reports its progress. Selecting a cluster during a local reconnect stops that retry. If the retry already closed its connection, cancelling the new selection leaves the picker available.

When you switch clusters in the local picker or retry a kubeconfig connection, Radar first waits for the core resource cache to be ready. If Kubernetes API discovery is still running, Radar waits up to another five minutes by default (set by `--first-paint-backstop`). Once that wait expires, the cluster shows as connected and you can browse built-in resources such as Pods and Deployments. Radar continues discovering custom resources in the background and loads them if you are still on that connection.

The defaults (5 s connectivity check, or 11 s with exec credentials, 5 m
first-paint backstop, 5 s namespace LIST, and 20 scope candidates) are tuned for healthy clusters reached
over fast, low-latency connections. They are too tight for clusters reached
over SSH tunnels, geographically distant control planes, or accounts subject
to API-server throttling, where they surface as one of three symptoms:

- Timeouts while checking target connectivity
- "Limited list — RBAC doesn't allow listing all namespaces" even though the
  account has cluster-wide list permission (the LIST timed out, not RBAC)
- Kinds silently marked denied because the namespace they live in fell past
  the 20-entry candidate cap

Widen the four flags via CLI or via the matching environment variables
(`RADAR_CONTEXT_SWITCH_TIMEOUT`, `RADAR_FIRST_PAINT_BACKSTOP`,
`RADAR_NAMESPACE_LIST_TIMEOUT`, `RADAR_MAX_SCOPE_CANDIDATES`) — env vars
keep secrets out of `ps` and let in-cluster deployments source the values
from a ConfigMap:

```bash
# CLI
kubectl radar \
  --context-switch-timeout=120s \
  --first-paint-backstop=10m \
  --namespace-list-timeout=30s \
  --max-scope-candidates=200

# Environment (e.g. in a Deployment manifest)
RADAR_CONTEXT_SWITCH_TIMEOUT=120s \
RADAR_FIRST_PAINT_BACKSTOP=10m \
RADAR_NAMESPACE_LIST_TIMEOUT=30s \
RADAR_MAX_SCOPE_CANDIDATES=200 \
  kubectl radar
```

Defaults are preserved when neither the flag nor the env var is set, so
existing deployments are unaffected.

### First load of a large cluster

When Radar connects, it copies the cluster's resources once and then follows changes. How it makes that copy depends on where Radar runs and on the cluster's Kubernetes version:

| Radar runs | Kubernetes | First load |
|------------|------------|------------|
| Outside the cluster | 1.37 and later | Streams |
| Outside the cluster | 1.34 to 1.36 | Lists, with Pods and ReplicaSets in pages of 2,000 |
| Outside the cluster | 1.33 and earlier | Lists |
| In the cluster | Any | Streams, or lists if the API server can't stream |

API servers before 1.37 don't compress streams, so over a home or office connection a stream takes several times longer than lists. The cost of lists is more API server memory while many people start Radar at the same moment.

To choose yourself, set `KUBE_FEATURE_WatchListClient` when you start Radar. `true` streams wherever the API server can, and `false` always uses lists, in pages only if you also set `--list-page-size`:

```bash
KUBE_FEATURE_WatchListClient=true kubectl radar
```

The startup log says which one Radar chose (`First load of the cluster uses ...`), and so does the diagnostics overlay (`Ctrl+Shift+D`), under **Cache**.

## MCP exposure

`--mcp-exec-tools` (CLI and Desktop), or `"mcpExecTools": true` in
`~/.radar/config.json`, opts in to `exec_pod`. It defaults to false and is
ignored with `--disable-exec`, `--mcp-read-only`, or disabled MCP. The CLI
flag overrides the config key, including `--mcp-exec-tools=false`. Helm
operators use `mcp.execTools: true`. See [exec_pod](mcp.md#exec_pod).

`--mcp-http-tools`, `"mcpHttpTools": true`, or Helm `mcp.httpTools: true` opts in
to [curl_service](mcp.md#curl_service), independently of `exec_pod`. It defaults
to false, needs in-cluster Radar with writable MCP, and is not affected by
`--disable-exec`. Each call needs `get services/proxy` on the target Service, as the caller or, without auth, as Radar's ServiceAccount. The
CLI flag overrides the config key, including `--mcp-http-tools=false`.
Catalog-only modes omit the tool unless `--fake-in-cluster` is set.
`/api/capabilities.mcpHttpTools` and `/api/config.effective.mcpHttpTools` report
the effective state (older Radar versions omit them: treat absent as off), and startup logs explain a suppressed opt-in.

MCP is enabled with read and write tools by default. `--no-mcp` disables all
MCP endpoints. `--mcp-read-only` keeps `/mcp-readonly` and the internal
`/mcp-investigation` endpoint, while `/mcp` returns 404. Both CLI and Desktop
support these flags. This controls MCP exposure only; UI and REST writes are
unchanged.

Use `RADAR_MCP_READ_ONLY=1` or `"mcpReadOnly": true` in
`~/.radar/config.json` for persistent deployments. CLI overrides environment,
which overrides file settings. Explicitly selecting disabled or read-only mode
overrides a competing mode from a lower-priority source. Explicit false clears
only its own setting. Contradictory flags, or contradictory settings within the
config file, are errors. See [MCP configuration](mcp.md#enabling--disabling) for
examples, boolean parsing and alternate entrypoints.

## Pod logs

Choose a time range to investigate an incident. The Pod log viewer loads up to
5,000 recent lines per container for that window, including when starting a live
stream. If the viewer reports that it reached the limit, older lines in that
window may be missing. An empty time window stays empty.

With a line count selected, Radar can show the previous run when a restarted
container has no output yet. The viewer identifies the previous run and pauses
live streaming. Refresh to check the current run again.

Radar hides recognized passwords, keys and tokens in log views and downloads
by default. `--show-secrets-in-logs` changes this for everyone using that Radar
instance. AI tools and reports still receive redacted output.

## Pod file uploads and edits

The pod file browser can upload a file into the directory it shows, and edit a
text file it previews. Both run over `pods/exec`, so they follow the exec
permission rather than a switch of their own: anyone who can exec into a pod
could already write files through the terminal. `--disable-exec` turns them off
along with the terminal, and Radar Cloud doesn't offer them.

- **Who can write.** The exec runs as the requesting user, so in auth-enabled
  mode the user's own RBAC decides. Inside the container the file is written as
  the container's OS user.
- **How it writes.** The body streams to a temp file in the same directory, and
  is renamed into place only after every byte arrived. A cancelled, cut-off or
  failed upload leaves the destination untouched and removes the temp file. A
  replaced file keeps its owner and permissions, without setuid, setgid or
  sticky; when the container's user cannot keep the owner, the upload is
  refused instead.
- **What it needs.** The container needs `/bin/sh` and `/proc` plus `mktemp`,
  `cat`, `wc`, `ln`, `mv`, `chmod`, `ls` and `rm`. Replacing a file owned by
  another user also needs `chown`. Distroless and scratch images are refused
  with an explanation, and a missing command is named. For an image that can't
  take uploads, `kubectl cp` still works if the image has `tar`.
- **What it refuses.** Symlinks, directories and special files as destinations;
  a directory reached through a symlink (the error names its real location);
  replacing an existing file without the user confirming it; files mounted on
  their own (a `subPath` ConfigMap or Secret); and files over 100 MiB (413). At
  most four uploads run at once per Radar process, and an upload whose data
  stops arriving for two minutes is ended (408). A proxy in front of Radar may
  have a smaller request size limit of its own; raise it to allow uploads.

**Editing** starts from the preview: **Edit** makes it editable, **Save** writes
the file back through the same path as an upload (so the guarantees above hold),
and **Cancel** puts the opened contents back.

- **What can be edited.** What the preview shows: UTF-8 text up to 1 MiB, empty
  files included. The size and text checks run again on save. The byte-order
  mark and line endings are kept as they were. A file that mixes line endings
  stays read-only, since the editor would rewrite them one way.
- **Changed since you opened it.** A save carries the SHA-256 of the contents
  that were opened. Radar re-reads the file and refuses with 409 if it no longer
  matches, was removed, or grew past the limit. The container checks the hash
  again just before the rename, where `sha256sum` exists. Only the instant
  between that last check and the rename is left uncovered. On a 409 the editor
  keeps your edits.
- **Unsaved changes.** Leaving the file with unsaved edits (back, Escape, a
  breadcrumb, closing the browser) asks before discarding them. Closing or
  reloading the browser tab shows the browser's own warning.

Changes apply to the running container only and are lost when it is recreated,
unless they land on a volume that outlives it.

## HTTP Listener

Radar listens on `127.0.0.1:9280` by default, so an unauthenticated local
instance is reachable only from the same network namespace. `localhost` is
accepted as an equivalent spelling. Requests to this loopback-only,
unauthenticated listener must also use a loopback `Host`; Radar rejects other
hostnames so DNS rebinding cannot turn an untrusted site into a local client.
The reserved `*.localhost` family is accepted; arbitrary local DNS and
`/etc/hosts` aliases are not.
To put a non-loopback hostname or reverse proxy in front of Radar, enable Radar
authentication; do not switch to `0.0.0.0` merely to bypass this check.

To reach Radar through a VM, dev container, jump host, or another machine,
opt into a shared listener explicitly:

```bash
radar --listen-address=0.0.0.0
```

To bind only a specific local IP, use e.g. `--listen-address=192.168.1.5` or
`--listen-address=::1`. IPv6 addresses are passed without brackets; URLs use
brackets, e.g. `http://[::1]:9280`. The address must be assigned on the machine.
Hostnames other than `localhost`, interface names, CIDRs, and IPv6 zone IDs are
not accepted. The existing `0.0.0.0` wildcard retains dual-stack behavior where
supported by the OS; `::` selects an IPv6 wildcard.

Browser launch and built-in AI investigations use the selected address.
`radar diagnose` discovers the address through `~/.radar/mcp-port`. Use
`--server http://<address>:<port>` to select an instance explicitly (with
brackets around IPv6 addresses).
External MCP clients should use that address in their configured URL too.
This flag affects Radar's HTTP server; port-forward address options remain
`127.0.0.1`/`localhost` and `0.0.0.0`.

A non-loopback listener can be reached by non-browser clients; CORS is not an
authentication boundary. Enable Radar authentication and restrict network
access whenever binding a non-loopback address. Treat an unauthenticated shared
listener as accessible to anything that can reach the network and do not expose
it outside a fully trusted network.

Without authentication, a shared listener still checks the request `Host`, so a
web page cannot reach Radar by rebinding its own hostname to Radar's address
(Origin checks alone do not stop that). It answers:

- `localhost`, `*.localhost` and IP addresses, such as `http://192.168.1.5:9280`
  or a published Docker port at `http://localhost:9280`;
- single-label names (`http://radar:9280`) and Kubernetes Service names ending
  in `.svc` or `.svc.cluster.local`. The two-label `<service>.<namespace>` form
  can't be told apart from a public domain, so list it (the Helm chart adds its
  own);
- the hosts of `--trusted-origins`;
- hostnames listed in `--allowed-hosts` (env `RADAR_ALLOWED_HOSTS`), e.g.
  `--allowed-hosts=radar.internal,radar.example.com`. Names have no scheme or
  port; `*.example.com` covers every name under `example.com` but not
  `example.com` itself. A custom cluster domain (`radar.radar.svc.example`)
  must be listed.

Any other hostname gets `403` naming the host to add. `--allowed-hosts='*'` turns
the check off and logs a warning. The list does not apply to a loopback-only
listener, which keeps the stricter rule above, or with authentication enabled.

The check sees the `Host` Radar receives. A proxy without authentication in
front of Radar must pass the browser's original `Host` through, or itself accept
only the hostnames you serve Radar at: a catch-all proxy that rewrites every
request to `Host: radar` or an IP address hides a rebound hostname from Radar.
The host local terminal is unavailable on a shared listener even if a client
sends a loopback `Host` value.

The Docker image and Helm chart set `0.0.0.0` explicitly because their HTTP
listener must be reachable through a published container port or Kubernetes
Service. Desktop Radar and temporary `radar diagnose` servers remain
loopback-only.

## Profiling

Radar keeps `/debug/pprof/*` available by default on loopback-only listeners
and when Radar authentication is enabled, so memory, goroutine, and CPU profiles
can be collected from a troubled process without restarting it. Authenticated
installations require sign-in to access these process-wide diagnostics and
refuse `/debug/pprof/cmdline`, because command-line arguments can contain
credentials shared users must not see.

Profiling defaults off on unauthenticated shared listeners, including the
default Docker and non-authenticated Helm deployments. This applies in `--dev`
mode too. Both CLI and Desktop accept `RADAR_PPROF=true` / `false` (or `1` / `0`)
to override the default for troubleshooting. An unset or empty environment value
preserves the automatic default. The automatic policy covers normal use; the
environment override keeps occasional profiling adjustments out of the CLI flag
surface.

Cloud mode continues to omit these routes even with an explicit opt-in.
Profiling exposes process information, including command-line arguments and
goroutine stacks, and active collection has overhead. Heap profiles describe
allocation sites and sizes; they are not raw dumps of cached resource contents.
The diagnostics overlay and generated bug reports use `/api/diagnostics`,
which remains available independently of profiling.

`/metrics` and `/debug/pprof/*` refuse browser requests whose `Sec-Fetch-Site`
header is `cross-site` or `same-site`, including a page on another localhost
port. Open the diagnostic URL directly or use a command-line client. Requests
without that header remain allowed by this guard; browsers generally omit it
over plain HTTP to non-localhost addresses. This guard is not authentication.

## Desktop Window Behavior

On macOS, closing the Radar window hides the app rather than quitting it. The
Dock icon stays; a Dock click, Cmd+Tab, or Radar → Show All brings the window
back with the session intact. File → Close Window (Cmd+W) hides it the same way
the close button does. To quit, use Radar → Quit Radar (Cmd+Q).

Radar keeps running while hidden. That is the point — MCP clients stay
connected across a window close — but it means a hidden Radar still:

- serves its loopback HTTP and MCP endpoints, under your kubeconfig identity;
- holds watches open against the API server for every cached resource kind;
- holds the memory backing those caches.

None of that stops until you quit. If you close the window expecting Radar to
release its cluster access, quit explicitly.

On Linux and Windows, closing the window always quits. Neither gives Radar
anything to reopen from — no Dock, and Wails v2 ships no tray icon — so hiding
there would leave a running process with no way to reach it.

View → Zoom In, Zoom Out and Reset Zoom change the size of the whole app, from
50% to 200%. Radar Desktop keeps the zoom after a reload, a cluster switch and a
restart, as a whole percentage in `~/.radar/desktop-zoom`. Reset Zoom (Cmd+0, or
Ctrl+0 on Linux and Windows) goes back to 100% and deletes the file. On Windows,
menus and tooltips can open away from their button, or outside the window, after
any zoom change, including Reset Zoom, until Radar Desktop restarts. After a
start at a high zoom, the sidebar can also stay icons-only until then. Radar in a browser uses the
browser's own zoom.

## Linux desktop rendering

On some NVIDIA systems, the desktop app may flash black when switching views or show black icons. To fix it, quit the app and launch it with this setting:

```bash
WEBKIT_DMABUF_RENDERER_FORCE_SHM=0 radar-desktop
```

For an AppImage:

```bash
WEBKIT_DMABUF_RENDERER_FORCE_SHM=0 ./radar-desktop_*_linux_amd64.AppImage
```

This setting applies only to that launch. If the window opens black or the app closes, launch normally to return to the default.

For the separate [upstream NVIDIA crash](https://bugs.webkit.org/show_bug.cgi?id=327542), run `kubectl radar` and open the printed URL in your browser.

## Java4Shell CLI

`radar check java4shell` runs the same declared-Java-version check as **Checks → Vulnerabilities**. It connects directly to Kubernetes using `KUBECONFIG` or the standard Kubernetes configuration and uses the selected context's namespace by default. Pass `--kubeconfig`, `--context`, and `--namespace` to select a different target. `--all-namespaces` (`-A`) requires cluster-wide permission to list Pods.

```bash
radar check java4shell -n payments
kubectl radar check java4shell --context staging -n payments -o json --fail-on-match
```

**PATCH FIRST** appears in red when an image declares an affected Java version and its node reports AVX-512 VBMI. Each entry names the workload and container and gives the declared version and upstream advisory fix. Confirm the installed JVM and deploy the fixed build for its vendor. **Check node CPU** lists remaining matches whose node capability is unknown. Matches on nodes that appear to lack VBMI are lower priority. When a more urgent entry exists, the default report summarizes these lower-priority matches. Use `--details` to see each one. A workload with mixed placements appears once per container image, under its highest priority, with the CPU counts for its replicas. Coverage distinguishes missing Java declarations from failed checks.

Table-mode scans automatically save the full JSON report to a private file in the system temporary directory. The table prints the path and a command to reopen the report offline. To keep it in a location you choose, pass `--save-report` with a new filename.

```bash
radar check java4shell -A --save-report java4shell.json
radar check java4shell --from-report java4shell.json --details
```

Use `--details` to print all finding and assessment-gap rows, including image references and node evidence. The default report previews up to 20 entries per visible priority and ten gap rows. Use `-o json` to send the full report to stdout. In JSON mode a file is written only if you pass `--save-report`. Progress goes to stderr. Color is enabled for terminal output and honors `NO_COLOR`.

Radar caps anonymous Docker Hub lookups at 24 uncached image groups per scan to conserve the shared quota. To check a full cluster without that per-run cap, run `docker login` on the machine running Radar, then add `--docker-hub-auth`. Radar uses that login for Docker Hub first, drawing on the account’s pull quota, and still limits the rate of requests. Docker Hub can reject requests for either its six-hour pull quota or a separate traffic limit. Signing in can increase the pull quota. Slowing down helps with bursts. The report names the registry when it receives an HTTP 429. [Docker Hub pull limits](https://docs.docker.com/docker-hub/usage/pulls/) · [Docker Hub troubleshooting](https://docs.docker.com/docker-hub/troubleshoot/) · [Amazon ECR Public quotas](https://docs.aws.amazon.com/AmazonECR/latest/public/public-service-quotas.html)

The command uses the caller's Kubernetes access and registry credentials, including readable pull secrets referenced by the Pods and [opt-in Amazon ECR access](authentication.md#java4shell-registry-access). CPU placement remains unknown where Node facts are unavailable. If a Pod reports a multi-platform image index digest, Radar needs the Node's platform to assess its Java version.

For a private Amazon ECR image, the auth hint includes the registry hostname that Radar tried. Choose a local AWS profile with pull access to that repository. If the profile uses AWS IAM Identity Center, run `aws sso login --profile your-profile` first. Replace the example registry host below with the one shown in your report.

```bash
AWS_PROFILE=your-profile \
  RADAR_ECR_REGISTRIES=123456789012.dkr.ecr.us-east-1.amazonaws.com \
  radar check java4shell -A
```

Use a comma-separated list for multiple registry hosts. The AWS profile supplies the registry identity. Kubernetes admin access covers Kubernetes reads. For registries that use Docker credentials, run `docker login REGISTRY` on the machine running the CLI, then rerun the check.

The command exits with `0` after a completed check and `1` if the check cannot run. With `--fail-on-match`, it exits with `2` after writing a result with at least one affected version declaration. This policy uses the declared Java version, including where CPU capability is unknown. Check the unassessed counts when deciding whether a result covers the containers your CI policy expects. For images where Radar finds no version declaration, `java_home_declared` counts containers whose image sets `JAVA_HOME`, and `no_java_declaration` counts the rest.

## AI Investigations Agent CLI

Built-in AI investigations run an agent CLI installed on the machine Radar runs
on: Claude Code (`claude`), Codex (`codex`), Cursor (`cursor-agent`), or
OpenCode (`opencode`). Radar looks for them on the `PATH` it was started with,
then in these install directories:

| OS | Directories |
|----|-------------|
| macOS, Linux | `~/.local/bin`, `~/.claude/local`, `~/.opencode/bin`, `~/.volta/bin`, `/opt/homebrew/bin`, `/usr/local/bin`, `/home/linuxbrew/.linuxbrew/bin`, `/usr/bin` |
| Windows | `%LOCALAPPDATA%\Microsoft\WinGet\Links`, `%LOCALAPPDATA%\cursor-agent`, `%LOCALAPPDATA%\Programs\OpenAI\Codex\bin`, `%USERPROFILE%\.local\bin` |

Radar picks up a newly installed CLI automatically, or when you click **Check
again** in AI investigations. The startup output has an `AI investigations`
line that says which agent Radar will use, or why investigations are off.

Before the first investigation, while it asks for your consent, Radar runs the
agent's own sign-in status command for Claude Code (`claude auth status`) and
Codex (`codex login status`). If the agent says it isn't signed in, the consent
card shows the command that signs it in and a **Check again** button; you can
still continue, since a status command can miss credentials it doesn't know
about. Radar waits at most 2 seconds for the answer and remembers it for a
minute; with no clear answer, the card shows nothing. If you approve before the
answer arrives, Radar waits for it first. With **Your agent setup**, Radar
doesn't check Codex when `CODEX_API_KEY` or `OPENAI_API_KEY` is set or its
`config.toml` names a `model_provider`, because `codex login status` doesn't
see those; Radar safeguards use neither, so there only the Codex login counts.
Cursor and OpenCode aren't checked:
`cursor-agent status` contacts Cursor's servers, and OpenCode signs in per
model provider.

Which modes Cursor offers depends on the installed CLI. A `cursor-agent` whose
`--help` lists `--permission-mode`, `--allow`, `--deny` and `--tools` offers
**Radar safeguards**, as the default, and **Your agent setup**. With safeguards
Radar starts it with no approve-everything flag: its built-in tools are removed,
only Radar's tools are allowed, and calls to every other MCP server are denied.
That also works where a Cursor team policy turns off Run Everything. An older
`cursor-agent` has no such rules and offers **Your agent setup** alone, which
needs Run Everything.

If the CLI is somewhere else, for example an npm global install under nvm, start
Radar from a terminal where the CLI works, or set `RADAR_AI_CLI_BIN` to its full
path:

```bash
RADAR_AI_CLI_BIN="$(command -v claude)" radar
```

```powershell
$env:RADAR_AI_CLI_BIN = "C:\path\to\claude.exe"; radar
```

With the variable set, Radar uses only that CLI and stops looking for others.
It picks the driver from the file name: a name containing `cursor` runs as
Cursor, `codex` as Codex, `opencode` as OpenCode, and anything else as Claude
Code. If the path is not an executable Radar can run, investigations stay off
until a working CLI is at that path, or the variable is changed and Radar
restarted. The startup line names the path.

## Persistent Configuration

Local CLI and Desktop Radar store machine defaults (`config.json`), personal
preferences (`settings.json`), per-context integration connections
(`clusters.json`) and Agent Substrate connections (`substrate.json`, see
[below](#agent-substrate-connection)) under `~/.radar/`.
Shared OSS installations (in-cluster or authentication-enabled) expose these
installation settings read-only; configure them through Helm values or startup
configuration instead. See [installation settings](in-cluster.md#installation-settings)
for provisioning, upgrades, personal preferences, and the separate Cloud behavior.
The local files below are not a substitute for Helm configuration.

Non-Helm shared OSS still reads `config.json` as startup defaults (including
previously saved integration endpoints); flags override them. It does not adopt
UI-saved audit policy or OCI sources from `settings.json`: move those into
`RADAR_OPERATOR_SETTINGS_FILE` before upgrading. Radar logs a warning when it
ignores those saved settings. Radar does not rewrite `config.json` or `settings.json`
during this transition.

### Config File (`~/.radar/config.json`)

Persistent defaults for CLI flags. CLI flags override these values. Managed via the Settings dialog in the UI or `PUT /api/config`.

For local CLI/Desktop, `prometheus*`, `argoCd*`, `costSource`, and `kubecost*`
fields below are **legacy import sources**, not active integration defaults.
Configure these in [local integration connections](#local-integration-connections)
instead. `opencostCurrency` remains a machine preference. Shared OSS and Cloud
retain installation-scoped configuration; the integration-field descriptions
below describe that installation-scoped behavior.

```json
{
  "kubeconfig": "",
  "kubeconfigDirs": [],
  "namespace": "",
  "namespaces": [],
  "port": 9280,
  "noBrowser": false,
  "noVersionCheck": false,
  "disableAutoPortForward": false,
  "showSecretsInLogs": false,
  "browser": "",
  "timelineStorage": "memory",
  "timelineDbPath": "~/.radar/timeline.db",
  "timelineMaxSize": "0",
  "historyLimit": 10000,
  "prometheusUrl": "",
  "opencostCurrency": "",
  "costSource": "auto",
  "kubecostUrl": "",
  "kubecostClusterId": "",
  "kubecostApiKey": "",
  "prometheusHeaders": {},
  "mcp": true,
  "debugImage": ""
}
```

All fields are optional — omitted fields use built-in defaults.

| Field | Description |
|-------|-------------|
| `kubeconfig` | Primary kubeconfig file (same as `--kubeconfig`) |
| `kubeconfigDirs` | Directories containing additional kubeconfig files (same as `--kubeconfig-dir`) |
| `restoreLastDesktopContext` | Desktop app only: reopen on the cluster last used (default: enabled). `false` always opens on the kubeconfig's `current-context` — see [Startup Context](#startup-context) |
| `namespace` | Initial namespace filter |
| `namespaces` | Initial namespace filters as a list (same as `--namespaces ns1,ns2,ns3`) |
| `maxScopeCandidates` | Desktop app only: the Desktop equivalent of `--max-scope-candidates` (default 20). How many namespaces Radar checks its access in, the kubeconfig context namespace included; raise it when `namespaces` lists more. Takes effect on the next start. The CLI reads `--max-scope-candidates` and `RADAR_MAX_SCOPE_CANDIDATES` only |
| `port` | Server port (default 9280) |
| `noBrowser` | Don't auto-open browser |
| `noVersionCheck` | Disable automatic version checks; Desktop's manual Check for Updates remains available |
| `disableAutoPortForward` | Never open a port-forward on Radar's own initiative (same as `--disable-auto-port-forward`) |
| `showSecretsInLogs` | Show logs in the log viewers with the passwords, keys and tokens in them (same as `--show-secrets-in-logs`). AI agents and reports still get them hidden |
| `browser` | Browser for automatic launch (same as `--browser`; on macOS, app names like `Google Chrome` are supported) |
| `timelineStorage` | `memory`, `sqlite`, or `postgres` |
| `timelineDbPath` | Path to SQLite database (sqlite only) |
| `timelineMaxSize` | Max SQLite DB + WAL size before pruning oldest events (`0` disables; sqlite only) |
| `historyLimit` | Max timeline events to retain (memory only) |
| `prometheusUrl` | Manual PromQL-compatible query URL — works with Prometheus, VictoriaMetrics, Thanos, Mimir, and similar backends. Skips auto-discovery; useful when the backend is not in the same cluster or uses a non-standard service name. Leave it empty and Radar looks for a Prometheus-like Service on startup and after each context switch. While it looks, the Metrics status says "discovering". If it finds a backend it cannot reach, and it can see a NetworkPolicy that blocks the connection, the status names that policy. |
| `opencostCurrency` | Optional ISO 4217 override for values produced by OpenCost or Kubecost. Empty reads `currencyCode` from the pricing ConfigMap referenced by an active OpenCost/Kubecost workload, or literal `DISPLAY_CURRENCY` from an active Kubecost Deployment or StatefulSet, when the selected cost source is tied to the connected cluster; otherwise it falls back to `USD`. In local Settings → Cost, this preference saves automatically for all local clusters, independently of source testing, so it can be changed while a source is unavailable. Radar labels values but does not convert them. Equivalent CLI: `--opencost-currency`; an explicit CLI value remains authoritative while Radar runs and after restart. |
| `costSource` | `auto` (default), `prometheus`, or `kubecost`, shown in Settings as **Automatic**, **OpenCost metrics** and **Kubecost**. Automatic prefers usable OpenCost metrics, then tries Kubecost 3. Local Settings saves the choice per context. See [fallback and retry behavior](integrations.md#opencost-and-kubecost) and the connection checks below. |
| `kubecostUrl` | Optional Kubecost 3 Aggregator base URL. Empty discovers an active local Aggregator Service and tries its named `tcp-api` port (9004). When that port requires SAML/OIDC and no API key is configured, Radar can fall back to the same Service's exact `tcp-api-rbac` port (9008). Federated agent-only clusters need the central URL; root API URLs and URLs ending in `/model` are accepted. |
| `kubecostClusterId` | Cluster ID used to filter a central Aggregator. Empty detects one distinct literal `CLUSTER_ID` from an active FinOps Agent or Aggregator; indirect or conflicting values require an override. Local Settings stores the override with this context's Cost settings; copying another cluster's backend never copies its cluster ID. |
| `kubecostApiKey` | Requires `kubecostUrl` when set. Optional Kubecost service-account key sent as `X-API-KEY`. Values are redacted from settings responses. An explicit key is never bypassed through an auto-discovered unauthenticated port: authentication failure remains visible. Local CLI/Desktop stores new keys in `clusters.json`, with explicit reuse and origin-change protection described below; this `config.json` field is only an import source locally. In Helm, provision a Kubernetes Secret with `cost.kubecost.existingSecret`; Settings is read-only. |
| `prometheusHeaders` | HTTP headers sent with every Prometheus request. Required for auth-protected backends — e.g. `{"X-Scope-OrgID": "my-org"}`. Equivalent CLI: `--prometheus-header Key=Value` (repeatable). Stored in plain text in `config.json` — protect the file accordingly. **Requires `prometheusUrl`**: headers carry credentials, and auto-discovery probes every Service that looks like Prometheus, so with headers configured and no URL Radar refuses to discover (the Metrics status names the rule) rather than send them to endpoints you never named. Settings rejects saving that combination. |
| `argoCdUrl` | Manual argocd-server URL for the Argo CD API integration — skips auto-discovery. |
| `argoCdToken` | Argo CD API token (get-only account recommended). Requires `argoCdUrl`. Stored in plain text — the file is written `0600`; the token is redacted from `GET /api/config`. |
| `argoCdInsecureTls` | Skip TLS verification for argocd-server (self-signed default installs). Scoped to the Argo CD client only. |
| `prometheusHeadersFromEnv` | Header values read from environment variables at startup — e.g. `{"Authorization": "PROMETHEUS_TOKEN"}`. Equivalent CLI: `--prometheus-header-from-env Key=ENV_VAR` (repeatable). Use this with Kubernetes Secret-backed env vars in Helm deployments. Same rule as `prometheusHeaders`: requires `prometheusUrl`. |
| `mcpExecTools` | Opt in to `exec_pod` (`--mcp-exec-tools`, default false) |
| `mcpHttpTools` | Opt in to in-cluster `curl_service` (`--mcp-http-tools`, default false) |
| `mcp` | Enable/disable MCP server for AI tools (default: enabled) |
| `debugImage` | Image for ephemeral debug containers and node debug pods (same as `--debug-image`). Empty = `busybox:latest`; point at a mirror for air-gapped / private-registry clusters. |

The PostgreSQL DSN is **runtime-only** — set it through the `RADAR_TIMELINE_POSTGRES_DSN` environment variable. It is intentionally never written to `config.json` so credentials do not persist to disk in the settings file.

For declarative deployments, `RADAR_COST_SOURCE`, `RADAR_KUBECOST_URL`,
`RADAR_KUBECOST_CLUSTER_ID`, and `RADAR_KUBECOST_API_KEY` override these cost
source fields. When any is set, the source controls are read-only in Settings;
edit the deployment and restart Radar. `RADAR_KUBECOST_URL` does not carry an
API key over from the config file; set `RADAR_KUBECOST_API_KEY` explicitly when
the environment-managed endpoint requires one. Pair that key with
`RADAR_KUBECOST_URL` in the environment. A saved URL does not qualify.
Automatic and Kubecost selection stop on an unpaired key, even when OpenCost
metrics are available. If `RADAR_COST_SOURCE=prometheus` is explicitly set,
Radar discards an unpaired key and logs a warning so image-only upgrades
can continue to use metrics. Remove unused Secret references before upgrading
the chart. The currency override remains separate.

For workload charts, see [Workload metrics](workload-metrics.md)
for the per-chart data requirements, automatic endpoint discovery and attribution,
optional scope overrides, and coverage limits. Finding a Prometheus endpoint does
not imply that it contains application HTTP metrics.

### Settings File (`~/.radar/settings.json`)

User preferences for the UI. Managed via the Settings dialog or `PUT /api/settings`.

```json
{
  "theme": "system",
  "pinnedKinds": [
    { "name": "Deployments", "kind": "Deployment", "group": "" }
  ]
}
```

| Field | Values | Description |
|-------|--------|-------------|
| `theme` | `light`, `dark`, `system` | UI theme preference |
| `pinnedKinds` | Array of `{name, kind, group}` | Resource kinds pinned to the sidebar |
| `lastDesktopContext` | `{name, sourceFile, inFileName}` | Written by the Desktop app for itself: the cluster its window last used, reopened on the next launch. Stripped from `/api/settings`, and never read by `kubectl radar` or the `radar` CLI — see [Startup Context](#startup-context) |

## Cluster Connection Precedence

Radar resolves configured sources first, then falls back to the same environment,
in-cluster, and default-file sources as `kubectl`:

| Priority | Source | Description |
|----------|--------|-------------|
| 1 | Configured kubeconfig file and directories | The primary file loads first, followed by valid files found in configured directories |
| 2 | `KUBECONFIG` env var | Used only when neither a configured primary file nor directories are present |
| 3 | In-cluster config | Tried when no configured source or `KUBECONFIG` exists |
| 4 | `~/.kube/config` | Used when the in-cluster attempt is unavailable |

The Settings values and their matching flags form one source pair. With no
explicit flags, Radar uses both saved values. Passing only `--kubeconfig`
replaces saved directories; passing only `--kubeconfig-dir` replaces the saved
primary file. Passing both flags explicitly combines both sources.

For compatibility with existing directory-mode installations, directories
configured without a primary file suppress ambient `KUBECONFIG`. Radar reports
that suppression in startup logs and diagnostics.

## KUBECONFIG vs In-Cluster Detection

When Radar runs inside a Kubernetes pod, Kubernetes automatically sets the `KUBERNETES_SERVICE_HOST` environment variable. This normally triggers in-cluster configuration using the pod's service account credentials.

However, **explicit kubeconfig takes precedence**. If you set `KUBECONFIG` or pass `--kubeconfig`, Radar uses that instead of in-cluster config. Configured directories also prevent in-cluster detection. This allows you to:

- Run a Radar Cloud agent against a different cluster using `--remote-cluster`
- Use specific credentials instead of the pod's service account
- Test with a custom kubeconfig while developing inside a cluster

**Example: Override in-cluster config**
```bash
# Use an explicit kubeconfig inside a development pod
export KUBECONFIG=/path/to/dev.yaml
kubectl radar
```

This behavior matches `kubectl` and follows the [Kubernetes client-go precedence rules](https://github.com/kubernetes/kubernetes/issues/43662).

## Multiple Kubeconfig Files

`KUBECONFIG` can contain multiple file paths (colon-separated on Linux/macOS,
semicolon-separated on Windows):

```bash
export KUBECONFIG=~/.kube/config:~/.kube/staging-config:~/.kube/prod-config
kubectl radar
```

Alternatively, use `--kubeconfig-dir` to load valid kubeconfig files from one or
more directories. Discovery is non-recursive:

```bash
kubectl radar --kubeconfig-dir ~/.kube/configs/
```

The primary file and directories can be combined:

```bash
kubectl radar --kubeconfig ~/.kube/config --kubeconfig-dir ~/.kube/configs/
```

Radar keeps every file isolated rather than merging their cluster and user maps.
This prevents identical user or cluster names in different files from selecting
the wrong credentials. Context names remain unchanged unless two files use the
same name; later collisions receive a source suffix in the context switcher.
Saved namespace selections are keyed by that visible context name. Integration
settings are keyed by kubeconfig source file and in-file context name instead
(see [cluster identity and recovery](#cluster-identity-and-recovery)).
If adding an earlier source causes a collision suffix to appear,
the renamed context does not inherit preferences stored under its former name;
Radar reports the rename in startup logs and diagnostics so it can be reconfigured.

Files are ordered with primary paths first, followed by directory order and then
filename order. A primary file's `current-context` wins when it declares one;
otherwise Radar uses the first source in order that declares a current context.
Leading `~/` paths are expanded, and references to the same underlying file are
loaded once even when they use different absolute, relative, or symlink paths.
Directory membership is scanned at startup. Changes inside a file that was
already discovered, including added or removed contexts, are reflected while
Radar is running; deleting that file also removes its contexts. A brand-new file
added to a configured directory is discovered after Radar restarts. Directory
entries must resolve to regular files: symlinks to regular kubeconfigs are
accepted, while directories, sockets, pipes, and device files are ignored.

An unusable additional directory does not prevent a valid primary file from
loading. A configured primary source group that contains no usable contexts fails
initialization rather than silently connecting to a directory cluster. Desktop
Radar keeps its window open so the source can be repaired in Settings.

## Context Switching

Radar supports switching between Kubernetes contexts at runtime through the UI. Click the context selector in the header to switch between available contexts.

In shared OSS installations (in-cluster or authentication-enabled), context switching is disabled. The operator selects the connection at startup. This includes Helm installations and Pods using an explicit kubeconfig on a non-loopback listener; a personal loopback CLI in a development Pod remains local.

Switching contexts in the UI never rewrites your kubeconfig — `kubectl` keeps pointing wherever it pointed before.

While you're connected, Radar first checks that the new cluster answers and accepts your credentials. If it doesn't, Radar shows why and how to fix it, and your current cluster stays connected: **Back to** returns to it at once. If a switch fails after Radar has already left the previous cluster, the same button switches back to it.

In local Radar, **Cancel switch** keeps the current cluster while Radar checks the target. Once Radar begins closing the old cluster's sessions, it shows progress as the new cluster's resources load. **Stop switch** stops loading the target and lets you choose a cluster to reconnect. Sessions on the previous cluster have already closed; an open Logs tab keeps its lines, and **Stream** follows the new cluster. A change made from another tab that still shows the previous cluster is refused, and nothing changes on either cluster. **Hide progress** lets the switch continue. Select the switching indicator to reopen progress, or refresh the tab to follow the same switch. The connectivity timeout and initial workload sync limit apply to different stages.

### Cluster proxy

A context can reach its API server through an HTTP, HTTPS or SOCKS5 proxy saved in Radar, without editing the kubeconfig. **Settings → Connection → Cluster proxy** lists every kubeconfig context with its saved proxy, so you can set one before switching to a cluster Radar can only reach through it. A context that fails to connect also offers **Connect through a proxy** on the screen Radar shows. Radar saves a proxy only after the cluster answered through it; saving one for the current context reconnects.

- Accepted URLs: `http://host:port`, `https://host:port` and `socks5://host:port`, the same schemes as a kubeconfig `proxy-url`. They may include `user:password@`; nothing may follow the host and port. Radar checks an `https://` proxy's certificate with the cluster's certificate settings, as `kubectl` does, so it must be one those settings trust.
- A saved proxy takes precedence over the context's kubeconfig `proxy-url` and over `HTTPS_PROXY`. It carries all of Radar's Kubernetes traffic for that context, including exec, logs, port-forward and Helm, and the kubeconfig the local terminal hands to `kubectl` carries it as `proxy-url`. Prometheus, Argo CD or Kubecost that Radar finds in the cluster are reached through the API server, so through the proxy too; a URL you entered for them doesn't use it. The proxy doesn't change how exec credential plugins (`aws`, `gke-gcloud-auth-plugin`, `kubelogin`) reach their identity provider, and the `radar check` and `radar cloud` commands read only the kubeconfig.
- Saving checks that the API server answers through the proxy. An answer that rejects the credentials still proves the proxy works, so the proxy is saved. For a context that skips certificate checks (`insecure-skip-tls-verify`), Radar asks first: the proxy could read what Radar sends to that cluster, including a sign-in token, and the check already sends it. Saving from Settings while port forwards or terminals are open asks first, because reconnecting ends them.
- Each proxy is saved for one context, identified by its kubeconfig file and its name in that file, so a context that gains a source suffix in the switcher keeps its proxy. Renaming the context or moving the file drops it; Settings lists a saved proxy that no context Radar sees now would use, by its address, so you can remove it. A proxy is also saved for the API server it was tested against: when the context later points at another server, stops verifying the API server's certificate, or the saved address isn't valid, Radar connects without the proxy and Settings says so until you save it again or remove it. If the current connection doesn't use what is saved, Settings says so and offers to reconnect.
- Proxies live in `~/.radar/cluster-proxies.json` (mode `0600`), not in `settings.json`. A user and password in the address are stored there in plain text: protect the file and your OS account. The context list and the API return them without credentials. If Radar can't read that file, it connects without a saved proxy, says so where a proxy is set, and refuses to save until the file is fixed or removed, so nothing in it is overwritten.
- Available only in local CLI and Desktop Radar opened over a loopback address. With authentication, in a cluster, connected to Radar Hub, or on a shared listener, the setting is hidden and `PUT /api/contexts/{name}/proxy` returns 403. A proxy saved earlier still applies there, and Radar logs which one it uses.

### Expired credentials

If an active context's credentials expire or are rejected, Radar disconnects cluster-backed work and retries automatically. After you re-authenticate, exec-based credentials are re-probed and static credentials are reloaded from kubeconfig on disk, so Radar can reconnect without a restart. Retries start after 30 seconds and back off to 5 minutes; a credential plugin that stops responding is retried less frequently.

### When the API server stops answering

If the cluster's API server stops answering while Radar is connected (a VPN drop, a laptop waking from sleep, an outage), Radar shows a banner and keeps showing the last state it received. Changes made in the UI are refused until the server answers again. The banner appears within about 30 seconds and clears on its own. An authenticating or mTLS proxy that answers on behalf of a down API server hides the outage.

### Integration settings when switching clusters

| Setting | Local CLI / Desktop scope |
|---|---|
| Metrics URL, authentication and tenant headers | Stored directly for this kubeconfig context |
| Argo CD URL, token and TLS verification | Stored directly for this context, credentials require an explicit URL |
| Cost source (Automatic / OpenCost metrics / Kubecost) | Context-specific |
| Kubecost URL and API key | Stored directly for this context, credentials require an explicit URL |
| Kubecost cluster ID | Context-specific, **never** inherited from another cluster's settings |
| Prometheus-based costs | Use this context's metrics connection |
| Workload-metrics scope evidence / assertion | Rechecked; process-local assertions are not stored in a connection |
| Namespace selection | Remembered per visible kubeconfig context in `settings.json` |
| Currency, UI preferences, OCI sources | Existing machine/personal scope; not per-cluster connections |

### Local integration connections

In **Settings → Metrics / Logs / Argo CD / Cost**, configure the selected context and
choose **Save changes**. **Discard** resets the form without changing saved settings.
Switching A → B → A restores A's settings. A context with no saved settings uses
discovery. Local CLI and Desktop share `~/.radar/clusters.json`.

**Upgrading from discovery with an Argo CD token or Kubecost API key**

1. Choose an explicit server or Aggregator URL reachable from the machine running Radar.
   For a ClusterIP-only Service, use a trusted endpoint or maintain your own port-forward
   to the intended cluster. Verify the target and TLS certificate before entering
   credentials. Stop the forward when switching clusters and avoid reusing its
   local address for another service while the saved connection is active.
2. In the affected context, open **Settings → Argo CD** or **Settings → Cost**.
   If the saved connection shows **Settings unavailable**, choose **Use a different connection**.
   Enter the URL and supply the token or key again. Check the Kubecost cluster ID
   before saving. Radar keeps a valid mapping for the same cluster. If the target
   changed or cannot be verified, enter the correct ID or leave it blank for
   automatic detection. Save and confirm replacement.
3. For anonymous discovery, choose **Use auto-discovery** or **Reset to Automatic**
   in the replacement form, then save. Check that the service permits anonymous access.

If only the previous global file has a credential without a URL, Radar skips
that import and can use anonymous discovery. Review the notice in **Settings →
Overview** and enter the connection again on its tab. No saved credential is
sent to the discovered service.

Saving replaces the affected integration on the current connection and cancels its in-flight requests and automatic port-forwards. Open views cancel affected fetches and refetch. Metrics saves also refresh cost, traffic and charts that use the metrics backend, including when Settings reports that the saved backend is unreachable.

Local Prometheus discovery can fall back to port-forwarding. If access is denied,
the error names the missing permission when available, such as `list pods` or
`create pods/portforward`. Grant it in the Prometheus Service’s namespace, or
configure a reachable URL. In-cluster Radar uses Service addresses instead.

**Use auto-discovery**, below the backend URL, stages an empty connection and
names what saving will remove from this context: the endpoint and credentials.
On Cost the same action is **Reset to Automatic**: it also returns the cost
source to Automatic and removes the Kubecost cluster mapping. **Save changes**
applies it; **Discard** restores the saved settings. The action is disabled when
already automatic without overrides.

**Copy:** on another context, choose **Copy settings from…** and select the
source from the searchable picker: another context, or **Previous global
settings** (see below). The current form becomes an
unsaved draft; adjust the endpoint or credentials before choosing **Save changes**.
Choosing another source replaces the draft without saving it.
**Discard** restores the previous settings. Replacing an existing connection
requires confirmation when saving. This makes an independent copy, not a shared reference. Later edits
affect only the selected cluster.
Another context appears as a source only when it has a saved explicit endpoint
(URL) for that integration. A local save or copy that omits the URL keeps
the draft's starting URL. A missing secret edit keeps its current value.
A replacement starts empty. An invalid profile with a changed or unknown
cluster identity does not prefill its old Kubecost mapping when you copy.

Only copy a backend that serves the destination cluster. A reachable endpoint
does not prove it contains that cluster's data. Authentication and tenant headers
are copied server-side on Save; their values are never returned to the browser.
You can replace or remove them in the draft. If the source changes before Save,
Radar rejects the stale copy rather than silently using different credentials.
Kubecost's source cluster mapping is never copied: keep or edit the destination ID, or
allow discovery to detect it.
Environment-backed headers retain references, not resolved secret values; both
copies can still depend on the same environment variable.

**Edit:** the regular form always edits this context only. Each context stores
its own endpoint and credentials.

**Credentials:** Settings displays header names and whether a token/key exists,
never saved values. Type directly into a credential field to replace its value;
leave it untouched to keep it, or choose **Remove** to clear it when saving.
Changing URL origin (scheme, host or port) requires replacing or clearing every
retained credential, including after copying. Plain HTTP is supported but
does not encrypt credentials in transit; use HTTPS outside trusted local paths.

**Connection checks:** Metrics and Logs (Loki) save first and then test reachability; an
unreachable backend remains saved with a warning. Saving an Argo CD endpoint or
token, Kubecost mode, or Automatic with any Kubecost override (URL, API key or
cluster ID) tests an isolated candidate first; a failed test blocks the save and
leaves the previous connection active. Switching to auto-discovery and confirming
a changed cluster save without a test. Automatic with no Kubecost overrides, or
Prometheus-based cost mode, saves that preference without claiming a
successful backend test. Explicit Kubecost connections check this cluster's
mapping and data readiness; cost queries require a narrow cluster filter. Central Argo connectivity does not add cross-cluster resource
discovery.

**Cleanup:** switching to discovery or replacing saved settings explicitly removes
this context's previous credentials.
Other contexts are unchanged. Missing kubeconfigs never trigger automatic deletion.
**Settings → Connection → Integration settings by cluster** lets you explicitly remove an
integration for a kubeconfig entry no longer loaded, including old credentials
and mappings. For the current context, use its integration tab.
An entry marked **Kubeconfig not loaded** comes from a kubeconfig file this Radar
run didn't load; it may still be in use by another Radar process.

Unsaved edits stay in the dialog when switching Settings tabs. Closing it asks
before discarding them. If another client changes the active cluster while you
are editing, Radar freezes the old draft; explicitly discard and reload to edit
the new cluster. A stale save is rejected rather than applied to a different
context or merged with a concurrent file edit. If Radar loses the cluster and
reconnects to it, the draft stays and can still be saved. The exception is an
Agent Substrate draft, which has to be discarded and entered again.

#### Loki

**Settings → Logs (Loki)** connects the Loki that stores this cluster's pod logs.
It stores a URL and optional headers per context, like Metrics: `X-Scope-OrgID`
for a multi-tenant Loki, `Authorization` for a gateway that requires it. Header
values are sent only to the server they were saved for and never returned.
Headers need a URL: Radar never sends them to a Loki it discovered, and a
shared installation started with `--loki-header` but no `--loki-url` refuses
to start.

Without a URL Radar finds Loki in the cluster: a Service named `loki-gateway`,
`loki-query-frontend`, `loki-read` or `loki`, or labelled
`app.kubernetes.io/name=loki`. Running in the cluster or with authentication,
Radar looks only in the `loki`, `logging`, `monitoring` and `observability`
namespaces and its own, so a Service someone creates in their own namespace
can't take Loki's place; if Loki runs elsewhere, set `--loki-url`, and the
status says so. A local Radar searches every namespace it can read, with those
namespaces first. Within that order a gateway or query frontend comes first,
and when the two best Services are equally good and in different namespaces,
Radar connects to neither and asks for the URL. It tries
the Service address first, then a port-forward to the port the Service targets
on its pod (locally this needs `create pods/portforward` in Loki's namespace).
Gossip, canary and headless Services are skipped unless nothing else matches.
Each candidate gets a few seconds through its forward before Radar tries the
next. When Radar can't list Services, Settings says so rather than reporting
that no Loki was found.
After a failed attempt, neither reading the status nor reading logs starts
another one for 30 seconds; reads in that time return the last error. A
cancelled or slow read keeps the connection.

On connecting, Radar reads Loki's label names and picks the stream labels that
carry the namespace, pod, container and Job name (`namespace`/`pod`/`container`
for Promtail and Alloy, `kubernetes_*_name` for Fluent Bit, `namespace_name`/`pod_name` for
the Logging operator's fluentd output, `k8s_*_name` for
OpenTelemetry). Settings shows what it found. Loki without a namespace or pod
label can be connected, but pod log history needs both. Only
`/loki/api/v1/labels` is read in this release.

**A Loki shared by several clusters.** Its streams usually carry a label naming
the cluster (`cluster`, `k8s_cluster_name` or `cluster_name` are detected). In
shared installations, `--loki-cluster=<value>` (or `<label>=<value>` for another
label name) makes every History read match this cluster's value. With
authentication, Radar refuses History while Loki has a cluster label and no
value is set, since a pod name in one cluster would otherwise read the same
name in another; without authentication the status says the label is there.
When `--loki-cluster` names a value but Radar finds no label to match it on,
History is refused. A cluster label Radar doesn't detect and nobody named is
not matched. A local Radar reads with the connection you saved and takes no
`--loki-cluster`.

Launch flags: `--loki-url` (skips discovery), `--loki-header Key=Value`
(repeatable) and, in shared installations, `--loki-cluster`. Locally they apply to the launch context only, as
`--prometheus-url` does, and `--loki-header` needs `--loki-url` in the same
launch. In shared installations the flags configure Loki for the process; with
none, Radar discovers it. `GET /api/loki/status` reports the state with a
redacted address and never a header value.

#### File editing and refresh

Let Settings create context keys and accepted target fingerprints. Each entry
stores its own configuration directly under `profiles[context-key].integrations`,
keyed by `metrics`, `argocd`, `cost` and `loki` (a `loki` entry has the same
`url`/`headers`/`headersFromEnv` shape as `prometheus`). For example, within an existing
context's `integrations.metrics` settings (keep the actual `target` and
`identity` generated by Radar):

```json
{
  "target": "<existing accepted target fingerprint>",
  "prometheus": {
    "url": "https://metrics.example.net/prometheus",
    "headersFromEnv": {
      "Authorization": "PROMETHEUS_TOKEN",
      "X-Scope-OrgID": "PROMETHEUS_TENANT"
    }
  }
}
```

Environment variables must exist in the Radar process;
Desktop does not necessarily inherit your terminal environment. Missing variables
pause only the affected connection. Environment-backed header references are
file-edited, not editable in Settings. Radar rejects unknown fields and
validates accepted cluster targets, URLs, HTTP headers and integration-specific
rules when it reads the file; an invalid connection pauses only that integration.

CLI and Desktop reread bounded file contents at HTTP and MCP operation entry. Background work uses the settings captured by its integration member. A content hash
avoids reparsing unchanged data. Concurrent saves use a file lock and revision
checks. Draft revisions cover the selected context and integration, including
redacted credentials: saving Argo CD or another cluster does not invalidate an
unfinished Metrics draft. The exception: importing previous settings with an
explicit endpoint on any context requires open drafts for that integration on
other contexts to reload. A concurrent edit to the same settings requires reloading.
Copy also checks the source revision, so an endpoint or secret cannot change
unnoticed between selection and applying the copy.
The final write also checks the entire file, so overlapping saves during a
connection test can still conflict rather than overwrite another process.
Malformed JSON, unrecognized fields or an unsupported version block the file
without overwriting it. A recognized field used with the wrong integration, or
another semantically invalid connection setting, blocks only that integration;
unrelated edits preserve the invalid connection. Some empty JSON values accepted
by the reader are normalized when written; the schema describes the written form.

The stored format is versioned independently of Radar releases. Future format
changes must retain support for existing v1 files or provide an explicit
migration. Older readers reject unfamiliar fields and versions rather than
silently dropping data. A newer format produces upgrade guidance, not an
instruction to repair or delete the file.

#### Cluster identity and recovery

The context key includes the kubeconfig source path and in-file context name.
Same-named contexts in different files do not share credentials. If a context is
renamed or its file moved, copy its saved connection to the new context, then
remove the old connection from **Settings → Connection → Integration settings by cluster**.
Tools that write a new temporary kubeconfig for each shell produce a new key
each time; launch Radar with `--kubeconfig` pointing at the stable file instead.
That section groups saved integrations by kubeconfig entry; removal is offered
for entries no longer loaded, with a confirmation for the selected integration.
Each integration reads as saved, or as auto-discovery (Cost: Automatic) when
it was switched back and no endpoint, credential or cluster mapping is left.
Overview's collapsed **Configuration files** section explains the three local files and
credential storage; the info button beside the cluster name in each integration
tab identifies its kubeconfig entry. In-cluster installations show operator
configuration guidance instead of local-file information. Discovery-only credentials may require
reentry. An unavailable kubeconfig is distinguished from a context confirmed
removed from a readable file.

If you save a Kubecost URL while disconnected and Radar cannot resolve the
cluster ID, Settings reports that it saved the URL without checking it. Cost
checks the saved connection once Kubernetes is available.

CAPI profiles use management-source/namespace/name identity, not temporary
kubeconfig paths. Changes to the Kubernetes server, CA trust, TLS settings, proxy
or user reference pause each affected integration, because a saved endpoint may
now serve a different cluster's data. **Review changes** asks whether the
settings still apply and lets you keep selected integrations together. To
decline instead, **Use auto-discovery instead** (Cost: **Reset to Automatic**)
removes that integration's saved endpoint and credentials after a confirmation,
when the profile is otherwise valid. An invalid profile shows **Settings unavailable**
instead. Use **Use a different connection** to replace it. Anonymous discovery without a saved
mapping needs no confirmation. Token rotation alone does not prompt. Replacing
a cluster behind identical endpoint, trust and user reference is not detectable
by this fingerprint.

#### GKE system metric connections

With GKE system metrics enabled, local Radar can read Cloud Monitoring using
Google's hosted Prometheus API. This path requires neither an in-cluster
frontend nor managed Prometheus collection. For a local session, replace
`SCOPING_PROJECT_ID` with the project whose metrics scope includes the cluster.
Your Google identity needs permission to read time series in that scope.

```sh
RADAR_GKE_AUTH="Bearer $(gcloud auth print-access-token)" kubectl radar \
  --prometheus-url='https://monitoring.googleapis.com/v1/projects/SCOPING_PROJECT_ID/location/global/prometheus' \
  --prometheus-header-from-env=Authorization=RADAR_GKE_AUTH
```

Radar reads the header at launch. Rerun the command for a fresh token after it
expires. The explicitly configured URL also serves Radar's raw PromQL queries,
which can read the token's full metrics scope. [Google's Prometheus HTTP API](https://docs.cloud.google.com/stackdriver/docs/managed-prometheus/query-api-ui#prometheus_http_api)

On GKE, Radar first reads the usual Prometheus-compatible backend. When a
supported chart has no conventional measurements, Radar can obtain that chart
from a Google Managed Service for Prometheus query frontend alongside the
regular backend. A chart with usable conventional data returns immediately.
With only the Google frontend, Radar serves the supported native charts. Autodiscovery trusts only the
`frontend` or `gmp-frontend` Service in the operator-managed `gmp-public`,
`gmp-system` or `gke-gmp-system` namespace. Keep Pod and Service writes in those
namespaces limited to platform operators. For a frontend in a custom namespace,
configure its URL explicitly. Locally, automatic detection uses the Kubernetes
Service proxy (GET on `services/proxy` in the frontend's namespace).
In-cluster it uses the Service address. Discovery verifies the Service's
selected Pods and queries for native node data from the connected cluster.
GKE managed collection and the query frontend are installed independently.

Radar obtains the GKE project, control-plane location and cluster name from
the connected API server's OpenID issuer. If the issuer cannot identify the
cluster, those three exact values can be supplied as `project_id`, `location` and
`cluster_name` in the existing metrics cluster-label setting. Conflicting values
withhold native charts. A manually configured endpoint keeps priority and can
supply conventional and native series together. With an explicit URL, Radar
checks only that endpoint for both sources and sends configured headers only to it. [GKE chart coverage](workload-metrics.md#google-kubernetes-engine-system-metrics)

#### Startup overrides and older settings

An explicit local `--prometheus-url` is a complete, read-only **Set for this
launch** override bound to the initial context and target. It never inherits
saved headers; local header flags require the URL flag in the same launch.
Argo CD and cost environment overrides similarly form complete, context-bound
launch configurations, not layers over saved credentials. Switching away
disables the override; returning to that target restores it. Restart without
the override to edit its saved settings.

Workload-metrics scope assertions remain process-local and clear on a context
switch attempt, even an unsuccessful one. Saved settings never restore them.
Repairing a connection that was unusable at startup resumes automatic matching,
not its startup assertion.

Older global `config.json` integration settings are not applied to every
cluster in local mode. When the loaded kubeconfig has exactly one context, Radar
assumes they were meant for it and imports them at startup. This happens once,
when `clusters.json` is first created: the first such launch imports, settings
removed later are not restored, and other single-context kubeconfig files launched
afterwards use the picker below. Integrations set by startup flags or environment
are left alone. With several
contexts, **Copy settings from… → Previous global settings** in each integration
tab fills an editable draft; **Save changes** imports it for the current cluster,
while **Discard** leaves its connection unchanged. Picker entries describe
sources without an endpoint, such as a cost source preference. A previous
token or key without a URL prevents importing that integration. The disabled
entry explains why. Saved credentials remain hidden. An explicit endpoint
can be imported once per integration, then copied from that context.
Kubecost mappings stay with their original context. Settings → Overview explains
the change and links to the affected tabs until you choose **Don’t show again**,
which silences these reminders everywhere without removing the picker entry.
The old file stays as a recovery copy, never a fallback; removal does not
resurrect it. Older Radar versions still read that global file, so rolling back
does not preserve the new context-scoped behavior.

Missing-connection hints in Metrics, Rightsizing, PVC usage, Cost (including
workload and application tabs), and Argo CD diff/health views keep their usual
**Configure** action and add a note when previous global settings can be copied
for this cluster. Metrics and Cost also note when another context's saved settings
are available to copy if that backend serves this cluster; Argo CD does not, because
the server that matters is the one owning the Applications in this cluster. The
action opens the relevant Settings tab and never imports or saves anything.
Existing errors remain visible, and a previous connection is not a guarantee
that its backend is reachable. Working views are unchanged: if auto-discovery
finds a working backend, Settings → Overview still explains the change.
These recovery hints are for local CLI/Desktop configuration, not operator-managed
or embedded Cloud installations.

In-cluster OSS settings remain Helm/operator-controlled and read-only in the UI.
Cloud remains installation-scoped; `clusters.json` is not a Hub
configuration transport.

The profile file and lock are created with Unix mode `0600`; a newly created
directory uses `0700`. Existing directory permissions are not changed. Headers
are plaintext, not encrypted: protect backups and your OS account. When creating
or replacing the file manually on Unix, set `chmod 600 ~/.radar/clusters.json`;
Radar does not change existing file permissions merely by reading it. Atomic
replacement prevents partial writes but does not guarantee the latest save
survives sudden power loss. On Windows,
protect access with user-directory ACLs; Unix modes are not an ACL guarantee.
Locking is intended for local filesystems, not validated for network homes.
On Windows, an open reader or antivirus scanner may briefly prevent atomic
replacement. A failed save leaves the previous file and running connection
unchanged; reload and retry after that reader finishes.

Shared OSS/Cloud configuration remains installation-scoped. A shared deployment's
header-only configuration may still pair with its URL flag; changing a saved
server requires replacing every inherited header source. These installations do
not read local profiles.

Cross-origin HTTP redirects are refused, including for custom auth
and tenant headers. Headers require an explicit URL and are not sent during auto-discovery.
[Workload matching](workload-metrics.md#automatic-attribution) and
[PVC scope](workload-metrics.md#pvc-usage-scope) describe the cluster-identity
checks and their limits. Other name-based metrics do not have those checks.

In-cluster Radar has no context switcher. Configure the integration for that
installation, using Secret-backed environment variables for credentials where
supported; local config persistence is not a replacement for deployment configuration.

#### Automatic port-forwarding

Running locally, Radar reaches the services it discovers in a cluster (Prometheus,
Hubble Relay, Calico Goldmane, Caretta's metrics store, Kubecost, Argo CD) through a port-forward when
it can't reach them directly. Each port-forward is a `pods/portforward` request, which
some clusters audit or alert on.

To stop this, start Radar with `--disable-auto-port-forward`, or set
`"disableAutoPortForward": true` in the config file. It applies to every context for
the whole run. Prometheus, Hubble and Argo CD discovery still try a direct
connection to the Service. Calico, Caretta and Kubecost discovery have no direct path
from your machine. An integration Radar can't reach shows as unavailable and says why.
For metrics (which Caretta traffic also reads), Kubecost and Argo CD, save the URL
for that cluster in Settings to use it. Hubble has no URL setting, so it needs a
direct route to the `hubble-relay` Service.

Agent Substrate's API is reached through a port-forward whenever no endpoint is
saved; there is no direct attempt first. With port-forwarding off, save an endpoint
in [Settings → Agent Substrate](#agent-substrate-connection).

On a Radar only you can reach, Velero downloads (a run's messages, contents, log and
volumes) go through a port-forward first when the download link names a Service in the
cluster (a short name only if it does not exist on your machine), one for each read. If
that fails, Radar tries the address directly. With port-forwarding off, only the direct
attempt is made; if that cannot reach the store, set `publicUrl` on the storage location
(Velero's AWS plugin only; the Azure and GCP plugins refuse it). See
[Reaching the object store](velero.md#reaching-the-object-store).

Port-forwards you start from the UI, and evidence collection you trigger from the UI
or an AI agent, still open port-forwards.

For a tunnel you start yourself, choose a Service to follow a workload through
a rollout. If the backing Pod disappears, the Service forward shows
**Reconnecting** while Radar waits for another eligible Pod. If the forward
stops with an error, fix the cause and choose **Retry**. A forward to a
specific Pod ends when that Pod goes away. Start a new forward to its replacement.

A placeholder `--prometheus-url` does not do the same job: it applies only to the
launch context, so switching to another context goes back to discovery.

### OpenObserve (local)

Local Radar can read a cluster's metrics from an OpenObserve organization that
many clusters write to. You save the connection once and turn it on cluster by
cluster. A cluster you haven't turned on never uses OpenObserve, even when
OpenObserve has its data.

**In Settings.** Open Settings → Metrics and choose **OpenObserve** instead of
**Prometheus-compatible**. The first time, enter the OpenObserve address, the
organization ID (empty means `default`), a user or service account
email and its token, then click **Save changes**. Advanced holds an extra CA
certificate file and a cluster label override. Radar saves only when the login
works and it finds this cluster in OpenObserve:

- Found by cluster ID: saved.
- Found only by cluster name: the button asks you to confirm that name, and
  saves once you do.
- Not found: nothing is saved. Radar says why, lists the cluster names
  OpenObserve has, and shows how to add the ID label (below).

For the next cluster, switch to it and choose OpenObserve again: Radar offers
the saved connection filled in, so **Use for this cluster** tests and saves it
for that cluster. Changes to the connection apply to every cluster that uses it. Leaving the token empty
while the address, organization and user stay the same keeps the saved token.
**Use Prometheus for this cluster**, under Prometheus-compatible, turns
OpenObserve off for the current cluster only; **Remove OpenObserve connection** removes the connection
and every cluster's match. Saving and removing work only while Radar listens
on this machine alone, not on a shared `--listen-address`.

**From the command line.** The same connection, saved with the CLI:

```bash
radar openobserve connect --url https://openobserve.example.com --org default \
  --user radar@example.com --token-env OPENOBSERVE_TOKEN [--context NAME] [--yes]
radar openobserve status        # the connection (never the token) and this context's match
radar openobserve disconnect    # removes the connection and every match
```

`connect` saves the connection, tests it, and turns OpenObserve on for one
context (the current one unless `--context` is given). Run it again with
`--context` for other contexts; the saved connection is reused. Other flags:
`--token` (stored in plain text), `--ca-cert FILE` (an extra CA bundle to
trust), `--cluster-label NAME` (a cluster label Radar doesn't already know).
`--token-env` reads the token from an environment variable, and wins over a
saved token when the variable is set and not empty; Settings shows such a token
as coming from that variable and keeps it.

Both save an `openobserve` entry in `~/.radar/config.json`, readable only by
you. A token typed in Settings or passed with `--token` is stored there in
plain text. Each cluster that uses OpenObserve has an entry in `matches`, keyed
by its kube-system namespace UID:

```json
"openobserve": {
  "baseUrl": "https://openobserve.example.com", "org": "default", "user": "radar@example.com",
  "tokenEnv": "OPENOBSERVE_TOKEN", "caCertFile": "/path/ca.pem", "clusterLabel": "",
  "matches": { "<kube-system namespace UID>": { "label": "cluster", "value": "prod-eu", "by": "name", "confirmedAt": "2026-11-23T10:00:00Z", "context": "prod-eu" } }
}
```

Changing the address or organization removes the saved matches, since they
describe another organization's data.

**Links to logs and traces.** On a cluster that uses OpenObserve, Pods,
Deployments, ReplicaSets, StatefulSets, DaemonSets, Jobs and CronJobs link to
OpenObserve: **Last 24 hours in OpenObserve** with the logs, which for a
workload includes Pods that are gone, and **OpenObserve traces** next to the
name, for the last hour. Each opens a new tab, filtered to that workload in
this cluster. You sign in to OpenObserve as yourself; Radar doesn't pass on its
token. The links open the `default` log and trace streams, where OpenObserve's
collector writes. A link is missing when its stream doesn't exist, or lacks the
fields that tell the cluster, namespace and workload apart. The logs link is
also missing when the cluster sent no logs in the last 15 minutes, and the
traces link when the workload sent no traces in the last hour. To check, Radar
searches each stream once for the whole cluster, reading one timestamp from the
logs and the names of the workloads and Pods that sent traces. It keeps the
answer for up to an hour, and searches again after 10 minutes when the answer
hides the link. If the search fails, the link stays. On a cluster matched by
name, the logs and traces must carry the name under the same label, and rows
that carry another cluster's ID are left out.

**Matching.** Radar finds each cluster by its kube-system namespace UID. It
looks for that UID in a `radar_cluster_uid` label (Prometheus remote write) or
in the OpenObserve collector's `k8s_cluster_uid`. When neither is there,
Radar looks up a sample of the cluster's running Pods, suggests the cluster
name they are stored under and asks you to confirm it (in the CLI, `--yes`
accepts it). Only a confirmed name is ever used, and never the shared default
name `cluster1` or a name another cluster's Pods also use. Nor is a name
starting with `_o2_`: OpenObserve treats its dashboard placeholder (`_o2_all_`
by default, changed with `ZO_DASHBOARD_PLACEHOLDER`) as "any value" and drops
the filter, so don't name a cluster after it. A collector sending such a name
is matched by its cluster ID alone. A name match carries
a standing warning: if another cluster writes under the same name, Radar can't
tell them apart. An ID match is looked up again each time Radar activates the
cluster.

Add the ID label so the match can't break:

- Prometheus remote write, in `prometheus.yml`'s `global` section:
  `external_labels: { radar_cluster_uid: "<kube-system UID>" }`
  (kube-prometheus-stack: `prometheus.prometheusSpec.externalLabels`).
  `kubectl get namespace kube-system -o jsonpath='{.metadata.uid}'` prints the UID.
- OpenObserve: its collector already sends the UID. Give each cluster a
  unique cluster name instead of `cluster1` (the `k8s.cluster.name` resource
  attribute); until then Radar refuses the metrics that carry only the name
  (kube-state metrics such as restarts and HPA, and scraped disk metrics).
  The name must be this cluster's alone over the last 7 days, and those
  metrics are read over the last 7 days only: a 14-day chart shows them from
  7 days ago, and a query reaching earlier (an offset or an @ time) is
  refused. No other collector may send the name, and no other
  cluster may write metrics under it in any cluster label (Radar checks
  `kube_pod_info` and `up`, and that every node with Pods under the name is one
  this cluster's collector reports). A cluster rebuilt under the same name gets
  those metrics once the old data is more than 7 days old.

**What changes.** For a matched context the normal metrics views, rightsizing
and the AI's `query_prometheus` read OpenObserve. Every query gets this
cluster's filter added, including free-form PromQL (a filter on the cluster
label in the query is kept alongside it, so it can only narrow the answer:
`radar_cluster_uid!="<this cluster>"` returns nothing), and series of other
clusters are dropped from answers. A query that would write a cluster label
(`label_replace`, `label_join`, `count_values`) is refused as the caller's
error, and so is `scalar()`: its bare number carries no cluster label to
check, so query the vector instead (`sum(x)`, not `scalar(sum(x))`). A series
or label lookup with no time range reads the last hour,
because OpenObserve refuses one without it. Metric metadata and the list of
metric names aren't available: OpenObserve answers both for the whole
organization, and no filter narrows them to one cluster. The AI's
`discover_metrics` says so when asked for metric names; label values for a
named metric still work. A chart OpenObserve holds no data for says
"OpenObserve has no data for this chart", and Settings → Metrics lists those
metric families as "No data in OpenObserve for: …", under "OpenObserve · shared
connection · matched by cluster ID" (or "matched by confirmed name").

**The `cluster` label.** OpenObserve removes the `cluster` label on remote write
by default: it is its HA deduplication label (`ZO_PROMETHEUS_HA_CLUSTER`). Use
`radar_cluster_uid`, or name your cluster label something else, such as
`cluster_name`.

**CPU throttling from the OpenObserve collector.** The collector's gateway
scrapes cAdvisor but, by default, keeps only the disk read and write metrics,
so the CPU throttling chart says "OpenObserve has no data for this chart". To see it, add
`container_cpu_cfs_(periods_total|throttled_periods_total)` to the `keep`
regex of the `cadvisor` job in the collector's Helm values
(`gateway.receivers.prometheus.config.scrape_configs`). Helm replaces lists
rather than merging them, so copy the whole `scrape_configs` list from
`helm show values openobserve/openobserve-collector`, change that regex, and
upgrade with `--reuse-values -f <file>`. Node and volume charts don't read the
collector's node and volume metrics yet.

**Precedence for each cluster:** OpenObserve, when the cluster is turned on for
it, wins even over a Prometheus URL set by hand for the context; the hand-set
URL stays saved and is used again once you switch the cluster back to
Prometheus. Then a Prometheus URL set by hand (saved in Settings, or
`--prometheus-url` on its launch context), then auto-detected Prometheus. A
cluster that isn't turned on keeps using its own Prometheus. When OpenObserve
can't be reached for a cluster that uses it, metrics show "OpenObserve
unavailable" rather than another backend's data. Radar checks the match on
startup and on each context switch and remembers the result for five minutes.
A change made in Settings applies at once; one made with the CLI applies the
next time Radar switches to the context or restarts.

**Version.** Radar reads OpenObserve's version from its config endpoint
(`/api/<org>/config`, or `/config` before v1.1). OpenObserve before v1.2
ignores a filter on a label a metric doesn't have, so Radar warns and only
shows metrics whose data carries the cluster label; others show as having no
data. OpenObserve before v1.1 also answers label lookups (the values of a label,
such as Pod names) from every cluster's series, so Radar refuses them there.
When the version can't be read, Radar keeps both checks on (the label check
always, the metric check unless a test query shows the store filters). Upgrade
to v1.2 or later.

**Service account.** OpenObserve's open-source edition has no read-only role
(RBAC is an Enterprise feature), so a service account can also write. Use a
dedicated one for Radar; Radar only reads.

**Local only.** Radar running in a cluster has no OpenObserve choice in
Settings, ignores the entry and logs
`Ignoring the OpenObserve entry in ~/.radar/config.json: OpenObserve connections are local only`.
For Radar Cloud, connect OpenObserve in Radar Hub instead.

### Agent Substrate connection

Agent Substrate keeps its actors, templates and workers in its own API server,
not in Kubernetes. A private local Radar (CLI or Desktop, authentication off,
loopback listener) reads that API once you choose who it reads as, in
**Settings → Agent Substrate**. The section appears for clusters that serve
Substrate (`ate.dev`), and for clusters that still have a saved connection so
you can disconnect it.

- **Shared** reads as `ate-system/ate-client`, minting its token the way
  `kubectl ate` does without `--token-file`. You need `create
  serviceaccounts/token` in `ate-system`.
- **Token file** sends the bearer token from a file on your machine. Radar reads
  the file on every call, so a rotated token is picked up without reconnecting.
- **Atespaces** (optional) names up to 64 atespaces to read one by one, for an
  identity that may read them but not list them.
- **Advanced:** by default Radar port-forwards to Service `ate-system/api`, which
  needs your Kubernetes access to forward to its Pod, and verifies the server's
  certificate against Substrate's ClusterTrustBundles in the cluster, which you
  need access to list. An **Endpoint** (`host:port`) dials directly instead.
  It still verifies against those bundles unless you give a **CA file** (PEM),
  and checks the name `api.ate-system.svc` unless you set a **Server name**.
  With `--disable-auto-port-forward`, set an endpoint.

The choice is saved per context in `~/.radar/substrate.json`. It is a separate
file from `clusters.json` because older Radar versions reject integration types
they don't know in `clusters.json`, which CLI and Desktop share. It holds file
paths, never a token. Save it from Settings rather than editing it by hand.

Each saved connection records the cluster it was saved for. If the context later
points at a different cluster, the connection pauses until you review the new
target in Settings and reconfirm it, or disconnect. Changing where a saved
credential is sent (endpoint, CA file or server name) also asks you to confirm
before Radar sends it.

On in-cluster Radar and Radar Hub, **Settings → Agent Substrate** is read-only:
it shows the installation's settings and whether you can read. Operators set
`substrate.api.*` in the Helm chart (see
[installation settings](in-cluster.md#installation-settings)) or the matching
environment variables: `RADAR_SUBSTRATE_API_ENABLED` (default `true`),
`RADAR_SUBSTRATE_ENDPOINT` (default `api.ate-system.svc:443`),
`RADAR_SUBSTRATE_SERVER_NAME` (default `api.ate-system.svc`),
`RADAR_SUBSTRATE_CA_FILE` (a PEM file; unset uses Substrate's ClusterTrustBundles)
and `RADAR_SUBSTRATE_ATESPACES` (a comma-separated fallback for when listing
atespaces is denied). Who may read is described in
[Authentication](authentication.md#agent-substrate-api).

## Workload metrics overrides by run mode

Workload metrics and PVC usage normally use automatic identity matching.
`--prometheus-single-cluster` and repeatable `--prometheus-cluster-label` replace
it for workload request/resource charts, history, Pod comparison and PVC usage.
They also scope rightsizing, the overview, namespace, Node and HPA charts, diagnose
vitals and OpenCost costs from the metrics store; see
[other views in a shared store](workload-metrics.md#other-views-in-a-shared-metrics-store).
Leave both unset for automatic matching. Configured labels must exist on each
affected metric source, including kubelet volume stats. See
[scope and remedies](workload-metrics.md#pvc-usage-scope).

The same `--prometheus-cluster-label` labels also scope the Caretta, Beyla and
Istio traffic map when it reads a metrics store you configured. See
[Traffic map in a shared metrics store](#traffic-map-in-a-shared-metrics-store).

| Run mode | How to configure an explicit override |
|---|---|
| Local CLI / `kubectl radar` | Supply the flag on each launch that needs it. These overrides have no `config.json` key or environment-variable equivalent. |
| Desktop | Automatic matching is supported; these overrides are not exposed in Desktop's flag parser or Settings. Use standalone CLI Radar if an explicit override is required. |
| In-cluster OSS | The operator supplies `traffic.prometheusSingleCluster` or `traffic.prometheusClusterLabels` through Helm/GitOps, which applies them at process startup. |
| Radar Cloud | The installation's operator configures the same Radar Helm values; this is not a viewer preference or a Hub authentication setting. |

Changing the Kubernetes connection, logical metrics backend or headers clears
an active override and resumes automatic matching. A new local port-forward to
the same discovered Service is not a different backend. Only reapply an override
after verifying the new connection's scope. See [operator override details](workload-metrics.md#optional-operator-override).

### Traffic map in a shared metrics store

When the traffic map reads Caretta, Beyla or Istio traffic from a metrics store
you configured (`--prometheus-url`, Helm `traffic.prometheusUrl`, or a URL saved
in Settings), it tries to keep to this cluster's traffic. It uses the
`--prometheus-cluster-label` labels when they're set, otherwise the cluster
label kube-state-metrics carries for this cluster's Pods. Stores Radar finds on
its own, including Caretta's own store, are read as they are.

When the traffic doesn't match this cluster's labels, may include other
clusters' traffic, or Radar couldn't check, the map says so and links here. A map
without a note isn't proof, though: traffic under one cluster name Radar can't
confirm, or with no cluster label at all, is shown as is. In a shared store,
label each cluster's traffic where it's scraped or sent to the store (for example
with a relabel rule or an external label), and set this cluster's label and value
the same way as for workload metrics
([by run mode](#workload-metrics-overrides-by-run-mode)). The traffic metrics
must carry every label you set; traffic without them isn't shown.

## Startup Context

Which cluster Radar comes up on depends on how you launched it.

**The Desktop app reopens where you left off.** The context selected at startup and every successful context switch are recorded as `lastDesktopContext` in `~/.radar/settings.json`, and the next launch reconnects to it — the natural behaviour for a window you closed and reopened.

**`kubectl radar`, `radar`, and `radar diagnose --standalone` start on the kubeconfig's `current-context`**, as `kubectl` would. A command typed right after `kubectl config use-context staging` runs against staging, and a cluster picked in the Desktop app days ago never redirects it. Terminal runs don't record switches either, so nothing you do in one moves where the Desktop app reopens.

The separation is not a preference: the remembered cluster is written under a Desktop-scoped key that the CLI never reads, and there is no setting that opts the CLI in.

To stop the Desktop app reopening on the last cluster, turn off **Reopen on the last used cluster** in Settings → Connection, or set in `~/.radar/config.json`:

```json
{
  "restoreLastDesktopContext": false
}
```

Details worth knowing:

- The remembered context records the kubeconfig file it came from, not just its name — the name alone is not a stable handle. With several kubeconfigs loaded, two files can define the same context name, and which one keeps the unqualified name depends on the order the files are read, so adding a file can hand that name to a different cluster.
- Radar reopens only on an exact match: the same context, in the same file. Anything else — the context renamed or deleted, the file moved or no longer loaded — opens the kubeconfig's `current-context` instead, and says so in Diagnostics. A same-named context in another file is not treated as evidence that it is the same cluster; losing the convenience costs a click, landing on the wrong cluster costs more.
- If the remembered cluster is unreachable (VPN down, for instance), Radar reports the connection failure rather than silently connecting to a different cluster. Pick another cluster from the header.
- Clusters connected through CAPI are never remembered: their kubeconfig is a temporary file that no longer exists on the next run.
- Turning the memory off takes effect on the next Desktop start: it clears the remembered cluster as well as stopping new recording, so turning it back on later starts fresh rather than reopening a cluster you stopped using months ago.

## Local terminal context

Each local terminal tab shows the context Radar put in its temporary kubeconfig,
with **Opened for** in the terminal toolbar. Hover over the label to see the full
context name. This records the terminal's startup configuration; shell settings,
`KUBECONFIG` changes, and explicit command flags can override it.

Switching clusters in Radar leaves existing local shells running. A terminal
opened for another context shows **Different context** and a **New terminal**
action in the existing toolbar. Hover over the notice to see both full context
names. The action opens a shell for the context Radar is now showing.
Each tab retains the full context selected when it was opened. Reconnecting
starts a new shell only while Radar has that context selected; otherwise it
asks you to switch back or open a new terminal for the current context. The
tab keeps its previous context label during reconnect attempts.
Reconnect and Retry are disabled while Radar is showing a different context.
When a context is selected, the toolbar says **Requested** before the first shell starts. The server checks
the requested context against the same snapshot it exports, so switching
contexts while a tab is opening cannot start that shell for a different context.
Commands supplied by actions such as **Authenticate in terminal** are sent once
per tab. Reconnecting does not repeat a command that was already sent. If the
connection closes before it is sent, the command remains pending for the next
connection.

If Radar cannot create a temporary kubeconfig, the existing original/inherited
kubeconfig fallback remains available and the tab says **Context not confirmed**.
That shell's Kubernetes target has not been established by Radar. If the selected
context differs from the tab's requested context, its notice says **Requested
context differs**, and the tooltip keeps that request distinct from a confirmed
kubeconfig.
The Desktop app can also open an unconfirmed recovery shell when no kubeconfig
is available. Its explicit empty-context intent must match the server's empty
active context; once a context is selected, open a new terminal for it.
These checks preserve context selection across opens and reconnects; they do
not enforce a shell's live command target or detect a kubeconfig context being
repointed to a different physical cluster under the same name.
If a context switch fails before Radar changes its active client, a terminal
requested for the new context is refused. Finish recovering that connection,
switch back to the previous context, or copy the recovery command into an
external terminal. Radar will not substitute a shell for the previous context.

## Namespace Picker

The header has a namespace picker on the right. Pick a single namespace to focus the view, or **All namespaces** to see everything you have access to. Cluster-scoped resources (Nodes, Namespaces, PVs, StorageClasses) appear regardless of the pick if your RBAC permits them — they have no namespace to filter on. Namespace-restricted users without their own cluster-scoped RBAC won't see cluster-scoped sections at all.

The pick belongs to the browser tab. Picking in one tab doesn't change your other tabs, or what anyone else sees, and a tab keeps its pick when you reload it, including **All namespaces**. A new tab starts from the last pick made on this Radar for the kubeconfig context, in any tab. Locally that last pick is remembered across restarts. In shared (auth-enabled) deployments it lives until Radar restarts or reconnects to the cluster, and it is shared by everyone Radar maps to the same Kubernetes user, so with a shared identity a new tab can start on someone else's last pick.

The pick stays applied as you move between views. When it leaves a resource list empty, the list says how many of that kind are in other namespaces you can read, with a **Show all namespaces** button. A count Radar couldn't read in full, or one limited by your access, reads "At least N". Under `--namespace-scope` Radar holds no other namespace, so the list says nothing more.

The pick narrows Radar's own views only, and only because the UI sends it with each request. An API read that names no namespace (`?namespace=` / `?namespaces=`) never inherits a remembered pick: it returns everything you're allowed to see, within the `--namespace-scope` pin when one is set. So the same user reading through another client — AI tools over MCP, Radar Cloud's fleet-wide views and background pollers, or `curl` — is never quietly narrowed to a namespace picked while browsing. A few UI surfaces deliberately cover all your namespaces regardless of the pick: the namespace list in the ⌘K palette, the **My permissions** dialog, and the standalone Cost view (which disables the picker). Home's Cost Insights card follows the pick.

Until you make a pick, local sessions default to the namespace set on the kubeconfig context (kubectl parity — the same namespace `kubectl` would use, including one set via `kubectl config set-context` or `kubens`). An explicit `--namespace` / `--namespaces` flag outranks the kubeconfig value, and contexts without either default to **All namespaces**. Once you pick namespaces or explicitly choose **All namespaces**, that choice is what new tabs start from for the context and the kubeconfig value is no longer consulted.

The picker's list comes from a live namespace LIST. When that LIST fails for a reason other than RBAC (a timeout right after switching clusters, while caches are still loading, is the usual one), Radar answers from its namespace cache once that has synced, and otherwise with only the context and `--namespace` namespaces. Either way the response carries `listFailed`: the UI asks again until a LIST succeeds (after 3s, backing off to 30s), and doesn't drop a tab's pick by a list that may lag a namespace created moments ago.

The picker shows your own filter. Radar itself can collect some kinds in only some namespaces, for example when its credentials can list Pods only in `team-a`. When it does, a **Partial** button appears beside the picker, unless you picked only namespaces where Radar collects every kind. Click or tap it (or focus it and press Enter or Space) to open a panel that lists which built-in kinds Radar collects in which namespaces, the same limit lists, counts and search report for the kinds they show; Esc, a click elsewhere or moving focus away closes it. A group of more than three kinds shows a count that expands into the full list. On a phone there is no room beside the picker, so the same list is at the bottom of the namespace dropdown instead. Only namespaces you can see are named. When Radar can't list every namespace it collects in (its namespace LIST is denied, or the namespaces it checked at startup were capped), the panel adds that it may collect in more than it lists. It covers the built-in kinds Radar watches through its dynamic cache too, such as DRA ResourceClaims; custom resources aren't covered yet. Under `--namespace-scope` the picker already says Radar watches one namespace, so it adds nothing.

When Radar starts with `--namespace-scope`, the picker controls the process-wide cache scope instead of just a view filter, so it is one setting for every tab and every user. Namespaced informer caches are pinned to one namespace while cluster-scoped resources remain cluster-wide. Local/no-auth sessions can switch the scoped namespace by opening a fresh connection on the same clients. If opening fails, Radar goes disconnected and Retry opens the previous namespace pin. Auth-enabled and Radar Cloud sessions lock the picker to the startup namespace so one user cannot reshape the shared backend cache for everyone.

**Single namespace only.** `--namespace-scope` pins the cache to exactly one namespace; scoping to several namespaces at once is not supported yet. Passing more than one (e.g. `--namespace=a,b`) fails at startup with a clear error rather than silently caching nothing. When scoped, the namespace picker becomes single-select, and a switch re-points the whole cache to the new namespace rather than adding to it.

### Namespaces missing from the picker

If your account can use resources in some namespaces but isn't allowed to list namespaces cluster-wide, Radar can't discover which namespaces exist. The picker then shows only the namespaces Radar has been given: the kubeconfig context's namespace and any you configure. Add every namespace you use, then restart Radar:

```bash
kubectl radar --namespaces ns1,ns2,ns3
```

Radar Desktop doesn't take command-line flags, so set the same list in `~/.radar/config.json` (this works for the CLI too):

```json
{ "namespaces": ["ns1", "ns2", "ns3"] }
```

Radar probes each listed namespace for access and watches every namespace where access is granted — resource views then cover all of them, not just the first. The list is also each user's initial picker selection: locally via the launch URL, and in shared (auth-enabled) deployments as the default a user's first tab starts from. Like any pick, it narrows only the UI's views, not API reads that name no namespace. Clearing the picker back to **All namespaces** is then what new tabs start from. The picker can switch between those namespaces or keep several selected at once.

This covers built-in resource types and custom resources alike: CRDs (GitOps, Gateway API, etc.) are probed per-kind across the same list and watched in every granted namespace. A custom resource kind refused everywhere Radar checked stays refused for a minute before Radar checks again, so access granted to it while Radar runs can take that long to appear. The list is capped by `--max-scope-candidates` (default 20), counting the kubeconfig context namespace when it isn't in the list. Rather than silently probing a subset, the CLI exits with an error, and Radar Desktop opens with the error in its window and doesn't connect; raise the cap with `maxScopeCandidates` in `~/.radar/config.json` and reopen Desktop.

## Audit evidence under partial access

The unused ConfigMap/Secret check distinguishes observed use from evidence of no
use. A visible workload or supported controller reference establishes use. An
unused finding requires the relevant consumer inventories to be readable under
Radar's audit scope and initially synced for that namespace. Unknown subjects
contribute neither findings nor passing/evaluated counts. Scan-level
`missingInputs` reports `configmap-references` or `secret-references` when this
prevents an evaluation; zero findings alone do not establish a complete scan.

`secrets` is also missing when Radar skips the Secrets in
[its own namespace](helm.md#radars-own-namespace). When that is the only Secret
gap, `onlyProtectedSecretsUnread` is `true` beside `missingInputs`, and Radar's
Checks page and Home's Best practices card don't warn about it, since nobody can
act on it. Radar Cloud's fleet Checks doesn't read the field. `/api/resource-counts`
sends it for the Secret count too, and then Secrets alone don't put `≥` on
Configuration in Home's All resources card. The APIs still report the gap itself
(`missingInputs`, and the Secret count's coverage, or `forbidden` when that is
the only namespace in scope), and so do the MCP tools. The field is absent when
Radar isn't certain or predates it, and then every gap it reports still warns.

The namespace picker selects audit subjects. For Reflector-annotated subjects,
authorized visible consumers of remote mirrors can still establish source use.
Unreadable cross-namespace consumers can prevent proving a Secret unused even
when all local workloads are visible. ClusterIssuer credential namespaces are
resolved from an observed cert-manager controller's explicit flag, including its
literal or downward-API namespace environment value; an unresolved namespace is
unknown. Explicit flags take precedence over configuration files; no controller default or unread file value is assumed.

These checks cover Radar's supported reference fields, not arbitrary controller
behavior. Cache readiness records initial synchronization, not continuous watch
freshness; the existing scan memo can lag evidence changes by up to five seconds.
The per-resource audit endpoint remains a findings array and has no completeness
metadata. Use the scan response or AI resource context when that distinction matters.

### Resource budget checks

Missing CPU/memory request and limit checks recognize both container resources
and shared Pod budgets in `spec.resources` (or the workload's Pod template).
Regular containers and restartable init sidecars are checked; one-shot init
containers are excluded from these efficiency checks.

For standalone Pods with no owner references, Radar reads the stored, admitted
specification. Owned Pods are not checked directly by these efficiency checks.
For workload
templates, it considers request-from-limit defaulting, namespace LimitRanges,
and possible shared-budget admission behavior. When those possibilities disagree,
Radar leaves the affected evaluation unknown rather than reporting a certain
pass or failure. Scan-level `missingInputs` includes `pod-resource-defaulting`
when this uncertainty prevents an evaluation. These are configuration checks,
not measurements of actual consumption. If LimitRanges cannot be listed,
workload-template efficiency checks are skipped and `missingInputs` includes
`limitranges`.

### Per-resource check suppression

Add `radarhq.io/ignore-checks` with comma-separated check IDs to the resource
named in a finding, for example `singleReplica,hostNetwork`. For workload
Pod-spec findings, put the annotation on the Deployment or other owning workload,
not only on its generated Pods. Unknown check IDs have no effect. The annotation
travels with the manifest and suppresses the matching findings for every Radar
reading it; it does not disable those checks for other resources.

The same annotation on a Namespace skips the listed checks for every resource
in that namespace, while they stay on everywhere else:

```bash
kubectl annotate namespace batch-jobs radarhq.io/ignore-checks=cpuLimitMissing
```

It adds to any annotation on the resource itself and does not affect
cluster-scoped resources such as PersistentVolumes. Radar applies it only when
it can list Namespaces cluster-wide; otherwise those findings stay visible.
With authentication on, a user who cannot read Namespace objects can still
infer from the hidden-findings count that their namespace carries the
annotation and which check IDs it lists.

### Storage review checks

Three snapshot checks in **Efficiency**, at **Medium** posture priority
(`warning` in the raw scan):

| Check ID | Flags | Threshold |
|---|---|---|
| `pvcNoConsumer` | Bound PVC with no consumer observed | More than 24 h since `Unused=True` when its transition time is known; otherwise PVC older than 24 h |
| `pvcLongPending` | Pending PVC with no consumer observed, including WaitForFirstConsumer claims | PVC older than 24 h |
| `releasedPV` | Released PV kept with Retain, or not yet deleted with Delete; Failed PV (reclaim failed after its claim was deleted) | Retain: 24 h after release, or release time unknown. Delete: 1 h grace when release time is known, or immediately on a `VolumeFailedDelete` warning from the last 24 h. Failed: immediately |

A consumer is any Pod (completed ones included) or a Deployment, ReplicaSet,
StatefulSet, DaemonSet, Job or CronJob template. Templates count at zero
replicas, and every StatefulSet claim-template ordinal counts, including those
left after a scale-down. Generic ephemeral Pod volumes also count. A Pending
PVC clone counts as a consumer of its source claim when `dataSource` or
`dataSourceRef` names a core PersistentVolumeClaim. `dataSource` uses the
destination's namespace; `dataSourceRef` uses its explicit namespace when set,
otherwise the destination's namespace. A Bound clone does not count.
Clone destinations count even if owned, young or deleting.
Claims with a controller owner reference are excluded from audit subjects.
CRD consumers (such as virtual machines), snapshot operations and external consumers
may not be seen:
**no consumer observed is not a statement that storage is safe to delete**.

On Kubernetes 1.37+, the PVC protection controller sets an `Unused` condition on
Bound claims (feature gate `PersistentVolumeClaimUnusedSinceTime`, beta, on by
default). Radar uses it when present:

- `Unused=False` (a running Pod uses the claim) counts as a consumer, even if
  Radar did not observe the Pod.
- With `Unused=True`, the 24 h floor counts from when the claim became unused
  rather than from its creation, and the finding reports the condition's time.
  That time is approximate: Kubernetes notes it can be off in either direction
  because of controller delays. Right after the feature is
  enabled (for example, after an upgrade to 1.37), every unused claim's
  timestamp is the enable time, so long-unused claims are held back for 24 h
  and then reported with that shorter age.
- Observed Pods and templates still count as consumers, including a
  zero-replica StatefulSet.
- No condition, or status `Unknown`, keeps the creation-age behavior. Absence
  never means a claim is unused. `pvcLongPending` doesn't use the condition.

The namespace picker selects PVC subjects. PVs and StorageClasses need the
caller's cluster-scoped list grant; without the PV grant, PVs are not subjects
of that caller's scan. `pvc-consumers`, `persistentvolumeclaims`,
`persistentvolumes`, `pv-deletion-events` and `pv-release-time` appear in `missingInputs` only
when that input's absence left a subject unevaluated. A gap that still lets a
finding fire is stated in the finding instead, such as **reclaim policy not
visible**, **StorageClass binding mode not visible** or **Deletion warning
events not fully visible**.

- Bound PVs count as passing `releasedPV` subjects; Available and Pending PVs are not counted.
- Deleting claims and volumes (`metadata.deletionTimestamp` set) are `stuckTerminating` subjects, not storage-check subjects: that check flags them after 5 minutes. When the blocking finalizer is `kubernetes.io/pvc-protection` or `kubernetes.io/pv-protection`, the finding explains what holds the deletion and what happens when it is released, and warns against removing the finalizer by hand. A deletion can't be cancelled, so it doesn't tell you to complete it either.
- In a namespace whose consumer inventories are unreadable or unsynced, an eligible claim with an observed consumer or a Bound claim with `Unused=False` still passes; any other eligible claim is neither a finding nor a pass (`pvc-consumers`).
- A Released Delete PV within its 1 h grace, with incomplete event coverage (complete only when the caller can see all namespaces) and no observed current warning, is unknown: neither evaluated nor passed (`pv-deletion-events`).
- PV thresholds use time since `status.lastPhaseTransitionTime`, which also excludes warnings from before the current phase. Without a nonzero transition time, release duration is unknown: a Released Delete PV without a recent deletion warning is neither evaluated nor passed (`pv-release-time`); a recent warning still establishes failure. A Released Retain PV is flagged with **release time unknown** and **PV age**, without implying the 24 h grace elapsed.

## Custom relationship rules

Radar links resources through owner references, label selectors and the
integrations it knows. Your own CRDs often name other objects in a field Radar
can't interpret, such as an `InternalApp` naming its Service in
`.spec.serviceName`. A relationship rule tells Radar which field names what.
Radar then shows the link everywhere it shows relationships: Related Resources
on both objects, the resources topology, the AI resource context and MCP tools.

Rules live in two places, in the same format:

- **On your machine**, as any number of `.yaml`, `.yml` or `.json` files in
  `~/.radar/relations/`. The CLI and Radar Desktop read the folder at startup
  and apply a file within a few seconds of it being added, edited or removed.
- **In Radar Cloud**, as one document for the organization that every connected
  cluster applies ([below](#rules-from-radar-cloud)). This is how Radar
  installed in a cluster gets rules. The CLI and Radar Desktop use only their
  own files.

### Write a rule

A rule file, or the Radar Cloud document, looks like this:

```yaml
version: 1
rules:
- name: app-backing-service          # unique; lowercase letters, digits, dashes
  source: {group: platform.acme.io, kind: InternalApp}
  label: backend                     # optional link label, up to 40 characters
  ref:
    path: .spec.serviceName          # client-go JSONPath, without braces
    target: {group: "", kind: Service}
- name: app-dependencies
  source: {group: platform.acme.io, kind: InternalApp}
  ref:
    path: .spec.dependencies[*].serviceRef   # objects with name and optional namespace
    crossNamespace: true                     # allow targets in other namespaces
    target: {group: "", kind: Service}
- name: pipeline-outputs
  source: {group: platform.acme.io, kind: Pipeline}
  label: outputs
  ref:
    path: .spec.outputs[*]           # objects naming their own kind
    targets:                         # the kinds a value may name; others are skipped
    - {group: apps, kind: Deployment}
    - {group: platform.acme.io, kind: WorkerPool, scope: namespaced}
```

`path` is a JSONPath made of fields, indexes and filters, such as
`.spec.serviceName` or `.spec.backends[?(@.enabled==true)].name`. The value it
finds can be:

- a bare name, looked up in the source's namespace;
- a `namespace/name` string (object names can't contain `/`, so a value with
  one always names a namespace);
- an object with `name` and an optional `namespace` (`ref.fields` renames the
  keys read from it: any of `name`, `namespace`, `kind`, `group` and
  `apiVersion`);
- with `targets`, an object that also carries `kind`, and `group` or
  `apiVersion`, choosing among the listed kinds.

A value naming another namespace is skipped, and counted as a `read_error` in
the rule's [status](#check-that-a-rule-works), unless the rule sets
`crossNamespace: true`; a cluster-scoped source naming a namespaced target
always needs it. Radar treats a custom target kind as namespaced: for a
cluster-scoped one, set `scope: cluster` on the target, or its names never
match.

A link means only that a field of the source names the target. Radar never
treats it as a dependency, a backend, management or ownership; use `label` to
say what it means.

### Where links appear

- **Related Resources**: References on the source and Referenced By on the
  target, named by the rule's label, such as "References · backend". An
  object Radar already lists in another section, such as a ScaledObject
  under Autoscaler, isn't listed again.
- **The resources topology**, as a dotted teal edge with the rule's label. A
  namespaced CRD object is drawn when it links to something already drawn, up
  to 50 per kind, and only when CRDs are shown. The resources topology doesn't
  draw these links for a rule whose source is a built-in kind such as a
  Deployment.
- **The AI resource context and MCP tools**, as `ruleReferences` on the source
  and `ruleReferrers` on the target, each with the rule's `label`.

Application grouping doesn't use these rules.

### Check that a rule works

Open an object of the rule's source kind: Related Resources lists the target
under References, and the target lists the source under Referenced By.

On your machine, `GET /api/custom-relations/status` shows what Radar loaded and
what each rule finds. The CLI and Radar Desktop write their port to the first
line of `~/.radar/mcp-port`:

```bash
curl -s "localhost:$(head -n1 ~/.radar/mcp-port)/api/custom-relations/status"
```

It lists:

- each file, with the problems of any file Radar couldn't use;
- the rules in effect and the file each came from;
- for each kind the rules read, whether Radar holds its objects (below);
- a count per rule: the source objects, the targets they name, how many of
  those Radar holds, one example of a target it doesn't hold, and any values
  it couldn't read (`read_error`). A rule that links nothing usually reads the
  wrong field.

| Kind state | Meaning |
|---|---|
| `ready`, `built_in` | Radar holds the kind's objects |
| `syncing` | Radar is listing the kind's objects |
| `not_installed` | the cluster doesn't serve the kind |
| `not_watched` | Radar may not list it (usually RBAC), or doesn't collect that built-in kind, as with Secrets under `--secret-access none` |
| `unknown` | Radar isn't connected to a cluster yet |

A rule over a kind that isn't `ready` or `built_in` links nothing yet.

A file Radar can't use is reported and keeps its last usable version in effect
(none, if it never had one); the other files still apply. When two files define
a rule with the same name, the file first by name wins.

### Rules from Radar Cloud

An organization owner keeps one rules document for the whole organization in
Radar Cloud, under **Settings → Integrations → Your resource kinds**, with
**Add rules** or **Edit rules**: start from the example or load a `.yaml`,
`.yml` or `.json` file, and save, or remove it.
Saving replaces the whole document. A document with problems is refused, with
each problem named by rule and field. Members can read and download it.

Connected clusters apply a saved document within seconds, and a cluster that
was offline picks it up when it reconnects. Clusters need Radar 1.22.2 or
later. Check a rule in Related Resources as [above](#check-that-a-rule-works);
if no link shows, check that the cluster's Radar can list and watch the rule's
kinds ([Limits](#limits)).

To save the document from a script, use an owner's personal access token,
created on the **Agents** page. `GET https://api.radarhq.io/api/orgs` with the
token lists only its organization, whose `id` goes in the address:

```bash
jq -n --rawfile yaml rules.yaml '{yaml: $yaml}' |
  curl -X PUT -H "Authorization: Bearer rhp_..." -H "Content-Type: application/json" \
    --data-binary @- https://api.radarhq.io/api/orgs/<org_id>/custom-relations
```

`GET` on the same address returns the saved document, and `DELETE` removes it
from every cluster.

### Limits

- One file or document up to 256 KiB, and 100 targets per object.
- At most 100 rules, and 20 that read every namespace (`crossNamespace`, or a
  cluster-scoped target), across all your files or in the Radar Cloud
  document. Files over a limit leave the rules in effect.
- Radar watches every kind a rule names, so a rule over a very large CRD costs
  the memory of watching it.
- Installed in a cluster, Radar's ServiceAccount must be able to list and watch
  each kind a rule reads; add private API groups to the chart's
  `rbac.additionalCrdGroups`.

## Radar Cloud

Radar is free and fully functional without an account. A Cloud button in the
header offers to connect the cluster to [Radar Cloud](https://app.radarhq.io) —
optional, and nothing else depends on it.

A few places also mention Radar Cloud where it adds something the local app
can't do:

- The AI setup screen lists Radar Cloud after the local agents, when no agent
  is installed.
- In a shared installation, where local AI investigations can't run, a line
  above the issue list says so and names Radar Cloud. Its X hides it for good.
  The Settings AI tab says the same.
- A GitOps app that deploys to another cluster links to Radar Cloud, where both
  clusters can be seen together.

Each one opens the same Cloud dialog. None of them sends anything on its own.
When one opens the Cloud dialog, the dialog's copy request and the links you
open from it name that hint (below, and `utm_term` on the links).

| Variable | Effect |
|---|---|
| `RADAR_CLOUD_FUNNEL=off` | Removes the Cloud button and every in-app Radar Cloud hint. `on` forces them on. |
| `RADAR_CLOUD_HINTS=off` | Removes the in-app Radar Cloud hints and keeps the Cloud button (Helm: `hideCloudHints: true`). |
| `RADAR_HUB_URL` | Connect to your own Radar Cloud Self-Managed control plane instead of the hosted service. |
| `RADAR_HUB_APP_URL` | That control plane's web origin, when it differs from `RADAR_HUB_URL`. |

To connect a cluster from the command line, use `radar cloud install`
(`--hub-url` for a Self-Managed control plane).
`radar cloud install` and `radar cloud status` target one cluster, so they use
the configured primary kubeconfig and report configured directories they
ignore. With no configured source, they use the normal `KUBECONFIG` / default
kubeconfig loading rules. Directory-only configuration must add a primary
kubeconfig before these commands can run.

To inspect an in-cluster Radar Cloud installation without changing it:

```bash
radar cloud status
radar cloud status --context my-cluster
radar cloud status --context my-cluster --namespace radar --release radar
```

The command reports installation ownership, chart and image, Radar readiness,
and Cloud configuration without printing the connection token. Passing both
`--namespace` and `--release` selects an exact installation. Live tunnel status
is reported by Radar Cloud using the token in the referenced Kubernetes Secret.
If the Secret or Hub is unavailable, local installation diagnostics still run.
Interactive terminals use restrained status colors; set `NO_COLOR` (or pipe the
output) for plain text. URLs, tokens, and suggested commands remain unstyled.

### What Radar sends

Until you connect a cluster to Cloud, Radar makes these outbound requests,
none containing your resources, logs or events. They go to Skyhook unless noted:

- **Update check** — to `releases.skyhook.io`, with the Radar version, OS/arch,
  install method, whether it is running locally or in-cluster, and the
  installation timestamp when Radar can determine it. Radar caches the release
  result for one hour. Development builds skip the browser relay and use
  release-only lookups when fetching release metadata.
  When that host can't be reached, or the newest release has no file for your
  Radar Desktop install, Radar reads the releases from `api.github.com`.
  In Radar Desktop, **Download update** downloads from GitHub. Choose
  **Install and restart** when you're ready to restart Radar.
- **[Anonymous usage stats](usage-stats.md)**: once a day, strictly opt-in.
- **Cloud dialog copy** — only when you *open* the Cloud dialog, to fetch the
  current terms shown in it. It names which kind of setup footer the dialog
  shows, whether Radar runs locally or in-cluster, and, when an in-app hint
  opened the dialog, which one (a fixed name such as `ai-setup`). No
  identifiers are sent. `RADAR_CLOUD_FUNNEL=off` stops this request from ever
  happening.
- **Poll answers**: only while you answer the in-app "help us improve Radar
  OSS" poll, to `usage.radarhq.io/poll`. Answers are sent each time you move
  to the next screen, so they count even if you stop partway; closing the
  poll sends nothing more. Every send
  carries all your answers so far, the furthest screen you got to, a random ID
  made for that one response, and
  coarse facts about the install: Radar version, OS, install method, local or
  in-cluster, and install age in three buckets. A changed or skipped answer
  replaces the earlier one. It carries no install or browser identifier. Your
  IP is not stored with the answers, though the server sees it in transit.
  Free-text answers are sent exactly as written, so leave out anything you
  wouldn't want to share. An email is sent only if you add it on the last
  screen and ask for a call. The email is linked to
  that response so we can reply, and stored in our CRM marked as coming from
  the poll. It does not sign you up for marketing email. The poll is offered
  at most once every 90 days, and not before two weeks and five separate days
  of use, and only until the round's end date, which is built into Radar. A
  shared Radar (in a cluster, behind sign-in, or on an address others can
  reach) offers it to each viewer separately, whatever its usage-stats
  setting, and offers the call only behind sign-in. It is never offered on
  development builds, in Radar Cloud or with `--cloud-url`. `RADAR_POLL=off`
  turns it off (in-cluster, set it through the chart's `env` value).

Disable automatic version checks with `--no-version-check`,
`RADAR_DISABLE_VERSION_CHECK=1` (or `true`), or `"noVersionCheck": true` in
`~/.radar/config.json`. The config setting works for both CLI and Desktop,
including Desktop launched from Finder or the Dock. These controls stop both
automatic release lookups and the in-cluster browser relay. Desktop's Help >
Check for Updates remains available and makes one fresh lookup when clicked,
including when automatic checks are disabled. It reports what it found and
leaves the automatic-check setting unchanged. `DO_NOT_TRACK` does not
change version checks; [usage stats](usage-stats.md) are controlled separately.

For Helm deployments, use the chart's existing environment-variable support:

```yaml
env:
  - name: RADAR_DISABLE_VERSION_CHECK
    value: "1"
```

A standalone Radar sends your cluster's data nowhere: it talks to your
Kubernetes API directly and keeps everything it reads on your machine. To show
which commit a workload is running, it also reads image metadata, such as the
OCI `org.opencontainers.image.revision` label, from the registries the
workload's images come from. These lookups go straight to those registries,
never to Skyhook.

Connecting a cluster to Cloud is what changes that, and it is the point of
connecting — Radar opens an outbound tunnel to the Hub so the
team can reach the same views without each person holding kubeconfig access.
Deciding whether to connect is a separate question from the requests above.

## Related Documentation

- [CLI reference](https://radarhq.io/docs/configuration/cli) — Commands and operator-facing flags
- [In-Cluster Deployment](in-cluster.md) — Deploy Radar inside your cluster with Helm
- [Authentication & Authorization](authentication.md) — Proxy and OIDC auth for shared deployments
