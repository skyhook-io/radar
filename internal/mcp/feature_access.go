package mcp

import (
	"context"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/featureaccess"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/meaningfulchanges"
)

var disabledToolFeature = map[string]string{
	"get_cost":                      featureaccess.FeatureCost,
	"get_cluster_audit":             featureaccess.FeatureChecks,
	"list_vulnerabilities":          featureaccess.FeatureChecks,
	"get_cluster_upgrade_readiness": featureaccess.FeatureChecks,
}

func disabledFeatureToolResult(feature string) *mcpsdk.CallToolResult {
	return &mcpsdk.CallToolResult{
		IsError: true,
		Content: []mcpsdk.Content{
			&mcpsdk.TextContent{
				Text: fmt.Sprintf("The %s feature is turned off for this user.", feature),
			},
		},
	}
}

func toolDescriptionFor(name string, includeWrites bool, disabled featureaccess.Disabled) (string, bool) {
	switch name {
	case "get_cluster_overview":
		if disabled.Has(featureaccess.FeatureChecks) {
			return clusterOverviewDescriptionFor(disabled), true
		}
	case "issues":
		if disabled.Has(featureaccess.FeatureChecks) {
			return issuesDescriptionFor(disabled), true
		}
	case "query_prometheus":
		if disabled.Has(featureaccess.FeatureCost) {
			return queryPrometheusDescriptionFor(disabled), true
		}
	case "get_resource":
		if disabled.Has(featureaccess.FeatureChecks) {
			return getResourceDescriptionFor(disabled), true
		}
	case "diagnose":
		if disabled.Has(featureaccess.FeatureChecks) {
			return diagnoseDescriptionFor(includeWrites, disabled), true
		}
	case "search":
		if disabled.Has(featureaccess.FeatureChecks) {
			return searchDescriptionFor(disabled), true
		}
	case "get_runtime_versions":
		if disabled.Has(featureaccess.FeatureChecks) {
			return getRuntimeVersionsDescriptionFor(disabled), true
		}
	}
	return "", false
}

var searchInputSchemaWithoutChecks = searchInputSchemaFor(featureaccess.ParseHeader(featureaccess.FeatureChecks))

func toolInputSchemaFor(name string, disabled featureaccess.Disabled) (any, bool) {
	if name == "search" && disabled.Has(featureaccess.FeatureChecks) {
		return searchInputSchemaWithoutChecks, true
	}
	return nil, false
}

func filterDisabledFeaturesMiddleware(includeWrites, includeExec bool) mcpsdk.Middleware {
	return func(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
		return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
			disabled := featureaccess.FromContext(ctx)
			if !disabled.Any() {
				return next(ctx, method, req)
			}

			if method == "tools/call" {
				if callReq, ok := req.(*mcpsdk.CallToolRequest); ok && callReq.Params != nil {
					if feature, gated := disabledToolFeature[callReq.Params.Name]; gated && disabled.Has(feature) {
						return disabledFeatureToolResult(feature), nil
					}
				}
			}

			res, err := next(ctx, method, req)
			if err != nil {
				return res, err
			}

			switch method {
			case "tools/list":
				if list, ok := res.(*mcpsdk.ListToolsResult); ok {
					filtered := make([]*mcpsdk.Tool, 0, len(list.Tools))
					for _, tool := range list.Tools {
						if feature, gated := disabledToolFeature[tool.Name]; gated && disabled.Has(feature) {
							continue
						}
						desc, descChanged := toolDescriptionFor(tool.Name, includeWrites, disabled)
						schema, schemaChanged := toolInputSchemaFor(tool.Name, disabled)
						if descChanged || schemaChanged {
							clone := *tool
							if descChanged {
								clone.Description = desc
							}
							if schemaChanged {
								clone.InputSchema = schema
							}
							tool = &clone
						}
						filtered = append(filtered, tool)
					}
					list.Tools = filtered
				}
			case "initialize":
				if initRes, ok := res.(*mcpsdk.InitializeResult); ok && initRes.Instructions != "" && disabled.Has(featureaccess.FeatureChecks) {
					initRes.Instructions = serverInstructionsFor(includeWrites, includeExec, true)
				}
			case "server/discover":
				if discRes, ok := res.(*mcpsdk.DiscoverResult); ok && discRes.Instructions != "" && disabled.Has(featureaccess.FeatureChecks) {
					discRes.Instructions = serverInstructionsFor(includeWrites, includeExec, true)
				}
			}

			return res, nil
		}
	}
}

