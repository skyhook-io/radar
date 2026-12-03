package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/featureaccess"
	"github.com/skyhook-io/radar/internal/k8s"
)

func postRPCWithDisabled(t *testing.T, url, protocolVersion, disabledHeader, method string, params map[string]any) rpcResponse {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", protocolVersion)
	if protocolVersion >= discoverProtocolVersion {
		req.Header.Set("Mcp-Method", method)
		if name, ok := params["name"].(string); ok {
			req.Header.Set("Mcp-Name", name)
		}
	}
	if disabledHeader != "" {
		req.Header.Set(featureaccess.HeaderName, disabledHeader)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		var data []byte
		for line := range strings.Lines(string(raw)) {
			if rest, ok := strings.CutPrefix(line, "data: "); ok {
				data = []byte(rest)
			}
		}
		raw = data
	}
	var out rpcResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s %s (disabled=%q): HTTP %d, undecodable body %q: %v", url, method, disabledHeader, resp.StatusCode, raw, err)
	}
	return out
}

func TestDisabledFeaturesMCPCatalogAndCalls(t *testing.T) {
	ts := httptest.NewServer(NewHandler())
	defer ts.Close()

	omittedTools := []string{
		"get_cost",
		"get_cluster_audit",
		"list_vulnerabilities",
		"get_cluster_upgrade_readiness",
	}

	// 1. With cost,checks disabled: omitted tools are absent, no listed
	// description mentions them, and get_rightsizing stays.
	listResp := postRPCWithDisabled(t, ts.URL, "2025-11-25", "cost,checks", "tools/list", map[string]any{})
	if listResp.Error != nil {
		t.Fatalf("tools/list error: %+v", listResp.Error)
	}
	var listResult mcpsdk.ListToolsResult
	if err := json.Unmarshal(listResp.Result, &listResult); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}

	seen := map[string]*mcpsdk.Tool{}
	for _, tool := range listResult.Tools {
		seen[tool.Name] = tool
	}
	for _, omitted := range omittedTools {
		if _, ok := seen[omitted]; ok {
			t.Errorf("tools/list with cost,checks disabled must omit %q", omitted)
		}
	}
	if _, ok := seen["get_rightsizing"]; !ok {
		t.Errorf("tools/list with cost,checks disabled must keep get_rightsizing")
	}
	if _, ok := seen["top_resources"]; !ok {
		t.Errorf("tools/list with cost,checks disabled must keep top_resources")
	}
	for _, tool := range listResult.Tools {
		schemaRaw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("marshal input schema for %q: %v", tool.Name, err)
		}
		schemaText := string(schemaRaw)
		for _, omitted := range omittedTools {
			if strings.Contains(tool.Description, omitted) {
				t.Errorf("tool %q description still mentions omitted tool %q when cost,checks disabled:\n%s", tool.Name, omitted, tool.Description)
			}
			if strings.Contains(schemaText, omitted) {
				t.Errorf("tool %q input schema still mentions omitted tool %q when cost,checks disabled:\n%s", tool.Name, omitted, schemaText)
			}
		}
		if strings.Contains(strings.ToLower(tool.Description), "trivy") {
			t.Errorf("tool %q description still mentions Trivy when checks disabled:\n%s", tool.Name, tool.Description)
		}
		if strings.Contains(strings.ToLower(schemaText), "trivy") {
			t.Errorf("tool %q input schema still mentions Trivy when checks disabled:\n%s", tool.Name, schemaText)
		}
	}
	// top_resources still keeps its get_rightsizing reference.
	if !strings.Contains(seen["top_resources"].Description, "get_rightsizing") {
		t.Errorf("top_resources description should keep get_rightsizing")
	}
	if strings.Contains(seen["search"].Description, "CVE ID") || strings.Contains(seen["search"].Description, "Trivy reports") {
		t.Errorf("search description must omit Trivy/CVE matching when checks disabled:\n%s", seen["search"].Description)
	}
	searchSchemaDisabled, err := json.Marshal(seen["search"].InputSchema)
	if err != nil {
		t.Fatalf("marshal search input schema (disabled): %v", err)
	}
	if strings.Contains(string(searchSchemaDisabled), ", report") {
		t.Errorf("search input schema must omit report binding when checks disabled:\n%s", searchSchemaDisabled)
	}

	// 2. initialize and server/discover instructions drop get_cluster_audit when checks disabled.
	for _, proto := range []string{"2025-11-25", discoverProtocolVersion} {
		method, params := connectRequest(proto)
		connResp := postRPCWithDisabled(t, ts.URL, proto, "cost,checks", method, params)
		conn := decodeConnectResult(t, connResp, proto)
		if conn.Instructions == nil {
			t.Fatalf("%s (%s): expected instructions", method, proto)
		}
		for _, omitted := range omittedTools {
			if strings.Contains(*conn.Instructions, omitted) {
				t.Errorf("%s (%s) instructions mention omitted tool %q", method, proto, omitted)
			}
		}
	}

	// 3. tools/call of each omitted tool returns a tool error naming the reason.
	for toolName, wantFeature := range map[string]string{
		"get_cost":                      "cost",
		"get_cluster_audit":             "checks",
		"list_vulnerabilities":          "checks",
		"get_cluster_upgrade_readiness": "checks",
	} {
		callResp := postRPCWithDisabled(t, ts.URL, "2025-11-25", "cost,checks", "tools/call", map[string]any{
			"name":      toolName,
			"arguments": map[string]any{},
		})
		if callResp.Error != nil {
			t.Fatalf("tools/call %s returned JSON-RPC error %+v; want tool error result", toolName, callResp.Error)
		}
		var result mcpsdk.CallToolResult
		if err := json.Unmarshal(callResp.Result, &result); err != nil {
			t.Fatalf("decode CallToolResult for %s: %v", toolName, err)
		}
		if !result.IsError {
			t.Errorf("tools/call %s: IsError = false, want true", toolName)
		}
		text := toolResultText(&result)
		if !strings.Contains(text, wantFeature) || !strings.Contains(text, "turned off") {
			t.Errorf("tools/call %s error text = %q, want mention of %q and 'turned off'", toolName, text, wantFeature)
		}
	}

	// 4. Subsequent request without header sees full tools & descriptions (no mutation of shared server).
	fullListResp := postRPCWithDisabled(t, ts.URL, "2025-11-25", "", "tools/list", map[string]any{})
	var fullList mcpsdk.ListToolsResult
	if err := json.Unmarshal(fullListResp.Result, &fullList); err != nil {
		t.Fatalf("decode full tools/list: %v", err)
	}
	fullSeen := map[string]*mcpsdk.Tool{}
	for _, tool := range fullList.Tools {
		fullSeen[tool.Name] = tool
	}
	for _, want := range []string{"get_cost", "get_cluster_audit", "get_cluster_upgrade_readiness"} {
		if _, ok := fullSeen[want]; !ok {
			t.Errorf("absent header should list %q", want)
		}
	}
	if !strings.Contains(fullSeen["query_prometheus"].Description, "get_cost") {
		t.Errorf("absent header should keep get_cost in query_prometheus description")
	}
	if !strings.Contains(fullSeen["issues"].Description, "get_cluster_audit") {
		t.Errorf("absent header should keep get_cluster_audit in issues description")
	}
	if !strings.Contains(fullSeen["get_cluster_overview"].Description, "get_cluster_audit") ||
		!strings.Contains(fullSeen["get_cluster_overview"].Description, "get_cluster_upgrade_readiness") {
		t.Errorf("absent header should keep checks routing in get_cluster_overview description")
	}
	if !strings.Contains(fullSeen["get_runtime_versions"].Description, "Trivy reports") {
		t.Errorf("absent header should keep Trivy hint in get_runtime_versions description")
	}
	searchSchemaEnabled, err := json.Marshal(fullSeen["search"].InputSchema)
	if err != nil {
		t.Fatalf("marshal search input schema (enabled): %v", err)
	}
	if !strings.Contains(string(searchSchemaEnabled), "report (Trivy findings") {
		t.Errorf("absent header should keep report binding in search input schema:\n%s", searchSchemaEnabled)
	}
}

