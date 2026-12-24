package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/meaningfulchanges"
	"github.com/skyhook-io/radar/internal/search"
	"github.com/skyhook-io/radar/pkg/investigation"
)

// setupDialogCatalogPath is the human-facing tool catalog rendered by the MCP
// setup dialog. It must list exactly the tools registered here.
const setupDialogCatalogPath = "../../web/src/components/home/mcpToolCatalog.ts"

// toolNameInCatalog matches the `name: 'tool_name'` entries in the catalog.
// Anchored to line start (catalog entries always sit at line-start
// indentation) so a `name: '...'` substring appearing mid-line inside a
// description string can't false-match. Tool names use the `name:` key;
// parameters use `arg:`; the TS interface decl `name: string` has no quote
// after the colon. None of those match.
var toolNameInCatalog = regexp.MustCompile(`(?m)^\s*name:\s*'([a-z][a-z0-9_]*)'`)

// TestSetupDialogCoversAllTools fails when the registered MCP tools and the
// setup-dialog catalog drift apart — a tool added to registerTools without a
// catalog entry (or vice versa). Keep both in sync; users discover tools
// through that dialog.
func TestSetupDialogCoversAllTools(t *testing.T) {
	enableExecToolsForTest(t)
	enableHTTPToolsForTest(t)
	registered := map[string]bool{}
	for _, tool := range listRegisteredTools(t) {
		registered[tool.Name] = true
	}

	raw, err := os.ReadFile(setupDialogCatalogPath)
	if err != nil {
		t.Fatalf("read %s: %v", setupDialogCatalogPath, err)
	}
	catalog := map[string]bool{}
	for _, m := range toolNameInCatalog.FindAllStringSubmatch(string(raw), -1) {
		catalog[m[1]] = true
	}
	if len(catalog) == 0 {
		t.Fatalf("no tool names parsed from %s — did the catalog format change?", setupDialogCatalogPath)
	}

	var missingFromDialog, staleInDialog []string
	for name := range registered {
		if !catalog[name] {
			missingFromDialog = append(missingFromDialog, name)
		}
	}
	for name := range catalog {
		if !registered[name] {
			staleInDialog = append(staleInDialog, name)
		}
	}
	sort.Strings(missingFromDialog)
	sort.Strings(staleInDialog)

	if len(missingFromDialog) > 0 {
		t.Errorf("MCP tools registered but missing from the setup dialog catalog (%s) — add them: %s",
			setupDialogCatalogPath, strings.Join(missingFromDialog, ", "))
	}
	if len(staleInDialog) > 0 {
		t.Errorf("setup dialog catalog (%s) lists tools that are not registered — remove them: %s",
			setupDialogCatalogPath, strings.Join(staleInDialog, ", "))
	}
}

func TestIssuesToolPreservesEvidenceBoundaries(t *testing.T) {
	// Exact reason-token behavior is covered by meaningfulchanges tests. This
	// pins the agent-facing interpretation that must survive copy reductions.
	var issuesTool *mcpsdk.Tool
	for _, tool := range listRegisteredTools(t) {
		if tool.Name == "issues" {
			issuesTool = tool
			break
		}
	}
	if issuesTool == nil || issuesTool.Description == "" {
		t.Fatal("issues tool is not registered or has no description")
	}
	for _, token := range []string{
		meaningfulchanges.ChangesReasonNoCriticalIssues,
		meaningfulchanges.ChangesReasonWithAllCreationTimeCriticalIssues,
		"`recent_changes`",
		"`recent_changes_guidance`",
		"`not_linked_to_returned_issues`",
		"`recent_changes_truncated=true`",
		"`no_recent_changes.window_seconds`",
		"`correlated_changes`",
		"`diagnostic_context.role`",
		"`related_issues[].count`",
	} {
		if !strings.Contains(issuesTool.Description, token) {
			t.Errorf("issues tool description lost response contract %q", token)
		}
	}
	for _, boundary := range []string{
		"not healthy",
		"linkage was not evaluated",
		"not evidence of cause",
		"does not strengthen causality",
		"absence from the feed is not evidence",
		"evidence against, not disproof",
		"external dependencies",
		"correlation is unknown",
		"affected subset",
		"not the linked issue total",
	} {
		if !strings.Contains(issuesTool.Description, boundary) {
			t.Errorf("issues tool description lost interpretation boundary %q", boundary)
		}
	}

	schema, err := json.Marshal(issuesTool.InputSchema)
	if err != nil {
		t.Fatalf("marshal issues input schema: %v", err)
	}
	for _, want := range []string{
		"timing_summary",
		"scopes differ",
		"first_seen",
		"active at least since",
		"timing evidence",
		"root-cause verdict",
		"resource age",
		"issue age",
	} {
		if !strings.Contains(issuesTool.Description, want) {
			t.Errorf("issues description lost self-explanatory timing contract %q", want)
		}
	}
	for _, want := range []string{
		"started_at_resource_creation",
		"started_after_resource_was_healthy",
		"timing evidence",
		"root-cause verdict",
	} {
		if !strings.Contains(string(schema), want) {
			t.Errorf("issues input schema lost issue_timing filter contract %q", want)
		}
	}
}

