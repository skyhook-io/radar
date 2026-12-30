package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/server"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

// Node fault Issues point at the same reviewed actions on REST and MCP, and a
// caller who can't read Nodes gets neither the Issue nor its pointers.
func TestNodeFaultReviewedActionsMatchAcrossRESTAndMCP(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset(k8s.NodeFaultTestObjects()...)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	srv := server.New(server.Config{ListenAddress: "127.0.0.1", MCPHandler: NewHandler()})
	t.Cleanup(srv.Stop)

	pointers := func(resp issuesapi.Response) map[string]string {
		out := map[string]string{}
		for _, i := range resp.Issues {
			if i.Kind != "Node" {
				continue
			}
			b, err := json.Marshal(i.ReviewedActions)
			if err != nil {
				t.Fatal(err)
			}
			out[i.Name+"/"+i.Reason] = string(b)
		}
		return out
	}
	call := func(method, path, body string) issuesapi.Response {
		t.Helper()
		req := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		var text string
		rec := httptest.NewRecorder()
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("MCP-Protocol-Version", "2025-06-18")
			srv.Handler().ServeHTTP(rec, req)
			text = extractMCPHTTPResultText(t, rec)
		} else {
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("REST %d: %s", rec.Code, rec.Body.String())
			}
			text = rec.Body.String()
		}
		var resp issuesapi.Response
		if err := json.Unmarshal([]byte(text), &resp); err != nil {
			t.Fatal(err)
		}
		return resp
	}

	want := map[string]string{
		"gpu-1/GpuMemWatch": `[{"action_id":"core/Node/cordon","target":{"name":"gpu-1"},"evidence":["node_condition:GpuMemWatch=True"]},` +
			`{"action_id":"core/Node/drain","target":{"name":"gpu-1"},"evidence":["node_condition:GpuMemWatch=True"]}]`,
		"gpu-2/AcceleratedHardwareReady": `[{"action_id":"core/Node/cordon","target":{"name":"gpu-2"},"evidence":["node_condition:AcceleratedHardwareReady=False"]},` +
			`{"action_id":"core/Node/drain","target":{"name":"gpu-2"},"evidence":["node_condition:AcceleratedHardwareReady=False"]}]`,
	}
	rest := pointers(call(http.MethodGet, "/api/issues?kind=Node", ""))
	mcp := pointers(call(http.MethodPost, "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"issues","arguments":{"kind":"Node"}}}`))
	if fmt.Sprint(rest) != fmt.Sprint(want) {
		t.Fatalf("REST:\n got %v\nwant %v", rest, want)
	}
	if fmt.Sprint(mcp) != fmt.Sprint(rest) {
		t.Fatalf("MCP differs from REST:\n MCP %v\nREST %v", mcp, rest)
	}

	ctx := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: "reader"})
	perms := &pkgauth.UserPermissions{}
	getPermCache().Set("reader", nil, perms)
	t.Cleanup(func() { getPermCache().Invalidate() })
	for _, granted := range []bool{false, true} {
		perms.SetCanI("list", "", "nodes", "", granted)
		res, _, err := handleIssuesTool(ctx, nil, issuesInput{Kind: "Node"})
		if err != nil {
			t.Fatal(err)
		}
		var resp issuesapi.Response
		if err := json.Unmarshal([]byte(extractText(t, res)), &resp); err != nil {
			t.Fatal(err)
		}
		got := pointers(resp)
		if granted && fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("MCP with list nodes:\n got %v\nwant %v", got, want)
		}
		if !granted && len(got) != 0 {
			t.Errorf("MCP without list nodes leaked %v", got)
		}
	}
}
