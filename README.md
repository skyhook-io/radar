# Radar

**The missing Kubernetes interface for humans and agents.**
<br>Open source. Single binary. No account required. Free forever.

**[Quick start](#quick-start)** · [radarhq.io](https://radarhq.io) · [Docs](https://radarhq.io/docs) · [Benchmarks](https://radarhq.io/benchmark) · [Releases](https://github.com/skyhook-io/radar/releases) · [Slack](https://radarhq.io/slack)

Radar's **dashboard** and built-in **MCP server** share one live graph of your cluster. When a rollout stalls, [follow the failing Pod](#topology) back to its Deployment, [inspect the diff](#timeline), or [ask your agent](#ai-agents-mcp-server-and-ai-investigations) what changed.

Run Radar locally as a `kubectl` plugin or desktop app, or [in-cluster with Helm](#in-cluster-deployment).

[![CI](https://github.com/skyhook-io/radar/actions/workflows/ci.yml/badge.svg)](https://github.com/skyhook-io/radar/actions/workflows/ci.yml)
[![CodeQL](https://github.com/skyhook-io/radar/actions/workflows/codeql.yml/badge.svg)](https://github.com/skyhook-io/radar/actions/workflows/codeql.yml)
[![Release](https://img.shields.io/github/v/release/skyhook-io/radar?logo=github)](https://github.com/skyhook-io/radar/releases/latest)
[![Downloads](https://img.shields.io/github/downloads/skyhook-io/radar/total?logo=github)](https://github.com/skyhook-io/radar/releases)
[![Helm repo downloads](https://img.shields.io/github/downloads/skyhook-io/helm-charts/total?logo=helm&label=Helm%20repo%20downloads)](https://artifacthub.io/packages/helm/skyhook/radar)
[![Slack](https://img.shields.io/badge/Slack-Join%20the%20community-4A154B?logo=slack&logoColor=white)](https://radarhq.io/slack)
[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)

<details>
<summary><b>Table of contents</b></summary>

- [Quick start](#quick-start) · [Why Radar?](#why-radar) · [Debugging in the UI](#debugging-in-the-ui)
- [AI agents](#ai-agents-mcp-server-and-ai-investigations) · [Connect your agent](#connect-your-agent) · [AI investigations](#ai-investigations) · [Benchmarks](#benchmarks)
- [Installation](#installation) · [Usage and flags](#usage) · [Keyboard shortcuts](#keyboard-shortcuts)
- [Views](#views)
  - **Debugging** · [Issues](#issues) · [Topology](#topology) · [Resources](#resources) · [Image filesystem](#image-filesystem-viewer) · [Timeline](#timeline)
  - **Delivery** · [Applications](#applications) · [Helm](#helm) · [Compare resources](#compare-resources) · [GitOps](#gitops)
  - **Networking** · [Traffic](#traffic) · [Network path](#network-path-diagnose) · [TLS](#tls-certificate-management)
  - **Operations** · [Metrics](#workload-metrics) · [Capacity](#capacity-karpenter--kueue) · [GPUs](#gpus) · [Cost](#cost-insights) · [Audit](#cluster-audit) · [Upgrade impact](#kubernetes-upgrade-impact)
  - **Security** · [Image vulnerabilities](#vulnerabilities-in-deployed-images) · [RBAC](#access-control-rbac-visibility) · [Authentication](#authentication)
- [Supported resources and integrations](#supported-resources--integrations) · [Security](#security)
- [Community and support](#community-and-support) · [Development](#development) · [Contributing](#contributing)

</details>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/home-dark.webp">
    <img src="docs/screenshots/home-light.webp" alt="Radar dashboard showing node capacity, unhealthy workloads, active issues and recent rollouts" width="800">
  </picture>
</p>

## Quick start

```bash
curl -fsSL https://get.radarhq.io | sh && kubectl radar
```

Radar opens the dashboard in your browser using your current `kubectl` context. Nothing is installed in your cluster.

**Homebrew** · `brew install kubectl-radar && kubectl radar` · [Windows, Krew, desktop app and Helm](#installation)

**Connect Claude Code (optional)**

Leave Radar running and use its read-only endpoint from a second terminal.

```bash
claude mcp add --transport http radar http://localhost:9280/mcp-readonly
```

[Connect Codex, Cursor, GitHub Copilot or another client](#connect-your-agent)

## Why Radar?

- **Nothing to install in your cluster.** Run a single binary on your laptop. Radar uses your kubeconfig to talk directly to the Kubernetes API.
- **One live graph for you and your agent.** The dashboard, [MCP server](#connect-your-agent) and [AI investigations](#ai-investigations) share the same resource relationships, health checks, events and change history.
- **Fast on large clusters.** We've tested Radar on clusters with tens of thousands of Pods. Kubernetes informers watch for changes, and Radar streams updates to your browser over server-sent events (SSE).
- **Private by default.** Run locally without an account or cloud sync. Your cluster data stays on your machine. If you connect an AI agent, it sends what it reads to its model provider.
- **Works in air-gapped environments.** You can inspect and debug your cluster even when outbound internet access is blocked.
- **Works with any conformant Kubernetes cluster.** Use the same dashboard on GKE, EKS, AKS, minikube, kind and k3s.
- **Team access is open source.** [Deploy with Helm](#in-cluster-deployment) for a shared dashboard with SSO through OIDC or an auth proxy and per-user Kubernetes RBAC.

**Usage reporting is opt-in.** Under **Settings → Privacy**, you can preview the anonymous report, including feature usage counts, Kubernetes version, platform, node count range and detected integrations. [See what Radar sends](docs/configuration.md#what-radar-sends).

> "Have Radar deployed at work. As far as Kubernetes dashboards go, this is one of the best." — u/TheRealNetroxen

---

## Debugging in the UI

**Why is checkout still serving traffic if the rollout is stuck?** In the `shop` namespace, [Issues](#issues) shows a crash loop on `checkout` and a Service with no endpoints.

<p align="center">
  <img src="docs/screenshots/issues-view.png" alt="Radar's Issues queue in the shop namespace with two warnings: a crash loop on the checkout Deployment, and the orders-db-legacy Service, whose selector matches no pods. Each row has an Investigate button." width="800">
</p>

1. Open `checkout` in [Topology](#topology). The two old Pods are ready, but the new one keeps restarting. Its logs show a refused database connection.
2. Open the Deployment diff in [Timeline](#timeline). The rollout changed `DB_HOST` from `orders-db` to `orders-db-legacy`.
3. Inspect the `orders-db-legacy` Service. Its selector matches no Pods. Only the old Pods can reach the database because they still use `orders-db`.

Click **Investigate** on either issue to [ask your agent to investigate](#ai-investigations).

Radar keeps [Timeline history](#timeline) in memory by default. Set `--timeline-storage` to `sqlite` or `postgres` to keep it across restarts.

---

## AI agents: MCP server and AI investigations

> Why did the last checkout rollout fail? It's in the shop namespace.

Radar's built-in [Model Context Protocol](https://modelcontextprotocol.io) (MCP) server gives your agent the same evidence you just saw in the dashboard. In this read-only session, Claude Code used four tool calls to connect the `DB_HOST` change to the Service with no endpoints.

<p align="center">
  <img src="docs/screenshots/mcp-claude-code.png" alt="Claude Code connected to Radar's read-only MCP endpoint, asked why the last checkout rollout failed. It calls diagnose, get_changes, list_resources and get_resource, then answers: the rollout changed DB_HOST to orders-db-legacy, a Service with no pods behind it, so the new pod crash-loops while the two old pods keep serving." width="800">
  <br><em>Replay of a real Claude Code session using Radar's read-only MCP endpoint</em>
</p>

In our [50-fault benchmark](#benchmarks), the same agent and model took **64 seconds on average** to submit a diagnosis with Radar MCP, compared with **191 seconds** using raw `kubectl`.

<a id="ai-integration-mcp"></a>

### Connect your agent

Start with Radar's read-only endpoint. MCP is on by default and uses the dashboard port (`9280` unless you set `--port`).

**Claude Code**

```bash
claude mcp add --transport http radar http://localhost:9280/mcp-readonly
```

**Codex**

```bash
codex mcp add radar --url http://localhost:9280/mcp-readonly
```

**Using the desktop app?** Radar picks its own port. Copy the URL from Radar's MCP dialog and replace the final `/mcp` with `/mcp-readonly`.

For [Cursor](docs/mcp.md#cursor), [VS Code with GitHub Copilot](docs/mcp.md#vs-code-github-copilot) and [other clients](docs/mcp.md#setup-instructions), use `/mcp-readonly` in place of `/mcp` in the examples. This limits Radar's tools only. Your agent's other tools follow its own configuration.

- **Context, not raw YAML** — topology, health assessments, events, changes, and logs, minified so they don't burn the context window. The [tools](docs/mcp.md#available-tools) cover resources and topology, issues, events and changes, logs, Helm, audit, upgrade readiness, RBAC, cost, and Prometheus
- **You pick the endpoint** — `/mcp-readonly` has no write tools. The full `/mcp` endpoint, also on by default, adds write tools (restart, scale, apply, rollback, GitOps sync, node drain) marked destructive so clients can ask before running them. On `/mcp`, `diagnose` can also run an in-cluster reachability probe that creates short-lived pods. Calls use Radar's Kubernetes access: your kubeconfig locally, or each user's own RBAC when authentication is on. `--mcp-read-only` turns `/mcp` off (and with it, applying a fix from an AI investigation); `--no-mcp` turns MCP and AI investigations off. Neither blocks ordinary UI writes
- **Secret values are withheld** — Secret reads never include `.data` or `.stringData`. Environment variables, Helm values, and logs are scrubbed for known secret patterns, which can't catch everything, and so is the output of the opt-in `exec_pod` tool. See [MCP security](docs/mcp.md#security)

### AI investigations

Radar runs [your local agent CLI](docs/configuration.md#ai-investigations-agent-cli) with your existing sign-in. Radar needs no separate API key. Investigations require MCP enabled and Radar authentication off. They aren't available in-cluster.

With Radar running, choose **Investigate** on a resource or issue, describe the problem on the **AI investigations** page, or use the terminal.

```bash
radar diagnose deploy/checkout -n shop
```

Append `--json > conclusion.json` to save the result. The **Findings** page shows the evidence behind each conclusion.

Radar's investigation tools only read the cluster. Radar applies a fix only with your approval, from an investigation of the affected resource. **The agent's other tools depend on the mode you choose.**

- **Radar safeguards** (Claude Code, Codex, and Cursor CLIs that have permission rules) — Radar limits the agent to Radar's own tools and blocks writes.
- **Your agent setup** — The agent keeps its normal tools and permissions, which may allow cluster changes outside Radar's control. **Cursor and OpenCode automatically approve tool requests** in this mode. OpenCode and older Cursor CLIs only support this mode.

[AI investigations guide](https://radarhq.io/docs/features/diagnose) · [Agents and isolation](https://radarhq.io/docs/features/diagnose#agents-and-isolation)

### Benchmarks

Three studies of an AI agent diagnosing live faults from [SREGym](https://github.com/SREGym/SREGym) (Microsoft and UIUC) on a 3-node EKS cluster, with the same judge scoring every tool. Times are averages to a submitted answer, right or wrong. These are our own benchmarks; compare numbers within a study, not across studies.

| Study | Faults | Result |
|-------|--------|--------|
| [Radar MCP vs raw kubectl](https://radarhq.io/benchmark/mcp-vs-kubectl) — same agent and model | 50 | 64s vs 191s to a diagnosis (about 3× faster); 86% vs 60% diagnosed correctly within two minutes |
| [Kubernetes MCP servers](https://radarhq.io/benchmark/kubernetes-mcp-servers) — Radar, containers/kubernetes-mcp-server, Flux159/mcp-server-kubernetes, Amazon EKS MCP Server, k8sgpt, raw kubectl | 25 | Radar took 57s, 2.3× faster than the next-fastest MCP server; on the 14 faults every tool got right, 33s vs 58s for the next-fastest |
| [AI SRE tools](https://radarhq.io/benchmark/ai-sre-tools) — Claude Code + Radar MCP vs kubectl-ai, HolmesGPT, OpenSRE, kagent, AWS DevOps Agent | 50 | Claude Code + Radar MCP was the most accurate (44/50 correct), fastest (79s), and cheapest ($0.27 a fault) |

Per-scenario scores and timings are downloadable from the [benchmark pages](https://radarhq.io/benchmark); the AI SRE study also includes costs.

---

## Installation

**Quick Install:**
```bash
curl -fsSL https://get.radarhq.io | sh
```

**Homebrew:**
```bash
brew install kubectl-radar
```

Also available from our tap: `brew install skyhook-io/tap/radar`.

Then run: `kubectl radar`. Quick install, PowerShell, Homebrew, and Scoop also set up the `radar` shorthand. Krew and direct downloads use `kubectl radar` unless you add your own `radar` symlink.

<details>
<summary><b>More install options</b> — Desktop App (macOS/Linux/Windows), Krew, Scoop, In-Cluster Helm</summary>

#### CLI

**Krew (kubectl plugin manager):**
```bash
kubectl krew install radar
```

**Scoop (Windows):**
```powershell
scoop bucket add skyhook https://github.com/skyhook-io/scoop-bucket
scoop install radar
```

**PowerShell (Windows):**
```powershell
irm https://get.radarhq.io/install.ps1 | iex
```

**Custom install location (macOS/Linux):**
```bash
curl -fsSL https://get.radarhq.io | INSTALL_DIR="$HOME/.local/bin" sh
```
Quick install writes to `/usr/local/bin` unless `INSTALL_DIR` says otherwise. The directory is created if missing, and needs to be on your `PATH` for `radar` and `kubectl radar` to resolve.

**Direct download** — [GitHub Releases](https://github.com/skyhook-io/radar/releases) for macOS, Linux, or Windows.

#### Desktop App

Native desktop app — no terminal needed. On macOS, Radar (desktop and CLI) needs macOS 13 Ventura or later.

**Homebrew (macOS):**
```bash
brew install --cask skyhook-io/tap/radar-desktop
```

**Debian/Ubuntu** — download the `.deb` from [GitHub Releases](https://github.com/skyhook-io/radar/releases), then:
```bash
sudo apt install ./radar-desktop_*.deb
```

**Fedora/RHEL** — download the `.rpm` from [GitHub Releases](https://github.com/skyhook-io/radar/releases), then:
```bash
sudo dnf install ./radar-desktop_*.rpm
```

**Linux (AppImage, any distro)** — download the `.AppImage` from [GitHub Releases](https://github.com/skyhook-io/radar/releases), then:
```bash
chmod +x radar-desktop_*_linux_amd64.AppImage
./radar-desktop_*_linux_amd64.AppImage
```
The AppImage doesn't update itself. When a new version is out, Radar links to the download.

If the Linux desktop app flashes black, shows black icons or crashes on NVIDIA, see [Linux desktop rendering](docs/configuration.md#linux-desktop-rendering).

Kubeconfig login plugins (`exec`) run from inside the AppImage, not from the folder you started it in. If a plugin's `args` name a file by a relative path, such as `--token-file token.json`, the plugin can't find it and Radar shows "Authentication Failed". Give the full path instead, such as `--token-file /home/you/.kube/token.json`. A relative `command`, such as `./token.sh`, works: it's looked up next to the kubeconfig file.

**Scoop (Windows):**
```powershell
scoop bucket add skyhook https://github.com/skyhook-io/scoop-bucket
scoop install radar-desktop
```

**Windows (direct download)** — [GitHub Releases](https://github.com/skyhook-io/radar/releases).

#### In-Cluster Deployment

Deploy to your cluster for shared team access:

```bash
helm repo add skyhook https://skyhook-io.github.io/helm-charts
helm install radar skyhook/radar -n radar --create-namespace
```

See the [In-Cluster Deployment Guide](docs/in-cluster.md) for Gateway API and ingress exposure, authentication, and RBAC configuration.

</details>

---

## Usage

```bash
# Opens browser automatically
kubectl radar

# Quick install, PowerShell, Homebrew, and Scoop also set up the bare command
radar
```

**Common flags**

| Flag | Default | Description |
|------|---------|-------------|
| `--kubeconfig` | `~/.kube/config` | Path to primary kubeconfig file |
| `--namespace` | (context namespace) | Initial namespace filter (supports multi-select in the UI; also used as RBAC fallback for namespace-scoped users). Unset, Radar uses your saved pick, then the kubeconfig context's namespace, then all namespaces |
| `--port` | `9280` | Server port |
| `--listen-address` | `127.0.0.1` | HTTP listen IP address (IPv4 or IPv6), or `localhost`. Bind a specific local IP or use `0.0.0.0` for all interfaces. Non-loopback access needs authentication and network controls. |
| `--no-browser` | `false` | Don't auto-open browser |
| `--timeline-storage` | `memory` | Timeline storage backend: `memory`, `sqlite`, or `postgres` |
| `--disable-exec` | `false` | Disable pod terminal, debug shells, pod file browsing, CloudNativePG sessions and MCP `exec_pod` |
| `--auth-mode` | `none` | Authentication mode: `none`, `proxy`, or `oidc` ([details](docs/authentication.md)) |
| `--no-mcp` | `false` | Disable all MCP endpoints |
| `--mcp-read-only` | `false` | Expose only read-only MCP tools; disable `/mcp` (env: `RADAR_MCP_READ_ONLY`) |

<a id="tuning-for-slow-or-high-latency-clusters"></a>The [Configuration Guide](docs/configuration.md#cli-flags) describes every startup flag in the table above and 29 more, plus tuning for slow or high-latency clusters, kubeconfig precedence, context switching, and a per-context HTTP or SOCKS5 proxy saved in Radar instead of the kubeconfig.

<details>
<summary>The other 29 flags</summary>

`--kubeconfig-dir`, `--namespaces`, `--namespace-scope`, `--base-path`, `--allowed-hosts`, `--trusted-origins`, `--browser`, `--timeline-db`, `--timeline-max-size`, `--history-limit`, `--disable-helm-write`, `--disable-self-upgrade`, `--secret-access`, `--disable-local-terminal`, `--disable-auto-port-forward`, `--debug-image`, `--list-page-size`, `--context-switch-timeout`, `--first-paint-backstop`, `--namespace-list-timeout`, `--max-scope-candidates`, `--prometheus-url`, `--prometheus-single-cluster`, `--prometheus-cluster-label`, `--prometheus-header`, `--prometheus-header-from-env`, `--beyla-job-selector`, `--opencost-currency`, `--mcp-oauth`, `--mcp-catalog-stdio`, `--version`

</details>

`radar --help` is authoritative for the installed version. `radar cloud status` inspects an in-cluster Radar Cloud installation without changing it ([details](docs/configuration.md#radar-cloud)). `radar check java4shell` runs the Java4Shell check from the terminal ([CLI flags and exit codes](docs/configuration.md#java4shell-cli)).

---

## Views

### Issues

One ranked queue of what's broken right now — crash loops, image pull failures, stuck rollouts, pods that can't be scheduled, dangling references, and failing Argo CD / Flux conditions — each with an **Investigate** action. See [Issues](https://radarhq.io/docs/features/issues).

### Topology

In v1.25, **Architecture** (beta) replaces Network Flow in Topology. Start with a service map, then inspect the Kubernetes objects behind one service. Switch to **Resources** to follow a Deployment down to its ReplicaSets and Pods.

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/architecture-dark.webp">
    <img src="docs/screenshots/architecture-light.webp" alt="Live traffic from the storefront through checkout to payment, shipping and other services" width="800">
  </picture>
  <br><em>Traffic observed by Hubble in the boutique namespace</em>
</p>

- Architecture groups related workloads. Routes show where requests can go, and links inferred from configuration suggest dependencies. Only observed traffic confirms a connection during the observation window.
- Select a component and choose **Inspect K8s Graph** to see its workloads, Services, Pods, routes and configuration. Use **← Architecture** to return to the map. Old `?mode=traffic` links open Resources.
- Group by namespace, app label, or view ungrouped
- Filter by resource kind — click any node for full details
- See what is changing now: a rollout moving or a GitOps sync running spins and its ownership edges march; a rollout waiting for approval (an Argo Rollout to promote, a Flagger gate) is marked amber, and one whose new revision cannot start is marked red; a collapsed namespace counts what moves and what waits
- Auto-layout powered by ELK.js, live updates via SSE

### Applications

Compare the commits running in each environment, workload by workload. Here, staging and production are both healthy. The worker runs the same commit in both, but the API differs.

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/applications-dark.webp">
    <img src="docs/screenshots/applications-light.webp" alt="The shop application with staging and production side by side, highlighting the API commit mismatch" width="800">
  </picture>
</p>

### Resources

Table-based resource browser with smart columns per resource kind.

<p align="center">
  <img src="docs/screenshots/resources-view.png" alt="Resources View" width="800">
  <br><em>Resources View — Browse and filter all cluster resources</em>
</p>

- Browse all resource types including CRDs
- Inspect CRD definitions, versions, instances, and searchable schemas
- Search by name, filter by status or problems (CrashLoopBackOff, ImagePullBackOff, etc.)
- Add custom columns from any label or annotation — sortable, filterable, and resizable
- Click any resource for YAML manifest, related resources, logs, and events
- Open **Logs** on a ReplicaSet, or press **L** on its resource row, to follow the Pods controlled by that revision during a rollout.
- Pod logs list init containers, marked `(init)`, and open on the init container a Pod is stuck on, so a Pod that never starts still shows why
- [Pod logs](docs/configuration.md#pod-logs) respect the selected time range. With a line count selected, an empty container after a restart can show its previous run.
- Set regular or init-container images on Deployments, StatefulSets, DaemonSets, and Argo Rollouts, with live rollout progress in tables, drawers, workload views, and Applications
- Investigate app changes in Timeline and compare a workload’s retained revisions from Overview. Apps with identified Helm or GitOps delivery records also offer Deploys, with each recorded revision, outcome, and source.

### Image Filesystem Viewer

Inspect container image filesystems directly from the Pod view — no need to pull images locally or exec into containers.

<p align="center">
  <img src="docs/screenshots/image-filesystem-viewer.png" alt="Image Filesystem Viewer" width="800">
  <br><em>Image Filesystem Viewer — Browse container image contents</em>
</p>

- Browse, search, and download files from any container image in a Pod
- Works with public images (Docker Hub, Quay, GHCR) and private registries (GCR, ECR, ACR) using your cluster's ImagePullSecrets

See [Image filesystem](https://radarhq.io/docs/features/image-filesystem).

### Timeline

See which resource changes happened just before a warning or failure. Open any change to inspect the diff.

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/timeline-dark.webp">
    <img src="docs/screenshots/timeline-light.webp" alt="Kubernetes events and resource changes grouped by workload over the last hour, with warning counts for each row" width="800">
  </picture>
</p>

- Filter by event type (all or warnings only)
- Resource change diffs showing what changed (replicas, images, ConfigMap keys, etc.)
- Real-time updates as new events occur

Radar skips routine leader renewals but keeps configuration edits even when a ConfigMap is named `distributed-lock` or `session-lease`. The default timeline also shows previously recorded events for resources with these suffixes. Radar still filters updates from frequent status publishers, including `cluster-autoscaler-status` and GKE’s `kube-system/gke-common-webhook-heartbeat` ConfigMap.

### Helm

Manage Helm releases deployed in your cluster — inspect values and rendered manifests, diff revisions, see why an upgrade or hook failed, then upgrade, roll back, or uninstall. Radar tracks available chart upgrades from your configured repos or your own OCI registries. See [Helm Support](docs/helm.md) for the detailed behavior and limits.

<p align="center">
  <img src="docs/screenshots/helm-view.png" alt="Helm View" width="800">
  <br><em>Helm View — Manage your Helm deployments</em>
</p>

### Compare Resources

Diff any two Kubernetes resources of the same kind side-by-side — like comparing a staging Deployment to its production sibling, or two pods that should be identical but aren't. Server-assigned noise (`managedFields`, `resourceVersion`, last-applied) is stripped, and diff-only and spec-only modes cut the rest. See [Compare](https://radarhq.io/docs/features/compare).

<p align="center">
  <img src="docs/screenshots/compare-view.png" alt="Compare View" width="800">
  <br><em>Compare View — Side-by-side YAML diff with field-level highlighting</em>
</p>

### TLS Certificate Management

View TLS certificate details and expiry dates across all namespaces — catch expiring certificates before they cause outages.

- Open a Secret to inspect the PEM certificates in each data key, including CA bundles in Opaque Secrets
- Dashboard-level certificate expiry overview

### GitOps

Monitor, diagnose, and manage FluxCD, ArgoCD and Sveltos resources in one place.

<p align="center">
  <img src="docs/screenshots/gitops-view.png" alt="GitOps fleet view" width="800">
  <br><em>GitOps fleet view — Argo + Flux applications side-by-side with sync, health, source, destination, and lifecycle state</em>
</p>

- Fleet view + per-app detail page for **ArgoCD** (`Application`, `ApplicationSet`, `AppProject`) and **FluxCD** (`GitRepository`, `OCIRepository`, `HelmRepository`, `Bucket`, `ExternalArtifact`, `ArtifactGenerator`, `Kustomization`, `HelmRelease`, `Alert`)
- **Flux Operator** — a Flux card on the GitOps page (version, controllers, reconciler counts from `FluxReport`) and views for `FluxInstance`, `FluxReport`, `ResourceSet`, `ResourceSetInputProvider`
- **[Sveltos](docs/integrations.md#sveltos)** — open a `ClusterProfile` or `Profile` to see the delivery result on each target cluster and why one failed or is held up. Preview dry runs, and pause or resume a profile. A **Clusters** list shows the clusters Sveltos manages and which ones have problems
- **Diagnosis** — field-level drift, recent events per resource, stuck-drift-loop detection, parsed operation failures, one-click remediation
- Sync, suspend, resume, reconcile, and rollback from the UI or through MCP

See the [GitOps guide](docs/gitops.md) for the full feature matrix, RBAC requirements, demo cluster, and single-cluster scope notes.

### Traffic

Visualize live network traffic between services using Hubble, Calico, Caretta, Istio, or Beyla.

<p align="center">
  <img src="docs/screenshots/traffic-view.png" alt="Traffic View" width="800">
  <br><em>Traffic View — See how services communicate in real-time</em>
</p>

- Auto-detects Hubble (Cilium), Istio, Calico (Goldmane, Calico 3.30+), Caretta, or Grafana Beyla as traffic data sources. If none is found, the setup screen suggests Grafana Beyla, which works beside any network plugin. See [Live Traffic sources](docs/traffic-sources.md) for what each one shows. On GKE's built-in Calico, one manifest adds the missing piece: see [Live Traffic from Calico](docs/traffic-calico.md)
- Beyla needs its `network` feature enabled, and per-port edges additionally need `dst.port` and `transport` named in `attributes.select` — both are off by default, and Radar says so in the Traffic view rather than showing partial edges silently
- Animated flow graph showing requests per second between services, filterable by namespace, protocol, or status code
- Focus on a workload to see only it and what it talks to; the focus is in the URL, so it can be shared

See [Traffic](https://radarhq.io/docs/features/traffic) for source-specific requirements and large-cluster behavior.

### Workload Metrics

Open a Deployment, StatefulSet or DaemonSet's **Metrics** tab to investigate
request rate, HTTP errors, latency, CPU, memory and throttling. Radar reads an
existing Prometheus-compatible backend; resource charts do not require HTTP
instrumentation, and request charts use supported Beyla or Istio observations.
For LLM inference workloads exposing **vLLM** (`vllm:*`, `kserve_vllm:*`) or
**SGLang** (`sglang:*`) Prometheus metrics, the same tab automatically adds
curated serving charts for KV/token cache occupancy (max and average), waiting
request queue depth, and time-to-first-token (TTFT) p50/p95 — hidden on
non-LLM workloads.

See [Workload metrics](docs/workload-metrics.md) for screenshots, prerequisites,
supported configurations and local multi-cluster setup limitations.

### Capacity (Karpenter & Kueue)

Read-only diagnosis for Karpenter-managed fleets and Kueue clusters — why is my pod pending, which NodePool could take it, why aren't my nodes joining, what is disruption doing to my fleet, which Kueue Workloads are awaiting admission, and how does each Kueue `ResourceFlavor`'s nominal quota compare to observed node capacity? Appears automatically when cluster node visibility is available (Karpenter screens appear when NodePools are detected and listable). Overview, NodePool detail, Demand, and Activity screens; every quantity carries its certainty (`= ≥ ≤ ?`), so unavailable is never shown as zero. See [docs/capacity.md](docs/capacity.md).

### GPUs

Standalone **`/gpus`** workspace (Overview, Devices, Workloads) that appears automatically whenever Radar observes GPU Nodes, GPU Pods, Kueue GPU Workloads, or GPU DRA slices/claims — with unit-honest accounting across exclusive GPUs, MIG slices, time-slicing, MPS, HAMi, DRA, and non-GPU accelerators (AWS Neuron, Google TPU, Intel Gaudi).

- **Live DCGM telemetry & efficiency advisories:** reads NVIDIA DCGM Exporter metrics from your existing Prometheus-compatible store (supporting both OpenMetrics and legacy DCGM schemas) to show live **Compute** and **GPU memory (VRAM)** on `/gpus/devices`, `/gpus/workloads`, Node/Workload views, and MCP (`include=gpu`). Built-in **24h compute-quiet efficiency advisories** (enabled by default; MCP `include=gpu-advisory`) flag idle exclusive GPUs per workload and class with reviewed Scale pointers — no prices or guesswork.
- **GPU operations & fault diagnosis:** reviewed **Cordon**, **Uncordon**, and **Drain** on GPU nodes (enforcing node-removal and NVSentinel active-quarantine guards), reviewed **Stop / Resume** on Kueue Workloads, GPU health-monitor fault Issues (NVSentinel, EKS, AKS, kubelet `ResourceHealthStatus`), blocking GPU taint diagnosis on unscheduled Pods, copyable GPU debug shell commands (`nvidia-smi`, `pmon`, `dmesg`) in the Node terminal, and unit-honest GPU requests on **Applications** Overview.

See [GPUs & AI Infrastructure](docs/gpus.md), [GPU telemetry (DCGM)](docs/gpu-telemetry.md), and [LLM serving metrics](docs/workload-metrics.md#llm-serving-metrics-vllm--sglang).

### Cost Insights

Track Kubernetes spending from OpenCost metrics in a PromQL-compatible backend or a Kubecost 3 Aggregator: allocated workload cost, namespace and workload breakdowns with efficiency scoring, node costs, and trends when Prometheus history is available. Appears automatically when compatible data is detected. See [Cost](https://radarhq.io/docs/features/cost).

### Cluster Audit

Proactive best-practices scanner with 48 checks across security, reliability, and efficiency — inspired by Polaris, Kubescape, Trivy, and NSA/CISA guidelines. Runs instantly against cached data with zero cluster-side installation.

- Security: privileged containers, privilege escalation, host namespaces, runtime socket mounts, secrets in ConfigMaps, and more
- Reliability: missing probes, image tag `latest`, single-replica deployments, missing PDB/topology spread, deprecated API versions, CloudNativePG clusters with no backup destination, no WAL archiving, a single instance or the deprecated in-tree Barman backup
- Efficiency: missing requests and limits, orphan ConfigMaps/Secrets, PVCs with no consumer observed, long-Pending PVCs, and Released or Failed PVs
- Remediation guidance per finding, NSA/CISA and CIS framework labels, and per-resource or per-namespace opt-out via the `radarhq.io/ignore-checks` annotation

See [Cluster audit](https://radarhq.io/docs/features/cluster-audit) and [audit configuration](docs/configuration.md#per-resource-check-suppression).

### Network Path Diagnose

Hop-ordered diagnosis for Service, Ingress, HTTPRoute, GRPCRoute, and Gateway — answering "if traffic is sent toward this resource, does it reach a healthy process, and if not which hop breaks first?" It names the first broken hop with a kubectl reproducer, predicts NetworkPolicy blocks, and can run an optional DNS / TCP / TLS / HTTP probe from your laptop or in-cluster. Open the **Reachability** tab on the resource; see [docs/reachability.md](docs/reachability.md).

### Kubernetes Upgrade Impact

Open **Checks → Upgrade impact** before upgrading the control plane. Radar compares the current cluster with a target Kubernetes minor and orders evidenced compatibility, health, admission, drain, runtime, and configuration checks by required action — APIs removed in the target release, kubelet and kube-proxy skew, overlapping PodDisruptionBudgets, removed feature gates — using live resources, Helm release manifests, last-applied configuration, and API server metrics. On k3s and RKE2 it also lists the system-upgrade-controller Plans that upgrade the distribution, with their version and state.

See the [Kubernetes upgrade impact guide](https://radarhq.io/docs/features/upgrade-impact) for the check catalog, coverage semantics, and RBAC notes.

### Vulnerabilities in Deployed Images

With [Trivy Operator](https://aquasecurity.github.io/trivy-operator/) installed, **Checks → Vulnerabilities** rolls its VulnerabilityReports up to the images that run now: which images carry Critical and High CVEs, which have a fix, and which workloads and namespaces run them, by image, by CVE or by workload. **By fix** turns the fixable findings into a list of package upgrades: each row says what to upgrade to and every CVE that clears. Reports about older revisions are left out, an image used by many workloads is one row, and running images without a report are listed as not scanned rather than clean. The tab appears only when the cluster serves Trivy's VulnerabilityReport kind. See [Trivy Operator](docs/integrations.md#trivy-operator).

<p align="center">
  <img src="docs/screenshots/vulnerabilities-view.png" alt="Checks → Vulnerabilities by image: 62 images with Critical CVEs of 99 scanned and 16 not scanned yet, a severity bar, and one row per running image with its findings, how many have a fix, and the workloads that run it" width="800">
  <br><em>Vulnerabilities — Critical and High CVEs in the images that run now</em>
</p>

### Access Control (RBAC visibility)

Inspect what any ServiceAccount can actually do — without three `kubectl describe` calls.

- **ServiceAccount, Role, and binding details**: direct and inherited bindings, effective permissions, and the Pods that use a ServiceAccount
- **Pod and workload Permissions**: the most-permissive rules the Pod's ServiceAccount grants, with a blast-radius alert for wildcards, cluster-admin, escalation verbs, or cluster-wide `create pods`
- **"My Permissions" panel**: a live `SelfSubjectRulesReview` for the current user, for fast "why can't I do X" debugging

See [Access control](https://radarhq.io/docs/features/access-control).

### Authentication

For shared in-cluster deployments, Radar supports optional user authentication with per-user Kubernetes RBAC.

- **Proxy mode** — works with oauth2-proxy, Pomerium, Cloudflare Access, or any auth proxy that sets forwarded headers
- **OIDC mode** — built-in login via Google, Okta, Dex, Keycloak, or any OIDC provider
- Per-user namespace scoping and write authorization via K8s impersonation
- UI adapts automatically — buttons only appear if the user has RBAC permission

No auth by default (local use). See the **[Authentication Guide](docs/authentication.md)** for setup.

---

## Supported Resources & Integrations

Radar auto-discovers any CRD in your cluster. Popular tools get [dedicated integrations](docs/integrations.md) with resource views, topology, AI context and application evidence. Coverage varies by integration.

The Helm chart grants read access to common built-in Kubernetes kinds; Secrets, RBAC objects and CertificateSigningRequests depend on chart settings and the authentication mode. CRD-based integrations need the CRD installed in your cluster *and* read access; most API groups are granted by default, and the chart's [RBAC](deploy/helm/radar/README.md#rbac) and [CRD access](deploy/helm/radar/README.md#crd-access) sections list what is on, what is opt-in, and how to add rules.

| Category / integration | Coverage |
|----------|-----------|
| **Workloads** | Deployments, DaemonSets, StatefulSets, ReplicaSets, Pods, Jobs, CronJobs |
| **Networking** | Services, Ingresses, NetworkPolicies, Endpoints, EndpointSlices, PodDisruptionBudgets |
| **Configuration** | ConfigMaps, Secrets (names only, values hidden), LimitRanges, ResourceQuotas |
| **Storage** | PersistentVolumeClaims, PersistentVolumes, StorageClasses, VolumeAttachments |
| **Autoscaling** | HorizontalPodAutoscalers, VerticalPodAutoscalers |
| **Cluster** | Nodes, Namespaces, ServiceAccounts, Events |
| **Other Kubernetes APIs** | CertificateSigningRequests; Workloads, PodGroups, CompositePodGroups, PodCertificateRequests, ClusterTrustBundles (only when served by the cluster) |
| **GitOps (FluxCD)** | GitRepository, OCIRepository, HelmRepository, ExternalArtifact, ArtifactGenerator, Kustomization, HelmRelease, Alert |
| **GitOps (Flux Operator)** | FluxInstance, FluxReport, ResourceSet, ResourceSetInputProvider |
| **GitOps (ArgoCD)** | Application, ApplicationSet, AppProject |
| **[Sveltos](docs/integrations.md#sveltos)** | ClusterProfile, Profile, ClusterSummary, ClusterReport, ClusterConfiguration, SveltosCluster, Set, ClusterSet, Classifier, ManagementClusterClassifier |
| **Argo Rollouts** | Rollout |
| **Argo Workflows** | Workflow, WorkflowTemplate |
| **[Kargo](docs/kargo.md)** | Stage, Freight, Promotion, Warehouse: a pipelines view per project with each stage's version, health, verification, last promotion and why the newest version isn't there yet; failed promotions and verifications in Issues; Stage to Argo CD Application links |
| **[Reflector](docs/integrations.md#configmap-and-secret-reflection-reflector)** | ConfigMap/Secret reflection details, source and mirror relationships, recorded copy evidence |
| **cert-manager** | Certificate, CertificateRequest, Order, Challenge, Issuer, ClusterIssuer |
| **Gateway API** | Gateway, GatewayClass, ListenerSet, HTTPRoute, GRPCRoute, TCPRoute, TLSRoute, UDPRoute, BackendTLSPolicy, ReferenceGrant |
| **Istio** | VirtualService, DestinationRule, Gateway, ServiceEntry, PeerAuthentication, AuthorizationPolicy |
| **Traefik** | IngressRoute (with each rule's request path, backend readiness and certificate expiry), IngressRouteTCP, IngressRouteUDP, Middleware (with the routes that use it), MiddlewareTCP, TraefikService, ServersTransport, ServersTransportTCP, TLSOption, TLSStore |
| **Contour** | HTTPProxy |
| **Knative Serving** | Service, Configuration, Revision, Route, DomainMapping |
| **Knative Eventing** | Broker, Trigger, EventType, Channel, InMemoryChannel, Subscription |
| **Knative Sources** | PingSource, ApiServerSource, ContainerSource, SinkBinding |
| **Knative Flows** | Sequence, Parallel |
| **Knative Networking** | Ingress, Certificate, ServerlessService |
| **Karpenter** | NodePool, NodeClaim (+ provider-specific NodeClasses via auto-discovery) |
| **OpenTelemetry Operator** | [OpenTelemetryCollector and Instrumentation](docs/integrations.md#opentelemetry-operator): reconciliation, configured pipelines and injection settings |
| **k3s Helm controller** | [HelmChart and HelmChartConfig](docs/integrations.md#k3s-helm-controller): `k3s` badge and a "change values in HelmChartConfig" note on the releases they install; values kept out of drawers, tables and the resource bodies sent to AI |
| **System Upgrade Controller** | [Plan](docs/integrations.md#system-upgrade-controller): per-node upgrade progress, an Issue for an invalid Plan, and k3s/RKE2 upgrade Plans on the Upgrade impact page |
| **Flagger** | [Canary and MetricTemplate](docs/integrations.md#flagger): recorded rollout state, target/autoscaler/template links and failed-rollout Issues |
| **KEDA** | ScaledObject, ScaledJob, TriggerAuthentication, ClusterTriggerAuthentication |
| **Prometheus Operator** | ServiceMonitor, PodMonitor, PrometheusRule, Alertmanager |
| **Security (Trivy)** | VulnerabilityReport, ConfigAuditReport, ExposedSecretReport, ClusterComplianceReport, SbomReport, RbacAssessmentReport, InfraAssessmentReport |
| **Strimzi** | [KafkaConnector failure evidence](docs/integrations.md#strimzi-kafka-connectors) (connector/task status) |
| **[RabbitMQ](docs/integrations.md#local-runtime-evidence-rabbitmq-nats-and-vault)** | Node-reported disk and memory alarms - **local collection** |
| **[NATS](docs/integrations.md#local-runtime-evidence-rabbitmq-nats-and-vault)** | JetStream consumer backlog, acknowledgment-pending and redelivery counters - **local collection** |
| **Velero** | Backup, Restore, Schedule, BackupStorageLocation, VolumeSnapshotLocation |
| **Longhorn** | [Volume](docs/integrations.md#longhorn): replica health from its Engine, rebuild progress, faulted and degraded Issues |
| **External Secrets** | ExternalSecret, PushSecret, ClusterExternalSecret, SecretStore, ClusterSecretStore |
| **CSI Volume Snapshots** | [VolumeSnapshot, VolumeSnapshotContent and VolumeSnapshotClass](docs/integrations.md#csi-volume-snapshots): readiness, errors, restore size, source, binding and deletion policy |
| **Rook Ceph** | [CephCluster and CephBlockPool](docs/integrations.md#rook-ceph): Ceph health checks and freshness, failed reconciles, capacity and pool data protection, with Issues |
| **Secrets Store CSI Driver** | [SecretProviderClass and Pod mounts](docs/integrations.md#secrets-store-csi-driver): mount state, object versions and synced Secrets in the Pod drawer |
| **[Vault](docs/integrations.md#local-runtime-evidence-rabbitmq-nats-and-vault)** | Initialization, seal and standby state - **local collection** |
| **CloudNativePG** | Cluster, Backup, ScheduledBackup, Pooler, Database, Publication, Subscription, ImageCatalog, ClusterImageCatalog, ObjectStore — plus [dedicated views](docs/cnpg.md) for fleet, protection and declaration triage |
| **Crossplane** | Managed Resources (any provider), Composite Resources, Claims, Provider, ProviderConfig, Function, Configuration, Composition, CompositionRevision, XRD |
| **Kyverno** | Policy, ClusterPolicy, PolicyReport, ClusterPolicyReport |
| **Sealed Secrets** | SealedSecret, controller and sealing keys |
| **Dynamic Resource Allocation** | ResourceClaim, ResourceClaimTemplate, DeviceClass, ResourceSlice (resource.k8s.io, K8s 1.32+) |
| **GPUs & DCGM Telemetry** | [GPUs workspace (`/gpus`)](docs/gpus.md) for exclusive/MIG/shared/HAMi/DRA inventory, [live DCGM compute & VRAM metrics and 24h compute-quiet advisories](docs/gpu-telemetry.md), [vLLM & SGLang serving metrics](docs/workload-metrics.md#llm-serving-metrics-vllm--sglang), NVSentinel/EKS/AKS/kubelet GPU faults, GPU debug shell commands, and MCP `include=gpu,gpu-advisory` |
| **NVIDIA GPU Operator** | [ClusterPolicy, NVIDIADriver](docs/integrations.md#nvidia-gpu-operator) |
| **MetalLB** | [IPAddressPool, L2Advertisement, BGPAdvertisement, BGPPeer and ConfigurationState](docs/integrations.md#metallb): address counters and exhaustion, advertised pools, peers and Issues for rejected configuration |
| **Calico** | NetworkPolicy, GlobalNetworkPolicy, StagedNetworkPolicy, StagedGlobalNetworkPolicy, StagedKubernetesNetworkPolicy, IPPool, HostEndpoint, Tier |
| **Kueue** | [ClusterQueue, LocalQueue, Workload, ResourceFlavor, AdmissionCheck (+ Cluster Autoscaler ProvisioningRequest)](docs/integrations.md#kueue--cluster-autoscaler): native drawers, admission path, pending position, Issues, reviewed Stop/Resume, and Capacity ResourceFlavor nominal-vs-observed quota |
| **KubeRay** | [RayCluster, RayJob, RayService, RayCronJob](docs/integrations.md#kuberay): native drawers, RayCluster owned-Pod Logs tab, RayService active/pending revisions, and MCP serving summaries |
| **KServe** | [InferenceService, LLMInferenceService, ServingRuntime, ClusterServingRuntime, InferenceGraph, TrainedModel](docs/integrations.md#kserve): native InferenceService and LLMInferenceService drawers, tiered Issues, and MCP serving summaries |
| **JobSet** | [JobSet (`v1alpha2`)](docs/integrations.md#batch-leaderworkerset-jobset-volcano-kubeflow-training): native detail, Topology (`JobSet → Job → Pod`), member comparison, multi-Job logs, Kueue admission, and MCP execution context |
| **Inference Gateway** | [InferencePool (v1 + alpha groups), InferenceObjective](docs/integrations.md#gateway-api-inference-extension) — status, smart columns & filters |
| **Batch** | [LeaderWorkerSet, Volcano (Job/Queue/PodGroup/JobFlow/JobTemplate), Kubeflow (PyTorchJob/TFJob/MPIJob/TrainJob)](docs/integrations.md#batch-leaderworkerset-jobset-volcano-kubeflow-training) — status, smart columns & filters |
| **KAI Scheduler** | [Queue, PodGroup](docs/integrations.md#batch-leaderworkerset-jobset-volcano-kubeflow-training) — status, smart columns & filters |
| **Model serving** | [KAITO (Workspace, RAGEngine), NVIDIA NIM (NIMService/NIMCache/NIMPipeline), AMD GPU Operator (DeviceConfig)](docs/integrations.md#model-serving-operators-kaito-nvidia-nim-amd) — status, smart columns & filters |
| **Agent runtimes** | [Agent Sandbox, Agent Substrate and kagent](docs/integrations.md#agent-runtimes-agent-sandbox-agent-substrate-and-kagent) — Sandbox and WorkerPool health, configuration and runtime findings, and Prometheus charts for pool capacity and Node snapshot uploads |
| **kagent** | [Agent, SandboxTemplate, ModelConfig, ModelProviderConfig, RemoteMCPServer](docs/integrations.md#kagent): configuration findings and affected Agents, the revision new sessions use, Sessions and Revisions tabs, and exact-kind permissions for credential-bearing resources |
| **Cost (OpenCost / Kubecost)** | Namespace/workload/node cost via compatible Prometheus metrics or the Kubecost 3 Aggregator (no CRDs) |
| **CRDs** | Any Custom Resource Definition in your cluster (auto-discovered) |

### Local runtime evidence

When Radar runs locally, use **Collect RabbitMQ evidence**, **Collect NATS evidence** or **Collect Vault evidence** in resource details to select a Pod and collect explicitly. MCP clients can also collect after operator approval.

These observations describe one Pod endpoint, not overall application health, and do not add automatic Issues detection. See the [collection requirements and limitations](docs/mcp.md#explicit-local-runtime-evidence).

---

## Keyboard Shortcuts

Radar is keyboard-first: `?` lists every shortcut, `⌘K` opens the command palette, `/` focuses search, and `g` followed by a letter switches views (`g i` Issues, `g t` Topology, `g l` Timeline, `g r` Resources). The full list is in the [keyboard shortcuts reference](https://radarhq.io/docs/reference/keyboard-shortcuts).

---


## Security

Radar reads your cluster through your own credentials and keeps cluster data local. It does not upload manifests, logs, events, metrics, or resource data to Skyhook, and it does not require an account, in-cluster installation, or cloud backend. When you connect an AI agent or run an AI investigation, what Radar returns goes to that agent and its model provider. Found a vulnerability? Please report it privately to **security@skyhook.io** — see [SECURITY.md](SECURITY.md) for the process and response timelines.

---

## Community and support

- **[Slack](https://radarhq.io/slack)** is the fastest way to get help. Ask in `#radar-help`, share feedback, and talk Kubernetes with the Radar team and other users.
- **[GitHub Discussions](https://github.com/skyhook-io/radar/discussions)** for ideas and longer questions you want others to find later.
- **[GitHub Issues](https://github.com/skyhook-io/radar/issues)** for bugs and feature requests.

<a href="https://www.producthunt.com/products/radar-7?embed=true&utm_source=badge-top-post-badge&utm_medium=badge&utm_campaign=badge-radar-42edb7b0-e388-4fa8-9ba5-4876c2c0d638" target="_blank"><img src="https://api.producthunt.com/widgets/embed-image/v1/top-post-badge.svg?post_id=1130618&theme=neutral&period=daily" alt="Radar - The missing open-source Kubernetes UI | Product Hunt" width="250" height="54" /></a>

---

## Development

See the **[Development Guide](DEVELOPMENT.md)** for building from source and contributing. For automation and integrations, see the [HTTP API reference](https://radarhq.io/docs/reference/api).

Quick start:
```bash
git clone https://github.com/skyhook-io/radar.git
cd radar
make deps

# Terminal 1: Frontend with hot reload (port 9273)
make watch-frontend

# Terminal 2: Backend with hot reload (port 9280)
make watch-backend
```

---

## Contributing

Contributions are welcome! Please read our [Contributing Guide](CONTRIBUTING.md) for details on the development workflow, pull request process, and coding standards.

Questions about a change? Ask in [Slack](https://radarhq.io/slack) before you start, or open a [Discussion](https://github.com/skyhook-io/radar/discussions).

---

## About

Radar is built and maintained by [Skyhook](https://skyhook.io) (YC W23) and is open source under Apache-2.0. The OSS version is fully featured and the recommended way to run Radar.

For teams that want hosted multi-cluster Radar, with fleet views, alerts, and shared links, we also offer [Radar Cloud](https://radarhq.io).

---

## License

Apache 2.0 — see [LICENSE](LICENSE)

---

<p align="center">
  <strong>Open source. Free forever.</strong>
  <br>
  <sub>Built by <a href="https://skyhook.io">Skyhook</a></sub>
</p>