func TestTrimmedToolsPreserveLoadBearingSteers(t *testing.T) {
	descriptions := map[string]string{}
	for _, tool := range listRegisteredTools(t) {
		descriptions[tool.Name] = tool.Description
	}

	for _, want := range []string{
		"CrashLoopBackOff",
		"OOMKilled",
		"image-pull",
		"readiness",
		"scheduling",
		"one round-trip",
		"`crashCause`",
		"`" + crashLineFatalPattern + "`",
		"`" + crashLineHeaderOnly + "`",
		"`" + crashLineLastMatchedLine + "`",
		"`" + crashLineLogTail + "`",
		"`auditSummary.highestSeverity`",
		"critical|high|medium|low",
		"`issueSummary` critical|warning",
	} {
		if !strings.Contains(descriptions["diagnose"], want) {
			t.Errorf("diagnose tool description lost interpretation boundary %q", want)
		}
	}
	for _, boundary := range []string{
		"bounded, point-in-time evidence bundle",
		"does not run an agent",
		"not an authoritative root-cause verdict",
		"not that every source was read atomically",
		"not a root-cause verdict",
		"capped sample",
		"broader, dedicated event read",
		"low-confidence",
	} {
		if !strings.Contains(descriptions["diagnose"], boundary) {
			t.Errorf("diagnose tool description lost evidence boundary %q", boundary)
		}
	}

	for _, want := range []string{
		"`sourcesErrored`",
		"results are partial",
		"missing packages",
		"not installed",
		"not source errors",
		"manually merging list_helm_releases and list_resources",
		"Helm-only deployment debugging",
	} {
		if !strings.Contains(descriptions["list_packages"], want) {
			t.Errorf("list_packages tool description lost partial-result boundary %q", want)
		}
	}

	for _, want := range []string{
		"Supply both verb and resource",
		"`usedByPods`",
		"For ServiceAccount subjects",
		"`system:authenticated`",
		"`system:serviceaccounts`",
		"`inheritedFromGroup`",
		"`flatRules`",
		"without provenance",
		"User and Group subjects",
		"bindings that name them directly",
		"empty string for cluster-scoped or cluster-wide access",
		"create SubjectAccessReviews",
	} {
		if !strings.Contains(descriptions["get_subject_permissions"], want) {
			t.Errorf("get_subject_permissions tool description lost authorization boundary %q", want)
		}
	}
	for _, boundary := range []string{"best-effort", "absence is not proof", "never retries"} {
		if !strings.Contains(descriptions["get_subject_permissions"], boundary) {
			t.Errorf("get_subject_permissions tool description lost uncertainty boundary %q", boundary)
		}
	}

	for _, want := range []string{
		"Helm storage namespace",
		"`storageNamespace`",
		"release namespace",
		"key-aware redacted",
	} {
		if !strings.Contains(descriptions["get_helm_release"], want) {
			t.Errorf("get_helm_release tool description lost call or secrecy boundary %q", want)
		}
	}
}

func TestAutoInstrumentationContractIsDiscoverableOnDetailTools(t *testing.T) {
	for _, tool := range listRegisteredTools(t) {
		has := strings.Contains(tool.Description, "autoInstrumentation.openTelemetry checks per-language refs for NEW Pods, never existing injection")
		if (tool.Name == "get_resource" || tool.Name == "diagnose") != has {
			t.Errorf("%s prospective request contract present=%v", tool.Name, has)
		}
	}
}