func getResourceDescriptionFor(disabled featureaccess.Disabled) string {
	auditScale := "auditSummary.highestSeverity uses critical|high|medium|low (current built-ins are high|medium) and " +
		"issueSummary critical|warning; these are separate scales: audit is posture-remediation priority, issues are " +
		"live failures, though some audit findings (expired certificates, dangling references) can be live failures; "
	if disabled.Has(featureaccess.FeatureChecks) {
		auditScale = "issueSummary uses critical|warning for live failures; "
	}
	return "Get Kubernetes spec/status/metadata and available resourceContext " +
		"(include=issues adds bounded failures and diagnostic facts; diagnose gives a bundle; " +
		"for a Node's current read-only pod/PDB drain estimate use include=drain-plan; " +
		auditScale +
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
		"crossplanePause: requested=exact annotation true; acknowledged=that plus stored Synced=False/ReconcilePaused. Neither state establishes readiness, and absence does not rule out other pause mechanisms. " + autoInstrumentationContract
}

func diagnoseDescriptionFor(includeWrites bool, disabled featureaccess.Disabled) string {
	auditScale := "`auditSummary.highestSeverity` uses critical|high|medium|low (built-ins high|medium), posture-remediation priority " +
		"on a separate scale from live `issueSummary` critical|warning. "
	if disabled.Has(featureaccess.FeatureChecks) {
		auditScale = ""
	}
	base := "Get a bounded, point-in-time evidence bundle in one round-trip; " +
		"it does not run an agent and is not an authoritative root-cause verdict. " +
		"Use for CrashLoopBackOff, OOMKilled, image-pull, readiness, scheduling, GitOps sync/health, " +
		"or traffic not reaching a service, route or ingress. Pod, Deployment, StatefulSet, DaemonSet and Argo Rollout " +
		"bundle resource context, selected/capped current and previous logs, Warning events, startup blockers, " +
		"related issues and recent workload/ConfigMap changes. Workloads (and Pods, scoped to the owning workload's cohorts) include cached runningCode and GitOps configRevision. OpenTelemetryCollector and Flagger Canary return root reconciliation and owned-workload evidence. Canary separates its `declaredTarget`. " +
		"For sidecar Collectors, diagnose application Pods. " +
		autoInstrumentationContract + " " +
		"Warning events are a capped sample for the observed resource and Pods; an event without a UID may belong to an earlier object of the same name. Use get_events for a broader, dedicated event read, including history. " +
		"`crashCause` is evidence, not a root-cause verdict. `logLineSelection` ranks " +
		"`" + crashLineFatalPattern + "`, `" + crashLineHeaderOnly + "`, `" +
		crashLineLastMatchedLine + "`, then `" + crashLineLogTail + "`. Inspect source logs for low-confidence " +
		"selections; `traceback_header_only` means the informative line was not captured. " +
		auditScale +
		"`application_configuration_change: true` marks " +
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
		return base + " Read-only except in_cluster=true " +
			"(network kinds), which creates up to 5 short-lived probe pods to test the real dataplane."
	}
	return base + " This strict read-only endpoint does not run live in-cluster route probes. Report confidence:indirect or verdict:unknown as unconfirmed and surface notTested[].command for the operator to run."
}

func issuesDescriptionFor(disabled featureaccess.Disabled) string {
	postureExclusion := "Not covered: later expiry and other config posture (get_cluster_audit); an empty "
	if disabled.Has(featureaccess.FeatureChecks) {
		postureExclusion = "Not covered: later expiry and other config posture; an empty "
	}
	return "Use for 'what's broken right now?': live state, not posture. Returns " +
		"grouped critical/warning failures in workloads, Jobs/CronJobs, HPAs, " +
		"PVCs, Nodes, NetworkPolicies, references, pod startup, native Helm, False controller conditions, " +
		"expired, not-yet-valid or <24h-to-expiry TLS certs live Ingresses/Gateways serve (kind=Secret). " +
		postureExclusion +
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
		"when the root may be cluster-scoped or elsewhere."
}

