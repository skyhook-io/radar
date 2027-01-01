package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation"

	archsvc "github.com/skyhook-io/radar/internal/architecture"
	"github.com/skyhook-io/radar/internal/filter"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/kueuevisibility"
	"github.com/skyhook-io/radar/internal/meaningfulchanges"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/internal/resourceactions"
	"github.com/skyhook-io/radar/internal/resourcecontextrefs"
	"github.com/skyhook-io/radar/internal/search"
	"github.com/skyhook-io/radar/internal/server"
	"github.com/skyhook-io/radar/internal/summarycontext"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/architecture"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/executioninsight"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	radarlogs "github.com/skyhook-io/radar/pkg/logs"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
	"github.com/skyhook-io/radar/pkg/schedulinginsight"
	"github.com/skyhook-io/radar/pkg/servinginsight"
	"github.com/skyhook-io/radar/pkg/sveltos"
	topology "github.com/skyhook-io/radar/pkg/topology"
	"github.com/skyhook-io/radar/pkg/upgradereadiness"
)

// registerTools registers every MCP tool exposed at /mcp. The user-facing
// setup dialog catalog (web/src/components/home/mcpToolCatalog.ts) must list
// the same set — TestSetupDialogCoversAllTools fails CI when they diverge, so
// add/remove the catalog entry alongside any change here.
//
// Keep descriptions about tool choice, important limitations, and reasoning
// steers. Put conditional advice in response guidance so it arrives when
// relevant; otherwise describe only fields whose names are insufficient for
// correct interpretation, not every response field.
const autoInstrumentationContract = "autoInstrumentation.openTelemetry checks per-language refs for NEW Pods, never existing injection. resolved is not admission: a failing language can block all injection. unknown/absence is not no injection. default_ambiguous means multiple Instrumentation CRs (CRD mode)."