func TestToolCatalogContextBudget(t *testing.T) {
	// These caps guard against description accretion, not against new tools or
	// load-bearing routing and uncertainty contracts. Raise them deliberately.
	// The manage_node drain contract (a 'partial' drain, with pods still on the
	// node in errors/pendingPods/skippedPods, is not safe to take down) is one
	// such uncertainty boundary, and get_runtime_versions' "declared, not
	// proof" and "unknown, not absent" another, and list_resources' and
	// get_resource's result shapes, with "only object_not_found means it is
	// absent", a third, and get_resource's "manager: none is not unmanaged" a
	// fourth.
	// OTel request evaluation must distinguish NEW Pod configuration from existing
	// admission history. Its concise native contract appears on both detail tools.
	// Annotation pause intent and stored acknowledgement need distinct source
	// semantics in the catalog so agents do not infer fresh external health
	// or treat absence as ruling out another pause mechanism.
	const (
		// Includes controller-first navigation and the separate GitOps edit boundary.
		// issues states what it covers and what it doesn't (expiring
		// certificates, other posture), so an empty result isn't read as healthy.
		// Includes batch diagnosis routing, log-argument boundaries and native Helm source/merge/confirmation contracts.
		// get_helm_release names the shape it returns without Helm's Secrets.
		// Stored-chart navigation, advisory dry_run and stale-revision semantics add
		// 992 bytes without new tool names; release version listing adds 155 more,
		// and rollback preview plus workload-to-release rollback routing 291 more.
		// get_helm_chart (chart versions before install) adds 707.
		// manage_workload pause and resume add 122.
		// list_vulnerabilities (deployed-image CVE rollup) adds 1,085; its
		// exposure filter and sort order 218 more.
		// query_prometheus's warning that Radar adds no cluster filter in a
		// multi-cluster store adds 83.
		// manage_cronjob adds 120 for an optional Job name.
		// list_vulnerabilities' Known exploited filter adds 121.
		// get_resource's runningCode and configRevision contract adds 240.
		// get_changes naming the running-code changes it returns adds 23.
		// get_pod_logs and get_workload_logs naming Go RE2 regex (no lookahead/lookbehind) adds 92.
		// list_resources label_selector and include_labels parameters add 215.
		// Sveltos pause/resume documents reviewed identity, outcome, and reconciliation state.
		// Sveltos targeting explains how to ask about a named cluster.
		// Merging both catalogs brings the default to 77,466 bytes and the
		// optional-tool catalog to 81,038 bytes.
		// Every tool description and schema is sent to each MCP client and spends
		// its context, so the cap makes any growth a deliberate choice.
		// Opt-in Service curl and exec remain a separate allowance below.
		maxCatalogBytes         = 77600
		maxToolDescriptionBytes = 3200
	)

	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			previous := execToolsEnabled.Load()
			SetExecToolsEnabled(enabled)
			if enabled {
				enableHTTPToolsForTest(t)
			}
			t.Cleanup(func() { SetExecToolsEnabled(previous) })
			budget := maxCatalogBytes
			// Optional exec_pod and curl_service add 3,572 description/schema bytes.
			if enabled {
				budget += 3800
			}
			total := 0
			for _, tool := range listRegisteredTools(t) {
				if len(tool.Description) > maxToolDescriptionBytes {
					t.Errorf("%s description uses %d bytes, per-tool budget is %d; trim field-by-field manuals but preserve routing, uncertainty, and response fields that need interpretation",
						tool.Name, len(tool.Description), maxToolDescriptionBytes)
				}
				schema, err := json.Marshal(tool.InputSchema)
				if err != nil {
					t.Fatalf("marshal %s input schema: %v", tool.Name, err)
				}
				total += len(tool.Description) + len(schema)
			}
			if total > budget {
				t.Fatalf("MCP tool descriptions and schemas use %d bytes, budget is %d; raise deliberately for new tools or load-bearing contracts, and trim response-field manuals rather than routing or uncertainty boundaries",
					total, budget)
			}
			t.Logf("exec=%v catalog=%d bytes cap=%d", enabled, total, budget)
		})
	}

}