func queryPrometheusDescriptionFor(disabled featureaccess.Disabled) string {
	costHint := "For cluster or namespace spend use get_cost rather than hand-writing cost queries — " +
		"it handles currency, idle attribution, and the Kubecost vs OpenCost source split. "
	if disabled.Has(featureaccess.FeatureCost) {
		costHint = ""
	}
	return "Use when the question needs metric values or history: CPU/memory over time, " +
		"request rates, error ratios, saturation, restarts trend, 'was there a spike?'. Executes " +
		"PromQL against the cluster's Prometheus (auto-discovered or configured in Radar; also " +
		"works with PromQL-compatible backends: Thanos, VictoriaMetrics, Mimir, OpenObserve). " +
		"type=instant returns current values; type=range returns time series for a window " +
		"(since=1h default). For live top-N snapshots prefer top_resources; for metric/label " +
		"name discovery use discover_metrics first — do not guess metric names. " +
		costHint +
		"Empty results include a bounded list of related active metric names when a metric family can be inferred. " +
		"High-cardinality queries must be wrapped in topk(5, ...): oversized results return a " +
		"summary with a suggested rewrite instead of data. " +
		"OpenObserve is cluster-scoped; elsewhere filter by cluster label."
}

func getRuntimeVersionsDescriptionFor(disabled featureaccess.Disabled) string {
	trivyHint := ", so also search Trivy reports for the CVE"
	if disabled.Has(featureaccess.FeatureChecks) {
		trivyHint = ""
	}
	return "Lists which running workloads use which runtime version, for runtime CVEs " +
		"(PHP, Node, Python, Go, Java, …). Reads the version each running image declares in its " +
		"config (PHP_VERSION etc., set by Docker official images and inherited by images built " +
		"FROM them) for the digest the Pod runs: manifest and config only. Declared, not proof; " +
		"misses runtimes installed from distro packages" + trivyHint + ". Pass runtime and fixed_in to rank images below their branch's fix. A status " +
		"other than ok means unknown, not absent."
}

func searchFilterDescriptionFor(disabled featureaccess.Disabled) string {
	reportBinding := ", report (Trivy findings; the binding matches one finding)"
	if disabled.Has(featureaccess.FeatureChecks) {
		reportBinding = ""
	}
	return "CEL boolean predicate. Bindings: object (sanitized; no Secret data), kind, apiVersion, metadata, spec, status, labels, annotations" +
		reportBinding +
		". Guard fields with has(spec.sources); check map keys with '\"app\" in labels'. Example, Deployments with zero or unreported ready replicas: 'kind == \"Deployment\" && (!has(status.readyReplicas) || status.readyReplicas == 0)'"
}

func searchInputSchemaFor(disabled featureaccess.Disabled) *jsonschema.Schema {
	schema, err := jsonschema.For[searchInput](nil)
	if err != nil {
		panic(err)
	}
	if prop := schema.Properties["filter"]; prop != nil {
		prop.Description = searchFilterDescriptionFor(disabled)
	}
	return schema
}

func searchDescriptionFor(disabled featureaccess.Disabled) string {
	trivyHint := "Trivy reports match by CVE ID, package or SBOM component. "
	if disabled.Has(featureaccess.FeatureChecks) {
		trivyHint = ""
	}
	return "Find resources by content/term match when you do not know which object " +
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
		"never infer unmanaged from its absence. Covers what you can list and Radar collects; big CRDs need kind:. " +
		trivyHint +
		"coverage.status=partial: absence unproven, see coverageHint. " +
		"crossplanePause: requested=exact annotation true; acknowledged=that plus stored Synced=False/ReconcilePaused. Neither state establishes readiness, and absence does not rule out other pause mechanisms."
}