func registerTools(server *mcp.Server, includeWrites, includeExec bool, paramRegistry *toolParamRegistry) {
	boolPtr := func(b bool) *bool { return &b }
	// Kubernetes API tools have a closed domain; optional container execution
	// can reach external services and has its own annotations.
	readOnly := &mcp.ToolAnnotations{
		ReadOnlyHint:  true,
		OpenWorldHint: boolPtr(false),
	}
	// writeTool reflects worst-case action across the tools that share it:
	// apply_resource can force SSA ownership; manage_node drains evict pods; manage_workload
	// rollback/restart overwrites desired state or terminates pods;
	// manage_gitops terminate/rollback aborts or overwrites; manage_cronjob
	// suspend mutates schedule state (not additive).
	writeTool := &mcp.ToolAnnotations{
		DestructiveHint: boolPtr(true),
		OpenWorldHint:   boolPtr(false),
	}
	// diagnose is read-only EXCEPT when in_cluster=true, which creates UP TO
	// maxInClusterProbes transient, self-destructing probe pods (one per intended
	// route, sequentially) to test the real dataplane. That makes it non-read-only
	// (a client gating on readOnlyHint must know the in_cluster arg can create pods),
	// but NOT destructive - each pod is additive and deletes itself within ~60s - so
	// DestructiveHint stays false.
	diagnoseAnno := &mcp.ToolAnnotations{
		DestructiveHint: boolPtr(false),
		OpenWorldHint:   boolPtr(false),
	}

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name:        "get_cluster_overview",
		Description: clusterOverviewDescription,
		Annotations: readOnly,
	}, logToolCall("get_cluster_overview", handleGetClusterOverview))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "top_resources",
		Description: "Use when investigating high CPU, memory pressure, OOMKills, " +
			"slow services, noisy pods, or uneven node load. Returns cached metrics " +
			"ranked like `kubectl top pods | sort`, joined with Kubernetes " +
			"context: pod status, readiness, restarts, owner workload, requests, and " +
			"limits. kind=pods can filter by workload. kind=workloads " +
			"groups by controller. kind=nodes ranks by share of allocatable, with Pod requests and " +
			"summed limits (not a cap); certainty lower_bound: at least, these rank by amount. " +
			"Check usageFreshness. Polls may return old samples. For request or limit " +
			"advice use get_rightsizing. " +
			"Use before reading logs when the symptom mentions CPU, memory, GC, OOM, " +
			"latency, or load.",
		Annotations: readOnly,
	}, logToolCall("top_resources", handleTopResources))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "list_resources",
		Description: "Use for a jq-like namespace sweep when you know the resource kind " +
			"(pods/po, deployments/deploy, services/svc, configmaps/cm, CRDs). Returns compact Kubernetes-shaped " +
			"rows plus summaryContext by default (managedBy, health, issueCount) so you can " +
			"compare many similar resources and pick suspects before calling get_resource. " +
			"managedBy is the controller or manager to inspect next. It is a lead, not an edit target and not necessarily the only " +
			"manager (omitted can qualify it): read get_resource resourceContext.manager before choosing where to edit, and never " +
			"infer unmanaged from its absence. " +
			"Returns {summary, next?, coverage, items}: summary says in words what the rows cover and what was not read; " +
			"next, when present, is what you can do to complete it; coverage holds the same as data. Failures return {error, error_code, next?, coverage?}. " +
			"For unknown kind/name searches, use search. For broad health triage, use " +
			"get_cluster_overview or issues first. " +
			"crossplanePause: requested=exact annotation true; acknowledged=that plus stored Synced=False/ReconcilePaused. Neither state establishes readiness, and absence does not rule out other pause mechanisms.",
		Annotations: readOnly,
	}, logToolCall("list_resources", stopsWhenCallerLeaves(handleListResources)))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "get_resource",
		Description: "Get Kubernetes spec/status/metadata and available resourceContext " +
			"(include=issues adds bounded failures and diagnostic facts; diagnose gives a bundle; " +
			"for a Node's current read-only pod/PDB drain estimate use include=drain-plan; " +
			"auditSummary.highestSeverity uses critical|high|medium|low (current built-ins are high|medium) and " +
			"issueSummary critical|warning; these are separate scales: audit is posture-remediation priority, issues are " +
			"live failures, though some audit findings (expired certificates, dangling references) can be live failures; " +
			"manager.state none means no management evidence was found, not that the resource is unmanaged; " +
			"disagree means a manager's list and the metadata of the resource (or, with via, its controller) name different managers: " +
			"check both). children: direct owner-reference preview; complete covers readable scope, not all runtime. " +
			"Absent is not empty; coverage is not health. Absent `stale` does not establish freshness. " +
			"A reference with `state: denied` is one the resource names that you may not read; `state: access_unverified` means Radar couldn't check your access to it; neither says whether it exists. " +
			"For broad incidents rank with issues, get_cluster_overview, search or list_resources first. " +
			"Search ConfigMaps, CRD specs, env refs or object content with search. " +
			"Set group for ambiguous kinds (Knative Service vs core Service). In recentChanges, " +
			"`application_configuration_change: true` marks an application configuration edit; it is a ranking hint, " +
			"not proof of cause, and unflagged changes may still matter. " +
			"Failures return {error, error_code, next?, coverage?}; only object_not_found means it is absent. " +
			"A workload's runningCode gives each container's commit from cached evidence only (not_read: include=source reads registries and gives full evidence); " +
			"configRevision is its GitOps manager's last recorded config deploy, not the running code. " +
			"crossplanePause: requested=exact annotation true; acknowledged=that plus stored Synced=False/ReconcilePaused. Neither state establishes readiness, and absence does not rule out other pause mechanisms. " + autoInstrumentationContract,
		// include=source reads image manifests, configs and provenance from container registries outside the cluster API.
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(true)},
	}, logToolCall("get_resource", stopsWhenCallerLeaves(handleGetResource)))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "get_topology",
		Description: "Map a multi-service incident or dependency graph (scope to a namespace when possible). " +
			"Views: resources (default) for K8s ownership hierarchy; " +
			"architecture for grouped business services folding platform infra with routes, static inference, and best-effort 15m traffic (no lens signals; capped at 300 nodes / 60 summary links). " +
			"Use get_neighborhood when you already know the suspicious root.",
		Annotations: readOnly,
	}, logToolCall("get_topology", handleGetTopology))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "get_neighborhood",
		Description: "Use when investigating cross-resource failures around a known " +
			"resource: service routing, targetPort/selector/endpoints problems, dependency " +
			"timeouts, config/secret refs, owner chains, or traffic not reaching pods. " +
			"Returns the BFS-expanded topology neighborhood around one root, which is " +
			"usually cheaper and clearer than get_topology once you have a suspect. " +
			"Typical flow: issues/search/list_resources identify a Service or workload, " +
			"then get_neighborhood traces its upstream/downstream Services, workloads, " +
			"Pods, refs, and owners. Profile auto (default) picks a bounded edge set " +
			"from the root kind; profile all expands every edge type and is heavier, " +
			"use it only when auto produced a too-narrow neighborhood. Hops defaults to " +
			"1 and maxes at 2. Nodes are RBAC-filtered; denied neighbors appear only as " +
			"one unnamed omitted entry.",
		Annotations: readOnly,
	}, logToolCall("get_neighborhood", handleGetNeighborhood))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "get_events",
		Description: "Use for recent Kubernetes events after an overview points " +
			"at a namespace or resource, or when the symptom is scheduling, pulling images, " +
			"restarts, failed mounts, readiness, or controller errors. Events are deduplicated " +
			"and sorted Warning-groups-first, then by recency, with reason, message, and count " +
			"— so warnings always lead, and lifecycle events (Scheduled, Pulled, Started) follow " +
			"as timeline evidence. Set type=Warning to see only warnings, or type=Normal for " +
			"only lifecycle events. For a ranked issue list that includes problems/conditions, " +
			"use issues first.",
		Annotations: readOnly,
	}, logToolCall("get_events", handleGetEvents))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "get_pod_logs",
		Description: "Use only after narrowing to a specific Pod/container. Returns " +
			"diagnostically relevant log lines (errors, panics, stack traces, warnings; " +
			"when capped at 50 lines, prioritizes higher-severity lines and marks omitted ranges) " +
			"or falls back to recent tail lines. When grep is set, it replaces diagnostic " +
			"filtering and returns only regex matches, like `kubectl logs | grep PATTERN`. " +
			"Use it when you know an error string, request path, " +
			"service name, or trace id. For broad incidents, first use issues, " +
			"get_cluster_overview, search, list_resources, or get_neighborhood to avoid reading " +
			"logs from many unrelated pods. If the target is a config value, feature flag, " +
			"CRD field, env ref, or YAML/spec content, use search rather than logs.",
		Annotations: readOnly,
	}, logToolCall("get_pod_logs", handleGetPodLogs))

	diagnoseDescription := "Get a bounded, point-in-time evidence bundle in one round-trip; " +
		"it does not run an agent and is not an authoritative root-cause verdict. " +
		"Use for CrashLoopBackOff, OOMKilled, image-pull, readiness, scheduling, GitOps sync/health, " +
		"or traffic not reaching a service, route or ingress. Pod, Deployment, StatefulSet, DaemonSet and Argo Rollout " +
		"bundle resource context, selected/capped current and previous logs, Warning events, startup blockers, " +
		"related issues and recent workload/ConfigMap changes. Workloads (and Pods, scoped to the owning workload's cohorts) include cached runningCode and GitOps configRevision. OpenTelemetryCollector and Flagger Canary return root reconciliation and owned-workload evidence. Canary separates its `declaredTarget`. " +
		"For sidecar Collectors, diagnose application Pods. " +
		autoInstrumentationContract + " " +
		"Warning events are a capped sample for the observed resource and Pods; an event without a UID may belong to an earlier object of the same name. Use get_events for a broader, dedicated event read, including history. " +
		"`crashCause` is evidence, not a root-cause verdict. `logLineSelection` ranks " +
		"`" + crashLineFatalPattern + "` (highest-priority crash marker; may be handled), `" + crashLineLastMatchedLine + "` (preferred non-fatal diagnostic match; may be warning/wrapper), `" +
		crashLineHeaderOnly + "` (exception not captured), then `" + crashLineLogTail + "`. For low-confidence or inconclusive selections, call `get_pod_logs` " +
		"with `container`, `previous=true` if `logSource`=\"previous\", and larger `tail_lines` or targeted `grep`. " +
		"`auditSummary.highestSeverity` uses critical|high|medium|low (built-ins high|medium), posture-remediation priority " +
		"on a separate scale from live `issueSummary` critical|warning. `application_configuration_change: true` marks " +
		"an application configuration edit; it is a ranking hint, not proof of cause, and unflagged changes may still matter. Application, Kustomization and Flux HelmRelease return " +
		"status and parsed issues; no logs. " +
		"KafkaConnector and KafkaConnect (group=kafka.strimzi.io) return cached curated operator findings, not configuration, logs or application endpoint reads. " +
		"Batch kinds return cached context, Issues and events without runtime logs or metrics. " +
		"Network entries give per-route reachability evidence: trust " +
		"`routes[].outcome` + `confidence` and `headline`/`diagnosis` over coarse `verdict`; `indirect` means only the " +
		"API-server proxy reached it, not the live path. Point-in-time freezes this call's result, " +
		"not that every source was read atomically; preserve limits, errors, timestamps and confidence. " +
		"For one facet, prefer resource/log/event tools; use get_resource for other kinds."
	if includeWrites {
		tool := &mcp.Tool{
			Name: "diagnose",
			Description: diagnoseDescription + " Read-only except in_cluster=true " +
				"(network kinds), which creates up to 5 short-lived probe pods to test the real dataplane.",
			// NOT readOnly: in_cluster=true creates pods. A client gating on
			// readOnlyHint must be told that.
			Annotations: diagnoseAnno,
		}
		addActionToolWithRegistry(paramRegistry, server, tool, diagnoseActionBinding(), logToolCall("diagnose", handleDiagnose))
	} else {
		addToolWithRegistry(paramRegistry, server, &mcp.Tool{
			Name:        "diagnose",
			Description: diagnoseDescription + " This strict read-only endpoint does not run live in-cluster route probes. Report confidence:indirect or verdict:unknown as unconfirmed and surface notTested[].command for the operator to run.",
			Annotations: readOnly,
		}, logToolCall("diagnose", handleDiagnoseReadOnly))
	}

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "list_namespaces",
		Description: "List all Kubernetes namespaces with their status. " +
			"Use to discover available namespaces before filtering other queries.",
		Annotations: readOnly,
	}, logToolCall("list_namespaces", handleListNamespaces))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "get_changes",
		Description: "Use when the symptom is 'this worked earlier' or 'something broke " +
			"after a deploy/config change.' Returns recent meaningful changes ranked with " +
			"spec/config changes first, including field-level diffs for Deployment env/probes, " +
			"running-code changes (old → new commit per container) " +
			"and structured ConfigMap data when available. " +
			"Secret data updates appear when referenced by a workload template or current Pod spec at query time; kind=Secret lists all. " +
			"consumed_by means referenced by; running_previous_value names Pods likely still on the earlier env value (absence means not established); *_withheld counts names you can't read. " +
			"`application_configuration_change: true` identifies a workload-runtime or " +
			"referenced-ConfigMap edit or likely stale Secret env readers. It is a ranking hint, not proof of cause; " +
			"unflagged changes may still matter. Helm operation entries rank by category and recency " +
			"and are not raised by this flag. Often faster than ReplicaSet histories or logs " +
			"when issues are empty or routine. Bound with since. For owned Deployments, Services " +
			"and ConfigMaps, pass namespace, kind and name. Custom kinds outside Argo CD, Flux, Rollouts and " +
			"Gateway API appear only with kind or name. Runs of 5+ plain creates are listed " +
			"in `created` as `+<seconds after first>s Kind/name` lines, counted in limit. " +
			"A namespace query (no kind/name) adds clusterScopedChanges: webhook config " +
			"changes that may affect it. Omit namespace for other changes outside it. " +
			"Also includes native Helm " +
			"history as `source: helm` changes (failed upgrades, rollbacks, current revisions). " +
			"If `sourcesErrored` includes helm, treat the result as partial rather than proof " +
			"that no Helm deployment happened. Use get_helm_release include=history,operations " +
			"for the full Helm revision trail. Other edited fields list under `other spec " +
			"changes`; hidden values: `(value hidden)`/`(set)`.",
		Annotations: readOnly,
	}, logToolCall("get_changes", handleGetChanges))

	// --- Audit tool (read-only) ---

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "get_cluster_audit",
		Description: "Use when the agent's decision is 'is this cluster well-configured / " +
			"compliant?': static configuration posture. Returns " +
			"best-practice findings: Security (runAsRoot, privileged containers, dangerous " +
			"capabilities, hostPath/hostNetwork, secret-in-ConfigMap), Reliability (single " +
			"replicas, missing PDB, missing TopologySpread, podHARisk, Service/Ingress " +
			"without matching backends, stuckTerminating, deprecatedAPIVersion), and " +
			"Efficiency (missing resource requests/limits, orphaned ConfigMaps/Secrets, " +
			"stale PVCs/PVs). " +
			"Each finding has remediation guidance. " +
			"Findings are mostly latent risk, but some (expired certificates, dangling " +
			"references) can be live failures; check them before dismissing. A crashing pod " +
			"can have zero findings. Finding severity and the explicit critical/high/medium/low " +
			"summary counts are posture remediation priority; current built-in checks emit high " +
			"or medium. They are not the live-issue severity scale. For 'what's broken right now?' " +
			"use the issues tool. " +
			"Kyverno PolicyReport findings are not included; inspect a resource with get_resource " +
			"or diagnose to see its resourceContext policy rollup. " +
			"Respects user's audit settings (ignored namespaces, disabled checks). Filter " +
			"by namespace, category, or severity. Resources absent from findings should " +
			"not be reported as non-compliant — empty findings for a scope means no " +
			"violations, not a failed check.",
		Annotations: readOnly,
	}, logToolCall("get_cluster_audit", handleGetAudit))

	// --- Upgrade impact tool (read-only) ---

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "get_cluster_upgrade_readiness",
		Description: "Analyze the impact of upgrading the cluster to a target Kubernetes minor " +
			"version (default: the next minor above the current version). Runs the evidenced " +
			"check catalog (reviewed through " + upgradereadiness.ReviewedThrough + "): version " +
			"skew, removed/deprecated API usage (live manifests, Helm sources, API-server " +
			"metrics), node runtime and cgroup evidence, drain feasibility, admission/conversion " +
			"webhook readiness, and release-specific configuration checks. The verdict is not a " +
			"readiness guarantee: checks with status `unknown` had incomplete evidence and may " +
			"hide blockers — report them alongside the verdict, never as passed. `coverage` " +
			"describes what could actually be inspected under the caller's RBAC; " +
			"`coverage.state: no_access` means the scan saw nothing namespaced and no verdict is " +
			"possible. Default output is one row per check; pass check=<id> for that check's " +
			"findings with evidence and remediation (paged — continue with offset plus scan_id " +
			"from the response's scanId). Findings reference exact resources and fields — fix them at the " +
			"source of truth evidence.source names: live objects via patch_resource/apply_resource, " +
			"Helm-sourced findings in the chart/values (patching the live object leaves the stored " +
			"release manifest unfixed), GitOps-managed resources in Git. The first call runs a live " +
			"cluster-wide evidence scan and can take several seconds on large clusters; results " +
			"are briefly cached per caller (observedAt reports the scan time), so follow-up check " +
			"expansions page over the same scan cheaply. Pass refresh=true only after changing " +
			"something, to re-scan instead of reading the cache.",
		Annotations: readOnly,
	}, logToolCall("get_cluster_upgrade_readiness", handleGetUpgradeReadiness))

	// --- Runtime versions of running images (read-only) ---

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "get_runtime_versions",
		Description: "Lists which running workloads use which runtime version, for runtime CVEs " +
			"(PHP, Node, Python, Go, Java, …). Reads the version each running image declares in its " +
			"config (PHP_VERSION etc., set by Docker official images and inherited by images built " +
			"FROM them) for the digest the Pod runs: manifest and config only. Declared, not proof; " +
			"misses runtimes installed from distro packages, so also search Trivy reports for the " +
			"CVE. Pass runtime and fixed_in to rank images below their branch's fix. A status " +
			"other than ok means unknown, not absent.",
		Annotations: readOnly,
	}, logToolCall("get_runtime_versions", handleGetRuntimeVersions))

	// --- Vulnerabilities in deployed images (read-only) ---

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "list_vulnerabilities",
		Description: "Which running images carry known CVEs and which workloads run them, from vulnerability " +
			"scanner reports (Trivy Operator). view=image ranks images; view=fix ranks package upgrades by what they " +
			"clear (target version per ecosystem); view=cve ranks CVEs; view=workload lists containers. Only images a Pod " +
			"or unsuspended CronJob runs count. unscanned: running images with no report yet, unknown not " +
			"clean. coverage.gaps: what wasn't read (kinds) and where. Rows sort most severe first, then kev, then exposed (a " +
			"route from outside the cluster), then exposureUnknown, then most workloads. CVEs carry kev (CISA Known Exploited) " +
			"and epss; unless intel says a feed is ready, a missing entry is unknown.",
		Annotations: readOnly,
	}, logToolCall("list_vulnerabilities", handleListVulnerabilities))

	// --- Helm tools (read-only) ---

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "list_helm_releases",
		Description: "List all Helm releases in the cluster with their status, resource health, " +
			"storage namespace, Flux ownership when detected, lastOperation when Helm history " +
			"indicates a current failed upgrade, rollback-after-failure, rollback, or stuck pending " +
			"operation, and a capped operations trail for failed upgrades, rollbacks, and stuck operations. " +
			"Use this first for Helm deployment debugging; if storageNamespace is present, pass that " +
			"value as namespace to get_helm_release. Follow with get_helm_release include=history,operations " +
			"for the full revision trail. When you can't read Helm's release Secrets, the result is an object: " +
			"its summary says what's unknown, and observed rows come from labels and annotations on " +
			"objects, with no status, and may miss releases.",
		Annotations: readOnly,
	}, logToolCall("list_helm_releases", handleListHelmReleases))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "get_helm_release",
		Description: "Use after identifying a specific native Helm release to inspect owned " +
			"resources, health, current or recovered operation failures, and hook diagnostics. " +
			"The namespace argument is the Helm storage namespace: use `storageNamespace` " +
			"from list_helm_releases when present, otherwise use the release namespace. " +
			"Use include=chart with chart_path for stored defaults/schema (no fetch), include=versions for exact upgrade versions, include=notes for bounded untrusted notes. Request values, history, operations, or " +
			"revision comparisons with `include`; returned values are key-aware redacted and describe the latest revision. " +
			"manage_helm merges deployed values, which may differ after failure; check history/values_diff. " +
			"Without Helm's Secrets it returns {summary, observed}, built from the release's objects.",
		// include=versions contacts the release's chart source, outside the cluster API.
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(true)},
	}, logToolCall("get_helm_release", handleGetHelmRelease))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "get_helm_chart",
		Description: "List a Helm chart's versions in a configured source, newest first, before installing it; " +
			"`latest` is the newest non-prerelease. Pass the repository and chart manage_helm install will use. " +
			"Read live from the source; versions are what it advertises, not a check that one installs. " +
			"For an installed release use get_helm_release include=versions.",
		// Contacts the configured chart source, outside the cluster API.
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolPtr(true)},
	}, logToolCall("get_helm_chart", handleGetHelmChart))

	// --- Packages tool (read-only) ---
	//
	// Higher-level than list_helm_releases: collapses Helm releases,
	// workload labels, CRD registrations, and GitOps declarations
	// (Argo Applications + Flux HelmReleases/Kustomizations) into a
	// unified "what's installed in this cluster" view with source
	// provenance. Each row's `sources` field shows which detection
	// channels voted "this is installed" — H, L, C, A, F — and the
	// MCP response includes sourceLegend so those terse stable codes
	// are interpretable without external docs.
	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "list_packages",
		Description: "Use for a unified inventory of installed packages, versions, and health " +
			"across Helm, workload labels, CRDs, Argo, and Flux. `sources` and the returned " +
			"`sourceLegend` explain why each row exists; inspect `contributors` when sources " +
			"disagree because aggregate health is worst-of while version follows source " +
			"priority. Use this instead of manually merging list_helm_releases and " +
			"list_resources when the question spans package sources; use list_helm_releases " +
			"for Helm-only deployment debugging. Filter by namespace, source, or chart substring. Non-empty " +
			"`sourcesErrored` means results are partial, not proof that missing packages are " +
			"absent. Argo or Flux CRDs simply not installed are not source errors.",
		Annotations: readOnly,
	}, logToolCall("list_packages", handleListPackages))

	// --- Issues (read-only) ---

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "issues",
		Description: "Use for 'what's broken right now?': live state, not posture. Returns " +
			"grouped critical/warning failures in workloads, Jobs/CronJobs, HPAs, " +
			"PVCs, Nodes, NetworkPolicies, references, pod startup, native Helm, False controller conditions, " +
			"expired, not-yet-valid or <24h-to-expiry TLS certs live Ingresses/Gateways serve (kind=Secret). " +
			"Not covered: later expiry and other config posture (get_cluster_audit); an empty " +
			"result doesn't rule out failures outside these detectors. " +
			"Use CEL `filter` for source/taxonomy slices; no source parameter. " +
			"`unchecked_sources`: issues may be missing; don't assume healthy. " +
			"`kinds`/`namespaces` scope the gap. `kind_sync_pending`: loading; retry shortly. " +
			"`diagnostic_context.role` marks roots, rollups, symptoms, or context; " +
			"`related_issues[].count` is the root's affected subset, not the linked issue total. " +
			"Confidence: `high` declared edge, `medium` lead to verify, `low` heuristic. " +
			"`conditional_cleanup` is never the next step: propose it only after the user confirms its `condition`, per `agent_guidance`. " +
			"`incident_parent` is one unambiguous best root; absence may mean competing roots. " +
			"When present, `timing_summary` reconciles timing fields whose scopes differ; otherwise " +
			"read `first_seen` as 'active at least since' and `issue_timing` as timing evidence, " +
			"not a root-cause verdict. Never treat resource age as issue age. " +
			"When `recent_changes` is present, inspect it before concluding the " +
			"issues explain the symptom. Follow `recent_changes_guidance` when present. " +
			"`recent_changes_reason=" + meaningfulchanges.ChangesReasonNoCriticalIssues +
			"` means no critical row, not healthy. The `" +
			meaningfulchanges.ChangesReasonWithAllCreationTimeCriticalIssues +
			"` reason always carries guidance. " +
			"The automatic feed is limited to eligible single-namespace issue queries; use " +
			"get_changes for other scopes. Only a complete, unfiltered creation-time issue " +
			"set evaluates `not_linked_to_returned_issues`; otherwise absence means linkage " +
			"was not evaluated, not that every change is linked. A marked change ranks first " +
			"as a lead to verify, not evidence of cause. " +
			"`application_configuration_change: true` marks an application configuration edit: a ranking hint, not proof " +
			"of cause; unflagged changes may still matter, and inside `correlated_changes` it does not strengthen causality. " +
			"Under `recent_changes_truncated=true` or `recent_changes_history_coverage`, absence " +
			"from the feed is not evidence. Per-issue " +
			"`no_recent_changes.window_seconds` is the observed window with no tracked change; " +
			"treat it as evidence against, not disproof of, that cause. Secret values and " +
			"external dependencies may still have changed. If " +
			"neither `correlated_changes` nor `no_recent_changes` is present, correlation is " +
			"unknown. `correlated_changes` covers tracked edits on the issue subject, its " +
			"directly referenced ConfigMaps/Secrets, and a rejecting quota/LimitRange/webhook; " +
			"`correlated_changes_incomplete`: older ones were not read. " +
			"Use get_events for raw events, diagnose for workloads " +
			"or GitOps, get_resource for other kinds, and get_neighborhood across resources. " +
			"`group=" + issues.NativeHelmGroup + "` routes to get_helm_release; " +
			"`group=helm.toolkit.fluxcd.io` routes to diagnose. Scope app triage to a namespace; omit it " +
			"when the root may be cluster-scoped or elsewhere.",
		Annotations: readOnly,
	}, logToolCall("issues", handleIssuesTool))

	// --- Search (read-only) ---

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "search",
		Description: "Find resources by content/term match when you do not know which object " +
			"contains a string, config key, env ref, image, label/annotation value, " +
			"ConfigMap data, CRD field, or status message. Tokens are AND'd. " +
			"Secret content is intentionally not indexed — Secret names match by " +
			"metadata, but data values won't appear in snippets to avoid leaking " +
			"secret material through search results. " +
			"Examples: `readinessProbe user-service`, `image:flagd`, `kind:Pod label:app=cart error`. " +
			"An IP or ip:port from a log matches only that whole address; site ip:<role> marks a Pod, Service or Node " +
			"holding it (podIP, hostNetworkPod, clusterIP, nodeInternalIP...; exitedPodIP is a finished pod's old IP, " +
			"possibly reused); other sites only mention it. " +
			"Use the namespace parameter for structured namespace scoping. Modifiers such as " +
			"kind:Pod, ns:foo, label:app=bar, and image:redis narrow a " +
			"term match; modifier-only queries are enumeration, so use list_resources when " +
			"you already know the kind/namespace. Returns ranked hits with snippets and " +
			"summaryContext. managedBy is the controller or manager to inspect next. It is a lead, not an edit target and not necessarily " +
			"the only manager (omitted can qualify it): read get_resource resourceContext.manager before choosing where to edit, and " +
			"never infer unmanaged from its absence. Covers what you can list and Radar collects; big CRDs need kind:. Trivy reports match by " +
			"CVE ID, package or SBOM component. coverage.status=partial: absence unproven, see coverageHint. " +
			"crossplanePause: requested=exact annotation true; acknowledged=that plus stored Synced=False/ReconcilePaused. Neither state establishes readiness, and absence does not rule out other pause mechanisms.",
		Annotations: readOnly,
	}, logToolCall("search", handleSearch))

	// --- RBAC reverse-lookup (read-only) ---

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "get_subject_permissions",
		Description: "Use without verb/resource to inspect effective RBAC, granting bindings, " +
			"flat rules, and, for ServiceAccounts, Pods running under it (`usedByPods`). " +
			"`usedByPods` is best-effort and omitted when unavailable; absence is not proof " +
			"no Pod uses the ServiceAccount. For ServiceAccount subjects, effective permissions " +
			"include implicit-group grants such as `system:authenticated` and " +
			"`system:serviceaccounts`; `inheritedFromGroup` identifies those bindings, while " +
			"`flatRules` merges them without provenance. User and Group subjects include only " +
			"bindings that name them directly. Supply both verb and resource for a focused " +
			"ServiceAccount authorizer " +
			"check. In that mode, `resource_namespace` defaults to the ServiceAccount " +
			"namespace; set it to an empty string for cluster-scoped or cluster-wide access. " +
			"The caller must be allowed to create SubjectAccessReviews. Radar never retries " +
			"with a privileged identity, so authorization errors are explicit. Identify the " +
			"subject with `kind` (ServiceAccount, User, or Group) and `name`. For " +
			"ServiceAccounts `name` is the bare object name (`cleanup-controller`) with " +
			"`namespace` set — not a qualified form like `system:serviceaccount:ns:sa`. For " +
			"Users and Groups `name` is the opaque identity verbatim, which may contain " +
			"colons or spaces (`system:authenticated`), and `namespace` is omitted.",
		Annotations: readOnly,
	}, logToolCall("get_subject_permissions", handleGetSubjectPermissions))

	// --- Prometheus tools (read-only) ---

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "query_prometheus",
		Description: "Use when the question needs metric values or history: CPU/memory over time, " +
			"request rates, error ratios, saturation, restarts trend, 'was there a spike?'. Executes " +
			"PromQL against the cluster's Prometheus (auto-discovered or configured in Radar; also " +
			"works with PromQL-compatible backends: Thanos, VictoriaMetrics, Mimir, OpenObserve). " +
			"type=instant returns current values; type=range returns time series for a window " +
			"(since=1h default). For top-N snapshots prefer top_resources; for metric/label " +
			"name discovery use discover_metrics first — do not guess metric names. " +
			"For cluster or namespace spend use get_cost rather than hand-writing cost queries — " +
			"it handles currency, idle attribution, and the Kubecost vs OpenCost source split. " +
			"Empty results include a bounded list of related active metric names when a metric family can be inferred. " +
			"High-cardinality queries must be wrapped in topk(5, ...): oversized results return a " +
			"summary with a suggested rewrite instead of data. " +
			"OpenObserve is cluster-scoped; elsewhere filter by cluster label.",
		Annotations: readOnly,
	}, logToolCall("query_prometheus", handleQueryPrometheus))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "discover_metrics",
		Description: "Use before query_prometheus when unsure of exact metric or label names. " +
			"Lists metric names matching a selector (match={__name__=~\"node_cpu.*\"}) with their " +
			"type (counter vs gauge — counters need rate()) and help text, or values of one label " +
			"(label=namespace). Returns up to limit values from the last hour of active series; " +
			"truncated=true means narrow the match. Never answer about metric values from this " +
			"tool — names prove existence, not magnitude.",
		Annotations: readOnly,
	}, logToolCall("discover_metrics", handleDiscoverMetrics))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "get_prometheus_rules",
		Description: "List Prometheus alerting and recording rules with their PromQL definitions, " +
			"state (firing/pending/inactive), labels, annotations, and active alert instances. " +
			"When investigating a firing alert, fetch its rule definition here first, then " +
			"run its query with query_prometheus to see the actual values. state=firing shows " +
			"everything currently alerting. Filters are substring matches; results cap at limit " +
			"(default 50) with truncated=true — narrow rather than paging.",
		Annotations: readOnly,
	}, logToolCall("get_prometheus_rules", handleGetPrometheusRules))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name:        "get_cost",
		InputSchema: costInputSchema(),
		Description: "Read estimated Kubernetes costs from OpenCost or Kubecost. Choose summary, workloads (needs namespace; add kind+name for one workload), nodes, or trend. Use get_rightsizing for request recommendations and top_resources for usage. Check availability, scope, and cost basis before reporting totals.",
		Annotations: readOnly,
	}, logToolCall("get_cost", handleGetCost))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name:        "get_rightsizing",
		InputSchema: rightsizingInputSchema(),
		Description: "Recommend CPU/memory requests for Deployments, StatefulSets, and DaemonSets using a 7-day Prometheus lookback. scope=workload is cheap and precise; namespace/cluster scans run in the background for up to 3 minutes. Follow nextCall while scanStatus=running. Results are retained up to 15 minutes; use refresh=true after changes. Scans rank safety risks and increases before reductions. Scan once, then inspect workloads. Check confidence, missing evidence, and manual-review reasons. Request reductions do not directly imply bill savings.",
		Annotations: readOnly,
	}, logToolCall("get_rightsizing", handleGetRightsizing))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "get_workload_logs",
		Description: "Get aggregated logs from all pods of a workload (Deployment, StatefulSet, " +
			"DaemonSet, Argo Rollout, Job, or Argo Workflow). Logs are collected from all matching pods concurrently, then " +
			"server-side filtered to errors, panics, stack traces, and warnings (when capped at 50 lines per stream, " +
			"prioritizes higher-severity lines and marks omitted ranges) and deduplicated. When grep is set, it replaces " +
			"diagnostic filtering with capped, deduplicated regex matches. " +
			"More useful than get_pod_logs when you need logs across all replicas of a workload. " +
			"If the target is a config value, feature flag, CRD field, env ref, or YAML/spec " +
			"content, use search rather than logs.",
		Annotations: readOnly,
	}, logToolCall("get_workload_logs", handleGetWorkloadLogs))

	addToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name:        "wait_for",
		Description: "Wait until a change takes effect, like kubectl rollout status and kubectl wait; use it after a fix instead of sleeping and re-reading. condition: rollout (default for Deployment, StatefulSet, DaemonSet, Argo Rollout), complete (default for Job), ready (default for Pod), deleted, a status condition type that must be True (Type=Status for another value), or jsonpath={.status.field}=value. Target one object by name, every match of label_selector, or all of the kind in the namespace. After a push, pass image so the previous version's finished rollout doesn't count as met. One call waits at most 45s and returns state: met; waiting (not yet: call again, passing back uid if one was returned, until your own time limit); blocked (stalled on the problem in blockers; it may clear, but usually needs a fix); failed (Job failed or Pod finished). Not a timer: to let time pass, run the check that needs it.",
		Annotations: readOnly,
	}, logToolCall("wait_for", handleWaitFor))

	// --- Write tools (workload, cronjob, gitops, apply, patch, node) ---
	// Registered on the full and Apply servers. The read-only mount omits them so a
	// read-only investigation can't even discover a mutating tool — server-side
	// enforcement that doesn't depend on the agent CLI's own tool allowlisting.
	if !includeWrites {
		return
	}

	addActionToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name:        "collect_application_evidence",
		Description: "Read RabbitMQ alarms/resource values, NATS JetStream observations or Vault node state from one Pod. Requires operator approval and Pod-read/port-forward permissions; opens a temporary port-forward. Local only. Unavailable evidence is not a health verdict.",
		InputSchema: applicationEvidenceInputSchema(),
		Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(false)},
	}, singleMCPActionBinding(resourceactions.ActionApplicationEvidence), logToolCall("collect_application_evidence", handleRuntimeEvidence))

	if k8s.HelmWriteAvailable(authEnabled.Load()) {
		addActionToolWithRegistry(paramRegistry, server, &mcp.Tool{
			Name:        "manage_helm",
			Description: "Install/upgrade/rollback/uninstall native Helm as the caller. Install needs an exact version (get_helm_chart lists them) and configured source; refuses existing history. Upgrade can reuse a complete stored chart without a source; version omission requires latest/deployed agreement. Other upgrades need a confirmed configured source. dry_run previews upgrades (identical merge rules) and rollbacks (live takeover/retention checks; rollback claims existing objects unchecked); expected_revision checks for stale edits, not an atomic lock. Upgrade merges last deployed overrides (latest failed/superseded if none deployed). Latest get_helm_release values may differ: inspect history/values_diff after failure. Maps merge, lists replace; hidden-credential container replacement is refused unless replace_values=true replaces ALL overrides. Change GitOps dependencies in git. Uninstall without confirm previews resources; return the reviewed token to delete. Coordinate writers: Helm has no atomic revision-conditioned uninstall. Hooks may run; operations take minutes and can outlive client timeouts. Inspect get_helm_release before retrying; use wait_for for readiness. Never pass literal credentials.",
			Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(true), OpenWorldHint: boolPtr(true)},
		}, manageHelmActionBinding(), logToolCall("manage_helm", handleManageHelm))
	}

	addActionToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "manage_workload",
		Description: "Perform operations on a Kubernetes workload (Deployment, StatefulSet, DaemonSet, or Argo Rollout). " +
			"Supported actions: 'restart' requests Pod replacement (OnDelete or partitions may keep Pods), 'scale' changes the replica count " +
			"(requires 'replicas' parameter; scaling a StatefulSet down also deletes the removed pods' PVCs when its " +
			"persistentVolumeClaimRetentionPolicy.whenScaled is Delete, so check it with get_resource first), 'rollback' reverts to a previous revision " +
			"(requires 'revision'; enumerate valid numbers with get_resource include=revisions), " +
			"'pause' holds a Deployment's rollouts until 'resume' (Deployments only; rollback is refused while paused). " +
			"Use list_resources or get_cluster_overview first to identify the target. " +
			"Roll back a native Helm release's workload as the release (manage_helm rollback where available); a workload rollback leaves Helm's record stale. " +
			"On a Rollout, 'rollback' rewrites the pod template and so starts a new rollout that re-runs every " +
			"canary step, pause, and analysis — to revert traffic now use manage_rollout abort, or follow the " +
			"rollback with manage_rollout promote-full.",
		InputSchema: manageWorkloadInputSchema(),
		Annotations: writeTool,
	}, manageWorkloadActionBinding(), logToolCall("manage_workload", handleManageWorkload))

	addActionToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "manage_rollout",
		Description: "Drive an Argo Rollout's progressive delivery (the verbs with no Deployment equivalent). " +
			"'abort' reverts traffic to the last stable version at once without touching spec, and stays " +
			"aborted until retried — the incident-response verb; " +
			"'retry' clears an abort; 'promote' clears the current pause to advance one step; " +
			"'promote-full' skips all remaining steps, pauses, and analysis (emergency hotfix) — straight after a " +
			"rollback it may report that the Argo Rollouts controller has not caught up, which is safe to retry; " +
			"'skip-step' advances exactly one canary step (canary only). " +
			"For rollback, restart, or scale use manage_workload with kind=rollout. " +
			"A Rollout paused on InconclusiveAnalysisRun names its AnalysisRun in " +
			"status.canary/blueGreen — get_resource kind=AnalysisRun for the deciding metric before choosing a verb.",
		Annotations: writeTool,
	}, manageRolloutActionBinding(), logToolCall("manage_rollout", handleManageRollout))

	addActionToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "manage_cronjob",
		Description: "Operate on a Kubernetes CronJob: " +
			"'trigger' runs a Job now from the CronJob's template (job_name optional), to check a fix without waiting for the schedule when an extra run is safe; " +
			"'suspend' pauses the schedule (no new Jobs are created); " +
			"'resume' re-enables a suspended schedule.",
		Annotations: writeTool,
	}, manageCronJobActionBinding(), logToolCall("manage_cronjob", handleManageCronJob))

	addActionToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "manage_gitops",
		Description: "Perform operations on GitOps resources (Argo CD or Flux). " +
			"For Argo CD: actions are 'sync' (trigger deployment), 'refresh', 'terminate', 'rollback', " +
			"'suspend' (disable auto-sync), 'resume' (re-enable auto-sync). Resource kind is always Application. " +
			"For Flux: actions are 'reconcile' (trigger sync), 'sync-with-source', 'suspend', 'resume'. " +
			"Requires 'kind' parameter (kustomization, helmrelease, gitrepository, etc.).",
		Annotations: writeTool,
	}, manageGitOpsActionBinding(), logToolCall("manage_gitops", handleManageGitOps))

	addActionToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name:        "manage_sveltos",
		Description: "Pause or resume a Sveltos Profile or ClusterProfile. Resume can remove deployed resources. Preview first with dry_run=true, then pass previewDigest as preview_digest to resume.",
		Annotations: writeTool,
	}, manageSveltosActionBinding(), logToolCall("manage_sveltos", handleManageSveltos))

	addActionToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "apply_resource",
		Description: "Create or update Kubernetes resources from YAML. Separate documents with '---'. " +
			"Default 'apply' uses server-side apply (FieldManager=radar) and reports ownership conflicts. " +
			"Use force=true only to take ownership from other managers (Helm, Flux, GitOps controllers, kubectl). " +
			"Mode 'create' fails if the object exists. Check each document's status after partial failure. " +
			"Use dry_run to preview without saving. Previews show up to 12 changes and set previewDiff.truncated if more exist. " +
			"Secret values are hidden. By default, writes return compact state, submitted-vs-live spec differences, " +
			"workload rollout/pod status and related issues. Set verify=false for a terse result.",
		Annotations: writeTool,
	}, singleMCPActionBinding(resourceactions.ActionResourceApply), logToolCall("apply_resource", handleApplyResource))

	addActionToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "patch_resource",
		Description: "Patch one existing Kubernetes resource. Prefer this over apply_resource for precise field or list edits " +
			"without rewriting a manifest or taking broad field ownership. " +
			"Use patch_type=json (default) for an RFC 6902 array, merge for a JSON Merge Patch object, " +
			"or strategic for name-keyed list edits on built-in kinds only. " +
			"Returns compact state and JSON Patch field checks. Secret values are hidden. " +
			"Use dry_run to preview up to 12 changes without saving. More changes set previewDiff.truncated. " +
			"Set verify=false for a terse result.",
		Annotations: writeTool,
	}, singleMCPActionBinding(resourceactions.ActionResourcePatch), logToolCall("patch_resource", handlePatchResource))

	addActionToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "delete_resource",
		Description: "Delete one Kubernetes object as the caller, in two calls: the first returns a server dry-run preview and, " +
			"when the ownership preview resolves the object, a confirm token; after reviewing it, call again with dry_run=false " +
			"and that token. The token is bound to you, the context and the previewed object (UID, spec, finalizers, policy) and " +
			"fails if any changed. The preview's dependents (observed owner references, possible dependents) and GitOps " +
			"finalizer cleanup are advisory and may be incomplete: they cover only what Radar observes and you can read, so " +
			"check their coverage. Deleting a " +
			"Namespace or CRD removes all its contents or instances, even with orphan. Propagation defaults to background " +
			"unless GC finalizers record a policy. Radar never edits finalizers, so an accepted deletion can stay pending: " +
			"inspect what blocks it before removing a finalizer with patch_resource.",
		Annotations: writeTool,
	}, singleMCPActionBinding(resourceactions.ActionResourceDelete), logToolCall("delete_resource", handleDeleteResource))

	addActionToolWithRegistry(paramRegistry, server, &mcp.Tool{
		Name: "manage_node",
		Description: "Cordon, uncordon or drain a node. A drain waits until evicted pods are gone; with wait_for_deletion=false " +
			"it returns outcome started once evictions are accepted, unless the drain is incomplete. Outcome incomplete (status " +
			"partial) means an eviction failed, a pod blocks the drain, or evicted pods are still there; unconfirmed (status " +
			"partial) means their deletion could not be verified. skippedPods with expectedSkip=true were left in place by " +
			"design. A complete drain does not mean the node is safe to shut down.",
		Annotations: writeTool,
	}, manageNodeActionBinding(), logToolCall("manage_node", handleManageNode))

	if includeExec && httpToolsEnabled.Load() && k8s.IsInCluster() {
		registerHTTPTools(server, paramRegistry, &mcp.ToolAnnotations{DestructiveHint: boolPtr(true), OpenWorldHint: boolPtr(true)})
	}
	// Tools that run commands in the cluster: opt-in (--mcp-exec-tools).
	if includeExec && execToolsEnabled.Load() {
		registerExecTools(server, paramRegistry, &mcp.ToolAnnotations{
			DestructiveHint: boolPtr(true),
			OpenWorldHint:   boolPtr(true),
		})
	}
}