func TestToolDescriptionsPreserveCrossSurfaceRouting(t *testing.T) {
	descriptions := map[string]string{}
	for _, tool := range listRegisteredTools(t) {
		descriptions[tool.Name] = tool.Description
	}

	for _, want := range []string{
		"`group=" + issues.NativeHelmGroup + "` routes to get_helm_release",
		"`group=helm.toolkit.fluxcd.io` routes to diagnose",
		"`correlated_changes`",
		"tracked edits on the issue subject",
		"directly referenced ConfigMaps",
	} {
		if !strings.Contains(descriptions["issues"], want) {
			t.Errorf("issues tool description lost routing or evidence scope %q", want)
		}
	}
	for _, want := range []string{
		"Kyverno PolicyReport",
		"not included",
		"resourceContext",
	} {
		if !strings.Contains(descriptions["get_cluster_audit"], want) {
			t.Errorf("get_cluster_audit tool description lost policy-report boundary %q", want)
		}
	}
}

func TestToolsEmittingApplicationConfigurationMarkerDocumentRankingBoundary(t *testing.T) {
	descriptions := map[string]string{}
	for _, tool := range listRegisteredTools(t) {
		switch tool.Name {
		case "get_changes", "get_resource", "diagnose", "issues":
			descriptions[tool.Name] = tool.Description
		}
	}
	for _, name := range []string{"get_changes", "get_resource", "diagnose", "issues"} {
		description := descriptions[name]
		if description == "" {
			t.Fatalf("%s tool is not registered or has no description", name)
		}
		for _, want := range []string{
			"application_configuration_change",
			"ranking hint, not proof of cause",
			"unflagged changes may still matter",
		} {
			if !strings.Contains(description, want) {
				t.Errorf("%s tool description does not document %q", name, want)
			}
		}
	}
	if !strings.Contains(descriptions["get_changes"], "Helm operation entries rank by category and recency") {
		t.Error("get_changes tool description does not document Helm ranking")
	}
	for _, phrase := range []string{"other spec changes", "(value hidden)", "(set)"} {
		if !strings.Contains(descriptions["get_changes"], phrase) {
			t.Errorf("get_changes tool description does not explain %q rows", phrase)
		}
	}
}

