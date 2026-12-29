// Human-facing catalog for the MCP setup dialog (MCPSetupDialog.tsx).
//
// Source of truth for the *set* of tools is the backend registration in
// internal/mcp/tools.go. This list must stay in sync with it — the Go test
// TestSetupDialogCoversAllTools (internal/mcp/tools_catalog_test.go) parses
// this file and fails CI if the tool names here don't exactly match the
// registered tools. When you add or remove an MCP tool there, update this
// catalog too.
//
// Descriptions here are intentionally shorter and more human-facing than the
// LLM-oriented routing descriptions in tools.go — different audience, so they
// are not shared verbatim.

export interface MCPToolParam {
  arg: string
  required?: boolean
  desc: string
}

export interface MCPToolInfo {
  name: string
  write?: boolean
  localOnly?: boolean
  desc: string
  params: MCPToolParam[]
}

export const MCP_TOOL_CATALOG: MCPToolInfo[] = [
  {
    name: 'get_cluster_overview',
    desc: 'Where am I and where should I look: which cluster this is, its nodes and workload counts, what you can see, and live issue counts by severity, category and namespace with a few headlines. Start here, then call issues for the problems themselves.',
    params: [{ arg: 'namespace', desc: 'orient on one namespace' }],
  },
  {
    name: 'top_resources',
    desc: 'Live CPU/memory ranking (like `kubectl top`) joined with Kubernetes context — pod status, restarts, owner workload, requests, and limits. Ranks pods, workloads, or nodes; nodes also by the requests or limits of their pods.',
    params: [
      { arg: 'kind', desc: 'pods (default), workloads, or nodes' },
      { arg: 'namespace', desc: 'filter pods/workloads to a namespace' },
      { arg: 'sort', desc: 'cpu (default) or memory; for nodes also cpu_requested, memory_requested, cpu_limits, memory_limits' },
      { arg: 'limit', desc: 'max rows (default 20, max 100)' },
    ],
  },
  {
    name: 'list_resources',
    desc: 'List Kubernetes resources of a given kind with compact summaries plus per-row health, managedBy, and issue counts. Supports built-in kinds and CRDs.',
    params: [
      { arg: 'kind', required: true, desc: 'resource kind, e.g. pods, deployments, services' },
      { arg: 'group', desc: 'API group when the kind is ambiguous (e.g. serving.knative.dev)' },
      { arg: 'namespace', desc: 'filter to a specific namespace' },
      { arg: 'label_selector', desc: 'Kubernetes label selector filter (e.g. app=api, tier in (web,api))' },
      { arg: 'include_labels', desc: 'include metadata.labels on each row (default false)' },
      { arg: 'context', desc: 'per-row context: default (summaryContext) or none' },
    ],
  },
  {
    name: 'get_resource',
    desc: 'A single resource: minified spec/status/metadata plus resourceContext (relationships, refs, issue/audit/policy rollups) and, for workloads, cached runningCode and GitOps configRevision. Optionally include heavier event/metrics/change/revision/source data.',
    params: [
      { arg: 'kind', required: true, desc: 'resource kind, e.g. pod, deployment, service' },
      { arg: 'name', required: true, desc: 'resource name' },
      { arg: 'namespace', desc: 'omit for cluster-scoped kinds (Node, ClusterRole, IngressClass, etc.)' },
      { arg: 'group', desc: 'API group when the kind is ambiguous (e.g. serving.knative.dev for Knative Service vs core Service)' },
      { arg: 'include', desc: 'identity (observed UID and resourceVersion), events, metrics, changes, issues, drain-plan (Node pod/PDB estimate), revisions (rollback targets for Deployment/StatefulSet/DaemonSet/Rollout), source (reads registries for code repo/commit, runningSince/previous, imageSetBy, and GitOps revision for workloads)' },
      { arg: 'context', desc: 'resourceContext tier: basic (default) or none' },
      { arg: 'relationship', desc: 'one relationship field a partial-preview warning named (e.g. dependents), returned with up to 200 entries' },
    ],
  },
  {
    name: 'get_topology',
    desc: 'Topology graph of relationships between resources — Services, workloads, Pods, Ingresses, owners, or a grouped business Architecture view with inferred links and live traffic.',
    params: [
      { arg: 'namespace', desc: 'filter to a specific namespace' },
      { arg: 'view', desc: 'resources (default) or architecture (grouped business view)' },
      { arg: 'format', desc: 'graph (default) or summary' },
    ],
  },
  {
    name: 'get_neighborhood',
    desc: 'BFS-expanded topology around one resource — its upstream/downstream Services, workloads, Pods, refs, and owners. Cheaper and more focused than full topology once you have a suspect.',
    params: [
      { arg: 'kind', required: true, desc: 'resource kind, e.g. pod, deployment, service, application' },
      { arg: 'name', required: true, desc: 'resource name' },
      { arg: 'namespace', desc: 'resource namespace; omit for cluster-scoped kinds' },
      { arg: 'group', desc: 'API group to disambiguate colliding kinds' },
      { arg: 'profile', desc: 'auto (default) or all (every edge type, heavier)' },
      { arg: 'hops', desc: 'BFS depth (default 1, max 2)' },
      { arg: 'max_nodes', desc: 'node budget (default 25)' },
    ],
  },
  {
    name: 'get_events',
    desc: 'Recent Kubernetes warning events, deduplicated and sorted by recency. Shows reason, message, and occurrence count. Filter to a specific resource by kind/name.',
    params: [
      { arg: 'namespace', desc: 'filter to a specific namespace' },
      { arg: 'limit', desc: 'max events (default 20, max 100)' },
      { arg: 'kind', desc: 'filter to events for this resource kind' },
      { arg: 'name', desc: 'filter to events for this resource name' },
    ],
  },
  {
    name: 'get_pod_logs',
    desc: 'Pod logs with secret redaction. Without grep, prioritizes errors and warnings and falls back to recent tail lines; grep returns only regex matches instead.',
    params: [
      { arg: 'namespace', required: true, desc: 'pod namespace' },
      { arg: 'name', required: true, desc: 'pod name' },
      { arg: 'container', desc: 'container name (defaults to first)' },
      { arg: 'tail_lines', desc: 'lines from end (default 200)' },
      { arg: 'grep', desc: 'regex matches to return instead of diagnostic auto-filtering' },
      { arg: 'since', desc: 'only logs newer than this duration (e.g. 30s, 10m, 1h)' },
      { arg: 'previous', desc: 'logs from the previous terminated container (CrashLoopBackOff)' },
    ],
  },
  {
    name: 'diagnose',
    desc: 'Bounded, point-in-time evidence bundle for one narrowed target — not an agent run and not an authoritative root-cause verdict. Batch targets return cached context, Issues and events without runtime logs or metrics. For pod-backed workloads, including Argo Rollout, Radar attempts selected, capped current and previous logs where available, alongside resource context, cached runningCode (for Pods, scoped to the owning workload\'s cohorts), GitOps configRevision, a capped warning-event sample, and startup blockers; GitOps reconcilers, including Flux HelmRelease, get status summary + parsed related issues; network entry kinds (Service / Ingress / HTTPRoute / GRPCRoute / Gateway) get a coverage-honest path trace that identifies a broken hop only when the evidence establishes one, with an optional one-shot reachability test.',
    params: [
      { arg: 'kind', required: true, desc: 'pod, deployment, statefulset, daemonset, Argo Rollout, Job, JobSet, RayJob, Kueue Workload, application, kustomization, Flux HelmRelease, service, ingress, httproute, grpcroute, or gateway' },
      { arg: 'group', desc: 'API group for CRDs or kind collisions (for example argoproj.io for Rollout); built-ins are inferred' },
      { arg: 'namespace', required: true, desc: 'resource namespace' },
      { arg: 'name', required: true, desc: 'resource name' },
      { arg: 'probe', desc: 'network kinds only: add active DNS/TCP/TLS/HTTP probes against the declared path (0-3s wall time)' },
      { arg: 'in_cluster', desc: 'network kinds: run the probe from inside the cluster via short-lived self-destructing pods (real dataplane) - confirms a route the apiserver proxy could only reach indirectly. Creates up to 5 short-lived probe pods (one per dialed target) under your RBAC' },
      { arg: 'container', desc: 'log-collecting targets only: specific container (defaults to all)' },
      { arg: 'tail_lines', desc: 'log-collecting targets only: lines per pod/stream (default 100)' },
      { arg: 'since', desc: 'log-collecting targets only: only logs newer than this duration' },
    ],
  },
  {
    name: 'list_namespaces',
    desc: 'List all Kubernetes namespaces with their status. Use to discover available namespaces before filtering other queries.',
    params: [],
  },
  {
    name: 'get_changes',
    desc: 'Recent meaningful changes from the Kubernetes timeline, live running-code changes (old → new commit per container; rebuilt ReplicaSet history is excluded), and native Helm deployment history (source=helm). Includes failed upgrades, rollbacks, and current Helm revisions; sourcesErrored marks partial source failures.',
    params: [
      { arg: 'namespace', desc: 'filter to a specific namespace' },
      { arg: 'kind', desc: 'filter to a resource kind (e.g. Deployment)' },
      { arg: 'name', desc: 'filter to a specific resource name' },
      { arg: 'since', desc: 'lookback duration, e.g. 1h, 30m (default 1h)' },
      { arg: 'limit', desc: 'max changes (default 20, max 50)' },
    ],
  },
  {
    name: 'get_cluster_audit',
    desc: 'Best-practice and security posture findings — Security, Reliability, Efficiency — each with remediation guidance. Static config posture: mostly latent risk, though some findings (expired certificates, dangling references) can be live failures.',
    params: [
      { arg: 'namespace', desc: 'filter to a specific namespace' },
      { arg: 'category', desc: 'Security, Reliability, or Efficiency' },
      { arg: 'severity', desc: 'posture priority: critical, high, medium, or low (built-ins use high or medium)' },
      { arg: 'limit', desc: 'max findings (default 30, max 100)' },
    ],
  },
  {
    name: 'get_cluster_upgrade_readiness',
    desc: 'Upgrade impact analysis for a target Kubernetes minor: the evidenced check catalog (version skew, removed/deprecated APIs, node runtime, drain feasibility, webhook readiness) with per-check coverage and caveats, expandable into findings with evidence and remediation. The first call runs a live scan; results are briefly cached per caller.',
    params: [
      { arg: 'target', desc: 'target Kubernetes minor (default: next minor above current)' },
      { arg: 'check', desc: 'check id to expand into findings' },
      { arg: 'level', desc: 'filter expanded findings: blocker, warning, or review' },
      { arg: 'offset', desc: 'page through findings beyond the per-call cap' },
      { arg: 'scan_id', desc: 'binds paging to one scan snapshot (required with offset)' },
      { arg: 'refresh', desc: 'bypass the cached scan after changing something' },
    ],
  },
  {
    name: 'list_vulnerabilities',
    desc: 'Which running images carry known CVEs and which workloads run them, from Trivy Operator reports: by image, by CVE, by package upgrade (fix), or by workload. Running images without a report are listed as unscanned, not clean. Listed only where Trivy Operator runs.',
    params: [
      { arg: 'view', desc: 'image (default), cve, fix, workload, or summary' },
      { arg: 'namespace', desc: 'limit to one namespace' },
      { arg: 'severity', desc: 'comma-separated: critical, high, medium, low, unknown' },
      { arg: 'fixable', desc: 'only findings with a fixed version' },
      { arg: 'query', desc: 'image, CVE ID, package, or workload substring' },
      { arg: 'workload', desc: 'one workload as Kind/namespace/name' },
      { arg: 'limit', desc: 'max rows (default 10, max 100)' },
    ],
  },
  {
    name: 'get_runtime_versions',
    desc: 'Which running workloads use which runtime version (PHP, Node, Python, Go, Java, …), read from the version each running image declares in its config, for runtime CVEs. Declared, not proof; misses runtimes installed from distro packages.',
    params: [
      { arg: 'namespace', desc: 'limit to one namespace' },
      { arg: 'runtime', desc: 'keep images declaring this runtime, e.g. php' },
      { arg: 'fixed_in', desc: 'first fixed release per branch, e.g. 8.2.35,8.3.36' },
      { arg: 'limit', desc: 'max images (default 50, max 200)' },
    ],
  },
  {
    name: 'list_helm_releases',
    desc: 'All Helm releases with status, resource health, storage namespace, Flux ownership, current lastOperation, and capped operation trails for failed upgrades, rollbacks, or stuck pending operations. Without access to Helm’s Secrets, rows come from labels and annotations on objects you can read, with no status.',
    params: [{ arg: 'namespace', desc: 'filter to a specific namespace' }],
  },
  {
    name: 'get_helm_release',
    desc: 'Detailed Helm release info with owned resources, health, Flux ownership, current lastOperation, operationInsight, hooks, and failed/running hook diagnostics with live Job/Pod/Event/redacted-log evidence when available. Without access to Helm’s Secrets, the release as its objects describe it, with no status or history.',
    params: [
      { arg: 'namespace', required: true, desc: 'Helm storage namespace; use storageNamespace from list_helm_releases when present' },
      { arg: 'name', required: true, desc: 'release name' },
      { arg: 'include', desc: 'chart (stored defaults/schema), notes (untrusted), versions (upgrade targets from the confirmed source), values, history, operations, diff, values_diff, notes_diff, resource_diff' },
      { arg: 'chart_path', desc: 'with include=chart: JSON pointer into defaults; omit to list top-level paths' },
      { arg: 'diff_revision_1', desc: 'first revision for any diff include' },
      { arg: 'diff_revision_2', desc: 'second revision for any diff include (defaults to current)' },
    ],
  },
  {
    name: 'get_helm_chart',
    desc: 'Versions of a chart in a configured repository or OCI source, newest first, read live before installing it; latest is the newest non-prerelease.',
    params: [
      { arg: 'repository', required: true, desc: 'configured repository name or URL, or OCI prefix: the value an install uses' },
      { arg: 'chart', required: true, desc: 'chart name' },
    ],
  },
  {
    name: 'list_packages',
    desc: 'Unified "what\'s installed" view across Helm releases, workload labels, CRD registrations, and GitOps declarations (Argo + Flux), with sources, versions, health, and a sourceLegend for the stable source codes.',
    params: [
      { arg: 'namespace', desc: 'filter to a specific namespace' },
      { arg: 'source', desc: 'H/helm, L/labels, C/crds, A/argocd, F/fluxcd' },
      { arg: 'chart', desc: 'case-insensitive chart-name substring' },
    ],
  },
  {
    name: 'issues',
    desc: 'Ranked list of what is broken right now — failing workloads, active native Helm release failures or stuck pending operations, dangling references, scheduling blockers, false CRD conditions, and expired or soon-expiring TLS certificates on live Ingresses or Gateways. Native Helm rows use group=helm.sh.',
    params: [
      { arg: 'namespace', desc: 'filter to one namespace' },
      { arg: 'severity', desc: 'comma-separated: critical, warning' },
      { arg: 'kind', desc: 'comma-separated kind filter' },
      { arg: 'limit', desc: 'max issues (default 200, max 1000)' },
      { arg: 'filter', desc: 'optional CEL boolean expression' },
    ],
  },
  {
    name: 'search',
    desc: 'Find resources by content/term match — config keys, env refs, images, label values, ConfigMap data, CRD fields, status messages, or an IP/ip:port to find the Pod, Service or Node holding it. Secret values are never indexed.',
    params: [
      { arg: 'query', required: true, desc: 'tokens AND\'d; modifiers kind:, ns:, label:, image:' },
      { arg: 'limit', desc: 'max hits (default 50, max 500)' },
      { arg: 'include', desc: 'summary (default), raw, or none' },
      { arg: 'filter', desc: 'optional CEL boolean expression' },
      { arg: 'context', desc: 'per-hit context: default (summaryContext) or none' },
    ],
  },
  {
    name: 'get_subject_permissions',
    desc: 'Effective RBAC for a ServiceAccount, User, or Group. Returns the full bindings/rules dump by default, or an authoritative SubjectAccessReview answer when verb and resource are supplied for a ServiceAccount.',
    params: [
      { arg: 'kind', required: true, desc: 'ServiceAccount, User, or Group' },
      { arg: 'name', required: true, desc: 'subject name' },
      { arg: 'namespace', desc: 'required for ServiceAccount; omit for User/Group' },
      { arg: 'verb', desc: 'access check: Kubernetes API verb; requires resource' },
      { arg: 'resource', desc: 'access check: plural API resource; requires verb' },
      { arg: 'group', desc: 'access check: API group; omit for core/v1' },
      { arg: 'resource_namespace', desc: 'access check target; defaults to subject namespace' },
      { arg: 'subresource', desc: 'access check subresource, e.g. log for pods/log' },
      { arg: 'resource_name', desc: 'access check target resource name' },
    ],
  },
  {
    name: 'query_prometheus',
    desc: "Run PromQL against the cluster's Prometheus (auto-discovered or configured; works with Thanos, VictoriaMetrics, Mimir). Instant queries return current values; range queries return time-series history with automatic step adjustment. Oversized results return a cardinality summary with a suggested topk rewrite instead of raw data.",
    params: [
      { arg: 'query', required: true, desc: 'PromQL query to execute' },
      { arg: 'type', desc: 'instant (default) or range' },
      { arg: 'since', desc: 'range lookback, e.g. 30m, 1h, 24h, 7d (default 1h)' },
      { arg: 'start', desc: 'range RFC3339 start time; overrides since' },
      { arg: 'end', desc: 'range RFC3339 end time (default now)' },
      { arg: 'step', desc: 'range resolution, e.g. 30s, 5m (auto-calculated when omitted)' },
      { arg: 'max_points', desc: 'max data points per series (default 300, max 600)' },
      { arg: 'timeout', desc: 'query timeout in seconds (default 30, max 180)' },
    ],
  },
  {
    name: 'discover_metrics',
    desc: 'Discover exact Prometheus metric names (with type and help text) or values of one label before writing PromQL. Lists active series from the last hour; flags truncation so the selector can be narrowed.',
    params: [
      { arg: 'match', desc: 'PromQL series selector filter, e.g. {__name__=~"node_cpu.*"}; required when label is empty' },
      { arg: 'label', desc: 'discover values of this label instead of metric names, e.g. namespace, pod' },
      { arg: 'limit', desc: 'max values returned (default 100, max 500)' },
    ],
  },
  {
    name: 'get_prometheus_rules',
    desc: 'List Prometheus alerting and recording rules with their PromQL definitions, state (firing/pending/inactive), and active alert instances. The starting point for alert investigation: fetch the rule, then query its expression.',
    params: [
      { arg: 'type', desc: 'alert or record (omit for both)' },
      { arg: 'name', desc: 'substring filter on rule name' },
      { arg: 'group', desc: 'substring filter on rule group name' },
      { arg: 'state', desc: 'alerting rules only: firing, pending, or inactive' },
      { arg: 'limit', desc: 'max rules returned (default 50, max 200)' },
    ],
  },
  {
    name: 'get_cost',
    desc: 'Cluster spend from OpenCost or Kubecost — cluster and per-namespace totals, per-workload and per-node breakdowns, and spend over time. Hourly rates plus the same monthly projection the Costs page shows.',
    params: [
      { arg: 'view', desc: 'summary (default), workloads, nodes (cluster-wide), or trend' },
      { arg: 'namespace', desc: 'required for view=workloads; filters summary and trend' },
      { arg: 'kind', desc: 'view=workloads: target one workload instead of the top spenders; needs name' },
      { arg: 'name', desc: 'workloads: exact workload name (needs kind); nodes: exact node name' },
      { arg: 'range', desc: 'trend only: 6h, 24h (default), or 7d' },
      { arg: 'include_points', desc: 'trend only: include raw points (default false); summaries are always returned' },
      { arg: 'limit', desc: 'max rows (default 10, max 100)' },
    ],
  },
  {
    name: 'get_rightsizing',
    desc: 'CPU/memory request recommendations, with current limits as context, from 7 days of observed usage, with a fit verdict and confidence tier per container. Scans can take 45 seconds; inspect confidence and missing evidence. Request reductions do not directly imply bill savings.',
    params: [
      { arg: 'scope', required: true, desc: 'workload (needs kind/name/namespace), namespace, or cluster' },
      { arg: 'kind', desc: 'scope=workload: Deployment, StatefulSet, or DaemonSet' },
      { arg: 'name', desc: 'scope=workload: the workload name' },
      { arg: 'namespace', desc: 'required for scope=workload; for scope=namespace unless namespaces is set' },
      { arg: 'namespaces', desc: 'scope=namespace: scan several namespaces in one call' },
      { arg: 'include_all', desc: 'include balanced and unevidenced rows (default false); workload scope always returns all rows' },
      { arg: 'classification', desc: 'scan only: reduction, increase, review, need_data, or in_range; returns all rows of matching workloads' },
      { arg: 'limit', desc: 'max workloads returned by a namespace or cluster scan (default 20, max 100)' },
    ],
  },
  {
    name: 'get_workload_logs',
    desc: 'Aggregated logs across all pods of a workload. Without grep, filters for diagnostic relevance; grep returns only matching timestamp-prefixed lines instead.',
    params: [
      { arg: 'kind', desc: 'deployment (default), statefulset, daemonset, rollout, job, or workflow' },
      { arg: 'namespace', required: true, desc: 'workload namespace' },
      { arg: 'name', required: true, desc: 'workload name' },
      { arg: 'container', desc: 'specific container (defaults to all)' },
      { arg: 'tail_lines', desc: 'lines per pod (default 100)' },
      { arg: 'grep', desc: 'regex matches to return instead of diagnostic auto-filtering' },
      { arg: 'since', desc: 'only logs newer than this duration' },
      { arg: 'previous', desc: 'logs from the previous terminated container' },
    ],
  },
  {
    name: 'curl_service',
    write: true,
    desc: 'HTTP GET to a selector-backed Service with a ClusterIP from in-cluster Radar, with status/body and no Kubernetes credentials. Requires --mcp-http-tools and get services/proxy permission. No redirects or authenticated requests; internal TLS certificates are not verified.',
    params: [
      { arg: 'namespace', required: true, desc: 'Service namespace' },
      { arg: 'name', required: true, desc: 'Service name' },
      { arg: 'port', required: true, desc: 'numeric Service port' },
      { arg: 'scheme', desc: 'http (default) or https' },
      { arg: 'path', desc: 'path and query; defaults to /' },
    ],
  },
  {
    name: 'exec_pod',
    write: true,
    desc: 'Opt-in (--mcp-exec-tools): run one container command as the caller. Output may contain secrets; treat it as untrusted data. Unavailable in read-only mode or with --disable-exec.',
    params: [
      { arg: 'namespace', required: true, desc: 'pod or workload namespace' },
      { arg: 'name', required: true, desc: 'pod or workload name' },
      { arg: 'command', required: true, desc: 'argv array; no shell, stdin or TTY added' },
      { arg: 'kind', desc: 'pod (default), Deployment, StatefulSet, DaemonSet, Job, ReplicaSet or Rollout; workload targets require a Running, Ready pod of the desired revision' },
      { arg: 'container', desc: 'default-container annotation, then first non-mesh app container' },
      { arg: 'timeout_seconds', desc: 'one deadline for resolution and execution; default 30, max 45 seconds; 64 KiB per output stream' },
    ],
  },
  {
    name: 'collect_application_evidence',
    localOnly: true,
    desc: 'Read one Pod’s RabbitMQ alarms/resource values, NATS JetStream observations or Vault node state. Local only, with operator approval and Pod-read/port-forward permissions. Unavailable evidence is not a health verdict.',
    params: [
      { arg: 'application', required: true, desc: 'rabbitmq, nats, or vault' },
      { arg: 'namespace', required: true, desc: 'Pod namespace' },
      { arg: 'pod', required: true, desc: 'one explicitly selected Pod' },
      { arg: 'pod_uid', desc: 'expected Pod UID from a diagnosis suggestion' },
      { arg: 'confirm_network_access', required: true, desc: 'true after operator authorization to collect endpoint evidence' },
    ],
  },
  {
    name: 'manage_helm',
    write: true,
    desc: 'Install, upgrade, roll back or uninstall a native Helm release. Uses your Kubernetes permissions. Keep GitOps-managed dependencies in git. Upgrade and rollback can be previewed first; a rollback preview names objects it would take over from other releases. Uninstall previews what it deletes, keeps and runs before accepting a reviewed confirmation token.',
    params: [
      { arg: 'action', required: true, desc: 'install, upgrade, rollback, or uninstall' },
      { arg: 'namespace', required: true, desc: 'release storage namespace' },
      { arg: 'name', required: true, desc: 'release name' },
      { arg: 'chart', desc: 'chart name for install' },
      { arg: 'repository', desc: 'configured install source; upgrade optionally asserts the confirmed saved source and requires it to be configured' },
      { arg: 'version', desc: 'exact version for install (choices from get_helm_chart); upgrade choices come from get_helm_release include=versions; omit on upgrade only when latest and deployed charts agree' },
      { arg: 'values', desc: 'upgrade overrides merge over the deployed revision\'s overrides; no literal credentials' },
      { arg: 'replace_values', desc: 'upgrade only: explicitly replace all stored overrides with values' },
      { arg: 'dry_run', desc: 'upgrade or rollback: advisory preview (upgrade: same merge rules; rollback: stored diff plus live takeover and retention checks); false executes' },
      { arg: 'expected_revision', desc: 'upgrade or rollback: refuse a changed latest revision; not an atomic lock' },
      { arg: 'revision', desc: 'positive rollback revision from release history' },
      { arg: 'confirm', desc: 'reviewed preview token to execute uninstall; expires after 5 minutes' },
    ],
  },
  {
    name: 'manage_workload',
    write: true,
    desc: 'Operate on a workload: restart triggers a rolling restart, scale changes the replica count, rollback reverts to a previous revision, pause holds a Deployment\'s rollouts until resume releases them. Roll back a native Helm release\'s workload as the Helm release, not the workload alone. Rollout rollback re-runs every canary step — pair it with manage_rollout promote-full, or abort instead.',
    params: [
      { arg: 'action', required: true, desc: 'restart, scale, rollback, pause, or resume (pause and resume are Deployment only)' },
      { arg: 'kind', required: true, desc: 'deployment, statefulset, daemonset, or rollout' },
      { arg: 'namespace', required: true, desc: 'workload namespace' },
      { arg: 'name', required: true, desc: 'workload name' },
      { arg: 'replicas', desc: 'target replica count (for scale)' },
      { arg: 'revision', desc: 'target revision (for rollback); list them with get_resource include=revisions' },
    ],
  },
  {
    name: 'manage_rollout',
    write: true,
    desc: 'Control an Argo Rollout progressive delivery: abort reverts traffic to the last stable version immediately, retry clears an abort, promote advances one step, promote-full skips all remaining steps/pauses/analysis, skip-step advances exactly one canary step. A Rollout paused on an inconclusive analysis names its AnalysisRun in status — read that first.',
    params: [
      { arg: 'action', required: true, desc: 'abort, retry, promote, promote-full, or skip-step' },
      { arg: 'namespace', required: true, desc: 'rollout namespace' },
      { arg: 'name', required: true, desc: 'rollout name' },
    ],
  },
  {
    name: 'manage_cronjob',
    write: true,
    desc: 'Operate on a CronJob: trigger creates a manual Job run, suspend pauses the schedule, resume re-enables it.',
    params: [
      { arg: 'action', required: true, desc: 'trigger, suspend, or resume' },
      { arg: 'namespace', required: true, desc: 'cronjob namespace' },
      { arg: 'name', required: true, desc: 'cronjob name' },
      { arg: 'job_name', desc: 'trigger only: name for the new Job; omit to generate one' },
    ],
  },
  {
    name: 'manage_sveltos',
    write: true,
    desc: 'Pause or resume a Sveltos profile. Resume can remove deployed resources. Preview with dry_run first.',
    params: [
      { arg: 'action', required: true, desc: 'pause or resume' },
      { arg: 'kind', required: true, desc: 'Profile or ClusterProfile' },
      { arg: 'name', required: true, desc: 'profile name' },
      { arg: 'namespace', desc: 'required for Profile only' },
      { arg: 'dry_run', desc: 'preview only' },
      { arg: 'preview_digest', desc: 'previewDigest from dry_run, required for resume' },
    ],
  },
  {
    name: 'manage_gitops',
    write: true,
    desc: 'Operate on GitOps resources. Argo CD: sync, refresh, terminate, rollback, suspend, resume. Flux: reconcile, sync-with-source, suspend, resume.',
    params: [
      { arg: 'action', required: true, desc: 'sync/reconcile, refresh, terminate, rollback, suspend, or resume' },
      { arg: 'tool', required: true, desc: 'argocd or fluxcd' },
      { arg: 'namespace', required: true, desc: 'resource namespace' },
      { arg: 'name', required: true, desc: 'resource name' },
      { arg: 'kind', desc: 'Flux resource kind (e.g. kustomization, helmrelease)' },
    ],
  },
  {
    name: 'apply_resource',
    write: true,
    desc: 'Create or update a resource from YAML. apply mode is server-side apply and reports field ownership conflicts by default; create mode fails if it exists. Multi-document YAML returns per-document status on partial failure.',
    params: [
      { arg: 'yaml', required: true, desc: 'YAML manifest (multi-document with --- supported)' },
      { arg: 'mode', desc: 'apply (default) or create' },
      { arg: 'dry_run', desc: 'validate and preview without persisting' },
      { arg: 'namespace', desc: 'override namespace for the resource' },
      { arg: 'verify', desc: 'return post-mutation state; on dry_run return preview diff (default true)' },
      { arg: 'force', desc: 'force SSA field ownership conflicts and take ownership from other managers (default false)' },
    ],
  },
  {
    name: 'delete_resource',
    write: true,
    desc: 'Delete one object after reviewing its server-side preview. Confirmation binds caller, context, root identity/spec/finalizers and propagation. Dependent lists are advisory. Shows uncertain dependents and GitOps cleanup with coverage limits. Does not patch finalizers.',
    params: [
      { arg: 'kind', required: true, desc: 'Resource kind or plural' },
      { arg: 'name', required: true, desc: 'One object name' },
      { arg: 'namespace', desc: 'Required for namespaced resources' },
      { arg: 'group', desc: 'API group for ambiguous kinds' },
      { arg: 'propagation', desc: 'background (default), foreground, or orphan' },
      { arg: 'dry_run', desc: 'Default true; false requires confirm from the preview' },
      { arg: 'confirm', desc: 'Reviewed preview token; expires after five minutes' },
    ],
  },
  {
    name: 'patch_resource',
    write: true,
    desc: 'Patch one existing resource with JSON Patch, JSON Merge Patch, or built-in-kind strategic merge patch for precise edits without rewriting the full manifest.',
    params: [
      { arg: 'kind', required: true, desc: 'resource kind, e.g. Deployment, Service, ConfigMap' },
      { arg: 'name', required: true, desc: 'resource name' },
      { arg: 'namespace', desc: 'resource namespace; omit for cluster-scoped resources' },
      { arg: 'group', desc: 'API group when the kind is ambiguous' },
      { arg: 'patch_type', desc: 'json (default), merge, or strategic' },
      { arg: 'patch', required: true, desc: 'JSON patch body' },
      { arg: 'dry_run', desc: 'validate and preview without persisting' },
      { arg: 'verify', desc: 'return post-patch state; on dry_run return preview diff (default true)' },
    ],
  },
  {
    name: 'manage_node',
    write: true,
    desc: 'Cordon, uncordon, or drain a node. Drain waits for required pod deletions by default and reports complete, incomplete, unconfirmed or started. Expected exclusions do not prevent completion. Completion does not certify shutdown safety.',
    params: [
      { arg: 'action', required: true, desc: 'cordon, uncordon, or drain' },
      { arg: 'name', required: true, desc: 'node name' },
      { arg: 'delete_empty_dir_data', desc: 'evict pods with emptyDir volumes (default true)' },
      { arg: 'force', desc: 'evict pods not managed by a controller (default false)' },
      { arg: 'wait_for_deletion', desc: 'wait for pod deletion (default true); false returns after eviction acceptance' },
      { arg: 'timeout', desc: 'shared eviction and deletion deadline in seconds (default 120 when waiting, 60 otherwise)' },
    ],
  },
  {
    name: 'wait_for',
    desc: 'Wait after a fix for a rollout, readiness, completion, deletion, or a status condition. Each call waits at most 45s and returns met, waiting, blocked, or failed; call again within your own time limit.',
    params: [
      { arg: 'kind', required: true, desc: 'resource kind, including CRDs' },
      { arg: 'name', desc: 'object name; or set label_selector or all' },
      { arg: 'uid', desc: 'with name: pin to the uid returned by a previous call' },
      { arg: 'label_selector', desc: "every current match; to wait for replacements, wait on their controller's rollout" },
      { arg: 'all', desc: 'every object of the kind in the namespace' },
      { arg: 'namespace', desc: 'namespace for namespaced kinds' },
      { arg: 'group', desc: 'API group when the kind is ambiguous' },
      { arg: 'condition', desc: 'rollout, complete, ready, deleted, Type[=Status], or jsonpath={.status.path}=value; defaults by kind' },
      { arg: 'timeout_seconds', desc: '1-45 seconds (default 45); larger values wait 45' },
    ],
  },
]