// Tool input types

type topResourcesInput struct {
	Kind      string  `json:"kind,omitempty" jsonschema:"pods (default), workloads, nodes"`
	Namespace string  `json:"namespace,omitempty" jsonschema:"Required for workload or restricted users. Ignored for nodes."`
	Workload  *string `json:"workload,omitempty" jsonschema:"Pod mode only. Compare replicas by Kind/name, e.g. Deployment/checkout."`
	Sort      string  `json:"sort,omitempty" jsonschema:"cpu (default) or memory; nodes also cpu_requested, memory_requested, cpu_limits, memory_limits"`
	Limit     int     `json:"limit,omitempty" jsonschema:"rows (default 20, max 100)"`
}

type listResourcesInput struct {
	Kind          string `json:"kind" jsonschema:"resource kind to list for a broad sweep, e.g. pods/po, deployments/deploy, services/svc, configmaps/cm. Prefer this before get_resource when comparing many same-kind objects."`
	Group         string `json:"group,omitempty" jsonschema:"API group when the kind is ambiguous (e.g. serving.knative.dev for Knative Service vs core Service)"`
	Namespace     string `json:"namespace,omitempty" jsonschema:"filter to a specific namespace for app-scoped triage"`
	LabelSelector string `json:"label_selector,omitempty" jsonschema:"Kubernetes label selector (e.g. app=api, tier in (web,api))"`
	IncludeLabels bool   `json:"include_labels,omitempty" jsonschema:"include metadata.labels on each row (default false)"`
	Context       string `json:"context,omitempty" jsonschema:"per-row context: 'basic' (default) attaches health, issueCount, crossplanePause and managedBy. 'none' returns bare rows"`
}

type getResourceInput struct {
	Kind         string `json:"kind" jsonschema:"resource kind, e.g. pod, deployment, service"`
	Group        string `json:"group,omitempty" jsonschema:"API group when the kind is ambiguous (e.g. cluster.x-k8s.io for CAPI Cluster vs CNPG Cluster)"`
	Namespace    string `json:"namespace,omitempty" jsonschema:"namespace for namespaced kinds. Leave empty for cluster-scoped kinds (Node, ClusterRole, ClusterRoleBinding, IngressClass, PriorityClass, StorageClass, etc.)."`
	Name         string `json:"name" jsonschema:"resource name"`
	Include      string `json:"include,omitempty" jsonschema:"comma-separated: events, metrics, changes, revisions, issues, scheduling-blocker (local issues with verified blocker membership), drain-plan, identity (observed uid + resourceVersion), source (repo/commit, GitOps rev), gpu (DCGM readings for GPU Pods/workloads/Nodes; check gpu.status), gpu-advisory (GPU compute-quiet, if on). Before manage_workload rollback, get revisions for Deployment/StatefulSet/DaemonSet/Rollout; isStable is the Rollout abort target. issues adds up to 3 relatedIssues; pod/template differences in them are context, not proof of admission mutation. drain-plan (Node only) is a read-only estimate for a drain with force, DaemonSets ignored and emptyDir data deleted (see its options), not eviction history; a default manage_node drain doesn't force, so unmanaged pods it lists as evicted would stay behind and leave that drain incomplete. Independent of context. Logs: get_pod_logs, get_workload_logs or diagnose."`
	Relationship string `json:"relationship,omitempty" jsonschema:"a field a partial-preview warning named, e.g. dependents: returns up to 200 of it"`
	Context      string `json:"context,omitempty" jsonschema:"resourceContext tier: 'basic' (default; attaches relationships and available resource-specific summaries) or 'none' (bare minified resource, wrapped as {resource, ...} when warnings note Pod/template divergence or staleEnv lists env holding a pre-write Secret/ConfigMap value). For full diagnostic tier with logs + events bundled, use the diagnose tool for supported kinds."`

	sveltosDiagnostic bool
}

type topologyInput struct {
	Namespace      string `json:"namespace,omitempty" jsonschema:"filter to a specific namespace (recommended unless you need cross-namespace topology)"`
	View           string `json:"view,omitempty" jsonschema:"resources (default) or architecture (grouped services + routes/inferred/15m traffic)"`
	Format         string `json:"format,omitempty" jsonschema:"graph (default) or summary (text chains, or domain/connection JSON for architecture)"`
	IncludeTraffic *bool  `json:"include_traffic,omitempty" jsonschema:"for view=architecture, include passive live traffic enrichment (default true)"`
}

type eventsInput struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"filter to a specific namespace"`
	Limit     int    `json:"limit,omitempty" jsonschema:"max 100, default 20"`
	Kind      string `json:"kind,omitempty" jsonschema:"filter to events involving this resource kind (e.g. Pod, Deployment)"`
	Name      string `json:"name,omitempty" jsonschema:"filter to events involving this resource name"`
	Type      string `json:"type,omitempty" jsonschema:"event type filter: all (default, warnings sorted first), Warning (only warnings), or Normal (only lifecycle events like Scheduled/Pulled/Started)"`
}

type getChangesInput struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"filter to a specific namespace"`
	Kind      string `json:"kind,omitempty" jsonschema:"filter to a resource kind (e.g. Deployment, Pod)"`
	Name      string `json:"name,omitempty" jsonschema:"filter to a specific resource name"`
	Since     string `json:"since,omitempty" jsonschema:"duration to look back, e.g. 1h, 24h, 7d, 14d (default 1h)"`
	Limit     int    `json:"limit,omitempty" jsonschema:"max changes to return (default 20, max 50)"`
}

type podLogsInput struct {
	Namespace string `json:"namespace" jsonschema:"pod namespace"`
	Name      string `json:"name" jsonschema:"pod name"`
	Container string `json:"container,omitempty" jsonschema:"container name; optional for single-container pods, specify for multi-container pods"`
	TailLines int    `json:"tail_lines,omitempty" jsonschema:"number of lines to fetch from the end (default 200)"`
	Grep      string `json:"grep,omitempty" jsonschema:"optional Go RE2 regex (no lookahead/lookbehind like (?!...)); when set, only matching lines are returned, like kubectl logs | grep PATTERN; when omitted, lines are auto-filtered for diagnostic relevance"`
	Since     string `json:"since,omitempty" jsonschema:"only return logs newer than this duration (e.g. 30s, 10m, 1h), like kubectl logs --since"`
	Previous  bool   `json:"previous,omitempty" jsonschema:"return logs from the previous terminated container instance (e.g. for CrashLoopBackOff diagnosis), like kubectl logs -p"`
}

type searchInput struct {
	Query     string `json:"query" jsonschema:"search query for unknown resources or broad content scans. Free tokens AND'd. Matches identity plus searchable object content. Examples: adServiceFailure, kind:NetworkChaos delay, kind:ConfigMap flagd, image:flagd, 10.244.1.7:6379 (IP lookup). Modifiers: kind:Pod, kind:NetworkChaos, ns:foo, label:k=v, image:redis"`
	Namespace string `json:"namespace,omitempty" jsonschema:"optional namespace scope, as an inline ns: modifier; overrides inline ones. Skips cluster-scoped kinds unless kind: names one"`
	Limit     int    `json:"limit,omitempty" jsonschema:"max hits returned (default 50, max 500)"`
	Include   string `json:"include,omitempty" jsonschema:"per-hit detail: summary (default), raw, or none"`
	Filter    string `json:"filter,omitempty" jsonschema:"CEL boolean predicate. Bindings: object (sanitized; no Secret data), kind, apiVersion, metadata, spec, status, labels, annotations, report (Trivy findings; the binding matches one finding). Guard fields with has(spec.sources); check map keys with '\"app\" in labels'. Example, Deployments with zero or unreported ready replicas: 'kind == \"Deployment\" && (!has(status.readyReplicas) || status.readyReplicas == 0)'"`
	Context   string `json:"context,omitempty" jsonschema:"per-hit context: 'basic' (default) attaches health, issueCount, crossplanePause and managedBy. 'none' returns bare hits"`
}

type issuesInput struct {
	View      string `json:"view,omitempty" jsonschema:"blockers groups workloads sharing a verified scheduling blocker before limiting results"`
	Blocker   string `json:"blocker,omitempty" jsonschema:"with view=blockers, return workload issues for this blocker ID"`
	After     string `json:"after,omitempty" jsonschema:"with blocker, continue after this workload issue ID"`
	Namespace string `json:"namespace,omitempty" jsonschema:"filter to one namespace"`
	Severity  string `json:"severity,omitempty" jsonschema:"comma-separated: critical,warning"`
	Kind      string `json:"kind,omitempty" jsonschema:"comma-separated kind filter (e.g. Deployment,Pod)"`
	Limit     int    `json:"limit,omitempty" jsonschema:"max issues returned (default 200, max 1000)"`
	Filter    string `json:"filter,omitempty" jsonschema:"optional CEL boolean expression run against each composed Issue. Bindings: severity (critical|warning), category (e.g. crashloop, image_pull_failed, missing_config_ref, gitops_sync_failed), category_group (startup|runtime|scheduling|configuration|networking|storage|scaling|security|control_plane; a taxonomy, not issue_timing), source (problem=built-in Radar detector, missing_ref=dangling by-name reference, scheduling=pod startup blocker, condition=False controller/CRD condition), kind, group, ns (the namespace; namespace is reserved in CEL), name, reason, message, cause, action, remediation_kind, remediation_target, count (int, affected resources besides the subject; 0 if only the subject), grouping_scope (workload|service|node|…), restart_count (int), last_terminated_reason, operation_retry_count (int, GitOps operation retries, not restarts), stuck (bool), issue_timing (timing evidence, not a root-cause verdict: 'started_at_resource_creation' or 'started_after_resource_was_healthy'; empty = unknown), issue_timing_basis ('condition' | 'owner_condition' | 'pod_creation' | 'deletion' | 'phase' | 'spec'), first_seen, onset_unknown, onset_coverage_unknown, resource_created_at, last_seen. Times are unix seconds; compare with int(timestamp(\"...\")). first_seen is the earliest evidence-backed time the issue was active: read it as 'active at least since' (it may be Radar's first observation); it is 0 when unknown. Require first_seen != 0 for any age filter. When the whole row must have exact timing, also require onset_coverage_unknown == 0; onset_unknown alone does not exclude partially dated groups. The owner_condition, pod_creation and spec issue_timing_basis values need not share first_seen's anchor. resource_created_at is resource age, never onset; never subtract resource_created_at from first_seen to infer a healthy duration. last_seen is not an age signal (usually the latest compose time). onset_coverage appears in results only when at least one contributing signal has unknown timing. Examples: 'issue_timing == \"started_after_resource_was_healthy\"', 'first_seen != 0 && onset_coverage_unknown == 0 && first_seen < int(timestamp(\"2026-05-01T00:00:00Z\"))'"`
}

// Tool handlers

func handleTopResources(ctx context.Context, _ *mcp.CallToolRequest, input topResourcesInput) (*mcp.CallToolResult, any, error) {
	opts := k8s.NormalizeTopMetricsOptions(k8s.TopMetricsOptions{
		Kind:      input.Kind,
		Namespace: input.Namespace,
		Sort:      input.Sort,
		Limit:     input.Limit,
	})
	if input.Workload != nil && (opts.Kind != k8s.TopMetricsKindPods || strings.TrimSpace(opts.Namespace) == "") {
		return nil, nil, fmt.Errorf("workload requires kind=pods and an explicit namespace")
	}
	switch opts.Kind {
	case k8s.TopMetricsKindPods, k8s.TopMetricsKindWorkloads:
		if sortBy := strings.ToLower(strings.TrimSpace(input.Sort)); sortBy != "" && sortBy != k8s.TopMetricsSortCPU && sortBy != k8s.TopMetricsSortMemory {
			return nil, nil, fmt.Errorf("unknown sort %q for %s (want cpu or memory; the requested and limits sorts are for nodes)", input.Sort, opts.Kind)
		}
	case k8s.TopMetricsKindNodes:
		if !canReadClusterScopedKind(ctx, "nodes", "", "list") {
			return toJSONResult(k8s.TopMetricsResponse{
				Kind:   opts.Kind,
				Sort:   opts.Sort,
				Reason: "no access to nodes (cluster-scoped resource requires explicit RBAC)",
			})
		}
		answer, err := handleTopNodes(ctx, input)
		if err != nil {
			return nil, nil, err
		}
		return toJSONResult(answer)
	default:
		return nil, nil, fmt.Errorf("unknown kind %q (want pods, workloads, or nodes)", input.Kind)
	}

	if opts.Kind != k8s.TopMetricsKindNodes {
		if opts.Namespace != "" {
			if !checkNamespaceAccess(ctx, opts.Namespace) {
				return toJSONResult(k8s.TopMetricsResponse{
					Kind:      opts.Kind,
					Sort:      opts.Sort,
					Namespace: opts.Namespace,
					Reason:    "no access to namespace",
				})
			}
		} else if filterNamespacesForUser(ctx, nil) != nil {
			return nil, nil, fmt.Errorf("namespace is required when access is namespace-restricted")
		}
	}

	conn := k8s.BoundOrCurrent(ctx)
	if input.Workload != nil {
		kind, name, ok := strings.Cut(*input.Workload, "/")
		kind = k8s.CanonicalWorkloadKind(kind)
		group, resource, supported := server.WorkloadSourceTarget(kind, "")
		if !ok || !supported || len(validation.IsDNS1123Subdomain(name)) != 0 {
			return nil, nil, fmt.Errorf("workload must be Kind/name, e.g. Deployment/checkout, with namespace passed separately. Supported kinds are Deployment, StatefulSet, DaemonSet, ReplicaSet, Job, CronJob, Rollout and Workflow")
		}
		if !namespaceWithinPin(ctx, opts.Namespace) {
			return nil, nil, fmt.Errorf("namespace %q is outside Radar's namespace scope", opts.Namespace)
		}
		cache := conn.ResourceCache()
		if cache == nil {
			return nil, nil, errNotConnected()
		}
		if allowed, checked := canReadInNamespaceDecision(ctx, group, resource, opts.Namespace, "get"); !allowed {
			return nil, nil, resourcePermissionError(ctx, checked, "get", group, resource, opts.Namespace)
		}
		if allowed, checked := canReadInNamespaceDecision(ctx, "", "pods", opts.Namespace, "list"); !allowed {
			return nil, nil, resourcePermissionError(ctx, checked, "list", "", "pods", opts.Namespace)
		}
		scope, err := k8s.TopPodsForWorkload(ctx, cache, opts.Namespace, k8s.TopOwnerInfo{Kind: kind, Group: group, Name: name})
		if err != nil {
			return nil, nil, workloadSelectorMCPError(ctx, err, kind, opts.Namespace, name)
		}
		opts.PodScope = scope
		return toJSONResult(compactWorkloadPods(k8s.BuildTopMetrics(conn, opts), scope, opts.Limit))
	}
	resp := k8s.BuildTopMetrics(conn, opts)
	// Two narrowHint conditions can fire together:
	//   1. rows ranked below the limit
	//   2. resources skipped before ranking because they lack metrics
	var hints []string
	if hint := topResourcesLimitHint(resp.OmittedByLimit, opts.Limit, opts.Namespace == "" && !k8s.ForceNamespaceScope); hint != "" {
		hints = append(hints, hint)
	}
	if resp.SkippedNoMetrics > 0 && opts.Kind == k8s.TopMetricsKindWorkloads {
		hints = append(hints, fmt.Sprintf("workloads omitted without any Pod metrics: %d", resp.SkippedNoMetrics))
	} else if resp.SkippedNoMetrics > 0 {
		hints = append(hints, fmt.Sprintf(
			"%d %s skipped (no metrics samples)",
			resp.SkippedNoMetrics, opts.Kind,
		))
	}
	return toJSONResult(compactTopResources(resp, strings.Join(hints, "; ")))
}