func TestClusterAuditToolAndSetupCatalogUseCanonicalSeverity(t *testing.T) {
	var auditTool *mcpsdk.Tool
	for _, tool := range listRegisteredTools(t) {
		if tool.Name == "get_cluster_audit" {
			auditTool = tool
			break
		}
	}
	if auditTool == nil {
		t.Fatal("get_cluster_audit tool is not registered")
	}
	schema, err := json.Marshal(auditTool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	for label, text := range map[string]string{
		"tool description": auditTool.Description,
		"input schema":     string(schema),
	} {
		if !strings.Contains(text, "critical") || !strings.Contains(text, "high") ||
			!strings.Contains(text, "medium") || !strings.Contains(text, "low") {
			t.Errorf("%s does not document the canonical severity ladder: %s", label, text)
		}
		if strings.Contains(text, "danger-severity") || strings.Contains(text, "danger or warning") {
			t.Errorf("%s exposes raw audit severity vocabulary: %s", label, text)
		}
	}

	catalog, err := os.ReadFile(setupDialogCatalogPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "posture priority: critical, high, medium, or low (built-ins use high or medium)"
	if !strings.Contains(string(catalog), want) {
		t.Fatalf("setup dialog catalog does not contain exact audit severity copy %q", want)
	}
}

func TestSearchToolSchemaIncludesNamespace(t *testing.T) {
	var searchTool *mcpsdk.Tool
	for _, tool := range listRegisteredTools(t) {
		if tool.Name == "search" {
			searchTool = tool
			break
		}
	}
	if searchTool == nil {
		t.Fatal("search tool is not registered")
	}

	raw, err := json.Marshal(searchTool.InputSchema)
	if err != nil {
		t.Fatalf("marshal search input schema: %v", err)
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("unmarshal search input schema: %v", err)
	}
	if _, ok := schema.Properties["namespace"]; !ok {
		t.Fatalf("search input schema does not accept namespace: %s", raw)
	}
}

func TestRegisteredToolAnnotations(t *testing.T) {
	enableExecToolsForTest(t)
	enableHTTPToolsForTest(t)
	tools := listRegisteredTools(t)
	writeTools := map[string]bool{
		"manage_workload": true,
		"manage_helm":     true,
		"manage_rollout":  true,
		"manage_cronjob":  true,
		"manage_gitops":   true,
		"apply_resource":  true,
		"patch_resource":  true,
		"delete_resource": true,
		"manage_node":     true,
		"exec_pod":        true,
		"curl_service":    true,
	}

	seenWriteTools := map[string]bool{}
	for _, tool := range tools {
		if tool.Annotations == nil {
			t.Fatalf("tool %q missing annotations", tool.Name)
		}
		if tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint != (tool.Name == "exec_pod" || tool.Name == "get_resource" || tool.Name == "manage_helm" || tool.Name == "get_helm_release" || tool.Name == "get_helm_chart" || tool.Name == "curl_service") {
			t.Errorf("tool %q openWorldHint should be true only for tools that reach outside the cluster API: exec_pod, get_resource (include=source reads image registries), manage_helm, get_helm_release and get_helm_chart (chart source versions), curl_service", tool.Name)
		}
		if writeTools[tool.Name] {
			seenWriteTools[tool.Name] = true
			if tool.Annotations.ReadOnlyHint {
				t.Errorf("write tool %q should not set readOnlyHint=true", tool.Name)
			}
			if tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint {
				t.Errorf("write tool %q should set destructiveHint=true", tool.Name)
			}
			continue
		}
		// diagnose is read-only EXCEPT its optional in_cluster=true arg, which creates
		// ONE transient, self-destructing probe pod - so it is non-read-only but NOT
		// destructive (additive + self-deleting). Runtime collection likewise requires explicit network authorization.
		if tool.Name == "diagnose" || tool.Name == "collect_application_evidence" {
			if tool.Annotations.ReadOnlyHint {
				t.Errorf("diagnose must NOT set readOnlyHint=true - in_cluster=true creates a transient pod")
			}
			if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
				t.Errorf("diagnose should set destructiveHint=false (the probe pod self-deletes; nothing existing is mutated)")
			}
			continue
		}
		if !tool.Annotations.ReadOnlyHint {
			t.Errorf("read tool %q should set readOnlyHint=true", tool.Name)
		}
		if tool.Annotations.DestructiveHint != nil && *tool.Annotations.DestructiveHint {
			t.Errorf("read tool %q should not set destructiveHint=true", tool.Name)
		}
	}

	for name := range writeTools {
		if !seenWriteTools[name] {
			t.Errorf("write tool %q was not registered", name)
		}
	}
}

// writeToolNames is the mutating tool set the read-only mount must exclude.
var writeToolNames = []string{
	"manage_workload", "manage_helm", "manage_rollout", "manage_cronjob", "manage_gitops",
	"apply_resource", "patch_resource", "delete_resource", "manage_node", "exec_pod", "curl_service",
}

// TestReadOnlyServerExcludesWriteTools is the load-bearing guarantee of the
// read-only MCP mount: an investigation pointed at it can't even discover a
// mutating tool. If a tool is reclassified, this fails until the lists agree.
func TestReadOnlyServerExcludesWriteTools(t *testing.T) {
	enableExecToolsForTest(t)
	enableHTTPToolsForTest(t)
	ro := map[string]bool{}
	for _, tool := range listRegisteredToolsWith(t, false) {
		ro[tool.Name] = true
	}
	for _, w := range writeToolNames {
		if ro[w] {
			t.Errorf("read-only server exposes write tool %q", w)
		}
	}
	// Sanity: read tools are still present.
	if !ro["get_resource"] || !ro["diagnose"] {
		t.Error("read-only server is missing expected read tools")
	}

	full := map[string]bool{}
	for _, tool := range listRegisteredToolsWith(t, true) {
		full[tool.Name] = true
	}
	for _, w := range writeToolNames {
		if !full[w] {
			t.Errorf("full server is missing write tool %q", w)
		}
	}
}

func TestDiagnoseContractMatchesServerMode(t *testing.T) {
	findDiagnose := func(t *testing.T, includeWrites bool) *mcpsdk.Tool {
		t.Helper()
		for _, tool := range listRegisteredToolsWith(t, includeWrites) {
			if tool.Name == "diagnose" {
				return tool
			}
		}
		t.Fatal("diagnose tool not registered")
		return nil
	}
	properties := func(t *testing.T, tool *mcpsdk.Tool) map[string]json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(schema.Required, "namespace") {
			t.Fatal("diagnose must accept an omitted namespace for ClusterProfile")
		}
		return schema.Properties
	}

	full := findDiagnose(t, true)
	fullProperties := properties(t, full)
	if _, ok := fullProperties["in_cluster"]; !ok {
		t.Fatal("full MCP diagnose must expose in_cluster")
	}
	if full.Annotations == nil || full.Annotations.ReadOnlyHint {
		t.Fatal("full MCP diagnose must not claim read-only")
	}

	strict := findDiagnose(t, false)
	strictProperties := properties(t, strict)
	if _, ok := strictProperties["in_cluster"]; ok {
		t.Fatal("read-only MCP diagnose must not expose in_cluster")
	}
	for mode, props := range map[string]map[string]json.RawMessage{
		"full":      fullProperties,
		"read-only": strictProperties,
	} {
		if kindSchema := string(props["kind"]); !strings.Contains(kindSchema, "Application/Kustomization/HelmRelease (Flux)") {
			t.Errorf("%s MCP diagnose kind schema should advertise HelmRelease as the literal kind: %s", mode, kindSchema)
		}
		groupSchema, ok := props["group"]
		if !ok {
			t.Errorf("%s MCP diagnose schema does not expose the target API group", mode)
			continue
		}
		for _, want := range []string{"target API group", "argoproj.io", "built-ins are inferred"} {
			if !strings.Contains(string(groupSchema), want) {
				t.Errorf("%s MCP diagnose group schema lost %q: %s", mode, want, groupSchema)
			}
		}
	}
	if len(fullProperties) != len(strictProperties)+1 {
		t.Fatalf("read-only diagnose schema drifted from the full schema: full=%v strict=%v", fullProperties, strictProperties)
	}
	for name := range fullProperties {
		if name == "in_cluster" {
			continue
		}
		if _, ok := strictProperties[name]; !ok {
			t.Errorf("read-only diagnose dropped non-mutating argument %q", name)
		}
	}
	if strict.Annotations == nil || !strict.Annotations.ReadOnlyHint {
		t.Fatal("read-only MCP diagnose must advertise readOnlyHint")
	}
	if strings.Contains(strict.Description, "Read-only except") || !strings.Contains(strict.Description, "strict read-only endpoint") {
		t.Fatalf("read-only diagnose description does not match its contract: %q", strict.Description)
	}
}