func TestDisabledFeaturesMCPToolOutputs(t *testing.T) {
	// Deployment with no resource requests/limits triggers built-in audit findings.
	replicas := int32(1)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "app"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "web"}},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "web", Image: "nginx:latest"}},
				},
			},
		},
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app"}}
	client := fake.NewSimpleClientset(ns, dep)
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	t.Cleanup(k8s.ResetResourceCache)
	if err := k8s.InitTestResourceCache(client); err != nil {
		t.Fatalf("init test cache: %v", err)
	}

	// Enabled context produces auditSummary on get_resource.
	enabledRes, _, err := handleGetResource(context.Background(), nil, getResourceInput{
		Kind: "Deployment", Namespace: "app", Name: "web",
	})
	if err != nil {
		t.Fatalf("handleGetResource (enabled): %v", err)
	}
	if !strings.Contains(toolResultText(enabledRes), `"auditSummary"`) {
		t.Fatalf("expected auditSummary in get_resource when checks enabled; got:\n%s", toolResultText(enabledRes))
	}

	// Disabled cost,checks context omits auditSummary from get_resource and diagnose,
	// and none of the tool outputs mention any omitted tool name.
	disabledCtx := featureaccess.WithDisabled(context.Background(), featureaccess.ParseHeader("cost,checks"))
	omittedTools := []string{
		"get_cost",
		"get_cluster_audit",
		"list_vulnerabilities",
		"get_cluster_upgrade_readiness",
	}

	resGet, _, err := handleGetResource(disabledCtx, nil, getResourceInput{
		Kind: "Deployment", Namespace: "app", Name: "web",
	})
	if err != nil {
		t.Fatalf("handleGetResource (disabled): %v", err)
	}
	getText := toolResultText(resGet)
	if strings.Contains(getText, `"auditSummary"`) {
		t.Errorf("expected auditSummary omitted from get_resource when checks disabled; got:\n%s", getText)
	}

	resDiag, _, err := handleDiagnose(disabledCtx, nil, diagnoseInput{
		diagnoseCommonInput: diagnoseCommonInput{Kind: "Deployment", Namespace: "app", Name: "web"},
	})
	if err != nil {
		t.Fatalf("handleDiagnose (disabled): %v", err)
	}
	diagText := toolResultText(resDiag)
	if strings.Contains(diagText, `"auditSummary"`) {
		t.Errorf("expected auditSummary omitted from diagnose when checks disabled; got:\n%s", diagText)
	}

	resOverview, _, err := handleGetClusterOverview(disabledCtx, nil, clusterOverviewInput{})
	if err != nil {
		t.Fatalf("handleGetClusterOverview (disabled): %v", err)
	}
	overviewText := toolResultText(resOverview)

	for name, out := range map[string]string{
		"get_resource":         getText,
		"diagnose":             diagText,
		"get_cluster_overview": overviewText,
	} {
		for _, omitted := range omittedTools {
			if strings.Contains(out, omitted) {
				t.Errorf("%s output mentions omitted tool %q when cost,checks disabled:\n%s", name, omitted, out)
			}
		}
	}
}

func toolResultText(res *mcpsdk.CallToolResult) string {
	if res == nil {
		return ""
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcpsdk.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}