func topResourcesLimitHint(omitted, limit int, canNarrow bool) string {
	if omitted <= 0 {
		return ""
	}
	hint := fmt.Sprintf("lowest-ranked rows omitted by limit: %d", omitted)
	if limit < k8s.MaxTopMetricsLimit {
		hint += fmt.Sprintf("; raise limit up to %d", k8s.MaxTopMetricsLimit)
	}
	if canNarrow && limit+omitted > k8s.MaxTopMetricsLimit {
		hint += "; set namespace to rank one namespace"
	}
	return hint
}

func handleListResources(ctx context.Context, req *mcp.CallToolRequest, input listResourcesInput) (*mcp.CallToolResult, any, error) {
	opts, err := parseListOptions(input)
	if err != nil {
		return nil, nil, err
	}
	conn := k8s.BoundOrCurrent(ctx)
	started := currentReadCache(conn)
	kind := resourceKindName(strings.ToLower(input.Kind), input.Group)
	group := input.Group
	refreshDiscoveryForKind(conn, kind, group)
	var requested []string
	if input.Namespace != "" {
		requested = []string{input.Namespace}
	}
	clusterScoped, gvrGroup, gvrResource := conn.Discovery().ClassifyKindScope(kind, group)
	if clusterScoped {
		granted, checked := canReadClusterScopedKindDecision(ctx, kind, group, "list")
		if !granted {
			return nil, nil, resourcePermissionError(ctx, checked, "list", gvrGroup, gvrResource, "")
		}
	}
	var target readTarget
	var gaps gapSet
	if !clusterScoped {
		var err error
		if target, err = resolveReadTargetFrom(ctx, started, requested); err != nil {
			return nil, nil, err
		}
	}
	readable := target.namespaces
	if exactGroup, resource := k8s.ExactNamespaceAccessResource(k8s.BoundOrCurrent(ctx).Discovery(), kind, group); resource != "" && !clusterScoped {
		var secretGaps gapSet
		var err error
		if readable, secretGaps, err = narrowByExactAccess(ctx, readable, exactGroup, resource, "list"); err != nil {
			return nil, nil, withListCoverage(ctx, err, kind, target, clusterScoped)
		}
		gaps.merge(secretGaps)
	}
	if liveSecretRead(ctx, kind, group) && !clusterScoped {
		return listSecretsLive(ctx, conn, started, target, readable, gaps, opts)
	}
	cache, plan, err := planResourceInventory(ctx, kind, group, readable, target.explicit)
	if err == nil && cache != started {
		err = errConnectionChanged()
	}
	if err != nil {
		// A read narrowed to what Radar collects reports that scope even when
		// none of it could be read.
		if plan != nil && len(plan.collected) > 0 && !clusterScoped {
			target = target.narrowedToCollection(plan)
		}
		// Secrets withheld from the caller are part of why nothing was read.
		if !gaps.empty() && gaps.absorb(err, readable) {
			err = gaps.failure()
		}
		return nil, nil, withListCoverage(ctx, err, kind, target, clusterScoped)
	}

	// When a group is specified, route to the dynamic cache so CRDs whose
	// plural collides with a core kind (e.g. Knative serving.knative.dev/Service
	// vs corev1 ""/Service) reach the right resource. FetchResourceList is
	// group-blind — it would silently return the core typed list, dropping the
	// caller's group filter. But a built-in addressed by its own group
	// (deployments?group=apps) is a typed lookup — the dynamic cache has no
	// informer for built-ins — so only true CRDs / plural collisions go dynamic.
	// Mirrors the group-aware dispatch in the REST handlers.
	if plan == nil || (group != "" && !k8s.TypedKindOwnsGroup(kind, group)) {
		return listDynamicResources(ctx, cache, kind, group, target, readable, gaps, clusterScoped, opts)
	}

	readAll := plan.all
	read := plan.read
	listScope := read
	if readAll || clusterScoped {
		listScope = nil
	}
	if plan.collected != nil && !clusterScoped {
		target = target.narrowedToCollection(plan)
	}
	gaps.merge(plan.gaps)
	var objs []runtime.Object
	if plan.wholeKindReady {
		objs, err = k8s.FetchResourceList(cache, kind, listScope)
	} else {
		// The kind is still loading elsewhere: read the namespaces whose own
		// informers have synced straight from their stores.
		var ok bool
		if objs, ok = cache.ReadableObjects(plan.resource, read); !ok {
			err = errKindLoading(plan.resource)
		}
	}
	if !resourceReadCacheIsCurrent(conn, cache) {
		return nil, nil, errConnectionChanged()
	}
	if err == k8s.ErrUnknownKind {
		// Fall through to dynamic cache for CRDs. ClassifyKindScope/SAR
		// above already authorized cluster-scoped CRDs; namespaced CRDs
		// are scoped via the target. Pass clusterScoped through so the
		// issue index drops the namespace filter for cluster-scoped
		// CRDs — those issues live at namespace="" and would otherwise
		// be filtered out by the user's namespaced-access set.
		return listDynamicResources(ctx, cache, kind, group, target, readable, gaps, clusterScoped, opts)
	}
	if err != nil {
		var re *readError
		if errors.As(err, &re) {
			return nil, nil, err
		}
		return nil, nil, readErrorf(readreason.ReadError, "Radar failed to list %s, so it can't say what exists (%w).", kind, err)
	}

	if listScope != nil {
		objs = retainAllowedObjects(objs, listScope, kind)
	}
	if opts.selector != nil {
		objs = filterObjectsBySelector(objs, opts.selector)
	}

	results, err := aicontext.MinifyList(objs, aicontext.LevelSummary)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to minify: %w", err)
	}
	if opts.includeLabels {
		aicontext.AttachLabelsToList(results, objs)
	}

	// Attach summaryContext per row unless caller opted out. Issue index
	// is scoped to the listed kind so the per-row count reflects only
	// the resource being listed (not unrelated noise in the namespace).
	//
	// Cluster-scoped kinds (Node, PV, cluster-scoped CRDs) emit issues
	// at namespace="" — scoping the index to the user's namespaced
	// access set would silently zero issueCount on every row. The
	// cluster-scoped RBAC gate above (canReadClusterScopedKind) already
	// authorized the read, so we pass nil here to compose cluster-wide.
	if !contextNone(opts.contextMode) {
		builder, cancel := summarycontext.WithBudget(ctx, func(ctx context.Context) summarycontext.Builder {
			return newResourceSummaryContextBuilder(ctx, listScope)
		})
		defer cancel()
		summarycontext.AttachToTypedList(results, objs, builder)
	}

	if !resourceReadCacheIsCurrent(conn, cache) {
		return nil, nil, errConnectionChanged()
	}
	return listResult(ctx, kind, results, listCoverageFor(clusterScoped, target, read, readAll, gaps.gaps(ctx, resourceapi.MCPSetLimit, clusterScoped)), opts.selectorText)
}

func handleGetResource(ctx context.Context, req *mcp.CallToolRequest, input getResourceInput) (*mcp.CallToolResult, any, error) {
	return readMCPResource(ctx, input, resourcecontext.TierBasic)
}

func readMCPResource(ctx context.Context, input getResourceInput, tier resourcecontext.ContextTier) (*mcp.CallToolResult, any, error) {
	if input.Relationship != "" {
		if input.Relationship == "exposes" {
			return nil, nil, fmt.Errorf("relationship exposes joins two directions; ask for exposedBy or backends")
		}
		if !resourcecontext.IsRelationshipPreviewField(input.Relationship) {
			return nil, nil, fmt.Errorf("relationship %q is not a field Radar previews; use a field a partial-preview warning names", input.Relationship)
		}
		if contextNone(input.Context) {
			return nil, nil, fmt.Errorf("relationship needs resourceContext; drop context=none")
		}
	}
	conn := k8s.BoundOrCurrent(ctx)
	started := currentReadCache(conn)
	kind := resourceKindName(strings.ToLower(input.Kind), input.Group)
	group := input.Group
	refreshDiscoveryForKind(conn, kind, group)
	namespace := input.Namespace
	name := input.Name
	clusterScoped, gvrGroup, gvrResource := conn.Discovery().ClassifyKindScope(kind, group)
	if clusterScoped {
		granted, checked := canReadClusterScopedKindDecision(ctx, kind, group, "get")
		if !granted {
			return nil, nil, resourcePermissionError(ctx, checked, "get", gvrGroup, gvrResource, "")
		}
	} else {
		if namespace == "" {
			builtinGVR, builtin := k8s.BuiltinGVRAnyGroup(kind)
			builtin = builtin && (group == "" || group == builtinGVR.Group)
			discovery := conn.Discovery()
			known := builtin
			if !builtin && discovery != nil {
				if group != "" {
					_, known = discovery.GetGVRWithGroup(kind, group)
				} else {
					_, known = discovery.GetGVR(kind)
				}
			}
			if !known {
				if discovery == nil {
					return nil, nil, errDynamicUnavailable(kind, fmt.Errorf("%w: resource discovery", k8s.ErrDynamicNotReady))
				}
				return nil, nil, errKindUnknown(conn, kind, group, nil)
			}
			next := fmt.Sprintf("Call get_resource again with namespace set. If you don't know it, call search with query %q to find it.", "kind:"+kind+" "+name)
			if builtin && k8s.ShouldBypassDynamicInformer(builtinGVR) {
				next = fmt.Sprintf("Call get_resource again with namespace set. If you don't know it, call %s to find it.", listResourcesCall(builtinGVR.Resource, builtinGVR.Group, ""))
			}
			return nil, nil, &readError{code: readreason.NamespaceRequired, err: fmt.Errorf("%s live in namespaces, so get_resource needs one.", upperFirst(kind)), next: next}
		}
		if _, err := resolveReadTargetFrom(ctx, started, []string{namespace}); err != nil {
			return nil, nil, err
		}
		if exactGroup, resource := k8s.ExactNamespaceAccessResource(k8s.BoundOrCurrent(ctx).Discovery(), kind, group); resource != "" {
			granted, checked := canReadInNamespaceDecision(ctx, exactGroup, resource, namespace, "get")
			if !granted {
				return nil, nil, resourcePermissionError(ctx, checked, "get", exactGroup, resource, namespace)
			}
		}
	}
	var namespaces []string
	if !clusterScoped {
		namespaces = []string{namespace}
	}
	cache := currentReadCache(conn)
	if cache != started {
		return nil, nil, errConnectionChanged()
	}
	if cache == nil {
		return nil, nil, errNotConnected()
	}
	var loaded runtime.Object
	if liveSecretRead(ctx, kind, group) && !clusterScoped {
		var err error
		if loaded, err = getSecretLive(ctx, namespace, name); err != nil {
			return nil, nil, err
		}
	} else if gvr, builtin := k8s.BuiltinGVRAnyGroup(kind); builtin && (group == "" || group == gvr.Group) && k8s.TypedKindOwnsGroup(kind, gvr.Group) {
		loaded, _ = cache.CachedObject(gvr.Resource, namespace, name)
	}
	var plan *typedRead
	if loaded == nil {
		var err error
		cache, plan, err = planResourceInventory(ctx, kind, group, namespaces, true)
		if !resourceReadCacheIsCurrent(conn, started) {
			return nil, nil, errConnectionChanged()
		}
		if err != nil {
			return nil, nil, err
		}
	}

	// Fetch the resource. When group is set, skip the typed cache and route
	// directly to the dynamic cache: typed FetchResource is group-blind
	// (e.g. for kind=services it returns the core Service regardless of any
	// group qualifier), so a group-qualified call like serving.knative.dev/
	// Service would silently leak the wrong object.
	var resourceData any
	var rawObj runtime.Object
	if group != "" && !k8s.TypedKindOwnsGroup(kind, group) {
		u, dynErr := fetchMCPDynamicResource(ctx, cache, kind, group, namespace, name)
		if dynErr != nil {
			return nil, nil, dynErr
		}
		resourceData = aicontext.MinifyUnstructured(u, aicontext.LevelDetail)
		rawObj = u
	} else {
		var obj runtime.Object
		var err error
		if loaded != nil {
			obj = loaded
		} else if plan != nil && !plan.wholeKindReady {
			// The kind is still loading elsewhere; this namespace's own
			// informer has synced, so its store answers, including a miss.
			if readable, found, ok := cache.ReadableObject(plan.resource, namespace, name); !ok {
				err = errKindLoading(plan.resource)
			} else if !found {
				err = k8score.ErrResourceNotFound
			} else {
				obj = readable
			}
		} else {
			obj, err = k8s.FetchResource(cache, kind, namespace, name)
		}
		if !resourceReadCacheIsCurrent(conn, cache) {
			return nil, nil, errConnectionChanged()
		}
		if err == k8s.ErrUnknownKind {
			u, dynErr := fetchMCPDynamicResource(ctx, cache, kind, group, namespace, name)
			if dynErr != nil {
				return nil, nil, dynErr
			}
			resourceData = aicontext.MinifyUnstructured(u, aicontext.LevelDetail)
			rawObj = u
		} else if _, coded := err.(*readError); coded {
			return nil, nil, err
		} else if err != nil {
			return nil, nil, resourceGetErrorWithGroup(ctx, err, kind, group, namespace, name)
		} else {
			if rs, ok := obj.(*appsv1.ReplicaSet); ok && k8score.IsHistoricalReplicaSet(rs) {
				client := k8s.ClientFromContext(ctx)
				if client == nil {
					return nil, nil, fmt.Errorf("failed to read ReplicaSet %s/%s: cluster client not available", rs.Namespace, rs.Name)
				}
				live, getErr := client.AppsV1().ReplicaSets(rs.Namespace).Get(ctx, rs.Name, metav1.GetOptions{})
				if getErr != nil {
					return nil, nil, resourceGetError(ctx, getErr, kind, namespace, name)
				}
				if live.UID != rs.UID {
					return nil, nil, fmt.Errorf("ReplicaSet %s/%s changed while it was being read, please retry", rs.Namespace, rs.Name)
				}
				live.ManagedFields = nil
				delete(live.Annotations, "kubectl.kubernetes.io/last-applied-configuration")
				obj = live
			}
			obj = k8s.WithTypeMeta(obj)
			minified, minErr := aicontext.Minify(obj, aicontext.LevelDetail)
			if minErr != nil {
				return nil, nil, fmt.Errorf("failed to minify: %w", minErr)
			}
			// get_resource always minifies at LevelDetail; gate cached Secret
			// certificate parsing on the same detail ceiling REST applies.
			if secret, ok := obj.(*corev1.Secret); ok && secretValuesAllowedByCeiling(ctx, secret.Namespace) {
				if detailMap, ok := minified.(map[string]any); ok {
					aicontext.AttachSecretCertificateInfo(detailMap, secret)
				}
			}
			resourceData = minified
			rawObj = obj
		}
	}

	// Large ConfigMaps are token bombs that make agents anchor on volume
	// instead of signal — truncate oversized data values with an explicit
	// note. Applied regardless of context mode.
	var truncationNote string
	if meaningfulchanges.ConfigMapKind(kind) {
		resourceData, truncationNote = truncateLargeConfigMapData(resourceData)
	}

	// Build the resourceContext section unless the caller opted out. Basic
	// tier is the default: cheap managedBy / exposes / selectedBy /
	// runsOn / uses / issueSummary / auditSummary / policySummary. Pass
	// context=none for a bare minified resource (bulk scans, raw jq work).
	includes := parseIncludes(input.Include)
	skipContext := contextNone(input.Context)

	var issueSummary *resourcecontext.IssueSummary
	var issueRows []issues.Issue
	var nodeCertificateReport *k8s.NodeCertificateReport
	if !skipContext || includes["issues"] || includes["scheduling-blocker"] {
		gvk := rawObj.GetObjectKind().GroupVersionKind()
		issueSummary, issueRows, nodeCertificateReport = computeMCPIssueContext(ctx, cache, gvk.Group, gvk.Kind, namespace, name, includes["issues"], includes["scheduling-blocker"])
	}
	if nodeCertificateReport != nil {
		node, ok := rawObj.(*corev1.Node)
		if !ok || nodeCertificateReport.UID != string(node.UID) {
			nodeCertificateReport = nil
		}
	}
	var resourceCtx *resourcecontext.ResourceContext
	var warnings []string
	if !skipContext {
		resourceCtx = buildMCPResourceContextWithOperatorChildren(ctx, rawObj, kind, namespace, name, tier, k8s.FindStaleSecretEnvChecksForObject(ctx, cache, rawObj), issueSummary, nil, input.Relationship)

		// State-derived advisory warnings (deletionTimestamp, external manager,
		// terminating namespace, workload health-condition history, PVC stuck
		// Pending). Cheap — operates on the object we already fetched. Skipped
		// for context=none so that mode stays a bare object for raw jq work.
		// Two warnings survive context=none: the ConfigMap truncation note
		// below, because silent truncation would read as a complete value, and
		// a Pod/template divergence note, because a bare Pod whose spec
		// admission rewrote reads as the template's intent.
		warnings = resourceContextWarnings(rawObj, resourceCtx, input.Relationship)
	} else if note := issues.TemplateDivergenceNote(mcpTemplateDivergence(ctx, rawObj)); note != "" {
		warnings = append(warnings, note)
	}
	if truncationNote != "" {
		warnings = append(warnings, truncationNote)
	}
	// Like the truncation note, staleEnv is kept with context=none: an agent
	// reading a rotated Secret bare would otherwise miss that its consumers
	// still run the earlier value.
	staleEnv := buildGetResourceStaleEnv(ctx, cache, rawObj, namespace)

	defaultConfigMapChanges := !skipContext && meaningfulchanges.ConfigMapKind(kind)
	includeChanges := includes["changes"] || defaultConfigMapChanges
	var recentChanges []issuesapi.RecentChange
	var recentChangesSaturated bool
	var recentChangesCoverageLimited bool
	var changesErr string
	if includeChanges {
		gvk := rawObj.GetObjectKind().GroupVersionKind()
		if !recentChangesSourceTracked(gvk) {
			// The feed records a deliberately bounded set of kind/group pairs.
			// Treat every other source as incomplete instead of attaching a
			// same-kind resource's history or claiming that no changes occurred.
			recentChangesCoverageLimited = true
		} else if !conn.Discovery().ChangeReadAllowed(gvk.Kind, gvk.GroupVersion().String(), namespace, mcpChangeAuthorizer(ctx)) {
			// Authorize the source before querying so neither the coverage bit nor
			// saturation becomes a side channel for unreadable history.
			recentChangesCoverageLimited = true
		} else {
			viewer := recentChangeViewer(ctx)
			changesResult, err := meaningfulchanges.RecentForResourceDetailed(ctx, kind, namespace, name, meaningfulchanges.DefaultSince, meaningfulchanges.ResourceLimit, meaningfulchanges.DefaultFieldLimit, viewer)
			recentChangesSaturated = changesResult.OutputCapped || changesResult.FetchSaturated
			if err != nil {
				changesErr = err.Error()
			} else {
				recentChanges = filterRecentChangesRBAC(ctx, changesResult.Changes)
				recentChangesCoverageLimited = len(recentChanges) < len(changesResult.Changes) || runningCodeChangesWithheld(gvk.Group, gvk.Kind, namespace, viewer)
			}
		}
	}

	var responseContext any = resourceCtx
	if page, ok := rawObj.(*unstructured.Unstructured); ok {
		if resourceCtx != nil && (tier == resourcecontext.TierBasic || input.sveltosDiagnostic) {
			responseContext = sveltosContext(ctx, cache, page, resourceCtx, input.sveltosDiagnostic)
		}
		if resourceCtx != nil && page.GroupVersionKind().Group == sveltos.ConfigGroup && (page.GetKind() == "Profile" || page.GetKind() == "ClusterProfile") {
			if detail, ok := resourceData.(map[string]any); ok {
				status, _ := detail["status"].(map[string]any)
				for _, key := range []string{"matchingClusters", "updatedClusters", "updatingClusters", "failedClusters"} {
					delete(status, key)
				}
				if len(status) == 0 {
					delete(detail, "status")
				}
			}
		}
	}
	if !resourceReadCacheIsCurrent(conn, cache) {
		return nil, nil, errConnectionChanged()
	}

	// Three shapes:
	//   - bare resource: no includes, context=none, no warnings (a truncation
	//     or template-divergence warning upgrades this to {resource, warnings})
	//   - resource + resourceContext: no includes, default context
	//   - resource + resourceContext + extras: includes set
	if len(includes) == 0 && resourceCtx == nil && len(warnings) == 0 && staleEnv == nil && !defaultConfigMapChanges && nodeCertificateReport == nil {
		return toJSONResult(resourceData)
	}

	result := map[string]any{"resource": resourceData}
	if input.sveltosDiagnostic {
		result["coverage"] = "Delivery shows the last report. Check workloads for current health."
	} else if tier == resourcecontext.TierDiagnostic {
		result["coverage"] = "Cached resource and Issues evidence, with a bounded sample of this resource's events. Pods, runtime logs and metrics were not collected. An empty Issues list does not establish runtime health. Follow Workload references with get_resource or diagnose for admission context, and Pod references with diagnose for runtime evidence."
	}
	if nodeCertificateReport != nil {
		result["nodeCertificateReport"] = nodeCertificateReport
	}
	if includes["issues"] || includes["scheduling-blocker"] {
		attachRelatedIssueDetails(result, issueRows)
	}
	if resourceCtx != nil {
		result["resourceContext"] = responseContext
	}
	if len(warnings) > 0 {
		result["warnings"] = warnings
	}
	if staleEnv != nil {
		result["staleEnv"] = staleEnv
	}
	if includeChanges {
		result["recentChangesSaturated"] = recentChangesSaturated
		result["recentChangesCoverageLimited"] = recentChangesCoverageLimited
		if changesErr != "" {
			result["recentChangesError"] = changesErr
		} else if len(recentChanges) > 0 || (includes["changes"] && !recentChangesCoverageLimited) {
			result["recentChanges"] = recentChanges
		}
	}
	if len(includes) > 0 {
		canonicalKind := kind
		canonicalGroup := group
		if rawObj != nil {
			gvk := rawObj.GetObjectKind().GroupVersionKind()
			if gvk.Kind != "" {
				canonicalKind = gvk.Kind
			}
			canonicalGroup = gvk.Group
		}
		objectMeta, err := meta.Accessor(rawObj)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to read resource metadata: %w", err)
		}
		if includes["identity"] {
			if objectMeta.GetUID() == "" || objectMeta.GetResourceVersion() == "" {
				result["identityError"] = "This observation has no complete UID and resourceVersion pair. It cannot guard a change."
			} else {
				identity := map[string]any{"uid": string(objectMeta.GetUID()), "resourceVersion": objectMeta.GetResourceVersion()}
				if generation := objectMeta.GetGeneration(); generation > 0 {
					identity["generation"] = generation
				}
				result["identity"] = identity
			}
		}
		attachResourceExtras(ctx, cache, result, includes, canonicalKind, canonicalGroup, namespace, name, objectMeta.GetUID(), types.UID(objectMeta.GetAnnotations()[corev1.MirrorPodAnnotationKey]))
		if !resourceReadCacheIsCurrent(conn, cache) {
			return nil, nil, errConnectionChanged()
		}
	}
	if resourceCtx != nil && !includes["source"] {
		gvk := rawObj.GetObjectKind().GroupVersionKind()
		runningKind := kind
		if gvk.Kind != "" {
			runningKind = gvk.Kind
		}
		if objectMeta, err := meta.Accessor(rawObj); err == nil {
			attachRunningCode(ctx, cache, result, runningKind, gvk.Group, namespace, name, objectMeta.GetUID())
		}
	}
	return toJSONResult(result)
}