func TestReadOnlyDiagnoseRejectsHandCraftedInClusterArgument(t *testing.T) {
	session := connectTo(t, newServer(false, false, ""))
	res, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name: "diagnose",
		Arguments: map[string]any{
			"kind": "service", "namespace": "default", "name": "api", "in_cluster": true,
		},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatal("read-only diagnose accepted a hand-crafted in_cluster request")
	}
	text := renderContent(res.Content)
	if !strings.Contains(text, "unexpected additional properties") || !strings.Contains(text, "in_cluster") {
		t.Fatalf("read-only diagnose returned an unclear refusal: %s", text)
	}
	for _, want := range []string{"diagnose accepts:", "kind, name (required)", "tail_lines"} {
		if !strings.Contains(text, want) {
			t.Fatalf("read-only diagnose refusal is missing server-local parameter help %q: %s", want, text)
		}
	}
	if strings.Contains(text, "in_cluster (optional)") {
		t.Fatalf("read-only parameter help advertised the blocked argument: %s", text)
	}
}

func TestReadOnlyDiagnoseRepairsArgumentsWithServerLocalRegistry(t *testing.T) {
	session := connectTo(t, newServer(false, false, ""))
	res, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name: "diagnose",
		Arguments: map[string]any{
			"kind": "configmap", "namespace": "default", "name": "settings", "tailLines": 10,
		},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatal("unsupported diagnose kind unexpectedly succeeded")
	}
	text := renderContent(res.Content)
	if strings.Contains(text, `validating "arguments"`) || strings.Contains(text, "tailLines") {
		t.Fatalf("server-local middleware did not repair tailLines to tail_lines: %s", text)
	}
	if !strings.Contains(text, "invalid kind") {
		t.Fatalf("repaired call did not reach the diagnose handler: %s", text)
	}
}

func listRegisteredTools(t *testing.T) []*mcpsdk.Tool {
	return listRegisteredToolsWith(t, true)
}

func listRegisteredToolsWith(t *testing.T, includeWrites bool) []*mcpsdk.Tool {
	tools, _ := listRegisteredToolsWithRegistry(t, includeWrites)
	return tools
}

