package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/mcp"
	"github.com/skyhook-io/radar/internal/search"
	"github.com/skyhook-io/radar/internal/server"
	"github.com/skyhook-io/radar/pkg/kagent"
)

func TestSearchKagentCredentialsAcrossRESTAndMCP(t *testing.T) {
	const namespace = "default"
	fixtures := []struct {
		group, kind, resource, name string
		spec, status                map[string]any
	}{
		{kagent.Group, "RemoteMCPServer", "remotemcpservers", "fixture-mcp", map[string]any{
			"url": "https://fixture-user:fixture-pass@tools.example.test/mcp?token=fixture-url-token",
			"headersFrom": []any{
				map[string]any{"name": "Authorization", "value": "Bearer fixture-bearer-token"},
				map[string]any{"name": "X-Credential", "valueFrom": map[string]any{"type": "Secret", "name": "tool-access", "key": "key"}},
			},
		}, map[string]any{"conditions": []any{map[string]any{
			"message": "Tool discovery failed at https://tools.example.test/mcp?code=fixture-status-token",
		}}}},
		{kagent.Group, "Harness", "harnesses", "fixture-harness", map[string]any{
			"env":       []any{map[string]any{"name": "RUNTIME_MODE", "value": "fixture-env-token"}},
			"substrate": map[string]any{"workerPoolRef": map[string]any{"name": "batch-workers"}},
		}, nil},
		{kagent.Group, "ModelConfig", "modelconfigs", "fixture-model", map[string]any{
			"defaultHeaders": map[string]any{"X-Api-Key": "fixture-model-token"},
			"model":          "example-model-v2",
		}, nil},
		{"example.test", "RemoteMCPServer", "remotemcpservers", "fixture-other", map[string]any{
			"headersFrom": []any{map[string]any{"name": "Authorization", "value": "Bearer foreign-header-value"}},
		}, nil},
	}
	var objects []runtime.Object
	var resources []k8s.APIResource
	listKinds := make(map[schema.GroupVersionResource]string)
	for _, fixture := range fixtures {
		gvr := schema.GroupVersionResource{Group: fixture.group, Version: "v1alpha3", Resource: fixture.resource}
		listKinds[gvr] = fixture.kind + "List"
		resources = append(resources, k8s.APIResource{
			Group: gvr.Group, Version: gvr.Version, Name: gvr.Resource, Kind: fixture.kind,
			Namespaced: true, Verbs: []string{"get", "list", "watch"},
		})
		objects = append(objects, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": gvr.GroupVersion().String(), "kind": fixture.kind,
			"metadata": map[string]any{"name": fixture.name, "namespace": namespace},
			"spec":     fixture.spec, "status": fixture.status,
		}})
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, objects...)
	if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	dc := k8s.GetDynamicResourceCache()
	discovered := make(chan struct{})
	dc.OnCRDDiscoveryComplete(func() { close(discovered) })
	dc.DiscoverAllCRDs()
	select {
	case <-discovered:
	case <-time.After(5 * time.Second):
		t.Fatal("CRD discovery did not complete")
	}
	for gvr := range listKinds {
		if err := dc.EnsureWatching(gvr); err != nil || !dc.WaitForSync(gvr, 5*time.Second) {
			t.Fatalf("%s did not sync: %v", gvr, err)
		}
	}
	remoteGVR := schema.GroupVersionResource{Group: kagent.Group, Version: "v1alpha3", Resource: "remotemcpservers"}
	cached, err := dc.ListReadOnly(remoteGVR, namespace)
	if err != nil || len(cached) != 1 {
		t.Fatalf("cached RemoteMCPServer: %v, %v", cached, err)
	}
	before := cached[0].DeepCopy()

	srv := server.New(server.Config{DevMode: true, MCPHandler: mcp.NewHandler()})
	t.Cleanup(srv.Stop)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	session, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "kagent-search-test", Version: "test"}, nil).Connect(t.Context(), &mcpsdk.StreamableClientTransport{Endpoint: ts.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	check := func(t *testing.T, body, wantName, wantPath, wantSnippet string) {
		t.Helper()
		for _, literal := range []string{"fixture-bearer-token", "fixture-user", "fixture-pass", "fixture-url-token", "fixture-status-token", "fixture-env-token", "fixture-model-token"} {
			if strings.Contains(body, literal) {
				t.Errorf("response contains planted literal %q", literal)
			}
		}
		var result search.Result
		if err := json.Unmarshal([]byte(body), &result); err != nil {
			t.Fatalf("decode search result: %v", err)
		}
		if result.Coverage.Status != "complete" {
			t.Fatalf("search coverage: %+v", result.Coverage)
		}
		if wantName == "" {
			if result.TotalMatched != 0 || len(result.Hits) != 0 {
				t.Errorf("expected zero matches, got %d", result.TotalMatched)
			}
			return
		}
		if len(result.Hits) != 1 || result.Hits[0].Name != wantName {
			t.Fatalf("expected one hit named %s, got %+v", wantName, result.Hits)
		}
		if wantPath != "" {
			snippets := result.Hits[0].Snippets
			if len(snippets) != 1 || snippets[0].Path != wantPath || !strings.Contains(snippets[0].Snippet, wantSnippet) {
				t.Errorf("snippets = %+v, want %q at %s", snippets, wantSnippet, wantPath)
			}
		}
	}
	for _, tc := range []struct {
		query, filter, wantName, wantPath, wantSnippet string
		wantMCPSnippet                                 string
	}{
		{query: "kind:RemoteMCPServer fixture-bearer-token"},
		{query: "kind:RemoteMCPServer fixture-user"},
		{query: "kind:RemoteMCPServer fixture-pass"},
		{query: "kind:RemoteMCPServer fixture-url-token"},
		{query: "kind:RemoteMCPServer fixture-status-token"},
		{query: "kind:Harness fixture-env-token"},
		{query: "kind:ModelConfig fixture-model-token"},
		{query: "kind:RemoteMCPServer fixture-mcp", filter: `spec.headersFrom[0].value == "Bearer fixture-bearer-token"`},
		{query: "kind:RemoteMCPServer fixture-mcp", wantName: "fixture-mcp"},
		{query: "kind:RemoteMCPServer tools.example.test/mcp", wantName: "fixture-mcp", wantPath: "spec.url", wantSnippet: "tools.example.test/mcp"},
		{query: `kind:RemoteMCPServer "Tool discovery failed"`, wantName: "fixture-mcp", wantPath: "status.conditions[0].message", wantSnippet: "Tool discovery failed"},
		{query: "kind:RemoteMCPServer tool-access", wantName: "fixture-mcp", wantPath: "spec.headersFrom[1].valueFrom.name", wantSnippet: "tool-access"},
		{query: "kind:Harness batch-workers", wantName: "fixture-harness", wantPath: "spec.substrate.workerPoolRef.name", wantSnippet: "batch-workers"},
		{query: "kind:ModelConfig example-model-v2", wantName: "fixture-model", wantPath: "spec.model", wantSnippet: "example-model-v2"},
		{query: "kind:RemoteMCPServer Bearer", wantName: "fixture-other", wantPath: "spec.headersFrom[0].value", wantSnippet: "Bearer foreign-header-value", wantMCPSnippet: "[REDACTED]"},
	} {
		t.Run(tc.query+" "+tc.filter, func(t *testing.T) {
			t.Run("REST", func(t *testing.T) {
				params := url.Values{"q": {tc.query}, "filter": {tc.filter}, "context": {"none"}, "include": {"raw"}}
				resp, err := http.Get(ts.URL + "/api/search?" + params.Encode())
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				if err != nil || resp.StatusCode != http.StatusOK {
					t.Fatalf("REST search: status %d: %v", resp.StatusCode, err)
				}
				check(t, string(body), tc.wantName, tc.wantPath, tc.wantSnippet)
			})
			t.Run("MCP", func(t *testing.T) {
				result, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: "search", Arguments: map[string]any{
					"query": tc.query, "filter": tc.filter, "include": "raw", "context": "none",
				}})
				if err != nil || result.IsError || len(result.Content) != 1 {
					t.Fatalf("MCP search failed: %v %+v", err, result)
				}
				body, ok := result.Content[0].(*mcpsdk.TextContent)
				if !ok {
					t.Fatalf("MCP search returned %T", result.Content[0])
				}
				wantSnippet := tc.wantSnippet
				if tc.wantMCPSnippet != "" {
					wantSnippet = tc.wantMCPSnippet
					if strings.Contains(body.Text, "foreign-header-value") {
						t.Error("MCP search exposed the Bearer credential")
					}
				}
				check(t, body.Text, tc.wantName, tc.wantPath, wantSnippet)
			})
		})
	}
	if !reflect.DeepEqual(before, cached[0]) {
		t.Error("search modified the cached RemoteMCPServer")
	}
}