func recentChangesSourceTracked(gvk schema.GroupVersionKind) bool {
	// A fetched resource should always carry TypeMeta. If it does not, degrade
	// to unknown coverage rather than treating an absent group as a core-group
	// identity (TrackedKindForGroup intentionally treats an empty input group as
	// unknown for older issue callers).
	if gvk.Kind == "" || gvk.Version == "" {
		return false
	}
	return (gvk.Kind == "Secret" && gvk.Group == "") || meaningfulchanges.TrackedKindForGroup(gvk.Kind, gvk.Group)
}

// buildMCPResourceContext assembles the same access-checked family and
// ownership answers as REST, with precomputed issue and audit facts.
func buildMCPResourceContext(ctx context.Context, obj runtime.Object, kind, namespace, name string, tier resourcecontext.ContextTier, issueSummary *resourcecontext.IssueSummary) *resourcecontext.ResourceContext {
	return buildMCPResourceContextWithOperatorChildren(
		ctx,
		obj,
		kind,
		namespace,
		name,
		tier,
		k8s.FindStaleSecretEnvChecksForObject(ctx, k8s.BoundOrCurrent(ctx).ResourceCache(), obj),
		issueSummary,
		nil,
		"",
	)
}

func buildMCPResourceContextWithStaleChecks(ctx context.Context, obj runtime.Object, kind, namespace, name string, tier resourcecontext.ContextTier, staleChecks []k8s.StaleSecretEnvCheck, issueSummary *resourcecontext.IssueSummary) *resourcecontext.ResourceContext {
	return buildMCPResourceContextWithOperatorChildren(ctx, obj, kind, namespace, name, tier, staleChecks, issueSummary, nil, "")
}

func buildMCPResourceContextWithOperatorChildren(ctx context.Context, obj runtime.Object, kind, namespace, name string, tier resourcecontext.ContextTier, staleChecks []k8s.StaleSecretEnvCheck, issueSummary *resourcecontext.IssueSummary, children *k8s.OperatorChildren, expandRelationship string) *resourcecontext.ResourceContext {
	if obj == nil {
		return nil
	}
	conn := k8s.BoundOrCurrent(ctx)
	cache := conn.ResourceCache()

	gvk := obj.GetObjectKind().GroupVersionKind()
	canonicalKind := gvk.Kind
	if canonicalKind == "" {
		canonicalKind = kind
	}
	canonicalGroup := gvk.Group

	auditSum := computeMCPAuditSummary(ctx, cache, canonicalGroup, canonicalKind, namespace, name)

	scheduling := schedulinginsight.ForResource(obj, tier)
	kueuevisibility.Attach(ctx, scheduling, obj)

	opts := resourcecontext.Options{
		RelatedFindings: issues.CachedStrimziEvidence(conn, obj, issueRelatedResourceAccess(ctx), func(c *ownership.Catalog) ownership.Access { return ownershipAccess(ctx, c) }),
		Reflections:     k8s.ReflectionLookup{Cache: cache, User: pkgauth.UserFromContext(ctx)},
		Tier:            tier,
		AccessChecker:   newMCPRequestScopedChecker(ctx),
		IssueSummary:    issueSummary,
		AuditSummary:    auditSum,
		Scheduling:      scheduling,
		Execution:       executioninsight.ForResource(obj, tier),
		Serving:         servinginsight.ForResource(obj),
		AppReferences: resourcecontextrefs.AppReferencesFromEnvChecks(
			k8s.FindEnvServiceRefChecksForObject(cache, obj),
			k8s.FindDuplicateEnvVarsForObject(obj),
			k8s.FindRemovedServiceEnvChecksForObject(ctx, cache, obj),
			staleChecks,
		),
		ContainerCompletionSplit: resourcecontextrefs.ContainerCompletionSplitFromShape(
			k8s.FindContainerCompletionSplitForObject(cache, obj, time.Now()),
		),
		ServiceBackends:    k8s.ServiceBackendLookup{Cache: cache, Discovery: conn.Discovery()},
		TemplateDivergence: mcpTemplateDivergence(ctx, obj),
		ExpandRelationship: expandRelationship,
	}

	// Wired unconditionally: a nil index is exactly the case that needs to
	// report WHY it is nil.
	opts.PolicyReports = mcpPolicyReportLookupAdapter{
		idx:    conn.PolicyReportIndex(),
		status: conn.PolicyReportStatus(),
		// canReadInNamespace is this package's mirror of Server.canRead, so the
		// MCP surface authorizes report families against the same table and the
		// same scope rule the UI does.
		families: k8s.ReadablePolicyReportFamilies(namespace, func(group, resource, ns string) bool {
			return canReadInNamespace(ctx, group, resource, ns, "list")
		}),
	}

	access := func(c *ownership.Catalog) ownership.Access { return ownershipAccess(ctx, c) }
	traverse := func(*ownership.Catalog) ownership.Access { return ownership.Unrestricted() }
	opts.Relationships, _, opts.RelationshipExtras = k8s.AnswerResourceContextRelationships(conn, cache, obj, access, traverse)
	if cache != nil {
		opts.Provider = k8s.NewTopologyResourceProvider(cache)
		opts.DynamicProv = k8s.NewTopologyDynamicProvider(conn.DynamicResourceCache(), conn.Discovery())
	}
	opts.OpenTelemetryAutoInstrumentation, opts.OpenTelemetryAutoInstrumentationUnavailable = k8s.OpenTelemetryAutoInstrumentationForObject(conn, obj, func(group, resource, namespace, verb string) bool {
		return (namespace == "" || checkNamespaceAccess(ctx, namespace)) && canReadInNamespace(ctx, group, resource, namespace, verb)
	})
	if children == nil {
		children = k8s.OperatorChildrenForObject(conn, obj, func(c *ownership.Catalog) ownership.Access { return ownershipAccess(ctx, c) })
	}
	if children != nil {
		opts.Children = children.Context
		opts.ChildrenUnavailable = children.Unavailable != ""
	}
	opts.Ownership = func(rel *topology.Relationships, fetched ownership.Observation) {
		k8s.AnswerOwner(conn, rel, fetched, func(c *ownership.Catalog) ownership.Access { return ownershipAccess(ctx, c) })
	}

	return resourcecontext.Build(ctx, obj, opts)
}

// attachResourceExtras populates optional extras (events, metrics, logs) on
// the result map based on the includes set. relationship synthesis moved to
// resourceContext via Build and is no longer routed through this function.
func attachResourceExtras(ctx context.Context, cache *k8s.ResourceCache, result map[string]any, includes map[string]bool, kind, group, namespace, name string, uid, mirrorUID types.UID) {
	if includes["drain-plan"] {
		if normalizeDisplayKind(kind) != "Node" || group != "" {
			result["drainPlanError"] = "drain-plan is available only for core Nodes"
		} else if client := k8s.ClientFromContext(ctx); client == nil {
			result["drainPlanError"] = "cluster client unavailable"
		} else if plan, err := k8s.PlanNodeDrainWithClient(ctx, name, k8s.DrainOptions{IgnoreDaemonSets: true, DeleteEmptyDirData: true, Force: true}, client); err != nil {
			log.Printf("[mcp] Failed to plan drain for node/%s: %v", name, err)
			result["drainPlanError"] = err.Error()
		} else {
			const podLimit = 100
			result["drainPlanTotalPods"] = len(plan.Pods)
			result["drainPlanPodsTruncated"] = len(plan.Pods) > podLimit
			if len(plan.Pods) > podLimit {
				priority := func(pod k8score.PodDrainDecision) int {
					if pod.Outcome == k8score.DrainOutcomeMayBlock {
						return 0
					}
					if pod.Outcome == k8score.DrainOutcomeSkip {
						return 3
					}
					if pod.Terminating {
						return 2
					}
					return 1
				}
				sort.SliceStable(plan.Pods, func(i, j int) bool { return priority(plan.Pods[i]) < priority(plan.Pods[j]) })
				plan.Pods = plan.Pods[:podLimit]
			}
			result["drainPlan"] = plan
		}
	}
	if includes["events"] {
		if cache.Events() != nil {
			events, listErr := cache.FilterEvents(namespace, func(ev k8score.EventView) bool {
				return ev.Type() == corev1.EventTypeWarning && ev.InvolvedName() == name
			})
			if listErr != nil {
				log.Printf("[mcp] Failed to list events for %s/%s/%s: %v", kind, namespace, name, listErr)
				result["eventsError"] = listErr.Error()
			} else {
				// Supplemental include — controller-level events only. Pod-level
				// events on a workload's pods (CrashLoopBackOff, etc.) require
				// resolving the pod set; that's the diagnose tool's job, not
				// this include's. nil podUIDs intentionally restricts to
				// InvolvedObject == this kind+name.
				matched, excluded := filterEventsByInvolvedObject(events, normalizeDisplayKind(kind), group, name, uid, mirrorUID, nil)
				if excluded > 0 {
					existing, _ := result["warnings"].([]string)
					result["warnings"] = append(existing, earlierIncarnationEventsNote(excluded, false))
				}
				if len(matched) > 0 {
					deduplicated, totalGroups := aicontext.DeduplicateEventsN(matched, 10)
					result["events"] = deduplicated
					if totalGroups > len(deduplicated) {
						// The map shape makes truncation signaling cheap here.
						result["eventsTotalGroups"] = totalGroups
					}
				}
			}
		} else {
			result["eventsError"] = "events lister unavailable (insufficient permissions or cache cold)"
		}
	}

	if includes["metrics"] {
		if isPodKind(kind) {
			if metrics, err := k8s.BoundOrCurrent(ctx).GetPodMetrics(ctx, namespace, name); err == nil {
				result["metrics"] = metrics
			} else {
				log.Printf("[mcp] Failed to get pod metrics for %s/%s: %v", namespace, name, err)
				if authErr := collectorAuthError(ctx, err, collectorTarget{resource: "pods", group: "metrics.k8s.io", action: "get"}, namespace); authErr != nil {
					err = authErr
				}
				result["metricsError"] = err.Error()
			}
		}
	}

	// Rollback targets are unusable without this: an agent cannot name a revision
	// it has no way to enumerate.
	if includes["revisions"] {
		if !revisionCapableKind(kind) {
			result["revisionsError"] = fmt.Sprintf("revision history is not available for %s (Deployment, StatefulSet, DaemonSet, Rollout only)", kind)
		} else if dynClient := k8s.DynamicClientFromContext(ctx); dynClient == nil {
			result["revisionsError"] = "cluster client unavailable"
		} else if revisions, err := k8s.ListWorkloadRevisionsWithClient(ctx, kind, namespace, name, dynClient); err != nil {
			log.Printf("[mcp] Failed to list revisions for %s/%s/%s: %v", kind, namespace, name, err)
			result["revisionsError"] = err.Error()
		} else {
			result["revisions"] = revisions
		}
	}

	if includes["source"] {
		attachWorkloadSource(ctx, cache, result, kind, group, namespace, name, uid)
	}

	if includes["gpu"] {
		attachGPUTelemetry(ctx, result, kind, group, namespace, name)
	}
	if includes["gpu-advisory"] {
		attachGPUAdvisory(ctx, result, kind, group, namespace, name)
	}

	// include=logs was dropped from get_resource (it was Pod-only and lacked
	// container/previous/since/grep). Signal it explicitly rather than silently
	// no-op'ing, so a client on a stale schema is redirected instead of seeing
	// an empty success.
	if includes["logs"] {
		result["logsError"] = "include=logs is no longer supported here; use get_pod_logs or get_workload_logs (container, previous, since, grep) or diagnose for the full workload bundle"
	}

	// Any other token (typo, or a value like "relationships" that moved to
	// resourceContext) is silently dropped by the branches above. Surface it
	// so the caller learns the token did nothing rather than seeing an empty
	// success — the same reason logs gets an explicit error.
	var unknown []string
	for tok := range includes {
		switch tok {
		case "events", "metrics", "logs", "changes", "revisions", "issues", "scheduling-blocker", "drain-plan", "identity", "source", "gpu", "gpu-advisory":
		default:
			unknown = append(unknown, tok)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		result["includeError"] = fmt.Sprintf("unknown include value(s): %s (valid: events, metrics, changes, revisions, issues, scheduling-blocker, drain-plan, identity, source, gpu, gpu-advisory)", strings.Join(unknown, ", "))
	}

}

func revisionCapableKind(kind string) bool {
	switch k8score.NormalizeWorkloadKind(strings.ToLower(kind)) {
	case "deployments", "statefulsets", "daemonsets", "rollouts":
		return true
	default:
		return false
	}
}

// normalizeDisplayKind converts a lowercase kind to its display form for matching
// against InvolvedObject.Kind and topology node kinds (e.g. "pod" → "Pod").
func normalizeDisplayKind(kind string) string {
	displayKinds := map[string]string{
		"pod": "Pod", "pods": "Pod",
		"service": "Service", "services": "Service",
		"deployment": "Deployment", "deployments": "Deployment",
		"rollout": "Rollout", "rollouts": "Rollout",
		"daemonset": "DaemonSet", "daemonsets": "DaemonSet",
		"statefulset": "StatefulSet", "statefulsets": "StatefulSet",
		"replicaset": "ReplicaSet", "replicasets": "ReplicaSet",
		"ingress": "Ingress", "ingresses": "Ingress",
		"configmap": "ConfigMap", "configmaps": "ConfigMap",
		"secret": "Secret", "secrets": "Secret",
		"job": "Job", "jobs": "Job",
		"cronjob": "CronJob", "cronjobs": "CronJob",
		"node": "Node", "nodes": "Node",
		"namespace": "Namespace", "namespaces": "Namespace",
		"persistentvolumeclaim": "PersistentVolumeClaim", "persistentvolumeclaims": "PersistentVolumeClaim",
		"persistentvolume": "PersistentVolume", "persistentvolumes": "PersistentVolume",
		"storageclass": "StorageClass", "storageclasses": "StorageClass",
		"horizontalpodautoscaler": "HorizontalPodAutoscaler", "horizontalpodautoscalers": "HorizontalPodAutoscaler",
		"poddisruptionbudget": "PodDisruptionBudget", "poddisruptionbudgets": "PodDisruptionBudget",
		"role": "Role", "roles": "Role",
		"clusterrole": "ClusterRole", "clusterroles": "ClusterRole",
		"rolebinding": "RoleBinding", "rolebindings": "RoleBinding",
		"clusterrolebinding": "ClusterRoleBinding", "clusterrolebindings": "ClusterRoleBinding",
		"serviceaccount": "ServiceAccount", "serviceaccounts": "ServiceAccount",
		"ingressclass": "IngressClass", "ingressclasses": "IngressClass",
		"priorityclass": "PriorityClass", "priorityclasses": "PriorityClass",
		"runtimeclass": "RuntimeClass", "runtimeclasses": "RuntimeClass",
		"lease": "Lease", "leases": "Lease",
		"mutatingwebhookconfiguration": "MutatingWebhookConfiguration", "mutatingwebhookconfigurations": "MutatingWebhookConfiguration",
		"validatingwebhookconfiguration": "ValidatingWebhookConfiguration", "validatingwebhookconfigurations": "ValidatingWebhookConfiguration",
	}
	if display, ok := displayKinds[kind]; ok {
		return display
	}
	return kind
}

func isPodKind(kind string) bool {
	return kind == "pod" || kind == "pods"
}

func handleGetChanges(ctx context.Context, req *mcp.CallToolRequest, input getChangesInput) (*mcp.CallToolResult, any, error) {
	if err := requireConnected(); err != nil {
		return nil, nil, err
	}
	since := 1 * time.Hour
	if input.Since != "" {
		parsed, err := parsePromDuration(input.Since)
		if err != nil {
			return nil, nil, err
		}
		since = parsed
	}

	limit := 20
	if input.Limit > 0 {
		limit = min(input.Limit, 50)
	}

	conn := k8s.BoundOrCurrent(ctx)
	started := currentReadCache(conn)
	var collection changesCollection
	if input.Kind != "" {
		var err error
		if collection, err = changesKindCollection(ctx, input.Kind, input.Namespace, since); err != nil {
			return nil, nil, err
		}
	}

	var requested []string
	if input.Namespace != "" {
		requested = []string{input.Namespace}
	}
	allowed := filterNamespacesForUser(ctx, requested)
	// A caller limited to some namespaces reads history only there, and
	// cluster-scoped rows are in none of them. For a named kind and no
	// namespace, the kind's cluster-scoped groups the caller may list are
	// read separately, limited to those groups before the store's bound.
	var clusterGroups []string
	if input.Kind != "" && input.Namespace == "" && allowed != nil {
		clusterGroups = readableClusterScopedGroups(ctx, input.Kind)
	}
	// Without that read, coverage would vouch for an empty answer it
	// doesn't describe.
	if collection.clusterScoped != "" && allowed != nil && len(clusterGroups) == 0 {
		collection = changesCollection{hints: []string{fmt.Sprintf("Changes to %s are cluster-scoped, and get_changes reads history only in the namespaces you can see, so they are not listed here.", collection.clusterScoped)}}
	}
	if allowed != nil && len(allowed) == 0 && len(clusterGroups) == 0 {
		if input.Kind != "" && currentReadCache(conn) != started {
			return nil, nil, errConnectionChanged()
		}
		// Wrap the empty result so capped + uncapped + denied agree on wire shape.
		hints := collection.hints
		if since := collection.sinceHint(nil); since != "" {
			hints = append(hints, since)
		}
		return toJSONResult(getChangesResponseMCP{Changes: []mcpChange{}, Coverage: collection.coverage, NarrowHint: strings.Join(hints, " ")})
	}

	query := meaningfulchanges.Query{
		Since:      since,
		Limit:      50,
		FieldLimit: meaningfulchanges.DefaultFieldLimit,
		Name:       input.Name,
		Allow:      recentChangeReadFilter(ctx),
		Viewer:     recentChangeViewer(ctx),
	}
	switch {
	case input.Namespace != "":
		query.Namespaces = []string{input.Namespace}
	case allowed != nil:
		query.Namespaces = allowed
	}
	if input.Kind != "" {
		query.Kinds = []string{input.Kind}
	}
	query.IncludeOwnedChanges = strings.TrimSpace(input.Namespace) != "" &&
		strings.TrimSpace(input.Kind) != "" && strings.TrimSpace(input.Name) != ""

	var recentResult meaningfulchanges.RecentResult
	if allowed == nil || len(allowed) > 0 {
		var err error
		if recentResult, err = meaningfulchanges.Recent(ctx, query); err != nil {
			return nil, nil, fmt.Errorf("failed to query timeline: %w", err)
		}
	}
	if len(clusterGroups) > 0 {
		clusterQuery := query
		clusterQuery.Namespaces = []string{""}
		clusterQuery.Groups = clusterGroups
		clusterResult, err := meaningfulchanges.Recent(ctx, clusterQuery)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to query timeline: %w", err)
		}
		recentResult.Changes = append(recentResult.Changes, clusterResult.Changes...)
		recentResult.OutputCapped = recentResult.OutputCapped || clusterResult.OutputCapped
		recentResult.FetchSaturated = recentResult.FetchSaturated || clusterResult.FetchSaturated
		// A namespace created after Radar started clears the namespaced
		// read's history gap; cluster scope has no such namespace.
		if clusterResult.History.Incomplete {
			recentResult.History = clusterResult.History
		}
	}
	changes := recentResult.Changes
	var sourcesErrored []string
	helmChanges, helmUnread, err := helmRecentChangesForContext(ctx, input, since)
	if err != nil {
		sourcesErrored = append(sourcesErrored, "helm: "+err.Error())
	} else {
		// Helm rows are always readable here (filterRecentChangesRBAC); the
		// timeline rows were filtered by query.Allow before their own cut.
		changes = append(changes, helmChanges...)
		if len(helmUnread) > 0 {
			sourcesErrored = append(sourcesErrored, helmUnreadNote(helmUnread))
		}
	}
	totalMatched := len(changes)
	meaningfulchanges.RankAndCap(&changes, limit)

	// Always wrap so capped + uncapped agree on wire shape
	// ({changes: [...], narrowHint?: "..."}).
	resp := getChangesResponseMCP{
		Changes:         changes,
		SourcesErrored:  sourcesErrored,
		HistoryCoverage: meaningfulchanges.HistoryCoverageFor(recentResult.History, callerReadsAllNamespaces(ctx)),
		Coverage:        collection.coverage,
	}
	if input.Namespace != "" && input.Kind == "" && input.Name == "" {
		resp.ClusterScopedChanges = mcpClusterScopedChanges(ctx, input.Namespace, since, false)
	}
	// What Radar doesn't collect comes first: it decides whether an empty
	// answer means anything.
	hints := slices.Clone(collection.hints)
	if since := collection.sinceHint(resp.HistoryCoverage); since != "" {
		hints = append(hints, since)
	}
	if input.Name != "" && input.Kind == "" && len(changes) == 0 {
		hints = append(hints, "No change is recorded under this name in the kinds Radar collects; pass kind= to check whether Radar collects the kind.")
	}
	if recentResult.FetchSaturated {
		guidance := meaningfulchanges.FetchSaturatedGuidance
		if !query.IncludeOwnedChanges {
			guidance += " Narrow with namespace=, kind= or name=."
		}
		hints = append(hints, guidance+" limit changes how many rows are returned, not the fetch bound."+
			" Shorten since= only if the shorter window still covers the incident.")
	} else if recentResult.OutputCapped || totalMatched > len(changes) {
		guidance := "The output limit omitted lower-ranked matches."
		if query.IncludeOwnedChanges {
			guidance = "Only the highest-ranked changes are shown."
		} else if len(recentResult.Changes) > 0 {
			scope := "this query"
			if input.Namespace != "" {
				scope = "this namespace query"
			}
			guidance = "Radar finished scanning the visible timeline for " + scope + ". " + guidance
		}
		if limit < 50 {
			guidance += " Raise limit up to 50."
		} else if input.Name == "" {
			guidance += " Filter by name= if known."
		}
		hints = append(hints, guidance+" Shorten since= only if the shorter window still covers the incident.")
	}
	if resp.HistoryCoverage != nil {
		hints = append(hints, meaningfulchanges.HistoryCoverageGuidance(*resp.HistoryCoverage))
	}
	resp.NarrowHint = strings.Join(hints, " ")
	// After the cap and the hint, so both still describe every returned
	// change. A name= query is one object's history and stays as rows.
	if input.Name == "" {
		resp.Changes, resp.Created = meaningfulchanges.CompactCreates(resp.Changes)
	}
	if input.Kind != "" && currentReadCache(conn) != started {
		return nil, nil, errConnectionChanged()
	}
	return toJSONResult(resp)
}