func listRegisteredToolsWithRegistry(t *testing.T, includeWrites bool) ([]*mcpsdk.Tool, *toolParamRegistry) {
	t.Helper()

	server := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "radar-test", Version: "test"}, nil)
	registry := newToolParamRegistry()
	registerTools(server, includeWrites, true, registry)

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "radar-test-client", Version: "test"}, nil)
	ctx := context.Background()
	serverTransport, clientTransport := mcpsdk.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server.Connect: %v", err)
	}
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() {
		_ = clientSession.Close()
		_ = serverSession.Wait()
	})

	result, err := clientSession.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(result.Tools) == 0 {
		t.Fatal("no MCP tools registered")
	}
	return result.Tools, registry
}

// TestDiagnoserAllowlistCoversAllReadTools fails when a read tool is registered
// for MCP but never added to the agent's allowlist. Every registered read tool
// must appear there: one that does not reaches every external client but not
// Radar's own Diagnose agent, which is silent rather than an error.
func TestDiagnoserAllowlistCoversAllReadTools(t *testing.T) {
	writes := map[string]bool{}
	for _, w := range writeToolNames {
		writes[w] = true
	}

	allowed := map[string]bool{}
	for _, name := range investigation.ReadOnlyTools {
		allowed[name] = true
	}

	var missing, stale []string
	registered := map[string]bool{}
	for _, tool := range listRegisteredTools(t) {
		registered[tool.Name] = true
		if writes[tool.Name] || tool.Name == "collect_application_evidence" || allowed[tool.Name] {
			continue
		}
		missing = append(missing, tool.Name)
	}
	for name := range allowed {
		if !registered[name] && !slices.Contains(investigation.LegacyReadOnlyTools, name) {
			stale = append(stale, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	if len(missing) > 0 {
		t.Errorf("read tools registered for MCP but not callable by Radar's own agent: %v — add them to investigation.ReadOnlyTools", missing)
	}
	if len(stale) > 0 {
		t.Errorf("investigation.ReadOnlyTools names tools that are not registered: %v", stale)
	}
}

func TestSearchDescriptionNamesCoverageStatus(t *testing.T) {
	var body search.Result
	if err := json.Unmarshal([]byte(`{"coverage":{"status":"partial","gaps":[]}}`), &body); err != nil {
		t.Fatal(err)
	}
	for _, tool := range listRegisteredTools(t) {
		if tool.Name == "search" {
			if !strings.Contains(tool.Description, "coverage.status="+string(body.Coverage.Status)) || strings.Contains(tool.Description, "partial=true") {
				t.Fatalf("search coverage routing: %s", tool.Description)
			}
			return
		}
	}
	t.Fatal("search tool missing")
}

// The generator gives *int32 fields int32 bounds; a replica count is never
// negative, so the published schema must not advertise it.
func TestManageWorkloadReplicasSchemaIsNonNegative(t *testing.T) {
	for _, tool := range listRegisteredTools(t) {
		if tool.Name != "manage_workload" {
			continue
		}
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("marshal schema: %v", err)
		}
		var schema struct {
			Properties map[string]struct {
				Minimum *float64 `json:"minimum"`
				Maximum *float64 `json:"maximum"`
				Type    any      `json:"type"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("unmarshal schema: %v", err)
		}
		replicas, ok := schema.Properties["replicas"]
		if !ok {
			t.Fatal("manage_workload has no replicas property")
		}
		if replicas.Minimum == nil || *replicas.Minimum != 0 {
			t.Fatalf("replicas minimum = %v, want 0", replicas.Minimum)
		}
		if replicas.Maximum == nil || *replicas.Maximum != 2147483647 {
			t.Fatalf("replicas maximum = %v, want the int32 maximum", replicas.Maximum)
		}
		if !strings.Contains(fmt.Sprint(replicas.Type), "null") {
			t.Fatalf("replicas type = %v, want nullable so scale can tell an omitted count from 0", replicas.Type)
		}
		return
	}
	t.Fatal("manage_workload is not registered")
}

// The issues filter example is copied by agents; getSeconds() is the seconds
// field (0-59), so a date example built on it compiles and matches nothing.
func TestIssuesFilterDateExampleUsesEpochSeconds(t *testing.T) {
	for _, tool := range listRegisteredTools(t) {
		if tool.Name != "issues" {
			continue
		}
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(schema), "getSeconds()") || !strings.Contains(string(schema), "int(timestamp(") {
			t.Fatalf("issues filter date example must compare against int(timestamp(...)), not getSeconds(): %s", schema)
		}
		return
	}
	t.Fatal("issues is not registered")
}
