package mcp

import (
	"context"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/k8s"
)

// impersonationErrorCodes adds the error code to a failed tool call that
// constrained impersonation refused (radar_ceiling,
// impersonation_identity_unsupported, impersonation_unavailable), as REST
// does in error_code, so an agent can tell the operator's limit on Radar
// from the user's own permissions. Only refusals Radar's transport recorded
// during this call count.
func impersonationErrorCodes(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		if method == "tools/call" {
			ctx = k8s.WithImpersonationRefusals(ctx)
		}
		result, err := next(ctx, method, req)
		call, ok := result.(*mcpsdk.CallToolResult)
		if method != "tools/call" || !ok || call == nil || !call.IsError {
			return result, err
		}
		for _, content := range call.Content {
			text, ok := content.(*mcpsdk.TextContent)
			if !ok {
				continue
			}
			if code, _, found := k8s.ImpersonationRefusalInContext(ctx, text.Text); found && !strings.Contains(text.Text, "error_code: ") {
				text.Text += " (error_code: " + code + ")"
				break
			}
		}
		return result, err
	}
}