type getChangesResponseMCP struct {
	Changes []mcpChange `json:"changes"`
	// Created lists runs of plain creates compactly; see
	// issuesapi.CreatedObjects. Its objects count toward limit.
	Created        []issuesapi.CreatedObjects `json:"created,omitempty"`
	NarrowHint     string                     `json:"narrowHint,omitempty"`
	SourcesErrored []string                   `json:"sourcesErrored,omitempty"`
	// ClusterScopedChanges is set for a namespace query: changes to
	// cluster-scoped admission configuration that applies, or may apply, to
	// the namespace. For such a query, Changes above never include
	// cluster-scoped objects.
	ClusterScopedChanges *issuesapi.ClusterScopedChanges `json:"clusterScopedChanges,omitempty"`
	// HistoryCoverage is set when the window starts before the history Radar
	// holds, including when no change was returned.
	HistoryCoverage *issuesapi.HistoryCoverage `json:"historyCoverage,omitempty"`
	// Coverage is set when kind names a custom kind: where Radar collects it
	// now, as list_resources reports it. It does not say how much history
	// Radar holds; complete coverage with a recent start still misses
	// earlier changes, which narrowHint states.
	Coverage *resourceapi.Coverage `json:"coverage,omitempty"`
}

func handleGetTopology(ctx context.Context, req *mcp.CallToolRequest, input topologyInput) (*mcp.CallToolResult, any, error) {
	// Topology weaves cluster-scoped (Nodes, IngressClasses, NetworkPolicies)
	// with namespaced resources, so we gate on access to whatever the caller
	// requested. Namespace-restricted users must scope to a namespace they
	// can see; otherwise we refuse rather than build a partial graph.
	var requested []string
	if input.Namespace != "" {
		requested = []string{input.Namespace}
	}
	allowed, failed := filterNamespacesForUserWithStatus(ctx, requested)
	if failed {
		return nil, nil, errNamespaceCheckFailed()
	}
	if allowed != nil && len(allowed) == 0 {
		if input.Namespace != "" {
			return nil, nil, fmt.Errorf("forbidden: no access to namespace %q", input.Namespace)
		}
		return nil, nil, fmt.Errorf("forbidden: topology requires either a namespace you can access or cluster-wide access")
	}
	// A cluster-wide request narrowed to the caller's namespaces says so, the
	// same way get_events does, so the graph isn't read as the whole cluster.
	var scope topologyScopeMCP
	if input.Namespace == "" && allowed != nil {
		scope = topologyScopeMCP{PartialScope: true, ScopeNamespaces: slices.Sorted(slices.Values(allowed))}
	}

	opts := topology.DefaultBuildOptions()
	if input.Namespace != "" {
		opts.Namespaces = []string{input.Namespace}
	} else if allowed != nil {
		// Namespace-restricted user with no explicit pick — scope to their allowed set.
		opts.Namespaces = allowed
	}

	conn := k8s.BoundOrCurrent(ctx)
	viewMode := strings.ToLower(strings.TrimSpace(input.View))
	switch viewMode {
	case "", "resources", "architecture":
	case "traffic":
		return nil, nil, fmt.Errorf("unknown view %q: expected resources or architecture (for spec routing around a Service or Ingress, use get_neighborhood)", input.View)
	default:
		return nil, nil, fmt.Errorf("unknown view %q: expected resources or architecture", input.View)
	}
	if viewMode == "architecture" {
		includeTraffic := true
		if input.IncludeTraffic != nil {
			includeTraffic = *input.IncludeTraffic
		}
		canReadRBAC := canReadClusterScopedKind(ctx, "clusterrolebindings", "rbac.authorization.k8s.io", "list") &&
			canReadClusterScopedKind(ctx, "clusterroles", "rbac.authorization.k8s.io", "list")
		arch, err := archsvc.Build(ctx, conn, opts.Namespaces, includeTraffic, 15*time.Minute, nil, canReadRBAC)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to build architecture: %w", err)
		}
		// Keep MCP payloads bounded for agents: drop folded platform nodes & their
		// raw edges (stats.platformNodes retains the count), honor format="summary",
		// and cap default graph output at 300 non-platform nodes so huge clusters don't dump MBs.
		filtered := filterArchitectureForMCP(arch)
		if strings.EqualFold(input.Format, "summary") {
			return toJSONResult(buildArchitectureSummaryMCP(filtered, scope))
		}
		const maxMCPArchNodes = 300
		totalNonPlatformNodes := len(filtered.Nodes)
		truncated := false
		var warning string
		if totalNonPlatformNodes > maxMCPArchNodes {
			truncated = true
			kept := make(map[string]bool, maxMCPArchNodes)
			cappedNodes := make([]architecture.Node, 0, maxMCPArchNodes)
			for _, n := range filtered.Nodes[:maxMCPArchNodes] {
				kept[n.ID] = true
				cappedNodes = append(cappedNodes, n)
			}
			cappedEdges := make([]architecture.Edge, 0, len(filtered.Edges))
			for _, e := range filtered.Edges {
				if kept[e.Source] && kept[e.Target] {
					cappedEdges = append(cappedEdges, e)
				}
			}
			cappedDomains := make([]architecture.Domain, 0, len(filtered.Domains))
			keptDomains := make(map[string]bool, len(filtered.Domains))
			for _, d := range filtered.Domains {
				var keptIDs []string
				for _, nid := range d.NodeIDs {
					if kept[nid] {
						keptIDs = append(keptIDs, nid)
					}
				}
				if len(keptIDs) == 0 {
					continue
				}
				dc := d
				dc.NodeIDs = keptIDs
				cappedDomains = append(cappedDomains, dc)
				keptDomains[dc.ID] = true
			}
			cappedDomainEdges := make([]architecture.DomainEdge, 0, len(filtered.DomainEdges))
			for _, de := range filtered.DomainEdges {
				srcOK := keptDomains[de.Source] || kept[de.Source]
				dstOK := keptDomains[de.Target] || kept[de.Target]
				if srcOK && dstOK {
					cappedDomainEdges = append(cappedDomainEdges, de)
				}
			}
			capped := *filtered
			capped.Nodes = cappedNodes
			capped.Edges = cappedEdges
			capped.Domains = cappedDomains
			capped.DomainEdges = cappedDomainEdges
			filtered = &capped
			warning = fmt.Sprintf("Architecture graph truncated to %d of %d non-platform nodes. Narrow namespace=\"<ns>\" or use format=\"summary\" for domain-level aggregates.", maxMCPArchNodes, totalNonPlatformNodes)
		}
		if !scope.PartialScope && !truncated {
			return toJSONResult(filtered)
		}
		return toJSONResult(struct {
			topologyScopeMCP
			Truncated             bool   `json:"truncated,omitempty"`
			TotalNonPlatformNodes int    `json:"totalNonPlatformNodes,omitempty"`
			Warning               string `json:"warning,omitempty"`
			*architecture.Graph
		}{
			topologyScopeMCP:      scope,
			Truncated:             truncated,
			TotalNonPlatformNodes: totalNonPlatformNodes,
			Warning:               warning,
			Graph:                 filtered,
		})
	}
	builder := topology.NewBuilder(k8s.NewTopologyResourceProvider(conn.ResourceCache())).WithDynamic(k8s.NewTopologyDynamicProvider(conn.DynamicResourceCache(), conn.Discovery()))
	topo, err := builder.Build(opts)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to build topology: %w", err)
	}

	// Topology pulls cluster-scoped resources (Nodes, Karpenter NodePool /
	// NodeClaim, GatewayClass, PV, StorageClass, …) regardless of the
	// namespace scope. Strip the kinds the user can't list so a namespace-
	// restricted user can't enumerate cluster infrastructure via the
	// topology tool. Cluster-wide pod access does NOT imply cluster-scoped
	// reads; per-kind SAR is the gate.
	applyClusterScopedTopologyRBAC(ctx, topo)

	if strings.ToLower(input.Format) == "summary" {
		summary := buildTopologySummary(topo)
		summary.topologyScopeMCP = scope
		return toJSONResult(summary)
	}

	// Steering for oversized graph responses — reuses the topology Warnings
	// channel so the response shape stays stable.
	const topologyGraphNodeHintThreshold = 300
	if len(topo.Nodes) > topologyGraphNodeHintThreshold {
		topo.Warnings = append(topo.Warnings, fmt.Sprintf(
			"large graph (%d nodes) — scope with namespace=, use format=summary, or get_neighborhood around a suspect root",
			len(topo.Nodes),
		))
	}
	if !scope.PartialScope {
		return toJSONResult(topo)
	}
	return toJSONResult(topologyWithScope{topo: topo, scope: scope})
}

// topologyScopeMCP marks a cluster-wide topology request that was narrowed to
// the namespaces the caller may read, with the same fields and meaning as
// get_events: without it a narrowed graph reads as the whole cluster.
type topologyScopeMCP struct {
	PartialScope    bool     `json:"partialScope,omitempty"`
	ScopeNamespaces []string `json:"scopeNamespaces,omitempty"`
}

func filterArchitectureForMCP(g *architecture.Graph) *architecture.Graph {
	if g == nil {
		return nil
	}
	kept := make(map[string]bool, len(g.Nodes))
	nodes := make([]architecture.Node, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		if n.Layer == architecture.LayerPlatform {
			continue
		}
		kept[n.ID] = true
		nodes = append(nodes, n)
	}
	edges := make([]architecture.Edge, 0, len(g.Edges))
	for _, e := range g.Edges {
		if kept[e.Source] && kept[e.Target] {
			edges = append(edges, e)
		}
	}
	out := *g
	out.Nodes = nodes
	out.Edges = edges
	return &out
}

func buildArchitectureSummaryMCP(g *architecture.Graph, scope topologyScopeMCP) any {
	type domainSummary struct {
		ID         string                   `json:"id"`
		Name       string                   `json:"name"`
		Namespaces []string                 `json:"namespaces,omitempty"`
		Counts     architecture.LayerCounts `json:"counts"`
		Status     string                   `json:"status"`
	}
	domains := make([]domainSummary, 0, len(g.Domains))
	for _, d := range g.Domains {
		domains = append(domains, domainSummary{
			ID:         d.ID,
			Name:       d.Name,
			Namespaces: d.Namespaces,
			Counts:     d.Counts,
			Status:     d.Status,
		})
	}
	edges := make([]string, 0, min(len(g.Edges), 60))
	nodeName := make(map[string]string, len(g.Nodes))
	for _, n := range g.Nodes {
		if n.Namespace != "" {
			nodeName[n.ID] = n.Namespace + "/" + n.Name
		} else {
			nodeName[n.ID] = n.Name
		}
	}
	for _, e := range g.Edges {
		if len(edges) >= 60 {
			break
		}
		arrow := "->"
		dirNote := ""
		if e.DirectionUnknown {
			arrow = "--"
			dirNote = " direction-unknown"
		}
		line := fmt.Sprintf("%s %s %s [%s", nodeName[e.Source], arrow, nodeName[e.Target], e.Kind)
		if e.Protocol != "" {
			line += " " + e.Protocol
		}
		line += dirNote + "]"
		edges = append(edges, line)
	}
	const maxMCPDomainEdges = 60
	domainEdges := append([]architecture.DomainEdge(nil), g.DomainEdges...)
	if len(domainEdges) > maxMCPDomainEdges {
		sort.Slice(domainEdges, func(i, j int) bool {
			if domainEdges[i].LinkCount != domainEdges[j].LinkCount {
				return domainEdges[i].LinkCount > domainEdges[j].LinkCount
			}
			return domainEdges[i].ID < domainEdges[j].ID
		})
		domainEdges = domainEdges[:maxMCPDomainEdges]
	}
	return struct {
		topologyScopeMCP
		Stats            architecture.GraphStats     `json:"stats"`
		Coverage         *architecture.GraphCoverage `json:"coverage,omitempty"`
		TrafficSource    string                      `json:"trafficSource,omitempty"`
		TrafficActive    bool                        `json:"trafficActive"`
		Domains          []domainSummary             `json:"domains"`
		DomainEdges      []architecture.DomainEdge   `json:"domainEdges,omitempty"`
		TotalDomainEdges int                         `json:"totalDomainEdges,omitempty"`
		Links            []string                    `json:"links"`
		TotalLinks       int                         `json:"totalLinks"`
	}{
		topologyScopeMCP: scope,
		Stats:            g.Stats,
		Coverage:         g.Coverage,
		TrafficSource:    g.TrafficSource,
		TrafficActive:    g.TrafficActive,
		Domains:          domains,
		DomainEdges:      domainEdges,
		TotalDomainEdges: len(g.DomainEdges),
		Links:            edges,
		TotalLinks:       len(g.Edges),
	}
}

// topologyWithScope is a graph plus its scope marker. topology.Topology has
// its own MarshalJSON, which an embedding struct would promote and so drop
// the marker; the marker's fields are appended to the graph's object instead.
// The pkg type stays as REST and Radar Hub use it.
type topologyWithScope struct {
	topo  *topology.Topology
	scope topologyScopeMCP
}

func (t topologyWithScope) MarshalJSON() ([]byte, error) {
	graph, err := json.Marshal(t.topo)
	if err != nil {
		return nil, err
	}
	marker, err := json.Marshal(t.scope)
	if err != nil {
		return nil, err
	}
	if len(graph) < 2 || graph[0] != '{' || graph[len(graph)-1] != '}' || len(marker) <= 2 {
		return nil, fmt.Errorf("topology scope: unexpected JSON shape")
	}
	if len(graph) == 2 {
		return marker, nil
	}
	out := make([]byte, 0, len(graph)+len(marker))
	out = append(out, graph[:len(graph)-1]...)
	out = append(out, ',')
	return append(out, marker[1:]...), nil
}

// deniedClusterScopedTopoKinds returns the set of cluster-scoped topology
// NodeKinds the calling user cannot list. Walks topology.ClusterScopedKinds
// (centralized table — see pkg/topology/cluster_scoped_kinds.go). Reuses
// canReadClusterScopedKind's per-user canI cache so subsequent topology
// calls within the same TTL don't re-SAR. Calico policy kinds are filtered
// separately by exact API group because both Calico APIs share one NodeKind.
func deniedClusterScopedTopoKinds(ctx context.Context) map[topology.NodeKind]bool {
	deny := make(map[topology.NodeKind]bool)
	for _, ck := range topology.ClusterScopedKinds {
		if ck.Kind == topology.KindNodeClass {
			continue
		}
		if topology.IsCalicoPolicyKind(ck.Kind) {
			continue
		}
		if !canReadClusterScopedKind(ctx, ck.Resource, ck.Group, "list") {
			deny[ck.Kind] = true
		}
	}
	return deny
}

func authorizedNamespacedTopoTuples(ctx context.Context, tuples []topology.SARTuple, group, resource string) map[topology.SARTuple]bool {
	allowed := map[topology.SARTuple]bool{}
	if len(tuples) == 0 {
		return allowed
	}
	if canReadInNamespace(ctx, group, resource, "", "list") {
		// A cluster-wide grant doesn't reach protected namespaces.
		protected := k8s.BlockedSecretNamespaces(pkgauth.UserFromContext(ctx), group, resource)
		for _, tuple := range tuples {
			if !slices.Contains(protected, tuple.Namespace) {
				allowed[tuple] = true
			}
		}
		return allowed
	}
	namespaces := make([]string, 0, len(tuples))
	for _, tuple := range tuples {
		namespaces = append(namespaces, tuple.Namespace)
	}
	for _, ns := range filterNamespacesByCanRead(ctx, group, resource, "list", namespaces) {
		allowed[topology.SARTuple{Group: group, Resource: resource, Namespace: ns}] = true
	}
	return allowed
}

