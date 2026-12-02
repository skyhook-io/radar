package mcp

import (
	"context"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestImpersonationErrorCodesNameTheRefusal(t *testing.T) {
	call := func(text string, isError bool) string {
		t.Helper()
		handler := impersonationErrorCodes(func(context.Context, string, mcpsdk.Request) (mcpsdk.Result, error) {
			return &mcpsdk.CallToolResult{IsError: isError, Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}}}, nil
		})
		result, err := handler(context.Background(), "tools/call", nil)
		if err != nil {
			t.Fatal(err)
		}
		return result.(*mcpsdk.CallToolResult).Content[0].(*mcpsdk.TextContent).Text
	}
	ceiling := "failed to delete: " + k8s.RadarCeilingMessage + ": Radar isn't allowed to delete namespaces \"shop\"."
	if got := call(ceiling, true); got != ceiling+" (error_code: radar_ceiling)" {
		t.Fatalf("ceiling = %q", got)
	}
	if got := call(k8s.MastersRefusalMessage, true); got != k8s.MastersRefusalMessage+" (error_code: impersonation_identity_unsupported)" {
		t.Fatalf("masters = %q", got)
	}
	plain := `deployments.apps "web" is forbidden: User "alice" cannot delete`
	if got := call(plain, true); got != plain {
		t.Fatalf("a user's own refusal changed: %q", got)
	}
	if got := call(ceiling, false); got != ceiling {
		t.Fatalf("a successful result changed: %q", got)
	}
}
