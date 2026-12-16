package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/investigationrefs"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/server"
)

func mcpToolCallRequest(path, toolName string) *http.Request {
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + toolName + `","arguments":{}}}`
	req := httptest.NewRequest(http.MethodPost, "http://localhost"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	return req
}

func TestAgentMCPMountsBindConnection(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())
	t.Cleanup(k8s.ResetResourceCache)

	idA, err := k8s.InstallTestServingConnection("cluster-a", nil, nil, fake.NewClientset().Discovery())
	if err != nil {
		t.Fatal(err)
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "cluster-a-ns"}})); err != nil {
		t.Fatal(err)
	}
	idB, err := k8s.InstallTestServingConnection("cluster-b", nil, nil, fake.NewClientset().Discovery())
	if err != nil {
		t.Fatal(err)
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "cluster-b-ns"}})); err != nil {
		t.Fatal(err)
	}

	refs := investigationrefs.NewRegistry()
	scope := strings.Repeat("b", 26)
	lease, err := refs.Begin(scope)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()

	srv := server.New(server.Config{
		DevMode:                 true,
		MCPApplyHandler:         NewApplyHandler(),
		MCPInvestigationHandler: NewInvestigationHandler(refs),
		InvestigationRefs:       refs,
	})
	handler := srv.Handler()

	// Retired connection A is refused with 409 on both agent mounts.
	for _, path := range []string{
		"/mcp-apply?connection=" + idA,
		"/mcp-investigation?scope=" + scope + "&connection=" + idA,
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, mcpToolCallRequest(path, "list_namespaces"))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "context_changed") {
			t.Fatalf("%s with retired ID: %d %s, want 409 context_changed", path, rec.Code, rec.Body.String())
		}
	}

	// Serving connection B succeeds on both mounts and reads B's bound cache.
	for _, path := range []string{
		"/mcp-apply?connection=" + idB,
		"/mcp-investigation?scope=" + scope + "&connection=" + idB,
		"/mcp-apply", // absent connection param stays usable by external callers
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, mcpToolCallRequest(path, "list_namespaces"))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s, want 200", path, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "cluster-b-ns") || strings.Contains(rec.Body.String(), "cluster-a-ns") {
			t.Fatalf("%s returned unexpected namespaces: %s", path, rec.Body.String())
		}
	}

	// Verify the tool handler itself receives the admitted Admission from bindWriteHandler.
	probeServer := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "probe", Version: "test"}, nil)
	probeServer.AddReceivingMiddleware(bindConnectionMiddleware)
	var seenAdmissionID string
	var seenBound bool
	mcpsdk.AddTool(probeServer, &mcpsdk.Tool{Name: "probe_admission", Description: "probe"}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
		admitted, ok := k8s.AdmissionFrom(ctx)
		seenBound = ok
		seenAdmissionID = admitted.ID()
		return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: admitted.ID()}}}, nil, nil
	})
	probeSrv := server.New(server.Config{
		DevMode:         true,
		MCPApplyHandler: handlerForServer(probeServer),
	})
	rec := httptest.NewRecorder()
	probeSrv.Handler().ServeHTTP(rec, mcpToolCallRequest("/mcp-apply?connection="+idB, "probe_admission"))
	if rec.Code != http.StatusOK || !seenBound || seenAdmissionID != idB {
		t.Fatalf("probe tool: code=%d bound=%v admissionID=%q want %q", rec.Code, seenBound, seenAdmissionID, idB)
	}

	// While nothing is serving, both mounts return 503, while /.well-known stays 404.
	k8s.RetireServingConnection()
	for _, path := range []string{
		"/mcp-apply?connection=" + idB,
		"/mcp-investigation?scope=" + scope + "&connection=" + idB,
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, mcpToolCallRequest(path, "list_namespaces"))
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "cluster_unavailable") {
			t.Fatalf("%s while nothing serves: %d %s, want 503 cluster_unavailable", path, rec.Code, rec.Body.String())
		}
	}
	for _, path := range []string{
		"/mcp-apply/.well-known/oauth-protected-resource",
		"/mcp-investigation/.well-known/oauth-protected-resource",
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost"+path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s: %d, want 404", path, rec.Code)
		}
	}
}

func TestToolCallsRunBoundToOneConnection(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.SetTestClient(&kubernetes.Clientset{})
	installed := k8s.Current()

	server := newServer(false, false, "")
	var bound *k8s.Connection
	mcpsdk.AddTool(server, &mcpsdk.Tool{Name: "binding_probe"}, func(ctx context.Context, _ *mcpsdk.CallToolRequest, _ struct{}) (*mcpsdk.CallToolResult, any, error) {
		bound = k8s.ConnectionFrom(ctx)
		return &mcpsdk.CallToolResult{}, nil, nil
	})

	ctx := context.Background()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "test"}, nil)
	st, ct := mcpsdk.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close(); _ = ss.Wait() })

	if _, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "binding_probe", Arguments: map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	if bound == nil {
		t.Fatal("tool call ran unbound; a switch mid-call could mix two clusters")
	}
	if bound != installed {
		t.Fatalf("tool call bound to %p, want the connection installed when the call arrived %p", bound, installed)
	}

	// Binding is per call, not per session: after a switch the same session's
	// next call reads the new connection.
	k8s.SetTestClient(&kubernetes.Clientset{})
	next := k8s.Current()
	if next == installed {
		t.Fatal("test setup: installing a new client did not install a new connection")
	}
	if _, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "binding_probe", Arguments: map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	if bound != next {
		t.Fatalf("second call on the same session bound to %p, want the newly installed connection %p", bound, next)
	}
}
