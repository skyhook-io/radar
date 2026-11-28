package mcp

import (
	"context"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/client-go/kubernetes"

	"github.com/skyhook-io/radar/internal/k8s"
)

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