func applyClusterScopedTopologyRBAC(ctx context.Context, topo *topology.Topology) {
	if topo == nil {
		return
	}
	topo.StripSecretsExcept(authorizedNamespacedTopoTuples(ctx, topo.SecretRBACTuples(), "", "secrets"))
	topo.StripKueueWorkloadsExcept(authorizedNamespacedTopoTuples(ctx, topo.KueueWorkloadRBACTuples(), "kueue.x-k8s.io", "workloads"))
	nodesBefore, edgesBefore := len(topo.Nodes), len(topo.Edges)
	if deny := deniedClusterScopedTopoKinds(ctx); len(deny) > 0 {
		topo.StripNodeKinds(deny)
	}
	allowedCalico := make(map[topology.SARTuple]bool)
	for _, tuple := range topo.CalicoPolicyRBACTuples() {
		if canReadInNamespace(ctx, tuple.Group, tuple.Resource, tuple.Namespace, "list") {
			allowedCalico[tuple] = true
		}
	}
	topo.StripCalicoPoliciesExcept(allowedCalico)
	allowedNodeClasses := make(map[topology.SARTuple]bool)
	for _, tuple := range topo.NodeClassRBACTuples() {
		if canReadInNamespace(ctx, tuple.Group, tuple.Resource, "", "list") {
			allowedNodeClasses[tuple] = true
		}
	}
	topo.StripNodeClassesExcept(allowedNodeClasses)

	// Cluster-scoped Crossplane XR/MR nodes carry unbounded provider CRD kinds
	// the fixed denylist can't cover; authorize each by its exact GVR.
	allowedDynamic := make(map[topology.SARTuple]bool)
	for _, tuple := range topo.ClusterScopedDynamicRBACTuples() {
		if canReadInNamespace(ctx, tuple.Group, tuple.Resource, "", "list") {
			allowedDynamic[tuple] = true
		}
	}
	topo.StripClusterScopedDynamicExcept(allowedDynamic)
	if len(topo.Nodes) < nodesBefore || len(topo.Edges) < edgesBefore {
		// Keep the omission visible without revealing which forbidden
		// cluster-scoped APIs or resources exist.
		topo.Warnings = append(topo.Warnings,
			"Some cluster-scoped topology detail was omitted because access could not be confirmed.")
	}
}

// topologySummary is an LLM-friendly text representation of the topology.
type topologySummary struct {
	Namespaces              []nsSummary   `json:"namespaces"`
	Problems                []string      `json:"problems,omitempty"`
	Stats                   topologyStats `json:"stats"`
	Warnings                []string      `json:"warnings,omitempty"`
	LargeCluster            bool          `json:"largeCluster,omitempty"`
	HiddenKinds             []string      `json:"hiddenKinds,omitempty"`
	RequiresNamespaceFilter bool          `json:"requiresNamespaceFilter,omitempty"`
	CRDDiscoveryStatus      string        `json:"crdDiscoveryStatus,omitempty"`
	EstimatedNodes          int           `json:"estimatedNodes,omitempty"`
	SummaryMode             bool          `json:"summaryMode,omitempty"`
	topologyScopeMCP
}

type nsSummary struct {
	Namespace string   `json:"namespace"`
	Chains    []string `json:"chains"`
}

type topologyStats struct {
	Nodes int `json:"nodes"`
	Edges int `json:"edges"`
}

func buildTopologySummary(topo *topology.Topology) topologySummary {
	// Build lookup maps
	nodeByID := make(map[string]*topology.Node, len(topo.Nodes))
	for i := range topo.Nodes {
		nodeByID[topo.Nodes[i].ID] = &topo.Nodes[i]
	}

	// Build adjacency: source → targets
	children := make(map[string][]string)
	parents := make(map[string][]string)
	for _, e := range topo.Edges {
		children[e.Source] = append(children[e.Source], e.Target)
		parents[e.Target] = append(parents[e.Target], e.Source)
	}

	// Find root nodes (no incoming edges)
	roots := make(map[string]bool)
	for _, n := range topo.Nodes {
		if len(parents[n.ID]) == 0 {
			roots[n.ID] = true
		}
	}

	// Walk chains from roots, group by namespace
	visited := make(map[string]bool)
	nsChains := make(map[string][]string)
	var problems []string

	for _, n := range topo.Nodes {
		if !roots[n.ID] || visited[n.ID] {
			continue
		}
		chain := walkChain(n.ID, nodeByID, children, visited, 0)
		if chain == "" {
			continue
		}
		ns := nodeNamespace(nodeByID[n.ID])
		nsChains[ns] = append(nsChains[ns], chain)
	}

	// Also walk any unvisited nodes (cycles or isolated nodes)
	for _, n := range topo.Nodes {
		if visited[n.ID] {
			continue
		}
		desc := describeNode(&n)
		ns := nodeNamespace(&n)
		nsChains[ns] = append(nsChains[ns], desc)
		visited[n.ID] = true
	}

	// Detect problems
	for _, n := range topo.Nodes {
		if n.Status == topology.StatusUnhealthy || n.Status == topology.StatusDegraded {
			problems = append(problems, fmt.Sprintf("%s %s: %s", n.Kind, n.Name, n.Status))
		}
	}

	// Build sorted namespace list
	sortedNs := make([]string, 0, len(nsChains))
	for ns := range nsChains {
		sortedNs = append(sortedNs, ns)
	}
	sort.Strings(sortedNs)
	namespaces := make([]nsSummary, 0, len(sortedNs))
	for _, ns := range sortedNs {
		namespaces = append(namespaces, nsSummary{
			Namespace: ns,
			Chains:    nsChains[ns],
		})
	}

	return topologySummary{
		Namespaces:              namespaces,
		Problems:                problems,
		Stats:                   topologyStats{Nodes: len(topo.Nodes), Edges: len(topo.Edges)},
		Warnings:                topo.Warnings,
		LargeCluster:            topo.LargeCluster,
		HiddenKinds:             topo.HiddenKinds,
		RequiresNamespaceFilter: topo.RequiresNamespaceFilter,
		CRDDiscoveryStatus:      topo.CRDDiscoveryStatus,
		EstimatedNodes:          topo.EstimatedNodes,
		SummaryMode:             topo.SummaryMode,
	}
}

// walkChain recursively describes a resource chain from a root node.
func walkChain(nodeID string, nodeByID map[string]*topology.Node, children map[string][]string, visited map[string]bool, depth int) string {
	if depth > 10 || visited[nodeID] {
		return ""
	}
	visited[nodeID] = true

	node, ok := nodeByID[nodeID]
	if !ok {
		return ""
	}

	desc := describeNode(node)
	kids := children[nodeID]
	if len(kids) == 0 {
		return desc
	}

	// For single-child chains, flatten into arrows
	if len(kids) == 1 {
		childDesc := walkChain(kids[0], nodeByID, children, visited, depth+1)
		if childDesc != "" {
			return desc + " → " + childDesc
		}
		return desc
	}

	// For multiple children, list them
	var childDescs []string
	for _, kid := range kids {
		childDesc := walkChain(kid, nodeByID, children, visited, depth+1)
		if childDesc != "" {
			childDescs = append(childDescs, childDesc)
		}
	}
	if len(childDescs) == 0 {
		return desc
	}
	if len(childDescs) == 1 {
		return desc + " → " + childDescs[0]
	}
	return desc + " → [" + strings.Join(childDescs, ", ") + "]"
}

func describeNode(n *topology.Node) string {
	desc := fmt.Sprintf("%s/%s", n.Kind, n.Name)

	// Add status annotation for unhealthy nodes
	if n.Status == topology.StatusUnhealthy {
		desc += " (unhealthy)"
	} else if n.Status == topology.StatusDegraded {
		desc += " (degraded)"
	} else if suspended, _ := n.Data["suspended"].(bool); suspended || (n.Kind == topology.KindApplication && n.Data["healthStatus"] == "Suspended") {
		desc += " (suspended)"
	}

	// Add useful data annotations
	if n.Data != nil {
		if ready, ok := n.Data["readyReplicas"]; ok {
			if desired, ok2 := n.Data["replicas"]; ok2 {
				desc += fmt.Sprintf(" (%v/%v ready)", ready, desired)
			}
		}
		if host, ok := n.Data["host"]; ok && host != "" {
			desc += fmt.Sprintf(" [%v]", host)
		}
	}

	return desc
}

func nodeNamespace(n *topology.Node) string {
	if n.Data != nil {
		if ns, ok := n.Data["namespace"].(string); ok && ns != "" {
			return ns
		}
	}
	return "(cluster)"
}

// resolveEventTypeFilter maps the get_events type input to the corev1 Event
// Type value to keep ("" = keep everything). Default is all types — the tool
// is named for events, not warnings, and dedup sorts Warning groups first so
// "all" still leads with what matters while a healthy namespace shows its
// lifecycle timeline instead of an empty result.
func resolveEventTypeFilter(t string) (string, error) {
	switch strings.ToLower(t) {
	case "", "all":
		return "", nil // no filter — all event types (the default)
	case "warning":
		return "Warning", nil
	case "normal":
		return "Normal", nil
	default:
		return "", fmt.Errorf("invalid type %q: use all (default), Warning, or Normal", t)
	}
}

func handleGetEvents(ctx context.Context, req *mcp.CallToolRequest, input eventsInput) (*mcp.CallToolResult, any, error) {
	cache := k8s.BoundOrCurrent(ctx).ResourceCache()
	if cache == nil {
		if !k8s.StillBound(ctx) {
			return nil, nil, errConnectionChanged()
		}
		return nil, nil, errNotConnected()
	}

	if cache.Events() == nil {
		return nil, nil, fmt.Errorf("insufficient permissions to list events")
	}

	var requested []string
	if input.Namespace != "" {
		requested = []string{input.Namespace}
	}
	allowed, failed := filterNamespacesForUserWithStatus(ctx, requested)
	if failed {
		// Not a denial: an empty list marked accessDenied would tell the
		// agent the caller has no access when Radar just couldn't check.
		return nil, nil, errNamespaceCheckFailed()
	}
	if allowed != nil && len(allowed) == 0 {
		// Wrap the empty result so capped + uncapped + denied agree on wire shape.
		// The marker lets a consumer tell "nothing recorded" from "not readable";
		// without it an empty list would pass as a checked negative.
		return toJSONResult(getEventsResponseMCP{Events: []aicontext.DeduplicatedEvent{}, AccessDenied: true})
	}

	limit := 20
	if input.Limit > 0 {
		limit = min(input.Limit, 100)
	}

	// Filter by event type. Default keeps all types (empty eventType); dedup
	// sorts Warning groups ahead of Normal, so the default leads with
	// warnings while still surfacing lifecycle timeline for a healthy
	// resource instead of an empty result. type=Warning/Normal narrow it.
	eventType, err := resolveEventTypeFilter(input.Type)
	if err != nil {
		return nil, nil, err
	}

	// Deduplicate directly from compact EventViews so even an unfiltered call
	// across all namespaces never materializes *corev1.Event objects.
	dedup := aicontext.NewEventDeduplicator(0, limit)
	visit := func(ev k8score.EventView) bool {
		if eventType != "" && ev.Type() != eventType {
			return true
		}
		if input.Kind != "" && !strings.EqualFold(ev.InvolvedKind(), input.Kind) {
			return true
		}
		if input.Name != "" && ev.InvolvedName() != input.Name {
			return true
		}
		dedup.Add(ev.Type(), ev.Reason(), ev.Message(), ev.LastTimestamp(), ev.OccurrenceCount(), "", "", "", "", "")
		return true
	}

	switch {
	case input.Namespace != "":
		err = cache.ForEachEvent(input.Namespace, visit)
	case allowed != nil:
		// Namespace-restricted user, no explicit pick: aggregate across allowed.
		for _, ns := range allowed {
			if listErr := cache.ForEachEvent(ns, visit); listErr != nil {
				err = listErr
				break
			}
		}
	default:
		err = cache.ForEachEvent("", visit)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list events: %w", err)
	}

	// The helper cap is the caller's limit, so the documented limit range is
	// real (a fixed internal 20 used to make 21-100 silently unreachable),
	// and the pre-cap total makes truncation visible instead of silent.
	deduplicated, totalGroups := dedup.FinishEvents()
	if deduplicated == nil {
		deduplicated = []aicontext.DeduplicatedEvent{} // "events":[], not null
	}

	// Always wrap into the response struct so capped + uncapped agree on
	// wire shape ({events: [...], narrowHint?: "..."}).
	resp := getEventsResponseMCP{Events: deduplicated}
	if input.Namespace == "" && len(allowed) > 0 {
		resp.PartialScope = true
		resp.ScopeNamespaces = slices.Sorted(slices.Values(allowed))
	}
	if totalGroups > len(deduplicated) {
		hint := fmt.Sprintf(
			"returned %d of %d deduplicated event groups — narrow with namespace=, kind=, or name=",
			len(deduplicated), totalGroups,
		)
		if limit < 100 {
			hint += ", or raise limit (cap 100)"
		}
		resp.NarrowHint = hint
	}
	return toJSONResult(resp)
}

type getEventsResponseMCP struct {
	Events     []aicontext.DeduplicatedEvent `json:"events"`
	NarrowHint string                        `json:"narrowHint,omitempty"`
	// AccessDenied is set when the requested namespace is outside the caller's
	// allowed set, so an empty Events list is a denial rather than an absence.
	AccessDenied bool `json:"accessDenied,omitempty"`
	// PartialScope is set when a cluster-wide request was narrowed to the
	// namespaces the caller may read. Without it an empty Events list from a
	// narrowed read would pass as a clean bill of health for the whole cluster.
	// ScopeNamespaces names what was actually read.
	PartialScope    bool     `json:"partialScope,omitempty"`
	ScopeNamespaces []string `json:"scopeNamespaces,omitempty"`
}

func handleGetPodLogs(ctx context.Context, req *mcp.CallToolRequest, input podLogsInput) (*mcp.CallToolResult, any, error) {
	if !checkNamespaceAccess(ctx, input.Namespace) {
		return nil, nil, fmt.Errorf("forbidden: no access to namespace %q", input.Namespace)
	}

	clientset := k8s.ClientFromContext(ctx)
	if clientset == nil {
		return nil, nil, errNotConnected()
	}

	tailLines := int64(200)
	if input.TailLines > 0 {
		tailLines = int64(input.TailLines)
	}
	if err := validateLogGrep(input.Grep); err != nil {
		return nil, nil, err
	}
	sinceSeconds, err := parseLogsSince(input.Since)
	if err != nil {
		return nil, nil, err
	}

	opts := &corev1.PodLogOptions{
		TailLines:    &tailLines,
		SinceSeconds: sinceSeconds,
		Previous:     input.Previous,
	}
	if input.Container != "" {
		opts.Container = input.Container
	} else {
		// Pin an unambiguous container so the returned evidence names the stream
		// actually requested. Pod metadata may be forbidden while pods/log is
		// allowed; preserve that read without inventing a container identity.
		pod, err := clientset.CoreV1().Pods(input.Namespace).Get(ctx, input.Name, metav1.GetOptions{})
		if err == nil && len(pod.Spec.Containers) == 1 {
			opts.Container = pod.Spec.Containers[0].Name
		}
	}

	stream, err := clientset.CoreV1().Pods(input.Namespace).GetLogs(input.Name, opts).Stream(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get logs for %s/%s: %w", input.Namespace, input.Name, err)
	}
	defer stream.Close()

	data, err := io.ReadAll(stream)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read logs: %w", err)
	}
	if k8score.IsLogsUnavailableNotice(string(data)) {
		return nil, nil, fmt.Errorf("logs for %s/%s: %w. The node usually answers this way after the container or its log file has been removed; it can also mean its container runtime was briefly unreachable", input.Namespace, input.Name, k8score.ErrLogsUnavailable)
	}

	// Warning and narrowing heuristics operate on the fetched stream,
	// independently of response filtering.
	rawLines := countLines(string(data))
	filtered, err := radarlogs.FilterLogsByPattern(string(data), input.Grep)
	if err != nil {
		return nil, nil, formatLogGrepError(err)
	}

	warnings := computePodLogsWarnings(ctx, input.Namespace, input.Name, opts.Container, input.Previous, rawLines)
	var narrowHint string
	// Heuristic: if we received tailLines or more raw lines, the kubectl
	// stream was likely capped (there may be older lines we didn't fetch).
	if int64(rawLines) >= tailLines {
		// Kubernetes requires a single container per pod log stream, so
		// container= can never narrow an already-succeeded get_pod_logs read.
		narrowHint = logStreamTailNarrowHint(false, tailLines, sinceSeconds != nil, strings.TrimSpace(input.Grep) != "", true)
	}
	return toJSONResult(podLogsResponseMCP{
		FilteredLogs: filtered,
		Container:    opts.Container,
		NarrowHint:   narrowHint,
		Warnings:     warnings,
	})
}

// computePodLogsWarnings inspects the pod's status to surface common
// pitfalls in interpreting an empty/short logs response:
//
//   - when the pod isn't Running, application logs are usually unavailable
//     because the container hasn't started yet. The agent thinks the app
//     isn't writing logs when actually the pod is still scheduling/pulling.
//   - when a container has restarted (restartCount > 0) and the caller didn't
//     pass previous=true, the current container's logs are likely the
//     next-crash in progress; the error that killed the last container is in
//     previous.
//   - when that previous log is empty, its absence isn't evidence of health
//     and must not be used to infer a cause.
//
// Best-effort — if the pod can't be fetched, return no warnings rather than
// failing the logs call (the caller already has whatever logs we returned).
func computePodLogsWarnings(ctx context.Context, namespace, name, container string, previous bool, rawLines int) []string {
	cache := k8s.BoundOrCurrent(ctx).ResourceCache()
	if cache == nil {
		return nil
	}
	obj, err := k8s.FetchResource(cache, "pods", namespace, name)
	if err != nil {
		return nil
	}
	pod, ok := obj.(*corev1.Pod)
	if !ok {
		return nil
	}

	var out []string

	if pod.Status.Phase != corev1.PodRunning && pod.Status.Phase != corev1.PodSucceeded {
		out = append(out, fmt.Sprintf(
			"Pod is in phase `%s`; application logs are typically unavailable until containers start. Inspect scheduling/pull state via `diagnose` (kind=pod), `get_resource` with include=events, or check pod conditions for the underlying blocker.",
			pod.Status.Phase,
		))
	}

	statuses := pod.Status.ContainerStatuses
	if container != "" {
		statuses = filterContainerStatuses(statuses, container)
	}
	if cs := pickCrashIndicator(statuses); cs != nil {
		if !previous {
			reason := cs.LastTerminationState.Terminated.Reason
			if reason == "" {
				reason = "(reason unset)"
			}
			out = append(out, fmt.Sprintf(
				"Container `%s` has restarted %d time(s); last termination: `%s` (exit code %d). The error that triggered the previous crash is in the previous container's logs — call again with `previous: true`%s.",
				cs.Name,
				cs.RestartCount,
				reason,
				cs.LastTerminationState.Terminated.ExitCode,
				crashloopSuffix(rawLines),
			))
		} else if rawLines == 0 {
			out = append(out, emptyCrashLogWarning(cs))
		}
	}

	return out
}

// pickCrashIndicator returns the first container with restartCount > 0 that has
// a recorded previous termination, or nil when no container has crashed. The
// previous termination may have an empty reason; the caller renders that.
func pickCrashIndicator(statuses []corev1.ContainerStatus) *corev1.ContainerStatus {
	for i := range statuses {
		cs := &statuses[i]
		if cs.RestartCount == 0 {
			continue
		}
		if cs.LastTerminationState.Terminated == nil {
			continue
		}
		return cs
	}
	return nil
}

func filterContainerStatuses(statuses []corev1.ContainerStatus, name string) []corev1.ContainerStatus {
	for i := range statuses {
		if statuses[i].Name == name {
			return statuses[i : i+1]
		}
	}
	return nil
}

func emptyCrashLogWarning(cs *corev1.ContainerStatus) string {
	reason := cs.LastTerminationState.Terminated.Reason
	if reason == "" {
		reason = "(reason unset)"
	}
	return fmt.Sprintf(
		"No crash log was captured for the previous instance of container `%s`; the last recorded termination was `%s` (exit code %d). This is an absence of evidence, not evidence of health — do NOT infer a root cause from the empty log. Inspect `get_events`, `diagnose` (recent spec changes), and pod conditions instead.",
		cs.Name,
		reason,
		cs.LastTerminationState.Terminated.ExitCode,
	)
}

func crashloopSuffix(rawLines int) string {
	if rawLines == 0 {
		return " (current logs returned empty — likely captured between restarts)"
	}
	return ""
}

// countLines returns the number of newline-delimited lines in s, treating
// a trailing newline as a terminator (not a separate line). Used to detect
// stream truncation before grep filtering rewrites TotalLines.
func countLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

// podLogsResponseMCP embeds FilteredLogs so the JSON shape stays identical
// except for stream identity, narrowing hints, and warnings.
type podLogsResponseMCP struct {
	radarlogs.FilteredLogs
	Container  string   `json:"container,omitempty"`
	NarrowHint string   `json:"narrowHint,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
}

func handleListNamespaces(ctx context.Context, req *mcp.CallToolRequest, input struct{}) (*mcp.CallToolResult, any, error) {
	cache := k8s.BoundOrCurrent(ctx).ResourceCache()
	if cache == nil {
		if !k8s.StillBound(ctx) {
			return nil, nil, errConnectionChanged()
		}
		return nil, nil, errNotConnected()
	}

	lister := cache.Namespaces()
	if lister == nil {
		return nil, nil, fmt.Errorf("insufficient permissions to list namespaces")
	}

	namespaces, err := lister.List(labels.Everything())
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list namespaces: %w", err)
	}

	// Filter to the user's allowed namespaces. nil = no filter (auth off /
	// cluster-admin). Empty = no access (return []).
	allowed := filterNamespacesForUser(ctx, nil)
	if allowed != nil {
		set := make(map[string]bool, len(allowed))
		for _, ns := range allowed {
			set[ns] = true
		}
		filtered := namespaces[:0]
		for _, ns := range namespaces {
			if set[ns.Name] {
				filtered = append(filtered, ns)
			}
		}
		namespaces = filtered
	}

	result := make([]map[string]any, 0, len(namespaces))
	for _, ns := range namespaces {
		entry := map[string]any{
			"name":   ns.Name,
			"status": string(ns.Status.Phase),
		}
		if len(ns.Labels) > 0 {
			entry["labels"] = ns.Labels
		}
		result = append(result, entry)
	}

	return toJSONResult(result)
}

func handleIssuesTool(ctx context.Context, _ *mcp.CallToolRequest, input issuesInput) (*mcp.CallToolResult, any, error) {
	blockerView := input.View == "blockers"
	if err := issues.ValidateSchedulingBlockerQuery(blockerView, input.Blocker, input.After); err != nil {
		return nil, nil, err
	}
	conn := k8s.BoundOrCurrent(ctx)
	provider := issues.NewCacheProviderFor(conn)
	if provider == nil {
		return nil, nil, errNotConnected()
	}
	var allowedNamespaces []string
	if input.Namespace != "" {
		if !checkNamespaceAccess(ctx, input.Namespace) {
			// Explicit denial must NOT read as "[] = nothing broken" — for an
			// agent that's an unauthorized → healthy trust gap. Surface it.
			return nil, nil, fmt.Errorf("forbidden: no access to namespace %q", input.Namespace)
		}
		allowedNamespaces = []string{input.Namespace}
	} else {
		allowedNamespaces = filterNamespacesForUser(ctx, nil)
		if allowedNamespaces != nil && len(allowedNamespaces) == 0 {
			return toJSONResult(issuesapi.Response{Issues: []issuesapi.Issue{}, SchedulingBlockerView: input.View == "blockers"})
		}
	}
	severities, err := parseSeverityList(input.Severity)
	if err != nil {
		return nil, nil, err
	}
	filters := issues.Filters{
		Severities: severities,
		Kinds:      splitCSVStr(input.Kind),
		Limit:      input.Limit,
		Namespaces: allowedNamespaces,
		// Agents get the grouped issue model — structured triage objects,
		// not per-pod evidence rows they'd have to re-aggregate. Raw object
		// state stays available via get_resource / get_events.
		Grouped: true,
		CanReadClusterScoped: func(kind, group string) bool {
			return canReadClusterScopedKind(ctx, kind, group, "list")
		},
		CanReadRelated:  issueRelatedResourceAccess(ctx),
		CanReadSubject:  issueSubjectAccess(ctx),
		CanReadEvidence: issueEvidenceAccess(ctx),
	}
	if input.Filter != "" {
		f, err := filter.CachedIssueFilter(input.Filter)
		if err != nil {
			return nil, nil, fmt.Errorf("filter: %w", err)
		}
		filters.Filter = f
	}
	composeFilters := filters
	if blockerView {
		provider.ReadSchedulingBlockerEvidence(ctx)
		composeFilters.Severities = nil
		composeFilters.FoldSchedulingAvailability = true
	}
	composeFilters.Limit = issues.NoLimit
	composeFilters.Filter = nil
	out, stats := issues.ComposeWithStats(provider, composeFilters)
	helmIssues, helmUnchecked, helmIncomplete := nativeHelmIssuesForContext(ctx, input.Namespace, filters)
	var resp issues.ListResponse
	if blockerView {
		resp = issues.ProjectSchedulingBlockerList(out, stats, filters, helmIssues, provider, input.Blocker, input.After)
	} else {
		out, stats = issues.MergeExternalIssues(out, stats, filters, helmIssues)
		resp = issues.NewListResponse(out, stats)
	}
	if helmIncomplete {
		resp.UncheckedSources = append(resp.UncheckedSources, helm.SplitProtected(helmUnchecked)...)
	}
	resp.ClusterContext = provider.ClusterContextForIssues(allowedNamespaces, resp.Issues, func(group, resource, namespace string) bool {
		return checkNamespaceAccess(ctx, namespace) && canReadInNamespace(ctx, group, resource, namespace, "list")
	})
	// Per-issue change correlation (single-namespace responses): each
	// critical and warning issue (criticals first under a shared cap)
	// carries either its correlated non-status changes or an explicit
	// no_recent_changes marker — deterministic per-subject evidence the
	// global recent_changes list can't bind to individual issues. It runs
	// first because it can withdraw an issue's timing, which the
	// recent_changes reason below reads.
	if len(allowedNamespaces) == 1 && (!blockerView || input.Blocker != "") {
		attachIssueChangeCorrelation(ctx, &resp)
	}
	if !blockerView && len(allowedNamespaces) == 1 && stats.TotalMatched == len(out) && meaningfulchanges.IssueChangesQueryEligible(input.Kind, input.Filter, input.Severity) {
		if recentChangesReason := meaningfulchanges.IssueChangesReason(out); recentChangesReason != "" {
			recentResult, err := meaningfulchanges.Recent(ctx, meaningfulchanges.Query{
				Namespaces: []string{allowedNamespaces[0]},
				Since:      meaningfulchanges.DefaultSince,
				Limit:      meaningfulchanges.IssueChangesFetchLimit(recentChangesReason),
				FieldLimit: meaningfulchanges.DefaultFieldLimit,
				// Per-kind RBAC before ranking and the cut, so priority/recap
				// see the visible set.
				Allow:  recentChangeReadFilter(ctx),
				Viewer: recentChangeViewer(ctx),
			})
			if err != nil {
				resp.RecentChangesError = err.Error()
			} else {
				meaningfulchanges.ApplyIssueChanges(&resp, recentResult, out, recentChangesReason,
					meaningfulchanges.IssueSeveritySetComplete(severities), callerReadsAllNamespaces(ctx))
			}
		}
	}
	if len(allowedNamespaces) == 1 {
		if clusterScoped := mcpClusterScopedChanges(ctx, allowedNamespaces[0], meaningfulchanges.DefaultSince, true); clusterScoped.Informative() {
			resp.ClusterScopedChanges = clusterScoped
		}
	}
	// Steering hint when the issue list was capped (MCP-only).
	if input.Blocker == "" && resp.TotalMatched > resp.Total {
		resp.NarrowHint = fmt.Sprintf(
			"returned %d of %d issues — narrow with namespace=, kind=, severity=critical, add filter= CEL, or raise limit (cap 1000)",
			resp.Total, resp.TotalMatched,
		)
	}
	if resp.ClusterContext != nil && resp.ClusterContext.DNSConfig != nil && resp.ClusterContext.DNSConfig.Hint != "" {
		if resp.NarrowHint != "" {
			resp.NarrowHint += "; "
		}
		resp.NarrowHint += resp.ClusterContext.DNSConfig.Hint
	}
	if resp.ClusterContext != nil && resp.ClusterContext.ActiveChaos != nil && resp.ClusterContext.ActiveChaos.Hint != "" {
		if resp.NarrowHint != "" {
			resp.NarrowHint += "; "
		}
		resp.NarrowHint += resp.ClusterContext.ActiveChaos.Hint
	}
	if result := conn.CachedPermissionResult(); result != nil {
		if visibility := k8s.BuildVisibilitySummary(result, k8s.VisibilityNamespace(allowedNamespaces)); visibility != nil {
			resp.Visibility = visibility
		}
	}
	if blockerView && !k8s.StillBound(ctx) {
		return nil, nil, errConnectionChanged()
	}
	return toJSONResult(resp)
}

func nativeHelmIssuesForContext(ctx context.Context, namespace string, filters issues.Filters) (found []issues.Issue, unchecked issuesapi.UncheckedSource, incomplete bool) {
	if !issues.KindFilterIncludes(filters.Kinds, "HelmRelease", "helmreleases") {
		return nil, unchecked, false
	}
	ctx = k8s.CaptureConnection(ctx)
	helmClient := helm.GetClient(ctx)
	if helmClient == nil {
		return nil, unchecked, false
	}
	user := userFromContext(ctx)
	var requested []string
	if namespace != "" {
		requested = []string{namespace}
	}
	// Helm's storage is read live, not from the cache the --namespace-scope pin
	// already limits, so the pin applies here explicitly.
	requested, inPin := clampToNamespacePin(ctx, requested)
	if !inPin {
		return nil, unchecked, false
	}
	helmNamespaces := filterNamespacesForUser(ctx, requested)
	checked := true
	var unread []string
	if helmNamespaces == nil {
		helmNamespaces, checked, unread = resolveHelmStorageScope(ctx, "")
	}
	releases, err := helmClient.ListIssueReleasesAcrossNamespaces(ctx, helmNamespaces, user)
	username, groups := "", []string(nil)
	if user != nil {
		username, groups = user.Username, user.Groups
	}
	unchecked, incomplete = helm.ReportIssueRead(ctx, err, username, groups, helmNamespaces)
	// Namespaces left out because the caller can't read Helm's storage there
	// were never read, and list_helm_releases still lists their releases.
	if !errors.Is(ctx.Err(), context.Canceled) {
		unchecked, incomplete = helm.AddUnreadNamespaces(unchecked, incomplete, unread, checked)
	}
	return issues.NativeHelmReleaseIssues(releases, time.Now()), unchecked, incomplete
}

func parseSeverityList(v string) ([]issues.Severity, error) {
	if v == "" {
		return nil, nil
	}
	var out []issues.Severity
	for _, p := range strings.Split(v, ",") {
		switch strings.ToLower(strings.TrimSpace(p)) {
		case "":
			continue
		case "critical":
			out = append(out, issues.SeverityCritical)
		case "warning":
			out = append(out, issues.SeverityWarning)
		default:
			return nil, fmt.Errorf("unknown severity %q (want: critical, warning)", p)
		}
	}
	return out, nil
}

func splitCSVStr(v string) []string {
	if v == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(v, ",") {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// mcpSearchKindRBAC mirrors the REST exact-kind gate for namespaced searches.
func mcpSearchKindRBAC(ctx context.Context) func([]string, string, string) ([]string, []string, []string) {
	budget := new(atomic.Int32)
	budget.Store(readscope.MaxAccessChecks)
	return func(namespaces []string, group, resource string) (allowed, denied, unchecked []string) {
		user, perms := resolveUserPerms(ctx)
		if user == nil {
			return namespaces, nil, nil
		}
		rest, blocked, narrowed := k8s.WithoutBlockedSecretNamespaces(k8s.BoundOrCurrent(ctx), user, group, resource, namespaces)
		// Search only reads cached Secrets. With collection disabled,
		// leave its collection gap intact.
		if narrowed && rest != nil {
			defer func() { denied = append(denied, blocked...) }()
			namespaces = rest
		}
		return readscope.ClusterFirstNamespaceAccess(ctx, namespaces, budget,
			func(ns string) (bool, bool) {
				if perms == nil {
					return false, false
				}
				return perms.CanI("list", group, resource, ns)
			},
			func(ns string) (bool, bool) {
				return canReadInNamespaceDecision(ctx, group, resource, ns, "list")
			})
	}
}

// mcpSearchKindAccess mirrors Server.searchKindAccess for MCP. nil when auth
// is off.
func mcpSearchKindAccess(ctx context.Context, gate func([]string, string, string) ([]string, []string, []string)) *search.DynamicKindAccess {
	if user, _ := resolveUserPerms(ctx); user == nil {
		return nil
	}
	return &search.DynamicKindAccess{
		ClusterWide: func(group, resource string) (bool, bool) {
			_, denied, unchecked := gate(nil, group, resource)
			return len(denied) == 0 && len(unchecked) == 0, len(unchecked) == 0
		},
		InNamespaces: func(group, resource string, namespaces []string) ([]string, []string) {
			allowed, _, unchecked := gate(namespaces, group, resource)
			return allowed, unchecked
		},
	}
}

func handleSearch(ctx context.Context, req *mcp.CallToolRequest, input searchInput) (*mcp.CallToolResult, any, error) {
	conn := k8s.BoundOrCurrent(ctx)
	provider := search.NewCacheProviderFor(conn)
	if provider == nil {
		return nil, nil, errNotConnected()
	}
	query := input.Query
	if query == "" {
		return nil, nil, fmt.Errorf("query is required")
	}
	parsed := search.Parse(query)
	if input.Namespace != "" {
		parsed.NSFilter = []string{input.Namespace}
	}
	ceiling, namespaceCheckFailed := filterNamespacesForUserWithStatus(ctx, nil)

	var include search.IncludeMode
	switch input.Include {
	case "", "summary":
		include = search.IncludeSummary
	case "raw":
		include = search.IncludeRaw
	case "none":
		include = search.IncludeNone
	default:
		return nil, nil, fmt.Errorf("unknown include=%q (want: summary, raw, none)", input.Include)
	}

	kindRBAC := mcpSearchKindRBAC(ctx)
	opts := search.Options{
		TypedKindAccess: kindRBAC,
		Limit:           input.Limit,
		Include:         include,
		CanReadClusterScoped: func(kind, group, resource string) (bool, bool) {
			return canReadInNamespaceDecision(ctx, group, resource, "", "list")
		},
		DynamicKindAccess: mcpSearchKindAccess(ctx, kindRBAC),
	}
	var pin *string
	if k8s.ForceNamespaceScope {
		target := conn.NamespaceScopeTarget()
		pin = &target
	}
	opts.Selection = search.SelectNamespaces(provider, parsed, readscope.NamespaceAccess{Namespaces: ceiling, Checked: !namespaceCheckFailed}, pin)
	opts.NamespaceCheckFailed = namespaceCheckFailed
	scanNamespaces := opts.Selection.Namespaces
	if input.Filter != "" {
		f, err := filter.CachedObjectFilter(input.Filter)
		if err != nil {
			return nil, nil, fmt.Errorf("filter: %w", err)
		}
		opts.Filter = f
	}
	// Search uses the dual-index variant: hits are mixed-kind (a single
	// query can return both namespaced Pods and cluster-scoped Nodes),
	// so a single namespace-scoped issue index zeroes issueCount on
	// cluster-scoped hits whose problems live at namespace="". The
	// builder routes per-hit by scope; CanReadClusterScoped above
	// already gates which cluster-scoped kinds are reachable.
	if !contextNone(input.Context) {
		builder, cancel := summarycontext.WithBudget(ctx, func(ctx context.Context) summarycontext.Builder {
			return newSearchSummaryContextBuilder(ctx, scanNamespaces)
		})
		defer cancel()
		opts.SummaryBuilder = search.SummaryBuilderFunc(builder)
	}
	result, err := search.Search(ctx, provider, parsed, opts)
	if errors.Is(err, search.ErrConnectionChanged) || (err == nil && !provider.Current()) {
		return nil, nil, errSearchConnectionChanged
	}
	if err != nil {
		return nil, nil, err
	}
	response := searchResponseMCP{Result: result}
	if result.TotalMatched > result.Total {
		response.NarrowHint = fmt.Sprintf(
			"returned %d of %d hits — narrow with modifiers (kind:, ns:, label:k=v, image:), tighten the query, add a filter= CEL expression, or raise limit (cap 500)",
			result.Total, result.TotalMatched,
		)
	}
	response.CoverageHint = searchCoverageHint(result, len(parsed.KindFilter) > 0, opts.Filter != nil && opts.Filter.ReferencesType())
	if ipOnlyQuery(parsed) && input.Filter == "" && result.TotalMatched == result.Total {
		response.IPHint = searchIPHint(parsed.Tokens[0], result.Hits)
	}
	return toJSONResult(response)
}

// searchResponseMCP embeds search.Result so the JSON shape stays identical
// except for the added hints: narrowHint when the hit limit cut the result,
// coverageHint whenever it is partial, empty and narrowed, or has hits that
// Radar's namespace collection or pin limited. Hints serialize before hits so
// agents read the limits before interpreting the matches.
type searchResponseMCP struct {
	CoverageHint string `json:"coverageHint,omitempty"`
	IPHint       string `json:"ipHint,omitempty"`
	NarrowHint   string `json:"narrowHint,omitempty"`
	search.Result
}

// ipOnlyQuery reports a query of one IP address alone: no other term (tokens
// are AND'd, so a second IP hides each one's holder), modifier or namespace
// scope that could hide the Pod, Service or Node holding it.
func ipOnlyQuery(q search.Query) bool {
	return len(q.Tokens) == 1 && len(q.IPTokens()) == 1 &&
		len(q.KindFilter) == 0 && len(q.NSFilter) == 0 && len(q.LabelFilter) == 0 && len(q.ImageFilter) == 0
}

// searchIPHint says when no hit of an untruncated one-IP search currently
// holds the address, so a hit that only mentions it (a ConfigMap, a Pod's
// hostIP) or an exited pod that once held it isn't read as its holder.
// coverageHint qualifies it the same way it qualifies any absence.
func searchIPHint(ip string, hits []search.Hit) string {
	held := slices.ContainsFunc(hits, func(h search.Hit) bool {
		return slices.ContainsFunc(h.Matched, func(m search.MatchedField) bool {
			return m.Token == ip && strings.HasPrefix(m.Site, "ip:") && m.Site != "ip:exitedPodIP"
		})
	})
	if held {
		return ""
	}
	return fmt.Sprintf("no running Pod, Service or Node in Radar's view holds %s; other hits only mention it or held it "+
		"before. Pod IPs are reused, a deleted pod's IP no longer resolves, and the address may be outside the cluster", ip)
}

// toJSONResult marshals data into a text content MCP result.
func toJSONResult(data any) (*mcp.CallToolResult, any, error) {
	b, err := json.Marshal(data)
	if err != nil {
		log.Printf("[mcp] Failed to marshal result: %v", err)
		return nil, nil, fmt.Errorf("failed to marshal result: %w", err)
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: string(b)},
		},
	}, nil, nil
}

// A manager answer weighs metadata claims against the managers' lists, so a
// separate warning based on metadata alone could contradict it.
func resourceContextWarnings(obj runtime.Object, rc *resourcecontext.ResourceContext, expanded string) []string {
	var warnings []string
	if rc != nil && rc.Manager != nil {
		warnings = k8score.EnrichRuntimeObjectAnsweredWarnings(obj)
	} else {
		warnings = k8score.EnrichRuntimeObjectWarnings(obj)
	}
	if warning := relationshipPreviewWarning(rc, expanded); warning != "" {
		warnings = append(warnings, warning)
	}
	return warnings
}

// relationshipPreviewWarning names the relationship previews Build clipped and
// how to get more of one. expanded is the field this call asked for in full;
// when it is clipped again, Radar has no further page to offer.
func relationshipPreviewWarning(rc *resourcecontext.ResourceContext, expanded string) string {
	if rc == nil {
		return ""
	}
	fields := sets.New[string]()
	for _, gap := range rc.Omitted {
		if gap.Reason != resourcecontext.OmittedBudgetExceeded {
			continue
		}
		if resourcecontext.IsRelationshipPreviewField(gap.Field) {
			fields.Insert(gap.Field)
		}
	}
	if fields.HasAny("exposedBy", "backends") {
		fields.Delete("exposes")
	}
	var parts []string
	if fields.Has(expanded) {
		parts = append(parts, fmt.Sprintf("%s is still partial after expansion: Radar reached its %d-entry limit or its access-check limit. The total is unknown and get_resource can't list more.", expanded, resourcecontext.MaxExpandedRelationshipItems))
		fields.Delete(expanded)
	}
	if len(fields) > 0 {
		ordered := sets.List(fields)
		parts = append(parts, "Partial preview of "+strings.Join(ordered, ", ")+". Radar reached its display or access-check limit. The total is unknown. "+
			fmt.Sprintf("To list up to %d of one, call get_resource for this resource with relationship=%q.", resourcecontext.MaxExpandedRelationshipItems, ordered[0]))
	}
	return strings.Join(parts, " ")
}
